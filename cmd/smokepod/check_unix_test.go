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
	"syscall"
	"testing"
	"time"

	"github.com/peteretelej/smokepod/pkg/smokepod"
)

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
	var pid int
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		b, err := os.ReadFile(marker)
		if err == nil && len(b) > 0 {
			pid, _ = strconv.Atoi(string(b))
			break
		}
		time.Sleep(time.Millisecond * 10)
	}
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
