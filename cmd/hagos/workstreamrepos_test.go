package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/workstream"
)

// fakeFzf is an fzf that ticks what the test says, for a person at a
// terminal.
type fakeFzf struct {
	st   *streamTest
	dir  string
	path string // PATH before it
	was  func() bool
}

func (st *streamTest) fzf() *fakeFzf {
	st.t.Helper()
	f := &fakeFzf{st: st, dir: st.t.TempDir(), path: os.Getenv("PATH"), was: interactive}
	script := "#!/bin/sh\nd=" + config.ShellQuote(f.dir) + `
printf '%s\n' "$@" > "$d/args"
cat > "$d/list"
[ -f "$d/exit" ] && exit "$(cat "$d/exit")"
for name in $(cat "$d/ticks" 2>/dev/null); do grep "	$name[ 	]" "$d/list"; done
exit 0
`
	if err := os.WriteFile(filepath.Join(f.dir, "fzf"), []byte(script), 0o755); err != nil {
		st.t.Fatal(err)
	}
	st.t.Setenv("PATH", f.dir+":"+f.path)
	interactive = func() bool { return true }
	st.t.Cleanup(func() { interactive = f.was })
	return f
}

func (f *fakeFzf) gone() {
	interactive = f.was
	f.st.t.Setenv("PATH", f.path)
}

func (f *fakeFzf) write(name, text string) {
	f.st.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(text), 0o644); err != nil {
		f.st.t.Fatal(err)
	}
}

func (f *fakeFzf) read(name string) string {
	f.st.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		f.st.t.Fatal(err)
	}
	return string(data)
}

// guess is the list for goal, "[x] shop: why" for each repo with a reason,
// asked from the repo called here.
func (st *streamTest) guess(goal, here string) string {
	st.t.Helper()
	db, err := workstream.DB()
	if err != nil {
		st.t.Fatal(err)
	}
	cfg, err := config.Load(nil)
	if err != nil {
		st.t.Fatal(err)
	}
	a := &app{cfg: cfg, h: st.h}
	if here != "" {
		if a.r, err = git.Find(filepath.Join(st.repos, here)); err != nil {
			st.t.Fatal(err)
		}
	}
	guesses, err := a.guessRepos(db, goal, nil, true)
	if err != nil {
		st.t.Fatal(err)
	}

	var lines []string
	for _, g := range guesses {
		if g.why != "" {
			mark := map[bool]string{true: "x", false: " "}[g.ticked]
			lines = append(lines, fmt.Sprintf("[%s] %s: %s", mark, g.name, g.why))
		}
	}
	return strings.Join(lines, "\n")
}

func (st *streamTest) wantGuess(goal, here string, want ...string) {
	st.t.Helper()
	if got := st.guess(goal, here); got != strings.Join(want, "\n") {
		st.t.Errorf("the list for %q in %q:\n%s\nwant:\n%s", goal, here, got, strings.Join(want, "\n"))
	}
}

// change edits what is saved of a workstream.
func (st *streamTest) change(name string, f func(*workstream.Workstream)) {
	st.t.Helper()
	db, err := workstream.DB()
	if err != nil {
		st.t.Fatal(err)
	}
	if _, err := workstream.Update(db, name, func(w *workstream.Workstream) error { f(w); return nil }); err != nil {
		st.t.Fatal(err)
	}
}

func (st *streamTest) git(repo string, args ...string) {
	st.t.Helper()
	if _, err := git.Run(filepath.Join(st.repos, repo), args...); err != nil {
		st.t.Fatal(err)
	}
}

