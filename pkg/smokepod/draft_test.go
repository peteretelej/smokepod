package smokepod

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func draftRun(t *testing.T, opts DraftOptions) (Report, error) {
	t.Helper()
	var before Inventory
	if opts.Suite != "" {
		var err error
		before, err = ResolveSuite(opts.Suite, runtime.GOOS, opts.Case)
		if err != nil {
			t.Fatal(err)
		}
	}
	r, err := Draft(t.Context(), opts)
	if opts.Suite != "" {
		after, readErr := ResolveSuite(opts.Suite, runtime.GOOS, opts.Case)
		if readErr != nil || !reflect.DeepEqual(before, after) {
			t.Fatal("suite or referenced bytes changed")
		}
	}
	return r, err
}

func TestDraftObservations(t *testing.T) {
	root := suiteTemp(t)
	target := checkTarget(t, "")
	opts := DraftOptions{Target: target, Out: filepath.Join(root, "new"), Case: "binary", Args: []string{"binary"}}
	report, err := draftRun(t, opts)
	if err != nil || *report.Results[0].Exit != 7 {
		t.Fatalf("%+v, %v", report, err)
	}
	s, err := resolveSuite(opts.Out, runtime.GOOS, "binary")
	if err != nil || len(s.Inventory.References) != 1 || !bytes.Equal(s.Cases[0].Stdout, []byte{255, 0, '\r', '\n'}) {
		t.Fatalf("%+v, %v", s, err)
	}
	if !checked(t, target, opts.Out).Passed() {
		t.Fatal("draft does not replay")
	}
	if _, err := draftRun(t, opts); err == nil {
		t.Fatal("overwrote previous draft")
	}
	if !checked(t, target, opts.Out).Passed() {
		t.Fatal("draft changed")
	}
	dir := checkSuite(t, `{"id":"change","variant":"fr","args":["write"],"stdin":{"file":"bytes.bin"},"input":{"report":{"file":"bytes.bin"}},"expect":{"exit":1,"stdout":{"file":"bytes.bin"},"files":{"side":{"absent":true},"expected":{"file":"bytes.bin"}}}}`)
	original := "\x00\xff\r\n"
	suiteWrite(t, dir, "bytes.bin", original)
	opts = DraftOptions{Target: target, Out: filepath.Join(root, "copy"), Suite: dir, Case: "change"}
	report, err = draftRun(t, opts)
	if err != nil {
		t.Fatal(err)
	}
	r := report.Results[0]
	if !slices.Equal(fields(r), []string{"exit", "stdout", "files/expected", "files/report"}) || r.Differences[1].Expected.SHA256 != digest([]byte(original)) {
		t.Fatal(r)
	}
	s, err = resolveSuite(opts.Out, runtime.GOOS, "change")
	if err != nil {
		t.Fatal(err)
	}
	c := s.Cases[0]
	if c.Variant != "fr" || string(c.Stdin) != original || string(c.Expected["report"]) != original || string(c.Expected["expected"]) != original || !c.Files["side"].Absent || !c.Files["report"].Implicit {
		t.Fatal(c)
	}
	if replay := checked(t, target, opts.Out); !slices.Equal(fields(replay.Results[0]), []string{"files/expected", "files/report"}) {
		t.Fatal("file change silently accepted")
	}
}

func TestDraftSharedReferences(t *testing.T) {
	var inputs []string
	for i := range 1024 {
		inputs = append(inputs, fmt.Sprintf(`"f%d":{"file":"shared"}`, i))
	}
	source := checkSuite(t, `{"id":"case","args":[],"input":{`+strings.Join(inputs, ",")+`}}`)
	data := strings.Repeat("x", 1024)
	suiteWrite(t, source, "shared", data)
	opts := DraftOptions{Target: checkTarget(t, ""), Suite: source, Out: filepath.Join(suiteTemp(t), "copy"), Case: "case"}
	if r, err := draftRun(t, opts); err != nil || !r.Passed() {
		t.Fatalf("record shared inputs: %v, %v", err, r.Errors)
	}
	replay := checked(t, opts.Target, opts.Out)
	if !replay.Passed() || len(replay.References) != 1 || len(replay.Results[0].Files) != len(inputs) {
		t.Fatal("shared inputs did not replay")
	}
	want := digest([]byte(data))
	for name, file := range replay.Results[0].Files {
		if file.SHA256 != want {
			t.Fatalf("input %q changed", name)
		}
	}
}

