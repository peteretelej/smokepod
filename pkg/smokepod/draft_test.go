package smokepod

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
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
	if err = saveDraft(t.Context(), parent, name, s.Cases[0], capture{exit: &exit}); err == nil {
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
