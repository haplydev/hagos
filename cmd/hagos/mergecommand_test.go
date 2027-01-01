package main

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/sent"
)

const mergeURL = "https://github.com/o/r/pull/7"

// commandEnv is mergeEnv with merge_command, and no required checks on GitHub.
// The command writes a line in runs each time.
func commandEnv(t *testing.T, script string) (tg *target, head, log, runs string) {
	t.Helper()
	tg, head, log = mergeEnv(t, false, "plan")
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("ENV", "")
	t.Setenv("PATH", os.Getenv("PATH")+":/usr/bin:/bin") // for the command's own tools; gh is the fake, first
	runs = filepath.Join(t.TempDir(), "runs")
	tg.cfg.Mise = false
	tg.cfg.MergeCommand = "echo run >> '" + runs + "'; " + script
	oldWait := config.LoginShellWaitDelay
	config.LoginShellWaitDelay = 100 * time.Millisecond
	mergeCommands = mergeRunner{}
	t.Cleanup(func() {
		config.LoginShellWaitDelay = oldWait
		mergeCommands.close()
		waitCommand(t)
		mergeCommands = mergeRunner{}
		forgetMerge(tg.path)
	})
	return tg, head, log, runs
}

// waitCommand waits until no merge_command runs.
func waitCommand(t *testing.T) {
	t.Helper()
	for range 1500 {
		mergeCommands.mu.Lock()
		running := mergeCommands.running != nil
		mergeCommands.mu.Unlock()
		if !running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("merge_command still runs")
}

func countRuns(t *testing.T, runs string) int {
	t.Helper()
	data, _ := os.ReadFile(runs)
	return strings.Count(string(data), "run\n")
}

// tryMerge is one round of the watch, and then the end of the command.
func tryMerge(t *testing.T, a *app, tg *target, pull *ghPullFeedback) (merged bool, out string) {
	t.Helper()
	out = captureStdout(t, func() {
		merged = a.mergeIfSettled(tg, "feat", mergeURL, pull, nil, true, 0)
		waitCommand(t)
	})
	return merged, out
}

// The command runs on the PR's commit with the worktree's ports, once, and
// then the PR merges without required checks.
func TestMergeCommand(t *testing.T) {
	tg, head, log, runs := commandEnv(t, `echo "port $PORT in $(pwd)"; sleep 60 & exit 0`)
	tg.cfg.Ports = map[string]int{"PORT": 3000}
	tg.cfg.PortsSet = true
	if err := os.WriteFile(filepath.Join(tg.path, tg.cfg.EnvFile), []byte("HAGOS_SLOT=2\nPORT=3002\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitOut(t, tg.path, "check-ignore", "-q", ".hagos/x")
	if err := tg.repo.ExcludePath(tg.path, tg.cfg.EnvFile); err != nil {
		t.Fatal(err)
	}
	a := &app{}

	merged, out := tryMerge(t, a, tg, cleanPull(head))
	if merged || !strings.Contains(out, "not merged yet: merge_command runs: echo run") {
		t.Fatalf("merged = %v, before the command has passed:\n%s", merged, out)
	}
	if data, _ := os.ReadFile(log); strings.Contains(string(data), "mergePullRequest") {
		t.Fatalf("merged on GitHub before the command has passed:\n%s", data)
	}
	if !mergeCommands.passed(tg, mergeURL, head) {
		t.Fatalf("it did not pass:\n%s", out)
	}
	data, _ := os.ReadFile(filepath.Join(tg.path, mergeCommandLog))
	if !strings.Contains(string(data), "port 3002 in ") || !strings.Contains(string(data), filepath.Base(tg.path)) {
		t.Errorf("it did not run in the worktree with its port:\n%s", data)
	}

	if merged, out = tryMerge(t, a, tg, cleanPull(head)); !merged {
		t.Fatalf("not merged after it passed:\n%s", out)
	}
	if n := countRuns(t, runs); n != 1 {
		t.Errorf("ran %d times for one commit", n)
	}
}

// A failure is tried once more, told once, and stays until the next commit.
func TestMergeCommandFails(t *testing.T) {
	tg, head, log, runs := commandEnv(t, "echo it is broken; exit 3")
	a := &app{}

	if merged, _ := tryMerge(t, a, tg, cleanPull(head)); merged {
		t.Fatal("merged")
	}
	if n := countRuns(t, runs); n != 2 {
		t.Errorf("ran %d times, want one more try", n)
	}
	_, out := tryMerge(t, a, tg, cleanPull(head))
	if !strings.Contains(out, "(exit 3). Its output is in ") || !strings.Contains(out, mergeCommandLog) {
		t.Errorf("not told what failed and where to read it:\n%s", out)
	}
	if _, out = tryMerge(t, a, tg, cleanPull(head)); out != "" {
		t.Errorf("told twice:\n%s", out)
	}
	if n := countRuns(t, runs); n != 2 {
		t.Errorf("ran again on the same commit: %d times", n)
	}
	if data, _ := os.ReadFile(filepath.Join(tg.path, mergeCommandLog)); strings.Count(string(data), "it is broken") != 2 {
		t.Errorf("the output of both tries is not kept:\n%s", data)
	}
	if data, _ := os.ReadFile(log); strings.Contains(string(data), "mergePullRequest") {
		t.Error("merged on GitHub")
	}

	// A new commit gets a run of its own.
	gitOut(t, tg.path, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "Fix it")
	next := strings.TrimSpace(gitOut(t, tg.path, "rev-parse", "HEAD"))
	mergeCommands.check(tg.path, next, false)
	tg.cfg.MergeCommand = "echo run >> '" + runs + "'"
	tryMerge(t, a, tg, cleanPull(next))
	if merged, out := tryMerge(t, a, tg, cleanPull(next)); !merged {
		t.Errorf("not merged after the fix:\n%s", out)
	}
}

// A test that fails only now and then does not stop the merge.
func TestMergeCommandFlaky(t *testing.T) {
	tg, head, _, runs := commandEnv(t, "")
	tg.cfg.MergeCommand += "test $(wc -l < '" + runs + "') -eq 2"
	tryMerge(t, &app{}, tg, cleanPull(head))
	if merged, out := tryMerge(t, &app{}, tg, cleanPull(head)); !merged || countRuns(t, runs) != 2 {
		t.Errorf("merged = %v after %d runs:\n%s", merged, countRuns(t, runs), out)
	}
}

func TestMergeCommandTimeout(t *testing.T) {
	old := mergeCommandTimeout
	t.Cleanup(func() { mergeCommandTimeout = old })
	mergeCommandTimeout = time.Second
	tg, head, _, runs := commandEnv(t, "sleep 60")
	tryMerge(t, &app{}, tg, cleanPull(head))
	merged, out := tryMerge(t, &app{}, tg, cleanPull(head))
	if merged || !strings.Contains(out, "was stopped") || countRuns(t, runs) != 1 {
		t.Errorf("merged = %v after %d runs:\n%s", merged, countRuns(t, runs), out)
	}
}

// A result does not count when the files changed while it ran.
func TestMergeCommandFilesChanged(t *testing.T) {
	tg, head, _, runs := commandEnv(t, "echo x > new.txt")
	_, out := tryMerge(t, &app{}, tg, cleanPull(head))
	if !strings.Contains(out, "does not count: files changed while it ran: new.txt") || mergeCommands.passed(tg, mergeURL, head) {
		t.Errorf("counts with changed files:\n%s", out)
	}
	// It waits for the files, and does not run again and again.
	if merged, out := tryMerge(t, &app{}, tg, cleanPull(head)); merged || !strings.Contains(out, "uncommitted changes") || countRuns(t, runs) != 1 {
		t.Errorf("merged = %v after %d runs:\n%s", merged, countRuns(t, runs), out)
	}
}

// One at a time, and it stops when the agent works again, there is a new
// commit, the worktree is gone or the watch stops.
func TestMergeCommandStops(t *testing.T) {
	for name, stop := range map[string]func(path, head string){
		"agent works":   func(path, head string) { mergeCommands.check(path, head, true) },
		"new commit":    func(path, _ string) { mergeCommands.check(path, "def", false) },
		"merged by you": func(path, _ string) { mergeCommands.forget(path) },
		"worktree gone": func(string, string) { mergeCommands.keep(func(string) bool { return false }) },
		"watch stops":   func(string, string) { mergeCommands.close() },
	} {
		t.Run(name, func(t *testing.T) {
			tg, head, _, runs := commandEnv(t, "sleep 60")
			out := captureStdout(t, func() {
				mergeCommands.look(tg, "feat", mergeURL, head)
				other := *tg
				other.path = t.TempDir()
				if block, _ := mergeCommands.look(&other, "other", mergeURL, head); block.reason != "merge_command runs for feat first" {
					t.Errorf("two at a time: %+v", block)
				}
				mergeCommands.check(tg.path, head, false) // nothing changed
				for range 500 {
					if countRuns(t, runs) == 1 {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				start := time.Now()
				stop(tg.path, head)
				waitCommand(t)
				if time.Since(start) > 10*time.Second {
					t.Error("it was not stopped")
				}
			})
			if !strings.Contains(out, "merge_command stopped") || countRuns(t, runs) != 1 || len(mergeCommands.runs) != 0 {
				t.Errorf("%d runs, kept %v:\n%s", countRuns(t, runs), mergeCommands.runs, out)
			}
		})
	}
}

// With auto_fix_checks the agent gets the failure and where its output is.
func TestMergeCommandToAgent(t *testing.T) {
	tg, head, _, _ := commandEnv(t, "exit 1")
	tg.cfg.AutoFixChecks = true
	h := newPromptMux("idle")
	a := &app{h: h}
	author := &h.author
	for range 3 {
		captureStdout(t, func() {
			a.mergeIfSettled(tg, "feat", mergeURL, cleanPull(head), author, true, 0)
			waitCommand(t)
		})
	}
	if len(h.prompts) != 1 || !strings.Contains(h.prompts[0], "merge_command: ") || !strings.Contains(h.prompts[0], "its output is in "+mergeCommandLog) {
		t.Fatalf("prompts = %q", h.prompts)
	}
}

// The agent had a failed check on the commit, and a rerun passed. Then
// merge_command fails: the agent gets that too, once, and then you hear of it.
func TestMergeCommandAfterFailedCheck(t *testing.T) {
	tg, head, _, _ := commandEnv(t, "exit 1")
	tg.cfg.AutoFixChecks = true
	before := checkFixes{PR: mergeURL, Heads: []string{head}, Notified: map[string]string{checksSent: head},
		Stuck: &checksStuck{Worktree: tg.path, Branch: tg.branch, Commit: head, Reason: checksSent}}
	if err := before.save(); err != nil {
		t.Fatal(err)
	}
	h := newPromptMux("idle")
	a := &app{h: h}
	round := func() string {
		return captureStdout(t, func() {
			a.mergeIfSettled(tg, "feat", mergeURL, cleanPull(head), &h.author, true, 0)
			waitCommand(t)
		})
	}

	round()
	round()
	if len(h.prompts) != 1 || !strings.Contains(h.prompts[0], "merge_command: ") {
		t.Fatalf("prompts = %q", h.prompts)
	}

	// Its turn is over with no new commit.
	if err := os.Remove(filepath.Join(tg.path, sent.File)); err != nil {
		t.Fatal(err)
	}
	if out := round(); !strings.Contains(out, "still fail") || !strings.Contains(out, mergeCommandLog) {
		t.Errorf("not told that it still fails, or where to read it:\n%s", out)
	}
	if out := round(); out != "" || len(h.prompts) != 1 {
		t.Errorf("told or sent again (%d prompts):\n%s", len(h.prompts), out)
	}
}

// You were told that the agent could not fix a failed merge_command, and change
// it in the config. When the new one fails on the same commit, the agent gets
// that, and then you hear of it too.
func TestMergeCommandChangedForAgent(t *testing.T) {
	tg, head, _, _ := commandEnv(t, "exit 1")
	tg.cfg.AutoFixChecks = true
	h := newPromptMux("idle")
	a := &app{h: h}
	round := func() string {
		return captureStdout(t, func() {
			a.mergeIfSettled(tg, "feat", mergeURL, cleanPull(head), &h.author, true, 0)
			waitCommand(t)
		})
	}

	for i, exit := range []string{"(exit 1)", "(exit 2)"} {
		round()
		round()
		if len(h.prompts) != i+1 || !strings.Contains(h.prompts[i], exit) {
			t.Fatalf("%s: prompts = %q", exit, h.prompts)
		}

		// The agent's turn ends with no new commit.
		if err := os.Remove(filepath.Join(tg.path, sent.File)); err != nil {
			t.Fatal(err)
		}
		if out := round(); !strings.Contains(out, "still fail") {
			t.Errorf("%s: not told that it still fails:\n%s", exit, out)
		}
		st, err := loadCheckFixes(mergeURL)
		if err != nil {
			t.Fatal(err)
		}
		if st.Stuck == nil || len(st.Stuck.Failed) != 1 || !strings.Contains(st.Stuck.Failed[0], exit) {
			t.Errorf("%s: a lead hears of %+v", exit, st.Stuck)
		}
		if out := round(); out != "" {
			t.Errorf("%s: told again:\n%s", exit, out)
		}
		tg.cfg.MergeCommand = "exit 2"
	}
}

// Another merge_command that fails on the same commit is told too.
func TestMergeCommandChanged(t *testing.T) {
	tg, head, _, _ := commandEnv(t, "exit 1")
	for _, exit := range []string{"(exit 1)", "(exit 2)"} {
		tryMerge(t, &app{}, tg, cleanPull(head))
		if _, out := tryMerge(t, &app{}, tg, cleanPull(head)); !strings.Contains(out, exit+". Its output is in ") {
			t.Errorf("not told of %s:\n%s", exit, out)
		}
		tg.cfg.MergeCommand = "exit 2"
	}
}

// Without a [ports] table the ports are the ones Hagos found itself.
func TestWorktreeEnvPorts(t *testing.T) {
	r := &git.Repo{Name: "shop", Primary: t.TempDir()}
	wt := t.TempDir()
	cfg := config.Default()
	cfg.Env = map[string]string{"TENANT": "x"}
	write := func(dir, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, cfg.EnvFile), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(r.Primary, "PORT=3000\nPG_PORT=5432\n")

	write(wt, "PORT=3002\nSECRET=s\n")
	if env, ports := worktreeEnv(r, cfg, wt); len(env) != 0 || len(ports) != 0 {
		t.Errorf("no slot: %v, %v", env, ports)
	}

	write(wt, "HAGOS_SLOT=2\nPORT=3002\nWEB=8082\nPG_PORT=5432\nTENANT=acme\nSECRET=s\n")
	env, ports := worktreeEnv(r, cfg, wt)
	if want := map[string]string{"HAGOS_SLOT": "2", "PORT": "3002", "TENANT": "acme"}; !maps.Equal(env, want) || !maps.Equal(ports, map[string]string{"PORT": "3002"}) {
		t.Errorf("found ports: %v, %v", env, ports)
	}

	cfg.Ports, cfg.PortsSet = map[string]int{"WEB": 8080}, true
	env, ports = worktreeEnv(r, cfg, wt)
	if want := map[string]string{"HAGOS_SLOT": "2", "WEB": "8082", "TENANT": "acme"}; !maps.Equal(env, want) || !maps.Equal(ports, map[string]string{"WEB": "8082"}) {
		t.Errorf("[ports]: %v, %v", env, ports)
	}
}

// Setting a rule of your own takes away the need for required checks, also
// for a commit that was refused before.
func TestOwnRuleAfterRefusal(t *testing.T) {
	tg, head, _ := mergeEnv(t, false, "plan")
	t.Cleanup(func() { forgetMerge(tg.path) })
	merge := func() (merged bool, out string) {
		out = captureStdout(t, func() {
			pull := withChecks(cleanPull(head), "SUCCESS", ghCheck{Name: "bot", Status: "COMPLETED", Conclusion: "NEUTRAL"})
			merged = (&app{}).mergeIfSettled(tg, "feat", mergeURL, pull, nil, true, 0)
		})
		return merged, out
	}
	if merged, out := merge(); merged || !strings.Contains(out, "merge_checks or merge_command") {
		t.Fatalf("merged = %v, or no word of the settings:\n%s", merged, out)
	}
	tg.cfg.MergeChecks = []string{"bot"}
	if merged, out := merge(); !merged {
		t.Errorf("not merged with merge_checks:\n%s", out)
	}
}

func TestMergePlanSaysTheCommand(t *testing.T) {
	cfg := config.Default()
	cfg.AutoMerge, cfg.Autonomy, cfg.MergeCommand = true, "automerge", "make check"
	if mark, note := mergePlan(cfg, "r", false, ""); !mark || !strings.Contains(note, "Then it runs make check (merge_command)") {
		t.Errorf("mark = %v, note = %q", mark, note)
	}
}

func TestTailWriter(t *testing.T) {
	var w tailWriter
	line := []byte(strings.Repeat("x", 99) + "\n")
	for range 5 * mergeCommandKeep / len(line) {
		if n, err := w.Write(line); n != len(line) || err != nil {
			t.Fatal(n, err)
		}
	}
	_, _ = w.Write([]byte("the end"))
	if len(w.data) < mergeCommandKeep || len(w.data) > 2*mergeCommandKeep+100 || !strings.HasSuffix(string(w.data), "x\nthe end") {
		t.Errorf("kept %d bytes", len(w.data))
	}
}

// config init copies a repo's config between the home folder and the repo.
// What a PR must pass stays at home both ways, and both files load.
func TestConfigCopyKeepsMergeRuleHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	r := &git.Repo{Name: "shop", Primary: t.TempDir()}
	r.Checkout = r.Primary
	file := filepath.Join(home, ".config", "hagos", "config.toml")
	const section = "[repos.shop]\nmerge_checks = [\n  \"bot\",\n]\nmerge_command = \"make check\"\ndev = \"npm start\"\n"
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(section), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &app{r: r}
	a.o.yes = true
	check := func(step string) {
		t.Helper()
		cfg, err := config.Load(r)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if len(cfg.MergeChecks) != 1 || cfg.MergeCommand != "make check" || cfg.Dev != "npm start" {
			t.Errorf("%s: checks %q, command %q, dev %q", step, cfg.MergeChecks, cfg.MergeCommand, cfg.Dev)
		}
	}

	out := captureStdout(t, func() {
		if _, err := a.copyToLocal(r, file, config.HomeRepoText(r.Name)); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "merge_checks and merge_command stay in the home config") {
		t.Errorf("does not say what it left out:\n%s", out)
	}
	check("to the repo")

	local, err := os.ReadFile(config.RepoConfigPath(r.Primary))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(local), "merge_") {
		t.Errorf("the repo's file has the rule:\n%s", local)
	}
	captureStdout(t, func() {
		if _, err := a.copyToHome(r, config.HomeRepoText(r.Name), string(local)); err != nil {
			t.Fatal(err)
		}
	})
	check("to the home config")
}
