package smokepod

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func mcpTarget(t *testing.T) string {
	t.Helper()
	exe := filepath.Join(suiteTemp(t), "test peer.exe")
	if data, err := exec.Command("go", "build", "-o", exe, "./testdata/mcp").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	return exe
}

const echoStep = `{"call":"echo","arguments":{},"expect":{}}`

func mcpFixture(t *testing.T, mode, steps string) string {
	t.Helper()
	return checkSuite(t, fmt.Sprintf(`{"id":"session","input":{"mode":%q,"report":""},"steps":[%s]}`, mode, steps))
}

func TestMCPSession(t *testing.T) {
	target := mcpTarget(t)
	t.Setenv("LARGEFILE_BACKUP_DIR", "not inherited")
	t.Setenv("GITHUB_TOKEN", "not inherited")
	const steps = `
 {"call":"echo","arguments":{"x":9007199254740993,"flags":[false,0,""],"a/b~":"token"},"expect":{"values":{"/structuredContent/x":9007199254740993,"/restarted":false},"match":{"/content/0/text":"^id=abc id=def$"}},"capture":{"big":{"from":"/structuredContent/x"},"flag":{"from":"/structuredContent/flags/0"},"text":{"from":"/content/0/text","match":"^id=([a-z]+) ","group":1},"literal":{"from":"/token"},"escaped":{"from":"/structuredContent/a~1b~0"}}},
 {"write":{"path":"report","value":{"file":"binary"}}},
 {"restart":true},
 {"call":"echo","arguments":{"payload":[{"ref":"big"},{"ref":"flag"},{"v":{"ref":"text"}},{"ref":"literal"},{"ref":"escaped"}],"p":{"path":"report"}},"expect":{"files":{"report":{"file":"binary"}},"values":{"/structuredContent/payload":[9007199254740993,false,{"v":"abc"},{"ref":"token"},"token"],"/restarted":true},"match":{"/structuredContent/p":"report$"}}}`
	suite := checkSuite(t, `{"id":"a","input":{"report":"","mode":"stderr"},"steps":[`+steps+`],"expect":{"files":{"report":{"file":"binary"}}}},{"id":"b","steps":[{"call":"echo","arguments":{},"expect":{"values":{"/restarted":false}},"capture":{"big":{"from":"/restarted"}}}]}`)
	suiteWrite(t, suite, "binary", "ok\x00\xff\r\n")
	r, err := Check(t.Context(), CheckOptions{Target: target, Suite: suite})
	if err != nil || !r.Passed() || len(r.Results) != 2 {
		t.Fatalf("session: %v %+v", err, r)
	}
	m := r.Results[0].MCP
	if len(m.Steps) != 4 || len(m.Launches) != 2 || len(m.Steps[0].Captures) != 5 || m.Steps[1].Write.Bytes != 6 {
		t.Fatal(m)
	}
	for _, l := range m.Launches {
		if l.Pings != 2 || l.Notifications != 1 || l.Stderr.Bytes != 1<<20 || len(l.Exchanges) != 4 || !slices.Equal(l.Tools, []string{"echo", "other"}) {
			t.Fatal(l)
		}
		if _, err := os.Stat(l.Path); !os.IsNotExist(err) {
			t.Fatalf("process cleanup: %v", err)
		}
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*MCPSession){
		func(m *MCPSession) { m.Launches = m.Launches[:1] },
		func(m *MCPSession) { m.Steps = m.Steps[:2]; m.Unrun = 2 },
		func(m *MCPSession) { m.Steps[0].Captures = nil },
		func(m *MCPSession) { m.Launches[1].Exchanges[3].Reply = nil },
		func(m *MCPSession) { m.Launches[0].Exit = nil },
		func(m *MCPSession) { m.Launches[0].Exchanges[1].Kind = "error" },
		func(m *MCPSession) { m.Launches[0].Exchanges[3].Kind = "toolError" },
		func(m *MCPSession) { m.Steps[3].Files = map[string]Evidence{} },
	} {
		var clone Report
		if err := json.Unmarshal(data, &clone); err != nil || !clone.Passed() {
			t.Fatalf("round trip: %v %+v", err, clone)
		}
		mutate(clone.Results[0].MCP)
		if clone.Passed() {
			t.Fatal("accepted incomplete session")
		}
	}
	if report, err := Draft(t.Context(), DraftOptions{Case: "a", Target: target, Suite: suite, Out: filepath.Join(suiteTemp(t), "draft")}); err == nil || !strings.Contains(err.Error(), "literal") || len(report.Results) > 0 {
		t.Fatal("draft accepted a session")
	}
}

