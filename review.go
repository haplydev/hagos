package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const reviewFile = ".agentctl/review.md"

var defaultReviewPrompt = `Review the changes on branch {branch} like a careful senior engineer.

What to review: the commits since {base} (git diff {base}...HEAD) and any uncommitted changes (git diff HEAD, git status).{issue}{earlier}

Look for bugs, missed edge cases, missing or weak tests, security problems, performance traps, and code that does not follow this repo's conventions (see CLAUDE.md / AGENTS.md if present). Skip style nits.

Do not change any files except {review_file}. Write your findings there in Markdown, most important first, in exactly this layout (it is read in a terminal Markdown viewer, so use blank lines between paragraphs and keep paragraphs short):

# Review of {branch}

One or two sentences: the overall verdict, and on a re-review which earlier findings are fixed.

## 1. Short title of the problem

**Severity:** high · **Where:** ` + "`path/to/file.py:120-140`" + `

What is wrong and why it matters. Code in fenced blocks with a language tag.

**Fix:** what to change, and the test to add.

---

## 2. Next finding

Severity is high (a bug or security problem users will hit), medium (likely trouble, a missing test) or low (worth fixing, not urgent). If nothing important is wrong, write only the heading and "No findings." under it. Then reply with a two line summary.`

// defaultFixPrompt points the author at file, a copy of the review that
// stays as it is when the next review replaces review.md (the agentctl-review
// mod shows that file where this prompt is).
func defaultFixPrompt(file string) string {
	return `A reviewer looked at your changes. The findings are in ` + file + `. Read them, fix the ones you agree with, and explain briefly why for any you skip. Run the relevant tests. Do not commit ` + file + `.`
}

// review starts a second agent in a "review" tab that reviews the branch.
// --fix waits for it and hands the findings to the agent that wrote the code;
// --send only hands over an existing review.
func (a *app) review(args []string) error {
	var t *target
	var err error
	switch {
	case len(args) == 1:
		t, err = a.resolve(args[0])
	case len(args) == 0 && a.r != nil && a.r.Checkout != a.r.Primary:
		t, err = a.resolve(a.r.Checkout)
	default:
		name, err := a.pickWorktree("review")
		if err != nil {
			return err
		}
		if t, err = a.resolve(name); err != nil {
			return err
		}
	}
	if err != nil {
		return err
	}
	if t.path == t.repo.Primary {
		return errors.New("review works on worktrees, not the primary checkout")
	}
	if t.ws == "" {
		opened, err := a.h.WorktreeOpen(t.repo.Primary, t.path, filepath.Base(t.path))
		if err != nil {
			return err
		}
		t.ws = opened.Workspace.WorkspaceID
	}
	if a.o.show {
		path := filepath.Join(t.path, reviewFile)
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("no review yet for %s (start one with: agentctl review %s)", filepath.Base(t.path), filepath.Base(t.path))
		}
		fmt.Printf("%s  (%s)\n\n", tilde(path), reviewState(t, false))
		printMarkdown(path, data)
		if earlier := earlierReviews(t.path); len(earlier) > 0 {
			fmt.Printf("\nEarlier reviews (%d), oldest first:\n", len(earlier))
			for _, f := range earlier {
				n, _ := countFindingsIn(f)
				fmt.Printf("  %s  (%s)\n", tilde(f), plural(n, "finding"))
			}
		}
		return nil
	}
	if a.o.send {
		return a.sendReview(t, "")
	}

	fmt.Printf("Starting a review of %s (the reviewer takes a few seconds to start)...\n", filepath.Base(t.path))
	rv, err := a.startReview(t, a.o.harness)
	if err != nil {
		return err
	}
	// Reviewing by hand takes back control: automatic rounds start over.
	st := loadAuto(t.path)
	st.Rounds, st.LimitNotified, st.SendWaiting = 0, false, false
	saveAuto(t.path, st)
	kind, name, blocked, base, tab := rv.kind, rv.name, rv.blocked, rv.base, rv.tab
	fmt.Printf("%s (agent %s) is reviewing %s against %s in herdr workspace %s\n", kind, name, orDash(t.branch), shortRef(t.path, base), t.ws)
	if blocked {
		fmt.Printf("  ! %s is waiting for input. Open the review tab to answer it.\n", kind)
	}
	if a.o.focus {
		_ = a.h.Focus(t.ws, tab.Tab.TabID)
	}
	if !a.o.fix {
		fmt.Printf("Findings go to %s\nRead them with:  agentctl review %s --show\nSend them with:  agentctl review %s --send\n",
			tilde(filepath.Join(t.path, reviewFile)), filepath.Base(t.path), filepath.Base(t.path))
		return nil
	}
	return a.waitAndSend(t, tab.RootPane.PaneID)
}

