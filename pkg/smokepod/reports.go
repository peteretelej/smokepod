package smokepod

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// ReportOptions names the trusted suite, independent run selection and evidence files.
type ReportOptions struct {
	Suite    string
	Expected string
	Reports  []string
}

// ReportSet keeps completed mismatches and partial runs separate from collection errors.
type ReportSet struct {
	Version int      `json:"version"`
	Reports []Report `json:"reports"`
	Errors  []string `json:"errors"`
}

func (s ReportSet) Passed() bool {
	return s.Version == 1 && len(s.Reports) != 0 && len(s.Errors) == 0 &&
		!slices.ContainsFunc(s.Reports, func(r Report) bool { return !r.Passed() })
}

type expectedRun struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	SHA256 string `json:"sha256"`
	Case   string `json:"case,omitempty"`
}

type runKey struct {
	os, arch, target, plan string
}

const maxReports = 32

var sha256Token = regexp.MustCompile("^[0-9a-f]{64}$")

// ValidateReports reconciles the original runs without executing the target.
// A complete selection with assertion failures has a nil error and fails Passed.
func ValidateReports(opts ReportOptions) (ReportSet, error) {
	set := ReportSet{Version: 1, Reports: []Report{}, Errors: []string{}}
	configError := func(err error) (ReportSet, error) {
		set.Errors = append(set.Errors, err.Error())
		return set, &UsageError{err}
	}
	if len(opts.Reports) == 0 || len(opts.Reports) > maxReports || slices.Contains(opts.Reports, "") {
		return configError(fmt.Errorf("provide 1 to %d report paths", maxReports))
	}
	var doc struct {
		Version int           `json:"version"`
		Runs    []expectedRun `json:"runs"`
	}
	if _, err := readDocument(opts.Expected, maxSuiteBytes, &doc); err != nil {
		return configError(fmt.Errorf("expected selection: %s", suiteExcerpt(err.Error(), 1024)))
	}
	if doc.Version != 1 || len(doc.Runs) == 0 || len(doc.Runs) > maxReports {
		return configError(fmt.Errorf("expected version 1 and 1 to %d runs", maxReports))
	}
	found := make(map[runKey]int)
	remaining := int64(64 << 20)
	for _, path := range opts.Reports {
		var r Report
		n, err := readDocument(path, min(maxReportBytes, remaining), &r)
		remaining -= n
		if err != nil {
			set.Errors = append(set.Errors, fmt.Sprintf("report %s: %s", suiteName(path), suiteExcerpt(err.Error(), 1024)))
			continue
		}
		key := runKey{r.OS, r.Arch, r.Target.SHA256, r.PlanDigest}
		if _, duplicate := found[key]; duplicate {
			set.Errors = append(set.Errors, fmt.Sprintf("duplicate run in %s", suiteName(path)))
		} else {
			found[key] = len(set.Reports)
		}
		set.Reports = append(set.Reports, r)
	}
	// Keep at most one resolved suite's fixture bytes live at a time.
	seen := make(map[runKey]bool)
	for i, run := range doc.Runs {
		if !nativeArch(run.OS, run.Arch) || !sha256Token.MatchString(run.SHA256) {
			return configError(fmt.Errorf("runs[%d]: invalid platform, architecture or SHA-256", i))
		}
		suite, err := resolveSuite(opts.Suite, run.OS, run.Case)
		if err != nil {
			return configError(fmt.Errorf("runs[%d]: %w", i, err))
		}
		key := runKey{run.OS, run.Arch, run.SHA256, suite.Inventory.PlanDigest}
		if seen[key] {
			return configError(fmt.Errorf("runs[%d]: duplicate requested run", i))
		}
		seen[key] = true
		index, ok := found[key]
		if !ok {
			set.Errors = append(set.Errors, fmt.Sprintf("runs[%d]: missing report for %s/%s target %s plan %s", i, key.os, key.arch, key.target, key.plan))
		} else if err := set.Reports[index].validate(suite); err != nil {
			set.Errors = append(set.Errors, fmt.Sprintf("runs[%d]: %s", i, suiteExcerpt(err.Error(), 1024)))
		}
		delete(found, key)
	}
	if len(found) != 0 {
		set.Errors = append(set.Errors, fmt.Sprintf("%d unexpected runs", len(found)))
	}
	if len(set.Errors) > 0 {
		return set, errors.New(set.Errors[0])
	}
	return set, nil
}

