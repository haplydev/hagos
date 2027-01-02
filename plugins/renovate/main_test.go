package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// approveCall is how the plugin approves PR n of o/app at sha.
func approveCall(n int, sha string) string {
	return "gh api --method POST repos/o/app/pulls/" + strconv.Itoa(n) + "/reviews -f event=APPROVE -f commit_id=" + sha
}

// fake plays Hagos, gh, git and claude.
type fake struct {
	repos     map[string]string // Hagos repo name → path
	autonomy  map[string]string // Hagos repo name → its autonomy level; none: a Hagos before autonomy
	prs       map[string][]pr   // by path
	reviews   map[string][]reviewPR
	worktrees map[string][]string // branches, by path

	claude     string
	claudeErr  error
	commentErr error
	approveErr error
	moved      map[int]string // PR number → a head pushed after gh pr list

	calls     []string // "<dir>: <program> <args>"
	claudeIn  string
	claudeDir string
	comments  []string
}

func (f *fake) run(_ context.Context, dir, stdin, name string, args ...string) (string, error) {
	call := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, dir+": "+call)
	js := func(v any) (string, error) { b, err := json.Marshal(v); return string(b), err }
	switch {
	case name == "hagos":
		out := struct {
			Repos []map[string]string `json:"repos"`
		}{}
		for n, p := range f.repos {
			r := map[string]string{"name": n, "path": p}
			if level, ok := f.autonomy[n]; ok {
				r["autonomy"] = level
			}
			out.Repos = append(out.Repos, r)
		}
		return js(out)
	case strings.HasPrefix(call, "gh repo view"):
		return "o/" + filepath.Base(dir) + "\n", nil
	case strings.HasPrefix(call, "gh pr list --author"):
		return js(f.prs[dir])
	case strings.HasPrefix(call, "gh pr list --state"):
		return js(f.reviews[dir])
	case strings.HasPrefix(call, "git worktree list"):
		out := "worktree " + dir + "\nbranch refs/heads/main\n\n"
		for _, b := range f.worktrees[dir] {
			out += "worktree /wt/" + b + "\nbranch refs/heads/" + b + "\n\n"
		}
		return out, nil
	case strings.HasPrefix(call, "git worktree add"):
		return "", os.MkdirAll(args[len(args)-2], 0o755)
	case strings.HasPrefix(call, "gh pr view") && strings.Contains(call, "headRefOid"):
		n := args[2]
		for _, p := range f.prs[dir] {
			if strconv.Itoa(p.Number) == n {
				if head, ok := f.moved[p.Number]; ok {
					return head + "\n", nil
				}
				return p.HeadRefOid + "\n", nil
			}
		}
		return "", errors.New("no such PR")
	case strings.HasPrefix(call, "gh pr view"):
		return "Updates react to 19.1. Release notes: ...", nil
	case name == "claude":
		f.claudeIn, f.claudeDir = stdin, dir
		return f.claude, f.claudeErr
	case strings.HasPrefix(call, "gh api --method POST repos/") && strings.Contains(call, "/reviews"):
		return "", f.approveErr
	case strings.HasPrefix(call, "gh pr comment"):
		if f.commentErr != nil {
			return "", f.commentErr
		}
		f.comments = append(f.comments, stdin)
	}
	return "", nil
}

func (f *fake) called(prefix string) int {
	n := 0
	for _, c := range f.calls {
		if _, call, _ := strings.Cut(c, ": "); strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}

func setup(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	t.Setenv("HAGOS", "hagos")
}

func green(names ...string) []check {
	var cs []check
	for _, n := range names {
		cs = append(cs, check{Name: n, Conclusion: "SUCCESS"})
	}
	return cs
}

func renovatePR(n int, sha string, checks ...check) pr {
	p := pr{Number: n, HeadRefName: "renovate/dep-" + sha, HeadRefOid: sha, URL: "https://github.com/o/app/pull/" + sha, ReviewDecision: "REVIEW_REQUIRED", Checks: checks}
	p.Commits = append(p.Commits, struct {
		Authors []login `json:"authors"`
	}{Authors: []login{{Login: "renovate[bot]"}}})
	return p
}

// runRound runs one round and gives what it printed for Hagos.
func runRound(t *testing.T, f *fake, cfg config) ([]start, string) {
	t.Helper()
	st, err := loadState()
	if err != nil {
		t.Fatal(err)
	}
	var out, log bytes.Buffer
	r := &round{w: &world{run: f.run}, cfg: cfg, st: st, out: json.NewEncoder(&out), log: &log}
	if err := r.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	var starts []start
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		var s start
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		starts = append(starts, s)
	}
	return starts, log.String()
}

