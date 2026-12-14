package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/loop"
)

func TestSamePrompt(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{"Do a thorough review of this component library", "Do a thorough review of this component library", true},
		{"Do a thorough review of this component library", "do a thorough review of this component library!", true},
		{"Do a thorough review of this component library", "Do a thorough review of the component library", true},
		{"Do a thorough review of this component library", "Do a thorough review of the forms package", false},
		{"Move @devmoods/fetch to the reusable workflows", "Move @devmoods/forms to the reusable workflows", false},
		{"fix it", "fix it", false}, // too short to be a task
		{"", "", false},
	}
	for _, tt := range tests {
		if got := samePrompt(tt.a, tt.b); got != tt.want {
			t.Errorf("samePrompt(%q, %q) = %v", tt.a, tt.b, got)
		}
	}
}

// repeatStart is a started event of prompt in o/app on this machine,
// days ago.
func repeatStart(n int, days float64, wt, prompt string, labels map[string]string) pluginEvent {
	at := time.Now().Add(-time.Duration(days * 24 * float64(time.Hour)))
	return pluginEvent{ID: fmt.Sprintf("%d-%04x", at.UnixNano(), n), Type: "started", At: at, Machine: fleet.LocalName(),
		Repo: "o/app", Worktree: wt, Task: &fleet.EventTask{Kind: "prompt", Text: prompt, Labels: labels}}
}

const repeatPrompt = "Do a thorough review of this component library"

func TestPromptRepeats(t *testing.T) {
	evs := []pluginEvent{
		repeatStart(1, 3, "a", repeatPrompt, nil),
		repeatStart(2, 2.9, "a", repeatPrompt, nil), // the same worktree again
		repeatStart(3, 2, "b", "Fix the flaky login test please", nil),
		repeatStart(4, 1, "c", repeatPrompt+".", nil),
		repeatStart(5, 1, "d", repeatPrompt, map[string]string{loop.LabelKey: "app/review"}),
		repeatStart(6, 1, "e", repeatPrompt, map[string]string{variantsLabel: "v"}),
		repeatStart(7, 1, "f", repeatPrompt, map[string]string{parentLabel: "a"}),
		repeatStart(11, 1, "i", repeatPrompt, map[string]string{"plugin": "renovate"}),
		{ID: "8", Type: "started", Repo: "o/app", Worktree: "g", Task: &fleet.EventTask{Kind: "github", ID: "#1", Text: repeatPrompt}},
		{ID: "9", Type: "merged", Repo: "o/app", Worktree: "c", Task: &fleet.EventTask{Kind: "prompt", Text: repeatPrompt}},
	}
	other := repeatStart(10, 0.5, "h", repeatPrompt, nil)
	other.Repo = "o/other"
	evs = append(evs, other)

	groups := promptRepeats(evs)
	if len(groups) != 3 {
		t.Fatalf("groups = %+v", groups)
	}
	g := groups[1]
	if g.Repo != "o/app" || len(g.Starts) != 2 || g.ID != evs[3].ID || g.Prompt != repeatPrompt+"." {
		t.Errorf("the review = %+v, want 2 starts (a and c), the last one c", g)
	}
	if groups[0].Prompt != "Fix the flaky login test please" || groups[2].Repo != "o/other" {
		t.Errorf("order = %+v, want by the last start", groups)
	}
}

