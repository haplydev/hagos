package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/proxy"
)

// hagos share <name> makes a worktree's app reachable from the devices on
// your tailnet (never the public internet) with `tailscale serve`: its own
// HTTPS port on this Mac's tailnet name, with a real certificate from
// Tailscale. The app's {url} becomes that address and its dev server restarts,
// so logins, CSRF and scripts work there. A repo whose config does not use
// {url} needs no restart. When no dev server runs, share starts it first.
// hagos unshare (and destroy) turns the share off and puts the local name
// back; unshare also stops a dev server that share started.
//
// The main checkout (on any branch) can be shared too, but it keeps its own
// setup: Hagos only serves its port, and never rewrites its env or files
// or restarts its dev server.
//
// The record of a share (config.ShareState) is in Hagos' state folder, not
// in the worktree, and keeps the app's port from when it was shared. The
// worktree's env file can say another port later; the share does not follow.

// tailscaleTimeout is how long a tailscale command may take. serve waits for
// good when it is not turned on for the tailnet yet.
const tailscaleTimeout = 20 * time.Second

// tailscale runs a tailscale command. The output has what it printed on
// stderr too when both is set.
func tailscale(both bool, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tailscaleTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tailscale", args...)
	cmd.WaitDelay = time.Second

	run := cmd.Output
	if both {
		run = cmd.CombinedOutput
	}
	out, err := run()
	if ctx.Err() != nil {
		err = fmt.Errorf("no answer in %s", tailscaleTimeout)
	}
	return out, err
}

type tailscaleStatus struct {
	BackendState string   `json:"BackendState"`
	CertDomains  []string `json:"CertDomains"`
	Self         struct {
		DNSName string `json:"DNSName"`
	} `json:"Self"`
}

// tailnetName checks that Tailscale runs and can issue certificates, and
// returns this Mac's tailnet name (hanse-mac.tail1234.ts.net).
func tailnetName() (string, error) {
	if _, err := exec.LookPath("tailscale"); err != nil {
		return "", errors.New("share needs Tailscale (brew install tailscale, or the Tailscale app)")
	}
	out, err := tailscale(false, "status", "--json")
	var st tailscaleStatus
	if err != nil || json.Unmarshal(out, &st) != nil {
		return "", errors.New("Tailscale does not answer; start it (tailscale up, or open the Tailscale app)")
	}
	if st.BackendState != "Running" {
		return "", fmt.Errorf("Tailscale is %s; start it (tailscale up, or open the Tailscale app)", strings.ToLower(st.BackendState))
	}
	name := strings.TrimSuffix(st.Self.DNSName, ".")
	if name == "" {
		return "", errors.New("Tailscale did not report this machine's name")
	}
	if len(st.CertDomains) == 0 {
		return "", errors.New("HTTPS is off for your tailnet. Turn on \"HTTPS Certificates\" in the Tailscale admin console (DNS page), then run this again")
	}
	return name, nil
}

// servedPorts are the HTTPS ports `tailscale serve` already uses.
func servedPorts() map[int]bool {
	used, _ := tailscaleServed()
	return used
}

// tailscaleServed asks Tailscale which ports it serves.
func tailscaleServed() (map[int]bool, error) {
	used := map[int]bool{}
	out, err := tailscale(false, "serve", "status", "--json")
	if err != nil {
		return nil, fmt.Errorf("tailscale serve status: %v", err)
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return used, nil // nothing served
	}
	var cfg struct {
		TCP map[string]json.RawMessage `json:"TCP"`
	}
	if err := json.Unmarshal(out, &cfg); err != nil {
		return nil, fmt.Errorf("tailscale serve status: %v", err)
	}
	for p := range cfg.TCP {
		if n, err := strconv.Atoi(p); err == nil {
			used[n] = true
		}
	}
	return used, nil
}

// errHiddenAnswer: the app listens on the port, but Hagos cannot tell that
// it is the one that answers where the share goes.
var errHiddenAnswer = errors.New("hidden answer")

// appAnswers tells whether the app in dir owns port (appOwnsPort); false
// when not. When the listener list may leave out processes Hagos cannot see
// (lsof without root on macOS 27), a hidden one could hold 127.0.0.1:port
// while the app is on ::1. Then it connects to host:port, as the share's
// upstream does, and the process that answers must be in dir too, or it
// gives errHiddenAnswer.
func appAnswers(ls []devenv.Listener, partial bool, dir string, skip []string, host string, port int) (bool, error) {
	if !appOwnsPort(ls, dir, skip, port) {
		return false, nil
	}
	if !partial {
		return true, nil
	}
	if l, ok := whoAnswersFn(host, port); !ok || !appOwnsPort([]devenv.Listener{l}, dir, skip, port) {
		return false, errHiddenAnswer
	}
	return true, nil
}

// whoAnswersFn is devenv.WhoAnswers and listenersFn devenv.Listeners; tests
// replace them.
var (
	whoAnswersFn = devenv.WhoAnswers
	listenersFn  = devenv.Listeners
)

