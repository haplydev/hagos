package fleet

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/proxy"
)

// EventsHeartbeat is how often `hagos node events` emits a keep-alive line.
const EventsHeartbeat = 15 * time.Second

// ReviewFinding is one finding of a review.
type ReviewFinding struct {
	N        int    `json:"n"`
	Title    string `json:"title"`
	Severity string `json:"severity,omitempty"` // high, medium, low
	Where    string `json:"where,omitempty"`    // path/to/file.py:120-140
	Body     string `json:"body,omitempty"`     // the rest, as Markdown
}

// WorktreeReview is a worktree's review file as the watch last saw it.
type WorktreeReview struct {
	At       time.Time       `json:"at"` // when it was written
	Count    int             `json:"count"`
	Findings []ReviewFinding `json:"findings,omitempty"`
}

// WorktreeChecks says that the checks of a worktree's PR failed, and that
// Hagos does not have its agent fix them (any more).
type WorktreeChecks struct {
	At     time.Time `json:"at"` // when the watch there found out
	URL    string    `json:"url,omitempty"`
	Commit string    `json:"commit,omitempty"`
	Reason string    `json:"reason"`           // why the agent does not fix them: not-sent, sent, limit, no-author, diverged
	Failed []string  `json:"failed,omitempty"` // the names of the checks: text from others
}

// RemoteWorktree is a worktree Hagos made, as `node events` sends it.
type RemoteWorktree struct {
	Name    string     `json:"name"`
	Path    string     `json:"path"`
	Primary string     `json:"primary"`          // the repo's main checkout
	Repo    string     `json:"repo"`             // the repo's folder name
	GitHub  string     `json:"github,omitempty"` // owner/name on GitHub
	Branch  string     `json:"branch"`
	Task    *EventTask `json:"task,omitempty"`
	// What a Hagos from before the review, blocked and done events
	// does not send.
	Started time.Time       `json:"started,omitzero"`   // when the agent got its task
	Born    time.Time       `json:"born,omitzero"`      // when git made the worktree: a new one at the same path has another
	CostUSD float64         `json:"cost_usd,omitempty"` // what its sessions cost so far
	Review  *WorktreeReview `json:"review,omitempty"`   // the review file, once it is written
	Checks  *WorktreeChecks `json:"checks,omitempty"`   // nil: they pass, or the agent has them. Still set while a rerun of the same commit goes on
}

// RemoteAgent is one running agent reported by `hagos node events`.
type RemoteAgent struct {
	Pane       string `json:"pane"`
	Name       string `json:"name"` // the worktree (what go takes)
	Path       string `json:"path,omitempty"`
	Agent      string `json:"agent"`   // herdr's agent name
	Kind       string `json:"kind"`    // claude, codex, ...
	Status     string `json:"status"`  // working, blocked, done, idle
	Context    string `json:"context"` // "myapp · you/eng-123"
	Review     bool   `json:"review"`  // a reviewer in a review tab
	Destroying bool   `json:"destroying,omitempty"`
	// PlanReady: the agent is done and stopped on a plan that waits for an
	// answer (plan_gate). Only set while it is done or idle.
	PlanReady bool `json:"plan_ready,omitempty"`
	// Stuck is why an agent on a machine a pool made stopped before its
	// work was pushed: its last words. Nobody sits at such a machine. Only
	// set while it is done or idle.
	Stuck string `json:"stuck,omitempty"`
}

// StuckTitle is the done notification of an agent on a pool's machine that
// stopped before its work was pushed.
const StuckTitle = "is stuck"

// RemoteRoute is one dev-server route reported by `hagos node events`.
type RemoteRoute struct {
	Host      string `json:"host"`
	Name      string `json:"name"`
	Repo      string `json:"repo"`
	Port      int    `json:"port"`
	Agent     string `json:"agent,omitempty"`
	Localhost bool   `json:"localhost,omitempty"`
	HTTPS     bool   `json:"https,omitempty"`
}

// NodeEvent is one line of `hagos node events` output.
type NodeEvent struct {
	Protocol int           `json:"protocol"`
	Agents   []RemoteAgent `json:"agents"`
	Routes   []RemoteRoute `json:"routes"`
	// The worktrees Hagos made here, for plugin events. nil from an
	// Hagos that does not send them.
	Worktrees   *[]RemoteWorktree `json:"worktrees,omitempty"`
	UnreadRepos []string          `json:"unreadRepos,omitempty"` // repos whose worktrees are unknown now (not gone)
	Error       string            `json:"error,omitempty"`       // herdr does not answer; the rest is not news
	API         string            `json:"api,omitempty"`         // where the machine serves the node API, when it does
	// What list -o json --all prints there, and its room (node info without
	// tools and secrets): a hub's list, name lookups and placement read them
	// from the watch instead of asking (view.go). nil from a Hagos that
	// does not send them.
	Rows *[]ListRow `json:"rows,omitempty"`
	Info *NodeInfo  `json:"info,omitempty"`
}

