//go:build unix

package smokepod

import (
	"fmt"
	"os"
	"syscall"
)

// A concurrent replacement with a FIFO must not block the open before Stat.
const suiteReadFlags = os.O_RDONLY | syscall.O_NONBLOCK

func suiteLink(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink != 0
}

func checkSuiteLinks(_ *os.File, info os.FileInfo) error {
	if info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return fmt.Errorf("expected a single link to %q", info.Name())
	}
	return nil
}
