package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The code says how something is, not why. What the user asked for, and said
// no to, is in Hagos' archive of removed worktrees. So the agent that answers
// also gets notes from it: a folder per repo, with a Markdown file for each
// piece of finished work, that it can Grep like the code.

const (
	// archiveTimeout is how long hagos archive may take for one repo.
	archiveTimeout = 30 * time.Second
	// noteFileMax is how much of one archived file goes in a note.
	noteFileMax = 64 << 10
)

// finished is an archived worktree, as hagos archive -o json gives it.
type finished struct {
	ID      string    `json:"id"`
	Repo    string    `json:"repo"`
	Name    string    `json:"name"`
	Removed time.Time `json:"removed_at"`
	Why     string    `json:"why"`
	Issue   *struct {
		ID string `json:"id"`
	} `json:"issue"`
	Task *struct {
		Title  string            `json:"title"`
		Text   string            `json:"text"`
		Labels map[string]string `json:"labels"`
	} `json:"task"`
	PR   *finishedPR `json:"pr"`
	Work struct {
		Commits []struct {
			Subject string `json:"subject"`
			Body    string `json:"body"`
		} `json:"commits"`
	} `json:"work"`
	LastReply *struct {
		Text string `json:"text"`
	} `json:"last_reply"`
	YourMessages []struct {
		Text string `json:"text"`
	} `json:"your_messages"`
	Files []string `json:"files"`
	Dir   string   `json:"dir"`
}

type finishedPR struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	State  string `json:"state"`
	Title  string `json:"title"`
}

