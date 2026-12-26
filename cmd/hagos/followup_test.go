package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// followUpTest has the repos shop, deploy and ui, a fake GitHub, and a start
// that only writes down its arguments and the files it got.
type followUpTest struct {
	t       *testing.T
	shop    string                 // the repo it runs in
	prs     map[string]*followUpPR // by URL
	diff    string
	started []string
	files   map[string]string // the attached files, by their extension
	fail    error             // what the start gives
	queue   bool              // the start puts the work in the queue
}

func newFollowUpTest(t *testing.T) *followUpTest {
	t.Helper()
	st := newStreamTest(t)
	t.Setenv(mux.BackendEnv, "plain")
	f := &followUpTest{t: t, shop: filepath.Join(st.repos, "shop"), prs: map[string]*followUpPR{}, diff: "+a line\n"}

	t.Chdir(f.shop)

	oldPR, oldDiff, oldStart := lookupFollowUpPR, prDiff, startWork
	t.Cleanup(func() { lookupFollowUpPR, prDiff, startWork = oldPR, oldDiff, oldStart })
	lookupFollowUpPR = func(url string) (*followUpPR, error) {
		if pr := f.prs[url]; pr != nil {
			return pr, nil
		}
		return nil, errors.New("no answer about " + url)
	}
	prDiff = func(string) (string, error) {
		if f.diff == "" {
			return "", errors.New("no diff today")
		}
		return f.diff, nil
	}
	startWork = func(argv []string) error {
		f.started, f.files = argv, map[string]string{}
		for _, p := range startOptions(t, argv...).attach {
			data, err := os.ReadFile(p)
			if err != nil {
				t.Error(err)
			}
			f.files[filepath.Ext(p)] = string(data)
		}
		if f.queue {
			if _, err := addToQueue(&queueItem{Added: time.Now(), Repo: "shop", Args: queueArgs(argv)}); err != nil {
				t.Error(err)
			}
		}
		return f.fail
	}
	return f
}

// merged is a merged PR of repo on the fake GitHub.
func (f *followUpTest) merged(repo string, n string) *followUpPR {
	url := "https://github.com/acme/" + repo + "/pull/" + n
	pr := &followUpPR{Body: "What it does.\n\n## Not a heading of ours", Branch: "you/tabs-ab12"}
	pr.Number, pr.URL, pr.State, pr.Title = 399, url, "MERGED", "Comments in tabs"
	f.prs[url] = pr
	return pr
}

// archive saves rec with a learned.md.
func (f *followUpTest) archive(rec archived) {
	f.t.Helper()
	dir := filepath.Join(archiveRoot(), rec.Repo, rec.Name+"-1")
	if err := os.MkdirAll(filepath.Join(dir, archiveFilesDir), 0o755); err != nil {
		f.t.Fatal(err)
	}
	rec.Files = []string{"learned.md"}
	data, _ := json.Marshal(rec)
	os.WriteFile(filepath.Join(dir, archiveRecord), data, 0o644)
	os.WriteFile(filepath.Join(dir, archiveFilesDir, "learned.md"), []byte("- run make check\n"), 0o644)
}

func (f *followUpTest) run(args ...string) error {
	f.t.Helper()
	f.started, f.files = nil, nil
	return run(args)
}

// kept are the files that wait for a start.
func (f *followUpTest) kept() []string {
	files, _ := filepath.Glob(filepath.Join(config.StateDir(), "phone-photos", "*"))
	return files
}

func tabsRecord() archived {
	return archived{Name: "tabs-ab12", Repo: "shop", GitHub: "acme/shop", Branch: "you/tabs-ab12", Machine: "mac", Removed: time.Now(),
		PR:           &archivedPR{Number: 399, URL: "https://github.com/acme/shop/pull/399", State: "MERGED"},
		Task:         &fleet.EventTask{Kind: "prompt", Text: "make the tabs"},
		YourMessages: []yourMessage{{Text: "no, use a menu\n# and not this"}},
		LastReply:    &infoReply{Text: "Done, with a menu."}}
}