func TestNamedInGoal(t *testing.T) {
	book := &repoBook{
		repos: []config.KnownRepo{{Name: "shop", Path: "/r/shop"}, {Name: "shop-admin", Path: "/r/shop-admin"}, {Name: "ui", Path: "/r/ui"}, {Name: "tools", Path: "/r/github.com/acme/tools"}},
		slugs: []string{"acme/shop", "acme/admin", "acme/ui", ""},
	}
	for goal, want := range map[string]string{
		"pay with Vipps in the Shop, and `ui`":                          "shop ui",
		"the shop-admin needs a login":                                  "shop-admin",
		"the shop's button":                                             "shop",
		"a workshop for the guild":                                      "",
		"change src/ui/button.go":                                       "",
		"see https://github.com/acme/admin/issues/3 and shop":           "shop-admin shop",
		"fix acme/ui#12, then (https://github.com/acme/shop/pull/4).":   "ui shop",
		"https://github.com/other/shop/issues/1 is about something new": "",
		"do acme/tools":                                                 "tools",
		"fix SHOP-12":                                                   "shop",
		"use UTF-8":                                                     "",
		"":                                                              "",
	} {
		var got []string
		named, _ := book.namedIn(goal)
		for _, i := range named {
			got = append(got, book.repos[i].Name)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%q names %q, want %q", goal, got, want)
		}
	}
}

// What you chose for one workstream is ticked for the next, and what you
// took out or did not need is not.
func TestGuessFromWorkstreams(t *testing.T) {
	st := newStreamTest(t)
	st.wantGuess("a faster checkout", "shop", "[x] shop: you are in it")

	st.must("preview deploys for each PR", "-b", "previews", "--repos", "shop,deploy,ui", "--go")
	day := time.Date(2026, 12, 3, 12, 0, 0, 0, time.Local)
	st.change("previews", func(w *workstream.Workstream) { w.Created = day })
	const title = `"preview deploys for each PR" (Dec 3)`
	st.wantGuess("a faster checkout in shop", "", "[x] shop: named in the goal", "[x] deploy: with shop in "+title, "[x] ui: with shop in "+title)
	st.wantGuess("something else", "")
	st.wantGuess("Preview deploys, for each PR of ours", "",
		"[x] shop: in "+title+", a goal like this one", "[x] deploy: in "+title+", a goal like this one", "[x] ui: in "+title+", a goal like this one")

	// Taken off the list, and then ended with no work in deploy.
	st.must("rm", "ui")
	st.wantGuess("a faster checkout in shop", "", "[x] shop: named in the goal", "[x] deploy: with shop in "+title, "[ ] ui: not used in "+title)
	st.change("previews", func(w *workstream.Workstream) {
		w.Ended, w.Pieces = day, []workstream.Piece{{Repo: "shop", Status: "merged"}}
	})
	st.wantGuess("a faster checkout in shop", "", "[x] shop: named in the goal", "[ ] ui: not used in "+title, "[ ] deploy: not used in "+title)
	st.wantGuess("a faster rollout", "deploy", "[ ] deploy: you are in it, but did not use it in "+title)

	// A newer one counts more.
	st.must("one login for all", "-b", "login", "--repos", "shop,ui")
	st.change("login", func(w *workstream.Workstream) { w.Created = day.AddDate(0, 0, 2) })
	st.wantGuess("a faster checkout in shop", "", "[x] shop: named in the goal", `[x] ui: with shop in "one login for all" (Dec 5)`, "[ ] deploy: not used in "+title)

	st.refused("which one?", "forget")
	st.refused("no such workstream", "forget", "nope")
	st.must("forget", "login")
	st.must("forget", "previews")
	st.wantGuess("a faster checkout in shop", "", "[x] shop: named in the goal")
	if out := st.must("list"); !strings.Contains(out, "login") {
		t.Errorf("forget took the workstream away:\n%s", out)
	}
}

