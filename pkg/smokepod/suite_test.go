package smokepod

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"
)

func suiteTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func suiteWrite(t *testing.T, dir, name, data string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSuiteCorpus(t *testing.T) {
	data, err := os.ReadFile("testdata/suite-corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	var groups map[string]map[string]jsontext.Value
	if err := json.Unmarshal(data, &groups); err != nil {
		t.Fatal(err)
	}
	for _, group := range []string{"valid", "invalid", "runtime"} {
		if len(groups[group]) == 0 {
			t.Fatalf("missing %s corpus", group)
		}
		for name, doc := range groups[group] {
			t.Run(group+"/"+name, func(t *testing.T) {
				dir := suiteTemp(t)
				suiteWrite(t, dir, "data", "\x00\xff\n")
				suiteWrite(t, dir, "suite.json", string(doc))
				_, err := ResolveSuite(dir, "linux", "")
				if (err == nil) != (group == "valid") {
					t.Fatalf("ResolveSuite returned %v for %s", err, doc)
				}
			})
		}
	}
}

func TestSuiteStrictJSON(t *testing.T) {
	const prefix = `{"version":1,"cases":[{"id":"x","args":[],`
	const suffix = `}]}`
	for name, bad := range map[string]string{
		"invalid UTF8":                 "\"stdin\":\"\xff\"",
		"lone high surrogate":          `"stdin":"\ud800"`,
		"lone low surrogate":           `"stdin":"\udfff"`,
		"malformed escape":             `"stdin":"\x41"`,
		"duplicate escaped case field": `"\u0069d":"y"`,
		"duplicate nested escaped key": `"expect":{"files":{"a":"","\u0061":""}}`,
		"duplicate reference field":    `"stdin":{"file":"data","file":"data"}`,
		"duplicate expectation":        `"expect":{"exit":0,"exit":1}`,
		"trailing JSON":                `"stdin":""}]} {"version":1,"cases":[{"args":[],"id":"x"`,
		"null exit":                    `"expect":{"exit":null}`,
		"exponent exit":                `"expect":{"exit":1e1}`,
		"null disabled":                `"disabled":null`,
		"null platforms":               `"platforms":null`,
		"null file":                    `"expect":{"files":{"a":null}}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := suiteTemp(t)
			suiteWrite(t, dir, "data", "")
			suiteWrite(t, dir, "suite.json", prefix+bad+suffix)
			_, err := ResolveSuite(dir, "linux", "")
			if err == nil || !strings.Contains(err.Error(), "suite") || len(err.Error()) > 1200 {
				t.Fatalf("expected bounded suite error, got %v", err)
			}
		})
	}
	unknown := `"start` + strings.Repeat("a", 4096) + `end":true`
	duplicate := `"start` + strings.Repeat("猫", 4096) + `end":true`
	for kind, bad := range map[string]string{"unknown": unknown, "duplicate": duplicate + "," + duplicate} {
		t.Run(kind+" oversized field", func(t *testing.T) {
			dir := suiteTemp(t)
			suiteWrite(t, dir, "suite.json", prefix+bad+suffix)
			_, err := ResolveSuite(dir, "linux", "")
			if err == nil || len(err.Error()) > 1200 || !utf8.ValidString(err.Error()) {
				t.Fatalf("expected bounded error, got %v", err)
			}
			for _, want := range []string{"suite.json", "/cases/0", kind, "start", "end"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("missing %q in %v", want, err)
				}
			}
		})
	}
}

func TestSuiteExactBytes(t *testing.T) {
	dir := suiteTemp(t)
	const binary = "\x00\xff\r\n"
	suiteWrite(t, dir, "assets/bytes", binary)
	path := suiteWrite(t, dir, "custom.json", `{"version":1,"cases":[
		{"id":"defaults","args":[]},
		{"id":"check","args":["","  hello  ","*.log","$x","a\nb","猫"],"stdin":{"file":"assets/bytes"},
		 "input":{"preserve":{"file":"assets/bytes"},"rewrite":"a","delete":"b"},
		 "expect":{"exit":1,"stdout":{"file":"assets/bytes"},"stderr":"猫\r\n",
		 "files":{"rewrite":"\u0000","delete":{"absent":true},"empty":""}}}]}`)
	plan, err := resolveSuite(path, "darwin", "")
	if err != nil {
		t.Fatal(err)
	}
	a, b := plan.Cases[0], plan.Cases[1]
	if a.Exit != 0 || len(a.Stdin)+len(a.Stdout)+len(a.Stderr)+len(a.Files)+len(a.Input) != 0 {
		t.Fatalf("defaults = %+v", a)
	}
	if !slices.Equal(b.Args, []string{"", "  hello  ", "*.log", "$x", "a\nb", "猫"}) || b.Exit != 1 ||
		string(b.Stdin) != binary || string(b.Stdout) != binary || string(b.Stderr) != "猫\r\n" {
		t.Fatalf("literal case = %+v", b)
	}
	suiteWrite(t, dir, "assets/bytes", "changed")
	if string(b.Input["preserve"]) != binary || string(b.Expected["preserve"]) != binary ||
		string(b.Input["rewrite"]) != "a" || string(b.Expected["rewrite"]) != "\x00" {
		t.Fatalf("expected bytes = %q", b.Expected)
	}
	if empty, ok := b.Expected["empty"]; !ok || len(empty) != 0 {
		t.Fatal("missing empty file")
	}
	if _, ok := b.Expected["delete"]; ok || !b.Files["delete"].Absent {
		t.Fatal("deletion treated as bytes")
	}
}

func TestSuiteIdentity(t *testing.T) {
	const doc = `{"version":1,"cases":[{"id":"only","variant":"a","args":["a","bc"],"input":{"b":{"file":"input"},"a":""},"expect":{"stdout":{"file":"want"}}}]}`
	resolve := func(dir, doc, platform, id string) Inventory {
		t.Helper()
		path := suiteWrite(t, dir, "suite.json", doc)
		inv, err := ResolveSuite(path, platform, id)
		if err != nil {
			t.Fatal(err)
		}
		return inv
	}
	dir, other := suiteTemp(t), suiteTemp(t)
	for _, d := range []string{dir, other} {
		suiteWrite(t, d, "input", "original\n")
		suiteWrite(t, d, "want", "value\n")
	}
	full := resolve(dir, doc, "linux", "")
	if len(full.PlanDigest) != 64 || len(full.SuiteDigest) != 64 || len(full.References) != 2 {
		t.Fatalf("incomplete identity: %+v", full)
	}
	t.Run("relocation", func(t *testing.T) {
		if !reflect.DeepEqual(full, resolve(other, doc, "linux", "")) {
			t.Fatal("absolute paths affect identity")
		}
	})
	t.Run("one case filtered vs full", func(t *testing.T) {
		filter := resolve(dir, doc, "linux", "only")
		if full.SuiteDigest != filter.SuiteDigest || full.PlanDigest == filter.PlanDigest {
			t.Fatal("selector not bound")
		}
	})
	if full.PlanDigest == resolve(dir, doc, "darwin", "").PlanDigest {
		t.Fatal("platform not bound")
	}
	for _, change := range [][2]string{
		{`"a","bc"`, `"ab","c"`}, {`"variant":"a"`, `"variant":"b"`},
		{`"a":""`, `"other":""`}, {`"stdout":`, `"files":{"a":""},"stdout":`},
		{`"stdout":`, `"files":{"a":{"absent":true}},"stdout":`},
		{`"stdout":`, `"exit":1,"stdout":`},
	} {
		changed := strings.Replace(doc, change[0], change[1], 1)
		if full.PlanDigest == resolve(dir, changed, "linux", "").PlanDigest {
			t.Errorf("plan missed %s", changed)
		}
	}
	equivalent := strings.Replace(doc, `"b":{"file":"input"},"a":""`, `"a":"","b":{"file":"input"}`, 1)
	equivalent = strings.Replace(equivalent, `"stdout":`, `"exit":0,"stderr":"","stdout":`, 1)
	if got := resolve(dir, equivalent, "linux", ""); full.PlanDigest != got.PlanDigest || full.SuiteDigest == got.SuiteDigest {
		t.Fatal("document bytes and normalized plan conflated")
	}
	for _, name := range []string{"input", "want"} {
		t.Run("changed "+name, func(t *testing.T) {
			suiteWrite(t, dir, "input", "original\n")
			values := map[string]bool{}
			for _, suffix := range []string{"\r\n", "\n", ""} {
				suiteWrite(t, dir, name, "bytes"+suffix)
				got := resolve(dir, doc, "linux", "")
				if values[got.PlanDigest] || full.PlanDigest == got.PlanDigest || got.SuiteDigest != full.SuiteDigest ||
					got.References[name] == full.References[name] {
					t.Fatalf("reference change missed: %+v", got)
				}
				values[got.PlanDigest] = true
			}
		})
	}
	if !reflect.DeepEqual(full, resolve(other, doc, "linux", "")) {
		t.Fatal("earlier runs changed identity")
	}
}

func TestSuiteUnsafePaths(t *testing.T) {
	dir := suiteTemp(t)
	for _, path := range []string{"", ".", "..", "a/../b", "./a", "a/.", "a//b", "a/", "/a", "C:x", "C:/x",
		"//host/share", "a\\b", "a\nb", "a\x7f", "nul", "PRN.txt", "aux .txt", "COM1", "LPT9.dat", "CONOUT$",
		"a:b", "a ", "a.", "x*", "x?", "x|", "x<", "x>", "x\"", "LONGNA~1", "é", "e\u0301",
		strings.Repeat("x/", 32) + "b", strings.Repeat("a", 256)} {
		quoted, err := json.Marshal(path)
		if err != nil {
			t.Fatal(err)
		}
		doc := fmt.Sprintf(`{"version":1,"cases":[{"id":"x","args":[],"input":{%s:""}}]}`, quoted)
		suiteWrite(t, dir, "suite.json", doc)
		if _, err := ResolveSuite(dir, "linux", ""); err == nil {
			t.Errorf("accepted %q", path)
		}
	}
	for _, fragment := range []string{
		`"input":{"foo/a":"","Foo/b":""}`,
		`"input":{"foo":"","foo/a":""}`,
		`"input":{"foo/a":""},"expect":{"files":{"foo":""}}`,
		`"stdin":{"file":"foo"},"expect":{"stdout":{"file":"Foo"}}`,
	} {
		suiteWrite(t, dir, "foo", "")
		suiteWrite(t, dir, "Foo", "")
		suiteWrite(t, dir, "suite.json", `{"version":1,"cases":[{"id":"x","args":[],`+fragment+`}]}`)
		if _, err := ResolveSuite(dir, "linux", ""); err == nil || !strings.Contains(err.Error(), "conflict") {
			t.Errorf("expected conflict from %s, got %v", fragment, err)
		}
	}
}

func TestSuiteExplicitPath(t *testing.T) {
	dir := suiteTemp(t)
	suiteWrite(t, dir, "suite.json", `{"version":1,"cases":[{"id":"x","args":[]}]}`)
	child := filepath.Join(dir, "child")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(child)
	for _, path := range []string{"../suite.json", "./..", dir + "/./suite.json"} {
		if _, err := ResolveSuite(path, "linux", ""); err != nil {
			t.Errorf("resolving %q: %v", path, err)
		}
	}
	for _, path := range []string{"../missing/../suite.json", filepath.FromSlash(dir + "/missing/./../suite.json")} {
		if _, err := ResolveSuite(path, "linux", ""); err == nil {
			t.Errorf("accepted path through a missing directory: %q", path)
		}
	}
}

func TestSuiteUnsafeReferences(t *testing.T) {
	dir := suiteTemp(t)
	file := suiteWrite(t, dir, "nested/data", "hello")
	bad := func(t *testing.T, path, ref string) {
		t.Helper()
		suiteWrite(t, dir, "suite.json", fmt.Sprintf(`{"version":1,"cases":[{"id":"x","args":[],"stdin":{"file":%q}}]}`, ref))
		if _, err := ResolveSuite(path, "linux", ""); err == nil {
			t.Fatalf("accepted path %q with reference %q", path, ref)
		}
	}
	bad(t, dir, "nested")
	bad(t, dir, "../data")
	bad(t, dir, "nul")
	bad(t, dir, "nested\\data")
	t.Run("links", func(t *testing.T) {
		link := func(target, name string) {
			t.Helper()
			if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
		}
		link(filepath.Join("nested", "data"), "leaf")
		link("nested", "parent")
		outside := suiteTemp(t)
		suiteWrite(t, outside, "data", "unrelated")
		link(outside, "outside")
		link("suite.json", "alias.json")
		link(dir, "root")
		bad(t, dir, "leaf")
		bad(t, dir, "parent/data")
		bad(t, dir, "outside/"+filepath.Base(file))
		bad(t, filepath.Join(dir, "alias.json"), "nested/data")
		bad(t, filepath.Join(dir, "root"), "nested/data")
		bad(t, filepath.Join(dir, "root", "suite.json"), "nested/data")
		bad(t, dir+"/outside/../suite.json", "nested/data")
	})
	t.Run("hard link", func(t *testing.T) {
		if err := os.Link(file, filepath.Join(dir, "alias")); err != nil {
			t.Skipf("hard links unavailable: %v", err)
		}
		bad(t, dir, "alias")
	})
}

func TestSuiteErrors(t *testing.T) {
	dir := suiteTemp(t)
	for _, bad := range []string{`"expect":{"files":{"out":{"file":"missing"}}}`, `"expect":{"stdour":"typo"}`} {
		suiteWrite(t, dir, "suite.json", `{"version":1,"cases":[{"id":"demo","args":[],`+bad+`}]}`)
		_, err := ResolveSuite(dir, "linux", "")
		if err == nil || !strings.Contains(err.Error(), "cases") || !strings.Contains(err.Error(), "expect") ||
			!strings.Contains(err.Error(), "0") || !strings.Contains(err.Error(), "stdour") &&
			(!strings.Contains(err.Error(), "out") || !strings.Contains(err.Error(), "missing")) {
			t.Fatalf("missing location for %s: %v", bad, err)
		}
	}
	long := strings.Repeat(strings.Repeat("a", 200)+"/", 4)
	for field, fragment := range map[string]string{
		"input":        `"input":{"workspace/` + long + `out":{"file":"missing"}}`,
		"expect.files": `"expect":{"files":{"workspace/` + long + `out":{"file":"missing/` + long + `wanted"}}}`,
	} {
		suiteWrite(t, dir, "suite.json", `{"version":1,"cases":[{"id":"demo","args":[],`+fragment+`}]}`)
		_, err := ResolveSuite(dir, "linux", "")
		if err == nil || len(err.Error()) > 1200 {
			t.Fatalf("expected bounded error, got %v", err)
		}
		for _, want := range []string{"cases[0]", "demo", field, "workspace/", "/out", "file", "missing", syscall.ENOENT.Error()} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("missing %q in %v", want, err)
			}
		}
		if field == "expect.files" && !strings.Contains(err.Error(), "/wanted") {
			t.Errorf("missing reference filename in %v", err)
		}
	}
}

func TestSuiteLegacy(t *testing.T) {
	dir := suiteTemp(t)
	for name, body := range map[string]string{
		"old.test": "$ hello\n", "smoke.yaml": "name: smoke\n", "fixture.json": `{"source":"x","sections":{}}`,
		"manifest.json": `{"tests":{},"fixtures":{}}`,
	} {
		path := suiteWrite(t, dir, name, body)
		for _, p := range []string{path, dir} {
			if _, err := ResolveSuite(p, "linux", ""); err == nil || !strings.Contains(err.Error(), "pin") || !strings.Contains(err.Error(), "port") {
				t.Fatalf("legacy guidance missing for %s: %v", p, err)
			}
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != body {
			t.Fatal("legacy file changed")
		}
	}
}

func TestSuiteLimits(t *testing.T) {
	dir := suiteTemp(t)
	for limit, doc := range map[string]string{
		"byte limit": strings.Repeat(" ", maxSuiteBytes+1),
		"cases":      `{"version":1,"cases":[` + strings.Repeat(`{},`, maxSuiteCases) + `{}]}`,
		"nesting":    strings.Repeat("[", maxSuiteDepth+1) + strings.Repeat("]", maxSuiteDepth+1),
		"token":      `{"version":1,"cases":[{"id":"x","args":[` + strings.Repeat(`"",`, maxSuiteTokens) + `""]}]}`,
	} {
		suiteWrite(t, dir, "suite.json", doc)
		if _, err := ResolveSuite(dir, "linux", ""); err == nil || !strings.Contains(err.Error(), limit) {
			t.Errorf("expected %s error, got %v", limit, err)
		}
	}
	file := suiteWrite(t, dir, "data", "")
	suiteWrite(t, dir, "suite.json", `{"version":1,"cases":[{"id":"x","args":[],"stdin":{"file":"data"},"input":{"a":{"file":"data"},"b":{"file":"data"},"c":{"file":"data"},"d":{"file":"data"}}}]}`)
	for _, size := range []int64{maxReferenceBytes + 1, maxReferenceBytes} {
		if err := os.Truncate(file, size); err != nil {
			t.Fatal(err)
		}
		if _, err := ResolveSuite(dir, "linux", ""); err == nil || !strings.Contains(err.Error(), "byte limit") {
			t.Errorf("expected limit for %d, got %v", size, err)
		}
	}
	if err := os.Truncate(file, 0); err != nil {
		t.Fatal(err)
	}
	s, err := resolveSuite(dir, "linux", "")
	if err != nil || !bytes.Equal(s.Cases[0].Stdin, []byte{}) {
		t.Fatalf("empty ref: %v", err)
	}
}
