package main

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/proxy"
)

// dev starts the repo's dev command in a "dev" tab of the worktree's herdr
// workspace and opens the app in the browser. In the main checkout it runs
// with main's own env file as it is: no worktree ports, no [files].
func (a *app) dev(args []string) error {
	t, err := a.devTarget(args)
	if err != nil {
		return err
	}
	if err := keepServer(t.path); err != nil {
		return err
	}
	return a.runDev(t)
}

// devTarget is the worktree hagos dev is for.
func (a *app) devTarget(args []string) (*target, error) {
	switch {
	case len(args) == 1:
		return a.resolve(args[0])
	case len(args) == 0 && a.r != nil:
		return a.resolve(a.r.Checkout)
	}
	name, err := a.pickWorktree("dev")
	if err != nil {
		return nil, err
	}
	return a.resolve(name)
}

// runDev starts the dev server of t, prints where it is and opens it.
func (a *app) runDev(t *target) error {
	browser, err := mux.BrowserName(t.cfg.Browser)
	if err != nil {
		return err
	}
	d, err := a.startDev(t, "")
	if err != nil {
		return err
	}

	local := ""
	if d.port > 0 {
		local = fmt.Sprintf("http://localhost:%d", d.port)
	}
	host := config.TemplateVars(t.repo, t.cfg, t.path, t.branch, filepath.Base(t.path))["host"]
	url := appAddress(t, d.port)
	switch {
	case url == "":
		fmt.Println("Set web_port in the config to get a URL for it.")
		return nil
	case url != local:
		fmt.Printf("\n  %s   (also %s)\n\n", url, local)
	default:
		fmt.Printf("\n  %s\n\n  For http://%s run: hagos watch --install\n\n", url, host)
	}
	return a.openWhenUp(t, browser, d.port, url, local)
}

// appAddress is where the app of t is opened, with its port: the local name when
// the watch service serves it, else localhost, and the tailnet address while
// it is shared. "" when it has none.
func appAddress(t *target, port int) string {
	if st, shared := config.LoadShare(t.path); shared {
		return st.URL
	}
	switch {
	case port == 0:
		return ""
	case localNames():
		return localURL(t)
	}
	return fmt.Sprintf("http://localhost:%d", port)
}

// localNames tells whether the watch service serves the local names. A
// variable for tests.
var localNames = watchServiceRunning

// devServer is what startDev started, or found.
type devServer struct {
	port      int    // the app's port, 0 without web_port
	pane      string // where its command runs; "" when the dev tab was there
	workspace string // the workspace it opened for the tab; "" when one was open
}

// startDev starts the dev command of t in a dev tab, unless one runs there.
// url is what {url} becomes; "" for the address the worktree has now. It does
// not wait for the app to answer.
func (a *app) startDev(t *target, url string) (devServer, error) {
	d := devServer{}
	isMain := t.path == t.repo.Primary
	if t.cfg.Dev == "" {
		return d, fmt.Errorf("no dev command for %s: set dev = \"...\" in the config", t.repo.Name)
	}

	fileEnv, err := ensurePorts(t)
	if err != nil {
		return d, err
	}
	name := filepath.Base(t.path)
	vars := config.TemplateVars(t.repo, t.cfg, t.path, t.branch, name)
	if url != "" {
		vars["url"] = url
	}
	devenv.SetNumber(vars, "n", fileEnv[devenv.SlotVar])
	env := map[string]string{}
	for k, base := range t.cfg.Ports {
		v, ok := fileEnv[k]
		if !ok && isMain {
			v, ok = strconv.Itoa(base), true // main runs on the base ports
		}
		if ok {
			env[k] = v
			devenv.SetNumber(vars, k, v)
		}
	}
	for k := range t.cfg.Env {
		if v, ok := fileEnv[k]; ok {
			env[k] = v
		}
	}
	if n := fileEnv[devenv.SlotVar]; n != "" {
		env[devenv.SlotVar] = n
	}
	if st, ok := config.LoadStreamDev(t.path); ok && len(st.Packs) > 0 {
		env[noDepsCheck] = "false"
	}
	// Older worktrees may miss newer [files]; they are safe to rewrite.
	if err := config.WriteFiles(t.repo, t.cfg, t.path, vars); err != nil {
		return d, err
	}

	if t.ws == "" && isMain && a.r != nil && config.SamePath(a.r.Checkout, t.path) {
		t.ws = a.herdrWorkspaceHere() // a workspace on main may not show it as a worktree
	}
	switch {
	case t.ws != "":
	case isMain:
		opened, err := a.h.WorkspaceCreate(t.path, t.repo.Name)
		if err != nil {
			return d, err
		}
		t.ws = opened.Workspace.WorkspaceID
		d.workspace = t.ws
	default:
		opened, err := a.h.WorktreeOpen(t.repo.Primary, t.path, name)
		if err != nil {
			return d, err
		}
		t.ws = opened.Workspace.WorkspaceID
		d.workspace = t.ws
	}
	d.port = webPortOf(t, fileEnv)
	tabID := ""
	tabs, _ := a.h.Tabs(t.ws)
	for _, tab := range tabs {
		if tab.Label == "dev" {
			tabID = tab.TabID
		}
	}
	// A dev tab whose app does not answer has stopped or failed (for example
	// started before the worktree had its ports): replace it.
	if tabID != "" && d.port > 0 && !devenv.PortBusy(d.port) {
		_ = a.h.TabClose(tabID)
		fmt.Printf("The old dev tab was not serving port %d; starting it again\n", d.port)
		tabID = ""
	}
	if tabID == "" {
		opened, err := a.h.TabCreate(t.ws, t.path, "dev", env)
		if err != nil {
			return d, err
		}
		tabID, d.pane = opened.Tab.TabID, opened.RootPane.PaneID
		if err := a.h.PaneRun(d.pane, config.Expand(t.cfg.Dev, vars)); err != nil {
			return d, err
		}
		fmt.Printf("Started `%s` in the dev tab of workspace %s\n", t.cfg.Dev, t.ws)
	} else {
		fmt.Printf("%s already has a dev tab in workspace %s\n", name, t.ws)
	}
	if a.o.focus {
		_ = a.h.Focus(t.ws, tabID)
	}
	return d, nil
}

