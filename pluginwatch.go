package main

// The watch hook: the watch service keeps each plugin's `watch` running and
// starts the work it prints, one JSON line each. See docs/plugins-plan.md.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/git"
	"github.com/hanse/agentctl/internal/harness"
	"github.com/hanse/agentctl/internal/phone"
)

// pluginStart is one line a plugin's watch prints: what to start, like the
// phone's /api/start.
type pluginStart struct {
	Start   string `json:"start"`
	Key     string `json:"key"` // how we know it was started; default: start
	Repo    string `json:"repo"`
	Harness string `json:"harness"`
	Model   string `json:"model"`
	Effort  string `json:"effort"`
	Ship    bool   `json:"ship"`
	// Work on this branch (like -b), from base when it is new (like
	// --base). agentctl fetches the branch from origin first, so a branch
	// someone else pushed works.
	Branch string `json:"branch"`
	Base   string `json:"base"`
	// Labels for the work, like --label key=value, next to plugin=<name>.
	// The ripple plugin marks the chain with ripple=<package>@<version>.
	Labels map[string]string `json:"labels"`
}

const (
	pluginRestartMin = 10 * time.Second
	pluginRestartMax = 5 * time.Minute
	pluginKeysKept   = 1000
	pluginStopWait   = 4 * time.Second // under shutdownWait/2, so the kill comes before the watch service gives up
)

type pluginRunner struct {
	a      *app
	start  func(p plugin, s pluginStart)           // starts the work; tests replace it
	notify func(name string, n pluginNotice) error // shows a notification; tests replace it

	mu      sync.Mutex
	running map[string]*pluginProc // watch hooks, by plugin name
	senders map[string]*pluginProc // event hooks, by plugin name
	warned  map[string]bool        // config problems already in the log
	stopped bool                   // stopAll ran: start nothing more
}

type pluginProc struct {
	conf   string // the program and config it runs with, to see changes
	cancel context.CancelFunc
	done   chan struct{}
}

func newPluginRunner(a *app, rm *phone.Server) *pluginRunner {
	pr := &pluginRunner{a: a, running: map[string]*pluginProc{}, senders: map[string]*pluginProc{}, warned: map[string]bool{}}
	pr.start = func(p plugin, s pluginStart) { pr.startWork(rm, p, s) }
	pr.notify = pluginNotify
	return pr
}

// tick runs the plugins the config wants, and stops or restarts the ones
// whose config changed.
func (pr *pluginRunner) tick() {
	cfg, err := config.Load(&git.Repo{})
	if err != nil {
		return
	}
	pr.sync(cfg)
}

func (pr *pluginRunner) sync(cfg config.Config) {
	plugins, errs := pluginsOf(cfg)
	for _, err := range errs {
		pr.warnOnce(err.Error())
	}
	watchers, senders := map[string]plugin{}, map[string]plugin{}
	wants := map[string][]string{}
	for _, p := range plugins {
		info, err := p.describe()
		if err != nil {
			pr.warnOnce(err.Error())
			continue
		}
		if info.has("watch") {
			watchers[p.Name] = p
		}
		if info.has("event") && len(info.Events) > 0 {
			senders[p.Name] = p
			wants[p.Name] = info.Events
		}
	}
	pr.mu.Lock()
	defer pr.mu.Unlock()
	if pr.stopped {
		return // a tick that was still going when the watch service stopped
	}
	events.set(wants)
	if pr.senders == nil {
		pr.senders = map[string]*pluginProc{}
	}
	reconcile(pr.running, watchers, "watch", pr.keepRunning)
	reconcile(pr.senders, senders, "event", deliver)
}

// reconcile runs run for each plugin in want, and stops the ones no longer
// wanted or whose config changed.
func reconcile(running map[string]*pluginProc, want map[string]plugin, hook string, run func(context.Context, plugin)) {
	// All at once: each may take pluginStopWait to end.
	var stopping []string
	for name, proc := range running {
		if p, ok := want[name]; !ok || pluginKey(p) != proc.conf {
			proc.cancel()
			stopping = append(stopping, name)
		}
	}
	for _, name := range stopping {
		<-running[name].done
		delete(running, name)
		logf("plugin %s: stopped its %s hook (config changed)", name, hook)
	}
	for _, name := range config.SortedKeys(want) {
		if _, ok := running[name]; ok {
			continue
		}
		p := want[name]
		ctx, cancel := context.WithCancel(context.Background())
		proc := &pluginProc{conf: pluginKey(p), cancel: cancel, done: make(chan struct{})}
		running[name] = proc
		go func() {
			defer close(proc.done)
			run(ctx, p)
		}()
	}
}

