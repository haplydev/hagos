package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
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
//  2. While max_open runs are busy, or max_waiting of the loop's PRs and
//     unread reports are open, the next run waits. There is never more than
//     one waiting run, so a Mac that slept all night runs the loop once, not
//     eight times.
//
// Each run writes what it found to .agentctl/loop-result.md. The watch
// service keeps the last results per loop, and the next runs get them in
// their prompt. A report stays, worktree and all, until you have read it.
// See docs/loops-plan.md.

const (
	loopResultFile = ".agentctl/loop-result.md"
	loopHistoryMax = 20 // results kept per loop, and all of the last 7 days (for cost)
	loopPromptRuns = 5  // results of earlier runs in a run's prompt
	loopPRCheck    = 5 * time.Minute
	loopReportKeep = 24 * time.Hour // a read report's worktree goes this long after you read it
	// loopLabelKey is the --label every run gets, loop=<repo>/<loop>, so
	// list -o json and the events tell a run from work you started with
	// -b loop-x yourself.
	loopLabelKey = "loop"
)

// loopWeekdays are the names days takes, in the order of time.Weekday.
var loopWeekdays = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// LoopConfig is one [repos.<name>.loops.<loop>] section.
type LoopConfig struct {
	Every      string   `toml:"every,omitempty"`       // a duration: 30m, 2h, 24h
	At         []string `toml:"at,omitempty"`          // times of day: ["09:00", "14:00"]
	Days       []string `toml:"days,omitempty"`        // with at: the days it runs: ["sat"] (default: every day)
	Prompt     string   `toml:"prompt,omitempty"`      // what each run does
	PromptFile string   `toml:"prompt_file,omitempty"` // or the prompt from a file (relative to the config folder), which may hold the defaults (see applyTemplate)
	Harness    string   `toml:"harness,omitempty"`     // default: the repo's harness (old name: agent)
	Model      string   `toml:"model,omitempty"`       // provider/model, like --model (default: the harness's own)
	Effort     string   `toml:"effort,omitempty"`      // how hard it thinks, like --effort
	Machine    string   `toml:"machine,omitempty"`     // the machine or group that runs it (default: default_machine)
	FreeAt     string   `toml:"free_at,omitempty"`     // idle, pr or gone (default: pr, idle for reports)
	MaxOpen    int      `toml:"max_open,omitempty"`    // busy runs (default 1)
	MaxWaiting int      `toml:"max_waiting,omitempty"` // open PRs and unread reports from this loop (default 3)
	Ship       string   `toml:"ship,omitempty"`        // true (default): a ready PR, draft, or false: a report, no PR
	Backoff    bool     `toml:"backoff,omitempty"`     // run less often while it finds nothing
	On         *bool    `toml:"on,omitempty"`          // false turns it off; true turns on a loop of <repo>/.agentctl.toml

	home    bool            // a home config (hub.toml or config.toml) has it, so it may run
	own     bool            // this machine's own config.toml has it
	mine    map[string]bool // keys a home config set: the repo's .agentctl.toml does not change them
	set     map[string]bool // keys any config file set: the prompt file's defaults do not change them
	tmplErr string          // the prompt file's defaults cannot be read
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
	known := map[string]bool{"agent": true}
	// agent is the old name of harness. It is read as harness, so set and
	// mine keep track of one key; harness wins.
	if p, ok := raw["agent"]; ok {
		if _, both := raw["harness"]; !both {
			raw = maps.Clone(raw)
			raw["harness"] = p
		}
	}
	for i := 0; i < v.NumField(); i++ {
		key, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("toml"), ",")
		if key == "" {
			continue
		}
		known[key] = true
		p, ok := raw[key]
		if ok {
			if l.set == nil {
				l.set = map[string]bool{}
			}
			l.set[key] = true
		}
		if !ok || (repoFile && l.mine[key]) {
			continue
		}
		if !repoFile {
			if l.mine == nil {
				l.mine = map[string]bool{}
			}
			l.mine[key] = true
		}
		if key == "ship" { // true / false, or "draft"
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

// A prompt file can start with the loop's defaults, as TOML between +++
// lines, so one file is a template for loops in many repos:
//
//	+++
//	every = "72h"
//	max_waiting = 1
//	+++
//	Find and make small UX improvements...
//
// Keys a config file sets win. The agent only gets the prompt.
const frontMatter = "+++"

// splitFrontMatter splits a prompt file into its defaults and its prompt.
func splitFrontMatter(text string) (front, prompt string) {
	first, rest, _ := strings.Cut(text, "\n")
	if strings.TrimSpace(first) != frontMatter {
		return "", text
	}
	for i := 0; i < len(rest); {
		line, _, _ := strings.Cut(rest[i:], "\n")
		if strings.TrimSpace(line) == frontMatter {
			return rest[:i], strings.TrimPrefix(rest[i+len(line):], "\n")
		}
		i += len(line) + 1
	}
	return "", text // no closing line: all of it is the prompt
}

func (l LoopConfig) promptPath() string {
	path := expandHome(l.PromptFile)
	if !filepath.IsAbs(path) {
		path = filepath.Join(configHome(), path)
	}
	return path
}

// applyTemplate fills in the keys no config file set from the prompt
// file's defaults. A file that cannot be read is for the run to report.
func (l *LoopConfig) applyTemplate() {
	if l.PromptFile == "" {
		return
	}
	data, err := os.ReadFile(l.promptPath())
	if err != nil {
		return
	}
	front, _ := splitFrontMatter(string(data))
	if front == "" {
		return
	}
	t, err := parseTemplate(front)
	if err != nil {
		l.tmplErr = fmt.Sprintf("%s: %v", tilde(l.promptPath()), err)
		return
	}
	v, tv := reflect.ValueOf(l).Elem(), reflect.ValueOf(&t).Elem()
	for i := 0; i < v.NumField(); i++ {
		key, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("toml"), ",")
		// every and at are one choice: setting one replaces the template's other.
		if (key == "every" && l.set["at"]) || ((key == "at" || key == "days") && l.set["every"]) {
			continue
		}
		if t.set[key] && !l.set[key] {
			v.Field(i).Set(tv.Field(i))
		}
	}
}

// parseTemplate reads a prompt file's defaults.
func parseTemplate(front string) (LoopConfig, error) {
	var t LoopConfig
	var raw map[string]toml.Primitive
	md, err := toml.Decode(front, &raw)
	if err != nil {
		return t, err
	}
	for _, k := range []string{"prompt", "prompt_file", "on"} {
		if _, ok := raw[k]; ok {
			return t, fmt.Errorf("%s belongs in the config, not in the template", k)
		}
	}
	err = t.apply(md, raw, false)
	return t, err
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
	for _, day := range l.Days {
		if !slices.Contains(loopWeekdays, day) {
			return fmt.Errorf("days: %q is not one of %s", day, strings.Join(loopWeekdays, ", "))
		}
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

// harness is the loop's harness, "" for the repo's.
func (l LoopConfig) harness() string { return harnessName(l.Harness) }

// agentArgs are the agentctl arguments for the loop's harness, model and effort.
func (l LoopConfig) agentArgs() []string {
	var args []string
	if h := l.harness(); h != "" {
		args = append(args, "--harness", h)
	}
	if l.Model != "" {
		args = append(args, "--model", l.Model)
	}
	if l.Effort != "" {
		args = append(args, "--effort", l.Effort)
	}
	return args
}

// problem says why a loop that is on cannot run, or "".
func (l LoopConfig) problem() string {
	switch {
	case l.tmplErr != "":
		return l.tmplErr
	case l.Prompt == "" && l.PromptFile == "":
		return "no prompt"
	case l.Every == "" && len(l.At) == 0:
		return "no every or at"
	case len(l.Days) > 0 && len(l.At) == 0:
		return "days needs at"
	}
	return ""
}

func (l LoopConfig) on() bool { return l.home && (l.On == nil || *l.On) }

func (l LoopConfig) ship() string { return firstNonEmpty(l.Ship, "true") }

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
	if len(l.At) > 0 && len(l.Days) > 0 {
		return "at " + strings.Join(l.At, ", ") + " on " + strings.Join(l.Days, ", ")
	}
	if len(l.At) > 0 {
		return "at " + strings.Join(l.At, ", ")
	}
	return "-"
}

// next is when the loop is due after from. With backoff, each run in a row
// that found nothing doubles the wait, up to 8 times. An at loop skips times,
// so it stays on them.
func (l LoopConfig) next(from time.Time, nothing int) time.Time {
	steps := 1
	if l.Backoff {
		steps = 1 << min(nothing, 3)
	}
	if l.Every != "" {
		d, _ := time.ParseDuration(l.Every)
		return from.Add(d * time.Duration(steps))
	}
	for range steps {
		from = l.nextAt(from)
	}
	return from
}

// nextAt is the first of the at times after from, on a day the loop runs.
func (l LoopConfig) nextAt(from time.Time) time.Time {
	var best time.Time
	for _, at := range l.At {
		t, err := time.Parse("15:04", at)
		if err != nil {
			continue
		}
		for day := 0; day <= 7; day++ { // 7: the same day next week, when today's time has passed
			c := time.Date(from.Year(), from.Month(), from.Day()+day, t.Hour(), t.Minute(), 0, 0, from.Location())
			if len(l.Days) > 0 && !slices.Contains(l.Days, loopWeekdays[c.Weekday()]) {
				continue
			}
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
	Due      bool       `json:"due,omitempty"`   // a run waits for room
	Asked    int        `json:"asked,omitempty"` // runs asked for with loop run <loop> <n>, not started yet; they do not wait for max_open and max_waiting
	Paused   bool       `json:"paused,omitempty"`
	PausedAt time.Time  `json:"paused_at,omitzero"` // when you paused it
	Nothing  int        `json:"nothing,omitempty"`  // runs in a row that found nothing (backoff)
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
	Read     time.Time `json:"read,omitzero"`    // when you read its report
	Claim    string    `json:"claim,omitempty"`  // what it works on (agentctl loop claim), for the runs at the same time
	Claimed  time.Time `json:"claimed,omitzero"`
}

func (r *loopRun) openPR() bool { return r.PR != "" && r.PROpen }

// report tells whether the run ended with a report, which stays until you
// have read it.
func (r *loopRun) report() bool { return r.PR == "" && resultKind(r.Result) == "report" }

func (r *loopRun) unread() bool { return r.report() && r.Read.IsZero() }

// waiting tells whether the run waits for you: an open PR or an unread
// report. Those count against max_waiting.
func (r *loopRun) waiting() bool { return r.openPR() || r.unread() }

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

	// Worked out from the above for -o json, not kept in the history.
	ID      string  `json:"id,omitempty"`       // the run: loop-ux-1025-1415
	Result  string  `json:"result,omitempty"`   // pr, report, nothing or none: the Result: line of Text
	Body    string  `json:"body,omitempty"`     // Text without that line
	CostUSD float64 `json:"cost_usd,omitempty"` // what the run's sessions cost, at API prices
}

// loopRunID names one run of a loop: its branch without the prefix.
func loopRunID(branch string) string { return branch[strings.LastIndex(branch, "/")+1:] }

// forOutput fills in the fields -o json has.
func (r loopResult) forOutput(costs *costCache) loopResult {
	r.ID, r.Result, r.Body = loopRunID(r.Branch), firstNonEmpty(resultKind(r.Text), "none"), resultBody(r.Text)
	if r.Path != "" {
		if usd, ok := costs.worktreeCost(r.Path); ok {
			r.CostUSD = roundUSD(usd)
		}
	}
	return r
}

// loopRunEvent is the loop_run event of a run that ended with text.
func loopRunEvent(d loopDef, run *loopRun, text string) pluginEvent {
	ev := pluginEvent{Type: "loop_run", Machine: localName(), Repo: d.repo.Name, Worktree: filepath.Base(run.Path), Branch: run.Branch,
		Loop: &eventLoop{Key: d.key(), Name: d.name, Run: loopRunID(run.Branch), Result: firstNonEmpty(resultKind(text), "none"), Text: resultBody(text)},
	}
	if d.repo.Primary != "" {
		ev.Repo = firstNonEmpty(repoSlug(d.repo.Primary), ev.Repo)
	}
	if run.Path != "" {
		ev.Task = readTaskJSON(run.Path) // its labels, when the worktree is still there
	}
	if run.PR != "" {
		ev.PR = &eventPR{URL: run.PR}
		ev.PR.Number, _ = strconv.Atoi(run.PR[strings.LastIndex(run.PR, "/")+1:])
	}
	costs := loadCostCache()
	if usd, ok := costs.worktreeCost(run.Path); ok {
		ev.Loop.CostUSD = roundUSD(usd)
	}
	costs.save()
	return ev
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

// resultBody is the result without its Result: line.
func resultBody(text string) string {
	text = strings.TrimSpace(text)
	if resultKind(text) != "" {
		_, text, _ = strings.Cut(text, "\n")
	}
	return strings.TrimSpace(text)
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

// markLoopRead marks the unread reports of the runs that match as read, and
// says how many there were.
func markLoopRead(match func(key string, run *loopRun) bool) int {
	if _, err := os.Stat(loopsFile()); err != nil {
		return 0
	}
	n := 0
	_ = updateLoops(func(st *loopsState) {
		for key, e := range st.Loops {
			for _, run := range e.Runs {
				if run.unread() && match(key, run) {
					run.Read = time.Now()
					n++
				}
			}
		}
	})
	return n
}

// markLoopReadAt marks the report in worktree read: you went to it.
func markLoopReadAt(worktree string) {
	markLoopRead(func(_ string, run *loopRun) bool { return samePath(run.Path, worktree) })
}

// claimLoopWork saves what the loop run in worktree works on. It returns
// the loop and what the other runs of it took before, oldest first: runs
// that still work, or wait with an open PR. The state lock makes the first
// claim win; the later run sees it.
func claimLoopWork(worktree, what string) (string, []loopRun, error) {
	key, found := "", false
	var others []loopRun
	err := updateLoops(func(st *loopsState) {
		for k, e := range st.Loops {
			for _, run := range e.Runs {
				if !samePath(run.Path, worktree) {
					continue
				}
				key, found = k, true
				for _, o := range e.Runs {
					if o != run && o.Claim != "" && (!o.Free || o.waiting()) {
						others = append(others, *o)
					}
				}
				run.Claim, run.Claimed = what, time.Now()
				return
			}
		}
	})
	if err == nil && !found {
		err = fmt.Errorf("%s is not a run of a loop", tilde(worktree))
	}
	slices.SortFunc(others, func(a, b loopRun) int { return a.Claimed.Compare(b.Claimed) })
	return key, others, err
}

// runAt finds the loop run in worktree, or nil.
func (st *loopsState) runAt(worktree string) *loopRun {
	for _, e := range st.Loops {
		for _, run := range e.Runs {
			if samePath(run.Path, worktree) {
				return run
			}
		}
	}
	return nil
}

// A run that starts in the same minute as another gets -2, -3, ...
var loopBranch = regexp.MustCompile(`(?:^|/)loop-([a-z0-9-]+)-\d{4}-\d{4}(?:-\d{1,3})?$`)

// loopOfBranch is the loop that made the branch, or "".
func loopOfBranch(branch string) string {
	if m := loopBranch.FindStringSubmatch(branch); m != nil {
		return m[1]
	}
	return ""
}

// loopDef is a loop with the repo it belongs to.
type loopDef struct {
	repo *Repo // only Name is set when the repo is not on this machine
	cfg  Config
	name string
	l    LoopConfig
}

func (d loopDef) key() string { return d.repo.Name + "/" + d.name }

// machine says which machine runs the loop: machine, else the repo's
// default_machine, else the one whose own config.toml has it (a hub's
// config reaches every machine as hub.toml, and the loop must not run on
// all of them). A group is one of its machines, the same one every time,
// so the loop's history stays in one place. name is "" when that is
// another machine's config.toml.
func (d loopDef) machine() (name string, here bool, problem string) {
	spec := firstNonEmpty(d.l.Machine, d.cfg.DefaultMachine)
	lm := localMachine(d.cfg)
	switch {
	case spec == "" || spec == "local" || spec == "any":
		if d.l.own {
			return lm.Name, true, ""
		}
		return "", false, ""
	case lm.is(spec):
		return lm.Name, true, ""
	}
	if _, ok := d.cfg.Machines[spec]; ok {
		return spec, false, ""
	}
	group, takes := false, []string{}
	for _, n := range sortedKeys(d.cfg.Machines) {
		mc := d.cfg.Machines[n]
		if n == "local" || mc.Group != spec {
			continue
		}
		group = true
		if accepts(Machine{Name: n, Cfg: mc}, d.repo.Name, d.cfg) == "" {
			takes = append(takes, n)
		}
	}
	switch {
	case !group && !d.l.own:
		return spec, false, "" // the hub, maybe: a machine's hub.toml need not list it
	case !group:
		return "", false, fmt.Sprintf("machine %q is not a machine or group in [machines]", spec)
	case len(takes) == 0:
		return "", false, fmt.Sprintf("no machine in group %s takes %s", spec, d.repo.Name)
	}
	// Rendezvous hashing: adding or removing a machine moves only the loops
	// that land on it.
	var best uint64
	for _, n := range takes {
		h := fnv.New64a()
		h.Write([]byte(d.key() + "@" + n))
		if v := h.Sum64(); name == "" || v > best {
			name, best = n, v
		}
	}
	return name, lm.is(name), ""
}

// problem says why a loop that is on cannot run, or "".
func (d loopDef) problem() string {
	if p := d.l.problem(); p != "" {
		return p
	}
	_, here, p := d.machine()
	if p == "" && here && d.repo.Primary == "" {
		p = d.repo.Name + " is not in " + strings.Join(d.cfg.ReposDirs, ", ")
	}
	return p
}

// canRun tells whether this machine runs the loop now and then.
func (d loopDef) canRun() bool {
	_, here, _ := d.machine()
	return d.l.on() && here && d.problem() == ""
}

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
			// Its loops may run on another machine; problem says when
			// they should run here.
			repos = append(repos, &Repo{Name: name})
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
	a        *app
	finder   loopFinder
	prCheck  time.Time
	errs     map[string]bool // problems already logged
	away     map[string]bool // report runs seen without focus, so focusing them is reading
	removing map[string]bool // read reports a destroy was started for
}

func newLoopRunner(a *app) *loopRunner {
	return &loopRunner{a: a, finder: loopFinder{cfg: a.cfg}, errs: map[string]bool{}, away: map[string]bool{}, removing: map[string]bool{}}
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
		if _, here, p := d.machine(); !d.l.on() || (!here && p == "") {
			continue // another machine's
		}
		if p := d.problem(); p != "" {
			lr.logOnce(d.key() + ": " + p + ", so it does not run")
			continue
		}
		mine = append(mine, d)
	}
	if len(mine) == 0 {
		syncLoopQueue(nil, nil)
		return
	}
	// Due runs wait in the queue (queue.go) for their turn.
	mayStart := map[string]bool{}
	for _, it := range loadQueue().Items {
		if it.Loop != "" && it.Go {
			mayStart[it.Loop] = true
		}
	}
	wants := map[string]loopDef{} // due runs that wait for their turn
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

	// herdr marks the focused pane even when nobody looks at herdr, so a
	// report is read when you focus it (it was not focused before), or it
	// is focused with the terminal in front.
	inFront, frontKnown := false, false
	front := func() bool {
		if !frontKnown {
			inFront, frontKnown = terminalInFront(), true
		}
		return inFront
	}
	var starts []loopStart
	type note struct{ title, body, target string }
	var notes []note
	type removal struct{ repo, path string }
	var removes []removal
	var ended []pluginEvent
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
					if first {
						ended = append(ended, loopRunEvent(d, run, text))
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
						run.Free = run.PR != "" || slices.Contains([]string{"nothing", "report"}, resultKind(run.Result))
					}
					// An agent that is gone (closed, crashed) does no more
					// work; only gone waits for the worktree itself.
					if l.freeAt() != "gone" && a.agents == 0 && now.Sub(run.Started) > 2*time.Minute {
						run.Free = true
					}
				}
				if run.unread() && a.focused && (lr.away[run.Path] || front()) {
					run.Read = now
				}
				if !a.focused {
					lr.away[run.Path] = true
				}
				if run.report() && !run.Read.IsZero() && now.Sub(run.Read) > loopReportKeep && a.busy == 0 && !lr.removing[run.Path] {
					lr.removing[run.Path] = true
					removes = append(removes, removal{d.repo.Primary, run.Path})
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
			if !mayStart[key] {
				wants[key] = d // not its turn yet
				continue
			}
			started = append(started, key) // out of the queue, also when it fails
			s, err := lr.prepare(d, e, now)
			if err != nil {
				e.Due, e.Asked = false, 0
				notes = append(notes, note{"Loop " + d.name + " could not start", err.Error(), ""})
				continue
			}
			e.Asked = max(e.Asked-1, 0)
			e.Due = e.Asked > 0 // the next asked run goes in the queue again
			e.Runs = append(e.Runs, s.run)
			starts = append(starts, s)
		}
	})
	syncLoopQueue(wants, started)
	for _, n := range notes {
		lr.a.tell(n.title, n.body, "Glass", n.target)
	}
	for _, ev := range ended {
		emitEvent(ev)
	}
	for _, s := range starts {
		go lr.start(s)
	}
	if len(removes) > 0 {
		self, err := os.Executable()
		if err != nil {
			return
		}
		for _, r := range removes {
			args := []string{"destroy", r.path}
			if lr.a.o.session != "" {
				args = append(args, "--session", lr.a.o.session)
			}
			fmt.Printf("%s  loops: removing %s (you read its report a day ago)\n", time.Now().Format("15:04:05"), filepath.Base(r.path))
			if err := startDestroy(self, r.repo, args, "0s"); err != nil {
				lr.logOnce("could not remove " + filepath.Base(r.path) + ": " + err.Error())
			}
		}
	}
}

