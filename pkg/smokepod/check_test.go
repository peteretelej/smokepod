package smokepod

import (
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
	"strconv"
	"strings"
	"testing"
	"time"
)

func checkTarget(t *testing.T, behavior string) string {
	t.Helper()
	path := filepath.Join(suiteTemp(t), "test app.exe")
	cmd := exec.Command("go", "build", "-ldflags=-X main.behavior="+behavior, "-o", path, "./testdata/check")
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	return path
}

func checkSuite(t *testing.T, cases string) string {
	t.Helper()
	dir := suiteTemp(t)
	suiteWrite(t, dir, "suite.json", "{\"version\":1,\"cases\":["+cases+"]}")
	return dir
}

func checkRun(t *testing.T, ctx context.Context, opts CheckOptions) (Report, error) {
	t.Helper()
	before, beforeErr := ResolveSuite(opts.Suite, runtime.GOOS, opts.Case)
	report, err := Check(ctx, opts)
	after, afterErr := ResolveSuite(opts.Suite, runtime.GOOS, opts.Case)
	if (beforeErr == nil) != (afterErr == nil) || !reflect.DeepEqual(before, after) {
		t.Fatal("suite or references changed")
	}
	for _, r := range report.Results {
		if r.Launch == nil || r.Launch.SHA256 != report.Target.SHA256 || r.Launch.Path == report.Target.Path {
			t.Fatalf("missing launch proof: %+v", r)
		}
		if _, err := os.Stat(r.Launch.Path); !os.IsNotExist(err) {
			t.Fatalf("workspace cleanup: %v", err)
		}
	}
	return report, err
}

func checked(t *testing.T, target, dir string) Report {
	t.Helper()
	report, err := checkRun(t, t.Context(), CheckOptions{Target: target, Suite: dir})
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func fields(r CheckResult) []string {
	var names []string
	for _, d := range r.Differences {
		names = append(names, d.Field)
	}
	return names
}

func TestCheckFileProtection(t *testing.T) {
	suite := filepath.Join("..", "..", "examples", "check")
	target := checkTarget(t, "")
	pass := checked(t, target, suite)
	if !pass.Passed() || pass.Results[0].Files["report"].Bytes != 6 {
		t.Fatal(pass)
	}
	broken := checked(t, checkTarget(t, "truncate"), suite)
	if broken.Passed() || !slices.Equal(fields(broken.Results[0]), []string{"files/report"}) || broken.Results[0].Files["report"].Bytes != 0 {
		t.Fatal(broken)
	}
	both := checkTarget(t, "both")
	changed := checked(t, both, suite)
	if !slices.Equal(fields(changed.Results[0]), []string{"stderr", "files/report"}) {
		t.Fatal(changed)
	}
	revised := checkSuite(t, `{"id":"missing","args":["--fromfile","missing","-o","report"],"input":{"report":"saved\n"},"expect":{"exit":1,"stderr":"cannot open missing\n"}}`)
	if got := checked(t, both, revised); !slices.Equal(fields(got.Results[0]), []string{"files/report"}) {
		t.Fatal(got)
	}
	dir := checkSuite(t, `
 {"id":"replace","args":["--fromfile","list","-o","list"],"input":{"list":"a\n"},"expect":{"files":{"list":"a\n\n"}}},
 {"id":"newline","args":["--fromfile","list","-o","list"],"input":{"list":"a\n"},"expect":{"files":{"list":"a\n"}}},
 {"id":"write","args":["write"],"input":{"report":"initial"}},
 {"id":"delete","args":["delete"],"input":{"report":""},"expect":{"files":{"report":{"absent":true}}}},
 {"id":"deleted","args":["delete"],"input":{"report":""}},
 {"id":"empty","args":["empty"],"expect":{"files":{"report":""}}},
 {"id":"absent","args":[],"expect":{"files":{"report":""}}},
 {"id":"directory","args":["directory"],"expect":{"files":{"report":{"absent":true}}}},
 {"id":"exit","args":[],"expect":{"exit":1}}`)
	report := checked(t, target, dir)
	for i, want := range []string{"pass", "fail", "fail", "pass", "fail", "pass", "fail", "fail", "fail"} {
		if got := report.Results[i]; got.Status != want {
			t.Errorf("want %s, got %+v", want, got)
		}
	}
	if report.Results[6].Files["report"].Kind != "absent" || report.Results[7].Files["report"].Kind != "directory" || report.Results[8].Differences[0].Field != "exit" {
		t.Fatal(report)
	}
}

func TestCheckSharedParent(t *testing.T) {
	target := checkTarget(t, "")
	const files = `"expect":{"files":{"report/a":{"absent":true},"report/b":{"absent":true}}}`
	dir := checkSuite(t, `{"id":"missing","args":[],`+files+`},
		{"id":"changed","args":[],"input":{"data/sub/a":"a","data/sub/b":"b"},"expect":{"files":{"data/sub/b":"other"}}}`)
	r := checked(t, target, dir)
	if r.Results[0].Status != "pass" || !slices.Equal(fields(r.Results[1]), []string{"files/data/sub/b"}) {
		t.Fatal(r)
	}
	dir = checkSuite(t, `{"id":"blocked","args":["empty"],`+files+`}`)
	r, err := checkRun(t, t.Context(), CheckOptions{Suite: dir, Target: target})
	if err == nil || len(r.Results) != 0 || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("treated a regular file as a missing parent: %+v, %v", r, err)
	}
}

