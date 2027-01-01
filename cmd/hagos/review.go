package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/harness"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/sent"
)

const reviewFile = ".hagos/review.md"

// skippedFile is where the author says which findings of the last round it
// did not fix, for the check of the fixes.
const skippedFile = ".hagos/review-skipped.md"

// findingLayout is how a review file shows its findings (parseReview).
const findingLayout = `## 1. Short title of the problem

**Severity:** high · **Where:** ` + "`path/to/file.py:120-140`" + `

What is wrong and why it matters. Code in fenced blocks with a language tag.

**Fix:** what to change, and the test to add.

---

## 2. Next finding

Severity is high (a bug or security problem users will hit), medium (likely trouble, a missing test) or low (worth fixing, not urgent).`

var defaultReviewPrompt = `Review the changes on branch {branch} like a careful senior engineer.

What to review: the commits since {base} (git diff {base}...HEAD) and any uncommitted changes (git diff HEAD, git status).{issue}{earlier}{task}

Look for bugs, missed edge cases, missing or weak tests, security problems, performance traps, and code that does not follow this repo's conventions (see CLAUDE.md / AGENTS.md if present).

Flag dense code when distinct steps or tests run together, even if the formatter accepts it. Respect the repo's explicit style rules and skip isolated style nits.

Go through this list for each place the change touches:

{checklist}

Do not change any files except {review_file}. Write your findings there in Markdown, most important first, in exactly this layout (it is read in a terminal Markdown viewer, so use blank lines between paragraphs and keep paragraphs short):

# Review of {branch}

One or two sentences: the overall verdict, and on a re-review which earlier findings are fixed.

` + findingLayout + ` If nothing important is wrong, write only the heading and "No findings." under it. Then reply with a two line summary.`

// fixCheckMark starts the prompt of the check after the last round, and tells
// its session log from the author's.
const fixCheckMark = "Check the fixes for the last review of branch"

const fixCheckPrompt = fixCheckMark + ` {branch}. This is not a new review: look only at what is asked here.

The findings are in {findings}. The author has changed the code since then. See how with git log {reviewed}..HEAD and git diff {reviewed}. Leave out what came in from the base branch with a merge or a rebase.

The author may have skipped findings. If {skipped_file} is there, it says why.

Decide for each finding if it is fixed, skipped for a good reason, or still open. Read the code, and do not trust that a commit message is right. Also look for new problems that these fixes made. Do not report other problems, also when you see them.

Do not change any files except {review_file}. Write there, in Markdown and in exactly this layout (it is read in a terminal Markdown viewer, so use blank lines between paragraphs and keep paragraphs short):

# Review of {branch}

One or two sentences, not a list: which findings are fixed, and which were skipped for a good reason.

` + findingLayout + ` Write only the findings that are still open, and the new problems the fixes made. If there are none, write only the heading, the sentences and "No findings." under it. Then reply with a two line summary.`

