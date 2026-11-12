package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDigestConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	dir := filepath.Join(home, "agentctl")
	os.MkdirAll(dir, 0o755)
	write := func(name, text string) { os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644) }

	write("config.toml", "[digest]\nat = [\"06:30\"]\nrepos = [\"myapp\"]\n")
	cfg, err := loadConfig(&Repo{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Digest == nil || cfg.Digest.At[0] != "06:30" || cfg.Digest.Repos[0] != "myapp" || cfg.Digest.model() != "sonnet" {
		t.Errorf("digest = %+v", cfg.Digest)
	}

	// Without at it comes at 07:00.
	if got := (DigestConfig{}).schedule().nextAt(time.Date(2026, 11, 12, 8, 0, 0, 0, time.Local)); got != time.Date(2026, 11, 13, 7, 0, 0, 0, time.Local) {
		t.Errorf("next = %v", got)
	}

	write("config.toml", "[digest]\nat = [\"7am\"]\n")
	if _, err := loadConfig(&Repo{}); err == nil || !strings.Contains(err.Error(), "digest.at") {
		t.Errorf("bad at: %v", err)
	}

	write("config.toml", "[repos.myapp.digest]\nat = [\"07:00\"]\n")
	if _, err := loadConfig(&Repo{}); err == nil || !strings.Contains(err.Error(), "top level") {
		t.Errorf("digest in a repo: %v", err)
	}

	// The hub's digest is the hub's: it does not run on the machines it syncs to.
	write("config.toml", "")
	write(hubConfigFile, "[digest]\n")
	if cfg, err := loadConfig(&Repo{}); err != nil || cfg.Digest != nil {
		t.Errorf("hub digest = %+v, %v", cfg.Digest, err)
	}

	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, ".agentctl.toml"), []byte("[digest]\n"), 0o644)
	if _, err := loadConfig(&Repo{Primary: repo, Name: "x"}); err == nil || !strings.Contains(err.Error(), "home config") {
		t.Errorf("digest in .agentctl.toml: %v", err)
	}
}

func TestRepoChangesSince(t *testing.T) {
	primary, _, run := gitRepoWithOrigin(t)
	// Someone else pushes to origin from another clone.
	other := filepath.Join(t.TempDir(), "other")
	origin := filepath.Join(filepath.Dir(primary), "origin.git")
	run(filepath.Dir(other), "clone", "-q", origin, other)
	commit := func(file, msg string) {
		os.WriteFile(filepath.Join(other, file), []byte(msg+"\n"), 0o644)
		run(other, "add", ".")
		run(other, "commit", "-qm", msg)
	}
	r := knownRepo{Name: "repo", Path: primary}
	first := repoChangesSince(r, "", time.Now().Add(-time.Hour), true)
	if first.Ref != "origin/main" || len(first.Commits) != 1 || first.Commits[0].Subject != "init" {
		t.Fatalf("first = %+v", first)
	}

	commit("b.txt", "Add b\n\nBecause b matters.")
	// A merged branch is one change.
	run(other, "checkout", "-qb", "feat")
	commit("c.txt", "c, part 1")
	commit("d.txt", "c, part 2")
	run(other, "checkout", "-q", "main")
	run(other, "merge", "-q", "--no-ff", "-m", "Merge feat", "feat")
	run(other, "push", "-q", "origin", "main")

	rc := repoChangesSince(r, first.Head, time.Now(), true)
	var subjects []string
	for _, c := range rc.Commits {
		subjects = append(subjects, c.Subject)
	}
	if got := strings.Join(subjects, ", "); got != "Merge feat, Add b" || rc.Err != "" {
		t.Errorf("commits = %q (err %q)", got, rc.Err)
	}
	if rc.Commits[1].Body != "Because b matters." || !strings.Contains(rc.Stat, "3 files changed") {
		t.Errorf("body %q, stat %q", rc.Commits[1].Body, rc.Stat)
	}

	// Nothing new since the last digest.
	if again := repoChangesSince(r, rc.Head, time.Now(), false); len(again.Commits) != 0 || again.Head != rc.Head {
		t.Errorf("again = %+v", again)
	}

	// A head that is gone (force push) falls back to time.
	gone := repoChangesSince(r, "0123456789abcdef0123456789abcdef01234567", time.Now().Add(-time.Hour), false)
	run(primary, "config", "user.name", "t")
	run(primary, "config", "user.email", "t@t")
	if !hasMyCommits(rc) {
		t.Error("t made commits here")
	}
	run(primary, "config", "user.name", "Someone Else")
	run(primary, "config", "user.email", "else@example.com")
	if hasMyCommits(rc) {
		t.Error("a repo you only cloned counts as yours")
	}

	if len(gone.Commits) != 3 { // Merge feat, Add b, init
		t.Errorf("by time: %d commits", len(gone.Commits))
	}
}