// appOwnsPort tells whether the app in dir owns port: a process working in
// dir listens on it, and no other process does. A process in one of the
// folders in skip is another (the main checkout holds the worktrees), and so
// is one whose folder Hagos cannot see. Before Hagos serves a port on the
// tailnet, it checks this: the env file is the worktree's to edit, and could
// name a port another program listens on. Any other listener counts, also
// on another address: the app on ::1 or * must not stand in for a program
// on 127.0.0.1, where tailscale serve goes (or on whichever address of
// localhost the watch proxy reaches first, with proxy_localhost). ls must
// hold every listener; see appAnswers when it may not.
func appOwnsPort(ls []devenv.Listener, dir string, skip []string, port int) bool {
	inside := func(cwd, dir string) bool {
		if cwd == "" {
			return false
		}
		if real, err := filepath.EvalSymlinks(dir); err == nil && (cwd == real || strings.HasPrefix(cwd, real+"/")) {
			return true
		}
		return cwd == dir || strings.HasPrefix(cwd, dir+"/")
	}
	owns := false
	for _, l := range ls {
		if !slices.Contains(l.Ports, port) {
			continue
		}
		if !inside(l.CWD, dir) || slices.ContainsFunc(skip, func(s string) bool { return inside(l.CWD, s) }) {
			return false
		}
		owns = true
	}
	return owns
}

// stopSharing turns off the share of a worktree, also one an older Hagos
// recorded in the worktree. It forgets the share only once Tailscale no
// longer serves it, so a failure can be tried again, also after the
// worktree is gone. It tells whether there was a share.
func stopSharing(worktree string) (bool, error) {
	st, shared := config.LoadShare(worktree)
	if !shared {
		legacy, ok := config.LegacyShare(worktree)
		if !ok {
			return false, nil
		}
		if !legacyRevocable(legacy.Port) {
			// The worktree can write that file: it must not turn off
			// the phone app or another worktree's share.
			_ = git.RemoveIn(worktree, config.ShareFile)
			return false, nil
		}
		st = legacy
	}
	if err := unserve(st.Port); err != nil {
		return true, err
	}
	if err := config.ForgetShare(worktree); err != nil {
		return true, err
	}
	if config.DirExists(worktree) {
		_ = git.RemoveIn(worktree, config.ShareFile)
	}
	return true, nil
}

// keepLegacyShare copies a share an older Hagos recorded in worktree to the
// state folder, before a destroy --force removes the worktree with it, so
// leftShares turns it off later. Only the port goes along, and only one
// stopSharing would turn off: the worktree could write that file.
func keepLegacyShare(worktree string) error {
	if _, ok := config.LoadShare(worktree); ok {
		return nil
	}
	legacy, ok := config.LegacyShare(worktree)
	if !ok || !legacyRevocable(legacy.Port) {
		return nil
	}
	return config.SaveShare(config.ShareState{Path: worktree, URL: legacy.URL, Port: legacy.Port})
}

// clearLeftShare turns off the share a worktree that was at path left (a
// destroy --force while Tailscale did not answer), before a new worktree is
// made there: records are by path, so the new one would get that share,
// shared without anyone asking. When Tailscale still does not answer, the
// new worktree is not made.
func clearLeftShare(path string) error {
	if _, ok := config.LoadShare(path); !ok {
		return nil
	}
	if _, err := stopSharing(path); err != nil {
		return fmt.Errorf("a worktree that was at %s is still shared on the tailnet, so no new one is made there: %w. Start it again when Tailscale answers", config.Tilde(path), err)
	}
	return nil
}

// leftShares turns off the shares of worktrees that are gone: a destroy
// --force while Tailscale did not answer leaves their records. The watch
// runs it; it asks Tailscale only when there is such a record.
type leftShares struct{ told map[string]bool }

func (l *leftShares) tick() {
	for _, st := range config.Shares() {
		if config.DirExists(st.Path) {
			continue
		}
		if err := unserve(st.Port); err != nil {
			if l.told == nil {
				l.told = map[string]bool{}
			}
			if !l.told[st.Path] {
				logf("share of %s (gone): %v; trying again", filepath.Base(st.Path), err)
				l.told[st.Path] = true
			}
			continue
		}
		if err := config.ForgetShare(st.Path); err != nil {
			logf("share of %s: %v", filepath.Base(st.Path), err)
			continue
		}
		delete(l.told, st.Path)
		logf("turned off the share of %s, which is gone", filepath.Base(st.Path))
	}
}

// freeSharePort is a port in shareFirstPort-shareLastPort for a new share,
// or 0. Not one Tailscale serves, nor one a share record holds, also of a
// worktree that is gone (Tailscale may have lost its serve config, and
// leftShares turns that port off later).
func freeSharePort() int {
	used := map[int]bool{}
	maps.Copy(used, servedPorts())
	for _, st := range config.Shares() {
		used[st.Port] = true
	}
	for p := shareFirstPort; p <= shareLastPort; p++ {
		if !used[p] && !devenv.PortBusy(p) {
			return p
		}
	}
	return 0
}

// The HTTPS ports share takes on the tailnet name.
const shareFirstPort, shareLastPort = 8443, 8542

// legacyRevocable tells whether port may be turned off for a share an older
// Hagos recorded in a worktree: only a port share takes (not the phone
// app's, nor one you serve yourself), and not one a share record holds.
func legacyRevocable(port int) bool {
	if port < shareFirstPort || port > shareLastPort {
		return false
	}
	for _, st := range config.Shares() {
		if st.Port == port {
			return false
		}
	}
	return true
}