// WorktreeOf picks the worktree an agent is in from list: by path, or by
// name when the machine's Hagos sends no path and the name is of one.
func WorktreeOf(list []RemoteWorktree, path, name string) (RemoteWorktree, bool) {
	var found []RemoteWorktree
	for _, wt := range list {
		if path != "" && config.SamePath(wt.Path, path) {
			return wt, true
		}
		if path == "" && wt.Name == name {
			found = append(found, wt)
		}
	}
	if len(found) == 1 {
		return found[0], true
	}
	return RemoteWorktree{}, false
}

// Notification decides if a status change is worth telling you about.
func Notification(old, cur string) (title, sound string, ok bool) {
	switch {
	case old == cur:
		return "", "", false
	case cur == "blocked":
		return "needs your input", "Ping", true
	case old == "working" && (cur == "done" || cur == "idle"):
		return "is done", "Glass", true
	}
	return "", "", false
}

// PlanReadyTitle is the done notification of an agent that stopped on a
// plan (plan_gate): it waits for a go-ahead, not for you to look at work.
const PlanReadyTitle = "has a plan ready"

// AgentEventType is the event for an agent that went from old to cur: the
// same changes the watch notifies about.
func AgentEventType(old, cur string) string {
	switch {
	case old == cur:
	case cur == "blocked":
		return "blocked"
	case old == "working" && (cur == "done" || cur == "idle"):
		return "done"
	}
	return ""
}

// PhoneEvent maps a local or remote status change to the phone's filters.
// Review tabs are hidden on the phone. Only the result has a destination,
// the author's pane when available.
func PhoneEvent(old, cur, title string, review bool) string {
	event := AgentEventType(old, cur)
	if review {
		if event == "done" {
			return "review"
		}
		return ""
	}
	if event == "done" && (title == PlanReadyTitle || title == StuckTitle) {
		return "blocked"
	}
	return event
}

// Watch is the hub side of the watch service: it follows `hagos node
// events` on every other machine, one stream each, and keeps the last state
// of each. The stream comes from the machine's node API when it has one, else
// over ssh. A machine that drops off is retried with backoff; on reconnect
// its first line is its whole state again, so nothing is missed.
type Watch struct {
	mu      sync.Mutex
	state   map[string]*MachineState
	running map[string]context.CancelFunc
	via     map[string]string // how each followed machine is reached
	stopped bool              // Stop ran: follow nothing more
	synced  bool              // Sync ran: state has every machine
	follows sync.WaitGroup    // the follow goroutines
	away    awayTimes         // how long each member has been offline; only the Start loop uses it
	tunnels *TunnelHub        // active outbound tunnels from unreachable machines

	routesMu sync.Mutex
	owners   map[string]string    // local name of a member's app -> that member (Routes), kept in ownersFile
	refused  map[string]bool      // name + "@" + member: told already that it is another's
	missing  map[string]time.Time // name -> since when its owner's news, online, lacks it
}

// MachineState is the hub's last known state for one remote machine.
type MachineState struct {
	Machine   Machine
	Event     NodeEvent
	Online    bool
	HerdrDown bool   // the machine answers, its herdr does not: Event is the last good state
	Via       string // how the stream comes: "api" or "ssh"
	Err       string
	At        time.Time // when Event came

	rows string // Event.Rows as last saved for CachedRows
}

// NewWatch creates a fleet watcher.
func NewWatch() *Watch {
	fw := &Watch{
		state:   map[string]*MachineState{},
		running: map[string]context.CancelFunc{},
		via:     map[string]string{},
	}
	fw.tunnels = NewTunnelHub(fw.onTunnelEvent, fw.onTunnelState)
	return fw
}

// Tunnels returns the hub's outbound tunnel registry.
func (fw *Watch) Tunnels() *TunnelHub { return fw.tunnels }

func (fw *Watch) ensureTunnelState(m Member) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if fw.stopped {
		return
	}
	if st, ok := fw.state[m.Name]; ok {
		st.Machine = m.Machine()
	} else {
		fw.state[m.Name] = &MachineState{Machine: m.Machine()}
	}
}

