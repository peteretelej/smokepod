//go:build unix

package smokepod

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSuitePhysicalParent(t *testing.T) {
	dir := suiteTemp(t)
	suiteWrite(t, dir, "real/suite.json", `{"version":1,"cases":[{"id":"real","args":[]}]}`)
	suiteWrite(t, dir, "logical/suite.json", `{"version":1,"cases":[{"id":"logical","args":[]}]}`)
	child := filepath.Join(dir, "real", "child")
	link := filepath.Join(dir, "logical", "link")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(child, link); err != nil {
		t.Fatal(err)
	}
	t.Chdir(child)
	t.Setenv("PWD", link)

	for _, path := range []string{"../suite.json", "./.."} {
		got, err := ResolveSuite(path, "linux", "")
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Cases) != 1 || got.Cases[0].ID != "real" {
			t.Errorf("resolved %q to %v, want the physical parent", path, got.Cases)
		}
	}
}

func TestSuiteDeepWorkingDirectory(t *testing.T) {
	t.Chdir(suiteTemp(t))
	// Cross Linux's 4096-byte getcwd limit using only short relative paths.
	step := strings.Repeat("x", 200)
	for range 21 {
		if err := os.Mkdir(step, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chdir(step); err != nil {
			t.Fatal(err)
		}
	}
	suiteWrite(t, ".", "suite.json", `{"version":1,"cases":[{"id":"deep","args":[]}]}`)
	for _, path := range []string{".", "suite.json", ".././../" + step + "/" + step + "/suite.json"} {
		got, err := ResolveSuite(path, "linux", "")
		if err != nil || len(got.Cases) != 1 || got.Cases[0].ID != "deep" {
			t.Errorf("ResolveSuite(%q) returned %v, %v", path, got.Cases, err)
		}
	}
	if err := os.Symlink(".", "alias"); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveSuite("alias/suite.json", "linux", ""); err == nil {
		t.Fatal("accepted a relative path through a symlink")
	}
}

func TestSuiteFIFO(t *testing.T) {
	dir := suiteTemp(t)
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	suiteWrite(t, dir, "suite.json", `{"version":1,"cases":[{"id":"x","args":[],"stdin":{"file":"pipe"}}]}`)
	if _, err := ResolveSuite(dir, "linux", ""); err == nil {
		t.Fatal("accepted FIFO")
	}
}

func TestSuiteDirectoryReplacedByFIFO(t *testing.T) {
	dir := suiteTemp(t)
	parent, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = parent.Close() }()
	if err := parent.Mkdir("child", 0700); err != nil {
		t.Fatal(err)
	}
	before, err := parent.Lstat("child")
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.Remove("child"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "child")
	if err := syscall.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		child, err := suiteDirectory(parent, "child", before)
		if child != nil {
			_ = child.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("accepted a replacement FIFO")
		}
	case <-time.After(2 * time.Second):
		// Release a blocked reader so the failed test can clean up.
		if writer, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = writer.Close()
		}
		t.Fatal("directory open waited for a FIFO writer")
	}
}
