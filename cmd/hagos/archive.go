package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/usage"
)

// The archive keeps what a worktree's agent did after the worktree is gone
// (destroy, gc, auto gc, the phone): a record of the work and a copy of the
// .hagos folder (task, prompts, reviews, PR text, PR comments and
// replies, uploads). One folder per removed worktree, in
// <state>/archive/<repo>/<name>-<time>/, kept for good.

const (
	archiveRecord   = "record.json"
	archiveFilesDir = "files"

	// Limits on what is copied from .hagos, which anything in the
	// worktree can write to.
	archiveFileMax  = 5 << 20
	archiveTotalMax = 25 << 20
	archiveFilesMax = 1000
)

// archiveSkip are files in .hagos that say nothing about the work.
var archiveSkip = map[string]bool{"destroy": true, "share.json": true, "pr-sent.json": true}

// archived is what the archive keeps about a removed worktree.
type archived struct {
	ID        string           `json:"id"` // <repo>/<folder>
	Name      string           `json:"name"`
	Machine   string           `json:"machine"`
	Repo      string           `json:"repo"`
	GitHub    string           `json:"github,omitempty"`
	Path      string           `json:"path"`
	Branch    string           `json:"branch"`
	Base      string           `json:"base"`
	Head      string           `json:"head,omitempty"` // the commit HEAD was at
	Started   *time.Time       `json:"started_at,omitempty"`
	Removed   time.Time        `json:"removed_at"`
	Why       string           `json:"why"`                  // destroy, gc: PR #12 merged, ...
	SavedWork string           `json:"saved_work,omitempty"` // the ref a forced destroy saved the work in
	Harness   string           `json:"harness,omitempty"`    // the agent's Herdr kind: claude, codex, pi
	CostUSD   float64          `json:"cost_usd,omitempty"`
	Task      *fleet.EventTask `json:"task,omitempty"`
	Issue     *infoIssue       `json:"issue,omitempty"`
	PR        *archivedPR      `json:"pr,omitempty"`
	Work      workSummary      `json:"work"`
	LastReply *infoReply       `json:"last_reply,omitempty"`
	// YourMessages is what you wrote to the agent after its first prompt,
	// from its session logs: the prompts Hagos sent (sent.jsonl) are
	// left out. Left out when you wrote nothing or the harness has no
	// prompts hook (Codex).
	YourMessages []yourMessage `json:"your_messages,omitempty"`
	Sessions     []string      `json:"sessions,omitempty"` // the agent's session logs; the harness may delete them later
	// Transcripts are Hagos' own copies of every session log that ran
	// in the worktree (author, reviewers, subagents), kept for good
	// (internal/transcripts).
	Transcripts []string `json:"transcripts,omitempty"`
	Files       []string `json:"files"`             // copied from .hagos, into files/
	Reviews     []string `json:"reviews"`           // of Files: review.md, self-review.md and the earlier ones
	Skipped     []string `json:"skipped,omitempty"` // left out, with why

	Dir string `json:"dir"` // where it is, set when read
}

type archivedPR struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	State  string `json:"state"` // OPEN, MERGED, CLOSED
	Title  string `json:"title,omitempty"`
}

func archiveRoot() string { return filepath.Join(config.StateDir(), "archive") }

