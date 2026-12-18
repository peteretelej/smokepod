package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLI_MCP(t *testing.T) {
	cli := buildCheckCLI(t, ".", "")
	peer := buildCheckCLI(t, "../../pkg/smokepod/testdata/mcp", "")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	suite := filepath.Join(dir, "suite.json")
	args := []string{"check", "--suite", suite, "--target", peer}
	write := func(mode, expected string) {
		doc := fmt.Sprintf(`{"version":1,"cases":[{"id":"rpc","input":{"mode":%q,"report":""},"steps":[{"call":"echo","arguments":{"n":9007199254740993},"expect":{"values":{"/structuredContent/n":%s}}},{"restart":true},{"call":"echo","arguments":{},"expect":{}}]}]}`, mode, expected)
		if err := os.WriteFile(suite, []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("", "9007199254740993")
	r := machineCheck(t, cli, 0, append(args, "--json")...)
	if !r.Passed() || len(r.Results) != 1 || len(r.Results[0].MCP.Steps) != 3 || len(r.Results[0].MCP.Launches) != 2 {
		t.Fatal(r)
	}
	write("", "9007199254740992")
	r = machineCheck(t, cli, 1, append(args, "--json")...)
	if r.Passed() || len(r.Results) != 1 || r.Results[0].MCP.Unrun != 2 {
		t.Fatal(r)
	}
	out := runCheckCLI(t, cli, 1, args...)
	for _, want := range []string{"fail rpc", "steps/1/values/structuredContent/n", "9007199254740992", "9007199254740993", "2 unrun", "rerun:"} {
		if !strings.Contains(out, want) {
			t.Fatalf("%s missing from %s", want, out)
		}
	}
	write("drop", "0")
	r = machineCheck(t, cli, 3, append(args, "--json")...)
	if len(r.Results) != 0 || len(r.Errors) != 1 || r.Errors[0].Partial.MCP.Unrun != 2 || r.Errors[0].Partial.Files["report"].Bytes != 9 || !strings.Contains(r.Errors[0].Message, "step 1 (2 unrun)") {
		t.Fatal(r)
	}
	if out := runCheckCLI(t, cli, 3, args...); !strings.Contains(out, "step 1 (2 unrun)") {
		t.Fatal(out)
	}
	write("restart", "9007199254740993")
	r = machineCheck(t, cli, 3, append(args, "--json")...)
	if len(r.Errors) != 1 || !strings.Contains(r.Errors[0].Message, "step 2 (2 unrun)") || len(r.Errors[0].Partial.MCP.Launches) != 2 {
		t.Fatal(r)
	}
	write("", "null")
	if r := machineCheck(t, cli, 2, append(args, "--json")...); len(r.Results) != 0 || r.Errors[0].Partial != nil {
		t.Fatal(r)
	}
}