// checkShare refuses --stop-idle where it does nothing.
func (o options) checkShare() error {
	if o.stopIdle && (len(o.args) == 0 || o.args[0] != "share") {
		return errors.New("--stop-idle is for hagos share")
	}
	return nil
}

func (a *app) share(args []string, on bool) error {
	action := "share"
	if !on {
		action = "unshare"
	}
	var t *target
	var err error
	switch {
	case len(args) == 1:
		t, err = a.resolve(args[0])
	case len(args) == 0 && a.r != nil:
		t, err = a.resolve(a.r.Checkout)
	default:
		name, perr := a.pickWorktree(action)
		if perr != nil {
			return perr
		}
		t, err = a.resolve(name)
	}
	if err != nil {
		return err
	}

	unlock, err := shareLock(shareLockWait)
	if err != nil {
		return err
	}
	defer unlock()
	if !on {
		return a.unshare(t)
	}
	return a.shareOn(t)
}

// shareLockWait is how long share and unshare wait for another one: it may
// wait shareStartWait for a dev server.
const shareLockWait = 4 * time.Minute

var errShareBusy = errors.New("another hagos share or unshare still runs; try again when it is done")

// shareLock lets one share or unshare run at a time, in all Hagos processes:
// two at once could take the same port, or start the same dev server twice.
func shareLock(wait time.Duration) (func(), error) {
	return waitLock("share.lock", wait, "Waiting for another hagos share or unshare to finish...", errShareBusy)
}

// waitLock takes the lock file name in the state folder. It says waiting when
// another process has it, and gives busy after wait.
func waitLock(name string, wait time.Duration, waiting string, busy error) (func(), error) {
	if err := os.MkdirAll(config.StateDir(), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(config.StateDir(), name), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}

	told := false
	for deadline := time.Now().Add(wait); ; time.Sleep(200 * time.Millisecond) {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, err
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, busy
		}
		if !told {
			fmt.Println(waiting)
			told = true
		}
	}
}

// usesURL tells whether the app of t gets its address from {url}, so it has
// to start again when that changes. Hagos never writes the main checkout's
// settings, so there it does not.
func usesURL(t *target) bool {
	if t.path == t.repo.Primary {
		return false
	}
	has := func(v string) bool { return strings.Contains(v, "{url}") }
	return has(t.cfg.Dev) ||
		slices.ContainsFunc(slices.Collect(maps.Values(t.cfg.Env)), has) ||
		slices.ContainsFunc(slices.Collect(maps.Values(t.cfg.Files)), has)
}

// localURL is where the app of t is when it is not shared.
func localURL(t *target) string {
	if t.path == t.repo.Primary {
		return t.cfg.WebURL(config.MainHostName(t.repo.Name))
	}
	return t.cfg.WebURL(config.HostName(t.repo.Name, t.path))
}

// unshare turns off the share of t. It stops the dev server when share
// started it. The caller holds shareLock.
func (a *app) unshare(t *target) error {
	name := filepath.Base(t.path)
	st, _ := config.LoadShare(t.path)
	shared, err := stopSharing(t.path)
	if err != nil {
		return fmt.Errorf("%s is still shared: %w. Then run hagos unshare %s again", name, err, name)
	}
	if !shared {
		fmt.Printf("%s is not shared.\n", name)
		return nil
	}

	// First, as the share's record is gone: nothing else would stop it.
	stopped := false
	if st.Started {
		if t.ws == "" {
			t.ws = a.sharedWorkspace(st)
		}
		stopped = a.stopDev(t, st.Servers)
	}
	local := localURL(t)
	if usesURL(t) {
		if err := applyURL(t, local); err != nil {
			return fmt.Errorf("%s is no longer shared, but its address could not be put back to %s: %w", name, local, err)
		}
	}
	switch {
	case st.Started:
		var stopping, unknown []int
		for _, pid := range serversOf(t) {
			if slices.Contains(st.Servers, pid) {
				stopping = append(stopping, pid)
			} else {
				unknown = append(unknown, pid)
			}
		}

		switch {
		case len(stopping) > 0:
			fmt.Printf("%s is no longer shared, and the dev server that share started is still stopping (process %s).\n", name, pidList(stopping))
		case stopped:
			fmt.Printf("%s is no longer shared, and the dev server that share started is stopped.\n", name)
		default:
			fmt.Printf("%s is no longer shared. The dev server that share started had stopped already.\n", name)
		}
		if len(unknown) > 0 {
			fmt.Printf("A program in %s still listens on its ports. Hagos does not know if share started it, so it was left running; stop it with: kill %s\n", name, pidList(unknown))
		}
		return nil
	case t.path == t.repo.Primary:
		fmt.Printf("%s is no longer shared.\n", name)
		return nil
	case !usesURL(t):
		fmt.Printf("%s is no longer shared; its local address is %s.\n", name, local)
		return nil
	}

	fmt.Printf("%s is no longer shared; it is back at %s.\n", name, local)
	ctx, stopSignals := shareSignals()
	defer stopSignals()
	if err := a.restartAndWait(ctx, t, dialHostOf(st.Proxy), webPortOf(t, devenv.ReadEnv(filepath.Join(t.path, t.cfg.EnvFile)))); err != nil {
		return fmt.Errorf("%s is no longer shared, but %w%s", name, err, startLater(err, name))
	}
	return nil
}

