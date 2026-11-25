package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// worktreeConfigEnv is a repo with a worktree and auto_pr_feedback = true in
// the home config.
func worktreeConfigEnv(t *testing.T) (primary, wt string, run func(dir string, args ...string)) {
	t.Helper()
	gitTestEnv(t)
	home := os.Getenv("XDG_CONFIG_HOME")
	os.MkdirAll(filepath.Join(home, "agentctl"), 0o755)
	os.WriteFile(filepath.Join(home, "agentctl", "config.toml"), []byte("auto_pr_feedback = true\nauto_review_rounds = 1\n[env]\nA = \"home\"\nB = \"home\"\n"), 0o644)
	primary, wt, run = gitRepoWithOrigin(t)
	// As git names them: a temp folder is behind a link on macOS.
	primary, _ = filepath.EvalSymlinks(primary)
	wt, _ = filepath.EvalSymlinks(wt)
	return primary, wt, run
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
	// The old names give the new ones, so the last one given wins.
	o = startOptions(t, "-c", "auto_pr_feedback=true", "-c", "pr_feedback=false", "-c", "agent=codex")
	if want := map[string]any{"auto_pr_feedback": false, "harness": "codex"}; !reflect.DeepEqual(o.set, want) {
		t.Errorf("old names: %v, want %v", o.set, want)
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
	r, _ := findRepo(wt)
	for _, kv := range []string{"digest.at=[]", "plugins.slack.on=true", "machines.vm-1.max_agents=1", `repos_dirs=["~/x"]`, "default_repo=x",
		"new_repos_dir=x", "worktree_dir=x", "loops.ux.on=true", "proxy_port=1", "https_port=1", "account=work", "default_machine=vm-1",
		"repos.x.auto_review=true", "path=x", "backend=rex", "push_url=x"} {
		key, _, _ := strings.Cut(kv, "=")
		key, _, _ = strings.Cut(key, ".")
		o := startOptions(t, "-c", kv)
		if _, err := o.startConfig(r); err == nil || !strings.Contains(err.Error(), key+" belongs in the home config") {
			t.Errorf("-c %s: %v", kv, err)
		}
		// Nor in the file itself.
		text, _ := settingsTOML(o.set)
		writeIn(wt, worktreeConfigFile, []byte(text), 0o644)
		if _, err := loadConfig(r); err == nil || !strings.Contains(err.Error(), worktreeConfigFile+": "+key+" belongs") {
			t.Errorf("%s with %s: %v", worktreeConfigFile, kv, err)
		}
	}
	for _, kv := range []string{"nope=1", "auto_review=fales", "auto_ship=maybe"} {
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
	os.WriteFile(filepath.Join(primary, ".agentctl.toml"), []byte("auto_review_rounds = 2\nauto_review = true\n[env]\nB = \"repo\"\n"), 0o644)
	r, _ := findRepo(wt)

	o := startOptions(t, "-c", "auto_pr_feedback=false", "-c", "auto_review_rounds=3", "-c", "env.C=wt", "-b", "you/feat")
	cfg, err := o.startConfig(r)
	if err != nil || cfg.AutoPRFeedback || cfg.AutoRounds != 3 {
		t.Fatalf("startConfig: %v, feedback %v, rounds %d", err, cfg.AutoPRFeedback, cfg.AutoRounds)
	}
	a := &app{o: o, r: r, cfg: cfg}
	if err := a.saveSettings(wt); err != nil {
		t.Fatal(err)
	}
	if out := gitOut(t, wt, "status", "--porcelain"); out != "" {
		t.Errorf("git sees the file: %q", out)
	}

	// The watch service: this worktree's options, and only here.
	target := func(path string) *target {
		t.Helper()
		tg, err := targetFor(Workspace{Worktree: &WorkspaceWorktree{CheckoutPath: path, IsLinked: true}})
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
	if last := got.Sources[len(got.Sources)-1]; last != filepath.Join(wt, worktreeConfigFile) || len(got.Sources) != 3 {
		t.Errorf("sources = %v", got.Sources)
	}
	for _, path := range []string{other, primary} {
		if got := target(path).cfg; !got.AutoPRFeedback || got.AutoRounds != 2 || got.Env["C"] != "" {
			t.Errorf("%s: feedback %v, rounds %d, env %v", path, got.AutoPRFeedback, got.AutoRounds, got.Env)
		}
	}

	// agentctl config in the worktree lists the file.
	a = &app{r: r, cfg: got}
	if out := captureStdout(t, func() { _ = a.configCmd(nil) }); !strings.Contains(out, tilde(filepath.Join(wt, worktreeConfigFile))+"\n") ||
		!strings.Contains(out, "auto_review_rounds = 3\n") {
		t.Errorf("config:\n%s", out)
	}
	// A list of other checkouts from here does not use them.
	if pr, _ := findRepo(primary); !a.cfgFor(pr).AutoPRFeedback {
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
	writeIn(wt, worktreeConfigFile, []byte("auto_review = \n"), 0o644)
	if _, err := loadConfig(r); err == nil || !strings.Contains(err.Error(), filepath.Join(wt, worktreeConfigFile)) {
		t.Errorf("broken file: %v", err)
	}
}

// A branch must not set options for you: they can be commands to run.
func TestWorktreeConfigCheckedIn(t *testing.T) {
	for name, make := range map[string]func(wt string){
		"file": func(wt string) { writeIn(wt, worktreeConfigFile, []byte("teardown = [\"touch x\"]\n"), 0o644) },
		"case": func(wt string) { writeIn(wt, ".agentctl/Config.toml", []byte("teardown = [\"touch x\"]\n"), 0o644) },
		"link": func(wt string) {
			writeIn(wt, "dir/config.toml", []byte("teardown = [\"touch x\"]\n"), 0o644)
			os.Symlink("dir", filepath.Join(wt, ".agentctl"))
		},
		"link out":  func(wt string) { os.Symlink("/tmp", filepath.Join(wt, ".agentctl")) },
		"dead link": func(wt string) { os.Symlink("nowhere", filepath.Join(wt, ".agentctl")) },
		"not a dir": func(wt string) { os.WriteFile(filepath.Join(wt, ".agentctl"), nil, 0o644) },
	} {
		t.Run(name, func(t *testing.T) {
			_, wt, run := worktreeConfigEnv(t)
			make(wt)
			run(wt, "add", "-f", ".")
			run(wt, "commit", "-qm", "sneaky")
			r, _ := findRepo(wt)
			cfg, err := loadConfig(r)
			if err != nil || len(cfg.Teardown) > 0 {
				t.Errorf("loadConfig: %v, teardown %v", err, cfg.Teardown)
			}
			if slices.ContainsFunc(cfg.Sources, func(s string) bool { return strings.HasPrefix(s, wt) }) {
				t.Errorf("sources = %v", cfg.Sources)
			}
			o := startOptions(t, "-c", "auto_review=false")
			if err := (&app{o: o, r: r, cfg: cfg}).saveSettings(wt); !errors.Is(err, errCheckedIn) {
				t.Errorf("saveSettings: %v", err)
			}
			// --no-ship worked before there was a file, so it still does.
			if err := (&app{o: startOptions(t, "--no-ship"), r: r, cfg: cfg}).saveSettings(wt); err != nil {
				t.Errorf("saveSettings for --no-ship: %v", err)
			}
		})
	}
}

// gc reads the options of each worktree, and not those of the one it runs in.
func TestGCWorktreeConfig(t *testing.T) {
	primary, wt, run := worktreeConfigEnv(t)
	t.Setenv("PATH", gitOnlyPath(t))
	other := filepath.Join(primary, ".worktrees", "other")
	run(primary, "worktree", "add", "-q", "-b", "you/other", other)
	writeIn(wt, worktreeConfigFile, []byte("teardown = [\"true\"]\nauto_gc = true\n"), 0o644)
	r, _ := findRepo(wt)
	cfg, err := loadConfig(r)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{r: r, cfg: cfg, h: gcMux{}}
	remove, _ := a.gcPlan(nil)
	got := map[string]int{}
	for _, it := range remove {
		got[filepath.Base(it.t.path)] = len(it.t.cfg.Teardown)
	}
	if want := map[string]int{"feat": 1, "other": 0}; !reflect.DeepEqual(got, want) {
		t.Errorf("teardown commands = %v, want %v", got, want)
	}
	remove, _ = a.gcPlan(func(c Config) bool { return c.AutoGC })
	if len(remove) != 1 || filepath.Base(remove[0].t.path) != "feat" {
		t.Errorf("auto gc: %v, want only feat", remove)
	}
}

type gcMux struct{ Mux }

func (gcMux) Workspaces() ([]Workspace, error) { return nil, nil }
func (gcMux) Agents() ([]Agent, error)         { return nil, nil }

// gitOnlyPath is a PATH without gh, so nothing asks GitHub.
func gitOnlyPath(t *testing.T) string {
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
	if got := forwardArgs([]string{"--on", "vm-1", "-c", "auto_review=false", "fix"}, ""); !reflect.DeepEqual(got, []string{"-c", "auto_review=false", "fix"}) {
		t.Errorf("forwardArgs = %q", got)
	}

	a := &app{o: startOptions(t, argv...), h: agentsMux{}}
	captureStdout(t, func() {
		if err := a.enqueue(argv, "myapp", "", &noRoomError{msg: "full"}); err != nil {
			t.Fatal(err)
		}
	})
	if it := loadQueue().Items[0]; !reflect.DeepEqual(it.Args, want) || it.Task != "fix it" {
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
	writeIn(wt, worktreeConfigFile, []byte("auto_pr_feedback = false\n"), 0o644)
	// A gh that notes where it was run.
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "gh")
	os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\npwd >> "+log+"\necho '[]'\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	a := &app{h: gcMux{}}
	var wss []Workspace
	for _, p := range []string{wt, other} {
		wss = append(wss, Workspace{WorkspaceID: p, Worktree: &WorkspaceWorktree{CheckoutPath: p, IsLinked: true}})
	}
	a.prFeedback(wss, nil, nil, nil)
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

func (m openMux) WorktreeOpen(_, _, _ string) (*Opened, error) {
	o := &Opened{}
	o.Workspace.WorkspaceID = "w1"
	return o, m.err
}

func TestStartSavesSettings(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	r, _ := findRepo(wt)
	start := func(h Mux, argv ...string) error {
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
		cfg, err := loadConfig(r.worktree(GitWorktree{Path: path}))
		if err != nil {
			t.Fatal(err)
		}
		return cfg.AutoPRFeedback
	}

	// A new worktree has them before anything runs in it.
	fresh := filepath.Join(r.Primary, ".worktrees", "new")
	stop := errors.New("stop here")
	if err := start(openMux{err: stop}, "-n", "-c", "auto_pr_feedback=false", "-b", "you/new"); err != nil || dirExists(fresh) {
		t.Fatalf("dry run: %v", err)
	}
	if err := start(openMux{err: stop}, "-c", "auto_pr_feedback=false", "-b", "you/new"); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if feedback(fresh) {
		t.Error("the new worktree did not get auto_pr_feedback = false")
	}

	// One that is there already, also while an agent runs in it.
	running := openMux{agents: []Agent{{Name: "x", WorkspaceID: "w1"}}}
	if err := start(running, "-n", "-c", "auto_pr_feedback=false", "-b", "you/feat"); err != nil || !feedback(wt) {
		t.Errorf("dry run: %v, saved %v", err, !feedback(wt))
	}
	if err := start(running, "-c", "auto_pr_feedback=false", "-b", "you/feat"); err != nil || feedback(wt) {
		t.Errorf("reuse: %v, saved %v", err, !feedback(wt))
	}
}