// defaultFixPrompt points the author at file, a copy of the review that
// stays as it is when the next review replaces review.md (the hagos-review
// mod shows that file where this prompt is).
func defaultFixPrompt(file string) string {
	return `A reviewer looked at your changes. The findings are in ` + file + `. Read them, fix the ones you agree with, and explain briefly why for any you skip. Run the relevant tests. Do not commit ` + file + `. If the branch has a PR and your fixes make its title or body wrong, update ` + prFile + ` to say what the PR does now (do not commit it either); hagos ship puts it in the PR.`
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
	if a.o.output != "" && (a.o.output != "json" || !a.o.show) {
		return fmt.Errorf("unknown output format %q (supported: json, with --show)", a.o.output)
	}
	if a.o.show && a.o.output == "json" {
		// Before the worktree is opened in Herdr: reading changes nothing.
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(a.shownReview(t))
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
			return fmt.Errorf("no review yet for %s (start one with: hagos review %s)", filepath.Base(t.path), filepath.Base(t.path))
		}
		fmt.Printf("%s  (%s)\n\n", config.Tilde(path), reviewState(t, false))
		printMarkdown(path, data)
		if earlier := earlierReviews(t.path); len(earlier) > 0 {
			fmt.Printf("\nEarlier reviews (%d), oldest first:\n", len(earlier))
			for _, f := range earlier {
				n, _ := countFindingsIn(f)
				fmt.Printf("  %s  (%s)\n", config.Tilde(f), config.Plural(n, "finding"))
			}
		}
		return nil
	}
	if a.o.send {
		return a.sendReview(t, "")
	}

	fmt.Printf("Starting a review of %s (the reviewer takes a few seconds to start)...\n", filepath.Base(t.path))
	rv, err := a.startReview(t, a.o.harness, "")
	if err != nil {
		return err
	}
	// Reviewing by hand takes back control: automatic rounds start over.
	st := loadAuto(t.path)
	st.Rounds, st.SendWaiting = 0, false
	saveAuto(t.path, st)
	kind, name, blocked, base, tab := rv.kind, rv.name, rv.blocked, rv.base, rv.tab
	fmt.Printf("%s (agent %s) is reviewing %s against %s in workspace %s\n", kind, name, config.OrDash(t.branch), shortRef(t.path, base), t.ws)
	if blocked {
		fmt.Printf("  ! %s is waiting for input. Open the review tab to answer it.\n", kind)
	}
	if a.o.focus {
		_ = a.h.Focus(t.ws, tab.Tab.TabID)
	}
	if !a.o.fix {
		fmt.Printf("Findings go to %s\nRead them with:  hagos review %s --show\nSend them with:  hagos review %s --send\n",
			config.Tilde(filepath.Join(t.path, reviewFile)), filepath.Base(t.path), filepath.Base(t.path))
		return nil
	}
	return a.waitAndSend(t, tab.RootPane.PaneID)
}

type startedReview struct {
	kind, name, base string
	blocked          bool
	tab              *mux.Opened
}

