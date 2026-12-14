package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/store"
)

func TestHookToken(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if tok, err := readHookToken(); err != nil || tok != "" {
		t.Fatalf("before any: %q, %v", tok, err)
	}
	// Many at once all get the same token.
	var wg sync.WaitGroup
	toks := make([]string, 8)
	made := 0
	var mu sync.Mutex
	for i := range toks {
		wg.Go(func() {
			tok, m, err := hookToken(false)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			toks[i] = tok
			if m {
				made++
			}
			mu.Unlock()
		})
	}
	wg.Wait()
	if made != 1 {
		t.Errorf("made %d tokens, want 1", made)
	}
	for _, tok := range toks {
		if tok != toks[0] || len(tok) != 64 {
			t.Fatalf("tokens = %q", toks)
		}
	}
	info, err := os.Stat(hookTokenFile())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("token file: %v, %v", info.Mode(), err)
	}
	again, made2, _ := hookToken(false)
	if again != toks[0] || made2 {
		t.Errorf("second time: %q, made %v", again, made2)
	}
	fresh, _, err := hookToken(true)
	if err != nil || fresh == toks[0] {
		t.Errorf("--new: %q, %v", fresh, err)
	}
	if now, _ := readHookToken(); now != fresh {
		t.Errorf("file has %q, want the new one", now)
	}

	// An empty file is not a token.
	os.WriteFile(hookTokenFile(), nil, 0o600)
	if _, _, err := hookToken(false); err == nil || !strings.Contains(err.Error(), "--new") {
		t.Errorf("empty file: %v", err)
	}
}

// deployTest is a repo o/app with a fake plugin that wants the deploy events.
type deployTest struct {
	t       *testing.T
	primary string
	run     func(dir string, args ...string)
	hook    *deployHook
	token   string
}

func newDeployTest(t *testing.T) *deployTest {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINE", "mac")
	events.set(map[string][]string{"fake": {"deployed", "deploy_failed"}})
	prLooks = newPRLookLog()
	t.Cleanup(func() { events.set(map[string][]string{}); deploysUsed.Store(false); prLooks = newPRLookLog() })
	primary, _, run := gitRepoWithOrigin(t)
	tok, _, err := hookToken(false)
	if err != nil {
		t.Fatal(err)
	}
	h := newDeployHook(config.Default(), nil)
	h.findRepo = func(slug string) (string, string, bool) {
		if strings.EqualFold(slug, "o/app") {
			return "o/app", primary, true
		}
		return "", "", false
	}
	return &deployTest{t: t, primary: primary, run: run, hook: h, token: tok}
}

func (dt *deployTest) commit(dir, msg string) string {
	dt.run(dir, "commit", "-q", "--allow-empty", "-m", msg)
	sha, err := git.Run(dir, "rev-parse", "HEAD")
	if err != nil {
		dt.t.Fatal(err)
	}
	return sha
}

