package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// nameCommands take a worktree or agent name as their first argument, which
// may be on another machine (eng-123@vm-1, or found by asking).
var nameCommands = map[string]bool{"go": true, "open": true, "destroy": true, "rm": true, "remove": true, "ship": true,
	"dev": true, "review": true, "share": true, "unshare": true, "feedback": true, "prompt": true, "info": true}

// hubOnly commands are about this machine and its view of the others.
var hubOnly = map[string]bool{"queue": true, "digest": true, "machine": true, "machines": true, "node": true, "watch": true, "next": true, "phone": true, "events": true, "usage": true,
	"completion": true, "__complete": true, "__preview": true, "__start-agent": true}

// route sends a command to the machine it is for and tells whether it did.
// Starting new work is placed later, once the repo is known.
func (a *app) route(argv []string) (bool, error) {
	if isNode() || len(a.o.args) == 0 {
		return false, nil
	}
	cmd := a.o.args[0]
	if !subcommands[cmd] && !nameCommands[cmd] && cmd != "doctor" {
		return false, nil // new work
	}
	if hubOnly[cmd] {
		return false, nil
	}
	if cmd == "doctor" && a.o.all {
		return true, a.doctorAll()
	}
	if a.o.on != "" {
		m, err := findMachine(a.cfg, a.o.on)
		if err != nil {
			return true, err
		}
		if m.Local {
			return false, nil
		}
		name := ""
		if nameCommands[cmd] && len(a.o.args) > 1 && !(cmd == "prompt" && len(a.o.args) < 3) {
			name, _ = splitAt(a.o.args[1])
		}
		return true, a.forward(m, cmd, argv, name)
	}
	if !nameCommands[cmd] || len(a.o.args) < 2 {
		return false, nil
	}
	if cmd == "prompt" && len(a.o.args) < 3 {
		return false, nil // only the text: the worktree we are in
	}
	name, on := splitAt(a.o.args[1])
	if on != "" {
		m, err := findMachine(a.cfg, on)
		if err != nil {
			return true, err
		}
		if m.Local {
			a.o.args[1] = name
			return false, nil
		}
		return true, a.forward(m, cmd, argv, name)
	}
	if len(remoteMachines(a.cfg)) == 0 || a.hasLocal(name) {
		return false, nil
	}
	m, err := findRemote(a.cfg, name)
	if err != nil {
		return true, err
	}
	return true, a.forward(m, cmd, argv, name)
}

// noMatchError is resolvePath finding nothing called that here.
type noMatchError string

func (e noMatchError) Error() string { return string(e) }

// hasLocal tells whether name means something on this machine, without
// asking which when it means more than one thing.
func (a *app) hasLocal(name string) bool {
	wss, err := a.h.Workspaces()
	if err != nil {
		return true // let the command itself say what is wrong
	}
	agents, _ := a.h.Agents()
	checkout := func(wsID string) string {
		for _, w := range wss {
			if w.WorkspaceID == wsID && w.Worktree != nil {
				return w.Worktree.CheckoutPath
			}
		}
		return ""
	}
	a.noPick = true
	defer func() { a.noPick = false }()
	_, err = a.resolvePath(name, wss, agents, checkout)
	var nm noMatchError
	return !errors.As(err, &nm)
}

// forward runs the command on m, as typed, minus the hub's own options.
func (a *app) forward(m Machine, cmd string, argv []string, name string) error {
	args := forwardArgs(argv, name)
	switch cmd {
	case "go", "open":
		if err := m.run(args...); err != nil {
			return err
		}
		fmt.Printf("In Herdr, pick %s in the sidebar if it is not showing.\n", m.Name)
		return nil
	case "dev":
		if a.o.noOpen {
			return m.run(args...)
		}
		if err := m.run(append(args, "--no-open")...); err != nil {
			return err
		}
		return a.openRemoteApp(m, name)
	}
	return m.run(args...)
}