// syncLoopQueue makes the queue hold one item for each loop run in wants,
// and none for the other loops (started, skipped, paused, removed).
func syncLoopQueue(wants map[string]loopDef, started []string) {
	needs := func(st *queueState) bool {
		have := map[string]bool{}
		for _, it := range st.Items {
			if it.Loop == "" {
				continue
			}
			if _, ok := wants[it.Loop]; !ok || slices.Contains(started, it.Loop) {
				return true
			}
			have[it.Loop] = true
		}
		for key := range wants {
			if !have[key] && !slices.Contains(started, key) {
				return true
			}
		}
		return false
	}
	if !needs(loadQueue()) {
		return // most ticks: no write
	}
	_ = updateQueue(func(st *queueState) {
		have := map[string]bool{}
		st.Items = slices.DeleteFunc(st.Items, func(it *queueItem) bool {
			if it.Loop == "" {
				return false
			}
			_, ok := wants[it.Loop]
			gone := !ok || slices.Contains(started, it.Loop)
			have[it.Loop] = !gone
			return gone
		})
		for _, key := range sortedKeys(wants) {
			if have[key] || slices.Contains(started, key) {
				continue
			}
			d := wants[key]
			st.Last++
			st.Items = append(st.Items, &queueItem{ID: st.Last, Added: time.Now(), Repo: d.repo.Name, Primary: d.repo.Primary, Loop: key, Task: "loop " + d.name})
		}
	})
}