func (fw *Watch) onTunnelState(m Member, online bool, why string) {
	fw.ensureTunnelState(m)
	if online {
		fw.mu.Lock()
		if st, ok := fw.state[m.Name]; ok && (!st.Online || st.Via != "tunnel") {
			fmt.Printf("%s  %s is online (over its tunnel)\n", time.Now().Format("15:04:05"), m.Name)
			st.Online, st.Via, st.Err = true, "tunnel", ""
		}
		fw.mu.Unlock()
	} else {
		fw.setOffline(m.Name, why)
	}
}

func (fw *Watch) onTunnelEvent(m Member, ev NodeEvent) {
	fw.ensureTunnelState(m)
	if ev.Protocol != ProtocolVersion {
		fw.setOffline(m.Name, fmt.Sprintf("speaks protocol %d, this hub %d", ev.Protocol, ProtocolVersion))
		return
	}
	fw.update(m.Machine(), "tunnel", ev)
}

func (fw *Watch) isOnline(name string) bool {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	st, ok := fw.state[name]
	return ok && st.Online
}

// worktreesOf names the worktrees the machine called name had when the
// watch saw it last.
func (fw *Watch) worktreesOf(name string) []string {
	var out []string
	for _, st := range fw.Snapshot() {
		if st.Machine.Name == name && st.Event.Worktrees != nil {
			for _, wt := range *st.Event.Worktrees {
				out = append(out, wt.Name+" ("+wt.Repo+")")
			}
		}
	}
	return out
}

// Start follows the machines. Every minute it reads the config again, so a
// machine added (or changed, or removed) while the watch runs is picked up.
func (fw *Watch) Start(cfg config.Config) {
	go func() {
		for !fw.isStopped() {
			if fresh, err := config.Load(&git.Repo{}); err == nil {
				cfg = fresh
			}
			// Members that went away for good (a short-lived machine that
			// was deleted) are forgotten; Sync below stops following them.
			for _, name := range fw.away.forgetGone(fw.isOnline, time.Now()) {
				fmt.Printf("%s  forgot %s: it joined by itself and has been away longer than its invite allows\n", time.Now().Format("15:04:05"), name)
				if work := fw.worktreesOf(name); len(work) > 0 {
					fmt.Printf("%s  %s had %s: hagos resume in the repo starts it again from origin\n", time.Now().Format("15:04:05"), name, strings.Join(work, ", "))
				}
			}
			// herdr failing for a moment must not drop the machines it fills in.
			if _, err := HerdrMachines(); err == nil {
				fw.Sync(RemoteMachines(cfg))
			}
			time.Sleep(time.Minute)
		}
	}()
}

// Sync reconciles the set of followed remote machines with ms.
func (fw *Watch) Sync(ms []Machine) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if fw.stopped {
		return
	}
	fw.synced = true
	want := map[string]bool{}
	for _, m := range ms {
		want[m.Name] = true
		if m.Tunnel {
			// Tunneled machines push their own connection to /v1/tunnel.
			if cancel, ok := fw.running[m.Name]; ok {
				cancel()
				delete(fw.running, m.Name)
				delete(fw.via, m.Name)
			}
			if st, ok := fw.state[m.Name]; ok {
				st.Machine = m
			} else {
				fw.state[m.Name] = &MachineState{Machine: m}
			}
			continue
		}
		via := m.Target + "|" + m.Session
		if _, ok := fw.running[m.Name]; ok && fw.via[m.Name] == via {
			continue
		}
		if cancel, ok := fw.running[m.Name]; ok {
			cancel() // reached another way now
		}
		ctx, cancel := context.WithCancel(context.Background())
		fw.running[m.Name], fw.via[m.Name] = cancel, via
		fw.state[m.Name] = &MachineState{Machine: m}
		fw.follows.Go(func() { fw.follow(ctx, m) })
		fmt.Printf("%s  following %s\n", time.Now().Format("15:04:05"), m.Name)
	}
	for name, cancel := range fw.running {
		if !want[name] {
			cancel()
			delete(fw.running, name)
			delete(fw.state, name)
			delete(fw.via, name)
		}
	}
	for name := range fw.state {
		if !want[name] {
			delete(fw.state, name)
			if fw.tunnels != nil {
				fw.tunnels.Disconnect(name)
			}
		}
	}
}

