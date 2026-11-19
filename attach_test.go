package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The smallest files DetectContentType knows as a png and a jpeg.
var (
	tinyPNG  = []byte("\x89PNG\r\n\x1a\n rest")
	tinyJPEG = []byte("\xff\xd8\xff rest")
)

func photo64(b []byte) phonePhoto { return phonePhoto{Data: base64.StdEncoding.EncodeToString(b)} }

func TestDecodePhotos(t *testing.T) {
	now := time.Date(2026, 11, 18, 9, 5, 7, 0, time.UTC)
	got, err := decodePhotos([]phonePhoto{photo64(tinyJPEG), photo64(tinyPNG)}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].name != "photo-20261118-090507-1.jpg" || got[1].name != "photo-20261118-090507-2.png" {
		t.Errorf("names: %+v", got)
	}
	for name, photos := range map[string][]phonePhoto{
		"not base64":  {{Data: "%%%"}},
		"empty":       {{}},
		"not a photo": {photo64([]byte("#!/bin/sh\necho hi\n"))},
		"an svg":      {photo64([]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`))},
		"too many":    slices.Repeat([]phonePhoto{photo64(tinyPNG)}, maxPhotos+1),
	} {
		if _, err := decodePhotos(photos, now); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestWriteUploadKeepsBoth(t *testing.T) {
	dir := t.TempDir()
	a, err := writeUpload(dir, "shot.png", []byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := writeUpload(dir, "shot.png", []byte("two"))
	if err != nil {
		t.Fatal(err)
	}
	if a != ".agentctl/uploads/shot.png" || b != ".agentctl/uploads/shot-2.png" {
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
	rels := attachFiles(dir, []string{filepath.Join(src, "gone.jpg"), f})
	if len(rels) != 1 || rels[0] != ".agentctl/uploads/a.jpg" {
		t.Errorf("got %v", rels)
	}
	a := &app{o: options{attach: []string{f}}}
	if note := a.attachNote(dir); !strings.Contains(note, ".agentctl/uploads/a-2.jpg") {
		t.Errorf("note: %q", note)
	}
	if note := (&app{}).attachNote(dir); note != "" {
		t.Errorf("note without files: %q", note)
	}
}

func TestKeepPhotos(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	p := []photoFile{{"photo-1.jpg", tinyJPEG}}
	a, err := keepPhotos(p)
	if err != nil {
		t.Fatal(err)
	}
	b, err := keepPhotos(p)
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
	if _, err := keepPhotos(p); err != nil {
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
		if got := photoPrompt(c.text, c.rels); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}

func TestAttachArgs(t *testing.T) {
	o, err := parseArgs([]string{"--attach", "/tmp/a.png", "--attach=/tmp/b.png", "fix this"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(o.attach, []string{"/tmp/a.png", "/tmp/b.png"}) || !slices.Equal(o.args, []string{"fix this"}) {
		t.Errorf("attach %v, args %v", o.attach, o.args)
	}
	t.Chdir(t.TempDir())
	wd, _ := os.Getwd()
	got := queueArgs([]string{"--now", "--attach", "a.png", "--attach=b.png", "--", "fix this"})
	want := []string{"--attach", filepath.Join(wd, "a.png"), "--attach=" + filepath.Join(wd, "b.png"), "--", "fix this"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestScreenShowsUploads(t *testing.T) {
	dir := t.TempDir()
	png := []byte("\x89PNG\r\n\x1a\n0000")
	for name, data := range map[string][]byte{"a.png": png, "notes.png": []byte("just text")} {
		if err := writeIn(dir, filepath.Join(uploadsDir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	text := "> Photo from the phone, look at it: .agentctl/uploads/a.png\n" +
		"Read(.agentctl/uploads/a.png)\n" +
		"gone: .agentctl/uploads/b.jpg"
	got := screenHTML(forPhone(text), func(name string) string {
		if !hasUpload(dir, name) {
			return ""
		}
		return "up/" + name
	})
	if n := strings.Count(got, "<img"); n != 1 {
		t.Fatalf("want one picture, got %d: %s", n, got)
	}
	if !strings.Contains(got, `a.png</div><div class="shots"><img src="up/a.png"`) {
		t.Errorf("the picture is not under its line: %s", got)
	}

	if _, typ, err := readUpload(dir, "a.png"); err != nil || typ != "image/png" {
		t.Errorf("readUpload(a.png) = %q, %v", typ, err)
	}
	for _, name := range []string{"notes.png", "b.jpg", "../task", "../../attach.go", ""} {
		if _, _, err := readUpload(dir, name); err == nil {
			t.Errorf("readUpload(%q) gave a file", name)
		}
	}
}