// archiveWorktree saves t's record and .hagos files in the archive and
// returns the folder. kind is the agent's Herdr kind and issue its issue,
// both found while its workspace was open. Run it before the worktree is
// removed; nothing in the worktree changes.
func archiveWorktree(t *target, kind string, issue Task, why string) (string, error) {
	name := filepath.Base(t.path)
	rec := archived{Name: name, Machine: fleet.LocalName(), Repo: t.repo.Name, GitHub: git.RepoSlug(t.repo.Primary),
		Path: t.path, Branch: t.branch, Base: reviewBase(t), Removed: time.Now().UTC().Truncate(time.Second),
		Why: why, SavedWork: t.savedWork, Harness: kind, Task: readTaskJSON(t.path), Files: []string{}, Reviews: []string{}}
	if head, err := git.Run(t.path, "rev-parse", "HEAD"); err == nil {
		rec.Head = head
	}
	rec.Work = workOf(t, rec.Base)
	if at, ok := git.AgentStarted(t.path); ok {
		rec.Started = &at
	}
	costs := usage.LoadCostCache()
	if usd, ok := costs.WorktreeCost(t.path); ok {
		rec.CostUSD = config.RoundUSD(usd)
	}
	costs.Save()
	if issue.ID != "" {
		rec.Issue = &infoIssue{Kind: issue.Kind, ID: issue.ID}
	}
	if rec.Work.CommitCount > 0 && rec.GitHub != "" {
		rec.PR = branchPR(t.repo.Primary, t.branch)
		// GC can remove the worktree before the watch sees the PR end.
		if rec.PR != nil {
			forgetPRState(rec.PR.URL, rec.PR.State)
			linkSteps(t.path, rec.PR.URL, "")
		}
	}
	rec.LastReply = latestReply(kind, t.path, reviewMark(t.cfg))
	msgs, more := yourMessages(kind, t.path, reviewMark(t.cfg))
	rec.YourMessages = msgs
	if hooks := hooksFor(kind); hooks.logs != nil {
		rec.Sessions = hooks.logs(t.path, false)
	}
	rec.Transcripts = archiveTranscripts(t.path)

	dir := filepath.Join(archiveRoot(), archiveSafe(t.repo.Name))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	// Written in a temporary folder and renamed when complete, so a
	// failure leaves no half record, and two removals at once (destroy and
	// the watch service) each get their own folder.
	tmp, err := os.MkdirTemp(dir, ".tmp-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp) // gone after the rename; left only on failure
	rec.Files, rec.Skipped = copyHagosFiles(t.path, filepath.Join(tmp, archiveFilesDir))
	if more > 0 {
		rec.Skipped = append(rec.Skipped, fmt.Sprintf("%d more of your messages (more than %d)", more, yourMessagesMax))
	}
	rec.Reviews = slices.DeleteFunc(slices.Clone(rec.Files), func(f string) bool { return !isReviewFile(f) })
	data, _ := json.MarshalIndent(rec, "", "  ")
	if err := os.WriteFile(filepath.Join(tmp, archiveRecord), append(data, '\n'), 0o600); err != nil {
		return "", err
	}
	base := archiveSafe(name) + "-" + rec.Removed.Local().Format("20060102-150405")
	for i := 1; ; i++ {
		final := filepath.Join(dir, base)
		if i > 1 {
			final = fmt.Sprintf("%s-%d", final, i)
		}
		err := os.Rename(tmp, final)
		if err == nil {
			cleanArchive(time.Now())
			return final, nil
		}
		if _, statErr := os.Stat(final); statErr != nil || i >= 20 {
			return "", err // not a name clash
		}
	}
}

// archiveSafe makes s safe as one folder name.
func archiveSafe(s string) string {
	s = strings.NewReplacer("/", "-", "\\", "-", "\x00", "").Replace(s)
	s = strings.TrimLeft(s, ".")
	if s == "" {
		return "-"
	}
	return s
}

// copyHagosFiles copies the regular files in the worktree's .hagos
// folder into dst. Anything in the worktree may have written them, so it
// reads through os.Root (a link can not lead outside the worktree), skips
// links, and stops at the size and count limits. Reviews go first, so big
// uploads can not push them out. It returns the files it copied and the
// ones it left out, with why.
func copyHagosFiles(worktree, dst string) (copied, skipped []string) {
	copied = []string{}
	root, err := os.OpenRoot(worktree)
	if err != nil {
		return copied, nil
	}
	defer root.Close()
	sub, err := root.OpenRoot(".hagos")
	if err != nil {
		return copied, nil // no .hagos folder
	}
	defer sub.Close()
	type file struct {
		path string
		size int64
	}
	var files []file
	more := 0
	_ = fs.WalkDir(sub.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == "." || d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() || archiveSkip[p] || strings.HasSuffix(p, ".tmp") {
			return nil
		}
		if len(files) >= archiveFilesMax {
			more++
			return nil
		}
		if info, err := d.Info(); err == nil {
			files = append(files, file{p, info.Size()})
		}
		return nil
	})
	slices.SortStableFunc(files, func(x, y file) int {
		return cmp.Compare(archiveOrder(x.path), archiveOrder(y.path))
	})
	total := int64(0)
	for _, f := range files {
		switch {
		case f.size > archiveFileMax:
			skipped = append(skipped, fmt.Sprintf("%s (%d MB, more than %d MB)", f.path, f.size>>20, archiveFileMax>>20))
			continue
		case total+f.size > archiveTotalMax:
			skipped = append(skipped, fmt.Sprintf("%s (the archive is full at %d MB)", f.path, archiveTotalMax>>20))
			continue
		}
		if err := copyRootFile(sub, f.path, filepath.Join(dst, filepath.FromSlash(f.path)), archiveFileMax); err != nil {
			skipped = append(skipped, f.path+" ("+err.Error()+")")
			continue
		}
		total += f.size
		copied = append(copied, f.path)
	}
	if more > 0 {
		skipped = append(skipped, fmt.Sprintf("%d more files (more than %d)", more, archiveFilesMax))
	}
	slices.Sort(copied)
	return copied, skipped
}