func TestCheckBytesAndEnvironment(t *testing.T) {
	target := checkTarget(t, "")
	ignore := checkTarget(t, "ignore")
	dir := checkSuite(t, `
 {"id":"control","args":["list"],"input":{"debug.log":"x"},"expect":{"stdout":"debug.log\nmain.go\n"}},
 {"id":"filter","args":["list","--gitignore"],"input":{"debug.log":"x"},"expect":{"stdout":"main.go\n"}},
 {"id":"literal","args":["echo","","--json","--","*.log","a b","$(echo hi)","a\"b","c:\\"],"stdin":{"file":"input.bin"},"expect":{"stdout":{"file":"expected.bin"},"stderr":"done\r\n"}},
 {"id":"env","args":["environment"]},
 {"id":"again","args":["environment"]},
 {"id":"large","args":["saturate"],"expect":{"stdout":{"file":"large.bin"},"stderr":{"file":"large.bin"}}}`)
	input := "\x00\xff\r\n\n"
	suiteWrite(t, dir, "input.bin", input)
	suiteWrite(t, dir, "large.bin", strings.Repeat("\x00", 1<<20)+"end")
	suiteWrite(t, dir, "expected.bin", `["","--json","--","*.log","a b","$(echo hi)","a\"b","c:\\"]`+"\n"+input)
	for _, key := range []string{"GITHUB_TOKEN", "GITHUB_ENV", "GITHUB_OUTPUT", "SSH_AUTH_SOCK", "AWS_SECRET_ACCESS_KEY"} {
		t.Setenv(key, "poisoned-secret")
	}
	t.Setenv("PATH", filepath.Dir(ignore))
	first := checked(t, target, dir)
	if !first.Passed() || first.Results[5].Stdout.Bytes != (1<<20)+3 {
		t.Fatal(first)
	}
	raw, err := json.Marshal(first)
	if err != nil || strings.Contains(string(raw), "poisoned-secret") {
		t.Fatal("unsafe report")
	}
	failed := checked(t, ignore, dir)
	if failed.Results[0].Status != "pass" || failed.Results[1].Status != "fail" {
		t.Fatal(failed)
	}
	if !checked(t, target, dir).Passed() {
		t.Fatal("unrelated run changed results")
	}
	suiteWrite(t, dir, "input.bin", input+"\n")
	changed := checked(t, target, dir)
	if changed.PlanDigest == first.PlanDigest || changed.Results[2].Status != "fail" {
		t.Fatal(changed)
	}
}

func TestCheckPreflight(t *testing.T) {
	target := checkTarget(t, "")
	marker := filepath.Join(suiteTemp(t), "started")
	encoded, _ := json.Marshal(marker)
	first := fmt.Sprintf(`{"id":"first","args":["marker",%s]}`, encoded)
	for _, last := range []string{
		`{"id":"bad","args":[],"stdin":{"file":"missing"}}`,
		`{"id":"bad","args":[],"input":{"A":"ok","a":"collision"}}`,
		`{"id":"bad","args":[],"input":{"name.":""}}`,
		`{"id":"bad","args":[],"input":{"COM1.txt":""}}`,
		`{"id":"bad","args":[],"input":{"path:stream":""}}`,
		`{"id":"bad","args":[null]}`,
		`{"id":"bad","args":["` + strings.Repeat("x", 128<<10) + `"]}`,
	} {
		dir := checkSuite(t, first+","+last)
		r, err := checkRun(t, t.Context(), CheckOptions{Suite: dir, Target: target})
		if err == nil || len(r.Results) != 0 {
			t.Fatal(r)
		}
	}
	dir := checkSuite(t, first+`,{"id":"off","args":[],"disabled":true}`)
	t.Setenv("PATH", filepath.Dir(target))
	for _, path := range []string{filepath.Base(target), filepath.Join(dir, filepath.Base(target)), target + ".cmd", strings.TrimSuffix(target, ".exe"), target + "/.", filepath.Dir(target)} {
		r, err := checkRun(t, t.Context(), CheckOptions{Suite: dir, Target: path})
		var usage *UsageError
		if !errors.As(err, &usage) || len(r.Results) != 0 {
			t.Fatalf("%s: %+v, %v", path, r, err)
		}
	}
	if _, err := checkRun(t, t.Context(), CheckOptions{Suite: dir, Target: target, Case: "off"}); err == nil {
		t.Fatal("disabled case accepted")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("unexpected launch")
	}
}

