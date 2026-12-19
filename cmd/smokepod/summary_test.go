package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/peteretelej/smokepod/pkg/smokepod"
)

func TestCLI_CheckSummaryGroups(t *testing.T) {
	var r smokepod.Report
	r.OS, r.Arch = "linux", "amd64"
	for i, hash := range []string{"a", "b", "a", "c", "d", "e", "f", "g"} {
		id := fmt.Sprintf("test.%d", i)
		r.Cases = append(r.Cases, smokepod.SelectedCase{ID: id})
		r.Results = append(r.Results, smokepod.CheckResult{
			CaseKey: smokepod.CaseKey{ID: id, Variant: "plain"}, Status: "fail",
			Differences: []smokepod.Difference{{
				Field:    "stdout",
				Expected: smokepod.Evidence{Kind: "bytes", SHA256: "empty", Preview: "\"\""},
				Actual:   smokepod.Evidence{Kind: "bytes", Bytes: 170, SHA256: hash, Preview: "\"same prefix\"..."},
			}},
		})
	}
	v := newCheckView(r, smokepod.CheckOptions{})
	log := summaryLog([]checkView{v}, false, "job summary")
	if !strings.Contains(log, "8 failed") || !strings.Contains(log, "test.2 (plain)") ||
		!strings.Contains(log, "test.5") || strings.Contains(log, "test.6") ||
		strings.Contains(log, "same prefix") || strings.Count(log, "170 bytes") != 5 ||
		!strings.Contains(log, "2 more distinct differences") {
		t.Fatal(log)
	}
	body := v.markdown("")
	if strings.Count(body, "same prefix") != 7 || strings.Count(body, "fail test.") != 8 || strings.Index(body, "test.2") > strings.Index(body, "test.1") {
		t.Fatal(body)
	}
	r.Errors = []smokepod.ReportError{{Stage: "configuration"}, {Stage: "execution", Message: "timeout\n::error::unverified"}}
	failed := summaryLog([]checkView{newCheckView(r, smokepod.CheckOptions{})}, true, "job summary")
	if !strings.Contains(failed, "execution error") || strings.Contains(failed, "test.") || strings.Contains(failed, "unverified") {
		t.Fatal(failed)
	}
}

func TestCLI_CheckSummaryMatchingPreviews(t *testing.T) {
	var r smokepod.Report
	r.Cases = []smokepod.SelectedCase{{ID: "long"}}
	want := smokepod.Evidence{Kind: "bytes", Bytes: 156, Preview: `"same prefix"...`, SHA256: strings.Repeat("a", 64)}
	got := want
	got.SHA256 = strings.Repeat("b", 64)
	r.Results = []smokepod.CheckResult{{
		CaseKey: smokepod.CaseKey{ID: "long"}, Status: "fail",
		Differences: []smokepod.Difference{{Field: "stdout", Expected: want, Actual: got}},
	}}
	v := newCheckView(r, smokepod.CheckOptions{})
	if body := html.UnescapeString(v.markdown("")); !strings.Contains(body, "expected aaaaaaaaaaaa, observed bbbbbbbbbbbb") {
		t.Fatal(body)
	}
	if log := summaryLog([]checkView{v}, false, "job summary"); strings.Contains(log, "aaaaaaaaaaaa") || strings.Contains(log, "bbbbbbbbbbbb") || !strings.Contains(log, "Previews match") {
		t.Fatal(log)
	}
	got.SHA256 = want.SHA256[:63] + "b"
	r.Results[0].Differences[0].Actual = got
	v = newCheckView(r, smokepod.CheckOptions{})
	if body := v.markdown(""); !strings.Contains(body, want.SHA256) || !strings.Contains(body, got.SHA256) {
		t.Fatal(body)
	}
}

