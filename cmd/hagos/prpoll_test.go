package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haplydev/hagos"
	"github.com/haplydev/hagos/internal/mux"
)

func fakePollGH(t *testing.T, script string) func() int {
	t.Helper()
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	t.Setenv("POLL_CALLS", calls)
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\necho call >> \"$POLL_CALLS\"\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return func() int {
		data, _ := os.ReadFile(calls)
		return strings.Count(string(data), "call")
	}
}

func TestPRPollAcrossRepos(t *testing.T) {
	calls := fakePollGH(t, `echo '{"data":{"b0":{"pullRequests":{"nodes":[]}},"b1":{"pullRequests":{"nodes":[]}}}}'`)
	ew := newEventWatcher()
	cur := map[string]worktreeState{}
	for _, repo := range []string{"o/first", "o/second"} {
		cur[repo] = worktreeState{GitHub: repo, Branch: "topic"}
	}

	for range 2 {
		if looked := ew.lookUpPRs(cur, nil); len(looked) != 2 {
			t.Fatalf("missing answers: %v", looked)
		}
	}

	if n := calls(); n != 1 {
		t.Fatalf("got %d gh calls for two repos with no PRs, want one", n)
	}
}

func TestPRPollFailed(t *testing.T) {
	calls := fakePollGH(t, "echo 'gh: API rate limit already exceeded' >&2\nexit 1")
	ew := newEventWatcher()
	cur := map[string]worktreeState{"a": {GitHub: "o/r", Branch: "topic", PR: 42, PRState: "OPEN"}}

	for range 2 {
		if looked := ew.lookUpPRs(cur, nil); len(looked) != 0 || cur["a"].PR != 42 {
			t.Fatalf("failed lookup counted as fresh or forgot the PR: %v, %+v", looked, cur)
		}
	}

	// A new branch and a deploy would normally force another lookup.
	if got := ew.prs.look([]prKey{{"o/r", "new"}}, map[string]bool{"o/r": true}); got[prKey{"o/r", "new"}].err == nil {
		t.Fatal("missing rate limit on another branch")
	}
	if n := calls(); n != 1 {
		t.Fatalf("got %d gh calls after rate limit, want one", n)
	}
}

// stubPRs lets tests of events and auto gc answer per repo.
func stubPRs(t *testing.T, f func(string, []string) (map[string]ghPR, error)) {
	t.Helper()
	old := lookupPRs
	t.Cleanup(func() { lookupPRs = old })
	lookupPRs = func(keys []prKey, sidebar bool) (map[prKey]ghPR, error) {
		branches := map[string][]string{}
		for _, k := range keys {
			branches[k.slug] = append(branches[k.slug], k.branch)
		}
		found := map[prKey]ghPR{}
		for slug, bs := range branches {
			prs, err := f(slug, bs)
			if err != nil {
				return nil, err
			}
			for b, pr := range prs {
				found[prKey{slug, b}] = pr
			}
		}
		return found, nil
	}
}