// Stop stops following every machine, and waits until their ssh
// processes are gone. The status file is left as it is: with the watch
// service stopped, nobody trusts it.
func (fw *Watch) Stop() {
	fw.mu.Lock()
	fw.stopped = true
	fw.synced = false // state is emptied: its members are not gone (Routes)
	for name, cancel := range fw.running {
		cancel()
		// Without a state, the follow that ends does not mark it offline.
		delete(fw.running, name)
		delete(fw.state, name)
		delete(fw.via, name)
	}
	fw.mu.Unlock()
	if fw.tunnels != nil {
		fw.tunnels.Close()
	}
	fw.follows.Wait()
}

func (fw *Watch) isStopped() bool {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	return fw.stopped
}

// Reachable splits machines into the ones worth asking and the ones the
// running watch service knows are down, with why. Without a watch service
// that answers, every machine is worth asking.
func Reachable(ms []Machine) (up []Machine, down map[string]string) {
	view := LoadView()
	down = map[string]string{}
	for _, m := range ms {
		if v, known := view[m.Name]; known && !v.Online {
			down[m.Name] = config.FirstNonEmpty(v.Err, "offline")
		} else {
			up = append(up, m)
		}
	}
	return up, down
}

func (fw *Watch) follow(ctx context.Context, m Machine) {
	backoff := time.Second
	for ctx.Err() == nil {
		gotLine := fw.followOnce(ctx, m)
		if gotLine {
			backoff = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, time.Minute)
	}
}

// followOnce reads one events stream until it ends or goes quiet for three
// heartbeats. It tells whether any line came. The stream comes from the node
// API when the machine has one, else (or when the API does not answer) over
// ssh.
func (fw *Watch) followOnce(parent context.Context, m Machine) bool {
	if m.hasAPI() {
		got, err := fw.followAPI(parent, m)
		if err == nil || got || parent.Err() != nil {
			return got
		}
		fmt.Printf("%s  %v; following %s over ssh\n", time.Now().Format("15:04:05"), err, m.Name)
	}
	return fw.followSSH(parent, m)
}

// streamEnd is why reading a stream stopped.
type streamEnd int

const (
	endClosed   streamEnd = iota // the stream ended
	endStopped                   // the watch stopped following
	endQuiet                     // no line for three heartbeats
	endProtocol                  // the machine speaks another protocol
	endSwitch                    // ssh, and the machine has an API now
)

// readLines handles the lines of one stream until it stops, and says why.
func (fw *Watch) readLines(ctx context.Context, m Machine, via string, lines <-chan []byte) (got bool, end streamEnd) {
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				return got, endClosed
			}
			var ev NodeEvent
			if json.Unmarshal(line, &ev) != nil {
				continue
			}
			if ev.Protocol != ProtocolVersion {
				fw.setOffline(m.Name, fmt.Sprintf("speaks protocol %d, this hub %d: hagos machine sync %s", ev.Protocol, ProtocolVersion, m.Name))
				return got, endProtocol
			}
			got = true
			fw.update(m, via, ev)
			if via == "ssh" {
				// Where the API is comes with every line. Once it is there
				// (machine sync set it up, or it answers again after a
				// restart), follow it there.
				SaveAPIAddr(m.Name, ev.API)
				if m.hasAPI() {
					return got, endSwitch
				}
			}
		case <-ctx.Done():
			return got, endStopped
		case <-time.After(3 * EventsHeartbeat):
			return got, endQuiet
		}
	}
}

// update keeps the last state of m from a line of its stream.
func (fw *Watch) update(m Machine, via string, ev NodeEvent) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	st, ok := fw.state[m.Name]
	if !ok {
		return
	}
	if !st.Online || st.Via != via {
		how := "over ssh"
		switch via {
		case "api":
			how = "over its node API"
		case "tunnel":
			how = "over its tunnel"
		}
		fmt.Printf("%s  %s is online (%s)\n", time.Now().Format("15:04:05"), m.Name, how)
		st.Online, st.Via = true, via
	}
	if ev.Error != "" {
		// Keep what it had: herdr restarting is not every agent gone.
		if !st.HerdrDown {
			fmt.Printf("%s  %s: herdr does not answer: %s\n", time.Now().Format("15:04:05"), m.Name, ev.Error)
		}
		st.HerdrDown, st.Err = true, ev.Error
		return
	}
	st.Event, st.HerdrDown, st.Err, st.At = ev, false, "", time.Now()
	if ev.Rows != nil {
		// Kept for when it is offline (list shows its last rows) and for
		// completion; written only when they changed, not on every line.
		// The file's time is always when rows came last.
		rows := make([]ListRow, len(*ev.Rows))
		for i, r := range *ev.Rows {
			r.Machine = m.Name
			rows[i] = r
		}
		if data, err := json.Marshal(rows); err == nil && string(data) != st.rows {
			st.rows = string(data)
			SaveRows(m.Name, rows)
		} else if err == nil {
			// Not SaveRows when the file is gone: the machine was removed.
			_ = os.Chtimes(RowsCachePath(m.Name), st.At, st.At)
		}
	}
}

