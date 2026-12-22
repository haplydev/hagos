package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

func TestRouteStartsAndSharePreview(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	old := interactive
	interactive = func() bool { return false }
	t.Cleanup(func() { interactive = old })

	root := t.TempDir()
	for _, name := range []string{"acme/store", "acme/docs", "other/store"} {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		gitOut(t, dir, "init", "-q")
		gitOut(t, dir, "remote", "add", "origin", "git@github.com:"+name+".git")
	}
	writeHomeConfig(t, fmt.Sprintf(`repos_dirs = [%q]
default_repo = "docs"

[repo_routes]
"Pay now" = "acme/store"
"shop.test" = "acme/store"
"manual" = "docs"
"missing" = "gone"
"vague" = "store"

[repos.docs]
linear_teams = ["ENG"]
`, root))
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ text, repo string }{
		{"The PAY NOW button", "acme/store"},
		{"https://shop.test/path pay now", "acme/store"},
		{"ShopXtest now", "acme/docs"},
		{"repay now", "acme/docs"},
		{"pay nowé", "acme/docs"},
		{"ENG-17 pay now", "acme/docs"},
		{"https://linear.app/acme/issue/broken pay now", "acme/store"},
		{"https://github.com/other/store/issues/12 manual", "other/store"},
		{"pay now and manual", ""},
		{"missing", ""},
		{"vague", ""},
	} {
		got, err := phoneRepoChoices(tc.text)
		if err != nil || got.Repo != tc.repo || got.Reason == "" || !slices.Equal(got.Repos, []string{"acme/docs", "acme/store", "other/store"}) {
			t.Errorf("preview %q = %+v, %v", tc.text, got, err)
		}
	}

	slack := resolved{Plugin: "slack", URL: "https://x.slack.com/archives/C1/p1", RouteText: "reply: Pay now", Context: "manual"}
	task := slack.task("", cfg, nil)
	r, err := pickRepo(cfg, "", task)
	if err != nil || git.OwnerName(r.Primary) != "acme/store" {
		t.Fatalf("route Slack by message only: %v, %v", r, err)
	}
	r, err = pickRepo(cfg, "other/store", task)
	if err != nil || git.OwnerName(r.Primary) != "other/store" {
		t.Fatalf("explicit repo lost: %v, %v", r, err)
	}
	slack.Repo = "docs"
	if got := slack.repo(config.KnownRepos(cfg), task); got != "docs" {
		t.Errorf("channel mapping lost: %s", got)
	}
	for _, text := range []string{"manual pay now", "missing", "vague"} {
		_, err := pickRepo(cfg, "", Task{Kind: "prompt", Notes: text})
		if err == nil || !strings.Contains(err.Error(), "repo_routes") {
			t.Errorf("%q must fail instead of using default_repo, got %v", text, err)
		}
	}
}

func TestRepoRoutesOnlyFromHome(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, bad := range []string{`[repo_routes]
"" = "app"`, `[repo_routes]
word = ""`, `[repos.app.repo_routes]
word = "app"`} {
		writeHomeConfig(t, bad)

		if _, err := config.Load(nil); err == nil || !strings.Contains(err.Error(), "repo_routes") {
			t.Errorf("accepted %s: %v", bad, err)
		}
	}
	const rules = "[repo_routes]\nword = \"docs\"\n"
	writeHomeConfig(t, "")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hagos.toml"), []byte(rules), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := config.Load(&git.Repo{Name: "docs", Primary: dir}); err == nil || !strings.Contains(err.Error(), "repo_routes") {
		t.Errorf("repo must not redirect starts: %v", err)
	}
	text, err := config.ExportText(rules, func(string) bool { return true })
	if err != nil || strings.Contains(text, "repo_routes") {
		t.Errorf("exported routes %s, %v", text, err)
	}
}