func TestDraftEncodingLimits(t *testing.T) {
	for _, limit := range []string{"bytes", "tokens"} {
		t.Run(limit, func(t *testing.T) {
			var members []string
			count := 1024
			prefix := strings.Repeat(strings.Repeat("d", 250)+"/", 3) + strings.Repeat("f", 247)
			if limit == "tokens" {
				count, prefix = 6600, "f"
			}
			for i := range count {
				value := `{"file":"x"}`
				if limit == "tokens" && i >= 512 {
					value = `"01234567890123456789"`
				}
				members = append(members, fmt.Sprintf(`"%s%04d":%s`, prefix, i, value))
			}
			input := strings.Join(members, ",")
			files := ""
			if limit == "tokens" {
				files = input
			}
			source := checkSuite(t, `{"id":"case","args":[],"stdin":"","input":{`+input+`},"expect":{"exit":0,"stdout":{"file":"x"},"stderr":"","files":{`+files+`}}}`)
			suiteWrite(t, source, "x", strings.Repeat("x", 1024))
			exit := 0
			roundTripDraft(t, source, capture{exit: &exit, stdout: []byte{0, 255}})
		})
	}
}

func roundTripDraft(t *testing.T, source string, got capture) (*resolvedSuite, string) {
	t.Helper()
	before, err := resolveSuite(source, runtime.GOOS, "case")
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(suiteTemp(t), "copy")
	parent, name, err := draftParent(t.Context(), out, source)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = parent.Close() }()
	if err := saveDraft(t.Context(), parent, name, before, got); err != nil {
		t.Fatal(err)
	}
	after, err := resolveSuite(out, runtime.GOOS, "case")
	if err != nil {
		t.Fatal(err)
	}
	a, b := before.Cases[0], after.Cases[0]
	if !reflect.DeepEqual(a.Input, b.Input) || !reflect.DeepEqual(a.Files, b.Files) ||
		!reflect.DeepEqual(a.Expected, b.Expected) || !bytes.Equal(a.Stdin, b.Stdin) ||
		!bytes.Equal(b.Stdout, got.stdout) || !bytes.Equal(b.Stderr, got.stderr) || b.Exit != *got.exit {
		t.Fatal("did not preserve inputs, file requirements and the new output")
	}
	if unchanged, err := ResolveSuite(source, runtime.GOOS, "case"); err != nil || !reflect.DeepEqual(unchanged, before.Inventory) {
		t.Fatal("source suite or referenced bytes changed")
	}
	return after, out
}

func TestDraftCombinedLimits(t *testing.T) {
	exit := 7
	got := capture{exit: &exit, stdout: []byte{255, 0, '\r', '\n'}}
	const prefix = `{"id":"case","args":["binary"],"input":{`
	check := func(t *testing.T, body, shared string, wantRefs int) *resolvedSuite {
		t.Helper()
		source := checkSuite(t, prefix+body+`}`)
		if shared != "" {
			suiteWrite(t, source, "x", shared)
		}
		if info, err := os.Stat(filepath.Join(source, "suite.json")); err != nil || info.Size() != maxSuiteBytes {
			t.Fatal("test source must fill the document")
		}
		after, _ := roundTripDraft(t, source, got)
		if len(after.Inventory.References) != wantRefs {
			t.Fatalf("got %d references, want %d", len(after.Inventory.References), wantRefs)
		}
		return after
	}
	members := func(values []string) string {
		for i, value := range values {
			values[i] = fmt.Sprintf(`"f%04d":"%s"`, i, value)
		}
		return strings.Join(values, ",")
	}
	t.Run("large input", func(t *testing.T) {
		files := members(slices.Repeat([]string{strings.Repeat("x", 64)}, 6600))
		check(t, files+`,"data":"`+strings.Repeat("a", 58480)+`"},"expect":{"files":{`+files+`}}`, "", 2)
	})
	t.Run("mixed literals", func(t *testing.T) {
		values := slices.Repeat([]string{strings.Repeat("a", 1023)}, 356)
		values = append(values, strings.Repeat("a", 55))
		files := members(append(values, slices.Repeat([]string{strings.Repeat("a", 14)}, 6243)...))
		check(t, files+`},"expect":{"files":{`+files+`}}`, "", 2)
	})
	sharedInputs := func(trim int) string {
		dir := strings.Repeat(strings.Repeat("d", 250)+"/", 3)
		leaf := strings.Repeat("f", 251)
		var paths []string
		for i := range 1024 {
			paths = append(paths, fmt.Sprintf(`"%s%s%04d":{"file":"x"}`, dir, leaf[trim:], i))
			trim = 0
		}
		return strings.Join(paths, ",") + `}`
	}
	t.Run("changed shared stream", func(t *testing.T) {
		check(t, sharedInputs(107)+`,"expect":{"exit":7,"stdout":{"file":"x"}}`, strings.Repeat("x", 1024), 2)
	})
	t.Run("short shared input", func(t *testing.T) {
		check(t, sharedInputs(65), "abcdefgh", 1)
	})
	t.Run("one optional reference", func(t *testing.T) {
		// The new stream leaves room for one more reference only if the
		// single NUL is inlined. Moving the small literal first cannot fit.
		var files []string
		for i := range 13099 {
			files = append(files, fmt.Sprintf(`"f%d":{"absent":true}`, i))
		}
		tail := `","small":"01234567890123456789","tiny":{"file":"x"}},"expect":{"files":{` + strings.Join(files, ",") + `}}`
		fill := maxSuiteBytes - len(`{"version":1,"cases":[`+prefix+`"data":"`+tail+`}]}`)
		draft := check(t, `"data":"`+strings.Repeat("a", fill)+tail, "\x00", 2)
		overflow := got
		overflow.stderr = []byte{254}
		if _, _, err := draftDocument(draft, overflow); err == nil {
			t.Fatal("accepted a draft exceeding the token limit")
		}
	})
}

