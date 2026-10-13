package main

import (
	"errors"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// dev starts the repo's dev command in a "dev" tab of the worktree's herdr
// workspace and opens the app in the browser.
func (a *app) dev(args []string) error {
	var t *target
	switch {
	case len(args) == 1:
		var err error
		if t, err = a.resolve(args[0]); err != nil {
			return err
		}
	case len(args) == 0 && a.r != nil && a.r.Checkout != a.r.Primary:
		var err error
		if t, err = a.resolve(a.r.Checkout); err != nil {
			return err
		}
	default:
		name, err := a.pickWorktree("dev")
		if err != nil {
			return err
		}
		if t, err = a.resolve(name); err != nil {
			return err
		}
	}
	// The main checkout has its own setup (ports, URLs); agentctl only
	// manages worktrees and must not write worktree files into it.
	if t.path == t.repo.Primary {
		return fmt.Errorf("%s is the main checkout of %s; agentctl dev works on worktrees. Start its dev server the usual way", filepath.Base(t.path), t.repo.Name)
	}
	if t.cfg.Dev == "" {
		return fmt.Errorf("no dev command for %s: set dev = \"...\" in the config", t.repo.Name)
	}

	fileEnv, err := ensurePorts(t)
	if err != nil {
		return err
	}
	name := filepath.Base(t.path)
	vars := templateVars(t.repo, t.cfg, t.path, t.branch, name)
	setNumber(vars, "n", fileEnv[slotVar])
	env := map[string]string{}
	for k := range t.cfg.Ports {
		if v, ok := fileEnv[k]; ok {
			env[k] = v
			setNumber(vars, k, v)
		}
	}
	for k := range t.cfg.Env {
		if v, ok := fileEnv[k]; ok {
			env[k] = v
		}
	}
	if n := fileEnv[slotVar]; n != "" {
		env[slotVar] = n
	}
	// Older worktrees may miss newer [files]; they are safe to rewrite.
	if err := writeFiles(t.repo, t.cfg, t.path, vars); err != nil {
		return err
	}

	if t.ws == "" {
		opened, err := a.h.WorktreeOpen(t.repo.Primary, t.path, name)
		if err != nil {
			return err
		}
		t.ws = opened.Workspace.WorkspaceID
	}
	port, _ := strconv.Atoi(fileEnv[t.cfg.WebPort])
	tabID := ""
	tabs, _ := a.h.Tabs(t.ws)
	for _, tab := range tabs {
		if tab.Label == "dev" {
			tabID = tab.TabID
		}
	}
	// A dev tab whose app does not answer has stopped or failed (for example
	// started before the worktree had its ports): replace it.
	if tabID != "" && port > 0 && !portBusy(port) {
		_ = a.h.TabClose(tabID)
		fmt.Printf("The old dev tab was not serving port %d; starting it again\n", port)
		tabID = ""
	}
	if tabID == "" {
		opened, err := a.h.TabCreate(t.ws, t.path, "dev", env)
		if err != nil {
			return err
		}
		tabID = opened.Tab.TabID
		if err := a.h.PaneRun(opened.RootPane.PaneID, expand(t.cfg.Dev, vars)); err != nil {
			return err
		}
		fmt.Printf("Started `%s` in the dev tab of herdr workspace %s\n", t.cfg.Dev, t.ws)
	} else {
		fmt.Printf("%s already has a dev tab in herdr workspace %s\n", name, t.ws)
	}
	if a.o.focus {
		_ = a.h.Focus(t.ws, tabID)
	}

	local := ""
	if port > 0 {
		local = fmt.Sprintf("http://localhost:%d", port)
	}
	url := local
	if port > 0 && watchServiceRunning() {
		url = t.cfg.webURL(hostName(t.repo.Name, t.path))
	}
	if st, shared := loadShare(t.path); shared {
		url = st.URL
	}
	switch {
	case url == "":
		fmt.Println("Set web_port in the config to get a URL for it.")
		return nil
	case url != local:
		fmt.Printf("\n  %s   (also %s)\n\n", url, local)
	default:
		fmt.Printf("\n  %s\n\n  For http://%s run: agentctl watch --install\n\n", url, hostName(t.repo.Name, t.path))
	}
	if a.o.noOpen {
		return nil
	}
	fmt.Print("Waiting for the app to answer... ")
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(time.Second) {
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("localhost:%d", port), time.Second); err == nil {
			c.Close()
			fmt.Println("up.")
			return exec.Command("open", url).Run()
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
		return readEnv(envPath), nil // never give the main checkout worktree ports
	}
	fileEnv := readEnv(envPath)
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
	n, err := strconv.Atoi(fileEnv[slotVar])
	if err != nil || n < 1 {
		var ports map[string]int
		if n, ports, err = allocatePorts(t.repo, t.cfg, t.cfg.Ports, t.path); err != nil {
			return nil, err
		}
		for k := range missing {
			env[k] = strconv.Itoa(ports[k])
		}
		env[slotVar] = strconv.Itoa(n)
	} else {
		for k, base := range missing {
			env[k] = strconv.Itoa(base + n*max(t.cfg.PortStride, 1))
		}
	}
	vars := templateVars(t.repo, t.cfg, t.path, t.branch, filepath.Base(t.path))
	vars["n"] = strconv.Itoa(n)
	for k, v := range fileEnv {
		vars[k] = v
	}
	for k, v := range env {
		vars[k] = v
	}
	for k, v := range t.cfg.Env {
		if _, ok := fileEnv[k]; !ok {
			env[k] = expand(v, vars)
		}
	}
	if err := writeEnv(t.path, t.cfg.EnvFile, env); err != nil {
		return nil, err
	}
	_ = t.repo.ExcludePath(t.path, t.cfg.EnvFile)
	fmt.Printf("Gave %s its own ports: %s\n", filepath.Base(t.path), formatEnv(env))
	return readEnv(envPath), nil
}
