package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os/exec"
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
	"github.com/haplydev/hagos/internal/proxy"
)

// hagos share <name> makes a worktree's app reachable from the devices on
// your tailnet (never the public internet) with `tailscale serve`: its own
// HTTPS port on this Mac's tailnet name, with a real certificate from
// Tailscale. The app's {url} becomes that address and its dev server restarts,
// so logins, CSRF and scripts work there. hagos unshare (and destroy)
// turns it off and puts the local name back.
//
// The main checkout (on any branch) can be shared too, but it keeps its own
// setup: Hagos only serves its port, and never rewrites its env or files
// or restarts its dev server.
//
// The record of a share (config.ShareState) is in Hagos' state folder, not
// in the worktree, and keeps the app's port from when it was shared. The
// worktree's env file can say another port later; the share does not follow.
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
	out, err := exec.Command("tailscale", "status", "--json").Output()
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
	out, err := exec.Command("tailscale", "serve", "status", "--json").Output()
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

// whoAnswersFn is devenv.WhoAnswers; tests replace it.
var whoAnswersFn = devenv.WhoAnswers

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
	name := filepath.Base(t.path)
	isMain := t.path == t.repo.Primary

	if !on {
		shared, err := stopSharing(t.path)
		if err != nil {
			return fmt.Errorf("%s is still shared: %w. Then run hagos unshare %s again", name, err, name)
		}
		if !shared {
			fmt.Printf("%s is not shared.\n", name)
			return nil
		}
		if isMain {
			fmt.Printf("%s is no longer shared.\n", name)
			return nil
		}
		local := t.cfg.WebURL(config.HostName(t.repo.Name, t.path))
		if err := applyURL(t, local); err != nil {
			return err
		}
		fmt.Printf("%s is no longer shared; it is back at %s.\n", name, local)
		return a.restartDev(t)
	}

	if st, shared := config.LoadShare(t.path); shared {
		fmt.Printf("%s is already shared at\n\n  %s\n\n%s", name, st.URL, terminalQR(st.URL))
		return nil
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
	webPort, err := strconv.Atoi(fileEnv[t.cfg.WebPort])
	if err != nil && isMain {
		// Main runs on the configured base port when its env file has none.
		webPort, err = t.cfg.Ports[t.cfg.WebPort], nil
	}
	if err != nil || webPort == 0 {
		return fmt.Errorf("%s has no %s yet", name, t.cfg.WebPort)
	}
	var skip []string
	if isMain {
		wts, _ := t.repo.Worktrees()
		for _, wt := range wts {
			if !config.SamePath(wt.Path, t.path) {
				skip = append(skip, wt.Path)
			}
		}
	}
	// A worktree's share goes through the watch proxy when it runs, so its
	// pages get the element picker (internal/proxy/pick.go); an app that
	// only accepts localhost always does, for the Host header.
	viaProxy := t.cfg.ProxyLocalhost || (!isMain && runtime.GOOS == "darwin" && proxyAnswers(t.cfg.ProxyPort))
	// Where the share's upstream goes: tailscale serve to 127.0.0.1, the
	// watch proxy to localhost (::1 or 127.0.0.1).
	dialHost := "127.0.0.1"
	if viaProxy {
		dialHost = "localhost"
	}
	ls, partial := devenv.Listeners()
	if owns, err := appAnswers(ls, partial, t.path, skip, dialHost, webPort); errors.Is(err, errHiddenAnswer) {
		return fmt.Errorf("the dev server of %s listens on port %d (its %s), but on %s:%d a program Hagos cannot see answers, or nothing does (lsof without root does not show other users' programs); stop the other program, or have the dev server listen on %s, then share it again",
			name, webPort, t.cfg.WebPort, dialHost, webPort, dialHost)
	} else if !owns {
		return fmt.Errorf("no program in %s listens on port %d (its %s), or another program listens there too; start its dev server first (hagos dev %s), then share it",
			name, webPort, t.cfg.WebPort, name)
	}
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
	out, err := exec.Command("tailscale", "serve", "--bg", "--yes", fmt.Sprintf("--https=%d", port),
		upstream).CombinedOutput()
	if err != nil {
		return fmt.Errorf("tailscale serve failed: %v: %s", err, strings.TrimSpace(string(out)))
	}
	url := fmt.Sprintf("https://%s:%d", host, port)
	st := config.ShareState{Path: t.path, URL: url, Port: port, Backend: webPort, Proxy: viaProxy, KeepHost: viaProxy && !t.cfg.ProxyLocalhost, Key: key}
	if err := config.SaveShare(st); err != nil {
		if uerr := unserve(port); uerr != nil {
			return fmt.Errorf("could not record the share (%v), and %w", err, uerr)
		}
		return err
	}
	if isMain && t.cfg.ProxyLocalhost {
		fmt.Printf("%s is shared on your tailnet at\n\n  %s\n\n%s\nOnly devices on your tailnet can open it. The app sees Host: localhost (proxy_localhost). Stop with: hagos unshare %s\n", name, url, terminalQR(url), name)
		return nil
	}
	if isMain {
		fmt.Printf("%s is shared on your tailnet at\n\n  %s\n\n%s\nOnly devices on your tailnet can open it. This is the main checkout, so Hagos leaves its settings alone: if the app checks the host name (allowed hosts, CSRF, login callbacks), allow %s there. Stop with: hagos unshare %s\n", name, url, terminalQR(url), host, name)
		return nil
	}
	if err := applyURL(t, url); err != nil {
		return err
	}
	fmt.Printf("%s is shared on your tailnet at\n\n  %s\n\n%s\nOnly devices on your tailnet can open it. The app now uses that address, also on this Mac. Stop with: hagos unshare %s\n", name, url, terminalQR(url), name)
	return a.restartDev(t)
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

// unserve turns off what tailscale serve serves on port, and checks that it
// is gone. Tailscale fails with "handler does not exist" when it was off
// already; that counts as done, so a second try works.
func unserve(port int) error {
	out, offErr := exec.Command("tailscale", "serve", "--yes", fmt.Sprintf("--https=%d", port), "off").CombinedOutput()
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
// url, so the app uses that address.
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
		if strings.Contains(v, "{url}") {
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

// restartDev restarts the worktree's dev server so it picks up the new URL.
// Only processes that listen on the worktree's own ports are stopped, never
// the agent.
func (a *app) restartDev(t *target) error {
	if t.cfg.Dev == "" || t.ws == "" {
		return nil
	}
	ports := map[int]bool{}
	env := devenv.ReadEnv(filepath.Join(t.path, t.cfg.EnvFile))
	for k := range t.cfg.Ports {
		if p, err := strconv.Atoi(env[k]); err == nil {
			ports[p] = true
		}
	}
	running := false
	tabs, _ := a.h.Tabs(t.ws)
	for _, tab := range tabs {
		if tab.Label == "dev" {
			running = true
			_ = a.h.TabClose(tab.TabID)
		}
	}
	ls, _ := devenv.Listeners() // only the worktree's own processes matter here
	for _, l := range ls {
		if l.CWD != t.path && !strings.HasPrefix(l.CWD, t.path+"/") {
			continue
		}
		for _, p := range l.Ports {
			if ports[p] {
				running = true
				_ = syscall.Kill(l.PID, syscall.SIGTERM)
				break
			}
		}
	}
	if !running {
		fmt.Printf("Start its dev server with: hagos dev %s\n", filepath.Base(t.path))
		return nil
	}
	time.Sleep(time.Second)
	fmt.Println("Restarting its dev server so it uses the new address...")
	a.o.noOpen = true
	return a.dev([]string{t.path})
}