func TestCheckLifecycle(t *testing.T) {
	target := checkTarget(t, "")
	child := checked(t, target, checkSuite(t, `{"id":"child","args":["descendant"]}`))
	r := child.Results[0]
	if r.Status != "fail" || *r.Exit != 0 || r.Stdout.Bytes == 0 {
		t.Fatal(r)
	}
	assertStopped(t, childPID(t, r.Stdout))
	for _, arg := range []string{"overflow", "wait"} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second*3)
		var dir string
		if arg == "overflow" {
			dir = checkSuite(t, `{"id":"case","args":["overflow"],"input":{"report":"saved"}}`)
		} else {
			dir = checkSuite(t, `{"id":"case","args":["descendant","wait"],"stdin":{"file":"huge.bin"},"input":{"report":"saved"}}`)
			suiteWrite(t, dir, "huge.bin", strings.Repeat("x", 1<<20))
		}
		report, err := checkRun(t, ctx, CheckOptions{Suite: dir, Target: target})
		cancel()
		if err == nil || report.Passed() || len(report.Results) != 0 || len(report.Errors) == 0 {
			t.Fatal(report)
		}
		partial := report.Errors[0].Partial
		if partial == nil || partial.Launch == nil || partial.Files["report"].Bytes != 5 {
			t.Fatalf("partial: %+v, %v", partial, err)
		}
		assertStopped(t, partial.Launch.PID)
		if arg == "overflow" {
			if !strings.Contains(err.Error(), "byte limit") || partial.Stderr != nil {
				t.Fatal(err)
			}
		} else {
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
			assertStopped(t, childPID(t, partial.Stdout))
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if r, err := checkRun(t, ctx, CheckOptions{Suite: checkSuite(t, `{"id":"off","args":[]}`), Target: target}); !errors.Is(err, context.Canceled) || len(r.Results) > 0 {
		t.Fatal(err)
	}
	// A target that exits before consuming large stdin grades normally instead of failing the run.
	earlyDir := checkSuite(t, `
		{"id":"early","args":["--fromfile","missing","-o","report"],"stdin":{"file":"huge.bin"},"input":{"report":"saved\n"},"expect":{"exit":1,"stderr":"missing input\n"}},
		{"id":"after","args":[]}`)
	suiteWrite(t, earlyDir, "huge.bin", strings.Repeat("x", 1<<20))
	earlyReport := checked(t, target, earlyDir)
	if !earlyReport.Passed() || len(earlyReport.Results) != 2 {
		t.Fatalf("early stdin close failed run: %+v", earlyReport)
	}
}

func childPID(t *testing.T, stdout *Evidence) int {
	t.Helper()
	if stdout == nil {
		t.Fatal("missing child PID")
	}
	raw, err := strconv.Unquote(stdout.Preview)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || pid < 1 {
		t.Fatal("invalid child PID")
	}
	return pid
}

func TestCheckCleanupDeadline(t *testing.T) {
	temp := suiteTemp(t)
	for _, key := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(key, temp)
	}
	w, err := prepareWorkspace(t.Context(), resolvedCase{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 257 {
		suiteWrite(t, w.dir, fmt.Sprintf("nested/f%d", i), "saved")
	}
	sentinel := suiteWrite(t, temp, "outside/sentinel", "private")
	if err := os.Symlink(filepath.Dir(sentinel), filepath.Join(w.dir, "alias")); err != nil && runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c := resolvedCase{SelectedCase: SelectedCase{Files: map[string]FileRequirement{"report": {}}}}
	partial, err := prepareWorkspace(ctx, c)
	if partial == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("preparation: %v", err)
	}
	work := []*workspace{w, partial}
	if err := cleanupWorkspaces(work, time.Now()); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "cleanup incomplete") {
		t.Fatalf("expired cleanup: %v", err)
	}
	for _, path := range []string{filepath.Join(w.dir, "nested", "f0"), partial.base} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := cleanupWorkspaces(work, time.Now().Add(cleanupTimeout)); err != nil {
		t.Fatal(err)
	}
	for _, dir := range work {
		if _, err := os.Stat(dir.base); !os.IsNotExist(err) {
			t.Fatalf("workspace left behind: %v", err)
		}
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "private" {
		t.Fatal("cleanup followed an external link")
	}
}