// history writes the notes of the finished work in r to a new folder, which
// the caller removes with done. The folder is "" when there is no such work.
func (w *world) history(ctx context.Context, r repo) (dir string, work []finished, done func(), err error) {
	done = func() {}
	ctx, cancel := context.WithTimeout(ctx, archiveTimeout)
	defer cancel()

	out, err := w.run(ctx, "", "", hagos(), "archive", "--repo", r.Name, "-o", "json")
	if err != nil {
		return "", nil, done, err
	}
	var got struct {
		Archive []finished `json:"archive"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		return "", nil, done, fmt.Errorf("hagos archive -o json: %w", err)
	}

	// Never another repo's: an answer can end up in a PR.
	work = slices.DeleteFunc(got.Archive, func(f finished) bool { return f.Repo != r.Name })
	if len(work) == 0 {
		return "", nil, done, nil
	}

	// Next to the copies of the repo, where pruneSnapshots finds a folder
	// that a crash left.
	dir = filepath.Join(stateDir(), "snapshots", key(r.Name), ".tmp-history-"+randomID())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, done, err
	}
	for i, f := range work {
		if err := os.WriteFile(filepath.Join(dir, noteName(f, i)), []byte(note(r.Name, f)), 0o600); err != nil {
			os.RemoveAll(dir)
			return "", nil, done, err
		}
	}
	return dir, work, func() { _ = os.RemoveAll(dir) }, nil
}

// noteName is the file of f, the i-th newest: the day first, and i so that
// two never share one.
func noteName(f finished, i int) string {
	slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(f.Name), "-"), "-")
	return fmt.Sprintf("%s-%04d-%s.md", f.Removed.Local().Format("2006-01-02"), i+1, cutBytes(slug, 80))
}

// note is what is known about f. All that others wrote is quoted, so a
// heading in a PR comment does not look like one of ours.
func note(repoName string, f finished) string {
	var b strings.Builder
	section := func(title, text string) {
		if text = strings.TrimSpace(text); text == "" {
			return
		}
		fmt.Fprintf(&b, "\n## %s\n\n> %s\n", title, strings.ReplaceAll(text, "\n", "\n> "))
	}

	fmt.Fprintf(&b, "# %s\n\n", oneLine(f.Name))
	if f.PR != nil {
		fmt.Fprintf(&b, "- PR: %s (%s) %s\n", prRef(repoName, f.PR), strings.ToLower(f.PR.State), oneLine(f.PR.Title))
	} else {
		b.WriteString("- PR: none\n")
	}
	if f.Issue != nil && f.Issue.ID != "" {
		fmt.Fprintf(&b, "- Issue: %s\n", oneLine(f.Issue.ID))
	}
	fmt.Fprintf(&b, "- Worktree removed: %s (%s)\n", f.Removed.Local().Format("2006-01-02"), oneLine(f.Why))

	files, err := os.OpenRoot(filepath.Join(f.Dir, "files"))
	if err == nil {
		defer files.Close()
	}
	read := func(name string) string {
		if files == nil || !slices.Contains(f.Files, name) {
			return ""
		}
		in, err := files.Open(filepath.FromSlash(name))
		if err != nil {
			return ""
		}
		defer in.Close()
		data, _ := io.ReadAll(io.LimitReader(in, noteFileMax))
		return strings.ToValidUTF8(string(data), "")
	}

	// Every run of a loop has the same task, which says nothing about one.
	if t := f.Task; t != nil {
		if loop := t.Labels["loop"]; loop != "" {
			section("Task", "A run of the loop "+loop)
		} else if text := orElse(read("task"), t.Text); strings.Contains(text, t.Title) {
			section("Task", text)
		} else {
			section("Task", t.Title+"\n\n"+text)
		}
	}
	for _, m := range f.YourMessages {
		section("What the user said to the agent", m.Text)
	}

	for _, c := range f.Work.Commits {
		section("Commit", c.Subject+"\n\n"+c.Body)
	}
	if f.LastReply != nil {
		section("The agent's last reply", f.LastReply.Text)
	}
	for _, name := range f.Files {
		if noteFile(name) {
			section(oneLine(name), read(name))
		}
	}
	return b.String()
}

// noteFile is whether an archived file goes in the note: the PR text, its
// comments, the reviews, learned.md, and the user's comments on the diff and
// on elements. Not the prompts: they have the task, and what Hagos tells
// every agent. The same files as hagos archive search looks in.
func noteFile(name string) bool {
	if !strings.HasSuffix(name, ".md") {
		return false
	}
	switch top, _, inFolder := strings.Cut(name, "/"); {
	case !inFolder:
		return !strings.HasPrefix(name, "prompt-")
	case top == "picks":
		return path.Base(name) == "notes.md"
	default:
		return top == "reviews" || top == "self-reviews" || top == "comments"
	}
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// prRef is how an answer cites a PR: api#12.
func prRef(repoName string, pr *finishedPR) string {
	return fmt.Sprintf("%s#%d", repoName, pr.Number)
}

// prRe is a PR as the prompt asks for it: <repo>#<number>.
var prRe = regexp.MustCompile(`[A-Za-z0-9._-]+#[0-9]+`)

// findPRLinks are the PRs text cites that are in the notes the agent read. A
// number the model made up gets no link.
func findPRLinks(text string, repos []askedRepo) []link {
	known := map[string]link{}
	for _, r := range repos {
		for _, f := range r.work {
			if f.PR != nil && f.PR.Number > 0 && strings.HasPrefix(f.PR.URL, "https://") {
				ref := prRef(r.Name, f.PR)
				known[ref] = link{Ref: ref, Repo: r.Name, PR: f.PR.Number, URL: f.PR.URL}
			}
		}
	}

	var links []link
	for _, m := range prRe.FindAllStringIndex(text, -1) {
		if m[0] > 0 && isPathByte(text[m[0]-1]) {
			continue // part of a longer name
		}
		ref := text[m[0]:m[1]]
		if l, ok := known[ref]; ok {
			links = append(links, l)
			delete(known, ref) // once
		}
	}
	return links
}

// earlierWork is how much finished work the agent could read about, for the
// line that says where the answer comes from. "" is none.
func earlierWork(repos []askedRepo) string {
	n := 0
	for _, r := range repos {
		n += r.Finished
	}
	switch n {
	case 0:
		return ""
	case 1:
		return ", and in what 1 earlier worktree did"
	}
	return fmt.Sprintf(", and in what %d earlier worktrees did", n)
}
