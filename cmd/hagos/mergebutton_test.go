package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/todo"
)

const buttonURL = "https://github.com/o/r/pull/7"

// buttonEnv is a pushed worktree with an agent, and a gh that answers with
// the PR in pr.json, whose merges go to the log. A merge writes the state in
// after ("" for none) to state.txt, and fails when fail is set.
type buttonEnv struct {
	a    *app
	mux  *agentMux
	tg   *target
	run  func(string, ...string)
	head string
	pr   *pullRequest // as the watch or gh pr list gives it
	dir  string       // of the files the fake gh uses
}

func newButtonEnv(t *testing.T) *buttonEnv {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	stubViewer(t, "me", nil)
	a, m, _, wt, run := autoGCEnv(t, "herdr")
	writeSettings(t, wt, "auto_review = false\nauto_pr_feedback = false\n")

	wss, _ := m.Workspaces()
	tg, err := targetFor(wss[0])
	if err != nil {
		t.Fatal(err)
	}

	e := &buttonEnv{a: a, mux: m, tg: tg, run: run, dir: t.TempDir(),
		pr: &pullRequest{URL: buttonURL, State: "OPEN", Author: prAuthor{Login: "me"}}}
	e.head = strings.TrimSpace(gitOut(t, wt, "rev-parse", "HEAD"))
	gh := `#!/bin/sh
cd "` + e.dir + `"
case "$1 $2" in
  "pr list") echo '[{"number":7,"url":"` + buttonURL + `","state":"OPEN","author":{"login":"me"}}]' ;;
  "api graphql") read -r pr < pr.json; printf '%s\n' "$pr" ;;
  "pr merge")
    printf '%s\n' "$*" >> merge.log
    if [ -f after ]; then read -r s < after; echo "$s" > state; fi
    if [ -f fail ]; then read -r why < fail; echo "$why" >&2; exit 1; fi ;;
  "pr view") read -r s < state; echo '{"state":"'"$s"'"}' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	e.write(t, "state", "OPEN")
	e.write(t, "after", "MERGED")
	e.pull(t, nil)
	t.Cleanup(func() { forgetMerge(wt) })
	return e
}

func (e *buttonEnv) write(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.dir, name), []byte(text+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// pull sets what GitHub says of the PR: ready to merge, with change on top.
func (e *buttonEnv) pull(t *testing.T, change map[string]any) {
	t.Helper()
	pr := map[string]any{
		"number": 7, "state": "OPEN", "headRefName": e.tg.branch, "baseRefName": "main",
		"headRefOid": e.head, "mergeStateStatus": "CLEAN",
		"repository": map[string]any{"squashMergeAllowed": true},
		"rollup":     "SUCCESS", "checks": []any{},
	}
	maps.Copy(pr, change)
	pr["commits"] = map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{
		"oid":               pr["headRefOid"],
		"statusCheckRollup": map[string]any{"state": pr["rollup"], "contexts": map[string]any{"nodes": pr["checks"]}},
	}}}}

	data, err := json.Marshal(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": pr}}})
	if err != nil {
		t.Fatal(err)
	}
	e.write(t, "pr.json", string(data))
}

func (e *buttonEnv) look(t *testing.T) *phone.MergeState {
	t.Helper()
	st, err := e.a.mergeLook(e.tg, e.pr)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (e *buttonEnv) merge() (phone.MergeResult, error) {
	return e.a.mergeByHand(e.tg, e.pr, e.head)
}

func (e *buttonEnv) merges(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(e.dir, "merge.log"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(data)
}

func reasons(st *phone.MergeState) string {
	var out []string
	for _, b := range st.Blocks {
		out = append(out, b.Reason)
	}
	return strings.Join(out, "\n")
}

// What GitHub says about the PR turns the button off, with the reason.
func TestMergeButtonGitHub(t *testing.T) {
	e := newButtonEnv(t)
	if st := e.look(t); len(st.Blocks) != 0 || st.Head != e.head || st.Base != "main" || st.Method != "squash" || st.State != "open" {
		t.Fatalf("a finished PR is not ready: %+v", st)
	}

	thread := map[string]any{"nodes": []any{map[string]any{"isResolved": false}, map[string]any{"isResolved": true}}}
	failed := []any{map[string]any{"name": "test\n(ubuntu)", "status": "COMPLETED", "conclusion": "FAILURE"}}
	for _, c := range []struct {
		name   string
		change map[string]any
		want   []string
	}{
		{"running", map[string]any{"mergeStateStatus": "BLOCKED", "rollup": "PENDING", "checks": []any{map[string]any{"status": "IN_PROGRESS"}}},
			[]string{"Checks are still running."}},
		{"optional check failed", map[string]any{"mergeStateStatus": "UNSTABLE", "rollup": "FAILURE", "checks": failed},
			[]string{"1 check failed: test (ubuntu)."}},
		{"cancelled", map[string]any{"mergeStateStatus": "UNSTABLE", "rollup": "FAILURE"}, []string{"PR checks failed."}},
		{"no checks", map[string]any{"rollup": ""}, []string{"GitHub has no checks for the last commit, so nothing says it is green."}},
		{"conflicts", map[string]any{"mergeStateStatus": "DIRTY"}, []string{"The PR has merge conflicts."}},
		{"draft", map[string]any{"mergeStateStatus": "DRAFT", "isDraft": true}, []string{"It is a draft."}},
		{"approval", map[string]any{"mergeStateStatus": "BLOCKED", "reviewDecision": "REVIEW_REQUIRED"}, []string{"The PR needs an approving review."}},
		{"changes", map[string]any{"mergeStateStatus": "BLOCKED", "reviewDecision": "CHANGES_REQUESTED"}, []string{"A reviewer asked for changes."}},
		{"threads", map[string]any{"mergeStateStatus": "BLOCKED", "reviewThreads": thread}, []string{"GitHub blocks it, and 1 review thread is not resolved."}},
		{"unknown", map[string]any{"mergeStateStatus": "UNKNOWN"}, []string{"GitHub cannot merge it yet (it is still checking)."}},
		{"queued", map[string]any{"isInMergeQueue": true}, []string{"It is in GitHub's merge queue."}},
		{"two reasons", map[string]any{"mergeStateStatus": "DIRTY", "rollup": "FAILURE", "checks": failed},
			[]string{"1 check failed: test (ubuntu).", "The PR has merge conflicts."}},
		{"approval while checks run", map[string]any{"mergeStateStatus": "BLOCKED", "rollup": "PENDING", "reviewDecision": "REVIEW_REQUIRED"},
			[]string{"Checks are still running.", "The PR needs an approving review."}},
		{"approval while GitHub looks", map[string]any{"mergeStateStatus": "UNKNOWN", "reviewDecision": "REVIEW_REQUIRED"},
			[]string{"The PR needs an approving review."}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e.pull(t, c.change)
			st := e.look(t)
			if reviews := slices.ContainsFunc(st.Blocks, func(b phone.MergeBlock) bool { return b.NeedsReview }); reviews != (c.change["reviewDecision"] == "REVIEW_REQUIRED") {
				t.Errorf("wrong approval hint: %+v", st.Blocks)
			}
			if got := reasons(st); got != strings.Join(c.want, "\n") {
				t.Errorf("reasons:\n%s\nwant:\n%s", got, strings.Join(c.want, "\n"))
			}
			if _, err := e.merge(); err == nil || !strings.Contains(err.Error(), c.want[0]) {
				t.Errorf("merge: %v", err)
			}
		})
	}
	if calls := e.merges(t); calls != "" {
		t.Errorf("merged a PR that is not ready:\n%s", calls)
	}

	// Nothing requires these to be handled, so they are only shown.
	e.pull(t, map[string]any{"reviewDecision": "CHANGES_REQUESTED", "reviewThreads": thread})
	if st := e.look(t); len(st.Blocks) != 0 || !slices.Equal(st.Notes, []string{"A reviewer asked for changes.", "1 review thread is not resolved."}) {
		t.Errorf("notes: %+v", st)
	}
}

// Work that is not in the PR yet turns the button off.
func TestMergeButtonUnfinishedWork(t *testing.T) {
	e := newButtonEnv(t)
	wt := e.tg.path
	want := func(want string) {
		t.Helper()
		if got := reasons(e.look(t)); got != want {
			t.Errorf("reasons:\n%s\nwant:\n%s", got, want)
		}
	}

	for _, c := range [][2]string{
		{"working", "The agent is still working."},
		{"blocked", "The agent waits for your answer."},
		{"unknown", "Hagos cannot tell if the agent is done."},
		{"done", ""},
	} {
		e.mux.status["t1"] = c[0]
		want(c[1])
	}

	e.mux.status["t2"] = "working" // the review tab
	want("A review is running or due.")
	delete(e.mux.status, "t2")

	for _, name := range []string{"n1", "n2", "n3", "n4"} {
		os.WriteFile(filepath.Join(wt, name), []byte("x\n"), 0o644)
	}
	want("The worktree has uncommitted changes: n1, n2, n3 and 1 more.")
	e.run(wt, "add", ".")
	e.run(wt, "commit", "-qm", "More")
	want("The branch has commits that are not pushed.")

	// A rebase (or amend) nobody pushed is not "the PR has new commits".
	e.run(wt, "reset", "-q", "--hard", e.head)
	e.run(wt, "commit", "-q", "--amend", "-m", "Rewritten")
	want("The branch has commits that are not pushed.")

	e.run(wt, "reset", "-q", "--hard", e.head+"~1")
	want("The PR has new commits, possibly from Update branch on GitHub.")
	e.run(wt, "reset", "-q", "--hard", e.head)

	keep := func(file, text string) {
		t.Helper()
		if err := git.WriteIn(wt, file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.tg.repo.ExcludePath(wt, ".hagos/"); err != nil {
		t.Fatal(err)
	}
	keep(repliesFile, `[{"reply_to":1,"body":"Fixed"}]`)
	want("The agent's replies to PR comments are not posted yet.")
	os.Remove(filepath.Join(wt, repliesFile))

	// You may merge with review findings, but you should know.
	keep(reviewFile, "# Review\n\n## 1. It leaks\n\n**Severity:** high\n\nClose it.\n")
	os.Chtimes(filepath.Join(wt, reviewFile), time.Now().Add(time.Hour), time.Now().Add(time.Hour))
	if state := reviewState(e.tg, false); !strings.Contains(state, "finding") {
		t.Fatalf("the test's review has no findings: %q", state)
	}
	want("")
	if notes := e.look(t).Notes; len(notes) != 1 || !strings.HasPrefix(notes[0], "The last review found 1 ") {
		t.Errorf("notes: %q", notes)
	}

	// The same when nobody has said that the last fixes hold.
	os.Remove(filepath.Join(wt, reviewFile))
	e.tg.cfg.AutoReview = true
	saveAuto(wt, autoState{ReviewedHead: e.head, Rounds: e.tg.cfg.AutoRounds, FixCheck: true, FixesOpen: true})
	want("")
	if notes := e.look(t).Notes; len(notes) != 1 || notes[0] != "The last fixes after the review are not checked." {
		t.Errorf("notes: %q", notes)
	}
}

// When git cannot tell, the work may not be in the PR.
func TestMergeButtonGitFails(t *testing.T) {
	e := newButtonEnv(t)
	index := strings.TrimSpace(gitOut(t, e.tg.path, "rev-parse", "--path-format=absolute", "--git-path", "index"))
	if err := os.WriteFile(index, []byte("broken"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := reasons(e.look(t)); got != "Hagos cannot see if all work is committed (git status failed)." {
		t.Errorf("reasons: %q", got)
	}
	if _, err := e.merge(); err == nil || e.merges(t) != "" {
		t.Errorf("merged: %v", err)
	}
}

func TestMergeByHand(t *testing.T) {
	e := newButtonEnv(t)
	if err := markForMerge(e.tg, buttonURL); err != nil {
		t.Fatal(err)
	}

	if _, err := e.a.mergeByHand(e.tg, e.pr, strings.Repeat("a", 40)); err == nil || !strings.Contains(err.Error(), "new commits since you looked") {
		t.Errorf("merged a commit you did not see: %v", err)
	}
	if calls := e.merges(t); calls != "" {
		t.Fatalf("called gh pr merge:\n%s", calls)
	}

	var res phone.MergeResult
	var err error
	captureStdout(t, func() { res, err = e.merge() })
	if err != nil || !res.Merged || res.Message != "Merged PR #7." {
		t.Fatalf("merge: %+v %v", res, err)
	}
	if got, want := e.merges(t), "pr merge "+buttonURL+" --squash --match-head-commit "+e.head+"\n"; got != want {
		t.Errorf("gh got %q, want %q", got, want)
	}
	if markedForMerge(e.tg.path) != "" {
		t.Error("the watch still wants to merge it")
	}

	// Pressed again, or on two phones.
	e.pull(t, map[string]any{"state": "MERGED"})
	if res, err := e.merge(); err != nil || !res.Merged {
		t.Errorf("a merged PR: %+v %v", res, err)
	}
	e.pull(t, map[string]any{"state": "CLOSED"})
	if _, err := e.merge(); err == nil || !strings.Contains(err.Error(), "is closed") {
		t.Errorf("a closed PR: %v", err)
	}
	if n := strings.Count(e.merges(t), "\n"); n != 1 {
		t.Errorf("%d merges, want 1", n)
	}
}

// What GitHub says afterwards counts, not gh's exit code.
func TestMergeByHandAfter(t *testing.T) {
	const refusal = "X Pull request o/r#7 is not mergeable: the base branch policy prohibits the merge."
	for _, c := range []struct {
		name, after, fail string
		merged            bool
		want, wantErr     string
	}{
		{name: "refused", after: "OPEN", fail: refusal, wantErr: "GitHub did not merge it: Pull request o/r#7 is not mergeable"},
		{name: "merged by another at the same time", after: "MERGED", fail: refusal, merged: true, want: "Merged PR #7."},
		{name: "merge queue", after: "OPEN", want: "not merged yet"},
		{name: "no answer about the state", after: "", want: "does not say if it is done"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newButtonEnv(t)
			if err := markForMerge(e.tg, buttonURL); err != nil {
				t.Fatal(err)
			}
			e.write(t, "after", c.after)
			if c.after == "" {
				os.Remove(filepath.Join(e.dir, "after"))
				os.Remove(filepath.Join(e.dir, "state"))
			}
			if c.fail != "" {
				e.write(t, "fail", c.fail)
			}

			var res phone.MergeResult
			var err error
			captureStdout(t, func() { res, err = e.merge() })
			if (err != nil) != (c.wantErr != "") || (err != nil && !strings.HasPrefix(err.Error(), c.wantErr)) {
				t.Fatalf("err = %v, want %q", err, c.wantErr)
			}
			if res.Merged != c.merged || !strings.Contains(res.Message, c.want) {
				t.Errorf("%+v, want merged %v, %q", res, c.merged, c.want)
			}
			if gone := markedForMerge(e.tg.path) == ""; gone != c.merged {
				t.Errorf("the mark for auto merge gone: %v, want %v", gone, c.merged)
			}
		})
	}
}

// The watch must not try, and tell you it failed, after you merged.
func TestWatchLeavesPRMergedByHand(t *testing.T) {
	tg, head, log := mergeEnv(t, true, "")
	t.Cleanup(func() { forgetMerge(tg.path) })
	merging.Lock() // the button merges now
	done := make(chan bool)
	go func() {
		done <- (&app{}).mergeIfSettled(tg, "feat", buttonURL, cleanPull(head), nil, true, 0)
	}()

	select {
	case <-done:
		t.Fatal("the watch did not wait for the button")
	case <-time.After(500 * time.Millisecond):
	}
	forgetMerged(tg.path, buttonURL)
	merging.Unlock()
	if <-done {
		t.Error("the watch says it merged it")
	}
	if data, _ := os.ReadFile(log); len(data) > 0 {
		t.Errorf("asked GitHub:\n%s", data)
	}
}

// From the phone's request to gh, with the watch's real wiring.
func TestMergeButtonOnThePhone(t *testing.T) {
	e := newButtonEnv(t)
	e.run(e.tg.repo.Primary, "remote", "set-url", "origin", "https://github.com/o/r.git")
	m := newPhoneServer(e.a, nil, nil).Mux()
	agents, _ := e.mux.Agents()
	path := "/api/agents/" + agents[0].PaneID + "/merge"
	call := func(method, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}

	var st phone.MergeState
	if rec := call("GET", ""); rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &st) != nil || st.Head != e.head {
		t.Fatalf("GET: %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(call("GET", "").Body.String(), `"blocks":[]`) {
		t.Error("the phone needs a list, also when nothing blocks")
	}

	e.mux.status["t1"] = "working"
	body := fmt.Sprintf(`{"head":%q}`, e.head)
	if rec := call("POST", body); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "still working") {
		t.Errorf("merged while the agent works: %d %s", rec.Code, rec.Body)
	}
	e.mux.status["t1"] = "idle"
	captureStdout(t, func() {
		if rec := call("POST", body); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"merged":true`) {
			t.Errorf("POST: %d %s", rec.Code, rec.Body)
		}
	})
}

