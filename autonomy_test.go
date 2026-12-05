package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/git"
)

// An agent's ship (no terminal) keeps to the repo's autonomy: no push under
// local, only drafts under draft. You, in a terminal, can go past it.
func TestCapShip(t *testing.T) {
	old := interactive
	t.Cleanup(func() { interactive = old })
	ready := &pullRequest{State: "OPEN", URL: "https://github.com/o/r/pull/1"}
	draft := &pullRequest{State: "OPEN", URL: "https://github.com/o/r/pull/2", IsDraft: true}
	cases := []struct {
		level     string
		terminal  bool
		agentTab  bool // AGENTCTL_AGENT is set: the harness gave the agent a terminal
		pr        *pullRequest
		wantErr   string
		wantDraft bool
	}{
		{level: "", pr: nil},
		{level: "automerge", pr: ready},
		{level: "pr", pr: nil},
		{level: "draft", pr: nil, wantDraft: true},
		{level: "draft", pr: draft},
		{level: "draft", pr: ready, wantErr: "only push to draft PRs"},
		{level: "local", pr: nil, wantErr: "do not push or open PRs"},
		{level: "local", pr: draft, wantErr: "do not push or open PRs"},
		{level: "local", terminal: true, pr: nil},
		{level: "draft", terminal: true, pr: ready},
		{level: "local", terminal: true, agentTab: true, wantErr: "do not push or open PRs"},
		{level: "pr", terminal: true, agentTab: true, pr: ready},
	}
	for _, c := range cases {
		interactive = func() bool { return c.terminal }
		t.Setenv(agentEnvVar, "")
		if c.agentTab {
			t.Setenv(agentEnvVar, "1")
		}
		a := &app{}
		tg := &target{repo: &git.Repo{Name: "app"}, cfg: config.Config{Autonomy: c.level}}
		var err error
		out := captureStdout(t, func() { err = a.capShip(tg, c.pr, c.pr == nil) })
		switch {
		case c.wantErr == "" && err != nil, c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
			t.Errorf("%+v: err = %v, want %q", c, err, c.wantErr)
		case a.o.draft != c.wantDraft:
			t.Errorf("%+v: draft = %v, output %q", c, a.o.draft, out)
		}
	}
}

func TestAgentEnv(t *testing.T) {
	env := map[string]string{"PORT": "3000"}
	got := agentEnv(env)
	if got[agentEnvVar] != "1" || got["PORT"] != "3000" || env[agentEnvVar] != "" {
		t.Errorf("agentEnv = %v, and the shell tab's env = %v", got, env)
	}
	if agentEnv(nil)[agentEnvVar] != "1" {
		t.Error("nil env")
	}
}

// repos -o json gives each repo's autonomy, for plugins; a repo whose
// config does not load gets the least.
func TestReposJSONAutonomy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "agentctl"), 0o755)
	os.WriteFile(filepath.Join(home, "agentctl", "config.toml"), []byte("[repos.a]\nautonomy = \"pr\"\n"), 0o644)
	dirs := map[string]string{"a": t.TempDir(), "b": t.TempDir(), "broken": t.TempDir()}
	os.WriteFile(filepath.Join(dirs["broken"], ".agentctl.toml"), []byte("autonomy = \"yolo\"\n"), 0o644)
	var b strings.Builder
	if err := reposJSON(&b, []config.KnownRepo{{Name: "a", Path: dirs["a"]}, {Name: "b", Path: dirs["b"]}, {Name: "broken", Path: dirs["broken"]}}, ""); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Repos []repoJSON `json:"repos"`
	}
	if err := json.Unmarshal([]byte(b.String()), &out); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range out.Repos {
		got[r.Name] = r.Autonomy
	}
	if got["a"] != "pr" || got["b"] != "automerge" || got["broken"] != "local" {
		t.Errorf("autonomy = %v", got)
	}
}
