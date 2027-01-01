package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/sent"
)

// ship pushes a worktree's branch and opens a PR for it (a draft with --draft) (or pushes to
// the PR it already has). The agent that wrote the code writes the PR text
// (pr_description = "agent"); with "commits", or no agent, it is made from
// the commits, the issue and the review. Before a new PR, that agent first
// reviews its own change (self_review, see selfreview.go).
func (a *app) ship(args []string) error {
	var t *target
	var err error
	switch {
	case len(args) == 1:
		t, err = a.resolve(args[0])
	case len(args) == 0 && a.r != nil && a.r.Checkout != a.r.Primary:
		t, err = a.resolve(a.r.Checkout)
	default:
		name, perr := a.pickWorktree("ship")
		if perr != nil {
			return perr
		}
		t, err = a.resolve(name)
	}
	if err != nil {
		return err
	}
	name := filepath.Base(t.path)
	if t.path == t.repo.Primary || t.branch == "" {
		return errors.New("ship works on a worktree branch, not the primary checkout")
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return errors.New("ship needs the GitHub CLI (gh)")
	}
	if files := changedFiles(t); len(files) > 0 {
		if len(files) > 5 {
			files = append(files[:5], "...")
		}
		return fmt.Errorf("%s has uncommitted changes (%s). Commit them first, or ask the agent to", name, strings.Join(files, ", "))
	}
	base := reviewBase(t)
	if ahead, _ := git.Run(t.path, "rev-list", "--count", base+"..HEAD"); ahead == "0" || ahead == "" {
		return fmt.Errorf("%s has no commits to ship", name)
	}

	if err := checkOutsideFiles(t, base); err != nil {
		return err
	}

	pr := findPR(t.path, t.branch)
	if pr != nil && pr.State == "MERGED" {
		return fmt.Errorf("%s was already merged in PR #%d; clean it up with: hagos gc", name, pr.Number)
	}
	newPR := pr == nil || pr.State != "OPEN"
	if err := a.capShip(t, pr, newPR); err != nil {
		return err
	}
	if newPR && !a.o.dryRun && t.cfg.SelfReview {
		// First: it may commit fixes, which the review state and the PR
		// text below must see.
		if err := a.selfReview(t, base); err != nil {
			return err
		}
	}
	findings := "" // "2 findings" when the last review found some and the code is the same
	switch state := reviewState(t, false); {
	case strings.HasSuffix(state, "finding") || strings.HasSuffix(state, "findings"):
		findings = state
		fmt.Printf("Note: the last review of %s found %s and the code has not changed since (hagos review %s --show).\n", name, state, name)
	case state == "needed" || state == "outdated":
		fmt.Printf("Note: %s has no up-to-date review (hagos review %s).\n", name, name)
	}
	if newPR && !a.o.dryRun && t.cfg.PRDescription != "commits" {
		if err := a.writePRText(t, base); err != nil {
			return err
		}
	}
	if err := a.cleanAttribution(t, base); err != nil {
		return err
	}
	title, body := a.prText(t, base)
	if a.o.dryRun {
		if !newPR {
			fmt.Printf("would push %s to its PR %s\n", t.branch, pr.URL)
			a.updatePRText(t, base, pr)
			for _, r := range pendingReplies(t.path) {
				fmt.Printf("and reply to %d: %s\n", r.ReplyTo, r.Body)
			}
			return nil
		}
		if !fileSinceLastCommit(t, selfReviewFile) && t.cfg.SelfReview {
			fmt.Println("The agent reviews its own change first.")
		}
		if _, _, ok := readPRFile(t); !ok && t.cfg.PRDescription != "commits" {
			fmt.Println("The agent writes the PR text first. Without it, the text is:")
		}
		fmt.Printf("would push %s and open %s PR against %s:\n\n%s\n\n%s\n", t.branch, prKind(a.o.draft), defaultBranch(t), title, body)
		if _, note := mergePlan(t.cfg, t.repo.Name, a.o.draft, findings); note != "" {
			fmt.Printf("\n%s\n", note)
		}
		if note := shipStepsNote(t.path, ""); note != "" {
			fmt.Println(note)
		}
		if note := shipOrderNote(t.path); note != "" {
			fmt.Println(note)
		}
		return nil
	}

	texts := []string{title, body}
	if !newPR { // what is on GitHub already is not checked again
		title, body, _ := newPRFile(t, pr)
		texts = []string{title, body}
	}
	for _, r := range pendingReplies(t.path) {
		texts = append(texts, r.Body)
	}
	if err := checkPrivateNames(t, base, texts...); err != nil {
		return err
	}

	if err := checkOutsideFiles(t, base); err != nil { // again: the agent may have committed since
		return err
	}
	push := exec.Command("git", "-C", t.path, "push", "-u", "origin", t.branch)
	push.Stdout, push.Stderr = os.Stdout, os.Stderr
	if err := push.Run(); err != nil {
		return fmt.Errorf("git push failed: %w", err)
	}
	if !newPR {
		fmt.Printf("Pushed. The PR is already open: %s\n", pr.URL)
		linkSteps(t.path, pr.URL, "")
		a.updatePRText(t, base, pr)
		a.postReplies(t, pr.URL) // the fixes are on GitHub now
		newCommentsNote(t, pr.URL)
		return nil
	}

	create := []string{"pr", "create", "--head", t.branch, "--base", defaultBranch(t), "--title", title, "--body", body}
	if a.o.draft {
		create = append(create, "--draft")
	}
	cmd := exec.Command("gh", create...)
	cmd.Dir, cmd.Stderr = t.path, os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("gh pr create failed: %w", err)
	}
	url := strings.TrimSpace(string(out))
	fmt.Printf("Opened %s PR: %s\n", prKind(a.o.draft), url)
	sent := prSent{URL: url, Text: textHash(title, body)}
	if ft, fb, ok := readPRFile(t); ok && t.cfg.PRDescription != "commits" {
		sent.File = textHash(ft, fb)
	}
	recordPRSent(t, sent)
	closed := "" // the PR this one takes over from
	if pr != nil {
		closed = pr.URL
	}
	linkSteps(t.path, url, closed)
	mark, note := mergePlan(t.cfg, t.repo.Name, a.o.draft, findings)
	if mark {
		// The PR is open, so a failure here is a note, not an error: ship
		// again would only push.
		if err := markForMerge(t, url); err != nil {
			note = fmt.Sprintf("Could not mark it for auto_merge: %v. Merge it yourself.", err)
		}
	}
	if note != "" {
		fmt.Println(note)
	}
	if note := shipStepsNote(t.path, url); note != "" {
		fmt.Println(note)
	}
	if note := shipOrderNote(t.path); note != "" {
		fmt.Println(note)
	}
	return nil
}

