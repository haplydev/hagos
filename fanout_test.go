package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// fanoutEnv clears what a Hagos worktree sets, so the test is not an
// agent's start, and gives it its own state.
func fanoutEnv(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_WORKTREE", "")
	t.Setenv(agentEnvVar, "")
	t.Setenv(parentEnv, "")
	t.Setenv(autonomyEnv, "")
	t.Setenv(maxChildrenEnv, "")
	old := rowsOf
	rowsOf = func(*app) ([]fleet.ListRow, []string, error) { return nil, nil, nil }
	t.Cleanup(func() { rowsOf = old })
}

func TestFanoutPrompt(t *testing.T) {
	src := &fanoutSource{Name: "gh-30-x", Repo: "fetch", GitHub: "devmoods/fetch", Branch: "you/gh-30-x",
		PR:   &archivedPR{Number: 88, URL: "https://github.com/devmoods/fetch/pull/88"},
		Task: &fleet.EventTask{Kind: "github", ID: "#30", Text: "GitHub #30 Move to the\n reusable workflows"}}
	p := fanoutPrompt(src)
	for _, want := range []string{"as PR https://github.com/devmoods/fetch/pull/88 made in devmoods/fetch",
		"The task there was: GitHub devmoods/fetch#30 Move to the reusable workflows", "say in the PR what you did differently"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt has no %q:\n%s", want, p)
		}
	}
	// No PR yet, and no task: the branch, and no task line.
	src.PR, src.Task = nil, nil
	if p := fanoutPrompt(src); !strings.Contains(p, "as branch you/gh-30-x made in") || strings.Contains(p, "task there") {
		t.Errorf("without PR and task:\n%s", p)
	}
}

func TestFanoutTargets(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"fetch", "forms", "json-rpc"} {
		if out, err := exec.Command("git", "init", "-q", filepath.Join(dir, "devmoods", name)).CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
	}
	cfg := config.Config{ReposDirs: []string{dir}}
	src := &fanoutSource{Repo: "fetch", GitHub: "devmoods/fetch"}

	got, err := fanoutTargets(cfg, " forms, devmoods/json-rpc,,forms ", src)
	if err != nil {
		t.Fatal(err)
	}
	if names := targetNames(got); names != "forms, json-rpc" {
		t.Errorf("targets = %s", names)
	}
	for _, tg := range got {
		if !config.SamePath(tg.Primary, filepath.Join(dir, "devmoods", tg.Repo)) {
			t.Errorf("%s at %s", tg.Repo, tg.Primary)
		}
	}
	for list, want := range map[string]string{
		"forms,nope,gone": "no repo called nope, gone",
		"forms,fetch":     "fetch is the repo the change comes from",
		" , ":             "usage:",
	} {
		if _, err := fanoutTargets(cfg, list, src); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", list, err, want)
		}
	}
}

