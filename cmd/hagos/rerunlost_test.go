package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// lostGitHub is a gh that answers from files. A run that is started again
// gets its lost jobs started once the file paid is there.
type lostGitHub struct {
	t   *testing.T
	dir string
}

func newLostGitHub(t *testing.T) *lostGitHub {
	t.Helper()
	g := &lostGitHub{t: t, dir: t.TempDir()}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	stubViewer(t, "me", nil)

	bin := gitOnlyPath(t)
	gh := `#!/bin/sh
cd "` + g.dir + `" || exit 1
now=$(/bin/date -u +%Y-%m-%dT%H:%M:%SZ)
url=$2; [ "$2" = -X ] && url=$4
id=${url#*/actions/runs/}; id=${id%%/*}
answer() { if [ -f "$1" ]; then /bin/cat "$1"; else echo "gh: Not Found (HTTP 404) $1" >&2; exit 1; fi; }
case "$*" in
  *annotations*)
    echo '{"data":{"nodes":['
    for a in "$@"; do case "$a" in "ids[]=lost"*) echo '{"id":"'"${a#ids\[\]=}"'","steps":{"totalCount":0},"annotations":{"nodes":[{"message":"The job was not started because of money"}]}},' ;; esac; done
    echo 'null]}}' ;;
  *name=gone*) echo "gh: Could not resolve to a Repository with the name 'o/gone'." >&2; exit 1 ;;
  *graphql*) for a in "$@"; do case "$a" in name=*) answer "heads-${a#name=}" ;; esac; done ;;
  *head_sha=*) sha=${url#*head_sha=}; answer "runs-${sha%%&*}" ;;
  *"/rerun") [ -f "refuse-$id" ] && { /bin/cat "refuse-$id" >&2; exit 1; }
    echo "$id" >> log; echo > "again-$id" ;;
  *"/jobs?"*)
    if [ -f "stuck-$id" ] || [ ! -f "again-$id" ]; then answer "jobs-$id"
    elif [ -f paid ]; then echo '{"jobs":[{"node_id":"ok'"$id"'","name":"test","status":"in_progress","run_attempt":2,"started_at":"'"$now"'","steps":[{}]}]}'
    else echo '{"jobs":[{"node_id":"lost'"$id"'","name":"test","status":"completed","conclusion":"failure","run_attempt":2,"started_at":"'"$now"'","steps":[]}]}'
    fi ;;
  *"/actions/workflows/"*) w=${url#*/workflows/}; e=${url#*event=}; f="workflow-${w%%/*}-${e%%&*}"
    if [ -f "$f" ]; then /bin/cat "$f"; else echo '{"workflow_runs":[]}'; fi ;;
  *"/pulls?"*"%3Apr-"*) echo '[{"number":1}]' ;;
  *"/pulls?"*) echo '[]' ;;
  *) echo "gh: what is $*" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	push := func(branch string) string {
		return `{"workflow_runs":[{"event":"push","head_branch":"main"},{"event":"push","head_branch":"` + branch + `"}]}`
	}
	g.write("workflow-1-pull_request", `{"workflow_runs":[{"event":"pull_request","head_branch":"pr-1"}]}`) // CI
	g.write("workflow-2-push", push("main"))
	g.write("workflow-4-push", push("v1.0.0")) // main and tags
	g.write("workflow-5-push", push("pr-1"))   // CI on every push
	return g
}

func (g *lostGitHub) write(name, text string) {
	g.t.Helper()
	if err := os.WriteFile(filepath.Join(g.dir, name), []byte(text), 0o644); err != nil {
		g.t.Fatal(err)
	}
}

// repo has main at main-<name>, and open PRs with branch and commit pr-<n>: "7 me", "8 renovate Bot".
func (g *lostGitHub) repo(name string, prs ...string) {
	var nodes []string
	for _, pr := range prs {
		var n int
		var login, typ string
		fmt.Sscan(pr, &n, &login, &typ)
		nodes = append(nodes, fmt.Sprintf(`{"number":%d,"headRefName":"pr-%d","headRefOid":"pr-%d","author":{"login":%q,"__typename":%q}}`, n, n, n, login, typ))
	}
	g.write("heads-"+name, `{"data":{"repository":{"defaultBranchRef":{"name":"main","target":{"oid":"main-`+name+`"}},"pullRequests":{"nodes":[`+strings.Join(nodes, ",")+`]}}}}`)
}

type fakeRun struct {
	id       int
	workflow int
	name     string
	jobs     string // node_id:name:conclusion:steps, by comma
	attempt  int
	result   string
}

func (g *lostGitHub) runs(sha, event, branch string, runs ...fakeRun) {
	var list []string
	for _, r := range runs {
		list = append(list, fmt.Sprintf(`{"id":%d,"name":%q,"path":".github/workflows/x.yml","event":%q,"head_branch":%q,"conclusion":%q,"run_attempt":%d,"workflow_id":%d}`,
			r.id, r.name, event, branch, config.FirstNonEmpty(r.result, "failure"), max(r.attempt, 1), r.workflow))
		var jobs []string
		for spec := range strings.SplitSeq(r.jobs, ",") {
			f := strings.Split(spec, ":")
			steps := "[]"
			if f[3] != "0" {
				steps = "[{}]"
			}
			jobs = append(jobs, fmt.Sprintf(`{"node_id":%q,"name":%q,"status":"completed","conclusion":%q,"run_attempt":%d,"started_at":"2026-01-01T00:00:00Z","steps":%s}`, f[0], f[1], f[2], max(r.attempt, 1), steps))
		}
		g.write(fmt.Sprintf("jobs-%d", r.id), `{"jobs":[`+strings.Join(jobs, ",")+`]}`)
	}
	g.write("runs-"+sha, `{"workflow_runs":[`+strings.Join(list, ",")+`]}`)
}

// reran are the runs that were started again, in order.
func (g *lostGitHub) reran() string {
	data, _ := os.ReadFile(filepath.Join(g.dir, "log"))
	return strings.Join(strings.Fields(string(data)), " ")
}

const lostJob = "lost1:test:failure:0"

func stoppedAccount(ago time.Duration, repos ...string) jobAccount {
	return jobAccount{Told: "The job was not started because of money", NotStarted: time.Now().Add(-ago), Lost: true, Repos: repos}
}

func allOn(repos ...string) map[string]bool {
	on := map[string]bool{}
	for _, r := range repos {
		on[r] = true
	}
	return on
}

// The whole way: a try while the account is stopped, then main in each repo
// and the open PRs, one at a time, and one notice at the end.
func TestRerunLost(t *testing.T) {
	g := newLostGitHub(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	for _, name := range []string{"a", "b", "off"} {
		dir := filepath.Join(home, "dev", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		gitOut(t, dir, "init", "-q")
		origin := name
		if name == "b" {
			origin = "old-name" // renamed on GitHub: found by its folder
		}
		gitOut(t, dir, "remote", "add", "origin", "git@github.com:O/"+origin+".git")
		if err := os.WriteFile(filepath.Join(dir, ".hagos.toml"), fmt.Appendf(nil, "autonomy = \"pr\"\nauto_fix_checks = %v\n", name != "off"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	g.repo("a", "7 me User", "8 renovate Bot", "9 colleague User")
	g.repo("b")
	g.repo("off")
	g.runs("main-a", "push", "main", fakeRun{id: 11, workflow: 1, name: "CI", jobs: lostJob}, fakeRun{id: 12, workflow: 3, name: "Publish", jobs: lostJob})
	g.runs("main-b", "push", "main", fakeRun{id: 21, workflow: 1, name: "CI", jobs: lostJob})
	g.runs("main-off", "push", "main", fakeRun{id: 31, workflow: 1, name: "CI", jobs: lostJob})
	g.runs("pr-7", "pull_request", "pr-7", fakeRun{id: 17, workflow: 1, name: "CI", jobs: lostJob})
	g.runs("pr-8", "pull_request", "pr-8", fakeRun{id: 18, workflow: 1, name: "CI", jobs: "real:test:failure:4"})
	g.runs("pr-9", "pull_request", "pr-9", fakeRun{id: 19, workflow: 1, name: "CI", jobs: lostJob})

	a := &app{cfg: config.Config{ReposDirs: []string{filepath.Join(home, "dev")}}}
	save := func(j jobAccount) {
		t.Helper()
		j.Paths = map[string]string{"O/b": filepath.Join(home, "dev", "b"), "O/a": filepath.Join(home, "moved")}
		if err := saveJobAccounts(map[string]jobAccount{"O": j}); err != nil {
			t.Fatal(err)
		}
	}
	load := func() jobAccount {
		t.Helper()
		all, err := loadJobAccounts()
		if err != nil {
			t.Fatal(err)
		}
		return all["O"]
	}
	tick := func() string { return captureStdout(t, a.rerunLost) }

	// A job that did not start just now says enough.
	save(stoppedAccount(10*time.Minute, "O/a", "O/b", "O/off"))
	if out := tick(); out != "" || g.reran() != "" {
		t.Fatalf("tried too early: %q, %s", g.reran(), out)
	}

	// The try is not started either: nothing is told, and it waits.
	save(stoppedAccount(2*time.Hour, "O/a", "O/b", "O/off"))
	out := tick() + tick() + tick()
	if j := load(); out != "" || g.reran() != "11" || j.Try != nil || !j.stopped() || time.Until(j.Next) < 50*time.Minute {
		t.Fatalf("after a try in vain: reran %q, %+v\n%s", g.reran(), j, out)
	}

	// Paid. The next try starts, and the rest follow.
	g.write("paid", "")
	if err := os.Remove(filepath.Join(g.dir, "again-11")); err != nil {
		t.Fatal(err)
	}
	j := load()
	j.Next = time.Now().Add(-time.Second)
	j.NotStarted = time.Now().Add(-2 * time.Hour)
	save(j)
	started := func(sha, event, branch string, id int) {
		g.runs(sha, event, branch, fakeRun{id: id, workflow: 1, name: "CI", jobs: "ok:test:success:4", attempt: 2, result: "success"})
	}
	out = tick() + tick()
	g.runs("main-a", "push", "main", fakeRun{id: 11, workflow: 1, name: "CI", jobs: "ok:test:success:4", attempt: 2, result: "success"}, fakeRun{id: 12, workflow: 3, name: "Publish", jobs: lostJob})
	out += tick() + tick()
	started("main-b", "push", "main", 21)
	out += tick() + tick()
	started("pr-7", "pull_request", "pr-7", 17)
	if out != "" {
		t.Errorf("told before the end:\n%s", out)
	}
	out = tick()
	if got := g.reran(); got != "11 11 21 17" {
		t.Errorf("ran again: %q", got)
	}
	for _, want := range []string{"GitHub starts jobs for O again", "on the default branch in 2 repos and on 1 open PR.", "Publish in O/a", "O/off (auto_fix_checks and auto_merge are off"} {
		if !strings.Contains(out, want) {
			t.Errorf("the notice lacks %q:\n%s", want, out)
		}
	}
	if j := load(); j.Lost || j.Reran != nil || j.Skip != nil || j.stopped() {
		t.Errorf("something stays: %+v", j)
	}
	if out := tick(); out != "" {
		t.Errorf("told twice: %s", out)
	}
}

// Which lost run is taken, and which are only named.
func TestNextLost(t *testing.T) {
	for _, c := range []struct {
		name    string
		run     fakeRun
		event   string // default push
		branch  string // default main
		started bool   // the account's jobs start again
		want    bool
		left    string
	}{
		{name: "lost", run: fakeRun{workflow: 1, name: "CI", jobs: lostJob}, want: true},
		{name: "a real failure", run: fakeRun{workflow: 1, name: "CI", jobs: "x:test:failure:3"}},
		{name: "no text from GitHub", run: fakeRun{workflow: 1, name: "CI", jobs: "x:test:failure:0"}},
		{name: "still runs", run: fakeRun{workflow: 1, name: "CI", jobs: lostJob, result: "null"}},
		{name: "a release by name", run: fakeRun{workflow: 1, name: "Release", jobs: lostJob}, started: true, left: "Release in o/a"},
		{name: "a release by its job", run: fakeRun{workflow: 1, name: "CI", jobs: lostJob + ",y:deploy / prod:skipped:0"}, started: true, left: "CI in o/a"},
		{name: "only runs on main", run: fakeRun{workflow: 2, name: "Ship it", jobs: lostJob}, started: true, left: "Ship it in o/a"},
		{name: "runs on main and tags", run: fakeRun{workflow: 4, name: "Docker", jobs: lostJob}, started: true, left: "Docker in o/a"},
		{name: "CI on every push", run: fakeRun{workflow: 5, name: "CI", jobs: lostJob}, want: true},
		{name: "of a tag", run: fakeRun{workflow: 1, name: "Docker", jobs: lostJob}, event: "push", branch: "v1.0.0", started: true, left: "Docker on v1.0.0 in o/a"},
		{name: "of a merged branch", run: fakeRun{workflow: 1, name: "CI", jobs: lostJob}, event: "push", branch: "pr-3", started: true},
		{name: "of a schedule", run: fakeRun{workflow: 1, name: "Nightly", jobs: lostJob}, event: "schedule", started: true, left: "Nightly in o/a"},
		{name: "of a comment", run: fakeRun{workflow: 1, name: "Bot", jobs: lostJob}, event: "issue_comment", started: true},
		{name: "own machine, stopped", run: fakeRun{workflow: 1, name: "CI", jobs: lostJob + ",m:mac:cancelled:6"}},
		{name: "own machine, started", run: fakeRun{workflow: 1, name: "CI", jobs: lostJob + ",m:mac:cancelled:6"}, started: true, want: true},
		{name: "tried often, stopped", run: fakeRun{workflow: 1, name: "CI", jobs: lostJob, attempt: rerunMost}},
		{name: "tried often, started", run: fakeRun{workflow: 1, name: "CI", jobs: lostJob, attempt: rerunMost}, started: true, want: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newLostGitHub(t)
			c.run.id = 11
			g.repo("a")
			g.runs("main-a", config.FirstNonEmpty(c.event, "push"), config.FirstNonEmpty(c.branch, "main"), c.run)
			j := stoppedAccount(2*time.Hour, "o/a")
			if c.started {
				j.didStart(time.Now())
			}

			next, left, err := j.nextLost(allOn("o/a"))
			if err != nil {
				t.Fatal(err)
			}
			if (next != nil) != c.want || strings.Join(left, ", ") != c.left {
				t.Errorf("next = %v, left = %q", next, left)
			}
		})
	}
}

// One repo that gives no answer does not hold up the others, but the end is
// not told before it has answered. A repo that is gone counts as done.
func TestRerunLostErrors(t *testing.T) {
	g := newLostGitHub(t)
	g.repo("b")
	g.runs("main-b", "push", "main", fakeRun{id: 21, workflow: 1, name: "CI", jobs: lostJob})
	now := time.Now()
	j := stoppedAccount(2*time.Hour, "o/a", "o/b")
	j.didStart(now)
	on := allOn("o/a", "o/b")

	if _, err := j.step(on, now); err == nil || g.reran() != "21" || j.Try == nil {
		t.Fatalf("err %v, reran %q, %+v", err, g.reran(), j)
	}
	g.write("paid", "")
	if _, err := j.step(on, now); err != nil || j.Try != nil || len(j.Reran) != 1 {
		t.Fatalf("err %v, %+v", err, j)
	}
	g.runs("main-b", "push", "main", fakeRun{id: 21, workflow: 1, name: "CI", jobs: "ok:test:success:4", result: "success"})
	if news, err := j.step(on, now); err == nil || news.over != "" || !j.Lost || j.due(now) || !j.due(now.Add(rerunAfterError)) {
		t.Fatalf("err %v, news %+v, %+v", err, news, j)
	}

	// A repo that is gone does not hold up the end.
	gone := stoppedAccount(2*time.Hour, "o/gone")
	gone.didStart(now)
	if news, err := gone.step(allOn("o/gone"), now); err != nil || news.over != "Ran nothing again. Not run again: o/gone (gh cannot see it)." {
		t.Errorf("err %v, news %+v", err, news)
	}

	// GitHub refuses the run: it is named, and not tried again.
	g.repo("a")
	g.runs("main-a", "push", "main", fakeRun{id: 11, workflow: 1, name: "CI", jobs: lostJob})
	g.write("refuse-11", "gh: Unable to retry this workflow run because it was created over a month ago (HTTP 403)\n")
	if _, err := j.step(on, now); err == nil || !strings.Contains(err.Error(), "over a month ago") {
		t.Fatalf("err %v", err)
	}
	news, err := j.step(on, now)
	if err != nil || !strings.Contains(news.over, "in 1 repo.") || !strings.Contains(news.over, "Not run again: CI in o/a.") {
		t.Errorf("err %v, news %+v", err, news)
	}

	// A rate limit is no refusal.
	g.write("refuse-11", "gh: You have exceeded a secondary rate limit (HTTP 403)\n")
	j.Lost = true
	if _, err := j.step(on, now); err == nil || len(j.Skip) != 0 || j.due(now) {
		t.Errorf("err %v, %+v", err, j)
	}
}

// While the runs go again the limit is reached again: it stops, and you hear
// it. A run that never starts a job is left alone after an hour.
func TestRerunLostStopsAgain(t *testing.T) {
	g := newLostGitHub(t)
	g.repo("a")
	g.runs("main-a", "push", "main", fakeRun{id: 11, workflow: 1, name: "CI", jobs: lostJob})
	now := time.Now()
	on := allOn("o/a")

	j := stoppedAccount(2*time.Hour, "o/a")
	j.didStart(now.Add(-time.Hour))
	if _, err := j.step(on, now); err != nil {
		t.Fatal(err)
	}
	news, err := j.step(on, now)
	if err != nil || !strings.Contains(news.stopped, "because of money") || !j.stopped() || j.due(now) {
		t.Errorf("err %v, news %+v, %+v", err, news, j)
	}

	// GitHub still gives the jobs from before the rerun: those say nothing.
	g.write("stuck-11", "")
	j = stoppedAccount(2*time.Hour, "o/a")
	if _, err := j.step(on, now); err != nil || j.Try == nil {
		t.Fatalf("err %v, %+v", err, j)
	}
	if _, err := j.step(on, now.Add(time.Minute)); err != nil || j.Try == nil {
		t.Errorf("took the jobs from before: %v, %+v", err, j)
	}
	if _, err := j.step(on, now.Add(2*rerunWait)); err == nil || j.Try != nil || j.Skip[11] != "CI in o/a" {
		t.Errorf("err %v, %+v", err, j)
	}
}

// A push to a PR cancels the rerun of its old commit. The next run goes on at
// once, and the cancelled one is not named. A tag on the PR's commit is no
// check of the PR.
func TestRerunLostCancelled(t *testing.T) {
	g := newLostGitHub(t)
	g.repo("a", "7 me User", "8 me User")
	g.runs("main-a", "push", "main")
	g.runs("pr-7", "pull_request", "pr-7", fakeRun{id: 17, workflow: 1, name: "CI", jobs: "lost1:test:failure:0,lost2:lint:failure:0"})
	g.runs("pr-8", "push", "v1.0.0", fakeRun{id: 18, workflow: 1, name: "CI", jobs: lostJob})
	now := time.Now()
	on := allOn("o/a")
	j := stoppedAccount(2*time.Hour, "o/a")
	j.didStart(now)

	if _, err := j.step(on, now); err != nil || j.Try == nil || j.Try.PR != 7 {
		t.Fatalf("err %v, %+v", err, j)
	}

	// Only one of the two is cancelled: why the other failed can still come.
	g.write("stuck-17", "")
	g.runs("pr-7", "pull_request", "pr-7", fakeRun{id: 17, workflow: 1, name: "CI", jobs: "x:test:failure:0,y:lint:cancelled:0", attempt: 2, result: "cancelled"})
	if _, err := j.step(on, now); err != nil || j.Try == nil {
		t.Fatalf("did not wait: %v, %+v", err, j)
	}

	g.runs("pr-7", "pull_request", "pr-7", fakeRun{id: 17, workflow: 1, name: "CI", jobs: "x:test:cancelled:0,y:lint:cancelled:0", attempt: 2, result: "cancelled"})
	if _, err := j.step(on, now); err != nil || j.Try != nil || !j.due(now) || len(j.Skip) != 0 {
		t.Fatalf("holds up the others: %v, %+v", err, j)
	}
	if news, err := j.step(on, now); err != nil || news.over != "Ran nothing again." || g.reran() != "17" {
		t.Errorf("err %v, news %+v, reran %s", err, news, g.reran())
	}
}

// In a matrix one job is not started and the others are cancelled. The next
// time that can be another job: it still waits an hour, also when GitHub says
// why a moment later.
func TestRerunLostMatrix(t *testing.T) {
	g := newLostGitHub(t)
	g.repo("a")
	g.runs("main-a", "push", "main", fakeRun{id: 11, workflow: 1, name: "CI", jobs: "lost1:a:failure:0,x:b:cancelled:0"})
	g.write("stuck-11", "")
	now := time.Now()
	on := allOn("o/a")
	j := stoppedAccount(2*time.Hour, "o/a")

	if _, err := j.step(on, now); err != nil || j.Try == nil {
		t.Fatalf("err %v, %+v", err, j)
	}

	g.runs("main-a", "push", "main", fakeRun{id: 11, workflow: 1, name: "CI", jobs: "x:a:cancelled:0,y:b:failure:0", attempt: 2})
	if _, err := j.step(on, now); err != nil || j.Try == nil {
		t.Fatalf("did not wait for the reason: %v, %+v", err, j)
	}

	g.runs("main-a", "push", "main", fakeRun{id: 11, workflow: 1, name: "CI", jobs: "x:a:cancelled:0,lost2:b:failure:0", attempt: 2})
	if _, err := j.step(on, now); err != nil || j.Try != nil || j.Next.Sub(now) != rerunEvery {
		t.Errorf("does not wait an hour: %v, %+v", err, j)
	}
}