// shareSignals is done when you stop share or unshare while it waits for the
// dev server: Ctrl-C, or the phone app gave up. Then it undoes what it did.
func shareSignals() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
}

// dialHostOf is where the upstream of a share goes: tailscale serve to
// 127.0.0.1, the watch proxy to localhost (::1 or 127.0.0.1).
func dialHostOf(viaProxy bool) string {
	if viaProxy {
		return "localhost"
	}
	return "127.0.0.1"
}

// sharedWorkspace is the open workspace share started the dev server of st in,
// or "". resolve finds a worktree's own, but not always the main checkout's.
// The IDs may be another one's by now, so the folder must be the same.
func (a *app) sharedWorkspace(st config.ShareState) string {
	wss, _ := a.h.Workspaces()
	for _, ws := range wss {
		if ws.WorkspaceID != st.Workspace {
			continue
		}
		dir := ""
		if ws.Worktree != nil {
			dir = ws.Worktree.CheckoutPath
		} else if st.Pane != "" {
			dir, _ = a.h.PaneCwd(st.Pane)
		}
		if dir != "" && config.SamePath(dir, st.Path) {
			return ws.WorkspaceID
		}
	}
	return ""
}

// keepServer leaves the dev server that share started in the worktree at
// path to you: you ran hagos dev, so neither unshare nor the watch may stop
// it any more, nor hagos workstream dev --stop.
func keepServer(path string) error {
	if err := keepPieceServer(path); err != nil {
		return err
	}
	if st, ok := config.LoadShare(path); !ok || !st.Started {
		return nil
	}
	unlock, err := shareLock(shareLockWait)
	if err != nil {
		return err
	}
	defer unlock()

	st, ok := config.LoadShare(path)
	if !ok || !st.Started {
		return nil // turned off meanwhile
	}
	st.Started, st.StopIdle = false, false
	return config.SaveShare(st)
}

// serverState is what share finds on the app's port.
type serverState int

const (
	serverOff   serverState = iota // nothing listens
	serverOn                       // the app does
	serverOther                    // another program does, or one Hagos cannot see
)

// appServer looks at port, where the app of t should listen. host is where
// the share's upstream goes. err says why it is serverOther.
func appServer(t *target, host string, port int) (serverState, error) {
	var skip []string
	if t.path == t.repo.Primary {
		wts, _ := t.repo.Worktrees()
		for _, wt := range wts {
			if !config.SamePath(wt.Path, t.path) {
				skip = append(skip, wt.Path)
			}
		}
	}

	name := filepath.Base(t.path)
	ls, partial := listenersFn()
	switch owns, err := appAnswers(ls, partial, t.path, skip, host, port); {
	case errors.Is(err, errHiddenAnswer):
		return serverOther, fmt.Errorf("the dev server of %s listens on port %d (its %s), but on %s:%d a program Hagos cannot see answers, or nothing does (lsof without root does not show other users' programs); stop the other program, or have the dev server listen on %s, then try again",
			name, port, t.cfg.WebPort, host, port, host)
	case owns:
		return serverOn, nil
	case devenv.PortBusy(port):
		return serverOther, fmt.Errorf("a program that is not in %s listens on port %d (its %s); stop it, then try again", name, port, t.cfg.WebPort)
	}
	return serverOff, nil
}

// appLook tells the phone app whether hagos share or unshare would restart a
// dev server of t that runs.
func appLook(t *target) phone.AppLook {
	if !usesURL(t) {
		return phone.AppLook{}
	}
	port := webPortOf(t, devenv.ReadEnv(filepath.Join(t.path, t.cfg.EnvFile)))
	if port == 0 || !devenv.PortAnswers(port) {
		return phone.AppLook{}
	}
	st, shared := config.LoadShare(t.path)
	return phone.AppLook{OpenRestarts: !shared, StopRestarts: shared && !st.Started}
}