// cleanAttribution takes model attribution lines ("Co-Authored-By: Claude",
// "Generated with ...") out of the commits ship is about to push. Only
// commits not pushed yet change, so the push needs no force. The automatic
// review keeps its place: the code is the same.
func (a *app) cleanAttribution(t *target, base string) error {
	moved, cleaned, err := git.CleanAttribution(t.path, t.branch, base, a.o.dryRun)
	if err != nil || len(moved) == 0 {
		return err
	}
	if a.o.dryRun {
		fmt.Printf("would take model attribution lines out of %s\n", config.Plural(cleaned, "commit message"))
		return nil
	}
	fmt.Printf("Took model attribution lines out of %s.\n", config.Plural(cleaned, "commit message"))
	if st := loadAuto(t.path); moved[st.ReviewedHead] != "" {
		st.ReviewedHead = moved[st.ReviewedHead]
		saveAuto(t.path, st)
	}
	return nil
}

// agentEnvVar marks the tab of an agent Hagos started, so ship knows the
// agent runs it, also when its harness gives the command a terminal.
const agentEnvVar = "HAGOS_AGENT"

// agentEnv is env for the agent's own tab: env and agentEnvVar.
func agentEnv(env map[string]string) map[string]string {
	out := maps.Clone(env)
	if out == nil {
		out = map[string]string{}
	}
	out[agentEnvVar] = "1"
	return out
}

// attended tells whether a person runs this: at a terminal, and not in an
// agent's tab.
func attended() bool { return interactive() && config.Getenv(agentEnvVar) == "" }