// startReview opens a "review" tab and starts the reviewer agent in it.
// harnessArg is --harness; "" uses review_harness, then codex, then claude.
// With reviewed, the commit the last review looked at, the reviewer only
// checks the fixes since then; "" is a review of the whole branch.
func (a *app) startReview(t *target, harnessArg, reviewed string) (*startedReview, error) {
	base := reviewBase(t)
	if commits, _ := git.Run(t.path, "rev-list", "--count", base+"..HEAD"); commits == "0" && len(changedFiles(t)) == 0 {
		return nil, fmt.Errorf("%s has no changes to review yet", filepath.Base(t.path))
	}

	kind := harness.Kind(config.FirstNonEmpty(harnessArg, t.cfg.ReviewHarness))
	if kind == "" {
		kind = defaultReviewKind(t.cfg.Kind())
	}
	if err := checkHeld(kind); err != nil {
		return nil, err // the old review and its tab stay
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
				return nil, fmt.Errorf("a review is still running in workspace %s", t.ws)
			}
		}
		_ = a.h.TabClose(tab.TabID)
	}

	if err := git.MkdirIn(t.path, ".hagos"); err != nil {
		return nil, err
	}
	findings := ""
	if reviewed != "" {
		var err error
		if findings, err = snapshotReview(t.path); err != nil {
			return nil, fmt.Errorf("could not copy the last review: %w", err)
		}
	}
	earlier := archiveReview(t)
	if err := t.repo.ExcludePath(t.path, ".hagos/"); err != nil {
		return nil, err
	}

	vars := config.TemplateVars(t.repo, t.cfg, t.path, t.branch, filepath.Base(t.path))
	vars["base"] = base
	vars["review_file"] = filepath.Join(t.path, reviewFile)
	vars["checklist"] = reviewChecklist
	vars["issue"] = ""
	vars["earlier"] = ""
	if earlier > 0 {
		vars["earlier"] = fmt.Sprintf(" This branch was reviewed before: the earlier reviews are in %s (oldest first). Check which of those findings are fixed now; do not repeat fixed ones, and say so when an earlier finding is still open.", filepath.Join(t.path, reviewsDir))
	}
	if task := a.issueOf(t); task.Kind == "github" {
		vars["issue"] = fmt.Sprintf(" The branch is for GitHub issue %s: read it with `%s` and check that the change does what was asked.", task.ID, task.githubView())
	} else if task.ID != "" {
		vars["issue"] = fmt.Sprintf(" The branch is for issue %s: look it up (Linear or Sentry) and check that the change does what was asked.", task.ID)
	}
	tmpl := config.FirstNonEmpty(t.cfg.Prompts["review"], defaultReviewPrompt)
	if reviewed != "" {
		tmpl = fixCheckPrompt
		vars["findings"], vars["reviewed"], vars["skipped_file"] = findings, reviewed, skippedFile
	}
	prompt := config.Expand(tmpl, vars)
	if strings.Contains(tmpl, "{task}") {
		// Last, and not in vars: a placeholder in what you wrote stays as it
		// is. {env.X} would become the value from the env file.
		kind := t.cfg.Kind()
		if author := a.authorAgent(t, ""); author != nil {
			kind = author.Kind
		}
		prompt = strings.ReplaceAll(prompt, "{task}", askedFor(t, kind))
	}

	tab, err := a.h.TabCreate(t.ws, t.path, "review", nil)
	if err != nil {
		return nil, err
	}
	blocked, name, err := a.startAgentKind(t.path, kind, t.cfg.ReviewArgs, tab.RootPane.PaneID, reviewerBase(t.path), prompt)
	if err != nil {
		if name == "" { // failed before the reviewer could start
			_ = a.h.TabClose(tab.Tab.TabID)
		}
		return nil, err
	}
	st := loadAuto(t.path)
	if head, err := git.Run(t.path, "rev-parse", "HEAD"); err == nil {
		st.ReviewedHead = head
	}
	st.Pending = false
	st.FixCheck, st.FixesOpen, st.LimitNotified = reviewed != "", false, false
	saveAuto(t.path, st)
	return &startedReview{kind: kind, name: name, base: base, blocked: blocked, tab: tab}, nil
}

// reviewerBase is what startReview names the reviewer of worktree, before
// agentStart makes it a free agent name.
func reviewerBase(worktree string) string { return "review-" + filepath.Base(worktree) }

// isReviewerSession tells a reviewer's session log of worktree by its first
// prompt: the review prompt itself (review is its reviewMark), the check of
// the last fixes, or the line that names the reviewer's prompt file
// (.hagos/prompt-review-<name>-<hash>.md). The author's prompt file has
// the author's name, which never starts with the reviewer's.
func isReviewerSession(first, review, worktree string) bool {
	if review != "" && strings.Contains(first, review) || strings.HasPrefix(first, fixCheckMark) {
		return true
	}
	return strings.Contains(first, ".hagos/"+reviewerPromptPrefix(worktree))
}

// reviewerPromptPrefix is how the names of the prompt files (promptFile) of
// worktree's reviewers start.
func reviewerPromptPrefix(worktree string) string {
	return "prompt-" + agentBaseName(reviewerBase(worktree)) + "-"
}

// reviewMark is the start of the review prompt, up to its first
// placeholder: what tells a reviewer's session log from the author's in the
// same folder. "" when that is too short to tell.
func reviewMark(cfg config.Config) string {
	mark, _, _ := strings.Cut(promptMark(config.FirstNonEmpty(cfg.Prompts["review"], defaultReviewPrompt)), "{")
	if mark = strings.TrimSpace(mark); len([]rune(mark)) < 12 {
		return ""
	}
	return mark
}

