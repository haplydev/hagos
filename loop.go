package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/BurntSushi/toml"
)

// Loops are prompts the watch service runs on a timer, each run in a fresh
// worktree, like `agentctl "<prompt>"`. Runs never pile up:
//
//  1. A run is busy until it reaches free_at: its first turn ended (idle),
//     its PR is out (pr), or its worktree is gone (gone).
//  2. While max_open runs are busy, or max_waiting of the loop's PRs are
//     open, the next run waits. There is never more than one waiting run, so
//     a Mac that slept all night runs the loop once, not eight times.
//
// Each run writes what it found to .agentctl/loop-result.md. The watch
// service keeps the last results per loop, and the next runs get them in
// their prompt. See docs/loops-plan.md.

const (
	loopResultFile = ".agentctl/loop-result.md"
	loopHistoryMax = 20 // results kept per loop, and all of the last 7 days (for cost)
	loopPromptRuns = 5  // results of earlier runs in a run's prompt
	loopPRCheck    = 5 * time.Minute
)

// LoopConfig is one [repos.<name>.loops.<loop>] section.
type LoopConfig struct {
	Every      string   `toml:"every,omitempty"`       // a duration: 30m, 2h, 24h
	At         []string `toml:"at,omitempty"`          // times of day: ["09:00", "14:00"]
	Prompt     string   `toml:"prompt,omitempty"`      // what each run does
	PromptFile string   `toml:"prompt_file,omitempty"` // or the prompt from a file (relative to the config folder)
	Agent      string   `toml:"agent,omitempty"`       // default: the repo's agent
	Machine    string   `toml:"machine,omitempty"`     // the machine that runs it (default: the one whose config.toml has it)
	FreeAt     string   `toml:"free_at,omitempty"`     // idle, pr or gone (default: pr, idle for reports)
	MaxOpen    int      `toml:"max_open,omitempty"`    // busy runs (default 1)
	MaxWaiting int      `toml:"max_waiting,omitempty"` // open PRs from this loop (default 3)
	Ship       string   `toml:"ship,omitempty"`        // draft (default), true, or false: a report, no PR
	Backoff    bool     `toml:"backoff,omitempty"`     // run less often while it finds nothing
	On         *bool    `toml:"on,omitempty"`          // false turns it off; true turns on a loop of <repo>/.agentctl.toml

	home bool            // a home config (hub.toml or config.toml) has it, so it may run
	own  bool            // this machine's own config.toml has it
	mine map[string]bool // keys a home config set: the repo's .agentctl.toml does not change them
}

// applyLoops merges [loops.<loop>] key by key, so the home config can turn
// on (and change) a loop the repo's .agentctl.toml defines. Unlike other
// keys, yours win over the repo's: the repo file only suggests the loop.
func (c *Config) applyLoops(md toml.MetaData, p toml.Primitive) error {
	var loops map[string]map[string]toml.Primitive
	if err := md.PrimitiveDecode(p, &loops); err != nil {
		return err
	}
	if c.Loops == nil {
		c.Loops = map[string]LoopConfig{}
	}
	for _, name := range sortedKeys(loops) {
		if slugify(name, 30) != name {
			return fmt.Errorf("%s: a loop name is lower case letters, digits and dashes", name)
		}
		l := c.Loops[name]
		if err := l.apply(md, loops[name], c.layer == "local"); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		switch c.layer {
		case "hub":
			l.home = true
		case "own":
			l.home, l.own = true, true
		}
		c.Loops[name] = l
	}
	return nil
}

func (l *LoopConfig) apply(md toml.MetaData, raw map[string]toml.Primitive, repoFile bool) error {
	v := reflect.ValueOf(l).Elem()
	known := map[string]bool{}
	for i := 0; i < v.NumField(); i++ {
		key, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("toml"), ",")
		if key == "" {
			continue
		}
		known[key] = true
		p, ok := raw[key]
		if !ok || (repoFile && l.mine[key]) {
			continue
		}
		if !repoFile {
			if l.mine == nil {
				l.mine = map[string]bool{}
			}
			l.mine[key] = true
		}
		if key == "ship" { // "draft", or true / false
			var s any
			if err := md.PrimitiveDecode(p, &s); err != nil {
				return fmt.Errorf("ship: %w", err)
			}
			l.Ship = fmt.Sprint(s)
			continue
		}
		if err := md.PrimitiveDecode(p, v.Field(i).Addr().Interface()); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	for k := range raw {
		if !known[k] {
			return fmt.Errorf("unknown key %q", k)
		}
	}
	return l.check()
}