func TestPRPollPartial(t *testing.T) {
	keys := []prKey{{"o/a", "topic"}, {"o/b", "topic"}, {"o/c", "topic"}, {"o/d", "topic"}}
	data := []byte(`{"data":{
		"b0":{"pullRequests":{"nodes":[{"number":10,"url":"https://github.com/o/a/pull/10","state":"OPEN","headRefOid":"abc","reviewDecision":"APPROVED","author":{"login":"renovate","__typename":"Bot"}}]}},
		"b1":{"pullRequests":{"nodes":[{"number":11,"state":"MERGED","url":"https://github.com/o/b/pull/11"}]}},
		"b2":{"pullRequests":{"nodes":[]}}
	},"errors":[{"path":["b1","pullRequests","nodes",0,"author"],"message":"denied"}]}`)

	found, err := decodePRs(keys, false, data, errors.New("exit status 1"))
	if err == nil || len(found) != 2 {
		t.Fatalf("partial reply: %v, %v", found, err)
	}
	if pr := found[keys[0]].summary(); pr == nil || pr.Number != 10 || !pr.Author.IsBot || pr.HeadOid != "abc" || pr.status() != "approved" {
		t.Fatalf("wrong summary: %+v", pr)
	}
	if pr, ok := found[keys[2]]; !ok || pr.summary() != nil {
		t.Error("lost the successful empty answer")
	}

	for _, bad := range []string{`{`, `{"data":{"b0":null}}`, `{"data":{"b0":{"pullRequests":{"nodes":[null]}}}}`, `{"data":{"b0":{"pullRequests":{"nodes":[]}}},"errors":[{"message":"denied"}]}`} {
		if got, _ := decodePRs(keys, false, []byte(bad), nil); len(got) > 0 {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestPRPollConcurrent(t *testing.T) {
	var keys []prKey
	for i := range 51 {
		keys = append(keys, prKey{"o/r", fmt.Sprint(i)})
	}
	keys = append(keys, keys[0])
	var calls atomic.Int32
	stubPRs(t, func(slug string, bs []string) (map[string]ghPR, error) {
		calls.Add(1)
		if len(bs) > 50 {
			t.Errorf("batch has %d branches", len(bs))
		}
		out := map[string]ghPR{}
		for _, b := range bs {
			out[b] = ghPR{}
		}
		return out, nil
	})

	var p prPoller
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if ans := p.look(keys, nil); len(ans) != 51 {
				t.Errorf("got %d answers", len(ans))
			}
		})
	}
	wg.Wait()
	if n := calls.Load(); n != 2 {
		t.Fatalf("got %d calls, want 2 for 51 distinct branches", n)
	}

	k := keys[0]
	p.cache[k] = prAnswer{at: time.Now().Add(-prLookEvery)}
	p.look(keys, nil)
	if n := calls.Load(); n != 3 {
		t.Fatalf("did not refresh the stale branch: %d calls", n)
	}
}

