package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

const billing = "The job was not started because recent account payments have failed or your spending limit needs to be increased. Please check the 'Billing & plans' section in your settings"

// jobCheck is a done job of GitHub Actions, started ago.
func jobCheck(id, name, conclusion string, ago time.Duration) ghCheck {
	c := ghCheck{ID: id, Name: name, Status: "COMPLETED", Conclusion: conclusion, StartedAt: time.Now().Add(-ago).Truncate(time.Second)}
	c.Suite.App.Slug = actionsApp
	return c
}

func withChecks(pull *ghPullFeedback, state string, checks ...ghCheck) *ghPullFeedback {
	pull.Commits.Nodes = make([]checkCommit, 1)
	pull.Commits.Nodes[0].Commit.Rollup.State = state
	pull.Commits.Nodes[0].Commit.Rollup.Contexts.Nodes = checks
	return pull
}

func unstarted(id, name string, ago time.Duration) ghCheck {
	c := jobCheck(id, name, "FAILURE", ago)
	c.notStarted = billing
	return c
}

// Only a failed job of GitHub Actions with no steps and GitHub's own text was
// not started. GitHub is asked once for each job.
func TestMarkNotStarted(t *testing.T) {
	clear(jobLooks.seen)
	t.Cleanup(func() { clear(jobLooks.seen) })
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	log := filepath.Join(bin, "log")
	gh := `#!/bin/sh
printf '%s\n' "$*" >> "` + log + `"
echo '{"data":{"nodes":[
 {"id":"billing","steps":{"totalCount":0},"annotations":{"nodes":[{"message":"` + strings.ReplaceAll(billing, "'", "’") + `"}]}},
 {"id":"ran","steps":{"totalCount":4},"annotations":{"nodes":[{"message":"The job was not started, says a test"}]}},
 {"id":"other","steps":{"totalCount":0},"annotations":{"nodes":[{"message":"No runner matched"}]}},
 null
]}}'
`
	write := func(script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	bot := jobCheck("bot", "bot", "FAILURE", 0)
	bot.Suite.App.Slug = "reviewplease"
	pull := func() *ghPullFeedback {
		return withChecks(cleanPull("abc"), "FAILURE",
			jobCheck("billing", "test", "FAILURE", 0), jobCheck("ran", "lint", "FAILURE", 0), jobCheck("other", "e2e", "FAILURE", 0),
			jobCheck("gone", "old", "FAILURE", 0), jobCheck("green", "docs", "SUCCESS", 0), bot)
	}

	write("#!/bin/sh\necho 'HTTP 502: Bad Gateway' >&2; exit 1\n")
	if err := markNotStarted("", pull()); err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("a failed lookup gives no error: %v", err)
	}

	write("#!/bin/sh\necho '{\"data\":null,\"errors\":[{\"type\":\"RATE_LIMITED\"}]}'; echo 'gh: API rate limit exceeded' >&2; exit 1\n")
	if err := markNotStarted("", pull()); err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Fatalf("no answer gives no error: %v", err)
	}

	// Some answers and an error: those jobs just count as failed.
	write("#!/bin/sh\necho '{\"data\":{\"nodes\":[null,null,null,null]},\"errors\":[{\"type\":\"FORBIDDEN\"}]}'; echo 'gh: Resource not accessible' >&2; exit 1\n")
	p := pull()
	if err := markNotStarted("", p); err != nil || len(p.notStarted()) != 0 {
		t.Fatalf("not allowed to look: %v, %v", err, p.notStarted())
	}
	clear(jobLooks.seen)

	write(gh)
	for range 2 {
		p := pull()
		if err := markNotStarted("", p); err != nil {
			t.Fatal(err)
		}
		if got := checkNames(p.notStarted()); got != "test" {
			t.Errorf("not started: %q, want test", got)
		}
		failed, pending := p.failedChecks()
		if got := checkNames(failed); pending || got != "lint, e2e, old and 1 more" {
			t.Errorf("failed: %q, pending %v", got, pending)
		}
		if p.onlyNotStarted() {
			t.Error("lint failed too")
		}
	}
	calls, _ := os.ReadFile(log)
	if n := strings.Count(string(calls), "ids[]=billing"); n != 1 {
		t.Errorf("asked %d times for one job:\n%s", n, calls)
	}
	if strings.Contains(string(calls), "ids[]=green") || strings.Contains(string(calls), "ids[]=bot") {
		t.Errorf("asked for a check that cannot be one:\n%s", calls)
	}
}

