package smokepod

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func assertStopped(t *testing.T, pid int) {
	t.Helper()
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	if state, err := windows.WaitForSingleObject(handle, 0); err != nil || state != windows.WAIT_OBJECT_0 {
		t.Fatalf("PID %d still active: %v", pid, err)
	}
}

func TestCheckWindows(t *testing.T) {
	target := checkTarget(t, "")
	var files []*os.File
	for range 3 {
		f, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		files = append(files, f)
	}
	proc, err := launchOwned(target, []string{"block"}, &os.ProcAttr{Dir: filepath.Dir(target), Files: files, Env: []string{"SystemRoot=" + os.Getenv("SystemRoot")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := proc.finish(time.Now().Add(cleanupTimeout)); err != nil {
		t.Fatal(err)
	}
	for _, h := range []windows.Handle{proc.job, proc.process} {
		if _, err := windows.WaitForSingleObject(h, 0); !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
			t.Fatalf("handle %d not closed: %v", h, err)
		}
	}
	suite := checkSuite(t, `{"id":"wide","args":["wide"]}`)
	r := checked(t, target, suite)
	if r.Passed() || *r.Results[0].Exit != 513 {
		t.Fatal(r)
	}
	out := filepath.Join(suiteTemp(t), "out")
	if _, err := Draft(t.Context(), DraftOptions{Suite: suite, Case: "wide", Target: target, Out: out}); err == nil {
		t.Fatal("drafted a wide exit")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("published invalid draft")
	}
	for _, bad := range []string{target + ".", target + " ", target + ":stream", target + ".bat"} {
		if _, err := checkRun(t, t.Context(), CheckOptions{Suite: suite, Target: bad}); err == nil {
			t.Fatal(bad)
		}
	}
	sentinel := suiteWrite(t, suiteTemp(t), "sentinel", "private contents")
	encoded, _ := json.Marshal(sentinel)
	dir := checkSuite(t, fmt.Sprintf(`{"id":"hardlink","args":["hardlink",%s],"expect":{"files":{"report":{"absent":true}}}}`, encoded))
	if _, err := checkRun(t, t.Context(), CheckOptions{Suite: dir, Target: target}); err == nil {
		t.Fatal("accepted hardlink")
	}
	if b, err := os.ReadFile(sentinel); err != nil || string(b) != "private contents" {
		t.Fatal("sentinel changed")
	}
}
