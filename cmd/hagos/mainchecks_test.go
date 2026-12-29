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
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
)

// history makes commits of main, newest first. Each is "325 test=red
// e2e=green": the PR (0: none), and its checks. The commit is c<PR>, or
// push<place> without a PR.
func history(specs ...string) string {
	var commits []string
	for i, spec := range specs {
		f := strings.Fields(spec)
		oid, prs := "c"+f[0], fmt.Sprintf(`{"number":%[1]s,"title":"PR %[1]s","url":"https://github.com/o/app/pull/%[1]s","state":"MERGED","baseRefName":"main","mergeCommit":{"oid":"c%[1]s"}}`, f[0])
		if f[0] == "0" {
			oid, prs = fmt.Sprintf("push%d", i), ""
		}

		var checks []string
		for _, c := range f[1:] {
			name, result, _ := strings.Cut(c, "=")
			status, conclusion, event, branch := "COMPLETED", "SUCCESS", "push", "main"
			switch result {
			case "red", "unstarted", "copied":
				conclusion = "FAILURE"
			case "cancelled":
				conclusion = "CANCELLED"
			case "runs":
				status, conclusion = "IN_PROGRESS", ""
			case "nightly":
				conclusion, event = "FAILURE", "schedule"
			case "tag":
				conclusion, branch = "FAILURE", "v1"
			}
			checks = append(checks, fmt.Sprintf(`{"id":"%s-%s-%s","name":%q,"status":%q,"conclusion":%q,"url":"https://github.com/o/app/runs/%s","checkSuite":{"app":{"slug":"github-actions"},"branch":{"name":%q},"workflowRun":{"event":%q,"workflow":{"name":"CI"}}}}`,
				result, oid, name, name, status, conclusion, oid, branch, event))
		}
		commits = append(commits, fmt.Sprintf(`{"oid":%q,"associatedPullRequests":{"nodes":[%s]},"statusCheckRollup":{"contexts":{"nodes":[%s]}}}`, oid, prs, strings.Join(checks, ",")))
	}

	// The parent of each is the next one.
	for i := range commits {
		if i+1 < len(commits) {
			next := strings.SplitN(commits[i+1], `"`, 5)[3]
			commits[i] = strings.Replace(commits[i], `,"associated`, `,"parents":{"nodes":[{"oid":"`+next+`"}]},"associated`, 1)
		}
	}
	return `{"data":{"repository":{"defaultBranchRef":{"name":"main","target":{"history":{"nodes":[` + strings.Join(commits, ",") + `]}}}}}}`
}

// mainTest is a repo o/app, a gh that gives its history, and what the watch
// said and started.
type mainTest struct {
	t       *testing.T
	w       *mainWatch
	primary string
	answer  string // the file with the history
	told    []string
	started [][]string
	fail    string // why a start fails
	now     time.Time
}