// isReviewFile: the reviews and self-reviews in .hagos, now and earlier.
func isReviewFile(p string) bool {
	return p == "review.md" || p == "self-review.md" ||
		strings.HasPrefix(p, "reviews/") || strings.HasPrefix(p, "self-reviews/")
}

// archiveOrder: reviews and learned.md first, then the other text, uploads
// last.
func archiveOrder(p string) int {
	switch {
	case isReviewFile(p) || p == path.Base(learnedFile):
		return 0
	case strings.HasPrefix(p, "uploads/"):
		return 2
	}
	return 1
}

func copyRootFile(root *os.Root, name, dst string, max int64) error {
	in, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// The file may have grown since it was measured.
	if _, err := io.Copy(out, io.LimitReader(in, max)); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// branchPR is the newest PR of branch, or nil when gh is not there, does
// not answer within 10 seconds or there is none.
func branchPR(dir, branch string) *archivedPR {
	if branch == "" {
		return nil
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "pr", "list", "--head", branch, "--state", "all", "--json", "number,state,url,title", "--limit", "1")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var prs []archivedPR
	if json.Unmarshal(out, &prs) != nil || len(prs) == 0 {
		return nil
	}
	return &prs[0]
}

// cleanArchive deletes the folders a failed archive left behind. The records
// stay for good.
func cleanArchive(now time.Time) {
	repos, _ := os.ReadDir(archiveRoot())
	for _, r := range repos {
		if !r.IsDir() {
			continue
		}
		dir := filepath.Join(archiveRoot(), r.Name())
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			info, err := e.Info()
			if err != nil || !e.IsDir() {
				continue
			}
			if strings.HasPrefix(e.Name(), ".tmp-") && info.ModTime().Before(now.Add(-time.Hour)) {
				_ = os.RemoveAll(filepath.Join(dir, e.Name()))
			}
		}
	}
}

// loadArchive reads every archived worktree, newest first. repo "" is all
// repos.
func loadArchive(repo string) []archived {
	var out []archived
	repos, _ := os.ReadDir(archiveRoot())
	for _, r := range repos {
		if !r.IsDir() || (repo != "" && r.Name() != archiveSafe(repo)) {
			continue
		}
		entries, _ := os.ReadDir(filepath.Join(archiveRoot(), r.Name()))
		for _, e := range entries {
			if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			dir := filepath.Join(archiveRoot(), r.Name(), e.Name())
			data, err := os.ReadFile(filepath.Join(dir, archiveRecord))
			if err != nil {
				continue
			}
			var rec archived
			if json.Unmarshal(data, &rec) != nil {
				continue
			}
			rec.ID, rec.Dir = r.Name()+"/"+e.Name(), dir
			if rec.Files == nil {
				rec.Files = []string{}
			}
			if rec.Reviews == nil {
				rec.Reviews = []string{}
			}
			out = append(out, rec)
		}
	}
	slices.SortStableFunc(out, func(x, y archived) int { return y.Removed.Compare(x.Removed) })
	return out
}

// findArchived is the newest archived worktree that has q as its id,
// folder, worktree name or branch.
func findArchived(all []archived, q string) (archived, bool) {
	for _, rec := range all {
		if rec.ID == q || path.Base(rec.ID) == q || rec.Name == q || (rec.Branch != "" && rec.Branch == q) {
			return rec, true
		}
	}
	return archived{}, false
}

// archiveRepo is the repo whose archive to look in: --repo, else the one we
// are in. "" is all of them.
func (a *app) archiveRepo() (string, error) {
	switch {
	case a.o.repo != "" && a.o.all:
		return "", errors.New("--repo is one repo and --all is every repo: use one of them")
	case a.o.all:
		return "", nil
	case a.o.repo != "":
		// The archive outlives the checkout, so its own names come first.
		// Not a stat: on a Mac that also finds a name in another case.
		repos, _ := os.ReadDir(archiveRoot())
		if slices.ContainsFunc(repos, func(e os.DirEntry) bool { return e.IsDir() && e.Name() == archiveSafe(a.o.repo) }) {
			return a.o.repo, nil
		}
		r, err := config.FindRepoByName(a.cfg, a.o.repo)
		if err != nil {
			return "", err
		}
		return r.Name, nil
	case a.r != nil:
		return a.r.Name, nil
	}
	return "", nil
}

