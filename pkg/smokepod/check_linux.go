package smokepod

import (
	"os"

	"golang.org/x/sys/unix"
)

func leaderExited(pid int) (bool, error) {
	var info unix.Siginfo
	err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT, nil)
	if err == unix.EINTR {
		return false, nil
	}
	return info.Signo != 0, err
}

func publishDraft(dir *os.File, from, to string) error {
	parent := int(dir.Fd())
	return unix.Renameat2(parent, from, parent, to, unix.RENAME_NOREPLACE)
}
