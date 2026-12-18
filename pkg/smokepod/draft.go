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
	if err = saveDraft(ctx, parent, name, suite.Cases[0], captured); err != nil {
		report.issue("draft", err, nil, nil)
	}
	return report, err
}

func draftSuite(opts DraftOptions) (*resolvedSuite, error) {
	if !suiteLabel.MatchString(opts.Case) || (opts.Suite == "") != (opts.Args != nil) {
		return nil, fmt.Errorf("provide a case ID and either a suite or literal arguments after --")
	}
	if opts.Suite != "" {
		return resolveSuite(opts.Suite, runtime.GOOS, opts.Case)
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

type draftFormat int

const (
	formattedDraft draftFormat = iota
	compactDraft
	externalDraft
)

func draftDocument(c resolvedCase, got capture) ([]byte, map[string][]byte, error) {
	if got.exit == nil || *got.exit < 0 || *got.exit > 255 {
		return nil, nil, fmt.Errorf("native exit cannot be represented in a suite")
	}
	// Moving inline data to files costs extra JSON tokens. Keep the
	// original mix in compact form before trying to free more space.
	for _, format := range []draftFormat{formattedDraft, compactDraft} {
		doc, refs, err := encodeDraft(c, got, format)
		if err != nil {
			return nil, nil, err
		}
		if len(doc) > maxSuiteBytes {
			continue
		}
		if _, err := decodeSuite(doc); err == nil {
			return doc, refs, nil
		}
	}
	return encodeDraft(c, got, externalDraft)
}

func encodeDraft(c resolvedCase, got capture, format draftFormat) ([]byte, map[string][]byte, error) {
	compact := format != formattedDraft
	refs := make(map[string][]byte)
	names := make(map[string]string)
	value := func(source suiteValue, data []byte) suiteValue {
		if source.absent || format == compactDraft && source.file == "" && source.text == string(data) {
			return source
		}
		// Keep shorter validated paths disjoint from generated four-digit
		// names. Repeated one-byte references can fill the entire document.
		if compact && source.file != "" && len(source.file) < 4 {
			refs[source.file] = data
			return source
		}
		if len(data) <= 1024 && utf8.Valid(data) && !bytes.ContainsRune(data, 0) {
			v := suiteValue{text: string(data)}
			if !compact {
				return v
			}
			if b, err := v.MarshalJSON(); err == nil && len(b) <= len(`{"file":"0000"}`) {
				return v
			}
		}
		hash := digest(data)
		name, ok := names[hash]
		if !ok {
			name = "bytes/" + hash + ".bin"
			if compact {
				name = fmt.Sprintf("%04x", len(names))
			}
			names[hash] = name
			refs[name] = data
		}
		return suiteValue{file: name}
	}
	entry := c.source
	entry.Stdin = value(entry.Stdin, c.Stdin)
	entry.Input = maps.Clone(entry.Input)
	for _, path := range slices.Sorted(maps.Keys(entry.Input)) {
		entry.Input[path] = value(entry.Input[path], c.Input[path])
	}
	entry.Expect.Exit = *got.exit
	// A changed stream must not overwrite a reference shared with input.
	if !bytes.Equal(c.Stdout, got.stdout) {
		entry.Expect.Stdout = suiteValue{}
	}
	if !bytes.Equal(c.Stderr, got.stderr) {
		entry.Expect.Stderr = suiteValue{}
	}
	entry.Expect.Stdout = value(entry.Expect.Stdout, got.stdout)
	entry.Expect.Stderr = value(entry.Expect.Stderr, got.stderr)
	entry.Expect.Files = maps.Clone(entry.Expect.Files)
	for _, path := range slices.Sorted(maps.Keys(entry.Expect.Files)) {
		entry.Expect.Files[path] = value(entry.Expect.Files[path], c.Expected[path])
	}
	doc, err := json.Marshal(suiteDocument{Version: 1, Cases: []suiteCase{entry}}, json.Deterministic(true), json.OmitZeroStructFields(compact), jsontext.WithIndent("  "), jsontext.Multiline(!compact))
	if !compact {
		doc = append(doc, '\n')
	}
	return doc, refs, err
}

func saveDraft(ctx context.Context, parent *os.Root, name string, c resolvedCase, got capture) (err error) {
	doc, refs, err := draftDocument(c, got)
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
	resolved, err := resolveSuite(filepath.Join(dir.Name(), stage), runtime.GOOS, c.ID)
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
