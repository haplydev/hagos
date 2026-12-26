package main

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/haplydev/hagos/internal/config"
)

// hagos archive search looks in what agents did before (#421): why is this
// as it is, and what did you say no to. It reads the archive's files each
// time; there is no index. With --transcripts it looks in the session logs
// instead (transcriptsearch.go).

const (
	archiveSearchUsage = `usage: hagos archive search <words> [--transcripts] [--all] [-o json] (finds work where one paragraph has all the words; "words in quotes" stand together; --transcripts: in what you and the agents wrote in every session)`

	searchShown     = 20 // results printed; -o json gives all
	searchMatches   = 3  // matches given of each result
	searchTextMax   = 240
	searchTextAhead = 60 // characters of a match kept before the words
)

// searchResult is an archived worktree with the words somewhere in it.
type searchResult struct {
	ID      string        `json:"id"` // what archive show takes
	Repo    string        `json:"repo"`
	Name    string        `json:"name"`
	Branch  string        `json:"branch"`
	Removed time.Time     `json:"removed_at"`
	Title   string        `json:"title,omitempty"` // the PR's, else the task's
	PR      *archivedPR   `json:"pr,omitempty"`
	Matches []searchMatch `json:"matches"`        // the first searchMatches
	More    int           `json:"more,omitempty"` // matches left out
}

// searchMatch is a paragraph with all the words, cut around them.
type searchMatch struct {
	In   string `json:"in"` // name, issue, title, your_messages, task, commit, last_reply, or a file: learned.md
	Text string `json:"text"`
}

// searchWords is what to look for: each argument in lower case, so words in
// quotes stay together.
func searchWords(args []string) []string {
	var words []string
	for _, arg := range args {
		if w := strings.ToLower(oneLine(arg)); w != "" {
			words = append(words, w)
		}
	}
	return words
}

// searchArchive gives the records that have a paragraph with all of words
// (from searchWords), in the order of recs.
func searchArchive(recs []archived, words []string) []searchResult {
	results := []searchResult{}
	for _, rec := range recs {
		matches := []searchMatch{}
		seen := map[string]bool{} // the PR title is also in pr.md and the commit
		more := 0
		eachText(rec, func(in, text string) {
			for _, found := range findWords(text, words) {
				if seen[found] {
					continue
				}
				seen[found] = true

				if len(matches) == searchMatches {
					more++
					continue
				}
				matches = append(matches, searchMatch{In: in, Text: found})
			}
		})
		if len(matches) == 0 {
			continue
		}

		results = append(results, searchResult{ID: rec.ID, Repo: rec.Repo, Name: rec.Name, Branch: rec.Branch,
			Removed: rec.Removed, Title: archivedTitle(rec), PR: rec.PR, Matches: matches, More: more})
	}
	return results
}

// archivedTitle is what the work was, on one line.
func archivedTitle(rec archived) string {
	if rec.PR != nil && rec.PR.Title != "" {
		return oneLine(rec.PR.Title)
	}
	if rec.Task != nil {
		return truncate(oneLine(config.FirstNonEmpty(rec.Task.Title, rec.Task.Text)), 100)
	}
	return ""
}

// eachText gives the texts of rec to look in, the ones that say most about
// the work first.
func eachText(rec archived, look func(in, text string)) {
	look("name", rec.Name)
	if rec.Issue != nil {
		look("issue", rec.Issue.ID)
	}
	if rec.PR != nil {
		look("title", rec.PR.Title)
	}
	files, err := os.OpenRoot(filepath.Join(rec.Dir, archiveFilesDir))
	if err == nil {
		defer files.Close()
	}
	read := func(name string) string {
		if files == nil || !slices.Contains(rec.Files, name) {
			return ""
		}
		f, err := files.Open(filepath.FromSlash(name))
		if err != nil {
			return ""
		}
		defer f.Close()
		data, _ := io.ReadAll(io.LimitReader(f, archiveFileMax))
		return string(data)
	}

	// What you said: to the agent, on lines of the diff, and on elements of
	// the running app.
	for _, m := range rec.YourMessages {
		look("your_messages", m.Text)
	}
	for _, name := range rec.Files {
		if isNotesFile(name) {
			look(name, quoted(read(name)))
		}
	}

	// Every run of a loop has the same task, so it says nothing about one.
	if rec.Task != nil && rec.Task.Labels["loop"] == "" {
		look("task", rec.Task.Title)
		text := rec.Task.Text
		if strings.HasSuffix(text, "…") { // cut in the record
			text = config.FirstNonEmpty(read("task"), text)
		}
		look("task", text)
	}

	learned := path.Base(learnedFile)
	look(learned, read(learned))
	for _, c := range rec.Work.Commits {
		look("commit", c.Subject)
		look("commit", c.Body)
	}
	if rec.LastReply != nil {
		look("last_reply", rec.LastReply.Text)
	}
	for _, name := range rec.Files {
		if name != learned && searchFile(name) {
			look(name, read(name))
		}
	}
}

