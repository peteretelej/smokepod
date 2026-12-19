package smokepod

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

type ownedProcess struct {
	pid          int
	process, job windows.Handle
}

func canExecute(path string) bool { return strings.EqualFold(filepath.Ext(path), ".exe") }

func isClosedPipe(err error) bool {
	return errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_NO_DATA)
}

// A process can exit before Windows releases its executable for deletion.
func removeWorkspaceEntry(root *os.Root, name string, deadline time.Time) error {
	err := root.Remove(name)
	for errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		info, statErr := root.Lstat(name)
		if statErr != nil || !info.Mode().IsRegular() || suiteLink(info) {
			return err
		}
		time.Sleep(min(10*time.Millisecond, time.Until(deadline)))
		if !time.Now().Before(deadline) {
			return err
		}
		err = root.Remove(name)
	}
	return err
}

func validArguments(path string, args []string) bool {
	line := windows.ComposeCommandLine(append([]string{path}, args...))
	return len(utf16.Encode([]rune(line))) < 32767
}

func launchOwned(path string, args []string, attr *os.ProcAttr) (_ *ownedProcess, err error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = windows.CloseHandle(job)
		}
	}()
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
	limits.BasicLimitInformation.ActiveProcessLimit = 32
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return nil, err
	}
	list, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return nil, err
	}
	defer list.Delete()
	// WinBase.h defines PROC_THREAD_ATTRIBUTE_JOB_LIST. Assignment at
	// creation also covers parent loss before a suspended child could resume.
	const jobList = 0x2000d
	if err = list.Update(jobList, unsafe.Pointer(&job), unsafe.Sizeof(job)); err != nil {
		return nil, err
	}
	var handles [3]windows.Handle
	self := windows.CurrentProcess()
	for i, f := range attr.Files {
		if err = windows.DuplicateHandle(self, windows.Handle(f.Fd()), self, &handles[i], 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
			return nil, err
		}
		defer func() { _ = windows.CloseHandle(handles[i]) }()
	}
	if err = list.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), unsafe.Sizeof(handles)); err != nil {
		return nil, err
	}
	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si))
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput, si.StdOutput, si.StdErr = handles[0], handles[1], handles[2]
	si.ProcThreadAttributeList = list.List()
	var pi windows.ProcessInformation
	exe, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	dir, err := windows.UTF16PtrFromString(attr.Dir)
	if err != nil {
		return nil, err
	}
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{path}, args...)))
	if err != nil {
		return nil, err
	}
	slices.Sort(attr.Env)
	env := utf16.Encode([]rune(strings.Join(attr.Env, "\x00") + "\x00\x00"))
	flags := uint32(windows.CREATE_UNICODE_ENVIRONMENT | windows.EXTENDED_STARTUPINFO_PRESENT)
	if err = windows.CreateProcess(exe, line, nil, nil, true, flags, &env[0], dir, &si.StartupInfo, &pi); err != nil {
		return nil, err
	}
	if err = windows.CloseHandle(pi.Thread); err != nil {
		_ = windows.CloseHandle(pi.Process)
		return nil, err
	}
	return &ownedProcess{int(pi.ProcessId), pi.Process, job}, nil
}

func (p *ownedProcess) exited() (bool, error) {
	status, err := windows.WaitForSingleObject(p.process, 0)
	return status == windows.WAIT_OBJECT_0, err
}

func (p *ownedProcess) finish(deadline time.Time) (exit *int, signal string, err error) {
	defer func() { err = errors.Join(err, windows.CloseHandle(p.process), windows.CloseHandle(p.job)) }()
	if err := windows.TerminateJobObject(p.job, 1); err != nil {
		return nil, "", err
	}
	for {
		// JOBOBJECT_BASIC_ACCOUNTING_INFORMATION from winnt.h.
		var accounting struct {
			times                             [4]int64
			faults, total, active, terminated uint32
		}
		if err := windows.QueryInformationJobObject(p.job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&accounting)), uint32(unsafe.Sizeof(accounting)), nil); err != nil {
			return nil, "", err
		}
		done, err := p.exited()
		if err != nil {
			return nil, "", err
		}
		if done && accounting.active == 0 {
			break
		}
		if time.Now().After(deadline) {
			return nil, "", fmt.Errorf("job still active")
		}
		time.Sleep(time.Millisecond)
	}
	var status uint32
	if err := windows.GetExitCodeProcess(p.process, &status); err != nil {
		return nil, "", err
	}
	code := int(status)
	return &code, "", nil
}

func publishDraft(dir *os.File, from, to string) error {
	src, err := windows.UTF16PtrFromString(filepath.Join(dir.Name(), from))
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(filepath.Join(dir.Name(), to))
	if err != nil {
		return err
	}
	return windows.MoveFile(src, dst)
}