// followAPI reads the events of m from its node API. err is set when the
// stream did not start.
func (fw *Watch) followAPI(parent context.Context, m Machine) (bool, error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	resp, err := m.API(ctx, http.MethodGet, "/v1/events", nil, nil)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg := apiError(resp)
		markAPIFailed(m.Name, msg, apiRetry)
		return false, fmt.Errorf("%s: node API: %s", m.Name, msg)
	}
	lines := make(chan []byte)
	var readErr error
	go func() {
		defer close(lines)
		readErr = readSSE(resp.Body, func(line []byte) {
			select {
			case lines <- append([]byte(nil), line...):
			case <-ctx.Done():
			}
		})
	}()
	got, end := fw.readLines(ctx, m, "api", lines)
	cancel() // ends the request, so the reader above returns
	switch end {
	case endClosed:
		<-lines // closed: readErr is set
		fw.setOffline(m.Name, fmt.Sprintf("node API: the stream ended (%v)", FirstErr(readErr, io.EOF)))
	case endQuiet:
		fw.setOffline(m.Name, "no news for 45 seconds")
	}
	return got, nil
}

// followSSH reads the events of m from `hagos node events` over ssh.
func (fw *Watch) followSSH(parent context.Context, m Machine) bool {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	cmd := m.Cmd(ctx, false, m.HagosCommand(false, []string{"node", "events"}))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return false
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	// A process ssh started can outlive it and keep its output open; once
	// ssh is killed, Wait closes the pipes after this instead of waiting
	// for that process.
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		fw.setOffline(m.Name, err.Error())
		return false
	}
	lines := make(chan []byte)
	var scanErr error
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
		defer close(lines)
		for sc.Scan() {
			select {
			case lines <- append([]byte(nil), sc.Bytes()...):
			case <-ctx.Done():
				return
			}
		}
		scanErr = sc.Err()
	}()
	got, end := fw.readLines(ctx, m, "ssh", lines)
	if end == endClosed {
		err := cmd.Wait()
		fw.setOffline(m.Name, m.SSHError(FirstErr(scanErr, err, io.EOF), stderr.String()).Error())
		return got
	}
	// Do not wait for the stream to end: a process ssh left behind can keep
	// it open. Wait reaps ssh, which cancel kills, and closes the pipe.
	cancel()
	_ = cmd.Wait()
	if end == endQuiet {
		fw.setOffline(m.Name, "no news for 45 seconds")
	}
	return got
}

// FirstErr returns the first non-nil error in errs.
func FirstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

func (fw *Watch) setOffline(name, why string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	st, ok := fw.state[name]
	if !ok {
		return
	}
	if st.Online || st.Err != why {
		fmt.Printf("%s  %s is offline: %s\n", time.Now().Format("15:04:05"), name, why)
	}
	st.Online, st.Err = false, why
}

// Snapshot copies the state of every machine.
func (fw *Watch) Snapshot() []MachineState {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	var out []MachineState
	for _, st := range fw.state {
		out = append(out, *st)
	}
	return out
}

