package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/sent"
	"github.com/haplydev/hagos/internal/workstream"
)

// A workstream (#362) is one goal that needs work in more repos. You talk to
// one agent, the lead. It has a worktree of its own in a small git repo
// Hagos makes (config.LeadsRepo), plans the work, and starts a piece in each
// repo: a normal worktree, a child of the lead (parent.go), with the label
// workstream=<name>.
//
// The lead starts nothing before you said go to its plan, and only in the
// repos on the workstream's list. Both are checked here, not only asked for
// in its prompt. The other half of this, what a piece gets and how they are
// counted, is in workstreampiece.go.

const (
	workstreamLabel     = "workstream"      // on a piece: the workstream's name
	workstreamLeadLabel = "workstream_lead" // on the lead's own work
	// workstreamEnv is the workstream an agent leads, in its tab only.
	workstreamEnv = "HAGOS_WORKSTREAM"

	// workstreamFile is the lead's notes, in its folder: the goal, the
	// order, the decisions. An agent that starts there again reads it.
	workstreamFile = ".hagos/workstream.md"
)

const workstreamUsage = `usage: hagos workstream "goal" [--repos shop,deploy | --like name] [--from worktree] [--go]
       hagos workstream [list] | show [name] | go [name]
       hagos workstream add|rm <repo>... [--workstream name]
       hagos workstream adopt <worktree> [--workstream name]
       hagos workstream after <piece> <other>=merged|released|deployed... | --now [--workstream name]
       hagos workstream dev [name] [--pieces a,b] | dev [name] --stop
       hagos workstream pause|resume|end [name]
       hagos workstream forget <name>`

// workstreamTakes are the options each command takes, besides --session.
var workstreamTakes = map[string][]string{
	"start":  {"-b", "-H", "-m", "-e", "-f", "--attach", "--no-setup", "--now", "-c", "--repos", "--like", "--from", "--go", "-n", "--on"},
	"list":   {"-o", "--all"},
	"show":   {"-o", "--workstream"},
	"go":     {"--workstream", "--force"},
	"add":    {"--workstream"},
	"rm":     {"--workstream"},
	"adopt":  {"--workstream"},
	"after":  {"--workstream", "--now"},
	"dev":    {"--workstream", "--pieces", "--stop"},
	"pause":  {"--workstream"},
	"resume": {"--workstream"},
	"end":    {"--workstream", "--force"},
	"forget": {"--workstream"},
}

func isWorkstreamCmd(arg string) bool { return arg == "workstream" || arg == "ws" }

// checkWorkstreamFlags refuses the options only hagos workstream has on
// other commands.
func (o options) checkWorkstreamFlags() error {
	if len(o.args) > 0 && isWorkstreamCmd(o.args[0]) {
		return nil
	}
	if o.workstream != "" {
		return errors.New(`--workstream is for hagos workstream add, rm, adopt and the like. To put work in a workstream: hagos workstream adopt <worktree>`)
	}
	if o.goNow {
		return errors.New("--go is for hagos workstream")
	}
	if o.like != "" {
		return errors.New("--like is for a new workstream: hagos workstream \"goal\" --like name")
	}
	if o.pieces != "" || o.stop {
		return errors.New("--pieces and --stop are for hagos workstream dev")
	}
	if o.from != "" {
		return errors.New("--from is for a new workstream: hagos workstream \"goal\" --from worktree")
	}
	return nil
}

func (a *app) workstreamCmd(args []string) error {
	if len(args) == 0 {
		if a.o.from != "" {
			return fmt.Errorf("say what the goal of the whole is: hagos workstream \"goal\" --from %s", config.ShellQuote(a.o.from))
		}
		args = []string{"list"}
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "ls":
		sub = "list"
	case "remove":
		sub = "rm"
	}
	if _, ok := workstreamTakes[sub]; !ok || sub == "start" {
		// A goal is one text in quotes. A word alone is more likely a
		// command with a typo, and must not start an agent.
		if len(rest) > 0 || !strings.ContainsAny(strings.TrimSpace(sub), " \n\t") {
			return fmt.Errorf("%q is no workstream command, and a goal is one text in quotes\n%s", sub, workstreamUsage)
		}
		sub = "start"
	}
	if err := a.o.checkWorkstreamTakes(sub); err != nil {
		return err
	}
	if fleet.IsNode() {
		return errors.New("workstreams live on the hub: run hagos workstream there")
	}

	// Only the lead changes its workstream, and any agent may look.
	if me := parentName(); me != "" && sub != "list" && sub != "show" && sub != "start" && leadName() == "" {
		return fmt.Errorf("only you or the workstream's lead run hagos workstream %s, not the agent in %s", sub, me)
	}

	db, err := workstream.DB()
	if err != nil {
		return err
	}
	switch sub {
	case "start":
		return a.workstreamStart(db, strings.TrimSpace(args[0]))
	case "list":
		if len(rest) > 0 {
			return errors.New(workstreamUsage)
		}
		return a.workstreamList(db)
	case "add", "rm", "adopt":
		if len(rest) == 0 {
			return errors.New(workstreamUsage)
		}
		w, err := a.findWorkstream(db, "")
		if err != nil {
			return err
		}
		if w.Status() == workstream.Ended {
			return fmt.Errorf("%s has ended", w.Name)
		}
		switch sub {
		case "add":
			return a.workstreamAdd(db, w, rest)
		case "rm":
			return a.workstreamRemove(db, w, rest)
		}
		return a.workstreamAdopt(db, w, rest)
	}

	if sub == "after" {
		if len(rest) == 0 {
			return errors.New(workstreamUsage)
		}
		w, err := a.findWorkstream(db, "") // also one that ended: its pieces go on
		if err != nil {
			return err
		}
		return a.workstreamAfter(w, rest[0], rest[1:])
	}
	if len(rest) > 1 {
		return errors.New(workstreamUsage)
	}
	if sub == "forget" && len(rest) == 0 && a.o.workstream == "" {
		return errors.New("which one? hagos workstream forget <name> (hagos workstream list --all shows them)")
	}
	w, err := a.findWorkstream(db, strings.Join(rest, ""))
	if err != nil {
		return err
	}
	switch sub {
	case "show":
		return a.workstreamShow(w)
	case "go":
		return a.workstreamGo(db, w)
	case "dev":
		return a.workstreamDev(w)
	case "pause":
		return a.workstreamPause(db, w)
	case "resume":
		return a.workstreamResume(db, w)
	case "forget":
		return a.workstreamForget(db, w)
	}
	return a.workstreamEnd(db, w)
}

