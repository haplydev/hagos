package main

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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// fleetWatch is the hub side of the watch service: it follows `agentctl node
// events` on every other machine over one ssh connection each, and keeps the
// last state of each. A machine that drops off is retried with backoff; on
// reconnect its first line is its whole state again, so nothing is missed.
type fleetWatch struct {
	mu      sync.Mutex
	state   map[string]*machineState
	running map[string]context.CancelFunc
	via     map[string]string // how each followed machine is reached
}

type machineState struct {
	m         Machine
	ev        nodeEvent
	online    bool
	herdrDown bool // the machine answers, its herdr does not: ev is the last good state
	err       string
}

func newFleetWatch() *fleetWatch {
	return &fleetWatch{state: map[string]*machineState{}, running: map[string]context.CancelFunc{}, via: map[string]string{}}
}

// start follows the machines. Every minute it reads the config again, so a
// machine added (or changed, or removed) while the watch runs is picked up.
func (fw *fleetWatch) start(cfg Config) {
	go func() {
		for {
			if fresh, err := loadConfig(&Repo{}); err == nil {
				cfg = fresh
				setPushURL(cfg.PushURL)
			}
			// herdr failing for a moment must not drop the machines it fills in.
			if _, err := herdrMachines(); err == nil {
				fw.sync(remoteMachines(cfg))
			}
			time.Sleep(time.Minute)
		}
	}()
}

func (fw *fleetWatch) sync(ms []Machine) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	want := map[string]bool{}
	for _, m := range ms {
		want[m.Name] = true
		via := m.Target + "|" + m.Session
		if _, ok := fw.running[m.Name]; ok && fw.via[m.Name] == via {
			continue
		}
		if cancel, ok := fw.running[m.Name]; ok {
			cancel() // reached another way now
		}
		ctx, cancel := context.WithCancel(context.Background())
		fw.running[m.Name], fw.via[m.Name] = cancel, via
		fw.state[m.Name] = &machineState{m: m}
		go fw.follow(ctx, m)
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
	fw.saveStatus()
}

// fleetStatus is which machines the watch can reach, for list, next and
// name lookups: they skip a machine the watch knows is down instead of
// waiting for ssh to give up.
type fleetStatus map[string]machineStatus

type machineStatus struct {
	Online bool   `json:"online"`
	Err    string `json:"err,omitempty"`
}

func fleetStatusPath() string { return filepath.Join(stateDir(), "fleet", "status.json") }

// saveStatus writes fleetStatus; callers hold fw.mu.
func (fw *fleetWatch) saveStatus() {
	st := fleetStatus{}
	for name, s := range fw.state {
		st[name] = machineStatus{Online: s.online, Err: s.err}
	}
	data, _ := json.Marshal(st)
	if os.MkdirAll(filepath.Dir(fleetStatusPath()), 0o755) == nil {
		_ = os.WriteFile(fleetStatusPath(), data, 0o644)
	}
}

// reachable splits machines into the ones worth asking and the ones a
// running watch service knows are down, with why. The watch writes the file
// at least every minute; an older one (from a watch that stopped, or an
// older agentctl that does not write it) counts for nothing.
func reachable(ms []Machine) (up []Machine, down map[string]string) {
	var st fleetStatus
	if info, err := os.Stat(fleetStatusPath()); err == nil && time.Since(info.ModTime()) < 3*time.Minute && watchServiceRunning() {
		if data, err := os.ReadFile(fleetStatusPath()); err == nil {
			_ = json.Unmarshal(data, &st)
		}
	}
	down = map[string]string{}
	for _, m := range ms {
		if s, known := st[m.Name]; known && !s.Online {
			down[m.Name] = firstNonEmpty(s.Err, "offline")
		} else {
			up = append(up, m)
		}
	}
	return up, down
}

func (fw *fleetWatch) follow(ctx context.Context, m Machine) {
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
// heartbeats. It tells whether any line came.
func (fw *fleetWatch) followOnce(parent context.Context, m Machine) bool {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	cmd := m.cmd(ctx, false, m.agentctlCommand(false, []string{"node", "events"}))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return false
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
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
	got := false
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				err := cmd.Wait()
				fw.setOffline(m.Name, m.sshError(firstErr(scanErr, err, io.EOF), stderr.String()).Error())
				return got
			}
			var ev nodeEvent
			if json.Unmarshal(line, &ev) != nil {
				continue
			}
			if ev.Protocol != protocolVersion {
				fw.setOffline(m.Name, fmt.Sprintf("speaks protocol %d, this hub %d: agentctl machine sync %s", ev.Protocol, protocolVersion, m.Name))
				cancel()
				_ = cmd.Wait()
				return got
			}
			got = true
			fw.mu.Lock()
			if st, ok := fw.state[m.Name]; ok {
				if !st.online {
					fmt.Printf("%s  %s is online\n", time.Now().Format("15:04:05"), m.Name)
					st.online = true
					fw.saveStatus()
				}
				if ev.Error != "" {
					// Keep what it had: herdr restarting is not every agent gone.
					if !st.herdrDown {
						fmt.Printf("%s  %s: herdr does not answer: %s\n", time.Now().Format("15:04:05"), m.Name, ev.Error)
					}
					st.herdrDown, st.err = true, ev.Error
				} else {
					st.ev, st.herdrDown, st.err = ev, false, ""
				}
			}
			fw.mu.Unlock()
		case <-time.After(3 * eventsHeartbeat):
			cancel()
			_ = cmd.Wait()
			fw.setOffline(m.Name, "no news for 45 seconds")
			return got
		}
	}
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