// Online is the other machines the watch reaches now, by name.
func (fw *Watch) Online() []Machine {
	var out []Machine
	for _, st := range fw.Snapshot() {
		if st.Online {
			out = append(out, st.Machine)
		}
	}
	slices.SortFunc(out, func(a, b Machine) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// validRoute tells whether a member's route has the name Hagos gives its
// worktree, and a port.
func validRoute(rr RemoteRoute) bool {
	return rr.Name != "" && rr.Repo != "" && rr.Host == config.HostName(rr.Repo, rr.Name) &&
		rr.Port > 0 && rr.Port < 65536
}

// Routes are the apps on other machines, served here on their local names
// through ssh. A name this machine has itself stays this machine's (the
// caller sees to that).
//
// A member cannot take another member's name: the first member to have a
// name keeps it while it is a member and has it, also while it is offline
// or reconnects, and for ownerGrace after its news no longer has it (a
// worktree that is made again). Others with the same name are refused. Members that are
// new to a name at the same time are taken in name order, not in the order
// the watch happens to see them.
func (fw *Watch) Routes(httpsPort int) map[string]proxy.Route {
	fw.mu.Lock()
	synced := fw.synced
	fw.mu.Unlock()
	states := fw.Snapshot()
	slices.SortFunc(states, func(a, b MachineState) int { return strings.Compare(a.Machine.Name, b.Machine.Name) })
	byName := map[string]*MachineState{}
	for i := range states {
		byName[states[i].Machine.Name] = &states[i]
	}
	has := func(st *MachineState, host string) bool {
		return slices.ContainsFunc(st.Event.Routes, func(rr RemoteRoute) bool { return rr.Host == host && validRoute(rr) })
	}

	fw.routesMu.Lock()
	defer fw.routesMu.Unlock()
	if fw.owners == nil {
		fw.owners, fw.refused, fw.missing = loadOwners(), map[string]bool{}, map[string]time.Time{}
	}
	changed := false
	now := time.Now()
	for host, owner := range fw.owners {
		// Gone from the fleet (known only once Sync ran: a watch that just
		// started knows no machine yet), or its news has not had the name
		// for ownerGrace. A member that reconnects has no news yet (At is
		// zero): it keeps it.
		st := byName[owner]
		release := st == nil && synced
		if st != nil && st.Online && !st.At.IsZero() {
			if has(st, host) {
				delete(fw.missing, host)
			} else if since, ok := fw.missing[host]; !ok {
				fw.missing[host] = now
			} else {
				release = now.Sub(since) >= ownerGrace
			}
		}
		if release {
			delete(fw.owners, host)
			delete(fw.missing, host)
			changed = true
			for key := range fw.refused {
				if strings.HasPrefix(key, host+"@") {
					delete(fw.refused, key)
				}
			}
		}
	}

	routes := map[string]proxy.Route{}
	for _, st := range states {
		if !st.Online {
			continue
		}
		m := st.Machine
		dial := func(ctx context.Context, port int) (net.Conn, error) {
			return DialSSH(ctx, m, port)
		}
		for _, rr := range st.Event.Routes {
			if !validRoute(rr) {
				continue
			}
			owner, ok := fw.owners[rr.Host]
			if !ok {
				owner, fw.owners[rr.Host], changed = m.Name, m.Name, true
			}
			if owner != m.Name {
				if key := rr.Host + "@" + m.Name; !fw.refused[key] {
					fw.refused[key] = true
					fmt.Printf("%s  %s also has %s, which is %s's; not serving it\n", time.Now().Format("15:04:05"), m.Name, rr.Host, owner)
				}
				continue
			}
			routes[rr.Host] = proxy.Route{
				Host: rr.Host, Name: rr.Name, Repo: rr.Repo, Port: rr.Port, Agent: rr.Agent,
				Localhost: rr.Localhost, HTTPS: rr.HTTPS, HTTPSPort: httpsPort,
				Machine: m.Name, DialRemote: dial,
			}
			index := config.Slugify(rr.Repo, 30) + ".local"
			routes[index] = proxy.Route{Host: index, Repo: rr.Repo, Index: true, HTTPS: rr.HTTPS, HTTPSPort: httpsPort}
		}
	}
	if changed {
		saveOwners(fw.owners)
	}
	return routes
}

// ownerGrace is how long a member keeps a name its news no longer has.
const ownerGrace = 10 * time.Minute

// ownersFile keeps which member has which local name, so a restart of the
// watch service does not give a name to the member that answers first.
func ownersFile() string { return filepath.Join(config.StateDir(), "fleet-names.json") }

func loadOwners() map[string]string {
	owners := map[string]string{}
	if data, err := os.ReadFile(ownersFile()); err == nil {
		_ = json.Unmarshal(data, &owners)
	}
	if owners == nil { // the file said null
		owners = map[string]string{}
	}
	return owners
}

func saveOwners(owners map[string]string) {
	data, err := json.Marshal(owners)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(ownersFile()), 0o700)
	}
	if err == nil {
		err = config.WriteFileAtomic(ownersFile(), append(data, '\n'), 0o600)
	}
	if err != nil {
		fmt.Printf("%s  could not save which machine has which local name: %v\n", time.Now().Format("15:04:05"), err)
	}
}

