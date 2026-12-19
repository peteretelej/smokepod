package smokepod

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func reportJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestReportsCaseSources(t *testing.T) {
	dir := suiteTemp(t)
	data := strings.ReplaceAll(`{"version":1,"cases":[
		{"id":"off","disabled":true,"args":[]},
		{"id":"win","platforms":["windows"],"args":[]},
		{"args":["two words","[]|]*|*.rs","\n"],
		 "i\u0064":
		    "a\u002eb"},
		{"steps":[{"call":"echo","arguments":{"id":"nested"},"expect":{}}],
		 "id":"id"}
	]}`, "\n", "\r\n")
	path := suiteWrite(t, dir, "suite.json", data)
	custom := suiteWrite(t, dir, "custom.json", data)
	inv, err := ResolveSuite(dir, "linux", "")
	if err != nil {
		t.Fatal(err)
	}
	r := Report{Version: 1, OS: "linux", Inventory: inv}
	for suite, want := range map[string]string{dir: path, path: path, custom: custom} {
		got := r.CaseSources(suite)
		cli, mcp := got["a.b"], got["id"]
		if len(got) != 2 || cli.Path != want || cli.Line != 5 || !slices.Equal(cli.Args, []string{"two words", "[]|]*|*.rs", "\n"}) ||
			mcp.Path != want || mcp.Line != 8 || mcp.Args != nil {
			t.Fatalf("sources for %s: %#v", suite, got)
		}
	}
	r.Inventory, err = ResolveSuite(dir, "linux", "id")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.CaseSources(dir); len(got) != 1 || got["id"].Line != 8 {
		t.Fatalf("filtered sources: %#v", got)
	}
	r.Errors = []ReportError{{Stage: "run"}}
	if got := r.CaseSources(dir); got != nil {
		t.Fatalf("sources for error report: %#v", got)
	}
	r.Errors = nil
	suiteWrite(t, dir, "suite.json", "\n"+data)
	if got := r.CaseSources(dir); got != nil {
		t.Fatalf("sources for changed suite: %#v", got)
	}
	if got := r.CaseSources(filepath.Join(dir, "missing")); got != nil {
		t.Fatalf("sources for missing suite: %#v", got)
	}
}