// webPortOf is the port the app of t listens on, from its env file. The main
// checkout runs on the base port when its env file has none. 0: none.
func webPortOf(t *target, fileEnv map[string]string) int {
	port, err := strconv.Atoi(fileEnv[t.cfg.WebPort])
	if err != nil && t.path == t.repo.Primary {
		return t.cfg.Ports[t.cfg.WebPort]
	}
	return port
}

// opensApp tells if hagos dev opens the app: not with --no-open, and
// not when the browser setting is "none".
func opensApp(noOpen bool, browser string) bool {
	return !noOpen && browser != mux.BrowserNone
}

// openURL opens url in the Mac's browser. Tests replace it.
var openURL = func(url string) error { return exec.Command("open", url).Run() }

// openWhenUp waits for the app to answer on port, then opens it.
func (a *app) openWhenUp(t *target, browser string, port int, url, local string) error {
	if !opensApp(a.o.noOpen, browser) {
		return nil
	}
	fmt.Print("Waiting for the app to answer... ")
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("localhost:%d", port), time.Second); err == nil {
			c.Close()
			fmt.Println("up.")
			return a.openApp(t, browser, url, local)
		}
	}
	fmt.Println()
	return errors.New("the app did not answer within 2 minutes; check the dev tab")
}

// ensurePorts gives a worktree the configured ports it does not have yet, for
// example when the repo got its config after the worktree was made. It keeps
// the worktree's slot when it has one.
func ensurePorts(t *target) (map[string]string, error) {
	envPath := filepath.Join(t.path, t.cfg.EnvFile)
	if t.path == t.repo.Primary {
		return devenv.ReadEnv(envPath), nil // never give the main checkout worktree ports
	}
	fileEnv := devenv.ReadEnv(envPath)
	missing := map[string]int{}
	for k, base := range t.cfg.Ports {
		if _, ok := fileEnv[k]; !ok {
			missing[k] = base
		}
	}
	if len(missing) == 0 {
		return fileEnv, nil
	}
	unlock, err := startLock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	env := map[string]string{}
	n, err := strconv.Atoi(fileEnv[devenv.SlotVar])
	if err != nil || n < 1 {
		var ports map[string]int
		if n, ports, err = devenv.AllocatePorts(t.repo, t.cfg, t.cfg.Ports, t.path); err != nil {
			return nil, err
		}
		for k := range missing {
			env[k] = strconv.Itoa(ports[k])
		}
		env[devenv.SlotVar] = strconv.Itoa(n)
	} else {
		for k, base := range missing {
			env[k] = strconv.Itoa(base + n*max(t.cfg.PortStride, 1))
		}
	}
	vars := config.TemplateVars(t.repo, t.cfg, t.path, t.branch, filepath.Base(t.path))
	vars["n"] = strconv.Itoa(n)
	maps.Copy(vars, fileEnv)
	maps.Copy(vars, env)
	for k, v := range t.cfg.Env {
		if _, ok := fileEnv[k]; !ok {
			env[k] = config.Expand(v, vars)
		}
	}
	if err := devenv.WriteEnv(t.path, t.cfg.EnvFile, env); err != nil {
		return nil, err
	}
	_ = t.repo.ExcludePath(t.path, t.cfg.EnvFile)
	fmt.Printf("Gave %s its own ports: %s\n", filepath.Base(t.path), formatEnv(env))
	return devenv.ReadEnv(envPath), nil
}

// openApp opens the app in the browser the config names. Ladybird opens in
// a Rex pane: with the Rex backend next to the worktree's agent, with Herdr
// running in a Rex terminal next to that terminal.
func (a *app) openApp(t *target, browser, url, local string) error {
	switch browser {
	case "":
		return openURL(url)
	case "ladybird":
		x, window, anchor := mux.Rex{}, "", ""
		if a.h.Name() == x.Name() {
			window = t.ws
		} else if window = x.Here(); window != "" {
			anchor = x.PaneHere()
		}
		if window == "" {
			fmt.Println(`browser = "ladybird" shows the app in a Rex pane, and this is not in Rex; opening the Mac's browser`)
			return openURL(url)
		}
		url, cert := mux.LadybirdURL(url, local, proxy.EnsureCABundle)
		if err := x.OpenLadybird(window, anchor, url, cert); err != nil {
			return err
		}
		fmt.Println("Opened it in the ladybird pane in Rex")
		return nil
	}
	return fmt.Errorf("unknown browser %q", browser)
}