// capShip holds a ship nobody watches (an agent, a loop, a script) to the
// repo's autonomy level. Under draft it makes a new PR a draft. You, in a
// terminal, can go past the level.
//
// Whatever the level, an agent pushes only to your own PRs and bots'
// (Renovate's): a review agent sits on a colleague's branch, and must not
// push to their PR.
func (a *app) capShip(t *target, pr *pullRequest, newPR bool) error {
	if !attended() && !newPR {
		if other, err := someoneElses(t.path, pr.Author); other {
			if err != nil {
				return fmt.Errorf("cannot tell whose PR %s is (%v), so an agent does not push to it. Run hagos ship yourself in a terminal (not the agent's tab)", pr.URL, err)
			}
			return fmt.Errorf("%s is @%s's PR, not yours: agents do not push to other people's PRs. Run hagos ship yourself in a terminal (not the agent's tab) if you mean to", pr.URL, pr.Author.Login)
		}
	}
	if attended() || t.cfg.Allows(config.AutonomyPR) {
		return nil
	}
	level := t.cfg.AutonomyLevel()
	switch {
	case !t.cfg.Allows(config.AutonomyDraft):
		return fmt.Errorf("autonomy = %s for %s: agents do not push or open PRs there. Run hagos ship yourself in a terminal (not the agent's tab), or raise autonomy in config.toml", level, t.repo.Name)
	case !newPR && !pr.IsDraft:
		return fmt.Errorf("autonomy = %s for %s: agents only push to draft PRs, and %s is ready for review. Run hagos ship yourself in a terminal (not the agent's tab), or raise autonomy in config.toml", level, t.repo.Name, pr.URL)
	case newPR && !a.o.draft:
		fmt.Printf("autonomy = %s for %s: this opens a draft PR.\n", level, t.repo.Name)
		a.o.draft = true
	}
	return nil
}

func prKind(draft bool) string {
	if draft {
		return "a draft"
	}
	return "a"
}

// prText builds the PR title and body: the agent's text (see writePRText)
// or the commit subjects, plus the issue and the review.
func (a *app) prText(t *target, base string) (string, string) {
	agentTitle, agentBody, wrote := readPRFile(t)
	return a.buildPRText(t, base, agentTitle, agentBody, wrote)
}

// buildPRText is prText with the agent's text given (wrote is false when
// there is none).
func (a *app) buildPRText(t *target, base, agentTitle, agentBody string, wrote bool) (string, string) {
	subjects, _ := git.Run(t.path, "log", "--reverse", "--format=%s", base+"..HEAD")
	lines := strings.Split(subjects, "\n")
	title := lines[0]
	if wrote && t.cfg.PRDescription != "commits" {
		title = agentTitle
	} else {
		wrote = false
	}

	issue := a.issueOf(t)
	var body strings.Builder
	if issue.ID != "" {
		// GitHub links "Fixes #30" by itself; other trackers want the ID in the title.
		if issue.Kind != "github" && !strings.Contains(strings.ToUpper(title), issue.ID) {
			title = issue.ID + ": " + title
		}
		fmt.Fprintf(&body, "Fixes %s\n\n", issue.ID)
	}
	if line := sourceLine(readTaskJSON(t.path)); line != "" && originPrivate(t) {
		fmt.Fprintf(&body, "%s\n\n", line)
	}
	if wrote {
		body.WriteString(git.StripAttribution(agentBody, false))
		body.WriteString("\n")
	} else {
		body.WriteString("## Changes\n\n")
		for _, s := range lines {
			if s != "" {
				fmt.Fprintf(&body, "- %s\n", s)
			}
		}
	}
	switch {
	case reviewState(t, false) != "clean":
	case loadAuto(t.path).FixCheck:
		body.WriteString("\nAn automated code review of this branch found issues, and a check of the fixes found none left.\n")
	default:
		body.WriteString("\nAn automated code review of this branch found no issues.\n")
	}
	return title, strings.TrimRight(body.String(), "\n")
}

// originPrivate says if GitHub says origin is a private repo. The source
// link names a Slack workspace, channel and thread, and a PR body is seen
// at once and kept in its edit history, so it goes only in private repos,
// and not when gh cannot tell. A fork of a public repo cannot be private,
// so the PR's base repo is private too.
func originPrivate(t *target) bool {
	slug := git.RepoSlug(t.repo.Primary)
	if slug == "" {
		return false
	}
	vis, err := visibility(slug)
	return err == nil && vis == "private"
}

