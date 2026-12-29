package main

// Plugin events: the watch service tells plugins what happened to the work
// (it started, got a PR, was merged, ...), so a plugin can answer where the
// work came from. Events are found by comparing what the watch sees on
// every machine with what it saw last time. See docs/plugins-plan.md, "event".

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/usage"
)

const taskJSONFile = ".hagos/task.json"

// taskTextMax is how much of a prompt task.json and the events keep.
const taskTextMax = 2000

func (t Task) eventTask() *fleet.EventTask {
	return &fleet.EventTask{Kind: t.Kind, ID: t.ID, Plugin: t.Plugin, Link: t.Link, Title: t.Title,
		Text: truncate(t.Summary(), taskTextMax), Labels: t.Labels, Job: t.Job}
}

// readTaskJSON is the task the worktree was started with, or nil.
func readTaskJSON(worktree string) *fleet.EventTask {
	data, err := git.ReadIn(worktree, taskJSONFile)
	if err != nil {
		return nil
	}
	var t fleet.EventTask
	if json.Unmarshal(data, &t) != nil {
		return nil
	}
	return &t
}

type eventPR struct {
	Number int    `json:"number"`
	URL    string `json:"url,omitempty"`
	Title  string `json:"title,omitempty"`
	Commit string `json:"commit,omitempty"` // merged, deployed: the merge commit
	// merged: what the PR text's Caused by line says (causedby.go): pr
	// (caused_by has the PRs it fixes), none (it was never right) or
	// unknown. "" is no such line: not a fix, or it does not say.
	Cause    string `json:"cause,omitempty"`
	CausedBy []int  `json:"caused_by,omitempty"`
}

// eventReview is a finished review: clean, or its findings.
type eventReview struct {
	State    string                `json:"state"` // clean, findings
	Count    int                   `json:"count"`
	Findings []fleet.ReviewFinding `json:"findings"` // without their text; at most eventFindingsMax
}

// eventChecks are failed checks: of a PR, that Hagos does not have the agent
// fix, or of the default branch.
type eventChecks struct {
	Commit string   `json:"commit,omitempty"`
	URL    string   `json:"url,omitempty"`
	Reason string   `json:"reason"` // not-sent, sent, limit, no-author, diverged; main_failed: see mainNoAgent
	Failed []string `json:"failed"` // the names of the checks; at most checksNamesMax
}

// eventLoop is one run of a loop that ended.
type eventLoop struct {
	Key     string  `json:"key"`    // repo/loop
	Name    string  `json:"name"`   // the loop
	Run     string  `json:"run"`    // the run's id, as in loop show -o json
	Result  string  `json:"result"` // pr, report, nothing, none (no result, or it could not start)
	Text    string  `json:"text,omitempty"`
	CostUSD float64 `json:"cost_usd,omitempty"`
}

// pluginEvent is what a plugin's event hook gets on stdin, and one line of
// the event log (hagos events).
type pluginEvent struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"` // started, blocked, done, review, checks_failed, failed, pr, merged, closed, destroyed, main_failed, loop_run, deployed, deploy_failed, notify
	At       time.Time        `json:"at"`
	Machine  string           `json:"machine,omitempty"`
	Repo     string           `json:"repo,omitempty"` // GitHub owner/name, else the repo's folder name
	Worktree string           `json:"worktree,omitempty"`
	Branch   string           `json:"branch,omitempty"`
	Task     *fleet.EventTask `json:"task,omitempty"`
	PR       *eventPR         `json:"pr,omitempty"`
	Agent    string           `json:"agent,omitempty"`    // blocked, done: the kind of agent (claude, codex, ...)
	CostUSD  float64          `json:"cost_usd,omitempty"` // blocked, done: what the worktree's sessions cost so far
	Review   *eventReview     `json:"review,omitempty"`   // review
	Checks   *eventChecks     `json:"checks,omitempty"`   // checks_failed, main_failed
	Loop     *eventLoop       `json:"loop,omitempty"`     // loop_run
	Start    string           `json:"start,omitempty"`    // failed: what was to start
	Error    string           `json:"error,omitempty"`    // failed, deploy_failed: why
	Output   string           `json:"output,omitempty"`   // failed: the last lines the start printed before the error
	Title    string           `json:"title,omitempty"`    // notify
	Body     string           `json:"body,omitempty"`     // notify
	Deploy   *eventDeploy     `json:"deploy,omitempty"`   // deployed, deploy_failed
	PRs      []eventPR        `json:"prs,omitzero"`       // deployed: the PRs that went live; [] when none. main_failed: the ones that can have broken it
	// deployed: why prs may miss some (git fetch failed, GitHub not asked
	// about the merged PRs since the deploy). Empty when prs is all.
	PRsUnknown string `json:"prs_unknown,omitempty"`
}

