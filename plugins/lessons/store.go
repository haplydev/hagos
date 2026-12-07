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
// what you told an agent, or what an agent had to find out.
type finding struct {
	ID       string    `json:"id"`   // the same finding twice has the same ID
	At       time.Time `json:"at"`   // when we got it
	Kind     string    `json:"kind"` // mistake or fact
	From     string    `json:"from"` // review, a login, (you), or (agent) for learned.md
	Branch   string    `json:"branch,omitempty"`
	PR       int       `json:"pr,omitempty"`
	URL      string    `json:"url,omitempty"`
	Title    string    `json:"title"`
	Severity string    `json:"severity,omitempty"`
	Where    string    `json:"where,omitempty"`
	Body     string    `json:"body,omitempty"`
	Used     string    `json:"used,omitempty"` // the weekly run that gave it to an agent
}

const (
	kindMistake = "mistake" // reviews, bots, people on the PR
	kindFact    = "fact"    // learned.md

	// fromYou and fromAgent mark your corrections and learned.md. A GitHub
	// login (letters, digits and -) can not be either, so a PR comment by
	// an account called you is not taken for yours.
	fromYou   = "(you)"
	fromAgent = "(agent)"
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
	keepFor  = 30 * 24 * time.Hour // findings older than this are dropped
	bodyMax  = 1500                // runes of a finding's text kept
	titleMax = 160
)

func stateDir() string {
	if d := os.Getenv("AGENTCTL_PLUGIN_STATE"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "agentctl", "plugins", "lessons")
}

// lock keeps the event hook, the watch and check from writing the state at
// the same time: they are separate processes. Hold it only while reading
// and writing files, never while asking gh, agentctl or the model.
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
		if f.Kind != kindFact {
			f.Kind = kindMistake
		}
		if f.Title == "" {
			continue
		}
		rs.Findings = append(rs.Findings, f)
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

// mistakes are the unused findings the weekly run groups: not the facts.
func (rs *repoState) mistakes() []finding {
	var out []finding
	for _, f := range rs.unused() {
		if f.Kind != kindFact {
			out = append(out, f)
		}
	}
	return out
}

// save writes the state through a temp file, so a crash leaves the old
// one. Findings older than keepFor go.
func (rs *repoState) save(now time.Time) error {
	rs.Findings = slices.DeleteFunc(rs.Findings, func(f finding) bool { return now.Sub(f.At) > keepFor })
	rs.Pending = slices.DeleteFunc(rs.Pending, func(p pending) bool { return now.Sub(p.At) > keepFor })
	maps.DeleteFunc(rs.Archives, func(_ string, at time.Time) bool { return now.Sub(at) > keepFor })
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