// NotifyCallbacks provides explicit notification hooks for RemoteNotifier.
type NotifyCallbacks struct {
	// AgentEvent sends the event, and tells whether it is in the event log.
	AgentEvent func(typ, machine string, wt RemoteWorktree, kind string) bool
	// Quiet tells that you need no notification when the agent in wt is
	// done, as another agent is told by the event. nil: you get all. It is
	// not asked for an agent that is stuck, or without an event in the log.
	Quiet      func(wt RemoteWorktree) bool
	Phone      func(event, pane, title, body string)
	EmitNotify func(title, body string)
	Notify     func(title, body, sound, agent string)
	UserAway   func() bool
}

// RemoteNotifier remembers the status of agents on other machines between
// ticks, like the watch loop does for this machine's.
type RemoteNotifier struct {
	cb    NotifyCallbacks
	prev  map[string]string    // machine|pane|kind -> status
	seen  map[string]bool      // machines whose first state came
	since map[string]time.Time // when it came: agents started later are news
	// New done agents in a worktree that looks old, and when the hub first
	// saw them: a new agent in an old worktree (reuse) shows the old start
	// until the machine's list of worktrees is new again.
	unsure map[string]time.Time
}

// listAge is how old a machine's list of worktrees may be.
const listAge = 20 * time.Second

// now is the hub's clock, for tests.
var now = time.Now

// clockSlack is how far a machine's clock may be from the hub's: a task
// that came this long before the watch started following the machine
// still counts as new.
const clockSlack = 30 * time.Second

// startedSince tells whether ra's worktree got its task after the watch
// started following its machine. known is false when the machine's list of
// worktrees does not have it yet (it is up to 15 seconds old): ask again
// at the next look.
func (rn *RemoteNotifier) startedSince(st MachineState, ra RemoteAgent) (started, known bool) {
	if ra.Review || st.Event.Worktrees == nil {
		return false, true
	}
	wt, ok := WorktreeOf(*st.Event.Worktrees, ra.Path, ra.Name)
	if !ok {
		return false, false
	}
	return wt.Started.After(rn.since[st.Machine.Name].Add(-clockSlack)), true
}

// NewRemoteNotifier creates a RemoteNotifier with explicit callbacks.
func NewRemoteNotifier(cb NotifyCallbacks) *RemoteNotifier {
	return &RemoteNotifier{
		cb:     cb,
		prev:   map[string]string{},
		seen:   map[string]bool{},
		since:  map[string]time.Time{},
		unsure: map[string]time.Time{},
	}
}

