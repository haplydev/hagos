package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// finding is one thing a review, a bot or a person found in a repo's PR,
// what a merged PR broke, what you told an agent, or what an agent had to
// find out.
type finding struct {
	ID       string    `json:"id"`   // the same finding twice has the same ID
	At       time.Time `json:"at"`   // when we got it
	Kind     string    `json:"kind"` // mistake, broke or fact
	From     string    `json:"from"` // review, a login, (you), (agent) for learned.md, or (fix) for broke
	Branch   string    `json:"branch,omitempty"`
	PR       int       `json:"pr,omitempty"`
	URL      string    `json:"url,omitempty"`
	Title    string    `json:"title"`
	Severity string    `json:"severity,omitempty"`
	Where    string    `json:"where,omitempty"`
	Body     string    `json:"body,omitempty"`
	Used     string    `json:"used,omitempty"`  // the weekly run that gave it to an agent
	Group    string    `json:"group,omitempty"` // the kind the last weekly grouping put a mistake in
	// Start is when the work on its branch started, kept when the branch
	// is forgotten (its worktree was removed).
	Start time.Time `json:"start,omitzero"`
	// Causes are the PRs that broke it, newest first (kind broke). Then PR,
	// Title and Body are of the PR that fixed it, and Branch and Start of
	// the newest cause: that is the work a rule should have stopped.
	Causes []cause `json:"causes,omitempty"`
}

const (
	kindMistake = "mistake" // reviews, bots, people on the PR
	kindBroke   = "broke"   // what a merged PR broke, from the PR that fixed it
	kindFact    = "fact"    // learned.md

	// fromYou, fromAgent and fromFix mark your corrections, learned.md and
	// fixes. A GitHub login (letters, digits and -) can not be one of them,
	// so a PR comment by an account called you is not taken for yours.
	fromYou   = "(you)"
	fromAgent = "(agent)"
	fromFix   = "(fix)"
)

// repoState is what the plugin keeps of one repo.
type repoState struct {
	Repo     string    `json:"repo"`
	LastRun  time.Time `json:"last_run,omitzero"` // the last weekly run, also one that started nothing
	Findings []finding `json:"findings"`
	// Pending are your messages to agents that the model has not read yet.
	// The watch reads them: the event hook has too little time.
	Pending []pending `json:"pending,omitempty"`
	// Archives are the removed worktrees already read, by archive id, so
	// an event that comes twice is read once.
	Archives map[string]time.Time `json:"archives,omitempty"`
	// Rules are the kinds of mistakes a weekly PR made a rule for, and
	// what came after. They are kept after the findings go, so the effect
	// of a rule shows for longer than keepFor.
	Rules []rule `json:"rules,omitempty"`
	// Branches are when the work on each branch started: the started
	// event, or the first finding on it. A branch that started before a
	// rule landed has the old AGENTS.md, so the rule could not stop it.
	Branches map[string]time.Time `json:"branches,omitempty"`
}

// rule is a kind of mistake a merged weekly PR made a rule (or a check)
// for, and the findings of that kind before and after. The findings are
// IDs, so a finding the weekly grouping sees twice counts once.
type rule struct {
	Kind   string    `json:"kind"`
	Landed time.Time `json:"landed"` // when the PR was merged
	Run    string    `json:"run"`    // the weekly run of that PR
	PR     int       `json:"pr,omitempty"`
	Before []string  `json:"before,omitempty"` // findings in the effectWindow before Landed (see count)
	Since  []string  `json:"since,omitempty"`  // findings after Landed
}

// pending is what you wrote to the agent of one removed worktree.
type pending struct {
	Archive  string    `json:"archive"` // the archive's id
	At       time.Time `json:"at"`
	Branch   string    `json:"branch,omitempty"`
	PR       int       `json:"pr,omitempty"`
	Task     string    `json:"task,omitempty"`
	Messages []string  `json:"messages"`
}

