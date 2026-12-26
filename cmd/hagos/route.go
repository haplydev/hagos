package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// nameCommands take a worktree or agent name as their first argument, which
// may be on another machine (eng-123@vm-1, or found by asking).
var nameCommands = map[string]bool{"go": true, "open": true, "destroy": true, "rm": true, "remove": true, "ship": true,
	"dev": true, "review": true, "share": true, "unshare": true, "feedback": true, "comments": true, "prompt": true, "info": true}

// hubOnly commands are about this machine and its view of the others.
var hubOnly = map[string]bool{"queue": true, "draft": true, "drafts": true, "digest": true, "ask": true, "machine": true, "machines": true, "node": true, "watch": true, "next": true, "phone": true, "events": true, "stats": true, "usage": true, "resume": true, "wait": true, "fanout": true, "variants": true, "workstream": true, "ws": true,
	"notify": true, "hooks": true, "setup": true, "completion": true, "__complete": true, "__preview": true, "__start-agent": true}

// route sends a command to the machine it is for and tells whether it did.
// Starting new work is placed later, once the repo is known.
func (a *app) route(argv []string) (bool, error) {
	if fleet.IsNode() || len(a.o.args) == 0 {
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
		m, err := fleet.FindMachine(a.cfg, a.o.on)
		if err != nil {
			return true, err
		}
		if m.Local {
			return false, nil
		}
		name := ""
		if nameCommands[cmd] && len(a.o.args) > 1 && !(cmd == "prompt" && len(a.o.args) < 3) {
			name, _ = fleet.SplitAt(a.o.args[1])
		}
		if cmd == "archive" {
			argv = a.archiveArgs(argv)
		}
		return true, a.forward(m, cmd, argv, name)
	}
	// archive show eng-1@vm-1: the archive of the machine that removed it.
	// Without @, this machine's: the worktree is gone, so no machine has it
	// to ask about.
	if cmd == "archive" && len(a.o.args) == 3 && a.o.args[1] == "show" {
		name, on := fleet.SplitAt(a.o.args[2])
		if on == "" {
			return false, nil
		}
		m, err := fleet.FindMachine(a.cfg, on)
		if err != nil {
			return true, err
		}
		if m.Local {
			a.o.args[2] = name
			return false, nil
		}
		return true, a.forward(m, cmd, argv, name)
	}
	if !nameCommands[cmd] || len(a.o.args) < 2 {
		return false, nil
	}
	if cmd == "prompt" && len(a.o.args) < 3 {
		return false, nil // only the text: the worktree we are in
	}
	name, on := fleet.SplitAt(a.o.args[1])
	if on != "" {
		m, err := fleet.FindMachine(a.cfg, on)
		if err != nil {
			return true, err
		}
		if m.Local {
			a.o.args[1] = name
			return false, nil
		}
		return true, a.forward(m, cmd, argv, name)
	}
	if len(fleet.RemoteMachines(a.cfg)) == 0 || a.hasLocal(name) {
		return false, nil
	}
	m, err := fleet.FindRemote(a.cfg, name)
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
func (a *app) forward(m fleet.Machine, cmd string, argv []string, name string) error {
	args := fleet.ForwardArgs(argv, name)
	switch cmd {
	case "go", "open":
		// A member is in Herdr's sidebar here only as the Herdr machine
		// the hub saves when it joins: make sure it is there (it joined
		// before that, or saving it failed).
		if m.Member {
			if err := fleet.SaveHerdrMachine(m.Name); err != nil {
				fmt.Printf("! %v\n", err)
			}
		}
		if err := m.Run(args...); err != nil {
			return err
		}
		fmt.Printf("In Herdr, pick %s in the sidebar if it is not showing.\n", m.Name)
		return nil
	case "dev":
		if a.o.noOpen {
			return m.Run(args...)
		}
		if err := m.Run(append(args, "--no-open")...); err != nil {
			return err
		}
		return a.openRemoteApp(m, name)
	case "todo":
		// An older Hagos there does not know the command, and would start an
		// agent on its words. It does not know the option either, and stops.
		return m.Run(append([]string{"--todo"}, args...)...)
	}
	return m.Run(args...)
}

// openRemoteApp opens the app of a worktree on m through this machine's
// proxy, once the watch service here serves it.
func (a *app) openRemoteApp(m fleet.Machine, name string) error {
	if name == "" {
		return nil // picked there; the dev output above has its address
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	rows, err := fleet.FetchRows(ctx, m)
	if err != nil {
		return err
	}
	var row *fleet.ListRow
	for i := range rows {
		if rows[i].Matches(name) {
			row = &rows[i]
			break
		}
	}
	if row == nil || row.Repo == "-" {
		return nil
	}
	cfg, err := config.Load(&git.Repo{Name: row.Repo})
	if err != nil {
		cfg = a.cfg
	}
	host := config.HostName(row.Repo, row.Path)
	url := cfg.WebURL(host)
	if runtime.GOOS != "darwin" || !watchServiceRunning() {
		fmt.Printf("The app runs on %s. Run hagos watch here to open it as %s\n", m.Name, url)
		return nil
	}
	fmt.Printf("\n  %s   (on %s)\n\n", url, m.Name)
	if !hubOpensApp(a.hubBrowser(row.Repo, cfg), os.Stderr) {
		return nil
	}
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
			return openURL(url)
		}
	}
	fmt.Println()
	return errors.New("the app did not answer within 2 minutes; check its dev tab")
}

