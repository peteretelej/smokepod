package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