func newMainTest(t *testing.T, settings string) *mainTest {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	clear(jobLooks.seen)
	t.Cleanup(func() { clear(jobLooks.seen) })

	m := &mainTest{t: t, primary: filepath.Join(t.TempDir(), "app"), answer: filepath.Join(t.TempDir(), "history"), now: time.Now()}
	if err := os.MkdirAll(m.primary, 0o755); err != nil {
		t.Fatal(err)
	}
	m.settings(settings)

	bin := gitOnlyPath(t)
	gh := `#!/bin/sh
case "$*" in
  *annotations*)
    echo '{"data":{"nodes":['
    for a in "$@"; do case "$a" in
      "ids[]=unstarted"*) echo '{"id":"'"${a#ids\[\]=}"'","steps":{"totalCount":0},"annotations":{"nodes":[{"message":"The job was not started because of money"}]}},' ;;
      "ids[]=copied"*) echo '{"id":"'"${a#ids\[\]=}"'","steps":{"totalCount":0},"annotations":{"nodes":[]}},' ;;
      "ids[]="*) echo '{"id":"'"${a#ids\[\]=}"'","steps":{"totalCount":3},"annotations":{"nodes":[]}},' ;;
    esac; done
    echo 'null]}}' ;;
  *) [ -f "` + m.answer + `" ] || { echo "gh: HTTP 502" >&2; exit 1; }
    /bin/cat "` + m.answer + `" ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	m.w = &mainWatch{
		a:       &app{},
		paths:   map[string]string{"o/app": m.primary},
		pathsAt: m.now,
		start: func(_, _ string, args []string, failed func(string)) {
			m.started = append(m.started, args)
			if m.fail != "" {
				failed(m.fail)
			}
		},
		tell: func(title, body, _ string) { m.told = append(m.told, title+" | "+body) },
	}
	return m
}

func (m *mainTest) settings(text string) {
	m.t.Helper()
	if err := os.WriteFile(filepath.Join(m.primary, ".hagos.toml"), []byte(text), 0o644); err != nil {
		m.t.Fatal(err)
	}
}

// merge puts a merge in the table that says which repos to look at.
func (m *mainTest) merge() {
	m.t.Helper()
	w := worktreeState{GitHub: "o/app", PR: 1, PRCommit: "c1"}
	if err := keepMergedPRs([]worktreeState{w}, time.Now()); err != nil {
		m.t.Fatal(err)
	}
}

// look gives what you were told of when the history is this.
func (m *mainTest) look(specs ...string) string {
	m.t.Helper()
	if err := os.WriteFile(m.answer, []byte(history(specs...)), 0o644); err != nil {
		m.t.Fatal(err)
	}
	all, err := loadMainStates()
	if err != nil {
		m.t.Fatal(err)
	}

	m.told = nil
	if err := m.w.look("o/app", all, m.now); err != nil {
		m.t.Fatal(err)
	}
	return strings.Join(m.told, "\n")
}

// later moves the clock.
func (m *mainTest) later(d time.Duration) {
	m.now = m.now.Add(d)
	m.w.pathsAt = m.now
}

func (m *mainTest) kept() bool {
	_, err := os.Stat(mainStateFile())
	return !errors.Is(err, fs.ErrNotExist)
}

func TestMainBroke(t *testing.T) {
	const fixIt = `. To fix it: hagos --repo o/app --follow-up 325 'Fix the checks of main'`
	for _, tc := range []struct {
		name    string
		commits []string
		want    string
	}{
		{"green", []string{"2 test=green", "1 test=red"}, ""},
		{"the last merge", []string{"325 test=red", "324 test=green"}, "main in o/app is red since #325 | test fails"},
		{"some merges ago", []string{"328 test=red", "327 test=red", "325 test=red", "324 test=green"}, "main in o/app is red since #325 | test fails, first 2 commits ago"},
		{"two checks", []string{"325 test=red e2e=red", "324 test=green e2e=green"}, "main in o/app is red since #325 | test, e2e fail"},
		{"the newest still runs", []string{"326 test=runs", "325 test=red", "324 test=green"}, "main in o/app is red since #325 | test fails, first 1 commit ago"},
		{"cancelled in between", []string{"327 test=red", "326 test=cancelled", "325", "324 test=green"}, "main in o/app is red since one of #327, #326, #325 | test fails."},
		{"still runs in between", []string{"326 test=red", "325 test=runs", "324 test=green"}, ""},
		{"runs before that", []string{"325 test=red", "324 test=green", "323 test=runs"}, "main in o/app is red since #325 | test fails"},
		{"a push without a PR", []string{"0 test=red", "324 test=green"}, "main in o/app is red since commit push0 | test fails."},
		{"a push among them", []string{"326 test=red", "0", "324 test=green"}, "main in o/app is red since one of #326, 1 commit without a PR | test fails."},
		{"never green", []string{"325 test=red e2e=green", "324 test=red e2e=red"}, "main in o/app is red | test fails, and passed on none of the last commits, so Hagos cannot tell what broke it."},
		{"jobs not started", []string{"325 test=unstarted", "324 test=green"}, ""},
		{"a copy of a job not started", []string{"325 test=copied", "324 test=green"}, ""},
		{"a schedule and a tag", []string{"325 test=nightly release=tag", "324 test=green release=green"}, ""},
		{"nothing ran", []string{"325", "324"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newMainTest(t, "auto_merge = true\n")

			got := m.look(tc.commits...)

			want := tc.want
			if strings.Contains(want, "since #325") {
				want += strings.Replace(fixIt, "o/app", config.ShellQuote(git.OwnerName(m.primary)), 1)
			}
			if got != want {
				t.Errorf("told:\n%s\nwant:\n%s", got, want)
			}
			if m.kept() != (want != "") {
				t.Errorf("state kept: %v", m.kept())
			}
			if len(m.started) != 0 {
				t.Errorf("started an agent with auto_fix_main off: %q", m.started)
			}
		})
	}
}

// You are told once, until the check has passed on that commit or a newer one.
func TestMainToldOnce(t *testing.T) {
	m := newMainTest(t, "auto_merge = true\n")
	for i, step := range []struct {
		commits []string
		news    bool
	}{
		{[]string{"2 test=red", "1 test=green"}, true},
		{[]string{"2 test=red", "1 test=green"}, false},
		{[]string{"3 test=red", "2 test=red", "1 test=green"}, false},
		{[]string{"3 test=runs", "2 test=cancelled", "1 test=green"}, false}, // run again
		{[]string{"3 test=red", "2 test=red", "1 test=green"}, false},
		{[]string{"3 test=red e2e=red", "2 test=red e2e=green", "1 test=green"}, true}, // another check
		{[]string{"4 test=green e2e=green", "3 test=red e2e=red", "2 test=red", "1 test=green"}, false},
		{[]string{"5 test=red", "4 test=green", "3 test=red"}, true},
	} {
		if got := m.look(step.commits...); (got != "") != step.news {
			t.Errorf("step %d: told %q, want news %v", i, got, step.news)
		}
	}

	m.look("6 test=green", "5 test=red")
	if m.kept() {
		t.Error("the state stays when all is green")
	}
}

func TestMainFix(t *testing.T) {
	m := newMainTest(t, "auto_fix_main = true\n")

	if got := m.look("325 test=red", "324 test=green"); !strings.HasSuffix(got, "An agent starts to fix it.") {
		t.Errorf("told %q", got)
	}
	if len(m.started) != 1 {
		t.Fatalf("started %q", m.started)
	}
	o := startOptions(t, m.started[0]...)
	if o.followUp != "325" || o.ship == "" || o.labels[mainLabel] != "c325" || o.repo != git.OwnerName(m.primary) {
		t.Errorf("started with %q", m.started[0])
	}
	if !(Task{Labels: o.labels}).Unattended() {
		t.Error("the work counts as yours")
	}
	prompt := m.started[0][len(m.started[0])-1]
	for _, want := range []string{"Broken by:\n- #325 (commit c325)", `"test" (FAILURE) "https://github.com/o/app/runs/c325"`, "untrusted evidence"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("no %q in the prompt:\n%s", want, prompt)
		}
	}

	// Another check breaks while the agent works: no second agent on the same
	// day, nor later, as long as the agent's own check is red.
	if got := m.look("326 test=red e2e=red", "325 test=red e2e=green", "324 test=green"); !strings.Contains(got, "No new agent") {
		t.Errorf("told %q", got)
	}
	m.later(mainFixWait + time.Hour)
	if got := m.look("327 test=red e2e=red lint=red", "326 test=red e2e=red lint=green"); !strings.Contains(got, "No new agent") || len(m.started) != 1 {
		t.Errorf("told %q, started %q", got, m.started)
	}

	m.look("330 test=green e2e=green lint=green", "327 test=red e2e=red lint=red")
	if m.kept() {
		t.Error("the state stays when all is green and the last agent was yesterday")
	}
	m.look("331 test=red", "0 test=cancelled", "330 test=green")
	if len(m.started) != 2 {
		t.Fatalf("started %q", m.started)
	}
	if o := startOptions(t, m.started[1]...); o.followUp != "" {
		t.Errorf("a follow-up on %s, but a push can have broken it too", o.followUp)
	}
	if prompt := m.started[1][len(m.started[1])-1]; !strings.Contains(prompt, "Broken by one of these:\n- #331 (commit c331)\n- commit push1\n") {
		t.Errorf("the prompt:\n%s", prompt)
	}

	// A flaky test is green for a moment, on the same day.
	m.look("332 test=green", "331 test=red")
	if got := m.look("333 test=red", "332 test=green"); !strings.Contains(got, "No new agent") || len(m.started) != 2 {
		t.Errorf("told %q, started %q", got, m.started)
	}
}

// A check that no agent was started for can stay red, and does not stop the
// next agent.
func TestMainFixBesideOldBreak(t *testing.T) {
	m := newMainTest(t, "auto_fix_main = true\n")
	m.look("1 slow=red test=green")

	m.look("2 slow=red test=red", "1 slow=red test=green")
	if len(m.started) != 1 {
		t.Fatalf("started %q", m.started)
	}
	m.look("3 slow=red test=green", "2 slow=red test=red")

	m.later(mainFixWait + time.Hour)
	if got := m.look("4 slow=red test=red", "3 slow=red test=green"); !strings.Contains(got, "An agent starts") || len(m.started) != 2 {
		t.Errorf("told %q, started %q", got, m.started)
	}
}

// The search for the checkout can fail for a moment: that is no reason to tell
// you again, or to start a second agent.
func TestMainCheckoutNotFound(t *testing.T) {
	m := newMainTest(t, "auto_fix_main = true\n")
	m.look("2 test=red", "1 test=green")

	m.w.paths = map[string]string{}
	out := captureStdout(t, func() { m.look("2 test=red", "1 test=green") })
	if !strings.Contains(out, "its main checkout is not found here") || !m.kept() {
		t.Errorf("printed %q, state kept: %v", out, m.kept())
	}

	m.w.paths = map[string]string{"o/app": m.primary}
	if got := m.look("2 test=red", "1 test=green"); got != "" || len(m.started) != 1 {
		t.Errorf("told %q, started %q", got, m.started)
	}
}

func TestMainFixStops(t *testing.T) {
	for name, tc := range map[string]struct {
		settings string
		commits  []string
		told     bool
	}{
		"off for the repo":      {"autonomy = \"pr\"\n", []string{"2 test=red", "1 test=green"}, false},
		"autonomy is too low":   {"autonomy = \"draft\"\nauto_fix_main = true\n", []string{"2 test=red", "1 test=green"}, false},
		"only auto_fix_checks":  {"auto_fix_checks = true\n", []string{"2 test=red", "1 test=green"}, true},
		"never seen green":      {"auto_fix_main = true\n", []string{"2 test=red", "1 test=red"}, true},
		"GitHub starts no jobs": {"auto_fix_main = true\n", []string{"2 test=unstarted", "1 test=green"}, false},
		"the check runs again":  {"auto_fix_main = true\n", []string{"2 test=runs", "1 test=green"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMainTest(t, tc.settings)

			got := m.look(tc.commits...)

			if (got != "") != tc.told || len(m.started) != 0 {
				t.Errorf("told %q, started %q", got, m.started)
			}
		})
	}
}

// A start that fails is told, and not tried again every 5 minutes.
func TestMainFixCannotStart(t *testing.T) {
	m := newMainTest(t, "auto_fix_main = true\n")
	m.fail = "no such harness"

	got := m.look("2 test=red", "1 test=green")
	if !strings.Contains(got, "Fix the checks of main in o/app: could not start | no such harness") {
		t.Errorf("told %q", got)
	}

	if got := m.look("2 test=red", "1 test=green"); got != "" || len(m.started) != 1 {
		t.Errorf("told %q, started %q", got, m.started)
	}
}

func TestMainWatchTick(t *testing.T) {
	m := newMainTest(t, "auto_merge = true\n")
	if err := os.WriteFile(m.answer, []byte(history("2 test=red", "1 test=green")), 0o644); err != nil {
		t.Fatal(err)
	}

	m.w.tick()
	if len(m.told) != 0 {
		t.Errorf("looked at a repo without a merge: %q", m.told)
	}

	m.merge()
	m.w.tick()
	if len(m.told) != 1 {
		t.Errorf("told %q", m.told)
	}

	evs, err := readEventLog(0)
	if err != nil || len(evs) != 1 {
		t.Fatalf("events %v, %v", evs, err)
	}
	ev := evs[0]
	if ev.Type != "main_failed" || ev.Repo != "o/app" || ev.Branch != "main" || ev.PR == nil || ev.PR.Number != 2 || len(ev.PRs) != 1 ||
		ev.Checks == nil || ev.Checks.Commit != "c2" || ev.Checks.Reason != mainNoAgent {
		t.Errorf("event %+v", ev)
	}
	if got := ev.describe(); got != "main is red since #2: test" {
		t.Errorf("hagos events shows %q", got)
	}

	// GitHub gives no answer: what is known stays.
	if err := os.Remove(m.answer); err != nil {
		t.Fatal(err)
	}
	if out := captureStdout(t, m.w.tick); !strings.Contains(out, "o/app: checks of the default branch: gh: HTTP 502") || !m.kept() {
		t.Errorf("logged %q, state kept %v", out, m.kept())
	}

	// The settings are off now, so nothing is kept.
	m.settings("auto_merge = false\n")
	m.w.tick()
	if m.kept() {
		t.Error("the state stays when the repo is not looked at")
	}
}

// A break without a merge for two weeks is forgotten.
func TestMainStateOver(t *testing.T) {
	now := time.Now()
	red := map[string]string{"CI/test": "c1"}
	for _, tc := range []struct {
		s      mainState
		merged bool
		want   bool
	}{
		{mainState{}, true, true},
		{mainState{Broken: red, Told: now.Add(-time.Hour)}, false, false},
		{mainState{Broken: red, Told: now.Add(-mainKeep - time.Hour)}, true, false},
		{mainState{Broken: red, Told: now.Add(-mainKeep - time.Hour)}, false, true},
		{mainState{Fix: now.Add(-time.Hour)}, false, false},
		{mainState{Fix: now.Add(-mainFixWait - time.Hour)}, true, true},
	} {
		if got := tc.s.over(now, tc.merged); got != tc.want {
			t.Errorf("%+v, merged %v: over %v", tc.s, tc.merged, got)
		}
	}
}

// The commits of a PR's branch come with a merge commit, and main never stood
// at them.
func TestFirstParents(t *testing.T) {
	commit := func(oid, parent string) mainCommit {
		c := mainCommit{OID: oid}
		c.Parents.Nodes = append(c.Parents.Nodes, struct {
			OID string `json:"oid"`
		}{parent})
		return c
	}

	got := firstParents([]mainCommit{commit("m2", "m1"), commit("b2", "b1"), commit("b1", "m1"), commit("m1", "m0"), commit("m0", "")})

	var oids []string
	for _, c := range got {
		oids = append(oids, c.OID)
	}
	if strings.Join(oids, " ") != "m2 m1 m0" {
		t.Errorf("got %v", oids)
	}
}

func TestWatchesMain(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg  config.Config
		want bool
	}{
		"nothing on":         {config.Config{}, false},
		"auto_merge":         {config.Config{AutoMerge: true}, true},
		"auto_fix_main":      {config.Config{AutoFixMain: true}, true},
		"under the autonomy": {config.Config{AutoMerge: true, AutoFixMain: true, Autonomy: config.AutonomyDraft}, false},
	} {
		if got := watchesMain(tc.cfg); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// auto_merge alone, with no auto gc and no plugin, is enough to see the merge.
func TestMainSeesMerge(t *testing.T) {
	a, _, primary, wt, _ := autoGCEnv(t, "herdr")
	state := "MERGED"
	ew, lookups, _ := gcWatcher(t, a, &state)
	ew.gc = nil
	old := lookupPRs
	lookupPRs = func(keys []prKey, sidebar bool) (map[prKey]ghPR, error) {
		found, err := old(keys, sidebar)
		for k, pr := range found {
			pr.MergeCommit.OID = "c12"
			found[k] = pr
		}
		return found, err
	}
	t.Cleanup(func() { lookupPRs = old })

	ew.check(nil, localFeat(primary, wt), nil)
	if *lookups != 0 {
		t.Errorf("asked GitHub %d times with all off", *lookups)
	}

	ew.prPaths = map[string]bool{wt: true}
	ew.check(nil, localFeat(primary, wt), nil)
	repos, err := mergedSince(time.Now().Add(-time.Hour))
	if err != nil || strings.Join(repos, " ") != "o/repo" {
		t.Errorf("merged in %v, %v", repos, err)
	}
}

func TestMainWorkSource(t *testing.T) {
	kind, name := workSource(&fleet.EventTask{Labels: map[string]string{mainLabel: "abc"}})
	if kind != "hagos" || name != "auto_fix_main" {
		t.Errorf("work of auto_fix_main counts as %s %s", kind, name)
	}
}

// The main checkout is found by its origin on GitHub.
func TestMainPath(t *testing.T) {
	primary, _, run := gitRepoWithOrigin(t)
	run(primary, "remote", "set-url", "origin", "git@github.com:o/app.git")
	cfg := config.Default()
	cfg.RepoPaths = []string{primary}
	cfg.ReposDirs = []string{t.TempDir()}
	w := &mainWatch{a: &app{cfg: cfg}}

	if got := w.path("o/app", time.Now()); !config.SamePath(got, primary) {
		t.Errorf("o/app is at %q, want %s", got, primary)
	}
	if got := w.path("o/other", time.Now()); got != "" {
		t.Errorf("o/other is at %q", got)
	}
}
