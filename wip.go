package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/fleet"
	"github.com/hanse/agentctl/internal/git"
)

// Work outlives the machine (step 4 of docs/fleet-scale-plan.md). A
// machine that joined a hub with --forget may be deleted any time, so its
// watch pushes each worktree to refs/agentctl/wip/<machine>/<branch> on
// origin every few minutes: the commits, and on top of them the work that
// is not committed and the task. agentctl resume on the hub starts the
// work again from there, on any machine. The ref goes when the worktree is
// destroyed, or when the work was resumed.

// wipTick is how often such a machine pushes its work.
const wipTick = 5 * time.Minute

// wipExtra are the files of agentctl's own that go along: what the work was
// started with. Not .agentctl/context, which may hold private messages.
func wipExtra(dir string) []string {
	extra := []string{taskFile, taskJSONFile}
	prompts, _ := filepath.Glob(filepath.Join(dir, ".agentctl", "prompt-*.md"))
	for _, p := range prompts {
		extra = append(extra, filepath.Join(".agentctl", filepath.Base(p)))
	}
	return extra
}

// wipNever never goes to origin: private messages a task came with.
var wipNever = []string{contextFile}

// wipPushed is what was pushed last for a worktree.
type wipPushed struct {
	Ref     string `json:"ref"`
	Primary string `json:"primary"`
	Tree    string `json:"tree"`
	Head    string `json:"head"`
}

func wipStatePath() string { return filepath.Join(config.StateDir(), "fleet", "wip.json") }

func loadWipState() map[string]wipPushed {
	st := map[string]wipPushed{}
	if data, err := os.ReadFile(wipStatePath()); err == nil {
		_ = json.Unmarshal(data, &st)
	}
	return st
}

func saveWipState(st map[string]wipPushed) {
	data, _ := json.MarshalIndent(st, "", "  ")
	if err := os.MkdirAll(filepath.Dir(wipStatePath()), 0o700); err == nil {
		_ = config.WriteFileAtomic(wipStatePath(), append(data, '\n'), 0o600)
	}
}

// wipWanted tells whether this machine joined a hub that forgets it when
// it is away: then it may be deleted any time.
func wipWanted() bool {
	return slices.ContainsFunc(fleet.LoadHubs(), func(h fleet.Hub) bool { return h.Addr != "" && h.Forget > 0 })
}

// pushWipAll pushes the work of every worktree agentctl made here that
// changed since it was pushed last (or all, with force). It removes the
// refs of worktrees that are gone. It gives how many it pushed, and what
// failed.
func pushWipAll(force bool) (pushed int, failed []string) {
	cfg, err := config.Load(&git.Repo{})
	if err != nil {
		return 0, []string{err.Error()}
	}
	list, _ := localWorktrees(cfg)
	st := loadWipState()
	live := map[string]bool{}
	machine := fleet.LocalName()
	for _, wt := range list {
		if wt.Branch == "" {
			continue
		}
		live[wt.Path] = true
		// What goes there is more than the code (the task, prompts,
		// files not committed), and anyone can fetch it from a public
		// repo: no wip there.
		if public, err := isPublic(wt.Primary); err != nil || public {
			if err == nil {
				err = errors.New("its repo is public, so its work is not pushed")
			}
			failed = append(failed, wt.Name+": "+err.Error())
			continue
		}
		w, err := git.WipCommit(wt.Path, "agentctl wip: "+wt.Branch+" on "+machine, wipExtra(wt.Path), wipNever)
		if err != nil {
			failed = append(failed, wt.Name+": "+err.Error())
			continue
		}
		prev := st[wt.Path]
		if !force && prev.Tree == w.Tree && prev.Head == w.Head {
			continue
		}
		ref := git.WipRef(machine, wt.Branch)
		if err := git.PushWip(wt.Path, w.Commit, ref); err != nil {
			failed = append(failed, wt.Name+": "+err.Error())
			continue
		}
		st[wt.Path] = wipPushed{Ref: ref, Primary: wt.Primary, Tree: w.Tree, Head: w.Head}
		pushed++
	}
	for p, w := range st {
		if !live[p] && !config.DirExists(p) {
			if err := git.DeleteWip(w.Primary, w.Ref); err == nil {
				delete(st, p)
			}
		}
	}
	saveWipState(st)
	return pushed, failed
}

