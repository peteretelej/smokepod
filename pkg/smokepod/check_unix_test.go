//go:build unix

package smokepod

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func assertStopped(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("PID %d still present: %v", pid, err)
	}
}

func TestCheckParentReplacement(t *testing.T) {
	dir := suiteTemp(t)
	suiteWrite(t, dir, "data/sub/a", "a")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	err = inspectParent(root, "data/sub/", func(_ *os.Root, _ string) {
		if err := root.Rename("data", "old"); err != nil {
			t.Fatal(err)
		}
		if err := root.Symlink("old", "data"); err != nil {
			t.Fatal(err)
		}
	})
	if err == nil || !strings.Contains(err.Error(), "changed during inspection") {
		t.Fatalf("accepted replaced ancestor: %v", err)
	}
}

func TestCheckUnsafeFiles(t *testing.T) {
	target := checkTarget(t, "")
	pipe := checked(t, target, checkSuite(t, `{"id":"pipe","args":["pipe"],"expect":{"files":{"report":{"absent":true}}}}`))
	if pipe.Passed() || pipe.Results[0].Files["report"].Kind != "special" {
		t.Fatal(pipe)
	}
	sentinel := suiteWrite(t, suiteTemp(t), "sentinel", "private contents")
	encoded, _ := json.Marshal(sentinel)
	for _, arg := range []string{"link", "hardlink", "signal", "unreadable"} {
		if arg == "unreadable" && os.Geteuid() == 0 {
			continue
		}
		dir := checkSuite(t, fmt.Sprintf(`{"id":"unexpected","args":["%s",%s],"expect":{"files":{"report":{"absent":true}}}}`, arg, encoded))
		r, err := checkRun(t, t.Context(), CheckOptions{Suite: dir, Target: target})
		b, _ := json.Marshal(r)
		if err == nil || len(r.Results) != 0 || strings.Contains(string(b), "private contents") {
			t.Fatalf("%s: %s, %v", arg, b, err)
		}
	}
	dir := checkSuite(t, `{"id":"case","args":[]}`)
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{alias, sentinel} {
		if _, err := checkRun(t, t.Context(), CheckOptions{Target: path, Suite: dir}); err == nil {
			t.Fatal(path)
		}
	}
	if _, err := checkRun(t, t.Context(), CheckOptions{Target: sentinel, Suite: dir}); err == nil ||
		!strings.Contains(err.Error(), "cannot execute") || !strings.Contains(err.Error(), suiteName(sentinel)) ||
		!strings.Contains(err.Error(), "temporary directory") {
		t.Fatalf("expected executability error naming path and temp-dir guidance, got %v", err)
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "private contents" {
		t.Fatal("external sentinel changed")
	}
}

func TestCheckMarksInheritedDescriptorsCloseOnExec(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	defer func() { _ = w.Close() }()
	flags, err := unix.FcntlInt(r.Fd(), unix.F_GETFD, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unix.FcntlInt(r.Fd(), unix.F_SETFD, flags&^unix.FD_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	target := checkTarget(t, "")
	report := checked(t, target, checkSuite(t, `{"id":"ok","args":[]}`))
	if !report.Passed() {
		t.Fatalf("expected pass with inherited non-CLOEXEC fd, got %+v", report)
	}
	after, err := unix.FcntlInt(r.Fd(), unix.F_GETFD, 0)
	if err != nil || after&unix.FD_CLOEXEC == 0 {
		t.Fatalf("expected FD_CLOEXEC to be set on descriptor %d, flags=%#x err=%v", r.Fd(), after, err)
	}
}

func TestDarwinZombieGroupError(t *testing.T) {
	if !isDarwinZombieGroup("darwin", unix.EPERM) {
		t.Fatal("expected darwin EPERM to be recognized as zombie-only process group")
	}
	if isDarwinZombieGroup("darwin", unix.ESRCH) || isDarwinZombieGroup("darwin", unix.EINVAL) {
		t.Fatal("unexpected non-EPERM error accepted on darwin")
	}
	if isDarwinZombieGroup("linux", unix.EPERM) {
		t.Fatal("linux must not ignore EPERM on process group signals")
	}
}