// sourceLine links the place a plugin started the work from (a Slack
// thread), for the PR body, or is "". It is the plugin's link, also when
// the work is an issue the plugin found there. Links to .invalid hosts
// (smoke, lessons) go nowhere, and a link with spaces or <> would break
// the Markdown, so those are left out.
func sourceLine(task *fleet.EventTask) string {
	if task == nil || task.Plugin == "" {
		return ""
	}
	link := task.Link
	if link == "" && task.Kind == "plugin" {
		link = task.ID
	}
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		strings.HasSuffix(u.Hostname(), ".invalid") || strings.ContainsAny(link, " \t\r\n<>") {
		return ""
	}
	name := []rune(task.Plugin)
	name[0] = unicode.ToUpper(name[0])
	return fmt.Sprintf("Started from %s: <%s>", string(name), link)
}

type pullRequest struct {
	Number  int    `json:"number"`
	State   string `json:"state"` // OPEN, CLOSED, MERGED
	URL     string `json:"url"`
	HeadOid string `json:"headRefOid"` // the PR's last commit
	// APPROVED, REVIEW_REQUIRED, CHANGES_REQUESTED or "" (no review rules)
	ReviewDecision string   `json:"reviewDecision"`
	IsDraft        bool     `json:"isDraft"`
	Author         prAuthor `json:"author"`
}

// prAuthor is who opened a PR, as gh pr list gives it.
type prAuthor struct {
	Login string `json:"login"`
	IsBot bool   `json:"is_bot"`
}

// ghViewer is the GitHub login gh is logged in as. Tests replace it.
var ghViewer = viewerLogin

var viewer struct {
	sync.Mutex
	login string
}

// ghOutput bounds the GitHub calls shared by ship, feedback and the watch.
func ghOutput(dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Dir = dir
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, err
}

// viewerLogin asks gh once; a failure is not kept, so the next call asks again.
func viewerLogin(dir string) (string, error) {
	viewer.Lock()
	defer viewer.Unlock()
	if viewer.login != "" {
		return viewer.login, nil
	}
	out, err := ghOutput(dir, "api", "user", "--jq", ".login")
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			return "", fmt.Errorf("gh api user: %s", strings.TrimSpace(string(ee.Stderr)))
		}
		return "", err
	}
	login := strings.TrimSpace(string(out))
	if login == "" {
		return "", errors.New("gh api user: no login")
	}
	viewer.login = login
	return login, nil
}

// someoneElses tells whether a PR was opened by a person other than you.
// Agents push to and answer only your PRs and bots' (Renovate's). When gh
// cannot say who you are, it counts as someone else's, with the error.
func someoneElses(dir string, author prAuthor) (bool, error) {
	if author.IsBot {
		return false, nil
	}
	me, err := ghViewer(dir)
	if err != nil {
		return true, err
	}
	return !strings.EqualFold(author.Login, me), nil
}

// status is the PR's state in one word, as Herdr's sidebar shows it:
// approved, waiting (for review), changes (requested), open, merged or closed.
func (pr *pullRequest) status() string {
	switch {
	case pr.State == "MERGED":
		return "merged"
	case pr.State == "CLOSED":
		return "closed"
	case pr.ReviewDecision == "APPROVED":
		return "approved"
	case pr.ReviewDecision == "REVIEW_REQUIRED":
		return "waiting"
	case pr.ReviewDecision == "CHANGES_REQUESTED":
		return "changes"
	}
	return "open"
}

// findPR returns the newest PR for a branch, or nil.
func findPR(dir, branch string) *pullRequest {
	out, err := ghOutput(dir, "pr", "list", "--head", branch, "--state", "all", "--json", "number,state,url,headRefOid,reviewDecision,isDraft,author", "--limit", "1")
	if err != nil {
		return nil
	}
	var prs []pullRequest
	if json.Unmarshal(out, &prs) != nil || len(prs) == 0 {
		return nil
	}
	return &prs[0]
}

// defaultBranch is origin's default branch name (main, master, ...).
func defaultBranch(t *target) string {
	if head, err := git.Run(t.repo.Primary, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		return strings.TrimPrefix(head, "origin/")
	}
	return "main"
}

const prFile = ".hagos/pr.md"