type startedReview struct {
	kind, name, base string
	blocked          bool
	tab              *Opened
}

// startReview opens a "review" tab and starts the reviewer agent in it.
// harness is --harness; "" uses review_harness, then codex, then claude.
func (a *app) startReview(t *target, harness string) (*startedReview, error) {
	base := reviewBase(t)
	if commits, _ := git(t.path, "rev-list", "--count", base+"..HEAD"); commits == "0" && len(changedFiles(t)) == 0 {
		return nil, fmt.Errorf("%s has no changes to review yet", filepath.Base(t.path))
	}

	// One review at a time; an old review tab is replaced.
	agents, _ := a.h.Agents()
	tabs, _ := a.h.Tabs(t.ws)
	for _, tab := range tabs {
		if tab.Label != "review" {
			continue
		}
		for _, ag := range agents {
			if ag.TabID == tab.TabID && ag.AgentStatus == "working" {
				return nil, fmt.Errorf("a review is still running in herdr workspace %s", t.ws)
			}
		}
		_ = a.h.TabClose(tab.TabID)
	}

	if err := mkdirIn(t.path, ".agentctl"); err != nil {
		return nil, err
	}
	earlier := archiveReview(t)
	if err := t.repo.ExcludePath(t.path, ".agentctl/"); err != nil {
		return nil, err
	}

	kind := harnessKind(firstNonEmpty(harness, t.cfg.ReviewHarness))
	if kind == "" {
		kind = "claude"
		if _, err := exec.LookPath("codex"); err == nil {
			kind = "codex" // a different model gives a real second opinion
		}
	}
	vars := templateVars(t.repo, t.cfg, t.path, t.branch, filepath.Base(t.path))
	vars["base"] = base
	vars["review_file"] = filepath.Join(t.path, reviewFile)
	vars["issue"] = ""
	vars["earlier"] = ""
	if earlier > 0 {
		vars["earlier"] = fmt.Sprintf(" This branch was reviewed before: the earlier reviews are in %s (oldest first). Check which of those findings are fixed now; do not repeat fixed ones, and say so when an earlier finding is still open.", filepath.Join(t.path, reviewsDir))
	}
	if task := parseTask([]string{workspaceLabel(a.h, t.ws)}, "", t.cfg); task.Kind == "github" {
		vars["issue"] = fmt.Sprintf(" The branch is for GitHub issue %s: read it with `%s` and check that the change does what was asked.", task.ID, task.githubView())
	} else if task.ID != "" && task.Kind != "prompt" {
		vars["issue"] = fmt.Sprintf(" The branch is for issue %s: look it up (Linear or Sentry) and check that the change does what was asked.", task.ID)
	}
	prompt := expand(firstNonEmpty(t.cfg.Prompts["review"], defaultReviewPrompt), vars)

	tab, err := a.h.TabCreate(t.ws, t.path, "review", nil)
	if err != nil {
		return nil, err
	}
	blocked, name, err := a.startAgentKind(kind, t.cfg.ReviewArgs, tab.RootPane.PaneID, "review-"+filepath.Base(t.path), prompt)
	if err != nil {
		return nil, err
	}
	st := loadAuto(t.path)
	if head, err := git(t.path, "rev-parse", "HEAD"); err == nil {
		st.ReviewedHead = head
	}
	st.Pending = false
	saveAuto(t.path, st)
	return &startedReview{kind: kind, name: name, base: base, blocked: blocked, tab: tab}, nil
}