// check finds values that cannot work. What is missing (a prompt, when to
// run) is for problem: a loop in .agentctl.toml may leave that to you.
func (l LoopConfig) check() error {
	if l.Every != "" {
		if d, err := time.ParseDuration(l.Every); err != nil || d < time.Minute {
			return fmt.Errorf("every: %q is not a duration of a minute or more (like 30m, 2h, 24h)", l.Every)
		}
	}
	for _, at := range l.At {
		if _, err := time.Parse("15:04", at); err != nil {
			return fmt.Errorf("at: %q is not a time of day like 09:00", at)
		}
	}
	if l.Every != "" && len(l.At) > 0 {
		return errors.New("use every or at, not both")
	}
	if !slices.Contains([]string{"", "idle", "pr", "gone"}, l.FreeAt) {
		return fmt.Errorf("free_at: %q is not idle, pr or gone", l.FreeAt)
	}
	if !slices.Contains([]string{"", "draft", "true", "false"}, l.Ship) {
		return fmt.Errorf("ship: %q is not draft, true or false", l.Ship)
	}
	if l.MaxOpen < 0 || l.MaxWaiting < 0 {
		return errors.New("max_open and max_waiting cannot be negative")
	}
	return nil
}

// problem says why a loop that is on cannot run, or "".
func (l LoopConfig) problem() string {
	switch {
	case l.Prompt == "" && l.PromptFile == "":
		return "no prompt"
	case l.Every == "" && len(l.At) == 0:
		return "no every or at"
	}
	return ""
}

func (l LoopConfig) on() bool { return l.home && (l.On == nil || *l.On) }

// runsHere tells whether this machine runs the loop: the one it names, or
// else the one whose own config has it (a hub's config reaches every
// machine, and the loop must not run on all of them).
func (l LoopConfig) runsHere(cfg Config) bool {
	if l.Machine != "" {
		return localMachine(cfg).is(l.Machine)
	}
	return l.own
}

func (l LoopConfig) ship() string { return firstNonEmpty(l.Ship, "draft") }

func (l LoopConfig) freeAt() string {
	if l.FreeAt != "" {
		return l.FreeAt
	}
	if l.ship() == "false" {
		return "idle"
	}
	return "pr"
}

func (l LoopConfig) maxOpen() int {
	if l.MaxOpen > 0 {
		return l.MaxOpen
	}
	return 1
}

func (l LoopConfig) maxWaiting() int {
	if l.MaxWaiting > 0 {
		return l.MaxWaiting
	}
	return 3
}

func (l LoopConfig) schedule() string {
	if l.Every != "" {
		return "every " + l.Every
	}
	if len(l.At) > 0 {
		return "at " + strings.Join(l.At, ", ")
	}
	return "-"
}

// next is when the loop is due after from. With backoff, each run in a row
// that found nothing doubles the wait, up to 8 times every.
func (l LoopConfig) next(from time.Time, nothing int) time.Time {
	if l.Every != "" {
		d, _ := time.ParseDuration(l.Every)
		if l.Backoff {
			d *= time.Duration(1 << min(nothing, 3))
		}
		return from.Add(d)
	}
	var best time.Time
	for _, at := range l.At {
		t, err := time.Parse("15:04", at)
		if err != nil {
			continue
		}
		for day := 0; day <= 1; day++ {
			c := time.Date(from.Year(), from.Month(), from.Day()+day, t.Hour(), t.Minute(), 0, 0, from.Location())
			if c.After(from) && (best.IsZero() || c.Before(best)) {
				best = c
			}
		}
	}
	return best
}

// loopsState is what the watch service knows about the loops, in
// loops.json. The worktrees go away, so it is kept outside them.
type loopsState struct {
	Loops map[string]*loopEntry `json:"loops"` // by repo/loop
}

type loopEntry struct {
	Schedule string     `json:"schedule,omitempty"` // the schedule Next was worked out from
	Next     time.Time  `json:"next"`
	Due      bool       `json:"due,omitempty"` // a run waits for room
	Paused   bool       `json:"paused,omitempty"`
	Nothing  int        `json:"nothing,omitempty"` // runs in a row that found nothing (backoff)
	Runs     []*loopRun `json:"runs,omitempty"`
}

