package smokepod

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type MCPSession struct {
	Launches []MCPLaunch `json:"launches"`
	Steps    []MCPStep   `json:"steps"`
	Unrun    int         `json:"unrun"`
}

type MCPStep struct {
	Index    int                 `json:"index"`
	Launch   int                 `json:"launch"`
	Kind     string              `json:"kind"`
	Name     string              `json:"name,omitempty"`
	Write    *Evidence           `json:"write,omitempty"`
	Files    map[string]Evidence `json:"files"`
	Captures map[string]Evidence `json:"captures"`
}

type mcpCase struct {
	w          *workspace
	c          resolvedCase
	remaining  *int64
	values     map[string]jsontext.Value
	result     CheckResult
	activeStep int
}

func observeMCP(ctx context.Context, w *workspace, target executable, c resolvedCase, remaining *int64) (*mcpCase, error) {
	log := &MCPSession{Unrun: len(c.sequence)}
	session := mcpCase{w: w, c: c, remaining: remaining, values: make(map[string]jsontext.Value),
		result: CheckResult{CaseKey: c.key(), Differences: []Difference{}, Observation: Observation{MCP: log, Files: map[string]Evidence{}}}}
	staged, err := w.stage(target, c)
	if err != nil {
		return &session, fmt.Errorf("stage executable: %w", err)
	}
	for log.Unrun > 0 {
		session.activeStep = len(log.Steps) + 1
		var stopped bool
		stopped, err = session.connection(ctx, target, staged)
		if err != nil {
			err = fmt.Errorf("MCP step %d (%d unrun): %w", session.activeStep, log.Unrun, err)
			if !stopped {
				return &session, err
			}
			break
		}
		if len(session.result.Differences) > 0 {
			break
		}
	}
	err = session.result.finalFiles(ctx, w, c, remaining, err)
	return &session, err
}

type mcpStream struct {
	source    io.Reader
	remaining *int64
	read      int64
	terminal  bool
}

// Both read pumps and live file checkpoints spend the same run allowance.
func (r *mcpStream) Read(p []byte) (int, error) {
	limit := min(maxStreamBytes-r.read, atomic.LoadInt64(r.remaining))
	n, err := r.source.Read(p[:min(int64(len(p)), max(0, limit)+1)])
	r.read += int64(n)
	left := atomic.AddInt64(r.remaining, -int64(n))
	if excess := max(-left, r.read-maxStreamBytes); n > 0 && excess > 0 {
		// A complete reply can precede the offending byte in the same read.
		n, err = max(0, n-int(excess)), fmt.Errorf("MCP stream or aggregate byte limit exceeded")
	}
	r.terminal = err != nil
	return n, err
}