// archiveArgs is argv for the archive of another machine. The command does
// not run in our repo there, so it is told which one to list or search. show
// is not: it looks in every repo when this one does not have the name.
func (a *app) archiveArgs(argv []string) []string {
	show := len(a.o.args) > 1 && a.o.args[1] == "show"
	if show || a.r == nil || a.o.repo != "" || a.o.all {
		return argv
	}
	return append([]string{"--repo", a.r.Name}, argv...)
}

// archiveCmd is `hagos archive [list|show <name>|search <words> [--transcripts]] [--all] [-o json]`.
func (a *app) archiveCmd(args []string) error {
	sub := "list"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	if a.o.output != "" && a.o.output != "json" {
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	}
	repo, err := a.archiveRepo()
	if err != nil {
		return err
	}
	switch sub {
	case "list", "ls":
		if len(args) > 0 {
			return errors.New("usage: hagos archive [list] [--all] [-o json]")
		}
		recs := loadArchive(repo)
		if a.o.output == "json" {
			if recs == nil {
				recs = []archived{}
			}
			return printJSON(map[string]any{"archive": recs})
		}
		printArchiveList(os.Stdout, recs, repo)
		return nil
	case "show":
		if len(args) != 1 {
			return errors.New("usage: hagos archive show <name>[@machine] [-o json] (a name from hagos archive)")
		}
		// This repo's first: another repo may have a worktree by that name.
		rec, ok := findArchived(loadArchive(repo), args[0])
		if !ok && repo != "" && a.o.repo == "" {
			rec, ok = findArchived(loadArchive(""), args[0])
		}
		if !ok {
			return fmt.Errorf("nothing in the archive is called %s (hagos archive --all lists it)", args[0])
		}
		if a.o.output == "json" {
			return printJSON(archivedShow{archived: rec, Learned: archivedLearned(rec)})
		}
		printArchived(os.Stdout, rec)
		return nil
	case "search":
		words := searchWords(args)
		if len(words) == 0 {
			return errors.New(archiveSearchUsage)
		}
		if a.o.transcripts {
			return a.searchTranscriptsCmd(repo, words)
		}

		recs := loadArchive(repo)
		results := searchArchive(recs, words)
		switch {
		case a.o.output == "json":
			return printJSON(map[string]any{"results": results})
		case len(recs) == 0:
			printArchiveList(os.Stdout, recs, repo)
		case len(results) == 0:
			hint := ""
			if repo != "" {
				hint = "; --all looks in every repo"
			}
			fmt.Printf("Nothing in %s has all of that in one paragraph. Try fewer words, or no quotes%s.\n", config.Plural(len(recs), "removed worktree"), hint)
		default:
			printSearch(os.Stdout, results)
		}
		return nil
	}
	return fmt.Errorf("unknown archive command %q (list, show, search)", sub)
}

// archivedShow is what archive show -o json gives: the record and the text
// of learned.md, which a program on another machine cannot read in dir.
type archivedShow struct {
	archived
	Learned string `json:"learned,omitempty"`
}

// learnedMax is how much of learned.md archive show gives.
const learnedMax = 32 << 10

