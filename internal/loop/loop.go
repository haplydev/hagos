package loop

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/usage"
)

// Loops are prompts the watch service runs on a timer, each run in a fresh
// worktree, like `hagos "<prompt>"`. Runs never pile up:
//
//  1. A run is busy until it reaches free_at: its first turn ended (idle),
//     its PR is out (pr), or its worktree is gone (gone).
//  2. While max_open runs are busy, or max_waiting of the loop's PRs and
//     unread reports are open, the next run waits. There is never more than
//     one waiting run, so a Mac that slept all night runs the loop once, not
//     eight times.
//
// Each run writes what it found to .hagos/loop-result.md. The watch
// service keeps the last results per loop, and the next runs get them in
// their prompt. A report stays, worktree and all, until you have read it.
// See docs/loops-plan.md.

const (
	ResultFile     = ".hagos/loop-result.md"
	ClaimFile      = ".hagos/loop-claim" // what the run works on, for the list of agents
	loopHistoryMax = 20                  // results kept per loop, and all of the last 7 days (for cost)
	loopPromptRuns = 5                   // results of earlier runs in a run's prompt
	loopPRCheck    = 5 * time.Minute
	loopReportKeep = 24 * time.Hour // a read report's worktree goes this long after you read it, when it has no other work
	// LabelKey is the --label every run gets, loop=<repo>/<loop>, so
	// list -o json and the events tell a run from work you started with
	// -b loop-x yourself.
	LabelKey = "loop"
	NoResult = "Result: none\nThe run ended without writing a result."
)

// State is what the watch service knows about the loops, in
// loops.json. The worktrees go away, so it is kept outside them.
type State struct {
	Loops map[string]*Entry `json:"loops"` // by repo/loop
}

// Entry is the persisted state of one loop.
type Entry struct {
	Schedule string    `json:"schedule,omitempty"` // the schedule Next was worked out from
	Next     time.Time `json:"next"`
	Due      bool      `json:"due,omitempty"`      // a run waits for room
	DueAgent Agent     `json:"due_agent,omitzero"` // the phone's choice for that run only
	Asked    int       `json:"asked,omitempty"`    // runs asked for with loop run <loop> <n>, not started yet; they do not wait for max_open and max_waiting
	Paused   bool      `json:"paused,omitempty"`
	PausedAt time.Time `json:"paused_at,omitzero"` // when you paused it
	Nothing  int       `json:"nothing,omitempty"`  // runs in a row that found nothing (backoff); a skip counts
	Skipped  time.Time `json:"skipped,omitzero"`   // when the check last skipped a run, until one passes
	SkipWhy  string    `json:"skip_why,omitempty"` // and why
	Runs     []*Run    `json:"runs,omitempty"`
}

// Run tracks one active or waiting worktree created by a loop.
type Run struct {
	Branch   string    `json:"branch"`
	Path     string    `json:"path"`
	Started  time.Time `json:"started"`
	Starting bool      `json:"starting,omitempty"` // Hagos is still making the worktree
	Worked   bool      `json:"worked,omitempty"`   // its agent has been seen working
	Free     bool      `json:"free,omitempty"`     // reached free_at: no longer blocks the next run
	PR       string    `json:"pr,omitempty"`
	PROpen   bool      `json:"pr_open,omitempty"`
	Result   string    `json:"result,omitempty"` // the result file, as last copied
	Read     time.Time `json:"read,omitzero"`    // when you read its report
	Claim    string    `json:"claim,omitempty"`  // what it works on (hagos loop claim), for the runs at the same time; the list of agents reads ClaimFile
	Claimed  time.Time `json:"claimed,omitzero"`
}

// OpenPR reports whether the run has an open pull request.
func (r *Run) OpenPR() bool { return r.PR != "" && r.PROpen }

// Report tells whether the run ended with a report, which stays until you
// have read it.
func (r *Run) Report() bool { return r.PR == "" && ResultKind(r.Result) == "report" }

// Unread reports whether the run is an unread report.
func (r *Run) Unread() bool { return r.Report() && r.Read.IsZero() }

// readLongAgo tells whether the run is a report you read a day ago, whose
// worktree may go when it has no other work (HasWork).
func (r *Run) readLongAgo(now time.Time) bool {
	return r.Report() && !r.Read.IsZero() && now.Sub(r.Read) > loopReportKeep
}

// Waiting tells whether the run waits for you: an open PR or an unread
// report. Those count against max_waiting.
func (r *Run) Waiting() bool { return r.OpenPR() || r.Unread() }

// File returns the path to loops.json.
func File() string { return filepath.Join(config.StateDir(), "loops.json") }

// Load reads loops.json from stateDir.
func Load() *State {
	st := &State{}
	if data, err := os.ReadFile(File()); err == nil {
		_ = json.Unmarshal(data, st)
	}
	if st.Loops == nil {
		st.Loops = map[string]*Entry{}
	}
	return st
}

