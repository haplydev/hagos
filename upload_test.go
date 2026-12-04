package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanse/agentctl/internal/git"
	"github.com/hanse/agentctl/internal/phone"
)

func TestGithubSlug(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:hanse/car-parts-shop.git":     "hanse/car-parts-shop",
		"https://github.com/hanse/car-parts-shop.git": "hanse/car-parts-shop",
		"https://github.com/hanse/car-parts-shop":     "hanse/car-parts-shop",
		"ssh://git@github.com/o/r.git":                "o/r",
		"git@gitlab.com:o/r.git":                      "",
		"/tmp/bare.git":                               "",
	} {
		if got := git.GitHubSlug(in); got != want {
			t.Errorf("githubSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUpload(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"remote", "add", "origin", "git@github.com:o/r.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	// A gh that logs its arguments, and answers the repo's ID or a link.
	bin, log := t.TempDir(), filepath.Join(dir, "gh.log")
	gh := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + log + "\"\ncase \"$*\" in *uploads.github.com*) echo https://github.com/user-attachments/assets/abc ;; *) echo 42 ;; esac\n"
	os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	shot, notes := filepath.Join(dir, "1 før.PNG"), filepath.Join(dir, "notes.txt")
	os.WriteFile(shot, []byte("png"), 0o644)
	os.WriteFile(notes, []byte("text"), 0o644)
	r, _ := git.Find(dir)
	a := &app{r: r}

	// A file GitHub does not take stops it before anything is sent.
	if err := a.upload([]string{shot, notes}); err == nil || !strings.Contains(err.Error(), "images and videos") {
		t.Errorf("upload of a .txt: %v", err)
	}
	if _, err := os.Stat(log); err == nil {
		t.Error("gh ran for an upload that could not work")
	}

	if err := a.upload([]string{shot}); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(log)
	want := "https://uploads.github.com/user-attachments/assets?content_type=image%2Fpng&name=1+f%C3%B8r.PNG&repository_id=42"
	if !strings.Contains(string(calls), "api repos/o/r ") || !strings.Contains(string(calls), want) || !strings.Contains(string(calls), "--input "+shot) {
		t.Errorf("gh calls:\n%s", calls)
	}

	link := "https://github.com/user-attachments/assets/abc"
	if got := attachmentMarkdown(shot, link); got != "![1 før]("+link+")" {
		t.Errorf("image line = %q", got)
	}
	if got := attachmentMarkdown("demo.mp4", link); got != link {
		t.Errorf("video line = %q", got)
	}
	if phone.EscapePath("you-loop/1 før.png") != "you-loop/1%20f%C3%B8r.png" {
		t.Error(phone.EscapePath("you-loop/1 før.png"))
	}
}