const eventFindingsMax = 20

const (
	eventTimeout = 30 * time.Second
	eventMaxAge  = 24 * time.Hour // an event not sent by then is dropped
	// Older state is not compared with: it would be old news. Except for the
	// pieces of workstreams that have not ended (oldPieces).
	eventsSeenTTL = 24 * time.Hour
	prLookEvery   = time.Minute
	// A review file this young may still be written, so it is no news yet.
	reviewSettle = 20 * time.Second
)

var (
	eventRetryMin = time.Minute
	eventRetryMax = time.Hour
)

// --- the worktrees on a machine ---

// readWorktreeReview is the finished review in worktree, or nil: none, or
// one written so short ago that the reviewer may not be done with it.
func readWorktreeReview(worktree string) *fleet.WorktreeReview {
	info, err := os.Stat(filepath.Join(worktree, reviewFile))
	if err != nil || time.Since(info.ModTime()) < reviewSettle {
		return nil
	}
	data, err := git.ReadIn(worktree, reviewFile)
	if err != nil {
		return nil
	}
	findings := parseReview(string(data)).Findings
	rv := &fleet.WorktreeReview{At: info.ModTime().UTC().Truncate(time.Second), Count: len(findings)}
	for _, f := range findings[:min(len(findings), eventFindingsMax)] {
		f.Body = ""
		rv.Findings = append(rv.Findings, f)
	}
	return rv
}

var worktreeCache struct {
	sync.Mutex
	at     time.Time
	list   []fleet.RemoteWorktree
	unread []string
}

// noWorktreesIn tells whether the main checkout at primary surely has no
// worktrees of Hagos. It does not start git: the watch service looks at every
// repo it knows a few times a minute, and most have none.
func noWorktreesIn(primary string) bool {
	if git.HasWorktrees(primary) {
		return false
	}

	path, err := filepath.EvalSymlinks(primary) // as git names it
	if err != nil {
		return false
	}

	r := &git.Repo{Checkout: path, Primary: path, Name: filepath.Base(path)}
	cfg, err := config.Load(r)
	if err != nil {
		return false
	}

	// With a worktree_dir like "..", the main checkout is in it too, and
	// counts as one.
	return !strings.HasPrefix(path, cfg.WorktreeRoot(r)+string(os.PathSeparator))
}

// localWorktrees lists the worktrees Hagos made on this machine, in
// every repo it knows, and the repos (main checkouts) it could not read:
// their worktrees are not gone, only unknown. The list is kept for 15
// seconds: node events asks every 2.
func localWorktrees(cfg config.Config) (list []fleet.RemoteWorktree, unread []string) {
	worktreeCache.Lock()
	defer worktreeCache.Unlock()
	if time.Since(worktreeCache.at) < 15*time.Second {
		return slices.Clone(worktreeCache.list), slices.Clone(worktreeCache.unread)
	}
	list = []fleet.RemoteWorktree{}
	costs := usage.LoadCostCache()
	defer costs.Save()
	stuck := stuckChecks()
	for _, kr := range config.KnownRepos(cfg) {
		if noWorktreesIn(kr.Path) {
			continue
		}

		r, err := git.Find(kr.Path)
		if err != nil {
			// As git would name it, to match the Primary of its worktrees.
			p, _ := filepath.EvalSymlinks(kr.Path)
			unread = append(unread, config.FirstNonEmpty(p, kr.Path))
			continue
		}
		// A config this Hagos cannot read (a newer key, a typo while
		// you edit it) must not make the worktrees look gone.
		rc, err := config.Load(r)
		if err != nil {
			unread = append(unread, r.Primary)
			continue
		}
		wts, err := r.Worktrees()
		if err != nil {
			unread = append(unread, r.Primary)
			continue
		}
		root := rc.WorktreeRoot(r)
		slug := ""
		if origin, err := git.Run(r.Primary, "remote", "get-url", "origin"); err == nil {
			slug = git.GitHubSlug(origin)
		}
		for _, wt := range wts {
			// Only worktrees Hagos made, as gc.
			if !strings.HasPrefix(wt.Path, root+string(os.PathSeparator)) {
				continue
			}
			rw := fleet.RemoteWorktree{Name: filepath.Base(wt.Path), Path: wt.Path, Primary: r.Primary,
				Repo: r.Name, GitHub: slug, Branch: wt.Branch, Task: readTaskJSON(wt.Path), Review: readWorktreeReview(wt.Path),
				Checks: stuck.of(wt.Path, wt.Branch)}
			if t, ok := git.AgentStarted(wt.Path); ok {
				rw.Started = t.UTC().Truncate(time.Second)
			}
			if t, ok := git.WorktreeBorn(wt.Path); ok {
				rw.Born = t.UTC()
			}
			if usd, ok := costs.WorktreeCost(wt.Path); ok {
				rw.CostUSD = config.RoundUSD(usd)
			}
			list = append(list, rw)
		}
	}
	worktreeCache.at, worktreeCache.list, worktreeCache.unread = time.Now(), list, unread
	return slices.Clone(list), slices.Clone(unread)
}

