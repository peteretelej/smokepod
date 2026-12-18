//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/peteretelej/smokepod/pkg/smokepod"
)

func TestCLI_CheckReportPipe(t *testing.T) {
	cli := buildCheckCLI(t, ".", "")
	target := buildCheckCLI(t, "../../pkg/smokepod/testdata/check", "")
	suite := filepath.Join(filepath.Dir(cli), "suite.json")
	var files []string
	for i := range 3000 {
		files = append(files, fmt.Sprintf(`"%s%d":{"absent":true}`, strings.Repeat("f", 180), i))
	}
	for _, mode := range []string{"stalled", "broken", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			marker := filepath.Join(filepath.Dir(cli), "ready")
			args := "[]"
			if mode == "canceled" {
				args = fmt.Sprintf(`["ready",%q]`, marker)
			}
			data := fmt.Sprintf(`{"version":1,"cases":[{"id":"large","args":%s,"expect":{"files":{%s}}}]}`, args, strings.Join(files, ","))
			if err := os.WriteFile(suite, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if b, err := os.ReadFile(suite); err != nil || string(b) != data {
					t.Error("suite changed")
				}
			})
			cmd := exec.CommandContext(ctx, cli, "check", "--suite", suite, "--target", target, "--json")
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reader.Close() }()
			defer func() { _ = writer.Close() }()
			cmd.Stdout = writer
			if mode == "broken" {
				_ = reader.Close()
				if err := cmd.Run(); err == nil || cmd.ProcessState.ExitCode() != 3 {
					t.Fatalf("broken pipe: %v", err)
				}
				return
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			_ = writer.Close()
			var readErr error
			if mode == "stalled" {
				_, readErr = reader.Read(make([]byte, 1))
			} else if waitForCheckPID(marker) <= 0 {
				readErr = errors.New("missing child PID")
			}
			signalErr := cmd.Process.Signal(syscall.SIGTERM)
			waitErr := cmd.Wait()
			if readErr != nil || signalErr != nil || waitErr == nil || ctx.Err() != nil {
				t.Fatalf("stalled pipe: read %v, signal %v, wait %v, context %v", readErr, signalErr, waitErr, ctx.Err())
			}
			if mode == "canceled" && cmd.ProcessState.ExitCode() != 3 {
				t.Fatalf("canceled report: %v", waitErr)
			}
		})
	}
}

func waitForCheckPID(marker string) int {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		b, err := os.ReadFile(marker)
		if err == nil && len(b) > 0 {
			pid, _ := strconv.Atoi(string(b))
			return pid
		}
		time.Sleep(time.Millisecond * 10)
	}
	return 0
}

func TestCLI_CheckSignal(t *testing.T) {
	cli := buildCheckCLI(t, ".", "")
	target := buildCheckCLI(t, "../../pkg/smokepod/testdata/check", "")
	marker := filepath.Join(filepath.Dir(cli), "ready")
	suite := filepath.Join(filepath.Dir(cli), "suite.json")
	data := fmt.Sprintf(`{"version":1,"cases":[{"id":"interrupt","args":["ready",%q]}]}`, marker)
	if err := os.WriteFile(suite, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "check", "--suite", suite, "--target", target, "--json")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := waitForCheckPID(marker)
	signalErr := cmd.Process.Signal(syscall.SIGTERM)
	err := cmd.Wait()
	var report smokepod.Report
	if pid <= 0 || signalErr != nil || err == nil || cmd.ProcessState.ExitCode() != 3 || json.Unmarshal(out.Bytes(), &report) != nil || len(report.Errors) == 0 || len(report.Results) > 0 {
		t.Fatalf("signal %v, wait %v, report %s", signalErr, err, out.String())
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("child still present: %v", err)
	}
	if b, err := os.ReadFile(suite); err != nil || string(b) != data {
		t.Fatal("suite changed")
	}

	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err == nil {
		defer func() { _ = full.Close() }()
		cmd = exec.CommandContext(ctx, cli, "check", "--suite", "../../examples/check", "--target", target, "--json")
		cmd.Stdout = full
		if err := cmd.Run(); err == nil || cmd.ProcessState.ExitCode() != 3 {
			t.Fatalf("output failure: %v", err)
		}
	}
}
