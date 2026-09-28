package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const reviewFile = ".agentctl/review.md"

var defaultReviewPrompt = `Review the changes on branch {branch} like a careful senior engineer.

What to review: the commits since {base} (git diff {base}...HEAD) and any uncommitted changes (git diff HEAD, git status).{issue}

Look for bugs, missed edge cases, missing or weak tests, security problems, performance traps, and code that does not follow this repo's conventions (see CLAUDE.md / AGENTS.md if present). Skip style nits.

Do not change any files except ` + reviewFile + `. Write your findings there as a numbered list, most important first. For each: file:line, what is wrong, and a suggested fix. If nothing important is wrong, write only "No findings.". Then reply with a two line summary.`

var defaultFixPrompt = `A reviewer looked at your changes. The findings are in ` + reviewFile + `. Read them, fix the ones you agree with, and explain briefly why for any you skip. Run the relevant tests. Do not commit ` + reviewFile + `.`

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
		return errors.New("usage: agentctl review <name> [--fix | --send] [--agent KIND]")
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
	if a.o.send {
		return a.sendReview(t, "")
	}

	base := reviewBase(t)
	if commits, _ := git(t.path, "rev-list", "--count", base+"..HEAD"); commits == "0" {
		if status, _ := git(t.path, "status", "--porcelain"); status == "" {
			return fmt.Errorf("%s has no changes to review yet", filepath.Base(t.path))
		}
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
				return fmt.Errorf("a review is still running in herdr workspace %s", t.ws)
			}
		}
		_ = a.h.TabClose(tab.TabID)
	}

	if err := os.MkdirAll(filepath.Join(t.path, ".agentctl"), 0o755); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(t.path, reviewFile))
	if err := t.repo.ExcludePath(t.path, ".agentctl/"); err != nil {
		return err
	}

	kind := firstNonEmpty(a.o.agent, t.cfg.ReviewAgent)
	if kind == "" {
		kind = "claude"
		if _, err := exec.LookPath("codex"); err == nil {
			kind = "codex" // a different model gives a real second opinion
		}
	}
	vars := templateVars(t.repo, t.cfg, t.path, t.branch, filepath.Base(t.path))
	vars["base"] = base
	vars["issue"] = ""
	if task := parseTask([]string{workspaceLabel(a.h, t.ws)}, "", t.cfg); task.ID != "" && task.Kind != "prompt" {
		vars["issue"] = fmt.Sprintf(" The branch is for issue %s: look it up (Linear or Sentry) and check that the change does what was asked.", task.ID)
	}
	prompt := expand(firstNonEmpty(t.cfg.Prompts["review"], defaultReviewPrompt), vars)

	tab, err := a.h.TabCreate(t.ws, t.path, "review", nil)
	if err != nil {
		return err
	}
	blocked, name, err := a.startAgentKind(kind, t.cfg.ReviewArgs, tab.RootPane.PaneID, "review-"+filepath.Base(t.path), prompt)
	if err != nil {
		return err
	}
	fmt.Printf("%s (agent %s) is reviewing %s against %s in herdr workspace %s\n", kind, name, orDash(t.branch), shortRef(t.path, base), t.ws)
	if blocked {
		fmt.Printf("  ! %s is waiting for input. Open the review tab to answer it.\n", kind)
	}
	if a.o.focus {
		_ = a.h.Focus(t.ws, tab.Tab.TabID)
	}
	if !a.o.fix {
		fmt.Printf("Findings go to %s. Send them to the author with: agentctl review %s --send\n", reviewFile, filepath.Base(t.path))
		return nil
	}
	return a.waitAndSend(t, tab.RootPane.PaneID)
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
	data, err := os.ReadFile(filepath.Join(t.path, reviewFile))
	if err != nil {
		return fmt.Errorf("no review found at %s (is the review done?)", filepath.Join(filepath.Base(t.path), reviewFile))
	}
	if strings.Contains(strings.ToLower(string(data)), "no findings") && len(strings.TrimSpace(string(data))) < 40 {
		fmt.Println("The reviewer found nothing important. Nothing to send.")
		return nil
	}
	agents, _ := a.h.Agents()
	tabs, _ := a.h.Tabs(t.ws)
	reviewTabs := map[string]bool{}
	for _, tab := range tabs {
		if tab.Label == "review" {
			reviewTabs[tab.TabID] = true
		}
	}
	for _, ag := range agents {
		if ag.WorkspaceID != t.ws || ag.PaneID == reviewer || reviewTabs[ag.TabID] {
			continue
		}
		if ag.AgentStatus == "blocked" {
			return fmt.Errorf("the author agent is waiting for input; answer it first, then run: agentctl review %s --send", filepath.Base(t.path))
		}
		prompt := firstNonEmpty(t.cfg.Prompts["fix"], defaultFixPrompt)
		if err := a.h.AgentPrompt(ag.PaneID, prompt); err != nil {
			return err
		}
		fmt.Printf("Sent the review to %s. It is working on the findings.\n", firstNonEmpty(ag.Name, ag.PaneID))
		return nil
	}
	return fmt.Errorf("no author agent runs in %s; the findings are in %s", filepath.Base(t.path), filepath.Join(t.path, reviewFile))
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

func workspaceLabel(h Herdr, ws string) string {
	wss, _ := h.Workspaces()
	for _, w := range wss {
		if w.WorkspaceID == ws {
			return w.Label
		}
	}
	return ""
}
