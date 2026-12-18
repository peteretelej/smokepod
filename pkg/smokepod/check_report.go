package smokepod

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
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

func (e *Evidence) matchesMessage(msg map[string]any) bool {
	raw, err := marshalMessage(msg)
	return err == nil && e != nil && *e == evidence("json", raw)
}

func (x MCPExchange) requestParams() (map[string]any, bool) {
	raw, err := strconv.Unquote(x.Request.Preview)
	if err != nil {
		return nil, false
	}
	msg, err := decodeFrame([]byte(raw))
	params, ok := msg["params"].(map[string]any)
	if x.Method == "tools/call" {
		params, ok = params["arguments"].(map[string]any)
	}
	return params, err == nil && ok && x.Request.matchesMessage(x.request(params))
}

// trimIncompleteUTF8 drops up to 3 trailing bytes of a split UTF-8 rune so
// preview decoding treats a mid-rune cut as truncation rather than bad UTF-8.
func trimIncompleteUTF8(s string) string {
	for i := len(s) - 1; i >= max(0, len(s)-3); i-- {
		if utf8.RuneStart(s[i]) {
			if !utf8.FullRuneInString(s[i:]) {
				return s[:i]
			}
			return s
		}
	}
	return s
}

// replyResult validates a complete reply or the visible envelope fields of a
// truncated preview. A fully decoded result object is returned for replay even
// when trailing envelope bytes exceeded previewBytes.
func (x MCPExchange) replyResult() (map[string]any, bool) {
	if x.Reply.Bytes <= previewBytes {
		raw, err := strconv.Unquote(x.Reply.Preview)
		if err != nil {
			return nil, false
		}
		msg, err := decodeFrame([]byte(raw))
		if _, method := msg["method"]; err != nil || method {
			return nil, false
		}
		reply := MCPExchange{Method: x.Method, ID: x.ID}
		result, err := reply.acceptReply(msg, []byte(raw))
		return result, err == nil && reply.Kind == x.Kind && (reply.ErrorCode == nil || x.ErrorCode != nil && *reply.ErrorCode == *x.ErrorCode)
	}
	raw, err := strconv.Unquote(strings.TrimSuffix(x.Reply.Preview, "..."))
	if err != nil {
		return nil, false
	}
	raw = trimIncompleteUTF8(raw)
	d := jsontext.NewDecoder(strings.NewReader(raw))
	t, err := d.ReadToken()
	if err != nil || t.Kind() != jsontext.KindBeginObject {
		return nil, false
	}
	seen := make(map[string]bool)
	var result map[string]any
	var hasJSONRPC, hasID, hasResult, hasError bool
	for {
		kind := d.PeekKind()
		if kind == jsontext.KindEndObject {
			if _, err := d.ReadToken(); err != nil {
				return nil, false
			}
			if !hasJSONRPC || !hasID || hasResult == hasError {
				return nil, false
			}
			if _, err := d.ReadToken(); err != io.EOF {
				return nil, false
			}
			return result, true
		}
		if kind == 0 {
			if _, err := d.ReadToken(); err == nil || !errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, false
			}
			return result, true
		}
		if kind != jsontext.KindString {
			return nil, false
		}
		keyToken, err := d.ReadToken()
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) {
				return result, true
			}
			return nil, false
		}
		key := keyToken.String()
		if seen[key] || key == "method" || key == "params" {
			return nil, false
		}
		seen[key] = true
		valKind := d.PeekKind()
		if valKind == 0 {
			if _, err := d.ReadToken(); err == nil || !errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, false
			}
			return result, true
		}
		switch key {
		case "jsonrpc":
			if valKind != jsontext.KindString {
				return nil, false
			}
			tok, err := d.ReadToken()
			if err != nil {
				if errors.Is(err, io.ErrUnexpectedEOF) {
					return result, true
				}
				return nil, false
			}
			if tok.String() != "2.0" {
				return nil, false
			}
			hasJSONRPC = true
		case "id":
			if valKind != jsontext.KindNumber {
				return nil, false
			}
			val, err := d.ReadValue()
			if err != nil {
				if errors.Is(err, io.ErrUnexpectedEOF) {
					return result, true
				}
				return nil, false
			}
			if int(d.InputOffset()) == len(raw) {
				return result, true
			}
			got, ok := rpcInteger(val)
			if !ok || got != x.ID {
				return nil, false
			}
			hasID = true
		case "result":
			if hasError || valKind != jsontext.KindBeginObject || x.Kind == "error" || x.ErrorCode != nil {
				return nil, false
			}
			hasResult = true
			var obj map[string]any
			if err := json.UnmarshalDecode(d, &obj, exactNumbers); err != nil {
				if errors.Is(err, io.ErrUnexpectedEOF) {
					return nil, true
				}
				return nil, false
			}
			wantKind := "result"
			if x.Method == "tools/call" {
				if err := validateToolResult(obj); err != nil {
					return nil, false
				}
				if obj["isError"] == true {
					wantKind = "toolError"
				}
			}
			if x.Kind != wantKind {
				return nil, false
			}
			result = obj
		case "error":
			if hasResult || valKind != jsontext.KindBeginObject || x.Kind != "error" || x.ErrorCode == nil {
				return nil, false
			}
			hasError = true
			var obj map[string]any
			if err := json.UnmarshalDecode(d, &obj, exactNumbers); err != nil {
				if errors.Is(err, io.ErrUnexpectedEOF) {
					return nil, true
				}
				return nil, false
			}
			code, number := rpcInteger(obj["code"])
			_, message := obj["message"].(string)
			if !number || !message || code != *x.ErrorCode {
				return nil, false
			}
		default:
			if err := d.SkipValue(); err != nil {
				if errors.Is(err, io.ErrUnexpectedEOF) {
					return result, true
				}
				return nil, false
			}
		}
	}
}