func TestGuessKnowsRepoAgain(t *testing.T) {
	st := newStreamTest(t)
	st.must("preview deploys", "-b", "previews", "--repos", "shop,deploy,ui")
	st.change("previews", func(w *workstream.Workstream) { w.Created = time.Date(2026, 12, 3, 12, 0, 0, 0, time.Local) })
	const why = `with shop in "preview deploys" (Dec 3)`

	// Another folder, name and owner.
	if err := os.Rename(filepath.Join(st.repos, "deploy"), filepath.Join(st.repos, "infra")); err != nil {
		t.Fatal(err)
	}
	st.git("infra", "remote", "set-url", "origin", "git@github.com:other/infra.git")
	st.git("infra", "commit", "-q", "--allow-empty", "-m", "later")
	st.wantGuess("fix shop", "", "[x] shop: named in the goal", "[x] infra: "+why, "[x] ui: "+why)

	// Gone, and another repo has its name.
	if err := os.RemoveAll(filepath.Join(st.repos, "ui")); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(st.repos, "init", "-q", "-b", "main", "other/ui"); err != nil {
		t.Fatal(err)
	}
	st.git("other/ui", "commit", "-q", "--allow-empty", "-m", "something new")
	st.git("other/ui", "remote", "add", "origin", "git@github.com:other/ui.git")
	st.wantGuess("fix shop", "", "[x] shop: named in the goal", "[x] infra: "+why)

	out := st.must("the same again", "-b", "again", "--like", "previews")
	if w := st.get("again"); workstream.Names(w.Repos) != "shop, infra" || w.Goal != "the same again" || w.Repos[1].GitHub != "other/infra" || !strings.Contains(out, "left out: ui") {
		t.Errorf("--like: %+v\n%s", w, out)
	}
}

// Two repos with the same folder name: Hagos cannot know which one you mean.
func TestGuessSameName(t *testing.T) {
	st := newStreamTest(t)
	for _, args := range [][]string{{"init", "-q", "-b", "main", "other/ui"}, {"-C", "other/ui", "commit", "-q", "--allow-empty", "-m", "another one"}} {
		if _, err := git.Run(st.repos, args...); err != nil {
			t.Fatal(err)
		}
	}
	st.git("other/ui", "remote", "add", "origin", "git@github.com:other/ui.git")

	const why = "named in the goal, but another repo has the same name"
	st.wantGuess("fix shop and ui", "", "[x] shop: named in the goal", "[ ] other/ui: "+why, "[ ] acme/ui: "+why)
	st.wantGuess("fix acme/ui", "", "[x] acme/ui: named in the goal")
	st.wantGuess("fix ui", "other/ui", "[x] other/ui: you are in it", "[ ] acme/ui: "+why)

	// Without a terminal it says what it leaves out, and what to give.
	st.refused("more than one has: other/ui, acme/ui. Say which with --repos", "fix the ui")
	out := st.must("fix shop and ui", "-b", "both")
	if w := st.get("both"); workstream.Names(w.Repos) != "shop" || !strings.Contains(out, "leaves out acme/ui: ") || !strings.Contains(out, "leaves out other/ui: ") {
		t.Errorf("%+v\n%s", w, out)
	}
	st.must("fix the ui", "-b", "one", "--repos", "acme/ui")
	if w := st.get("one"); w.Repos[0].Path != filepath.Join(st.repos, "ui") {
		t.Errorf("--repos acme/ui: %+v", w.Repos)
	}
	st.must("forget", "both")
	st.must("forget", "one")

	// An old name that fits both is no answer.
	book := newRepoBook([]config.KnownRepo{{Name: "ui", Path: filepath.Join(st.repos, "ui")}, {Name: "ui", Path: filepath.Join(st.repos, "other", "ui")}})
	if i := book.find(workstream.Repo{Name: "ui"}); i != -1 {
		t.Errorf("found number %d by a name two repos have", i)
	}
	if i := book.find(workstream.Repo{Name: "ui", GitHub: "other/ui"}); i != 1 {
		t.Errorf("found number %d by owner/name", i)
	}

	// Two clones of one repo have the same owner/name too.
	st.git("other/ui", "remote", "set-url", "origin", "git@github.com:acme/ui.git")
	first, second := filepath.Join(st.repos, "other", "ui"), filepath.Join(st.repos, "ui")
	st.wantGuess("fix the ui", "", "[ ] "+first+": "+why, "[ ] "+second+": "+why)
	st.must("fix the ui", "-b", "clone", "--repos", second)
	if w := st.get("clone"); w.Repos[0].Path != second {
		t.Errorf("--repos with a path: %+v", w.Repos)
	}
}

