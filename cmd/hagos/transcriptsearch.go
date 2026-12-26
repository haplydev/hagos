package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/sent"
	"github.com/haplydev/hagos/internal/transcripts"
	"github.com/haplydev/hagos/internal/usage"
)

// hagos archive search --transcripts looks in what you and the agents wrote
// in every session (#421), also sessions Hagos did not start and work that
// still runs. It asks the index in internal/transcripts, which the watch
// keeps up to date; this file says what goes in it and prints what it finds.

// transcriptIndexTime is the longest a search reads new transcripts into the
// index before it looks.
const transcriptIndexTime = 30 * time.Minute

// logDirLines is how many lines of a log are read to find its folder.
const logDirLines = 50

// taskLineRe is the line an agent with a long task starts with (taskFileRe),
// also when there is more after it.
var taskLineRe = regexp.MustCompile(`^Your task is in \.hagos/prompt-[\w.-]+\.md\. Read it and do what it says\.`)

// checkTranscripts: --transcripts is for archive search, and for you. The
// logs can have keys and text from other repos in them, and what an agent
// reads can end up in a PR. Checked before the command goes to another
// machine, which does not know that an agent asks.
func (o options) checkTranscripts() error {
	if !o.transcripts {
		return nil
	}
	if len(o.args) < 2 || o.args[0] != "archive" || o.args[1] != "search" {
		return errors.New("--transcripts is for hagos archive search <words>")
	}
	if config.Getenv(agentEnvVar) != "" {
		return errors.New("agents do not search the transcripts: they can have keys and text from other repos in them. Use hagos archive search without --transcripts, or ask the user to run this in a terminal of their own")
	}
	return nil
}

// transcriptReader reads session logs for the index.
type transcriptReader struct {
	gone map[string]map[string]bool // sentTo of worktrees that are gone
	recs []archived                 // the archive, read when the first of those comes
}

// indexTranscripts brings the index up to date with the copies.
func indexTranscripts(ctx context.Context, say func(string)) error {
	ix, err := transcripts.OpenIndex()
	if err != nil {
		return err
	}
	defer ix.Close()

	return updateIndex(ctx, ix, say)
}

func updateIndex(ctx context.Context, ix *transcripts.Index, say func(string)) error {
	r := &transcriptReader{gone: map[string]map[string]bool{}}
	st, err := ix.Update(ctx, r.readLog, say)
	if err != nil {
		return err
	}
	if err := st.Err(); err != nil {
		return fmt.Errorf("not in the index: %w", err)
	}
	return nil
}

// readLog is a transcripts.LogReader: what people and agents wrote in l. It
// leaves out tool calls and their output, what the harness wrote itself, and
// the prompts Hagos sent, which are much the same each time.
func (r *transcriptReader) readLog(l transcripts.Log, from int64, add func(transcripts.Message)) (int64, string, error) {
	dir := config.FirstNonEmpty(l.Dir, transcriptDir(l))
	var ours map[string]bool // read at the first prompt, as most logs that grew have none
	last := ""
	message := func(m logMessage, side bool) {
		you := m.role == "user" && !side
		text := m.text
		if m.role == "user" {
			if !isPrompt(text, m.meta) {
				return
			}
			text = strings.TrimSpace(taskLineRe.ReplaceAllString(typedText(text), ""))
			if text == "" {
				return
			}
			if ours == nil {
				ours = r.sentTo(l, dir)
			}
			if ours[sent.Hash(m.text)] || ours[sent.Hash(text)] {
				return
			}
		}
		if text == last { // Codex logs a message twice (codexReadLogFrom)
			return
		}
		last = text
		add(transcripts.Message{At: m.at, You: you, Text: text})
	}
	noSides := func(m logMessage) { message(m, false) }

	switch l.Tool {
	case "claude", "pi":
		return readLogSides(l.File, from, message), dir, nil
	case "codex":
		if dir == "" {
			// A subagent, which has the whole conversation again, or a log
			// whose first line is still being written.
			return from, "", nil
		}
		return codexReadLogFrom(l.File, from, noSides), dir, nil
	case "antigravity":
		// transcript_full.jsonl has all of transcript.jsonl.
		if path.Base(l.Path) == "transcript.jsonl" && fileExists(filepath.Join(filepath.Dir(l.File), "transcript_full.jsonl")) {
			return from, dir, nil
		}
		return agyReadLogFrom(l.File, from, noSides), dir, nil
	}
	return from, dir, nil
}

// transcriptDir is the folder the session of l ran in, or "".
func transcriptDir(l transcripts.Log) string {
	switch l.Tool {
	case "claude", "pi":
		return logDir(l.File)
	case "codex":
		dir, _ := codexSessionDir(l.File)
		return dir
	case "antigravity":
		if l.Machine == "" {
			return usage.AgyWorkspace(l.File)
		}
	}
	return ""
}