func (fw *fleetWatch) setOffline(name, why string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	st, ok := fw.state[name]
	if !ok {
		return
	}
	if st.online || st.err != why {
		fmt.Printf("%s  %s is offline: %s\n", time.Now().Format("15:04:05"), name, why)
	}
	changed := st.online
	st.online, st.err = false, why
	if changed {
		fw.saveStatus()
	}
}

// snapshot copies the state of every machine.
func (fw *fleetWatch) snapshot() []machineState {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	var out []machineState
	for _, st := range fw.state {
		out = append(out, *st)
	}
	return out
}

// routes are the apps on other machines, served here on their local names
// through ssh. A name this machine has itself stays this machine's.
func (fw *fleetWatch) routes(httpsPort int) map[string]route {
	routes := map[string]route{}
	for _, st := range fw.snapshot() {
		if !st.online {
			continue
		}
		for _, rr := range st.ev.Routes {
			routes[rr.Host] = route{host: rr.Host, name: rr.Name, repo: rr.Repo, port: rr.Port, agent: rr.Agent,
				localhost: rr.Localhost, https: rr.HTTPS, httpsPort: httpsPort, machine: st.m}
			index := slugify(rr.Repo, 30) + ".local"
			routes[index] = route{host: index, repo: rr.Repo, index: true, https: rr.HTTPS, httpsPort: httpsPort}
		}
	}
	return routes
}

// remoteNotifier remembers the status of agents on other machines between
// ticks, like the watch loop does for this machine's.
type remoteNotifier struct {
	prev map[string]string // machine|pane|kind -> status
	seen map[string]bool   // machines whose first state came
}

func (rn *remoteNotifier) tick(states []machineState) {
	if rn.prev == nil {
		rn.prev, rn.seen = map[string]string{}, map[string]bool{}
	}
	away, asked := false, false
	for _, st := range states {
		if !st.online || st.herdrDown {
			continue // keep what it had: a reconnect must not notify again
		}
		first := !rn.seen[st.m.Name]
		rn.seen[st.m.Name] = true
		live := map[string]bool{}
		for _, ra := range st.ev.Agents {
			key := st.m.Name + "|" + ra.Pane + "|" + ra.Kind
			live[key] = true
			old, seen := rn.prev[key]
			rn.prev[key] = ra.Status
			// A new agent that waits right away is stuck at startup (a trust
			// or login prompt): worth telling. What a machine already had
			// when the watch started is not news.
			if first || ra.Destroying || (!seen && ra.Status != "blocked") {
				continue
			}
			name := ra.Name + "@" + st.m.Name
			title, sound, ok := notification(old, ra.Status)
			if !ok {
				continue
			}
			if ra.Review {
				if old != "working" || ra.Status == "blocked" {
					continue
				}
				title = "review is done"
			}
			body := ra.Context + " · " + ra.Kind
			fmt.Printf("%s  %s %s (%s)\n", time.Now().Format("15:04:05"), name, title, body)
			webPushNotify(name+" "+title, body)
			if !asked {
				away, asked = userAway(), true
			}
			if away {
				// Both laptops may follow the same machines; only the one
				// in use shows it. A phone gets it through push_url.
				pushNotify(name+" "+title, body)
				emitEvent(pluginEvent{Type: "notify", Title: name + " " + title, Body: body})
				continue
			}
			remoteNotify(name+" "+title, body, sound, name)
		}
		for key := range rn.prev {
			if strings.HasPrefix(key, st.m.Name+"|") && !live[key] {
				delete(rn.prev, key)
			}
		}
	}
}

// remoteNotify shows a notification for an agent on another machine (a
// variable for tests).
var remoteNotify = notify

// userAway tells whether nobody has used this Mac for 10 minutes (a
// variable for tests).
var userAway = func() bool {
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

// pushURL is where notifications also go (ntfy), from push_url.
var pushURL atomic.Value

func setPushURL(u string) { pushURL.Store(u) }

// pushNotify sends a notification to push_url, ntfy style: the body is the
// message, the title a header. It does not wait for the answer.
func pushNotify(title, body string) {
	u, _ := pushURL.Load().(string)
	if u == "" {
		return
	}
	pushes.Go(func() { postPush(u, title, body) })
}

func postPush(u, title, body string) {
	req, err := http.NewRequest("POST", u, strings.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Title", title)
	req.Header.Set("Tags", "robot")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "push: %v\n", err)
		return
	}
	resp.Body.Close()
}

// sshConn is a TCP connection to a port on another machine, carried by
// `ssh -W` over the shared connection. The proxy uses it to reach dev
// servers there, which usually listen on localhost only.
type sshConn struct {
	cmd *exec.Cmd
	io.Reader
	io.WriteCloser
}

func dialSSH(_ context.Context, m Machine, port int) (net.Conn, error) {
	args := m.sshArgs(false)
	host := args[len(args)-1]
	args = append(args[:len(args)-1], "-W", "localhost:"+strconv.Itoa(port), host)
	cmd := exec.Command(sshProgram(), args...)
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