func nativeArch(os, arch string) bool {
	switch arch {
	case "amd64", "arm64":
		return suitePlatform(os)
	case "386":
		return os == "linux" || os == "windows"
	case "arm", "loong64", "mips", "mips64", "mips64le", "mipsle", "ppc64", "ppc64le", "riscv64", "s390x":
		return os == "linux"
	}
	return false
}

// ReadCheckReport validates a single local check for display. A run error
// can leave a partial report. Use ValidateReports for independent collection.
func ReadCheckReport(path string, opts CheckOptions) (Report, error) {
	var r Report
	if _, err := readDocument(path, maxReportBytes, &r); err != nil {
		return r, err
	}
	if r.Version != 1 || r.OS != runtime.GOOS || r.Arch != runtime.GOARCH {
		return r, fmt.Errorf("unsupported report version or platform")
	}
	if len(r.Errors) > 0 {
		return r, nil
	}
	suite, err := resolveSuite(opts.Suite, r.OS, opts.Case)
	if err != nil {
		return r, err
	}
	target, err := openExecutable(opts.Target, nil)
	if err != nil || r.Target != target.TargetIdentity {
		return r, fmt.Errorf("target identity mismatch")
	}
	return r, r.validate(suite)
}

// CaseSource locates a selected case's id key and preserves literal CLI arguments.
type CaseSource struct {
	Path string
	Line int
	Args []string
}

// CaseSources returns display details for a validated report only while the
// original suite bytes are available. Lines are one-based.
func (r Report) CaseSources(suite string) map[string]CaseSource {
	if len(r.Errors) != 0 || len(r.Cases) == 0 || r.SuiteDigest == "" {
		return nil
	}
	root, name, err := openLocalPath(suite)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	if name == "" {
		name = "suite.json"
		suite = filepath.Join(suite, name)
	}
	data, err := readSuiteFile(root, name, maxSuiteBytes)
	if err != nil || digest(data) != r.SuiteDigest {
		return nil
	}
	doc, err := decodeSuite(data)
	if err != nil || len(doc.idLines) != len(doc.Cases) {
		return nil
	}
	sources := make(map[string]CaseSource, len(r.Cases))
	selected := r.Cases
	for i, c := range doc.Cases {
		if len(selected) != 0 && c.ID == selected[0].ID {
			sources[c.ID] = CaseSource{Path: suite, Line: doc.idLines[i], Args: c.Args}
			selected = selected[1:]
		}
	}
	if len(sources) != len(r.Cases) {
		return nil
	}
	return sources
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int64
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if int64(b.buf.Len())+int64(len(p)) > b.limit {
		return 0, fmt.Errorf("encoded document exceeds byte limit")
	}
	return b.buf.Write(p)
}

const (
	maxReportLaunches    = maxSuiteCases * maxSteps
	maxReportSteps       = 2 * maxSuiteCases * maxSteps
	maxReportExchanges   = 65536
	maxReportDifferences = 65536
)