// stopAll stops every plugin, when the watch service stops.
func (pr *pluginRunner) stopAll() {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	pr.stopped = true
	// Ask them all to end first, then wait: each may take pluginStopWait,
	// and the watch service gives all of them shutdownWait/2.
	for _, running := range []map[string]*pluginProc{pr.running, pr.senders} {
		for _, proc := range running {
			proc.cancel()
		}
	}
	for _, running := range []map[string]*pluginProc{pr.running, pr.senders} {
		for name, proc := range running {
			<-proc.done
			delete(running, name)
		}
	}
}

func (pr *pluginRunner) warnOnce(msg string) {
	pr.mu.Lock()
	seen := pr.warned[msg]
	pr.warned[msg] = true
	pr.mu.Unlock()
	if !seen {
		logf("plugin: %s", msg)
	}
}

func pluginKey(p plugin) string {
	data, _ := json.Marshal(p)
	return string(data)
}

// keepRunning runs the plugin's watch until ctx ends, and starts it again
// when it stops: after 10 seconds, longer each time it stops quickly.
func (pr *pluginRunner) keepRunning(ctx context.Context, p plugin) {
	wait := pluginRestartMin
	for {
		began := time.Now()
		logf("plugin %s: watching", p.Name)
		err := pr.runOnce(ctx, p)
		if ctx.Err() != nil {
			return
		}
		if time.Since(began) > pluginRestartMax {
			wait = pluginRestartMin // it ran well for a while
		}
		why := "it stopped"
		if err != nil {
			why = err.Error()
		}
		logf("plugin %s: %s; again in %s", p.Name, why, wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, pluginRestartMax)
	}
}

func (pr *pluginRunner) runOnce(ctx context.Context, p plugin) error {
	cmd := p.command(ctx, "watch")
	// A stop (the watch service stops, the config changed) asks it to end
	// first, so it can stop what it started (the digest plugin's claude) and
	// clean up. Kill it when it has not ended after a few seconds.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = pluginStopWait
	cmd.Stderr = prefixWriter{prefix: "plugin " + p.Name + ": ", w: os.Stdout}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := pr.readStarts(p, out); err != nil {
		// We stopped reading, so it would hang on its next line.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	return cmd.Wait()
}

// readStarts starts the work in each line, once per key, until the plugin
// stops. A line with notify is a notification to show.
func (pr *pluginRunner) readStarts(p plugin, r io.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var s struct {
			pluginStart
			Notify *pluginNotice `json:"notify"`
		}
		err := json.Unmarshal([]byte(line), &s)
		if err == nil && s.Notify != nil {
			// Not work but a notification, like the digest's.
			if err := pr.notify(p.Name, *s.Notify); err != nil {
				logf("plugin %s: skipped a notification: %v", p.Name, err)
			}
			continue
		}
		if err != nil || strings.TrimSpace(s.Start) == "" {
			logf("plugin %s: skipped a line that is not {\"start\": ...} or {\"notify\": ...}: %s", p.Name, truncate(line, 200))
			continue
		}
		key := config.FirstNonEmpty(s.Key, s.Start)
		if !markStarted(p.Name, key) {
			continue
		}
		pr.start(p, s.pluginStart)
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("reading its output: %w", err)
	}
	return nil
}

// startWork starts s like the phone does, so the phone shows how it goes.
func (pr *pluginRunner) startWork(rm *phone.Server, p plugin, s pluginStart) {
	hName := harness.Name(s.Harness)
	args, err := pluginStartArgs(p.Name, s, hName)
	if err != nil {
		pr.a.tell(p.Name+": could not start", err.Error(), "", "")
		emitEvent(pluginEvent{Type: "failed", Repo: s.Repo, Start: s.Start, Task: startTask(s.Start, pr.a.cfg), Error: err.Error()})
		return
	}
	text := strings.TrimSpace(s.Start)
	logf("plugin %s: starting %s", p.Name, truncate(text, 100))
	rm.StartJobThen(text, s.Repo, hName, args, func(j *phone.Job) {
		if j.Status == "failed" {
			pr.a.tell(p.Name+": could not start", truncate(text, 60)+" · "+pluginStartError(p, s, j.Log), "", "")
		}
	})
}

