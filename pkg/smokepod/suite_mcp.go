package smokepod

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
)

const (
	maxSteps            = 32
	maxCaptureBytes     = 128 << 10
	maxPatternCost      = 2048
	maxSuitePatternCost = 32768
	maxMatchWork        = 32 << 20
)

// Preserve number tokens, including integers outside the exact float64 range.
var exactNumbers = json.WithUnmarshalers(json.UnmarshalFromFunc(func(d *jsontext.Decoder, out *any) error {
	if d.PeekKind() != jsontext.KindNumber {
		return errors.ErrUnsupported
	}
	v, err := d.ReadValue()
	*out = v.Clone()
	return err
}))

type StepRequirement struct {
	Kind      string                     `json:"kind"`
	Name      string                     `json:"name,omitempty"`
	Reply     string                     `json:"reply,omitempty"`
	ErrorCode *int64                     `json:"errorCode,omitempty"`
	Files     map[string]FileRequirement `json:"files"`
	Captures  []string                   `json:"captures,omitempty"`
}

type suiteStep struct {
	Call      *string                `json:"call"`
	Arguments map[string]any         `json:"arguments"`
	Expect    *stepExpect            `json:"expect"`
	Capture   map[string]stepCapture `json:"capture"`
	Restart   *bool                  `json:"restart"`
	Write     *struct {
		Path  string     `json:"path"`
		Value suiteValue `json:"value"`
	} `json:"write"`

	expected    map[string][]byte
	replacement []byte
}

type stepExpect struct {
	IsError   *bool                       `json:"isError"`
	ErrorCode *int64                      `json:"errorCode"`
	Values    map[jsontext.Pointer]any    `json:"values"`
	Match     map[jsontext.Pointer]string `json:"match"`
	Files     map[string]suiteValue       `json:"files"`
	patterns  map[jsontext.Pointer]*responsePattern
}

type stepCapture struct {
	From    *jsontext.Pointer `json:"from"`
	Match   *string           `json:"match"`
	Group   *int              `json:"group"`
	pattern *responsePattern
}

func (src *suiteSource) resolveSteps(c *resolvedCase, steps []suiteStep, paths suitePaths, selected bool) error {
	names := make(map[string]bool)
	calls := 0
	for i := range steps {
		s := &steps[i]
		spec, err := src.resolveStep(s, c, paths, names, selected)
		if err != nil {
			return fmt.Errorf("steps[%d]: %w", i, err)
		}
		switch spec.Kind {
		case "call":
			calls++
		case "restart":
			if calls == 0 {
				return fmt.Errorf("steps[%d]: restart requires a preceding call on this connection", i)
			}
			calls = 0
		}
		if (i == 0 || i == len(steps)-1) && spec.Kind != "call" {
			return fmt.Errorf("steps[%d]: first and last steps must be calls", i)
		}
		c.Steps = append(c.Steps, spec)
	}
	encoded, err := json.Marshal(steps, json.Deterministic(true))
	if err != nil {
		return err
	}
	c.sequence = steps
	c.sequenceDigest = digest(encoded)
	return nil
}

type responsePattern struct {
	*regexp.Regexp
	cost int
}

// Count before Simplify expands counted repeats into copies of the subtree.
func expandedCost(re *syntax.Regexp) int {
	cost := 1 + len(re.Rune)
	for _, sub := range re.Sub {
		cost += expandedCost(sub)
		if cost > maxPatternCost {
			return cost
		}
	}
	if re.Op == syntax.OpRepeat {
		cost *= max(re.Min+1, re.Max)
	}
	return cost
}

func (src *suiteSource) compileMatch(pattern string) (*responsePattern, error) {
	if len(pattern) == 0 || len(pattern) > 512 {
		return nil, fmt.Errorf("match must be 1 to 512 bytes")
	}
	tree, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil, err
	}
	cost := expandedCost(tree)
	if cost > maxPatternCost {
		return nil, fmt.Errorf("expanded pattern exceeds cost limit %d", maxPatternCost)
	}
	src.patternCost += cost
	if src.patternCost > maxSuitePatternCost {
		return nil, fmt.Errorf("suite pattern cost exceeds %d", maxSuitePatternCost)
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	return &responsePattern{re, cost}, nil
}

