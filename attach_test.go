package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAttachNote(t *testing.T) {
	src, dir := t.TempDir(), t.TempDir()
	f := filepath.Join(src, "a.jpg")
	if err := os.WriteFile(f, []byte("\xff\xd8\xff rest"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &app{o: options{attach: []string{filepath.Join(src, "gone.jpg"), f}}}
	if note := a.attachNote(dir); !strings.Contains(note, ".agentctl/uploads/a.jpg") {
		t.Errorf("note: %q", note)
	}
	if note := a.attachNote(dir); !strings.Contains(note, ".agentctl/uploads/a-2.jpg") {
		t.Errorf("second note: %q", note)
	}
	if note := (&app{}).attachNote(dir); note != "" {
		t.Errorf("note without files: %q", note)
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
