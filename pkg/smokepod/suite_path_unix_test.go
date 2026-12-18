//go:build unix

package smokepod

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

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