func testConfig(t *testing.T, js string) config {
	t.Helper()
	t.Setenv("HAGOS_PLUGIN_CONFIG", js)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestFixWait(t *testing.T) {
	failed := check{Name: "test", Conclusion: "FAILURE"}
	cases := []struct {
		name   string
		p      pr
		failed bool
		wait   string
	}{
		{"green", pr{Checks: green("test")}, false, ""},
		{"cancelled is no failure", pr{Checks: []check{{Name: "test", Conclusion: "CANCELLED"}}}, false, ""},
		{"a test failed", pr{Checks: []check{failed, {Context: "ci/build", State: "SUCCESS"}}}, true, ""},
		{"a commit status failed", pr{Checks: []check{{Context: "ci/build", State: "ERROR"}}}, true, ""},
		{"too young", pr{Checks: []check{failed, {Context: "renovate/stability-days", State: "PENDING"}}}, true, "minimum release age"},
		{"renovate says too young", pr{Checks: []check{failed}, Comments: []prComment{{Author: login{"renovate"}, Body: "has not yet passed the Minimum Release Age threshold"}}}, true, "minimum release age"},
		{"someone quotes it", pr{Checks: []check{failed}, Comments: []prComment{{Author: login{"alice"}, Body: "> Minimum Release Age threshold"}}}, true, ""},
		{"only renovate checks", pr{Checks: []check{{Context: "renovate/artifacts", State: "FAILURE"}}}, true, "needs a human"},
	}
	for _, c := range cases {
		f, wait := fixWait(c.p, "renovate")
		if f != c.failed || (c.wait == "") != (wait == "") || !strings.Contains(wait, c.wait) {
			t.Errorf("%s: got %v %q, want %v %q", c.name, f, wait, c.failed, c.wait)
		}
	}
}

func TestApproveWait(t *testing.T) {
	ok := renovatePR(1, "a", green("test", "lint")...)
	if why := approveWait(ok, "renovate[bot]"); why != "" {
		t.Errorf("green and only Renovate: %q", why)
	}
	cases := map[string]func(p *pr){
		"draft":       func(p *pr) { p.IsDraft = true },
		"approved":    func(p *pr) { p.ReviewDecision = "APPROVED" },
		"no checks":   func(p *pr) { p.Checks = nil },
		"pending":     func(p *pr) { p.Checks = append(p.Checks, check{Name: "e2e", Conclusion: ""}) },
		"failed":      func(p *pr) { p.Checks = append(p.Checks, check{Name: "e2e", Conclusion: "FAILURE"}) },
		"agent fixed": func(p *pr) { p.Commits[0].Authors = append(p.Commits[0].Authors, login{"hanse"}) },
		"no authors":  func(p *pr) { p.Commits[0].Authors = nil },
		"no login":    func(p *pr) { p.Commits[0].Authors = []login{{}} },
		"no commits":  func(p *pr) { p.Commits = nil },
		"major label": func(p *pr) {
			p.Labels = append(p.Labels, struct {
				Name string `json:"name"`
			}{"major"})
		},
		"major branch": func(p *pr) { p.HeadRefName = "renovate/major-react" },
	}
	for name, change := range cases {
		p := renovatePR(1, "a", green("test", "lint")...)
		change(&p)
		if approveWait(p, "renovate[bot]") == "" {
			t.Errorf("%s: approved", name)
		}
	}
}

// Only the repos in the config, a fix agent on the PR's own branch, once per
// commit and twice per PR in all.
func TestRoundFixes(t *testing.T) {
	setup(t)
	failing := check{Name: "test", Conclusion: "FAILURE"}
	f := &fake{
		repos: map[string]string{"app": "/r/app", "other": "/r/other"},
		prs: map[string][]pr{
			"/r/app":   {renovatePR(7, "s1", failing), renovatePR(8, "s2", green("test")...)},
			"/r/other": {renovatePR(9, "s9", failing)},
		},
	}
	cfg := testConfig(t, `{"repos":["app","gone"]}`)

	starts, log := runRound(t, f, cfg)
	if len(starts) != 1 {
		t.Fatalf("starts = %+v", starts)
	}
	s := starts[0]
	if s.Repo != "app" || s.Branch != "renovate/dep-s1" || s.Base != "origin/renovate/dep-s1" || s.Key != "fix o/app#7 s1" || !strings.Contains(s.Start, "https://github.com/o/app/pull/s1") {
		t.Errorf("start = %+v", s)
	}
	if !strings.Contains(log, "gone: Hagos knows no repo") {
		t.Errorf("no word on the missing repo: %s", log)
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "/r/other") {
			t.Errorf("looked at a repo not in the config: %s", c)
		}
	}
	if f.called("gh pr review") > 0 || f.called("claude") > 0 || f.called("gh pr list --state") > 0 {
		t.Errorf("did what is off: %v", f.calls)
	}

	// The same commit: nothing. A worktree for the branch: nothing.
	if starts, _ := runRound(t, f, cfg); len(starts) != 0 {
		t.Errorf("started again: %+v", starts)
	}
	f.prs["/r/app"][0].HeadRefOid = "s1b"
	f.worktrees = map[string][]string{"/r/app": {"renovate/dep-s1"}}
	if starts, _ := runRound(t, f, cfg); len(starts) != 0 {
		t.Errorf("started next to a worktree: %+v", starts)
	}
	// A new commit: a second try. A third: no more.
	f.worktrees = nil
	if starts, _ := runRound(t, f, cfg); len(starts) != 1 || starts[0].Key != "fix o/app#7 s1b" {
		t.Errorf("second try: %+v", starts)
	}
	f.prs["/r/app"][0].HeadRefOid = "s1c"
	if starts, _ := runRound(t, f, cfg); len(starts) != 0 {
		t.Errorf("a third try: %+v", starts)
	}
}