// waitAndSend waits for the reviewer to finish, then hands over the findings.
func (a *app) waitAndSend(t *target, reviewer string) error {
	fmt.Println("Waiting for the review (Ctrl-C stops waiting, the review keeps going)...")
	// Wait for the turn to start first, so an idle state before it does not count.
	_, _ = a.h.AgentWait(reviewer, time.Minute, "working", "blocked")
	for {
		ag, err := a.h.AgentWait(reviewer, time.Hour)
		if err != nil {
			return err
		}
		if ag.AgentStatus != "blocked" {
			break
		}
		fmt.Println("The reviewer is waiting for your input in the review tab...")
		if _, err := a.h.AgentWait(reviewer, time.Hour, "working"); err != nil {
			return err
		}
	}
	return a.sendReview(t, reviewer)
}

// sendReview prompts the author agent (the one that is not the reviewer) to
// act on the findings.
func (a *app) sendReview(t *target, reviewer string) error {
	n, err := countFindings(t.path)
	if err != nil {
		return fmt.Errorf("no review found at %s (is the review done?)", tilde(filepath.Join(t.path, reviewFile)))
	}
	if n == 0 {
		fmt.Println("The reviewer found nothing important. Nothing to send.")
		return nil
	}
	author := a.authorAgent(t, reviewer)
	switch {
	case author == nil:
		return fmt.Errorf("no author agent runs in %s; the findings are in %s", filepath.Base(t.path), tilde(filepath.Join(t.path, reviewFile)))
	case author.AgentStatus == "blocked":
		return fmt.Errorf("the author agent is waiting for input; answer it first, then run: agentctl review %s --send", filepath.Base(t.path))
	}
	if err := a.sendFindings(t, author); err != nil {
		return err
	}
	fmt.Printf("Sent the review to %s. It is working on the findings.\n", firstNonEmpty(author.Name, author.PaneID))
	return nil
}

// authorAgent is the agent in the worktree's workspace that is not a reviewer.
func (a *app) authorAgent(t *target, reviewer string) *Agent {
	agents, _ := a.h.Agents()
	tabs, _ := a.h.Tabs(t.ws)
	reviewTabs := map[string]bool{}
	for _, tab := range tabs {
		if tab.Label == "review" {
			reviewTabs[tab.TabID] = true
		}
	}
	for _, ag := range agents {
		if ag.WorkspaceID == t.ws && ag.PaneID != reviewer && !reviewTabs[ag.TabID] {
			return &ag
		}
	}
	return nil
}

func (a *app) sendFindings(t *target, author *Agent) error {
	prompt := t.cfg.Prompts["fix"]
	if prompt == "" {
		file, err := snapshotReview(t.path)
		if err != nil {
			return err
		}
		prompt = defaultFixPrompt(file)
	}
	if t.cfg.AutoReview {
		prompt += " When you are done, commit the fixes; the commit gets reviewed again."
	}
	return a.h.AgentPrompt(author.PaneID, prompt)
}

// snapshotReview copies the review to .agentctl/review-<hash>.md, named by
// its content, and returns that path relative to the worktree.
func snapshotReview(worktree string) (string, error) {
	data, err := readIn(worktree, reviewFile)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	rel := ".agentctl/review-" + hex.EncodeToString(sum[:4]) + ".md"
	return rel, writeIn(worktree, rel, data, 0o644)
}

// countFindings counts the numbered findings in the review file.
func countFindings(worktree string) (int, error) {
	return countFindingsIn(filepath.Join(worktree, reviewFile))
}

func countFindingsIn(path string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	// Findings are "## 1. Title" headings. Older reviews are a plain
	// numbered list; count that only when there are no such headings, so a
	// numbered list inside a finding is not counted.
	headings, items := 0, 0
	for line := range strings.SplitSeq(string(data), "\n") {
		if findingHeading.MatchString(line) {
			headings++
		} else if findingLine.MatchString(line) {
			items++
		}
	}
	if headings > 0 {
		return headings, nil
	}
	return items, nil
}