type loopRun struct {
	Branch   string    `json:"branch"`
	Path     string    `json:"path"`
	Started  time.Time `json:"started"`
	Starting bool      `json:"starting,omitempty"` // agentctl is still making the worktree
	Worked   bool      `json:"worked,omitempty"`   // its agent has been seen working
	Free     bool      `json:"free,omitempty"`     // reached free_at: no longer blocks the next run
	PR       string    `json:"pr,omitempty"`
	PROpen   bool      `json:"pr_open,omitempty"`
	Result   string    `json:"result,omitempty"` // the result file, as last copied
}

// waiting tells whether the run has an open PR, which counts against
// max_waiting.
func (r *loopRun) waiting() bool { return r.PR != "" && r.PROpen }

func loopsFile() string { return filepath.Join(stateDir(), "loops.json") }

func loadLoops() *loopsState {
	st := &loopsState{}
	if data, err := os.ReadFile(loopsFile()); err == nil {
		_ = json.Unmarshal(data, st)
	}
	if st.Loops == nil {
		st.Loops = map[string]*loopEntry{}
	}
	return st
}

// updateLoops changes loops.json under a lock: the watch service, destroys
// and `agentctl loop` all write it.
func updateLoops(f func(st *loopsState)) error {
	if err := os.MkdirAll(stateDir(), 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(stateDir(), "loops.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	st := loadLoops()
	f(st)
	data, _ := json.MarshalIndent(st, "", "  ")
	tmp := loopsFile() + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, loopsFile())
}

func (st *loopsState) entry(key string) *loopEntry {
	e := st.Loops[key]
	if e == nil {
		e = &loopEntry{}
		st.Loops[key] = e
	}
	return e
}

// loopResult is one run's result in a loop's history.
type loopResult struct {
	Branch  string    `json:"branch"`
	Path    string    `json:"path,omitempty"` // the worktree; its agents' logs outlive it
	Started time.Time `json:"started"`
	PR      string    `json:"pr,omitempty"`
	Text    string    `json:"text"`
}

func loopHistoryFile(key string) string {
	return filepath.Join(stateDir(), "loops", key+".json")
}

func loadLoopHistory(key string) []loopResult {
	var h []loopResult
	if data, err := os.ReadFile(loopHistoryFile(key)); err == nil {
		_ = json.Unmarshal(data, &h)
	}
	return h
}

// saveLoopResult puts a run's result first in the history, in place of an
// earlier copy of the same run.
func saveLoopResult(key string, run *loopRun, text string) {
	h := slices.DeleteFunc(loadLoopHistory(key), func(r loopResult) bool { return r.Branch == run.Branch })
	h = append([]loopResult{{Branch: run.Branch, Path: run.Path, Started: run.Started, PR: run.PR, Text: text}}, h...)
	slices.SortStableFunc(h, func(a, b loopResult) int { return b.Started.Compare(a.Started) })
	week := time.Now().Add(-7 * 24 * time.Hour)
	for i := loopHistoryMax; i < len(h); i++ {
		if h[i].Started.Before(week) {
			h = h[:i]
			break
		}
	}
	data, _ := json.MarshalIndent(h, "", "  ")
	path := loopHistoryFile(key)
	if os.MkdirAll(filepath.Dir(path), 0o755) == nil {
		_ = os.WriteFile(path, append(data, '\n'), 0o644)
	}
}

// resultKind is the word after "Result:" on the first line: pr, report or
// nothing.
func resultKind(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.Trim(strings.ToLower(line), "#*` ") // agents dress it up: **Result: pr**
	if rest, ok := strings.CutPrefix(line, "result:"); ok {
		return strings.Trim(strings.TrimSpace(rest), "`*.")
	}
	return ""
}

// resultSummary is the result without its Result: line, on one line.
func resultSummary(text string) string {
	text = strings.TrimSpace(text)
	if resultKind(text) != "" {
		_, text, _ = strings.Cut(text, "\n")
	}
	return strings.Join(strings.Fields(text), " ")
}

const noResult = "Result: none\nThe run ended without writing a result."

func readLoopResult(worktree string) string {
	data, err := readIn(worktree, loopResultFile)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// loopRunRemoved runs before a worktree is removed (destroy, gc): when it
// is a loop's run, its result goes into the history.
func loopRunRemoved(worktree string) {
	if _, err := os.Stat(loopsFile()); err != nil {
		return
	}
	text := readLoopResult(worktree)
	_ = updateLoops(func(st *loopsState) {
		for key, e := range st.Loops {
			for i, run := range e.Runs {
				if samePath(run.Path, worktree) {
					saveLoopResult(key, run, firstNonEmpty(text, run.Result, noResult))
					e.Runs = slices.Delete(e.Runs, i, i+1)
					return
				}
			}
		}
	})
}

// loopDef is a loop with the repo it belongs to.
type loopDef struct {
	repo *Repo
	cfg  Config
	name string
	l    LoopConfig
}

func (d loopDef) key() string { return d.repo.Name + "/" + d.name }

// loopFinder finds the repos with loops, and remembers where repos are,
// since looking for them walks the repo folders.
type loopFinder struct {
	cfg     Config
	paths   map[string]string
	pathsAt time.Time
}

// loopRepoNames lists the repos whose home config has loops.
func loopRepoNames() []string {
	names := map[string]bool{}
	for _, f := range []string{hubConfigFile, "config.toml"} {
		var raw struct {
			Repos map[string]struct {
				Loops map[string]any `toml:"loops"`
			} `toml:"repos"`
		}
		if _, err := toml.DecodeFile(filepath.Join(configHome(), f), &raw); err != nil {
			continue
		}
		for name, rc := range raw.Repos {
			if len(rc.Loops) > 0 {
				names[name] = true
			}
		}
	}
	return sortedKeys(names)
}

// defs lists every loop of the repos the home config has loops for, plus
// those of extra (the repo you are in, for its .agentctl.toml loops).
func (lf *loopFinder) defs(extra *Repo) ([]loopDef, []error) {
	names := loopRepoNames()
	if len(names) == 0 && extra == nil {
		return nil, nil
	}
	if len(names) > 0 && (lf.paths == nil || time.Since(lf.pathsAt) > 5*time.Minute) {
		lf.paths = map[string]string{}
		for _, kr := range knownRepos(lf.cfg) {
			if _, ok := lf.paths[kr.Name]; !ok {
				lf.paths[kr.Name] = kr.Path
			}
		}
		lf.pathsAt = time.Now()
	}
	var repos []*Repo
	var errs []error
	for _, name := range names {
		if extra != nil && extra.Name == name {
			continue
		}
		path, ok := lf.paths[name]
		if !ok {
			errs = append(errs, fmt.Errorf("repo %s has loops, but it is not in %s", name, strings.Join(lf.cfg.ReposDirs, ", ")))
			continue
		}
		r, err := findRepo(path)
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
	var defs []loopDef
	for _, r := range repos {
		cfg, err := loadConfig(r)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, name := range sortedKeys(cfg.Loops) {
			defs = append(defs, loopDef{repo: r, cfg: cfg, name: name, l: cfg.Loops[name]})
		}
	}
	return defs, errs
}

// loopRunner is the watch service's part: it starts runs when they are due
// and there is room, follows them, and keeps their results.
type loopRunner struct {
	a       *app
	finder  loopFinder
	prCheck time.Time
	errs    map[string]bool // problems already logged
}

func newLoopRunner(a *app) *loopRunner {
	return &loopRunner{a: a, finder: loopFinder{cfg: a.cfg}, errs: map[string]bool{}}
}

func (lr *loopRunner) logOnce(msg string) {
	if !lr.errs[msg] {
		lr.errs[msg] = true
		fmt.Printf("%s  loops: %s\n", time.Now().Format("15:04:05"), msg)
	}
}

type loopStart struct {
	def    loopDef
	run    *loopRun
	prompt string
}

func (lr *loopRunner) tick(wss []Workspace, agents []Agent) {
	defs, errs := lr.finder.defs(nil)
	for _, err := range errs {
		lr.logOnce(err.Error())
	}
	var mine []loopDef
	for _, d := range defs {
		if d.l.on() && d.l.runsHere(d.cfg) {
			if p := d.l.problem(); p != "" {
				lr.logOnce(d.key() + ": " + p + ", so it does not run")
				continue
			}
			mine = append(mine, d)
		}
	}
	if len(mine) == 0 {
		return
	}

	// What the agents in each worktree do.
	pathOf := map[string]string{}
	for _, w := range wss {
		if w.Worktree != nil {
			pathOf[w.WorkspaceID] = w.Worktree.CheckoutPath
		}
	}
	type activity struct{ agents, busy, working int }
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
			if samePath(p, path) {
				return *a
			}
		}
		return activity{}
	}

	// PRs are looked up outside the lock: gh is slow.
	prs := map[string]*pullRequest{}
	if time.Since(lr.prCheck) > loopPRCheck {
		lr.prCheck = time.Now()
		for _, e := range loadLoops().Loops {
			for _, run := range e.Runs {
				if !run.Starting && dirExists(run.Path) {
					if pr := findPR(run.Path, run.Branch); pr != nil {
						prs[run.Branch] = pr
					}
				}
			}
		}
	}

	var starts []loopStart
	type note struct{ title, body, target string }
	var notes []note
	now := time.Now()
	_ = updateLoops(func(st *loopsState) {
		for _, d := range mine {
			key, l := d.key(), d.l
			e := st.entry(key)
			if sched := l.schedule() + fmt.Sprintf(" backoff=%v", l.Backoff); e.Schedule != sched || e.Next.IsZero() {
				e.Schedule, e.Next = sched, l.next(now, e.Nothing)
			}

			var keep []*loopRun
			for _, run := range e.Runs {
				if run.Starting && now.Sub(run.Started) > 30*time.Minute {
					run.Starting = false // the watch service stopped while it started
				}
				if run.Starting {
					keep = append(keep, run)
					continue
				}
				if !dirExists(run.Path) {
					// Removed without agentctl, which keeps the result itself.
					saveLoopResult(key, run, firstNonEmpty(run.Result, noResult))
					continue
				}
				if pr := prs[run.Branch]; pr != nil {
					run.PR, run.PROpen = pr.URL, pr.State == "OPEN"
				}
				if text := readLoopResult(run.Path); text != "" && text != run.Result {
					first := run.Result == ""
					run.Result = text
					saveLoopResult(key, run, text)
					kind := resultKind(text)
					if first {
						if kind == "nothing" {
							e.Nothing++
						} else {
							e.Nothing = 0
						}
					}
					if first && kind != "nothing" {
						notes = append(notes, note{"Loop " + d.name + ": " + firstNonEmpty(kind, "done"), truncate(resultSummary(text), 120), filepath.Base(run.Path)})
					}
				}
				a := activityOf(run.Path)
				if a.working > 0 {
					run.Worked = true
				}
				if !run.Free {
					switch l.freeAt() {
					case "idle":
						run.Free = run.Result != "" || (run.Worked && a.agents > 0 && a.busy == 0)
					case "pr":
						run.Free = run.PR != "" || resultKind(run.Result) == "nothing"
					}
					// An agent that is gone (closed, crashed) does no more
					// work; only gone waits for the worktree itself.
					if l.freeAt() != "gone" && a.agents == 0 && now.Sub(run.Started) > 2*time.Minute {
						run.Free = true
					}
				}
				keep = append(keep, run)
			}
			e.Runs = keep

			if !e.Paused && !now.Before(e.Next) {
				e.Due = true
				e.Next = l.next(now, e.Nothing)
			}
			if !e.Due || !e.hasRoom(l) {
				continue
			}
			s, err := lr.prepare(d, e, now)
			if err != nil {
				e.Due = false
				notes = append(notes, note{"Loop " + d.name + " could not start", err.Error(), ""})
				continue
			}
			e.Due = false
			e.Runs = append(e.Runs, s.run)
			starts = append(starts, s)
		}
	})
	for _, n := range notes {
		lr.a.tell(n.title, n.body, "Glass", n.target)
	}
	for _, s := range starts {
		go lr.start(s)
	}
}

// hasRoom tells whether a new run may start: fewer than max_open busy runs
// and max_waiting open PRs.
func (e *loopEntry) hasRoom(l LoopConfig) bool {
	busy, waiting := 0, 0
	for _, run := range e.Runs {
		if !run.Free {
			busy++
		}
		if run.waiting() {
			waiting++
		}
	}
	return busy < l.maxOpen() && waiting < l.maxWaiting()
}

// prepare picks the run's branch and worktree and writes its prompt.
func (lr *loopRunner) prepare(d loopDef, e *loopEntry, now time.Time) (loopStart, error) {
	short := "loop-" + d.name + "-" + now.Format("0102-1504")
	path := filepath.Join(d.cfg.worktreeRoot(d.repo), slugify(short, 60))
	if _, err := os.Stat(path); err == nil {
		return loopStart{}, fmt.Errorf("%s already exists", tilde(path))
	}
	prompt, err := loopPrompt(d, e, loadLoopHistory(d.key()))
	if err != nil {
		return loopStart{}, err
	}
	run := &loopRun{Branch: d.cfg.BranchPrefix + short, Path: path, Started: now, Starting: true}
	return loopStart{def: d, run: run, prompt: prompt}, nil
}

// start makes the run's worktree and starts its agent, like `agentctl
// "<prompt>"` in a terminal: through your login shell, so prepare commands
// find your tools.
func (lr *loopRunner) start(s loopStart) {
	short := s.run.Branch[strings.LastIndex(s.run.Branch, "/")+1:]
	args := []string{"--repo", s.def.repo.Primary, "--on", "local", "-b", short}
	if s.def.l.Agent != "" {
		args = append(args, "--agent", s.def.l.Agent)
	}
	if lr.a.o.session != "" {
		args = append(args, "--session", lr.a.o.session)
	}
	args = append(args, "--", s.prompt)
	fmt.Printf("%s  loop %s: starting %s\n", time.Now().Format("15:04:05"), s.def.key(), short)
	var out bytes.Buffer
	cmd := agentctlInShell(args)
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	log := strings.TrimSpace(zleNoise.ReplaceAllString(out.String(), ""))

	_ = updateLoops(func(st *loopsState) {
		e := st.entry(s.def.key())
		for i, run := range e.Runs {
			if run.Branch != s.run.Branch {
				continue
			}
			run.Starting = false
			if err != nil {
				run.Free = true
				if !dirExists(run.Path) {
					saveLoopResult(s.def.key(), run, "Result: none\nCould not start: "+lastLine(log))
					e.Runs = slices.Delete(e.Runs, i, i+1)
				}
			}
			return
		}
	})
	if err != nil {
		fmt.Printf("%s  loop %s: could not start: %v\n%s\n", time.Now().Format("15:04:05"), s.def.key(), err, log)
		lr.a.tell("Loop "+s.def.name+" could not start", lastLine(log), "Ping", "")
		return
	}
	lr.a.tell("Loop "+s.def.name+" started", s.def.repo.Name+" · "+s.run.Branch, "", filepath.Base(s.run.Path))
}

// loopPrompt is the loop's prompt plus what agentctl tells every run: what
// earlier runs found, their open PRs, and how to end.
func loopPrompt(d loopDef, e *loopEntry, history []loopResult) (string, error) {
	prompt := d.l.Prompt
	if d.l.PromptFile != "" {
		path := expandHome(d.l.PromptFile)
		if !filepath.IsAbs(path) {
			path = filepath.Join(configHome(), path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("prompt_file: %w", err)
		}
		prompt = string(data)
	}
	var b strings.Builder
	b.WriteString(strings.TrimSpace(prompt))
	fmt.Fprintf(&b, "\n\n---\n\nThis is a run of the loop %q, which agentctl starts %s.", d.name, d.l.schedule())
	if len(history) > 0 {
		b.WriteString(" What earlier runs found, newest first:\n")
		for _, r := range history[:min(len(history), loopPromptRuns)] {
			fmt.Fprintf(&b, "\n### %s (%s", r.Started.Format("2006-01-02 15:04"), r.Branch)
			if r.PR != "" {
				b.WriteString(", ")
				b.WriteString(r.PR)
			}
			fmt.Fprintf(&b, ")\n\n%s\n", strings.TrimSpace(r.Text))
		}
	}
	var open []string
	for _, run := range e.Runs {
		if run.waiting() {
			open = append(open, "- "+run.PR)
		}
	}
	if len(open) > 0 {
		fmt.Fprintf(&b, "\n\nThese PRs from earlier runs are still open. Do not do the same work again:\n%s", strings.Join(open, "\n"))
	}
	fmt.Fprintf(&b, "\n\nWhen you are done, write the result of this run to %s. The first line is `Result: pr` (you opened a PR), `Result: report` or `Result: nothing` (there was nothing to do). Then a few short lines: what you did, and what you looked at and left alone, and why. The next runs read it, so they do not look at the same things again.", loopResultFile)
	switch d.l.ship() {
	case "false":
		b.WriteString("\n\nThis run is a report: change no code and open no PR. Write the report as the result (`Result: report`), and stop.")
	default:
		ship := "agentctl ship"
		if d.l.ship() == "draft" {
			ship += " --draft"
		}
		fmt.Fprintf(&b, "\n\nIf you changed code: commit it, write the result, then open the PR with `%s`. If there is nothing to do: write the result, then run `agentctl destroy` to remove this worktree.", ship)
	}
	return b.String(), nil
}

// loopCmd is `agentctl loop [list | show | run | pause | resume] [loop]`.
func (a *app) loopCmd(args []string) error {
	sub := "list"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	lf := &loopFinder{cfg: a.cfg}
	defs, errs := lf.defs(a.r)
	switch sub {
	case "list", "ls":
		for _, err := range errs {
			fmt.Fprintln(os.Stderr, "warning:", err)
		}
		return a.loopList(defs)
	case "show", "run", "pause", "resume":
	default:
		return errors.New("usage: agentctl loop [list | show <loop> [--all] | run <loop> | pause <loop> | resume <loop>]")
	}
	if len(args) != 1 {
		return fmt.Errorf("usage: agentctl loop %s <loop>", sub)
	}
	d, err := a.findLoop(defs, args[0])
	if err != nil {
		return err
	}
	switch sub {
	case "show":
		return loopShow(d, a.o.all)
	case "run":
		msg, err := runLoopNow(d)
		if err != nil {
			return err
		}
		fmt.Println(msg)
		return nil
	}
	if err := pauseLoop(d, sub == "pause"); err != nil {
		return err
	}
	fmt.Printf("%s %sd\n", d.key(), sub)
	return nil
}

// runLoopNow makes a run due; the watch service starts it when there is
// room. It says what happens next.
func runLoopNow(d loopDef) (string, error) {
	if !d.l.on() {
		return "", fmt.Errorf("%s is off; turn it on in %s with [repos.%s.loops.%s] on = true", d.key(), tilde(filepath.Join(configHome(), "config.toml")), d.repo.Name, d.name)
	}
	if p := d.l.problem(); p != "" {
		return "", fmt.Errorf("%s has %s", d.key(), p)
	}
	if !d.l.runsHere(d.cfg) {
		return "", fmt.Errorf("%s runs on %s, not here: agentctl --on %s loop run %s", d.key(), firstNonEmpty(d.l.Machine, "the machine whose config.toml has it"), firstNonEmpty(d.l.Machine, "<machine>"), d.name)
	}
	var room bool
	err := updateLoops(func(st *loopsState) {
		e := st.entry(d.key())
		e.Due = true
		room = e.hasRoom(d.l)
	})
	switch {
	case err != nil:
		return "", err
	case room:
		return d.key() + " starts within a minute.", nil
	}
	return d.key() + " is full, so it starts as soon as there is room.", nil
}

func pauseLoop(d loopDef, pause bool) error {
	return updateLoops(func(st *loopsState) { st.entry(d.key()).Paused = pause })
}

// findLoop finds a loop by name, or repo/name. The repo you are in wins.
func (a *app) findLoop(defs []loopDef, arg string) (loopDef, error) {
	repo, name, ok := strings.Cut(arg, "/")
	if !ok {
		repo, name = "", arg
	}
	var found []loopDef
	for _, d := range defs {
		if d.name == name && (repo == "" || d.repo.Name == repo) {
			found = append(found, d)
		}
	}
	if len(found) > 1 && a.r != nil {
		for _, d := range found {
			if d.repo.Name == a.r.Name {
				return d, nil
			}
		}
	}
	switch len(found) {
	case 0:
		return loopDef{}, fmt.Errorf("no loop called %s (agentctl loop list)", arg)
	case 1:
		return found[0], nil
	}
	return loopDef{}, fmt.Errorf("%s is in more than one repo; say which: %s/%s", name, found[0].repo.Name, name)
}

func (a *app) loopList(defs []loopDef) error {
	if len(defs) == 0 {
		fmt.Println("No loops. Add one to your config: [repos.<name>.loops.<loop>] with a prompt and every or at (see docs/loops-plan.md).")
		return nil
	}
	costs := loadCostCache()
	rows := loopRows(defs, costs)
	costs.save()
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "LOOP\tREPO\tSCHEDULE\tNEXT\tRUNS\tTODAY\t7 DAYS\tLAST RESULT")
	for _, r := range rows {
		var runs []string
		if r.Busy > 0 {
			runs = append(runs, fmt.Sprintf("%d busy", r.Busy))
		}
		if r.PRs > 0 {
			runs = append(runs, plural(r.PRs, "open PR"))
		}
		last := "-"
		if r.Last != nil {
			last = truncate(firstNonEmpty(r.LastKind, "?")+": "+resultSummary(r.Last.Text), 60)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Name, r.Repo, r.Schedule, r.Next, orDash(strings.Join(runs, ", ")), r.Today, r.Week, last)
	}
	return tw.Flush()
}

// loopRow is a loop as loop list and the phone app show it.
type loopRow struct {
	Key      string      `json:"key"`
	Name     string      `json:"name"`
	Repo     string      `json:"repo"`
	Schedule string      `json:"schedule"`
	Next     string      `json:"next"` // in 1h12m, now, paused, off ...
	Paused   bool        `json:"paused"`
	CanRun   bool        `json:"can_run"` // on, and this machine runs it
	Busy     int         `json:"busy"`    // runs that block the next one
	PRs      int         `json:"prs"`     // open PRs
	Today    string      `json:"today"`   // cost of the runs started today
	Week     string      `json:"week"`    // and in the last 7 days
	Last     *loopResult `json:"last,omitempty"`
	LastKind string      `json:"last_kind,omitempty"`
}

func loopRows(defs []loopDef, costs *costCache) []loopRow {
	st := loadLoops()
	now := time.Now()
	rows := []loopRow{}
	for _, d := range defs {
		e := st.Loops[d.key()]
		if e == nil {
			e = &loopEntry{}
		}
		r := loopRow{Key: d.key(), Name: d.name, Repo: d.repo.Name, Schedule: d.l.schedule(), Paused: e.Paused,
			CanRun: d.l.on() && d.l.problem() == "" && d.l.runsHere(d.cfg)}
		switch {
		case !d.l.on() && !d.l.home:
			r.Next = "off (on = true in your config turns it on)"
		case !d.l.on():
			r.Next = "off"
		case d.l.problem() != "":
			r.Next = d.l.problem()
		case !d.l.runsHere(d.cfg):
			r.Next = "on " + firstNonEmpty(d.l.Machine, "the machine whose config has it")
		case e.Paused && e.Due:
			r.Next = "paused, one run waits"
		case e.Paused:
			r.Next = "paused"
		case e.Due && e.hasRoom(d.l):
			r.Next = "now"
		case e.Due:
			r.Next = "waits for room"
		default:
			at := e.Next
			if at.IsZero() {
				at = d.l.next(now, 0) // the watch service has not seen it yet
			}
			r.Next = "in " + shortDuration(at.Sub(now))
		}
		for _, run := range e.Runs {
			if !run.Free {
				r.Busy++
			}
			if run.waiting() {
				r.PRs++
			}
		}
		h := loadLoopHistory(d.key())
		if len(h) > 0 {
			r.Last, r.LastKind = &h[0], resultKind(h[0].Text)
		}
		today, week, ok := loopCost(e, h, costs, now)
		r.Today, r.Week = formatUSD(today, ok), formatUSD(week, ok)
		rows = append(rows, r)
	}
	return rows
}

// loopCost adds up what the loop's runs cost (Claude and Pi logs, as in
// list): those started today, and in the last 7 days.
func loopCost(e *loopEntry, history []loopResult, costs *costCache, now time.Time) (today, week float64, ok bool) {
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
		usd, has := costs.worktreeCost(path)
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

// shortDuration is 3d, 5h12m or 42m.
func shortDuration(d time.Duration) string {
	d = d.Round(time.Minute)
	switch {
	case d >= 48*time.Hour:
		return strconv.Itoa(int(d.Hours()/24)) + "d"
	case d >= time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dm", max(int(d.Minutes()), 1))
}

// loopShow prints the newest result of a loop, or all with --all.
func loopShow(d loopDef, all bool) error {
	h := loadLoopHistory(d.key())
	if len(h) == 0 {
		fmt.Printf("%s has no results yet.\n", d.key())
		return nil
	}
	if !all {
		h = h[:1]
	}
	var b strings.Builder
	for i, r := range h {
		if i > 0 {
			b.WriteString("\n---\n\n")
		}
		fmt.Fprintf(&b, "# %s · %s\n\n%s", d.key(), r.Started.Format("2006-01-02 15:04"), r.Branch)
		if r.PR != "" {
			b.WriteString(" · ")
			b.WriteString(r.PR)
		}
		fmt.Fprintf(&b, "\n\n%s\n", strings.TrimSpace(r.Text))
	}
	tmp, err := os.CreateTemp("", "agentctl-loop-*.md")
	if err != nil {
		fmt.Print(b.String())
		return nil
	}
	defer os.Remove(tmp.Name())
	_, _ = tmp.WriteString(b.String())
	tmp.Close()
	printMarkdown(tmp.Name(), []byte(b.String()))
	return nil
}