// Update changes loops.json under a lock: the watch service, destroys
// and `hagos loop` all write it.
func Update(f func(st *State)) error {
	if err := os.MkdirAll(config.StateDir(), 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(config.StateDir(), "loops.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	st := Load()
	f(st)
	data, _ := json.MarshalIndent(st, "", "  ")
	tmp := File() + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, File())
}

// Entry returns the state entry for key, creating it if absent.
func (st *State) Entry(key string) *Entry {
	e := st.Loops[key]
	if e == nil {
		e = &Entry{}
		st.Loops[key] = e
	}
	return e
}

// RunAt finds the loop run in worktree, or nil.
func (st *State) RunAt(worktree string) *Run {
	for _, e := range st.Loops {
		for _, run := range e.Runs {
			if config.SamePath(run.Path, worktree) {
				return run
			}
		}
	}
	return nil
}

// Result is one run's result in a loop's history.
type Result struct {
	Branch  string    `json:"branch"`
	Path    string    `json:"path,omitempty"` // the worktree; its agents' logs outlive it
	Started time.Time `json:"started"`
	PR      string    `json:"pr,omitempty"`
	Text    string    `json:"text"`

	// How the PR ended (prs.go), once the run is gone or the PR is no
	// longer open.
	PRState string    `json:"pr_state,omitempty"` // OPEN, MERGED or CLOSED, when last looked at
	PRTitle string    `json:"pr_title,omitempty"`
	PRWhy   string    `json:"pr_why,omitempty"`   // a closed PR's last comment by someone with write access: text from others
	PRSeen  time.Time `json:"pr_seen,omitzero"`   // when the PR was looked at
	PRFinal bool      `json:"pr_final,omitempty"` // closed, and still closed a day later: not looked at again

	// Worked out from the above for -o json, not kept in the history.
	ID      string  `json:"id,omitempty"`       // the run: loop-ux-1025-1415
	Result  string  `json:"result,omitempty"`   // pr, report, nothing or none: the Result: line of Text
	Body    string  `json:"body,omitempty"`     // Text without that line
	CostUSD float64 `json:"cost_usd,omitempty"` // what the run's sessions cost, at API prices
}

// RunID names one run of a loop: its branch without the prefix.
func RunID(branch string) string { return branch[strings.LastIndex(branch, "/")+1:] }

// ForOutput fills in the fields -o json has.
func (r Result) ForOutput(costs *usage.CostCache) Result {
	r.ID, r.Result, r.Body = RunID(r.Branch), config.FirstNonEmpty(ResultKind(r.Text), "none"), ResultBody(r.Text)
	if r.Path != "" {
		if usd, ok := costs.WorktreeCost(r.Path); ok {
			r.CostUSD = config.RoundUSD(usd)
		}
	}
	return r
}

// RunEvent carries the payload for a `loop_run` plugin event.
type RunEvent struct {
	Machine  string
	Repo     string
	Worktree string
	Branch   string
	Task     *fleet.EventTask
	PRNumber int
	PRURL    string
	Key      string
	Name     string
	Run      string
	Result   string
	Text     string
	CostUSD  float64
}

// BuildRunEvent builds the loop_run event data for a run that ended with text.
func BuildRunEvent(d Def, run *Run, text string, readTask func(string) *fleet.EventTask) RunEvent {
	ev := RunEvent{
		Machine:  fleet.LocalName(),
		Repo:     d.Repo.Name,
		Worktree: filepath.Base(run.Path),
		Branch:   run.Branch,
		Key:      d.Key(),
		Name:     d.Name,
		Run:      RunID(run.Branch),
		Result:   config.FirstNonEmpty(ResultKind(text), "none"),
		Text:     ResultBody(text),
	}
	if d.Repo.Primary != "" {
		ev.Repo = config.FirstNonEmpty(git.RepoSlug(d.Repo.Primary), ev.Repo)
	}
	if run.Path != "" && readTask != nil {
		ev.Task = readTask(run.Path) // its labels, when the worktree is still there
	}
	if run.PR != "" {
		ev.PRURL = run.PR
		ev.PRNumber, _ = strconv.Atoi(run.PR[strings.LastIndex(run.PR, "/")+1:])
	}
	costs := usage.LoadCostCache()
	if usd, ok := costs.WorktreeCost(run.Path); ok {
		ev.CostUSD = config.RoundUSD(usd)
	}
	costs.Save()
	return ev
}

// HistoryFile returns the path to a loop's history JSON file.
func HistoryFile(key string) string {
	return filepath.Join(config.StateDir(), "loops", key+".json")
}

// LoadHistory loads saved results for loop key.
func LoadHistory(key string) []Result {
	var h []Result
	if data, err := os.ReadFile(HistoryFile(key)); err == nil {
		_ = json.Unmarshal(data, &h)
	}
	return h
}

// SaveResult puts a run's result first in the history, in place of an
// earlier copy of the same run. What is known about how its PR ended
// stays. Callers hold the loops.json lock.
func SaveResult(key string, run *Run, text string) {
	res := Result{Branch: run.Branch, Path: run.Path, Started: run.Started, PR: run.PR, Text: text}
	h := slices.DeleteFunc(LoadHistory(key), func(r Result) bool {
		if r.Branch != run.Branch {
			return false
		}
		if r.PR == run.PR {
			res.PRState, res.PRTitle, res.PRWhy, res.PRSeen, res.PRFinal = r.PRState, r.PRTitle, r.PRWhy, r.PRSeen, r.PRFinal
		}
		return true
	})
	h = append([]Result{res}, h...)
	slices.SortStableFunc(h, func(a, b Result) int { return b.Started.Compare(a.Started) })
	saveHistory(key, trimHistory(h, time.Now()))
}

// ResultKind is the word after "Result:" on the first line: pr, report or
// nothing.
func ResultKind(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.Trim(strings.ToLower(line), "#*` ") // agents dress it up: **Result: pr**
	if rest, ok := strings.CutPrefix(line, "result:"); ok {
		return strings.Trim(strings.TrimSpace(rest), "`*.")
	}
	return ""
}

// ResultBody is the result without its Result: line.
func ResultBody(text string) string {
	text = strings.TrimSpace(text)
	if ResultKind(text) != "" {
		_, text, _ = strings.Cut(text, "\n")
	}
	return strings.TrimSpace(text)
}

// ResultSummary is the result without its Result: line, on one line.
func ResultSummary(text string) string {
	text = strings.TrimSpace(text)
	if ResultKind(text) != "" {
		_, text, _ = strings.Cut(text, "\n")
	}
	return strings.Join(strings.Fields(text), " ")
}

// ReadResult reads .hagos/loop-result.md inside worktree.
func ReadResult(worktree string) string {
	data, err := git.ReadIn(worktree, ResultFile)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// RunRemoved runs before a worktree is removed (destroy, gc): when it
// is a loop's run, its result goes into the history.
func RunRemoved(worktree string) {
	if _, err := os.Stat(File()); err != nil {
		return
	}
	text := ReadResult(worktree)
	_ = Update(func(st *State) {
		for key, e := range st.Loops {
			for i, run := range e.Runs {
				if config.SamePath(run.Path, worktree) {
					SaveResult(key, run, config.FirstNonEmpty(text, run.Result, NoResult))
					e.Runs = slices.Delete(e.Runs, i, i+1)
					return
				}
			}
		}
	})
}

// MarkRead marks the unread reports of the runs that match as read, and
// says how many there were.
func MarkRead(match func(key string, run *Run) bool) int {
	if _, err := os.Stat(File()); err != nil {
		return 0
	}
	n := 0
	_ = Update(func(st *State) {
		for key, e := range st.Loops {
			for _, run := range e.Runs {
				if run.Unread() && match(key, run) {
					run.Read = time.Now()
					n++
				}
			}
		}
	})
	return n
}

// MarkReadAt marks the report in worktree read: you went to it.
func MarkReadAt(worktree string) {
	MarkRead(func(_ string, run *Run) bool { return config.SamePath(run.Path, worktree) })
}

// ClaimWork saves what the loop run in worktree works on. It returns
// the loop and what the other runs of it took before, oldest first: runs
// that still work, or wait with an open PR. The state lock makes the first
// claim win; the later run sees it. The worktree gets it too (ClaimFile), also
// that of a run once, which the state does not know: key is "" then.
func ClaimWork(worktree, what string) (string, []Run, error) {
	key, found := "", false
	var others []Run
	err := Update(func(st *State) {
		for k, e := range st.Loops {
			for _, run := range e.Runs {
				if !config.SamePath(run.Path, worktree) {
					continue
				}
				key, found = k, true
				for _, o := range e.Runs {
					if o != run && o.Claim != "" && (!o.Free || o.Waiting()) {
						others = append(others, *o)
					}
				}
				run.Claim, run.Claimed = what, time.Now()
				return
			}
		}
	})
	if err != nil {
		return "", nil, err
	}
	if !found && OfBranch(filepath.Base(worktree)) == "" {
		return "", nil, fmt.Errorf("%s is not a run of a loop", config.Tilde(worktree))
	}

	if err := git.WriteIn(worktree, ClaimFile, []byte(what+"\n"), 0o644); err != nil {
		return "", nil, fmt.Errorf("could not save the claim in %s: %w", ClaimFile, err)
	}

	slices.SortFunc(others, func(a, b Run) int { return a.Claimed.Compare(b.Claimed) })
	return key, others, nil
}

// ReadClaim is what the loop run in worktree said it works on, or "".
func ReadClaim(worktree string) string {
	data, err := git.ReadIn(worktree, ClaimFile)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// Scheduled runs in the same minute get -2, -3, ... Independent runs
// have a random suffix since the scheduler doesn't reserve their names.
var loopBranch = regexp.MustCompile(`(?:^|/)loop-([a-z0-9-]+)-\d{4}-\d{4}(?:-\d{1,3}|-[a-f0-9]{10})?$`)

// OfBranch is the loop that made the branch, or "".
func OfBranch(branch string) string {
	if m := loopBranch.FindStringSubmatch(branch); m != nil {
		return m[1]
	}
	return ""
}

// Def is a loop with the repo it belongs to.
type Def struct {
	Repo *git.Repo // only Name is set when the repo is not on this machine
	Cfg  config.Config
	Name string
	Loop config.LoopConfig
}

// ShipMode is how the loop's runs end: its ship setting, cut down to the
// repo's autonomy level.
func (d Def) ShipMode() string { return d.Cfg.CapShip(d.Loop.ShipMode()) }

// FreeAtMode is the loop's free_at, for runs that ship like ShipMode.
func (d Def) FreeAtMode() string { return d.Loop.FreeAtFor(d.ShipMode()) }

// Key returns "<repo>/<loop>".
func (d Def) Key() string { return d.Repo.Name + "/" + d.Name }

// Machine says which machine runs the loop: machine, else the repo's
// default_machine, else the one whose own config.toml has it (a hub's
// config reaches every machine as hub.toml, and the loop must not run on
// all of them). A group is one of its machines, the same one every time,
// so the loop's history stays in one place. name is "" when that is
// another machine's config.toml.
func (d Def) Machine() (name string, here bool, problem string) {
	spec := config.FirstNonEmpty(d.Loop.Machine, d.Cfg.DefaultMachine)
	lm := fleet.LocalMachine(d.Cfg)
	switch {
	case spec == "" || spec == "local" || spec == "any":
		if d.Loop.IsOwn() {
			return lm.Name, true, ""
		}
		return "", false, ""
	case lm.Is(spec):
		return lm.Name, true, ""
	}
	if _, ok := d.Cfg.Machines[spec]; ok {
		return spec, false, ""
	}
	group, takes := false, []string{}
	for _, n := range config.SortedKeys(d.Cfg.Machines) {
		mc := d.Cfg.Machines[n]
		if n == "local" || mc.Group != spec {
			continue
		}
		group = true
		if fleet.Accepts(fleet.Machine{Name: n, Cfg: mc}, d.Repo.Name, d.Cfg) == "" {
			takes = append(takes, n)
		}
	}
	switch {
	case !group && !d.Loop.IsOwn():
		return spec, false, "" // the hub, maybe: a machine's hub.toml need not list it
	case !group:
		return "", false, fmt.Sprintf("machine %q is not a machine or group in [machines]", spec)
	case len(takes) == 0:
		return "", false, fmt.Sprintf("no machine in group %s takes %s", spec, d.Repo.Name)
	}
	// Rendezvous hashing: adding or removing a machine moves only the loops
	// that land on it.
	var best uint64
	for _, n := range takes {
		h := fnv.New64a()
		h.Write([]byte(d.Key() + "@" + n))
		if v := h.Sum64(); name == "" || v > best {
			name, best = n, v
		}
	}
	return name, lm.Is(name), ""
}

// Problem says why a loop that is on cannot run, or "".
func (d Def) Problem() string {
	if p := d.Loop.Problem(); p != "" {
		return p
	}
	_, here, p := d.Machine()
	if p == "" && here && d.Repo.Primary == "" {
		p = d.Repo.Name + " is not in " + strings.Join(d.Cfg.ReposDirs, ", ")
	}
	return p
}

// CanRun tells whether this machine runs the loop now and then.
func (d Def) CanRun() bool {
	_, here, _ := d.Machine()
	return d.Loop.IsOn() && here && d.Problem() == ""
}

// Finder finds the repos with loops, and remembers where repos are,
// since looking for them walks the repo folders.
type Finder struct {
	Cfg     config.Config
	paths   map[string]string
	pathsAt time.Time
}

// RepoNames lists the repos whose home config has loops.
func RepoNames() []string {
	names := map[string]bool{}
	hub, _ := os.ReadFile(filepath.Join(config.ConfigHome(), config.HubConfigFile))
	own, _ := config.HomeText() // config.toml and the repo files
	for _, text := range []string{string(hub), own} {
		var raw struct {
			Repos map[string]struct {
				Loops map[string]any `toml:"loops"`
			} `toml:"repos"`
		}
		if _, err := toml.Decode(text, &raw); err != nil {
			continue
		}
		for name, rc := range raw.Repos {
			if len(rc.Loops) > 0 {
				names[name] = true
			}
		}
	}
	return config.SortedKeys(names)
}

// Defs lists every loop of the repos the home config has loops for, plus
// those of extra (the repo you are in, for its hagos.toml loops).
func (lf *Finder) Defs(extra *git.Repo) ([]Def, []error) {
	return lf.defs(RepoNames(), extra)
}

// Find looks up a configured loop from the list without opening every
// other repo. A shared template with the same name is a separate choice.
func (lf *Finder) Find(repo, name string) (Def, error) {
	if slices.Contains(RepoNames(), repo) {
		defs, errs := lf.defs([]string{repo}, nil)
		if len(errs) > 0 {
			return Def{}, errs[0]
		}
		for _, d := range defs {
			if d.Repo.Name == repo && d.Name == name {
				return d, nil
			}
		}
	}
	return Def{}, fmt.Errorf("no loop %s/%s", repo, name)
}

func (lf *Finder) defs(names []string, extra *git.Repo) ([]Def, []error) {
	if len(names) == 0 && extra == nil {
		return nil, nil
	}
	if len(names) > 0 && (lf.paths == nil || time.Since(lf.pathsAt) > 5*time.Minute) {
		lf.paths = map[string]string{}
		for _, kr := range config.KnownRepos(lf.Cfg) {
			if _, ok := lf.paths[kr.Name]; !ok {
				lf.paths[kr.Name] = kr.Path
			}
		}
		lf.pathsAt = time.Now()
	}
	var repos []*git.Repo
	var errs []error
	for _, name := range names {
		if extra != nil && extra.Name == name {
			continue
		}
		path, ok := lf.paths[name]
		if !ok {
			// Its loops may run on another machine; Problem says when
			// they should run here.
			repos = append(repos, &git.Repo{Name: name})
			continue
		}
		r, err := git.Find(path)
		if err != nil {
			errs = append(errs, fmt.Errorf("repo %s: %w", name, err))
			continue
		}
		repos = append(repos, r)
	}
	if extra != nil {
		r := *extra
		r.Checkout = r.Primary
		repos = append(repos, &r)
	}
	var defs []Def
	for _, r := range repos {
		cfg, err := config.Load(r)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, name := range config.SortedKeys(cfg.Loops) {
			defs = append(defs, Def{Repo: r, Cfg: cfg, Name: name, Loop: cfg.Loops[name]})
		}
	}
	return defs, errs
}

// PRInfo is the subset of pull-request status needed by the loop runner.
type PRInfo struct {
	URL   string
	State string
}

// RunnerDeps holds explicit callbacks injected into Runner by the watch service.
type RunnerDeps struct {
	Session         string
	Tell            func(title, body, sound, target string)
	EmitRunEvent    func(ev RunEvent)
	FindPR          func(worktree, branch string) *PRInfo // branch: the one the run started on
	HasWork         func(worktree string) bool            // it has commits or a PR, or Hagos cannot tell
	ViewPR          func(dir, url string) ([]byte, error) // gh pr view <url> --json PRViewFields
	ReadTaskJSON    func(worktree string) *fleet.EventTask
	LoadQueueGo     func() map[string]bool
	SyncQueue       func(wants map[string]Def, started []string)
	StartDestroy    func(self, repo string, args []string, delay string) error
	TerminalInFront func() bool
}

// Runner is the watch service's part: it starts runs when they are due
// and there is room, follows them, and keeps their results.
type Runner struct {
	deps     RunnerDeps
	finder   Finder
	prCheck  time.Time
	errs     map[string]bool // problems already logged
	away     map[string]bool // report runs seen without focus, so focusing them is reading
	removing map[string]bool // read reports a destroy was started for

	checkMu  sync.Mutex
	checks   map[string]*checkRun // by loop key
	runCheck func(Def) (bool, string)
}

// NewRunner creates a Runner with explicit dependencies.
func NewRunner(cfg config.Config, deps RunnerDeps) *Runner {
	return &Runner{
		deps:     deps,
		finder:   Finder{Cfg: cfg},
		errs:     map[string]bool{},
		away:     map[string]bool{},
		removing: map[string]bool{},
		checks:   map[string]*checkRun{},
		runCheck: RunCheck,
	}
}

func (lr *Runner) logOnce(msg string) {
	if !lr.errs[msg] {
		lr.errs[msg] = true
		fmt.Printf("%s  loops: %s\n", time.Now().Format("15:04:05"), msg)
	}
}

// Start describes a prepared loop run ready to spawn.
type Start struct {
	Def    Def
	Run    *Run
	Prompt string
}

// Tick checks active loop runs, records results, queues due runs, and launches ready runs.
func (lr *Runner) Tick(wss []mux.Workspace, agents []mux.Agent) {
	defs, errs := lr.finder.Defs(nil)
	for _, err := range errs {
		lr.logOnce(err.Error())
	}
	var mine []Def
	for _, d := range defs {
		if _, here, p := d.Machine(); !d.Loop.IsOn() || (!here && p == "") {
			continue // another machine's
		}
		if p := d.Problem(); p != "" {
			lr.logOnce(d.Key() + ": " + p + ", so it does not run")
			continue
		}
		mine = append(mine, d)
	}
	if len(mine) == 0 {
		if lr.deps.SyncQueue != nil {
			lr.deps.SyncQueue(nil, nil)
		}
		return
	}
	// Due runs wait in the queue (queue.go) for their turn.
	var mayStart map[string]bool
	if lr.deps.LoadQueueGo != nil {
		mayStart = lr.deps.LoadQueueGo()
	}
	wants := map[string]Def{} // due runs that wait for their turn
	var started []string

	// What the agents in each worktree do.
	pathOf := map[string]string{}
	for _, w := range wss {
		if w.Worktree != nil {
			pathOf[w.WorkspaceID] = w.Worktree.CheckoutPath
		}
	}
	type activity struct {
		agents, busy, working int
		focused               bool
	}
	act := map[string]*activity{}
	for _, ag := range agents {
		p := pathOf[ag.WorkspaceID]
		if p == "" {
			continue
		}
		if act[p] == nil {
			act[p] = &activity{}
		}
		act[p].agents++
		act[p].focused = act[p].focused || ag.Focused
		switch ag.AgentStatus {
		case "working":
			act[p].working++
			act[p].busy++
		case "blocked":
			act[p].busy++
		}
	}
	activityOf := func(path string) activity {
		for p, a := range act {
			if config.SamePath(p, path) {
				return *a
			}
		}
		return activity{}
	}

	// PRs are looked up outside the lock: gh is slow. So is the look
	// for work after reports you read long ago, which may go.
	prs := map[string]*PRInfo{}
	onlyReport := map[string]bool{} // by path
	if (lr.deps.FindPR != nil || lr.deps.ViewPR != nil) && time.Since(lr.prCheck) > loopPRCheck {
		lr.prCheck = time.Now()
		for _, e := range Load().Loops {
			for _, run := range e.Runs {
				if lr.deps.FindPR != nil && !run.Starting && config.DirExists(run.Path) {
					if pr := lr.deps.FindPR(run.Path, run.Branch); pr != nil {
						prs[run.Branch] = pr
					}
				}
				if lr.deps.HasWork != nil && run.readLongAgo(time.Now()) && config.DirExists(run.Path) {
					if lr.deps.HasWork(run.Path) {
						lr.logOnce("keeping " + filepath.Base(run.Path) + ": you read its report a day ago, but it has commits or a PR, or Hagos cannot tell")
					} else {
						onlyReport[run.Path] = true
					}
				}
			}
		}
		lr.lookPRs(mine, time.Now()) // how the PRs of runs that are gone ended
	}

	// herdr marks the focused pane even when nobody looks at herdr, so a
	// report is read when you focus it (it was not focused before), or it
	// is focused with the terminal in front.
	inFront, frontKnown := false, false
	front := func() bool {
		if !frontKnown {
			if lr.deps.TerminalInFront != nil {
				inFront = lr.deps.TerminalInFront()
			}
			frontKnown = true
		}
		return inFront
	}
	var starts []Start
	type note struct{ title, body, target string }
	var notes []note
	type removal struct{ repo, path string }
	var removes []removal
	var ended []RunEvent
	now := time.Now()
	_ = Update(func(st *State) {
		for _, d := range mine {
			key, l := d.Key(), d.Loop
			e := st.Entry(key)
			if sched := l.Schedule() + fmt.Sprintf(" backoff=%v", l.Backoff); e.Schedule != sched || e.Next.IsZero() {
				e.Schedule, e.Next = sched, l.Next(now, e.Nothing)
			}

			var keep []*Run
			for _, run := range e.Runs {
				if run.Starting && now.Sub(run.Started) > 30*time.Minute {
					run.Starting = false // the watch service stopped while it started
				}
				if run.Starting {
					keep = append(keep, run)
					continue
				}
				if !config.DirExists(run.Path) {
					// Removed without Hagos, which keeps the result itself.
					SaveResult(key, run, config.FirstNonEmpty(run.Result, NoResult))
					continue
				}
				if pr := prs[run.Branch]; pr != nil {
					newPR := run.PR != pr.URL
					run.PR, run.PROpen = pr.URL, pr.State == "OPEN"
					if newPR && run.Result != "" {
						// The result was written before the PR was out: the
						// history gets the PR, so a PR closed while the
						// worktree stays is looked at (lookPRs).
						SaveResult(key, run, run.Result)
					}
				}
				if text := ReadResult(run.Path); text != "" && text != run.Result {
					first := run.Result == ""
					run.Result = text
					SaveResult(key, run, text)
					kind := ResultKind(text)
					if first {
						if kind == "nothing" {
							e.Nothing++
						} else {
							e.Nothing = 0
						}
					}
					if first && kind != "nothing" {
						notes = append(notes, note{"Loop " + d.Name + ": " + config.FirstNonEmpty(kind, "done"), config.Truncate(ResultSummary(text), 120), filepath.Base(run.Path)})
					}
					if first {
						ended = append(ended, BuildRunEvent(d, run, text, lr.deps.ReadTaskJSON))
					}
				}
				a := activityOf(run.Path)
				if a.working > 0 {
					run.Worked = true
				}
				if !run.Free {
					switch d.FreeAtMode() {
					case "idle":
						run.Free = run.Result != "" || (run.Worked && a.agents > 0 && a.busy == 0)
					case "pr":
						run.Free = run.PR != "" || slices.Contains([]string{"nothing", "report"}, ResultKind(run.Result))
					}
					// An agent that is gone (closed, crashed) does no more
					// work; only gone waits for the worktree itself.
					if d.FreeAtMode() != "gone" && a.agents == 0 && now.Sub(run.Started) > 2*time.Minute {
						run.Free = true
					}
				}
				if run.Unread() && a.focused && (lr.away[run.Path] || front()) {
					run.Read = now
				}
				if !a.focused {
					lr.away[run.Path] = true
				}
				if onlyReport[run.Path] && run.readLongAgo(now) && a.busy == 0 && !lr.removing[run.Path] {
					lr.removing[run.Path] = true
					removes = append(removes, removal{d.Repo.Primary, run.Path})
				}
				keep = append(keep, run)
			}
			e.Runs = keep

			if !e.Paused && !now.Before(e.Next) {
				lr.fire(d, e, now)
			}
			if !e.Due || !e.HasRoom(l) {
				continue
			}
			if !mayStart[key] {
				wants[key] = d // not its turn yet
				continue
			}
			started = append(started, key) // out of the queue, also when it fails
			s, err := lr.prepare(d, e, now)
			if err != nil {
				e.CancelPending()
				notes = append(notes, note{"Loop " + d.Name + " could not start", err.Error(), ""})
				continue
			}
			e.Asked = max(e.Asked-1, 0)
			e.Due = e.Asked > 0 // the next asked run goes in the queue again
			e.Skipped, e.SkipWhy = time.Time{}, ""
			e.Runs = append(e.Runs, s.Run)
			starts = append(starts, s)
		}
	})
	if lr.deps.SyncQueue != nil {
		lr.deps.SyncQueue(wants, started)
	}
	if lr.deps.Tell != nil {
		for _, n := range notes {
			lr.deps.Tell(n.title, n.body, "Glass", n.target)
		}
	}
	if lr.deps.EmitRunEvent != nil {
		for _, ev := range ended {
			lr.deps.EmitRunEvent(ev)
		}
	}
	for _, s := range starts {
		go lr.start(s)
	}
	if len(removes) > 0 && lr.deps.StartDestroy != nil {
		self, err := os.Executable()
		if err != nil {
			return
		}
		for _, r := range removes {
			args := []string{"destroy", r.path}
			if lr.deps.Session != "" {
				args = append(args, "--session", lr.deps.Session)
			}
			fmt.Printf("%s  loops: removing %s (you read its report a day ago)\n", time.Now().Format("15:04:05"), filepath.Base(r.path))
			if err := lr.deps.StartDestroy(self, r.repo, args, "0s"); err != nil {
				lr.logOnce("could not remove " + filepath.Base(r.path) + ": " + err.Error())
			}
		}
	}
}

// HasRoom tells whether a new run may start: fewer than max_open busy runs
// and max_waiting open PRs.
func (e *Entry) HasRoom(l config.LoopConfig) bool {
	if e.Asked > 0 {
		// You asked for them by count. One starts at a time, so when a
		// start fails the rest are dropped before they make worktrees.
		return !slices.ContainsFunc(e.Runs, func(r *Run) bool { return r.Starting })
	}
	busy, waiting := 0, 0
	for _, run := range e.Runs {
		if !run.Free {
			busy++
		}
		if run.Waiting() {
			waiting++
		}
	}
	return busy < l.MaxOpenCount() && waiting < l.MaxWaitingCount()
}

// CancelPending drops the waiting run and any further runs asked for by count.
func (e *Entry) CancelPending() {
	e.Due, e.Asked, e.DueAgent = false, 0, Agent{}
}

// prepare picks the run's branch and worktree and writes its prompt.
func (lr *Runner) prepare(d Def, e *Entry, now time.Time) (Start, error) {
	if !e.DueAgent.IsZero() {
		d = d.WithAgent(e.DueAgent)
		e.DueAgent = Agent{}
		if err := d.CheckAgent(); err != nil {
			return Start{}, err
		}
	}

	base := "loop-" + d.Name + "-" + now.Format("0102-1504")
	short, path := RunName(d.Cfg.WorktreeRoot(d.Repo), base, e.Runs)
	if short == "" {
		return Start{}, fmt.Errorf("%s already exists", config.Tilde(path))
	}
	prompt, err := Prompt(d, e, LoadHistory(d.Key()))
	if err != nil {
		return Start{}, err
	}
	run := &Run{Branch: d.Cfg.BranchPrefix + short, Path: path, Started: now, Starting: true}
	return Start{Def: d, Run: run, Prompt: prompt}, nil
}

// RunName is the branch name and worktree for a run: base, or base-2,
// base-3, ... when a run that started in the same minute has it. It is ""
// when they are all taken.
func RunName(root, base string, runs []*Run) (string, string) {
	path := ""
	for i := 1; i <= 999; i++ {
		short := base
		if i > 1 {
			short = fmt.Sprintf("%s-%d", base, i)
		}
		path = filepath.Join(root, config.Slugify(short, 60))
		taken := config.DirExists(path)
		for _, run := range runs {
			taken = taken || RunID(run.Branch) == short || config.SamePath(run.Path, path)
		}
		if !taken {
			return short, path
		}
	}
	return "", path
}

// start makes the run's worktree and starts its agent, like `hagos
// "<prompt>"` in a terminal: through your login shell, so prepare commands
// find your tools.
func (lr *Runner) start(s Start) {
	short := RunID(s.Run.Branch)
	args := s.Args(lr.deps.Session)
	fmt.Printf("%s  loop %s: starting %s\n", time.Now().Format("15:04:05"), s.Def.Key(), short)
	var buf bytes.Buffer
	cmd := config.HagosInShell(args)
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	log := strings.TrimSpace(config.ShellNoise.ReplaceAllString(buf.String(), ""))
	why, out := config.StartError(log)

	var failed *RunEvent
	_ = Update(func(st *State) {
		e := st.Entry(s.Def.Key())
		for i, run := range e.Runs {
			if run.Branch != s.Run.Branch {
				continue
			}
			run.Starting = false
			if err != nil {
				// The result says why, also while the worktree is left
				// for you to look at, so loop list and the next run see it.
				run.Free = true
				run.Result = "Result: none\nCould not start: " + why
				if out != "" {
					run.Result += "\n\n" + out
				}
				SaveResult(s.Def.Key(), run, run.Result)
				ev := BuildRunEvent(s.Def, run, run.Result, lr.deps.ReadTaskJSON)
				failed = &ev
				if e.Asked > 0 {
					// The other asked runs would fail the same way, each
					// with a worktree left behind.
					e.CancelPending()
				}
				if !config.DirExists(run.Path) {
					e.Runs = slices.Delete(e.Runs, i, i+1)
				}
			}
			return
		}
	})
	if failed != nil && lr.deps.EmitRunEvent != nil {
		lr.deps.EmitRunEvent(*failed)
	}
	if err != nil {
		fmt.Printf("%s  loop %s: could not start: %v\n%s\n", time.Now().Format("15:04:05"), s.Def.Key(), err, log)
		if lr.deps.Tell != nil {
			lr.deps.Tell("Loop "+s.Def.Name+" could not start", why, "Ping", "")
		}
		return
	}
	if lr.deps.Tell != nil {
		lr.deps.Tell("Loop "+s.Def.Name+" started", s.Def.Repo.Name+" · "+s.Run.Branch, "", filepath.Base(s.Run.Path))
	}
}

// Args are the Hagos arguments that start the run: here, on its branch,
// with the loop's label, harness, model and effort.
func (s Start) Args(session string) []string {
	args := []string{"--repo", s.Def.Repo.Primary, "--on", "local", "-b", RunID(s.Run.Branch), "--no-ship"} // the loop's prompt says how to end
	args = append(args, "--label", LabelKey+"="+s.Def.Key())
	args = append(args, s.Def.Loop.AgentArgs()...)
	if session != "" {
		args = append(args, "--session", session)
	}
	return append(args, "--", s.Prompt)
}

// claimPrompt asks a run to say what it works on. All runs of a loop have the
// same prompt, so without it they look the same in the list of agents.
const claimPrompt = "\n\nAs soon as you know what you will work on, and before you change anything, claim it in one short line: `hagos loop claim \"Issue #12: fix the login\"`. The user sees that line in the list of agents, so say what this run does, not what the loop is for. Claim again if you change to something else."

// RunNote starts what Prompt adds after the loop's own prompt.
const RunNote = "This is a run of the loop"

// Prompt is the loop's prompt plus what Hagos tells every run: what
// earlier runs found, their open PRs, and how to end.
func Prompt(d Def, e *Entry, history []Result) (string, error) {
	prompt, err := d.Loop.PromptText()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(prompt)
	fmt.Fprintf(&b, "\n\n---\n\n"+RunNote+" %q, which Hagos starts %s.", d.Name, d.Loop.Schedule())
	if len(history) > 0 {
		b.WriteString(" What earlier runs found, newest first:\n")
		for _, r := range history[:min(len(history), loopPromptRuns)] {
			fmt.Fprintf(&b, "\n### %s (%s", r.Started.Format("2006-01-02 15:04"), r.Branch)
			if r.PR != "" {
				b.WriteString(", ")
				b.WriteString(r.PR)
				b.WriteString(prEnd(r))
			}
			fmt.Fprintf(&b, ")\n\n%s\n", strings.TrimSpace(r.Text))
		}
	}
	var open []string
	for _, run := range e.Runs {
		if run.Waiting() {
			open = append(open, "- "+run.PR)
		}
	}
	for _, r := range history {
		// Open when last looked at, and its run is gone.
		if r.PRState == "OPEN" && !slices.Contains(open, "- "+r.PR) && !slices.ContainsFunc(e.Runs, func(run *Run) bool { return run.Branch == r.Branch }) {
			open = append(open, "- "+r.PR)
		}
	}
	if len(open) > 0 {
		fmt.Fprintf(&b, "\n\nThese PRs from earlier runs are still open. Do not do the same work again:\n%s", strings.Join(open, "\n"))
	}
	b.WriteString(endedPRs(history, time.Now()))
	b.WriteString(claimPrompt)
	if Together(d, e) {
		b.WriteString(" Other runs of this loop may work at the same time as you, each in its own worktree. The command prints what they took before you. If one of them took the same thing, pick something else and claim that.")
	}
	fmt.Fprintf(&b, "\n\nWhen you are done, write the result of this run to %s. The first line is `Result: pr` (you opened a PR), `Result: report` or `Result: nothing` (there was nothing to do). Then a few short lines: what you did, and what you looked at and left alone, and why. The next runs read it, so they do not look at the same things again.", ResultFile)
	switch d.ShipMode() {
	case "false":
		b.WriteString("\n\nThis run is a report: change no code and open no PR. Write the report as the result (`Result: report`), and stop.")
	default:
		ship := "hagos ship"
		if d.ShipMode() == "draft" {
			ship += " --draft"
		}
		fmt.Fprintf(&b, "\n\nIf you changed code: commit it, write the result, then open the PR with `%s`. If there is nothing to do: write the result, then run `hagos destroy` to remove this worktree.", ship)
	}
	return b.String(), nil
}

// Together tells whether a new run may work at the same time as other runs
// of the loop: one is busy, more are asked for, or max_open allows it.
func Together(d Def, e *Entry) bool {
	if e.Asked > 1 || d.Loop.MaxOpenCount() > 1 {
		return true
	}
	return slices.ContainsFunc(e.Runs, func(r *Run) bool { return !r.Free })
}

// RunNow makes a run due; it waits in the queue for room. With a
// count, that many runs start one after another, also when the loop is
// full (max_open, max_waiting). It says what happens next.
func RunNow(d Def, count int) (string, error) {
	return runNow(d, count, Agent{})
}

// RunNowWithAgent is the phone's Run now. The choice stays with the
// waiting run until it starts or is cancelled.
func RunNowWithAgent(d Def, agent Agent) (string, error) {
	if !agent.IsZero() {
		if err := d.WithAgent(agent).CheckAgent(); err != nil {
			return "", err
		}
	}
	return runNow(d, 0, agent)
}

func runNow(d Def, count int, agent Agent) (string, error) {
	if !d.Loop.IsOn() {
		return "", fmt.Errorf("%s is off; turn it on with hagos loop add %s", d.Key(), d.Key())
	}
	if p := d.Problem(); p != "" {
		return "", fmt.Errorf("%s: %s", d.Key(), p)
	}
	if name, here, _ := d.Machine(); !here {
		return "", fmt.Errorf("%s runs on %s, not here: hagos --on %s loop run %s", d.Key(), config.FirstNonEmpty(name, "the machine whose config.toml has it"), config.FirstNonEmpty(name, "<machine>"), d.Name)
	}
	var room, conflict bool
	err := Update(func(st *State) {
		e := st.Entry(d.Key())
		// There is only one waiting run. A retry can share it, but a
		// second request must not change the first one's agent.
		if e.Due && e.DueAgent != agent {
			conflict = true
			return
		}
		e.Due = true
		e.DueAgent = agent
		e.Asked += count
		room = e.HasRoom(d.Loop)
	})
	switch {
	case err != nil:
		return "", err
	case conflict:
		return "", fmt.Errorf("%s already has a run waiting with different agent settings. Try again after it starts", d.Key())
	case count == 1:
		return d.Key() + " goes in the queue and starts when this machine has room, also when the loop is full (hagos queue).", nil
	case count > 1:
		return fmt.Sprintf("%d runs of %s go in the queue, one after another, and start when this machine has room, also when the loop is full (hagos queue).", count, d.Key()), nil
	case room:
		return d.Key() + " goes in the queue and starts when this machine has room (hagos queue).", nil
	}
	return d.Key() + " is full, so it starts as soon as there is room.", nil
}

// OnceLoop is the loop name of r for one run that is not part of the
// loop: a loop of r, also when it is off, or else the template
// ~/.config/hagos/loops/<name>.md. Nothing is added to the config.
func OnceLoop(r *git.Repo, name string) (Def, error) {
	return onceLoop(r, name, false)
}

// OnceTemplate selects the shared template even if the repo has an
// unrelated loop with the same name. Keep overrides for this file.
func OnceTemplate(r *git.Repo, name string) (Def, error) {
	return onceLoop(r, name, true)
}

func onceLoop(r *git.Repo, name string, template bool) (Def, error) {
	if name == "" || config.Slugify(name, 30) != name {
		return Def{}, fmt.Errorf("%q is not a loop name: lowercase letters, digits and dashes", name)
	}
	cfg, err := config.Load(r)
	if err != nil {
		return Def{}, err
	}
	l, ok := cfg.Loops[name]
	path := TemplatePath(name)
	if template {
		ok = l.PromptFile != "" && config.SamePath(l.PromptPath(), path)
	}
	if !ok {
		if _, err := os.Stat(path); err != nil {
			if template {
				return Def{}, fmt.Errorf("cannot open template %s: %w", name, err)
			}
			msg := fmt.Sprintf("%s has no loop called %s, and there is no template %s", r.Name, name, config.Tilde(path))
			if names := TemplateNames(); len(names) > 0 {
				msg += "; the templates are " + strings.Join(names, ", ")
			}
			return Def{}, errors.New(msg)
		}
		l = config.LoopConfig{PromptFile: filepath.Join("loops", name+".md")}
		l.ApplyTemplate()
	}
	if l.TemplateErr() != "" {
		return Def{}, errors.New(l.TemplateErr())
	}
	if l.Prompt == "" && l.PromptFile == "" {
		return Def{}, fmt.Errorf("%s/%s has no prompt", r.Name, name)
	}
	return Def{Repo: r, Cfg: cfg, Name: name, Loop: l}, nil
}

// OnceArgs are the Hagos arguments for one run of d that the loop does
// not keep track of: a new worktree with the loop's prompt, harness, model
// and effort, on the loop's machine, else where new work goes. It has no
// results of earlier runs, and writes none.
func OnceArgs(d Def, now time.Time) ([]string, error) {
	prompt, err := OncePrompt(d)
	if err != nil {
		return nil, err
	}
	// An explicit -b reopens an existing worktree. Stay distinct from
	// scheduled runs and other one-offs, including ones still in the queue.
	var suffix [5]byte
	_, _ = rand.Read(suffix[:])
	short := fmt.Sprintf("loop-%s-%s-%x", d.Name, now.Format("0102-1504"), suffix)
	// The repo's name, not its path: the run may go to another machine. A
	// repo outside repos_dirs is not found by name, so it gets its path.
	repo := d.Repo.Name
	if d.Repo.Primary != "" {
		if r, err := config.FindRepoByName(d.Cfg, repo); err != nil || !config.SamePath(r.Primary, d.Repo.Primary) {
			repo = d.Repo.Primary
		}
	}
	args := []string{"--repo", repo, "-b", short, "--no-ship", "--label", LabelKey + "=" + d.Key()} // the prompt says how to end
	if d.Loop.Machine != "" {
		args = append(args, "--on", d.Loop.Machine)
	}
	args = append(args, d.Loop.AgentArgs()...)
	return append(args, "--", prompt), nil
}

// OncePrompt is the loop's prompt plus how a run once ends.
func OncePrompt(d Def) (string, error) {
	prompt, err := d.Loop.PromptText()
	if err != nil {
		return "", err
	}
	if prompt == "" {
		return "", fmt.Errorf("%s has an empty prompt", d.Key())
	}
	var b strings.Builder
	b.WriteString(prompt)
	fmt.Fprintf(&b, "\n\n---\n\nThis is one run of the loop %q, started by hand. Hagos does not run it again.", d.Name)
	b.WriteString(claimPrompt)
	switch d.ShipMode() {
	case "false":
		b.WriteString("\n\nThis run is a report: change no code and open no PR. Write the report as your answer, and stop.")
	default:
		ship := "hagos ship"
		if d.ShipMode() == "draft" {
			ship += " --draft"
		}
		fmt.Fprintf(&b, "\n\nIf you changed code: commit it, then open the PR with `%s`. If there is nothing to do: say so, and stop.", ship)
	}
	return b.String(), nil
}

// KeysError says the loop's table has more than on in it, so remove
// takes out settings of yours.
type KeysError struct{ Msg string }

func (e *KeysError) Error() string { return e.Msg }

// Turn is loop add and loop remove for r, and says what it did. Remove
// asks first (a *KeysError) when the table sets more, unless force.
func Turn(r *git.Repo, name string, on, force bool) (string, error) {
	unlock, err := config.LockHome()
	if err != nil {
		return "", err
	}
	defer unlock()
	cfg, err := config.Load(r)
	if err != nil {
		return "", err
	}
	key := r.Name + "/" + name
	l, ok := cfg.Loops[name]
	// Not a loop of the repo yet: a template in ~/.config/hagos/loops
	// makes one.
	templateFile := filepath.Join("loops", name+".md")
	_, noTemplate := os.Stat(filepath.Join(config.ConfigHome(), templateFile))
	if !ok && (!on || noTemplate != nil) {
		var has []string
		if names := config.SortedKeys(cfg.Loops); len(names) > 0 {
			has = append(has, "it has "+strings.Join(names, ", "))
		}
		if names := TemplateNames(); len(names) > 0 && on {
			has = append(has, "the templates in "+config.Tilde(filepath.Join(config.ConfigHome(), "loops"))+" are "+strings.Join(names, ", "))
		}
		if len(has) == 0 {
			return "", fmt.Errorf("%s has no loop called %s; make a template for it in %s (see https://github.com/haplydev/hagos/blob/main/docs/loops-and-queue.md#loops)", r.Name, name, config.Tilde(filepath.Join(config.ConfigHome(), templateFile)))
		}
		return "", fmt.Errorf("%s has no loop called %s; %s", r.Name, name, strings.Join(has, "; "))
	}

	h, err := readHome(r.Name)
	if err != nil {
		return "", err
	}
	table, parent := loopTable(r.Name, name)
	switch {
	case on && !ok:
		h.text = addTable(h.text, table, parent, "prompt_file = "+config.TOMLString(filepath.ToSlash(templateFile)))
	case on && l.IsOn():
		return fmt.Sprintf("%s is already on (%s)", key, l.Schedule()), nil
	case on:
		h.text = turnOnTable(h.text, table, parent)
	default:
		s, e, found := config.TableBounds(h.text, table)
		if !found {
			if l.IsOn() {
				return "", fmt.Errorf("%s is on in %s, which machine sync writes; take it out of the home config on the Mac that syncs", key, config.HubConfigFile)
			}
			return key + " is not on", nil
		}
		if more := loopKeys(h.text[s:e], r.Name, name); len(more) > 0 && !force {
			shown := table
			if h.own {
				shown = "loops." + config.TOMLKey(name)
			}
			return "", &KeysError{Msg: fmt.Sprintf("[%s] in %s also sets %s", shown, config.Tilde(h.path), strings.Join(more, ", "))}
		}
		h.text = config.RemoveTable(h.text, table)
	}
	if err := h.write(); err != nil {
		return "", err
	}
	path := h.path
	if cfg, err = config.Load(r); err != nil {
		return "", err
	}
	l, ok = cfg.Loops[name]
	if !on && !l.IsOn() {
		// A loop added later under the same name must not inherit a
		// waiting run or the agent picked for it. Keep results and PRs.
		if err := Update(func(st *State) {
			if e := st.Loops[key]; e != nil {
				e.CancelPending()
			}
		}); err != nil {
			if uerr := h.undo(); uerr != nil {
				return "", fmt.Errorf("could not clear pending runs of %s: %w. Restoring %s also failed: %v", key, err, config.Tilde(path), uerr)
			}
			return "", fmt.Errorf("%s was not removed because its pending runs could not be cleared: %w", key, err)
		}
	}

	// The commit an after-each-merge check saw last belongs to the loop as
	// it was: gone with it, and not there when it comes back, so turning
	// it on starts no run.
	forgetSeen(r, name)
	switch {
	case on && !l.IsOn():
		return "", fmt.Errorf("wrote %s, but %s is still off: check it with hagos config", config.Tilde(path), key)
	case !on && l.IsOn():
		return "", fmt.Errorf("took %s out of %s, but it is still on (from %s?)", key, config.Tilde(path), config.HubConfigFile)
	case !on && ok:
		return key + " is off", nil
	case !on:
		return key + " is removed", nil
	}
	msg := fmt.Sprintf("%s is on: %s", key, l.Schedule())
	d := Def{Repo: r, Cfg: cfg, Name: name, Loop: l}
	if p := d.Problem(); p != "" {
		msg += "\nIt cannot run yet: " + p
	} else if m, here, _ := d.Machine(); !here && m != "" {
		msg += fmt.Sprintf("\nIt runs on %s: hagos machine sync sends it there", m)
	}
	return msg, nil
}

// Choice is a loop `loop add` can turn on for a repo.
type Choice struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Template bool   `json:"template"` // from ~/.config/hagos/loops, not the repo's hagos.toml
}

// Choices lists the loops of r that are off, and the templates it has
// no loop for.
func Choices(r *git.Repo) ([]Choice, error) {
	cfg, err := config.Load(r)
	if err != nil {
		return nil, err
	}
	out := []Choice{}
	for _, name := range config.SortedKeys(cfg.Loops) {
		if l := cfg.Loops[name]; !l.IsOn() {
			out = append(out, Choice{Name: name, Schedule: l.Schedule()})
		}
	}
	for _, name := range TemplateNames() {
		if _, ok := cfg.Loops[name]; !ok {
			l := config.LoopConfig{PromptFile: filepath.Join("loops", name+".md")}
			l.ApplyTemplate()
			out = append(out, Choice{Name: name, Schedule: l.Schedule(), Template: true})
		}
	}
	slices.SortFunc(out, func(a, b Choice) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// turnOnTable sets on = true in the [table] table, or adds the table after
// [parent] (or at the end).
func turnOnTable(text, table, parent string) string {
	s, e, ok := config.TableBounds(text, table)
	if !ok {
		return addTable(text, table, parent, "on = true")
	}
	sec := text[s:e]
	strs := config.StringRanges(sec)
	for _, loc := range loopOnKey.FindAllStringIndex(sec, -1) {
		if !config.InString(strs, loc[0]) {
			return text[:s] + sec[:loc[0]] + "on = true" + sec[loc[1]:] + text[e:]
		}
	}
	h := config.HeaderLocs(sec)[0][1]
	return text[:s] + sec[:h] + "\non = true" + sec[h:] + text[e:]
}

// addTable adds [table] with body after the [parent] table and its
// subtables, or at the end.
func addTable(text, table, parent, body string) string {
	section := "[" + table + "]\n" + body
	if _, e, ok := config.TableBounds(text, parent); ok {
		if rest := text[e:]; strings.TrimSpace(rest) != "" {
			return text[:e] + "\n\n" + section + rest
		}
		return text[:e] + "\n\n" + section + "\n"
	}
	return config.ReplaceTable(text, table, section)
}

// TemplateNames lists the templates in ~/.config/hagos/loops.
func TemplateNames() []string {
	files, _ := os.ReadDir(filepath.Join(config.ConfigHome(), "loops"))
	names := []string{}
	for _, f := range files {
		if name, ok := strings.CutSuffix(f.Name(), ".md"); ok && !f.IsDir() && CheckName(name) == nil {
			names = append(names, name)
		}
	}
	return names
}

var loopOnKey = regexp.MustCompile(`(?m)^[ \t]*on[ \t]*=.*$`)

// loopKeys lists the keys other than on in a loop's table.
func loopKeys(section, repo, name string) []string {
	var raw struct {
		Repos map[string]struct {
			Loops map[string]map[string]any `toml:"loops"`
		} `toml:"repos"`
	}
	if _, err := toml.Decode(section, &raw); err != nil {
		return []string{"keys Hagos cannot read"}
	}
	var keys []string
	t := raw.Repos[repo].Loops[name]
	for _, k := range config.SortedKeys(t) {
		if k != "on" && (k != "prompt_file" || t[k] != "loops/"+name+".md") {
			keys = append(keys, k)
		}
	}
	return keys
}

// Pause pauses or resumes loop d in loops.json.
func Pause(d Def, pause bool) error {
	return Update(func(st *State) {
		e := st.Entry(d.Key())
		if pause && !e.Paused {
			e.PausedAt = time.Now()
		} else if !pause {
			e.PausedAt = time.Time{}
		}
		e.Paused = pause
	})
}

// PausedSince says when a loop was paused: "paused since 14:05" today,
// else "paused since Oct 31". Loops paused before Hagos kept the time
// are just "paused".
func (e *Entry) PausedSince(now time.Time) string {
	switch {
	case e.PausedAt.IsZero():
		return "paused"
	case e.PausedAt.YearDay() == now.YearDay() && e.PausedAt.Year() == now.Year():
		return "paused since " + e.PausedAt.Format("15:04")
	}
	return "paused since " + e.PausedAt.Format("Jan 2")
}

// FetchRows is `hagos loop list` on m.
func FetchRows(ctx context.Context, m fleet.Machine) ([]Row, error) {
	out, err := m.Output(ctx, nil, "loop", "list", "-o", "json")
	if err != nil {
		return nil, err
	}
	var rows []Row
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("%s: unexpected answer from hagos loop list (run hagos machine sync %s)", m.Name, m.Name)
	}
	return rows, nil
}

// Row is a loop as `loop list` and the phone app show it.
type Row struct {
	Key      string  `json:"key"`
	Name     string  `json:"name"`
	Repo     string  `json:"repo"`
	Owner    string  `json:"owner,omitempty"` // owner/repo, when the repo is on this machine
	Schedule string  `json:"schedule"`
	Next     string  `json:"next"` // in 1h12m, now, paused, off ...
	Paused   bool    `json:"paused"`
	On       bool    `json:"on"`
	Machine  string  `json:"machine,omitempty"` // in a hub's list
	CanRun   bool    `json:"can_run"`           // on, and this machine runs it
	Busy     int     `json:"busy"`              // runs that block the next one
	PRs      int     `json:"prs"`               // open PRs
	Unread   int     `json:"unread"`            // reports you have not read
	Today    string  `json:"today"`             // cost of the runs started today
	Week     string  `json:"week"`              // and in the last 7 days
	TodayUSD float64 `json:"today_usd"`         // the same two, as numbers
	WeekUSD  float64 `json:"week_usd"`
	Last     *Result `json:"last,omitempty"`
	LastKind string  `json:"last_kind,omitempty"`
	Skipped  string  `json:"skipped,omitempty"` // skipped 14:05: check failed (exit 1), when the check skipped the last time
	Harness  string  `json:"harness,omitempty"` // the loop's own harness, model and effort; "": the repo's, the harness's
	Model    string  `json:"model,omitempty"`
	Effort   string  `json:"effort,omitempty"`
}

// Rows builds loop summary rows for defs using cached run state and costs.
func Rows(defs []Def, costs *usage.CostCache) []Row {
	st := Load()
	now := time.Now()
	rows := []Row{}
	for _, d := range defs {
		e := st.Loops[d.Key()]
		if e == nil {
			e = &Entry{}
		}
		machine, here, _ := d.Machine()
		r := Row{Key: d.Key(), Name: d.Name, Repo: d.Repo.Name, Schedule: d.Loop.Schedule(), Paused: e.Paused, On: d.Loop.IsOn(), CanRun: d.CanRun(),
			Harness: d.Loop.HarnessName(), Model: d.Loop.Model, Effort: d.Loop.Effort}
		if d.Repo.Primary != "" {
			r.Owner = git.OwnerName(d.Repo.Primary)
		}
		switch {
		case !d.Loop.IsOn() && !d.Loop.IsHome():
			r.Next = "off (on = true in your config turns it on)"
		case !d.Loop.IsOn():
			r.Next = "off"
		case d.Problem() != "":
			r.Next = d.Problem()
		case !here:
			r.Next = "on " + config.FirstNonEmpty(machine, "the machine whose config has it")
		case e.Paused && e.Asked > 1:
			r.Next = fmt.Sprintf("%s, %d runs wait", e.PausedSince(now), e.Asked)
		case e.Paused && e.Due:
			r.Next = e.PausedSince(now) + ", one run waits"
		case e.Asked > 1:
			r.Next = fmt.Sprintf("%d runs in the queue", e.Asked)
		case e.Paused:
			r.Next = e.PausedSince(now)
		case e.Due && e.HasRoom(d.Loop):
			r.Next = "in the queue" // hagos queue
		case e.Due:
			r.Next = "waits for room"
		default:
			at := e.Next
			if at.IsZero() {
				at = d.Loop.Next(now, 0) // the watch service has not seen it yet
			}
			r.Next = "in " + config.ShortDuration(at.Sub(now))
			if d.Loop.Check != "" && !now.Before(at) {
				r.Next = "checks now" // the watch service runs the check
			}
		}
		r.Skipped = e.Skip(now)
		for _, run := range e.Runs {
			if !run.Free {
				r.Busy++
			}
			if run.OpenPR() {
				r.PRs++
			}
			if run.Unread() {
				r.Unread++
			}
		}
		h := LoadHistory(d.Key())
		if len(h) > 0 {
			last := h[0].ForOutput(costs)
			r.Last, r.LastKind = &last, ResultKind(h[0].Text)
		}
		today, week, ok := Cost(e, h, costs, now)
		r.Today, r.Week = usage.FormatUSD(today, ok), usage.FormatUSD(week, ok)
		r.TodayUSD, r.WeekUSD = config.RoundUSD(today), config.RoundUSD(week)
		rows = append(rows, r)
	}
	return rows
}

// Cost adds up what the loop's runs cost (Claude, Pi, and Antigravity logs, as in
// list): those started today, and in the last 7 days.
func Cost(e *Entry, history []Result, costs *usage.CostCache, now time.Time) (today, week float64, ok bool) {
	started := map[string]time.Time{}
	for _, r := range history {
		if r.Path != "" {
			started[r.Path] = r.Started
		}
	}
	for _, run := range e.Runs {
		started[run.Path] = run.Started
	}
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	for path, t := range started {
		if t.Before(now.Add(-7 * 24 * time.Hour)) {
			continue
		}
		usd, has := costs.WorktreeCost(path)
		if !has {
			continue
		}
		ok = true
		week += usd
		if !t.Before(midnight) {
			today += usd
		}
	}
	return today, week, ok
}

// HistoryOutput is `hagos loop show <loop> -o json`.
type HistoryOutput struct {
	Key    string   `json:"key"`
	Name   string   `json:"name"`
	Repo   string   `json:"repo"`
	GitHub string   `json:"github,omitempty"` // owner/name
	Runs   []Result `json:"runs"`             // the runs that ended, newest first
}

// ShowJSON prints the loop's whole history. Unlike Show, it marks
// nothing as read: a program asked, not you.
func ShowJSON(d Def) error {
	out := HistoryOutput{Key: d.Key(), Name: d.Name, Repo: d.Repo.Name, Runs: []Result{}}
	if d.Repo.Primary != "" {
		out.GitHub = git.RepoSlug(d.Repo.Primary)
	}
	costs := usage.LoadCostCache()
	for _, r := range LoadHistory(d.Key()) {
		out.Runs = append(out.Runs, r.ForOutput(costs))
	}
	costs.Save()
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// Show prints the reports of a loop you have not read, else its newest
// result, or all with --all. What it shows is read.
func Show(d Def, all bool, printMarkdown func(path string, data []byte)) error {
	h := LoadHistory(d.Key())
	if len(h) == 0 {
		fmt.Printf("%s has no results yet.\n", d.Key())
		return nil
	}
	if !all {
		unread := map[string]bool{}
		if e := Load().Loops[d.Key()]; e != nil {
			for _, run := range e.Runs {
				if run.Unread() {
					unread[run.Branch] = true
				}
			}
		}
		if fresh := slices.DeleteFunc(slices.Clone(h), func(r Result) bool { return !unread[r.Branch] }); len(fresh) > 0 {
			h = fresh
		} else {
			h = h[:1]
		}
	}
	shown := map[string]bool{}
	for _, r := range h {
		shown[r.Branch] = true
	}
	MarkRead(func(key string, run *Run) bool { return key == d.Key() && shown[run.Branch] })
	var b strings.Builder
	for i, r := range h {
		if i > 0 {
			b.WriteString("\n---\n\n")
		}
		fmt.Fprintf(&b, "# %s · %s\n\n%s", d.Key(), r.Started.Format("2006-01-02 15:04"), r.Branch)
		if r.PR != "" {
			b.WriteString(" · ")
			b.WriteString(r.PR)
			b.WriteString(prEnd(r))
		}
		fmt.Fprintf(&b, "\n\n%s\n", strings.TrimSpace(r.Text))
	}
	tmp, err := os.CreateTemp("", "hagos-loop-*.md")
	if err != nil {
		fmt.Print(b.String())
		return nil
	}
	defer os.Remove(tmp.Name())
	_, _ = tmp.WriteString(b.String())
	tmp.Close()
	if printMarkdown != nil {
		printMarkdown(tmp.Name(), []byte(b.String()))
	} else {
		fmt.Print(b.String())
	}
	return nil
}