func TestDraftReferenceNames(t *testing.T) {
	target := checkTarget(t, "")
	type file struct{ name, data string }
	var text, binary, inputs []file
	for i := range 36 {
		name := strconv.FormatInt(int64(i), 36)
		text = append(text, file{strconv.FormatInt(int64(i+1), 36), strings.Repeat("a", 1023) + fmt.Sprintf("%02d", i)})
		binary = append(binary, file{name, string([]byte{0x80 + byte(i)})})
		inputs = append(inputs, file{name, string([]byte{255, byte(i)})})
	}
	common := strings.Repeat("x", 1024)
	for _, tc := range []struct {
		name         string
		single       []file
		shared       file
		trim         int
		binaryOutput bool
	}{
		{"36 binary", binary[:35], binary[35], 57, false},
		{"37 binary", binary, file{"_", "\xa4"}, 57, false},
		{"37 text", text, file{"0", common}, 58, false},
		{"one byte saving", text, file{"0", "abcdefghijk"}, 58, false},
		{"new binary output", inputs[:35], file{"z", common}, 110, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := suiteTemp(t)
			exit, args := 0, "[]"
			got := capture{exit: &exit}
			if tc.binaryOutput {
				exit, args = 7, `["binary"]`
				got.stdout = []byte{255, 0, '\r', '\n'}
			}
			dir := strings.Repeat(strings.Repeat("d", 250)+"/", 3)
			leaf, trim := strings.Repeat("f", 251), tc.trim
			var members []string
			for i := range 1024 {
				name := tc.shared.name
				if i < len(tc.single) {
					name = tc.single[i].name
					suiteWrite(t, source, name, tc.single[i].data)
				}
				members = append(members, fmt.Sprintf(`"%s%s%04d":{"file":"%s"}`, dir, leaf[trim:], i, name))
				trim = 0
			}
			suiteWrite(t, source, tc.shared.name, tc.shared.data)
			doc := `{"version":1,"cases":[{"id":"case","args":` + args + `,"input":{` + strings.Join(members, ",") + `}}]}`
			wantSize := maxSuiteBytes
			if tc.binaryOutput {
				wantSize -= 45
			}
			if len(doc) != wantSize {
				t.Fatalf("source has %d bytes, want %d", len(doc), wantSize)
			}
			suiteWrite(t, source, "suite.json", doc)
			after, out := roundTripDraft(t, source, got)
			want := len(tc.single) + 1
			if tc.binaryOutput {
				want++
				if !checked(t, target, out).Passed() {
					t.Fatal("new binary output did not replay")
				}
			}
			if n := len(after.Inventory.References); n != want {
				t.Fatalf("got %d references, want %d", n, want)
			}
		})
	}
}

