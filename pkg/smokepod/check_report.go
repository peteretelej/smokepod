package smokepod

import (
	"bytes"
	"fmt"
	"maps"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// Report is the evidence for one native selection. Assertion failures are
// completed results. A run error can leave a partial observation instead.
type Report struct {
	Version int    `json:"version"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
	Inventory
	Target  TargetIdentity `json:"target"`
	Results []CheckResult  `json:"results"`
	Errors  []ReportError  `json:"errors"`
}

type TargetIdentity struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type Launch struct {
	TargetIdentity
	PID int `json:"pid"`
}

type CaseKey struct {
	ID       string `json:"id"`
	Variant  string `json:"variant"`
	Platform string `json:"platform"`
}

func (c SelectedCase) key() CaseKey { return CaseKey{c.ID, c.Variant, c.Platform} }

type CheckResult struct {
	CaseKey
	Status string `json:"status"`
	Observation
	Differences []Difference `json:"differences"`
}

type Observation struct {
	MCP    *MCPSession         `json:"mcp,omitempty"`
	Launch *Launch             `json:"launch,omitempty"`
	Exit   *int                `json:"exit,omitempty"`
	Signal string              `json:"signal,omitempty"`
	Stdout *Evidence           `json:"stdout,omitempty"`
	Stderr *Evidence           `json:"stderr,omitempty"`
	Files  map[string]Evidence `json:"files"`
}

// Evidence carries a bounded quoted preview. An observed absent file has
// kind "absent". An unobserved path has no entry in Files.
type Evidence struct {
	Kind    string `json:"kind"`
	Bytes   int    `json:"bytes"`
	SHA256  string `json:"sha256,omitempty"`
	Preview string `json:"preview,omitempty"`
}

type Difference struct {
	Field    string   `json:"field"`
	Expected Evidence `json:"expected"`
	Actual   Evidence `json:"actual"`
}

type ReportError struct {
	Stage   string       `json:"stage"`
	Message string       `json:"message"`
	Case    *CaseKey     `json:"case,omitempty"`
	Partial *Observation `json:"partial,omitempty"`
}

func newReport() Report {
	return Report{Version: 1, OS: runtime.GOOS, Arch: runtime.GOARCH, Inventory: Inventory{References: map[string]string{}, Cases: []SelectedCase{}}, Results: []CheckResult{}, Errors: []ReportError{}}
}

func (r *Report) issue(stage string, err error, key *CaseKey, partial *Observation) {
	message := strings.ToValidUTF8(err.Error(), "?")
	r.Errors = append(r.Errors, ReportError{Stage: stage, Message: suiteExcerpt(message, 1024), Case: key, Partial: partial})
}

// InvalidCheck builds the same error envelope for CLI usage failures that
// occur before the package can resolve a suite.
func InvalidCheck(err error) Report {
	r := newReport()
	r.issue("configuration", err, nil, nil)
	return r
}

const previewBytes = 128

func evidence(kind string, data []byte) Evidence {
	e := Evidence{Kind: kind}
	if kind == "file" || kind == "bytes" || kind == "json" || kind == "pattern" {
		e.Bytes = len(data)
		e.SHA256 = digest(data)
		e.Preview = strconv.QuoteToASCII(string(data[:min(previewBytes, len(data))]))
		if len(data) > previewBytes {
			e.Preview += "..."
		}
	}
	return e
}

func (r *CheckResult) compare(field, wantKind string, want []byte, kind string, data []byte) *Evidence {
	equal := wantKind == kind && bytes.Equal(want, data)
	actual := evidence(kind, data)
	if !equal {
		r.Differences = append(r.Differences, Difference{field, evidence(wantKind, want), actual})
	}
	return &actual
}

func (e *Evidence) hasBytes(kind string) bool {
	if e == nil || e.Kind != kind || e.Bytes < 0 || e.Bytes > maxReferenceBytes || !sha256Token.MatchString(e.SHA256) || len(e.Preview) > 520 {
		return false
	}
	preview := e.Preview
	if e.Bytes > previewBytes {
		var truncated bool
		preview, truncated = strings.CutSuffix(preview, "...")
		if !truncated {
			return false
		}
	}
	raw, err := strconv.Unquote(preview)
	return err == nil && len(raw) == min(e.Bytes, previewBytes) && strconv.QuoteToASCII(raw) == preview && (e.Bytes > previewBytes || digest([]byte(raw)) == e.SHA256)
}

func (e *Evidence) hasJSON(limit int) bool {
	return e.hasBytes("json") && e.Bytes > 0 && e.Bytes <= limit
}

// Only complete previews can go back through the wire decoder.
func (x MCPExchange) validFrames() bool {
	if !x.Request.hasJSON(maxFrame) || !x.Reply.hasJSON(maxFrame) {
		return false
	}
	if x.Request.Bytes <= previewBytes {
		raw, err := strconv.Unquote(x.Request.Preview)
		if err != nil {
			return false
		}
		msg, err := decodeFrame([]byte(raw))
		id, ok := rpcInteger(msg["id"])
		params, object := msg["params"].(map[string]any)
		_, result := msg["result"]
		_, failure := msg["error"]
		if err != nil || !ok || id != x.ID || msg["method"] != x.Method || !object || result || failure {
			return false
		}
		if x.Method == "tools/call" {
			if _, ok := params["arguments"].(map[string]any); !ok || params["name"] != x.Tool {
				return false
			}
		}
	}
	if x.Reply.Bytes > previewBytes {
		return true
	}
	raw, err := strconv.Unquote(x.Reply.Preview)
	if err != nil {
		return false
	}
	msg, err := decodeFrame([]byte(raw))
	if _, method := msg["method"]; err != nil || method {
		return false
	}
	reply := MCPExchange{Method: x.Method, ID: x.ID}
	_, err = reply.acceptReply(msg, []byte(raw))
	return err == nil && reply.Kind == x.Kind && (reply.ErrorCode == nil || x.ErrorCode != nil && *reply.ErrorCode == *x.ErrorCode)
}

func (r Report) validExit(code int, status string) bool {
	if r.OS != "windows" || status == "pass" {
		return code >= 0 && code <= 255
	}
	// The Windows runner converts the unsigned process status to a native int.
	if r.Arch == "386" {
		return code >= math.MinInt32 && code <= math.MaxInt32
	}
	return code >= 0 && int64(code) <= math.MaxUint32
}

func (r Report) complete() error {
	if r.Version != 1 || !suitePlatform(r.OS) || r.Arch == "" || !sha256Token.MatchString(r.SuiteDigest) || !sha256Token.MatchString(r.PlanDigest) || r.Target.Path == "" || !sha256Token.MatchString(r.Target.SHA256) {
		return fmt.Errorf("incomplete report identity")
	}
	if r.References == nil || r.Errors == nil || len(r.Errors) != 0 || len(r.Cases) == 0 || len(r.Results) != len(r.Cases) {
		return fmt.Errorf("incomplete selection")
	}
	seen := make(map[CaseKey]bool)
	staged := make(map[string]bool)
	for i, c := range r.Cases {
		result := r.Results[i]
		if c.Platform != r.OS || c.ID == "" || seen[c.key()] || c.key() != result.CaseKey {
			return fmt.Errorf("unexpected or duplicate result for %q", c.ID)
		}
		seen[c.key()] = true
		if c.Files == nil || result.Files == nil || len(result.Files) != len(c.Files) || result.Differences == nil {
			return fmt.Errorf("incomplete observation for %q", c.ID)
		}
		launch := result.Launch
		if len(c.Steps) > 0 {
			if !result.completeSession(c, r.Target) {
				return fmt.Errorf("incomplete MCP session for %q", c.ID)
			}
			launch = &result.MCP.Launches[0].Launch
		} else if result.MCP != nil || launch == nil || launch.PID <= 0 || launch.Path == "" || launch.SHA256 != r.Target.SHA256 ||
			result.Exit == nil || result.Signal != "" || !result.Stdout.hasBytes("bytes") || !result.Stderr.hasBytes("bytes") {
			return fmt.Errorf("incomplete command observation for %q", c.ID)
		} else if !r.validExit(*result.Exit, result.Status) {
			return fmt.Errorf("inconsistent exit for %q", c.ID)
		}
		name := launch.Path
		if r.OS == "windows" {
			name = strings.ToUpper(strings.ReplaceAll(name, "\\", "/"))
		}
		if staged[name] {
			return fmt.Errorf("reused staged executable for %q", c.ID)
		}
		staged[name] = true
		for path, req := range c.Files {
			got := result.Files[path]
			if !got.hasBytes("file") && got.Kind != "absent" && got.Kind != "directory" && got.Kind != "special" {
				return fmt.Errorf("missing file evidence for %q", c.ID)
			}
			if result.Status == "pass" && (req.Absent && got.Kind != "absent" || !req.Absent && got.Kind != "file") {
				return fmt.Errorf("inconsistent file evidence for %q", c.ID)
			}
		}
		if result.Status != "pass" && result.Status != "fail" || (result.Status == "pass") != (len(result.Differences) == 0) {
			return fmt.Errorf("inconsistent grade for %q", c.ID)
		}
	}
	return nil
}

// Passed requires a complete, nonempty run without mismatches or errors.
func (r Report) Passed() bool {
	if r.complete() != nil {
		return false
	}
	for _, result := range r.Results {
		if result.Status != "pass" {
			return false
		}
	}
	return true
}

func (r CheckResult) completeSession(c SelectedCase, target TargetIdentity) bool {
	m := r.MCP
	if m == nil || len(m.Launches) == 0 || len(m.Steps) == 0 || len(m.Steps) > len(c.Steps) || m.Unrun != len(c.Steps)-len(m.Steps) ||
		r.Launch != nil || r.Exit != nil || r.Signal != "" || r.Stdout != nil || r.Stderr != nil {
		return false
	}
	prefix := fmt.Sprintf("steps/%d/", len(m.Steps))
	stopped := false
	for _, d := range r.Differences {
		if !strings.HasPrefix(d.Field, "steps/") {
			continue
		}
		if !strings.HasPrefix(d.Field, prefix) || m.Steps[len(m.Steps)-1].Kind != "call" {
			return false
		}
		stopped = true
	}
	if m.Unrun != 0 && !stopped {
		return false
	}
	step := 0
	for i, launch := range m.Launches {
		if launch.PID <= 0 || launch.Path == "" || launch.Path != m.Launches[0].Path || launch.SHA256 != target.SHA256 || launch.Exit == nil || *launch.Exit != 0 || launch.Signal != "" ||
			launch.Pings < 0 || launch.Notifications < 0 || launch.Pings > maxFrames || launch.Notifications > maxFrames ||
			len(launch.Tools) > maxTools || !slices.IsSorted(launch.Tools) ||
			!launch.Stderr.hasBytes("bytes") || launch.Protocol != mcpVersion || launch.Server == "" || launch.Version == "" ||
			!launch.Initialized.hasJSON(maxFrame) || len(launch.Tools) == 0 || len(launch.Exchanges) < 3 {
			return false
		}
		for j, name := range launch.Tools {
			if name == "" || len(name) > 128 || j > 0 && launch.Tools[j-1] == name {
				return false
			}
		}
		pageEnd := 1
		for pageEnd < len(launch.Exchanges) && launch.Exchanges[pageEnd].Method == "tools/list" {
			pageEnd++
		}
		if launch.Exchanges[0].Method != "initialize" || pageEnd < 2 || pageEnd > maxPages+1 {
			return false
		}
		ids := map[int64]bool{}
		for j, x := range launch.Exchanges {
			if ids[x.ID] || x.ID < 0 || x.ID >= 1<<53 || !x.validFrames() ||
				(x.Kind == "error") != (x.ErrorCode != nil) || j < pageEnd && (x.Kind != "result" || x.Tool != "") {
				return false
			}
			ids[x.ID] = true
		}
		call := pageEnd
		if step >= len(m.Steps) || (i > 0) != (m.Steps[step].Kind == "restart") {
			return false
		}
		for step < len(m.Steps) && m.Steps[step].Launch == i+1 {
			got, want := m.Steps[step], c.Steps[step]
			if got.Index != step+1 || got.Name != want.Name || got.Kind != want.Kind || got.Files == nil || got.Captures == nil || len(got.Files) != len(want.Files) ||
				(got.Kind == "write") != (got.Write != nil) || got.Kind != "call" && len(got.Captures) > 0 {
				return false
			}
			switch got.Kind {
			case "restart":
				if call != pageEnd {
					return false
				}
			case "write":
				if !got.Write.hasBytes("file") {
					return false
				}
			case "call":
				if call >= len(launch.Exchanges) {
					return false
				}
				x := launch.Exchanges[call]
				if x.Method != "tools/call" || x.Tool != got.Name || !slices.Contains(launch.Tools, x.Tool) || (x.Kind != "result" && x.Kind != "toolError" && x.Kind != "error") {
					return false
				}
				call++
				for path, rule := range want.Files {
					e := got.Files[path]
					if !e.hasBytes("file") && e.Kind != "absent" && e.Kind != "directory" && e.Kind != "special" {
						return false
					}
					if r.Status == "pass" && (rule.Absent && e.Kind != "absent" || !rule.Absent && e.Kind != "file") {
						return false
					}
				}
				if r.Status == "pass" || step+1 < len(m.Steps) {
					if x.Kind != want.Reply || (x.ErrorCode == nil) != (want.ErrorCode == nil) || x.ErrorCode != nil && *x.ErrorCode != *want.ErrorCode ||
						!slices.Equal(slices.Sorted(maps.Keys(got.Captures)), want.Captures) {
						return false
					}
					for _, name := range want.Captures {
						value := got.Captures[name]
						if !value.hasJSON(maxCaptureBytes) {
							return false
						}
					}
				}
			default:
				return false
			}
			step++
		}
		if call == pageEnd || call != len(launch.Exchanges) {
			return false
		}
	}
	return step == len(m.Steps)
}