// hasRoom tells whether a new run may start: fewer than max_open busy runs
// and max_waiting open PRs.
func (e *loopEntry) hasRoom(l LoopConfig) bool {
	if e.Asked > 0 {
		// You asked for them by count. One starts at a time, so when a
		// start fails the rest are dropped before they make worktrees.
		return !slices.ContainsFunc(e.Runs, func(r *loopRun) bool { return r.Starting })
	}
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
	base := "loop-" + d.name + "-" + now.Format("0102-1504")
	short, path := loopRunName(d.cfg.worktreeRoot(d.repo), base, e.Runs)
	if short == "" {
		return loopStart{}, fmt.Errorf("%s already exists", tilde(path))
	}
	prompt, err := loopPrompt(d, e, loadLoopHistory(d.key()))
	if err != nil {
		return loopStart{}, err
	}
	run := &loopRun{Branch: d.cfg.BranchPrefix + short, Path: path, Started: now, Starting: true}
	return loopStart{def: d, run: run, prompt: prompt}, nil
}

// loopRunName is the branch name and worktree for a run: base, or base-2,
// base-3, ... when a run that started in the same minute has it. It is ""
// when they are all taken.
func loopRunName(root, base string, runs []*loopRun) (string, string) {
	path := ""
	for i := 1; i <= 999; i++ {
		short := base
		if i > 1 {
			short = fmt.Sprintf("%s-%d", base, i)
		}
		path = filepath.Join(root, slugify(short, 60))
		taken := dirExists(path)
		for _, run := range runs {
			taken = taken || loopRunID(run.Branch) == short || samePath(run.Path, path)
		}
		if !taken {
			return short, path
		}
	}
	return "", path
}