// shareOn shares the app of t, and starts its dev server when none runs. When
// it fails, or you stop it, it undoes what it did. The caller holds
// shareLock.
func (a *app) shareOn(t *target) error {
	name := filepath.Base(t.path)
	isMain := t.path == t.repo.Primary
	if st, shared := config.LoadShare(t.path); shared {
		return a.shareAgain(t, st)
	}
	if _, old := config.LegacyShare(t.path); old {
		return fmt.Errorf("%s was shared by an older Hagos; run hagos unshare %s first, then share it again", name, name)
	}
	if t.cfg.WebPort == "" {
		return fmt.Errorf("no web_port for %s, so there is nothing to share (set web_port in the config)", t.repo.Name)
	}
	fileEnv, err := ensurePorts(t)
	if err != nil {
		return err
	}
	webPort := webPortOf(t, fileEnv)
	if webPort == 0 {
		return fmt.Errorf("%s has no %s yet", name, t.cfg.WebPort)
	}

	// A worktree's share goes through the watch proxy when it runs, so its
	// pages get the element picker (internal/proxy/pick.go); an app that
	// only accepts localhost always does, for the Host header.
	viaProxy := t.cfg.ProxyLocalhost || (!isMain && runtime.GOOS == "darwin" && proxyAnswers(t.cfg.ProxyPort))
	dialHost := dialHostOf(viaProxy)
	server, err := appServer(t, dialHost, webPort)
	if err != nil {
		return err
	}
	if server == serverOff && t.cfg.Dev == "" {
		return fmt.Errorf("no dev server of %s listens on port %d (its %s), and the config has no dev command to start it with; start it yourself, or set dev = \"...\" in the config, then share it again",
			name, webPort, t.cfg.WebPort)
	}

	// All that can stop the share is checked before a dev server starts.
	host, err := tailnetName()
	if err != nil {
		return err
	}
	// tailscale serve sends Host: <tailnet name>, so an app that only accepts
	// localhost goes through the watch proxy, which changes it.
	upstream := fmt.Sprintf("http://127.0.0.1:%d", webPort)
	if t.cfg.ProxyLocalhost && !proxyAnswers(t.cfg.ProxyPort) {
		return fmt.Errorf("proxy_localhost is on, so share needs the watch service's proxy to change the Host header, and it does not answer on port %d; start it with: hagos watch --install (hagos doctor tells more)", t.cfg.ProxyPort)
	}
	key := ""
	if viaProxy {
		// The proxy finds the share by this key in the path, never by the
		// Host header, which a caller on the tailnet chooses.
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		key = hex.EncodeToString(b)
		upstream = proxy.ShareUpstream(t.cfg.ProxyPort, key)
	}
	port := freeSharePort()
	if port == 0 {
		return fmt.Errorf("no free port for tailscale serve in %d-%d", shareFirstPort, shareLastPort)
	}
	url := fmt.Sprintf("https://%s:%d", host, port)

	ctx, stopSignals := shareSignals()
	defer stopSignals()

	started := startedServer{undo: func() {}}
	if server == serverOff {
		if started, err = a.startForShare(ctx, t, url, dialHost, webPort); err != nil {
			advice := config.FirstNonEmpty(startLater(err, name), ", try its dev server with: hagos dev "+name)
			return fmt.Errorf("%w; it is not shared%s", err, advice)
		}
	}
	// Only now: before the app has the port, another program could take it
	// and be served on the tailnet.
	out, err := tailscale(true, "serve", "--bg", "--yes", fmt.Sprintf("--https=%d", port), upstream)
	if err != nil {
		err = fmt.Errorf("tailscale serve failed: %v: %s", err, strings.TrimSpace(string(out)))
		if uerr := unserve(port); uerr != nil {
			err = fmt.Errorf("%w (and %v)", err, uerr)
		}
		started.undo()
		return err
	}
	st := config.ShareState{Path: t.path, URL: url, Port: port, Backend: webPort, Proxy: viaProxy, KeepHost: viaProxy && !t.cfg.ProxyLocalhost, Key: key,
		Started: started.ours, Workspace: started.workspace, Pane: started.pane, Servers: started.pids, Since: time.Now()}
	st.StopIdle = a.stopsIdle(st)
	if err := config.SaveShare(st); err != nil {
		if uerr := unserve(port); uerr != nil {
			err = fmt.Errorf("could not record the share (%v), and %w", err, uerr)
		}
		started.undo()
		return err
	}

	if key != "" && !proxyServes(t.cfg.ProxyPort, key) {
		fmt.Println("The watch service does not serve it yet. When the address says 404, wait a few seconds and load it again.")
	}

	if server == serverOn && usesURL(t) {
		err := applyURL(t, url)
		if err == nil {
			err = a.restartAndWait(ctx, t, dialHost, webPort)
		}
		if err != nil {
			return a.takeBack(t, err)
		}
	}
	a.printShare(t, st, host)
	return nil
}

// takeBack turns off the share of t after why: the dev server that ran did
// not come up with the new address. It starts that again with the old one,
// and does not wait for it.
func (a *app) takeBack(t *target, why error) error {
	name := filepath.Base(t.path)
	if _, err := stopSharing(t.path); err != nil {
		return fmt.Errorf("%w; it is still shared, turn that off with: hagos unshare %s (%v)", why, name, err)
	}
	if err := applyURL(t, localURL(t)); err != nil {
		return fmt.Errorf("%w; it is not shared, but its old address could not be put back: %v", why, err)
	}
	if t.cfg.Dev == "" || t.ws == "" {
		return fmt.Errorf("%w; it is not shared; restart its dev server yourself, so it uses its old address", why)
	}

	// Not restartDev: the old server may have stopped too late for the
	// restart that failed, and then nothing runs now.
	fmt.Println("Starting its dev server again with its old address...")
	if _, err := a.replaceDev(t); err != nil {
		return fmt.Errorf("%w; it is not shared, and its dev server did not start again: %v%s", why, err, startLater(err, name))
	}
	return fmt.Errorf("%w; it is not shared, and its dev server starts again with its old address", why)
}

// stopsIdle tells whether the watch may turn st off when nobody uses the app
// (--stop-idle), and says why when it may not.
func (a *app) stopsIdle(st config.ShareState) bool {
	switch {
	case !a.o.stopIdle:
		return false
	case !st.Started:
		fmt.Println("Share did not start its dev server, or found your dev tab there, so it does not stop by itself.")
		return false
	case !st.Proxy:
		fmt.Println("This share does not go through the watch service's proxy, so Hagos cannot see if the app is in use: it does not stop by itself.")
		return false
	}
	return true
}