// defaultReviewKind picks the reviewer when review_harness is not set:
// codex when installed (a different model gives a real second opinion),
// else claude when installed, else the repo's own harness.
func defaultReviewKind(authorKind string) string {
	if authorKind != "codex" {
		if _, err := exec.LookPath("codex"); err == nil {
			return "codex"
		}
	}
	if _, err := exec.LookPath("claude"); err == nil {
		return "claude"
	}
	return config.FirstNonEmpty(authorKind, "claude")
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
		return fmt.Errorf("no review found at %s (is the review done?)", config.Tilde(filepath.Join(t.path, reviewFile)))
	}
	if n == 0 {
		fmt.Println("The reviewer found nothing important. Nothing to send.")
		clearSendWaiting(t.path)
		return nil
	}
	author := a.authorAgent(t, reviewer)
	switch {
	case author == nil:
		return fmt.Errorf("no author agent runs in %s; the findings are in %s", filepath.Base(t.path), config.Tilde(filepath.Join(t.path, reviewFile)))
	case author.AgentStatus == "blocked":
		return fmt.Errorf("the author agent is waiting for input; answer it first, then run: hagos review %s --send", filepath.Base(t.path))
	}
	if err := a.sendFindings(t, author); err != nil {
		return err
	}
	clearSendWaiting(t.path)
	fmt.Printf("Sent the review to %s. It is working on the findings.\n", config.FirstNonEmpty(author.Name, author.PaneID))
	return nil
}

// clearSendWaiting notes that the findings an auto review left for the
// author went by hand (review --send), so the watch does not send them
// again and feedback no longer waits for them.
func clearSendWaiting(worktree string) {
	if st := loadAuto(worktree); st.SendWaiting {
		st.SendWaiting = false
		saveAuto(worktree, st)
	}
}

// reviewWaiting says whether an auto review's findings wait for the
// author: the watch hands them over once it has been idle for a while.
// Only with auto_review on, as the watch sends them only then.
func reviewWaiting(t *target) bool {
	return t.cfg.AutoReview && loadAuto(t.path).SendWaiting
}

// reviewerRunning says whether a reviewer works in t's workspace now, or
// waits for input there: an agent in a "review" tab that is working or
// blocked. False when the backend cannot say.
func (a *app) reviewerRunning(t *target) bool {
	if t.ws == "" || a.h == nil {
		return false
	}
	agents, err := a.h.Agents()
	if err != nil {
		return false
	}
	tabs, _ := a.h.Tabs(t.ws)
	reviewTabs := reviewTabsOf(tabs)
	return slices.ContainsFunc(agents, func(ag mux.Agent) bool {
		return ag.WorkspaceID == t.ws && reviewTabs[ag.TabID] && (ag.AgentStatus == "working" || ag.AgentStatus == "blocked")
	})
}