func (dt *deployTest) post(body, token string) (int, map[string]any) {
	req := httptest.NewRequest(http.MethodPost, "/hooks/deploy", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	dt.hook.handler().ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// deploy posts a deploy, sends its event, and gives the events sent. The
// watch has looked at the PRs after the deploy came.
func (dt *deployTest) deploy(body string) []pluginEvent {
	dt.t.Helper()
	if code, out := dt.post(body, dt.token); code != http.StatusAccepted {
		dt.t.Fatalf("%s: %d %v", body, code, out)
	}
	prLooks.record(time.Now(), map[string]bool{}, nil)
	(&deployRunner{}).drain(context.Background(), "o/app")
	evs := loadEventQueue("fake")
	_ = saveEventQueue("fake", nil)
	return evs
}

func prNumbers(ev pluginEvent) []int {
	nums := []int{}
	for _, p := range ev.PRs {
		nums = append(nums, p.Number)
	}
	return nums
}

func TestDeployHookChecks(t *testing.T) {
	dt := newDeployTest(t)
	sha := strings.Repeat("a", 40)
	tests := []struct {
		name, body, token string
		want              int
		says              string
	}{
		{"no token", `{"repo":"o/app","commit":"` + sha + `"}`, "", 401, "Bearer"},
		{"wrong token", `{"repo":"o/app","commit":"` + sha + `"}`, "nope", 401, "wrong token"},
		{"not JSON", `repo=o/app`, dt.token, 400, "not a deploy"},
		{"two objects", `{"repo":"o/app","commit":"` + sha + `"} {}`, dt.token, 400, "one JSON object"},
		{"an unknown field", `{"repo":"o/app","commit":"` + sha + `","sha":"x"}`, dt.token, 400, "unknown field"},
		{"no repo", `{"commit":"` + sha + `"}`, dt.token, 400, "repo is needed"},
		{"not owner/name", `{"repo":"app","commit":"` + sha + `"}`, dt.token, 400, "owner/name"},
		{"a repo Hagos does not have", `{"repo":"o/other","commit":"` + sha + `"}`, dt.token, 400, "finds no repo o/other"},
		{"no commit", `{"repo":"o/app"}`, dt.token, 400, "commit is needed"},
		{"a short SHA", `{"repo":"o/app","commit":"abc123"}`, dt.token, 400, "full SHA"},
		{"a bad previous", `{"repo":"o/app","commit":"` + sha + `","previous":"main"}`, dt.token, 400, "previous"},
		{"a bad env", `{"repo":"o/app","commit":"` + sha + `","env":"a b"}`, dt.token, 400, "env"},
		{"a bad app", `{"repo":"o/app","commit":"` + sha + `","app":"` + strings.Repeat("x", 65) + `"}`, dt.token, 400, "app"},
		{"http", `{"repo":"o/app","commit":"` + sha + `","url":"http://x.no"}`, dt.token, 400, "https"},
		{"a bad status", `{"repo":"o/app","commit":"` + sha + `","status":"ok"}`, dt.token, 400, "status"},
		{"an error that did not fail", `{"repo":"o/app","commit":"` + sha + `","error":"x"}`, dt.token, 400, "only for status failed"},
		{"a long error", `{"repo":"o/app","commit":"` + sha + `","status":"failed","error":"` + strings.Repeat("x", 4001) + `"}`, dt.token, 400, "at most 4000"},
		{"an id with a space", `{"repo":"o/app","commit":"` + sha + `","id":"a b"}`, dt.token, 400, "id must"},
		{"good", `{"repo":"O/App","commit":"` + strings.ToUpper(sha) + `","url":"https://app.no"}`, dt.token, 202, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, out := dt.post(tt.body, tt.token)
			if code != tt.want || !strings.Contains(strings.ToLower(jsonString(out)), strings.ToLower(tt.says)) {
				t.Errorf("%d %v, want %d with %q", code, out, tt.want, tt.says)
			}
		})
	}
	// Nothing but the good one was kept, as the origin names the repo.
	db, _ := store.Default()
	var n int
	var repo, commit string
	if err := db.QueryRow(`SELECT COUNT(*), MAX(repo), MAX(sha) FROM deploys`).Scan(&n, &repo, &commit); err != nil || n != 1 || repo != "o/app" || commit != sha {
		t.Errorf("deploys: %d %s %s %v", n, repo, commit, err)
	}
}

func jsonString(v any) string {
	data, _ := json.Marshal(v)
	return string(data)
}

func TestDeployEvents(t *testing.T) {
	dt := newDeployTest(t)
	p := dt.primary
	c1 := dt.commit(p, "one")
	c2 := dt.commit(p, "PR 1")
	c3 := dt.commit(p, "PR 2")
	c4 := dt.commit(p, "PR 3")
	dt.run(p, "push", "-q", "origin", "main")
	merged := func(n int, sha string) worktreeState {
		return worktreeState{GitHub: "o/app", PR: n, PRState: "MERGED",
			PRURL: "https://github.com/o/app/pull/" + strconv.Itoa(n), PRTitle: "PR", PRCommit: sha}
	}
	if err := keepMergedPRs([]worktreeState{merged(1, c2), merged(2, c3), merged(3, c4)}, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Another repo's PR with the same commit is not this one's.
	other := merged(9, c2)
	other.GitHub = "o/other"
	keepMergedPRs([]worktreeState{other}, time.Now())

	one := func(evs []pluginEvent) pluginEvent {
		t.Helper()
		if len(evs) != 1 {
			t.Fatalf("events = %+v", evs)
		}
		return evs[0]
	}

	// The first deploy only notes the commit.
	ev := one(dt.deploy(`{"repo":"o/app","commit":"` + c1 + `","url":"https://app.no"}`))
	if ev.Type != "deployed" || ev.Repo != "o/app" || ev.Deploy.Commit != c1 || ev.Deploy.Previous != "" || ev.Deploy.Env != "production" ||
		ev.Deploy.URL != "https://app.no" || ev.Deploy.Number != 1 || ev.PRs == nil || len(ev.PRs) != 0 {
		t.Errorf("first deploy: %+v %+v", ev, ev.Deploy)
	}
	data, _ := json.Marshal(ev)
	if !strings.Contains(string(data), `"prs":[]`) || !strings.Contains(string(data), `"rollback":false`) {
		t.Errorf("JSON: %s", data)
	}

	// The next one has the PRs since.
	ev = one(dt.deploy(`{"repo":"o/app","commit":"` + c3 + `"}`))
	if got := prNumbers(ev); jsonString(got) != "[1,2]" || ev.Deploy.Previous != c1 || ev.PRs[0].Commit != c2 {
		t.Errorf("PRs = %v, previous %s", got, ev.Deploy.Previous)
	}

	// A retry without an id is the same deploy.
	if code, out := dt.post(`{"repo":"o/app","commit":"`+c3+`"}`, dt.token); code != 202 || out["duplicate"] != true || out["number"] != float64(2) {
		t.Errorf("retry: %d %v", code, out)
	}
	if evs := dt.deploy(`{"repo":"o/app","commit":"` + c3 + `"}`); len(evs) != 0 {
		t.Errorf("retry sent %+v", evs)
	}

	// With an id the same commit again is a redeploy, once.
	ev = one(dt.deploy(`{"repo":"o/app","commit":"` + c3 + `","id":"run-7"}`))
	if len(ev.PRs) != 0 || ev.Deploy.Rollback || ev.Deploy.ID != "run-7" {
		t.Errorf("redeploy: %+v", ev.Deploy)
	}
	if evs := dt.deploy(`{"repo":"o/app","commit":"` + c3 + `","id":"run-7"}`); len(evs) != 0 {
		t.Errorf("same id sent %+v", evs)
	}

	// A failed deploy does not change what is live. Its error is kept as
	// the sender wrote it; hagos events makes it safe to print.
	ev = one(dt.deploy(`{"repo":"o/app","commit":"` + c4 + `","status":"failed","error":"boom\u001b[31m red"}`))
	if ev.Type != "deploy_failed" || ev.Error != "boom\x1b[31m red" || ev.PRs != nil || ev.Deploy.Previous != c3 {
		t.Errorf("failed: %+v", ev)
	}
	if got := termSafe(ev.describe()); strings.Contains(got, "\x1b") || !strings.Contains(got, "boom[31m red") {
		t.Errorf("describe = %q", got)
	}
	ev = one(dt.deploy(`{"repo":"o/app","commit":"` + c4 + `"}`))
	if got := prNumbers(ev); jsonString(got) != "[3]" || ev.Deploy.Previous != c3 {
		t.Errorf("after the failed one: PRs %v, previous %s", got, ev.Deploy.Previous)
	}

	// Back to an older commit is a rollback, not a retry.
	ev = one(dt.deploy(`{"repo":"o/app","commit":"` + c2 + `"}`))
	if !ev.Deploy.Rollback || len(ev.PRs) != 0 {
		t.Errorf("rollback: %+v %v", ev.Deploy, prNumbers(ev))
	}

	// Another app of the repo has its own history: its first deploy.
	ev = one(dt.deploy(`{"repo":"o/app","app":"worker","commit":"` + c4 + `"}`))
	if ev.Deploy.App != "worker" || ev.Deploy.Previous != "" || len(ev.PRs) != 0 {
		t.Errorf("other app: %+v", ev.Deploy)
	}

	// A branch that went apart from what is live (c2): only its own PRs.
	dt.run(p, "checkout", "-q", "-b", "side", c1)
	c5 := dt.commit(p, "PR 4")
	dt.run(p, "checkout", "-q", "main")
	keepMergedPRs([]worktreeState{merged(4, c5)}, time.Now())
	ev = one(dt.deploy(`{"repo":"o/app","commit":"` + c5 + `"}`))
	if got := prNumbers(ev); jsonString(got) != "[4]" || ev.Deploy.Rollback {
		t.Errorf("went apart: PRs %v", got)
	}

	// A commit this checkout does not have yet: one git fetch.
	clone := filepath.Join(t.TempDir(), "clone")
	origin, _ := git.Run(p, "remote", "get-url", "origin")
	dt.run(filepath.Dir(clone), "clone", "-q", origin, clone)
	c6 := dt.commit(clone, "PR 5")
	dt.run(clone, "push", "-q", "origin", "main")
	keepMergedPRs([]worktreeState{merged(5, c6)}, time.Now())
	ev = one(dt.deploy(`{"repo":"o/app","commit":"` + c6 + `","previous":"` + c4 + `"}`))
	if got := prNumbers(ev); jsonString(got) != "[5]" || ev.Deploy.Previous != c4 {
		t.Errorf("after a fetch: PRs %v, previous %s", got, ev.Deploy.Previous)
	}

	// One CI run (its id) deploys staging, then production: two deploys.
	ev = one(dt.deploy(`{"repo":"o/app","env":"staging","commit":"` + c6 + `","id":"ci-1"}`))
	if ev.Deploy.Env != "staging" {
		t.Errorf("staging: %+v", ev.Deploy)
	}
	ev = one(dt.deploy(`{"repo":"o/app","commit":"` + c6 + `","id":"ci-1"}`))
	if ev.Deploy.Env != "production" || ev.Deploy.ID != "ci-1" {
		t.Errorf("production with the same id: %+v", ev.Deploy)
	}

	// A commit that is nowhere: tried again until deployWaitMax, then the
	// event goes out and says the PRs are unknown.
	defer func(w, r time.Duration) { deployWaitMax, deployRetryMin = w, r }(deployWaitMax, deployRetryMin)
	deployWaitMax, deployRetryMin = 300*time.Millisecond, 50*time.Millisecond
	nowhere := strings.Repeat("b", 40)
	ev = one(dt.deploy(`{"repo":"o/app","commit":"` + nowhere + `"}`))
	if ev.Type != "deployed" || len(ev.PRs) != 0 || ev.Deploy.Rollback || !strings.Contains(ev.PRsUnknown, "no commit bbbbbbbbbbbb") {
		t.Errorf("unknown commit: %+v", ev)
	}
	if got := ev.describe(); !strings.HasSuffix(got, "PRs unknown") {
		t.Errorf("describe = %q", got)
	}

	// All of them are in the log too.
	logged, _ := readEventLog(0)
	if len(logged) != 12 {
		t.Errorf("log has %d events", len(logged))
	}
}

// A deploy the watch service had not sent when it stopped is sent when it
// starts again, once plugins said what they want.
func TestDeploysSentAfterARestart(t *testing.T) {
	dt := newDeployTest(t)
	c1 := dt.commit(dt.primary, "one")
	if code, out := dt.post(`{"repo":"o/app","commit":"`+c1+`"}`, dt.token); code != 202 {
		t.Fatalf("%d %v", code, out)
	}
	deploysUsed.Store(false)
	t.Cleanup(func() { deploysUsed.Store(false) })
	prLooks.record(time.Now(), map[string]bool{}, nil)
	dr := newDeployRunner()
	ctx := t.Context()
	dr.start(ctx)
	if !deploysUsed.Load() {
		t.Error("the watch should follow PRs: deploys come in")
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(loadEventQueue("fake")) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if evs := loadEventQueue("fake"); len(evs) != 1 || evs[0].Deploy.Commit != c1 {
		t.Fatalf("events = %+v", evs)
	}
	background.wait(time.Second)
	db, _ := store.Default()
	if repos, err := pendingDeployRepos(db); err != nil || len(repos) != 0 {
		t.Errorf("still waiting: %v %v", repos, err)
	}
}

// The watch keeps merged PRs with their merge commit, also after the
// worktree is gone, and the merged event has the commit.
func TestMergedPRsKept(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINE", "mac")
	events.set(map[string][]string{"fake": {"merged"}})
	t.Cleanup(func() { events.set(map[string][]string{}) })
	pr := ghPR{Number: 7, State: "OPEN", URL: "https://github.com/o/app/pull/7", Title: "Fix it"}
	defer func(f func(string, []string) (map[string]ghPR, error)) { lookupPRs = f }(lookupPRs)
	lookupPRs = func(slug string, branches []string) (map[string]ghPR, error) {
		return map[string]ghPR{"you/a": pr}, nil
	}
	prLooks = newPRLookLog()
	t.Cleanup(func() { prLooks = newPRLookLog() })
	a := fleet.RemoteWorktree{Name: "a", Path: "/w/a", Repo: "app", GitHub: "o/app", Branch: "you/a"}
	ew := newEventWatcher()
	ew.check(nil, []fleet.RemoteWorktree{a}, nil)
	ew.check(nil, []fleet.RemoteWorktree{a}, nil)

	// A deploy comes: GitHub is asked at once, not after the minute.
	deployAt := time.Now()
	if prLooks.seenSince("o/app", deployAt) {
		t.Error("seen before any look after the deploy")
	}
	prLooks.request("o/app")
	ew.check(nil, []fleet.RemoteWorktree{a}, nil)
	if !prLooks.seenSince("o/app", deployAt) {
		t.Error("the look the deploy asked for is not noted")
	}

	pr.State, pr.MergeCommit.OID = "MERGED", strings.Repeat("c", 40)
	ew.prs = map[string]prLook{}
	ew.check(nil, nil, nil) // merged, and auto gc removed it
	evs := loadEventQueue("fake")
	if len(evs) != 1 || evs[0].PR.Commit != pr.MergeCommit.OID {
		t.Fatalf("events = %+v", evs)
	}
	db, _ := store.Default()
	var n int
	var sha, title string
	if err := db.QueryRow(`SELECT number, sha, title FROM merged_prs WHERE repo = 'o/app'`).Scan(&n, &sha, &title); err != nil ||
		n != 7 || sha != pr.MergeCommit.OID || title != "Fix it" {
		t.Errorf("merged_prs: %d %s %s %v", n, sha, title, err)
	}
}

// A deploy that comes right after a merge, before the watch asked GitHub
// about it, waits for that look, and asks for it at once.
func TestDeployWaitsForTheMergedPRs(t *testing.T) {
	dt := newDeployTest(t)
	oldMin, oldMax := deployRetryMin, deployRetryMax
	t.Cleanup(func() { deployRetryMin, deployRetryMax = oldMin, oldMax })
	deployRetryMin, deployRetryMax = 20*time.Millisecond, 50*time.Millisecond
	c1 := dt.commit(dt.primary, "one")
	dt.deploy(`{"repo":"o/app","commit":"` + c1 + `"}`)
	c2 := dt.commit(dt.primary, "PR 1")

	// The watch follows o/app (a worktree there), and last asked GitHub
	// before this deploy.
	before := time.Now().Add(-time.Minute)
	followed := map[string]bool{"o/app": true}
	prLooks.record(before, followed, map[string]time.Time{"o/app": before})
	if code, out := dt.post(`{"repo":"o/app","commit":"`+c2+`"}`, dt.token); code != 202 {
		t.Fatalf("%d %v", code, out)
	}
	done := make(chan struct{})
	go func() { (&deployRunner{}).drain(t.Context(), "o/app"); close(done) }()
	// t.Context ends before the cleanups run. When the test fails halfway,
	// wait for the drain to stop before the cleanup above puts the retry
	// times back: the drain still reads them.
	t.Cleanup(func() { <-done })
	// The deploy asks for a look each time it finds its PRs unknown. Wait
	// for the asks, not a fixed time: git is slow on a busy machine.
	waitAsk := func(why string) {
		t.Helper()
		end := time.Now().Add(5 * time.Second)
		for !prLooks.takeAsk("o/app") {
			if time.Now().After(end) {
				t.Fatalf("the deploy did not ask for a look %s; events: %+v", why, loadEventQueue("fake"))
			}
			time.Sleep(5 * time.Millisecond)
		}
		if evs := loadEventQueue("fake"); len(evs) != 0 {
			t.Fatalf("sent %s: %+v", why, evs)
		}
	}
	waitAsk("before the PRs were looked up")
	// A look that answered for another repo only is not enough. The first
	// ask after it may come from a check that started before it; the
	// second comes from a check after it.
	now := time.Now()
	prLooks.record(now, followed, map[string]time.Time{"o/other": now})
	prLooks.takeAsk("o/app")
	waitAsk("before o/app was looked up")
	waitAsk("before o/app was looked up")

	// The look finds the merge.
	keepMergedPRs([]worktreeState{{GitHub: "o/app", PR: 1, PRState: "MERGED", PRCommit: c2}}, time.Now())
	prLooks.record(time.Now(), followed, map[string]time.Time{"o/app": time.Now()})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the deploy still waits")
	}
	evs := loadEventQueue("fake")
	if len(evs) != 1 || jsonString(prNumbers(evs[0])) != "[1]" || evs[0].PRsUnknown != "" {
		t.Fatalf("events = %+v", evs)
	}
}