func TestRoundMaxFixes(t *testing.T) {
	setup(t)
	failing := check{Name: "test", Conclusion: "FAILURE"}
	f := &fake{repos: map[string]string{"app": "/r/app"}, prs: map[string][]pr{"/r/app": {
		renovatePR(1, "a", failing), renovatePR(2, "b", failing), renovatePR(3, "c", failing),
	}}}
	cfg := testConfig(t, `{"repos":["app"],"max_fixes":2}`)
	if starts, _ := runRound(t, f, cfg); len(starts) != 2 {
		t.Errorf("round 1: %+v", starts)
	}
	if starts, _ := runRound(t, f, cfg); len(starts) != 1 || starts[0].Key != "fix o/app#3 c" {
		t.Errorf("round 2: %+v", starts)
	}
}

// Renovate (or anyone) pushes after the round read the PR: the new head was
// not checked, so it is not approved, and the old one is not noted as done.
func TestRoundApproveMovedHead(t *testing.T) {
	setup(t)
	f := &fake{repos: map[string]string{"app": "/r/app"}, prs: map[string][]pr{"/r/app": {renovatePR(1, "a", green("test")...)}},
		moved: map[int]string{1: "evil"}}
	cfg := testConfig(t, `{"repos":["app"],"approve":true}`)
	_, log := runRound(t, f, cfg)
	if f.called("gh api") != 0 {
		t.Errorf("approved a head that moved: %v", f.calls)
	}
	if !strings.Contains(log, "moved from a to evil") {
		t.Errorf("log does not say why: %s", log)
	}
	// It moves back (or the next round reads the new head): approved then.
	f.moved = nil
	runRound(t, f, cfg)
	if f.called(approveCall(1, "a")) != 1 {
		t.Errorf("not approved after the head was checked: %v", f.calls)
	}
}