// openRemoteApp opens the app of a worktree on m through this machine's
// proxy, once the watch service here serves it.
func (a *app) openRemoteApp(m Machine, name string) error {
	if name == "" {
		return nil // picked there; the dev output above has its address
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	rows, err := fetchRows(ctx, m)
	if err != nil {
		return err
	}
	var row *listRow
	for i := range rows {
		if rows[i].matches(name) {
			row = &rows[i]
			break
		}
	}
	if row == nil || row.Repo == "-" {
		return nil
	}
	cfg, err := loadConfig(&Repo{Name: row.Repo})
	if err != nil {
		cfg = a.cfg
	}
	host := hostName(row.Repo, row.Path)
	url := cfg.webURL(host)
	if runtime.GOOS != "darwin" || !watchServiceRunning() {
		fmt.Printf("The app runs on %s. Run agentctl watch here to open it as %s\n", m.Name, url)
		return nil
	}
	fmt.Printf("\n  %s   (on %s)\n\n", url, m.Name)
	fmt.Print("Waiting for the app to answer... ")
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
		req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/", cfg.ProxyPort), nil)
		req.Host = host
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusBadGateway {
			fmt.Println("up.")
			return exec.Command("open", url).Run()
		}
	}
	fmt.Println()
	return errors.New("the app did not answer within 2 minutes; check its dev tab")
}

// startOn starts new work on m: it hands over the copy files (.env and the
// like) from this checkout, makes sure m has the repo, and runs the same
// command there.
func (a *app) startOn(m Machine, argv []string) error {
	repo := a.r.Name
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	info, err := fetchInfo(ctx, m)
	cancel()
	if err != nil {
		return err
	}
	if !info.hasRepo(repo) {
		if a.o.dryRun {
			return fmt.Errorf("%s does not have %s yet; without -n agentctl offers to clone it", m.Name, repo)
		}
		if err := a.cloneOn(m, a.r); err != nil {
			return err
		}
	}
	if files := copyFilesOf(a.r, a.cfg); len(files) > 0 && !a.o.dryRun {
		data, _ := json.Marshal(files)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		out, err := m.output(ctx, strings.NewReader(string(data)), "node", "put-files", repo)
		cancel()
		if err != nil {
			return err
		}
		fmt.Fprint(os.Stderr, string(out))
	}
	a.sendResolved(m)
	args := forwardArgs(argv, "")
	if !slices.Contains(args, "-r") && !slices.Contains(args, "--repo") {
		args = append([]string{"--repo", repo}, args...)
	}
	return m.run(args...)
}

// startElsewhere starts work in a repo this machine does not have.
func (a *app) startElsewhere(argv []string, repo string) error {
	cfg, err := loadConfig(&Repo{Name: repo})
	if err != nil {
		return err
	}
	if err := a.o.applyTo(&cfg); err != nil {
		return err
	}
	m, err := a.place(a.o.on, repo, cfg)
	if nr := (*noRoomError)(nil); errors.As(err, &nr) && !a.o.dryRun {
		return a.enqueue(argv, repo, "", nr)
	}
	if err != nil {
		return err
	}
	if m.Local {
		return fmt.Errorf("no repo called %q here (looked in %s)", repo, strings.Join(cfg.ReposDirs, ", "))
	}
	a.sendResolved(m)
	args := forwardArgs(argv, "")
	if !slices.Contains(args, "-r") && !slices.Contains(args, "--repo") {
		args = append([]string{"--repo", repo}, args...) // it may come from the plugin
	}
	return m.run(args...)
}

// copyFilesOf reads the copy files of the primary checkout, for another
// machine.
func copyFilesOf(r *Repo, cfg Config) map[string]string {
	files := map[string]string{}
	for _, name := range cfg.Copy {
		if data, err := readIn(r.Primary, name); err == nil {
			files[name] = base64.StdEncoding.EncodeToString(data)
		}
	}
	return files
}

// cloneOn clones r on m, at the same place under home as here.
func (a *app) cloneOn(m Machine, r *Repo) error {
	origin, err := git(r.Primary, "remote", "get-url", "origin")
	if err != nil {
		return fmt.Errorf("%s does not have %s, and it has no origin to clone from", m.Name, r.Name)
	}
	rel := cloneTarget(r.Primary)
	if !interactive() {
		return fmt.Errorf("%s does not have %s. Clone it with: agentctl machine add %s", m.Name, r.Name, m.Name)
	}
	if !confirm(fmt.Sprintf("%s is not on %s. Clone it to ~/%s?", r.Name, m.Name, rel)) {
		return errors.New("not started")
	}
	return m.run("node", "clone", origin, rel)
}

// cloneTarget is where a repo goes on another machine: the same place under
// home as here, so [repos.<name>] paths in the hub's config fit there too.
func cloneTarget(primary string) string {
	home, _ := os.UserHomeDir()
	if rel, err := filepath.Rel(home, primary); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return filepath.Join("dev", filepath.Base(primary))
}