// A step to do before the merge turns the button off, and says which one.
func TestMergeButtonWaitsForStep(t *testing.T) {
	e := newButtonEnv(t)
	db, err := todo.DB()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := todo.Add(db, todo.Step{Text: "make a key", Path: e.tg.path, BeforeMerge: true}); err != nil {
		t.Fatal(err)
	}
	if st := e.look(t); len(st.Blocks) != 1 || st.Blocks[0].Reason != "A step only you can do comes first: make a key." || !strings.HasSuffix(st.Blocks[0].Next, "hagos todo done 1") {
		t.Errorf("blocks = %+v", st.Blocks)
	}

	if err := todo.Tick(db, true, 1); err != nil {
		t.Fatal(err)
	}
	if st := e.look(t); len(st.Blocks) != 0 {
		t.Errorf("blocks after the step is done = %+v", st.Blocks)
	}
}

// A merge commit only when the repo allows nothing else.
func TestButtonMethod(t *testing.T) {
	for want, allowed := range map[string][2]bool{"squash": {true, true}, "rebase": {false, true}, "merge": {false, false}} {
		pull := &ghPullFeedback{}
		pull.Repo.Squash, pull.Repo.Rebase = allowed[0], allowed[1]
		if got := buttonMethod(pull); got != want {
			t.Errorf("buttonMethod(%v) = %s, want %s", allowed, got, want)
		}
	}
}