// checkWorkstreamTakes refuses options that would do nothing for sub.
func (o options) checkWorkstreamTakes(sub string) error {
	given := o.workFlags()
	add := func(on bool, flag string) {
		if on {
			given = append(given, flag)
		}
	}
	add(o.repo != "", "--repo")
	add(o.repos != "", "--repos")
	add(o.like != "", "--like")
	add(o.from != "", "--from")
	add(o.goNow, "--go")
	add(o.pieces != "", "--pieces")
	add(o.stop, "--stop")
	add(o.workstream != "", "--workstream")
	add(o.force, "--force")
	add(o.dryRun, "-n")
	add(o.all, "--all")
	add(o.output != "", "-o")

	for _, flag := range given {
		if slices.Contains(workstreamTakes[sub], flag) {
			continue
		}
		if sub == "start" {
			if flag == "--repo" {
				return errors.New("a workstream's lead has a folder of its own; name the repos of the work with --repos")
			}
			return fmt.Errorf("a new workstream does not take %s", flag)
		}
		return fmt.Errorf("hagos workstream %s does not take %s", sub, flag)
	}
	if o.on != "" && o.on != "local" {
		return errors.New("a workstream's lead runs on this machine; its pieces can run on others")
	}
	return nil
}

// leadName is the workstream the agent this runs in leads, or "": its tab
// only, as with parentName.
func leadName() string {
	if parentName() == "" {
		return ""
	}
	return config.Getenv(workstreamEnv)
}

// findWorkstream is the workstream called name (or --workstream), else the
// one whose folder or piece we are in, else the only one that runs.
func (a *app) findWorkstream(db *sql.DB, name string) (workstream.Workstream, error) {
	none := workstream.Workstream{}
	if name != "" && a.o.workstream != "" && name != a.o.workstream {
		return none, fmt.Errorf("which one, %s or %s?", name, a.o.workstream)
	}
	name = config.FirstNonEmpty(name, a.o.workstream)
	if lead := leadName(); lead != "" {
		if name != "" && name != lead && (len(a.o.args) < 2 || a.o.args[1] != "show") {
			return none, fmt.Errorf("this agent leads %s, not %s", lead, name)
		}
		name = config.FirstNonEmpty(name, lead)
	}
	if name == "" && a.r != nil && a.r.Checkout != a.r.Primary {
		if task := readTaskJSON(a.r.Checkout); task != nil {
			name = config.FirstNonEmpty(task.Labels[workstreamLeadLabel], task.Labels[workstreamLabel])
		}
	}
	if name != "" {
		return workstream.Get(db, name)
	}

	all, err := workstream.List(db, false)
	switch {
	case err != nil:
		return none, err
	case len(all) == 1:
		return all[0], nil
	case len(all) == 0:
		return none, errors.New(`no workstreams now (start one with: hagos workstream "goal" --repos a,b)`)
	}
	names := make([]string, len(all))
	for i, w := range all {
		names[i] = w.Name
	}
	return none, fmt.Errorf("more than one workstream: %s. Name one", strings.Join(names, ", "))
}

// workstreamRepos are the repos called names: ones on this machine, or by
// name ones only another machine has.
func (a *app) workstreamRepos(names []string) ([]workstream.Repo, error) {
	var out []workstream.Repo
	var unknown []string
	for _, name := range names {
		if name = strings.TrimSpace(name); name == "" {
			continue
		}
		t, err := fanoutRepo(a.cfg, name)
		if err != nil || config.IsLeadsRepo(t.Primary) {
			unknown = append(unknown, name)
			continue
		}
		out = append(out, streamRepo(t.Repo, t.Primary))
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("no repo called %s (hagos repos lists them)", strings.Join(unknown, ", "))
	}
	return out, nil
}

// streamRepo is the repo called name with its main checkout at path, "" when
// only another machine has it.
func streamRepo(name, path string) workstream.Repo {
	r := workstream.Repo{Name: name, Path: path}
	if path != "" {
		r.GitHub, r.Root = git.RepoSlug(path), git.RootCommit(path)
	}
	return r
}

// --- start ---

// workstreamStart makes a workstream and starts its lead. When a part of it
// fails, all of it goes again: the row, the folder, the branch, the agent.
func (a *app) workstreamStart(db *sql.DB, goal string) error {
	if me := parentName(); me != "" {
		switch {
		case leadName() != "":
			return fmt.Errorf("this agent leads %s already: put the work in its plan", leadName())
		case config.Getenv(parentEnv) != "":
			return fmt.Errorf("this agent was started by %s, and a child agent starts no agents of its own", config.Getenv(parentEnv))
		case adoptedBy() != "":
			return fmt.Errorf("this work is a piece of the workstream %s already", adoptedBy())
		case a.o.goNow:
			return errors.New("--go is for you to give, not an agent: start it without, and the lead asks for your go")
		}
	}
	level, err := a.pieceAutonomy()
	if err != nil {
		return err
	}
	if why := a.noLeadRoom(); why != "" && !a.o.now && !a.o.dryRun {
		return fmt.Errorf("%s. Start it anyway with --now", why)
	}
	if a.o.from != "" {
		if a.from, _, err = a.adoptable(db, a.o.from, ""); err != nil {
			return fmt.Errorf("--from: %w", err)
		}
		if parentName() != "" && !isOwnWork(a.from) {
			return fmt.Errorf("--from: an agent gives only its own work (%s). For other work, the user runs this", parentName())
		}
	}
	repos, dropped, err := a.startRepos(db, goal)
	if err != nil {
		return err
	}
	if a.from != nil { // also when you took its tick away: the work is there
		repos = append([]workstream.Repo{streamRepo(a.from.repo.Name, a.from.repo.Primary)}, repos...)
	}
	if a.o.goNow && len(repos) == 0 {
		return errGoWhere
	}

	r := &git.Repo{Checkout: config.LeadsRepo(), Primary: config.LeadsRepo(), Name: filepath.Base(config.LeadsRepo())}
	if !a.o.dryRun {
		if r, err = ensureLeadsRepo(); err != nil {
			return fmt.Errorf("the folder for leads: %w", err)
		}
	}
	cfg, err := a.o.startConfig(r)
	if err != nil {
		return err
	}
	if err := a.o.checkModel(cfg); err != nil {
		return err
	}
	if cfg.MaxChildren <= 0 {
		return errors.New("the lead could start no work: max_children = 0 (set it in config.toml, or give -c max_children=5)")
	}
	readable := []string{}
	for _, kr := range config.WorkRepos(a.cfg) {
		readable = append(readable, kr.Path)
	}
	if a.from != nil { // it may be outside repos_dirs
		readable = append(readable, a.from.repo.Primary, a.from.path)
	}
	cfg.Files = map[string]string{leadSettingsFile: leadSettings(readable)}

	w := workstream.Workstream{Goal: goal, Created: time.Now(), Autonomy: level, MaxPieces: cfg.MaxChildren, LeadArgs: a.o.leadArgs()}
	w.Read = w.Created.UnixNano()
	w.Drop(dropped...)
	w.Add(repos...)
	if a.o.goNow {
		w.Went = w.Created
	}
	earlier, err := earlierStreams(db, w, a.o.like)
	if err != nil {
		return err
	}

	b := &app{o: a.o, r: r, cfg: cfg, h: a.h}
	b.o.set = withoutKey(a.o.set, "autonomy") // it is for the pieces, not for the lead
	if err := b.nameWorkstream(db, &w); err != nil {
		return err
	}
	if a.o.dryRun {
		fmt.Printf("workstream %s\nfolder     %s\nagent      %s\nrepos      %s\npieces     at most %d open at once, autonomy %s\n", w.Name, config.Tilde(w.Lead), cfg.Kind(),
			config.OrDash(workstream.Names(w.Repos)), w.MaxPieces, config.FirstNonEmpty(w.Autonomy, "as each repo has it"))
		if a.from != nil {
			fmt.Printf("from       %s\n", a.from.pieceLabel())
		}
		if len(earlier) > 0 {
			fmt.Printf("reads      the plan and notes of %s\n", earlierNames(earlier))
		}
		return nil
	}

	b.o.branch = w.Name
	task := Task{
		Kind:   "prompt",
		Notes:  goal,
		Labels: map[string]string{workstreamLeadLabel: w.Name},
		Stream: leadStream(w),
	}
	task.Stream.Earlier = earlier
	if a.from != nil {
		task.Stream.From = a.from.pieceLabel() + ", in " + a.from.path
	}
	trustRepoForAgents(r.Primary) // Hagos made it, so there is nothing to ask you about
	if err := b.launch(task); err != nil {
		// Without the note about the worktree that is left: it goes too.
		if left := (*leftBehindError)(nil); errors.As(err, &left) {
			err = left.err
		}
		return errors.Join(err, b.undoWorkstream(db, w))
	}

	fmt.Printf("\nWorkstream %s: %s\n", w.Name, config.Truncate(oneLine(goal), 80))
	if len(w.Repos) > 0 {
		fmt.Printf("  repos      %s\n", workstream.Names(w.Repos))
	}
	if len(earlier) > 0 {
		fmt.Printf("  reads      the plan and notes of %s\n", earlierNames(earlier))
	}
	if a.o.goNow {
		fmt.Printf("The lead starts work without asking. hagos workstream show %s says how it goes.\n", w.Name)
	} else {
		fmt.Printf("The lead writes a plan first and starts nothing before you say go: to the lead, or with hagos workstream go %s\n", w.Name)
	}
	if a.from != nil {
		// Only now, so a lead that could not start leaves the work as it
		// was. The lead has it in its prompt.
		if _, err := a.adopt(db, w, a.from.path); err != nil {
			retry := "Try again"
			if parentName() != "" {
				retry = "Ask the user to run" // an agent may not adopt
			}
			return fmt.Errorf("the lead of %s runs, but %s is not in it yet: %w\n%s: hagos workstream adopt %s --workstream %s", w.Name, a.from.pieceLabel(), err, retry, config.ShellQuote(a.from.path), w.Name)
		}
	}
	if !watchServiceRunning() {
		fmt.Fprintln(os.Stderr, "warning: the watch service is not running, so nothing tells the lead when a piece is done (hagos watch --install)")
	}
	return nil
}

