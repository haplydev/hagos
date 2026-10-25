package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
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
		if got := githubSlug(in); got != want {
			t.Errorf("githubSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUploadSetting(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"remote", "add", "origin", "git@github.com:o/r.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	shot := filepath.Join(dir, "a.png")
	os.WriteFile(shot, []byte("png"), 0o644)
	r, _ := findRepo(dir)
	a := &app{r: r, cfg: Config{Upload: "dropbox"}}
	if err := a.upload([]string{shot}); err == nil || !strings.Contains(err.Error(), `"branch" or "gist"`) {
		t.Errorf("upload = dropbox: %v", err)
	}
	if escapePath("you-loop/1 før.png") != "you-loop/1%20f%C3%B8r.png" {
		t.Error(escapePath("you-loop/1 før.png"))
	}
}

func TestUploadAssets(t *testing.T) {
	root := t.TempDir()
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	bare := filepath.Join(root, "origin.git")
	run(root, "init", "-q", "--bare", bare)
	clone := func(name string) string {
		dir := filepath.Join(root, name)
		run(root, "init", "-q", "-b", "main", dir)
		run(dir, "commit", "-q", "--allow-empty", "-m", "code")
		run(dir, "remote", "add", "origin", bare)
		return dir
	}
	a, b := clone("a"), clone("b")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	shot := filepath.Join(root, "1-cart-before.png")
	os.WriteFile(shot, []byte("png one"), 0o644)

	first, paths, err := uploadAssets(a, "you-loop-ux-1025-1415", []string{shot})
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != "you-loop-ux-1025-1415/1-cart-before.png" {
		t.Errorf("paths = %v", paths)
	}
	if got := run(bare, "show", first+":"+paths[0]); got != "png one" {
		t.Errorf("on origin: %q", got)
	}
	if run(a, "status", "--porcelain") != "" || run(a, "log", "--format=%s", "main") != "code" {
		t.Error("the checkout changed")
	}

	// b has not seen a's upload: its upload goes on top, and a's file stays.
	os.WriteFile(shot, []byte("png two"), 0o644)
	second, _, err := uploadAssets(b, "other", []string{shot})
	if err != nil {
		t.Fatal(err)
	}
	if parent := run(bare, "rev-parse", second+"^"); parent != first {
		t.Errorf("second upload's parent = %s, want %s", parent, first)
	}
	if got := run(bare, "show", second+":"+paths[0]); got != "png one" {
		t.Errorf("first file lost: %q", got)
	}
	if got := run(bare, "show", first+":"+paths[0]); got != "png one" {
		t.Errorf("first link changed: %q", got)
	}
}
