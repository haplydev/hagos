package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// notInStorageDoc are state files and folders from before
// TestStateFilesInStorageDoc that docs/storage.md does not list yet. Do not
// add to it: add a row to docs/storage.md instead.
var notInStorageDoc = map[string]bool{
	"herdr-config.toml": true,
	"next-last":         true,
	"plain":             true,
	"ssh-%C":            true,
	"variants":          true,
}

// TestStateFilesInStorageDoc fails when the code writes a file or folder
// right under the state folder (filepath.Join(config.StateDir(), "name"))
// that docs/storage.md does not name. The row says what the file is, who
// writes it, and what removes it, so nothing stays behind for good.
func TestStateFilesInStorageDoc(t *testing.T) {
	doc, err := os.ReadFile("docs/storage.md")
	if err != nil {
		t.Fatal(err)
	}
	join := regexp.MustCompile(`filepath\.Join\((?:config\.)?StateDir\(\),\s*"([^"]+)"`)
	found := map[string]string{}
	err = filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "build") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range join.FindAllStringSubmatch(string(src), -1) {
			found[m[1]] = path
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) == 0 {
		t.Fatal("found no filepath.Join(config.StateDir(), ...) calls; did StateDir move?")
	}
	for name, path := range found {
		// `name`, or a path in it: `name/...`
		listed := regexp.MustCompile("`" + regexp.QuoteMeta(name) + "[`/]").Match(doc)
		switch {
		case !listed && !notInStorageDoc[name]:
			t.Errorf("%s writes %q in the state folder, but docs/storage.md does not list it. Add a row: what it is, who writes it, and what removes it.", path, name)
		case listed && notInStorageDoc[name]:
			t.Errorf("docs/storage.md now lists %q: take it out of notInStorageDoc", name)
		}
	}
}
