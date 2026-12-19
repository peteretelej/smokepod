package smokepod

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	flag.Parse()
	// Skip docker check when running as a helper subprocess (ProcessTarget tests).
	if !testing.Short() && os.Getenv("SMOKEPOD_TEST_HELPER") != "1" {
		if err := exec.Command("docker", "info").Run(); err != nil {
			fmt.Fprintln(os.Stderr, "FAIL: docker is required - start Docker Desktop or Docker daemon to run tests")
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

// skipIfShort skips Docker-dependent tests when running with -short.
func skipIfShort(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping Docker test in short mode")
	}
}

func TestNewContainer(t *testing.T) {
	skipIfShort(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	c, err := NewContainer(ctx, ContainerConfig{
		Image: "alpine:latest",
	})
	if err != nil {
		t.Fatalf("NewContainer failed: %v", err)
	}
	defer func() { _ = c.Terminate(ctx) }()

	if c.container == nil {
		t.Error("container is nil")
	}
}

func TestContainer_Exec(t *testing.T) {
	skipIfShort(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	c, err := NewContainer(ctx, ContainerConfig{
		Image: "alpine:latest",
	})
	if err != nil {
		t.Fatalf("NewContainer failed: %v", err)
	}
	defer func() { _ = c.Terminate(ctx) }()

	result, err := c.Exec(ctx, []string{"echo", "hello"})
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}

	if result.ExitCode != 0 {
		t.Errorf("exit code = %d, want 0", result.ExitCode)
	}

	if !strings.Contains(result.Stdout, "hello") {
		t.Errorf("stdout = %q, want to contain %q", result.Stdout, "hello")
	}
}

func TestContainer_ExecExitCode(t *testing.T) {
	skipIfShort(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	c, err := NewContainer(ctx, ContainerConfig{
		Image: "alpine:latest",
	})
	if err != nil {
		t.Fatalf("NewContainer failed: %v", err)
	}
	defer func() { _ = c.Terminate(ctx) }()

	result, err := c.Exec(ctx, []string{"sh", "-c", "exit 1"})
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}

	if result.ExitCode != 1 {
		t.Errorf("exit code = %d, want 1", result.ExitCode)
	}
}

func TestContainer_Terminate(t *testing.T) {
	skipIfShort(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	c, err := NewContainer(ctx, ContainerConfig{
		Image: "alpine:latest",
	})
	if err != nil {
		t.Fatalf("NewContainer failed: %v", err)
	}

	err = c.Terminate(ctx)
	if err != nil {
		t.Errorf("Terminate failed: %v", err)
	}
}

func TestContainer_ExecWithEnv(t *testing.T) {
	skipIfShort(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	c, err := NewContainer(ctx, ContainerConfig{
		Image: "alpine:latest",
		Env: map[string]string{
			"MY_VAR": "testvalue",
		},
	})
	if err != nil {
		t.Fatalf("NewContainer failed: %v", err)
	}
	defer func() { _ = c.Terminate(ctx) }()

	result, err := c.Exec(ctx, []string{"sh", "-c", "echo $MY_VAR"})
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}

	if !strings.Contains(result.Stdout, "testvalue") {
		t.Errorf("stdout = %q, want to contain %q", result.Stdout, "testvalue")
	}
}
