//go:build unix

package main

import (
	"os"
	"syscall"
)

func native(args []string) {
	switch args[0] {
	case "pipe":
		must(syscall.Mkfifo("report", 0600))
	case "unreadable":
		must(os.WriteFile("report", []byte("secret"), 0000))
	case "signal":
		must(syscall.Kill(os.Getpid(), syscall.SIGKILL))
	default:
		os.Exit(99)
	}
}
