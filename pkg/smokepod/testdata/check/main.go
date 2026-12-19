// A native test command for exercising literal arguments, streams and files.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"
)

var behavior string

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(90)
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		return
	}
	switch args[0] {
	case "--fromfile":
		if slices.Equal(args, []string{"--fromfile", "list", "-o", "list"}) {
			data, err := os.ReadFile("list")
			must(err)
			must(os.WriteFile("list", append(data, '\n'), 0600))
			return
		}
		if !slices.Equal(args, []string{"--fromfile", "missing", "-o", "report"}) {
			os.Exit(91)
		}
		if behavior == "truncate" || behavior == "both" {
			must(os.WriteFile("report", nil, 0600))
		}
		if behavior == "both" {
			fmt.Fprintln(os.Stderr, "cannot open missing")
		} else {
			fmt.Fprintln(os.Stderr, "missing input")
		}
		os.Exit(1)
	case "list":
		if _, err := os.Stat("debug.log"); err == nil && (len(args) == 1 || behavior == "ignore") {
			fmt.Println("debug.log")
		}
		fmt.Println("main.go")
	case "echo":
		must(json.NewEncoder(os.Stdout).Encode(args[1:]))
		_, err := io.Copy(os.Stdout, os.Stdin)
		must(err)
		fmt.Fprint(os.Stderr, "done\r\n")
	case "binary":
		_, err := os.Stdout.Write([]byte{255, 0, '\r', '\n'})
		must(err)
		os.Exit(7)
	case "environment":
		for _, key := range []string{"PATH", "GITHUB_TOKEN", "GITHUB_OUTPUT", "GITHUB_ENV", "SSH_AUTH_SOCK", "AWS_SECRET_ACCESS_KEY"} {
			if _, ok := os.LookupEnv(key); ok {
				os.Exit(92)
			}
		}
		cwd, err := os.Getwd()
		must(err)
		home, err := os.UserHomeDir()
		must(err)
		if cwd == home || cwd == os.TempDir() || home == os.TempDir() {
			os.Exit(93)
		}
		for _, path := range []string{cwd, home, os.TempDir()} {
			files, err := os.ReadDir(path)
			must(err)
			if len(files) != 0 {
				os.Exit(94)
			}
			must(os.WriteFile(filepath.Join(path, "added"), nil, 0600))
		}
	case "write":
		_, err := io.Copy(io.Discard, os.Stdin)
		must(err)
		must(os.WriteFile("report", []byte("change"), 0600))
	case "empty":
		must(os.WriteFile("report", nil, 0600))
	case "delete":
		must(os.Remove("report"))
	case "directory":
		must(os.Mkdir("report", 0700))
	case "link":
		must(os.Symlink(args[1], "report"))
	case "hardlink":
		must(os.Link(args[1], "report"))
	case "marker":
		must(os.WriteFile(args[1], nil, 0600))
	case "count":
		f, err := os.OpenFile(args[1], os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		must(err)
		_, err = f.WriteString("run\n")
		must(err)
		must(f.Close())
	case "ready":
		must(os.WriteFile(args[1], []byte(fmt.Sprint(os.Getpid())), 0600))
		time.Sleep(25 * time.Second)
	case "replace":
		// Receiving stdin means the parent has rechecked this launch.
		_, err := io.ReadAll(os.Stdin)
		must(err)
		must(os.Rename(args[1], args[1]+".moved"))
	case "block":
		time.Sleep(25 * time.Second)
	case "overflow":
		_, err := os.Stderr.Write(make([]byte, 9<<20))
		must(err)
	case "descendant":
		path, err := os.Executable()
		must(err)
		cmd := exec.Command(path, "block")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		must(cmd.Start())
		fmt.Println(cmd.Process.Pid)
		must(cmd.Process.Release())
		if len(args) > 1 {
			time.Sleep(25 * time.Second)
		}
	case "saturate":
		for _, stream := range []*os.File{os.Stderr, os.Stdout} {
			_, err := stream.Write(make([]byte, 1<<20))
			must(err)
			_, err = stream.WriteString("end")
			must(err)
		}
	default:
		native(args)
	}
}