func TestReports(t *testing.T) {
	target := checkTarget(t, "")
	dir := checkSuite(t, `{"id":"shared","args":[],"input":{"a":{"file":"input"}}},{"id":"win","variant":"native","platforms":["windows"],"args":[],"expect":{"exit":1}}`)
	suiteWrite(t, dir, "input", "a\r\n")
	store := suiteTemp(t)
	// Exercise foreign selections with the real runner and a platform-specific
	// plan. Only native CI supplies actual foreign execution.
	platform := func(name, filter string) Report {
		s, err := resolveSuite(dir, name, filter)
		if err != nil {
			t.Fatal(err)
		}
		simulated := newReport()
		simulated.OS = name
		simulated.Inventory = s.Inventory
		sep := "/"
		root := "/tmp"
		if name == "windows" {
			sep, root = "\\", "C:\\temp"
		}
		for _, c := range s.Cases {
			native := c
			native.Platform = newReport().OS
			inv := s.Inventory
			inv.Cases = []SelectedCase{native.SelectedCase}
			r, _, err := executeChecks(t.Context(), &resolvedSuite{Inventory: inv, Cases: []resolvedCase{native}}, target)
			if err != nil {
				t.Fatalf("execution: %v", err)
			}
			simulated.Target = TargetIdentity{root + sep + "app.exe", r.Target.SHA256}
			result := r.Results[0]
			result.Platform = name
			result.Launch.Path = strings.Join([]string{root, "smokepod-" + c.ID, "bin", "app.exe"}, sep)
			simulated.Results = append(simulated.Results, result)
		}
		return simulated
	}
	linux, windows := platform("linux", ""), platform("windows", "")
	linuxJSON := reportJSON(t, linux)
	first := suiteWrite(t, store, "linux.json", linuxJSON)
	second := suiteWrite(t, store, "windows.json", reportJSON(t, windows))
	request := func(r Report) string {
		return reportJSON(t, expectedRun{r.OS, r.Arch, r.Target.SHA256, ""})
	}
	single := `{"version":1,"runs":[` + request(linux) + `]}`
	mixed := `{"version":1,"runs":[` + request(linux) + "," + request(windows) + `]}`
	validate := func(expected string, paths ...string) (ReportSet, error) {
		return ValidateReports(ReportOptions{dir, suiteWrite(t, store, "expected.json", expected), paths})
	}
	if s, err := validate(single, first); err != nil || !s.Passed() || len(s.Reports) != 1 {
		t.Fatal(s, err)
	}
	if s, err := validate(mixed, second, first); err != nil || s.Passed() || s.Reports[0].Results[1].Status != "fail" || s.Reports[0].Results[1].Variant != "native" {
		t.Fatal(s, err)
	}
	t.Run("shared Windows workspace", func(t *testing.T) {
		launch := windows.Results[1].Launch
		saved := *launch
		defer func() { *launch = saved }()
		launch.PID = windows.Results[0].Launch.PID
		check := func() error {
			_, err := validate(mixed, first, suiteWrite(t, store, "changed.json", reportJSON(t, windows)))
			return err
		}
		if err := check(); err != nil {
			t.Fatal("PID reuse", err)
		}
		launch.Path = "c:/TEMP/smokepod-SHARED/bin/app.exe"
		if check() == nil {
			t.Fatal("accepted the same staged executable for two cases")
		}
	})
	t.Run("Windows case-only staged alias", func(t *testing.T) {
		singleWin := platform("windows", "shared")
		singleWin.Target.Path = `C:\TEMP\smokepod-shared\bin\app.exe`
		singleWin.Results[0].Launch.Path = `c:\temp\smokepod-shared\bin\app.exe`
		winReq := `{"version":1,"runs":[` + reportJSON(t, expectedRun{singleWin.OS, singleWin.Arch, singleWin.Target.SHA256, "shared"}) + `]}`
		if s, err := validate(winReq, suiteWrite(t, store, "win-alias.json", reportJSON(t, singleWin))); err == nil || s.Passed() {
			t.Fatalf("accepted Windows case-only staged alias: %v, %v", s, err)
		}
	})
	t.Run("Linux exit range", func(t *testing.T) {
		result := &linux.Results[0]
		saved := *result
		defer func() { *result = saved }()
		for _, code := range []int{1, 513} {
			result.Exit, result.Status = &code, "fail"
			result.Differences = []Difference{{"exit", Evidence{Kind: "exit", Preview: "0"}, Evidence{Kind: "exit", Preview: fmt.Sprint(code)}}}
			s, err := validate(single, suiteWrite(t, store, "exit.json", reportJSON(t, linux)))
			if (err != nil) != (code == 513) || s.Passed() || len(s.Reports) != 1 || *s.Reports[0].Results[0].Exit != code {
				t.Fatal(code, s, err)
			}
		}
	})
	filtered := platform("linux", "shared")
	exp := strings.Replace(single, `"os":`, `"case":"shared","os":`, 1)
	filterPath := suiteWrite(t, store, "one.json", reportJSON(t, filtered))
	if s, err := validate(exp, filterPath); err != nil || !s.Passed() {
		t.Fatal(s, err)
	}
	for _, bad := range []string{
		`{"version":1,"runs":[]}`,
		strings.Replace(single, "1,", "2,", 1),
		strings.Replace(single, linux.Arch, "amd65", 1),
		strings.Replace(single, `"os":`, `"os":"linux","os":`, 1),
		strings.Replace(single, `"os":`, `"extra":true,"os":`, 1),
		strings.Replace(exp, `"shared"`, `""`, 1),
		strings.Replace(exp, `"shared"`, `null`, 1),
		strings.Replace(exp, `"shared"`, `"win"`, 1),
		strings.Replace(mixed, `"windows"`, `"linux"`, 1),
		strings.Replace(single, linux.Target.SHA256, strings.Repeat("x", 64), 1),
	} {
		var usage *UsageError
		if s, err := validate(bad, first); !errors.As(err, &usage) || s.Passed() || len(s.Errors) == 0 {
			t.Fatalf("invalid request %s: %v, %v", bad, s, err)
		}
	}
	for _, paths := range [][]string{{first}, {first, first}, {first, second, first}, {filterPath, second}, {first, filepath.Join(store, "missing")}} {
		if s, err := validate(mixed, paths...); err == nil || s.Passed() || len(s.Errors) == 0 {
			t.Fatal(paths, s, err)
		}
	}
	for name, bad := range map[string]string{
		"truncated":           linuxJSON[:len(linuxJSON)-1],
		"duplicate":           `{"version":1,` + linuxJSON[1:],
		"unknown":             `{"other":1,` + linuxJSON[1:],
		"null":                strings.Replace(linuxJSON, `"exit":0`, `"exit":null`, 1),
		"missing required":    strings.Replace(linuxJSON, `"variant":"",`, "", 1),
		"wrong version":       strings.Replace(linuxJSON, `"version":1`, `"version":2`, 1),
		"wrong type":          strings.Replace(linuxJSON, `"exit":0`, `"exit":"0"`, 1),
		"arch":                strings.Replace(linuxJSON, linux.Arch, "other", 1),
		"wrong variant":       strings.ReplaceAll(linuxJSON, `"variant":""`, `"variant":"other"`),
		"wrong launch":        strings.Replace(linuxJSON, `"pid":`, `"pid":-`, 1),
		"missing launch":      strings.Replace(linuxJSON, `"launch"`, `"missing"`, 1),
		"bad digest":          strings.Replace(linuxJSON, digest(nil), strings.Repeat("x", 64), 1),
		"target":              strings.ReplaceAll(linuxJSON, linux.Target.SHA256, digest(nil)),
		"exit disagreement":   strings.Replace(linuxJSON, `"exit":0`, `"exit":1`, 1),
		"unknown grade":       strings.Replace(linuxJSON, `"pass"`, `"skip"`, 1),
		"empty work":          strings.Replace(linuxJSON, reportJSON(t, linux.Results), "[]", 1),
		"wrong launch digest": strings.Replace(linuxJSON, reportJSON(t, linux.Results[0].Launch), strings.Replace(reportJSON(t, linux.Results[0].Launch), linux.Target.SHA256, digest(nil), 1), 1),
		"wrong path":          strings.Replace(linuxJSON, "/bin/app.exe", "/bin/other.exe", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if s, err := validate(single, suiteWrite(t, store, "bad.json", bad)); err == nil || s.Passed() || len(s.Errors) == 0 {
				t.Fatalf("%s: accepted %s", name, bad)
			}
		})
	}
	t.Run("nested array bounds", func(t *testing.T) {
		for name, doc := range map[string]string{
			"launches":  `{"version":1,"os":"linux","arch":"amd64","results":[{"id":"c","variant":"","platform":"linux","mcp":{"launches":[` + strings.TrimSuffix(strings.Repeat("{},", maxSteps+1), ",") + `]}}]}`,
			"steps":     `{"version":1,"os":"linux","arch":"amd64","results":[{"id":"c","variant":"","platform":"linux","mcp":{"steps":[` + strings.TrimSuffix(strings.Repeat("{},", maxSteps+1), ",") + `]}}]}`,
			"exchanges": `{"version":1,"os":"linux","arch":"amd64","results":[{"id":"c","variant":"","platform":"linux","mcp":{"launches":[{"exchanges":[` + strings.TrimSuffix(strings.Repeat("{},", maxFrames+1), ",") + `]}]}}]}`,
			"tools":     `{"version":1,"os":"linux","arch":"amd64","results":[{"id":"c","variant":"","platform":"linux","mcp":{"launches":[{"tools":[` + strings.TrimSuffix(strings.Repeat(`"t",`, maxTools+1), ",") + `]}]}}]}`,
		} {
			t.Run(name, func(t *testing.T) {
				if _, err := validate(single, suiteWrite(t, store, "nested-"+name+".json", doc)); err == nil || !strings.Contains(err.Error(), "too many entries") {
					t.Fatalf("%s: expected preflight cardinality rejection, got %v", name, err)
				}
			})
		}
		// Large malformed launches array must be rejected in the token pass before typed decoding.
		huge := `{"version":1,"os":"linux","arch":"amd64","results":[{"id":"c","variant":"","platform":"linux","mcp":{"launches":[` + strings.TrimSuffix(strings.Repeat("{},", 100000), ",") + `]}}]} `
		if _, err := validate(single, suiteWrite(t, store, "nested-huge.json", huge)); err == nil || !strings.Contains(err.Error(), "too many entries") {
			t.Fatalf("huge launches: expected preflight cardinality rejection, got %v", err)
		}
	})
	large := suiteWrite(t, store, "large.json", linuxJSON)
	if err := os.Truncate(large, maxReportBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := validate(single, large); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatal(err)
	}
	windows.Results = windows.Results[:1]
	windows.issue("execution", fmt.Errorf("interrupted"), nil, &Observation{})
	if s, err := validate(mixed, first, suiteWrite(t, store, "partial.json", reportJSON(t, windows))); err == nil || len(s.Reports) != 2 || len(s.Reports[1].Results) != 1 || len(s.Reports[1].Errors) != 1 {
		t.Fatal(s, err)
	}
	suiteWrite(t, dir, "input", "a\n")
	if _, err := validate(single, first); err == nil {
		t.Fatal("altered fixture accepted")
	}
}

