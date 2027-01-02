package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/loop"
	"github.com/haplydev/hagos/internal/mux"
)

// agentMux has one workspace, on wt, with an agent in tab t1 and a
// reviewer in tab t2. status is theirs by tab, and replies counts the
// replies each has finished (as Herdr's completion_seq; 1 when not set).
type agentMux struct {
	mux.Mux
	name    string
	wt      string
	status  map[string]string
	replies map[string]int64
	closed  int
}

func (m *agentMux) Name() string { return m.name }
func (m *agentMux) Workspaces() ([]mux.Workspace, error) {
	if m.closed > 0 {
		return nil, nil
	}
	return []mux.Workspace{{WorkspaceID: "w1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: m.wt, IsLinked: true}}}, nil
}
func (m *agentMux) Agents() ([]mux.Agent, error) {
	var out []mux.Agent
	for _, tab := range config.SortedKeys(m.status) {
		ag := mux.Agent{WorkspaceID: "w1", TabID: tab, PaneID: "p-" + tab, AgentStatus: m.status[tab], TerminalID: "term-" + tab}
		if ag.AgentStatus == "done" || ag.AgentStatus == "idle" {
			ag.CompletionSeq = max(1, m.replies[tab])
		}
		out = append(out, ag)
	}
	return out, nil
}
func (m *agentMux) Tabs(string) ([]mux.Tab, error) {
	return []mux.Tab{{TabID: "t1", Label: "claude"}, {TabID: "t2", Label: "review"}}, nil
}
func (m *agentMux) WorkspaceClose(string) error { m.closed++; return nil }

// autoGCEnv is a repo with a worktree that has auto_gc, whose work is
// pushed, and an app that knows the repo.
func autoGCEnv(t *testing.T, backend string) (a *app, m *agentMux, primary, wt string, run func(string, ...string)) {
	t.Helper()
	primary, wt, run = worktreeConfigEnv(t)
	t.Setenv("PATH", gitOnlyPath(t)) // nothing asks GitHub
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", "b.txt")
	run(wt, "commit", "-qm", "Add b")
	run(wt, "push", "-q", "-u", "origin", "you/feat")
	writeSettings(t, wt, "auto_gc = true\n")
	cfg := config.Default()
	cfg.RepoPaths, cfg.ReposDirs = []string{primary}, nil // not your own repos
	m = &agentMux{name: backend, wt: wt, status: map[string]string{"t1": "idle"}}
	gone := []string{}
	t.Cleanup(func(f func([]string)) func() { return func() { cleanedUp = f } }(cleanedUp))
	cleanedUp = func(g []string) { gone = append(gone, g...) }
	return &app{cfg: cfg, h: m}, m, primary, wt, run
}

// gcWatcher is an event watcher whose PR lookup answers state for the
// worktree's branch, and whose gc runs at once. It counts both.
func gcWatcher(t *testing.T, a *app, state *string) (ew *eventWatcher, lookups, runs *int) {
	t.Helper()
	t.Setenv("HAGOS_MACHINE", "mac")
	events.set(map[string][]string{})
	lookups, runs = new(int), new(int)
	stubPRs(t, func(slug string, branches []string) (map[string]ghPR, error) {
		*lookups++
		out := map[string]ghPR{}
		for _, b := range branches {
			out[b] = ghPR{Number: 12, State: *state}
		}
		return out, nil
	})
	ew = newEventWatcher()
	ew.gc = func(ended map[string]endedPR) bool {
		*runs++
		a.autoGCLocked(ended)
		return true
	}
	ew.gcPaths, _ = followedWorktrees(a.cfg)
	return ew, lookups, runs
}

func localFeat(primary, wt string) []fleet.RemoteWorktree {
	if !config.DirExists(wt) {
		return nil
	}
	return []fleet.RemoteWorktree{{Name: "feat", Path: wt, Primary: primary, Repo: "repo", GitHub: "o/repo", Branch: "you/feat"}}
}

// A merged PR's worktree goes on the next look, not an hour later, with
// one GitHub call for the repo.
func TestAutoGCRightAfterMerge(t *testing.T) {
	a, m, primary, wt, _ := autoGCEnv(t, "herdr")
	state := "OPEN"
	ew, lookups, runs := gcWatcher(t, a, &state)
	if !ew.gcPaths[wt] {
		t.Fatalf("auto gc worktrees = %v, want %s", ew.gcPaths, wt)
	}

	ew.check(nil, localFeat(primary, wt), nil)
	if *runs != 0 || !config.DirExists(wt) {
		t.Fatalf("gc ran %d times for an open PR", *runs)
	}
	state = "MERGED"
	ew.prs = &prPoller{} // a minute later
	ew.check(nil, localFeat(primary, wt), nil)
	if config.DirExists(wt) {
		t.Fatal("the worktree of a merged PR is still there")
	}
	if *runs != 1 || *lookups != 2 || m.closed != 1 {
		t.Errorf("gc runs %d, GitHub calls %d, workspaces closed %d; want 1, 2, 1", *runs, *lookups, m.closed)
	}
	ew.check(nil, localFeat(primary, wt), nil)
	if *runs != 1 {
		t.Errorf("gc ran again for a worktree that is gone")
	}
}

// With Herdr, auto gc keeps a finished worktree until you have seen what
// the agent said last (done), and removes it about a minute after (idle).
func TestAutoGCKeepsUnseen(t *testing.T) {
	a, m, primary, wt, _ := autoGCEnv(t, "herdr")
	m.status = map[string]string{"t1": "done", "t2": "idle"}
	state := "MERGED"
	ew, _, runs := gcWatcher(t, a, &state)

	ew.check(nil, localFeat(primary, wt), nil)
	if *runs != 1 || !config.DirExists(wt) {
		t.Fatalf("gc ran %d times, worktree there %v; want it kept", *runs, config.DirExists(wt))
	}
	ended := map[string]endedPR{wt: {ghPR{Number: 12, State: "MERGED"}, "you/feat"}}
	_, keep := a.gcPlan(gcScope{ended: ended, keepUnseen: true})
	if len(keep) != 1 || keep[0].reason != "PR #12 merged, but you have not seen the agent's last reply" {
		t.Errorf("keep = %v", keep)
	}

	// Manual gc removes it, with the same note.
	remove, _ := a.gcPlan(gcScope{ended: ended})
	if len(remove) != 1 || remove[0].reason != "PR #12 merged (you have not seen the agent's last reply)" {
		t.Errorf("gc: remove = %v", remove)
	}

	// Not on every tick while nothing changed.
	ew.check(nil, localFeat(primary, wt), nil)
	if *runs != 1 {
		t.Errorf("gc ran %d times within a minute", *runs)
	}

	// You look at it: done becomes idle, and the next run removes it.
	m.status["t1"] = "idle"
	ew.gcAt = time.Now().Add(-prLookEvery)
	ew.check(nil, localFeat(primary, wt), nil)
	if *runs != 2 || config.DirExists(wt) {
		t.Errorf("gc ran %d times, worktree there %v; want it removed after you saw it", *runs, config.DirExists(wt))
	}
}

// A reviewer that is done does not count: you read its findings elsewhere.
func TestAutoGCIgnoresDoneReviewer(t *testing.T) {
	a, m, _, wt, _ := autoGCEnv(t, "herdr")
	m.status = map[string]string{"t1": "idle", "t2": "done"}
	remove, keep := a.gcPlan(gcScope{ended: map[string]endedPR{wt: {ghPR{Number: 3, State: "CLOSED"}, "you/feat"}}, keepUnseen: true})
	if len(remove) != 1 || remove[0].reason != "PR #3 closed" || len(keep) != 0 {
		t.Errorf("remove %v, keep %v", remove, keep)
	}
}

// mergedAndDeleted merges you/feat into main on origin and deletes it there,
// as GitHub does on a merge.
func mergedAndDeleted(primary string, run func(string, ...string)) {
	run(primary, "merge", "-q", "--ff-only", "you/feat")
	run(primary, "push", "-q", "origin", "main", ":you/feat")
}

// Loop runs and work a plugin started end done, and nobody looks at their
// agent: they go as before, without waiting for you.
func TestAutoGCUnattended(t *testing.T) {
	for _, tt := range []struct {
		name, why string
		setup     func(t *testing.T, wt string)
	}{
		{"loop run with a PR", "PR #12 merged", func(t *testing.T, wt string) {
			loop.Update(func(st *loop.State) {
				st.Loops["repo/ux"] = &loop.Entry{Runs: []*loop.Run{{Branch: "you/feat", Path: wt, PR: "https://github.com/o/repo/pull/12"}}}
			})
		}},
		{"loop report you have read, with a PR after it", "PR #12 merged", func(t *testing.T, wt string) {
			loop.Update(func(st *loop.State) {
				st.Loops["repo/ux"] = &loop.Entry{Runs: []*loop.Run{{Branch: "you/feat", Path: wt,
					Result: "**Result: report**\nThree things.", Read: time.Now()}}}
			})
		}},
		{"plugin label", "PR #12 merged", func(t *testing.T, wt string) {
			taskWithLabel(t, wt, "plugin", "renovate")
		}},
		{"loop label", "PR #12 merged", func(t *testing.T, wt string) {
			taskWithLabel(t, wt, loop.LabelKey, "repo/ux")
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, m, _, wt, _ := autoGCEnv(t, "herdr")
			m.status = map[string]string{"t1": "done"}
			tt.setup(t, wt)
			remove, keep := a.gcPlan(gcScope{ended: map[string]endedPR{wt: {ghPR{Number: 12, State: "MERGED"}, "you/feat"}}, keepUnseen: true})
			if len(remove) != 1 || remove[0].reason != tt.why || len(keep) != 0 {
				t.Errorf("remove %v, keep %v; want removed: %s", remove, keep, tt.why)
			}
		})
	}

	// A plugin's link you started yourself is your work: it waits for you.
	a, m, _, wt, _ := autoGCEnv(t, "herdr")
	m.status = map[string]string{"t1": "done"}
	data, _ := json.Marshal(fleet.EventTask{Kind: "plugin", Plugin: "slack", ID: "https://x.slack.com/archives/C1/p1"})
	git.WriteIn(wt, taskJSONFile, data, 0o644)
	if _, keep := a.gcPlan(gcScope{ended: map[string]endedPR{wt: {ghPR{Number: 12, State: "MERGED"}, "you/feat"}}, keepUnseen: true}); len(keep) != 1 {
		t.Errorf("keep %v, want the worktree you started from a Slack link kept", keep)
	}
}

// fakePR is a PR that fakePRs knows.
type fakePR struct{ branch, url, state string }

// fakePRs puts a gh on PATH (a gitOnlyPath) that knows these PRs, by their
// branch and by their URL. Without any, it cannot reach GitHub.
func fakePRs(t *testing.T, prs ...fakePR) {
	t.Helper()
	script := "#!/bin/sh\ncase \" $* \" in\n"
	for _, pr := range prs {
		script += fmt.Sprintf("*' --head %s '*) echo '[{\"number\":%s,\"url\":%q,\"state\":%q}]' ;;\n", pr.branch, path.Base(pr.url), pr.url, pr.state)
		script += fmt.Sprintf("*' pr view %s '*) echo '{\"state\":%q,\"title\":\"More\"}' ;;\n", pr.url, pr.state)
	}
	if len(prs) > 0 {
		script += "*' pr list '*) echo '[]' ;;\n"
	}
	script += "*) exit 1 ;;\nesac\n"

	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// A loop run ended with a report, and you read it. Then you asked its agent
// for more work, which it did on a new branch: auto gc must not take that
// worktree for a report while the PR is open.
func TestAutoGCWorkAfterReport(t *testing.T) {
	const url = "https://github.com/o/repo/pull/381"
	const notMerged = "a loop report you have read, but it has commits that are not merged"
	for _, tt := range []struct {
		name, state string
		pushed      bool   // the agent made another branch, with a PR
		back        bool   // then it went back to the run's first branch
		loopSaw     string // the PR's state when the loop last looked, "" before that
		closed      bool   // the agent's tab
		removed     string // why, or "" when it stays
		kept        string
	}{
		{name: "open PR", state: "OPEN", pushed: true, kept: notMerged},
		{name: "merged PR", state: "MERGED", pushed: true, removed: "PR #381 merged"},
		{name: "closed PR", state: "CLOSED", pushed: true, removed: "PR #381 closed"},
		{name: "no GitHub", pushed: true, kept: notMerged},
		{name: "only the report", state: "OPEN", removed: "a loop report you have read"},

		{name: "back, open PR the loop has not seen", state: "OPEN", pushed: true, back: true, kept: "PR #381 is still open"},
		{name: "back, open PR, no agent", state: "OPEN", pushed: true, back: true, loopSaw: "OPEN", closed: true, kept: "PR #381 is still open"},
		{name: "back, merged PR", state: "MERGED", pushed: true, back: true, loopSaw: "MERGED", removed: "PR #381 merged"},
		{name: "back, merged since the loop looked", state: "MERGED", pushed: true, back: true, loopSaw: "OPEN", removed: "PR #381 merged"},
		{name: "back, no GitHub", pushed: true, back: true, kept: "cannot tell if PR #381 is still open"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, m, _, wt, run := autoGCEnv(t, "herdr")
			if tt.closed {
				m.status = nil
			}
			run(wt, "checkout", "-q", "-B", "you/loop-ux", "origin/main")
			lr := &loop.Run{Branch: "you/loop-ux", Path: wt, Result: "Result: report\nThree things.", Read: time.Now()}
			if tt.loopSaw != "" {
				lr.PR, lr.PROpen = url, tt.loopSaw == "OPEN"
			}
			loop.Update(func(st *loop.State) { st.Loops["repo/ux"] = &loop.Entry{Runs: []*loop.Run{lr}} })

			if tt.pushed {
				run(wt, "checkout", "-q", "-b", "you/more")
				run(wt, "commit", "-q", "--allow-empty", "-m", "More work")
				run(wt, "push", "-q", "-u", "origin", "you/more")
				r, err := git.Find(wt)
				if err != nil {
					t.Fatal(err)
				}
				recordPRSent(&target{repo: r, path: wt}, prSent{URL: url, Text: "x"})
			}
			if tt.back {
				run(wt, "checkout", "-q", "you/loop-ux")
			}
			if tt.state == "" {
				fakePRs(t)
			} else {
				fakePRs(t, fakePR{"you/more", url, tt.state})
			}

			remove, keep := a.gcPlan(gcScope{keepUnseen: true})
			switch {
			case tt.removed != "" && (len(remove) != 1 || remove[0].reason != tt.removed || len(keep) != 0):
				t.Errorf("remove %v, keep %v; want removed: %s", remove, keep, tt.removed)
			case tt.removed == "" && (len(remove) != 0 || len(keep) != 1 || !strings.Contains(keep[0].reason, tt.kept)):
				t.Errorf("remove %v, keep %v; want kept: %s", remove, keep, tt.kept)
			}
			if tt.pushed && !loopHasWork(wt) {
				t.Error("the day-after cleanup sees only a report")
			}

			captureStdout(t, func() { a.autoGCLocked(nil) })
			if there := config.DirExists(wt); there != (tt.removed == "") {
				t.Errorf("after auto gc, worktree there: %v", there)
			}
		})
	}
}

// A run can have two PRs: one from its own branch, and one its agent shipped
// from another. When one has ended, the worktree waits for the other, also
// right after the merge.
func TestAutoGCSecondPR(t *testing.T) {
	const own, second = "https://github.com/o/repo/pull/12", "https://github.com/o/repo/pull/381"
	for _, tt := range []struct {
		name          string
		ownState      string
		secondState   string // "" when GitHub does not answer about it
		onSecond      bool   // the second PR's branch is checked out
		removed, kept string
	}{
		{name: "second open", ownState: "MERGED", secondState: "OPEN", kept: "PR #381 is still open"},
		{name: "second unknown", ownState: "MERGED", kept: "cannot tell if PR #381 is still open"},
		{name: "both merged", ownState: "MERGED", secondState: "MERGED", removed: "PR #12 merged"},
		{name: "own open, on the second branch", ownState: "OPEN", secondState: "MERGED", onSecond: true, kept: "PR #12 is still open"},
		{name: "both ended, on the second branch", ownState: "CLOSED", secondState: "MERGED", onSecond: true, removed: "PR #381 merged"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, _, _, wt, run := autoGCEnv(t, "herdr") // on you/feat, pushed
			run(wt, "checkout", "-q", "-b", "you/more")
			run(wt, "commit", "-q", "--allow-empty", "-m", "More work")
			run(wt, "push", "-q", "-u", "origin", "you/more")
			r, err := git.Find(wt)
			if err != nil {
				t.Fatal(err)
			}
			recordPRSent(&target{repo: r, path: wt}, prSent{URL: second, Text: "x"})

			branch, pr := "you/more", ghPR{Number: 381, State: tt.secondState}
			if !tt.onSecond {
				run(wt, "checkout", "-q", "you/feat")
				branch, pr = "you/feat", ghPR{Number: 12, State: tt.ownState}
			}
			loop.Update(func(st *loop.State) {
				st.Loops["repo/ux"] = &loop.Entry{Runs: []*loop.Run{{Branch: "you/feat", Path: wt, PR: own, PROpen: tt.ownState == "OPEN"}}}
			})
			prs := []fakePR{{"you/feat", own, tt.ownState}}
			if tt.secondState != "" {
				prs = append(prs, fakePR{"you/more", second, tt.secondState})
			}
			fakePRs(t, prs...)

			for _, ended := range []map[string]endedPR{nil, {wt: {pr, branch}}} { // hourly, and right after the merge
				remove, keep := a.gcPlan(gcScope{ended: ended, keepUnseen: true})
				switch {
				case tt.removed != "" && (len(remove) != 1 || remove[0].reason != tt.removed || len(keep) != 0):
					t.Errorf("ended %v: remove %v, keep %v; want removed: %s", ended, remove, keep, tt.removed)
				case tt.removed == "" && (len(remove) != 0 || len(keep) != 1 || !strings.Contains(keep[0].reason, tt.kept)):
					t.Errorf("ended %v: remove %v, keep %v; want kept: %s", ended, remove, keep, tt.kept)
				}
			}

			captureStdout(t, func() { a.autoGCLocked(nil) })
			if there := config.DirExists(wt); there != (tt.removed == "") {
				t.Errorf("after auto gc, worktree there: %v", there)
			}
		})
	}
}

// A report's branch that starts from another base than origin's default one
// has none of its own commits.
func TestOwnCommitsWithBase(t *testing.T) {
	_, wt, run := gitRepoWithOrigin(t)
	run(wt, "checkout", "-q", "-b", "develop")
	run(wt, "commit", "-q", "--allow-empty", "-m", "Not in main")
	run(wt, "push", "-q", "origin", "develop")
	run(wt, "checkout", "-q", "-b", "you/loop-ux")

	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	tg := &target{repo: r, cfg: config.Default(), path: r.Checkout, branch: r.Branch}
	if !ownCommits(tg) {
		t.Error("a commit that is not in main does not count")
	}
	tg.cfg.Base = "origin/develop"
	if ownCommits(tg) {
		t.Error("the commits of base count as its own")
	}

	run(wt, "commit", "-q", "--allow-empty", "-m", "Its own")
	if !ownCommits(tg) {
		t.Error("its own commit does not count")
	}
	tg.path = t.TempDir()
	if !ownCommits(tg) {
		t.Error("a folder git cannot read has no commits")
	}
}

// The loop follows the PR ship opened from another branch than the run's, but
// not a PR its agent only checked out.
func TestLoopPROnAnotherBranch(t *testing.T) {
	a, _, _, wt, run := autoGCEnv(t, "herdr")
	const url = "https://github.com/o/repo/pull/381"
	run(wt, "checkout", "-q", "-b", "you/more")
	fakePRs(t, fakePR{"you/more", url, "OPEN"})

	if pr := a.loopPR(wt, "you/feat"); pr != nil {
		t.Errorf("follows a PR ship did not open: %+v", pr)
	}

	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	recordPRSent(&target{repo: r, path: wt}, prSent{URL: url, Text: "x"})
	if pr := a.loopPR(wt, "you/feat"); pr == nil || pr.URL != url || pr.State != "OPEN" {
		t.Errorf("PR = %+v, want %s open", pr, url)
	}

	// The agent leaves the PR's branch, and the PR is merged: the loop must
	// see that, or the run counts against max_waiting until its worktree goes.
	for _, branch := range []string{"you/feat", "you/third"} {
		run(wt, "checkout", "-q", "-B", branch)
		fakePRs(t, fakePR{"you/more", url, "MERGED"})
		if pr := a.loopPR(wt, "you/feat"); pr == nil || pr.URL != url || pr.State != "MERGED" {
			t.Errorf("on %s: PR = %+v, want %s merged", branch, pr, url)
		}

		fakePRs(t)
		if pr := a.loopPR(wt, "you/feat"); pr != nil {
			t.Errorf("on %s: PR = %+v while GitHub cannot be reached", branch, pr)
		}
	}

	// The PR of the branch it started on goes first.
	fakePRs(t, fakePR{"you/feat", "https://github.com/o/repo/pull/12", "OPEN"})
	if pr := a.loopPR(wt, "you/feat"); pr == nil || !strings.HasSuffix(pr.URL, "/12") {
		t.Errorf("PR = %+v, want #12", pr)
	}

	recordPRSent(&target{repo: r, path: wt}, prSent{URL: "--web", Text: "x"})
	if got := shippedPR(wt); got != "" {
		t.Errorf("shippedPR = %q, want no flag for gh", got)
	}
}

func taskWithLabel(t *testing.T, wt, key, value string) {
	t.Helper()
	data, _ := json.Marshal(fleet.EventTask{Kind: "prompt", Labels: map[string]string{key: value}})
	if err := git.WriteIn(wt, taskJSONFile, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// A worktree on another branch than the one whose PR the watch saw end is
// not removed for that PR.
func TestAutoGCOtherBranch(t *testing.T) {
	a, _, _, wt, run := autoGCEnv(t, "herdr")
	run(wt, "switch", "-q", "-c", "you/next")
	remove, keep := a.gcPlan(gcScope{ended: map[string]endedPR{wt: {ghPR{Number: 12, State: "MERGED"}, "you/feat"}}, keepUnseen: true})
	if len(remove) != 0 || len(keep) != 0 {
		t.Errorf("remove %v, keep %v; want nothing", remove, keep)
	}
}

// The hourly run keeps an unseen worktree too.
func TestHourlyAutoGCKeepsUnseen(t *testing.T) {
	a, m, primary, wt, run := autoGCEnv(t, "herdr")
	mergedAndDeleted(primary, run)
	m.status = map[string]string{"t1": "done"}
	a.autoGCLocked(nil)
	if !config.DirExists(wt) {
		t.Fatal("the hourly run removed a worktree whose agent you have not seen")
	}
	m.status["t1"] = "idle"
	a.autoGCLocked(nil)
	if config.DirExists(wt) {
		t.Error("the hourly run kept a worktree you have seen")
	}
}

// Rex keeps done until the next prompt, so done does not mean unseen there:
// no fast path, and the hourly run removes as before.
func TestAutoGCRexFallback(t *testing.T) {
	a, m, primary, wt, run := autoGCEnv(t, "rex")
	if seesUnseen(m) || !seesUnseen(mux.Herdr{}) || seesUnseen(mux.Rex{}) {
		t.Fatal("seesUnseen: only Herdr tells done from idle")
	}
	m.status = map[string]string{"t1": "done"}
	remove, keep := a.gcPlan(gcScope{ended: map[string]endedPR{wt: {ghPR{Number: 12, State: "MERGED"}, "you/feat"}}, keepUnseen: true})
	if len(remove) != 1 || remove[0].reason != "PR #12 merged" || len(keep) != 0 {
		t.Errorf("remove %v, keep %v", remove, keep)
	}
	mergedAndDeleted(primary, run)
	a.autoGCLocked(nil)
	if config.DirExists(wt) {
		t.Error("the hourly run kept a worktree with Rex")
	}
}

// Auto gc after a merge, the hourly one and the phone never run at once:
// one that finds another running is tried again on the next look.
func TestAutoGCOneAtATime(t *testing.T) {
	a, _, primary, wt, _ := autoGCEnv(t, "herdr")
	gcRunning.Lock()
	if a.autoGC(nil) {
		t.Error("auto gc started while another gc runs")
	}
	gcRunning.Unlock()

	state := "MERGED"
	ew, _, _ := gcWatcher(t, a, &state)
	tries := 0
	ew.gc = func(map[string]endedPR) bool { tries++; return false }
	ew.check(nil, localFeat(primary, wt), nil)
	ew.check(nil, localFeat(primary, wt), nil)
	if tries != 2 {
		t.Errorf("tried %d times, want again when the last could not start", tries)
	}
}

// Without a plugin that wants PR events, only auto gc's worktrees are
// looked up, and no PR events come of it.
func TestAutoGCLooksUpOnlyItsWorktrees(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINE", "mac")
	events.set(map[string][]string{"fake": {"destroyed"}})
	t.Cleanup(func() { events.set(map[string][]string{}) })
	var asked []string
	stubPRs(t, func(slug string, branches []string) (map[string]ghPR, error) {
		asked = append(asked, slug+":"+strings.Join(branches, ","))
		out := map[string]ghPR{}
		for _, b := range branches {
			out[b] = ghPR{Number: 1, State: "OPEN"}
		}
		return out, nil
	})
	ew := newEventWatcher()
	ew.gc = func(map[string]endedPR) bool { return true }
	ew.gcPaths = map[string]bool{"/w/a": true}
	local := []fleet.RemoteWorktree{
		{Name: "a", Path: "/w/a", GitHub: "o/r", Branch: "you/a"},
		{Name: "b", Path: "/w/b", GitHub: "o/r", Branch: "you/b"},
		{Name: "c", Path: "/w/c", GitHub: "o/other", Branch: "you/c"},
	}
	ew.check(nil, local, nil)
	if got := strings.Join(asked, " "); got != "o/r:you/a" {
		t.Errorf("asked GitHub for %q, want only o/r:you/a", got)
	}
	if q := loadEventQueue("fake"); len(q) != 0 {
		t.Errorf("events = %q", eventTypes(q))
	}
}

// When GitHub cannot be asked, the last state stays and nothing is removed.
func TestAutoGCLookupFails(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINE", "mac")
	events.set(map[string][]string{})
	state, fail := "OPEN", false
	stubPRs(t, func(slug string, branches []string) (map[string]ghPR, error) {
		if fail {
			return nil, errors.New("gh: not logged in")
		}
		return map[string]ghPR{"you/a": {Number: 4, State: state}}, nil
	})
	ew := newEventWatcher()
	var got []map[string]endedPR
	ew.gc = func(ended map[string]endedPR) bool { got = append(got, ended); return true }
	ew.gcPaths = map[string]bool{"/w/a": true}
	local := []fleet.RemoteWorktree{{Name: "a", Path: "/w/a", GitHub: "o/r", Branch: "you/a"}}
	ew.check(nil, local, nil)
	state, fail = "MERGED", true
	ew.prs = &prPoller{}
	ew.check(nil, local, nil)
	if len(got) != 0 {
		t.Fatalf("gc ran with %v while GitHub could not be asked", got)
	}
	fail = false
	ew.prs = &prPoller{} // a minute later
	ew.check(nil, local, nil)
	if len(got) != 1 || got[0]["/w/a"].State != "MERGED" {
		t.Errorf("gc ran with %v, want /w/a merged", got)
	}

	// The worktree stayed (e.g. an unread reply). Even though the
	// event log remembers MERGED, don't remove it on a failed refresh.
	fail = true
	ew.gcAt = time.Now().Add(-prLookEvery)
	ew.prs = &prPoller{}
	ew.check(nil, local, nil)
	if len(got) != 1 {
		t.Errorf("gc ran on a stale merge after a failed lookup: %v", got)
	}
}

// mergedPlan is what auto gc plans for wt once its PR is merged.
func mergedPlan(a *app, wt string) (remove, keep []gcItem) {
	return a.gcPlan(gcScope{ended: map[string]endedPR{wt: {ghPR{Number: 12, State: "MERGED"}, "you/feat"}}, keepUnseen: true})
}

// wantKept checks that wt stays after its merge, and why.
func wantKept(t *testing.T, a *app, wt, why string) {
	t.Helper()
	remove, keep := mergedPlan(a, wt)
	if len(remove) != 0 || len(keep) != 1 || keep[0].reason != why {
		t.Errorf("remove %v, keep %v; want kept: %s", remove, keep, why)
	}
}

// wantRemoved checks that wt can go after its merge.
func wantRemoved(t *testing.T, a *app, wt string) {
	t.Helper()
	remove, keep := mergedPlan(a, wt)
	if len(remove) != 1 || remove[0].reason != "PR #12 merged" || len(keep) != 0 {
		t.Errorf("remove %v, keep %v; want removed", remove, keep)
	}
}

// addChild makes a worktree in primary that wt's agent started.
func addChild(t *testing.T, primary, name string, run func(string, ...string)) string {
	t.Helper()
	child := filepath.Join(primary, ".worktrees", name)
	run(primary, "worktree", "add", "-q", "-b", "you/"+name, child)
	taskWithLabel(t, child, parentLabel, "feat")
	return child
}

// A merged parent stays while it has children, and goes with the first
// auto gc after the last one is gone.
func TestGCKeepsParent(t *testing.T) {
	a, _, primary, wt, run := autoGCEnv(t, "herdr")
	one := addChild(t, primary, "one", run)
	two := addChild(t, primary, "two", run)

	wantKept(t, a, wt, "PR #12 merged, but 2 of its children still work: one, two")
	run(primary, "worktree", "remove", "--force", one)
	wantKept(t, a, wt, "PR #12 merged, but 1 of its children still works: two")

	mergedAndDeleted(primary, run)
	a.o.all, a.o.dryRun = true, true
	out := captureStdout(t, func() {
		if err := a.gc(); err != nil {
			t.Error(err)
		}
	})
	if _, kept, _ := strings.Cut(out, "KEEP"); !strings.Contains(kept, "branch deleted on origin, but 1 of its children still works: two") {
		t.Errorf("hagos gc does not say why it stays:\n%s", out)
	}

	a.autoGCLocked(nil)
	if !config.DirExists(wt) {
		t.Fatal("auto gc removed a parent whose child is still there")
	}
	run(primary, "worktree", "remove", "--force", two)
	a.autoGCLocked(nil)
	if config.DirExists(wt) {
		t.Error("auto gc kept a parent whose children are gone")
	}
}

// A child in the queue counts, one that could not start does not.
func TestGCKeepsParentOfQueued(t *testing.T) {
	a, _, _, wt, _ := autoGCEnv(t, "herdr")
	change := func(f func(st *queueState)) {
		t.Helper()
		if err := updateQueue(f); err != nil {
			t.Fatal(err)
		}
	}

	change(func(st *queueState) {
		st.Items = []*queueItem{{ID: 7, Repo: "forms", Args: []string{"--label=parent=feat", "part two"}}}
	})
	wantKept(t, a, wt, "PR #12 merged, but 1 of its children still works: queued #7 (forms)")

	change(func(st *queueState) { st.Items[0].Failed = "no such repo" })
	wantRemoved(t, a, wt)

	change(func(st *queueState) { st.Items = nil })
	wantRemoved(t, a, wt)
}

// A child on another machine counts by the last rows the hub has of it.
func TestGCKeepsParentOfRemote(t *testing.T) {
	a, _, primary, wt, _ := autoGCEnv(t, "herdr")
	a.cfg.Machines = map[string]config.MachineConfig{"vm-1": {Target: "vm-1.invalid"}}
	labels := map[string]string{parentLabel: "feat", parentRepoLabel: git.OwnerName(primary)}
	row := fleet.ListRow{Name: "far", Repo: "repo", Path: "/w/far", IsWorktree: true, Task: &fleet.EventTask{Labels: labels}}

	fleet.SaveRows("vm-1", []fleet.ListRow{row, row}) // two agents in it
	wantKept(t, a, wt, "PR #12 merged, but 1 of its children still works: far@vm-1")

	labels[parentRepoLabel] = "someone/else"
	fleet.SaveRows("vm-1", []fleet.ListRow{row})
	wantRemoved(t, a, wt)

	fleet.SaveRows("vm-1", nil)
	wantRemoved(t, a, wt)

	// Rows that cannot be read: nobody knows. No file: it had none yet.
	file := fleet.RowsCachePath("vm-1")
	if err := os.WriteFile(file, []byte(`[{"name": "fa`), 0o644); err != nil {
		t.Fatal(err)
	}
	remove, keep := mergedPlan(a, wt)
	if len(remove) != 0 || len(keep) != 1 || !strings.Contains(keep[0].reason, "cannot tell if its children still work: the last rows of vm-1: "+file) {
		t.Errorf("broken rows: remove %v, keep %v", remove, keep)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	wantRemoved(t, a, wt)
}

// The watch service runs with the config it started with. A child on a
// machine added since keeps its parent, with auto gc and on the phone.
func TestGCSeesMachineAddedSince(t *testing.T) {
	a, _, primary, wt, run := autoGCEnv(t, "herdr")
	mergedAndDeleted(primary, run)
	file := filepath.Join(config.ConfigHome(), "config.toml")
	text := "repos_dirs = []\n[repos.repo]\npath = \"" + primary + "\"\n[machines.vm-1]\ntarget = \"vm-1.invalid\"\n"
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{parentLabel: "feat", parentRepoLabel: git.OwnerName(primary)}
	fleet.SaveRows("vm-1", []fleet.ListRow{{Name: "far", Repo: "repo", Path: "/w/far", IsWorktree: true, Task: &fleet.EventTask{Labels: labels}}})
	autoGC := func() {
		t.Helper()
		if !a.autoGC(nil) {
			t.Fatal("auto gc did not start")
		}
		gcRunning.Lock() // until it is done
		defer gcRunning.Unlock()
	}

	rec := httptest.NewRecorder()
	newPhoneServer(a, nil, nil).Mux().ServeHTTP(rec, httptest.NewRequest("GET", "/api/gc", nil))
	if !strings.Contains(rec.Body.String(), "1 of its children still works: far@vm-1") {
		t.Errorf("the phone's gc: %s", rec.Body)
	}

	autoGC()
	if !config.DirExists(wt) {
		t.Fatal("auto gc removed a parent with a child on a new machine")
	}

	fleet.SaveRows("vm-1", nil)
	autoGC()
	if config.DirExists(wt) {
		t.Error("auto gc kept a parent whose child is gone")
	}
}

// When the queue cannot be read, nobody knows if children wait in it.
func TestGCQueueUnreadable(t *testing.T) {
	a, _, _, wt, _ := autoGCEnv(t, "herdr")
	if err := os.MkdirAll(queueJSON(), 0o755); err != nil { // a folder: not a file to read
		t.Fatal(err)
	}

	remove, keep := mergedPlan(a, wt)
	if len(remove) != 0 || len(keep) != 1 || !strings.Contains(keep[0].reason, "cannot tell if its children still work: the queue: ") {
		t.Errorf("remove %v, keep %v", remove, keep)
	}
}

// destroy by hand removes a parent, and names the children that go on.
func TestDestroyNamesChildren(t *testing.T) {
	a, _, primary, wt, run := autoGCEnv(t, "herdr")
	child := addChild(t, primary, "one", run)
	want := "1 of its children goes on without it: one\n"

	for _, dryRun := range []bool{true, false} {
		a.o.dryRun = dryRun
		out := captureStdout(t, func() {
			if err := a.destroy([]string{wt}); err != nil {
				t.Error(err)
			}
		})
		if !strings.Contains(out, want) {
			t.Errorf("dry run %v: no %q in:\n%s", dryRun, want, out)
		}
		if config.DirExists(wt) != dryRun {
			t.Errorf("dry run %v: worktree there %v", dryRun, config.DirExists(wt))
		}
	}
	if !config.DirExists(child) {
		t.Error("the child is gone too")
	}
}

// A queue that cannot be read does not stop a destroy by hand.
func TestDestroyQueueUnreadable(t *testing.T) {
	a, _, _, wt, _ := autoGCEnv(t, "herdr")
	if err := os.MkdirAll(queueJSON(), 0o755); err != nil { // a folder: not a file to read
		t.Fatal(err)
	}

	out := captureStdout(t, func() {
		if err := a.destroy([]string{wt}); err != nil {
			t.Error(err)
		}
	})
	if config.DirExists(wt) || strings.Contains(out, "without it") {
		t.Errorf("worktree there %v:\n%s", config.DirExists(wt), out)
	}
}

// The fake tells seen from unseen like the backend it stands for.
func (m *agentMux) TellsSeen() bool { return m.name == "herdr" }

// gcManyEnv is an app with two repos of five worktrees each, and a gh that
// runs the shell line wait before it answers. The PRs of one to three are
// merged, and three has an uncommitted file. The PR of open is open. feat has
// no PR, and an agent could have just left it. wantRemove and wantKeep are
// the folders in the order of git.
func gcManyEnv(t testing.TB, wait string) (a *app, wantRemove, wantKeep []string) {
	t.Helper()
	first, _, _ := worktreeConfigEnv(t)
	second, _, run := gitRepoWithOrigin(t)
	second, _ = filepath.EvalSymlinks(second)

	cfg := config.Default()
	cfg.RepoPaths, cfg.ReposDirs = []string{first, second}, nil // not your own repos
	for _, primary := range cfg.RepoPaths {
		for _, name := range []string{"one", "two", "three", "open"} {
			run(primary, "worktree", "add", "-q", "-b", "you/"+name, filepath.Join(primary, ".worktrees", name))
		}
		if err := os.WriteFile(filepath.Join(primary, ".worktrees", "three", "new.txt"), []byte("new\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	for _, kr := range config.KnownRepos(cfg) {
		wts, err := (&git.Repo{Primary: kr.Path}).Worktrees()
		if err != nil {
			t.Fatal(err)
		}
		for _, wt := range wts {
			switch wt.Branch {
			case "you/one", "you/two", "you/feat":
				wantRemove = append(wantRemove, wt.Path)
			case "you/three":
				wantKeep = append(wantKeep, wt.Path)
			}
		}
	}

	t.Setenv("PATH", gitOnlyPath(t))
	script := "#!/bin/sh\nargs=\" $* \"\n" + wait + `
case "$args" in
*' --head you/one '*) echo '[{"number":1,"state":"MERGED"}]' ;;
*' --head you/two '*) echo '[{"number":2,"state":"MERGED"}]' ;;
*' --head you/three '*) echo '[{"number":3,"state":"MERGED"}]' ;;
*' --head you/open '*) echo '[{"number":4,"state":"OPEN"}]' ;;
*) echo '[]' ;;
esac
`
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &app{cfg: cfg, h: &agentMux{name: "herdr"}}, wantRemove, wantKeep
}

// gcPlan asks GitHub about more worktrees at the same time, and still gives
// them in order, each with its own reason.
func TestGCPlanSideBySide(t *testing.T) {
	// Each gh waits until four of them run. One by one, they give up.
	calls := t.TempDir()
	a, wantRemove, wantKeep := gcManyEnv(t, fmt.Sprintf(`: > "%[1]s/$$"
n=0
while set -- "%[1]s"/*; [ $# -lt 4 ]; do
	n=$((n + 1))
	[ $n -gt 1000 ] && exit 1
	/bin/sleep 0.01
done`, calls))

	remove, keep := a.gcPlan(gcScope{})

	why := map[string]string{
		"one": "PR #1 merged", "two": "PR #2 merged", "feat": gcEmpty,
		"three": "PR #3 merged, but it has uncommitted changes",
	}
	check := func(what string, got []gcItem, want []string) {
		t.Helper()
		var paths []string
		for _, it := range got {
			paths = append(paths, it.t.path)
			if name := filepath.Base(it.t.path); it.reason != why[name] {
				t.Errorf("%s %s: %q, want %q", what, name, it.reason, why[name])
			}
		}
		if !slices.Equal(paths, want) {
			t.Errorf("%s = %v\nwant %v", what, paths, want)
		}
	}
	check("remove", remove, wantRemove)
	check("keep", keep, wantKeep)
}

// BenchmarkGCPlan looks at ten worktrees in two repos, with a gh that takes
// 100 ms. The real one takes over 500 ms.
func BenchmarkGCPlan(b *testing.B) {
	a, want, _ := gcManyEnv(b, "/bin/sleep 0.1")

	for b.Loop() {
		if remove, _ := a.gcPlan(gcScope{}); len(remove) != len(want) {
			b.Fatalf("%d worktrees to remove, want %d", len(remove), len(want))
		}
	}
}