func (l MCPLaunch) validDiscovery(pageEnd int) bool {
	init := l.Exchanges[0]
	if !init.Request.matchesMessage(init.request(nil)) || !l.Initialized.matchesMessage(initializedNotification()) {
		return false
	}
	result, ok := init.replyResult()
	var negotiated MCPLaunch
	if !ok || result != nil && (negotiated.negotiate(result) != nil || negotiated.Server != l.Server || negotiated.Version != l.Version) {
		return false
	}
	discovery := newToolDiscovery()
	complete := true
	params := map[string]any{}
	for i := 1; i < pageEnd; i++ {
		x := l.Exchanges[i]
		if params != nil {
			if !x.Request.matchesMessage(x.request(params)) {
				return false
			}
		} else if x.Request.Bytes <= previewBytes {
			// A truncated page hid the cursor, but the next request can show it.
			got, ok := x.requestParams()
			cursor, _ := got["cursor"].(string)
			if !ok || len(got) != 1 || cursor == "" || discovery.cursors[cursor] {
				return false
			}
			discovery.cursors[cursor] = true
		}
		page, ok := x.replyResult()
		if !ok {
			return false
		}
		if page == nil {
			params = nil
			complete = false
			continue
		}
		cursor, err := discovery.page(page)
		if err != nil || (cursor == "") != (i+1 == pageEnd) {
			return false
		}
		params = map[string]any{"cursor": cursor}
	}
	for name := range discovery.names {
		if !slices.Contains(l.Tools, name) {
			return false
		}
	}
	return !complete || len(l.Tools) == len(discovery.names)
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

func platformPathIdentity(platform, name string) string {
	if platform == "windows" {
		return strings.ToUpper(strings.ReplaceAll(name, "\\", "/"))
	}
	return name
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
	var observed int64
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
			if !result.completeSessionObserved(c, r.Target, &observed) {
				return fmt.Errorf("incomplete MCP session for %q", c.ID)
			}
			launch = &result.MCP.Launches[0].Launch
		} else if result.MCP != nil || launch == nil || launch.PID <= 0 || launch.Path == "" || launch.SHA256 != r.Target.SHA256 ||
			result.Exit == nil || result.Signal != "" || !result.Stdout.hasBytes("bytes") || !result.Stderr.hasBytes("bytes") {
			return fmt.Errorf("incomplete command observation for %q", c.ID)
		} else if !r.validExit(*result.Exit, result.Status) {
			return fmt.Errorf("inconsistent exit for %q", c.ID)
		} else {
			observed += int64(result.Stdout.Bytes) + int64(result.Stderr.Bytes)
		}
		name := platformPathIdentity(r.OS, launch.Path)
		if staged[name] {
			return fmt.Errorf("reused staged executable for %q", c.ID)
		}
		staged[name] = true
		for path, req := range c.Files {
			got := result.Files[path]
			if !got.hasBytes("file") && got.Kind != "absent" && got.Kind != "directory" && got.Kind != "special" {
				return fmt.Errorf("missing file evidence for %q", c.ID)
			}
			if got.Kind == "file" {
				observed += int64(got.Bytes)
			}
			if result.Status == "pass" && (req.Absent && got.Kind != "absent" || !req.Absent && got.Kind != "file") {
				return fmt.Errorf("inconsistent file evidence for %q", c.ID)
			}
		}
		if observed > maxObservedBytes {
			return fmt.Errorf("observed byte limit exceeded")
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

const minPongWireBytes = int64(len(`{"id":0,"jsonrpc":"2.0","result":{}}`) + 1)

func (r CheckResult) completeSession(c SelectedCase, target TargetIdentity) bool {
	var observed int64
	return r.completeSessionObserved(c, target, &observed)
}

func (r CheckResult) completeSessionObserved(c SelectedCase, target TargetIdentity, observed *int64) bool {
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
			len(launch.Exchanges) < 3 || len(launch.Exchanges) > maxFrames ||
			launch.Pings+launch.Notifications+len(launch.Exchanges) > maxFrames ||
			len(launch.Tools) > maxTools || !slices.IsSorted(launch.Tools) ||
			!launch.Stderr.hasBytes("bytes") || !launch.Initialized.hasJSON(maxFrame) ||
			launch.Protocol != mcpVersion || launch.Server == "" || launch.Version == "" ||
			len(launch.Tools) == 0 {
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
		var inBytes int64
		outBytes := int64(launch.Initialized.Bytes) + 1 + int64(launch.Pings)*minPongWireBytes
		for j, x := range launch.Exchanges {
			if ids[x.ID] || x.ID < 0 || x.ID >= 1<<53 || !x.Request.hasJSON(maxFrame) || !x.Reply.hasJSON(maxFrame) ||
				(x.Kind == "error") != (x.ErrorCode != nil) || j < pageEnd && (x.Kind != "result" || x.Tool != "") {
				return false
			}
			ids[x.ID] = true
			inBytes += int64(x.Reply.Bytes) + 1
			outBytes += int64(x.Request.Bytes) + 1
		}
		if inBytes > maxStreamBytes || outBytes > maxStreamBytes {
			return false
		}
		*observed += inBytes + int64(launch.Stderr.Bytes)
		if *observed > maxObservedBytes {
			return false
		}
		if !launch.validDiscovery(pageEnd) {
			return false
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
				if _, ok := x.replyResult(); !ok {
					return false
				}
				if x.Request.Bytes <= previewBytes {
					if _, ok := x.requestParams(); !ok {
						return false
					}
				}
				call++
				for path, rule := range want.Files {
					e := got.Files[path]
					if !e.hasBytes("file") && e.Kind != "absent" && e.Kind != "directory" && e.Kind != "special" {
						return false
					}
					if e.Kind == "file" {
						*observed += int64(e.Bytes)
						if *observed > maxObservedBytes {
							return false
						}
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