// noLeadRoom says why this machine takes no new lead now, or "".
func (a *app) noLeadRoom() string {
	c := fleet.Candidate{Machine: fleet.LocalMachine(a.cfg), Info: fleet.LocalInfo(a.cfg, a.h, version)}
	if c.NoRoom() == "" {
		return ""
	}
	return fmt.Sprintf("this machine is %s, and the lead must run here (%s)", c.NoRoom(), c.Describe())
}

// pieceAutonomy is the most the pieces may do: -c autonomy, and no more than
// the agent that starts the workstream may. "" leaves it to each repo.
func (a *app) pieceAutonomy() (string, error) {
	own, _ := a.o.set["autonomy"].(string)
	level := ""
	if parentName() != "" {
		level = config.Getenv(autonomyEnv)
	}
	if own != "" && level != "" && config.AutonomyRank(own) > config.AutonomyRank(level) {
		return "", fmt.Errorf("-c autonomy=%s: a workstream gets no more autonomy than the agent that starts it (%s)", own, level)
	}
	return config.FirstNonEmpty(own, level), nil
}

func withoutKey(set map[string]any, key string) map[string]any {
	out := map[string]any{}
	for k, v := range set {
		if k != key {
			out[k] = v
		}
	}
	return out
}

// nameWorkstream gives w a name nobody has and saves it: -b, or the goal's
// first words. A dry run only looks.
func (a *app) nameWorkstream(db *sql.DB, w *workstream.Workstream) error {
	root := a.cfg.WorktreeRoot(a.r)
	base := config.Slugify(config.FirstNonEmpty(a.o.branch, Task{Kind: "prompt", Notes: w.Goal}.Branch(w.Created)), 40)
	if base == "" {
		return fmt.Errorf("%q gives no name for a folder; give one with letters or digits", a.o.branch)
	}
	for n := 1; n < 100; n++ {
		w.Name = base
		if n > 1 {
			w.Name = fmt.Sprintf("%s-%d", base, n)
		}
		w.Lead = filepath.Join(root, w.Name)
		_, err := workstream.Get(db, w.Name)
		taken := err == nil
		if err != nil && !errors.Is(err, workstream.ErrNotFound) {
			return err
		}
		// A worktree of another repo with the name would make "hagos go
		// name" ask which, so that name is taken too.
		if !taken {
			branch := a.cfg.BranchPrefix + w.Name
			taken = a.freeBranch(branch, root, true) != branch
		}
		if !taken {
			if a.o.dryRun {
				return nil
			}
			if err = workstream.Create(db, *w); err == nil || !errors.Is(err, workstream.ErrExists) {
				return err
			}
		}
		if a.o.branch != "" {
			return fmt.Errorf("the name %s is taken; give another with -b", w.Name)
		}
	}
	return fmt.Errorf("found no free name like %s; give one with -b", base)
}

// undoWorkstream takes away what a start that failed made. The error says
// what is still there.
func (a *app) undoWorkstream(db *sql.DB, w workstream.Workstream) error {
	if config.DirExists(w.Lead) {
		t, err := a.resolve(w.Lead)
		if err == nil {
			if t.ws != "" {
				err = a.h.WorkspaceClose(t.ws)
			}
			err = errors.Join(err, a.removeFiles(t, false))
		}
		if err != nil {
			// The row stays, so the folder is not forgotten.
			return fmt.Errorf("its folder %s is still there (%w); remove it with: hagos workstream end %s", config.Tilde(w.Lead), err, w.Name)
		}
	}
	return workstream.Forget(db, w.Name)
}

// leadsConfig is hagos.toml of the leads' repo: what a lead has no use for.
// It has no code, so there is nothing to ship, review or install. Its plan
// is part of its own prompt, so plan_gate would ask twice.
const leadsConfig = `# Made by Hagos: the leads of your workstreams work here (hagos workstream).
autonomy = "local"
auto_ship = false
auto_review = false
self_review = false
pull_on_merge = false
mise = false
`