func TestReportsMCP(t *testing.T) {
	target := mcpTarget(t)
	for _, mismatch := range []bool{false, true} {
		step := fmt.Sprintf(`{"call":"echo","arguments":{},"expect":{"values":{"/restarted":%t}}}`, mismatch)
		dir := mcpFixture(t, "", step+`,{"restart":true},`+echoStep)
		r, err := Check(t.Context(), CheckOptions{Suite: dir, Target: target})
		if err != nil {
			t.Fatal(err)
		}
		store := suiteTemp(t)
		expected := suiteWrite(t, store, "expected.json", `{"version":1,"runs":[`+reportJSON(t, expectedRun{r.OS, r.Arch, r.Target.SHA256, ""})+`]}`)
		check := func() (ReportSet, error) {
			return ValidateReports(ReportOptions{dir, expected, []string{suiteWrite(t, store, "report.json", reportJSON(t, r))}})
		}
		if s, err := check(); err != nil || s.Passed() == mismatch {
			t.Fatal(s, err)
		}
		m := r.Results[0].MCP
		reject := func(name string) {
			t.Helper()
			if s, err := check(); err == nil || s.Passed() || len(s.Reports) != 1 || len(s.Reports[0].Results) != 1 {
				t.Errorf("%s: expected invalid evidence with retained result, got %v", name, err)
			}
		}
		if mismatch {
			if m.Unrun != 2 {
				t.Fatal(m)
			}
			d := &r.Results[0].Differences[0]
			d.Expected, d.Actual = d.Actual, d.Expected
			reject("reversed expectation")
			d.Expected, d.Actual = d.Actual, d.Expected
			d.Field = "steps/1/errorCode"
			reject("spurious protocol error")
			r.Results[0].Status = "pass"
			r.Results[0].Differences = nil
		} else {
			launch := m.Launches[0]
			list := &launch.Exchanges[1]
			call := &launch.Exchanges[3]
			if list.Request.Bytes > 128 || call.Reply.Bytes <= 128 {
				t.Fatal("need a complete list request and truncated call reply")
			}
			list.ID ^= 1
			reject("altered request ID")
			list.ID ^= 1
			list.Reply, launch.Initialized = launch.Initialized, list.Reply
			reject("notification as reply")
			list.Reply, launch.Initialized = launch.Initialized, list.Reply
			m.Launches = m.Launches[:1]
		}
		if s, err := check(); err == nil || s.Passed() {
			t.Fatal("incomplete session accepted")
		}
	}
}

