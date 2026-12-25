package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// merge_command: before auto_merge merges a PR, the watch service runs this
// command in its worktree, on exactly the PR's last commit. It is for a repo
// where GitHub cannot say that a PR is good: a private repo on the free plan
// has no required checks, and an account out of Actions minutes runs none.
//
// It runs when all else is settled, for one PR at a time, and in the
// background: the watch looks at the other PRs meanwhile. The result is kept
// in memory only, so a restart of the watch runs it once more.

// mergeCommandTimeout is how long merge_command may take, with its second try.
var mergeCommandTimeout = 30 * time.Minute

// mergeCommandLog is the command's output, in the worktree.
const mergeCommandLog = ".hagos/merge-command.log"

// mergeCommandKeep is how much of the output is kept: the end of it.
const mergeCommandKeep = 1 << 20

// mergeRun is merge_command on one commit of a PR.
type mergeRun struct {
	label, url, head, command string

	cancel context.CancelFunc
	done   bool
	why    string // why it failed; "" when it passed
}

// mergeRunner has the newest run of each worktree, by its path.
type mergeRunner struct {
	mu      sync.Mutex
	runs    map[string]*mergeRun
	running *mergeRun // one at a time: tests can take all of the machine
	closed  bool
}

var mergeCommands mergeRunner

// commandName is a command in a message.
func commandName(command string) string { return config.Truncate(oneLine(termSafe(command)), 60) }

// look is why the PR still waits for merge_command, or the zero value when it
// passed on this commit. It starts the command when it has not run. why is set
// when it failed.
func (m *mergeRunner) look(t *target, label, url, head string) (block mergeBlock, why string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	name := commandName(t.cfg.MergeCommand)
	run := m.runs[t.path]
	if run != nil && !run.is(t, url, head) {
		m.drop(t.path)
		run = nil
	}
	switch {
	case run != nil && !run.done:
		return mergeBlock{reason: "merge_command runs: " + name}, ""
	case run != nil && run.why != "":
		return mergeBlock{reason: "merge_command failed: " + run.why, after: feedbackEvery,
			next: "Read " + mergeCommandLog + " in the worktree, and ask the agent to fix it. A new commit runs it again, and so does a restart of the watch service."}, run.why
	case run != nil:
		return mergeBlock{}, ""
	case m.closed:
		return mergeBlock{reason: "the watch service stops"}, ""
	case m.running != nil:
		return mergeBlock{reason: "merge_command runs for " + m.running.label + " first"}, ""
	}
	if busy := machineBusy(t.cfg); busy != "" {
		return mergeBlock{reason: "merge_command waits: this machine is " + busy}, ""
	}

	ctx, cancel := context.WithTimeout(context.Background(), mergeCommandTimeout)
	run = &mergeRun{label: label, url: url, head: head, command: t.cfg.MergeCommand, cancel: cancel}
	if m.runs == nil {
		m.runs = map[string]*mergeRun{}
	}
	m.runs[t.path], m.running = run, run
	goSafe("merge_command", func() {
		defer cancel()
		why, again := "it stopped with an error in Hagos (see hagos logs)", false
		defer func() { m.finish(t.path, run, why, again) }() // also after a panic
		why, again = runMergeCommand(ctx, t, run)
	})
	return mergeBlock{reason: "merge_command runs: " + name}, ""
}

// is tells whether the run is about this commit, with the command as it is in
// the config now.
func (r *mergeRun) is(t *target, url, head string) bool {
	return r.url == url && r.head == head && r.command == t.cfg.MergeCommand
}

// finish keeps the result. again: it says nothing of the commit, so the
// command runs again at a later look.
func (m *mergeRunner) finish(path string, run *mergeRun, why string, again bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.running = nil
	run.done, run.why = true, why
	if again && m.runs[path] == run {
		delete(m.runs, path)
	}
}

// drop stops the worktree's run, and forgets it. Callers hold mu.
func (m *mergeRunner) drop(path string) {
	if run := m.runs[path]; run != nil {
		run.cancel()
		delete(m.runs, path)
	}
}

// check drops a run that is for another commit than head. It stops one that
// runs while the agent works: they use the same files, ports and database.
func (m *mergeRunner) check(path, head string, busy bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if run := m.runs[path]; run != nil && (run.head != head || (busy && !run.done)) {
		m.drop(path)
	}
}

// forget drops the worktree's run.
func (m *mergeRunner) forget(path string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.drop(path)
}

// keep drops the runs of all other worktrees than the live ones.
func (m *mergeRunner) keep(live func(path string) bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for path := range m.runs {
		if !live(path) {
			m.drop(path)
		}
	}
}

// close stops all, for the end of the watch service.
func (m *mergeRunner) close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.keep(func(string) bool { return false })
}

// passed tells whether merge_command passed on the PR's commit.
func (m *mergeRunner) passed(t *target, url, head string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	run := m.runs[t.path]
	return run != nil && run.is(t, url, head) && run.done && run.why == ""
}

// machineBusy says that this machine's load is over max_load, or "". New work
// waits for the same (queueRunner.startNext).
func machineBusy(cfg config.Config) string {
	here := fleet.Candidate{Machine: fleet.LocalMachine(cfg), Info: &fleet.NodeInfo{Load: fleet.LoadAverage(), CPUs: fleet.NumCPU()}}
	if !here.Busy() {
		return ""
	}
	return here.NoRoom()
}