// authorAgent is the agent in the worktree's workspace that is not a reviewer.
func (a *app) authorAgent(t *target, reviewer string) *mux.Agent {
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

func (a *app) sendFindings(t *target, author *mux.Agent) error {
	prompt := t.cfg.Prompts["fix"]
	if prompt == "" {
		file, err := snapshotReview(t.path)
		if err != nil {
			return err
		}
		prompt = defaultFixPrompt(file)
	}
	if t.cfg.AutoReview {
		_ = git.RemoveIn(t.path, skippedFile) // of an earlier review
		prompt += fixNote(t)
	}
	_ = sent.Record(t.path, sent.FromReview, prompt)
	return a.h.AgentPrompt(author.PaneID, prompt)
}

// fixNote tells the author what happens to its fixes under auto_review.
func fixNote(t *target) string {
	switch loadAuto(t.path).next(t) {
	case fullReview:
		return " When you are done, commit the fixes; the commit gets reviewed again."
	case fixReview:
		return " When you are done, commit the fixes; a reviewer then checks each finding once more. If you skip any, write one line for each with the reason in " + skippedFile + " (do not commit it)."
	}
	return " When you are done, commit the fixes."
}

// snapshotReview copies the review to .hagos/review-<hash>.md, named by
// its content, and returns that path relative to the worktree.
func snapshotReview(worktree string) (string, error) {
	data, err := git.ReadIn(worktree, reviewFile)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	rel := ".hagos/review-" + hex.EncodeToString(sum[:4]) + ".md"
	return rel, git.WriteIn(worktree, rel, data, 0o644)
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
	return len(parseReview(string(data)).Findings), nil
}

// parsedReview is a review file, taken apart.
type parsedReview struct {
	Title    string
	Verdict  string
	Findings []fleet.ReviewFinding
}

var (
	findingSeverity = regexp.MustCompile(`(?i)\*\*Severity:?\*\*:?\s*(\w+)`)
	findingWhere    = regexp.MustCompile(`(?i)\*\*Where:?\*\*:?\s*(.+)$`)
)

// parseReview reads the layout the review prompt asks for. Findings are
// "## 1. Title" headings. Older reviews are a plain numbered list; those
// lines count only when there are no such headings, so a numbered list
// inside a finding is not a finding.
func parseReview(text string) parsedReview {
	var rv parsedReview
	var head, items []string
	var cur *fleet.ReviewFinding
	var body []string
	flush := func() {
		if cur != nil {
			// Without the "---" line between two findings.
			cur.Body = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(strings.Join(body, "\n")), "---"))
			rv.Findings = append(rv.Findings, *cur)
		}
		cur, body = nil, nil
	}
	for line := range strings.SplitSeq(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		switch {
		case findingHeading.MatchString(line):
			flush()
			cur = &fleet.ReviewFinding{N: len(rv.Findings) + 1, Title: strings.TrimSpace(findingHeading.ReplaceAllString(line, ""))}
		case cur != nil:
			if m := findingSeverity.FindStringSubmatch(line); m != nil && cur.Severity == "" {
				cur.Severity = severityName(m[1])
				if w := findingWhere.FindStringSubmatch(line); w != nil {
					cur.Where = strings.TrimSpace(strings.ReplaceAll(w[1], "`", ""))
				}
				continue
			}
			body = append(body, line)
		case strings.HasPrefix(line, "# "):
			rv.Title = strings.TrimSpace(line[2:])
		default:
			if findingLine.MatchString(line) {
				items = append(items, strings.TrimSpace(findingLine.ReplaceAllString(line, "")))
			}
			head = append(head, line)
		}
	}
	flush()
	rv.Verdict = strings.TrimSpace(strings.Join(head, "\n"))
	if len(rv.Findings) == 0 {
		for i, item := range items {
			rv.Findings = append(rv.Findings, fleet.ReviewFinding{N: i + 1, Title: item})
		}
	}
	return rv
}

// severityName is high, medium or low for what the reviewer wrote, else "".
func severityName(s string) string {
	switch s = strings.ToLower(s); {
	case strings.HasPrefix(s, "h"), s == "critical":
		return "high"
	case strings.HasPrefix(s, "m"):
		return "medium"
	case strings.HasPrefix(s, "l"):
		return "low"
	}
	return ""
}

// reviewOutput is `hagos review --show -o json`.
type reviewOutput struct {
	Name     string                `json:"name"`
	State    string                `json:"state"` // as review_state in list -o json
	Path     string                `json:"path,omitempty"`
	At       *time.Time            `json:"at,omitempty"` // when it was written
	Title    string                `json:"title,omitempty"`
	Verdict  string                `json:"verdict,omitempty"`
	Findings []fleet.ReviewFinding `json:"findings"`
	Earlier  []earlierReview       `json:"earlier"` // the reviews before it, oldest first
}

type earlierReview struct {
	Path     string    `json:"path"`
	At       time.Time `json:"at"`
	Findings int       `json:"findings"`
}