// logDir is the first folder a Claude Code or Pi log names.
func logDir(file string) string {
	f, err := os.Open(file)
	if err != nil {
		return ""
	}
	defer f.Close()

	r := bufio.NewReaderSize(f, 64<<10)
	for range logDirLines {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"cwd"`)) {
			var e struct {
				Cwd string `json:"cwd"`
			}
			if json.Unmarshal(line, &e) == nil && filepath.IsAbs(e.Cwd) {
				return filepath.Clean(e.Cwd)
			}
		}
		if err != nil {
			break
		}
	}
	return ""
}

// sentTo are the hashes of the prompts Hagos sent to the worktree of dir,
// also when it is gone and the archive has the list. Never nil.
func (r *transcriptReader) sentTo(l transcripts.Log, dir string) map[string]bool {
	root, _ := workOfDir(dir, true)
	if root == "" || l.Machine != "" { // a machine has its own worktrees and archive
		return map[string]bool{}
	}
	if config.DirExists(root) {
		return sent.Hashes(root) // it can get more: not kept
	}
	if ours, ok := r.gone[root]; ok {
		return ours
	}

	if r.recs == nil {
		r.recs = loadArchive("")
	}
	ours := map[string]bool{}
	for _, rec := range r.recs {
		if rec.Path == root {
			maps.Copy(ours, sent.HashesIn(filepath.Join(rec.Dir, archiveFilesDir, path.Base(sent.File))))
		}
	}
	r.gone[root] = ours
	return ours
}

// workOfDir is the checkout or worktree that dir is in, and the name of its
// repo: "" when dir is in none. A worktree in .worktrees is known by its
// path, also when it is gone. here is false for a folder on another machine.
func workOfDir(dir string, here bool) (root, repo string) {
	const worktrees = "/.worktrees/"
	if i := strings.LastIndex(dir, worktrees); i > 0 {
		name, _, _ := strings.Cut(dir[i+len(worktrees):], "/")
		return dir[:i] + worktrees + name, path.Base(dir[:i])
	}
	if !here || !filepath.IsAbs(dir) {
		return "", ""
	}

	for d := dir; ; d = filepath.Dir(d) {
		git := filepath.Join(d, ".git")
		if info, err := os.Stat(git); err == nil {
			if info.IsDir() {
				return d, filepath.Base(d)
			}
			// A worktree somewhere else: "gitdir: <repo>/.git/worktrees/<name>".
			data, _ := os.ReadFile(git)
			primary, _, ok := strings.Cut(strings.TrimPrefix(string(data), "gitdir: "), "/.git/worktrees/")
			if !ok {
				primary = d // a submodule
			}
			return d, filepath.Base(primary)
		}
		if d == filepath.Dir(d) {
			return "", ""
		}
	}
}

// transcriptResult is a session with the words in it.
type transcriptResult struct {
	Session string            `json:"session"` // its log: Hagos' copy
	Harness string            `json:"harness"` // claude, codex, pi, antigravity
	Machine string            `json:"machine"` // "" for this machine
	Repo    string            `json:"repo"`
	Dir     string            `json:"dir"`               // the folder it ran in
	At      time.Time         `json:"at"`                // the newest match
	Archive string            `json:"archive,omitempty"` // what archive show takes, once the worktree is removed
	Title   string            `json:"title,omitempty"`   // the PR's, else the task's, from the archive
	PR      *archivedPR       `json:"pr,omitempty"`
	Matches []transcriptMatch `json:"matches"`        // the newest searchMatches
	More    int               `json:"more,omitempty"` // matches left out
}

// transcriptMatch is a paragraph with all the words, cut around them.
type transcriptMatch struct {
	From string    `json:"from"` // you, agent
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// searchTranscriptsCmd is `hagos archive search --transcripts`. repo is ""
// for every repo.
func (a *app) searchTranscriptsCmd(repo string, words []string) error {
	query := indexQuery(words)
	if query == "" {
		return errors.New("a search in the transcripts needs a word with a letter or a number in it")
	}

	ix, err := transcripts.OpenIndex()
	if err != nil {
		return err
	}
	defer ix.Close()

	ctx, cancel := context.WithTimeout(context.Background(), transcriptIndexTime)
	defer cancel()
	// Search what is in the index, also when a log could not be read.
	if err := updateIndex(ctx, ix, func(s string) { fmt.Fprintln(os.Stderr, s) }); err != nil {
		fmt.Fprintln(os.Stderr, "warning: "+termSafe(err.Error()))
	}
	results, err := searchTranscripts(ctx, ix, loadArchive(repo), repo, query, words)
	if err != nil {
		return err
	}

	switch {
	case a.o.output == "json":
		return printJSON(map[string]any{"results": results})
	case len(results) == 0:
		hint := ""
		if repo != "" {
			hint = "; --all looks in every repo"
		}
		fmt.Printf("Nothing you or an agent wrote has all of that in one paragraph. Try fewer words, or no quotes%s.\n", hint)
	default:
		printTranscriptSearch(os.Stdout, results)
	}
	return nil
}

// indexQuery is the FTS5 query for messages that have all of words, each
// from the start of a word. Words with no letter or number are not in the
// index: findWords looks for them after.
func indexQuery(words []string) string {
	var parts []string
	for _, w := range words {
		if strings.ContainsFunc(w, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
			parts = append(parts, `"`+strings.ReplaceAll(w, `"`, `""`)+`"*`)
		}
	}
	return strings.Join(parts, " ")
}