func TestPRPollShared(t *testing.T) {
	_, wt, run := worktreeConfigEnv(t)
	t.Setenv("GH_HOST", "")
	t.Setenv("GH_REPO", "")
	run(wt, "remote", "set-url", "origin", "git@github.com:o/r.git")
	stubViewer(t, "me", nil)
	calls := fakePollGH(t, `
case "$*" in
  *pullRequests* ) echo '{"data":{"b0":{"pullRequests":{"nodes":[{"number":7,"state":"OPEN","url":"https://github.com/o/r/pull/7","author":{"login":"me","__typename":"User"}}]}}}}' ;;
  *pullRequest* ) echo '{"data":{"repository":{"pullRequest":{"number":7,"state":"OPEN","headRefName":"you/feat","headRefOid":"new"}}}}' ;;
  *) exit 1 ;;
esac`)

	ew := newEventWatcher()
	cur := map[string]worktreeState{wt: {GitHub: "o/r", Branch: "you/feat"}}
	ew.lookUpPRs(cur, nil)
	a := &app{prs: ew.prs}
	if pr := a.watchPR(wt, "you/feat"); pr == nil || pr.Number != 7 || calls() != 1 {
		t.Fatalf("phone or loop did not use event lookup: %+v, calls %d", pr, calls())
	}

	wss := []mux.Workspace{{WorkspaceID: "w1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: wt, IsLinked: true}}}
	t.Cleanup(func() { delete(feedbackChecks, wt) })
	for range 2 {
		a.prFeedback(wss, func() *watchLook { return nil })
		feedbackRunning.Lock()
		c := feedbackChecks[wt]
		feedbackRunning.Unlock()
		if c == nil || c.pull == nil || c.pull.HeadRefOid != "new" || calls() != 2 {
			t.Fatalf("want one shared lookup and one fresh detail read, got %+v, calls %d", c, calls())
		}
	}

	t.Setenv("GH_REPO", "o/other")
	if pollKey(wt, "you/feat").slug != "" {
		t.Fatal("ignored GH_REPO")
	}
	t.Setenv("GH_REPO", "")
	run(wt, "remote", "add", "upstream", "git@github.com:upstream/r.git")
	if pollKey(wt, "you/feat").slug != "" {
		t.Fatal("guessed the base repo with multiple remotes")
	}
}

func TestHerdrPRBatch(t *testing.T) {
	primary, wt, run := worktreeConfigEnv(t)
	t.Setenv("GH_HOST", "")
	t.Setenv("GH_REPO", "")
	run(wt, "remote", "set-url", "origin", "https://github.com/o/r")
	list := fmt.Sprintf(`{"result":{"workspaces":[{"workspace_id":"w1","worktree":{"checkout_path":%q}},{"workspace_id":"w2","worktree":{"checkout_path":%q}}]}}`, primary, wt)
	calls := fakePollGH(t, `
case "$*" in
  *h0=main*h1=you/feat*defaultBranchRef*isCrossRepository*) ;;
  *) exit 1 ;;
esac
echo '{"data":{
  "b0":{"defaultBranchRef":{"name":"main"},"pullRequests":{"nodes":[
    {"state":"CLOSED","number":3,"url":"https://github.com/o/r/pull/3"}]}},
  "b1":{"defaultBranchRef":{"name":"main"},"pullRequests":{"nodes":[
    {"state":"MERGED","number":10,"url":"https://github.com/o/r/pull/10"},
    {"state":"OPEN","number":9,"url":"https://github.com/o/r/pull/9","isCrossRepository":true},
    {"state":"OPEN","number":8,"url":"https://github.com/o/r/pull/8","reviewDecision":"APPROVED"}]}}
}}'`)

	var out bytes.Buffer
	if err := herdrPRs(strings.NewReader(list), &out); err != nil {
		t.Fatal(err)
	}

	var got map[string]map[string]string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if line, ok := got[primary]["main"]; !ok || line != "" || got[wt]["you/feat"] != "OPEN APPROVED 8 https://github.com/o/r/pull/8" || calls() != 1 {
		t.Fatalf("sidebar got %v in %d calls", got, calls())
	}
}

// Run the installed script's sidebar path. An empty answer is a cache
// hit. A missing branch (or an older binary) still needs gh pr view.
func TestHerdrPRScript(t *testing.T) {
	for _, tool := range []string{"jq", "perl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not installed")
		}
	}
	primary, wt, _ := worktreeConfigEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", home)
	t.Setenv("REPORTS", filepath.Join(home, "reports"))
	t.Setenv("LIST", fmt.Sprintf(`{"result":{"workspaces":[{"workspace_id":"w1","worktree":{"checkout_path":%q}},{"workspace_id":"w2","worktree":{"checkout_path":%q}}]}}`, primary, wt))
	t.Setenv("BATCH", fmt.Sprintf(`{%q:{"main":""},%q:{"you/feat":"OPEN APPROVED 11 https://github.com/o/r/pull/11"}}`, primary, wt))
	write := func(name, body string) string {
		path := filepath.Join(home, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	t.Setenv("HERDR_BIN_PATH", write("herdr", `case "$2" in
		list) printf '%s\n' "$LIST" ;;
		report-metadata) echo "$*" >> "$REPORTS" ;;
	esac`))
	write("hagos", `[ "$1" = --herdr-prs ] && [ -n "$BATCH" ] || exit 1
	printf '%s\n' "$BATCH"`)
	t.Setenv("PATH", home+":"+os.Getenv("PATH"))
	calls := fakePollGH(t, "echo 'OPEN - 3 https://github.com/o/r/pull/3'")

	// The script normally puts Homebrew before PATH. Keep the fakes first.
	script := strings.Replace(string(hagos.HerdrPRStatusScript), "/opt/homebrew/bin:/usr/local/bin:", "", 1)
	run := func() {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "sh", "-s", "--", "sidebar")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil || len(out) > 0 {
			t.Fatalf("sidebar: %v %s", err, out)
		}
	}

	run()
	reports, _ := os.ReadFile(os.Getenv("REPORTS"))
	if calls() != 0 || !bytes.Contains(reports, []byte("pr_ok=✅ #11")) || !bytes.Contains(reports, []byte("report-metadata w1")) {
		t.Fatalf("batch: %d calls, reports %s", calls(), reports)
	}

	t.Setenv("BATCH", fmt.Sprintf(`{%q:{"main":""},%q:{"previous":""}}`, primary, wt))
	run()
	if calls() != 1 {
		t.Error("did not look up the changed branch alone")
	}

	t.Setenv("BATCH", "")
	run()
	if calls() != 3 {
		t.Error("did not fall back with an older Hagos")
	}
}
