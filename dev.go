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
	if t.cfg.Dev == "" {
		return fmt.Errorf("no dev command for %s: set dev = \"...\" in the config", t.repo.Name)
	}

	fileEnv := readEnv(filepath.Join(t.path, t.cfg.EnvFile))
	name := filepath.Base(t.path)
	vars := templateVars(t.repo, t.cfg, t.path, t.branch, name)
	vars["n"] = fileEnv[slotVar]
	env := map[string]string{}
	for k := range t.cfg.Ports {
		if v, ok := fileEnv[k]; ok {
			env[k], vars[k] = v, v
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
	tabID := ""
	tabs, _ := a.h.Tabs(t.ws)
	for _, tab := range tabs {
		if tab.Label == "dev" {
			tabID = tab.TabID
		}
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

	port, _ := strconv.Atoi(fileEnv[t.cfg.WebPort])
	local := ""
	if port > 0 {
		local = fmt.Sprintf("http://localhost:%d", port)
	}
	url := local
	if port > 0 && watchServiceRunning() {
		url = t.cfg.webURL(hostName(t.repo.Name, t.path))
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
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
			c.Close()
			fmt.Println("up.")
			return exec.Command("open", url).Run()
		}
	}
	fmt.Println()
	return errors.New("the app did not answer within 2 minutes; check the dev tab")
}