// --- who wants which events, and their queues ---

// eventBus knows which event types each plugin asked for, and keeps the
// events that wait for each plugin on disk.
type eventBus struct {
	mu    sync.Mutex
	wants map[string][]string      // plugin → event types
	wake  map[string]chan struct{} // plugin → a new event waits
	// ready is closed once set ran: then it is known who wants what. Work
	// that waited from before a restart (deploys) sends its events after.
	ready     chan struct{}
	readyOnce sync.Once
}

var events = &eventBus{wants: map[string][]string{}, wake: map[string]chan struct{}{}, ready: make(chan struct{})}

// set says which plugins want which events. The plugin runner calls it on
// each tick.
func (b *eventBus) set(wants map[string][]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.readyOnce.Do(func() { close(b.ready) })
	b.wants = wants
	for name := range wants {
		if b.wake[name] == nil {
			b.wake[name] = make(chan struct{}, 1)
		}
	}
}

// wanted says if some plugin wants one of the types.
func (b *eventBus) wanted(types ...string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, ts := range b.wants {
		for _, t := range types {
			if slices.Contains(ts, t) {
				return true
			}
		}
	}
	return false
}

func (b *eventBus) wakeup(name string) chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.wake[name] == nil {
		b.wake[name] = make(chan struct{}, 1)
	}
	return b.wake[name]
}

// emitEvent writes ev to the event log, and puts it in the queue of each
// plugin that asked for its type. Outside the watch service no plugin has
// asked, and it only goes to the log. It tells whether ev is in the log.
func emitEvent(ev pluginEvent) (logged bool) { return events.emit(ev) }

func (b *eventBus) emit(ev pluginEvent) (logged bool) {
	if ev.ID == "" {
		ev.ID = newEventID()
	}
	if ev.At.IsZero() {
		ev.At = time.Now().UTC()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	logged = logEvent(ev)
	for _, name := range config.SortedKeys(b.wants) {
		if !slices.Contains(b.wants[name], ev.Type) {
			continue
		}
		q := loadEventQueue(name)
		q = append(q, ev)
		if err := saveEventQueue(name, q); err != nil {
			logf("plugin %s: could not keep the %s event: %v", name, ev.Type, err)
			continue
		}
		select {
		case b.wake[name] <- struct{}{}:
		default:
		}
	}
	return logged
}

// first is the oldest event waiting for the plugin.
func (b *eventBus) first(name string) (pluginEvent, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	q := loadEventQueue(name)
	if len(q) == 0 {
		return pluginEvent{}, false
	}
	return q[0], true
}

// done takes the event out of the plugin's queue.
func (b *eventBus) done(name, id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	q := slices.DeleteFunc(loadEventQueue(name), func(ev pluginEvent) bool { return ev.ID == id })
	if err := saveEventQueue(name, q); err != nil {
		logf("plugin %s: could not update its events: %v", name, err)
	}
}

func eventQueueFile(name string) string {
	return filepath.Join(config.StateDir(), "plugin-events", name+".json")
}

func loadEventQueue(name string) []pluginEvent {
	var q []pluginEvent
	if data, err := os.ReadFile(eventQueueFile(name)); err == nil {
		_ = json.Unmarshal(data, &q)
	}
	return q
}

func saveEventQueue(name string, q []pluginEvent) error {
	path := eventQueueFile(name)
	if len(q) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(q)
	return config.WriteFileAtomic(path, data, 0o600)
}

func newEventID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%d-%s", time.Now().UnixNano(), hex.EncodeToString(b))
}

// --- sending ---