// Before there are workstreams, there are the agents that started others.
func TestGuessFromEvents(t *testing.T) {
	st := newStreamTest(t)
	n := 0
	start := func(repo, worktree, text string, labels map[string]string) {
		n++
		at := time.Now().Add(time.Duration(n-100) * time.Minute)
		logEvent(pluginEvent{ID: fmt.Sprintf("%d-a", at.UnixNano()), Type: "started", At: at, Repo: repo, Worktree: worktree, Task: &fleet.EventTask{Kind: "prompt", Text: text, Labels: labels}})
	}
	child := func(repo, worktree, parent string) {
		start(repo, worktree, "a part", map[string]string{parentLabel: parent})
	}
	today := time.Now().Add(-90 * time.Minute).Local().Format("Jan 2")

	start("acme/shop", "eng-1", "Pay with\nVipps everywhere", nil)
	child("acme/shop", "eng-1-tests", "eng-1") // the same repo
	st.wantGuess("fix shop", "", "[x] shop: named in the goal")
	child("acme/ui", "eng-1-ui", "eng-1")
	child("acme/gone", "eng-1-gone", "eng-1")
	why := fmt.Sprintf(`with shop in "Pay with Vipps everywhere" (%s)`, today)
	st.wantGuess("fix shop", "", "[x] shop: named in the goal", "[ ] ui: "+why)

	// The same when the goal is like the agent's.
	like := fmt.Sprintf(`in "Pay with Vipps everywhere" (%s), a goal like this one`, today)
	st.wantGuess("pay everywhere with Vipps", "", "[ ] shop: "+like, "[ ] ui: "+like)

	// Twice is no chance. The newer events name the parent's repo.
	start("deploy", "x", "a part", map[string]string{parentLabel: "eng-2", parentRepoLabel: "acme/shop"})
	start("acme/ui", "y", "a part", map[string]string{parentLabel: "eng-2", parentRepoLabel: "acme/shop"})
	why = fmt.Sprintf(`with shop in "eng-2" (%s)`, today)
	st.wantGuess("fix shop", "", "[x] shop: named in the goal", "[x] ui: "+why, "[ ] deploy: "+why)

	// The same change in many repos says nothing.
	for i := range pastMaxRepos {
		child(fmt.Sprintf("acme/r%d", i), "many", "bump")
		start("deploy", "z", "a part", map[string]string{parentLabel: "bump", parentRepoLabel: "acme/r0"})
	}
	st.wantGuess("fix deploy", "", "[x] deploy: named in the goal", "[ ] shop: "+strings.Replace(why, "shop", "deploy", 1), "[ ] ui: "+strings.Replace(why, "shop", "deploy", 1))
}

func TestPickReposInFzf(t *testing.T) {
	st := newStreamTest(t)
	st.must("preview deploys", "-b", "previews", "--repos", "shop,deploy")
	fzf := st.fzf()
	fzf.write("ticks", "ui shop")

	st.must("pay with vipps in shop", "-b", "vipps", "--go")
	w := st.get("vipps")
	if workstream.Names(w.Repos) != "shop, ui" || workstream.Names(w.Dropped) != "deploy" || w.Repos[1].Root == "" {
		t.Errorf("saved: %+v", w)
	}
	if args := fzf.read("args"); !strings.Contains(args, "--bind=load:pos(1)+select+pos(2)+select+first\n") {
		t.Errorf("fzf got:\n%s", args)
	}
	if list := fzf.read("list"); !strings.HasPrefix(list, "0\tshop  \tnamed in the goal\n1\tdeploy\twith shop in") || strings.Count(list, "\n") != 3 {
		t.Errorf("the list:\n%s", list)
	}
	// So the next time deploy is not ticked.
	if got := st.guess("fix shop", ""); !strings.Contains(got, "[ ] deploy: not used in \"pay with") || !strings.Contains(got, "[x] ui") {
		t.Errorf("after deploy was taken out:\n%s", got)
	}

	// An agent in a tab with a terminal gets no list: it would wait for ever.
	t.Setenv(agentEnvVar, "1")
	t.Setenv("HAGOS_WORKTREE", "eng-1")
	st.refused("--repos a,b", "a new thing")
	t.Setenv(agentEnvVar, "")
	t.Setenv("HAGOS_WORKTREE", "")

	fzf.write("ticks", "")
	if args := fzf.read("args"); !strings.Contains(args, "space:toggle+clear-query") {
		t.Errorf("a repo you searched for and took out comes back with Enter:\n%s", args)
	}
	st.refused("so say where", "a new thing", "--go")
	fzf.write("exit", "130")
	st.refused("nothing started", "a new thing")

	// A busy or full machine says no before you pick, not after.
	setLoad(t, 3)
	st.refused("this machine is busy", "a new thing")
	setLoad(t, 0)
	conf := filepath.Join(config.ConfigHome(), "config.toml")
	data, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, append(data, "\n[machines.local]\nmax_agents = 1\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(fzf.dir, "args")); err != nil {
		t.Fatal(err)
	}
	st.refused("this machine is full", "a new thing")
	if _, err := os.Stat(filepath.Join(fzf.dir, "args")); err == nil {
		t.Error("the list opened on a full machine")
	}

	db, _ := workstream.DB()
	if all, _ := workstream.List(db, true); len(all) != 2 {
		t.Errorf("a start that was stopped left something: %+v", all)
	}
}