// pluginStartArgs is the agentctl command line for s, which the plugin
// called name printed. The work gets the label plugin=<name>, so
// task.labels tells it from your own (the autopilot plugin needs that),
// and the plugin's own labels.
func pluginStartArgs(name string, s pluginStart, hName string) ([]string, error) {
	isNonPrompt := func(word string) bool {
		t := parseTask([]string{word}, "", config.Config{})
		return t.Kind != "prompt" || strings.HasPrefix(word, "http")
	}
	args, err := phone.StartArgs(s.Start, s.Repo, hName, s.Model, s.Effort, s.Ship, isNonPrompt, subcommands)
	if err != nil {
		return nil, err
	}
	pre := []string{"--label", "plugin=" + name}
	for _, k := range config.SortedKeys(s.Labels) {
		v := s.Labels[k]
		switch {
		case !labelKeyRe.MatchString(k):
			return nil, fmt.Errorf("label %q: a key is letters, digits, dots, dashes and underscores", k)
		case k == "plugin":
			return nil, fmt.Errorf("label plugin=%s: agentctl sets plugin=%s itself", v, name)
		case len(v) > 200 || strings.ContainsFunc(v, unicode.IsControl):
			// list and the phone show it on one line.
			return nil, fmt.Errorf("label %s: the value must be one line of at most 200 bytes", k)
		}
		pre = append(pre, "--label", k+"="+v)
	}
	for _, f := range []struct{ flag, value, name string }{{"-b", s.Branch, "branch"}, {"--base", s.Base, "base"}} {
		v := strings.TrimSpace(f.value)
		if v == "" {
			continue
		}
		// git would read a leading dash as one of its options.
		if strings.HasPrefix(v, "-") || strings.ContainsAny(v, " \t\n") {
			return nil, fmt.Errorf("%s %q is no branch name", f.name, v)
		}
		pre = append(pre, f.flag, v)
	}
	return append(pre, args...), nil
}

// pluginStartError is why a plugin's start failed, from agentctl's output.
// With no repo from the plugin and no default_repo, agentctl says to pass
// --repo, which you cannot do here, so it says what to set instead.
func pluginStartError(p plugin, s pluginStart, log string) string {
	why := phone.JobError(log)
	if s.Repo == "" && strings.Contains(why, "not inside a git repository") {
		return fmt.Sprintf("no repo for it: set default_repo, or give it a repo in [plugins.%s]", p.Name)
	}
	return why
}

func startedFile(name string) string {
	return filepath.Join(config.StateDir(), "plugin-started", name+".json")
}

// markStarted remembers key for the plugin, and says if it is new. Each
// plugin's watch has one reader, so this needs no lock.
func markStarted(name, key string) bool {
	path := startedFile(name)
	var keys []string
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &keys)
	}
	if slices.Contains(keys, key) {
		return false
	}
	keys = append(keys, key)
	if len(keys) > pluginKeysKept {
		keys = keys[len(keys)-pluginKeysKept:]
	}
	data, _ := json.Marshal(keys)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
		if err := config.WriteFileAtomic(path, data, 0o600); err != nil {
			logf("plugin %s: could not remember what it started: %v", name, err)
		}
	}
	return true
}

func logf(format string, args ...any) {
	fmt.Printf("%s  %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
}

// prefixWriter puts prefix before each line, for a plugin's stderr in the
// watch log.
type prefixWriter struct {
	prefix string
	w      io.Writer
}

func (pw prefixWriter) Write(b []byte) (int, error) {
	for line := range strings.SplitSeq(strings.TrimRight(string(b), "\n"), "\n") {
		fmt.Fprintf(pw.w, "%s  %s%s\n", time.Now().Format("15:04:05"), pw.prefix, line)
	}
	return len(b), nil
}
