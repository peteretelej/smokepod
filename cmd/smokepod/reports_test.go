package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/peteretelej/smokepod/pkg/smokepod"
)

func TestCLI_Reports(t *testing.T) {
	exe := buildCheckCLI(t, ".", "")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	suite := filepath.Join("..", "..", "examples", "check")
	expected := filepath.Join(dir, "expected.json")
	path := filepath.Join(dir, "report, with spaces.json")
	run := func(code int, args ...string) smokepod.ReportSet {
		t.Helper()
		args = append([]string{"reports", "--suite", suite, "--expected", expected}, args...)
		out := runCheckCLI(t, exe, code, append(args, "--json")...)
		var set smokepod.ReportSet
		if err := json.Unmarshal([]byte(out), &set); err != nil || set.Version != 1 || set.Passed() != (code == 0) || (len(set.Errors) != 0) != (code >= 2) {
			t.Fatalf("%v, %s", err, out)
		}
		return set
	}
	for code, behavior := range []string{"", "truncate"} {
		target := buildCheckCLI(t, "../../pkg/smokepod/testdata/check", behavior)
		out := runCheckCLI(t, exe, code, "check", "--suite", suite, "--target", target, "--json")
		var r smokepod.Report
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatal(err)
		}
		exp := fmt.Sprintf(`{"version":1,"runs":[{"os":%q,"arch":%q,"sha256":%q}]}`, r.OS, r.Arch, r.Target.SHA256)
		if err := os.WriteFile(expected, []byte(exp), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(out), 0600); err != nil {
			t.Fatal(err)
		}
		if s := run(code, "--report", path); len(s.Reports) != 1 || s.Reports[0].Results[0].Status != r.Results[0].Status {
			t.Fatal(s)
		}
	}
	run(2)
	run(2, "--unknown")
	run(2, "--report", path, "--expected", expected)
	run(3, "--report", path, "--report", path)
	run(3, "--report", filepath.Join(dir, "missing"))
	if err := os.WriteFile(path, []byte(`{"version":`), 0600); err != nil {
		t.Fatal(err)
	}
	if s := run(3, "--report", path); !strings.Contains(strings.Join(s.Errors, " "), "report") {
		t.Fatal(s)
	}
}