// deliver sends the plugin its events, one at a time and in order, until
// ctx ends. One that fails is tried again later: after a minute, then
// longer each time. One older than a day is dropped.
func deliver(ctx context.Context, p plugin) {
	wake := events.wakeup(p.Name)
	wait := time.Duration(0)
	for ctx.Err() == nil {
		ev, ok := events.first(p.Name)
		if !ok {
			select {
			case <-ctx.Done():
			case <-wake:
			}
			continue
		}
		if time.Since(ev.At) > eventMaxAge {
			logf("plugin %s: dropped the %s event from %s: it could not be sent for a day", p.Name, ev.Type, ev.At.Local().Format("Jan 2 15:04"))
			events.done(p.Name, ev.ID)
			continue
		}
		err := sendEvent(ctx, p, ev)
		if ctx.Err() != nil {
			return // stopped: it is sent again next time
		}
		if err == nil {
			events.done(p.Name, ev.ID)
			wait = 0
			continue
		}
		wait = min(max(wait*2, eventRetryMin), eventRetryMax)
		logf("plugin %s: the %s event: %v; again in %s", p.Name, ev.Type, err, wait)
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

// sendEvent runs the plugin's event hook with ev on stdin.
func sendEvent(ctx context.Context, p plugin, ev pluginEvent) error {
	ctx, cancel := context.WithTimeout(ctx, eventTimeout)
	defer cancel()
	data, _ := json.Marshal(ev)
	cmd := p.command(ctx, "event")
	cmd.Stdin = bytes.NewReader(append(data, '\n'))
	var stderr bytes.Buffer
	log := prefixWriter{prefix: "plugin " + p.Name + ": ", w: os.Stdout}
	cmd.Stdout = log
	cmd.Stderr = io.MultiWriter(&stderr, log)
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("no answer in %s", eventTimeout)
		}
		if msg := config.LastLine(strings.TrimSpace(stderr.String())); msg != "" {
			return errors.New(msg)
		}
		return err
	}
	return nil
}

// --- finding events ---

// worktreeState is a worktree as the last look saw it, with its PR.
type worktreeState struct {
	Machine string `json:"machine"`
	fleet.RemoteWorktree
	PR      int    `json:"pr,omitempty"`
	PRState string `json:"prState,omitempty"` // OPEN, MERGED, CLOSED
	PRURL   string `json:"prUrl,omitempty"`
	PRTitle string `json:"prTitle,omitempty"`
	// The merge commit of a merged PR.
	PRCommit string `json:"prCommit,omitempty"`
	PRBase   string `json:"prBase,omitempty"` // the branch the PR merges into

	// Only a successful lookup this round can authorize auto gc. The
	// previous PR state survives a failure for diffEvents, but this
	// timestamp is never read back from events.json.
	prCheckedAt time.Time
}

func (w worktreeState) key() string { return w.Machine + "|" + w.Path }

func (w worktreeState) event(typ string) pluginEvent {
	ev := pluginEvent{Type: typ, Machine: w.Machine, Repo: config.FirstNonEmpty(w.GitHub, w.Repo),
		Worktree: w.Name, Branch: w.Branch, Task: w.Task}
	if w.PR != 0 && typ != "started" {
		ev.PR = &eventPR{Number: w.PR, URL: w.PRURL, Title: w.PRTitle}
		if typ == "merged" {
			ev.PR.Commit = w.PRCommit
		}
	}
	switch typ {
	case "started":
		// When the agent got its task, not when the watch saw it. A
		// worktree found again after a long while is not that old news.
		if !w.Started.IsZero() && time.Since(w.Started) < time.Hour {
			ev.At = w.Started
		}
	case "review":
		if rv := w.Review; rv != nil {
			ev.Review = &eventReview{State: "clean", Count: rv.Count, Findings: rv.Findings}
			if rv.Count > 0 {
				ev.Review.State = "findings"
			}
			if ev.Review.Findings == nil {
				ev.Review.Findings = []fleet.ReviewFinding{}
			}
		}
	case "checks_failed":
		if c := w.Checks; c != nil {
			ev.Checks = &eventChecks{Commit: c.Commit, URL: c.URL, Reason: c.Reason, Failed: c.Failed}
			if ev.Checks.Failed == nil {
				ev.Checks.Failed = []string{}
			}
		}
	}
	return ev
}

// agentEvent says that the agent in a worktree Hagos made now waits for
// you (blocked), or is done with its turn (done). kind is the agent's. It
// tells whether the event is in the log.
func agentEvent(typ, machine string, wt fleet.RemoteWorktree, kind string) (logged bool) {
	ev := worktreeState{Machine: machine, RemoteWorktree: wt}.event(typ)
	if o, ok := loadEventState(); ok {
		// The PR the watch last saw, so the plugin knows what the work is.
		if w, ok := o.Worktrees[machine+"|"+wt.Path]; ok && w.Branch == wt.Branch && w.PR != 0 {
			ev.PR = &eventPR{Number: w.PR, URL: w.PRURL, Title: w.PRTitle}
		}
	}
	ev.Agent, ev.CostUSD = kind, wt.CostUSD
	return emitEvent(ev)
}

