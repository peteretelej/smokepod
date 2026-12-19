package smokepod

import (
	"os"

	"golang.org/x/sys/unix"
)

func leaderExited(pid int) (bool, error) {
	const zombie = 5 // SZOMB in sys/proc.h
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return false, err
	}
	return info.Proc.P_stat == zombie, nil
}

func publishDraft(dir *os.File, from, to string) error {
	parent := int(dir.Fd())
	return unix.RenameatxNp(parent, from, parent, to, unix.RENAME_EXCL)
}