// publicRepos keeps, per GitHub repo, whether it is public, for a day.
var publicRepos = struct {
	sync.Mutex
	m map[string]publicAt
}{m: map[string]publicAt{}}

type publicAt struct {
	public bool
	at     time.Time
	err    error // gh could not tell
}

// isPublic tells whether the repo at primary is a public GitHub repo. One
// not on GitHub is not.
var isPublic = func(primary string) (bool, error) {
	remote, err := git.Run(primary, "remote", "get-url", "origin")
	if err != nil {
		return false, err
	}
	slug := git.GitHubSlug(remote)
	if slug == "" {
		return false, nil
	}
	publicRepos.Lock()
	c, ok := publicRepos.m[slug]
	publicRepos.Unlock()
	switch {
	case ok && c.err != nil && time.Since(c.at) < 5*time.Minute:
		return false, c.err // asked a moment ago: once per repo, not per worktree
	case ok && c.err == nil && time.Since(c.at) < 24*time.Hour:
		return c.public, nil
	}
	// A short timeout: gh may hang (network, a login prompt), and the
	// push matters most at node leave.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "api", "repos/"+slug, "-q", ".private").Output()
	c = publicAt{public: strings.TrimSpace(string(out)) == "false", at: time.Now()}
	if err != nil {
		c.err = fmt.Errorf("cannot tell if %s is public, so its work is not pushed (gh: %v)", slug, err)
	}
	publicRepos.Lock()
	publicRepos.m[slug] = c
	publicRepos.Unlock()
	return c.public, c.err
}

// wipWatch is the watch's part: it says what failed only when that
// changes.
type wipWatch struct{ last string }

func (w *wipWatch) tick() {
	if !wipWanted() {
		return
	}
	_, failed := pushWipAll(false)
	msg := strings.Join(failed, "; ")
	if msg != "" && msg != w.last {
		fmt.Printf("%s  ! work not pushed to origin: %s\n", time.Now().Format("15:04:05"), msg)
	}
	w.last = msg
}

// dropWip removes the wip ref of the worktree at path, once it is
// destroyed.
func dropWip(path string) {
	st := loadWipState()
	w, ok := st[path]
	if !ok {
		return
	}
	if err := git.DeleteWip(w.Primary, w.Ref); err != nil {
		fmt.Fprintf(os.Stderr, "warning: its work is still on origin at %s: %v\n", w.Ref, err)
		return
	}
	delete(st, path)
	saveWipState(st)
}

// wipBranch makes branch in the repo at primary from the commits of the
// wip ref, and gives the wip commit, whose work goes on top.
func wipBranch(primary, branch, ref string) (string, error) {
	commit, _, err := git.FetchWip(primary, ref)
	if err != nil {
		return "", fmt.Errorf("the work at %s: %w", ref, err)
	}
	base, err := git.Run(primary, "rev-parse", commit+"^")
	if err != nil {
		return "", err
	}
	if cur, err := git.Run(primary, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		if cur != base {
			return "", fmt.Errorf("branch %s is here already, at other commits than the work at %s: remove it (git branch -D %s) or resume on another machine", branch, ref, branch)
		}
		return commit, nil
	}
	if _, err := git.Run(primary, "branch", branch, base); err != nil {
		return "", err
	}
	return commit, nil
}

// resumeNote goes before the task of work that agentctl resume started.
func (a *app) resumeNote() string {
	if a.o.wip == "" {
		return ""
	}
	machine, _, _ := git.SplitWipRef(a.o.wip)
	return fmt.Sprintf("This work was started on %s, which is gone. Its commits are on this branch, and the work it had not committed is here, not committed (git status, git log). What it was started with is in .agentctl/. Look at all of that first, then go on with the task.\n\n", machine)
}

const resumeUsage = `usage:
  agentctl resume                  work on origin from machines that may be gone
  agentctl resume <name>[@machine] [--on M] [-H harness] [--force]
                                   start that work again, here or on another machine`