func TestFollowUp(t *testing.T) {
	f := newFollowUpTest(t)
	f.merged("shop", "399")
	f.archive(tabsRecord())

	for _, ref := range []string{"399", "#399", "acme/shop#399", "https://github.com/acme/shop/pull/399/files", "tabs-ab12", "you/tabs-ab12"} {
		if err := f.run("-H", "codex", "--follow-up", ref, "--", "the comments", "--follow-up are lost"); err != nil {
			t.Fatalf("%s: %v", ref, err)
		}

		o := startOptions(t, f.started...)
		if o.followUp != "" || o.repo != "" || o.harness != "codex" || !slices.Equal(o.args, []string{"the comments", "--follow-up are lost"}) {
			t.Errorf("%s: started %q", ref, f.started)
		}
		if f.files[".diff"] != f.diff {
			t.Errorf("%s: diff %q", ref, f.files[".diff"])
		}
		for _, want := range []string{
			"# Earlier work: PR #399\n", "https://github.com/acme/shop/pull/399 (merged)", "`Caused by`",
			"\n> make the tabs\n", "\n> no, use a menu\n> # and not this\n", "\n> Done, with a menu.\n",
			"\n> - run make check\n", "\n> Comments in tabs\n>\n> What it does.\n>\n> ## Not a heading of ours\n",
		} {
			if !strings.Contains(f.files[".md"], want) {
				t.Errorf("%s: no %q in the notes:\n%s", ref, want, f.files[".md"])
			}
		}
		if left := f.kept(); len(left) != 0 {
			t.Errorf("%s: files left after the start: %v", ref, left)
		}
	}
}

// The files stay for work in the queue, and go when the start fails.
func TestFollowUpFiles(t *testing.T) {
	f := newFollowUpTest(t)
	f.merged("shop", "399")

	f.fail = errors.New("no such branch")
	if err := f.run("--follow-up=399", "fix it"); !errors.Is(err, f.fail) {
		t.Errorf("err %v", err)
	}
	if left := f.kept(); len(left) != 0 {
		t.Errorf("files left after a failed start: %v", left)
	}

	f.fail, f.queue = nil, true
	if err := f.run("--follow-up=399", "fix it"); err != nil {
		t.Fatal(err)
	}
	if left := f.kept(); len(left) != 2 {
		t.Errorf("files for the queued work: %v", left)
	}

	// -n writes none, and a question is still work.
	f.queue = false
	if err := f.run("-n", "--follow-up=399", "is it still broken?"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"--work", "-n", "is it still broken?"}; !slices.Equal(f.started, want) || len(f.kept()) != 2 {
		t.Errorf("-n: started %q, files %v", f.started, f.kept())
	}
}