// Comments the agent will get by itself (auto_pr_feedback) are work left.
func TestMergeButtonWaitsForComments(t *testing.T) {
	e := newButtonEnv(t)
	note := map[string]any{"databaseId": 5, "author": map[string]any{"login": "me", "__typename": "User"}, "authorAssociation": "OWNER", "body": "Rename this"}
	e.pull(t, map[string]any{"author": map[string]any{"login": "me"}, "comments": map[string]any{"nodes": []any{note}}})
	if got := reasons(e.look(t)); got != "" {
		t.Errorf("without auto_pr_feedback: %s", got)
	}

	e.tg.cfg.AutoPRFeedback = true
	if !e.tg.cfg.PRFeedbackOn() {
		t.Fatalf("auto_pr_feedback is off at autonomy %s", config.Config{}.AutonomyLevel())
	}
	if got := reasons(e.look(t)); got != "The agent has not had all PR comments." {
		t.Errorf("with auto_pr_feedback: %q", got)
	}

	// The watch sends no agent the comments on a colleague's PR, so to wait
	// for that would never end.
	e.pr.Author.Login = "colleague"
	if got := reasons(e.look(t)); got != "" {
		t.Errorf("a colleague's PR: %q", got)
	}

	// When gh does not say who you are, it can be your own PR.
	stubViewer(t, "", errors.New("no login"))
	if got := reasons(e.look(t)); got != "The agent has not had all PR comments." {
		t.Errorf("not known whose PR: %q", got)
	}
}