func TestCLI_ReportsIntegrity(t *testing.T) {
	exe := buildCheckCLI(t, ".", "")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	suite := filepath.Join(dir, "suite.json")
	expected := filepath.Join(dir, "expected.json")
	path := filepath.Join(dir, "report.json")
	write := func(t *testing.T, name, data string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(t *testing.T, target, cases string, code int) smokepod.Report {
		t.Helper()
		write(t, suite, `{"version":1,"cases":[`+cases+`]}`)
		r := machineCheck(t, exe, code, "check", "--suite", suite, "--target", target, "--json")
		write(t, expected, fmt.Sprintf(`{"version":1,"runs":[{"os":%q,"arch":%q,"sha256":%q}]}`, r.OS, r.Arch, r.Target.SHA256))
		return r
	}
	collect := func(t *testing.T, r smokepod.Report, code int) smokepod.ReportSet {
		t.Helper()
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		write(t, path, string(data))
		out := runCheckCLI(t, exe, code, "reports", "--suite", suite, "--expected", expected, "--report", path, "--json")
		var set smokepod.ReportSet
		if err := json.Unmarshal([]byte(out), &set); err != nil || len(set.Reports) != 1 || len(set.Reports[0].Results) != len(r.Results) || (len(set.Errors) != 0) != (code == 3) {
			t.Fatalf("lost report: %v, %s", err, out)
		}
		return set
	}
	t.Run("reused launch", func(t *testing.T) {
		target := buildCheckCLI(t, "../../pkg/smokepod/testdata/check", "")
		r := check(t, target, `{"id":"first","args":[]},{"id":"second","args":[]}`, 0)
		collect(t, r, 0)
		r.Results[1].Launch = r.Results[0].Launch
		collect(t, r, 3)
	})
	peer := buildCheckCLI(t, "../../pkg/smokepod/testdata/mcp", "")
	t.Run("missing response value", func(t *testing.T) {
		r := check(t, peer, `{"id":"assert","input":{"mode":"pressure"},"steps":[
			{"call":"echo","arguments":{},"expect":{"values":{"/content/0/text":"ok"}}}]}`, 1)
		collect(t, r, 1)
		r.Results[0].Status = "pass"
		r.Results[0].Differences = []smokepod.Difference{}
		collect(t, r, 3)
	})
	t.Run("invalid ID", func(t *testing.T) {
		r := check(t, peer, `{"id":"argument","input":{"mode":"pressure"},"steps":[
			{"call":"echo","arguments":{},"expect":{}}]}`, 0)
		r.Results[0].ID += "\nextra line from invalid ID\x1b[0m"
		if set := collect(t, r, 3); set.Reports[0].Results[0].ID != r.Results[0].ID {
			t.Fatal("lost original ID")
		}
		out := runCheckCLI(t, exe, 3, "reports", "--suite", suite, "--expected", expected, "--report", path)
		if !strings.HasPrefix(out, "collection error ") || strings.ContainsAny(strings.TrimSpace(out), "\r\n\x1b") {
			t.Fatalf("unsafe diagnostic %q", out)
		}
	})
	t.Run("protocol error", func(t *testing.T) {
		r := check(t, peer, `{"id":"rpc","input":{"mode":"rpc","report":""},"steps":[
			{"call":"echo","arguments":{},"expect":{"errorCode":-1}}]}`, 1)
		collect(t, r, 1)
		x := &r.Results[0].MCP.Launches[0].Exchanges[3]
		if x.Reply.Bytes > 128 || x.ErrorCode == nil || *x.ErrorCode != -32002 {
			t.Fatal("need a complete protocol error")
		}
		d := &r.Results[0].Differences[0]
		actual := d.Actual
		d.Actual = smokepod.Evidence{Kind: "missing"}
		collect(t, r, 3)
		d.Actual = actual
		x.Reply = r.Results[0].MCP.Launches[0].Initialized
		collect(t, r, 3)
	})
	t.Run("checkpoint", func(t *testing.T) {
		const session = `{"id":"session","input":{"report":""},"steps":[
			{"call":"echo","arguments":{},"expect":{"files":{"report":""}}},
			{"call":"echo","arguments":{},"expect":{}}]}`
		r := check(t, peer, session, 0)
		collect(t, r, 0)
		result := &r.Results[0]
		files := result.MCP.Steps[0].Files
		want := files["report"]
		files["report"] = smokepod.Evidence{Kind: "absent"}
		result.Status = "fail"
		result.Differences = []smokepod.Difference{{Field: "steps/1/files/report", Expected: want, Actual: files["report"]}}
		collect(t, r, 3)
		stopped := check(t, peer, strings.Replace(session, `"input":{"report":""}`, `"input":{"report":"kept"}`, 1), 1)
		if stopped.Results[0].MCP.Unrun != 1 || stopped.Results[0].Files["report"].Bytes != 4 {
			t.Fatal("missing stopped step or final files")
		}
		collect(t, stopped, 1)
	})
	t.Run("checkpoint and final file order", func(t *testing.T) {
		const session = `{"id":"both","input":{"report":"kept"},"expect":{"files":{"report":"changed"}},"steps":[
			{"call":"echo","arguments":{},"expect":{"files":{"report":"other"}}},
			{"call":"echo","arguments":{},"expect":{}}]}`
		r := check(t, peer, session, 1)
		if len(r.Results[0].Differences) != 2 {
			t.Fatal(r.Results[0].Differences)
		}
		for range 2 {
			x := exactRun{set: collect(t, r, 1)}
			for _, out := range []string{renderReports(x.set), x.shortSummary(1)} {
				if !strings.Contains(out, "step 1 of 2 · echo · 1 unrun") {
					t.Fatal(out)
				}
			}
			slices.Reverse(r.Results[0].Differences)
		}
		fileOnly := check(t, peer, strings.Replace(session, `"other"`, `"kept"`, 1), 1)
		if out := renderReports(collect(t, fileOnly, 1)); !strings.Contains(out, "files/report") || strings.Contains(out, "step ") {
			t.Fatal(out)
		}
	})
	t.Run("mixed configuration and cleanup summary status", func(t *testing.T) {
		target := buildCheckCLI(t, "../../pkg/smokepod/testdata/check", "")
		r := check(t, target, `{"id":"ok","args":[]}`, 0)
		r.Results = []smokepod.CheckResult{}
		r.Errors = []smokepod.ReportError{
			{Stage: "configuration", Message: "arguments exceed the native command limit"},
			{Stage: "cleanup", Message: "workspace cleanup timeout"},
		}
		if configurationOnly(r.Errors) {
			t.Fatal("mixed configuration and cleanup errors classified as configuration-only")
		}
		if !configurationOnly(r.Errors[:1]) {
			t.Fatal("pure configuration error not classified as configuration-only")
		}
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		write(t, path, string(data))
		runCheckCLI(t, exe, 3, "action-summary", path, suite, target, "2")
		out := runCheckCLI(t, exe, 0, "action-summary", path, suite, target, "3")
		if !strings.Contains(out, "configuration error") || !strings.Contains(out, "cleanup error") {
			t.Fatalf("missing mixed diagnostics in summary: %s", out)
		}
	})
}
