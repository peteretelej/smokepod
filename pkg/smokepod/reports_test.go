package smokepod

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
		if mismatch {
			if m.Unrun != 2 {
				t.Fatal(m)
			}
			r.Results[0].Status = "pass"
			r.Results[0].Differences = nil
		} else {
			m.Launches = m.Launches[:1]
		}
		if s, err := check(); err == nil || s.Passed() {
			t.Fatal("incomplete session accepted")
		}
	}
}
