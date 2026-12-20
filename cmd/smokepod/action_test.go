package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-yaml"
	"github.com/peteretelej/smokepod/pkg/smokepod"
)

func actionFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAction(t *testing.T) {
	var meta struct {
		Inputs  map[string]struct{ Default string }
		Outputs map[string]struct{ Value string }
		Runs    struct {
			Steps []struct {
				ID  string `yaml:"id"`
				If  string
				Run string
				Env map[string]string
			}
		}
	}
	if err := yaml.Unmarshal([]byte(actionFile(t, "../../action.yml")), &meta); err != nil {
		t.Fatal(err)
	}
	steps := meta.Runs.Steps
	if len(steps) != 3 || steps[0].ID != "check" || steps[0].If != "${{ inputs.mode == 'check' }}" ||
		strings.Contains(steps[0].Run, "${{") || strings.Count(steps[0].Run, " check --suite ") != 1 ||
		!strings.Contains(steps[1].If, "inputs.mode != 'check'") || !strings.Contains(steps[2].If, "inputs.mode != 'check'") ||
		meta.Outputs["report-path"].Value != "${{ steps.check.outputs.report-path }}" {
		t.Fatal("check must run once with no legacy fallback and expose its report")
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(tmp, "local cli.exe")
	const version = "2.0.0-ci.1"
	cmd := exec.Command("go", "build", "-o", cli, "-ldflags=-X github.com/peteretelej/smokepod/pkg/smokepod.Version="+version, ".")
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %v: %s", err, data)
	}
	target := buildCheckCLI(t, "../../pkg/smokepod/testdata/check", "truncate")
	importSuite := actionFile(t, "../../examples/check/suite.json")
	mcpPeer := buildCheckCLI(t, "../../pkg/smokepod/testdata/mcp", "")
	mcpSuite := actionFile(t, "../../pkg/smokepod/testdata/mcp/suite.json")
	mcpMismatch := strings.NewReplacer("session.echo", "session", `"/restarted": false`, `"/restarted": true`).Replace(mcpSuite)
	old := buildCheckCLI(t, "./testdata/oldcli", "")
	hash := func(name string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(actionFile(t, name)))) }
	sha, oldSHA := hash(cli), hash(old)
	workspace := filepath.Join(tmp, "project with spaces")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	suite := filepath.Join(workspace, "test suite.json")
	const good = `{"version":1,"cases":[{"id":"env","args":["environment"]}]}`
	const partial = `{"version":1,"cases":[{"id":"env","args":["environment"]},{"id":"over","args":["overflow"]}]}`
	mismatch := `{"version":1,"cases":[
		{"id":"bad","args":["echo"],"expect":{"stdout":"wanted-text"},
		 "stdin":"\n::warning::payload\n\u0060\u0060\u0060</pre>\nATTACK=1\u001b[0m` + strings.Repeat("x", 128) + `hidden-tail"},
		{"id":"bytes.binary","args":["binary"]}]}`
	const rerun = "echo rerun > invoked"
	bash := "bash"
	if runtime.GOOS == "windows" {
		bash = filepath.Join(os.Getenv("ProgramFiles"), "Git", "bin", "bash.exe")
	}
	osName := map[string]string{"windows": "Windows", "linux": "Linux", "darwin": "macOS"}[runtime.GOOS]
	arch := map[string]string{"amd64": "X64", "arm64": "ARM64"}[runtime.GOARCH]
	asset := "smokepod_" + runtime.GOOS + "_" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		asset += ".exe"
	}
	const download = `curl() {
  [[ $1 == -q && "${!#}" == "https://github.com/peteretelej/smokepod/releases/download/v2.0.0-ci.1/$ASSET" ]] || return 1
  while [[ $# -gt 1 && $1 != --output ]]; do shift; done
  [[ $1 == --output ]] || return 1
  cat "$DOWNLOAD" > "$2"
  chmod 600 "$2"
  [[ "$TRANSPORT" != broken ]]
}
`
	type actionCase struct {
		name, document string
		override       map[string]string
		code           int
		message        string
	}
	cases := []actionCase{
		{"local", good, nil, 0, ""},
		{"mcp", mcpSuite, map[string]string{"target": mcpPeer}, 0, ""},
		{"download", good, map[string]string{"cli-path": ""}, 0, ""},
		{"transport", good, map[string]string{"cli-path": ""}, 3, "Cannot download"},
		{"bad hash", good, map[string]string{"cli-path": old}, 3, "SHA-256 mismatch"},
		{"old", good, map[string]string{"cli-path": old, "cli-sha256": oldSHA}, 3, "does not support check"},
		{"wrong version", good, map[string]string{"cli-version": "2.0.0-ci"}, 3, "version mismatch"},
		{"missing version", good, map[string]string{"cli-version": ""}, 3, "Pin cli-version"},
		{"latest", good, map[string]string{"cli-version": "latest"}, 3, "Pin cli-version"},
		{"substring", good, map[string]string{"cli-sha256": "0" + sha}, 3, "Pin cli-version"},
		{"missing cli", good, map[string]string{"cli-path": cli + "x"}, 3, "Invalid cli-path"},
		{"missing suite", good, map[string]string{"suite": ""}, 3, "Provide mode"},
		{"missing target", good, map[string]string{"target": ""}, 3, "Provide mode"},
		{"legacy install", good, map[string]string{"install": "false"}, 3, "Omit legacy"},
		{"legacy args", good, map[string]string{"target-args": "--record"}, 3, "Omit legacy"},
		{"legacy mode", good, map[string]string{"target-mode": "process"}, 3, "Omit legacy"},
		{"invalid previews", good, map[string]string{"log-previews": "yes"}, 3, "log-previews"},
		{"multiline rerun", good, map[string]string{"rerun-command": "run\nagain"}, 3, "rerun-command"},
		{"mismatch", mismatch, nil, 1, ""},
		{"preview", mismatch, map[string]string{"log-previews": "true"}, 1, ""},
		{"import", importSuite, map[string]string{"rerun-command": rerun}, 1, ""},
		{"mcp mismatch", mcpMismatch, map[string]string{"target": mcpPeer}, 1, ""},
		{"broken suite", "{}", nil, 2, ""},
		{"partial", partial, nil, 3, ""},
		{"summary error", good, nil, 3, "Cannot write step summary"},
	}
	if runtime.GOOS == "linux" {
		if _, err := exec.LookPath("shasum"); err == nil {
			cases = append(cases, actionCase{"Darwin tooling", good, map[string]string{"cli-path": ""}, 0, ""})
		}
	}
	var valid string
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(suite, []byte(tc.document), 0600); err != nil {
				t.Fatal(err)
			}
			runner, err := os.MkdirTemp(tmp, "runner temp ")
			if err != nil {
				t.Fatal(err)
			}
			output, summary, query := filepath.Join(runner, "output"), filepath.Join(runner, "summary"), filepath.Join(runner, "query")
			if tc.name == "summary error" {
				summary = runner
			}
			transport := "ok"
			if tc.name == "transport" {
				transport = "broken"
			}
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bash, "--noprofile", "--norc", "-eo", "pipefail", "-s")
			cmd.Stdin = strings.NewReader(download + steps[0].Run)
			cmd.Dir = workspace
			osName, arch, asset := osName, arch, asset
			if tc.name == "Darwin tooling" {
				osName, arch, asset = "macOS", "ARM64", "smokepod_darwin_arm64"
			}
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot"), "TMP=" + runner, "TEMP=" + runner, "HOME=" + runner,
				"GITHUB_ACTION_PATH=" + workspace, "GITHUB_WORKSPACE=" + workspace, "GITHUB_PATH=" + filepath.Join(runner, "paths"), "GITHUB_OUTPUT=" + output, "GITHUB_STEP_SUMMARY=" + summary,
				"RUNNER_OS=" + osName, "RUNNER_ARCH=" + arch, "RUNNER_TEMP=" + runner, "QUERY_MARK=" + query, "DOWNLOAD=" + cli, "ASSET=" + asset, "TRANSPORT=" + transport}
			inputs := map[string]string{"mode": "check", "cli-path": cli, "cli-version": version, "cli-sha256": sha, "suite": suite, "target": target}
			for k, v := range tc.override {
				inputs[k] = v
			}
			for k, v := range steps[0].Env {
				for name, input := range meta.Inputs {
					value, ok := inputs[name]
					if !ok {
						value = input.Default
					}
					v = strings.ReplaceAll(v, "${{ inputs."+name+" }}", value)
				}
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			data, err := cmd.CombinedOutput()
			log := string(data)
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.code || !strings.Contains(log, tc.message) {
				t.Fatalf("want exit %d, %q, got %v: %.1024s", tc.code, tc.message, err, log)
			}
			if strings.Contains(log, "::warning::") || strings.Contains(log, "\x1b") || strings.Contains(log, "\xff") || strings.Contains(log, "hidden-tail") {
				t.Fatalf("unsafe step log: %.1024q", log)
			}
			if tc.name != "preview" && (strings.Contains(log, "payload") || strings.Contains(log, "wanted-text") || strings.Contains(log, "--fromfile")) {
				t.Fatalf("unexpected preview: %.1024q", log)
			}
			if _, err := os.Stat(query); (tc.name == "old") != (err == nil) {
				t.Fatal("wrong preflight query order", err)
			}
			if _, err := os.Stat(filepath.Join(runner, "paths")); !os.IsNotExist(err) {
				t.Fatal("modified PATH")
			}
			files, err := os.ReadDir(workspace)
			if err != nil || len(files) != 1 || actionFile(t, suite) != tc.document {
				t.Fatal("modified workspace")
			}
			if tc.message != "" && tc.name != "summary error" {
				if _, err := os.Stat(output); !os.IsNotExist(err) {
					t.Fatal("unexpected report")
				}
				return
			}
			line, code, _ := strings.Cut(actionFile(t, output), "\n")
			if tc.name != "summary error" && code != fmt.Sprintf("check-status=%d\n", tc.code) || tc.name == "summary error" && code != "" {
				t.Fatal("unexpected status output", code)
			}
			name, ok := strings.CutPrefix(line, "report-path=")
			if !ok || strings.ContainsAny(name, "\r\n") || filepath.Dir(filepath.Dir(name)) != runner {
				t.Fatal(line)
			}
			var r smokepod.Report
			if err := json.Unmarshal([]byte(actionFile(t, name)), &r); err != nil || r.Version != 1 || (tc.code == 0 || tc.name == "summary error") != r.Passed() {
				t.Fatal(r, err)
			}
			if tc.name == "summary error" {
				return
			}
			if tc.name == "local" {
				valid = actionFile(t, name)
			}
			if tc.name == "mcp" {
				if len(r.Results) != 1 || r.Results[0].MCP == nil || len(r.Results[0].MCP.Launches) != 2 {
					t.Fatalf("unexpected MCP action report: %+v", r)
				}
				expectedPath := filepath.Join(runner, "mcp-expected.json")
				expectedDoc := fmt.Sprintf(`{"version":1,"runs":[{"os":%q,"arch":%q,"sha256":%q}]}`, r.OS, r.Arch, r.Target.SHA256)
				if err := os.WriteFile(expectedPath, []byte(expectedDoc), 0600); err != nil {
					t.Fatal(err)
				}
				set, err := smokepod.ValidateReports(smokepod.ReportOptions{Suite: suite, Expected: expectedPath, Reports: []string{name}})
				if err != nil || !set.Passed() {
					t.Fatalf("collector rejected MCP action report: %+v, %v", set, err)
				}
			}
			if tc.name == "partial" && (len(r.Results) != 1 || len(r.Errors) == 0 || r.Errors[0].Partial == nil) {
				t.Fatal("missing partial evidence")
			}
			body := actionFile(t, summary)
			if len(body) >= 1<<20 || body != actionFile(t, filepath.Join(filepath.Dir(name), "summary.md")) || !strings.Contains(body, "smokepod check") || strings.Contains(body, "::warning::") || strings.Contains(body, "```") || strings.Count(body, "</pre>") != 1 {
				t.Fatal("unsafe or missing summary", body)
			}
			require := func(text string, parts ...string) {
				t.Helper()
				for _, part := range parts {
					if !strings.Contains(text, part) {
						t.Fatalf("missing %q in %q", part, text)
					}
				}
			}
			switch tc.name {
			case "partial":
				require(body, "Reported case over", "execution error")
				require(log, "execution error")
				if strings.Contains(log, "over") {
					t.Fatal("unverified case in log", log)
				}
			case "mismatch", "preview":
				require(body, "fail bad", "fail bytes.binary", "expected", "observed", "payload", "wanted-text", "\\xff", "&lt;/pre&gt;")
				require(log, "bad", "bytes.binary", "stdout", "4 bytes")
				if tc.name == "preview" {
					require(log, "wanted-text", "payload", "\\xff")
				}
			case "import":
				require(log, "import.missing", "files/report", "6 bytes", "0 bytes")
				require(html.UnescapeString(body), "test suite.json:5", "--case 'import.missing'", "saved", rerun)
			case "mcp mismatch":
				for _, text := range []string{log, html.UnescapeString(body)} {
					require(text, "session", "step 1", "echo", "2 unrun")
				}
			}
		})
	}
	bad := filepath.Join(tmp, "unsupported.json")
	if valid == "" {
		return
	}
	if err := os.WriteFile(bad, []byte(strings.Replace(valid, `"version":1`, `"version":2`, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	runCheckCLI(t, cli, 3, "action-summary", bad, suite, target, "0")
}
