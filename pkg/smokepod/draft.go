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
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// DraftOptions selects an existing case with Suite, or supplies literal
// Args (a non-nil slice, even for zero arguments) for a new case.
type DraftOptions struct {
	Suite, Target, Case, Out string
	Args                     []string
}

// Draft records exit and streams in a new one-case suite. The report
// compares the observation to the original expectations, including files.
// File expectations are never derived from the observed changes.
func Draft(ctx context.Context, opts DraftOptions) (Report, error) {
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	suite, err := draftSuite(opts)
	if err != nil {
		return InvalidCheck(err), &UsageError{err}
	}
	parent, name, err := draftParent(ctx, opts.Out, opts.Suite)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			report := newReport()
			report.Inventory = suite.Inventory
			report.issue("run", err, nil, nil)
			return report, err
		}
		return InvalidCheck(err), &UsageError{err}
	}
	defer func() { _ = parent.Close() }()
	report, captured, err := executeChecks(ctx, suite, opts.Target)
	if err != nil {
		return report, err
	}
	if err = saveDraft(ctx, parent, name, suite, captured); err != nil {
		report.issue("draft", err, nil, nil)
	}
	return report, err
}

func draftSuite(opts DraftOptions) (*resolvedSuite, error) {
	if !suitePlatform(runtime.GOOS) {
		return nil, fmt.Errorf("draft is unsupported on %s", runtime.GOOS)
	}
	if !suiteLabel.MatchString(opts.Case) || (opts.Suite == "") != (opts.Args != nil) {
		return nil, fmt.Errorf("provide a case ID and either a suite or literal arguments after --")
	}
	if opts.Suite != "" {
		suite, err := resolveSuite(opts.Suite, runtime.GOOS, opts.Case)
		if err == nil && suite.Cases[0].sequence != nil {
			return nil, fmt.Errorf("draft records literal commands only, not MCP sessions")
		}
		return suite, err
	}
	c := suiteCase{ID: opts.Case, Args: opts.Args}
	doc, err := json.Marshal(suiteDocument{Version: 1, Cases: []suiteCase{c}})
	if err != nil {
		return nil, err
	}
	if len(doc) > maxSuiteBytes {
		return nil, fmt.Errorf("literal arguments exceed suite limit")
	}
	if _, err = decodeSuite(doc); err != nil {
		return nil, err
	}
	if err = c.validate(); err != nil {
		return nil, err
	}
	src := suiteSource{remaining: maxSelectedBytes}
	rc, err := src.resolveCase(c, runtime.GOOS, true)
	if err != nil {
		return nil, err
	}
	suite := &resolvedSuite{Cases: []resolvedCase{rc}, Inventory: Inventory{
		SuiteDigest: digest(doc), References: map[string]string{}, Cases: []SelectedCase{rc.SelectedCase},
	}}
	suite.Inventory.PlanDigest = suite.planDigest(c.ID)
	return suite, nil
}

func draftParent(ctx context.Context, out, suite string) (*os.Root, string, error) {
	path, err := localPath(out)
	if err != nil {
		return nil, "", err
	}
	name := filepath.Base(path)
	if !portableComponent(name) || filepath.Base(out) != name || strings.HasSuffix(filepath.ToSlash(out), "/") || strings.HasSuffix(filepath.ToSlash(out), "/.") {
		return nil, "", fmt.Errorf("provide an unambiguous new output directory")
	}
	var protected os.FileInfo
	if suite != "" {
		root, _, err := openSuite(suite)
		if err != nil {
			return nil, "", err
		}
		defer func() { _ = root.Close() }()
		protected, err = root.Lstat(".")
		if err != nil {
			return nil, "", err
		}
	}
	dir := filepath.Dir(path)
	root, leaf, err := openLocalPath(dir)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = root.Close() }()
	if leaf != "" {
		return nil, "", fmt.Errorf("draft parent must be a directory")
	}
	for cur := dir; ; cur = filepath.Dir(cur) {
		info, err := os.Lstat(cur)
		if err != nil {
			return nil, "", err
		}
		if !info.IsDir() || suiteLink(info) || protected != nil && os.SameFile(info, protected) {
			return nil, "", fmt.Errorf("draft destination must be outside the original suite and its references")
		}
		if strings.EqualFold(info.Name(), "fixtures") || strings.EqualFold(info.Name(), "tests") {
			return nil, "", fmt.Errorf("draft destination must be outside legacy stores")
		}
		for _, marker := range []string{"suite.json", ManifestFileName} {
			if _, err := os.Lstat(filepath.Join(cur, marker)); !errors.Is(err, fs.ErrNotExist) {
				return nil, "", fmt.Errorf("cannot rule out existing suite or fixture store in %s", suiteName(cur))
			}
		}
		if err := checkLegacyStore(ctx, cur, info); err != nil {
			return nil, "", err
		}
		if cur == filepath.Dir(cur) {
			break
		}
	}
	if _, err := root.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
		return nil, "", fmt.Errorf("draft destination must be new")
	}
	parent, err := root.OpenRoot(".")
	return parent, name, err
}