func TestDraftSourceLayout(t *testing.T) {
	// After the binary inputs, only three references fit the token limit.
	// The three longer literals save less than three uses of the short name z.
	source := suiteTemp(t)
	var inputs, files []string
	for i := range 36 * 36 {
		name := strconv.FormatInt(int64(i), 36)
		if name == "z" {
			continue
		}
		suiteWrite(t, source, name, string([]byte{255, byte(i >> 8), byte(i)}))
		inputs = append(inputs, fmt.Sprintf(`"b%d":{"file":"%s"}`, i, name))
	}
	suiteWrite(t, source, "z", "xxxxxxxxxxx")
	for i := range 3 {
		inputs = append(inputs, fmt.Sprintf(`"x%d":{"file":"z"},"v%d":"abcdefghijk%d"`, i, i, i))
	}
	for i := range 11803 {
		width := 62
		if i < 5286 {
			width++
		}
		files = append(files, fmt.Sprintf(`"%sf%d":{"absent":true}`, strings.Repeat("d", width), i))
	}
	doc := `{"version":1,"cases":[{"id":"case","args":[],"input":{` + strings.Join(inputs, ",") + `},"expect":{"files":{` + strings.Join(files, ",") + `}}}]}`
	if len(doc) != maxSuiteBytes {
		t.Fatalf("source has %d bytes, want %d", len(doc), maxSuiteBytes)
	}
	suiteWrite(t, source, "suite.json", doc)
	exit := 0
	after, _ := roundTripDraft(t, source, capture{exit: &exit})
	if after.Inventory.References["z"] != digest([]byte("xxxxxxxxxxx")) {
		t.Fatal("lost shared source reference")
	}
}

func TestDraftSourceLayoutGuards(t *testing.T) {
	resolve := func(path string) *resolvedSuite {
		dir := suiteTemp(t)
		suiteWrite(t, dir, path, "saved")
		source := suiteWrite(t, dir, "custom.json", `{"version":1,"cases":[{"id":"other","args":[]},{"id":"case","args":[],"stdin":{"file":"`+path+`"}}]}`)
		suite, err := resolveSuite(source, runtime.GOOS, "case")
		if err != nil {
			t.Fatal(err)
		}
		return suite
	}
	exit, changed := 0, 1
	suite := resolve("bytes/in")
	doc, refs, err := sourceDraft(suite, capture{exit: &exit})
	if err != nil {
		t.Fatal(err)
	}
	entry, err := decodeSuite(doc)
	if err != nil || len(entry.Cases) != 1 || entry.Cases[0].ID != "case" || string(refs["bytes/in"]) != "saved" {
		t.Fatal("lost selected case or resolved reference")
	}
	for _, got := range []capture{{exit: &changed}, {exit: &exit, stdout: []byte("x")}, {exit: &exit, stderr: []byte("x")}} {
		if _, _, err := sourceDraft(suite, got); err == nil {
			t.Fatal("reused a stale observation")
		}
	}
	for _, path := range []string{"suite.json", "Suite.JSON/in"} {
		if _, _, err := sourceDraft(resolve(path), capture{exit: &exit}); err == nil {
			t.Fatalf("accepted conflicting reference %q", path)
		}
	}
}

func TestDraftLargerStream(t *testing.T) {
	input := strings.Repeat("a", maxSuiteBytes-len(`{"version":1,"cases":[{"id":"case","args":["binary"],"input":{"data":""}}]}`))
	source := checkSuite(t, `{"id":"case","args":["binary"],"input":{"data":"`+input+`"}}`)
	opts := DraftOptions{Target: checkTarget(t, ""), Out: filepath.Join(suiteTemp(t), "copy"), Suite: source, Case: "case"}
	if _, err := draftRun(t, opts); err != nil {
		t.Fatal(err)
	}
	got, err := resolveSuite(opts.Out, runtime.GOOS, opts.Case)
	if err != nil || string(got.Cases[0].Input["data"]) != input || !checked(t, opts.Target, opts.Out).Passed() {
		t.Fatalf("failed to preserve bytes: %v", err)
	}
}