func TestRoundApprove(t *testing.T) {
	setup(t)
	f := &fake{repos: map[string]string{"app": "/r/app"}, prs: map[string][]pr{"/r/app": {
		renovatePR(1, "a", green("test")...),
		renovatePR(2, "b", check{Name: "test", Conclusion: "FAILURE"}),
	}}}
	runRound(t, f, testConfig(t, `{"repos":["app"]}`))
	if f.called("gh api") != 0 {
		t.Error("approved with approve off")
	}
	runRound(t, f, testConfig(t, `{"repos":["app"],"approve":true}`))
	if f.called(approveCall(1, "a")) != 1 || f.called("gh api --method POST repos/o/app/pulls/2/") != 0 {
		t.Errorf("calls = %v", f.calls)
	}
}

// The repo's autonomy caps the plugin: approvals need draft (not
// automerge), and fix agents, which push to ready PRs, need pr. local does
// nothing on GitHub.
func TestRoundAutonomy(t *testing.T) {
	setup(t)
	newFake := func(level string) *fake {
		return &fake{repos: map[string]string{"app": "/r/app"}, autonomy: map[string]string{"app": level}, prs: map[string][]pr{"/r/app": {
			renovatePR(1, "a", green("test")...),
			renovatePR(2, "b", check{Name: "test", Conclusion: "FAILURE"}),
		}}}
	}
	for _, c := range []struct {
		level          string
		approve, fixes int
	}{{"automerge", 1, 1}, {"pr", 1, 1}, {"draft", 1, 0}, {"local", 0, 0}, {"new-level", 0, 0}} {
		setup(t)
		f := newFake(c.level)
		starts, _ := runRound(t, f, testConfig(t, `{"repos":["app"],"approve":true}`))
		if f.called(approveCall(1, "a")) != c.approve || len(starts) != c.fixes {
			t.Errorf("autonomy %s: approvals %d, fixes %+v; want %d and %d", c.level, f.called(approveCall(1, "a")), starts, c.approve, c.fixes)
		}
	}
}

// release_notes comments on GitHub, so it needs autonomy draft.
func TestRoundReleaseNotesAutonomy(t *testing.T) {
	for level, want := range map[string]int{"local": 0, "draft": 1} {
		setup(t)
		f := &fake{repos: map[string]string{"app": "/r/app"}, autonomy: map[string]string{"app": level}, prs: map[string][]pr{"/r/app": {minorPR(1, "a")}},
			claude: "React 19.1 deprecates `findDOMNode`.\n"}
		runRound(t, f, testConfig(t, `{"repos":["app"],"release_notes":true}`))
		if f.called("claude") != want || len(f.comments) != want {
			t.Errorf("autonomy %s: claude %d, comments %d; want %d", level, f.called("claude"), len(f.comments), want)
		}
	}
}

// A repo that wants two approvals still says REVIEW_REQUIRED after yours:
// one approval per commit, not one each round. A failed one is tried again.
func TestRoundApprovesOnce(t *testing.T) {
	setup(t)
	f := &fake{repos: map[string]string{"app": "/r/app"}, prs: map[string][]pr{"/r/app": {renovatePR(1, "a", green("test")...)}}}
	cfg := testConfig(t, `{"repos":["app"],"approve":true}`)
	runRound(t, f, cfg)
	runRound(t, f, cfg)
	if n := f.called(approveCall(1, "a")); n != 1 {
		t.Errorf("approved %d times", n)
	}
	f.prs["/r/app"][0].HeadRefOid = "a2" // Renovate rebased: a new commit to approve
	runRound(t, f, cfg)
	if n := f.called(approveCall(1, "a2")); n != 1 {
		t.Errorf("new commit: approved %d times", n)
	}

	f.approveErr = errors.New("gh: HTTP 502")
	f.prs["/r/app"][0].HeadRefOid = "a3"
	runRound(t, f, cfg)
	f.approveErr = nil
	runRound(t, f, cfg)
	if n := f.called(approveCall(1, "a3")); n != 2 {
		t.Errorf("after a failure: approved %d times", n)
	}
}