const (
	keepFor      = 30 * 24 * time.Hour // findings older than this are dropped
	effectWindow = 28 * 24 * time.Hour // the weeks before a rule that its effect is held against
	branchKeep   = 90 * 24 * time.Hour // how long when a branch started is kept
	rulesMax     = 100                 // rules kept per repo, the newest
	knownMax     = 30                  // kinds with a rule the model gets, the newest
	bodyMax      = 1500                // runes of a finding's text kept
	titleMax     = 160
)

func stateDir() string {
	if d := os.Getenv("HAGOS_PLUGIN_STATE"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "hagos", "plugins", "lessons")
}

// lock keeps the event hook, the watch and check from writing the state at
// the same time: they are separate processes. Hold it only while reading
// and writing files, never while asking gh, Hagos or the model.
func lock() (unlock func(), err error) {
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(stateDir(), "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// repoFile is where repo's findings are: a readable name, and a hash so
// two names that slug the same do not share a file.
func repoFile(repo string) string {
	slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(repo), "-"), "-")
	return filepath.Join(stateDir(), "repos", truncate(slug, 60)+"-"+hash(strings.ToLower(repo))[:8]+".json")
}

func hash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// loadRepo reads repo's state; none is an empty one. One it cannot read is
// an error: starting over would give the agent findings it already had.
func loadRepo(repo string) (*repoState, error) {
	rs := &repoState{Repo: repo}
	data, err := os.ReadFile(repoFile(repo))
	if os.IsNotExist(err) {
		return rs, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, rs); err != nil {
		return nil, fmt.Errorf("%s: %w (fix or remove it)", repoFile(repo), err)
	}
	rs.fill()
	return rs, nil
}

// allRepos is the state of every repo with a file, by name.
func allRepos() ([]*repoState, error) {
	files, _ := filepath.Glob(filepath.Join(stateDir(), "repos", "*.json"))
	var out []*repoState
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var rs repoState
		if err := json.Unmarshal(data, &rs); err != nil {
			return nil, fmt.Errorf("%s: %w (fix or remove it)", f, err)
		}
		if rs.Repo != "" {
			rs.fill()
			out = append(out, &rs)
		}
	}
	slices.SortFunc(out, func(a, b *repoState) int { return strings.Compare(a.Repo, b.Repo) })
	return out, nil
}

// fill sets what a file from an older version has not: its findings were
// all mistakes.
func (rs *repoState) fill() {
	for i := range rs.Findings {
		if rs.Findings[i].Kind == "" {
			rs.Findings[i].Kind = kindMistake
		}
	}
}

// add keeps the findings it does not have yet, and tells how many were new.
func (rs *repoState) add(fs []finding) int {
	n := 0
	for _, f := range fs {
		if slices.ContainsFunc(rs.Findings, func(o finding) bool { return o.ID == f.ID }) {
			continue
		}
		f.Title = truncate(oneLine(printable(f.Title)), titleMax)
		f.Body = truncate(strings.TrimSpace(printable(f.Body)), bodyMax)
		f.From = truncate(oneLine(printable(f.From)), 60)
		if f.Kind != kindFact && f.Kind != kindBroke {
			f.Kind = kindMistake
		}
		if f.Title == "" {
			continue
		}
		// The cause's branch started before its PR was opened.
		if at, ok := rs.Branches[f.Branch]; ok && f.Kind == kindBroke && at.Before(f.Start) {
			f.Start = at
		}
		rs.Findings = append(rs.Findings, f)
		// Only mistakes count against a rule. Facts and your corrections
		// come when the worktree is removed, and faults long after, and must
		// not start a branch that is gone.
		if f.Kind == kindMistake && f.From != fromYou {
			rs.started(f.Branch, f.At)
		}
		n++
	}
	return n
}

