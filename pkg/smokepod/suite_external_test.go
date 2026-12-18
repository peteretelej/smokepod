package smokepod_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/peteretelej/smokepod/pkg/smokepod"
)

func TestSuiteInventory(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	doc := `{"version":1,"cases":[
		{"id":"save","variant":"empty","args":[],"input":{"a":"","b":"b","c":"c","d":"d"},
		 "expect":{"files":{"b":"new","c":{"absent":true},"output":""}}},
		{"id":"skip","disabled":true,"args":[],"stdin":{"file":"missing"}},
		{"id":"win","platforms":["windows"],"args":[],"stdin":{"file":"missing"}},
		{"id":"other","args":["*.log"]}]}`
	if err := os.WriteFile(filepath.Join(dir, "suite.json"), []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	all, err := smokepod.ResolveSuite(dir, "linux", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Cases) != 2 || all.Cases[0].ID != "save" || all.Cases[0].Variant != "empty" ||
		all.Cases[0].Platform != "linux" || all.Cases[1].ID != "other" || all.Cases[1].Variant != "" {
		t.Fatalf("selection = %+v", all.Cases)
	}
	files := all.Cases[0].Files
	if len(files) != 5 || !files["a"].Implicit || !files["d"].Implicit || files["b"].Implicit ||
		!files["c"].Absent || files["c"].Implicit || files["output"].Absent {
		t.Fatalf("requirements = %+v", files)
	}
	for _, id := range []string{"skip", "win", "missing", "SAVE"} {
		if _, err := smokepod.ResolveSuite(dir, "linux", id); err == nil {
			t.Errorf("accepted unavailable filter %q", id)
		}
	}
	for _, platform := range []string{"", "Windows", "freebsd"} {
		if _, err := smokepod.ResolveSuite(dir, platform, ""); err == nil {
			t.Errorf("accepted platform %q", platform)
		}
	}
	if _, err := smokepod.ResolveSuite(dir, "windows", ""); err == nil {
		t.Fatal("selected a case without its required file")
	}
	one, err := smokepod.ResolveSuite(dir, "windows", "other")
	if err != nil || len(one.Cases) != 1 || one.Cases[0].ID != "other" {
		t.Fatalf("filtered selection = %+v, %v", one, err)
	}
}
