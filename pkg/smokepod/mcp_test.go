package smokepod

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func mcpTarget(t *testing.T) string {
	t.Helper()
	exe := filepath.Join(suiteTemp(t), "test peer.exe")
	if data, err := exec.Command("go", "build", "-o", exe, "./testdata/mcp").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	return exe
}

const echoStep = `{"call":"echo","arguments":{},"expect":{}}`

func mcpFixture(t *testing.T, mode, steps string) string {
	t.Helper()
	return checkSuite(t, fmt.Sprintf(`{"id":"session","input":{"mode":%q,"report":""},"steps":[%s]}`, mode, steps))
}

func TestMCPSession(t *testing.T) {
	target := mcpTarget(t)
	t.Setenv("LARGEFILE_BACKUP_DIR", "not inherited")
	t.Setenv("GITHUB_TOKEN", "not inherited")
	const steps = `
 {"call":"echo","arguments":{"x":9007199254740993,"flags":[false,0,""],"a/b~":"token"},"expect":{"values":{"/structuredContent/x":9007199254740993,"/restarted":false},"match":{"/content/0/text":"^id=abc id=def$"}},"capture":{"big":{"from":"/structuredContent/x"},"flag":{"from":"/structuredContent/flags/0"},"text":{"from":"/content/0/text","match":"^id=([a-z]+) ","group":1},"literal":{"from":"/token"},"escaped":{"from":"/structuredContent/a~1b~0"}}},
 {"write":{"path":"report","value":{"file":"binary"}}},
 {"restart":true},
 {"call":"echo","arguments":{"payload":[{"ref":"big"},{"ref":"flag"},{"v":{"ref":"text"}},{"ref":"literal"},{"ref":"escaped"}],"p":{"path":"report"}},"expect":{"files":{"report":{"file":"binary"}},"values":{"/structuredContent/payload":[9007199254740993,false,{"v":"abc"},{"ref":"token"},"token"],"/restarted":true},"match":{"/structuredContent/p":"report$"}}}`
	suite := checkSuite(t, `{"id":"a","input":{"report":"","mode":"stderr"},"steps":[`+steps+`],"expect":{"files":{"report":{"file":"binary"}}}},{"id":"b","steps":[{"call":"echo","arguments":{},"expect":{"values":{"/restarted":false}},"capture":{"big":{"from":"/restarted"}}}]}`)
	suiteWrite(t, suite, "binary", "ok\x00\xff\r\n")
	r, err := Check(t.Context(), CheckOptions{Target: target, Suite: suite})
	if err != nil || !r.Passed() || len(r.Results) != 2 {
		t.Fatalf("session: %v %+v", err, r)
	}
	m := r.Results[0].MCP
	if len(m.Steps) != 4 || len(m.Launches) != 2 || len(m.Steps[0].Captures) != 5 || m.Steps[1].Write.Bytes != 6 {
		t.Fatal(m)
	}
	for _, l := range m.Launches {
		if l.Pings != 2 || l.Notifications != 1 || l.Stderr.Bytes != 1<<20 || len(l.Exchanges) != 4 || !slices.Equal(l.Tools, []string{"echo", "other"}) {
			t.Fatal(l)
		}
		if _, err := os.Stat(l.Path); !os.IsNotExist(err) {
			t.Fatalf("process cleanup: %v", err)
		}
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*MCPSession){
		func(m *MCPSession) { m.Launches = m.Launches[:1] },
		func(m *MCPSession) { m.Steps = m.Steps[:2]; m.Unrun = 2 },
		func(m *MCPSession) { m.Steps[0].Captures = nil },
		func(m *MCPSession) { m.Steps[0].Captures["text"] = evidence("json", nil) },
		func(m *MCPSession) { m.Steps[0].Captures["text"] = evidence("json", make([]byte, (128<<10)+1)) },
		func(m *MCPSession) { *m.Launches[0].Initialized = evidence("json", nil) },
		func(m *MCPSession) { *m.Launches[0].Initialized = evidence("json", make([]byte, maxFrame+1)) },
		func(m *MCPSession) { m.Launches[1].Exchanges[3].Reply = nil },
		func(m *MCPSession) { m.Launches[0].Exit = nil },
		func(m *MCPSession) { m.Launches[0].Exchanges[1].Kind = "error" },
		func(m *MCPSession) { m.Launches[0].Exchanges[3].Kind = "toolError" },
		func(m *MCPSession) { m.Steps[3].Files = map[string]Evidence{} },
	} {
		var clone Report
		if err := json.Unmarshal(data, &clone); err != nil || !clone.Passed() {
			t.Fatalf("round trip: %v %+v", err, clone)
		}
		mutate(clone.Results[0].MCP)
		if clone.Passed() {
			t.Fatal("accepted incomplete session")
		}
	}
	if report, err := Draft(t.Context(), DraftOptions{Case: "a", Target: target, Suite: suite, Out: filepath.Join(suiteTemp(t), "draft")}); err == nil || !strings.Contains(err.Error(), "literal") || len(report.Results) > 0 {
		t.Fatal("draft accepted a session")
	}
}