var defaultPRPrompt = `Write the pull request text for branch {branch}, for the person who will review it. It covers the commits since {base} (git diff {base}...HEAD).{issue}

Write it to {pr_file}. The first line is "# " and a short title that says what the change does. Then the body, in this layout:

## Summary

<picture>

## Evidence

- **Before:** <failing test, output or error>
  **After:** <passing test or output>

## Merge Danger

**Door:** <one-way or two-way>

<optional: why>

**Blast Radius:** <one word>

<optional: what could break>

Summary: pick the smallest picture that makes the change clear, next to one or two short sentences. Pseudocode for logic, a call tree for control flow, a component tree for UI, a shallow file tree for a refactor, a Mermaid diagram for how parts talk to each other, or a ` + "```diff" + ` of one of these when the point is what changed. Keep only the calls, files and states that matter. Often one picture is enough; never all kinds.

Evidence: show that the change works. Name the exact test that failed before and passes now (pseudocode is fine), or real command output. Run it to get it if you have to. Never make up evidence; if there is none, say so.

Merge Danger: a two-way door is cheap to roll back; data migrations, deletes and other changes that are hard to undo are one-way doors. The blast radius is what could break: other callers, users, layout, mobile and so on.

Caused by: when the change fixes a bug, find the PR that caused it: git log -L or git blame on the lines you fixed, or git bisect, then ` + "`gh pr list --state merged --search <commit>`" + ` for the PR of that commit. End the text with a line "Caused by #241" (its number), "Caused by: none" when it was never right (no PR broke it), or "Caused by: unknown" when you cannot tell. Hagos reads that line to learn which work needed a fix later. Not a fix: no such line.

Skip preambles and keep the text short. Use the words from this repo's GLOSSARY.md if it has one. Do not write "Fixes" lines or a link to the Slack thread or other place the work came from; Hagos adds those. Do not change code, do not commit {pr_file}, do not push and do not open the PR: hagos ship does that.`

// writePRText asks the agent that wrote the code to write the PR text into
// prFile, and waits for it. With no agent, the text comes from the commits.
func (a *app) writePRText(t *target, base string) error {
	if _, _, ok := readPRFile(t); ok {
		return nil // written for this commit already
	}
	name := filepath.Base(t.path)
	vars := config.TemplateVars(t.repo, t.cfg, t.path, t.branch, name)
	vars["base"] = shortRef(t.path, base)
	vars["pr_file"] = prFile
	vars["issue"] = ""
	if task := a.issueOf(t); task.Kind == "github" {
		vars["issue"] = fmt.Sprintf(" It is for GitHub issue %s: read it with `%s` so the text says how the change solves it.", task.ID, task.githubView())
	} else if task.ID != "" {
		vars["issue"] = fmt.Sprintf(" It is for issue %s (Linear or Sentry): say how the change solves it.", task.ID)
	}
	prompt := config.Expand(config.FirstNonEmpty(t.cfg.Prompts["pr"], defaultPRPrompt), vars)
	asked, err := a.askAuthor(t, authorStep{
		what:   "PR text",
		from:   sent.FromPRText,
		file:   prFile,
		prompt: prompt,
		off:    `pr_description = "commits"`,
		done:   func() bool { _, _, ok := readPRFile(t); return ok },
	})
	if err == nil && !asked {
		fmt.Printf("No agent runs in %s to write the PR text; it comes from the commits.\n", name)
	}
	return err
}

// waitForAgent waits until an agent we prompted is done with that turn.
func (a *app) waitForAgent(pane string) error {
	// Wait for the turn to start first, so an idle state before it does not count.
	_, _ = a.h.AgentWait(pane, time.Minute, "working", "blocked")
	for {
		ag, err := a.h.AgentWait(pane, time.Hour)
		if err != nil {
			return err
		}
		if ag.AgentStatus != "blocked" {
			return nil
		}
		fmt.Fprintln(os.Stderr, "The agent is waiting for your input in its tab...")
		if _, err := a.h.AgentWait(pane, time.Hour, "working"); err != nil {
			return err
		}
	}
}

// readPRFile reads the PR text the agent wrote for a new PR. Text written
// before the last commit is out of date and does not count. (For an open
// PR, see updatePRText.)
func readPRFile(t *target) (title, body string, ok bool) {
	if !fileSinceLastCommit(t, prFile) {
		return "", "", false
	}
	return parsePRFile(t)
}

// parsePRFile reads prFile: "# Title", then the body.
func parsePRFile(t *target) (title, body string, ok bool) {
	data, err := git.ReadIn(t.path, prFile) // a link there must not read files outside
	if err != nil {
		return "", "", false
	}
	first, rest, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	title = strings.TrimSpace(strings.TrimPrefix(first, "# "))
	body = strings.TrimSpace(rest)
	if !strings.HasPrefix(first, "# ") || title == "" || body == "" {
		return "", "", false
	}
	return title, body, true
}