// shownReview is the worktree's review for -o json. No review yet is no
// error there: the state says so.
func (a *app) shownReview(t *target) reviewOutput {
	state, _ := reviewStateOf(reviewState(t, a.reviewerRunning(t)))
	out := reviewOutput{Name: filepath.Base(t.path), State: state, Findings: []fleet.ReviewFinding{}, Earlier: []earlierReview{}}
	path := filepath.Join(t.path, reviewFile)
	if data, err := os.ReadFile(path); err == nil {
		rv := parseReview(string(data))
		out.Path, out.Title, out.Verdict = path, rv.Title, rv.Verdict
		if rv.Findings != nil {
			out.Findings = rv.Findings
		}
		if info, err := os.Stat(path); err == nil {
			at := info.ModTime()
			out.At = &at
		}
	}
	for _, f := range earlierReviews(t.path) {
		n, _ := countFindingsIn(f)
		e := earlierReview{Path: f, Findings: n}
		if info, err := os.Stat(f); err == nil {
			e.At = info.ModTime()
		}
		out.Earlier = append(out.Earlier, e)
	}
	return out
}

// reviewStateOf splits what reviewState says into the state as one word
// (none, needed, reviewing, outdated, clean, findings) and the number of
// findings.
func reviewStateOf(text string) (state string, findings int) {
	switch text {
	case "-", "":
		return "none", 0
	case "needed", "reviewing", "outdated", "clean":
		return text, 0
	}
	n, _, _ := strings.Cut(text, " ")
	findings, _ = strconv.Atoi(n)
	return "findings", findings
}

// printMarkdown shows a Markdown file, rendered by Glow when it is installed
// and the output is a terminal, else as it is. Glow writes to a buffer, not
// the terminal: on a terminal it asks for its colors and waits for an answer
// that not every terminal (or multiplexer) gives. GLAMOUR_STYLE picks the
// style (default dark).
func printMarkdown(path string, data []byte) {
	width := terminalWidth()
	if glow, err := exec.LookPath("glow"); err == nil && width > 0 {
		style := config.FirstNonEmpty(os.Getenv("GLAMOUR_STYLE"), "dark")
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
	for _, ref := range []string{"refs/remotes/origin/HEAD", primaryBranch(t.repo)} {
		if ref == "" {
			continue
		}
		if mb, err := git.Run(t.path, "merge-base", "HEAD", ref); err == nil {
			return mb
		}
	}
	return "HEAD"
}

func primaryBranch(r *git.Repo) string {
	b, _ := git.Run(r.Primary, "symbolic-ref", "--quiet", "--short", "HEAD")
	return b
}

func shortRef(dir, sha string) string {
	if s, err := git.Run(dir, "rev-parse", "--short", sha); err == nil {
		return s
	}
	return sha
}

func workspaceLabel(h mux.Mux, ws string) string {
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

const reviewsDir = ".hagos/reviews"

// archiveReview moves the current review into .hagos/reviews/, named by
// when it was written and the commit it looked at, so a new review does not
// wipe it. It returns how many earlier reviews there are now.
func archiveReview(t *target) int {
	suffix := ""
	if head := loadAuto(t.path).ReviewedHead; len(head) >= 7 {
		suffix = "-" + head[:7]
	}
	_ = keepOld(t.path, reviewFile, reviewsDir, suffix)
	return len(earlierReviews(t.path))
}

// keepOld moves file into dir, both relative to the worktree, named by when
// the file was written plus suffix, so a new one does not wipe it.
func keepOld(worktree, file, dir, suffix string) error {
	return git.InRoot(worktree, func(root *os.Root) error {
		info, err := root.Lstat(file)
		if err != nil {
			return err
		}
		name := info.ModTime().Format("2006-01-02-1504") + suffix
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		dst := filepath.Join(dir, name+".md")
		for i := 2; ; i++ {
			if _, err := root.Lstat(dst); os.IsNotExist(err) {
				break
			}
			dst = filepath.Join(dir, fmt.Sprintf("%s-%d.md", name, i))
		}
		return root.Rename(file, dst)
	})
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