// runMergeCommand runs the command in the worktree, through your login shell
// as a loop's check, with the worktree's ports and [env]. A second try keeps a
// flaky test from stopping the merge. why is why it failed, "" when it passed.
// again: it was stopped, or the files changed under it.
func runMergeCommand(ctx context.Context, t *target, run *mergeRun) (why string, again bool) {
	name := commandName(run.command)
	logf("%s: merge_command runs on %.8s: %s", run.label, run.head, name)
	start := time.Now()

	command, env := run.command, os.Environ()
	ours, _ := worktreeEnv(t.repo, t.cfg, t.path)
	for k, v := range ours {
		env = append(env, k+"="+v)
	}
	if t.cfg.Mise {
		// In the command: the login shell can put its own folders before
		// what PATH had.
		if paths := reusedToolPaths(t.path, env, os.Stdout); len(paths) > 0 {
			env = append(env, "MERGE_COMMAND_TOOLS="+strings.Join(paths, string(os.PathListSeparator)))
			command = "PATH=\"$MERGE_COMMAND_TOOLS:$PATH\"; export PATH; unset MERGE_COMMAND_TOOLS\n" + command
		}
	}

	var out tailWriter
	for try := 1; ; try++ {
		cmd := config.LoginShell(ctx, command)
		cmd.Dir, cmd.Env = t.path, env
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		if cmd.Process != nil {
			_ = cmd.Cancel() // what it left running, like a test server
		}
		if errors.Is(err, exec.ErrWaitDelay) {
			err = nil // it passed, and left something running
		}

		if errors.Is(ctx.Err(), context.Canceled) {
			logf("%s: merge_command stopped", run.label)
			return "", true
		}
		if err == nil {
			why = ""
			break
		}
		exit, _ := errors.AsType[*exec.ExitError](err)
		switch {
		case ctx.Err() != nil:
			why = name + " took over " + config.ShortDuration(mergeCommandTimeout) + ", and was stopped"
		case exit != nil && exit.ExitCode() >= 0:
			why = fmt.Sprintf("%s (exit %d)", name, exit.ExitCode())
		default:
			why = name + ": " + err.Error()
		}
		if try == 2 || ctx.Err() != nil || exit == nil || exit.ExitCode() < 0 {
			break
		}
		logf("%s: merge_command failed: %s. It runs once more, in case a test is flaky", run.label, why)
		fmt.Fprintf(&out, "\n--- hagos: %s failed. Second try:\n\n", name)
	}

	// The agent or you may have started to work meanwhile. Not with ctx: its
	// time can be over.
	look, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	head, headErr := git.RunCtx(t.path, "rev-parse", "HEAD")
	dirty, dirtyErr := lookChanged(look, t)
	switch err := errors.Join(headErr, dirtyErr); {
	case errors.Is(ctx.Err(), context.Canceled):
		logf("%s: merge_command stopped", run.label)
		return "", true
	case err != nil:
		logf("%s: merge_command does not count: git cannot tell if the worktree changed: %v", run.label, err)
		return "", true
	case head != run.head:
		logf("%s: merge_command does not count: the worktree has another commit now", run.label)
		return "", true
	case len(dirty) > 0:
		logf("%s: merge_command does not count: files changed while it ran: %s", run.label, shortList(dirty))
		return "", true
	}

	text := config.ShellNoise.ReplaceAll(out.data, nil)
	if err := git.WriteIn(t.path, mergeCommandLog, text, 0o644); err != nil {
		logf("%s: merge_command: its output is not kept: %v", run.label, err)
	}
	if why == "" {
		logf("%s: merge_command passed in %s", run.label, time.Since(start).Round(time.Second))
	}
	return why, false
}

// tailWriter keeps the end of what is written to it: mergeCommandKeep bytes or
// up to twice that.
type tailWriter struct{ data []byte }

func (w *tailWriter) Write(p []byte) (int, error) {
	w.data = append(w.data, p...)
	if over := len(w.data) - mergeCommandKeep; over > mergeCommandKeep { // not at every write
		w.data = bytes.Clone(w.data[over:])
	}
	return len(p), nil
}

// mergeCommandFailed hands the failure to the agent as auto_fix_checks does
// with a failed check, or tells you once.
func (a *app) mergeCommandFailed(t *target, label, url string, pull *ghPullFeedback, author *mux.Agent, settled bool, why string) {
	if t.cfg.FixChecksOn() || leadWantsChecks(t.path) {
		failed := []ghCheck{{Name: "merge_command: " + why, Conclusion: "FAILURE", output: mergeCommandLog}}
		if err := a.fixFailedChecks(t, label, &prCheck{url: url, branch: t.branch, pull: pull}, author, settled, failed); err != nil {
			logf("%s: merge_command: %v", label, err)
		}
		return
	}
	key := pull.HeadRefOid + " merge_command: " + why
	if mergeTold[t.path] == key {
		return
	}
	mergeTold[t.path] = key
	a.tell(label+": not merged", "merge_command failed: "+why+". Its output is in "+config.Tilde(filepath.Join(t.path, mergeCommandLog)), "Ping", filepath.Base(t.path))
}

// worktreeEnv is what Hagos wrote in a worktree's env file: its slot, its
// ports and [env]. ports are only the ports: those in [ports], or without that
// table the ones Hagos found itself when it made the worktree.
func worktreeEnv(r *git.Repo, cfg config.Config, path string) (env, ports map[string]string) {
	env, ports = map[string]string{}, map[string]string{}
	envFile := devenv.ReadEnv(filepath.Join(path, cfg.EnvFile))
	n, ok := envFile[devenv.SlotVar]
	if !ok {
		return env, ports
	}

	env[devenv.SlotVar] = n
	bases := cfg.Ports
	if !cfg.PortsSet {
		bases = devenv.DetectPorts(r, cfg)
	}
	for k := range bases {
		if v, ok := envFile[k]; ok {
			env[k], ports[k] = v, v
		}
	}
	for k := range cfg.Env {
		if v, ok := envFile[k]; ok {
			env[k] = v
		}
	}
	return env, ports
}
