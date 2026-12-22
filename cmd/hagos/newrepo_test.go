package main

import (
	"os"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

func gitTestEnv(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // git reads its ignore file from there too
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@t")
	}
}

// hereMux is a mux that runs Hagos in a pane of workspace w1.
type hereMux struct{ agentsMux }

func (hereMux) Here() string                         { return "w1" }
func (hereMux) Workspaces() ([]mux.Workspace, error) { return nil, nil }

// A failed prompt write must stop --here before it opens a tab in a
// workspace that already exists. The fake has no TabCreate method.
func TestLaunchHerePromptFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/.hagos", []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &git.Repo{Checkout: dir, Primary: dir, Name: "app", Branch: "main"}
	a := &app{o: options{here: true}, r: r, h: hereMux{}}
	if err := a.launchHere(Task{Kind: "prompt", Notes: "one\n  two"}); err == nil || !strings.Contains(err.Error(), "prompt") {
		t.Errorf("launch with an unwritable prompt: %v", err)
	}
}

// With --repo, --here must not take the workspace Hagos runs in: it
// shows another checkout.
func TestLaunchHereWithRepo(t *testing.T) {
	r := &git.Repo{Checkout: "/x/app", Primary: "/x/app", Name: "app", Branch: "main"}
	for _, tc := range []struct{ repo, want string }{{"", "workspace w1"}, {"/x/app", "workspace -"}} {
		a := &app{o: options{here: true, dryRun: true, repo: tc.repo}, r: r, h: hereMux{}}
		out := captureStdout(t, func() {
			if err := a.launchHere(Task{Kind: "prompt"}); err != nil {
				t.Error(err)
			}
		})
		if !strings.Contains(out, tc.want) {
			t.Errorf("--repo %q: %q, want %q", tc.repo, out, tc.want)
		}
	}
}
