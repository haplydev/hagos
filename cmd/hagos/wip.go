package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/loop"
)

// Work outlives the machine (step 4 of docs/fleet-scale-plan.md). A
// machine that joined a hub with --forget may be deleted any time, so its
// watch pushes each worktree to refs/hagos/wip/<machine>/<branch> on
// origin every few minutes: the commits, and on top of them the work that
// is not committed and the task. hagos resume on the hub starts the
// work again from there, on any machine. The ref goes when the worktree is
// destroyed, or when the work was resumed.

// wipTick is how often such a machine pushes its work.
const wipTick = 5 * time.Minute

// wipExtra are the files of Hagos' own that go along: what the work was
// started with, and what a loop run claimed. Not .hagos/context, which may hold
// private messages, nor a reviewer's prompt, which has what you wrote to the agent.
func wipExtra(dir string) []string {
	extra := []string{taskFile, taskJSONFile, loop.ClaimFile}
	prompts, _ := filepath.Glob(filepath.Join(dir, ".hagos", "prompt-*.md"))
	for _, p := range prompts {
		if strings.HasPrefix(filepath.Base(p), reviewerPromptPrefix(dir)) {
			continue
		}
		extra = append(extra, filepath.Join(".hagos", filepath.Base(p)))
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

// pushWipAll pushes the work of every worktree Hagos made here that
// changed since it was pushed last (or all, with force). It removes the
// refs of worktrees that are gone. It gives how many it pushed, and what
// failed or was not pushed, and why.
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
		w, ok, err := pushWip(wt, st[wt.Path], machine, force)
		if err != nil {
			failed = append(failed, wt.Name+": "+err.Error())
			continue
		}
		if ok {
			st[wt.Path] = w
			pushed++
		}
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

// pushWip pushes the work of the worktree wt when it changed since prev
// (or always, with force), and tells whether it did. Before it makes the
// commit, it checks that the repo lets unattended work push, and that
// each place origin pushes to is private.
func pushWip(wt fleet.RemoteWorktree, prev wipPushed, machine string, force bool) (wipPushed, bool, error) {
	if err := wipAllowed(wt.Path); err != nil {
		return prev, false, err
	}
	if err := wipDestination(wt.Path); err != nil {
		return prev, false, err
	}
	w, err := git.WipCommit(wt.Path, "hagos wip: "+wt.Branch+" on "+machine, wipExtra(wt.Path), wipNever)
	if err != nil {
		return prev, false, err
	}
	if !force && prev.Tree == w.Tree && prev.Head == w.Head {
		return prev, false, nil
	}
	ref := git.WipRef(machine, wt.Branch)
	if err := git.PushWip(wt.Path, w.Commit, ref); err != nil {
		return prev, false, err
	}
	return wipPushed{Ref: ref, Primary: wt.Primary, Tree: w.Tree, Head: w.Head}, true, nil
}

// wipAllowed tells whether the repo's autonomy lets the watch push the
// work of the worktree at dir. A push needs draft, as for any unattended
// push. A config that does not load allows nothing.
func wipAllowed(dir string) error {
	r, err := git.Find(dir)
	if err != nil {
		return err
	}
	cfg, err := config.Load(r)
	if err != nil {
		return fmt.Errorf("its config does not load, so its work is not pushed: %w", err)
	}
	if !cfg.Allows(config.AutonomyDraft) {
		return fmt.Errorf("autonomy = %s, so its work stays on this machine", cfg.AutonomyLevel())
	}
	return nil
}

// wipDestination tells whether the work of the worktree at dir may go to
// origin. Each URL git push sends to (the pushurls, not the URL fetch
// reads, after insteadOf and pushInsteadOf) must be a private GitHub
// repo: what goes there is more than the code (the task, prompts, files
// not committed). Other hosts, and repos GitHub does not say are
// private, get nothing, since Hagos cannot tell who reads them.
func wipDestination(dir string) error {
	urls, err := git.PushURLs(dir, "origin")
	if err != nil {
		return fmt.Errorf("cannot tell where origin pushes to, so its work is not pushed: %w", err)
	}
	for _, u := range urls {
		u = withoutUser(u)
		slug := git.GitHubSlug(u)
		if slug == "" {
			return fmt.Errorf("origin pushes to %s, which is not a GitHub repo, so Hagos cannot tell whether it is private and does not push its work", u)
		}
		vis, err := visibility(slug)
		switch {
		case err != nil:
			return fmt.Errorf("cannot tell whether %s is private, so its work is not pushed: %w", slug, err)
		case vis != "private":
			return fmt.Errorf("%s is %s, not private, so its work is not pushed", slug, vis)
		}
	}
	return nil
}

// withoutUser is the URL u without user and password: a token there must
// not end up in the watch log.
func withoutUser(u string) string {
	if p, err := url.Parse(u); err == nil && p.Scheme != "" && p.User != nil {
		p.User = nil
		return p.String()
	}
	return u
}

// visibilityTTL is how long an answer from GitHub is used: less than
// wipTick, so each round asks again (a repo made public gets no more
// work), but once per repo, not once per worktree.
const visibilityTTL = wipTick - time.Minute

// visibilities keeps what GitHub said about each repo.
var visibilities = struct {
	sync.Mutex
	m map[string]visibilityAt
}{m: map[string]visibilityAt{}}

type visibilityAt struct {
	vis string
	err error // gh could not tell
	at  time.Time
}

// visibility is what GitHub says the repo slug is: private, public or
// internal (seen by all of the enterprise).
func visibility(slug string) (string, error) {
	visibilities.Lock()
	c, ok := visibilities.m[slug]
	visibilities.Unlock()
	if ok && time.Since(c.at) < visibilityTTL {
		return c.vis, c.err
	}
	vis, err := askVisibility(slug)
	if err == nil && !slices.Contains([]string{"private", "public", "internal"}, vis) {
		err = fmt.Errorf("GitHub gave %q as its visibility", vis)
	}
	c = visibilityAt{vis: vis, err: err, at: time.Now()}
	visibilities.Lock()
	visibilities.m[slug] = c
	visibilities.Unlock()
	return c.vis, c.err
}

// askVisibility asks GitHub for the visibility of the repo slug.
var askVisibility = func(slug string) (string, error) {
	// A short timeout: gh may hang (network, a login prompt), and the
	// push matters most at node leave.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "api", "repos/"+slug, "-q", ".visibility").Output()
	if err != nil {
		return "", fmt.Errorf("gh: %s", git.GHError(err))
	}
	return strings.TrimSpace(string(out)), nil
}

// wipWatch is the watch's part. It says why a worktree's work was not
// pushed once, not each round, and again when the reason changes.
type wipWatch struct{ said map[string]bool }

func (w *wipWatch) tick() {
	if !wipWanted() {
		return
	}
	_, failed := pushWipAll(false)
	w.report(failed)
}

// report prints the reasons in failed that it did not print last round.
func (w *wipWatch) report(failed []string) {
	now := map[string]bool{}
	for _, f := range failed {
		if !now[f] && !w.said[f] {
			fmt.Printf("%s  ! work not pushed to origin: %s\n", time.Now().Format("15:04:05"), f)
		}
		now[f] = true
	}
	w.said = now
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

// resumeNoteStart is how resumeNote starts (see splitTask).
const resumeNoteStart = "This work was started on %s, which is gone. Its commits are on this branch"

// resumeNote goes before the task of work that hagos resume started.
func (a *app) resumeNote() string {
	if a.o.wip == "" {
		return ""
	}
	machine, _, _ := git.SplitWipRef(a.o.wip)
	return fmt.Sprintf(resumeNoteStart+", and the work it had not committed is here, not committed (git status, git log). What it was started with is in .hagos/. Look at all of that first, then go on with the task.\n\n", machine)
}

const resumeUsage = `usage:
  hagos resume                  work on origin from machines that may be gone
  hagos resume <name>[@machine] [--on M] [-H harness] [--force]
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
		fmt.Println("\nStart one again with: hagos resume <name> (--on a machine)")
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
		return fmt.Errorf("no work called %s on origin (hagos resume lists it)", args[0])
	case len(found) > 1:
		var names []string
		for _, w := range found {
			names = append(names, path.Base(w.Branch)+"@"+w.Machine)
		}
		return fmt.Errorf("%s is on origin from %d machines; say which: %s", name, len(found), strings.Join(names, ", "))
	}
	w := found[0]
	if inFleet[w.Machine] && !a.o.force {
		return fmt.Errorf("%s is still in the fleet, and the work is there: hagos go %s@%s. If the machine is gone, remove it first (hagos machine remove %s), or pass --force",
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
			return append(args, "--work", "--", t.Text)
		}
	}
	return args
}