func TestCheckCleanupErrors(t *testing.T) {
	temp := suiteTemp(t)
	for _, key := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(key, temp)
	}
	w1, err := prepareWorkspace(t.Context(), resolvedCase{})
	if err != nil {
		t.Fatal(err)
	}
	w2, err := prepareWorkspace(t.Context(), resolvedCase{})
	if err != nil {
		t.Fatal(err)
	}
	// Close w1.root ahead of time so root.Close returns an error, and remove
	// both workspace directories so w.remove fails for both workspaces.
	root, err := os.OpenRoot(w1.dir)
	if err != nil {
		t.Fatal(err)
	}
	w1.root = root
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(w1.base); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(w2.base); err != nil {
		t.Fatal(err)
	}
	got := cleanupWorkspaces([]*workspace{w1, w2}, time.Now().Add(cleanupTimeout))
	if got == nil {
		t.Fatal("expected cleanup errors for both workspaces")
	}
	msg := got.Error()
	for _, want := range []string{suiteName(w1.base), suiteName(w2.base), "workspace replaced"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("missing %q in cleanup error %q", want, msg)
		}
	}
	// Cleanup failure takes precedence over an earlier UsageError while keeping both diagnostics.
	argErr := errors.New("arguments exceed the native command limit")
	cleanErr := fmt.Errorf("workspace cleanup timeout: %w", context.DeadlineExceeded)
	if stillUsage := joinCleanupError(&UsageError{argErr}, nil); !errors.As(stillUsage, new(*UsageError)) {
		t.Fatalf("expected UsageError without cleanup failure, got %v", stillUsage)
	}
	mixed := joinCleanupError(&UsageError{argErr}, cleanErr)
	var usage *UsageError
	if errors.As(mixed, &usage) || !errors.Is(mixed, argErr) || !errors.Is(mixed, cleanErr) {
		t.Fatalf("expected non-usage joined error keeping both causes, got %v", mixed)
	}
}

func TestCheckFinalFileDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), caseTimeout)
	defer cancel()
	r := CheckResult{Observation: Observation{Files: make(map[string]Evidence)}}
	b := []byte("saved")
	deadline := time.Now()
	r.Files["report"] = *r.compare("files/report", "file", b, "file", b)
	err := r.finish(ctx, deadline, nil)
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil || r.Status != "" || r.Files["report"].Bytes != len(b) {
		t.Fatalf("final file: %+v, %v", r, err)
	}
	if err := r.finish(ctx, time.Now().Add(cleanupTimeout), nil); err != nil || r.Status != "pass" {
		t.Fatalf("within deadline: %+v, %v", r, err)
	}
}

func TestCheckPartialAndIntegrity(t *testing.T) {
	target := checkTarget(t, "")
	encoded, _ := json.Marshal(target)
	dir := checkSuite(t, fmt.Sprintf(`{"id":"first","args":["replace",%s],"expect":{"exit":4}},{"id":"second","args":[]}`, encoded))
	r, err := checkRun(t, t.Context(), CheckOptions{Suite: dir, Target: target})
	if err == nil || len(r.Results) != 1 || r.Results[0].Status != "fail" || *r.Results[0].Exit != 0 || r.Errors[0].Case.ID != "second" || r.Errors[0].Partial.Launch != nil {
		t.Fatalf("%+v, %v", r, err)
	}
	if err := os.Rename(target+".moved", target); err != nil {
		t.Fatal(err)
	}
	valid := checked(t, target, checkSuite(t, `{"id":"one","args":[]},{"id":"two","args":[]}`))
	if !valid.Passed() {
		t.Fatal(valid)
	}
	for _, alter := range []func(*Report){
		func(r *Report) { r.References = nil },
		func(r *Report) { r.Cases[0].Files = nil },
		func(r *Report) { r.Results[0].Exit = new(513) },
		func(r *Report) { r.Results[0].Exit = new(-1) },
		func(r *Report) { r.Results[1] = r.Results[0] },
		func(r *Report) { r.Results = r.Results[:1] },
		func(r *Report) { r.Results[0].Launch = nil },
		func(r *Report) { r.Results[0].Stdout = nil },
		func(r *Report) { r.Results[0].Stderr = &Evidence{} },
		func(r *Report) { r.Results[0].Differences = nil },
		func(r *Report) { r.Version = 2 },
		func(r *Report) { r.Errors = []ReportError{{Stage: "cleanup"}} },
	} {
		copy := valid
		copy.Cases = slices.Clone(valid.Cases)
		copy.Results = slices.Clone(valid.Results)
		alter(&copy)
		if copy.Passed() {
			t.Error("incomplete evidence passed")
		}
	}
}