func TestMCPPreflight(t *testing.T) {
	dir := mcpFixture(t, "", echoStep+`,{"write":{"path":"report","value":{"file":"data"}}},`+echoStep)
	load := func() Inventory {
		t.Helper()
		inv, err := ResolveSuite(dir, "linux", "")
		if err != nil {
			t.Fatal(err)
		}
		return inv
	}
	if _, err := ResolveSuite(dir, "linux", ""); err == nil {
		t.Fatal("missing file accepted")
	}
	suiteWrite(t, dir, "data", "one")
	before := load()
	suiteWrite(t, dir, "data", "two")
	after := load()
	if before.PlanDigest == after.PlanDigest || after.References["data"] != digest([]byte("two")) {
		t.Fatal("missing step reference")
	}
	for _, pair := range [][2]string{
		{echoStep, echoStep + "," + echoStep},
		{`{"call":"echo","arguments":{"n":9007199254740992},"expect":{}}`, `{"call":"echo","arguments":{"n":9007199254740993},"expect":{}}`},
	} {
		dir = mcpFixture(t, "", pair[0])
		a := load()
		dir = mcpFixture(t, "", pair[1])
		if a.PlanDigest == load().PlanDigest {
			t.Fatal("step change not fingerprinted")
		}
	}
	for _, bad := range []string{
		strings.Repeat(echoStep+",", maxSteps) + echoStep,
		echoStep + `,{"restart":true},{"restart":true},` + echoStep,
		`{"call":"echo","arguments":{},"expect":{},"capture":{"id":{"from":"","match":"[","group":1}}}`,
		`{"call":"echo","arguments":{"a":{"ref":"a"}},"expect":{}}`,
		`{"call":"echo","arguments":{},"expect":{"match":{"/bad~":"x"}}}`,
		`{"call":"echo","arguments":{},"expect":{"files":{"REPORT":""}}}`,
	} {
		if _, err := ResolveSuite(mcpFixture(t, "", bad), "linux", ""); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	cases := `{"id":"a","steps":[{"call":"echo","arguments":{},"expect":{},"capture":{"id":{"from":""}}}]},{"id":"b","steps":[{"call":"echo","arguments":{"v":{"ref":"id"}},"expect":{}}]}`
	report, err := Check(t.Context(), CheckOptions{Suite: checkSuite(t, cases), Target: "./missing"})
	if err == nil || !strings.Contains(err.Error(), "earlier capture") || len(report.Results) != 0 {
		t.Fatalf("cross-case preflight: %v %+v", err, report)
	}
}

func TestMCPProtocol(t *testing.T) {
	exe := mcpTarget(t)
	for _, mode := range strings.Fields("init version capability missing-tool duplicate-tool cycle pages string-id wrong-id stale double duplicate both badreq baderror badnotify emptylog malformed invalid-utf8 partial reply-partial reply-stall empty nonbool badcontent badmeta badannotations badpriority oversized chatter stderr-overflow badexit restart hardlink huge-capture drop block hangexit") {
		t.Run(mode, func(t *testing.T) {
			steps := echoStep
			switch mode {
			case "restart", "badexit":
				steps += `,{"restart":true},` + echoStep
			case "hardlink":
				steps += `,{"write":{"path":"report","value":"overwritten"}},` + echoStep
			case "badmeta", "badannotations", "badpriority":
				steps = `{"call":"echo","arguments":{},"expect":{},"capture":{"id":{"from":"/content/0/text"}}},{"call":"echo","arguments":{"id":{"ref":"id"}},"expect":{}}`
			case "huge-capture":
				steps = `{"call":"echo","arguments":{},"expect":{},"capture":{"large":{"from":"/content/0/text"}}},{"call":"echo","arguments":{"many":[` + strings.Repeat(`{"ref":"large"},`, 9) + `0]},"expect":{}}`
			case "drop", "block":
				steps += "," + echoStep
			}
			ctx := t.Context()
			if mode == "block" || mode == "hangexit" || mode == "reply-stall" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
			}
			start := time.Now()
			r, err := Check(ctx, CheckOptions{Suite: mcpFixture(t, mode, steps), Target: exe})
			if err == nil || len(r.Results) != 0 || len(r.Errors) != 1 || r.Errors[0].Partial == nil || r.Passed() {
				t.Fatalf("expected partial execution error: %v %+v", err, r)
			}
			p := r.Errors[0].Partial
			if p.MCP == nil || len(p.MCP.Launches) == 0 || !strings.Contains(err.Error(), "step") {
				t.Fatalf("missing launch: %v %+v", err, p)
			}
			if mode == "drop" || mode == "block" {
				if p.Files["report"].SHA256 != digest([]byte("committed")) || p.MCP.Unrun != 1 || len(p.MCP.Launches) != 1 || len(p.MCP.Launches[0].Exchanges) != 4 || p.MCP.Launches[0].Exchanges[3].Reply != nil {
					t.Fatalf("lost-write evidence: %v %+v", err, p)
				}
			}
			if mode == "restart" && len(p.MCP.Launches) != 2 || mode == "badexit" && len(p.MCP.Launches) != 1 {
				t.Fatalf("restart evidence: %v %+v", err, p)
			}
			if (mode == "restart" || mode == "badexit") && !strings.Contains(err.Error(), "step 2") {
				t.Fatal(err)
			}
			if mode == "reply-partial" || mode == "reply-stall" {
				want := "incomplete MCP frame"
				if mode == "reply-stall" {
					want = context.DeadlineExceeded.Error()
				}
				l := p.MCP.Launches[0]
				if !strings.Contains(err.Error(), want) || len(l.Exchanges) != 4 || l.Notifications != 0 {
					t.Fatalf("trailing frame: %v %+v", err, l)
				}
				checkEchoReply(t, l.Exchanges[3])
			}
			if mode == "badmeta" || mode == "badannotations" || mode == "badpriority" {
				if !strings.Contains(err.Error(), "content block") || p.MCP.Unrun != 1 || len(p.MCP.Launches[0].Exchanges) != 4 || len(p.MCP.Steps[0].Captures) != 0 {
					t.Fatalf("malformed content drove a later call: %v %+v", err, p.MCP)
				}
			}
			if mode == "hardlink" && (!strings.Contains(err.Error(), "link") || p.MCP.Unrun != 1) {
				t.Fatalf("write: %v", err)
			}
			if mode == "missing-tool" && len(p.MCP.Launches[0].Exchanges) != 3 {
				t.Fatal("called undiscovered tool")
			}
			if mode == "huge-capture" && !strings.Contains(err.Error(), "expansion") {
				t.Fatal(err)
			}
			if time.Since(start) > 9*time.Second {
				t.Fatalf("unexpected timeout: %v", err)
			}
			if _, err := os.Stat(p.MCP.Launches[0].Path); !os.IsNotExist(err) {
				t.Fatal("workspace survived")
			}
		})
	}
	t.Run("descendant", func(t *testing.T) {
		dir := checkSuite(t, `{"id":"child","input":{"mode":"descendant","report":""},"steps":[`+echoStep+`],"expect":{"files":{"report":"committed"}}}`)
		r, err := Check(t.Context(), CheckOptions{Suite: dir, Target: exe})
		if err != nil || !r.Passed() {
			t.Fatal(err, r)
		}
	})
}