// searchTranscripts gives the sessions that have a paragraph with all of
// words, the one with the newest match first. recs is the archive of repo.
// Text that is in more sessions (one that was resumed, a prompt you sent
// twice) is told once, in the newest.
func searchTranscripts(ctx context.Context, ix *transcripts.Index, recs []archived, repo, query string, words []string) ([]transcriptResult, error) {
	byLog, byPath := map[string]*archived{}, map[string][]*archived{}
	for i := range recs {
		rec := &recs[i]
		byPath[rec.Path] = append(byPath[rec.Path], rec)
		for _, log := range rec.Transcripts {
			byLog[log] = rec
		}
	}

	results := []*transcriptResult{}
	sessions := map[string]*transcriptResult{} // nil: not in repo
	seen := map[string]bool{}
	err := ix.Search(ctx, query, func(m transcripts.Message) {
		session := sessionLog(m.Log.File)
		r, known := sessions[session]
		if known && r == nil {
			return
		}
		if !known {
			r = &transcriptResult{Session: session, Harness: m.Log.Tool, Machine: m.Log.Machine, Dir: m.Log.Dir, At: m.At}
			root, name := workOfDir(m.Log.Dir, m.Log.Machine == "")
			r.Repo = name
			if rec := recordOf(byLog[session], byPath[root], m); rec != nil {
				r.Archive, r.Repo, r.Title, r.PR = rec.ID, rec.Repo, archivedTitle(*rec), rec.PR
			}
			if repo != "" && archiveSafe(r.Repo) != archiveSafe(repo) {
				sessions[session] = nil
				return
			}
		}

		for _, text := range findWords(m.Text, words) {
			if seen[text] {
				continue
			}
			seen[text] = true

			if len(r.Matches) == searchMatches {
				r.More++
				continue
			}
			from := "agent"
			if m.You {
				from = "you"
			}
			r.Matches = append(r.Matches, transcriptMatch{From: from, At: m.At, Text: text})
		}
		if !known && len(r.Matches) > 0 {
			sessions[session] = r
			results = append(results, r)
		}
	})
	if err != nil {
		return nil, err
	}

	out := make([]transcriptResult, 0, len(results))
	for _, r := range results {
		out = append(out, *r)
	}
	return out, nil
}

// sessionLog is the log of the session that file is part of: Claude Code has
// a subagent's log in <session>/subagents/.
func sessionLog(file string) string {
	if session, _, ok := strings.Cut(file, "/subagents/"); ok {
		return session + ".jsonl"
	}
	return file
}

// recordOf is the archive's record of the worktree m was written in: the one
// that lists its log, else of those with the same path (newest first) the
// first one removed after m. nil when it is not removed, or not from here.
func recordOf(listed *archived, samePath []*archived, m transcripts.Message) *archived {
	if listed != nil || m.Log.Machine != "" {
		return listed
	}
	for _, rec := range slices.Backward(samePath) {
		if !rec.Removed.Before(m.At) {
			return rec
		}
	}
	return nil
}

func printTranscriptSearch(w io.Writer, results []transcriptResult) {
	for i, r := range results {
		if i == searchShown {
			fmt.Fprintf(w, "\n%d older not shown. Add a word to find fewer, or use -o json for all.\n", len(results)-i)
			return
		}
		if i > 0 {
			fmt.Fprintln(w)
		}

		name := r.Archive
		if name == "" {
			name = config.FirstNonEmpty(config.Tilde(r.Dir), "(folder not known)")
		}
		where := r.Harness
		if r.Machine != "" {
			where += " on " + r.Machine
		}
		fmt.Fprintf(w, "%s  %s (%s)\n", r.At.Local().Format("2006-01-02"), termSafe(name), termSafe(where))
		if r.Title != "" {
			fmt.Fprintf(w, "  %s\n", termSafe(r.Title))
		}
		if r.PR != nil {
			fmt.Fprintf(w, "  %s (%s)\n", termSafe(r.PR.URL), strings.ToLower(termSafe(r.PR.State)))
		}
		for _, m := range r.Matches {
			fmt.Fprintf(w, "  %s: %s\n", m.From, termSafe(m.Text))
		}
		if r.More > 0 {
			fmt.Fprintf(w, "  and in %s\n", config.Plural(r.More, "more place"))
		}
		fmt.Fprintf(w, "  %s\n", termSafe(config.Tilde(r.Session)))
	}
}