func TestMCPPreflight(t *testing.T) {
	dir := mcpFixture(t, "", echoStep+`,{"write":{"path":"report","value":{"file":"data"}}},`+echoStep)
	load := func() Inventory {
		t.Helper()
		inv, err := ResolveSuite(dir, "linux", "")
		if err != nil {
			t.Fatal(err)
		}
		return inv
	}
	if _, err := ResolveSuite(dir, "linux", ""); err == nil {
		t.Fatal("missing file accepted")
	}
	suiteWrite(t, dir, "data", "one")
	before := load()
	suiteWrite(t, dir, "data", "two")
	after := load()
	if before.PlanDigest == after.PlanDigest || after.References["data"] != digest([]byte("two")) {
		t.Fatal("missing step reference")
	}
	for _, pair := range [][2]string{
		{echoStep, echoStep + "," + echoStep},
		{`{"call":"echo","arguments":{"n":9007199254740992},"expect":{}}`, `{"call":"echo","arguments":{"n":9007199254740993},"expect":{}}`},
	} {
		dir = mcpFixture(t, "", pair[0])
		a := load()
		dir = mcpFixture(t, "", pair[1])
		if a.PlanDigest == load().PlanDigest {
			t.Fatal("step change not fingerprinted")
		}
	}
	for _, bad := range []string{
		strings.Repeat(echoStep+",", maxSteps) + echoStep,
		echoStep + `,{"restart":true},{"restart":true},` + echoStep,
		`{"call":"echo","arguments":{},"expect":{},"capture":{"id":{"from":"","match":"[","group":1}}}`,
		`{"call":"echo","arguments":{"a":{"ref":"a"}},"expect":{}}`,
		`{"call":"echo","arguments":{},"expect":{"match":{"/bad~":"x"}}}`,
		`{"call":"echo","arguments":{},"expect":{"files":{"REPORT":""}}}`,
	} {
		if _, err := ResolveSuite(mcpFixture(t, "", bad), "linux", ""); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	cases := `{"id":"a","steps":[{"call":"echo","arguments":{},"expect":{},"capture":{"id":{"from":""}}}]},{"id":"b","steps":[{"call":"echo","arguments":{"v":{"ref":"id"}},"expect":{}}]}`
	report, err := Check(t.Context(), CheckOptions{Suite: checkSuite(t, cases), Target: "./missing"})
	if err == nil || !strings.Contains(err.Error(), "earlier capture") || len(report.Results) != 0 {
		t.Fatalf("cross-case preflight: %v %+v", err, report)
	}
}

func TestMCPProtocol(t *testing.T) {
	exe := mcpTarget(t)
	for _, mode := range strings.Fields("init version capability missing-tool duplicate-tool cycle pages string-id wrong-id stale double duplicate both badreq baderror badnotify malformed invalid-utf8 partial empty nonbool badcontent oversized chatter stderr-overflow badexit restart hardlink huge-capture drop block hangexit") {
		t.Run(mode, func(t *testing.T) {
			steps := echoStep
			switch mode {
			case "restart", "badexit":
				steps += `,{"restart":true},` + echoStep
			case "hardlink":
				steps += `,{"write":{"path":"report","value":"overwritten"}},` + echoStep
			case "huge-capture":
				steps = `{"call":"echo","arguments":{},"expect":{},"capture":{"large":{"from":"/content/0/text"}}},{"call":"echo","arguments":{"many":[` + strings.Repeat(`{"ref":"large"},`, 9) + `0]},"expect":{}}`
			case "drop", "block":
				steps += "," + echoStep
			}
			ctx := t.Context()
			if mode == "block" || mode == "hangexit" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
			}
			start := time.Now()
			r, err := Check(ctx, CheckOptions{Suite: mcpFixture(t, mode, steps), Target: exe})
			if err == nil || len(r.Results) != 0 || len(r.Errors) != 1 || r.Errors[0].Partial == nil || r.Passed() {
				t.Fatalf("expected partial execution error: %v %+v", err, r)
			}
			p := r.Errors[0].Partial
			if p.MCP == nil || len(p.MCP.Launches) == 0 || !strings.Contains(err.Error(), "step") {
				t.Fatalf("missing launch: %v %+v", err, p)
			}
			if mode == "drop" || mode == "block" {
				if p.Files["report"].SHA256 != digest([]byte("committed")) || p.MCP.Unrun != 1 || len(p.MCP.Launches) != 1 || len(p.MCP.Launches[0].Exchanges) != 4 || p.MCP.Launches[0].Exchanges[3].Reply != nil {
					t.Fatalf("lost-write evidence: %v %+v", err, p)
				}
			}
			if mode == "restart" && len(p.MCP.Launches) != 2 || mode == "badexit" && len(p.MCP.Launches) != 1 {
				t.Fatalf("restart evidence: %v %+v", err, p)
			}
			if mode == "hardlink" && (!strings.Contains(err.Error(), "link") || p.MCP.Unrun != 1) {
				t.Fatalf("write: %v", err)
			}
			if mode == "missing-tool" && len(p.MCP.Launches[0].Exchanges) != 3 {
				t.Fatal("called undiscovered tool")
			}
			if mode == "huge-capture" && !strings.Contains(err.Error(), "expansion") {
				t.Fatal(err)
			}
			if time.Since(start) > 9*time.Second {
				t.Fatalf("unexpected timeout: %v", err)
			}
			if _, err := os.Stat(p.MCP.Launches[0].Path); !os.IsNotExist(err) {
				t.Fatal("workspace survived")
			}
		})
	}
	t.Run("descendant", func(t *testing.T) {
		dir := checkSuite(t, `{"id":"child","input":{"mode":"descendant","report":""},"steps":[`+echoStep+`],"expect":{"files":{"report":"committed"}}}`)
		r, err := Check(t.Context(), CheckOptions{Suite: dir, Target: exe})
		if err != nil || !r.Passed() {
			t.Fatal(err, r)
		}
	})
}