func TestReportsMCPTruncatedCapture(t *testing.T) {
	steps := fmt.Sprintf(`
	{"call":"echo","arguments":{"text":%q,"exact":%q},"expect":{},
	 "capture":{"text":{"from":"/structuredContent/text"},"obj":{"from":"/structuredContent"},"exact":{"from":"/structuredContent/exact"}}},
	{"restart":true},
	{"call":"echo","arguments":{"a":1,"z":[{"ref":"text"},{"ref":"obj"},{"ref":"text"}]},"expect":{}},
	{"call":"echo","arguments":{"a":{"path":"report"},"b":{"ref":"exact"},"z":{"ref":"obj"}},"expect":{}},
	{"call":"echo","arguments":{"v":{"ref":"exact"}},"expect":{}}`,
		strings.Repeat("é", previewBytes/2), strings.Repeat("p", previewBytes-2))
	dir := mcpFixture(t, "", steps)
	r, err := Check(t.Context(), CheckOptions{Suite: dir, Target: mcpTarget(t)})
	if err != nil || !r.Passed() {
		t.Fatal(r, err)
	}
	suite, err := resolveSuite(dir, r.OS, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.validate(suite); err != nil {
		t.Fatal(err)
	}
	calls := r.Results[0].MCP.Launches[1].Exchanges[3:]
	reject := func(name string, request *Evidence, change func(*Evidence)) {
		t.Helper()
		saved := *request
		change(request)
		if r.validate(suite) == nil {
			t.Errorf("accepted changed %s", name)
		}
		*request = saved
	}
	reject("method", calls[0].Request, func(e *Evidence) {
		e.Preview = strings.Replace(e.Preview, "tools/call", "initialize", 1)
	})
	reject("literal", calls[0].Request, func(e *Evidence) {
		e.Preview = strings.Replace(e.Preview, `\"a\":1`, `\"a\":2`, 1)
	})
	reject("capture prefix", calls[0].Request, func(e *Evidence) {
		e.Preview = strings.Replace(e.Preview, `\u00e9`, `\u00e8`, 1)
	})
	reject("length", calls[0].Request, func(e *Evidence) { e.Bytes++ })
	reject("length after path", calls[1].Request, func(e *Evidence) { e.Bytes-- })
	reject("digest of reconstructible call", calls[2].Request, func(e *Evidence) { e.SHA256 = digest(nil) })
}

func TestReportsMCPExchanges(t *testing.T) {
	peer := mcpTarget(t)
	const steps = `
	{"call":"echo","arguments":{"v":1},"expect":{"values":{"/content":[]}},"capture":{"items":{"from":"/content"}}},
	{"restart":true},
	{"call":"echo","arguments":{"v":{"ref":"items"}},"expect":{}},
	{"call":"echo","arguments":{"v":{"path":"report"}},"expect":{}}`
	dir := mcpFixture(t, "pressure", steps)
	r, err := Check(t.Context(), CheckOptions{Suite: dir, Target: peer})
	if err != nil || !r.Passed() {
		t.Fatal(r, err)
	}
	suite, err := resolveSuite(dir, r.OS, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.validate(suite); err != nil {
		t.Fatal(err)
	}
	raw := reportJSON(t, r)
	test := func(name string, change func(*MCPSession), valid bool) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			var changed Report
			if err := json.Unmarshal([]byte(raw), &changed); err != nil {
				t.Fatal(err)
			}
			change(changed.Results[0].MCP)
			if err := changed.validate(suite); (err == nil) != valid {
				t.Fatalf("expected valid=%t, got %v", valid, err)
			}
		})
	}
	frame := func(format string, id int64) *Evidence {
		e := evidence("json", []byte(fmt.Sprintf(format, id)))
		return &e
	}
	test("truncated discovery page", func(m *MCPSession) {
		page := &m.Launches[0].Exchanges[1]
		page.Reply = frame(`{"jsonrpc":"2.0","id":%d,"result":{"tools":[{"name":"other","inputSchema":{"type":"object"},"description":"a tool on the first page"}],"nextCursor":"next"}}`, page.ID)
	}, true)
	test("initialized notification", func(m *MCPSession) {
		m.Launches[0].Initialized = m.Launches[0].Exchanges[1].Request
	}, false)
	test("initialize request", func(m *MCPSession) {
		m.Launches[0].Exchanges[0].Request.SHA256 = digest(nil)
	}, false)
	test("empty discovery", func(m *MCPSession) {
		l := &m.Launches[0]
		l.Exchanges = append(l.Exchanges[:2], l.Exchanges[3:]...)
		page := &l.Exchanges[1]
		page.Reply = frame(`{"jsonrpc":"2.0","id":%d,"result":{"tools":[]}}`, page.ID)
	}, false)
	test("changed last page", func(m *MCPSession) {
		page := &m.Launches[0].Exchanges[2]
		page.Reply = frame(`{"jsonrpc":"2.0","id":%d,"result":{"tools":[]}}`, page.ID)
	}, false)
	test("different cursor", func(m *MCPSession) {
		page := &m.Launches[0].Exchanges[2]
		page.Request = frame(`{"id":%d,"jsonrpc":"2.0","method":"tools/list","params":{"cursor":"other"}}`, page.ID)
	}, false)
	test("omitted cursor", func(m *MCPSession) {
		page := &m.Launches[0].Exchanges[1]
		page.Reply = frame(`{"jsonrpc":"2.0","id":%d,"result":{"tools":[]}}`, page.ID)
	}, false)
	test("literal argument", func(m *MCPSession) {
		x := &m.Launches[0].Exchanges[3]
		x.Request = frame(`{"id":%d,"jsonrpc":"2.0","method":"tools/call","params":{"arguments":{"v":2},"name":"echo"}}`, x.ID)
	}, false)
	test("different first reply", func(m *MCPSession) {
		x := &m.Launches[0].Exchanges[3]
		x.Reply = frame(`{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"text","text":"other"}]}}`, x.ID)
	}, false)
	test("changed capture", func(m *MCPSession) {
		m.Steps[0].Captures["items"] = evidence("json", []byte(`"[]"`))
	}, false)
	test("untyped substitution", func(m *MCPSession) {
		x := &m.Launches[1].Exchanges[3]
		x.Request = frame(`{"id":%d,"jsonrpc":"2.0","method":"tools/call","params":{"arguments":{"v":"[]"},"name":"echo"}}`, x.ID)
	}, false)
	test("other workspace", func(m *MCPSession) {
		for i := range m.Launches {
			m.Launches[i].Path = strings.Replace(m.Launches[i].Path, "smokepod-", "smokepod-other-", 1)
		}
	}, false)
	t.Run("capture from truncated reply", func(t *testing.T) {
		dir := mcpFixture(t, "", `
		{"call":"echo","arguments":{"n":9007199254740993},"expect":{},"capture":{"n":{"from":"/structuredContent/n"}}},
		{"call":"echo","arguments":{"v":{"ref":"n"}},"expect":{}}`)
		r, err := Check(t.Context(), CheckOptions{Suite: dir, Target: peer})
		if err != nil || !r.Passed() {
			t.Fatal(r, err)
		}
		suite, err := resolveSuite(dir, r.OS, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.validate(suite); err != nil {
			t.Fatal(err)
		}
		r.Results[0].MCP.Steps[0].Captures["n"] = evidence("json", []byte("9007199254740992"))
		if r.validate(suite) == nil {
			t.Fatal("accepted a request with a different numeric capture")
		}
	})
	t.Run("padded reply preview contradictions", func(t *testing.T) {
		dir := mcpFixture(t, "", `{"call":"echo","arguments":{},"expect":{"values":{"/content/0/text":"id=abc id=def"}}}`)
		r, err := Check(t.Context(), CheckOptions{Suite: dir, Target: peer})
		if err != nil || !r.Passed() {
			t.Fatal(r, err)
		}
		suite, err := resolveSuite(dir, r.OS, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.validate(suite); err != nil {
			t.Fatal(err)
		}
		base := reportJSON(t, r)
		for name, reply := range map[string]func(int64) string{
			"padded inside envelope": func(id int64) string {
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"content":[]}%s}`, id, strings.Repeat(" ", 160))
			},
			"padded after envelope": func(id int64) string {
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"content":[]}}%s`, id, strings.Repeat(" ", 160))
			},
			"wrong visible reply ID": func(id int64) string {
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"text","text":"%s"}]}}`, id+1, strings.Repeat("a", 160))
			},
			"visible toolError mismatch": func(id int64) string {
				return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"isError":true,"content":[]}%s}`, id, strings.Repeat(" ", 160))
			},
		} {
			t.Run(name, func(t *testing.T) {
				var tampered Report
				if err := json.Unmarshal([]byte(base), &tampered); err != nil {
					t.Fatal(err)
				}
				x := &tampered.Results[0].MCP.Launches[0].Exchanges[3]
				ev := evidence("json", []byte(reply(x.ID)))
				x.Reply = &ev
				if tampered.validate(suite) == nil {
					t.Fatalf("accepted tampered padded reply: %s", name)
				}
			})
		}
		// A valid truncated reply whose 128-byte cut splits a multibyte UTF-8 rune still validates.
		var utf8OK Report
		if err := json.Unmarshal([]byte(base), &utf8OK); err != nil {
			t.Fatal(err)
		}
		ux := &utf8OK.Results[0].MCP.Launches[0].Exchanges[3]
		prefix := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"text","text":"id=abc id=def"}],"pad":"`, ux.ID)
		padLen := previewBytes - len(prefix) - 1
		ev := evidence("json", []byte(prefix+strings.Repeat("a", padLen)+"é"+strings.Repeat("b", 40)+`"}}`))
		ux.Reply = &ev
		if err := utf8OK.validate(suite); err != nil {
			t.Fatalf("rejected truncated reply with split UTF-8 preview: %v", err)
		}
	})
	t.Run("impossible unused regex capture", func(t *testing.T) {
		dir := mcpFixture(t, "", `{"call":"echo","arguments":{"pad":"`+strings.Repeat("p", 160)+`"},"expect":{},"capture":{"id":{"from":"/content/0/text","match":"^id=([a-z]+)","group":1},"raw":{"from":"/structuredContent/pad"}}}`)
		r, err := Check(t.Context(), CheckOptions{Suite: dir, Target: peer})
		if err != nil || !r.Passed() {
			t.Fatal(r, err)
		}
		suite, err := resolveSuite(dir, r.OS, "")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.validate(suite); err != nil {
			t.Fatal(err)
		}
		if r.Results[0].MCP.Launches[0].Exchanges[3].Reply.Bytes <= previewBytes {
			t.Fatal("need truncated reply to exercise partial capture path")
		}
		base := reportJSON(t, r)
		for name, bad := range map[string]string{
			"boolean":          "false",
			"empty string":     `""`,
			"truncated object": `{"k":"` + strings.Repeat("x", 160) + `"}`,
		} {
			t.Run(name, func(t *testing.T) {
				var tampered Report
				if err := json.Unmarshal([]byte(base), &tampered); err != nil {
					t.Fatal(err)
				}
				tampered.Results[0].MCP.Steps[0].Captures["id"] = evidence("json", []byte(bad))
				if tampered.validate(suite) == nil {
					t.Fatalf("accepted impossible regex capture %s", name)
				}
			})
		}
		// Pointer-only capture still accepts non-string non-null values.
		var pointerOK Report
		if err := json.Unmarshal([]byte(base), &pointerOK); err != nil {
			t.Fatal(err)
		}
		pointerOK.Results[0].MCP.Steps[0].Captures["raw"] = evidence("json", []byte("false"))
		if err := pointerOK.validate(suite); err != nil {
			t.Fatalf("rejected valid pointer-only capture: %v", err)
		}
	})
	t.Run("MCP traffic totals", func(t *testing.T) {
		dir := mcpFixture(t, "", `{"call":"echo","arguments":{},"expect":{}}`)
		r, err := Check(t.Context(), CheckOptions{Suite: dir, Target: peer})
		if err != nil || !r.Passed() {
			t.Fatal(r, err)
		}
		suite, err := resolveSuite(dir, r.OS, "")
		if err != nil {
			t.Fatal(err)
		}
		base := reportJSON(t, r)
		// Boundary: pings + notifications + exchanges == maxFrames (256) vs 257.
		for _, total := range []int{maxFrames, maxFrames + 1} {
			var changed Report
			if err := json.Unmarshal([]byte(base), &changed); err != nil {
				t.Fatal(err)
			}
			l := &changed.Results[0].MCP.Launches[0]
			l.Notifications = total - l.Pings - len(l.Exchanges)
			err := changed.validate(suite)
			if (err == nil) != (total == maxFrames) {
				t.Fatalf("incoming total %d: got %v", total, err)
			}
		}
		// Stream byte total: nine 1 MiB replies in one launch exceed maxStreamBytes (8 MiB).
		nineSteps := strings.TrimSuffix(strings.Repeat(`{"call":"echo","arguments":{},"expect":{}},`, 9), ",")
		nineDir := mcpFixture(t, "", nineSteps)
		nineReport, err := Check(t.Context(), CheckOptions{Suite: nineDir, Target: peer})
		if err != nil || !nineReport.Passed() {
			t.Fatal(nineReport, err)
		}
		nineSuite, err := resolveSuite(nineDir, nineReport.OS, "")
		if err != nil {
			t.Fatal(err)
		}
		l := &nineReport.Results[0].MCP.Launches[0]
		for i := 3; i < len(l.Exchanges); i++ {
			ev := evidence("json", []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"text","text":"%s"}]}}`, l.Exchanges[i].ID, strings.Repeat("a", maxFrame-80))))
			l.Exchanges[i].Reply = &ev
		}
		if nineReport.validate(nineSuite) == nil {
			t.Fatal("accepted launch whose replies exceed maxStreamBytes")
		}
		// Run-wide observed budget: 9 launches * 7.5 MiB stderr exceeds maxObservedBytes (64 MiB).
		restartSteps := `{"call":"echo","arguments":{},"expect":{}}` + strings.Repeat(`,{"restart":true},{"call":"echo","arguments":{},"expect":{}}`, 8)
		restartDir := mcpFixture(t, "", restartSteps)
		restartReport, err := Check(t.Context(), CheckOptions{Suite: restartDir, Target: peer})
		if err != nil || !restartReport.Passed() {
			t.Fatal(restartReport, err)
		}
		restartSuite, err := resolveSuite(restartDir, restartReport.OS, "")
		if err != nil {
			t.Fatal(err)
		}
		bigStderr := Evidence{Kind: "bytes", Bytes: (7 << 20) + (512 << 10), SHA256: digest(nil), Preview: `"` + strings.Repeat("s", previewBytes) + `"...`}
		for i := range restartReport.Results[0].MCP.Launches {
			cp := bigStderr
			restartReport.Results[0].MCP.Launches[i].Stderr = &cp
		}
		if restartReport.validate(restartSuite) == nil {
			t.Fatal("accepted session whose combined observed bytes exceed maxObservedBytes")
		}
	})
}