// start makes the run's worktree and starts its agent, like `agentctl
// "<prompt>"` in a terminal: through your login shell, so prepare commands
// find your tools.
func (lr *loopRunner) start(s loopStart) {
	short := loopRunID(s.run.Branch)
	args := s.args(lr.a.o.session)
	fmt.Printf("%s  loop %s: starting %s\n", time.Now().Format("15:04:05"), s.def.key(), short)
	var buf bytes.Buffer
	cmd := agentctlInShell(args)
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	log := strings.TrimSpace(zleNoise.ReplaceAllString(buf.String(), ""))
	why, out := startError(log)

	var failed *pluginEvent
	_ = updateLoops(func(st *loopsState) {
		e := st.entry(s.def.key())
		for i, run := range e.Runs {
			if run.Branch != s.run.Branch {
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
				saveLoopResult(s.def.key(), run, run.Result)
				ev := loopRunEvent(s.def, run, run.Result)
				failed = &ev
				if e.Asked > 0 {
					// The other asked runs would fail the same way, each
					// with a worktree left behind.
					e.Asked, e.Due = 0, false
				}
				if !dirExists(run.Path) {
					e.Runs = slices.Delete(e.Runs, i, i+1)
				}
			}
			return
		}
	})
	if failed != nil {
		emitEvent(*failed)
	}
	if err != nil {
		fmt.Printf("%s  loop %s: could not start: %v\n%s\n", time.Now().Format("15:04:05"), s.def.key(), err, log)
		lr.a.tell("Loop "+s.def.name+" could not start", why, "Ping", "")
		return
	}
	lr.a.tell("Loop "+s.def.name+" started", s.def.repo.Name+" · "+s.run.Branch, "", filepath.Base(s.run.Path))
}

// args are the agentctl arguments that start the run: here, on its branch,
// with the loop's label, harness, model and effort.
func (s loopStart) args(session string) []string {
	args := []string{"--repo", s.def.repo.Primary, "--on", "local", "-b", loopRunID(s.run.Branch), "--no-ship"} // the loop's prompt says how to end
	args = append(args, "--label", loopLabelKey+"="+s.def.key())
	args = append(args, s.def.l.agentArgs()...)
	if session != "" {
		args = append(args, "--session", session)
	}
	return append(args, "--", s.prompt)
}

// startError picks out why agentctl could not start a run: its error line
// (the last "agentctl: " line), and the few lines of output before it,
// where a failed prepare command says what went wrong. The last line alone
// is "The worktree is left at ...".
func startError(log string) (why, out string) {
	lines := strings.Split(log, "\n")
	for i, line := range slices.Backward(lines) {
		if msg, ok := strings.CutPrefix(line, "agentctl: "); ok {
			before := lines[max(i-8, 0):i]
			return strings.TrimSpace(msg), strings.TrimSpace(strings.Join(before, "\n"))
		}
	}
	return lastLine(log), ""
}

