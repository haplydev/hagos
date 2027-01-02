package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// worktreeConfigEnv is a repo with a worktree and auto_pr_feedback = true in
// the home config.
func worktreeConfigEnv(t testing.TB) (primary, wt string, run func(dir string, args ...string)) {
	t.Helper()
	gitTestEnv(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	home := os.Getenv("XDG_CONFIG_HOME")
	os.MkdirAll(filepath.Join(home, "hagos"), 0o755)
	os.WriteFile(filepath.Join(home, "hagos", "config.toml"), []byte("auto_pr_feedback = true\nauto_review_rounds = 1\n[env]\nA = \"home\"\nB = \"home\"\n"), 0o644)
	primary, wt, run = gitRepoWithOrigin(t)
	// As git names them: a temp folder is behind a link on macOS.
	primary, _ = filepath.EvalSymlinks(primary)
	wt, _ = filepath.EvalSymlinks(wt)
	return primary, wt, run
}

// writeSettings writes the saved options of a worktree.
func writeSettings(t *testing.T, wt, text string) {
	t.Helper()
	file := config.WorktreeConfigFile(wt)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func startOptions(t *testing.T, argv ...string) options {
	t.Helper()
	o, err := parseArgs(argv)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestParseSetting(t *testing.T) {
	o := startOptions(t, "-c", "auto_review=false", "-c", "auto_review_rounds=2", "-c", `auto_ship="draft"`,
		"-c", `pr_feedback_bots=["coderabbitai"]`, "-c", "review_harness=codex", "-c", "copy=[]",
		"-c", `env.A="x=y"`, "-c", "env.B='1'", "-c", "base=origin/main", "-b", "x")
	want := map[string]any{"auto_review": false, "auto_review_rounds": int64(2), "auto_ship": "draft",
		"pr_feedback_bots": []any{"coderabbitai"}, "review_harness": "codex", "copy": []any{},
		"env": map[string]any{"A": "x=y", "B": "1"}, "base": "origin/main"}
	if !reflect.DeepEqual(o.set, want) {
		t.Errorf("set = %#v\nwant  %#v", o.set, want)
	}
	for _, bad := range []string{"auto_review", "=x", "Auto=1", "copy=[", "env.A=two words", "base=",
		"auto_review=false\nplugins.x.on=true", "env.A=1\nB=2"} {
		if o, err := parseArgs([]string{"-c", bad}); err == nil {
			t.Errorf("-c %q gave %v, want an error", bad, o.set)
		}
	}
}

func TestSettingsRefused(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	r, _ := git.Find(wt)
	for _, kv := range []string{"plugins.slack.on=true", "machines.vm-1.max_agents=1", `repos_dirs=["~/x"]`, "default_repo=x", "repo_routes.cart=app",
		"new_repos_dir=x", "worktree_dir=x", "loops.ux.on=true", "proxy_port=1", "https_port=1", "account=work", "default_machine=vm-1",
		"repos.x.auto_review=true", "path=x", "backend=rex", "env_file=x"} {
		key, _, _ := strings.Cut(kv, "=")
		key, _, _ = strings.Cut(key, ".")
		o := startOptions(t, "-c", kv)
		if _, err := o.startConfig(r); err == nil || !strings.Contains(err.Error(), key+" belongs in the home config") {
			t.Errorf("-c %s: %v", kv, err)
		}
		// Nor in the file itself.
		text, _ := config.SettingsTOML(o.set)
		writeSettings(t, wt, text)
		if _, err := config.Load(r); err == nil || !strings.Contains(err.Error(), config.WorktreeConfigFile(wt)+": "+key+" belongs") {
			t.Errorf("the saved file with %s: %v", kv, err)
		}
	}
	// The names removed in #146 are unknown keys too.
	for _, kv := range []string{"nope=1", "auto_review=fales", "auto_ship=maybe", "agent=codex", "review_agent=codex", "pr_feedback=true", "push_url=x", "digest.at=[]"} {
		if _, err := startOptions(t, "-c", kv).startConfig(r); err == nil || !strings.HasPrefix(err.Error(), "-c: ") {
			t.Errorf("-c %s: %v", kv, err)
		}
	}
}

// Only new work takes -c, and not in a checkout that is there already.
func TestSettingsOnlyForNewWork(t *testing.T) {
	worktreeConfigEnv(t)
	for _, argv := range [][]string{{"-c", "auto_review=false", "list"}, {"review", "x", "-c", "review_harness=codex"}, {"-c", "auto_review=false", "doctor"},
		{"--here", "-c", "auto_review=false", "fix it"}} {
		if err := run(argv); err == nil || !strings.HasPrefix(err.Error(), "-c ") {
			t.Errorf("run %v = %v, want it refused", argv, err)
		}
	}
}

func TestWorktreeLayer(t *testing.T) {
	primary, wt, run := worktreeConfigEnv(t)
	other := filepath.Join(primary, ".worktrees", "other")
	run(primary, "worktree", "add", "-q", "-b", "you/other", other)
	os.WriteFile(filepath.Join(primary, ".hagos.toml"), []byte("auto_review_rounds = 2\nauto_review = true\n[env]\nB = \"repo\"\n"), 0o644)
	r, _ := git.Find(wt)

	o := startOptions(t, "-c", "auto_pr_feedback=false", "-c", "auto_review_rounds=3", "-c", "env.C=wt", "-b", "you/feat")
	cfg, err := o.startConfig(r)
	if err != nil || cfg.AutoPRFeedback || cfg.AutoRounds != 3 {
		t.Fatalf("startConfig: %v, feedback %v, rounds %d", err, cfg.AutoPRFeedback, cfg.AutoRounds)
	}
	a := &app{o: o, r: r, cfg: cfg}
	if err := a.saveSettings(wt); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(config.WorktreeConfigFile(wt)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the file others can read: %v, %v", info, err)
	}

	// The watch service: this worktree's options, and only here.
	target := func(path string) *target {
		t.Helper()
		tg, err := targetFor(mux.Workspace{Worktree: &mux.WorkspaceWorktree{CheckoutPath: path, IsLinked: true}})
		if err != nil {
			t.Fatal(err)
		}
		return tg
	}
	got := target(wt).cfg
	if got.AutoPRFeedback || got.AutoRounds != 3 || !got.AutoReview {
		t.Errorf("worktree: feedback %v, rounds %d, review %v; want false, 3 and true", got.AutoPRFeedback, got.AutoRounds, got.AutoReview)
	}
	if want := map[string]string{"A": "home", "B": "repo", "C": "wt"}; !reflect.DeepEqual(got.Env, want) {
		t.Errorf("env = %v, want %v", got.Env, want)
	}
	if last := got.Sources[len(got.Sources)-1]; last != config.WorktreeConfigFile(wt) || len(got.Sources) != 3 {
		t.Errorf("sources = %v", got.Sources)
	}
	for _, path := range []string{other, primary} {
		if got := target(path).cfg; !got.AutoPRFeedback || got.AutoRounds != 2 || got.Env["C"] != "" {
			t.Errorf("%s: feedback %v, rounds %d, env %v", path, got.AutoPRFeedback, got.AutoRounds, got.Env)
		}
	}

	// hagos config in the worktree lists the file.
	a = &app{r: r, cfg: got}
	if out := captureStdout(t, func() { _ = a.configCmd(nil) }); !strings.Contains(out, config.Tilde(config.WorktreeConfigFile(wt))+"\n") ||
		!strings.Contains(out, "auto_review_rounds = 3\n") {
		t.Errorf("config:\n%s", out)
	}
	// A list of other checkouts from here does not use them.
	if pr, _ := git.Find(primary); !a.cfgFor(pr).AutoPRFeedback {
		t.Error("cfgFor gave the main checkout this worktree's options")
	}

	// Another start here keeps what is there, and new work from inside the
	// worktree does not take it over.
	again := startOptions(t, "-c", "auto_review=false", "-c", "env.D=x", "--ship", "--draft")
	if cfg, err = again.startConfig(r); err != nil || !cfg.AutoPRFeedback || cfg.AutoRounds != 2 {
		t.Errorf("new work in a worktree: %v, feedback %v, rounds %d", err, cfg.AutoPRFeedback, cfg.AutoRounds)
	}
	if err := (&app{o: again, r: r, cfg: cfg}).saveSettings(wt); err != nil {
		t.Fatal(err)
	}
	got = target(wt).cfg
	if got.AutoPRFeedback || got.AutoReview || got.AutoRounds != 3 || got.Env["C"] != "wt" || got.Env["D"] != "x" || got.AutoShip != "draft" {
		t.Errorf("after a second start: %+v", got)
	}
	// --here works in this worktree, so it follows them.
	if cfg, err := (options{here: true}).startConfig(r); err != nil || cfg.AutoPRFeedback {
		t.Errorf("--here: %v, feedback %v", err, cfg.AutoPRFeedback)
	}

	// A file that does not load says which one it is.
	writeSettings(t, wt, "auto_review = \n")
	if _, err := config.Load(r); err == nil || !strings.Contains(err.Error(), config.WorktreeConfigFile(wt)) {
		t.Errorf("broken file: %v", err)
	}
}

// The agent and the branch write in the worktree, and options can be
// commands that run outside its sandbox. So nothing there sets options.
func TestNoOptionsFromTheWorktree(t *testing.T) {
	_, wt, run := worktreeConfigEnv(t)
	r, _ := git.Find(wt)
	bad := "teardown = [\"touch x\"]\nreview_args = [\"--dangerous\"]\nauto_merge = true\n"
	check := func(what string) {
		t.Helper()
		tg, err := targetFor(mux.Workspace{Worktree: &mux.WorkspaceWorktree{CheckoutPath: wt, IsLinked: true}})
		if err != nil {
			t.Fatal(err)
		}
		if c := tg.cfg; len(c.Teardown) > 0 || len(c.ReviewArgs) > 0 || c.AutoMerge {
			t.Errorf("%s set teardown %v, review_args %v, auto_merge %v", what, c.Teardown, c.ReviewArgs, c.AutoMerge)
		}
	}
	for _, name := range []string{".hagos/config.toml", "hagos.toml", ".hagos.toml", filepath.Base(config.WorktreeConfigFile(wt)), "worktrees/" + filepath.Base(config.WorktreeConfigFile(wt))} {
		git.WriteIn(wt, name, []byte(bad), 0o644)
	}
	check("a file the agent wrote")
	run(wt, "add", "-f", ".")
	run(wt, "commit", "-qm", "sneaky")
	check("a file of the branch")

	// Nor does one that is saved for real end up in the worktree.
	o := startOptions(t, "-c", "auto_review=false")
	if err := (&app{o: o, r: r}).saveSettings(wt); err != nil {
		t.Fatal(err)
	}
	if out := gitOut(t, wt, "status", "--porcelain", "--ignored"); out != "" {
		t.Errorf("saved in the worktree: %q", out)
	}
}

// Options that do not load must not keep you from removing the worktree.
func TestBrokenWorktreeOptions(t *testing.T) {
	primary, wt, _ := worktreeConfigEnv(t)
	t.Setenv("PATH", gitOnlyPath(t))
	os.WriteFile(filepath.Join(primary, ".hagos.toml"), []byte("teardown = [\"true\"]\n"), 0o644)
	r, _ := git.Find(wt)
	for _, text := range []string{"auto_review = \n", "teardown = [\"false\"]\nnope = 1\n"} {
		writeSettings(t, wt, text)
		cfg, err := config.Load(r)
		if !config.IsWorktreeConfigError(err) || !slices.Equal(cfg.Teardown, []string{"true"}) {
			t.Errorf("%q: %v, teardown %v; want the repo's config", text, err, cfg.Teardown)
		}
	}
	a := &app{cfg: config.Default(), h: gcMux{}, o: options{dryRun: true}}
	if _, err := a.resolve(wt); err == nil {
		t.Error("resolve took a worktree whose options do not load")
	}
	out := captureStdout(t, func() {
		if err := a.destroy([]string{wt}); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(out, `run teardown ["true"]`) {
		t.Errorf("destroy: %s", out)
	}
	a = &app{r: r, cfg: config.Default(), h: gcMux{}}
	remove, keep := a.gcPlan(gcScope{})
	if len(remove) != 0 || len(keep) != 1 || !strings.Contains(keep[0].reason, "do not load") {
		t.Errorf("gc: remove %v, keep %v", remove, keep)
	}

	// The watch service tells you, once.
	_, err := config.Load(r)
	var told int
	for range 3 {
		out := captureStdout(t, func() { a.tellBroken(wt, err) })
		if strings.Contains(out, "do not load") {
			told++ // on Linux one notification prints two lines
		}
	}
	if told != 1 {
		t.Errorf("told %d times, want once", told)
	}

	// A folder there goes too.
	os.Remove(config.WorktreeConfigFile(wt))
	os.MkdirAll(filepath.Join(config.WorktreeConfigFile(wt), "x"), 0o755)
	if _, err := config.Load(r); !config.IsWorktreeConfigError(err) {
		t.Errorf("a folder: %v", err)
	}
	if err := config.ForgetSettings(wt); err != nil {
		t.Error(err)
	}
	if _, err := config.Load(r); err != nil {
		t.Error(err)
	}
}

// The options go with the worktree, so a new one by the same path has none.
func TestSettingsGoWithTheWorktree(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	t.Setenv("HOME", t.TempDir()) // agents keep which folders they trust there
	r, _ := git.Find(wt)
	writeSettings(t, wt, "auto_review = true\n")
	a := &app{h: gcMux{}}
	captureStdout(t, func() {
		if err := a.removeWorktree(&target{repo: r, cfg: config.Default(), path: wt, branch: r.Branch}, false, "test"); err != nil {
			t.Error(err)
		}
	})
	if _, err := os.Stat(config.WorktreeConfigFile(wt)); !os.IsNotExist(err) {
		t.Errorf("the options are left: %v", err)
	}
}

// On a worktree that is there, --model is for its own harness.
func TestReuseChecksModel(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	writeSettings(t, wt, "harness = \"codex\"\n")
	r, _ := git.Find(wt)
	for model, ok := range map[string]bool{"openai/gpt-5.2-codex": true, "anthropic/opus": false} {
		o := startOptions(t, "-m", model, "-c", "auto_review=true", "-b", "you/feat", "-n")
		cfg, err := o.startConfig(r)
		if err != nil {
			t.Fatal(err)
		}
		a := &app{o: o, r: r, cfg: cfg, h: gcMux{}}
		captureStdout(t, func() { err = a.launch(Task{}) })
		if (err == nil) != ok {
			t.Errorf("--model %s in a codex worktree: %v", model, err)
		}
		// Without -n it stops before anything is saved or opened (gcMux
		// would panic).
		if !ok {
			a.o.dryRun = false
			if err := a.launch(Task{}); err == nil {
				t.Errorf("--model %s started", model)
			}
			if got, _ := config.Load(r); got.AutoReview {
				t.Error("saved -c of a start that was refused")
			}
		}
	}
}

// --detach checks --model at once only when it is sure which harness the
// work gets.
func TestDetachChecksModel(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	t.Setenv("HAGOS_MACHINE", "mac")
	t.Setenv("HAGOS_MACHINES", "[]")
	r, _ := git.Find(wt)
	check := func(vm, ok bool, argv ...string) {
		t.Helper()
		o := startOptions(t, argv...)
		cfg, err := o.startConfig(r)
		if err != nil {
			t.Fatal(err)
		}
		if vm {
			cfg.Machines = map[string]config.MachineConfig{"vm-1": {Target: "vm-1"}}
		}
		if err := (&app{o: o, r: r, cfg: cfg}).checkDetach(); (err == nil) != ok {
			t.Errorf("%v (other machine: %v) = %v, want ok %v", argv, vm, err, ok)
		}
	}
	const codex, claude = "openai/gpt-5.2-codex", "anthropic/opus"

	// No worktree has another harness: a task is for the repo's.
	check(false, true, "-m", claude, "fix it")
	check(false, false, "-m", codex, "fix it")

	writeSettings(t, wt, "harness = \"codex\"\n")
	check(false, true, "-m", codex, "-c", "branch_prefix=you/", "-b", "feat")
	check(false, true, "-m", codex, "-b", "you/feat")
	check(false, false, "-m", claude, "-b", "you/feat")
	check(false, false, "-m", codex, "-b", "you/new")
	check(false, true, "-m", codex, "fix it") // may reopen you/feat
	check(false, false, "-m", codex, "-H", "claude-code", "fix it")
	check(false, false, "-m", codex, "-c", "harness=claude-code", "-b", "you/feat")

	// It may go to another machine, whose worktrees we do not know.
	check(true, true, "-m", claude, "-b", "you/feat", "--on", "vm-1")
	check(true, true, "-m", claude, "-b", "you/feat")
	check(true, false, "-m", claude, "-b", "you/feat", "--on", "local")
	check(true, false, "-m", codex, "-H", "claude-code", "--on", "vm-1", "fix it")
	writeSettings(t, wt, "nope = 1\n")
	check(true, true, "-m", claude, "-b", "you/feat", "--on", "vm-1")
	check(false, false, "-m", claude, "-b", "you/feat")
}

// gc reads the options of each worktree, and not those of the one it runs in.
func TestGCWorktreeConfig(t *testing.T) {
	primary, wt, run := worktreeConfigEnv(t)
	t.Setenv("PATH", gitOnlyPath(t))
	other := filepath.Join(primary, ".worktrees", "other")
	run(primary, "worktree", "add", "-q", "-b", "you/other", other)
	writeSettings(t, wt, "teardown = [\"true\"]\nauto_gc = true\n")
	r, _ := git.Find(wt)
	cfg, err := config.Load(r)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{r: r, cfg: cfg, h: gcMux{}}
	remove, _ := a.gcPlan(gcScope{})
	got := map[string]int{}
	for _, it := range remove {
		got[filepath.Base(it.t.path)] = len(it.t.cfg.Teardown)
	}
	if want := map[string]int{"feat": 1, "other": 0}; !reflect.DeepEqual(got, want) {
		t.Errorf("teardown commands = %v, want %v", got, want)
	}
	remove, _ = a.gcPlan(gcScope{want: func(c config.Config) bool { return c.AutoGC }})
	if len(remove) != 1 || filepath.Base(remove[0].t.path) != "feat" {
		t.Errorf("auto gc: %v, want only feat", remove)
	}
}

type gcMux struct{ mux.Mux }

func (gcMux) Workspaces() ([]mux.Workspace, error) { return nil, nil }
func (gcMux) Agents() ([]mux.Agent, error)         { return nil, nil }

// gitOnlyPath is a PATH without gh, so nothing asks GitHub.
func gitOnlyPath(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	for p := range strings.SplitSeq(os.Getenv("PATH"), ":") {
		if _, err := os.Stat(filepath.Join(p, "git")); err == nil {
			if err := os.Symlink(filepath.Join(p, "git"), filepath.Join(dir, "git")); err != nil {
				t.Fatal(err)
			}
			return dir
		}
	}
	t.Skip("no git")
	return ""
}

// Queued work, and work for another machine, keeps its -c.
func TestSettingsInQueue(t *testing.T) {
	log := fakeStarts(t)
	argv := []string{"-r", "myapp", "--detach", "--on=local", "-c", "auto_pr_feedback=false", "-c", "pr_feedback_bots=[\"x\"]", "--", "fix", "it"}
	want := []string{"-c", "auto_pr_feedback=false", "-c", "pr_feedback_bots=[\"x\"]", "--", "fix", "it"}
	if got := queueArgs(argv); !reflect.DeepEqual(got, want) {
		t.Errorf("queueArgs = %q, want %q", got, want)
	}
	if got := fleet.ForwardArgs([]string{"--on", "vm-1", "-c", "auto_review=false", "fix"}, ""); !reflect.DeepEqual(got, []string{"-c", "auto_review=false", "fix"}) {
		t.Errorf("forwardArgs = %q", got)
	}

	a := &app{o: startOptions(t, argv...), h: agentsMux{}}
	captureStdout(t, func() {
		if err := a.enqueue(argv, "myapp", "", &fleet.NoRoomError{Msg: "full"}); err != nil {
			t.Fatal(err)
		}
	})
	if it := testQueue(t).Items[0]; !reflect.DeepEqual(it.Args, want) || it.Task != "fix it" {
		t.Errorf("queued: %+v", it)
	}
	(&queueRunner{a: a}).startNext()
	data, _ := os.ReadFile(log)
	if !strings.Contains(string(data), "auto_pr_feedback=false") {
		t.Errorf("the start did not get -c: %s", data)
	}
}

// The PR comment check skips the worktree, and looks at the other one.
func TestPRFeedbackPerWorktree(t *testing.T) {
	primary, wt, run := worktreeConfigEnv(t)
	other := filepath.Join(primary, ".worktrees", "other")
	run(primary, "worktree", "add", "-q", "-b", "you/other", other)
	writeSettings(t, wt, "auto_pr_feedback = false\n")
	// A gh that notes where it was run.
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "gh")
	os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\npwd >> "+log+"\necho '[]'\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	a := &app{h: gcMux{}}
	var wss []mux.Workspace
	for _, p := range []string{wt, other} {
		wss = append(wss, mux.Workspace{WorkspaceID: p, Worktree: &mux.WorkspaceWorktree{CheckoutPath: p, IsLinked: true}})
	}
	a.prFeedback(wss, func() *watchLook { return &watchLook{} })
	feedbackRunning.Lock() // waits for its goroutine
	defer feedbackRunning.Unlock()
	data, _ := os.ReadFile(log)
	if !strings.Contains(string(data), "/other") || strings.Contains(string(data), "/feat") {
		t.Errorf("gh was run in %q, want only the other worktree", data)
	}
}

// openMux opens worktrees, or fails with err.
type openMux struct {
	agentsMux
	err error
}

func (m openMux) WorktreeOpen(_, _, _ string) (*mux.Opened, error) {
	o := &mux.Opened{}
	o.Workspace.WorkspaceID = "w1"
	return o, m.err
}

func TestStartSavesSettings(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	r, _ := git.Find(wt)
	start := func(h mux.Mux, argv ...string) error {
		t.Helper()
		o := startOptions(t, argv...)
		cfg, err := o.startConfig(r)
		if err != nil {
			t.Fatal(err)
		}
		cfg.ReposDirs = []string{t.TempDir()}
		a := &app{o: o, r: r, cfg: cfg, h: h}
		captureStdout(t, func() { err = a.launch(Task{}) })
		return err
	}
	feedback := func(path string) bool {
		t.Helper()
		cfg, err := config.Load(r.WorktreeRepo(git.Worktree{Path: path}))
		if err != nil {
			t.Fatal(err)
		}
		return cfg.AutoPRFeedback
	}

	// A new worktree has them before anything runs in it, and nothing of an
	// older worktree there.
	fresh := filepath.Join(r.Primary, ".worktrees", "new")
	writeSettings(t, fresh, "auto_review = true\n")
	stop := errors.New("stop here")
	if err := start(openMux{err: stop}, "-n", "-c", "auto_pr_feedback=false", "-b", "you/new"); err != nil || config.DirExists(fresh) {
		t.Fatalf("dry run: %v", err)
	}
	if err := start(openMux{err: stop}, "-c", "auto_pr_feedback=false", "-b", "you/new"); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if feedback(fresh) {
		t.Error("the new worktree did not get auto_pr_feedback = false")
	}
	if cfg, _ := config.Load(r.WorktreeRepo(git.Worktree{Path: fresh})); cfg.AutoReview {
		t.Error("the new worktree got the options of an older one")
	}

	// One that is there already, also while an agent runs in it.
	running := openMux{agents: []mux.Agent{{Name: "x", PaneID: "p1", WorkspaceID: "w1"}}}
	if err := start(running, "-n", "-c", "auto_pr_feedback=false", "-b", "you/feat"); err != nil || !feedback(wt) {
		t.Errorf("dry run: %v, saved %v", err, !feedback(wt))
	}
	if err := start(running, "-c", "auto_pr_feedback=false", "-b", "you/feat"); err != nil || feedback(wt) {
		t.Errorf("reuse: %v, saved %v", err, !feedback(wt))
	}
}

// A start whose prepare fails leaves its worktree for you to look at, but
// on a pool's machine nobody looks, and the worktree would keep the machine
// from being deleted: it is removed there, with its new branch.
func TestFailedPrepareOnPoolMachine(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	r, _ := git.Find(wt)
	start := func(branch string) (string, error) {
		t.Helper()
		o := startOptions(t, "-b", branch)
		cfg, err := o.startConfig(r)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Prepare = []string{"exit 3"}
		a := &app{o: o, r: r, cfg: cfg, h: openMux{}}
		captureStdout(t, func() { err = a.launch(Task{}) })
		wt := r.FindWorktree(branch)
		path := ""
		if wt != nil {
			path = wt.Path
		}
		return path, err
	}

	path, err := start("you/here")
	if err == nil || !strings.Contains(err.Error(), "The worktree is left at") || path == "" {
		t.Fatalf("on your own machine: %v, worktree %q; want it left", err, path)
	}

	if err := os.WriteFile(fleet.PoolNameFile(), []byte("cloud\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	path, err = start("you/pool")
	if err == nil || !strings.Contains(err.Error(), "The worktree is removed") || path != "" {
		t.Fatalf("on a pool's machine: %v, worktree %q; want it removed", err, path)
	}
	if _, err := git.Run(r.Primary, "rev-parse", "--verify", "--quiet", "refs/heads/you/pool"); err == nil {
		t.Error("the branch you/pool is left")
	}
}