// Without --repo, the new work starts in the repo of the earlier work.
func TestFollowUpRepo(t *testing.T) {
	f := newFollowUpTest(t)
	f.merged("ui", "399")
	f.archive(archived{Name: "colors", Repo: "deploy", GitHub: "acme/deploy", Removed: time.Now()})

	for ref, want := range map[string]string{"acme/ui#399": "ui", "colors": "deploy"} {
		if err := f.run("--follow-up", ref, "fix it"); err != nil {
			t.Fatal(err)
		}
		if o := startOptions(t, f.started...); o.repo != want {
			t.Errorf("%s: started %q, want it in %s", ref, f.started, want)
		}

		// Your --repo wins.
		if err := f.run("--repo", "shop", "--follow-up", ref, "fix it"); err != nil {
			t.Fatal(err)
		}
		if o := startOptions(t, f.started...); o.repo != "shop" {
			t.Errorf("%s with --repo: started %q", ref, f.started)
		}

		// And --here is the checkout you are in.
		if err := f.run("--here", "--follow-up", ref, "fix it"); err != nil {
			t.Fatal(err)
		}
		if o := startOptions(t, f.started...); o.repo != "" || !o.here {
			t.Errorf("%s with --here: started %q", ref, f.started)
		}
	}

	// A number is a PR of --repo, or of the repo you are in.
	if err := f.run("--repo", "ui", "--follow-up", "399", "fix it"); err != nil {
		t.Error(err)
	}
	t.Chdir(t.TempDir())
	for ref, want := range map[string]string{"399": "which repo is PR #399 in?", "acme/other#399": "is not among your repos"} {
		if err := f.run("--follow-up", ref, "fix it"); err == nil || !strings.Contains(err.Error(), want) || f.started != nil {
			t.Errorf("%s outside a repo: err %v, started %q", ref, err, f.started)
		}
	}

	// Two checkouts of it: you must say which.
	second := filepath.Join(filepath.Dir(f.shop), "work", "ui")
	for _, args := range [][]string{{"init", "-q", "-b", "main", second}, {"-C", second, "remote", "add", "origin", "git@github.com:acme/ui.git"}} {
		if _, err := git.Run(f.shop, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.run("--follow-up", "acme/ui#399", "fix it"); err == nil || !strings.Contains(err.Error(), "more than one checkout") {
		t.Errorf("two checkouts: err %v, started %q", err, f.started)
	}
}

func TestFollowUpWithLess(t *testing.T) {
	f := newFollowUpTest(t)

	// No answer from GitHub and no record: there is nothing to go on from.
	if err := f.run("--follow-up", "399", "fix it"); err == nil || f.started != nil {
		t.Errorf("nothing known: err %v, started %q", err, f.started)
	}

	// With a record that is enough, also without the diff.
	f.archive(tabsRecord())
	f.diff = ""
	if err := f.run("--follow-up", "399", "fix it"); err != nil {
		t.Fatal(err)
	}
	if notes := f.files[".md"]; len(f.files) != 1 || !strings.Contains(notes, "> make the tabs") || !strings.Contains(notes, "gh pr diff https://github.com/acme/shop/pull/399") {
		t.Errorf("without GitHub: %q", f.files)
	}

	// The archive can have it as open: the agent must know that.
	rec := tabsRecord()
	rec.PR.State = "OPEN"
	f.archive(rec)
	if err := f.run("--follow-up", "399", "fix it"); err != nil {
		t.Fatal(err)
	}
	if notes := f.files[".md"]; !strings.Contains(notes, "(open when its worktree was removed, and GitHub did not answer now") || strings.Contains(notes, "finished") {
		t.Errorf("open in the archive:\n%s", notes)
	}

	// A diff that is too big stays out.
	f.merged("ui", "399")
	f.diff = strings.Repeat("+x\n", followUpDiffMax)
	if err := f.run("--follow-up", "acme/ui#399", "fix it"); err != nil {
		t.Fatal(err)
	}
	if notes := f.files[".md"]; len(f.files) != 1 || !strings.Contains(notes, "> What it does.") || strings.Contains(notes, "make the tabs") {
		t.Errorf("the PR only: %q", f.files)
	}

	// Work with no PR: the notes say that its change is gone, or where it is.
	f.archive(archived{Name: "nopr", Repo: "shop", Machine: "mac", SavedWork: "refs/hagos/destroyed/nopr", Removed: time.Now(), Task: &fleet.EventTask{Kind: "github", ID: "#12", Text: "the text of a stranger"}})
	if err := f.run("--follow-up", "nopr", "fix it"); err != nil {
		t.Fatal(err)
	}
	notes := f.files[".md"]
	if !strings.Contains(notes, "It had no PR") || !strings.Contains(notes, "refs/hagos/destroyed/nopr") || !strings.Contains(notes, "> GitHub issue #12.") || strings.Contains(notes, "stranger") {
		t.Errorf("no PR:\n%s", notes)
	}
}

func TestFollowUpRefuses(t *testing.T) {
	f := newFollowUpTest(t)
	t.Setenv("HAGOS_MACHINES", "")
	f.merged("shop", "399").State = "OPEN"

	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--follow-up", "399", "fix it"}, "hagos -b 'you/tabs-ab12' --base 'origin/you/tabs-ab12'"},
		{[]string{"--follow-up", "399"}, "say what is wrong"},
		{[]string{"--follow-up", "", "fix it"}, "needs a PR"},
		{[]string{"--follow-up", "nothing", "fix it"}, "nothing in the archive is called nothing"},
		{[]string{"--follow-up", "tabs@nope", "fix it"}, "no machine called"},
		{[]string{"--follow-up", "399", "list"}, "not for hagos list"},
		{[]string{"--follow-up", "399", "drafts", "list"}, "not for hagos drafts"},
		{[]string{"--follow-up", "399", "ws", "a new goal"}, "not for hagos ws"},
		{[]string{"--ask", "--follow-up", "399", "is it?"}, "--follow-up means nothing there"},
	} {
		if err := f.run(c.args...); err == nil || !strings.Contains(err.Error(), c.want) || f.started != nil {
			t.Errorf("%q: err %v, started %q", c.args, err, f.started)
		}
	}
	if o := startOptions(t, "drafts", "start", "3", "--follow-up", "399"); o.checkFollowUp() != nil {
		t.Error("a draft cannot start with --follow-up")
	}
}

// From an agent's tab it is a child like any other, once.
func TestFollowUpFromAgent(t *testing.T) {
	f := newFollowUpTest(t)
	f.merged("shop", "399")
	t.Setenv("HAGOS_WORKTREE", "eng-1")
	t.Setenv(agentEnvVar, "1")
	t.Setenv(autonomyEnv, "pr")

	if err := f.run("--follow-up", "399", "fix it"); err != nil {
		t.Fatal(err)
	}
	argv, err := childArgs(f.started, startOptions(t, f.started...))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(strings.Join(argv, " "), "parent=eng-1"); n != 1 {
		t.Errorf("%d parent labels: %q", n, argv)
	}

	t.Setenv(maxChildrenEnv, "0")
	if err := f.run("--follow-up", "399", "fix it"); err == nil || f.started != nil {
		t.Errorf("max_children = 0: err %v, started %q", err, f.started)
	}
}

// A repo that moved on GitHub has its old name in the records.
func TestRecordOfPR(t *testing.T) {
	pr := func(slug string) *archivedPR {
		return &archivedPR{Number: 7, URL: "https://github.com/" + slug + "/pull/7"}
	}
	all := []archived{
		{Name: "other", Branch: "you/x", PR: pr("acme/api")},
		{Name: "fanout", Repo: "ui", Branch: "you/fix-ab12", PR: pr("acme/ui")},
		{Name: "moved", Repo: "shop", Branch: "you/fix-ab12", PR: pr("old/webshop")},
		{Name: "nopr", Branch: "you/fix-ab12"},
	}
	if rec := recordOfPR(all, "acme/shop", 7, "you/fix-ab12"); rec == nil || rec.Name != "moved" {
		t.Errorf("moved repo: %+v", rec)
	}
	if rec := recordOfPR(all, "acme/shop", 7, ""); rec != nil {
		t.Errorf("another repo's PR 7: %+v", rec)
	}
	if rec := recordOfPR(all, "Acme/API", 7, "you/fix-ab12"); rec == nil || rec.Name != "other" {
		t.Errorf("the name goes first: %+v", rec)
	}
}

// What gh answers fits followUpPR.
func TestLookupFollowUpPR(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$3" in
*/8) echo "GraphQL: Could not resolve to a PullRequest" >&2; exit 1;;
esac
echo '{"number":7,"url":"'"$3"'","state":"MERGED","title":"T","body":"B","headRefName":"you/x","isCrossRepository":true,"mergedAt":"2026-12-24T10:00:00Z"}'
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	pr, err := lookupFollowUpPR("https://github.com/o/r/pull/7")
	if err != nil {
		t.Fatal(err)
	}
	if pr.Number != 7 || pr.State != "MERGED" || pr.Branch != "you/x" || !pr.Fork || !strings.HasPrefix(pr.ended(), "merged 2026-12-2") {
		t.Errorf("pr %+v", pr)
	}
	if _, err := lookupFollowUpPR("https://github.com/o/r/pull/8"); err == nil || !strings.Contains(err.Error(), "Could not resolve") {
		t.Errorf("err %v", err)
	}
}