func (s *mcpCase) connection(ctx context.Context, target, staged executable) (bool, error) {
	w := s.w
	if err := w.verify(); err != nil {
		return true, err
	}
	for path, original := range map[string]os.FileInfo{w.home: w.homeInfo, w.tmp: w.tmpInfo} {
		info, err := os.Lstat(path)
		if err != nil || suiteLink(info) || !os.SameFile(info, original) {
			return true, fmt.Errorf("private directory changed")
		}
	}
	if err := staged.verify(nil); err != nil {
		return true, err
	}
	if err := target.verify(nil); err != nil {
		return true, err
	}
	proc, streams, err := w.start(ctx, target, staged, nil)
	if proc == nil {
		return true, fmt.Errorf("launch: %w", err)
	}
	log := s.result.MCP
	log.Launches = append(log.Launches, MCPLaunch{Launch: Launch{TargetIdentity: staged.TargetIdentity, PID: proc.pid}})
	launch := &log.Launches[len(log.Launches)-1]
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if err != nil {
		cancel(err)
	}
	frames := make(chan mcpFrame, maxFrames)
	wire := mcpWire{ctx: ctx, in: streams.parent[0], out: frames, log: launch, remaining: s.remaining}
	done := make(chan error, 3)
	go func() {
		readErr := readFrames(ctx, &mcpStream{source: streams.parent[1], remaining: s.remaining}, frames)
		if readErr != nil {
			cancel(readErr)
		}
		close(frames)
		done <- readErr
	}()
	var stderr []byte
	go func() {
		b, readErr := io.ReadAll(&mcpStream{source: streams.parent[2], remaining: s.remaining})
		if readErr != nil {
			readErr = fmt.Errorf("stderr: %w", readErr)
			cancel(readErr)
		} else {
			stderr = b
		}
		done <- readErr
	}()
	go func() {
		runErr := s.drive(&wire)
		if runErr == nil {
			_, runErr = wire.receive(nil, mcpBeforeClose)
		}
		if runErr != nil {
			cancel(runErr)
		}
		runErr = errors.Join(runErr, streams.parent[0].Close())
		if runErr == nil {
			_, runErr = wire.receive(nil, mcpDrain)
		}
		if runErr != nil {
			cancel(runErr)
		}
		done <- runErr
	}()
	if err == nil {
		err = proc.wait(ctx)
	}
	exit, signal, cleanup := proc.finish(time.Now().Add(cleanupTimeout))
	timer := time.NewTimer(cleanupTimeout)
	defer timer.Stop()
	for n := 0; n < 3; {
		select {
		case e := <-done:
			if e != nil && !errors.Is(err, e) {
				err = errors.Join(err, e)
			}
			n++
		case <-timer.C:
			err = errors.Join(err, fmt.Errorf("pipe drain timeout"), closePipes(streams.parent))
		}
	}
	for _, f := range streams.parent[1:] {
		if e := f.Close(); !errors.Is(e, os.ErrClosed) {
			err = errors.Join(err, e)
		}
	}
	launch.Exit, launch.Signal = exit, signal
	if stderr != nil {
		ev := evidence("bytes", stderr)
		launch.Stderr = &ev
	}
	if signal != "" {
		err = errors.Join(err, fmt.Errorf("signal: %s", signal))
	}
	if exit != nil && *exit != 0 {
		err = errors.Join(err, fmt.Errorf("server exit %d", *exit))
	}
	if err == nil {
		err = context.Cause(ctx)
	}
	return cleanup == nil, errors.Join(err, cleanup)
}

func (s *mcpCase) drive(m *mcpWire) error {
	if err := m.initialize(); err != nil {
		return err
	}
	log := s.result.MCP
	first := len(log.Steps)
	for i := first; i < len(s.c.sequence); i++ {
		if err := context.Cause(m.ctx); err != nil {
			return err
		}
		step, spec := s.c.sequence[i], s.c.Steps[i]
		s.activeStep = i + 1
		if step.Restart != nil && i != first {
			return nil
		}
		log.Steps = append(log.Steps, MCPStep{Index: i + 1, Launch: len(log.Launches), Kind: spec.Kind, Name: spec.Name, Files: map[string]Evidence{}, Captures: map[string]Evidence{}})
		log.Unrun--
		observed := &log.Steps[i]
		if err := s.w.verify(); err != nil {
			return err
		}
		switch spec.Kind {
		case "restart":
			continue
		case "write":
			if err := workspaceFile(s.w.root, spec.Name, step.replacement, true); err != nil {
				return fmt.Errorf("write %s: %w", spec.Name, err)
			}
			ev := evidence("file", step.replacement)
			observed.Write = &ev
		case "call":
			if !slices.Contains(m.log.Tools, spec.Name) {
				return fmt.Errorf("tool %q was not discovered", spec.Name)
			}
			arguments, err := step.arguments(s.values, nil, s.w.argumentPath)
			if err != nil {
				return err
			}
			result, err := m.exchange(MCPExchange{Method: "tools/call", Tool: spec.Name}, arguments)
			prefix := fmt.Sprintf("steps/%d/", i+1)
			if verifyErr := s.w.verify(); verifyErr != nil {
				return errors.Join(err, verifyErr)
			}
			deadline := time.Now().Add(cleanupTimeout)
			fileErr := s.result.checkFiles(s.w, deadline, s.remaining, prefix, spec.Files, step.expected, observed.Files)
			if !time.Now().Before(deadline) {
				fileErr = errors.Join(fileErr, fmt.Errorf("file inspection timeout: %w", context.DeadlineExceeded))
			}
			if err != nil || fileErr != nil {
				return errors.Join(err, fileErr)
			}
			if atomic.LoadInt64(s.remaining) < 0 {
				return fmt.Errorf("MCP aggregate byte limit exceeded")
			}
			x := m.log.Exchanges[len(m.log.Exchanges)-1]
			if err := s.grade(m.ctx, observed, result, x, len(s.result.Differences) == 0); err != nil {
				return err
			}
			if len(s.result.Differences) > 0 {
				return nil
			}
		}
	}
	return nil
}