// ensureLeadsRepo makes the git repo the leads are worktrees of, the first
// time. It is made beside its place and moved there, so a repo that is there
// is whole.
func ensureLeadsRepo() (*git.Repo, error) {
	dir := config.LeadsRepo()
	if config.DirExists(filepath.Join(dir, ".git")) {
		return git.Find(dir)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".workstreams-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	if err := os.WriteFile(filepath.Join(tmp, "hagos.toml"), []byte(leadsConfig), 0o644); err != nil {
		return nil, err
	}
	for _, args := range [][]string{
		{"init", "--quiet", "--initial-branch=main"},
		{"add", "hagos.toml"},
		// Hagos makes the commit, and git may not know the user, or sign
		// each commit with a key that asks for a touch.
		{"-c", "user.name=Hagos", "-c", "user.email=hagos@localhost", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null",
			"commit", "--quiet", "-m", "A place for the leads of workstreams"},
	} {
		if _, err := git.RunCtx(tmp, args...); err != nil {
			return nil, err
		}
	}
	if err := os.Rename(tmp, dir); err != nil && !config.DirExists(filepath.Join(dir, ".git")) {
		return nil, err // not when another start made it just now
	}
	return git.Find(dir)
}

// leadSettingsFile is where Claude Code reads a folder's own settings.
const leadSettingsFile = ".claude/settings.local.json"

// leadSettings let Claude Code read the folders of your repos from the lead's
// folder without a question for each file. Reading only: it changes nothing there.
// Files that mostly hold secrets stay closed. That is no wall: a search over
// a whole folder (grep -r) still finds what is in them.
func leadSettings(folders []string) string {
	allow := []string{}
	for _, dir := range folders {
		rule := "Read(/" + filepath.ToSlash(dir) + "/**)" // "//" is the root of the disk
		if !slices.Contains(allow, rule) {
			allow = append(allow, rule)
		}
	}
	deny := []string{}
	for _, name := range []string{".env", ".env.*", "*.pem", "*.key", "*.p8"} {
		deny = append(deny, "Read(//**/"+name+")")
	}
	data, _ := json.MarshalIndent(map[string]any{"permissions": map[string]any{"allow": allow, "deny": deny}}, "", "  ")
	return string(data) + "\n"
}

// --- the plan, and your go ---

// planReposLine is the line of the plan that names its repos: "repos: shop,
// ui", also with markdown around it.
var planReposLine = regexp.MustCompile(`(?im)^[ \t*_>#-]*repos[ \t*_]*:[ \t*_]*(\S.*)$`)

// planRepos are the repos of the last such line, and whether there is one.
func planRepos(text string) ([]string, bool) {
	all := planReposLine.FindAllStringSubmatch(text, -1)
	if len(all) == 0 {
		return nil, false
	}
	var names []string
	for name := range strings.SplitSeq(all[len(all)-1][1], ",") {
		if name = strings.Trim(name, " \t\r`*_."); name != "" {
			names = append(names, name)
		}
	}
	return names, true
}

// workstreamGo is hagos workstream go: your yes to the plan.
func (a *app) workstreamGo(db *sql.DB, w workstream.Workstream) error {
	done, err := a.sayGo(db, w, time.Time{})
	if err != nil {
		return err
	}
	w = done.w
	if len(done.added) > 0 {
		a.reposAdded(w, done.added)
	}
	if done.again {
		fmt.Printf("%s has your go already. Repos: %s\n", w.Name, workstream.Names(w.Repos))
		return nil
	}
	fmt.Printf("%s may start work in: %s\n", w.Name, workstream.Names(w.Repos))
	a.tellLead(w, leadGoNote)
	return nil
}

// leadGoNote tells the lead of a go it did not run itself.
const leadGoNote = "The user said go to the plan, with hagos workstream go, so you need not run it. Start the first pieces."

// goDone is what a go did.
type goDone struct {
	w     workstream.Workstream // as it is now
	added []workstream.Repo     // the plan's repos that were not on the list
	again bool                  // it had your go already
}

// sayGo is your yes to the plan. The lead runs it when you told it so, and
// Hagos checks that you wrote to the lead after the plan. seen, when it is
// not zero, is when the plan you looked at was written: a newer one needs a
// new look.
func (a *app) sayGo(db *sql.DB, w workstream.Workstream, seen time.Time) (goDone, error) {
	none := goDone{}
	switch w.Status() {
	case workstream.Ended:
		return none, fmt.Errorf("%s has ended", w.Name)
	case workstream.Paused:
		return none, fmt.Errorf("%s is paused; hagos workstream resume %s goes on", w.Name, w.Name)
	}

	plan := readPlan(w.Lead)
	if !seen.IsZero() && (plan == nil || !plan.At.Equal(seen)) {
		return none, errors.New("the lead changed the plan just now. Read it again before you say go")
	}
	var repos []workstream.Repo
	switch {
	case plan != nil:
		// Only the first go needs your word. After it the lead may add repos
		// (hagos workstream add), and it also runs this when you said go in
		// a terminal.
		if w.Status() == workstream.Planning {
			if err := a.leadWasTold(w, plan.At, "the plan"); err != nil {
				return none, err
			}
		}
		names, ok := planRepos(plan.Text)
		if !ok && len(w.Repos) == 0 {
			return none, fmt.Errorf("the plan does not say which repos it needs: it must have a line like \"repos: shop, ui\" (%s)", planFile)
		}
		// One that is on the list needs no lookup, and may be outside
		// repos_dirs, where that does not find it (adopt, --from).
		names = slices.DeleteFunc(names, func(name string) bool {
			return slices.ContainsFunc(w.Repos, func(r workstream.Repo) bool { return r.Called(name) })
		})
		var err error
		if repos, err = a.workstreamRepos(names); err != nil {
			return none, fmt.Errorf("the plan's repos: %w", err)
		}
	case w.Status() == workstream.Active: // --go at the start, and no plan yet
	case leadName() != "" || !a.o.force:
		return none, fmt.Errorf("%s has no plan yet (%s). To let the lead start work without one: hagos workstream go %s --force", w.Name, planFile, w.Name)
	case len(w.Repos) == 0:
		return none, fmt.Errorf("%s has no repos yet: hagos workstream add <repo> --workstream %s", w.Name, w.Name)
	}

	was := w.Status()
	var added []workstream.Repo
	w, err := workstream.Update(db, w.Name, func(w *workstream.Workstream) error {
		if w.Status() != was {
			return fmt.Errorf("%s changed just now (%s); look again", w.Name, w.Status())
		}
		if w.Went.IsZero() {
			w.Went = time.Now()
		}
		added = w.Add(repos...)
		return nil
	})
	if err != nil {
		return none, err
	}
	return goDone{w: w, added: added, again: was == workstream.Active}, nil
}

