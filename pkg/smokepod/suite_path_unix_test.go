//go:build unix

package smokepod

import (
	"path/filepath"
	"syscall"
	"testing"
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