func TestDraftCanceled(t *testing.T) {
	root := suiteTemp(t)
	started := filepath.Join(root, "started")
	opts := DraftOptions{Target: checkTarget(t, ""), Out: filepath.Join(root, "proposal"), Case: "case", Args: []string{"marker", started}}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, stop := context.WithDeadline(t.Context(), time.Time{})
	defer stop()
	for _, ctx := range []context.Context{canceled, expired} {
		r, err := Draft(ctx, opts)
		var usage *UsageError
		if !errors.Is(err, ctx.Err()) || errors.As(err, &usage) || len(r.Errors) != 1 || r.Errors[0].Stage != "run" ||
			len(r.Cases) != 1 || r.Cases[0].ID != opts.Case || r.PlanDigest == "" || len(r.Results) != 0 {
			t.Errorf("canceled draft: %+v, %v", r, err)
		}
		for _, path := range []string{started, opts.Out} {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatalf("expected no %q, got %v", path, err)
			}
		}
	}
}

func TestDraftPublication(t *testing.T) {
	root := suiteTemp(t)
	target := checkTarget(t, "")
	source := checkSuite(t, `{"id":"case","args":[],"stdin":{"file":"refs/in"}}`)
	suiteWrite(t, source, "refs/in", "saved")
	legacy := filepath.Join(root, "old")
	suiteWrite(t, legacy, ManifestFileName, "saved")
	for _, marker := range []string{ScaffoldFileName, "smoke.fixture.json"} {
		store := filepath.Join(root, "scenarios-"+marker+"-store")
		suiteWrite(t, store, marker, "saved")
		nested := filepath.Join(store, "sub")
		if err := os.Mkdir(nested, 0700); err != nil {
			t.Fatal(err)
		}
		started := filepath.Join(root, "started")
		opts := DraftOptions{Target: target, Out: filepath.Join(nested, "proposed"), Case: "case", Args: []string{"marker", started}}
		r, err := draftRun(t, opts)
		if _, statErr := os.Stat(started); err == nil || len(r.Results) != 0 || !os.IsNotExist(statErr) {
			t.Errorf("accepted draft under %s", store)
		}
		sibling := filepath.Join(root, "ordinary-"+marker+"-store")
		if err := os.MkdirAll(filepath.Join(sibling, marker), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(sibling, "sub"), 0700); err != nil {
			t.Fatal(err)
		}
		opts.Out, opts.Args = filepath.Join(sibling, "sub", "proposed"), []string{}
		if _, err := draftRun(t, opts); err != nil {
			t.Errorf("sibling directory %q: %v", marker, err)
		} else if _, err := ResolveSuite(opts.Out, runtime.GOOS, opts.Case); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := draftRun(t, DraftOptions{Target: target, Args: []string{}, Out: filepath.Join(root, "sibling"), Case: "case"}); err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{"", source, source + string(os.PathSeparator) + "proposed", filepath.Join(source, "refs", "out"), filepath.Join(legacy, "out"), target, filepath.Join(root, "missing", "out"), filepath.Join(root, "nul"), filepath.Join(root, "ambiguous.")} {
		r, err := draftRun(t, DraftOptions{Target: target, Suite: source, Out: out, Case: "case"})
		if err == nil || len(r.Results) != 0 {
			t.Fatalf("accepted %q: %+v", out, r)
		}
	}
	link := filepath.Join(root, "alias")
	if err := os.Symlink(root, link); err == nil {
		if _, err := draftRun(t, DraftOptions{Target: target, Out: filepath.Join(link, "proposal"), Args: []string{}, Case: "case"}); err == nil {
			t.Fatal("wrote through link")
		}
	} else if runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	out := filepath.Join(root, "unpublished")
	if _, err := draftRun(t, DraftOptions{Target: target, Out: out, Args: []string{"overflow"}, Case: "overflow"}); err == nil {
		t.Fatal("recorded incomplete result")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("partial publication")
	}
	// A directory appearing between validation and publication must survive.
	parent, name, err := draftParent(t.Context(), out, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = parent.Close() }()
	if err = os.Mkdir(out, 0700); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	s, err := resolveSuite(source, runtime.GOOS, "case")
	if err != nil {
		t.Fatal(err)
	}
	exit := 0
	if err = saveDraft(t.Context(), parent, name, s, capture{exit: &exit}); err == nil {
		t.Fatal("overwrote empty directory")
	}
	after, err := os.Stat(out)
	if err != nil || !os.SameFile(original, after) {
		t.Fatal("destination replaced")
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".draft-") {
			t.Fatalf("left %q", e.Name())
		}
	}
}