// printShare says where the app is and how to stop it.
func (a *app) printShare(t *target, st config.ShareState, host string) {
	name := filepath.Base(t.path)
	fmt.Printf("%s is shared on your tailnet at\n\n  %s\n\n%s\n", name, st.URL, terminalQR(st.URL))

	about := "Only devices on your tailnet can open it."
	switch {
	case t.path == t.repo.Primary && t.cfg.ProxyLocalhost:
		about += " The app sees Host: localhost (proxy_localhost)."
	case t.path == t.repo.Primary:
		about += fmt.Sprintf(" This is the main checkout, so Hagos leaves its settings alone: if the app checks the host name (allowed hosts, CSRF, login callbacks), allow %s there.", host)
	case usesURL(t):
		about += " The app now uses that address, also on this Mac."
	}
	stop := "Stop with"
	if st.Started {
		stop = "Stop it and its dev server with"
	}
	fmt.Printf("%s %s: hagos unshare %s\n", about, stop, name)
	if st.StopIdle {
		fmt.Printf("Both stop by themselves when nobody had the app open for %d minutes.\n", int(shareIdle.Minutes()))
	}
}

// shareAgain is hagos share for an app that is shared: it starts the dev
// server again when that has stopped.
func (a *app) shareAgain(t *target, st config.ShareState) error {
	name := filepath.Base(t.path)
	if t.cfg.Dev != "" && st.Backend > 0 && !devenv.PortBusy(st.Backend) {
		fileEnv, err := ensurePorts(t)
		if err != nil {
			return err
		}
		if port := webPortOf(t, fileEnv); port != st.Backend {
			return fmt.Errorf("%s is shared on port %d, and its %s is %d now; run hagos unshare %s, then share it again", name, st.Backend, t.cfg.WebPort, port, name)
		}
		fmt.Printf("%s is shared, but its dev server has stopped.\n", name)
		ctx, stopSignals := shareSignals()
		defer stopSignals()
		started, err := a.startForShare(ctx, t, st.URL, dialHostOf(st.Proxy), st.Backend)
		if err != nil {
			return fmt.Errorf("%w; %s is still shared, but no app answers there, turn it off with: hagos unshare %s", err, st.URL, name)
		}
		st.Started = st.Started || started.ours
		st.Workspace, st.Pane, st.Servers, st.Since = started.workspace, started.pane, started.pids, time.Now()
		st.StopIdle = a.stopsIdle(st)
		if err := config.SaveShare(st); err != nil {
			started.undo()
			return err
		}
	} else if a.o.stopIdle && !st.StopIdle {
		fmt.Println("It is shared already, so --stop-idle changes nothing: it stays until you unshare it.")
	}
	fmt.Printf("%s is already shared at\n\n  %s\n\n%s", name, st.URL, terminalQR(st.URL))
	return nil
}

// shareStartWait is how long share waits for the dev server it started.
var shareStartWait = 2 * time.Minute

// startedServer is the dev server startForShare started.
type startedServer struct {
	// ours: no dev tab was there. One that was is yours, also when its server
	// did not answer (yet), and then share only started it again.
	ours      bool
	workspace string
	pane      string
	pids      []int  // what listens on the ports of t since
	undo      func() // stops it again, and puts back the address the app had
}

// startForShare starts the dev server of t with {url} set to url, and waits
// until the app itself answers on port. When it fails, it has undone all.
func (a *app) startForShare(ctx context.Context, t *target, url, host string, port int) (startedServer, error) {
	address := config.TemplateVars(t.repo, t.cfg, t.path, t.branch, filepath.Base(t.path))["url"]
	ran := serversOf(t) // not on the app's port: another part of the app, say
	ours := t.ws == "" || !a.hasDevTab(t)
	since := func() []int {
		return slices.DeleteFunc(serversOf(t), func(pid int) bool { return slices.Contains(ran, pid) })
	}
	var d devServer
	undo := func() {
		if d.workspace != "" {
			pids := since()
			_ = a.h.WorkspaceClose(d.workspace)
			stopServers(t, pids)
			waitStopped(t, pids)
			t.ws = ""
		} else if d.pane != "" {
			a.stopDev(t, since())
		}
		if usesURL(t) && config.DirExists(t.path) { // not when it was destroyed meanwhile
			if err := applyURL(t, address); err != nil {
				fmt.Fprintf(os.Stderr, "! could not put back the address of %s: %v\n", filepath.Base(t.path), err)
			}
		}
	}

	if usesURL(t) {
		if err := applyURL(t, url); err != nil {
			undo()
			return startedServer{}, err
		}
	}
	var err error
	if d, err = a.startDev(t, url); err != nil {
		undo()
		return startedServer{}, err
	}
	fmt.Println("Waiting for the app to answer...")
	if err := waitForApp(ctx, t, host, port); err != nil {
		a.printServerSaid(d.pane)
		undo()
		if left := since(); len(left) > 0 {
			return startedServer{}, fmt.Errorf("%w, and it %w yet (process %s)", err, errNotStopped, pidList(left))
		}
		return startedServer{}, fmt.Errorf("%w, so it is stopped again", err)
	}
	return startedServer{ours: ours, workspace: t.ws, pane: d.pane, pids: since(), undo: undo}, nil
}