// unused are the findings no weekly agent had yet.
func (rs *repoState) unused() []finding {
	var out []finding
	for _, f := range rs.Findings {
		if f.Used == "" {
			out = append(out, f)
		}
	}
	return out
}

// mistakes are the unused mistakes reviews, bots and people on the PRs
// found: the weekly run groups them in kinds.
func (rs *repoState) mistakes() []finding {
	var out []finding
	for _, f := range rs.unused() {
		if f.Kind == kindMistake && f.From != fromYou {
			out = append(out, f)
		}
	}
	return out
}

// broke are the unused faults that merged PRs caused: the weekly run
// groups them in kinds of their own.
func (rs *repoState) broke() []finding {
	var out []finding
	for _, f := range rs.unused() {
		if f.Kind == kindBroke {
			out = append(out, f)
		}
	}
	return out
}

// facts are the unused lines of agents' learned.md: the weekly run groups
// the ones that say the same.
func (rs *repoState) facts() []finding {
	var out []finding
	for _, f := range rs.unused() {
		if f.Kind == kindFact && f.From != fromYou {
			out = append(out, f)
		}
	}
	return out
}

// corrections are your unused corrections, mistakes and facts: one is
// enough for the weekly agent, as you said it.
func (rs *repoState) corrections() []finding {
	var out []finding
	for _, f := range rs.unused() {
		if f.From == fromYou {
			out = append(out, f)
		}
	}
	slices.SortStableFunc(out, func(a, b finding) int { return a.At.Compare(b.At) })
	return out
}

// sameKind tells if two kind names are one: the model is asked to reuse
// a name, and may change its case.
func sameKind(a, b string) bool { return strings.EqualFold(oneLine(a), oneLine(b)) }

// rule is the rule for kind, or nil.
func (rs *repoState) rule(kind string) *rule {
	for i := range rs.Rules {
		if sameKind(rs.Rules[i].Kind, kind) {
			return &rs.Rules[i]
		}
	}
	return nil
}

// ruleKinds are the names of the kinds with a rule, newest rule first, at
// most knownMax: a long list pulls new findings into old kinds.
func (rs *repoState) ruleKinds() []string {
	var out []string
	for _, r := range rs.newestRules() {
		if len(out) == knownMax {
			break
		}
		out = append(out, r.Kind)
	}
	return out
}

// newestRules are the rules, newest first.
func (rs *repoState) newestRules() []rule {
	rules := slices.Clone(rs.Rules)
	slices.SortStableFunc(rules, func(a, b rule) int { return b.Landed.Compare(a.Landed) })
	return rules
}

// started keeps that the work on branch started at, when it knows of no
// earlier start.
func (rs *repoState) started(branch string, at time.Time) bool {
	if branch == "" || at.IsZero() {
		return false
	}
	if old, ok := rs.Branches[branch]; ok && !at.Before(old) {
		return false
	}
	if rs.Branches == nil {
		rs.Branches = map[string]time.Time{}
	}
	rs.Branches[branch] = at
	return true
}

// workStart is when the work f is about started: its branch's start, or
// when f was kept.
func (rs *repoState) workStart(f finding) time.Time {
	if !f.Start.IsZero() && f.Start.Before(f.At) {
		return f.Start
	}
	if at, ok := rs.Branches[f.Branch]; ok && f.Branch != "" && at.Before(f.At) {
		return at
	}
	return f.At
}

// forget drops when the work on branch started, and keeps it on the
// branch's findings first, so they still count as the work they were.
func (rs *repoState) forget(branch string) bool {
	at, ok := rs.Branches[branch]
	if !ok {
		return false
	}
	for i, f := range rs.Findings {
		if f.Branch == branch && f.Start.IsZero() {
			rs.Findings[i].Start = at
		}
	}
	delete(rs.Branches, branch)
	return true
}

// after tells if f is of work that started after the rule landed: work
// that started before has the old AGENTS.md.
func (rs *repoState) after(f finding, r *rule) bool { return !rs.workStart(f).Before(r.Landed) }

