package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/peteretelej/smokepod/pkg/smokepod"
)

func buildCheckCLI(t *testing.T, command, behavior string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "test app.exe")
	cmd := exec.Command("go", "build", "-o", exe, "-ldflags=-X main.behavior="+behavior, command)
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	return exe
}

func runCheckCLI(t *testing.T, exe string, code int, args ...string) string {
	t.Helper()
	var suite string
	var before smokepod.Inventory
	if n := slices.Index(args, "--suite"); n >= 0 && n < len(args)-1 {
		suite = args[n+1]
		before, _ = smokepod.ResolveSuite(suite, runtime.GOOS, "")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	if cmd.ProcessState.ExitCode() != code || stdout.Len() > 65536 || stderr.Len() > 4096 {
		t.Fatalf("%q exit %d want %d, stdout %.1024s stderr %.1024s", args, cmd.ProcessState.ExitCode(), code, stdout.String(), stderr.String())
	}
	if suite != "" {
		after, _ := smokepod.ResolveSuite(suite, runtime.GOOS, "")
		if !reflect.DeepEqual(before, after) {
			t.Fatal("suite changed")
		}
	}
	return stdout.String()
}

func machineCheck(t *testing.T, exe string, code int, args ...string) smokepod.Report {
	t.Helper()
	raw := runCheckCLI(t, exe, code, args...)
	var report smokepod.Report
	if err := json.Unmarshal([]byte(raw), &report); err != nil || report.Version != 1 || report.Results == nil || report.Errors == nil || report.Cases == nil || (code >= 2) != (len(report.Errors) > 0) {
		t.Fatalf("invalid report: %v, %.1024s", err, raw)
	}
	return report
}

func TestCLI_Check(t *testing.T) {
	cli := buildCheckCLI(t, ".", "")
	good := buildCheckCLI(t, "../../pkg/smokepod/testdata/check", "")
	broken := buildCheckCLI(t, "../../pkg/smokepod/testdata/check", "truncate")
	suite := filepath.Join("..", "..", "examples", "check")
	base := []string{"check", "--suite", suite, "--target", good}
	if out := runCheckCLI(t, cli, 0, base...); !strings.Contains(out, "pass import.missing") {
		t.Fatal(out)
	}
	if !machineCheck(t, cli, 0, append(base, "--json")...).Passed() {
		t.Fatal("expected complete pass")
	}
	if out := runCheckCLI(t, cli, 2, append(base, "--case=")...); !strings.Contains(out, "--case must not be empty") || strings.Contains(out, "rerun:") {
		t.Errorf("rejected selector: %s", out)
	}
	for _, args := range [][]string{
		{"check", "--suite", suite, "--target", good, "--case", "bad\x1b[31m"},
		{"check", "--suite", suite + "\x1b[31m", "--target", good},
		{"check", "--suite", suite, "--target", good + "\x1b[31m"},
	} {
		if out := runCheckCLI(t, cli, 2, args...); strings.Contains(out, "rerun:") || strings.Contains(out, "\x1b") {
			t.Errorf("control-character rerun hint leaked for %q: %q", args, out)
		}
	}
	bad := []string{"check", "--suite", suite, "--target", broken, "--case", "import.missing"}
	out := runCheckCLI(t, cli, 1, bad...)
	for _, word := range []string{"fail import.missing", "files/report", "expected", `"saved\n"`, "observed", `""`, fmt.Sprintf("rerun: smokepod check --suite '%s' --target '%s' --case 'import.missing'", suite, broken)} {
		if !strings.Contains(out, word) {
			t.Fatalf("missing %q in %s", word, out)
		}
	}
	fail := machineCheck(t, cli, 1, append(bad, "--json")...)
	if len(fail.Results) != 1 || fail.Results[0].Status != "fail" || len(fail.Results[0].Differences) != 1 || fail.Results[0].Differences[0].Field != "files/report" {
		t.Fatal(fail)
	}
	for _, tail := range [][]string{
		{"--case", "", "--json"}, {"--case=", "--json"}, {"--case", "import.missing", "--case", "import.missing", "--json"},
		{"--unknown", "--json"}, {"--json", "--case"}, {"--help", "--json"}, {"--json", "--json"}, {"--case", "unknown", "--json"},
	} {
		report := machineCheck(t, cli, 2, append(base, tail...)...)
		if len(report.Results) != 0 || report.Errors[0].Partial != nil {
			t.Fatal("unexpected launch")
		}
	}
	machineCheck(t, cli, 2, "check", "--suite", suite, "--target", good+".missing", "--json")
	invalid := filepath.Join(filepath.Dir(cli), "invalid.exe")
	if err := os.WriteFile(invalid, []byte("invalid native executable"), 0700); err != nil {
		t.Fatal(err)
	}
	fault := machineCheck(t, cli, 3, "check", "--suite", suite, "--target", invalid, "--json")
	if len(fault.Results) != 0 || fault.Errors[0].Case.ID != "import.missing" {
		t.Fatal(fault)
	}
	flagSuite := filepath.Join(filepath.Dir(cli), "flag.json")
	if err := os.WriteFile(flagSuite, []byte(`{"version":1,"cases":[{"id":"--json","args":[],"expect":{"exit":1}}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	selected := []string{"check", "--suite", flagSuite, "--target", good}
	for _, flags := range [][]string{{"--case", "--json"}, {"--case=--json"}, {"--case=--json", "--json=0"}} {
		out := runCheckCLI(t, cli, 1, append(selected, flags...)...)
		if !strings.Contains(out, "rerun: smokepod check") || !strings.Contains(out, "--case '--json'") {
			t.Errorf("missing filtered rerun for %q: %s", flags, out)
		}
	}
	for _, flags := range [][]string{{"--case", "--json", "--json"}, {"--case=--json", "-json"}, {"--case=--json", "--json=1"}} {
		r := machineCheck(t, cli, 1, append(selected, flags...)...)
		if len(r.Results) != 1 || r.Results[0].ID != "--json" {
			t.Fatal(r)
		}
	}
	// Early stdin closure with a large stdin fixture must not cancel the CLI run via SIGPIPE.
	earlyDir := filepath.Join(filepath.Dir(cli), "early-stdin")
	if err := os.Mkdir(earlyDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(earlyDir, "huge.bin"), bytes.Repeat([]byte("x"), 1<<20), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(earlyDir, "suite.json"), []byte(`{"version":1,"cases":[{"id":"early","args":["--fromfile","missing","-o","report"],"stdin":{"file":"huge.bin"},"input":{"report":"saved\n"},"expect":{"exit":1,"stderr":"missing input\n"}},{"id":"after","args":[]}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if r := machineCheck(t, cli, 0, "check", "--suite", earlyDir, "--target", good, "--json"); !r.Passed() || len(r.Results) != 2 {
		t.Fatalf("early stdin close failed CLI check: %+v", r)
	}
}

func TestCLI_CheckEarlyJSON(t *testing.T) {
	cli := buildCheckCLI(t, ".", "")
	for _, flags := range [][]string{
		{"check", "--case", "-json"}, {"check", "--case=-json"},
		{"check", "-case", "--json"}, {"check", "--case=--json"},
		{"check", "--target", "--json"}, {"draft", "--out", "--json"},
	} {
		if help := runCheckCLI(t, cli, 0, append(flags, "--help")...); !strings.Contains(help, "--case") {
			t.Errorf("missing help for %q: %s", flags, help)
		}
		if out := runCheckCLI(t, cli, 2, append(flags, "--unknown")...); !strings.Contains(out, "configuration error") {
			t.Errorf("missing human error for %q: %s", flags, out)
		}
		machineCheck(t, cli, 2, append(flags, "--help", "--json")...)
		machineCheck(t, cli, 2, append(flags, "--unknown", "-json")...)
	}
}

func TestCLI_Draft(t *testing.T) {
	cli := buildCheckCLI(t, ".", "")
	target := buildCheckCLI(t, "../../pkg/smokepod/testdata/check", "")
	out := filepath.Join(filepath.Dir(cli), "draft")
	literal := []string{"echo", "", "--", "--help", "--json", "--case", "-x", "*.go", "x y", "a\"b", "c:\\"}
	args := append([]string{"draft", "--target", target, "--out", out, "--case", "demo", "--"}, literal...)
	if text := runCheckCLI(t, cli, 0, args...); !strings.Contains(text, "wrote editable draft") {
		t.Fatal(text)
	}
	data, err := os.ReadFile(filepath.Join(out, "suite.json"))
	var suite struct{ Cases []struct{ Args []string } }
	if err != nil || json.Unmarshal(data, &suite) != nil || len(suite.Cases) != 1 || !slices.Equal(literal, suite.Cases[0].Args) {
		t.Fatalf("changed arguments %s, %v", data, err)
	}
	runCheckCLI(t, cli, 0, "check", "--suite", out, "--target", target)
	runCheckCLI(t, cli, 2, args...)
	damaged := buildCheckCLI(t, "../../pkg/smokepod/testdata/check", "truncate")
	proposal := out + "2"
	text := runCheckCLI(t, cli, 0, "draft", "--suite", filepath.Join("..", "..", "examples", "check"), "--target", damaged, "--case", "import.missing", "--out", proposal)
	if !strings.Contains(text, "file effect (not accepted) files/report") {
		t.Fatal(text)
	}
	runCheckCLI(t, cli, 1, "check", "--suite", proposal, "--target", damaged)
	// Case ID "--" works both space-separated and with "=", with --json and literal args.
	for i, flagArgs := range [][]string{
		{"--case", "--", "--json", "--", "echo", "hi"},
		{"--case=--", "--json", "--", "echo", "hi"},
	} {
		dashOut := fmt.Sprintf("%s-dash-%d", out, i)
		r := machineCheck(t, cli, 0, append([]string{"draft", "--target", target, "--out", dashOut}, flagArgs...)...)
		if len(r.Results) != 1 || r.Results[0].ID != "--" {
			t.Fatalf("case %d: unexpected report %+v", i, r)
		}
		runCheckCLI(t, cli, 0, "check", "--suite", dashOut, "--target", target, "--case", "--")
	}
	// Space-separated "--" case ID also works in --suite mode without a literal separator.
	suiteOut := out + "-dash-suite"
	r := machineCheck(t, cli, 0, "draft", "--suite", out+"-dash-0", "--target", target, "--out", suiteOut, "--case", "--", "--json")
	if len(r.Results) != 1 || r.Results[0].ID != "--" {
		t.Fatalf("suite mode double-dash case: %+v", r)
	}
}