// restartAndWait restarts the dev server of t, and waits until the app answers
// on port again.
func (a *app) restartAndWait(ctx context.Context, t *target, host string, port int) error {
	pane, restarted, err := a.restartDev(t)
	if err != nil || !restarted || port == 0 {
		return err
	}
	fmt.Println("Waiting for the app to answer...")
	if err := waitForApp(ctx, t, host, port); err != nil {
		a.printServerSaid(pane)
		return err
	}
	return nil
}

// waitForApp waits until the app of t answers on port.
func waitForApp(ctx context.Context, t *target, host string, port int) error {
	name := filepath.Base(t.path)
	for deadline := time.Now().Add(shareStartWait); ; {
		// The list of listeners is slow: ask for it once something listens.
		state, why := serverOff, error(nil)
		if devenv.PortAnswers(port) {
			state, why = appServer(t, host, port)
		}
		if state == serverOn {
			return nil
		}
		if time.Now().After(deadline) {
			if why != nil {
				return why
			}
			return fmt.Errorf("the dev server of %s did not answer on port %d (its %s) within %s", name, port, t.cfg.WebPort, shareStartWait)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("stopped before the dev server of %s answered", name)
		case <-time.After(shareStartPoll):
		}
	}
}

// shareStartPoll is how often waitForApp looks.
var shareStartPoll = time.Second

// printServerSaid prints the last lines of the dev server in pane: its tab
// is closed when it did not start, and they say why.
func (a *app) printServerSaid(pane string) {
	if pane == "" {
		return
	}
	out, err := a.h.ReadScreen(pane, false, false)
	if err != nil {
		return
	}
	var lines []string
	for line := range strings.SplitSeq(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return
	}
	fmt.Println(phone.ServerSaid)
	for _, line := range lines[max(len(lines)-6, 0):] {
		fmt.Println("  " + line)
	}
}

// proxyAnswers tells whether the watch service's proxy answers on port:
// the watch lock alone does not tell that it got the port.
func proxyAnswers(port int) bool {
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/", port), nil)
	if err != nil {
		return false
	}
	req.Host = "hagos-share-check.invalid" // no app has it: the proxy answers with its own page
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.Header.Get(proxy.ProxyHeader) != ""
}

// proxyServesWait is how long share waits for proxyServes.
var proxyServesWait = 10 * time.Second