func TestCLI_CheckSummaryBounds(t *testing.T) {
	r := smokepod.Report{Inventory: smokepod.Inventory{Cases: []smokepod.SelectedCase{{ID: "--json"}}}}
	result := smokepod.CheckResult{CaseKey: smokepod.CaseKey{ID: "--json"}, Status: "fail"}
	for i := range 1024 {
		result.Differences = append(result.Differences, smokepod.Difference{
			Field:  fmt.Sprintf("steps/1/values/%d\n##[error]::error::\x1b%s", i, strings.Repeat("界", 500)),
			Actual: smokepod.Evidence{Kind: "missing"},
		})
	}
	r.Results = []smokepod.CheckResult{result}
	v := newCheckView(r, smokepod.CheckOptions{Suite: "smoke", Target: "./app"})
	body := v.markdown("run\nanother")
	if len(body) >= 1<<20 || !utf8.ValidString(body) || !strings.Contains(body, "more distinct differences") ||
		!strings.Contains(html.UnescapeString(body), "--case '--json'") || strings.Contains(body, "another") {
		t.Fatalf("unsafe or unbounded summary (%d bytes)", len(body))
	}
	log := summaryLog([]checkView{v}, true, "job summary")
	if strings.Contains(log, "::") || strings.Contains(log, "##[") || strings.ContainsRune(log, '\x1b') || !utf8.ValidString(log) ||
		!strings.Contains(log, "job summary") || len(log) > 65536 {
		t.Fatalf("unsafe or unbounded log (%d bytes)", len(log))
	}
}

func TestCLI_ReportsSummaryBudget(t *testing.T) {
	var r smokepod.Report
	r.OS, r.Arch = "linux", "amd64"
	for i := range 3 {
		id := fmt.Sprintf("case.%d", i)
		r.Cases = append(r.Cases, smokepod.SelectedCase{ID: id})
		r.Results = append(r.Results, smokepod.CheckResult{
			CaseKey: smokepod.CaseKey{ID: id}, Status: "fail",
			Differences: []smokepod.Difference{{Field: "stdout", Actual: smokepod.Evidence{Kind: "bytes", Bytes: i + 1, SHA256: id}}},
		})
	}
	r.Target.SHA256 = strings.Repeat("a", 64)
	second := r
	second.Target.SHA256 = strings.Repeat("b", 64)
	x := exactRun{set: smokepod.ReportSet{Version: 1, Reports: []smokepod.Report{r, second}}}
	log := x.shortSummary(1)
	if strings.Count(log, "stdout:") != 5 || !strings.Contains(log, "1 more distinct") ||
		!strings.Contains(log, "Report 1 · target aaaaaaaaaaaa") || !strings.Contains(log, "Report 2 · target bbbbbbbbbbbb") ||
		strings.Count(log, "3 failed") != 2 {
		t.Fatal(log)
	}
}

func TestCLI_CheckLongOutput(t *testing.T) {
	var r smokepod.Report
	sources := map[string]smokepod.CaseSource{}
	for i := range 80 {
		id := fmt.Sprintf("long.%d", i)
		sources[id] = smokepod.CaseSource{Path: "suite.json", Line: i + 1, Args: []string{strings.Repeat(":", 1024)}}
		r.Cases = append(r.Cases, smokepod.SelectedCase{ID: id})
		r.Results = append(r.Results, smokepod.CheckResult{
			CaseKey: smokepod.CaseKey{ID: id}, Status: "fail",
			Differences: []smokepod.Difference{{Field: "stdout", Actual: smokepod.Evidence{Kind: "bytes", SHA256: "abc", Preview: strings.Repeat("x", 128)}}},
		})
	}
	v := newCheckView(r, smokepod.CheckOptions{})
	v.sources = sources
	log := summaryLog([]checkView{v}, true, "job summary")
	if len(log) > 65536 || strings.Contains(log, "::") || !strings.Contains(log, "more cases in this group") || !strings.Contains(log, "stdout:") {
		t.Fatalf("expanded log (%d bytes): %.200s", len(log), log)
	}
	for i := range r.Results {
		r.Results[i].Differences[0].Field = "files/" + strings.Repeat("f", 900) + r.Results[i].ID
	}
	x := exactRun{report: r}
	if plain := x.render("check"); len(plain) < 65536 || !strings.Contains(plain, "fail long.79") || strings.Count(plain, "sha256 abc") != 80 {
		t.Fatalf("missing cases in terminal output (%d bytes)", len(plain))
	}
}