// You are told once for an account, and again when it stops after its jobs
// have started in between.
func TestTellNotStarted(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	a := &app{}
	look := func(slug string, checks ...ghCheck) string {
		t.Helper()
		return captureStdout(t, func() {
			if err := a.tellNotStarted("https://github.com/"+slug+"/pull/1", withChecks(cleanPull("abc"), "", checks...), "/dev/"+slug, "feat"); err != nil {
				t.Error(err)
			}
		})
	}
	none := func() bool {
		_, err := os.Stat(jobsFile())
		return errors.Is(err, fs.ErrNotExist)
	}

	if out := look("o/public", jobCheck("1", "test", "SUCCESS", time.Hour)); out != "" || !none() {
		t.Errorf("wrote or told something of an account that works: %s", out)
	}
	if out := look("o/old", unstarted("2", "test", 2*jobsKeep)); out != "" || !none() {
		t.Errorf("told of an old PR: %s", out)
	}

	first := unstarted("3", "test", 50*time.Minute)
	if out := look("o/a", first, jobCheck("4", "own runner", "SUCCESS", 49*time.Minute)); !strings.Contains(out, "GitHub does not start the checks of o") || !strings.Contains(out, "payments have failed") {
		t.Errorf("not told, or not why: %q", out)
	}
	if why, _ := jobsStopped("o/a"); why != billing {
		t.Errorf("doctor does not know: %q", why)
	}
	if all, err := loadJobAccounts(); err != nil || all["o"].Paths["o/a"] != "/dev/o/a" || !all["o"].Lost {
		t.Errorf("the folder or the lost runs are not kept: %v, %+v", err, all["o"])
	}
	for _, out := range []string{
		look("o/a", first),
		look("o/a", unstarted("5", "test", 45*time.Minute)),
		look("o/b", unstarted("6", "test", 40*time.Minute)),
		look("o/public", jobCheck("7", "test", "SUCCESS", 30*time.Minute)),
		look("o/b", unstarted("8", "test", 29*time.Minute)),
	} {
		if out != "" {
			t.Errorf("told again: %s", out)
		}
	}
	if out := look("p/a", unstarted("9", "test", 40*time.Minute)); !strings.Contains(out, "checks of p") {
		t.Errorf("not told of another account: %q", out)
	}

	// Paid: jobs start in one of the private repos. An old PR changes nothing.
	look("o/a", jobCheck("10", "test", "FAILURE", 20*time.Minute))
	if why, _ := jobsStopped("o/b"); why != "" {
		t.Errorf("still stopped: %q", why)
	}
	if all, _ := loadJobAccounts(); !all["o"].due(time.Now()) {
		t.Errorf("the lost runs do not go on: %+v", all["o"])
	}
	if out := look("o/a", first); out != "" {
		t.Errorf("told of a job from before: %s", out)
	}
	if out := look("o/b", unstarted("11", "test", 10*time.Minute)); !strings.Contains(out, "checks of o") {
		t.Errorf("not told when it stops again: %q", out)
	}

	// Two open PRs with different reasons: the newest job says why, once.
	other := unstarted("13", "test", 4*time.Minute)
	other.notStarted = "The job was not started because Actions is off"
	if out := look("o/b", other); !strings.Contains(out, "Actions is off") {
		t.Errorf("not told of another reason: %q", out)
	}
	same := first
	same.StartedAt = other.StartedAt
	for range 2 {
		if out := look("o/a", first) + look("o/b", other) + look("o/a", same); out != "" {
			t.Errorf("two PRs take turns: %s", out)
		}
	}
	mixed := unstarted("14", "old", 3*time.Minute)
	other.StartedAt = other.StartedAt.Add(2 * time.Minute)
	if out := look("o/b", other, mixed); out != "" {
		t.Errorf("an older job of the commit says why: %s", out)
	}

	// The file goes when all in it is old.
	if err := saveJobAccounts(map[string]jobAccount{"o": {Told: billing, NotStarted: time.Now().Add(-2 * jobsKeep), Repos: []string{"o/a"}}}); err != nil {
		t.Fatal(err)
	}
	if look("q/public", jobCheck("12", "test", "SUCCESS", 0)); !none() {
		t.Error("the file stays with only old accounts")
	}
}

