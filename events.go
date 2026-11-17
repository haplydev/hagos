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
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// eventTask is what a worktree was started with, as .agentctl/task.json
// keeps it.
type eventTask struct {
	Kind   string `json:"kind"`
	ID     string `json:"id,omitempty"`
	Plugin string `json:"plugin,omitempty"`
	Title  string `json:"title,omitempty"`
}

const taskJSONFile = ".agentctl/task.json"

func (t Task) eventTask() *eventTask {
	return &eventTask{Kind: t.Kind, ID: t.ID, Plugin: t.Plugin, Title: t.Title}
}

// readTaskJSON is the task the worktree was started with, or nil.
func readTaskJSON(worktree string) *eventTask {
	data, err := readIn(worktree, taskJSONFile)
	if err != nil {
		return nil
	}
	var t eventTask
	if json.Unmarshal(data, &t) != nil {
		return nil
	}
	return &t
}

type eventPR struct {
	Number int    `json:"number"`
	URL    string `json:"url,omitempty"`
	Title  string `json:"title,omitempty"`
}

// pluginEvent is what a plugin's event hook gets on stdin.
type pluginEvent struct {
	ID       string     `json:"id"`
	Type     string     `json:"type"` // started, failed, pr, merged, closed, destroyed, notify
	At       time.Time  `json:"at"`
	Machine  string     `json:"machine,omitempty"`
	Repo     string     `json:"repo,omitempty"` // GitHub owner/name, else the repo's folder name
	Worktree string     `json:"worktree,omitempty"`
	Branch   string     `json:"branch,omitempty"`
	Task     *eventTask `json:"task,omitempty"`
	PR       *eventPR   `json:"pr,omitempty"`
	Start    string     `json:"start,omitempty"` // failed: what was to start
	Error    string     `json:"error,omitempty"` // failed: why
	Title    string     `json:"title,omitempty"` // notify
	Body     string     `json:"body,omitempty"`  // notify
}

// The events found by comparing states, as opposed to failed and notify.
var stateEvents = []string{"started", "pr", "merged", "closed", "destroyed"}

const (
	eventTimeout  = 30 * time.Second
	eventMaxAge   = 24 * time.Hour // an event not sent by then is dropped
	eventsSeenTTL = 24 * time.Hour // older state is not compared with: it would be old news
	prLookEvery   = time.Minute
)

var (
	eventRetryMin = time.Minute
	eventRetryMax = time.Hour
)

// --- the worktrees on a machine ---

// remoteWorktree is a worktree agentctl made, as `node events` sends it.
type remoteWorktree struct {
	Name    string     `json:"name"`
	Path    string     `json:"path"`
	Primary string     `json:"primary"`          // the repo's main checkout
	Repo    string     `json:"repo"`             // the repo's folder name
	GitHub  string     `json:"github,omitempty"` // owner/name on GitHub
	Branch  string     `json:"branch"`
	Task    *eventTask `json:"task,omitempty"`
}

var worktreeCache struct {
	sync.Mutex
	at     time.Time
	list   []remoteWorktree
	unread []string
}

