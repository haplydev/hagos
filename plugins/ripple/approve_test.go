package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/githubreview"
)

const approveConfig = `{"packages":["@devmoods/*"],"repos":["delemarked"],"approve_as":"hagos-bot"}`

const (
	classicDismissal = `"branchProtectionRule":{"dismissesStaleReviews":true}`
	rulesetDismissal = `"rules":{"nodes":[{"type":"REQUIRED_STATUS_CHECKS"},{"type":"PULL_REQUEST","parameters":{"dismissStaleReviewsOnPush":true}}]}`
)

func TestApprovalFromPhoneInProgress(t *testing.T) {
	f := setup(t)
	lock, err := githubreview.Lock(filepath.Dir(stateDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	err = f.world().approve(t.Context(), "team/app", "ripple/upgrade", "hagos-bot", "test-token", &pull{})
	if err == nil || !strings.Contains(err.Error(), "another approval") || len(f.calls) != 0 || len(f.posts) != 0 {
		t.Fatalf("expected to wait before the final lookup: %v, calls %v, posts %v", err, f.calls, f.posts)
	}
}

func TestApproveRipple(t *testing.T) {
	f := setup(t)
	f.origin = "git@github.com:team/app.git"
	f.active, f.reviewer = "owner", "hagos-bot"
	f.repos = f.repos[1:2]
	f.repos[0].Autonomy = "automerge"
	app := f.repos[0]
	c := cfg(t, approveConfig)
	saveVersions(t, map[string]string{"@devmoods/ui": "2.23.0"})

	starts, log, err := runRound(t, f, c)
	if err != nil || len(starts) != 1 || !strings.HasPrefix(starts[0].Branch, "ripple/") {
		t.Fatalf("starts: %v, %v\n%s", starts, err, log)
	}
	branch := starts[0].Branch
	ref := func() string {
		t.Helper()
		out, err := execRun(t.Context(), app.Path, "", "git", "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	base := ref()
	git(t, app.Path, "switch", "-qc", branch)
	writeFiles(t, app.Path, map[string]string{"package.json": `{"name":"delemarked","dependencies":{"@devmoods/ui":"^2.24.0","react":"19.0.0"}}`})
	git(t, app.Path, "commit", "-qam", "upgrade ui")
	head := ref()

	f.info = fmt.Sprintf(`{"repo":"delemarked","branch":%q,"github":"team/app","autonomy":"automerge",
		"task":{"labels":{"plugin":"ripple","ripple":"@devmoods/ui@2.24.0"}},"agent":{"status":"done"},
		"work":{"commits":[{"sha":%q}],"uncommitted":0}}`, branch, head)
	good := fmt.Sprintf(`{"data":{"repository":{"defaultBranchRef":{"name":"main"},"pullRequests":{"nodes":[{
		"number":12,"state":"OPEN","viewerDidAuthor":true,"isDraft":false,"isCrossRepository":false,
		"baseRef":{`+classicDismissal+`},
		"headRefName":%q,"headRefOid":%q,"baseRefName":"main","baseRefOid":%q,"reviewDecision":"REVIEW_REQUIRED",
		"commits":{"nodes":[{"commit":{"oid":%q,"statusCheckRollup":{"state":"SUCCESS","contexts":{"totalCount":2}}}}]},
		"reviews":{"totalCount":1,"nodes":[{"author":{"login":"reviewplease"},"state":"COMMENTED","commit":{"oid":%q}}]},
		"reviewThreads":{"totalCount":0,"nodes":[]}
	}]}}}}`, branch, head, base, head, head)

	// API errors keep the upgrade for another poll.
	f.pulls = []string{`{"errors":[{"message":"try later"}]}`}
	if _, log, err := runRound(t, f, c); err != nil || !strings.Contains(log, "cannot check PR") || len(f.posts) > 0 {
		t.Fatalf("failed lookup: %v, %v\n%s", f.posts, err, log)
	}

	// A missing repo or a config load failure must not lose the upgrade.
	for _, test := range []struct {
		repos  []repo
		reason string
	}{
		{nil, "missing from hagos repos"},
		{[]repo{{Name: app.Name, Path: app.Path, Autonomy: "local"}}, `autonomy = "local"`},
	} {
		f.repos = test.repos
		f.pulls = []string{good}
		_, log, err := runRound(t, f, c)
		st, loadErr := loadState()
		if err != nil || loadErr != nil || len(st.Reviews) != 1 || len(f.posts) != 0 || !strings.Contains(log, test.reason) {
			t.Fatalf("repo unavailable: %v, %v, %v, %v\n%s", st, f.posts, err, loadErr, log)
		}
	}
	f.repos = []repo{app}

	// Preview even while disabled. No writes to GitHub or the state file.
	t.Setenv("HAGOS_PLUGIN_ON", "false")
	before, _ := os.ReadFile(stateFile())
	f.pulls = []string{good}
	var out bytes.Buffer
	if err := run(t.Context(), f.world(), []string{"check"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(stateFile())
	if !strings.Contains(out.String(), "would approve "+head+" as hagos-bot") || len(f.posts) != 0 || !bytes.Equal(before, after) {
		t.Fatalf("check: %s, posts = %v", out.String(), f.posts)
	}
	if err := run(t.Context(), f.world(), []string{"watch"}, &out, &out); err == nil || !strings.Contains(err.Error(), "off") {
		t.Fatalf("watch when off: %v", err)
	}
	t.Setenv("HAGOS_PLUGIN_ON", "true")

	// The same rule must be in force on the last look before posting.
	off := strings.Replace(good, classicDismissal, `"branchProtectionRule":{"dismissesStaleReviews":false}`, 1)
	f.pulls = []string{good, off}
	if _, log, err := runRound(t, f, c); err != nil || len(f.posts) != 0 || !strings.Contains(log, "dismiss stale") {
		t.Fatalf("rule disabled during check: %v, %v\n%s", f.posts, err, log)
	}

	for _, test := range []struct{ old, next, reason string }{
		{classicDismissal, `"branchProtectionRule":null`, "dismiss stale"},
		{classicDismissal, `"rules":{"nodes":[{"type":"PULL_REQUEST","parameters":{"dismissStaleReviewsOnPush":false}}]}`, "dismiss stale"},
		{`"isDraft":false`, `"isDraft":true`, "ready PR"},
		{`"viewerDidAuthor":true`, `"viewerDidAuthor":false`, "not your PR"},
		{`"isCrossRepository":false`, `"isCrossRepository":true`, "not your PR"},
		{branch, "other-branch", "original branch"},
		{`"baseRefName":"main"`, `"baseRefName":"other"`, "default branch"},
		{"REVIEW_REQUIRED", "CHANGES_REQUESTED", "review decision"},
		{"SUCCESS", "PENDING", "green checks"},
		{"SUCCESS", "FAILURE", "green checks"},
		{`"totalCount":2`, `"totalCount":0`, "green checks"},
		{"COMMENTED", "CHANGES_REQUESTED", "changes requested"},
		{`"totalCount":0,"nodes":[]`, `"totalCount":1,"nodes":[{"isResolved":false}]`, "unresolved"},
		{`"totalCount":1`, `"totalCount":101`, "incomplete reviews"},
		{"reviewplease", "Hagos-Bot", "already reviewed"},
		{head, "bogus", "missing PR commits"},
	} {
		f.pulls = []string{strings.Replace(good, test.old, test.next, 1)}
		_, log, err := runRound(t, f, c)
		if err != nil || len(f.posts) != 0 || !strings.Contains(log, test.reason) {
			t.Errorf("with %s: posts %v, %v\n%s", test.next, f.posts, err, log)
		}
	}

	info := f.info
	for _, test := range []struct{ old, next, reason string }{
		{"automerge", "pr", "worktree autonomy"},
		{head, sha3, "latest commit"},
		{"done", "working", "not done"},
		{`"plugin":"ripple"`, `"plugin":"other"`, "worktree does not match"},
		{"@devmoods/ui@2.24.0", "@devmoods/ui@2.24.1", "worktree does not match"},
	} {
		f.info = strings.Replace(info, test.old, test.next, 1)
		f.pulls = []string{good}
		_, log, err := runRound(t, f, c)
		if err != nil || len(f.posts) != 0 || !strings.Contains(log, test.reason) {
			t.Errorf("work with %s: posts %v, %v\n%s", test.next, f.posts, err, log)
		}
	}
	f.info = info

	// Someone else approved between inspection and posting.
	approved := strings.Replace(good, "REVIEW_REQUIRED", "APPROVED", 1)
	f.pulls = []string{good, approved}
	_, log, err = runRound(t, f, c)
	if err != nil || len(f.posts) != 0 || log != "" {
		t.Fatalf("approved during check: %v, %v\n%s", f.posts, err, log)
	}

	f.pulls = []string{good, strings.ReplaceAll(good, head, sha2)}
	_, log, err = runRound(t, f, c)
	if err != nil || len(f.posts) != 0 || !strings.Contains(log, "moved") {
		t.Fatalf("push during check: %v, %v\n%s", f.posts, err, log)
	}

	f.pulls = []string{good, good}
	f.postErr = errors.New("network down test-token")
	_, log, err = runRound(t, f, c)
	if err != nil || !strings.Contains(log, "network down") || strings.Contains(log, "test-token") {
		t.Fatalf("failed approval: %v\n%s", err, log)
	}

	f.postErr = nil
	withRuleset := strings.Replace(good, classicDismissal, rulesetDismissal, 1)
	want := "api --hostname github.com --method POST repos/team/app/pulls/12/reviews -f event=APPROVE -f commit_id=" + head
	for _, test := range []struct{ after, warning string }{
		{strings.ReplaceAll(approved, head, sha2), "PR changed"},
		{`{"errors":[{"message":"try later"}]}`, "cannot verify"},
	} {
		trial := *f
		trial.posts = nil
		trial.pulls = []string{good, good, test.after}
		_, log, err := runRound(t, &trial, c)
		if err != nil || len(trial.posts) != 1 || trial.posts[0] != want ||
			!strings.Contains(log, "WARNING") || !strings.Contains(log, test.warning) || !strings.Contains(log, head) {
			t.Errorf("after posting: %v, %v\n%s", trial.posts, err, log)
		}
	}

	f.pulls = []string{withRuleset, withRuleset, approved}
	starts, log, err = runRound(t, f, c)
	if err != nil || len(starts) != 0 || len(f.posts) != 2 || f.posts[1] != want ||
		!strings.Contains(log, "approved "+head) || strings.Contains(log, "WARNING") || len(f.pulls) != 0 {
		t.Fatalf("retry: %v, %v, %v\n%s", starts, f.posts, err, log)
	}

	// Two approvals required, or our review dismissed: no repeat.
	f.pulls = []string{strings.ReplaceAll(good, "reviewplease", "hagos-bot")}
	_, log, err = runRound(t, f, c)
	if err != nil || len(f.posts) != 2 || !strings.Contains(log, "already reviewed") {
		t.Fatalf("already approved: %v, %v\n%s", f.posts, err, log)
	}

	t.Run("GitHub App", func(t *testing.T) {
		app := &fakeReviewApp{}
		trial := *f
		trial.posts, trial.calls, trial.app = nil, nil, app
		c := appReviewerConfig(t)
		trial.pulls = []string{good}
		t.Setenv("HAGOS_PLUGIN_ON", "false")
		var preview bytes.Buffer
		if err := run(t.Context(), trial.world(), []string{"check"}, &preview, &preview); err != nil ||
			!strings.Contains(preview.String(), "would approve "+head+" as app/hagos-bot") || app.opens != 0 {
			t.Fatalf("preview: %s, %v, app %+v", preview.String(), err, app)
		}
		if err := run(t.Context(), trial.world(), []string{"watch"}, &preview, &preview); err == nil {
			t.Fatal("watch while off")
		}
		t.Setenv("HAGOS_PLUGIN_ON", "true")

		app.err = errors.New("not installed")
		trial.pulls = []string{good}
		if _, log, err := runRound(t, &trial, c); err != nil || len(trial.posts) != 0 || !strings.Contains(log, "not installed") {
			t.Fatalf("missing installation: %v, %v, %s", trial.posts, err, log)
		}

		app.err = nil
		trial.pulls = []string{good, off}
		if _, log, err := runRound(t, &trial, c); err != nil || len(trial.posts) != 0 || !strings.Contains(log, "dismiss stale") {
			t.Fatalf("rules changed: %v, %v, %s", trial.posts, err, log)
		}

		trial.pulls = []string{good, good, good}
		_, log, err := runRound(t, &trial, c)
		if err != nil || !slices.Equal(trial.posts, []string{want}) || !strings.Contains(log, "GitHub still requires review") ||
			app.opens != 3 || !slices.Equal(app.tokens, []string{"team/app", "team/app", "team/app"}) ||
			trial.count("gh auth") != 0 || trial.count("gh api user") != 0 {
			t.Fatalf("App approval: %s, %v, posts %v, app %+v", log, err, trial.posts, app)
		}

		for _, author := range []string{"hagos-bot", "Hagos-Bot[bot]"} {
			trial.pulls = []string{strings.ReplaceAll(good, "reviewplease", author)}
			if _, log, err := runRound(t, &trial, c); err != nil || len(trial.posts) != 1 || !strings.Contains(log, "already reviewed") || app.opens != 3 {
				t.Errorf("repeat for %s: %v, %s", author, err, log)
			}
		}
	})

	// Even with the app missing, a merged PR must retire the record.
	f.repos = nil
	f.pulls = []string{strings.Replace(good, "OPEN", "MERGED", 1)}
	_, _, err = runRound(t, f, c)
	st, loadErr := loadState()
	if err != nil || loadErr != nil || len(st.Reviews) != 0 || len(f.posts) != 2 {
		t.Fatalf("after merge: %+v, %v, %v", st, err, loadErr)
	}
}

func TestApprovalWaitLog(t *testing.T) {
	const branch = "ripple/upgrade-test"
	task := reviewTask{App: "app", GitHub: "team/app", Packages: map[string]string{"ui": "1.2.3"}, Started: time.Now()}
	st := &state{Reviews: map[string]reviewTask{branch: task}}
	apps := map[string]use{"app": {repo: repo{Name: "app", Autonomy: "automerge"}}}
	c := cfg(t, `{"packages":["ui"],"approve_as":"hagos-bot"}`)
	f := &fake{}
	w := f.world()

	const noPR = `{"data":{"repository":{"defaultBranchRef":{"name":"main"},"pullRequests":{"nodes":[]}}}}`
	const approved = `{"data":{"repository":{"defaultBranchRef":{"name":"main"},"pullRequests":{"nodes":[{
		"number":12,"state":"OPEN","viewerDidAuthor":true,"headRefName":"` + branch + `","headRefOid":"` + sha1 + `",
		"baseRefName":"main","reviewDecision":"APPROVED","reviews":{"totalCount":1,"nodes":[
			{"author":{"login":"hagos-bot"},"state":"APPROVED","commit":{"oid":"` + sha1 + `"}}]}
	}]}}}}`
	waiting := strings.Replace(approved, "APPROVED", "REVIEW_REQUIRED", 1)
	for i, test := range []struct {
		pull  string
		check bool
		want  string
	}{
		{noPR, false, "waiting for a PR"},
		{noPR, false, ""},
		{noPR, true, "waiting for a PR"},
		{waiting, false, "dismiss stale"},
		{waiting, false, ""},
		{approved, false, ""},
		{approved, true, "already approved"},
		{strings.Replace(waiting, sha1, sha2, 1), false, "dismiss stale"},
	} {
		f.pulls = []string{test.pull}
		var log bytes.Buffer
		r := round{w: w, cfg: c, st: st, log: &log, dryRun: test.check}

		r.approvals(t.Context(), apps)

		if (test.want == "") != (log.Len() == 0) || !strings.Contains(log.String(), test.want) || len(f.posts) != 0 {
			t.Errorf("poll %d: want %q, got %q, posts %v", i, test.want, log.String(), f.posts)
		}
	}
}

func TestRulesReadError(t *testing.T) {
	task := reviewTask{App: "app", GitHub: "team/app", Packages: map[string]string{"ui": "1.2.3"}, Started: time.Now()}
	c := cfg(t, `{"packages":["ui"],"approve_as":"hagos-bot"}`)
	app := repo{Name: "app", Autonomy: "automerge"}
	apps := map[string]use{"app": {repo: app}}
	const partial = `{"data":{"repository":{"defaultBranchRef":{"name":"main"},"pullRequests":{"nodes":[{
		"number":12,"state":%q,"headRefName":"ripple/upgrade-test","baseRefName":"main","baseRef":null
	}]}}},"errors":[{"path":["repository","pullRequests","nodes",0,%s]}]}`

	for _, test := range []struct {
		state, path string
		keep        bool
		reason      string
	}{
		{"OPEN", `"baseRef","branchProtectionRule"`, true, "cannot read base branch rules"},
		{"MERGED", `"baseRef","rules","nodes",0,"parameters"`, false, ""},
		{"CLOSED", `"baseRef"`, false, ""},
		{"CLOSED", `"state"`, true, "cannot check PR"},
	} {
		f := &fake{pulls: []string{fmt.Sprintf(partial, test.state, test.path)}, pullErr: errors.New("gh: forbidden")}
		st := &state{Reviews: map[string]reviewTask{"ripple/upgrade-test": task}}
		var log bytes.Buffer
		r := round{w: f.world(), cfg: c, st: st, log: &log}

		r.approvals(t.Context(), apps)

		if (len(st.Reviews) != 0) != test.keep || !strings.Contains(log.String(), test.reason) || len(f.posts) != 0 {
			t.Errorf("%s %s: %d records, posts %v, log %s", test.state, test.path, len(st.Reviews), f.posts, log.String())
		}
	}
}

func TestApprovalAutonomyDoctor(t *testing.T) {
	f := setup(t)
	f.active, f.reviewer = "owner", "hagos-bot"
	f.origin = "git@github.com:team/app.git"
	f.repos = f.repos[1:2]
	c := cfg(t, approveConfig)
	w := f.world()

	for _, level := range []string{"local", "draft", "pr", "", "unknown"} {
		f.repos[0].Autonomy = level
		lines := doctor(t.Context(), w, c)

		i := slices.IndexFunc(lines, func(l doctorLine) bool { return strings.HasPrefix(l.Text, "delemarked:") })
		if i < 0 || f.count("gh api graphql") != 0 {
			t.Fatalf("autonomy %q: lines %v, calls %v", level, lines, f.calls)
		}
		line := lines[i]
		if level == "" || level == "unknown" {
			if line.OK || line.Fix == "" {
				t.Errorf("unrecognized autonomy %q: %+v", level, line)
			}
		} else if !line.OK || line.Fix != "" || !strings.Contains(line.Text, fmt.Sprintf("autonomy = %q", level)) ||
			!strings.Contains(line.Text, "automerge") {
			t.Errorf("autonomy %q should be informational: %+v", level, line)
		}
	}
}

func TestApprovalRulesDoctor(t *testing.T) {
	f := setup(t)
	f.origin = "git@github.com:team/app.git"
	f.active, f.reviewer = "owner", "hagos-bot"
	f.repos[1].Autonomy = "automerge"
	c := cfg(t, approveConfig)

	for _, test := range []struct {
		rule string
		ok   bool
	}{
		{classicDismissal, true},
		{rulesetDismissal, true},
		{`"branchProtectionRule":null,"rules":{"nodes":[]}`, false},
	} {
		f.pulls = []string{`{"data":{"r0":{"defaultBranchRef":{"name":"trunk",` + test.rule + `}}}}`}
		lines := doctor(t.Context(), f.world(), c)
		found := false
		for _, l := range lines {
			if strings.Contains(l.Text, "delemarked") && strings.Contains(l.Text, "trunk") {
				found = true
				if l.OK != test.ok || (!l.OK && !strings.Contains(l.Fix, "Dismiss stale")) {
					t.Errorf("rule %s: %+v", test.rule, l)
				}
			}
		}
		if !found || len(f.posts) != 0 {
			t.Fatalf("doctor: %+v, posts %v", lines, f.posts)
		}
	}
}

func TestDoctorRulesPartialAnswer(t *testing.T) {
	f := setup(t)
	f.origin = "git@github.com:team/app.git"
	f.pullErr = errors.New("gh: not found")
	f.pulls = []string{`{"data":{
		"r0":{"defaultBranchRef":{"name":"main",` + classicDismissal + `}},
		"r1":null
	},"errors":[{"path":["r1"],"message":"not found"}]}`}

	lines := f.world().doctorRules(t.Context(), []reviewRepo{{"app", "team/app"}, {"other", "team/other"}})
	if len(lines) != 2 || !lines[0].OK || lines[1].OK || !strings.Contains(lines[1].Text, "cannot read") {
		t.Fatalf("partial rules: %+v", lines)
	}
	if f.count("gh api graphql") != 1 {
		t.Fatalf("expected one batched lookup: %v", f.calls)
	}
}

func TestApprovalAccount(t *testing.T) {
	f := setup(t)
	f.active = "owner"
	c := cfg(t, approveConfig)
	for _, login := range []string{"Owner", "another", ""} {
		f.reviewer = login
		if _, err := f.world().reviewer(t.Context(), c.ApproveAs); err == nil || strings.Contains(err.Error(), "test-token") {
			t.Errorf("reviewer %q: %v", login, err)
		}
	}
	f.active = "HAGOS-BOT"
	if _, err := f.world().reviewer(t.Context(), c.ApproveAs); err == nil || !strings.Contains(err.Error(), "must differ") {
		t.Errorf("same login: %v", err)
	}
	f.active, f.reviewer = "owner", "hagos-bot"
	lines := doctor(t.Context(), f.world(), c)
	if last := lines[len(lines)-1]; !last.OK || !strings.Contains(last.Text, "hagos-bot") || len(f.posts) != 0 {
		t.Errorf("doctor: %+v, posts %v", lines, f.posts)
	}

	t.Setenv("HAGOS_PLUGIN_CONFIG", `{"approve_as":"--help"}`)
	if _, err := loadConfig(); err == nil {
		t.Error("accepted a flag as a login")
	}
}

func TestApprovalScope(t *testing.T) {
	f := setup(t)
	c := cfg(t, approveConfig)
	task := reviewTask{App: "delemarked", GitHub: "team/app", Packages: map[string]string{"@devmoods/ui": "2.24.0"}, Started: time.Now()}
	app := realWorld().scan(t.Context(), f.repos[1], c)
	if !task.allowed(c) {
		t.Fatal("expected a trusted upgrade")
	}
	st := &state{Reviews: map[string]reviewTask{"ripple/upgrade-test": task}}
	var log bytes.Buffer
	r := round{w: f.world(), st: st, cfg: c, log: &log}
	for _, level := range []string{"", "local", "draft", "pr", "unknown"} {
		app.Autonomy = level
		f.pulls = []string{`{"data":{"repository":{"defaultBranchRef":{"name":"main"},"pullRequests":{"nodes":[
			{"number":12,"state":"OPEN","baseRefName":"main","headRefName":"ripple/upgrade-test"}]}}}}`}
		log.Reset()
		r.approvals(t.Context(), map[string]use{task.App: app})
		if len(st.Reviews) != 1 || !strings.Contains(log.String(), "repo autonomy") || len(f.posts) != 0 {
			t.Errorf("autonomy %q: %v, posts %v, log %s", level, st.Reviews, f.posts, log.String())
		}
	}
	c.Repos = []string{"other"}
	if task.allowed(c) {
		t.Error("trusted an excluded app")
	}
	c.Repos = nil
	task.Packages["other"] = "1.0.0"
	if task.allowed(c) {
		t.Error("trusted mixed packages")
	}

	f.calls = nil
	r.cfg.ApproveAs = ""
	r.approvals(context.Background(), map[string]use{task.App: app})
	if len(st.Reviews) != 0 || len(f.calls) != 0 {
		t.Errorf("disabled approvals: %v, calls %v", st.Reviews, f.calls)
	}
}

func TestOnlyOneRippleWatch(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	first, err := lockWatch()
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if second, err := lockWatch(); err == nil {
		second.Close()
		t.Error("a second watch acquired the lock")
	}
}
