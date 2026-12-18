package smokepod

import (
	"bufio"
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
	w         *workspace
	c         resolvedCase
	remaining *int64
	values    map[string]jsontext.Value
	result    CheckResult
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
		start := len(log.Steps)
		var stopped bool
		stopped, err = session.connection(ctx, target, staged)
		if err != nil {
			step := max(start+1, len(log.Steps))
			if log.Unrun > 0 && c.sequence[len(log.Steps)].Restart != nil {
				step = len(log.Steps) + 1
			}
			err = fmt.Errorf("MCP step %d (%d unrun): %w", step, log.Unrun, err)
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
	limit := min(*s.remaining, int64(maxStreamBytes))
	stdout := &io.LimitedReader{R: streams.parent[1], N: limit + 1}
	wire := mcpWire{ctx: ctx, in: streams.parent[0], out: bufio.NewReaderSize(stdout, maxFrame+1), log: launch}
	done := make(chan error, 2)
	var stderr []byte
	go func() {
		b, readErr := io.ReadAll(io.LimitReader(streams.parent[2], limit+1))
		if int64(len(b)) > limit {
			readErr = fmt.Errorf("stderr byte limit exceeded")
		}
		if readErr != nil {
			cancel(readErr)
		} else {
			stderr = b
		}
		done <- readErr
	}()
	go func() {
		runErr := s.drive(&wire)
		if runErr != nil {
			cancel(runErr)
		}
		runErr = errors.Join(runErr, streams.parent[0].Close())
		if runErr == nil {
			_, runErr = wire.receive(nil)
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
	for n := 0; n < 2; {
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
	*s.remaining -= int64(len(stderr)) + limit + 1 - stdout.N
	if stdout.N == 0 || *s.remaining < 0 {
		err = errors.Join(err, fmt.Errorf("MCP stream or aggregate byte limit exceeded"))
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
			budget := maxFrame
			arguments, err := s.expand(step.Arguments, &budget, true)
			if err != nil {
				return err
			}
			result, err := m.exchange("tools/call", map[string]any{"name": spec.Name, "arguments": arguments})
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
			x := m.log.Exchanges[len(m.log.Exchanges)-1]
			if err := s.grade(prefix, step, observed, result, x); err != nil {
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

func (s *mcpCase) expand(v any, budget *int, root bool) (any, error) {
	switch value := v.(type) {
	case map[string]any:
		if name, ok := value["ref"].(string); ok && !root {
			raw, ok := s.values[name]
			if !ok {
				return nil, fmt.Errorf("unresolved capture %q", name)
			}
			*budget -= len(raw)
			if *budget < 0 {
				return nil, fmt.Errorf("argument expansion limit exceeded")
			}
			return raw, nil
		}
		if path, ok := value["path"].(string); ok && !root {
			if err := workspaceFile(s.w.root, path, nil, false); err != nil {
				return nil, fmt.Errorf("argument path %q: %w", path, err)
			}
			return filepath.Join(s.w.dir, path), nil
		}
		obj := make(map[string]any, len(value))
		for k, item := range value {
			out, err := s.expand(item, budget, false)
			if err != nil {
				return nil, err
			}
			obj[k] = out
		}
		return obj, nil
	case []any:
		arr := make([]any, len(value))
		for i, item := range value {
			out, err := s.expand(item, budget, false)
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

func (s *mcpCase) grade(prefix string, step suiteStep, out *MCPStep, result map[string]any, x MCPExchange) error {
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
	if want.ErrorCode != nil || x.ErrorCode != nil {
		if want.ErrorCode == nil {
			return compare("reply", "result", map[string]any{"errorCode": x.ErrorCode}, true)
		}
		if x.ErrorCode == nil {
			return compare("reply", map[string]any{"errorCode": want.ErrorCode}, x.Kind, true)
		}
		return compare("errorCode", want.ErrorCode, x.ErrorCode, true)
	}
	if err := compare("isError", *want.IsError, x.Kind == "toolError", true); err != nil {
		return err
	}
	for _, p := range slices.Sorted(maps.Keys(want.Values)) {
		v, ok := selectedValue(result, p)
		if err := compare("values"+string(p), want.Values[p], v, ok); err != nil {
			return err
		}
	}
	for _, p := range slices.Sorted(maps.Keys(want.patterns)) {
		v, ok := selectedValue(result, p)
		text, isString := v.(string)
		if !isString || !want.patterns[p].MatchString(text) {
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
	if len(s.result.Differences) != 0 {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(step.Capture)) {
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
			s.result.Differences = append(s.result.Differences, Difference{prefix + "capture/" + name, evidence("json", []byte(strconv.Quote(string(*capture.From)))), Evidence{Kind: problem}})
			continue
		}
		data, err := json.Marshal(value, json.Deterministic(true))
		if err != nil {
			return err
		}
		if len(data) > 128<<10 {
			return fmt.Errorf("capture %q exceeds byte limit", name)
		}
		out.Captures[name] = evidence("json", data)
		s.values[name] = data
	}
	return nil
}