// leadWasTold refuses a step of the lead that needs your word: you must have
// written to it after at. For you it is always fine. In a harness Hagos
// cannot read the prompts of (Codex) there is nothing to check.
func (a *app) leadWasTold(w workstream.Workstream, at time.Time, what string) error {
	if leadName() == "" {
		return nil
	}
	cfg := a.leadConfig(w)
	if told, known := typedSince(cfg.Kind(), w.Lead, reviewMark(cfg), at); known && !told {
		return fmt.Errorf("the user has not answered since %s. Show it to them, and wait for their yes", what)
	}
	return nil
}

func (a *app) leadConfig(w workstream.Workstream) config.Config {
	if r, err := git.Find(w.Lead); err == nil {
		if cfg, err := config.Load(r); err == nil {
			return cfg
		}
	}
	return a.cfg
}

// typedSince tells whether you wrote to worktree's agent after at: a prompt
// in its session logs that Hagos did not send, as another agent can send one
// with hagos prompt. known is false when the harness has no prompts to read.
func typedSince(kind, worktree, review string, at time.Time) (typed, known bool) {
	hooks := hooksFor(kind)
	if hooks.logs == nil || hooks.prompts == nil {
		return false, false
	}
	ours := sent.Hashes(worktree)
	for _, path := range newestLogs(hooks.logs(worktree, false), at) {
		ps := hooks.prompts(path)
		if len(ps) == 0 || isReviewerSession(ps[0].text, review, worktree) {
			continue
		}
		for _, p := range ps {
			text := typedText(p.text)
			if p.at.After(at) && text != "" && !ours[sent.Hash(p.text)] && !ours[sent.Hash(text)] {
				return true, true
			}
		}
	}
	return false, true
}

// tellLead tells the lead what you changed. A lead that did it itself knows,
// and one that works now sees it in hagos workstream show, or when Hagos
// refuses a start.
func (a *app) tellLead(w workstream.Workstream, text string) {
	if leadName() != "" {
		return
	}
	if err := a.promptLead(w, text); err != nil {
		fmt.Printf("The lead does not know yet: %v\n", err)
	}
}

// promptLead sends text to the lead's agent, or says why it cannot now.
func (a *app) promptLead(w workstream.Workstream, text string) error {
	t, err := a.resolve(w.Lead)
	if err != nil {
		return err
	}
	author := a.authorAgent(t, "")
	if err := a.cannotPrompt(t, author, "tell it"); err != nil {
		return err
	}
	_ = sent.Record(t.path, sent.FromPrompt, text)
	return a.h.AgentPrompt(author.PaneID, text)
}

// --- the repo list ---

// workstreamNotify is notifyPrinted, for tests.
var workstreamNotify = func(title, body, target string) { notifyPrinted(title, body, "", target) }

// reposAdded says which repos came on the list. You get a notification when
// the lead did it.
func (a *app) reposAdded(w workstream.Workstream, added []workstream.Repo) {
	fmt.Printf("Added to %s: %s\n", w.Name, workstream.Names(added))
	if leadName() != "" {
		workstreamNotify(w.Name+" works in more repos", "The lead added "+workstream.Names(added), w.Name)
	}
}

func (a *app) workstreamAdd(db *sql.DB, w workstream.Workstream, names []string) error {
	if leadName() != "" && w.Status() == workstream.Planning {
		return errors.New("the user has not said go yet: put the repo in the plan (its \"repos:\" line), and hagos workstream go adds it")
	}
	repos, err := a.workstreamRepos(names)
	if err != nil {
		return err
	}
	w, added, err := a.changeRepos(db, w, repos, nil)
	if err != nil {
		return err
	}
	if len(added) == 0 {
		fmt.Printf("%s is on the list of %s already.\n", workstream.Names(repos), w.Name)
		return nil
	}

	a.reposAdded(w, added)
	a.sayRepos(w, added, nil)
	return nil
}

func (a *app) workstreamRemove(db *sql.DB, w workstream.Workstream, names []string) error {
	var gone []workstream.Repo
	for _, name := range names {
		i := slices.IndexFunc(w.Repos, func(r workstream.Repo) bool { return r.Called(name) })
		if i < 0 {
			return fmt.Errorf("%s is not on the list of %s (%s)", name, w.Name, config.OrDash(workstream.Names(w.Repos)))
		}
		gone = append(gone, w.Repos[i])
	}
	w, _, err := a.changeRepos(db, w, nil, gone)
	if err != nil {
		return err
	}

	fmt.Printf("Removed from %s: %s\n", w.Name, workstream.Names(gone))
	a.sayRepos(w, nil, gone)
	return nil
}

// changeRepos puts the repos add on w's list and takes gone off it, both or
// nothing. It gives w as it is then, and the ones that were not on it. A repo
// with open work stays.
func (a *app) changeRepos(db *sql.DB, w workstream.Workstream, add, gone []workstream.Repo) (now workstream.Workstream, added []workstream.Repo, err error) {
	if len(gone) > 0 {
		pieces, err := a.piecesOf(w, true)
		if err != nil {
			return w, nil, err
		}
		for _, r := range gone {
			if open := openIn(pieces, r); len(open) > 0 {
				return w, nil, fmt.Errorf("%s has open work in %s: %s. Finish or remove it first", w.Name, r.Name, pieceNames(open))
			}
		}
	}

	now, err = workstream.Update(db, w.Name, func(w *workstream.Workstream) error {
		if w.Status() == workstream.Ended {
			return fmt.Errorf("%s has ended", w.Name)
		}
		w.Drop(gone...) // first: Add skips one with the same name as a repo that goes
		added = w.Add(add...)
		return nil
	})
	return now, added, err
}

// openIn are the open ones of pieces in repo r.
func openIn(pieces []workstream.Piece, r workstream.Repo) []workstream.Piece {
	return slices.DeleteFunc(openPieces(pieces), func(p workstream.Piece) bool { return p.Repo != r.Name })
}

// sayRepos is tellRepos for the terminal. A lead that changed the list itself
// knows.
func (a *app) sayRepos(w workstream.Workstream, added, gone []workstream.Repo) {
	if leadName() != "" {
		return
	}
	if err := a.tellRepos(w, added, gone); err != nil {
		fmt.Printf("The lead does not know yet: %v\n", err)
	}
}