func TestCLI_CheckSummary(t *testing.T) {
	cli := buildCheckCLI(t, ".", "")
	target := buildCheckCLI(t, "../../pkg/smokepod/testdata/check", "")
	dir := filepath.Join(filepath.Dir(cli), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	suite, marker := filepath.Join(dir, "suite.json"), filepath.Join(dir, "count")
	const preview = "SMOKEPOD_HIDDEN_PREVIEW_7F3A"
	doc := fmt.Sprintf(`{"version":1,"cases":[
{"id":"once","args":["count",%q],"expect":{"stdout":%q}}]}`, marker, preview)
	if err := os.WriteFile(suite, []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(code int, want string, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), cli, args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		log := stderr.String()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || !json.Valid(stdout.Bytes()) ||
			!strings.Contains(log, want) || strings.Contains(log, preview) || strings.Contains(log, marker) || want == "" && log != "" {
			t.Fatalf("%v: %v, stderr %q, stdout %.512s", args, err, log, stdout.String())
		}
		return stdout.Bytes()
	}
	base := []string{"check", "--suite", suite, "--target", target, "--json", "--summary"}
	raw := run(1, filepath.Join("private", "suite.json")+":2", base...)
	var r smokepod.Report
	if err := json.Unmarshal(raw, &r); err != nil || len(r.Results) != 1 {
		t.Fatalf("report: %v, %.512s", err, raw)
	}
	if diffs := r.Results[0].Differences; len(diffs) != 1 || diffs[0].Field != "stdout" || diffs[0].Expected.Preview != fmt.Sprintf("%q", preview) {
		t.Fatalf("missing expected stdout preview in JSON: %+v", diffs)
	}
	expected, path := filepath.Join(dir, "expected.json"), filepath.Join(dir, "report.json")
	selection := fmt.Sprintf("{\"version\":1,\"runs\":[{\"os\":%q,\"arch\":%q,\"sha256\":%q}]}", r.OS, r.Arch, r.Target.SHA256)
	if err := os.WriteFile(expected, []byte(selection), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	reports := []string{"reports", "--suite", suite, "--expected", expected, "--report", path, "--json"}
	run(1, "", reports...)
	run(1, "fail once", append(reports, "--summary")...)
	run(3, "collection error", append(reports, "--summary", "--report", path)...)
	run(2, "configuration error", "check", "--unknown", "--json", "--summary")
	run(2, "collection error", "reports", "--json", "--summary")
	if out := runCheckCLI(t, cli, 2, "check", "--suite", suite, "--target", target, "--summary"); !strings.Contains(out, "requires --json") {
		t.Fatal(out)
	}
	if got := actionFile(t, marker); got != "run\n" {
		t.Fatalf("wanted one execution, got %q", got)
	}
	run(0, "1 passed", "check", "--suite", "../../examples/check", "--target", target, "--summary", "--json")
	if err := os.WriteFile(suite, []byte("{\"version\":1,\"cases\":[{\"id\":\"over\",\"args\":[\"overflow\"]}]}"), 0600); err != nil {
		t.Fatal(err)
	}
	run(3, "execution error", base...)
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = read.Close()
	defer func() { _ = write.Close() }()
	cmd := exec.CommandContext(t.Context(), cli, "check", "--suite", "../../examples/check", "--target", target, "--json", "--summary")
	cmd.Stderr = write
	out, err := cmd.Output()
	if err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 3 || !json.Valid(out) {
		t.Fatalf("broken summary channel: %v, %.512s", err, out)
	}
}