func readDocument(path string, limit int64, dst any) (int64, error) {
	root, name, err := openLocalPath(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	raw, err := readSuiteFile(root, name, limit)
	if err != nil {
		return 0, err
	}
	n := int64(len(raw))
	var keys [25]string
	var totalLaunches, totalSteps, totalExchanges, totalDifferences int
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	for tokens := 0; ; tokens++ {
		token, err := dec.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return n, err
		}
		depth := dec.StackDepth()
		if token.Kind() == jsontext.KindNull || depth > 24 || tokens >= 2<<20 {
			return n, fmt.Errorf("unexpected null or excessive document complexity")
		}
		if depth > 0 {
			if k, size := dec.StackIndex(depth); k == jsontext.KindBeginObject && size%2 == 1 {
				keys[depth] = token.String()
			}
		}
		kind := token.Kind()
		if kind == jsontext.KindEndObject || kind == jsontext.KindEndArray {
			continue
		}
		parent := depth
		if kind == jsontext.KindBeginObject || kind == jsontext.KindBeginArray {
			parent = depth - 1
		}
		if parent >= 2 {
			if k, size := dec.StackIndex(parent); k == jsontext.KindBeginArray {
				field := keys[parent-1]
				arrayLimit := maxSuiteCases
				switch field {
				case "runs":
					arrayLimit = maxReports
				case "launches", "steps", "captures":
					arrayLimit = maxSteps
				case "tools":
					arrayLimit = maxTools
				case "exchanges":
					arrayLimit = maxFrames
				case "differences":
					arrayLimit = maxSuiteTokens / 2
				}
				if size > int64(arrayLimit) {
					return n, fmt.Errorf("too many entries in document")
				}
				switch field {
				case "launches":
					totalLaunches++
					if totalLaunches > maxReportLaunches {
						return n, fmt.Errorf("too many entries in document")
					}
				case "steps":
					totalSteps++
					if totalSteps > maxReportSteps {
						return n, fmt.Errorf("too many entries in document")
					}
				case "exchanges":
					totalExchanges++
					if totalExchanges > maxReportExchanges {
						return n, fmt.Errorf("too many entries in document")
					}
				case "differences":
					totalDifferences++
					if totalDifferences > maxReportDifferences {
						return n, fmt.Errorf("too many entries in document")
					}
				}
			}
		}
	}
	if err := json.Unmarshal(raw, dst, json.RejectUnknownMembers(true)); err != nil {
		return n, err
	}
	// Re-encoding detects omitted required zero values and explicitly empty
	// optional fields. Preserve integer tokens, including large request IDs.
	encoded := limitedBuffer{limit: n}
	if err := json.MarshalWrite(&encoded, dst); err != nil {
		return n, err
	}
	a, b := jsontext.Value(raw), jsontext.Value(encoded.buf.Bytes())
	if a.Format(jsontext.ReorderRawObjects(true)) != nil || b.Format(jsontext.ReorderRawObjects(true)) != nil || !bytes.Equal(a, b) {
		return n, fmt.Errorf("missing required field or noncanonical field value")
	}
	return n, nil
}

func (r Report) validate(suite *resolvedSuite) error {
	if err := r.complete(); err != nil {
		return err
	}
	if !reflect.DeepEqual(r.Inventory, suite.Inventory) {
		return fmt.Errorf("suite, references or selected cases differ")
	}
	for i, c := range suite.Cases {
		if !r.Results[i].consistent(c, r.Target.Path) {
			return fmt.Errorf("inconsistent evidence for %q", c.ID)
		}
	}
	return nil
}