// proxyServes waits until the watch service's proxy knows the share with key:
// it reads the records every few seconds, and answers 404 until then. A proxy
// of an older Hagos does not say that the 404 is its own: then it does not
// wait.
func proxyServes(port int, key string) bool {
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for deadline := time.Now().Add(proxyServesWait); ; time.Sleep(200 * time.Millisecond) {
		resp, err := client.Get(proxy.ShareUpstream(port, key) + "/")
		if err != nil {
			return true // the app is slow to answer, but it was asked
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || resp.Header.Get(proxy.ProxyHeader) == "" {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

// unserve turns off what tailscale serve serves on port, and checks that it
// is gone. Tailscale fails with "handler does not exist" when it was off
// already; that counts as done, so a second try works.
func unserve(port int) error {
	out, offErr := tailscale(true, "serve", "--yes", fmt.Sprintf("--https=%d", port), "off")
	served, err := tailscaleServed()
	if err != nil {
		return fmt.Errorf("could not check that Tailscale stopped serving port %d (%v); start Tailscale", port, err)
	}
	if served[port] {
		why := "it still lists the port"
		if offErr != nil {
			why = strings.TrimSpace(offErr.Error() + ": " + string(out))
		}
		return fmt.Errorf("Tailscale still serves port %d (%s); turn it off with: tailscale serve --https=%d off", port, why, port)
	}
	return nil
}

// applyURL renders the worktree's [env] and [files] again with {url} set to
// url, so the app uses that address, and {ws.api.url} to what it is now.
func applyURL(t *target, url string) error {
	envPath := filepath.Join(t.path, t.cfg.EnvFile)
	fileEnv := devenv.ReadEnv(envPath)
	vars := config.TemplateVars(t.repo, t.cfg, t.path, t.branch, filepath.Base(t.path))
	vars["url"] = url
	devenv.SetNumber(vars, "n", fileEnv[devenv.SlotVar])
	for k, v := range fileEnv {
		if _, isPort := t.cfg.Ports[k]; isPort {
			devenv.SetNumber(vars, k, v)
		}
	}
	update := map[string]string{}
	for k, v := range t.cfg.Env {
		if strings.Contains(v, "{url}") || len(config.PieceURLs(v)) > 0 {
			update[k] = config.Expand(v, vars)
		}
	}
	if len(update) > 0 {
		if err := devenv.WriteEnv(t.path, t.cfg.EnvFile, update); err != nil {
			return err
		}
	}
	return config.WriteFiles(t.repo, t.cfg, t.path, vars)
}

// devStopWait is how long replaceDev and stopDev wait for a server to stop.
var devStopWait = 10 * time.Second

var errNotStopped = errors.New("did not stop")

// startLater is what to add to err when a server still runs that has to stop
// before a new one can start.
func startLater(err error, name string) string {
	if !errors.Is(err, errNotStopped) {
		return ""
	}
	return "; when it has stopped, run: hagos dev " + name
}

// restartDev restarts the worktree's dev server so it picks up the new URL,
// and gives the pane it runs in. restarted is false when Hagos has nothing to
// restart it with. It does not wait for the app to answer.
func (a *app) restartDev(t *target) (pane string, restarted bool, err error) {
	name := filepath.Base(t.path)
	if t.cfg.Dev == "" || t.ws == "" {
		fmt.Printf("Restart the dev server of %s yourself, so it uses what changed.\n", name)
		return "", false, nil
	}
	if !a.hasDevTab(t) && len(serversOf(t)) == 0 {
		fmt.Printf("Start its dev server with: hagos dev %s\n", name)
		return "", false, nil
	}

	fmt.Println("Restarting its dev server so it uses what changed...")
	pane, err = a.replaceDev(t)
	return pane, err == nil, err
}

// replaceDev stops the dev server of t, if one runs, and starts it. Only
// processes that listen on the worktree's own ports are stopped, never the
// agent.
func (a *app) replaceDev(t *target) (pane string, err error) {
	old := serversOf(t)
	a.closeDevTab(t)
	stopServers(t, old)

	// All of them, on every port: the new server needs those too, and while
	// the old one still answers, it would pass for the new one.
	port := webPortOf(t, devenv.ReadEnv(filepath.Join(t.path, t.cfg.EnvFile)))
	stops := func() bool {
		return port > 0 && devenv.PortAnswers(port) ||
			slices.ContainsFunc(serversOf(t), func(pid int) bool { return slices.Contains(old, pid) })
	}
	for deadline := time.Now().Add(devStopWait); stops(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			return "", fmt.Errorf("the old dev server of %s %w within %s", filepath.Base(t.path), errNotStopped, devStopWait)
		}
	}

	d, err := a.startDev(t, "")
	return d.pane, err
}

// stopDev closes the dev tab of t and stops pids, the servers share started
// there, which may survive the tab. It is false when neither was there.
func (a *app) stopDev(t *target, pids []int) bool {
	tab := t.ws != "" && a.closeDevTab(t)
	if stopped := stopServers(t, pids); !tab && !stopped {
		return false
	}
	waitStopped(t, pids)
	return true
}

// waitStopped waits until pids, the servers share started in t, have stopped,
// for up to devStopWait.
func waitStopped(t *target, pids []int) {
	// Others may listen too: those the tab took with it need a moment to go,
	// but one you started by hand stays, so that is not waited for as long.
	for start := time.Now(); time.Since(start) < devStopWait; time.Sleep(100 * time.Millisecond) {
		left := serversOf(t)
		ours := slices.ContainsFunc(left, func(pid int) bool { return slices.Contains(pids, pid) })
		if len(left) == 0 || !ours && time.Since(start) > 2*time.Second {
			return
		}
	}
}

// pidList is pids as the kill command takes them.
func pidList(pids []int) string { return strings.Trim(fmt.Sprint(pids), "[]") }

// hasDevTab tells whether t has a dev tab.
func (a *app) hasDevTab(t *target) bool {
	tabs, _ := a.h.Tabs(t.ws)
	return slices.ContainsFunc(tabs, func(tab mux.Tab) bool { return tab.Label == "dev" })
}

// closeDevTab closes the dev tab of t, and tells whether there was one.
func (a *app) closeDevTab(t *target) bool {
	closed := false
	tabs, _ := a.h.Tabs(t.ws)
	for _, tab := range tabs {
		if tab.Label == "dev" {
			closed = true
			_ = a.h.TabClose(tab.TabID)
		}
	}
	return closed
}

// signalFn stops a process; tests replace it.
var signalFn = func(pid int) { _ = syscall.Kill(pid, syscall.SIGTERM) }

// stopServers stops those of pids that still listen on the ports of t, and
// tells whether there were any: some dev servers survive their tab.
func stopServers(t *target, pids []int) bool {
	if len(pids) == 0 {
		return false
	}

	stopped := false
	for _, pid := range serversOf(t) {
		if slices.Contains(pids, pid) {
			stopped = true
			signalFn(pid)
		}
	}
	return stopped
}

// serversOf lists the processes in t that listen on its own ports.
func serversOf(t *target) []int {
	isMain := t.path == t.repo.Primary
	ports := map[int]bool{}
	env := devenv.ReadEnv(filepath.Join(t.path, t.cfg.EnvFile))
	for k, base := range t.cfg.Ports {
		if p, err := strconv.Atoi(env[k]); err == nil {
			ports[p] = true
		} else if isMain {
			ports[base] = true
		}
	}

	var pids []int
	ls, _ := listenersFn() // only the worktree's own processes matter here
	for _, l := range ls {
		if l.CWD != t.path && !strings.HasPrefix(l.CWD, t.path+"/") {
			continue
		}
		if isMain && config.CanonicalPath(l.CWD) != config.CanonicalPath(t.path) {
			// The main checkout holds the worktrees.
			if r, err := git.Find(l.CWD); err != nil || r.Checkout != t.path {
				continue
			}
		}
		if slices.ContainsFunc(l.Ports, func(p int) bool { return ports[p] }) {
			pids = append(pids, l.PID)
		}
	}
	return pids
}
