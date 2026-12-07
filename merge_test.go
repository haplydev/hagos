package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/mux"
)

// Each thing that is not settled stops the merge, and says so.
func TestMergeBlocker(t *testing.T) {
	settled := func() mergeFacts {
		return mergeFacts{pull: &ghPullFeedback{HeadRefOid: "abc", MergeStateStatus: "CLEAN"}, head: "abc"}
	}
	if got := settled().blocker(); got != "" {
		t.Fatalf("settled PR: %q", got)
	}
	hooks := settled()
	hooks.pull.MergeStateStatus = "HAS_HOOKS" // GitHub Enterprise: mergeable, with pre-receive hooks
	if got := hooks.blocker(); got != "" {
		t.Errorf("HAS_HOOKS: %q", got)
	}
	for _, c := range []struct {
		change func(*mergeFacts)
		want   string
	}{
		{func(f *mergeFacts) { f.pull.IsDraft = true }, "draft"},
		{func(f *mergeFacts) { f.feedback = 1 }, "PR comments"},
		{func(f *mergeFacts) { f.agentBusy = true }, "agent is not done"},
		{func(f *mergeFacts) { f.head = "def" }, "not pushed"},
		{func(f *mergeFacts) { f.head = "" }, "not pushed"}, // git failed
		{func(f *mergeFacts) { f.dirty = true }, "uncommitted"},
		{func(f *mergeFacts) { f.replies = true }, "replies"},
		{func(f *mergeFacts) { f.reviewDue = true }, "review"},
		{func(f *mergeFacts) { f.findings = "2 findings" }, "2 findings"},
		{func(f *mergeFacts) { f.pull.MergeStateStatus = "BLOCKED" }, "(blocked)"}, // checks running, threads open
		{func(f *mergeFacts) { f.pull.MergeStateStatus = "" }, "cannot merge"},
		{func(f *mergeFacts) { f.pull.MergeStateStatus = "UNSTABLE" }, "(unstable)"}, // a check that is not required failed
	} {
		f := settled()
		c.change(&f)
		if got := f.blocker(); !strings.Contains(got, c.want) {
			t.Errorf("blocker = %q, want %q", got, c.want)
		}
	}
}

func TestMergePlan(t *testing.T) {
	on := config.Config{AutoMerge: true}
	for _, c := range []struct {
		cfg      config.Config
		draft    bool
		findings string
		mark     bool
		note     string
	}{
		{cfg: config.Config{}, note: ""},
		{cfg: on, mark: true, note: "once it is settled"},
		{cfg: on, draft: true, note: "not merge a draft"},
		{cfg: on, findings: "2 findings", note: "found 2 findings"},
		{cfg: config.Config{AutoMerge: true, Autonomy: "pr"}, note: "autonomy = pr"},
	} {
		mark, note := mergePlan(c.cfg, "app", c.draft, c.findings)
		if mark != c.mark || !strings.Contains(note, c.note) || (c.note == "") != (note == "") {
			t.Errorf("mergePlan(%+v, draft %v, %q) = %v, %q", c.cfg, c.draft, c.findings, mark, note)
		}
	}
}

// mergeEnv is a pushed worktree marked for merge, and a gh that logs its
// calls, has required checks when checks is set, and fails a merge when
// fail is set.
func mergeEnv(t *testing.T, checks, fail bool) (tg *target, head, log string) {
	t.Helper()
	tg, run := selfReviewSetup(t)
	run(tg.path, "push", "-q", "-u", "origin", tg.branch)
	tg.cfg.AutoMerge = true
	head = strings.TrimSpace(gitOut(t, tg.path, "rev-parse", "HEAD"))

	bin := gitOnlyPath(t) // no terminal-notifier or osascript either
	log = filepath.Join(t.TempDir(), "gh.log")
	gh := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + log + "\"\n"
	if checks {
		gh += "case \"$*\" in *rules/branches/main*) echo test;; esac\n"
	}
	if fail {
		gh += "case \"$*\" in *mergePullRequest*) echo 'Head branch was modified' >&2; exit 1;; esac\n"
	}
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if err := markForMerge(tg, "https://github.com/o/r/pull/7"); err != nil {
		t.Fatal(err)
	}
	return tg, head, log
}