// resume lists the work on origin that machines pushed, or starts one again.
func (a *app) resume(argv []string) error {
	r := a.r
	if a.o.repo != "" {
		var err error
		if r, err = pickRepo(a.cfg, a.o.repo, Task{}); err != nil {
			return err
		}
	}
	if r == nil {
		return errors.New("run it in the repo of the work, or give --repo")
	}
	args := a.o.args[1:]
	if len(args) > 1 {
		return errors.New(resumeUsage)
	}
	list, err := git.ListWip(r.Primary)
	if err != nil {
		return err
	}
	inFleet := map[string]bool{}
	for _, m := range fleet.Machines(a.cfg) {
		inFleet[m.Name] = true
	}
	if len(args) == 0 {
		if len(list) == 0 {
			fmt.Printf("No work on origin for %s from machines that may be gone.\n", r.Name)
			return nil
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tMACHINE\tBRANCH\tMACHINE IS")
		for _, w := range list {
			state := "gone"
			if inFleet[w.Machine] {
				state = "in the fleet"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", path.Base(w.Branch), w.Machine, w.Branch, state)
		}
		_ = tw.Flush()
		fmt.Println("\nStart one again with: agentctl resume <name> (--on a machine)")
		return nil
	}
	name, machine, _ := strings.Cut(args[0], "@")
	var found []git.WipOnOrigin
	for _, w := range list {
		if (w.Branch == name || path.Base(w.Branch) == name) && (machine == "" || w.Machine == machine) {
			found = append(found, w)
		}
	}
	switch {
	case len(found) == 0:
		return fmt.Errorf("no work called %s on origin (agentctl resume lists it)", args[0])
	case len(found) > 1:
		var names []string
		for _, w := range found {
			names = append(names, path.Base(w.Branch)+"@"+w.Machine)
		}
		return fmt.Errorf("%s is on origin from %d machines; say which: %s", name, len(found), strings.Join(names, ", "))
	}
	w := found[0]
	if inFleet[w.Machine] && !a.o.force {
		return fmt.Errorf("%s is still in the fleet, and the work is there: agentctl go %s@%s. If the machine is gone, remove it first (agentctl machine remove %s), or pass --force",
			w.Machine, path.Base(w.Branch), w.Machine, w.Machine)
	}
	commit, when, err := git.FetchWip(r.Primary, w.Ref)
	if err != nil {
		return err
	}
	fmt.Printf("The work on %s from %s, pushed %s\n", w.Branch, w.Machine, when.Local().Format("2006-01-02 15:04"))
	start := append([]string{"-b", w.Branch, "--wip", w.Ref}, resumeFlags(argv, args[0])...)
	start = append(start, wipTaskArgs(r.Primary, commit)...)
	// The start deletes the old ref once the agent runs: a start that is
	// queued, only shown (-n) or fails keeps it.
	return run(start)
}

// resumeFlags are the flags given to resume, for the start: argv without
// the command and the name.
func resumeFlags(argv []string, name string) []string {
	var out []string
	cmd, named := false, false
	for _, s := range argv {
		switch {
		case !cmd && s == "resume":
			cmd = true
		case cmd && !named && s == name:
			named = true
		case s == "--force":
			// for resume: the start must not take over a worktree
		default:
			out = append(out, s)
		}
	}
	return out
}

// wipTaskArgs are the arguments that start the task the work at commit
// was started with: an issue as an issue, a prompt as its text. None for
// work without a task.
func wipTaskArgs(primary, commit string) []string {
	data, err := git.Run(primary, "show", commit+":"+taskJSONFile)
	if err != nil {
		return nil
	}
	var t fleet.EventTask
	if json.Unmarshal([]byte(data), &t) != nil {
		return nil
	}
	// Values in the = form, and the task after --: anyone who can push to
	// origin can write task.json, and text that starts with - must stay
	// text, not become an option.
	var args []string
	for _, k := range config.SortedKeys(t.Labels) {
		args = append(args, "--label="+k+"="+t.Labels[k])
	}
	switch t.Kind {
	case "linear", "sentry", "github":
		return append(args, "--"+t.Kind+"="+t.ID)
	case "issue":
		return append(args, "--", t.ID)
	case "link", "plugin":
		return append(args, "--", config.FirstNonEmpty(t.Link, t.ID))
	case "prompt", "":
		if t.Text != "" {
			return append(args, "--", t.Text)
		}
	}
	return args
}