// localWorktrees lists the worktrees agentctl made on this machine, in
// every repo it knows, and the repos (main checkouts) it could not read:
// their worktrees are not gone, only unknown. The list is kept for 15
// seconds: node events asks every 2.
func localWorktrees(cfg Config) (list []remoteWorktree, unread []string) {
	worktreeCache.Lock()
	defer worktreeCache.Unlock()
	if time.Since(worktreeCache.at) < 15*time.Second {
		return slices.Clone(worktreeCache.list), slices.Clone(worktreeCache.unread)
	}
	list = []remoteWorktree{}
	for _, kr := range knownRepos(cfg) {
		r, err := findRepo(kr.Path)
		if err != nil {
			// As git would name it, to match the Primary of its worktrees.
			p, _ := filepath.EvalSymlinks(kr.Path)
			unread = append(unread, firstNonEmpty(p, kr.Path))
			continue
		}
		// A config this agentctl cannot read (a newer key, a typo while
		// you edit it) must not make the worktrees look gone.
		rc, err := loadConfig(r)
		if err != nil {
			unread = append(unread, r.Primary)
			continue
		}
		wts, err := r.Worktrees()
		if err != nil {
			unread = append(unread, r.Primary)
			continue
		}
		root := rc.worktreeRoot(r)
		slug := ""
		if origin, err := git(r.Primary, "remote", "get-url", "origin"); err == nil {
			slug = githubSlug(origin)
		}
		for _, wt := range wts {
			// Only worktrees agentctl made, as gc.
			if !strings.HasPrefix(wt.Path, root+string(os.PathSeparator)) {
				continue
			}
			list = append(list, remoteWorktree{Name: filepath.Base(wt.Path), Path: wt.Path, Primary: r.Primary,
				Repo: r.Name, GitHub: slug, Branch: wt.Branch, Task: readTaskJSON(wt.Path)})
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
}

var events = &eventBus{wants: map[string][]string{}, wake: map[string]chan struct{}{}}

// set says which plugins want which events. The plugin runner calls it on
// each tick.
func (b *eventBus) set(wants map[string][]string) {
	b.mu.Lock()
	defer b.mu.Unlock()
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

// emitEvent puts ev in the queue of each plugin that asked for its type.
// Outside the watch service no plugin has asked, and it does nothing.
func emitEvent(ev pluginEvent) { events.emit(ev) }

func (b *eventBus) emit(ev pluginEvent) {
	if ev.ID == "" {
		ev.ID = newEventID()
	}
	if ev.At.IsZero() {
		ev.At = time.Now().UTC()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, name := range sortedKeys(b.wants) {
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
	return filepath.Join(stateDir(), "plugin-events", name+".json")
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
	return writeFileAtomic(path, data, 0o600)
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
		if msg := lastLine(strings.TrimSpace(stderr.String())); msg != "" {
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
	remoteWorktree
	PR      int    `json:"pr,omitempty"`
	PRState string `json:"prState,omitempty"` // OPEN, MERGED, CLOSED
	PRURL   string `json:"prUrl,omitempty"`
	PRTitle string `json:"prTitle,omitempty"`
}

func (w worktreeState) key() string { return w.Machine + "|" + w.Path }

func (w worktreeState) event(typ string) pluginEvent {
	ev := pluginEvent{Type: typ, Machine: w.Machine, Repo: firstNonEmpty(w.GitHub, w.Repo),
		Worktree: w.Name, Branch: w.Branch, Task: w.Task}
	if w.PR != 0 && typ != "started" {
		ev.PR = &eventPR{Number: w.PR, URL: w.PRURL, Title: w.PRTitle}
	}
	return ev
}

// eventState is what the watch saw last, kept in events.json so a restart
// (or a Mac that slept) still finds what changed meanwhile.
type eventState struct {
	At        time.Time                `json:"at"`
	PRs       bool                     `json:"prs"` // PR state was followed
	Worktrees map[string]worktreeState `json:"worktrees"`
}

func eventStateFile() string { return filepath.Join(stateDir(), "events.json") }

func loadEventState() (eventState, bool) {
	var st eventState
	data, err := os.ReadFile(eventStateFile())
	if err != nil || json.Unmarshal(data, &st) != nil || time.Since(st.At) > eventsSeenTTL {
		return eventState{}, false
	}
	return st, true
}

func saveEventState(st eventState) error {
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(st)
	return writeFileAtomic(eventStateFile(), data, 0o600)
}

// ghPR is a branch's newest PR as GitHub has it.
type ghPR struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	URL    string `json:"url"`
	Title  string `json:"title"`
}

type prLook struct {
	at       time.Time
	byBranch map[string]ghPR // every branch asked about; Number 0 is no PR
}

// eventWatcher finds the events on each tick of the watch loop.
type eventWatcher struct {
	running sync.Mutex
	prs     map[string]prLook // by GitHub owner/name
	warned  map[string]bool
}

func newEventWatcher() *eventWatcher {
	return &eventWatcher{prs: map[string]prLook{}, warned: map[string]bool{}}
}

// tick looks for events beside the watch loop: git and gh take a while.
func (ew *eventWatcher) tick(cfg Config, fleet []machineState) {
	if !events.wanted(stateEvents...) || !ew.running.TryLock() {
		return
	}
	go func() {
		defer ew.running.Unlock()
		local, unread := localWorktrees(cfg)
		ew.check(fleet, local, unread)
	}()
}

// check compares what the machines have now with the last state, sends
// the difference as events and keeps the new state. The first time, it only
// keeps the state: what was there before is no news.
func (ew *eventWatcher) check(fleet []machineState, local []remoteWorktree, localUnread []string) {
	old, had := loadEventState()
	cur := map[string]worktreeState{}
	add := func(machine string, list []remoteWorktree) {
		for _, wt := range list {
			w := worktreeState{Machine: machine, remoteWorktree: wt}
			if o, ok := old.Worktrees[w.key()]; ok && o.Branch == w.Branch {
				w.PR, w.PRState, w.PRURL, w.PRTitle = o.PR, o.PRState, o.PRURL, o.PRTitle
			}
			cur[w.key()] = w
		}
	}
	add(localName(), local)
	seen := map[string]bool{localName(): true} // machines whose worktrees we know now
	unread := map[string]bool{}                // machine|repo: its worktrees are unknown now
	for _, p := range localUnread {
		unread[localName()+"|"+p] = true
	}
	followed := map[string]bool{}
	for _, st := range fleet {
		followed[st.m.Name] = true
		// An old agentctl there does not send its worktrees.
		if st.online && !st.herdrDown && st.ev.Worktrees != nil {
			seen[st.m.Name] = true
			add(st.m.Name, *st.ev.Worktrees)
			for _, p := range st.ev.UnreadRepos {
				unread[st.m.Name+"|"+p] = true
			}
		}
	}
	// A machine we cannot reach now, or a repo it cannot read, keeps what
	// it had; a machine no longer followed is dropped without events.
	var gone []worktreeState
	for _, key := range sortedKeys(old.Worktrees) {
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

	wantPRs := events.wanted("pr", "merged", "closed")
	if wantPRs {
		ew.lookUpPRs(cur, gone)
	}
	if had {
		for _, ev := range diffEvents(old.Worktrees, cur, gone, wantPRs && old.PRs) {
			emitEvent(ev)
		}
	}
	if err := saveEventState(eventState{At: time.Now(), PRs: wantPRs, Worktrees: cur}); err != nil {
		ew.warnOnce("events: could not keep the state: " + err.Error())
	}
}

// diffEvents are the events between the old and the current worktrees.
// gone are the old ones no longer there, with their PR looked up again.
func diffEvents(old, cur map[string]worktreeState, gone []worktreeState, prEvents bool) []pluginEvent {
	var out []pluginEvent
	for _, key := range sortedKeys(cur) {
		c := cur[key]
		o, ok := old[key]
		switch {
		case !ok:
			// Only started: a worktree that comes with a PR already open
			// (one we could not see for a while) has had its pr event.
			out = append(out, c.event("started"))
		case prEvents:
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

// lookUpPRs fills in each worktree's PR: one GitHub call per repo, at most
// once a minute. A repo with a worktree that just went is asked at once,
// so a PR that auto gc removed after its merge still gives merged.
func (ew *eventWatcher) lookUpPRs(cur map[string]worktreeState, gone []worktreeState) {
	branches := map[string][]string{}
	now := map[string]bool{}
	for _, w := range cur {
		if w.GitHub != "" && w.Branch != "" && !slices.Contains(branches[w.GitHub], w.Branch) {
			branches[w.GitHub] = append(branches[w.GitHub], w.Branch)
		}
	}
	for _, g := range gone {
		if g.GitHub != "" && g.Branch != "" {
			if !slices.Contains(branches[g.GitHub], g.Branch) {
				branches[g.GitHub] = append(branches[g.GitHub], g.Branch)
			}
			if g.PRState == "" || g.PRState == "OPEN" {
				now[g.GitHub] = true
			}
		}
	}
	for _, slug := range sortedKeys(branches) {
		look := ew.prs[slug]
		fresh := now[slug] || time.Since(look.at) >= prLookEvery ||
			slices.ContainsFunc(branches[slug], func(b string) bool { _, ok := look.byBranch[b]; return !ok })
		if fresh {
			found, err := lookupPRs(slug, branches[slug])
			if err != nil {
				ew.warnOnce("events: PRs of " + slug + ": " + err.Error())
			} else {
				look = prLook{at: time.Now(), byBranch: found}
				ew.prs[slug] = look
			}
		}
		set := func(w *worktreeState) {
			if pr, ok := look.byBranch[w.Branch]; ok && pr.Number != 0 {
				w.PR, w.PRState, w.PRURL, w.PRTitle = pr.Number, pr.State, pr.URL, pr.Title
			}
		}
		for key, w := range cur {
			if w.GitHub == slug {
				set(&w)
				cur[key] = w
			}
		}
		for i := range gone {
			if gone[i].GitHub == slug {
				set(&gone[i])
			}
		}
	}
	for slug := range ew.prs {
		if _, ok := branches[slug]; !ok {
			delete(ew.prs, slug)
		}
	}
}

func (ew *eventWatcher) warnOnce(msg string) {
	if !ew.warned[msg] {
		ew.warned[msg] = true
		logf("%s", msg)
	}
}

// lookupPRs asks GitHub for the newest PR of each branch in one repo (a
// variable for tests). Each branch asked about is in the answer.
var lookupPRs = func(slug string, branches []string) (map[string]ghPR, error) {
	owner, name, _ := strings.Cut(slug, "/")
	out := map[string]ghPR{}
	for chunk := range slices.Chunk(branches, 50) {
		var q strings.Builder
		q.WriteString("query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {")
		for i, b := range chunk {
			quoted, _ := json.Marshal(b)
			fmt.Fprintf(&q, " b%d: pullRequests(headRefName: %s, first: 1, orderBy: {field: CREATED_AT, direction: DESC}) { nodes { number state url title } }", i, quoted)
		}
		q.WriteString(" } }")
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		data, err := exec.CommandContext(ctx, "gh", "api", "graphql", "-f", "query="+q.String(),
			"-f", "owner="+owner, "-f", "name="+name).Output()
		cancel()
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) && len(ee.Stderr) > 0 {
				return nil, errors.New(lastLine(strings.TrimSpace(string(ee.Stderr))))
			}
			return nil, err
		}
		var resp struct {
			Data struct {
				Repository map[string]struct {
					Nodes []ghPR `json:"nodes"`
				} `json:"repository"`
			} `json:"data"`
		}
		if err := json.Unmarshal(data, &resp); err != nil {
			return nil, err
		}
		for i, b := range chunk {
			var pr ghPR
			if nodes := resp.Data.Repository[fmt.Sprintf("b%d", i)].Nodes; len(nodes) > 0 {
				pr = nodes[0]
			}
			out[b] = pr
		}
	}
	return out, nil
}

// startTask is the task in what was typed to start work, for a failed
// event: a plugin's link is that plugin's task.
func startTask(text string, cfg Config) *eventTask {
	words := strings.Fields(text)
	if len(words) == 0 {
		return nil
	}
	if strings.HasPrefix(words[0], "https://") {
		plugins, _ := cfg.plugins()
		for _, p := range plugins {
			if info, err := p.describe(); err == nil && info.has("resolve") && info.matches(words[0]) {
				return &eventTask{Kind: "plugin", Plugin: p.Name, ID: words[0]}
			}
		}
	}
	return parseTask(words, "", cfg).eventTask()
}
