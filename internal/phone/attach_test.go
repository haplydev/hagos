package phone

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/git"
)

// The smallest files DetectContentType knows as a png and a jpeg.
var (
	tinyPNG  = []byte("\x89PNG\r\n\x1a\n rest")
	tinyJPEG = []byte("\xff\xd8\xff rest")
)

func photo64(b []byte) Photo { return Photo{Data: base64.StdEncoding.EncodeToString(b)} }

func TestDecodePhotos(t *testing.T) {
	now := time.Date(2026, 11, 18, 9, 5, 7, 0, time.UTC)
	got, err := DecodePhotos([]Photo{photo64(tinyJPEG), photo64(tinyPNG)}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "photo-20261118-090507-1.jpg" || got[1].Name != "photo-20261118-090507-2.png" {
		t.Errorf("names: %+v", got)
	}
	for name, photos := range map[string][]Photo{
		"not base64":  {{Data: "%%%"}},
		"empty":       {{}},
		"not a photo": {photo64([]byte("#!/bin/sh\necho hi\n"))},
		"an svg":      {photo64([]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`))},
		"too many":    slices.Repeat([]Photo{photo64(tinyPNG)}, maxPhotos+1),
	} {
		if _, err := DecodePhotos(photos, now); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestWriteUploadKeepsBoth(t *testing.T) {
	dir := t.TempDir()
	a, err := WriteUpload(dir, "shot.png", []byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := WriteUpload(dir, "shot.png", []byte("two"))
	if err != nil {
		t.Fatal(err)
	}
	if a != ".hagos/uploads/shot.png" || b != ".hagos/uploads/shot-2.png" {
		t.Errorf("got %q and %q", a, b)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, a)); string(data) != "one" {
		t.Errorf("the first file changed: %q", data)
	}
}

func TestAttachFilesSkipsMissing(t *testing.T) {
	src, dir := t.TempDir(), t.TempDir()
	f := filepath.Join(src, "a.jpg")
	if err := os.WriteFile(f, tinyJPEG, 0o644); err != nil {
		t.Fatal(err)
	}
	rels := AttachFiles(dir, []string{filepath.Join(src, "gone.jpg"), f})
	if len(rels) != 1 || rels[0] != ".hagos/uploads/a.jpg" {
		t.Errorf("got %v", rels)
	}
}

func TestKeepPhotos(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	p := []PhotoFile{{Name: "photo-1.jpg", Data: tinyJPEG}}
	a, err := KeepPhotos(p)
	if err != nil {
		t.Fatal(err)
	}
	b, err := KeepPhotos(p)
	if err != nil {
		t.Fatal(err)
	}
	if a[0] == b[0] || filepath.Ext(a[0]) != ".jpg" || filepath.Dir(a[0]) != phonePhotoDir() {
		t.Errorf("paths: %v %v", a, b)
	}
	old := time.Now().Add(-31 * 24 * time.Hour)
	if err := os.Chtimes(a[0], old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := KeepPhotos(p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(a[0]); err == nil {
		t.Error("the old photo is still there")
	}
	if _, err := os.Stat(b[0]); err != nil {
		t.Error("the new photo is gone")
	}
}

func TestPhotoPrompt(t *testing.T) {
	for _, c := range []struct {
		text string
		rels []string
		want string
	}{
		{"fix it", nil, "fix it"},
		{"", []string{"a.jpg"}, "Photo from the phone, look at it: a.jpg"},
		{"like this", []string{"a.jpg", "b.jpg"}, "like this (Photos from the phone, look at them: a.jpg b.jpg)"},
	} {
		if got := PhotoPrompt(c.text, c.rels); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

func TestScreenShowsUploads(t *testing.T) {
	dir := t.TempDir()
	png := []byte("\x89PNG\r\n\x1a\n0000")
	for name, data := range map[string][]byte{"a.png": png, "notes.png": []byte("just text")} {
		if err := git.WriteIn(dir, filepath.Join(UploadsDir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	text := "> Photo from the phone, look at it: .hagos/uploads/a.png\n" +
		"Read(.hagos/uploads/a.png)\n" +
		"gone: .hagos/uploads/b.jpg"
	got := ScreenLines(ForPhone(text), func(name string) bool { return HasUpload(dir, name) })
	var shots []string
	for i, l := range got {
		for _, s := range l.Shots {
			shots = append(shots, fmt.Sprintf("%d:%s", i, s))
		}
	}
	// The picture is under the first line that names it, and only once.
	if strings.Join(shots, " ") != "0:a.png" {
		t.Fatalf("pictures = %q, want 0:a.png", shots)
	}

	if _, typ, err := ReadUpload(dir, "a.png"); err != nil || typ != "image/png" {
		t.Errorf("ReadUpload(a.png) = %q, %v", typ, err)
	}
	for _, name := range []string{"notes.png", "b.jpg", "../task", "../../attach.go", ""} {
		if _, _, err := ReadUpload(dir, name); err == nil {
			t.Errorf("ReadUpload(%q) gave a file", name)
		}
	}
}

// Half of the files is no use to the work: when one fails, all go.
func TestKeepPhotosFailsWhole(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	paths, err := KeepPhotos([]PhotoFile{{Name: "notes.md", Data: []byte("x")}, {Name: "no/such.diff"}})
	if err == nil || paths != nil {
		t.Errorf("paths %v, err %v", paths, err)
	}
	if left, _ := os.ReadDir(phonePhotoDir()); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}