// loopPrompt is the loop's prompt plus what agentctl tells every run: what
// earlier runs found, their open PRs, and how to end.
func loopPrompt(d loopDef, e *loopEntry, history []loopResult) (string, error) {
	prompt := d.l.Prompt
	if d.l.PromptFile != "" {
		data, err := os.ReadFile(d.l.promptPath())
		if err != nil {
			return "", fmt.Errorf("prompt_file: %w", err)
		}
		_, prompt = splitFrontMatter(string(data))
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
	if together(d, e) {
		b.WriteString("\n\nOther runs of this loop may work at the same time as you, each in its own worktree. As soon as you know what you will work on, and before you change anything, claim it in one line: `agentctl loop claim \"Issue #12: fix the login\"`. It prints what the other runs took before you. If one of them took the same thing, pick something else and claim that.")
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

// together tells whether a new run may work at the same time as other runs
// of the loop: one is busy, more are asked for, or max_open allows it.
func together(d loopDef, e *loopEntry) bool {
	if e.Asked > 1 || d.l.maxOpen() > 1 {
		return true
	}
	return slices.ContainsFunc(e.Runs, func(r *loopRun) bool { return !r.Free })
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
		switch a.o.output {
		case "":
			return a.loopList(defs)
		case "json": // for a hub's loop list
			costs := loadCostCache()
			defer costs.save()
			return json.NewEncoder(os.Stdout).Encode(loopRows(defs, costs))
		}
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	case "add", "remove", "rm":
		if len(args) != 1 {
			return fmt.Errorf("usage: agentctl loop %s <loop> (or <repo>/<loop>)", sub)
		}
		return a.loopTurn(args[0], sub == "add")
	case "claim": // from a run's agent, in its worktree
		what := strings.Join(strings.Fields(strings.Join(args, " ")), " ")
		if what == "" {
			return errors.New(`usage: agentctl loop claim "<what this run works on>"`)
		}
		if a.r == nil {
			return errors.New("agentctl loop claim runs in the worktree of a loop run")
		}
		key, others, err := claimLoopWork(a.r.Checkout, what)
		if err != nil {
			return err
		}
		if len(others) == 0 {
			fmt.Printf("Claimed for %s. No other run of it took anything before you.\n", key)
			return nil
		}
		fmt.Printf("Claimed for %s. The other runs of it took, before you:\n", key)
		for _, o := range others {
			state := "works on it"
			if o.PR != "" {
				state = o.PR
			}
			fmt.Printf("- %s (%s, %s)\n", o.Claim, loopRunID(o.Branch), state)
		}
		return nil
	case "show", "run", "pause", "resume":
	default:
		return errors.New("usage: agentctl loop [list | add <loop> | remove <loop> | show <loop> [--all] | run <loop> [n] | pause <loop> | resume <loop> | claim <what>]")
	}
	count := 0 // loop run <loop> <n>
	if sub == "run" && len(args) == 2 {
		n, err := strconv.Atoi(args[1])
		if err != nil || n < 1 || n > 20 {
			return fmt.Errorf("%q is not a number of runs from 1 to 20", args[1])
		}
		count, args = n, args[:1]
	}
	if len(args) != 1 {
		if sub == "run" {
			return errors.New("usage: agentctl loop run <loop> [n]")
		}
		return fmt.Errorf("usage: agentctl loop %s <loop>", sub)
	}
	if a.o.output != "" && (a.o.output != "json" || sub != "show") {
		return fmt.Errorf("unknown output format %q (supported: json, with list and show)", a.o.output)
	}
	d, err := a.findLoop(defs, args[0])
	if sub == "run" && (err != nil || !d.l.on()) {
		// Not on for the repo: one run of it, or of the template.
		if err == nil {
			d, err = onceLoop(d.repo, d.name)
		} else if r, name, terr := a.loopTarget(args[0], sub); terr == nil {
			d, err = onceLoop(r, name)
		} else {
			err = terr
		}
		if err != nil {
			return err
		}
		if count > 1 {
			return fmt.Errorf("%s is not on, so it runs once; turn it on with agentctl loop add %s to start %d runs", d.key(), d.key(), count)
		}
		return a.runLoopOnce(d)
	}
	if err != nil {
		return err
	}
	// From the hub, the command goes to the machine that runs the loop,
	// which has its state and results.
	if name, here, _ := d.machine(); !here && name != "" && !isNode() {
		m, err := findMachine(a.cfg, name)
		if err != nil {
			return err
		}
		args := []string{"loop", sub, d.key()}
		if count > 0 {
			args = append(args, strconv.Itoa(count))
		}
		if a.o.all {
			args = append(args, "--all")
		}
		if a.o.output != "" {
			args = append(args, "-o", a.o.output)
		}
		err = m.run(args...)
		if err != nil && count > 0 {
			err = fmt.Errorf("%w\n(an agentctl on %s older than loop run <loop> <n> says usage: update it there)", err, name)
		}
		return err
	}
	switch sub {
	case "show":
		if a.o.output == "json" {
			return loopShowJSON(d)
		}
		return loopShow(d, a.o.all)
	case "run":
		msg, err := runLoopNow(d, count)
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

// runLoopNow makes a run due; it waits in the queue for room. With a
// count, that many runs start one after another, also when the loop is
// full (max_open, max_waiting). It says what happens next.
func runLoopNow(d loopDef, count int) (string, error) {
	if !d.l.on() {
		return "", fmt.Errorf("%s is off; turn it on with agentctl loop add %s", d.key(), d.key())
	}
	if p := d.problem(); p != "" {
		return "", fmt.Errorf("%s: %s", d.key(), p)
	}
	if name, here, _ := d.machine(); !here {
		return "", fmt.Errorf("%s runs on %s, not here: agentctl --on %s loop run %s", d.key(), firstNonEmpty(name, "the machine whose config.toml has it"), firstNonEmpty(name, "<machine>"), d.name)
	}
	var room bool
	err := updateLoops(func(st *loopsState) {
		e := st.entry(d.key())
		e.Due = true
		e.Asked += count
		room = e.hasRoom(d.l)
	})
	switch {
	case err != nil:
		return "", err
	case count == 1:
		return d.key() + " goes in the queue and starts when this machine has room, also when the loop is full (agentctl queue).", nil
	case count > 1:
		return fmt.Sprintf("%d runs of %s go in the queue, one after another, and start when this machine has room, also when the loop is full (agentctl queue).", count, d.key()), nil
	case room:
		return d.key() + " goes in the queue and starts when this machine has room (agentctl queue).", nil
	}
	return d.key() + " is full, so it starts as soon as there is room.", nil
}

// onceLoop is the loop name of r for one run that is not part of the
// loop: a loop of r, also when it is off, or else the template
// ~/.config/agentctl/loops/<name>.md. Nothing is added to the config.
func onceLoop(r *Repo, name string) (loopDef, error) {
	if slugify(name, 30) != name {
		return loopDef{}, fmt.Errorf("%q is not a loop name: lowercase letters, digits and dashes", name)
	}
	cfg, err := loadConfig(r)
	if err != nil {
		return loopDef{}, err
	}
	l, ok := cfg.Loops[name]
	if !ok {
		templateFile := filepath.Join("loops", name+".md")
		if _, err := os.Stat(filepath.Join(configHome(), templateFile)); err != nil {
			msg := fmt.Sprintf("%s has no loop called %s, and there is no template %s", r.Name, name, tilde(filepath.Join(configHome(), templateFile)))
			if names := loopTemplateNames(); len(names) > 0 {
				msg += "; the templates are " + strings.Join(names, ", ")
			}
			return loopDef{}, errors.New(msg)
		}
		l = LoopConfig{PromptFile: templateFile}
		l.applyTemplate()
	}
	if l.tmplErr != "" {
		return loopDef{}, errors.New(l.tmplErr)
	}
	if l.Prompt == "" && l.PromptFile == "" {
		return loopDef{}, fmt.Errorf("%s/%s has no prompt", r.Name, name)
	}
	return loopDef{repo: r, cfg: cfg, name: name, l: l}, nil
}

// onceArgs are the agentctl arguments for one run of d that the loop does
// not keep track of: a new worktree with the loop's prompt, harness, model
// and effort, on the loop's machine, else where new work goes. It has no
// results of earlier runs, and writes none.
func onceArgs(d loopDef, now time.Time) ([]string, error) {
	prompt, err := oncePrompt(d)
	if err != nil {
		return nil, err
	}
	short := "loop-" + d.name + "-" + now.Format("0102-1504")
	// The repo's name, not its path: the run may go to another machine. A
	// repo outside repos_dirs is not found by name, so it gets its path.
	repo := d.repo.Name
	if d.repo.Primary != "" {
		if r, err := pickRepo(d.cfg, repo, Task{}); err != nil || !samePath(r.Primary, d.repo.Primary) {
			repo = d.repo.Primary
		}
	}
	args := []string{"--repo", repo, "-b", short, "--no-ship", "--label", loopLabelKey + "=" + d.key()} // the prompt says how to end
	if d.l.Machine != "" {
		args = append(args, "--on", d.l.Machine)
	}
	args = append(args, d.l.agentArgs()...)
	return append(args, "--", prompt), nil
}

// oncePrompt is the loop's prompt plus how a run once ends.
func oncePrompt(d loopDef) (string, error) {
	prompt := d.l.Prompt
	if d.l.PromptFile != "" {
		data, err := os.ReadFile(d.l.promptPath())
		if err != nil {
			return "", fmt.Errorf("prompt_file: %w", err)
		}
		_, prompt = splitFrontMatter(string(data))
	}
	var b strings.Builder
	b.WriteString(strings.TrimSpace(prompt))
	fmt.Fprintf(&b, "\n\n---\n\nThis is one run of the loop %q, started by hand. agentctl does not run it again.", d.name)
	switch d.l.ship() {
	case "false":
		b.WriteString("\n\nThis run is a report: change no code and open no PR. Write the report as your answer, and stop.")
	default:
		ship := "agentctl ship"
		if d.l.ship() == "draft" {
			ship += " --draft"
		}
		fmt.Fprintf(&b, "\n\nIf you changed code: commit it, then open the PR with `%s`. If there is nothing to do: say so, and stop.", ship)
	}
	return b.String(), nil
}

// runLoopOnce is loop run for a loop that is not on: one run, now, and the
// loop stays as it is.
func (a *app) runLoopOnce(d loopDef) error {
	args, err := onceArgs(d, time.Now())
	if err != nil {
		return err
	}
	if a.o.session != "" {
		args = append([]string{"--session", a.o.session}, args...)
	}
	self, err := os.Executable()
	if err != nil {
		self = "agentctl"
	}
	fmt.Printf("%s is not on for %s, so this is one run of it; the loop stays off.\n", d.name, d.repo.Name)
	cmd := exec.Command(self, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// loopTurn turns a loop of <repo>/.agentctl.toml on (add) or off (remove)
// in the home config.toml: add writes [repos.<repo>.loops.<loop>] on = true,
// remove takes that table out again.
func (a *app) loopTurn(arg string, on bool) error {
	verb := "remove"
	if on {
		verb = "add"
	}
	r, name, err := a.loopTarget(arg, verb)
	if err != nil {
		return err
	}
	if on && interactive() {
		if err := makeLoopTemplate(r, name); err != nil {
			return err
		}
	}
	msg, err := turnLoop(r, name, on, a.o.yes)
	if ke := (*loopKeysError)(nil); errors.As(err, &ke) {
		if !interactive() {
			return fmt.Errorf("%s; pass --yes to remove it", ke)
		}
		if !confirm(ke.Error() + ". Remove it all?") {
			return errors.New("nothing changed")
		}
		msg, err = turnLoop(r, name, on, true)
	}
	if err != nil {
		return err
	}
	fmt.Println(msg)
	return nil
}

// loopTarget is the repo and loop name of <loop> or <repo>/<loop>: the repo
// it names, else --repo, else the repo you are in.
func (a *app) loopTarget(arg, verb string) (*Repo, string, error) {
	repo, name := "", arg
	if i := strings.LastIndex(arg, "/"); i > 0 {
		repo, name = arg[:i], arg[i+1:]
	}
	r := a.r
	repo = firstNonEmpty(repo, a.o.repo)
	if inRepo := r != nil && (r.Name == repo || strings.HasSuffix(r.Primary, "/"+repo)); repo != "" && !inRepo {
		var err error
		if r, err = pickRepo(a.cfg, repo, Task{}); err != nil {
			return nil, "", err
		}
	}
	if r == nil {
		return nil, "", fmt.Errorf("run it in the repo, or say which: agentctl loop %s myapp/%s", verb, name)
	}
	return r, name, nil
}

// loopKeysError says the loop's table has more than on in it, so remove
// takes out settings of yours.
type loopKeysError struct{ msg string }

func (e *loopKeysError) Error() string { return e.msg }

// turnLoop is loop add and loop remove for r, and says what it did. Remove
// asks first (a *loopKeysError) when the table sets more, unless force.
func turnLoop(r *Repo, name string, on, force bool) (string, error) {
	cfg, err := loadConfig(r)
	if err != nil {
		return "", err
	}
	key := r.Name + "/" + name
	l, ok := cfg.Loops[name]
	// Not a loop of the repo yet: a template in ~/.config/agentctl/loops
	// makes one.
	templateFile := filepath.Join("loops", name+".md")
	_, noTemplate := os.Stat(filepath.Join(configHome(), templateFile))
	if !ok && (!on || noTemplate != nil) {
		var has []string
		if names := sortedKeys(cfg.Loops); len(names) > 0 {
			has = append(has, "it has "+strings.Join(names, ", "))
		}
		if names := loopTemplateNames(); len(names) > 0 && on {
			has = append(has, "the templates in "+tilde(filepath.Join(configHome(), "loops"))+" are "+strings.Join(names, ", "))
		}
		if len(has) == 0 {
			return "", fmt.Errorf("%s has no loop called %s; make a template for it in %s (see the README)", r.Name, name, tilde(filepath.Join(configHome(), templateFile)))
		}
		return "", fmt.Errorf("%s has no loop called %s; %s", r.Name, name, strings.Join(has, "; "))
	}

	path := filepath.Join(configHome(), "config.toml")
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	text, table, parent := string(data), "repos."+tomlKey(r.Name)+".loops."+tomlKey(name), "repos."+tomlKey(r.Name)
	switch {
	case on && !ok:
		text = addTable(text, table, parent, "prompt_file = "+tomlString(filepath.ToSlash(templateFile)))
	case on && l.on():
		return fmt.Sprintf("%s is already on (%s)", key, l.schedule()), nil
	case on:
		text = turnOnTable(text, table, parent)
	default:
		s, e, found := tableBounds(text, table)
		if !found {
			if l.on() {
				return "", fmt.Errorf("%s is on in %s, which machine sync writes; take it out of the config.toml on the Mac that syncs", key, hubConfigFile)
			}
			return key + " is not on", nil
		}
		if more := loopKeys(text[s:e], r.Name, name); len(more) > 0 && !force {
			return "", &loopKeysError{fmt.Sprintf("[%s] in %s also sets %s", table, tilde(path), strings.Join(more, ", "))}
		}
		text = removeTable(text, table)
	}
	if err := writeTOML(path, text); err != nil {
		return "", err
	}

	if cfg, err = loadConfig(r); err != nil {
		return "", err
	}
	l, ok = cfg.Loops[name]
	switch {
	case on && !l.on():
		return "", fmt.Errorf("wrote %s, but %s is still off: check it with agentctl config", tilde(path), key)
	case !on && l.on():
		return "", fmt.Errorf("took %s out of %s, but it is still on (from %s?)", key, tilde(path), hubConfigFile)
	case !on && ok:
		return key + " is off", nil
	case !on:
		return key + " is removed", nil
	}
	msg := fmt.Sprintf("%s is on: %s", key, l.schedule())
	d := loopDef{repo: r, cfg: cfg, name: name, l: l}
	if p := d.problem(); p != "" {
		msg += "\nIt cannot run yet: " + p
	} else if m, here, _ := d.machine(); !here && m != "" {
		msg += fmt.Sprintf("\nIt runs on %s: agentctl machine sync sends it there", m)
	}
	return msg, nil
}

// loopChoice is a loop loop add can turn on for a repo.
type loopChoice struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Template bool   `json:"template"` // from ~/.config/agentctl/loops, not the repo's .agentctl.toml
}

// loopChoices lists the loops of r that are off, and the templates it has
// no loop for.
func loopChoices(r *Repo) ([]loopChoice, error) {
	cfg, err := loadConfig(r)
	if err != nil {
		return nil, err
	}
	out := []loopChoice{}
	for _, name := range sortedKeys(cfg.Loops) {
		if l := cfg.Loops[name]; !l.on() {
			out = append(out, loopChoice{Name: name, Schedule: l.schedule()})
		}
	}
	for _, name := range loopTemplateNames() {
		if _, ok := cfg.Loops[name]; !ok {
			l := LoopConfig{PromptFile: filepath.Join("loops", name+".md")}
			l.applyTemplate()
			out = append(out, loopChoice{Name: name, Schedule: l.schedule(), Template: true})
		}
	}
	slices.SortFunc(out, func(a, b loopChoice) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// turnOnTable sets on = true in the [table] table, or adds the table after
// [parent] (or at the end).
func turnOnTable(text, table, parent string) string {
	s, e, ok := tableBounds(text, table)
	if !ok {
		return addTable(text, table, parent, "on = true")
	}
	sec := text[s:e]
	strs := stringRanges(sec)
	for _, loc := range loopOnKey.FindAllStringIndex(sec, -1) {
		if !inString(strs, loc[0]) {
			return text[:s] + sec[:loc[0]] + "on = true" + sec[loc[1]:] + text[e:]
		}
	}
	h := headerLocs(sec)[0][1]
	return text[:s] + sec[:h] + "\non = true" + sec[h:] + text[e:]
}

// addTable adds [table] with body after the [parent] table and its
// subtables, or at the end.
func addTable(text, table, parent, body string) string {
	section := "[" + table + "]\n" + body
	if _, e, ok := tableBounds(text, parent); ok {
		if rest := text[e:]; strings.TrimSpace(rest) != "" {
			return text[:e] + "\n\n" + section + rest
		}
		return text[:e] + "\n\n" + section + "\n"
	}
	return replaceTable(text, table, section)
}

// loopTemplateNames lists the templates in ~/.config/agentctl/loops.
func loopTemplateNames() []string {
	files, _ := filepath.Glob(filepath.Join(configHome(), "loops", "*.md"))
	var names []string
	for _, f := range files {
		if name := strings.TrimSuffix(filepath.Base(f), ".md"); slugify(name, 30) == name {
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
		return []string{"keys agentctl cannot read"}
	}
	var keys []string
	t := raw.Repos[repo].Loops[name]
	for _, k := range sortedKeys(t) {
		if k != "on" && (k != "prompt_file" || t[k] != "loops/"+name+".md") {
			keys = append(keys, k)
		}
	}
	return keys
}

func pauseLoop(d loopDef, pause bool) error {
	return updateLoops(func(st *loopsState) {
		e := st.entry(d.key())
		if pause && !e.Paused {
			e.PausedAt = time.Now()
		} else if !pause {
			e.PausedAt = time.Time{}
		}
		e.Paused = pause
	})
}

// pausedSince says when a loop was paused: "paused since 14:05" today,
// else "paused since Oct 31". Loops paused before agentctl kept the time
// are just "paused".
func (e *loopEntry) pausedSince(now time.Time) string {
	switch {
	case e.PausedAt.IsZero():
		return "paused"
	case e.PausedAt.YearDay() == now.YearDay() && e.PausedAt.Year() == now.Year():
		return "paused since " + e.PausedAt.Format("15:04")
	}
	return "paused since " + e.PausedAt.Format("Jan 2")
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
	// Ask the other machines for the loops they run while this one looks
	// at its own.
	var remote []machineResult[[]loopRow]
	done := make(chan struct{})
	var others []Machine
	if !isNode() {
		others = remoteMachines(a.cfg)
	}
	up, down := reachable(others)
	go func() {
		remote = eachMachine(up, 8*time.Second, fetchLoopRows)
		close(done)
	}()
	costs := loadCostCache()
	rows := loopRows(defs, costs)
	costs.save()
	<-done

	fleet := len(others) > 0
	var notes []string
	if fleet {
		at := map[string]int{}
		for i := range rows {
			at[rows[i].Key] = i
			if rows[i].CanRun {
				rows[i].Machine = localName()
			}
		}
		for _, res := range remote {
			if res.err != nil {
				notes = append(notes, fmt.Sprintf("%s did not answer: %v", res.m.Name, res.err))
				continue
			}
			for _, r := range res.val {
				if !r.CanRun {
					continue // its view of a loop another machine runs
				}
				r.Machine = res.m.Name
				if i, ok := at[r.Key]; ok {
					rows[i] = r
				} else {
					at[r.Key] = len(rows)
					rows = append(rows, r)
				}
			}
		}
		for _, name := range sortedKeys(down) {
			notes = append(notes, fmt.Sprintf("%s did not answer: %s", name, down[name]))
		}
	}
	if len(rows) == 0 {
		fmt.Println("No loops. Add one to your config: [repos.<name>.loops.<loop>] with a prompt and every or at (see docs/loops-plan.md).")
		return nil
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	header := "LOOP\tREPO\tSCHEDULE\tNEXT\tRUNS\tTODAY\t7 DAYS\tLAST RESULT"
	if fleet {
		header = "MACHINE\t" + header
	}
	fmt.Fprintln(tw, header)
	for _, r := range rows {
		var runs []string
		if r.Busy > 0 {
			runs = append(runs, fmt.Sprintf("%d busy", r.Busy))
		}
		if r.PRs > 0 {
			runs = append(runs, plural(r.PRs, "open PR"))
		}
		if r.Unread > 0 {
			runs = append(runs, plural(r.Unread, "unread report"))
		}
		last := "-"
		if r.Last != nil {
			last = truncate(firstNonEmpty(r.LastKind, "?")+": "+resultSummary(r.Last.Text), 60)
		}
		line := ""
		if fleet {
			line = orDash(r.Machine) + "\t"
		}
		fmt.Fprintf(tw, "%s%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", line, r.Name, r.Repo, r.Schedule, r.Next, orDash(strings.Join(runs, ", ")), r.Today, r.Week, last)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, n := range notes {
		fmt.Fprintln(os.Stderr, "warning:", n)
	}
	return nil
}

// fetchLoopRows is `agentctl loop list` on m.
func fetchLoopRows(ctx context.Context, m Machine) ([]loopRow, error) {
	out, err := m.output(ctx, nil, "loop", "list", "-o", "json")
	if err != nil {
		return nil, err
	}
	var rows []loopRow
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("%s: unexpected answer from agentctl loop list (run agentctl machine sync %s)", m.Name, m.Name)
	}
	return rows, nil
}

// loopRow is a loop as loop list and the phone app show it.
type loopRow struct {
	Key      string      `json:"key"`
	Name     string      `json:"name"`
	Repo     string      `json:"repo"`
	Owner    string      `json:"owner,omitempty"` // owner/repo, when the repo is on this machine
	Schedule string      `json:"schedule"`
	Next     string      `json:"next"` // in 1h12m, now, paused, off ...
	Paused   bool        `json:"paused"`
	On       bool        `json:"on"`
	Machine  string      `json:"machine,omitempty"` // in a hub's list
	CanRun   bool        `json:"can_run"`           // on, and this machine runs it
	Busy     int         `json:"busy"`              // runs that block the next one
	PRs      int         `json:"prs"`               // open PRs
	Unread   int         `json:"unread"`            // reports you have not read
	Today    string      `json:"today"`             // cost of the runs started today
	Week     string      `json:"week"`              // and in the last 7 days
	TodayUSD float64     `json:"today_usd"`         // the same two, as numbers
	WeekUSD  float64     `json:"week_usd"`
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
		machine, here, _ := d.machine()
		r := loopRow{Key: d.key(), Name: d.name, Repo: d.repo.Name, Schedule: d.l.schedule(), Paused: e.Paused, On: d.l.on(), CanRun: d.canRun()}
		if d.repo.Primary != "" {
			r.Owner = ownerName(d.repo.Primary)
		}
		switch {
		case !d.l.on() && !d.l.home:
			r.Next = "off (on = true in your config turns it on)"
		case !d.l.on():
			r.Next = "off"
		case d.problem() != "":
			r.Next = d.problem()
		case !here:
			r.Next = "on " + firstNonEmpty(machine, "the machine whose config has it")
		case e.Paused && e.Asked > 1:
			r.Next = fmt.Sprintf("%s, %d runs wait", e.pausedSince(now), e.Asked)
		case e.Paused && e.Due:
			r.Next = e.pausedSince(now) + ", one run waits"
		case e.Asked > 1:
			r.Next = fmt.Sprintf("%d runs in the queue", e.Asked)
		case e.Paused:
			r.Next = e.pausedSince(now)
		case e.Due && e.hasRoom(d.l):
			r.Next = "in the queue" // agentctl queue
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
			if run.openPR() {
				r.PRs++
			}
			if run.unread() {
				r.Unread++
			}
		}
		h := loadLoopHistory(d.key())
		if len(h) > 0 {
			last := h[0].forOutput(costs)
			r.Last, r.LastKind = &last, resultKind(h[0].Text)
		}
		today, week, ok := loopCost(e, h, costs, now)
		r.Today, r.Week = formatUSD(today, ok), formatUSD(week, ok)
		r.TodayUSD, r.WeekUSD = roundUSD(today), roundUSD(week)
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

// loopHistoryOutput is `agentctl loop show <loop> -o json`.
type loopHistoryOutput struct {
	Key    string       `json:"key"`
	Name   string       `json:"name"`
	Repo   string       `json:"repo"`
	GitHub string       `json:"github,omitempty"` // owner/name
	Runs   []loopResult `json:"runs"`             // the runs that ended, newest first
}

// loopShowJSON prints the loop's whole history. Unlike loopShow, it marks
// nothing as read: a program asked, not you.
func loopShowJSON(d loopDef) error {
	out := loopHistoryOutput{Key: d.key(), Name: d.name, Repo: d.repo.Name, Runs: []loopResult{}}
	if d.repo.Primary != "" {
		out.GitHub = repoSlug(d.repo.Primary)
	}
	costs := loadCostCache()
	for _, r := range loadLoopHistory(d.key()) {
		out.Runs = append(out.Runs, r.forOutput(costs))
	}
	costs.save()
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// loopShow prints the reports of a loop you have not read, else its newest
// result, or all with --all. What it shows is read.
func loopShow(d loopDef, all bool) error {
	h := loadLoopHistory(d.key())
	if len(h) == 0 {
		fmt.Printf("%s has no results yet.\n", d.key())
		return nil
	}
	if !all {
		unread := map[string]bool{}
		if e := loadLoops().Loops[d.key()]; e != nil {
			for _, run := range e.Runs {
				if run.unread() {
					unread[run.Branch] = true
				}
			}
		}
		if fresh := slices.DeleteFunc(slices.Clone(h), func(r loopResult) bool { return !unread[r.Branch] }); len(fresh) > 0 {
			h = fresh
		} else {
			h = h[:1]
		}
	}
	shown := map[string]bool{}
	for _, r := range h {
		shown[r.Branch] = true
	}
	markLoopRead(func(key string, run *loopRun) bool { return key == d.key() && shown[run.Branch] })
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