func TestMCPAssertions(t *testing.T) {
	target := mcpTarget(t)
	for _, tc := range []struct{ mode, expect, kind string }{
		{"tool", `"isError":true,"values":{"/content/0/text":"refused"}`, "toolError"},
		{"rpc", `"errorCode":-32002`, "error"},
	} {
		suite := checkSuite(t, fmt.Sprintf(`{"id":"rejected","input":{"mode":%q,"report":""},"steps":[{"call":"echo","arguments":{},"expect":{%s,"files":{"report":"error"}}}],"expect":{"files":{"report":"error"}}}`, tc.mode, tc.expect))
		r, err := Check(t.Context(), CheckOptions{Suite: suite, Target: target})
		if err != nil || !r.Passed() || r.Results[0].MCP.Launches[0].Exchanges[3].Kind != tc.kind {
			t.Fatal(err, r)
		}
	}
	for _, tc := range []struct{ mode, checks, field string }{
		{"", `"expect":{"values":{"/structuredContent/n":9007199254740992}}`, "values/structuredContent/n"},
		{"", `"expect":{"values":{"/structuredContent/n":"9007199254740993"}}`, "values/structuredContent/n"},
		{"", `"expect":{"match":{"/content/0/text":"^id=abc$"}}`, "match/content/0/text"},
		{"", `"expect":{},"capture":{"id":{"from":"/missing"}}`, "capture/id"},
		{"", `"expect":{},"capture":{"id":{"from":"/null"}}`, "capture/id"},
		{"", `"expect":{},"capture":{"id":{"from":"/content/0/text","match":"id=(...)","group":1}}`, "capture/id"},
		{"", `"expect":{},"capture":{"id":{"from":"/content/0/text","match":"^()id","group":1}}`, "capture/id"},
		{"tool", `"expect":{"files":{"report":"initial"}}`, "files/report"},
		{"rpc", `"expect":{"isError":true}`, "reply"},
		{"tool", `"expect":{"errorCode":-32002}`, "reply"},
		{"rpc", `"expect":{"errorCode":-1}`, "errorCode"},
	} {
		steps := `{"call":"echo","arguments":{"n":9007199254740993},` + tc.checks + "}," + echoStep
		if strings.Contains(tc.checks, "capture") {
			steps = strings.TrimSuffix(steps, echoStep) + `{"call":"echo","arguments":{"id":{"ref":"id"}},"expect":{}}`
		}
		r, err := Check(t.Context(), CheckOptions{Suite: mcpFixture(t, tc.mode, steps), Target: target})
		if err != nil || r.Passed() || len(r.Results) != 1 || r.Results[0].Status != "fail" || r.Results[0].MCP.Unrun != 1 || !slices.Contains(fields(r.Results[0]), "steps/1/"+tc.field) {
			t.Fatalf("%s: %v %+v", tc.field, err, r)
		}
		if tc.mode != "" && !slices.Contains(fields(r.Results[0]), "files/report") {
			t.Fatal("missed final change")
		}
	}
}