// Claude reads only the checkout and fetches only from the domains given.
func TestClaudeArgs(t *testing.T) {
	args := strings.Join(claudeArgs([]string{"github.com", "docs.example.org"}), " ")
	for _, want := range []string{"--allowedTools Read(./**) Grep(./**) Glob(./**) WebFetch(domain:github.com) WebFetch(domain:docs.example.org) --permission-mode dontAsk", "--tools Read Grep Glob WebFetch --allowedTools"} {
		if !strings.Contains(args, want) {
			t.Errorf("no %q in %s", want, args)
		}
	}
	if args := strings.Join(claudeArgs(nil), " "); strings.Contains(args, "WebFetch(") {
		t.Errorf("may fetch with no domains: %s", args)
	}
}

func minorPR(n int, sha string) pr {
	p := renovatePR(n, sha, green("test")...)
	p.Labels = append(p.Labels, struct {
		Name string `json:"name"`
	}{"minor"})
	return p
}

func TestRoundReleaseNotes(t *testing.T) {
	setup(t)
	f := &fake{repos: map[string]string{"app": "/r/app"}, prs: map[string][]pr{"/r/app": {
		minorPR(1, "a"), renovatePR(2, "b", green("test")...), // a patch: not read
	}}, claude: "React 19.1 deprecates `findDOMNode`:\n\n- `src/a.tsx:3` uses it\n"}
	cfg := testConfig(t, `{"repos":["app"],"release_notes":true}`)

	// The comment fails: read again next round.
	f.commentErr = errors.New("gh: rate limit")
	runRound(t, f, cfg)
	if f.called("claude") != 1 || !strings.Contains(f.claudeIn, "Updates react") {
		t.Fatalf("claude calls: %v (stdin %q)", f.calls, f.claudeIn)
	}
	if _, err := os.Stat(f.claudeDir); !os.IsNotExist(err) {
		t.Errorf("checkout %s is left", f.claudeDir)
	}
	f.commentErr = nil
	runRound(t, f, cfg)
	if len(f.comments) != 1 || !strings.HasPrefix(f.comments[0], "React 19.1") {
		t.Errorf("comments = %q", f.comments)
	}
	// Once per PR.
	runRound(t, f, cfg)
	if f.called("claude") != 2 {
		t.Errorf("read %d times", f.called("claude"))
	}

	// NOTHING: no comment, and read.
	f.prs["/r/app"] = []pr{minorPR(3, "c")}
	f.claude = "`NOTHING`\n"
	runRound(t, f, cfg)
	runRound(t, f, cfg)
	if len(f.comments) != 1 || f.called("claude") != 3 {
		t.Errorf("comments = %q, claude %d", f.comments, f.called("claude"))
	}

	// Claude fails: no comment, and it tries again.
	f.prs["/r/app"] = []pr{minorPR(4, "d")}
	f.claudeErr = errors.New("claude: overloaded")
	_, log := runRound(t, f, cfg)
	runRound(t, f, cfg)
	if f.called("claude") != 5 || !strings.Contains(log, "overloaded") {
		t.Errorf("claude %d, log %s", f.called("claude"), log)
	}
}

func TestRoundReviews(t *testing.T) {
	setup(t)
	f := &fake{repos: map[string]string{"app": "/r/app"}, reviews: map[string][]reviewPR{"/r/app": {
		{Number: 1, HeadRefName: "alice/login", HeadRefOid: "a1", URL: "https://github.com/o/app/pull/1", Author: login{"alice"}},
		{Number: 2, HeadRefName: "main", HeadRefOid: "f1", URL: "u2", FromFork: true, Author: login{"bob"}},
		{Number: 3, HeadRefName: "renovate/x", HeadRefOid: "r1", URL: "u3", Author: login{"app/renovate"}},
	}}}
	runRound(t, f, testConfig(t, `{"repos":["app"]}`))
	if f.called("gh pr list --state") != 0 {
		t.Error("looked for review requests with review_requests off")
	}
	cfg := testConfig(t, `{"repos":["app"],"review_requests":true}`)
	starts, _ := runRound(t, f, cfg)
	if len(starts) != 1 || starts[0].Branch != "alice/login" || starts[0].Key != "review o/app#1 a1" || !strings.Contains(starts[0].Start, "post nothing") {
		t.Fatalf("starts = %+v", starts)
	}
	if starts, _ := runRound(t, f, cfg); len(starts) != 0 {
		t.Errorf("again: %+v", starts)
	}
}