// Tick processes the latest fleet snapshot and fires notifications for changes.
func (rn *RemoteNotifier) Tick(states []MachineState) {
	if rn.prev == nil {
		rn.prev, rn.seen, rn.since = map[string]string{}, map[string]bool{}, map[string]time.Time{}
	}
	userAway := rn.cb.UserAway
	if userAway == nil {
		userAway = DefaultUserAway
	}
	away, asked := false, false
	for _, st := range states {
		if !st.Online || st.HerdrDown {
			continue // keep what it had: a reconnect must not notify again
		}
		first := !rn.seen[st.Machine.Name]
		if first {
			rn.since[st.Machine.Name] = time.Now()
		}
		rn.seen[st.Machine.Name] = true
		live := map[string]bool{}
		for _, ra := range st.Event.Agents {
			key := st.Machine.Name + "|" + ra.Pane + "|" + ra.Kind
			live[key] = true
			old, seen := rn.prev[key]
			rn.prev[key] = ra.Status
			// A new agent that waits right away is stuck at startup (a trust
			// or login prompt): worth telling. What a machine already had
			// when the watch started is not news. One that got its task
			// after that, and is done already, worked between two looks.
			// Only done: a harness that is still starting shows idle.
			if !first && !seen && ra.Status != "blocked" {
				if ra.Status != "done" {
					continue
				}
				started, known := rn.startedSince(st, ra)
				if !known {
					delete(rn.prev, key) // not seen yet: look again next time
					continue
				}
				if !started {
					// Maybe a new agent in an old worktree, and the list
					// is not new yet: look again until it must be.
					first, ok := rn.unsure[key]
					if !ok {
						first = now()
						rn.unsure[key] = first
					}
					if now().Sub(first) < listAge {
						delete(rn.prev, key)
					} else {
						delete(rn.unsure, key)
					}
					continue
				}
				delete(rn.unsure, key)
				old = "working"
			}
			if first || ra.Destroying {
				continue
			}
			name := ra.Name + "@" + st.Machine.Name
			title, sound, ok := Notification(old, ra.Status)
			if !ok {
				continue
			}
			if ra.Review {
				if old != "working" || ra.Status == "blocked" {
					continue
				}
				title = "review is done"
			} else if ra.PlanReady && AgentEventType(old, ra.Status) == "done" {
				title = PlanReadyTitle
			} else if ra.Stuck != "" && AgentEventType(old, ra.Status) == "done" {
				title, sound = StuckTitle, "Ping"
			}
			if !ra.Review && st.Event.Worktrees != nil {
				if wt, ok := WorktreeOf(*st.Event.Worktrees, ra.Path, ra.Name); ok {
					typ := AgentEventType(old, ra.Status)
					logged := rn.cb.AgentEvent != nil && rn.cb.AgentEvent(typ, st.Machine.Name, wt, ra.Kind)
					if typ == "done" && title != StuckTitle && logged && rn.cb.Quiet != nil && rn.cb.Quiet(wt) {
						fmt.Printf("%s  %s %s: its lead is told, not you\n", time.Now().Format("15:04:05"), name, title)
						continue
					}
				}
			}
			body := ra.Context + " · " + ra.Kind
			if title == StuckTitle {
				body = ra.Stuck + " · " + body
			}
			fmt.Printf("%s  %s %s (%s)\n", time.Now().Format("15:04:05"), name, title, body)
			if rn.cb.Phone != nil {
				event := PhoneEvent(old, ra.Status, title, ra.Review)
				pane := ra.Pane
				if event == "review" {
					// Review tabs are hidden on the phone. Match by full
					// worktree path since two repos can share a branch name.
					pane = ""
					for _, author := range st.Event.Agents {
						if ra.Path != "" && author.Path == ra.Path && !author.Review {
							pane = author.Pane
							break
						}
					}
				}
				if pane != "" {
					pane += "@" + st.Machine.Name
				}
				if event != "" {
					rn.cb.Phone(event, pane, name+" "+title, body)
				}
			}
			if !asked {
				away, asked = userAway(), true
			}
			if away {
				// Both laptops may follow the same machines; only the one
				// in use shows it. Plugins (ntfy) get it as an event.
				if rn.cb.EmitNotify != nil {
					rn.cb.EmitNotify(name+" "+title, body)
				}
				continue
			}
			if rn.cb.Notify != nil {
				rn.cb.Notify(name+" "+title, body, sound, name)
			}
		}
		for key := range rn.prev {
			if strings.HasPrefix(key, st.Machine.Name+"|") && !live[key] {
				delete(rn.prev, key)
			}
		}
		for key := range rn.unsure {
			if strings.HasPrefix(key, st.Machine.Name+"|") && !live[key] {
				delete(rn.unsure, key)
			}
		}
	}
}

// DefaultUserAway tells whether nobody has used this Mac for 10 minutes.
func DefaultUserAway() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	out, err := exec.Command("ioreg", "-c", "IOHIDSystem", "-d", "4").Output()
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if !strings.Contains(line, `"HIDIdleTime"`) {
			continue
		}
		_, v, _ := strings.Cut(line, "=")
		ns, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return err == nil && time.Duration(ns) > 10*time.Minute
	}
	return false
}

// sshConn is a TCP connection to a port on another machine, carried by
// `ssh -W` over the shared connection. The proxy uses it to reach dev
// servers there, which usually listen on localhost only.
type sshConn struct {
	cmd *exec.Cmd
	io.Reader
	io.WriteCloser
}

// DialSSH opens a tunnelled TCP connection to localhost:port on m via `ssh -W`.
func DialSSH(_ context.Context, m Machine, port int) (net.Conn, error) {
	args := m.SSHArgs(false)
	host := args[len(args)-1]
	args = append(args[:len(args)-1], "-W", "localhost:"+strconv.Itoa(port), host)
	cmd := exec.Command(SSHProgram(), args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &sshConn{cmd: cmd, Reader: stdout, WriteCloser: stdin}, nil
}

func (c *sshConn) Close() error {
	_ = c.WriteCloser.Close()
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	_ = c.cmd.Wait()
	return nil
}

type sshAddr string

func (a sshAddr) Network() string { return "ssh" }
func (a sshAddr) String() string  { return string(a) }

func (c *sshConn) LocalAddr() net.Addr              { return sshAddr("local") }
func (c *sshConn) RemoteAddr() net.Addr             { return sshAddr("remote") }
func (c *sshConn) SetDeadline(time.Time) error      { return nil }
func (c *sshConn) SetReadDeadline(time.Time) error  { return nil }
func (c *sshConn) SetWriteDeadline(time.Time) error { return nil }
