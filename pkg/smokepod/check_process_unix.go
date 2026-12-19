//go:build unix

package smokepod

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type ownedProcess struct {
	pid     int
	process *os.Process
}

func canExecute(path string) bool { return unix.Access(path, unix.X_OK) == nil }

func isClosedPipe(err error) bool { return errors.Is(err, syscall.EPIPE) }

func removeWorkspaceEntry(root *os.Root, name string, _ time.Time) error {
	return root.Remove(name)
}

func validArguments(path string, args []string) bool {
	size := len(path)
	for _, arg := range args {
		size += len(arg) + 9
	}
	return size < 128<<10
}

func launchOwned(path string, args []string, attr *os.ProcAttr) (*ownedProcess, error) {
	// Go marks its own descriptors close-on-exec, but parent shells and CI
	// runners routinely pass inherited fds >= 3 without FD_CLOEXEC. Mark them
	// close-on-exec so targets never inherit host descriptors.
	fdDir := "/proc/self/fd"
	if runtime.GOOS == "darwin" {
		fdDir = "/dev/fd"
	}
	fds, err := os.ReadDir(fdDir)
	if err != nil {
		return nil, err
	}
	for _, entry := range fds {
		n, err := strconv.Atoi(entry.Name())
		if err != nil || n < 3 {
			continue
		}
		flags, err := unix.FcntlInt(uintptr(n), unix.F_GETFD, 0)
		if errors.Is(err, unix.EBADF) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if flags&unix.FD_CLOEXEC == 0 {
			if _, err := unix.FcntlInt(uintptr(n), unix.F_SETFD, flags|unix.FD_CLOEXEC); err != nil && !errors.Is(err, unix.EBADF) {
				return nil, fmt.Errorf("close-on-exec descriptor %d: %w", n, err)
			}
		}
	}
	attr.Sys = &syscall.SysProcAttr{Setpgid: true}
	p, err := os.StartProcess(path, append([]string{path}, args...), attr)
	if err != nil {
		return nil, err
	}
	return &ownedProcess{p.Pid, p}, nil
}

func (p *ownedProcess) exited() (bool, error) { return leaderExited(p.pid) }

// On Darwin, XNU killpg1 returns EPERM instead of ESRCH when every member of
// the process group is already exiting or a zombie awaiting reaping.
func isDarwinZombieGroup(goos string, err error) bool {
	return goos == "darwin" && errors.Is(err, unix.EPERM)
}

// Keep the leader unreaped until after signaling. Its PID cannot be reused
// for an unrelated group in the gap between observation and cleanup.
func (p *ownedProcess) finish(deadline time.Time) (exit *int, signal string, err error) {
	err = unix.Kill(-p.pid, unix.SIGKILL)
	if errors.Is(err, unix.ESRCH) || isDarwinZombieGroup(runtime.GOOS, err) {
		err = nil
	}
	for {
		done, probeErr := p.exited()
		if done {
			break
		}
		if probeErr != nil || time.Now().After(deadline) {
			return nil, "", errors.Join(err, probeErr, p.process.Release(), fmt.Errorf("could not confirm process exit"))
		}
		time.Sleep(time.Millisecond)
	}
	state, waitErr := p.process.Wait()
	if waitErr != nil {
		return nil, "", errors.Join(err, waitErr)
	}
	status := state.Sys().(syscall.WaitStatus)
	if status.Signaled() {
		signal = status.Signal().String()
	} else {
		code := state.ExitCode()
		exit = &code
	}
	for {
		probeErr := unix.Kill(-p.pid, 0)
		if errors.Is(probeErr, unix.ESRCH) {
			return exit, signal, err
		}
		if (probeErr != nil && !isDarwinZombieGroup(runtime.GOOS, probeErr)) || time.Now().After(deadline) {
			return exit, signal, errors.Join(err, probeErr, fmt.Errorf("process group still present"))
		}
		time.Sleep(5 * time.Millisecond)
	}
}