// When Hagos stops reading, the round stops, and the PR is not marked
// as started.
func TestRoundOutputGone(t *testing.T) {
	setup(t)
	f := &fake{repos: map[string]string{"app": "/r/app"}, prs: map[string][]pr{"/r/app": {renovatePR(1, "a", check{Name: "t", Conclusion: "FAILURE"})}}}
	st, _ := loadState()
	r := &round{w: &world{run: f.run}, cfg: testConfig(t, `{"repos":["app"]}`), st: st, out: json.NewEncoder(failWriter{}), log: &bytes.Buffer{}}
	if err := r.run(context.Background()); !errors.Is(err, errOutput) {
		t.Fatalf("err = %v", err)
	}
	if len(st.Fixes) != 0 {
		t.Errorf("marked as started: %v", st.Fixes)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// check does nothing, and says why.
func TestCheckDoesNothing(t *testing.T) {
	setup(t)
	f := &fake{repos: map[string]string{"app": "/r/app"}, prs: map[string][]pr{"/r/app": {
		renovatePR(1, "a", check{Name: "t", Conclusion: "FAILURE"}), minorPR(2, "b"),
	}}}
	st, _ := loadState()
	var log bytes.Buffer
	r := &round{w: &world{run: f.run}, cfg: testConfig(t, `{"repos":["app"],"approve":true,"release_notes":true}`), st: st, log: &log, dryRun: true}
	if err := r.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.called("gh pr review") != 0 || f.called("claude") != 0 || f.called("git fetch") != 0 {
		t.Errorf("acted: %v", f.calls)
	}
	if _, err := os.Stat(stateFile()); err == nil {
		t.Error("saved state")
	}
	for _, want := range []string{"o/app#1: start a fix agent", "o/app#2: approve", "o/app#2: read the release notes"} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("no %q in\n%s", want, log.String())
		}
	}
}

// The first time, what renovate-fix kept counts, so no PR gets a second
// agent or comment.
func TestOldState(t *testing.T) {
	setup(t)
	old := filepath.Join(os.Getenv("XDG_STATE_HOME"), "renovate-fix")
	os.MkdirAll(old, 0o755)
	os.WriteFile(filepath.Join(old, "started"), []byte("o/app#1 a\n"), 0o644)
	os.WriteFile(filepath.Join(old, "read"), []byte("o/app#2\n"), 0o644)
	f := &fake{repos: map[string]string{"app": "/r/app"}, prs: map[string][]pr{"/r/app": {
		renovatePR(1, "a", check{Name: "t", Conclusion: "FAILURE"}), minorPR(2, "b"),
	}}}
	starts, _ := runRound(t, f, testConfig(t, `{"repos":["app"],"release_notes":true}`))
	if len(starts) != 0 || f.called("claude") != 0 {
		t.Errorf("starts %+v, calls %v", starts, f.calls)
	}

	// A state file it cannot read is an error, not a fresh start.
	os.WriteFile(stateFile(), []byte("{"), 0o600)
	if _, err := loadState(); err == nil {
		t.Error("read a broken state file")
	}
}

func TestWorthAComment(t *testing.T) {
	for in, want := range map[string]bool{"NOTHING": false, " `NOTHING`\n": false, "": false, "``": false, "Adopt the new API": true, "NOTHING much, but:\n- x": true} {
		if got := worthAComment(in); got != want {
			t.Errorf("%q: %v", in, got)
		}
	}
}

// The skill replaces renovate-fix's link into its own repo, and does not
// write through it.
func TestInstallSkill(t *testing.T) {
	setup(t)
	home := os.Getenv("HOME")
	repo := filepath.Join(t.TempDir(), "renovate-tool", "skills", skillName)
	os.MkdirAll(repo, 0o755)
	os.WriteFile(filepath.Join(repo, "SKILL.md"), []byte("old"), 0o644)
	os.MkdirAll(filepath.Join(home, ".claude", "skills"), 0o755)
	os.Symlink(repo, filepath.Join(home, ".claude", "skills", skillName))
	os.MkdirAll(filepath.Join(home, ".codex"), 0o755)

	if skillInstalled() {
		t.Fatal("installed before")
	}
	if err := installSkill(); err != nil {
		t.Fatal(err)
	}
	if !skillInstalled() {
		t.Error("not installed")
	}
	if data, _ := os.ReadFile(filepath.Join(repo, "SKILL.md")); string(data) != "old" {
		t.Error("wrote into the old repo")
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "skills", skillName, "SKILL.md")); err != nil {
		t.Errorf("not for Codex: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".pi")); !os.IsNotExist(err) {
		t.Error("made a folder for Pi, which is not set up")
	}
}

