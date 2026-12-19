package smokepod

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestCheckWindowsCleanup(t *testing.T) {
	for _, mode := range []string{"released", "held"} {
		t.Run(mode, func(t *testing.T) {
			base := suiteTemp(t)
			info, err := os.Lstat(base)
			if err != nil {
				t.Fatal(err)
			}
			w := &workspace{base: base, info: info}
			file, err := os.Create(filepath.Join(base, "peer.exe"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = file.Close() }()
			if err := os.Remove(file.Name()); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
				t.Fatalf("test requires a file locked against deletion: %v", err)
			}
			if mode == "held" {
				deadline := time.Now().Add(100 * time.Millisecond)
				err := cleanupWorkspaces([]*workspace{w}, deadline)
				if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("expected persistent lock and deadline: %v", err)
				}
				return
			}
			released := make(chan error, 1)
			time.AfterFunc(50*time.Millisecond, func() { released <- file.Close() })
			err = cleanupWorkspaces([]*workspace{w}, time.Now().Add(cleanupTimeout))
			if closeErr := <-released; closeErr != nil || err != nil {
				t.Fatalf("release: %v, cleanup: %v", closeErr, err)
			}
			if _, err := os.Lstat(base); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("workspace remained: %v", err)
			}
		})
	}
}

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