func TestMCPMessageFields(t *testing.T) {
	for _, tc := range []struct {
		body  string
		valid bool
	}{
		{`"type":"text","text":"","annotations":{"priority":0.8,"audience":["user","assistant"]},"_meta":{},"extra":false`, true},
		{`"type":"text","text":"","annotations":{"priority":false}`, false},
		{`"type":"text","text":"","annotations":{"priority":0}`, true},
		{`"type":"text","text":"","annotations":{"priority":1}`, true},
		{`"type":"text","text":"","annotations":{"priority":10.0e-1}`, true},
		{`"type":"text","text":"","annotations":{"priority":1.0000000000000001}`, false},
		{`"type":"text","text":"","annotations":{"priority":-1e-99999999999}`, false},
		{`"type":"text","text":"","annotations":{"priority":1e-99999999999}`, true},
		{`"type":"image","data":"YQ==","mimeType":"image/png","annotations":{"audience":["other"]}`, false},
		{`"type":"resource","resource":{"uri":"file:///x","text":"","_meta":null}`, false},
		{`"type":"resource_link","uri":"file:///x","name":"x","icons":[{"src":"file:///i","sizes":[1]}]`, false},
		{`"type":"resource_link","uri":"file:///x","name":"x","size":42`, true},
		{`"type":"resource_link","uri":"file:///x","name":"x","size":42.0`, true},
		{`"type":"resource_link","uri":"file:///x","name":"x","size":42e0`, true},
		{`"type":"resource_link","uri":"file:///x","name":"x","size":4.2E+1`, true},
		{`"type":"resource_link","uri":"file:///x","name":"x","size":42.5`, false},
		{`"type":"resource_link","uri":"file:///x","name":"x","size":42.0000000000000001`, false},
		{`"type":"resource_link","uri":"file:///x","name":"x","size":1e99999999999`, true},
		{`"type":"resource_link","uri":"file:///x","name":"x","size":1e-99999999999`, false},
	} {
		msg, err := decodeFrame([]byte(`{"jsonrpc":"2.0","content":[{` + tc.body + `}]}`))
		if err != nil || (validateToolResult(msg) == nil) != tc.valid {
			t.Errorf("content %s: %v", tc.body, err)
		}
	}
	for _, tc := range []struct {
		method, params string
		valid          bool
	}{
		{"message", `{"level":"notice","data":null,"extra":true}`, true},
		{"message", `{"level":"info"}`, false},
		{"message", `{"level":"bad","data":false}`, false},
		{"progress", `{"progressToken":"x","progress":0}`, true},
		{"progress", `{"progressToken":1.5,"progress":0}`, false},
		{"resources/updated", `{}`, false},
		{"tasks/status", `{}`, false},
		{"elicitation/complete", `{}`, false},
		{"cancelled", `{"requestId":false}`, false},
	} {
		msg, err := decodeFrame([]byte(`{"jsonrpc":"2.0","method":"notifications/` + tc.method + `","params":` + tc.params + `}`))
		wire := mcpWire{log: &MCPLaunch{}}
		if err != nil || (wire.serverMessage(msg) == nil) != tc.valid {
			t.Errorf("notification %s %s: %v", tc.method, tc.params, err)
		}
	}
}