// The third start of the same prompt in a week asks once if it should be
// a loop; the fourth does not ask again.
func TestOfferLoops(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	type note struct{ title, body, mac, path string }
	var got []note
	old := offerLoopNotify
	t.Cleanup(func() { offerLoopNotify = old })
	offerLoopNotify = func(title, body, mac, path string) { got = append(got, note{title, body, mac, path}) }

	start := func(ev pluginEvent) {
		emitEvent(ev)
		offerLoops([]pluginEvent{ev}, time.Now())
	}
	start(repeatStart(1, 10, "old", repeatPrompt, nil)) // over a week ago
	start(repeatStart(2, 3, "a", repeatPrompt, nil))
	start(repeatStart(3, 2, "b", repeatPrompt, map[string]string{loop.LabelKey: "app/review"}))
	start(repeatStart(4, 2, "c", repeatPrompt, nil))
	if len(got) != 0 {
		t.Fatalf("asked after 2 starts in a week: %+v", got)
	}
	// A start on another machine counts, but asks there.
	remote := repeatStart(5, 1, "r", repeatPrompt, nil)
	remote.Machine = "other-mac"
	start(remote)
	if len(got) != 0 {
		t.Fatalf("asked for another machine's start: %+v", got)
	}
	third := repeatStart(6, 0, "d", repeatPrompt, nil)
	start(third)
	want := note{"You started this 4 times this week", `"` + repeatPrompt + `" in o/app. Make it a loop?`,
		`"` + repeatPrompt + `" in o/app. Make it a loop: hagos loop suggest ` + third.ID, "#repeat/" + third.ID}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("notes = %+v\nwant %+v", got, want)
	}
	if info, err := os.Stat(loopOffersFile()); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("loop-offers.json: %v, %v; want 0600, it has your prompts", info.Mode(), err)
	}
	start(repeatStart(7, 0, "e", repeatPrompt, nil))
	if len(got) != 1 {
		t.Errorf("asked again: %+v", got[1:])
	}

	// After repeatQuiet it may ask again.
	data, _ := json.Marshal([]loopOffer{{Repo: "o/app", Prompt: repeatPrompt, At: time.Now().Add(-repeatQuiet - time.Hour)}})
	os.WriteFile(loopOffersFile(), data, 0o644)
	start(repeatStart(8, 0, "f", repeatPrompt, nil))
	if len(got) != 2 {
		t.Errorf("not asked after %s: %+v", repeatQuiet, got)
	}
	if offers := loadLoopOffers(); len(offers) != 1 || time.Since(offers[0].At) > time.Minute {
		t.Errorf("offers = %+v, want only the new one", offers)
	}

	// The phone's sheet gets the prompt; an event that is no prompt start
	// is an error.
	if _, err := loopRepeat(config.Config{ReposDirs: []string{t.TempDir()}}, third.ID); err == nil || !strings.Contains(err.Error(), "not a repo on this machine") {
		t.Errorf("loopRepeat of a repo not here: %v", err)
	}
	if _, err := loopRepeat(config.Config{ReposDirs: []string{t.TempDir()}}, "123-ab"); err == nil || !strings.Contains(err.Error(), "no event 123-ab") {
		t.Errorf("loopRepeat of no event: %v", err)
	}
}