// hubOpensApp tells if the hub opens the app of a worktree on another
// machine. The other machine's dev already started the server, so a bad
// setting does not stop anything: it opens the Mac's browser, and says why.
func hubOpensApp(setting string, warn io.Writer) bool {
	browser, err := mux.BrowserName(setting)
	if err != nil {
		fmt.Fprintf(warn, "warning: %v; opening the Mac's browser\n", err)
	}
	return opensApp(false, browser)
}

// hubBrowser is the browser setting for repo on this machine, which opens
// the app of a worktree on another machine. cfg has the home config with
// [repos.<repo>]; a clone of the repo here adds its hagos.toml.
func (a *app) hubBrowser(repo string, cfg config.Config) string {
	for _, kr := range config.KnownRepos(a.cfg) {
		if kr.Name != repo {
			continue
		}
		if r, err := git.Find(kr.Path); err == nil {
			if local, err := config.Load(r); err == nil {
				return local.Browser
			}
		}
		break
	}
	return cfg.Browser
}

// startOn starts new work on m: it hands over the copy files (.env and the
// like) from this checkout, makes sure m has the repo, and runs the same
// command there.
func (a *app) startOn(p fleet.Placement, argv []string) (err error) {
	m, repo := p.Machine, a.r.Name
	// The room m gave is given back when the start does not happen. When it
	// started, the start there dropped it already.
	defer func() {
		if err != nil {
			fleet.ReleaseClaim(m, p.Claim)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	info, err := fleet.FetchInfo(ctx, m, version)
	cancel()
	if err != nil {
		return err
	}
	if !info.HasRepo(repo) {
		if a.o.dryRun {
			return fmt.Errorf("%s does not have %s yet; without -n Hagos offers to clone it", m.Name, repo)
		}
		if err := a.cloneOn(m, a.r); err != nil {
			return err
		}
	}
	if files := fleet.CopyFilesOf(a.r, a.cfg); len(files) > 0 && !a.o.dryRun {
		data, _ := json.Marshal(files)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		out, err := m.Output(ctx, strings.NewReader(string(data)), "node", "put-files", repo)
		cancel()
		if err != nil {
			return err
		}
		fmt.Fprint(os.Stderr, string(out))
	}
	a.sendResolved(m)
	args := withClaim(a.sendAttachments(m, fleet.ForwardArgs(argv, "")), p.Claim)
	if !slices.Contains(args, "-r") && !slices.Contains(args, "--repo") {
		args = append([]string{"--repo", repo}, args...)
	}
	return m.Run(args...)
}

// withClaim puts --claim id in front of args (before a "--"), when there is
// a claim.
func withClaim(args []string, id string) []string {
	if id == "" {
		return args
	}
	return append([]string{"--claim", id}, args...)
}

// place picks the machine for new work in repo (fleet.Place).
func (a *app) place(on, repo string, repoCfg config.Config) (fleet.Placement, error) {
	return fleet.Place(a.cfg, a.placeOpts(a.cfg, on, repo, repoCfg))
}

// placeOpts is for fleet.Place with global as the fleet's config (machines,
// pools): the watch service's own a.cfg is the one it started with.
func (a *app) placeOpts(global config.Config, on, repo string, repoCfg config.Config) fleet.PlaceOpts {
	return fleet.PlaceOpts{
		Spec: on, Repo: repo, RepoCfg: repoCfg, Now: a.o.now, Look: a.o.dryRun, Claimed: a.o.claim != "", Stay: a.hereOnly, Version: version,
		LocalInfo: func() *fleet.NodeInfo { return fleet.LocalInfo(global, a.h, version) },
		TakeLocal: a.takeRoom,
	}
}

// placeStart is place for the start of task in a.r. Work that has a worktree
// here already is opened again, also when this machine is busy.
func (a *app) placeStart(task *Task) (fleet.Placement, error) {
	opts := a.placeOpts(a.cfg, a.o.on, a.r.Name, a.cfg)
	opts.Here = func() (open, running bool) {
		wt := a.openHere(task)
		if wt == nil {
			return false, false
		}
		return true, a.hasAgent(wt.Path)
	}
	return fleet.Place(a.cfg, opts)
}

// openHere is the worktree on this machine that a start of task opens again,
// or nil. It may ask GitHub for the title, which the branch is named after;
// task keeps it. It can be the primary checkout: launch says no to that, and
// better now than from the queue.
func (a *app) openHere(task *Task) *git.Worktree {
	if a.o.branch == "" && !task.reopenBranch() {
		return nil // always a new worktree
	}

	task.lookupTitle(a.r.Primary)
	wt := a.r.FindWorktree(a.branchFor(*task, time.Now()))
	if wt == nil || !config.DirExists(wt.Path) {
		return nil
	}
	return wt
}

// hasAgent tells whether an agent is in the worktree at path, as reuse sees
// it: a reviewer is none.
func (a *app) hasAgent(path string) bool {
	wss, err := a.h.Workspaces()
	if err != nil {
		return false
	}

	return slices.ContainsFunc(wss, func(w mux.Workspace) bool {
		return w.Worktree != nil && config.SamePath(w.Worktree.CheckoutPath, path) &&
			a.authorAgent(&target{ws: w.WorkspaceID}, "") != nil
	})
}

// sendAttachments hands the --attach files to m, which keeps them until the
// work starts there, and points args at its copies. Files that cannot go
// are left out with a warning, as a file that is not there is
// (phone.AttachFiles): the work still starts.
func (a *app) sendAttachments(m fleet.Machine, args []string) []string {
	if len(a.o.attach) == 0 || a.o.dryRun {
		return args
	}
	var files []fleet.AttachFile
	size := 0
	for _, f := range a.o.attach {
		data, err := os.ReadFile(f)
		if err != nil {
			fmt.Fprintf(os.Stderr, "! could not attach %s: %v\n", f, err)
			continue
		}
		// What fits in one request, base64 and all.
		if size += len(data); size > maxAttachSend {
			fmt.Fprintf(os.Stderr, "! could not attach %s: the files are over %d MB together\n", f, maxAttachSend>>20)
			continue
		}
		files = append(files, fleet.AttachFile{Name: filepath.Base(f), Data: data})
	}
	args = withoutAttach(args)
	if len(files) == 0 {
		return args
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	paths, err := fleet.SendAttachments(ctx, m, files)
	if err != nil {
		fmt.Fprintf(os.Stderr, "! the attached files did not reach %s, so the agent starts without them: %v\n", m.Name, err)
		return args
	}
	var attach []string
	for _, p := range paths {
		attach = append(attach, "--attach", p)
	}
	return append(attach, args...)
}

const maxAttachSend = 40 << 20

// withoutAttach is args without its --attach options (before a "--").
func withoutAttach(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			return append(out, args[i:]...)
		case a == "--attach":
			i++
		case strings.HasPrefix(a, "--attach="):
		default:
			out = append(out, a)
		}
	}
	return out
}

// startElsewhere starts work in a repo this machine does not have.
func (a *app) startElsewhere(argv []string, repo string) (err error) {
	cfg, err := config.Load(&git.Repo{Name: repo})
	if err != nil {
		return err
	}
	if err := a.o.applyTo(&cfg); err != nil {
		return err
	}
	p, err := a.place(a.o.on, repo, cfg)
	if nr := (*fleet.NoRoomError)(nil); errors.As(err, &nr) && !a.o.dryRun {
		return a.enqueue(argv, repo, "", nr)
	}
	if err != nil {
		return err
	}
	m := p.Machine
	defer func() {
		if err != nil {
			fleet.ReleaseClaim(m, p.Claim)
		}
	}()
	if m.Local {
		return fmt.Errorf("no repo called %q here (looked in %s)", repo, strings.Join(cfg.ReposDirs, ", "))
	}
	a.sendResolved(m)
	args := withClaim(a.sendAttachments(m, fleet.ForwardArgs(argv, "")), p.Claim)
	if !slices.Contains(args, "-r") && !slices.Contains(args, "--repo") {
		args = append([]string{"--repo", repo}, args...) // it may come from the plugin
	}
	return m.Run(args...)
}

// cloneOn clones r on m, at the same place under home as here. A machine a
// pool made is there for the work, so it gets the repo without a question.
func (a *app) cloneOn(m fleet.Machine, r *git.Repo) error {
	origin, err := git.Run(r.Primary, "remote", "get-url", "origin")
	if err != nil {
		return fmt.Errorf("%s does not have %s, and it has no origin to clone from", m.Name, r.Name)
	}
	rel := fleet.CloneTarget(r.Primary)
	if m.Pool != "" {
		fmt.Fprintf(os.Stderr, "Cloning %s on %s (pool %s)\n", r.Name, m.Name, m.Pool)
		return m.Run("node", "clone", origin, rel)
	}
	if !interactive() {
		return fmt.Errorf("%s does not have %s. Clone it with: hagos machine add %s", m.Name, r.Name, m.Name)
	}
	if !config.Confirm(fmt.Sprintf("%s is not on %s. Clone it to ~/%s?", r.Name, m.Name, rel)) {
		return errors.New("not started")
	}
	return m.Run("node", "clone", origin, rel)
}