func TestDigestText(t *testing.T) {
	d := digest{Since: time.Now(), Changes: []repoChanges{
		{Name: "myapp", Commits: []digestCommit{{Subject: "Fix login", Author: "Kari"}, {Subject: "Faster search", Author: "Ola"}}},
		{Name: "broken", Err: "no network"},
		{Name: "api", Commits: []digestCommit{{Subject: "New endpoint", Author: "Kari"}}},
	}}
	d.Text = plainDigest(d)
	if d.title() != "3 changes in 2 repos" {
		t.Errorf("title = %q", d.title())
	}
	want := "myapp (2 commits)\n- Fix login (Kari)\n- Faster search (Ola)\n\napi (1 commit)\n- New endpoint (Kari)"
	if d.Text != want {
		t.Errorf("text = %q", d.Text)
	}
	if full := d.fullText(time.Now()); !strings.Contains(full, "already:\n- broken: no network\n") {
		t.Errorf("full = %q", full)
	}
	prompt := digestPrompt(d, "Kari", true)
	if !strings.Contains(prompt, "I am Kari") || !strings.Contains(prompt, "## myapp") || strings.Contains(prompt, "## broken") {
		t.Errorf("prompt = %s", prompt)
	}
}

func TestShorten(t *testing.T) {
	text := strings.Repeat("a line of text\n", 10)
	got := shorten(text, 40)
	if !strings.HasPrefix(got, "a line of text\na line of text\n…") || len(got) > 40+len("\n… (agentctl digest shows all of it)") {
		t.Errorf("shorten = %q", got)
	}
	if shorten("short", 40) != "short" {
		t.Error("short text changed")
	}
}

func TestTrimBody(t *testing.T) {
	body := "Why it changed.\n\nCo-Authored-By: Bot <b@b>\nSigned-off-by: X <x@x>"
	if got := trimBody(body, 100); got != "Why it changed." {
		t.Errorf("trimBody = %q", got)
	}
	if got := trimBody(strings.Repeat("x", 50), 10); got != "xxxxxxxxxx …" {
		t.Errorf("long = %q", got)
	}
}

func TestFitPrompt(t *testing.T) {
	var commits []digestCommit
	for range maxDigestCommits {
		commits = append(commits, digestCommit{Hash: "abc1234", Author: "Kari", Subject: "A change", Body: strings.Repeat("why it changed ", 40)})
	}
	// One repo is about 38 KB with bodies and 1.6 KB without.
	prompt := func(repos int) string {
		d := digest{Since: time.Now()}
		for range repos {
			d.Changes = append(d.Changes, repoChanges{Name: "myapp", Ref: "origin/main", Commits: commits})
		}
		return fitPrompt(d, "Kari")
	}
	const cut = "too many commits)\n"
	for _, tc := range []struct {
		repos        int
		bodies, cuts bool
	}{
		{2, true, false},   // fits as it is
		{10, false, false}, // fits without bodies
		{160, false, true}, // too long even without
	} {
		p := prompt(tc.repos)
		if len(p) > maxPromptBytes+100 || strings.Contains(p, "why it changed") != tc.bodies || strings.HasSuffix(p, cut) != tc.cuts {
			t.Errorf("%d repos: %d bytes, bodies %v, ends %q", tc.repos, len(p), strings.Contains(p, "why it changed"), p[len(p)-40:])
		}
	}
}