func TestQueueFanout(t *testing.T) {
	fanoutEnv(t)
	src := &fanoutSource{Name: "gh-30-x", Repo: "fetch", Branch: "you/gh-30-x", Diff: "diff --git a/x b/x\n+one\n"}
	targets := []fanoutTarget{{Repo: "forms", Primary: "/r/forms"}, {Repo: "json-rpc", Primary: "/r/json-rpc"}}
	a := &app{cfg: config.Default()}
	out := captureStdout(t, func() {
		if err := a.queueFanout(src, targets, fanoutPrompt(src)); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "Queued 2 starts") || !strings.Contains(out, "hagos wait --label parent=gh-30-x") {
		t.Errorf("output:\n%s", out)
	}
	st := testQueue(t)
	if len(st.Items) != 2 {
		t.Fatalf("queue: %+v", st.Items)
	}
	jobs := map[string]bool{}
	for i, it := range st.Items {
		if it.Repo != targets[i].Repo || it.Primary != targets[i].Primary || jobs[it.Job] || it.Job == "" {
			t.Errorf("item %d: %+v", i, it)
		}
		jobs[it.Job] = true
		if it.Labels[parentLabel] != "gh-30-x" || it.Labels[fanoutLabel] != "gh-30-x" {
			t.Errorf("labels: %v", it.Labels)
		}
		o, err := parseArgs(it.Args)
		if err != nil {
			t.Fatal(err)
		}
		if o.labels[parentLabel] != "gh-30-x" || o.branch != "gh-30-x" || len(o.args) != 1 || !strings.HasPrefix(o.args[0], "Make the same change") {
			t.Errorf("args %q: %+v", it.Args, o)
		}
		if len(o.attach) != 1 {
			t.Fatalf("attach: %q", o.attach)
		}
		if data, err := os.ReadFile(o.attach[0]); err != nil || string(data) != src.Diff {
			t.Errorf("the diff file: %q %v", data, err)
		}
	}

	// At the same moment as another fanout of it: the queue has them, so
	// nothing is added, and the diff file goes.
	captureStdout(t, func() {
		if err := a.queueFanout(src, targets, "p"); err != nil {
			t.Fatal(err)
		}
	})
	if st := testQueue(t); len(st.Items) != 2 {
		t.Errorf("queued twice: %+v", st.Items)
	}
	if files, _ := filepath.Glob(filepath.Join(config.StateDir(), "phone-photos", "*")); len(files) != 1 {
		t.Errorf("diff files: %v", files)
	}

	// Again: both have it, nothing new.
	out = captureStdout(t, func() {
		if left := a.fanoutNew(src, targets); len(left) != 0 {
			t.Errorf("again: %v", left)
		}
	})
	if !strings.Contains(out, "forms has it already (queued #1)") {
		t.Errorf("again:\n%s", out)
	}
	// A worktree it started counts too; another fanout's does not.
	rowsOf = func(*app) ([]fleet.ListRow, []string, error) {
		return []fleet.ListRow{
			{Name: "gh-30-x", Repo: "ws", IsWorktree: true, Task: &fleet.EventTask{Labels: map[string]string{fanoutLabel: "gh-30-x"}}},
			{Name: "other", Repo: "other", IsWorktree: true, Task: &fleet.EventTask{Labels: map[string]string{fanoutLabel: "else"}}},
		}, nil, nil
	}
	_ = updateQueue(func(st *queueState) { st.Items = nil })
	more := []fanoutTarget{{Repo: "ws"}, {Repo: "other"}}
	captureStdout(t, func() {
		if left := a.fanoutNew(src, more); len(left) != 1 || left[0].Repo != "other" {
			t.Errorf("with worktrees: %v", left)
		}
	})
}

func TestQueueFanoutFailsWhole(t *testing.T) {
	fanoutEnv(t)
	// A child agent's tab: childArgs refuses, so nothing is queued and the
	// diff file goes.
	t.Setenv("HAGOS_WORKTREE", "gh-30-x")
	t.Setenv(agentEnvVar, "1")
	t.Setenv(parentEnv, "big")
	src := &fanoutSource{Name: "gh-30-x", Repo: "fetch", Branch: "b", Diff: "+x\n"}
	a := &app{cfg: config.Default()}
	err := a.queueFanout(src, []fanoutTarget{{Repo: "forms"}}, "p")
	if err == nil || !strings.Contains(err.Error(), "started by big") {
		t.Fatalf("err = %v", err)
	}
	if st := testQueue(t); len(st.Items) != 0 {
		t.Errorf("queued: %+v", st.Items)
	}
	left, _ := filepath.Glob(filepath.Join(config.StateDir(), "phone-photos", "*"))
	if len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestQueueFanoutFromAgent(t *testing.T) {
	fanoutEnv(t)
	t.Setenv("HAGOS_WORKTREE", "gh-30-x")
	t.Setenv(agentEnvVar, "1")
	t.Setenv(autonomyEnv, "draft")
	a := &app{cfg: config.Default()}
	src := &fanoutSource{Name: "gh-30-x", Repo: "fetch", Branch: "b", Diff: "+x\n"}
	captureStdout(t, func() {
		if err := a.queueFanout(src, []fanoutTarget{{Repo: "forms"}}, "p"); err != nil {
			t.Fatal(err)
		}
	})
	it := testQueue(t).Items[0]
	if !slices.Contains(it.Args, "autonomy=draft") || strings.Count(strings.Join(it.Args, " "), "parent=") != 1 {
		t.Errorf("args: %q", it.Args)
	}
	// Its max_children counts the new ones.
	a.cfg.MaxChildren = 2
	if err := a.childRoom("gh-30-x", 2); err == nil || !strings.Contains(err.Error(), "1 child agents already") {
		t.Errorf("over the limit: %v", err)
	}
	if err := a.childRoom("gh-30-x", 1); err != nil {
		t.Errorf("within the limit: %v", err)
	}
}

func TestFanoutSource(t *testing.T) {
	fanoutEnv(t)
	_, wt, run := gitRepoWithOrigin(t)
	r, _ := git.Find(wt)
	a := &app{r: r, cfg: config.Default(), h: mux.Plain{}}

	if _, err := a.fanoutSource("feat"); err == nil || !strings.Contains(err.Error(), "changed nothing yet") {
		t.Errorf("no change: %v", err)
	}
	// Committed and not committed: both.
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", ".")
	run(wt, "commit", "-qm", "Add b")
	os.WriteFile(filepath.Join(wt, "a.txt"), []byte("a\nmore\n"), 0o644)
	os.WriteFile(filepath.Join(wt, "new.txt"), []byte("brand new\n"), 0o644)
	src, err := a.fanoutSource("feat")
	if err != nil {
		t.Fatal(err)
	}
	if src.Name != "feat" || src.Branch != "you/feat" || !strings.Contains(src.Diff, "+b") || !strings.Contains(src.Diff, "+more") || !strings.Contains(src.Diff, "+brand new") {
		t.Errorf("source: %+v", src)
	}
	// The worktree's own index is as it was: new.txt is not added.
	if out, _ := exec.Command("git", "-C", wt, "status", "--porcelain", "new.txt").Output(); !strings.HasPrefix(string(out), "??") {
		t.Errorf("status of new.txt: %q", out)
	}
	// Too big to read.
	os.WriteFile(filepath.Join(wt, "a.txt"), []byte(strings.Repeat("x", fanoutDiffMax)), 0o644)
	if _, err := a.fanoutSource("feat"); err == nil || !strings.Contains(err.Error(), "copies changes of up to") {
		t.Errorf("big: %v", err)
	}
}

func TestFanoutSourceArchived(t *testing.T) {
	fanoutEnv(t)
	_, wt, _ := gitRepoWithOrigin(t)
	r, _ := git.Find(wt)
	a := &app{r: r, cfg: config.Default(), h: mux.Plain{}}
	old := prDiff
	t.Cleanup(func() { prDiff = old })
	var asked string
	prDiff = func(url string) (string, error) { asked = url; return "+merged\n", nil }

	save := func(rec archived) {
		dir := filepath.Join(archiveRoot(), rec.Repo, rec.Name+"-1")
		os.MkdirAll(dir, 0o755)
		data, _ := json.Marshal(rec)
		os.WriteFile(filepath.Join(dir, archiveRecord), data, 0o644)
	}
	save(archived{Name: "gone", Repo: "fetch", Branch: "you/gone", Removed: time.Now(),
		PR: &archivedPR{Number: 88, URL: "https://github.com/o/fetch/pull/88"}, Task: &fleet.EventTask{Kind: "prompt", Text: "do it"}})
	save(archived{Name: "nopr", Repo: "fetch", Removed: time.Now()})

	src, err := a.fanoutSource("gone")
	if err != nil {
		t.Fatal(err)
	}
	if asked != "https://github.com/o/fetch/pull/88" || src.Diff != "+merged\n" || src.Repo != "fetch" || src.Task.Text != "do it" {
		t.Errorf("archived: %+v (asked %s)", src, asked)
	}
	if _, err := a.fanoutSource("nopr"); err == nil || !strings.Contains(err.Error(), "had no PR") {
		t.Errorf("no PR: %v", err)
	}
	if _, err := a.fanoutSource("nothing"); err == nil || !strings.Contains(err.Error(), "nor is anything in the archive") {
		t.Errorf("unknown: %v", err)
	}
}