// tellRepos tells the lead what you changed on the repo list, or says why it
// cannot now.
func (a *app) tellRepos(w workstream.Workstream, added, gone []workstream.Repo) error {
	// The lead knows them by name. That says too little when the name is still
	// on the list after one went, or is there twice: then it gets the paths.
	where := map[string][]string{} // by name
	for _, r := range w.Repos {
		where[r.Name] = append(where[r.Name], config.FirstNonEmpty(config.Tilde(r.Path), "one on another machine"))
	}
	went := map[string]bool{}
	for _, r := range gone {
		went[r.Name] = true
	}
	var unclear []string
	isUnclear := func(r workstream.Repo) bool {
		n := len(where[r.Name])
		if n == 0 || (n == 1 && !went[r.Name]) {
			return false
		}
		if !slices.Contains(unclear, r.Name) {
			unclear = append(unclear, r.Name)
		}
		return true
	}
	added = slices.DeleteFunc(slices.Clone(added), isUnclear)
	gone = slices.DeleteFunc(slices.Clone(gone), isUnclear)

	var text []string
	if len(added) > 0 {
		text = append(text, fmt.Sprintf("The user added %s to the repos of this workstream.", workstream.Names(added)))
	}
	if len(gone) > 0 {
		text = append(text, fmt.Sprintf("The user took %s off the repos of this workstream: start no work there.", workstream.Names(gone)))
	}
	for _, name := range unclear {
		text = append(text, fmt.Sprintf("The user changed which %s is in the repos of this workstream. Now it is: %s.", name, strings.Join(where[name], ", ")))
	}
	if len(text) == 0 {
		return nil // the lead was first
	}
	beforeGo := w.Went.IsZero() // also when it is paused
	if beforeGo {
		text = append(text, "Make the plan fit, also its \"repos:\" line.")
	}
	err := a.promptLead(w, strings.Join(text, " "))
	if err == nil || !beforeGo {
		return err
	}

	// Go takes the repos of the plan, which the lead has not changed.
	plan := readPlan(w.Lead)
	if plan == nil {
		return err
	}
	names, _ := planRepos(plan.Text)
	back := slices.DeleteFunc(slices.Clone(gone), func(r workstream.Repo) bool { return !slices.ContainsFunc(names, r.Called) })
	if len(back) == 0 {
		return err
	}
	return fmt.Errorf("%s. The plan still has %s, so your go puts it back on the list", strings.TrimSuffix(err.Error(), "."), workstream.Names(back))
}

// workstreamAdopt puts work that runs already in the workstream, as if the
// lead had started it.
func (a *app) workstreamAdopt(db *sql.DB, w workstream.Workstream, names []string) error {
	if len(names) != 1 {
		return errors.New(workstreamUsage)
	}
	t, err := a.adopt(db, w, names[0])
	if err != nil || t == nil {
		return err
	}
	a.tellLead(w, fmt.Sprintf("The user put %s (in %s) in this workstream. hagos workstream show has it.", filepath.Base(t.path), t.repo.Name))
	return nil
}

// adoptable finds the work called name, and refuses what cannot be a piece of
// the workstream stream ("" for a new one). Its task is never nil.
func (a *app) adoptable(db *sql.DB, name, stream string) (*target, *fleet.EventTask, error) {
	if base, machine := fleet.SplitAt(name); machine != "" && machine != fleet.LocalName() && machine != "local" {
		return nil, nil, fmt.Errorf("%s is on %s: only work on this machine can be adopted", base, machine)
	}
	t, err := a.resolve(name)
	if err != nil {
		return nil, nil, err
	}
	if config.SamePath(t.path, t.repo.Primary) {
		return nil, nil, fmt.Errorf("%s is the main checkout of %s, not a worktree", name, t.repo.Name)
	}
	name = filepath.Base(t.path)

	task := readTaskJSON(t.path)
	if task == nil {
		task = &fleet.EventTask{}
	}
	switch old := task.Labels; {
	case old[workstreamLeadLabel] != "" || config.IsLeadsRepo(t.repo.Primary):
		return nil, nil, fmt.Errorf("%s is the lead of a workstream, not a piece of one", name)
	case stream != "" && old[workstreamLabel] == stream: // it is a piece of it already
	case old[workstreamLabel] != "":
		if other, err := workstream.Get(db, old[workstreamLabel]); err == nil && other.Ended.IsZero() {
			return nil, nil, fmt.Errorf("%s is in the workstream %s", name, other.Name)
		}
	case old[parentLabel] != "":
		return nil, nil, fmt.Errorf("%s is a child of %s, which waits for it", name, old[parentLabel])
	}
	return t, task, nil
}