func checkLegacyStore(ctx context.Context, dir string, before os.FileInfo) error {
	f, err := os.OpenFile(dir, suiteReadFlags, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) {
		return fmt.Errorf("cannot verify draft parent %s", suiteName(dir))
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		names, err := f.Readdirnames(128)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		for _, name := range names {
			n := strings.ToLower(name)
			if strings.HasSuffix(n, ".test") || strings.HasSuffix(n, ".fixture.json") {
				entry, err := os.Lstat(filepath.Join(dir, name))
				if err != nil {
					return err
				}
				if entry.IsDir() && !suiteLink(entry) {
					continue
				}
				return fmt.Errorf("draft destination must be outside legacy stores")
			}
		}
	}
}

func (v suiteValue) MarshalJSON() ([]byte, error) {
	switch {
	case v.absent:
		return []byte("{\"absent\":true}"), nil
	case v.file != "":
		return json.Marshal(map[string]string{"file": v.file})
	default:
		return json.Marshal(v.text)
	}
}

func draftDocument(suite *resolvedSuite, got capture) ([]byte, map[string][]byte, error) {
	if got.exit == nil || *got.exit < 0 || *got.exit > 255 {
		return nil, nil, fmt.Errorf("native exit cannot be represented in a suite")
	}
	refs := make(map[string][]byte)
	doc, err := encodeDraft(suite.Cases[0], got, false, func(data []byte) suiteValue {
		if len(data) <= 1024 && utf8.Valid(data) && !bytes.ContainsRune(data, 0) {
			return suiteValue{text: string(data)}
		}
		name := "bytes/" + digest(data) + ".bin"
		refs[name] = data
		return suiteValue{file: name}
	})
	if err != nil {
		return nil, nil, err
	}
	if len(doc) <= maxSuiteBytes {
		if _, err := decodeSuite(doc); err == nil {
			return doc, refs, nil
		}
	}
	return compactDraft(suite, got)
}

func encodeDraft(c resolvedCase, got capture, compact bool, value func([]byte) suiteValue) ([]byte, error) {
	entry := suiteCase{ID: c.ID, Platforms: c.Platforms, Args: c.Args, Stdin: value(c.Stdin)}
	if c.Variant != "" {
		entry.Variant = &c.Variant
	}
	if len(c.Input) > 0 {
		entry.Input = make(map[string]suiteValue, len(c.Input))
		for _, path := range slices.Sorted(maps.Keys(c.Input)) {
			entry.Input[path] = value(c.Input[path])
		}
	}
	if !compact || *got.exit != 0 {
		entry.Expect.Exit = got.exit
	}
	entry.Expect.Stdout = value(got.stdout)
	entry.Expect.Stderr = value(got.stderr)
	for _, path := range slices.Sorted(maps.Keys(c.Files)) {
		rule := c.Files[path]
		if rule.Implicit {
			continue
		}
		if entry.Expect.Files == nil {
			entry.Expect.Files = make(map[string]suiteValue)
		}
		if rule.Absent {
			entry.Expect.Files[path] = suiteValue{absent: true}
		} else {
			entry.Expect.Files[path] = value(c.Expected[path])
		}
	}
	return marshalDraft(entry, compact)
}

func marshalDraft(entry suiteCase, compact bool) ([]byte, error) {
	doc, err := json.Marshal(suiteDocument{Version: 1, Cases: []suiteCase{entry}}, json.Deterministic(true), json.OmitZeroStructFields(compact), jsontext.WithIndent("  "), jsontext.Multiline(!compact))
	if !compact {
		doc = append(doc, '\n')
	}
	return doc, err
}