func TestMCPInterleaved(t *testing.T) {
	exe := mcpTarget(t)
	const restart = echoStep + `,{"restart":true},` + echoStep
	const next = echoStep + `,{"call":"echo","arguments":{"next":true},"expect":{}}`
	pressure := echoStep + `,{"call":"echo","arguments":{"large":"` + strings.Repeat("a", 512<<10) + `"},"expect":{}}`
	for _, tc := range []struct {
		name, mode, steps                         string
		launches, exchanges, pings, notifications int
	}{
		{"last-ping", "last-ping", restart, 2, 4, 1, 0},
		{"split-ping", "split-ping", echoStep, 1, 4, 1, 0},
		{"split-ping-restart", "split-ping", restart, 2, 4, 1, 0},
		{"large-ping", "large-ping", echoStep, 1, 4, 2, 0},
		{"pressure", "pressure", pressure, 1, 5, 0, 1},
		{"split", "split", next, 1, 5, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Check(t.Context(), CheckOptions{Suite: mcpFixture(t, tc.mode, tc.steps), Target: exe})
			if err != nil || !r.Passed() {
				t.Fatal(err, r)
			}
			launches := r.Results[0].MCP.Launches
			if len(launches) != tc.launches {
				t.Fatalf("got %d launches, want %d", len(launches), tc.launches)
			}
			for _, l := range launches {
				if len(l.Exchanges) != tc.exchanges || l.Pings != tc.pings || l.Notifications != tc.notifications || *l.Exit != 0 {
					t.Fatal(l)
				}
			}
		})
	}
}

