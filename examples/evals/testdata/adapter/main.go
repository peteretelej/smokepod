// Test executable for malformed CLI responses and live descendant checks.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	self, err := os.Executable()
	must(err)
	switch os.Args[1] {
	case "reports":
		cli := filepath.Join(filepath.Dir(self), "trusted"+filepath.Ext(self))
		cmd := exec.Command(cli, os.Args[1:]...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			if cmd.ProcessState == nil {
				panic(err)
			}
			os.Exit(cmd.ProcessState.ExitCode())
		}
	case "wait":
		child := exec.Command(self, "child", os.Args[2])
		must(child.Run())
	case "child":
		pids := fmt.Sprintf("%d %d", os.Getppid(), os.Getpid())
		must(os.WriteFile(os.Args[2], []byte(pids), 0600))
		time.Sleep(20 * time.Second)
	default:
		dir := filepath.Dir(self)
		status, err := os.ReadFile(filepath.Join(dir, "status"))
		must(err)
		code, err := strconv.Atoi(string(status))
		must(err)
		body, err := os.ReadFile(filepath.Join(dir, "report"))
		must(err)
		if code == 99 {
			_, err = os.Stderr.Write(body)
		} else {
			_, err = os.Stdout.Write(body)
		}
		must(err)
		os.Exit(code)
	}
}