func (src *suiteSource) resolveStep(s *suiteStep, c *resolvedCase, paths suitePaths, names map[string]bool, selected bool) (StepRequirement, error) {
	req := StepRequirement{Files: map[string]FileRequirement{}}
	if s.Write != nil || s.Restart != nil {
		if s.Arguments != nil || s.Call != nil || s.Expect != nil || s.Capture != nil || s.Write != nil && s.Restart != nil {
			return req, fmt.Errorf("choose exactly one step kind")
		}
		if s.Restart != nil {
			if !*s.Restart {
				return req, fmt.Errorf("restart must be true")
			}
			req.Kind = "restart"
			return req, nil
		}
		req.Kind, req.Name = "write", s.Write.Path
		if _, ok := c.Input[s.Write.Path]; !ok || !s.Write.Value.present {
			return req, fmt.Errorf("write needs an input path and a value")
		}
		var err error
		s.replacement, err = src.bytes(s.Write.Value, selected)
		return req, err
	}
	e := s.Expect
	if s.Call == nil || !suiteLabel.MatchString(*s.Call) || s.Arguments == nil || e == nil {
		return req, fmt.Errorf("require a tool name, arguments object and expect object")
	}
	req.Kind, req.Name = "call", *s.Call
	substitutions := 0
	for _, v := range s.Arguments {
		if err := validateArgument(v, c.Files, names, &substitutions); err != nil {
			return req, fmt.Errorf("arguments: %w", err)
		}
	}
	if e.ErrorCode != nil && (e.IsError != nil || e.Values != nil || e.Match != nil) {
		return req, fmt.Errorf("expect.errorCode excludes result checks")
	}
	if s.Capture != nil && (e.ErrorCode != nil || e.IsError != nil && *e.IsError || len(s.Capture) == 0) {
		return req, fmt.Errorf("capture needs names and a successful result expectation")
	}
	if len(e.Match)+len(e.Values)+len(s.Capture) > 16 || len(names)+len(s.Capture) > 32 {
		return req, fmt.Errorf("too many response selectors or captures")
	}
	if e.IsError == nil && e.ErrorCode == nil {
		e.IsError = new(bool)
	}
	req.Reply = "result"
	if e.ErrorCode != nil {
		req.Reply, req.ErrorCode = "error", e.ErrorCode
	} else if *e.IsError {
		req.Reply = "toolError"
	}
	for p := range e.Values {
		if !p.IsValid() {
			return req, fmt.Errorf("expect.values: invalid pointer %s", suiteName(string(p)))
		}
	}
	e.patterns = make(map[jsontext.Pointer]*responsePattern)
	for p, v := range e.Match {
		if !p.IsValid() {
			return req, fmt.Errorf("expect.match: invalid pointer %s", suiteName(string(p)))
		}
		pattern, err := src.compileMatch(v)
		if err != nil {
			return req, fmt.Errorf("expect.match: %w", err)
		}
		e.patterns[p] = pattern
	}
	req.Captures = slices.Sorted(maps.Keys(s.Capture))
	for _, name := range req.Captures {
		cap := s.Capture[name]
		if !suiteLabel.MatchString(name) || names[name] || cap.From == nil || !cap.From.IsValid() {
			return req, fmt.Errorf("capture %s: require a unique name and valid from pointer", suiteName(name))
		}
		if cap.Match != nil {
			re, err := src.compileMatch(*cap.Match)
			if err != nil {
				return req, fmt.Errorf("capture %s: %w", name, err)
			}
			if cap.Group == nil || *cap.Group < 1 || *cap.Group > re.NumSubexp() {
				return req, fmt.Errorf("capture %s: invalid group", name)
			}
			cap.pattern = re
			s.Capture[name] = cap
		} else if cap.Group != nil {
			return req, fmt.Errorf("capture %s: group requires match", name)
		}
		names[name] = true
	}
	s.expected = make(map[string][]byte)
	for _, path := range slices.Sorted(maps.Keys(e.Files)) {
		if err := paths.add(path); err != nil {
			return req, fmt.Errorf("expect.files: %w", err)
		}
		v := e.Files[path]
		req.Files[path] = FileRequirement{Absent: v.absent}
		if !v.absent {
			data, err := src.bytes(v, selected)
			if err != nil {
				return req, fmt.Errorf("expect.files[%s]: %w", suiteName(path), err)
			}
			s.expected[path] = data
		}
	}
	return req, nil
}

func validateArgument(value any, files map[string]FileRequirement, names map[string]bool, count *int) error {
	switch v := value.(type) {
	case map[string]any:
		ref, hasRef := v["ref"]
		path, hasPath := v["path"]
		if hasRef || hasPath {
			*count++
			if len(v) != 1 || *count > 64 {
				return fmt.Errorf("ambiguous or excessive substitutions")
			}
			if hasRef {
				name, ok := ref.(string)
				if !ok || !names[name] {
					return fmt.Errorf("ref must name an earlier capture")
				}
			} else {
				name, ok := path.(string)
				if _, declared := files[name]; !ok || !declared {
					return fmt.Errorf("path must name an input or final file")
				}
			}
			return nil
		}
		for _, item := range v {
			if err := validateArgument(item, files, names, count); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range v {
			if err := validateArgument(item, files, names, count); err != nil {
				return err
			}
		}
	}
	return nil
}

func selectedValue(obj any, path jsontext.Pointer) (any, bool) {
	for token := range path.Tokens() {
		switch v := obj.(type) {
		case map[string]any:
			var ok bool
			obj, ok = v[token]
			if !ok {
				return nil, false
			}
		case []any:
			n, err := strconv.Atoi(token)
			if err != nil || n < 0 || n >= len(v) || strconv.Itoa(n) != token {
				return nil, false
			}
			obj = v[n]
		default:
			return nil, false
		}
	}
	return obj, true
}