// eventState is what the watch saw last, kept in events.json so a restart
// (or a Mac that slept) still finds what changed meanwhile.
type eventState struct {
	At        time.Time                `json:"at"`
	PRs       bool                     `json:"prs"`               // PR state was followed
	Reviews   bool                     `json:"reviews,omitempty"` // and the review files
	Worktrees map[string]worktreeState `json:"worktrees"`
}

func eventStateFile() string { return filepath.Join(config.StateDir(), "events.json") }

func loadEventState() (eventState, bool) {
	st, ok := readEventState()
	if !ok || time.Since(st.At) > eventsSeenTTL {
		return eventState{}, false
	}
	return st, true
}

// readEventState is the last state, however old it is.
func readEventState() (eventState, bool) {
	var st eventState
	data, err := os.ReadFile(eventStateFile())
	if err != nil || json.Unmarshal(data, &st) != nil {
		return eventState{}, false
	}
	return st, true
}

// listPR is the PR of the worktree at path on machine, as the watch service here
// last saw it on GitHub, or nil. One of another branch it had before does not
// count.
func (st eventState) listPR(machine, path, branch string) *fleet.ListPR {
	w, ok := st.Worktrees[machine+"|"+path]
	if !ok || w.PR == 0 || w.Branch != branch {
		return nil
	}
	return &fleet.ListPR{Number: w.PR, URL: w.PRURL, State: strings.ToLower(w.PRState), Title: w.PRTitle}
}