// What counts as settled, with checks GitHub did not start and with
// merge_checks.
func TestOwnMergeRuleBlocks(t *testing.T) {
	bot := ghCheck{Name: "reviewplease", Status: "COMPLETED", Conclusion: "NEUTRAL"}
	stopped := unstarted("1", "test", 0)
	for _, c := range []struct {
		name    string
		state   string
		rollup  string
		checks  []ghCheck
		named   []string
		command string
		want    string // "" when it can merge
	}{
		{name: "not started", state: "UNSTABLE", rollup: "FAILURE", checks: []ghCheck{stopped, bot}, want: "GitHub did not start 1 check"},
		{name: "not started, only merge_checks", state: "UNSTABLE", rollup: "FAILURE", checks: []ghCheck{stopped, bot}, named: []string{"reviewplease"}, want: "GitHub did not start 1 check"},
		{name: "merge_command stands in", state: "UNSTABLE", rollup: "FAILURE", checks: []ghCheck{stopped, jobCheck("2", "mac", "CANCELLED", 0), jobCheck("3", "deploy", "SKIPPED", 0), bot}, named: []string{"reviewplease"}, command: "make check"},
		{name: "named check not started", state: "UNSTABLE", rollup: "FAILURE", checks: []ghCheck{stopped, bot}, named: []string{"test"}, command: "make check", want: "GitHub did not start 1 check"},
		{name: "another one failed", state: "UNSTABLE", rollup: "FAILURE", checks: []ghCheck{stopped, jobCheck("2", "lint", "FAILURE", 0)}, command: "make check", want: "1 check failed"},
		{name: "another one needs you", state: "UNSTABLE", rollup: "FAILURE", checks: []ghCheck{stopped, jobCheck("2", "lint", "ACTION_REQUIRED", 0)}, command: "make check", want: "PR checks failed"},
		{name: "GitHub's rules want it", state: "BLOCKED", rollup: "FAILURE", checks: []ghCheck{stopped}, command: "make check", want: "GitHub did not start 1 check"},
		{name: "GitHub still thinks", state: "UNKNOWN", rollup: "FAILURE", checks: []ghCheck{stopped}, command: "make check", want: "still checking"},
		{name: "conflicts", state: "DIRTY", rollup: "FAILURE", checks: []ghCheck{stopped}, command: "make check", want: "merge conflicts"},
		{name: "unstable without a reason", state: "UNSTABLE", command: "make check", want: "GitHub cannot merge it yet (unstable)"},

		{name: "named check is neutral", state: "CLEAN", rollup: "SUCCESS", checks: []ghCheck{bot}, named: []string{"reviewplease"}},
		{name: "named status", state: "CLEAN", rollup: "SUCCESS", checks: []ghCheck{{Context: "ci", State: "SUCCESS"}}, named: []string{"ci"}},
		{name: "named check skipped once, green once", state: "CLEAN", rollup: "SUCCESS", checks: []ghCheck{jobCheck("1", "e2e", "SKIPPED", 0), jobCheck("2", "e2e", "SUCCESS", 0)}, named: []string{"e2e"}},
		{name: "named check skipped", state: "CLEAN", rollup: "SUCCESS", checks: []ghCheck{jobCheck("1", "e2e", "SKIPPED", 0)}, named: []string{"e2e"}, want: "the check e2e was skipped or cancelled"},
		{name: "named check missing", state: "CLEAN", rollup: "SUCCESS", checks: []ghCheck{bot}, named: []string{"reviewplease", "test"}, want: "the check test is not there yet"},
		{name: "no checks at all", state: "CLEAN", named: []string{"test"}, want: "the check test is not there yet"},
		{name: "named check runs", state: "CLEAN", rollup: "PENDING", checks: []ghCheck{{Name: "test", Status: "IN_PROGRESS"}}, named: []string{"test"}, want: "checks are still running"},
	} {
		t.Run(c.name, func(t *testing.T) {
			pull := withChecks(cleanPull("abc"), c.rollup, c.checks...)
			pull.MergeStateStatus = c.state
			f := mergeFacts{pull: pull, head: "abc", checks: c.named, command: c.command}
			if got := f.blocker(); (c.want == "") != (got.reason == "") || !strings.Contains(got.reason, c.want) {
				t.Errorf("blocker = %+v, want %q", got, c.want)
			}
		})
	}
}

// The phone's Merge button wants green checks on GitHub, and says why there
// are none.
func TestButtonSaysNotStarted(t *testing.T) {
	pull := withChecks(cleanPull("abc"), "FAILURE", unstarted("1", "test", 0))
	pull.MergeStateStatus = "UNSTABLE"
	blocks := mergeFacts{pull: pull, head: "abc", needChecks: true}.blockers()
	if len(blocks) != 1 || blocks[0].reason != "GitHub did not start 1 check" || blocks[0].detail != "test" || !strings.Contains(blocks[0].next, "payments have failed") {
		t.Errorf("blocks = %+v", blocks)
	}
}

// A whole watch round: the agent is not woken for jobs GitHub did not start,
// and you hear of it once, also on a machine that shows no notifications.
func TestWatchNotStarted(t *testing.T) {
	before := hasNotices
	t.Cleanup(func() { hasNotices = before })
	for _, has := range []bool{true, false} {
		t.Run(fmt.Sprint("notifications ", has), func(t *testing.T) {
			hasNotices = has
			testWatchNotStarted(t)
		})
	}
}