func compactDraft(suite *resolvedSuite, got capture) ([]byte, map[string][]byte, error) {
	c := suite.Cases[0]
	type literal struct {
		data  []byte
		size  int // Quoted byte count, or zero for a required file.
		uses  int
		files int
		name  string
	}
	// Measure the surrounding JSON once without expanding repeated files.
	// A nonempty scalar keeps optional fields present under omitzero.
	values := make(map[string]*literal)
	var order []*literal
	doc, err := encodeDraft(c, got, true, func(data []byte) suiteValue {
		if len(data) == 0 {
			return suiteValue{}
		}
		v := values[string(data)]
		if v == nil {
			v = &literal{data: data}
			if len(data) <= maxSuiteBytes {
				if q, err := jsontext.AppendQuote(nil, data); err == nil {
					v.size = len(q)
				}
			}
			values[string(data)] = v
			order = append(order, v)
		}
		v.uses++
		return suiteValue{text: "x"}
	})
	if err != nil {
		return nil, nil, err
	}
	tokensLeft := maxSuiteTokens
	dec := jsontext.NewDecoder(bytes.NewReader(doc))
	for {
		_, err := dec.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		tokensLeft--
	}
	size := len(doc)
	for _, v := range order {
		size += v.uses * (v.size - len(`"x"`))
	}
	// Values without a literal need a file. Every other replacement costs
	// three more tokens, so move the largest literals first and stop at fit.
	slices.SortStableFunc(order, func(a, b *literal) int {
		if a.size == b.size {
			return b.uses - a.uses
		}
		if a.size == 0 || b.size == 0 {
			return a.size - b.size
		}
		return b.size - a.size
	})
	const fileSize = len(`{"file":""}`)
	var names []string
	var next int64
	for _, v := range order {
		required := v.size == 0
		if !required && (size <= maxSuiteBytes || tokensLeft < 3 || v.size <= fileSize+1) {
			break
		}
		for {
			v.name = strconv.FormatInt(next, 36)
			next++
			if portableComponent(v.name) {
				break
			}
		}
		names = append(names, v.name)
		saving := v.size - fileSize - len(v.name)
		for v.files < v.uses && (required || size > maxSuiteBytes && tokensLeft >= 3) {
			size -= saving
			tokensLeft -= 3
			v.files++
		}
	}
	if size > maxSuiteBytes && tokensLeft >= 0 {
		// Base 36 already supplies enough three-byte names for the token
		// budget. Shorter source names can save a byte on every use.
		for name := range suite.Inventory.References {
			if len(name) <= 2 {
				names = append(names, strings.ToLower(name))
			}
		}
		slices.SortFunc(names, func(a, b string) int {
			if len(a) != len(b) {
				return len(a) - len(b)
			}
			return strings.Compare(a, b)
		})
		names = slices.Compact(names)
		slices.SortStableFunc(order, func(a, b *literal) int { return b.files - a.files })
		for i, v := range order {
			if v.files == 0 {
				break
			}
			size += v.files * (len(names[i]) - len(v.name))
			v.name = names[i]
			if extra := fileSize + len(v.name) - v.size; v.size != 0 && extra >= 0 {
				size -= v.files * extra
				v.files = 0
			}
		}
	}
	if size > maxSuiteBytes || tokensLeft < 0 {
		return sourceDraft(suite, got)
	}
	refs := make(map[string][]byte)
	doc, err = encodeDraft(c, got, true, func(data []byte) suiteValue {
		if v := values[string(data)]; v != nil && v.files > 0 {
			v.files--
			refs[v.name] = v.data
			return suiteValue{file: v.name}
		}
		return suiteValue{text: string(data)}
	})
	return doc, refs, err
}

func sourceDraft(suite *resolvedSuite, got capture) ([]byte, map[string][]byte, error) {
	c := suite.Cases[0]
	if suite.sourceCase == nil || c.Exit != *got.exit || !bytes.Equal(c.Stdout, got.stdout) || !bytes.Equal(c.Stderr, got.stderr) {
		return nil, nil, fmt.Errorf("draft exceeds suite byte or token limit")
	}
	// A custom source filename can leave suite.json available as a reference.
	for path := range suite.sourceRefs {
		first, _, _ := strings.Cut(path, "/")
		if strings.EqualFold(first, "suite.json") {
			return nil, nil, fmt.Errorf("draft reference %s conflicts with suite.json", suiteName(path))
		}
	}
	doc, err := marshalDraft(*suite.sourceCase, true)
	return doc, suite.sourceRefs, err
}

func saveDraft(ctx context.Context, parent *os.Root, name string, suite *resolvedSuite, got capture) (err error) {
	doc, refs, err := draftDocument(suite, got)
	if err != nil {
		return err
	}
	stage := ".draft-" + rand.Text()
	if err = parent.Mkdir(stage, 0700); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, parent.RemoveAll(stage))
		}
	}()
	for path, data := range refs {
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = writeExclusive(parent, stage+"/"+path, data); err != nil {
			return err
		}
	}
	if err = writeExclusive(parent, stage+"/suite.json", doc); err != nil {
		return err
	}
	dir, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	resolved, err := resolveSuite(filepath.Join(dir.Name(), stage), runtime.GOOS, suite.Cases[0].ID)
	if err != nil {
		return fmt.Errorf("validate draft: %w", err)
	}
	if resolved.Inventory.SuiteDigest != digest(doc) {
		return fmt.Errorf("draft document changed")
	}
	for path, data := range refs {
		if resolved.Inventory.References[path] != digest(data) {
			return fmt.Errorf("draft reference changed")
		}
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return publishDraft(dir, stage, name)
}