// Work relative to the last verified parent. Never truncate a server-owned
// inode, even if it changes between checking and replacing the directory entry.
func workspaceFile(root *os.Root, path string, data []byte, replace bool) error {
	name, rest, more := strings.Cut(path, "/")
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) && !replace {
		return nil
	}
	if err != nil {
		return err
	}
	if more {
		child, err := suiteDirectory(root, name, info)
		if err != nil {
			return err
		}
		defer func() { _ = child.Close() }()
		return workspaceFile(child, rest, data, replace)
	}
	if suiteLink(info) || !info.Mode().IsRegular() {
		return fmt.Errorf("expected regular file without links")
	}
	f, err := root.OpenFile(name, suiteReadFlags, 0)
	if err != nil {
		return err
	}
	opened, err := f.Stat()
	if err == nil && (!os.SameFile(info, opened) || suiteLink(opened) || !opened.Mode().IsRegular()) {
		err = fmt.Errorf("file changed during open")
	}
	if err == nil {
		err = checkSuiteLinks(f, opened)
	}
	if err = errors.Join(err, f.Close()); err != nil || !replace {
		return err
	}
	tmp := ".smokepod-" + rand.Text()
	if err := writeExclusive(root, tmp, data); err != nil {
		return err
	}
	if err := root.Rename(tmp, name); err != nil {
		return err
	}
	got, err := readSuiteFile(root, name, maxReferenceBytes)
	if err != nil || !bytes.Equal(got, data) {
		return errors.Join(err, fmt.Errorf("fixture replacement verification failed"))
	}
	return nil
}

func (w *workspace) argumentPath(path string) (string, error) {
	if err := workspaceFile(w.root, path, nil, false); err != nil {
		return "", fmt.Errorf("argument path %q: %w", path, err)
	}
	return filepath.Join(w.dir, path), nil
}

func (s suiteStep) arguments(values map[string]jsontext.Value, truncated map[string]Evidence, resolvePath func(string) (string, error)) (map[string]any, error) {
	budget := maxFrame
	var expand func(any, bool) (any, error)
	expand = func(v any, root bool) (any, error) {
		switch value := v.(type) {
		case map[string]any:
			if name, ok := value["ref"].(string); ok && !root {
				var arg any
				if raw, ok := values[name]; ok {
					arg = raw
					budget -= len(raw)
				} else if partial, ok := truncated[name]; ok {
					arg = partial
					budget -= partial.Bytes
				} else {
					return nil, fmt.Errorf("unresolved capture %q", name)
				}
				if budget < 0 {
					return nil, fmt.Errorf("argument expansion limit exceeded")
				}
				return arg, nil
			}
			if path, ok := value["path"].(string); ok && !root {
				name, err := resolvePath(path)
				budget -= len(name)
				if budget < 0 {
					return nil, fmt.Errorf("argument expansion limit exceeded")
				}
				return name, err
			}
			obj := make(map[string]any, len(value))
			for k, item := range value {
				out, err := expand(item, false)
				if err != nil {
					return nil, err
				}
				obj[k] = out
			}
			return obj, nil
		case []any:
			arr := make([]any, len(value))
			for i, item := range value {
				out, err := expand(item, false)
				if err != nil {
					return nil, err
				}
				arr[i] = out
			}
			return arr, nil
		default:
			return v, nil
		}
	}
	out, err := expand(s.Arguments, true)
	if err != nil {
		return nil, err
	}
	return out.(map[string]any), nil
}