// Where a notice can't be shown, it is printed once: by who sends it, or else
// by notify.
func TestNotifyPrints(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	before := hasNotices
	t.Cleanup(func() { hasNotices = before })
	if err := os.MkdirAll(filepath.Join(pagesDir("digest"), "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	page := func() {
		if err := pluginNotify("digest", pluginNotice{Title: "the title", Body: "the body", Page: "a/"}); err != nil {
			t.Error(err)
		}
	}
	for _, tc := range []struct {
		name         string
		send         func()
		shown, print int // lines on a machine that shows notices, and on one that does not
	}{
		{"notify", func() { notify("the title", "the body", "", "") }, 0, 1},
		{"a plugin's page", page, 0, 1},
		{"main is red", func() { newMainWatch(nil, nil).tell("the title", "the body", "https://x") }, 1, 1},
		{"tell", func() { (&app{}).tell("the title", "the body", "", "") }, 1, 1},
	} {
		for has, want := range map[bool]int{true: tc.shown, false: tc.print} {
			hasNotices = has
			out := captureStdout(t, tc.send)
			if n := strings.Count(out, "the title"); n != want || n > 0 && !strings.Contains(out, "the body") {
				t.Errorf("%s, notifications %v: printed %d times, want %d: %q", tc.name, has, n, want, out)
			}
		}
	}
}

func testWatchNotStarted(t *testing.T) {
	clear(jobLooks.seen)
	t.Cleanup(func() { clear(jobLooks.seen) })
	_, wt, _ := worktreeConfigEnv(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	bin := gitOnlyPath(t)
	gh := `#!/bin/sh
head=$(git rev-parse HEAD)
case "$*" in
  "pr list"*) echo '[{"url":"https://github.com/o/r/pull/7","state":"OPEN","headRefOid":"'"$head"'","author":{"login":"me"}}]' ;;
  *annotations*) echo '{"data":{"nodes":[{"id":"job1","steps":{"totalCount":0},"annotations":{"nodes":[{"message":"The job was not started because of money"}]}}]}}' ;;
  *statusCheckRollup*) echo '{"data":{"repository":{"pullRequest":{
    "state":"OPEN","headRefName":"you/feat","headRefOid":"'"$head"'","author":{"login":"me"},
    "commits":{"nodes":[{"commit":{"oid":"'"$head"'","statusCheckRollup":{"state":"FAILURE","contexts":{"nodes":[
      {"id":"job1","name":"test","status":"COMPLETED","conclusion":"FAILURE","startedAt":"` + time.Now().UTC().Format(time.RFC3339) + `","checkSuite":{"app":{"slug":"github-actions"}}}
    ]}}}}]}
  }}}}' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	stubViewer(t, "me", nil)
	writeSettings(t, wt, "auto_pr_feedback = false\nauto_fix_checks = true\n")
	h := newPromptMux("idle")
	a := &app{h: h}
	w := mux.Workspace{WorkspaceID: "w1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: wt, IsLinked: true}}
	t.Cleanup(func() { delete(feedbackChecks, wt) })

	out := captureStdout(t, func() {
		for range 2 {
			delete(feedbackChecks, wt)
			agents, _ := h.Agents()
			a.prFeedback([]mux.Workspace{w}, func() *watchLook { return &watchLook{at: time.Now(), agents: agents} })
			feedbackRunning.Lock() // wait for the watch's goroutine
			c := feedbackChecks[wt]
			feedbackRunning.Unlock()
			if c == nil || c.pull == nil {
				t.Error("the watch did not look at the PR")
			}
		}
	})
	// Only tell's own line: on Linux the notification is printed too.
	if n := strings.Count(out, "GitHub does not start the checks of o ("); n != 1 || !strings.Contains(out, "because of money") {
		t.Errorf("told %d times:\n%s", n, out)
	}
	if len(h.prompts) != 0 {
		t.Errorf("the agent got a job it cannot fix: %q", h.prompts)
	}
}

func TestDoctorMergeRule(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	gitOut(t, dir, "init", "-q")
	gitOut(t, dir, "remote", "add", "origin", "git@github.com:o/a.git")
	r := &git.Repo{Name: "a", Primary: dir}

	d := &doctorReport{}
	out := captureStdout(t, func() {
		d.checkMergeRule(r, config.Config{MergeChecks: []string{"bot"}, MergeCommand: "make check"})
		d.checkJobsStart(r)
	})
	if d.warns != 0 || !strings.Contains(out, "auto_merge waits for bot on GitHub (merge_checks) and make check on this machine (merge_command)") {
		t.Errorf("%d warnings:\n%s", d.warns, out)
	}

	now := time.Now()
	if err := saveJobAccounts(map[string]jobAccount{"o": {Told: billing, NotStarted: now, Repos: []string{"o/a"}}}); err != nil {
		t.Fatal(err)
	}
	out = captureStdout(t, func() { d.checkJobsStart(r) })
	if d.warns != 1 || !strings.Contains(out, "GitHub did not start the checks of o/a") || !strings.Contains(out, "payments have failed") {
		t.Errorf("%d warnings:\n%s", d.warns, out)
	}
}