func cleanPull(head string) *ghPullFeedback {
	p := &ghPullFeedback{ID: "PR_1", HeadRefOid: head, BaseRefName: "main", MergeStateStatus: "CLEAN"}
	p.Repo.Squash = true
	return p
}

func TestMergeIfSettled(t *testing.T) {
	tg, head, log := mergeEnv(t, true, false)
	t.Cleanup(func() { delete(mergeTried, tg.path) })
	const url = "https://github.com/o/r/pull/7"
	a := &app{}
	merge := func(pull *ghPullFeedback, settled bool, feedback int) bool {
		var merged bool
		captureStdout(t, func() { merged = a.mergeIfSettled(tg, "feat", url, pull, nil, settled, feedback) })
		return merged
	}

	if a.mergeIfSettled(tg, "feat", "https://github.com/o/r/pull/8", cleanPull(head), nil, true, 0) {
		t.Error("merged a PR ship did not mark")
	}
	if merge(cleanPull(head), true, 1) {
		t.Error("merged with a PR comment the agent has not had")
	}
	if merge(cleanPull("0123"), true, 0) {
		t.Error("merged while the PR is behind the worktree")
	}
	os.WriteFile(filepath.Join(tg.path, "c.txt"), []byte("c\n"), 0o644)
	if merge(cleanPull(head), true, 0) {
		t.Error("merged with uncommitted changes")
	}
	os.Remove(filepath.Join(tg.path, "c.txt"))
	if data, _ := os.ReadFile(log); len(data) > 0 {
		t.Fatalf("asked GitHub before it was settled:\n%s", data)
	}

	if !merge(cleanPull(head), true, 0) {
		t.Fatal("settled PR not merged")
	}
	data, _ := os.ReadFile(log)
	if calls := string(data); !strings.Contains(calls, "mergePullRequest") || !strings.Contains(calls, "head="+head) || !strings.Contains(calls, "method=SQUASH") {
		t.Errorf("want a squash merge of exactly %s:\n%s", head, calls)
	}
	if markedForMerge(tg.path) != "" {
		t.Error("the mark stays after the merge")
	}
}

// With an agent that is not done, nothing merges.
func TestMergeWaitsForTheAgent(t *testing.T) {
	tg, head, log := mergeEnv(t, true, false)
	t.Cleanup(func() { delete(mergeTried, tg.path) })
	author := &mux.Agent{AgentStatus: "working"}
	if (&app{}).mergeIfSettled(tg, "feat", "https://github.com/o/r/pull/7", cleanPull(head), author, false, 0) {
		t.Error("merged while the agent works")
	}
	if data, _ := os.ReadFile(log); len(data) > 0 {
		t.Errorf("asked GitHub:\n%s", data)
	}
}

// A failed merge is told once, and tried again after the next push.
func TestMergeFails(t *testing.T) {
	for _, c := range []struct {
		name   string
		checks bool
		fail   bool
		want   string
	}{
		{"no required checks", false, false, "no required checks"},
		{"GitHub refuses", true, true, "Head branch was modified"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tg, head, log := mergeEnv(t, c.checks, c.fail)
			t.Cleanup(func() { delete(mergeTried, tg.path) })
			a := &app{}
			out := captureStdout(t, func() {
				if a.mergeIfSettled(tg, "feat", "https://github.com/o/r/pull/7", cleanPull(head), nil, true, 0) {
					t.Error("merged")
				}
			})
			if !strings.Contains(out, "not merged") || !strings.Contains(out, c.want) {
				t.Errorf("want %q told:\n%s", c.want, out)
			}
			before, _ := os.ReadFile(log)
			captureStdout(t, func() { a.mergeIfSettled(tg, "feat", "https://github.com/o/r/pull/7", cleanPull(head), nil, true, 0) })
			if after, _ := os.ReadFile(log); len(after) != len(before) {
				t.Errorf("tried the same commit again:\n%s", after)
			}
			if markedForMerge(tg.path) == "" {
				t.Error("the mark went, so the next push is not merged")
			}
			if c.checks && !strings.Contains(string(before), "mergePullRequest") {
				t.Errorf("no merge tried:\n%s", before)
			}
			if !c.checks && strings.Contains(string(before), "mergePullRequest") {
				t.Errorf("merged with no required checks:\n%s", before)
			}
		})
	}
}