func (r CheckResult) consistent(c resolvedCase, target string) bool {
	diffs := make(map[string]Difference)
	for _, d := range r.Differences {
		if _, exists := diffs[d.Field]; exists || d.Expected == d.Actual {
			return false
		}
		diffs[d.Field] = d
	}
	if !diffsMatchFiles(diffs, "", r.Files, c.Expected) {
		return false
	}
	staged := func(actual string) bool {
		nominated := target
		if r.Platform == "windows" {
			actual = strings.ReplaceAll(actual, "\\", "/")
			nominated = strings.ReplaceAll(target, "\\", "/")
		}
		absolute := func(name string) bool {
			if r.Platform == "windows" {
				if len(name) < 4 || name[1] != ':' || !strings.Contains("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ", name[:1]) {
					return false
				}
				name = name[2:]
			}
			return path.IsAbs(name) && name == path.Clean(name) && !strings.ContainsRune(name, 0)
		}
		return absolute(nominated) && absolute(actual) &&
			platformPathIdentity(r.Platform, actual) != platformPathIdentity(r.Platform, nominated) &&
			strings.HasSuffix(actual, "/bin/"+path.Base(nominated)) &&
			strings.HasPrefix(path.Base(path.Dir(path.Dir(actual))), "smokepod-")
	}
	if r.MCP == nil {
		return staged(r.Launch.Path) &&
			diffMatches(diffs, "exit", Evidence{Kind: "exit", Preview: strconv.Itoa(c.Exit)}, Evidence{Kind: "exit", Preview: strconv.Itoa(*r.Exit)}) &&
			diffMatches(diffs, "stdout", evidence("bytes", c.Stdout), *r.Stdout) &&
			diffMatches(diffs, "stderr", evidence("bytes", c.Stderr), *r.Stderr) && len(diffs) == 0
	}
	executable := r.MCP.Launches[0].Path
	if !staged(executable) {
		return false
	}
	if r.Platform == "windows" {
		executable = strings.ReplaceAll(executable, "\\", "/")
	}
	work := path.Dir(path.Dir(executable)) + "/work/"
	argumentPath := func(name string) (string, error) {
		if r.Platform == "windows" {
			return strings.ReplaceAll(work+name, "/", "\\"), nil
		}
		return work + name, nil
	}
	replay := mcpCase{c: c, values: map[string]jsontext.Value{}}
	truncated := make(map[string]Evidence)
	call := 0
	for i, step := range r.MCP.Steps {
		spec := c.sequence[i]
		switch step.Kind {
		case "restart":
			call = 0
			continue
		case "write":
			if *step.Write != evidence("file", spec.replacement) {
				return false
			}
			continue
		}
		// completeSession paired the steps and calls on each connection.
		exchanges := r.MCP.Launches[step.Launch-1].Exchanges
		for exchanges[call].Method != "tools/call" {
			call++
		}
		x := exchanges[call]
		call++
		args, err := spec.arguments(replay.values, truncated, argumentPath)
		if err != nil || !x.matchesCall(args) {
			return false
		}
		before := len(diffs)
		prefix := fmt.Sprintf("steps/%d/", i+1)
		if !diffsMatchFiles(diffs, prefix, step.Files, spec.expected) {
			return false
		}
		filesPassed := before == len(diffs)
		result, ok := x.replyResult()
		observed := MCPStep{Index: i + 1, Captures: map[string]Evidence{}}
		replay.result.Differences = nil
		if !ok || replay.grade(context.Background(), &observed, result, x, filesPassed) != nil {
			return false
		}
		for _, d := range replay.result.Differences {
			if !diffMatches(diffs, d.Field, d.Expected, d.Actual) {
				return false
			}
		}
		if result != nil || x.ErrorCode != nil || spec.Expect.ErrorCode != nil {
			if !maps.Equal(observed.Captures, step.Captures) {
				return false
			}
			continue
		}
		if !validPartialReply(spec, prefix, diffs, step, replay.values, truncated, filesPassed && len(replay.result.Differences) == 0) {
			return false
		}
	}
	return len(diffs) == 0
}

func (x MCPExchange) matchesCall(args map[string]any) bool {
	// Let the wire encoder locate the first truncated capture in argument
	// order. Its preview covers the rest of the request preview. Every
	// substitution, including repeated references, contributes to the size.
	var start, extra int
	var firstPreview string
	partial := json.MarshalToFunc(func(e *jsontext.Encoder, value Evidence) error {
		if err := e.WriteToken(jsontext.Null); err != nil {
			return err
		}
		if extra == 0 {
			start = int(e.OutputOffset()) - len("null")
			firstPreview = value.Preview
		}
		extra += value.Bytes - len("null")
		return nil
	})
	raw, err := marshalMessage(x.request(args), json.WithMarshalers(partial))
	if err != nil || len(raw)+extra != x.Request.Bytes {
		return false
	}
	if extra == 0 {
		return *x.Request == evidence("json", raw)
	}
	capture, err := strconv.Unquote(strings.TrimSuffix(firstPreview, "..."))
	if err != nil || len(capture) != previewBytes {
		return false
	}
	prefix := string(raw[:min(start, previewBytes)]) + capture
	return x.Request.Preview == strconv.QuoteToASCII(prefix[:previewBytes])+"..."
}