func TestLoopSuggestList(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	a := &app{}
	out := captureStdout(t, func() {
		if err := a.loopSuggest(nil); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(out, "You started no prompt twice in the last week.") {
		t.Errorf("empty: %q", out)
	}
	emitEvent(repeatStart(1, 2, "a", repeatPrompt, nil))
	last := repeatStart(2, 1, "b", repeatPrompt, nil)
	emitEvent(last)
	emitEvent(repeatStart(3, 1, "c", "Fix the flaky login test please", nil))
	out = captureStdout(t, func() {
		if err := a.loopSuggest(nil); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(out, "o/app  2       "+repeatPrompt+"  "+last.ID) || strings.Contains(out, "flaky") || !strings.Contains(out, "hagos loop suggest <id>") {
		t.Errorf("list:\n%s", out)
	}

	old := interactive
	t.Cleanup(func() { interactive = old })
	interactive = func() bool { return false }
	if err := a.loopSuggest([]string{"123-ab"}); err == nil || !strings.Contains(err.Error(), "no event") {
		t.Errorf("no such event: %v", err)
	}
	if err := a.loopSuggest([]string{"1", "2", "3"}); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("3 args: %v", err)
	}
}

func TestLoopNameFor(t *testing.T) {
	for prompt, want := range map[string]string{
		repeatPrompt:  "do-a-thorough-review",
		"Lint":        "lint",
		"   ":         "repeat",
		"!!! ??? ...": "repeat",
	} {
		if got := loopNameFor(prompt); got != want {
			t.Errorf("loopNameFor(%q) = %q, want %q", prompt, got, want)
		}
	}
}

// hagos loop suggest <id> in a terminal: you pick how often and a name,
// see the draft, and the loop is on. When turning it on fails, the new
// template goes too.
func TestLoopSuggestMakesTheLoop(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	repos := t.TempDir()
	repo := filepath.Join(repos, "app")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	oldI, oldD, oldIn := interactive, suggestDeps, os.Stdin
	t.Cleanup(func() { interactive, suggestDeps, os.Stdin = oldI, oldD, oldIn })
	interactive = func() bool { return true }
	var asked string
	suggestDeps = func() loop.TemplateDeps {
		return loop.TemplateDeps{
			HelperHarness: func(config.Config) string { return "claude" },
			AskHelper: func(_ context.Context, _, _, prompt string, _ io.Writer) (string, error) {
				asked = prompt
				return "+++\nmax_waiting = 1\n+++\nReview the components.\n", nil
			},
		}
	}
	answer := func(s string) {
		r, w, _ := os.Pipe()
		w.WriteString(s)
		w.Close()
		os.Stdin = r
	}
	ev := repeatStart(1, 1, "a", repeatPrompt, nil)
	ev.Repo = "app"
	emitEvent(ev)
	a := &app{cfg: config.Config{ReposDirs: []string{repos}}}

	answer("4\n")
	if err := a.loopSuggest([]string{ev.ID}); err == nil || err.Error() != "nothing changed" {
		t.Errorf("how often 4: %v", err)
	}

	// Turning it on cannot write the config: the template is taken out again.
	os.MkdirAll(filepath.Join(home, "hagos", "loops"), 0o755)
	os.Chmod(filepath.Join(home, "hagos"), 0o555)
	answer("3\n\ny\n")
	captureStdout(t, func() {
		if err := a.loopSuggest([]string{ev.ID}); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("when the config cannot be written: %v", err)
		}
	})
	os.Chmod(filepath.Join(home, "hagos"), 0o755)
	if _, err := os.Stat(loop.TemplatePath("do-a-thorough-review")); !os.IsNotExist(err) {
		t.Errorf("the template is left: %v", err)
	}

	answer("3\nreview\ny\n")
	out := captureStdout(t, func() {
		if err := a.loopSuggest([]string{ev.ID}); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(asked, repeatPrompt) || !strings.Contains(asked, "after each merge") {
		t.Errorf("the helper was asked:\n%s", asked)
	}
	data, _ := os.ReadFile(loop.TemplatePath("review"))
	if !strings.Contains(string(data), "every = \"1h\"\ncheck = ") || !strings.Contains(out, "app/review is on") {
		t.Errorf("template:\n%s\nout:\n%s", data, out)
	}
}

// An event names the repo by owner/name when it is on GitHub, which is
// not its folder's name.
func TestRepoOfEvent(t *testing.T) {
	repos := t.TempDir()
	repo := filepath.Join(repos, "folder")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	if out, err := exec.Command("git", "-C", repo, "remote", "add", "origin", "git@github.com:o/app.git").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	cfg := config.Config{ReposDirs: []string{repos}}
	for _, name := range []string{"o/app", "folder"} {
		if r, err := repoOfEvent(cfg, name); err != nil || r.Name != "folder" {
			t.Errorf("%s: %+v, %v", name, r, err)
		}
	}
	if _, err := repoOfEvent(cfg, "o/other"); err == nil || !strings.Contains(err.Error(), "o/other is not a repo on this machine") {
		t.Errorf("o/other: %v", err)
	}
}
