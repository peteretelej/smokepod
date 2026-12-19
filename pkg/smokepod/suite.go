package smokepod

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	maxSuiteBytes     = 1 << 20
	maxSuiteCases     = 1024
	maxSuiteTokens    = 65536
	maxSuiteDepth     = 16
	maxReferenceBytes = 8 << 20
	maxSelectedBytes  = 32 << 20
)

var suiteLabel = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,128}$`)

// Inventory describes one selection without exposing fixture bytes.
type Inventory struct {
	SuiteDigest string            `json:"suiteDigest"`
	PlanDigest  string            `json:"planDigest"`
	References  map[string]string `json:"references"`
	Cases       []SelectedCase    `json:"cases"`
}

type SelectedCase struct {
	Steps    []StepRequirement          `json:"steps,omitempty"`
	ID       string                     `json:"id"`
	Variant  string                     `json:"variant"`
	Platform string                     `json:"platform"`
	Files    map[string]FileRequirement `json:"files"`
}

// FileRequirement distinguishes implicit preservation, exact bytes and absence.
type FileRequirement struct {
	Implicit bool `json:"implicit"`
	Absent   bool `json:"absent"`
}

type suiteDocument struct {
	Version int         `json:"version"`
	Cases   []suiteCase `json:"cases"`
	idLines []int
}

type suiteCase struct {
	ID        string                `json:"id"`
	Variant   *string               `json:"variant,omitzero"`
	Disabled  bool                  `json:"disabled,omitzero"`
	Platforms []string              `json:"platforms,omitzero"`
	Args      []string              `json:"args"`
	Steps     []suiteStep           `json:"steps,omitzero"`
	Stdin     suiteValue            `json:"stdin"`
	Input     map[string]suiteValue `json:"input"`
	Expect    struct {
		Exit   *int                  `json:"exit,omitzero"`
		Stdout suiteValue            `json:"stdout"`
		Stderr suiteValue            `json:"stderr"`
		Files  map[string]suiteValue `json:"files"`
	} `json:"expect"`
}

type suiteValue struct {
	present bool
	text    string
	file    string
	absent  bool
}

func (v *suiteValue) UnmarshalJSON(data []byte) error {
	v.present = true
	if data[0] == '"' {
		return json.Unmarshal(data, &v.text)
	}
	var obj struct {
		File   *string `json:"file"`
		Absent *bool   `json:"absent"`
	}
	if err := json.Unmarshal(data, &obj, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	switch {
	case obj.File != nil && *obj.File != "" && obj.Absent == nil:
		v.file = *obj.File
	case obj.Absent != nil && *obj.Absent && obj.File == nil:
		v.absent = true
	default:
		return fmt.Errorf("expected a nonempty file reference or an absent marker")
	}
	return nil
}

type resolvedSuite struct {
	Inventory Inventory
	Cases     []resolvedCase

	// A named selection can reuse its validated layout when drafting.
	sourceCase *suiteCase
	sourceRefs map[string][]byte
}

type resolvedCase struct {
	SelectedCase
	sequence       []suiteStep
	sequenceDigest string
	Platforms      []string
	Args           []string
	Stdin          []byte
	Input          map[string][]byte
	Exit           int
	Stdout, Stderr []byte
	Expected       map[string][]byte
}

type suiteSource struct {
	root        *os.Root
	paths       suitePaths
	refs        map[string][]byte
	remaining   int64
	patternCost int
}

// ResolveSuite validates a suite and returns the cases eligible on platform.
// An empty caseID selects all eligible cases. No command runs.
func ResolveSuite(path, platform, caseID string) (Inventory, error) {
	s, err := resolveSuite(path, platform, caseID)
	if err != nil {
		return Inventory{}, err
	}
	return s.Inventory, nil
}

const legacySuiteHint = "for legacy .test, YAML, fixtures or manifests, pin your previous Smokepod version or port the cases to suite.json by hand"

func suiteExcerpt(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	edge := (limit - len("...")) / 2
	return strings.ToValidUTF8(s[:edge], "") + "..." + strings.ToValidUTF8(s[len(s)-edge:], "")
}

func suiteName(name string) string {
	return suiteExcerpt(strconv.Quote(name), 130)
}

func suiteMemberError(ptr jsontext.Pointer, cause error) error {
	return fmt.Errorf("at %s: %w %s", suiteName(string(ptr.Parent())), cause, suiteName(ptr.LastToken()))
}

func resolveSuite(path, platform, caseID string) (*resolvedSuite, error) {
	s, err := loadSuite(path, platform, caseID)
	if err != nil {
		return nil, fmt.Errorf("suite %s: %s", suiteName(path), suiteExcerpt(err.Error(), 768))
	}
	return s, nil
}

func loadSuite(path, platform, caseID string) (*resolvedSuite, error) {
	if !suitePlatform(platform) {
		return nil, fmt.Errorf("invalid platform %s", suiteName(platform))
	}
	if caseID != "" && !suiteLabel.MatchString(caseID) {
		return nil, fmt.Errorf("invalid case selector %s", suiteName(caseID))
	}
	root, name, err := openSuite(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	data, err := readSuiteFile(root, name, maxSuiteBytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w (%s)", suiteName(name), err, legacySuiteHint)
	}
	doc, err := decodeSuite(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w (%s)", suiteName(name), err, legacySuiteHint)
	}

	src := suiteSource{
		root:      root,
		paths:     suitePaths{strings.ToLower(name): name},
		refs:      make(map[string][]byte),
		remaining: maxSelectedBytes,
	}
	var s resolvedSuite
	seen := make(map[string]bool)
	for i, c := range doc.Cases {
		label := fmt.Sprintf("cases[%d] (%s)", i, suiteName(c.ID))
		if err := c.validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", label, err)
		}
		key := strings.ToLower(c.ID)
		if seen[key] {
			return nil, fmt.Errorf("%s: duplicate id", label)
		}
		seen[key] = true
		selected := !c.Disabled && (caseID == "" || caseID == c.ID) &&
			(c.Platforms == nil || slices.Contains(c.Platforms, platform))
		rc, err := src.resolveCase(c, platform, selected)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", label, err)
		}
		if selected {
			s.Cases = append(s.Cases, rc)
			s.Inventory.Cases = append(s.Inventory.Cases, rc.SelectedCase)
			if caseID != "" {
				s.sourceCase = &c
				s.sourceRefs = src.refs
			}
		}
	}
	if len(s.Cases) == 0 {
		if caseID != "" {
			return nil, fmt.Errorf("case %q is missing, disabled or unavailable on %s", caseID, platform)
		}
		return nil, fmt.Errorf("no enabled cases on %s", platform)
	}
	s.Inventory.SuiteDigest = fmt.Sprintf("%x", sha256.Sum256(data))
	s.Inventory.References = make(map[string]string, len(src.refs))
	for path, data := range src.refs {
		s.Inventory.References[path] = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	s.Inventory.PlanDigest = s.planDigest(caseID)
	return &s, nil
}

func decodeSuite(data []byte) (suiteDocument, error) {
	var doc suiteDocument
	line, offset := 1, int64(0)
	// JSON null otherwise silently resets Go fields. Bound expansion before
	// allocating typed slices and maps, including for malformed documents.
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	for n := 1; ; n++ {
		t, err := dec.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			if e, ok := err.(*jsontext.SyntacticError); ok && e.Err == jsontext.ErrDuplicateName {
				return doc, suiteMemberError(e.JSONPointer, e.Err)
			}
			return doc, err
		}
		if t.Kind() == jsontext.KindNull {
			return doc, fmt.Errorf("%s: null is invalid", suiteName(string(dec.StackPointer())))
		}
		if n > maxSuiteTokens || dec.StackDepth() > maxSuiteDepth {
			return doc, fmt.Errorf("%s: suite exceeds token or nesting limit", suiteName(string(dec.StackPointer())))
		}
		if dec.StackDepth() >= 2 {
			if k, size := dec.StackIndex(2); k == jsontext.KindBeginArray && size > maxSuiteCases {
				return doc, fmt.Errorf("cases exceeds %d entries", maxSuiteCases)
			}
		}
		if dec.StackDepth() == 3 {
			if k, size := dec.StackIndex(3); k == jsontext.KindBeginObject && size%2 == 1 && t.String() == "id" {
				line += bytes.Count(data[offset:dec.InputOffset()], []byte{'\n'})
				offset = dec.InputOffset()
				doc.idLines = append(doc.idLines, line)
			}
		}
	}
	if err := json.Unmarshal(data, &doc, json.RejectUnknownMembers(true), exactNumbers); err != nil {
		if e, ok := err.(*json.SemanticError); ok && e.Err == json.ErrUnknownName {
			return doc, suiteMemberError(e.JSONPointer, e.Err)
		}
		return doc, err
	}
	if doc.Version != 1 {
		return doc, fmt.Errorf("version must be 1")
	}
	if len(doc.Cases) == 0 {
		return doc, fmt.Errorf("cases must be nonempty")
	}
	return doc, nil
}

func suitePlatform(name string) bool {
	return name == "linux" || name == "windows" || name == "darwin"
}

func (c suiteCase) validate() error {
	if !suiteLabel.MatchString(c.ID) {
		return fmt.Errorf("id must match %s", suiteLabel)
	}
	if c.Variant != nil && !suiteLabel.MatchString(*c.Variant) {
		return fmt.Errorf("variant must match %s", suiteLabel)
	}
	if c.Platforms != nil && len(c.Platforms) == 0 {
		return fmt.Errorf("platforms must be nonempty")
	}
	for i, p := range c.Platforms {
		if !suitePlatform(p) || slices.Contains(c.Platforms[:i], p) {
			return fmt.Errorf("platforms[%d]: invalid or duplicate platform %s", i, suiteName(p))
		}
	}
	if c.Steps != nil {
		if c.Args != nil || c.Stdin.present || c.Expect.Exit != nil || c.Expect.Stdout.present || c.Expect.Stderr.present {
			return fmt.Errorf("steps cannot be combined with args, stdin or command expectations")
		}
		if len(c.Steps) == 0 || len(c.Steps) > maxSteps {
			return fmt.Errorf("steps must contain 1 to %d entries", maxSteps)
		}
		return nil
	}
	if c.Args == nil {
		return fmt.Errorf("args or steps is required")
	}
	for i, arg := range c.Args {
		if strings.ContainsRune(arg, 0) {
			return fmt.Errorf("args[%d] contains NUL", i)
		}
	}
	if c.Expect.Exit != nil && (*c.Expect.Exit < 0 || *c.Expect.Exit > 255) {
		return fmt.Errorf("expect.exit must be between 0 and 255")
	}
	return nil
}

func (src *suiteSource) resolveCase(c suiteCase, platform string, selected bool) (resolvedCase, error) {
	var r resolvedCase
	r.ID, r.Platform, r.Args = c.ID, platform, c.Args
	if c.Expect.Exit != nil {
		r.Exit = *c.Expect.Exit
	}
	r.Platforms = c.Platforms
	if c.Variant != nil {
		r.Variant = *c.Variant
	}
	r.Input = make(map[string][]byte)
	r.Files = make(map[string]FileRequirement)
	r.Expected = make(map[string][]byte)
	var err error
	if r.Stdin, err = src.bytes(c.Stdin, selected); err != nil {
		return r, fmt.Errorf("stdin: %w", err)
	}
	if r.Stdout, err = src.bytes(c.Expect.Stdout, selected); err != nil {
		return r, fmt.Errorf("expect.stdout: %w", err)
	}
	if r.Stderr, err = src.bytes(c.Expect.Stderr, selected); err != nil {
		return r, fmt.Errorf("expect.stderr: %w", err)
	}
	paths := make(suitePaths)
	for _, path := range slices.Sorted(maps.Keys(c.Input)) {
		if err := paths.add(path); err != nil {
			return r, fmt.Errorf("input: %w", err)
		}
		data, err := src.bytes(c.Input[path], selected)
		if err != nil {
			return r, fmt.Errorf("input[%s]: %w", suiteName(path), err)
		}
		r.Input[path] = data
		r.Expected[path] = data
		r.Files[path] = FileRequirement{Implicit: true}
	}
	for _, path := range slices.Sorted(maps.Keys(c.Expect.Files)) {
		if err := paths.add(path); err != nil {
			return r, fmt.Errorf("expect.files: %w", err)
		}
		v := c.Expect.Files[path]
		r.Files[path] = FileRequirement{Absent: v.absent}
		if v.absent {
			delete(r.Expected, path)
			continue
		}
		data, err := src.bytes(v, selected)
		if err != nil {
			return r, fmt.Errorf("expect.files[%s]: %w", suiteName(path), err)
		}
		r.Expected[path] = data
	}
	if c.Steps != nil {
		err = src.resolveSteps(&r, c.Steps, paths, selected)
	}
	return r, err
}

func (src *suiteSource) bytes(v suiteValue, selected bool) ([]byte, error) {
	if v.absent {
		return nil, fmt.Errorf("absent is only valid in expect.files")
	}
	if v.file != "" {
		if err := src.paths.add(v.file); err != nil {
			return nil, fmt.Errorf("file: %w", err)
		}
	}
	if !selected {
		return nil, nil
	}

	var data []byte
	if v.file == "" {
		if int64(len(v.text)) > src.remaining {
			return nil, fmt.Errorf("selected byte limit exceeded")
		}
		data = []byte(v.text)
	} else {
		var ok bool
		if data, ok = src.refs[v.file]; !ok {
			var err error
			data, err = readSuiteFile(src.root, v.file, min(src.remaining, maxReferenceBytes))
			if err != nil {
				return nil, fmt.Errorf("file %s: %w", suiteName(v.file), err)
			}
			src.refs[v.file] = data
		}
		if int64(len(data)) > src.remaining {
			return nil, fmt.Errorf("selected byte limit exceeded by file %s", suiteName(v.file))
		}
	}
	src.remaining -= int64(len(data))
	return data, nil
}

func (s *resolvedSuite) planDigest(caseID string) string {
	h := sha256.New()
	number := func(n int) { _, _ = h.Write(binary.BigEndian.AppendUint64(nil, uint64(n))) }
	field := func(b []byte) {
		number(len(b))
		_, _ = h.Write(b)
	}
	str := func(value string) { field([]byte(value)) }

	str("smokepod.plan.v1")
	str(caseID)
	number(len(s.Inventory.References))
	for _, p := range slices.Sorted(maps.Keys(s.Inventory.References)) {
		str(p)
		str(s.Inventory.References[p])
	}
	number(len(s.Cases))
	for _, c := range s.Cases {
		str(c.ID)
		str(c.Variant)
		str(c.Platform)
		if c.sequence != nil {
			number(-1)
			str(c.sequenceDigest)
		} else {
			number(len(c.Args))
		}
		for _, arg := range c.Args {
			str(arg)
		}
		field(c.Stdin)
		number(c.Exit)
		field(c.Stdout)
		field(c.Stderr)
		number(len(c.Input))
		for _, p := range slices.Sorted(maps.Keys(c.Input)) {
			str(p)
			field(c.Input[p])
		}
		number(len(c.Files))
		for _, p := range slices.Sorted(maps.Keys(c.Files)) {
			str(p)
			f := c.Files[p]
			switch {
			case f.Implicit:
				str("preserve")
			case f.Absent:
				str("absent")
			default:
				str("exact")
				field(c.Expected[p])
			}
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}
