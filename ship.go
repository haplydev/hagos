package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// ship pushes a worktree's branch and opens a PR for it (a draft with --draft) (or pushes to
// the PR it already has). The agent that wrote the code writes the PR text
// (pr_description = "agent"); with "commits", or no agent, it is made from
// the commits, the issue and the review.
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
	if ahead, _ := git(t.path, "rev-list", "--count", base+"..HEAD"); ahead == "0" || ahead == "" {
		return fmt.Errorf("%s has no commits to ship", name)
	}

	pr := findPR(t.path, t.branch)
	if pr != nil && pr.State == "MERGED" {
		return fmt.Errorf("%s was already merged in PR #%d; clean it up with: agentctl gc", name, pr.Number)
	}
	findings := "" // "2 findings" when the last review found some and the code is the same
	switch state := reviewState(t, false); {
	case strings.HasSuffix(state, "finding") || strings.HasSuffix(state, "findings"):
		findings = state
		fmt.Printf("Note: the last review of %s found %s and the code has not changed since (agentctl review %s --show).\n", name, state, name)
	case state == "needed" || state == "outdated":
		fmt.Printf("Note: %s has no up-to-date review (agentctl review %s).\n", name, name)
	}
	newPR := pr == nil || pr.State != "OPEN"
	if newPR && !a.o.dryRun && t.cfg.PRDescription != "commits" {
		if err := a.writePRText(t, base); err != nil {
			return err
		}
	}
	title, body := a.prText(t, base)
	if a.o.dryRun {
		if !newPR {
			fmt.Printf("would push %s to its PR %s\n", t.branch, pr.URL)
			for _, r := range pendingReplies(t.path) {
				fmt.Printf("and reply to %d: %s\n", r.ReplyTo, r.Body)
			}
			return nil
		}
		if _, _, ok := readPRFile(t); !ok && t.cfg.PRDescription != "commits" {
			fmt.Println("The agent writes the PR text first. Without it, the text is:")
		}
		fmt.Printf("would push %s and open %s PR against %s:\n\n%s\n\n%s\n", t.branch, prKind(a.o.draft), defaultBranch(t), title, body)
		if t.cfg.AutoMerge && !a.o.draft {
			if findings != "" {
				fmt.Printf("\nbut not turn on auto-merge: the last review found %s\n", findings)
			} else {
				fmt.Println("\nand turn on auto-merge (auto_merge = true)")
			}
		}
		return nil
	}

	push := exec.Command("git", "-C", t.path, "push", "-u", "origin", t.branch)
	push.Stdout, push.Stderr = os.Stdout, os.Stderr
	if err := push.Run(); err != nil {
		return fmt.Errorf("git push failed: %w", err)
	}
	if !newPR {
		fmt.Printf("Pushed. The PR is already open: %s\n", pr.URL)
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
	if t.cfg.AutoMerge {
		// The PR is open, so a failure here is a note, not an error: ship
		// again would only push.
		switch {
		case a.o.draft:
			fmt.Println("auto_merge is on, but GitHub does not auto-merge a draft. Mark it ready and turn on auto-merge on the PR page.")
		case findings != "":
			fmt.Printf("Auto-merge is off for this PR: the last review found %s. Fix them, or turn it on on the PR page.\n", findings)
		default:
			method, err := enableAutoMerge(t.path, url)
			if err != nil {
				fmt.Printf("Could not turn on auto-merge: %v\n", err)
			} else {
				fmt.Printf("Auto-merge is on: GitHub merges it (%s) when the checks pass.\n", method)
			}
		}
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
	subjects, _ := git(t.path, "log", "--reverse", "--format=%s", base+"..HEAD")
	lines := strings.Split(subjects, "\n")
	title := lines[0]
	agentTitle, agentBody, wrote := readPRFile(t)
	if wrote && t.cfg.PRDescription != "commits" {
		title = agentTitle
	} else {
		wrote = false
	}

	issue := parseTask([]string{workspaceLabel(a.h, t.ws)}, "", t.cfg)
	if issue.ID == "" || issue.Kind == "prompt" {
		// The workspace may be gone; the task file still knows.
		// Only where Summary puts the ID ("Linear ENG-1 ...", "GitHub #30
		// ...", "ENG-1 ..."): a number in free text must not close issue 30.
		if data, err := os.ReadFile(filepath.Join(t.path, taskFile)); err == nil {
			f := strings.Fields(string(data))
			if len(f) > 1 && (f[0] == "Linear" || f[0] == "Sentry" || f[0] == "GitHub") {
				f = f[1:]
			}
			if len(f) > 0 && !digitsOnly.MatchString(f[0]) {
				if tk := parseTask(f[:1], "", t.cfg); tk.ID != "" && tk.Kind != "prompt" {
					issue = tk
				}
			}
		}
	}
	if loopOfBranch(t.branch) != "" || taskless.MatchString(t.branch) {
		// A loop's branch name (loop-ux-1025-1415), or one for work
		// started without a task (agent-1117-0937), is no issue ID.
		issue = Task{}
	}
	var body strings.Builder
	if issue.ID != "" && issue.Kind != "prompt" && !strings.HasPrefix(issue.ID, "http") {
		// GitHub links "Fixes #30" by itself; other trackers want the ID in the title.
		if issue.Kind != "github" && !strings.Contains(strings.ToUpper(title), issue.ID) {
			title = issue.ID + ": " + title
		}
		fmt.Fprintf(&body, "Fixes %s\n\n", issue.ID)
	}
	if wrote {
		body.WriteString(agentBody)
		body.WriteString("\n")
	} else {
		body.WriteString("## Changes\n\n")
		for _, s := range lines {
			if s != "" {
				fmt.Fprintf(&body, "- %s\n", s)
			}
		}
	}
	if reviewState(t, false) == "clean" {
		body.WriteString("\nAn automated code review of this branch found no issues.\n")
	}
	return title, strings.TrimRight(body.String(), "\n")
}

type pullRequest struct {
	Number  int    `json:"number"`
	State   string `json:"state"` // OPEN, CLOSED, MERGED
	URL     string `json:"url"`
	HeadOid string `json:"headRefOid"` // the PR's last commit
	// APPROVED, REVIEW_REQUIRED, CHANGES_REQUESTED or "" (no review rules)
	ReviewDecision string `json:"reviewDecision"`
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
	cmd := exec.Command("gh", "pr", "list", "--head", branch, "--state", "all", "--json", "number,state,url,headRefOid,reviewDecision", "--limit", "1")
	cmd.Dir = dir
	out, err := cmd.Output()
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
	if head, err := git(t.repo.Primary, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		return strings.TrimPrefix(head, "origin/")
	}
	return "main"
}

const prFile = ".agentctl/pr.md"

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

Skip preambles and keep the text short. Use the words from this repo's GLOSSARY.md if it has one. Do not write "Fixes" lines; agentctl adds the issue link. Do not change code, do not commit {pr_file}, do not push and do not open the PR: agentctl ship does that.`

// writePRText asks the agent that wrote the code to write the PR text into
// prFile, and waits for it. The author is the one to ask: it knows why the
// change was made and how it was tested. With no agent, the text comes from
// the commits.
func (a *app) writePRText(t *target, base string) error {
	if _, _, ok := readPRFile(t); ok {
		return nil // written for this commit already
	}
	name := filepath.Base(t.path)
	if err := mkdirIn(t.path, ".agentctl"); err != nil {
		return err
	}
	_ = t.repo.ExcludePath(t.path, ".agentctl/")
	_ = os.Remove(filepath.Join(t.path, prFile)) // an old one, for earlier commits

	vars := templateVars(t.repo, t.cfg, t.path, t.branch, name)
	vars["base"] = shortRef(t.path, base)
	vars["pr_file"] = prFile
	vars["issue"] = ""
	if task := parseTask([]string{workspaceLabel(a.h, t.ws)}, "", t.cfg); task.Kind == "github" {
		vars["issue"] = fmt.Sprintf(" It is for GitHub issue %s: read it with `%s` so the text says how the change solves it.", task.ID, task.githubView())
	} else if task.ID != "" && task.Kind != "prompt" {
		vars["issue"] = fmt.Sprintf(" It is for issue %s (Linear or Sentry): say how the change solves it.", task.ID)
	}
	prompt := expand(firstNonEmpty(t.cfg.Prompts["pr"], defaultPRPrompt), vars)

	author := a.authorAgent(t, "")
	switch {
	case author == nil:
		fmt.Printf("No agent runs in %s to write the PR text; it comes from the commits.\n", name)
		return nil
	case author.AgentStatus == "blocked":
		return fmt.Errorf("the agent in %s is waiting for your input; answer it first, or set pr_description = \"commits\"", name)
	case author.AgentStatus == "working":
		// Most often the agent runs ship itself ("ship it"), so this
		// tells it what to do.
		return fmt.Errorf("the PR text is not written yet, and the agent in %s is busy.\n\nIf you are that agent, do this, then run agentctl ship again:\n\n%s\n\nIf not: run agentctl ship when the agent is done, or set pr_description = \"commits\"", name, prompt)
	}
	if err := a.h.AgentPrompt(author.PaneID, prompt); err != nil {
		return err
	}
	fmt.Printf("Asked %s in %s to write the PR text. Waiting (Ctrl-C stops waiting, the agent keeps going)...\n", author.Kind, name)
	if err := a.waitForAgent(author.PaneID); err != nil {
		return err
	}
	if _, _, ok := readPRFile(t); !ok {
		return fmt.Errorf("the agent in %s wrote no PR text to %s. Check its tab", name, prFile)
	}
	return nil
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
		fmt.Println("The agent is waiting for your input in its tab...")
		if _, err := a.h.AgentWait(pane, time.Hour, "working"); err != nil {
			return err
		}
	}
}

// readPRFile reads the PR text the agent wrote: "# Title", then the body.
// Text written before the last commit is out of date and does not count.
func readPRFile(t *target) (title, body string, ok bool) {
	path := filepath.Join(t.path, prFile)
	fi, err := os.Stat(path)
	if err != nil {
		return "", "", false
	}
	ct, err := git(t.path, "log", "-1", "--format=%ct")
	if sec, perr := strconv.ParseInt(ct, 10, 64); err != nil || perr != nil || fi.ModTime().Unix() < sec {
		return "", "", false
	}
	data, err := os.ReadFile(path)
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