// land keeps that the rule for kind landed at, from weekly run run. The
// same run again changes nothing, so a merged event that comes twice
// counts once. A new rule for a kind that had one starts over: the new
// rule is held against the weeks before it.
func (rs *repoState) land(kind, run string, pr int, at time.Time) bool {
	r := rs.rule(kind)
	if r != nil && r.Run == run {
		return false
	}
	if r == nil {
		rs.Rules = append(rs.Rules, rule{})
		r = &rs.Rules[len(rs.Rules)-1]
	}
	*r = rule{Kind: kind, Landed: at, Run: run, PR: pr}
	for _, f := range rs.Findings {
		if f.Group != "" && sameKind(f.Group, kind) {
			r.count(f, rs.after(f, r))
		}
	}
	return true
}

// count adds f to the findings after the rule, or before it: in the
// effectWindow before, or of work that started before the rule and was
// found after. A fault can be found long after the work, so it goes by when
// the PR that caused it started: else every late find of an old fault makes
// the time before the rule look worse.
func (r *rule) count(f finding, after bool) {
	at := f.At
	if f.Kind == kindBroke {
		at = f.Start
	}

	switch {
	case after:
		if !slices.Contains(r.Since, f.ID) {
			r.Since = append(r.Since, f.ID)
		}
	case r.Landed.Sub(at) <= effectWindow:
		if !slices.Contains(r.Before, f.ID) {
			r.Before = append(r.Before, f.ID)
		}
	}
}

// tag keeps the kind each finding in groups was put in, and counts it for
// the rule of that kind. It may run twice with the same groups.
func (rs *repoState) tag(groups []group) {
	for _, g := range groups {
		r := rs.rule(g.Name)
		for _, f := range g.Findings {
			if i := slices.IndexFunc(rs.Findings, func(o finding) bool { return o.ID == f.ID }); i >= 0 {
				rs.Findings[i].Group = g.Name
			}
			if r != nil {
				r.count(f, rs.after(f, r))
			}
		}
	}
}

// save writes the state through a temp file, so a crash leaves the old
// one. Findings older than keepFor go.
func (rs *repoState) save(now time.Time) error {
	rs.Findings = slices.DeleteFunc(rs.Findings, func(f finding) bool { return now.Sub(f.At) > keepFor })
	rs.Pending = slices.DeleteFunc(rs.Pending, func(p pending) bool { return now.Sub(p.At) > keepFor })
	maps.DeleteFunc(rs.Archives, func(_ string, at time.Time) bool { return now.Sub(at) > keepFor })
	maps.DeleteFunc(rs.Branches, func(_ string, at time.Time) bool { return now.Sub(at) > branchKeep })
	if len(rs.Rules) > rulesMax {
		rs.Rules = rs.newestRules()[:rulesMax]
	}
	return writeJSON(repoFile(rs.Repo), rs)
}

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// watchState is the watch's own: when it first ran, so it does not start
// a run for a week from before it was turned on.
type watchState struct {
	Since time.Time `json:"since"`
}

func watchFile() string { return filepath.Join(stateDir(), "watch.json") }

func loadWatch(now time.Time) (watchState, error) {
	var ws watchState
	data, err := os.ReadFile(watchFile())
	if err == nil {
		err = json.Unmarshal(data, &ws)
	}
	if err != nil && !os.IsNotExist(err) {
		return ws, fmt.Errorf("%s: %w (fix or remove it)", watchFile(), err)
	}
	if ws.Since.IsZero() {
		ws.Since = now
		if err := writeJSON(watchFile(), ws); err != nil {
			return ws, err
		}
	}
	return ws, nil
}

// printable is s without control characters but line breaks and tabs: a
// bot's comment must not send escape codes to the terminal in show.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || (!unicode.IsControl(r) && r != '\u202e') {
			return r
		}
		return -1
	}, s)
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
