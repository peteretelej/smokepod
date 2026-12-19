package smokepod

import (
	"fmt"
	"os"
	"syscall"
)

const suiteReadFlags = os.O_RDONLY

func suiteLink(info os.FileInfo) bool {
	attr := info.Sys().(*syscall.Win32FileAttributeData)
	return attr.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func checkSuiteLinks(f *os.File, info os.FileInfo) error {
	var data syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &data); err != nil {
		return err
	}
	if data.NumberOfLinks != 1 {
		return fmt.Errorf("expected a single link to %q", info.Name())
	}
	return nil
}