func validPartialReply(spec suiteStep, prefix string, diffs map[string]Difference, step MCPStep, values map[string]jsontext.Value, truncated map[string]Evidence, canCapture bool) bool {
	failed := make(map[string]bool)
	for field, d := range diffs {
		suffix, ok := strings.CutPrefix(field, prefix)
		if !ok {
			continue
		}
		if !validReplyDifference(spec, suffix, d) {
			return false
		}
		if name, ok := strings.CutPrefix(suffix, "capture/"); ok {
			failed[name] = true
		} else {
			canCapture = false
		}
		delete(diffs, field)
	}
	if !canCapture {
		return len(step.Captures) == 0 && len(failed) == 0
	}
	if len(step.Captures)+len(failed) != len(spec.Capture) {
		return false
	}
	for name, value := range step.Captures {
		capture, ok := spec.Capture[name]
		if !ok || failed[name] || !value.hasJSON(maxCaptureBytes) {
			return false
		}
		if value.Bytes > previewBytes {
			if capture.pattern != nil {
				raw, err := strconv.Unquote(strings.TrimSuffix(value.Preview, "..."))
				if err != nil || !strings.HasPrefix(raw, `"`) {
					return false
				}
			}
			truncated[name] = value
			continue
		}
		raw, err := strconv.Unquote(value.Preview)
		v := jsontext.Value(raw)
		if err != nil || !v.IsValid() || v.Kind() == jsontext.KindNull {
			return false
		}
		if capture.pattern != nil {
			var text string
			if v.Kind() != jsontext.KindString || json.Unmarshal(v, &text) != nil || text == "" {
				return false
			}
		}
		values[name] = v
	}
	return true
}

func diffMatches(diffs map[string]Difference, field string, want, got Evidence) bool {
	d, ok := diffs[field]
	delete(diffs, field)
	if want == got {
		return !ok
	}
	return ok && d.Expected == want && d.Actual == got
}

func diffsMatchFiles(diffs map[string]Difference, prefix string, files map[string]Evidence, expected map[string][]byte) bool {
	for name, got := range files {
		want := Evidence{Kind: "absent"}
		if data, ok := expected[name]; ok {
			want = evidence("file", data)
		}
		if got.Kind != "file" && got != (Evidence{Kind: got.Kind}) || !diffMatches(diffs, prefix+"files/"+name, want, got) {
			return false
		}
	}
	return true
}

func validReplyDifference(spec suiteStep, field string, d Difference) bool {
	if name, ok := strings.CutPrefix(field, "capture/"); ok {
		capture, declared := spec.Capture[name]
		if !declared || d.Expected != capture.sourceEvidence() || d.Actual != (Evidence{Kind: d.Actual.Kind}) {
			return false
		}
		switch d.Actual.Kind {
		case "missing", "null":
			return true
		case "non-string", "unmatched", "ambiguous", "empty group":
			return capture.pattern != nil
		}
		return false
	}
	if d.Actual != (Evidence{Kind: "missing"}) && !d.Actual.hasJSON(maxFrame) {
		return false
	}
	if key, ok := strings.CutPrefix(field, "match"); ok {
		pattern, declared := spec.Expect.Match[jsontext.Pointer(key)]
		return declared && d.Expected == evidence("pattern", []byte(pattern))
	}
	key, ok := strings.CutPrefix(field, "values")
	value, declared := spec.Expect.Values[jsontext.Pointer(key)]
	if !ok || !declared {
		return false
	}
	want, err := json.Marshal(value, json.Deterministic(true))
	return err == nil && d.Expected == evidence("json", want)
}