func saveEventState(st eventState) error {
	if err := os.MkdirAll(config.StateDir(), 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(st)
	return config.WriteFileAtomic(eventStateFile(), data, 0o600)
}

// eventWatcher finds the events, every 10 seconds in the watch service.
type eventWatcher struct {
	running sync.Mutex
	prs     *prPoller
	warned  map[string]bool
	merged  map[string]bool // repo#number: merged PRs kept in the table of merged PRs

	// Auto gc right after a PR is merged or closed. gc removes those
	// worktrees (autoGC; false: another gc runs, try again), gcPaths are
	// the worktrees on this machine with auto_gc. A nil gc is off.
	gc      func(ended map[string]endedPR) bool
	gcPaths map[string]bool
	prPaths map[string]bool // the ones whose merge mainWatch wants to know of
	pathsAt time.Time
	gcLast  map[string]string // the worktrees gc last ran for, and their PR state
	gcAt    time.Time
}

func newEventWatcher() *eventWatcher {
	return &eventWatcher{prs: &prPoller{}, warned: map[string]bool{}, merged: map[string]bool{}}
}

// tick looks for events beside the watch loop: git and gh take a while.
// It looks also when no plugin asks: the event log gets them all.
func (ew *eventWatcher) tick(cfg config.Config, states []fleet.MachineState) {
	if !ew.running.TryLock() {
		return
	}
	goSafe("events", func() {
		defer ew.running.Unlock()
		local, unread := localWorktrees(cfg)
		if time.Since(ew.pathsAt) >= prLookEvery {
			ew.gcPaths, ew.prPaths = followedWorktrees(cfg)
			ew.pathsAt = time.Now()
		}
		ew.check(states, local, unread)
	})
}

// check compares what the machines have now with the last state, sends
// the difference as events and keeps the new state. The first time, and when
// the last look is too old, it only keeps the state: what was there before is
// no news. Except for the pieces of workstreams: their lead must hear how they
// ended, also when this Mac slept for days.
func (ew *eventWatcher) check(states []fleet.MachineState, local []fleet.RemoteWorktree, localUnread []string) {
	old, had := loadEventState()
	if !had {
		old = oldPieces()
	}
	cur := map[string]worktreeState{}
	add := func(machine string, list []fleet.RemoteWorktree) {
		for _, wt := range list {
			w := worktreeState{Machine: machine, RemoteWorktree: wt}
			if o, ok := old.Worktrees[w.key()]; ok && o.Branch == w.Branch {
				w.PR, w.PRState, w.PRURL, w.PRTitle, w.PRCommit, w.PRBase = o.PR, o.PRState, o.PRURL, o.PRTitle, o.PRCommit, o.PRBase
			}
			cur[w.key()] = w
		}
	}
	add(fleet.LocalName(), local)
	seen := map[string]bool{fleet.LocalName(): true} // machines whose worktrees we know now
	unread := map[string]bool{}                      // machine|repo: its worktrees are unknown now
	for _, p := range localUnread {
		unread[fleet.LocalName()+"|"+p] = true
	}
	followed := map[string]bool{}
	for _, st := range states {
		followed[st.Machine.Name] = true
		// An old Hagos there does not send its worktrees.
		if st.Online && !st.HerdrDown && st.Event.Worktrees != nil {
			seen[st.Machine.Name] = true
			add(st.Machine.Name, *st.Event.Worktrees)
			for _, p := range st.Event.UnreadRepos {
				unread[st.Machine.Name+"|"+p] = true
			}
		}
	}
	// A machine we cannot reach now, or a repo it cannot read, keeps what
	// it had; a machine no longer followed is dropped without events.
	var gone []worktreeState
	for _, key := range config.SortedKeys(old.Worktrees) {
		o := old.Worktrees[key]
		if _, ok := cur[key]; ok {
			continue
		}
		switch {
		case !seen[o.Machine] && followed[o.Machine], unread[o.Machine+"|"+o.Primary]:
			cur[key] = o
		case seen[o.Machine]:
			gone = append(gone, o)
		}
	}

	// Asking GitHub costs calls, so only when a plugin wants to know (a
	// deployed event needs the merged PRs), deploys come in, a workstream
	// runs (its lead is told of merged PRs), a child waits in the queue (a
	// merged PR makes a place for it), or auto gc or mainWatch: then only for
	// their worktrees, and it gives no PR events.
	wantPRs := events.wanted("pr", "merged", "closed", "deployed") || deploysUsed.Load() || streamsRun() || childrenWait()
	var looked map[string]time.Time // when GitHub was asked about each repo
	start := time.Now()
	switch {
	case wantPRs:
		looked = ew.lookUpPRs(cur, gone)
	case (ew.gc != nil && len(ew.gcPaths) > 0) || len(ew.prPaths) > 0:
		mine := map[string]worktreeState{}
		for key, w := range cur {
			if w.Machine == fleet.LocalName() && (ew.prPaths[w.Path] || (ew.gc != nil && ew.gcPaths[w.Path])) {
				mine[key] = w
			}
		}
		ew.lookUpPRs(mine, nil)
		maps.Copy(cur, mine)
	}
	ew.keepMerged(cur, gone)
	if wantPRs {
		// After keepMerged: a deploy that waits for this look finds its
		// merged PRs in the table.
		prLooks.record(start, followedRepos(cur, gone), looked)
	}
	var evs []pluginEvent
	if had || len(old.Worktrees) > 0 {
		now := cur
		if !had { // the other worktrees are not new, only not known
			now = maps.Clone(cur)
			maps.DeleteFunc(now, func(key string, _ worktreeState) bool {
				_, known := old.Worktrees[key]
				return !known
			})
		}
		evs = diffEvents(old.Worktrees, now, gone, wantPRs && old.PRs, old.Reviews)
		ew.addCauses(evs)
		for i := range evs {
			// The id now, so offerLoops can name the event.
			if evs[i].ID == "" {
				evs[i].ID = newEventID()
			}
			emitEvent(evs[i])
		}
		offerLoops(evs, time.Now())
	}
	st := eventState{At: time.Now(), PRs: wantPRs, Reviews: true, Worktrees: cur}
	if err := saveEventState(st); err != nil {
		ew.warnOnce("events: could not keep the state: " + err.Error())
	}
	// Auto gc can remove a worktree before the PR feedback sees that its PR
	// ended, and then nothing else forgets what is kept about the PR.
	for _, ev := range evs {
		if (ev.Type == "merged" || ev.Type == "closed") && ev.Machine == fleet.LocalName() && ev.PR != nil {
			forgetPRState(ev.PR.URL, strings.ToUpper(ev.Type))
		}
	}
	// Before auto gc, so it does not remove the branch while git fetches
	// in the same repo.
	pullMerged(evs, cur, gone)
	// After the merged event: the next look finds the worktree gone and
	// says destroyed.
	ew.autoGC(cur)
}

// pullMerged pulls, for each merged event of a PR from this machine, the
// branch it merged into in the repo's main checkout (pull_on_merge), so
// that checkout has the work. PRs that merged into the same branch since
// the last look give one pull.
func pullMerged(evs []pluginEvent, cur map[string]worktreeState, gone []worktreeState) {
	type base struct{ primary, branch string }
	var todo []base
	why := map[base][]string{}
	for _, ev := range evs {
		if ev.Type != "merged" || ev.Machine != fleet.LocalName() || ev.PR == nil {
			continue
		}
		w, ok := mergedWorktree(ev, cur, gone)
		if !ok || w.Primary == "" {
			continue
		}
		b := base{w.Primary, w.PRBase}
		if why[b] == nil {
			todo = append(todo, b)
		}
		why[b] = append(why[b], fmt.Sprintf("#%d", ev.PR.Number))
	}
	for _, b := range todo {
		prs := strings.Join(why[b], ", ")
		moved, err := pullBranch(b.primary, b.branch)
		switch {
		case err != nil:
			logf("could not pull %s after PR %s merged: %v", config.Tilde(b.primary), prs, err)
		case moved:
			logf("pulled %s in %s after PR %s merged", config.FirstNonEmpty(b.branch, "the default branch"), config.Tilde(b.primary), prs)
		}
	}
}

// mergedWorktree is the worktree, there now or just gone, that a merged
// event is about.
func mergedWorktree(ev pluginEvent, cur map[string]worktreeState, gone []worktreeState) (worktreeState, bool) {
	match := func(w worktreeState) bool {
		return w.Machine == ev.Machine && config.FirstNonEmpty(w.GitHub, w.Repo) == ev.Repo && w.Name == ev.Worktree &&
			w.Branch == ev.Branch && w.PR == ev.PR.Number
	}
	for _, w := range cur {
		if match(w) {
			return w, true
		}
	}
	for _, w := range gone {
		if match(w) {
			return w, true
		}
	}
	return worktreeState{}, false
}

// pullBranch fast-forwards branch in the main checkout primary, unless its
// repo has pull_on_merge = false (a variable for tests).
var pullBranch = func(primary, branch string) (bool, error) {
	r, err := git.Find(primary)
	if err != nil {
		return false, err
	}
	r = r.PrimaryRepo()
	if rc, err := config.Load(r); err != nil || !rc.PullOnMerge {
		return false, err
	}
	return r.PullBranch(branch)
}

// autoGC hands the worktrees on this machine whose PR was merged or closed
// to auto gc: at once when one is new, else once a minute. So one kept
// because you had not seen the agent's last reply goes about a minute
// after you have, and one kept for another reason is not looked at on
// every tick.
func (ew *eventWatcher) autoGC(cur map[string]worktreeState) {
	if ew.gc == nil {
		return
	}
	ended := map[string]endedPR{}
	news := false
	for _, w := range cur {
		if w.Machine != fleet.LocalName() || !ew.gcPaths[w.Path] || prEndReason(w.PR, w.PRState) == "" {
			continue
		}
		if time.Since(w.prCheckedAt) >= prLookEvery || w.prCheckedAt.Before(w.Born) {
			continue
		}
		ended[w.Path] = endedPR{ghPR{Number: w.PR, State: w.PRState, URL: w.PRURL, Title: w.PRTitle}, w.Branch}
		news = news || ew.gcLast[w.Path] != fmt.Sprintf("%d %s", w.PR, w.PRState)
	}
	if len(ended) == 0 || (!news && time.Since(ew.gcAt) < prLookEvery) {
		return
	}
	if ew.gc(ended) {
		ew.gcLast, ew.gcAt = map[string]string{}, time.Now()
		for path, pr := range ended {
			ew.gcLast[path] = fmt.Sprintf("%d %s", pr.Number, pr.State)
		}
	}
}

// diffEvents are the events between the old and the current worktrees.
// gone are the old ones no longer there, with their PR looked up again.
// prEvents and reviews say if the old state followed the PRs and the
// review files: without that, what is there now is no news.
func diffEvents(old, cur map[string]worktreeState, gone []worktreeState, prEvents, reviews bool) []pluginEvent {
	var out []pluginEvent
	for _, key := range config.SortedKeys(cur) {
		c := cur[key]
		o, ok := old[key]
		if !ok {
			// Only started: a worktree that comes with a PR already open
			// (one we could not see for a while) has had its pr event.
			out = append(out, c.event("started"))
			continue
		}
		if !o.Born.IsZero() && !c.Born.IsZero() && !o.Born.Equal(c.Born) {
			// Destroyed and made again under the same name between two
			// looks: two worktrees, not one. The old one went before the
			// new one was made, so destroyed is no later than that.
			gone := o.event("destroyed")
			if gone.At.IsZero() || gone.At.After(c.Born) {
				gone.At = c.Born
			}
			out = append(out, gone, c.event("started"))
			continue
		}
		if reviews && c.Review != nil && (o.Review == nil || !o.Review.At.Equal(c.Review.At)) {
			out = append(out, c.event("review"))
		}
		if c.Checks != nil && (o.Checks == nil || !o.Checks.At.Equal(c.Checks.At)) {
			out = append(out, c.event("checks_failed"))
		}
		if prEvents {
			out = append(out, prEventsBetween(o, c)...)
		}
	}
	for _, g := range gone {
		if prEvents {
			out = append(out, prEventsBetween(old[g.key()], g)...)
		}
		out = append(out, g.event("destroyed"))
	}
	return out
}

// prEventsBetween are the PR events from o to c, the same worktree.
func prEventsBetween(o, c worktreeState) []pluginEvent {
	if c.PR == 0 {
		return nil
	}
	end := map[string]string{"MERGED": "merged", "CLOSED": "closed"}[c.PRState]
	if c.PR != o.PR {
		// A PR merged within a minute of opening still gets its pr event.
		out := []pluginEvent{c.event("pr")}
		if end != "" {
			out = append(out, c.event(end))
		}
		return out
	}
	if end != "" && o.PRState == "OPEN" {
		return []pluginEvent{c.event(end)}
	}
	return nil
}

// lookUpPRs fills in each worktree's PR. Ask at once for a repo with
// a worktree that just went (so a PR auto gc removed still gives merged)
// or one a deploy waits for. A deploy needs an answer for every branch
// of its repo, with the time GitHub was asked, even for cached answers.
func (ew *eventWatcher) lookUpPRs(cur map[string]worktreeState, gone []worktreeState) map[string]time.Time {
	force := map[string]bool{}
	var keys []prKey
	add := func(w worktreeState) {
		if w.GitHub != "" && w.Branch != "" {
			keys = append(keys, prKey{w.GitHub, w.Branch})
			if _, ok := force[w.GitHub]; !ok {
				force[w.GitHub] = prLooks.takeAsk(w.GitHub)
			}
		}
	}
	for _, w := range cur {
		add(w)
	}
	for _, w := range gone {
		add(w)
		if w.PRState == "" || w.PRState == "OPEN" {
			force[w.GitHub] = true
		}
	}

	answers := ew.prs.look(keys, force)
	looked := map[string]time.Time{}
	for k, a := range answers {
		if a.err != nil {
			ew.warnOnce("events: PRs of " + k.slug + ": " + a.err.Error())
			looked[k.slug] = time.Time{}
		} else if at, ok := looked[k.slug]; !ok || a.at.Before(at) {
			looked[k.slug] = a.at
		}
	}
	maps.DeleteFunc(looked, func(_ string, t time.Time) bool { return t.IsZero() })

	set := func(w *worktreeState) {
		w.prCheckedAt = time.Time{}
		a, ok := answers[prKey{w.GitHub, w.Branch}]
		if !ok || a.err != nil {
			return
		}
		pr := a.pr
		if pr.Number != 0 {
			w.prCheckedAt = a.at
			w.PR, w.PRState, w.PRURL, w.PRTitle, w.PRCommit, w.PRBase = pr.Number, pr.State, pr.URL, pr.Title, pr.MergeCommit.OID, pr.BaseRefName
		}
	}
	for key, w := range cur {
		set(&w)
		cur[key] = w
	}
	for i := range gone {
		set(&gone[i])
	}
	return looked
}

// followedRepos are the repos whose PRs the watch follows: the ones with a
// worktree, now or just gone.
func followedRepos(cur map[string]worktreeState, gone []worktreeState) map[string]bool {
	out := map[string]bool{}
	for _, w := range cur {
		if w.GitHub != "" && w.Branch != "" {
			out[w.GitHub] = true
		}
	}
	for _, g := range gone {
		if g.GitHub != "" && g.Branch != "" {
			out[g.GitHub] = true
		}
	}
	return out
}

func (ew *eventWatcher) warnOnce(msg string) {
	if !ew.warned[msg] {
		ew.warned[msg] = true
		logf("%s", msg)
	}
}

// startTask is the task in what was typed to start work, for a failed
// event: a plugin's link is that plugin's task.
func startTask(text string, cfg config.Config) *fleet.EventTask {
	words := strings.Fields(text)
	if len(words) == 0 {
		return nil
	}
	if strings.HasPrefix(words[0], "https://") {
		plugins, _ := pluginsOf(cfg)
		for _, p := range plugins {
			if info, err := p.describe(); err == nil && info.has("resolve") && info.matches(words[0]) {
				return &fleet.EventTask{Kind: "plugin", Plugin: p.Name, ID: words[0]}
			}
		}
	}
	return parseTask(words, "", cfg).eventTask()
}