// searchFile is whether search looks in an archived file: the notes, the PR
// text, its comments, the reviews, and what a plugin found (context.md). Not
// the prompts: they have the task, and what Hagos tells every agent.
func searchFile(name string) bool {
	if !strings.HasSuffix(name, ".md") || strings.HasPrefix(name, "prompt-") {
		return false
	}
	return isReviewFile(name) || !strings.Contains(name, "/")
}

// isNotesFile: your comments on a diff (commentsDir) and your notes from the
// element picker (picksDir).
func isNotesFile(name string) bool {
	if strings.HasPrefix(name, path.Base(commentsDir)+"/") {
		return strings.HasSuffix(name, ".md")
	}
	return strings.HasPrefix(name, path.Base(picksDir)+"/") && path.Base(name) == "notes.md"
}

// quoted is what quote wrote in a notes file: your words. The rest is text
// from the code or the page, in the code blocks of block.
func quoted(text string) string {
	var b strings.Builder
	fence := "" // of the code block we are in
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\r\n")
		ticks := line[:len(line)-len(strings.TrimLeft(line, "`"))]
		switch {
		case fence != "":
			if line == fence {
				fence = ""
			}
		case len(ticks) >= 3:
			fence = ticks
		case strings.HasPrefix(line, ">"):
			b.WriteString(strings.TrimPrefix(line[1:], " "))
		}
		b.WriteString("\n")
	}
	return b.String()
}

// findWords gives the paragraphs of text that have all of words, each on
// one line and cut around the words.
func findWords(text string, words []string) []string {
	if !hasWords(strings.ToLower(oneLine(text)), words) {
		return nil
	}

	var found []string
	for _, p := range paragraphs(text) {
		if low := strings.ToLower(p); hasWords(low, words) {
			found = append(found, cutAround(p, low, words))
		}
	}
	return found
}

func hasWords(low string, words []string) bool {
	return !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(low, w) })
}

// itemRe is the start of a line that is a paragraph of its own in Markdown:
// a list item, a heading or a table row.
var itemRe = regexp.MustCompile(`^\s*([-*+]\s|#+\s|\||[0-9]+[.)]\s)`)

// paragraphs splits Markdown at blank lines, list items, headings and table
// rows, and gives each part on one line.
func paragraphs(text string) []string {
	var out, lines []string
	end := func() {
		if p := oneLine(strings.Join(lines, " ")); p != "" {
			out = append(out, p)
		}
		lines = nil
	}
	for line := range strings.Lines(text) {
		if strings.TrimSpace(line) == "" {
			end()
		} else if itemRe.MatchString(line) {
			end()
			line = strings.TrimLeft(line, "# \t")
		}
		lines = append(lines, line)
	}
	end()
	return out
}

// cutAround is p from a little before the place where words are closest
// together, at most searchTextMax characters. low is p in lower case and has
// all of words.
func cutAround(p, low string, words []string) string {
	runes := []rune(p)
	if len(runes) <= searchTextMax {
		return p
	}

	// Lower case can have other bytes, but has the same number of characters.
	start := utf8.RuneCountInString(low[:closest(low, words)]) - searchTextAhead
	if start <= 0 {
		return truncate(p, searchTextMax)
	}
	if i := slices.Index(runes[start:start+searchTextAhead], ' '); i >= 0 {
		start += i + 1
	}
	return "…" + truncate(string(runes[start:]), searchTextMax-1)
}

// closest is where in low the shortest part with all of words starts.
func closest(low string, words []string) int {
	best, size := 0, len(low)+1
	for _, w := range words {
		for at := strings.Index(low, w); at >= 0; {
			end := 0 // of the part that starts here
			for _, other := range words {
				i := strings.Index(low[at:], other)
				if i < 0 {
					end = len(low) + 1
					break
				}
				end = max(end, i+len(other))
			}
			if end < size {
				best, size = at, end
			}

			next := strings.Index(low[at+len(w):], w)
			if next < 0 || len(words) == 1 {
				break
			}
			at += len(w) + next
		}
	}
	return best
}

func printSearch(w io.Writer, results []searchResult) {
	for i, r := range results {
		if i == searchShown {
			fmt.Fprintf(w, "\n%d older not shown. Add a word to find fewer, or use -o json for all.\n", len(results)-i)
			return
		}
		if i > 0 {
			fmt.Fprintln(w)
		}

		fmt.Fprintf(w, "%s  %s\n", r.Removed.Local().Format("2006-01-02"), termSafe(r.ID))
		if r.Title != "" {
			fmt.Fprintf(w, "  %s\n", termSafe(r.Title))
		}
		if r.PR != nil {
			fmt.Fprintf(w, "  %s (%s)\n", termSafe(r.PR.URL), strings.ToLower(termSafe(r.PR.State)))
		}
		for _, m := range r.Matches {
			if m.In != "name" && m.In != "title" { // printed above
				fmt.Fprintf(w, "  %s: %s\n", termSafe(strings.ReplaceAll(m.In, "_", " ")), termSafe(m.Text))
			}
		}
		if r.More > 0 {
			fmt.Fprintf(w, "  and in %s\n", config.Plural(r.More, "more place"))
		}
	}
}