// archivedLearned is the text of the archived learned.md, at most
// learnedMax bytes, cut at a line.
func archivedLearned(rec archived) string {
	if !slices.Contains(rec.Files, path.Base(learnedFile)) {
		return ""
	}
	root, err := os.OpenRoot(filepath.Join(rec.Dir, archiveFilesDir))
	if err != nil {
		return ""
	}
	defer root.Close()
	f, err := root.Open(path.Base(learnedFile))
	if err != nil {
		return ""
	}
	defer f.Close()
	data, _ := io.ReadAll(io.LimitReader(f, learnedMax+1))
	if len(data) > learnedMax {
		data = data[:learnedMax]
		if i := strings.LastIndexByte(string(data), '\n'); i >= 0 {
			data = data[:i+1]
		}
	}
	return strings.ToValidUTF8(string(data), "")
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func printArchiveList(w io.Writer, recs []archived, repo string) {
	if len(recs) == 0 {
		where := "the archive"
		if repo != "" {
			where = repo + "'s archive (--all: every repo)"
		}
		fmt.Fprintf(w, "Nothing in %s yet. A worktree goes there when destroy or gc removes it.\n", where)
		return
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "REMOVED\tREPO\tNAME\tWORK\tPR\tCOST\tWHY")
	for _, rec := range recs {
		work := "-"
		if rec.Work.CommitCount > 0 {
			work = config.Plural(rec.Work.CommitCount, "commit")
		}
		pr := "-"
		if rec.PR != nil {
			pr = fmt.Sprintf("#%d %s", rec.PR.Number, strings.ToLower(rec.PR.State))
		}
		cost := "-"
		if rec.CostUSD > 0 {
			cost = usage.FormatUSD(rec.CostUSD, true)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", rec.Removed.Local().Format("2006-01-02 15:04"), termSafe(rec.Repo),
			termSafe(path.Base(rec.ID)), work, pr, cost, truncate(termSafe(rec.Why), 50))
	}
	tw.Flush()
}

func printArchived(w io.Writer, rec archived) {
	line := func(k, v string) {
		if v != "" {
			fmt.Fprintf(w, "%-9s %s\n", k+":", termSafe(v))
		}
	}
	line("name", rec.Name)
	line("repo", rec.Repo)
	line("machine", rec.Machine)
	line("branch", rec.Branch)
	if rec.Started != nil {
		line("started", rec.Started.Local().Format("2006-01-02 15:04"))
	}
	line("removed", rec.Removed.Local().Format("2006-01-02 15:04")+" ("+rec.Why+")")
	if rec.Task != nil {
		line("task", truncate(firstLine(config.FirstNonEmpty(rec.Task.Title, rec.Task.Text)), 100))
	}
	if rec.Issue != nil {
		line("issue", rec.Issue.ID)
	}
	if rec.PR != nil {
		line("pr", fmt.Sprintf("#%d %s %s", rec.PR.Number, strings.ToLower(rec.PR.State), rec.PR.URL))
	}
	if wk := rec.Work; wk.CommitCount > 0 {
		line("work", fmt.Sprintf("%s, %s changed (+%d -%d)", config.Plural(wk.CommitCount, "commit"), config.Plural(wk.Files, "file"), wk.Insertions, wk.Deletions))
	}
	if rec.Work.Uncommitted > 0 {
		line("left", config.Plural(rec.Work.Uncommitted, "uncommitted file"))
	}
	if rec.CostUSD > 0 {
		line("cost", usage.FormatUSD(rec.CostUSD, true))
	}
	line("saved", rec.SavedWork)
	if len(rec.Work.Commits) > 0 {
		fmt.Fprintln(w, "\ncommits:")
		for _, c := range rec.Work.Commits {
			fmt.Fprintf(w, "  %.7s %s\n", c.SHA, termSafe(c.Subject))
		}
	}
	if rec.LastReply != nil {
		fmt.Fprintln(w, "\nlast reply:")
		for l := range strings.Lines(termSafe(rec.LastReply.Text)) {
			fmt.Fprintln(w, "  "+strings.TrimRight(l, "\n"))
		}
	}
	if len(rec.YourMessages) > 0 {
		fmt.Fprintln(w, "\nyour messages:")
		for _, m := range rec.YourMessages {
			at := ""
			if m.At != nil {
				at = m.At.Local().Format("2006-01-02 15:04") + "  "
			}
			text := termSafe(m.Text)
			if m.Truncated {
				text += " ..."
			}
			for i, l := range strings.Split(text, "\n") {
				if i == 0 {
					fmt.Fprintln(w, "  "+at+l)
				} else {
					fmt.Fprintln(w, "  "+strings.Repeat(" ", len(at))+l)
				}
			}
		}
	}
	if len(rec.Transcripts) > 0 {
		fmt.Fprintln(w, "\nsession logs (Hagos' copies, kept for good):")
		for _, s := range rec.Transcripts {
			fmt.Fprintln(w, "  "+termSafe(config.Tilde(s)))
		}
	} else if len(rec.Sessions) > 0 {
		// A record from before the copies.
		fmt.Fprintln(w, "\nsession logs (the harness may have deleted them; hagos transcripts may have a copy):")
		for _, s := range rec.Sessions {
			fmt.Fprintln(w, "  "+termSafe(config.Tilde(s)))
		}
	}
	if len(rec.Reviews) > 0 {
		fmt.Fprintln(w, "\nreviews:")
		for _, f := range rec.Reviews {
			fmt.Fprintln(w, "  "+termSafe(config.Tilde(filepath.Join(rec.Dir, archiveFilesDir, filepath.FromSlash(f)))))
		}
	}
	fmt.Fprintf(w, "\nfiles, in %s:\n", config.Tilde(filepath.Join(rec.Dir, archiveFilesDir)))
	if len(rec.Files) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	for _, f := range rec.Files {
		fmt.Fprintln(w, "  "+termSafe(f))
	}
	for _, f := range rec.Skipped {
		fmt.Fprintln(w, "  left out: "+termSafe(f))
	}
}

// termSafe drops control characters (escape sequences) from text others
// wrote, so it can not change the terminal. Newlines and tabs stay.
func termSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || (r >= 0x20 && r != 0x7f && !(r >= 0x80 && r < 0xa0)) {
			return r
		}
		return -1
	}, s)
}
