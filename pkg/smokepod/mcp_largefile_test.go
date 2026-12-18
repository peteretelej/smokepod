package smokepod

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func largefileCase(t *testing.T, exe, doc string) (*mcpCase, map[string][]byte) {
	t.Helper()
	dir := checkSuite(t, doc)
	suite, err := resolveSuite(dir, runtime.GOOS, "")
	if err != nil {
		t.Fatal(err)
	}
	target, err := openExecutable(exe, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := suite.Cases[0]
	ctx, cancel := context.WithTimeout(t.Context(), caseTimeout)
	defer cancel()
	w, err := prepareWorkspace(ctx, c)
	if w != nil {
		t.Cleanup(func() {
			if err := cleanupWorkspaces([]*workspace{w}, time.Now().Add(cleanupTimeout)); err != nil {
				t.Error(err)
			}
			if _, err := os.Lstat(w.base); !os.IsNotExist(err) {
				t.Errorf("cleanup: %v", err)
			} else {
				t.Log("workspace removed")
			}
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	remaining := int64(maxObservedBytes)
	s, err := observeMCP(ctx, w, target, c, &remaining)
	log := s.result.MCP
	if err != nil || s.result.Status != "pass" || !s.result.completeSession(c.SelectedCase, target.TargetIdentity) {
		t.Fatalf("final %v %+v %+v", err, s.result, log)
	}
	for _, l := range log.Launches {
		t.Log(l.Protocol, l.Server, l.Version, l.Tools, "exit", *l.Exit, "stderr", l.Stderr.Bytes)
	}
	for _, l := range log.Launches {
		for _, x := range l.Exchanges {
			if x.Kind == "toolError" {
				t.Log(x.Reply.Preview)
			}
		}
	}
	parent, leaf, err := openLocalPath(w.home)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = parent.Close() }()
	info, err := parent.Lstat(".")
	if err != nil || leaf != "" || !os.SameFile(info, w.homeInfo) {
		t.Fatal("private home changed")
	}
	files := map[string][]byte{}
	inventoryBackups(t, parent, "", files)
	return s, files
}

func inventoryBackups(t *testing.T, root *os.Root, prefix string, files map[string][]byte) {
	t.Helper()
	dir, err := root.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	names, err := dir.Readdirnames(101)
	if err != nil && err != io.EOF {
		t.Fatal(err)
	}
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	if len(names) > 100 || strings.Count(prefix, "/") > 6 {
		t.Fatal("unexpected inventory size")
	}
	for _, name := range names {
		info, err := root.Lstat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.IsDir() {
			sub, err := suiteDirectory(root, name, info)
			if err != nil {
				t.Fatal(err)
			}
			inventoryBackups(t, sub, prefix+name+"/", files)
			if err := sub.Close(); err != nil {
				t.Fatal(err)
			}
			continue
		}
		b, err := readSuiteFile(root, name, 1<<16)
		if err != nil {
			t.Fatal(err)
		}
		files[prefix+name] = b
		t.Logf("%s %q", prefix+name, b)
	}
}

func TestMCPLargefile(t *testing.T) {
	path, ok := os.LookupEnv("SMOKEPOD_LARGEFILE_EXE")
	if !ok {
		t.Skip("set SMOKEPOD_LARGEFILE_EXE to an absolute Largefile executable for the native integration")
	}
	if !filepath.IsAbs(path) {
		t.Fatal("absolute Largefile executable path required")
	}

	readText := fmt.Sprintf("encoding=UTF-8 scope=complete total_lines=2 content_hash=%s start_line=1 end_line=2 lines_returned=2 slice=complete delivery=complete\nprice=1\nnote=keep\n", digest([]byte("price=1\nnote=keep\n")))
	escaped, err := json.Marshal(readText)
	if err != nil {
		t.Fatal(err)
	}
	read := fmt.Sprintf(`{"id":"read","input":{"price.txt":"price=1\nnote=keep\n"},"steps":[{"call":"read_content","arguments":{"absolute_file_path":{"path":"price.txt"}},"expect":{"values":{"/content/0/text":%s}}}]}`, escaped)
	check := func(doc string) Report {
		r, err := Check(t.Context(), CheckOptions{Suite: checkSuite(t, doc), Target: path})
		if err != nil || len(r.Results) != 1 {
			t.Fatalf("check: %v %+v", err, r)
		}
		for _, l := range r.Results[0].MCP.Launches {
			if _, err := os.Lstat(l.Path); !os.IsNotExist(err) {
				t.Fatalf("cleanup: %v", err)
			}
		}
		return r
	}
	if r := check(read); !r.Passed() {
		t.Fatal(r)
	}
	example, err := Check(t.Context(), CheckOptions{Suite: filepath.Join("..", "..", "examples", "mcp"), Target: path})
	if err != nil || !example.Passed() {
		t.Fatalf("example: %v %+v", err, example)
	}
	const first = `{"id":"older","input":{"price.txt":"price=1\n"},"steps":[
 {"call":"edit_content","arguments":{"absolute_file_path":{"path":"price.txt"},"changes":[{"search":"price=1","replace":"price=2"}]},"expect":{"files":{"price.txt":"price=2\n"}},"capture":{"first":{"from":"/content/0/text","match":"^committed=true backup_id=([^ ]+) ","group":1}}},
 {"call":"edit_content","arguments":{"absolute_file_path":{"path":"price.txt"},"changes":[{"search":"price=2","replace":"price=3"}]},"expect":{"files":{"price.txt":"price=3\n"}},"capture":{"second":{"from":"/content/0/text","match":"^committed=true backup_id=([^ ]+) ","group":1}}},
 {"restart":true},
 {"call":"revert_edit","arguments":{"absolute_file_path":{"path":"price.txt"},"backup_id":{"ref":"first"}},"expect":{"files":{"price.txt":"price=1\n"}},"capture":{"undo":{"from":"/content/0/text","match":"^committed=true backup_id=([^ ]+) ","group":1}}}
 ]}`
	verifyRestore := func(doc string, backups map[string]string) {
		t.Helper()
		s, files := largefileCase(t, path, doc)
		if len(files) != len(backups) || len(s.result.MCP.Launches) != 2 {
			t.Fatalf("unexpected backup inventory or launch count: %v", files)
		}
		ids := map[string]bool{}
		for name, want := range backups {
			var id string
			if err := json.Unmarshal(s.values[name], &id); err != nil {
				t.Fatal(err)
			}
			if id == "" || ids[id] || string(files[".largefile/backups/"+id]) != want {
				t.Fatalf("backup %s %q, files %v", name, id, files)
			}
			ids[id] = true
		}
		launch := s.result.MCP.Launches[1]
		restore := launch.Exchanges[len(launch.Exchanges)-1]
		request, err := json.Marshal(map[string]any{
			"id": restore.ID, "jsonrpc": "2.0", "method": "tools/call", "params": map[string]any{"name": "revert_edit", "arguments": map[string]any{
				"absolute_file_path": filepath.Join(s.w.dir, "price.txt"), "backup_id": s.values["first"],
			}},
		}, json.Deterministic(true))
		if err != nil || restore.Request.SHA256 != digest(request) {
			t.Fatalf("outgoing restore must use first ID: %v", err)
		}
	}
	verifyRestore(first, map[string]string{"first": "price=1\n", "second": "price=2\n", "undo": "price=3\n"})
	if r := check(first); !r.Passed() {
		t.Fatal(r)
	}
	withoutID := strings.Replace(first, `,"backup_id":{"ref":"first"}`, "", 1)
	if r := check(withoutID); r.Passed() || r.Results[0].Status != "fail" || r.Results[0].Files["price.txt"].SHA256 != digest([]byte("price=2\n")) {
		t.Fatal(r)
	}
	ambiguous := strings.Replace(first, `^committed=true backup_id=([^ ]+) `, `([^ ]+)`, 1)
	if r := check(ambiguous); r.Passed() || r.Results[0].MCP.Unrun != 3 || len(r.Results[0].MCP.Launches) != 1 {
		t.Fatal(r)
	}
	const stale = `{"id":"stale","input":{"price.txt":"price=1\r\n"},"steps":[
 {"call":"edit_content","arguments":{"absolute_file_path":{"path":"price.txt"},"preview":true,"changes":[{"search":"price=1","replace":"price=2"}]},"expect":{"files":{"price.txt":"price=1\r\n"}},"capture":{"old":{"from":"/content/0/text","match":"^committed=false preview=true content_hash=([^ ]+) ","group":1}}},
 {"write":{"path":"price.txt","value":"price=1\r\nnote=keep\r\n"}},
 {"call":"edit_content","arguments":{"absolute_file_path":{"path":"price.txt"},"expected_hash":{"ref":"old"},"changes":[{"search":"price=1","replace":"price=2"}]},"expect":{"isError":true,"match":{"/content/0/text":"^committed=false\\nStale expected_hash"},"files":{"price.txt":"price=1\r\nnote=keep\r\n"}}}`

	const final = `],"expect":{"files":{"price.txt":"price=1\r\nnote=keep\r\n"}}}`
	rejected, files := largefileCase(t, path, stale+final)
	if len(files) != 0 || string(rejected.values["old"]) != fmt.Sprintf("%q", digest([]byte("price=1\r\n"))) {
		t.Fatal("stale edit wrote a backup or returned wrong hash")
	}
	const fresh = `,
 {"call":"edit_content","arguments":{"absolute_file_path":{"path":"price.txt"},"preview":true,"changes":[{"search":"price=1","replace":"price=2"}]},"expect":{"files":{"price.txt":"price=1\r\nnote=keep\r\n"}},"capture":{"fresh":{"from":"/content/0/text","match":"^committed=false preview=true content_hash=([^ ]+) ","group":1}}},
 {"call":"edit_content","arguments":{"absolute_file_path":{"path":"price.txt"},"expected_hash":{"ref":"fresh"},"changes":[{"search":"price=1","replace":"price=2"}]},"expect":{"files":{"price.txt":"price=2\r\nnote=keep\r\n"}},"capture":{"first":{"from":"/content/0/text","match":"^committed=true backup_id=([^ ]+) ","group":1}}},
 {"restart":true},
 {"call":"revert_edit","arguments":{"absolute_file_path":{"path":"price.txt"},"backup_id":{"ref":"first"}},"expect":{"files":{"price.txt":"price=1\r\nnote=keep\r\n"}},"capture":{"undo":{"from":"/content/0/text","match":"^committed=true backup_id=([^ ]+) ","group":1}}}`
	verifyRestore(stale+fresh+final, map[string]string{"first": "price=1\r\nnote=keep\r\n", "undo": "price=2\r\nnote=keep\r\n"})
}