func checkEchoReply(t *testing.T, x MCPExchange) {
	t.Helper()
	line := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"content":[]}}`, x.ID)
	if x.Kind != "result" || x.Reply == nil || *x.Reply != evidence("json", []byte(line)) {
		t.Fatalf("lost complete reply: %+v", x)
	}
}

func TestMCPTrailingFault(t *testing.T) {
	const reply = `{"jsonrpc":"2.0","id":1,"result":{"content":[]}}` + "\n"
	const ping = `{"jsonrpc":"2.0","method":"ping","id":1}` + "\n"
	const partial = `{"jsonrpc":"2.0","method":`
	for _, mode := range []string{"combined", "separate", "stream", "eof", "ping"} {
		t.Run(mode, func(t *testing.T) {
			left := int64(len(reply))
			stdout := &mcpStream{source: strings.NewReader(reply + partial), remaining: &left}
			want := "byte limit"
			switch mode {
			case "separate":
				stdout.source = io.MultiReader(strings.NewReader(reply), strings.NewReader(partial))
			case "stream":
				stdout.read, left = maxStreamBytes-left, maxObservedBytes
			case "eof":
				left, want = maxObservedBytes, "incomplete MCP frame"
			case "ping":
				stdout.source = strings.NewReader(ping + reply + partial)
				left += int64(len(ping))
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			frames := make(chan mcpFrame, maxFrames)
			cancel(readFrames(ctx, stdout, frames))
			close(frames)
			wire := mcpWire{ctx: ctx, out: frames, log: &MCPLaunch{}, remaining: &left}
			x := MCPExchange{Method: "tools/call", ID: 1}
			if _, err := wire.receive(&x, mcpReady); err == nil || !strings.Contains(err.Error(), want) || wire.log.Notifications != 0 || wire.log.Pings != 0 {
				t.Fatalf("trailing fault: %v %+v", err, wire.log)
			}
			checkEchoReply(t, x)
		})
	}
}

func TestMCPObservationBudget(t *testing.T) {
	target, err := openExecutable(mcpTarget(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	const size = 4096
	data := strings.Repeat("x", size)
	for _, mode := range []string{"normal", "stderr", "reply-overflow"} {
		t.Run(mode, func(t *testing.T) {
			doc := fmt.Sprintf(`{"id":"limited","input":{"mode":%q,"report":%q},"steps":[{"call":"echo","arguments":{},"expect":{"files":{"report":%q}}},%s]}`, mode, data, data, echoStep)
			remaining := int64(size)
			switch mode {
			case "stderr":
				remaining += 1<<20 - size/2
			case "reply-overflow":
				doc = `{"id":"limited","input":{"mode":"reply-overflow"},"steps":[` + echoStep + "," + echoStep + "]}"
				remaining = 1024
			}
			suite, err := resolveSuite(checkSuite(t, doc), runtime.GOOS, "")
			if err != nil {
				t.Fatal(err)
			}
			c := suite.Cases[0]
			w, err := prepareWorkspace(t.Context(), c)
			if w != nil {
				t.Cleanup(func() {
					if err := cleanupWorkspaces([]*workspace{w}, time.Now().Add(cleanupTimeout)); err != nil {
						t.Error(err)
					}
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			r, _, err := observeCase(t.Context(), w, target, c, &remaining)
			if err == nil || !strings.Contains(err.Error(), "byte limit") || r.MCP.Unrun != 1 || len(r.MCP.Launches[0].Exchanges) != 4 || r.MCP.Launches[0].Exchanges[3].Reply == nil {
				t.Fatalf("budget must stop before next call: %v %+v", err, r.MCP)
			}
			if mode == "reply-overflow" {
				checkEchoReply(t, r.MCP.Launches[0].Exchanges[3])
			}
		})
	}
}

func TestMCPPatternLimits(t *testing.T) {
	match := func(pattern string) string {
		return fmt.Sprintf(`{"call":"echo","arguments":{},"expect":{"match":{"/content/0/text":%q}}}`, pattern)
	}
	for _, steps := range []string{match("(" + strings.Repeat("x", 40) + "){1000}"), `{"call":"echo","arguments":{},"expect":{},"capture":{"id":{"from":"/content/0/text","match":"(..........){1000}","group":1}}}`} {
		if _, err := ResolveSuite(mcpFixture(t, "", steps), runtime.GOOS, ""); err == nil || !strings.Contains(err.Error(), "pattern") {
			t.Errorf("expanded pattern accepted or wrong error: %v", err)
		}
	}
	steps := strings.Repeat(match(".{500}")+",", 29) + match(".{500}")
	cases := fmt.Sprintf(`{"id":"a","steps":[%s]},{"id":"b","steps":[%s]},{"id":"c","steps":[%s]}`, steps, steps, steps)
	if _, err := ResolveSuite(checkSuite(t, cases), runtime.GOOS, ""); err == nil || !strings.Contains(err.Error(), "suite pattern") {
		t.Errorf("combined pattern cost: %v", err)
	}
	target := mcpTarget(t)
	for _, step := range []string{match(".{500}"), `{"call":"echo","arguments":{},"expect":{},"capture":{"id":{"from":"/content/0/text","match":"^(.{500})","group":1}}}`} {
		suite := mcpFixture(t, "huge-capture", step+","+echoStep)
		r, err := Check(t.Context(), CheckOptions{Suite: suite, Target: target})
		if err == nil || !strings.Contains(err.Error(), "match work") || r.Errors[0].Partial.MCP.Unrun != 1 {
			t.Errorf("full-input match budget: %v", err)
		}
	}
}

func TestMCPAssertions(t *testing.T) {
	target := mcpTarget(t)
	for _, tc := range []struct{ mode, expect, kind string }{
		{"tool", `"isError":true,"values":{"/content/0/text":"refused"}`, "toolError"},
		{"rpc", `"errorCode":-32002`, "error"},
	} {
		suite := checkSuite(t, fmt.Sprintf(`{"id":"rejected","input":{"mode":%q,"report":""},"steps":[{"call":"echo","arguments":{},"expect":{%s,"files":{"report":"error"}}}],"expect":{"files":{"report":"error"}}}`, tc.mode, tc.expect))
		r, err := Check(t.Context(), CheckOptions{Suite: suite, Target: target})
		if err != nil || !r.Passed() || r.Results[0].MCP.Launches[0].Exchanges[3].Kind != tc.kind {
			t.Fatal(err, r)
		}
	}
	for _, tc := range []struct{ mode, checks, field string }{
		{"", `"expect":{"values":{"/structuredContent/n":9007199254740992}}`, "values/structuredContent/n"},
		{"", `"expect":{"values":{"/structuredContent/n":"9007199254740993"}}`, "values/structuredContent/n"},
		{"", `"expect":{"match":{"/content/0/text":"^id=abc$"}}`, "match/content/0/text"},
		{"", `"expect":{},"capture":{"id":{"from":"/missing"}}`, "capture/id"},
		{"", `"expect":{},"capture":{"id":{"from":"/null"}}`, "capture/id"},
		{"", `"expect":{},"capture":{"id":{"from":"/content/0/text","match":"id=(...)","group":1}}`, "capture/id"},
		{"", `"expect":{},"capture":{"id":{"from":"/content/0/text","match":"^()id","group":1}}`, "capture/id"},
		{"tool", `"expect":{"files":{"report":"initial"}}`, "files/report"},
		{"rpc", `"expect":{"isError":true}`, "reply"},
		{"rpc", `"expect":{}`, "reply"},
		{"tool", `"expect":{"errorCode":-32002}`, "reply"},
		{"rpc", `"expect":{"errorCode":-1}`, "errorCode"},
	} {
		steps := `{"call":"echo","arguments":{"n":9007199254740993},` + tc.checks + "}," + echoStep
		if strings.Contains(tc.checks, "capture") {
			steps = strings.TrimSuffix(steps, echoStep) + `{"call":"echo","arguments":{"id":{"ref":"id"}},"expect":{}}`
		}
		r, err := Check(t.Context(), CheckOptions{Suite: mcpFixture(t, tc.mode, steps), Target: target})
		if err != nil || r.Passed() || len(r.Results) != 1 || r.Results[0].Status != "fail" || r.Results[0].MCP.Unrun != 1 || !slices.Contains(fields(r.Results[0]), "steps/1/"+tc.field) {
			t.Fatalf("%s: %v %+v", tc.field, err, r)
		}
		if tc.mode != "" && !slices.Contains(fields(r.Results[0]), "files/report") {
			t.Fatal("missed final change")
		}
		if tc.mode == "rpc" && tc.field == "reply" {
			want := `"result"`
			if strings.Contains(tc.checks, "isError") {
				want = `"toolError"`
			}
			diff := r.Results[0].Differences[0]
			if diff.Expected != evidence("json", []byte(want)) || diff.Actual != evidence("json", []byte(`{"errorCode":-32002}`)) {
				t.Fatalf("reply evidence: %+v", diff)
			}
		}
	}
}