func TestPickReposWithoutFzf(t *testing.T) {
	guesses := []repoGuess{{name: "shop", ticked: true, why: "named in the goal"}, {name: "ui", repo: config.KnownRepo{Path: "/r/ui"}}, {name: "deploy", ticked: true, why: "you are in it"}}
	for in, want := range map[string][]int{
		"\n":             {0, 2},
		"2, 3\n\n":       {0, 1},
		"1 3\n\n":        nil,
		"9 x 0\n2\n\r\n": {0, 1, 2},
	} {
		var out strings.Builder
		got, err := tickByNumber(strings.NewReader(in), &out, "a goal", guesses)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: %v, %v, want %v\n%s", in, got, err, want, out.String())
		}
		if !strings.Contains(out.String(), "   1  [x] shop    named in the goal\n   2  [ ] ui      /r/ui\n") {
			t.Errorf("the list:\n%s", out.String())
		}
	}
	if _, err := tickByNumber(strings.NewReader("2"), &strings.Builder{}, "a goal", guesses); err == nil {
		t.Error("input that ends is not a yes")
	}

	// An fzf that does not know the options is as none.
	st := newStreamTest(t)
	st.fzf().write("exit", "2")
	if _, err := tickInFzf(filepath.Join(strings.Split(os.Getenv("PATH"), ":")[0], "fzf"), "a goal", guesses); err != errFzfOld {
		t.Errorf("an old fzf: %v", err)
	}
}

func TestPickReposNoTerminal(t *testing.T) {
	st := newStreamTest(t)
	old := interactive
	interactive = func() bool { return false }
	t.Cleanup(func() { interactive = old })

	st.refused(`hagos workstream "goal" --repos a,b`, "a new thing")
	st.refused("--repos a,b", "a new thing in shop", "--go")
	out := st.must("a new thing in shop", "-b", "new")
	if w := st.get("new"); workstream.Names(w.Repos) != "shop" || !strings.Contains(out, "takes shop: named in the goal") {
		t.Errorf("%+v\n%s", w, out)
	}

	st.must("more of it", "-b", "more", "--like", "new", "--repos", "ui", "--go")
	if w := st.get("more"); workstream.Names(w.Repos) != "ui, shop" || len(w.Dropped) != 0 {
		t.Errorf("--like with --repos: %+v", w)
	}
	st.refused("no such workstream", "a new thing", "--like", "nope")

	// One whose repos are all gone, and one with a repo of another machine.
	if err := os.RemoveAll(filepath.Join(st.repos, "shop")); err != nil {
		t.Fatal(err)
	}
	st.refused("new has no repos that are here now (shop)", "a new thing", "--like", "new")
	st.change("new", func(w *workstream.Workstream) { w.Add(workstream.Repo{Name: "far"}) })
	st.must("a new thing", "-b", "newer", "--like", "new")
	if w := st.get("newer"); workstream.Names(w.Repos) != "far" {
		t.Errorf("--like with a repo of another machine: %+v", w)
	}
	st.refused("does not take --like", "list", "--like", "new")
	if err := startOptions(t, "do it", "--like", "new").checkWorkstreamFlags(); err == nil {
		t.Error("other commands take --like")
	}
}