func (x MCPExchange) replyComparison(want StepRequirement) (field string, expected, actual any) {
	switch {
	case want.ErrorCode == nil && x.ErrorCode == nil:
		return "isError", want.Reply == "toolError", x.Kind == "toolError"
	case want.ErrorCode == nil:
		return "reply", want.Reply, map[string]any{"errorCode": x.ErrorCode}
	case x.ErrorCode == nil:
		return "reply", map[string]any{"errorCode": want.ErrorCode}, x.Kind
	default:
		return "errorCode", want.ErrorCode, x.ErrorCode
	}
}

func (c stepCapture) sourceEvidence() Evidence {
	return evidence("json", []byte(strconv.Quote(string(*c.From))))
}

func (s *mcpCase) grade(ctx context.Context, out *MCPStep, result map[string]any, x MCPExchange, filesPassed bool) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	step := s.c.sequence[out.Index-1]
	prefix := fmt.Sprintf("steps/%d/", out.Index)
	want := step.Expect
	compare := func(field string, expect, got any, found bool) error {
		a, err := json.Marshal(expect, json.Deterministic(true))
		if err != nil {
			return err
		}
		if !found {
			s.result.compare(prefix+field, "json", a, "missing", nil)
			return nil
		}
		b, err := json.Marshal(got, json.Deterministic(true))
		if err != nil {
			return err
		}
		s.result.compare(prefix+field, "json", a, "json", b)
		return nil
	}
	field, expected, actual := x.replyComparison(s.c.Steps[out.Index-1])
	if err := compare(field, expected, actual, true); err != nil || field != "isError" || result == nil {
		return err
	}
	for _, p := range slices.Sorted(maps.Keys(want.Values)) {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		v, ok := selectedValue(result, p)
		if err := compare("values"+string(p), want.Values[p], v, ok); err != nil {
			return err
		}
	}
	work := int64(maxMatchWork)
	for _, p := range slices.Sorted(maps.Keys(want.patterns)) {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		v, ok := selectedValue(result, p)
		text, isString := v.(string)
		pattern := want.patterns[p]
		work -= int64(pattern.cost) * int64(len(text)+1)
		if work < 0 {
			return fmt.Errorf("response match work limit exceeded")
		}
		if !isString || !pattern.MatchString(text) {
			actual := Evidence{Kind: "missing"}
			if ok {
				data, err := json.Marshal(v, json.Deterministic(true))
				if err != nil {
					return err
				}
				actual = evidence("json", data)
			}
			s.result.Differences = append(s.result.Differences, Difference{prefix + "match" + string(p), evidence("pattern", []byte(want.Match[p])), actual})
		}
	}
	if !filesPassed || len(s.result.Differences) != 0 {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(step.Capture)) {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		capture := step.Capture[name]
		value, ok := selectedValue(result, *capture.From)
		var problem string
		switch {
		case !ok:
			problem = "missing"
		case value == nil:
			problem = "null"
		case capture.pattern != nil:
			text, isString := value.(string)
			work -= int64(capture.pattern.cost) * int64(len(text)+1) * int64(capture.pattern.NumSubexp()+1)
			if work < 0 {
				return fmt.Errorf("capture %q match work limit exceeded", name)
			}
			matches := capture.pattern.FindAllStringSubmatch(text, 2)
			switch {
			case !isString:
				problem = "non-string"
			case len(matches) == 0:
				problem = "unmatched"
			case len(matches) > 1:
				problem = "ambiguous"
			case matches[0][*capture.Group] == "":
				problem = "empty group"
			default:
				value = matches[0][*capture.Group]
			}
		}
		if problem != "" {
			s.result.Differences = append(s.result.Differences, Difference{prefix + "capture/" + name, capture.sourceEvidence(), Evidence{Kind: problem}})
			continue
		}
		data, err := json.Marshal(value, json.Deterministic(true))
		if err != nil {
			return err
		}
		if len(data) > maxCaptureBytes {
			return fmt.Errorf("capture %q exceeds byte limit", name)
		}
		out.Captures[name] = evidence("json", data)
		s.values[name] = data
	}
	return nil
}