func TestWatchRefuses(t *testing.T) {
	setup(t)
	ctx := context.Background()
	if err := watch(ctx, &world{}, testConfig(t, `{}`), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "no repos") {
		t.Errorf("no repos: %v", err)
	}
	plist := filepath.Join(os.Getenv("HOME"), "Library", "LaunchAgents", "renovate-fix.plist")
	os.MkdirAll(filepath.Dir(plist), 0o755)
	os.WriteFile(plist, nil, 0o644)
	if err := watch(ctx, &world{}, testConfig(t, `{"repos":["app"]}`), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "launchctl bootout") {
		t.Errorf("old job: %v", err)
	}
}

func TestDoctor(t *testing.T) {
	setup(t)
	f := &fake{repos: map[string]string{"app": "/r/app"}}
	var out bytes.Buffer
	if err := doctor(context.Background(), &world{run: f.run}, testConfig(t, `{"repos":["app","nope"]}`), &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`no repo called nope`, `skill is missing`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in %s", want, out.String())
		}
	}
	installSkill()
	out.Reset()
	doctor(context.Background(), &world{run: f.run}, testConfig(t, `{"repos":["app"]}`), &out)
	if strings.Contains(out.String(), `"ok":false`) {
		t.Errorf("all good, but: %s", out.String())
	}

	f.autonomy = map[string]string{"app": "local"}
	out.Reset()
	doctor(context.Background(), &world{run: f.run}, testConfig(t, `{"repos":["app"],"approve":true}`), &out)
	if !strings.Contains(out.String(), "app: autonomy = local, so it does no fix agents (need pr) or approve (needs draft)") {
		t.Errorf("approve over autonomy: %s", out.String())
	}
	f.autonomy = map[string]string{"app": "draft"}
	out.Reset()
	doctor(context.Background(), &world{run: f.run}, testConfig(t, `{"repos":["app"],"approve":true}`), &out)
	if strings.Contains(out.String(), "approve (needs") {
		t.Errorf("approve warned under draft: %s", out.String())
	}
}

func TestConfigDefaults(t *testing.T) {
	c := testConfig(t, `{"repos":["app"],"poll":5}`)
	if c.Author != "app/renovate" || c.bot() != "renovate[bot]" || c.login() != "renovate" || c.Poll != 30 || c.Tries != 2 || c.Approve {
		t.Errorf("%+v", c)
	}
	c = testConfig(t, `{"author":"my-renovate"}`)
	if c.bot() != "my-renovate" || c.login() != "my-renovate" {
		t.Errorf("self-hosted: %+v", c)
	}
	if c := testConfig(t, `{"repos":["app"," app","",  "api"]}`); strings.Join(c.Repos, ",") != "app,api" {
		t.Errorf("repos = %q", c.Repos)
	}
	if c := testConfig(t, `{}`); strings.Join(c.FetchDomains, ",") != "github.com,raw.githubusercontent.com,gitlab.com" {
		t.Errorf("fetch_domains = %q", c.FetchDomains)
	}
	for _, bad := range []string{`"x) WebFetch"`, `"localhost"`, `""`} {
		t.Setenv("HAGOS_PLUGIN_CONFIG", `{"fetch_domains":[`+bad+`]}`)
		if _, err := loadConfig(); err == nil {
			t.Errorf("fetch_domains %s: no error", bad)
		}
	}
	t.Setenv("HAGOS_PLUGIN_CONFIG", `{"repos":"app"}`)
	if _, err := loadConfig(); err == nil {
		t.Error("repos as a string: no error")
	}
}