// adopt makes the work called name a piece of w, and tells its agent. It
// gives nil when it is one already.
func (a *app) adopt(db *sql.DB, w workstream.Workstream, name string) (*target, error) {
	t, task, err := a.adoptable(db, name, w.Name)
	if err != nil {
		return nil, err
	}
	name = filepath.Base(t.path)
	old := task.Labels
	if old[workstreamLabel] == w.Name {
		fmt.Printf("%s is in %s already.\n", name, w.Name)
		return nil, nil
	}

	repo := streamRepo(t.repo.Name, t.repo.Primary)
	if leadName() != "" {
		if err := repoAllowed(w, repo); err != nil {
			return nil, err
		}
	}
	var added []workstream.Repo
	if w, err = workstream.Update(db, w.Name, func(w *workstream.Workstream) error {
		added = w.Add(repo)
		// One that was on the list by name only, from another machine, is
		// here too: adoptedBy finds the work by the path.
		for i, r := range w.Repos {
			if r.Path == "" && r.Same(repo) {
				w.Repos[i] = repo
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if len(added) > 0 {
		a.reposAdded(w, added)
	}

	// It gets no more autonomy than the other pieces.
	if w.Autonomy != "" && config.AutonomyRank(w.Autonomy) < config.AutonomyRank(t.cfg.AutonomyLevel()) {
		if _, err := config.SaveWorktreeSettings(t.path, map[string]any{"autonomy": w.Autonomy}); err != nil {
			return nil, err
		}
		fmt.Printf("autonomy is %s for %s now, as for the rest of %s.\n", w.Autonomy, name, w.Name)
	}

	labels := map[string]string{}
	maps.Copy(labels, old)
	labels[workstreamLabel] = w.Name
	labels[parentLabel] = w.Name
	labels[parentRepoLabel] = git.OwnerName(config.LeadsRepo())
	task.Labels = labels
	stream := pieceStream(w)
	if err := stream.save(t.repo, t.path); err != nil {
		return nil, err
	}
	if err := writeTaskJSON(t.repo, t.path, task); err != nil {
		return nil, err
	}
	fmt.Printf("%s (%s) is in %s now.\n", name, t.repo.Name, w.Name)

	text := "Your work is now a piece of a bigger one.\n\n" + stream.note()
	author := a.authorAgent(t, "")
	if parentName() != "" && isOwnWork(t) {
		fmt.Println("\n" + text) // it reads this itself
	} else if err := a.cannotPrompt(t, author, "tell it"); err != nil {
		fmt.Printf("Its agent does not know: %v\n", err)
	} else {
		_ = sent.Record(t.path, sent.FromPrompt, text)
		if err := a.h.AgentPrompt(author.PaneID, text); err != nil {
			fmt.Printf("Its agent does not know: %v\n", err)
		}
	}
	return t, nil
}

// isOwnWork tells whether t is the work of the agent this runs in.
func isOwnWork(t *target) bool {
	repo := config.Getenv(worktreeRepoEnv) // "" in an agent an older Hagos started
	return filepath.Base(t.path) == parentName() && (repo == "" || repo == git.OwnerName(t.repo.Primary))
}

// pieceLabel names the work as a piece: "eng-1 (shop)".
func (t *target) pieceLabel() string {
	return pieceLabel(workstream.Piece{Name: filepath.Base(t.path), Repo: t.repo.Name})
}

// --- pause, resume, end ---

func (a *app) workstreamPause(db *sql.DB, w workstream.Workstream) error {
	w, err := workstream.Update(db, w.Name, func(w *workstream.Workstream) error {
		if !w.Ended.IsZero() {
			return fmt.Errorf("%s has ended", w.Name)
		}
		if w.Paused.IsZero() {
			w.Paused = time.Now()
		}
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Printf("%s is paused: no new work starts, and the lead is not told what happens. What runs goes on. hagos workstream resume %s goes on.\n", w.Name, w.Name)
	return nil
}

func (a *app) workstreamResume(db *sql.DB, w workstream.Workstream) error {
	if w.Status() != workstream.Paused {
		if w.Status() == workstream.Ended {
			return fmt.Errorf("%s has ended", w.Name)
		}
		fmt.Printf("%s is not paused (%s).\n", w.Name, w.Status())
		return nil
	}
	if err := a.leadWasTold(w, w.Paused, "the pause"); err != nil {
		return err
	}
	w, err := workstream.Update(db, w.Name, func(w *workstream.Workstream) error {
		w.Paused = time.Time{}
		w.LeadBack() // the watch service may try to start a lead again
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Printf("%s goes on (%s).\n", w.Name, w.Status())
	a.tellLead(w, "The workstream goes on: the user took it off pause.")
	return nil
}

// workstreamEnd ends it and removes the lead's folder, which goes in the
// archive. Run again after a failure it goes on where it stopped.
func (a *app) workstreamEnd(db *sql.DB, w workstream.Workstream) error {
	if a.o.force && leadName() != "" {
		return errors.New("--force ends a workstream with work still open, and that is for the user to say")
	}
	if w.Ended.IsZero() {
		pieces, err := a.piecesOf(w, true)
		if err != nil {
			return err
		}
		if open := openPieces(pieces); len(open) > 0 {
			if !a.o.force {
				return fmt.Errorf("%s has open work: %s\nFinish or remove it first (hagos destroy), or end it anyway with --force: then that work goes on by itself", w.Name, pieceNames(open))
			}
			fmt.Printf("Goes on without it: %s\n", pieceNames(open))
		}
		if err := a.endStreamDev(w.Name); err != nil {
			fmt.Fprintf(os.Stderr, "warning: %v\n", err) // --stop works after the end too
		}
		if w, err = workstream.Update(db, w.Name, func(w *workstream.Workstream) error {
			if w.Ended.IsZero() {
				w.Ended, w.Pieces = time.Now(), pieces
				w.Later, w.Rounds = nil, nil
				w.LeadBack()
			}
			return nil
		}); err != nil {
			return err
		}
		fmt.Printf("Ended %s.\n", w.Name)
	} else if !config.DirExists(w.Lead) {
		fmt.Printf("%s has ended already.\n", w.Name)
		return nil
	}
	if !config.DirExists(w.Lead) {
		return nil
	}

	// Its folder has no code of yours. What is there goes in the archive,
	// and files outside .hagos are saved in a ref.
	b := &app{o: options{force: true, session: a.o.session}, r: a.r, cfg: a.leadConfig(w), h: a.h}
	if err := b.destroy([]string{w.Lead}); err != nil {
		return fmt.Errorf("%s has ended, but its folder is still there: %w\nTry again: hagos workstream end %s", w.Name, err, w.Name)
	}
	return nil
}

// workstreamForget keeps w out of the suggestions for new workstreams.
func (a *app) workstreamForget(db *sql.DB, w workstream.Workstream) error {
	if _, err := workstream.Update(db, w.Name, func(w *workstream.Workstream) error {
		w.Forgotten = true
		return nil
	}); err != nil {
		return err
	}
	fmt.Printf("Hagos suggests no repos from %s any more, and tells no new lead of it. The workstream itself is as before.\n", w.Name)
	return nil
}

// leadStays says why the lead in worktree may not be removed: its workstream
// has not ended. "" for other work.
func leadStays(worktree string) string {
	task := readTaskJSON(worktree)
	if task == nil || task.Labels[workstreamLeadLabel] == "" {
		return ""
	}
	name := task.Labels[workstreamLeadLabel]
	db, err := workstream.DB()
	if err == nil {
		var w workstream.Workstream
		w, err = workstream.Get(db, name)
		if errors.Is(err, workstream.ErrNotFound) || (err == nil && !w.Ended.IsZero()) {
			return ""
		}
	}
	if err != nil {
		return fmt.Sprintf("Hagos cannot tell if the workstream %s has ended: %v", name, err)
	}
	return fmt.Sprintf("it leads the workstream %s, which has not ended", name)
}

// --- list and show ---

// workstreamView is a workstream in -o json: as it is saved, with what
// Hagos works out.
type workstreamView struct {
	workstream.Workstream
	Status  string             `json:"status"` // planning, active, paused, ended
	Waits   string             `json:"waits,omitempty"`
	CostUSD float64            `json:"cost_usd,omitempty"` // the lead and all pieces
	Pieces  []workstream.Piece `json:"pieces"`
	Agent   string             `json:"lead_status,omitempty"` // the lead's agent: working, idle, blocked, ...
	Plan    *infoPlan          `json:"plan,omitempty"`        // show only
	Notes   string             `json:"notes,omitempty"`       // show only: workstream.md
	News    []string           `json:"news,omitempty"`        // show only: what the lead was not told yet
	Dev     []togetherView     `json:"dev,omitempty"`         // show only: the pieces that run together (hagos workstream dev)

	// LimitUntil is when the usage limit that stopped the lead resets. Show
	// only. It can be in the past: the lead has not gone on yet.
	LimitUntil *time.Time `json:"limit_until,omitempty"`
}

func (a *app) viewWorkstream(w workstream.Workstream, look *workLook) workstreamView {
	v := workstreamView{Workstream: w, Status: w.Status(), Pieces: look.pieces(w)}
	if v.Pieces == nil {
		v.Pieces = []workstream.Piece{}
	}
	if w.Ended.IsZero() {
		look.addMergeWaits(v.Pieces)
	}
	for _, r := range look.rows {
		if config.SamePath(r.Path, w.Lead) {
			v.Agent = r.Status
			v.CostUSD += r.CostUSD
			break
		}
	}
	for _, rec := range look.archive {
		if rec.Path == w.Lead {
			v.CostUSD += rec.CostUSD
		}
	}
	for _, p := range v.Pieces {
		v.CostUSD += p.CostUSD
	}
	v.Waits = workstreamWaits(w, v.Agent, v.Pieces)
	return v
}

// workstreamWaits is what the workstream waits for, what needs you first.
func workstreamWaits(w workstream.Workstream, lead string, pieces []workstream.Piece) string {
	switch w.Status() {
	case workstream.Ended:
		return ""
	case workstream.Paused:
		return "you: it is paused"
	}
	if lead == "blocked" {
		return "you: the lead asks something"
	}
	if waitsForGo(w, lead) {
		return "you: your go to the plan"
	}
	if w.Status() == workstream.Planning {
		return "the lead's plan"
	}

	var asks, prs, work, queued, ordered, failed []string
	for _, p := range pieces {
		switch {
		case p.Status == "failed":
			failed = append(failed, pieceLabel(p))
		case !p.Open:
		case p.Status == "blocked":
			asks = append(asks, pieceLabel(p))
		case p.Ordered && (p.Status == "queued" || (p.PRState == "open" && p.Status != "working")):
			ordered = append(ordered, pieceLabel(p))
		case p.Status == "queued":
			queued = append(queued, pieceLabel(p))
		case p.Status == "working":
			work = append(work, pieceLabel(p))
		case p.PRState == "open":
			prs = append(prs, pieceLabel(p))
		default:
			work = append(work, pieceLabel(p))
		}
	}
	var parts []string
	add := func(what string, names []string) {
		if len(names) > 0 {
			parts = append(parts, what+" "+strings.Join(names, ", "))
		}
	}
	add("an answer to", asks)
	add("a start that failed:", failed)
	add("the PR of", prs)
	add("the work in", work)
	add("room for", queued)
	add("the turn of", ordered)
	switch {
	case len(parts) > 0:
		return strings.Join(parts, "; ")
	case leadIsClosed(w, lead):
		return "you: say what comes next, or end it"
	}
	return "the lead"
}

// waitsForGo tells whether the lead has a plan and waits for your yes. lead is
// its agent's status: one that works may still change the plan.
func waitsForGo(w workstream.Workstream, lead string) bool {
	return w.Status() == workstream.Planning && lead != "working" && lead != "blocked" && readPlan(w.Lead) != nil
}

// donePieces counts the pieces with nothing left to do. A start that failed
// is not done.
func donePieces(pieces []workstream.Piece) int {
	n := 0
	for _, p := range pieces {
		if !p.Open && p.Status != "failed" {
			n++
		}
	}
	return n
}

func usd(n float64) string {
	if n == 0 {
		return "-"
	}
	return fmt.Sprintf("$%.2f", n)
}

func (a *app) workstreamList(db *sql.DB) error {
	if a.o.output != "" && a.o.output != "json" {
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	}
	all, err := workstream.List(db, a.o.all)
	if err != nil {
		return err
	}
	views := []workstreamView{}
	if len(all) > 0 {
		look, err := a.lookAtWork(true)
		if err != nil {
			return err
		}
		for _, w := range all {
			views = append(views, a.viewWorkstream(w, look))
		}
	}
	if a.o.output == "json" {
		return json.NewEncoder(os.Stdout).Encode(views)
	}
	if len(views) == 0 {
		fmt.Println(`No workstreams now. Start one with: hagos workstream "goal" --repos a,b`)
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATUS\tDONE\tCOST\tWAITS FOR\tGOAL")
	for _, v := range views {
		fmt.Fprintf(tw, "%s\t%s\t%d of %d\t%s\t%s\t%s\n", v.Name, v.Status, donePieces(v.Pieces), len(v.Pieces), usd(v.CostUSD),
			config.OrDash(config.Truncate(v.Waits, 60)), config.Truncate(oneLine(v.Goal), 60))
	}
	return tw.Flush()
}

func (a *app) workstreamShow(w workstream.Workstream) error {
	if a.o.output != "" && a.o.output != "json" {
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	}
	look, err := a.lookAtWork(true)
	if err != nil {
		return err
	}
	v := a.viewWorkstream(w, look)
	for _, it := range look.waitingNews(w) {
		line := it.line()
		if it.held != "" {
			line += " (" + it.held + ")"
		}
		v.News = append(v.News, line)
	}
	for _, r := range look.rows {
		if config.SamePath(r.Path, w.Lead) && (r.Status == "idle" || r.Status == "done") {
			if resets := a.leadLimit(w, r.Kind); !resets.IsZero() {
				v.LimitUntil = &resets
			}
			break
		}
	}

	v.Plan, v.Notes = leadFiles(w, look.archive)
	v.Dev = a.together(w.Name)
	if a.o.output == "json" {
		return json.NewEncoder(os.Stdout).Encode(v)
	}

	fmt.Printf("%s (%s)\n%s\n\n", v.Name, v.Status, termSafe(v.Goal))
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	if v.Waits != "" {
		fmt.Fprintf(tw, "waits for\t%s\n", v.Waits)
	}
	lead := config.OrDash(v.Agent)
	if leadIsClosed(w, v.Agent) {
		lead = closedLead(w)
	}
	if v.LimitUntil != nil {
		lead += ", " + limitText(*v.LimitUntil, time.Now())
	}
	fmt.Fprintf(tw, "lead\t%s\n", lead)
	if !v.Told.IsZero() {
		fmt.Fprintf(tw, "last told\t%s\n", v.Told.Local().Format("Jan 2 15:04"))
	}
	if len(v.News) > 0 {
		fmt.Fprintf(tw, "not told yet\t%s\n", newsWaits(v))
		for _, line := range v.News {
			fmt.Fprintf(tw, "\t- %s\n", line)
		}
	}
	fmt.Fprintf(tw, "repos\t%s\n", config.OrDash(workstream.Names(v.Repos)))
	fmt.Fprintf(tw, "cost\t%s\n", usd(v.CostUSD))
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(v.Pieces) > 0 {
		fmt.Println()
		fmt.Fprintln(tw, "PIECE\tREPO\tSTATUS\tPR\tCOST\tTASK")
		for _, p := range v.Pieces {
			name := config.FirstNonEmpty(p.Name, fmt.Sprintf("#%d", p.Queue))
			if p.Machine != "" {
				name += "@" + p.Machine
			}
			pr := config.OrDash(p.PR)
			if p.PRState != "" {
				pr += " (" + p.PRState + ")"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", name, p.Repo, p.Status, pr, usd(p.CostUSD), termSafe(config.Truncate(oneLine(p.Task), 50)))
			if p.Waits != "" {
				fmt.Fprintf(tw, "\t\t%s\n", termSafe(config.Truncate(oneLine(p.Waits), 100)))
			}
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	printDev(w, v.Dev)
	for _, part := range []struct{ title, text string }{{"Plan", planText(v.Plan)}, {"Notes of the lead", v.Notes}} {
		if part.text != "" {
			fmt.Printf("\n--- %s ---\n%s\n", part.title, termSafe(part.text))
		}
	}
	return nil
}

// readText reads an agent's text file in dir, "" when it is not there. Not a
// link, whose text could be anything, nor a pipe, which would hang.
func readText(dir, name string) string {
	var text string
	_ = git.InRoot(dir, func(root *os.Root) error {
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		f, err := root.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, planTextMax))
		text = strings.TrimSpace(strings.ToValidUTF8(string(data), ""))
		return err
	})
	return text
}

func planText(p *infoPlan) string {
	if p == nil {
		return ""
	}
	return p.Text
}