// printMarkdown shows a Markdown file, rendered by Glow when it is installed
// and the output is a terminal, else as it is. Glow writes to a buffer, not
// the terminal: on a terminal it asks for its colors and waits for an answer
// that not every terminal (or multiplexer) gives. GLAMOUR_STYLE picks the
// style (default dark).
func printMarkdown(path string, data []byte) {
	width := terminalWidth()
	if glow, err := exec.LookPath("glow"); err == nil && width > 0 {
		style := firstNonEmpty(os.Getenv("GLAMOUR_STYLE"), "dark")
		var out bytes.Buffer
		cmd := exec.Command(glow, "-s", style, "-w", strconv.Itoa(min(width, 100)), path)
		cmd.Stdout = &out
		if cmd.Run() == nil && out.Len() > 0 {
			os.Stdout.Write(out.Bytes())
			return
		}
	}
	os.Stdout.Write(data)
}

// terminalWidth is the width of the terminal on stdout, 0 when it is not one.
func terminalWidth() int {
	var ws struct{ Row, Col, X, Y uint16 }
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, os.Stdout.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws)))
	if errno != 0 {
		return 0
	}
	return int(ws.Col)
}

// reviewBase is where the branch left origin's default branch (or the
// primary checkout's branch when there is no origin).
func reviewBase(t *target) string {
	for _, ref := range []string{"refs/remotes/origin/HEAD", t.repo.primaryBranch()} {
		if ref == "" {
			continue
		}
		if mb, err := git(t.path, "merge-base", "HEAD", ref); err == nil {
			return mb
		}
	}
	return "HEAD"
}

func (r *Repo) primaryBranch() string {
	b, _ := git(r.Primary, "symbolic-ref", "--quiet", "--short", "HEAD")
	return b
}

func shortRef(dir, sha string) string {
	if s, err := git(dir, "rev-parse", "--short", sha); err == nil {
		return s
	}
	return sha
}

func workspaceLabel(h Mux, ws string) string {
	if ws == "" {
		return ""
	}
	wss, _ := h.Workspaces()
	for _, w := range wss {
		if w.WorkspaceID == ws {
			return w.Label
		}
	}
	return ""
}

const reviewsDir = ".agentctl/reviews"

// archiveReview moves the current review into .agentctl/reviews/, named by
// when it was written and the commit it looked at, so a new review does not
// wipe it. It returns how many earlier reviews there are now.
func archiveReview(t *target) int {
	_ = inRoot(t.path, func(root *os.Root) error {
		info, err := root.Stat(reviewFile)
		if err != nil {
			return err
		}
		name := info.ModTime().Format("2006-01-02-1504")
		if head := loadAuto(t.path).ReviewedHead; len(head) >= 7 {
			name += "-" + head[:7]
		}
		if err := root.MkdirAll(reviewsDir, 0o755); err != nil {
			return err
		}
		dst := filepath.Join(reviewsDir, name+".md")
		for i := 2; ; i++ {
			if _, err := root.Lstat(dst); os.IsNotExist(err) {
				break
			}
			dst = filepath.Join(reviewsDir, fmt.Sprintf("%s-%d.md", name, i))
		}
		return root.Rename(reviewFile, dst)
	})
	return len(earlierReviews(t.path))
}

// earlierReviews lists the archived reviews, oldest first (by when they
// were written; names can tie within a minute).
func earlierReviews(worktree string) []string {
	files, _ := filepath.Glob(filepath.Join(worktree, reviewsDir, "*.md"))
	mod := map[string]time.Time{}
	for _, f := range files {
		if info, err := os.Stat(f); err == nil {
			mod[f] = info.ModTime()
		}
	}
	sort.SliceStable(files, func(i, j int) bool {
		if !mod[files[i]].Equal(mod[files[j]]) {
			return mod[files[i]].Before(mod[files[j]])
		}
		return files[i] < files[j]
	})
	return files
}
