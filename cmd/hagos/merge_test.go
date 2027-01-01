package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/mux"
)

// Each thing that is not settled stops the merge, and says so.
func TestMergeBlocker(t *testing.T) {
	settled := func() mergeFacts {
		return mergeFacts{pull: &ghPullFeedback{HeadRefOid: "abc", MergeStateStatus: "CLEAN"}, head: "abc"}
	}
	if got := settled().blocker().reason; got != "" {
		t.Fatalf("settled PR: %q", got)
	}
	hooks := settled()
	hooks.pull.MergeStateStatus = "HAS_HOOKS" // GitHub Enterprise: mergeable, with pre-receive hooks
	if got := hooks.blocker().reason; got != "" {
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
		{func(f *mergeFacts) { f.dirty = []string{"a.go"} }, "uncommitted"},
		{func(f *mergeFacts) { f.unread = true }, "git status failed"},
		{func(f *mergeFacts) { f.replies = true }, "replies"},
		{func(f *mergeFacts) { f.reviewDue = true }, "review"},
		{func(f *mergeFacts) { f.findings = "2 findings" }, "2 findings"},
		{func(f *mergeFacts) { f.unchecked.reason = "the last fixes are not checked" }, "not checked"},
		{func(f *mergeFacts) { f.pull.MergeStateStatus = "BLOCKED" }, "(blocked)"}, // checks running, threads open
		{func(f *mergeFacts) { f.pull.MergeStateStatus = "" }, "cannot merge"},
		{func(f *mergeFacts) { f.pull.MergeStateStatus = "UNSTABLE" }, "(unstable)"}, // a check that is not required failed
	} {
		f := settled()
		c.change(&f)
		if got := f.blocker().reason; !strings.Contains(got, c.want) {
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
// calls and has required checks when checks is set. A merge fails with
// fail "refuse" (GitHub's answer has errors) or "down" (no answer). Reading
// the branch rules fails with fail "plan" (the free plan has no rules for a
// private repo; checks then come from branch protection) or "forbidden"
// (another 403).
func mergeEnv(t *testing.T, checks bool, fail string) (tg *target, head, log string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	tg, run := selfReviewSetup(t)
	run(tg.path, "push", "-q", "-u", "origin", tg.branch)
	tg.cfg.AutoMerge = true
	head = strings.TrimSpace(gitOut(t, tg.path, "rev-parse", "HEAD"))

	bin := gitOnlyPath(t) // no terminal-notifier or osascript either
	log = filepath.Join(t.TempDir(), "gh.log")
	gh := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + log + "\"\n"
	switch fail {
	case "plan":
		gh += "case \"$*\" in *rules/branches/main*) echo 'gh: Upgrade to GitHub Pro or make this repository public to enable this feature. (HTTP 403)' >&2; exit 1;; esac\n"
		if checks {
			gh += "case \"$*\" in *repos/o/r/branches/main*) echo test;; esac\n"
		}
	case "forbidden":
		gh += "case \"$*\" in *rules/branches/main*) echo 'gh: Resource not accessible by integration (HTTP 403)' >&2; exit 1;; esac\n"
	}
	if checks {
		gh += "case \"$*\" in *rules/branches/main*) echo test;; esac\n"
	}
	switch fail {
	case "refuse":
		gh += "case \"$*\" in *mergePullRequest*) echo '{\"errors\":[{\"message\":\"Head branch was modified\"}]}'; echo 'gh: Head branch was modified' >&2; exit 1;; esac\n"
	case "down":
		gh += "case \"$*\" in *mergePullRequest*) echo 'HTTP 502: Bad Gateway' >&2; exit 1;; esac\n"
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
	tg, head, log := mergeEnv(t, true, "")
	t.Cleanup(func() { forgetMerge(tg.path) })
	const url = "https://github.com/o/r/pull/7"
	a := &app{}
	var out string
	merge := func(pull *ghPullFeedback, settled bool, feedback int) bool {
		var merged bool
		out = captureStdout(t, func() { merged = a.mergeIfSettled(tg, "feat", url, pull, nil, settled, feedback) })
		return merged
	}

	if a.mergeIfSettled(tg, "feat", "https://github.com/o/r/pull/8", cleanPull(head), nil, true, 0) {
		t.Error("merged a PR ship did not mark")
	}
	if err := (checkFixes{PR: url, Heads: []string{"old"}}).save(); err != nil {
		t.Fatal(err)
	}
	pending := cleanPull(head)
	pending.Commits.Nodes = make([]checkCommit, 1)
	pending.Commits.Nodes[0].Commit.Rollup.Contexts.Nodes = []ghCheck{{Status: "IN_PROGRESS"}}
	if merge(pending, true, 0) || !strings.Contains(out, "not merged yet: checks are still running") {
		t.Errorf("merged with a running check, or did not say why: %s", out)
	}
	if _, err := os.Stat(checkFixesFile(url)); err != nil {
		t.Errorf("lost check history on an open PR: %v", err)
	}
	if merge(cleanPull(head), true, 1) || !strings.Contains(out, "not merged yet: the agent has not had all PR comments") {
		t.Errorf("merged with a PR comment the agent has not had, or did not say why:\n%s", out)
	}
	if merge(cleanPull(head), true, 1) || out != "" {
		t.Errorf("the same reason is printed again:\n%s", out)
	}
	if merge(cleanPull("0123456789abcdef0123456789abcdef01234567"), true, 0) || !strings.Contains(out, "Update branch") {
		t.Errorf("merged, or wrong reason, when the PR has a commit the worktree does not:\n%s", out)
	}
	os.WriteFile(filepath.Join(tg.path, "d.txt"), []byte("d\n"), 0o644)
	gitOut(t, tg.path, "add", "d.txt")
	gitOut(t, tg.path, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "commit", "-qm", "Add d")
	if merge(cleanPull(head), true, 0) || !strings.Contains(out, "not pushed") {
		t.Errorf("merged, or wrong reason, with a commit that is not pushed:\n%s", out)
	}
	if pr := waitingPR(tg.path, tg.branch, ""); pr == nil || !strings.Contains(pr.Wait.Next, "hagos ship") {
		t.Errorf("no next step for an unpushed commit: %+v", pr)
	}
	gitOut(t, tg.path, "reset", "-q", "--hard", head)
	os.WriteFile(filepath.Join(tg.path, "c.txt"), []byte("c\n"), 0o644)
	if merge(cleanPull(head), true, 0) || !strings.Contains(out, "uncommitted") {
		t.Errorf("merged with uncommitted changes, or did not say why:\n%s", out)
	}
	if merge(cleanPull(head), true, 0) || out != "" {
		t.Errorf("a reason git found is printed again:\n%s", out)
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
	if pr := waitingPR(tg.path, tg.branch, ""); pr != nil {
		t.Errorf("merged PR left a wait: %+v", pr)
	}
	if _, err := os.Stat(checkFixesFile(url)); !os.IsNotExist(err) {
		t.Errorf("merged PR left attempt state: %v", err)
	}
}

// With an agent that is not done, nothing merges.
func TestMergeWaitsForTheAgent(t *testing.T) {
	tg, head, log := mergeEnv(t, true, "")
	t.Cleanup(func() { forgetMerge(tg.path) })
	author := &mux.Agent{AgentStatus: "working"}
	if (&app{}).mergeIfSettled(tg, "feat", "https://github.com/o/r/pull/7", cleanPull(head), author, false, 0) {
		t.Error("merged while the agent works")
	}
	if data, _ := os.ReadFile(log); len(data) > 0 {
		t.Errorf("asked GitHub:\n%s", data)
	}
}

// When the plan has no branch rules (a private repo on GitHub's free plan),
// the required checks of branch protection still count.
func TestMergeWhenThePlanHasNoBranchRules(t *testing.T) {
	tg, head, log := mergeEnv(t, true, "plan")
	t.Cleanup(func() { forgetMerge(tg.path) })
	var merged bool
	out := captureStdout(t, func() {
		merged = (&app{}).mergeIfSettled(tg, "feat", "https://github.com/o/r/pull/7", cleanPull(head), nil, true, 0)
	})
	if !merged {
		data, _ := os.ReadFile(log)
		t.Fatalf("not merged:\n%s\ngh calls:\n%s", out, data)
	}
}

func TestPlanHasNoRules(t *testing.T) {
	for _, c := range []struct {
		msg  string
		want bool
	}{
		{"gh: Upgrade to GitHub Pro or make this repository public to enable this feature. (HTTP 403)", true},
		{"gh: Upgrade to GitHub Team or make this repository public to enable this feature. (HTTP 403)", true},
		{"gh: Resource not accessible by integration (HTTP 403)", false},
		{"gh: Not Found (HTTP 404)", false},
		{"HTTP 502: Bad Gateway", false},
		{"", false},
	} {
		if got := planHasNoRules(c.msg); got != c.want {
			t.Errorf("planHasNoRules(%q) = %v, want %v", c.msg, got, c.want)
		}
	}
}

func TestRefused(t *testing.T) {
	for _, c := range []struct {
		answer string
		want   bool
	}{
		{`{"errors":[{"type":"UNPROCESSABLE","message":"Head branch was modified. Review and try the merge again."}]}`, false},
		{`{"errors":[{"message":"Base branch was modified. Review and try the merge again."}]}`, false},
		{`{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`, false},
		{`{"errors":[{"message":"Something went wrong while executing your query. This may be the result of a timeout, or it could be a GitHub bug."}]}`, false},
		{`{"errors":[{"message":"Pull request is not mergeable"}]}`, true},
		{`{"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`, true},
		{``, false},          // no answer: network, 5xx
		{`<html>502`, false}, // not JSON
		{`{"data":{}}`, false},
	} {
		if got := refused([]byte(c.answer)); got != c.want {
			t.Errorf("refused(%s) = %v, want %v", c.answer, got, c.want)
		}
	}
}

func forgetMerge(path string) {
	delete(mergeTried, path)
	delete(mergeTold, path)
	mergeWait.Delete(path)
}

// A failed merge is told once. When GitHub refused, or the repo cannot
// merge, it waits for the next push; an error that may pass (no answer from
// GitHub) is tried again at the next fetch.
func TestMergeFails(t *testing.T) {
	for _, c := range []struct {
		name   string
		checks bool
		fail   string
		want   string
		again  bool // tried again for the same commit
		merge  bool // the merge itself is tried
	}{
		{"no required checks", false, "", "no required checks", false, false},
		{"no branch rules on the free plan", false, "plan", "free plan has no branch rules", false, false},
		{"other error reading the rules", true, "forbidden", "Resource not accessible by integration", true, false},
		{"GitHub refuses", true, "refuse", "Head branch was modified", false, true},
		{"GitHub does not answer", true, "down", "HTTP 502", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			tg, head, log := mergeEnv(t, c.checks, c.fail)
			t.Cleanup(func() { forgetMerge(tg.path) })
			a := &app{}
			try := func() string {
				return captureStdout(t, func() {
					if a.mergeIfSettled(tg, "feat", "https://github.com/o/r/pull/7", cleanPull(head), nil, true, 0) {
						t.Error("merged")
					}
				})
			}
			if out := try(); !strings.Contains(out, "not merged") || !strings.Contains(out, c.want) || !strings.Contains(out, "Merge it on GitHub") {
				t.Errorf("want %q told:\n%s", c.want, out)
			}
			before, _ := os.ReadFile(log)
			out := try()
			after, _ := os.ReadFile(log)
			if again := len(after) != len(before); again != c.again {
				t.Errorf("tried the same commit again: %v, want %v:\n%s", again, c.again, after)
			}
			if strings.Contains(out, "Merge it on GitHub") {
				t.Errorf("told twice:\n%s", out)
			}
			pr := waitingPR(tg.path, tg.branch, "")
			if (pr != nil) == c.again || (pr != nil && !strings.Contains(pr.Wait.Reason, c.want)) {
				t.Errorf("only a final refusal should need the owner: %+v", pr)
			}
			if markedForMerge(tg.path) == "" {
				t.Error("the mark went, so the next push is not merged")
			}
			if c.merge != strings.Contains(string(before), "mergePullRequest") {
				t.Errorf("merge tried: %v, want %v:\n%s", !c.merge, c.merge, before)
			}
		})
	}
}
