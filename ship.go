package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ship pushes a worktree's branch and opens a PR for it (a draft with --draft) (or pushes to
// the PR it already has). The PR text comes from the commits, the issue and
// the review; no agent is asked, so it costs nothing.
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
	switch state := reviewState(t, false); {
	case strings.HasSuffix(state, "finding") || strings.HasSuffix(state, "findings"):
		fmt.Printf("Note: the last review of %s found %s and the code has not changed since (agentctl review %s --show).\n", name, state, name)
	case state == "needed" || state == "outdated":
		fmt.Printf("Note: %s has no up-to-date review (agentctl review %s).\n", name, name)
	}
	title, body := a.prText(t, base)
	if a.o.dryRun {
		if pr != nil && pr.State == "OPEN" {
			fmt.Printf("would push %s to its PR %s\n", t.branch, pr.URL)
			for _, r := range pendingReplies(t.path) {
				fmt.Printf("and reply to %d: %s\n", r.ReplyTo, r.Body)
			}
			return nil
		}
		fmt.Printf("would push %s and open %s PR against %s:\n\n%s\n\n%s\n", t.branch, prKind(a.o.draft), defaultBranch(t), title, body)
		return nil
	}

	push := exec.Command("git", "-C", t.path, "push", "-u", "origin", t.branch)
	push.Stdout, push.Stderr = os.Stdout, os.Stderr
	if err := push.Run(); err != nil {
		return fmt.Errorf("git push failed: %w", err)
	}
	if pr != nil && pr.State == "OPEN" {
		fmt.Printf("Pushed. The PR is already open: %s\n", pr.URL)
		a.postReplies(t, pr.URL) // the fixes are on GitHub now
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
	fmt.Printf("Opened %s PR: %s\n", prKind(a.o.draft), strings.TrimSpace(string(out)))
	return nil
}

func prKind(draft bool) string {
	if draft {
		return "a draft"
	}
	return "a"
}

// prText builds the PR title and body from the issue, the commits and the review.
func (a *app) prText(t *target, base string) (string, string) {
	subjects, _ := git(t.path, "log", "--reverse", "--format=%s", base+"..HEAD")
	lines := strings.Split(subjects, "\n")
	title := lines[0]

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
	var body strings.Builder
	if issue.ID != "" && issue.Kind != "prompt" && !strings.HasPrefix(issue.ID, "http") {
		// GitHub links "Fixes #30" by itself; other trackers want the ID in the title.
		if issue.Kind != "github" && !strings.Contains(strings.ToUpper(title), issue.ID) {
			title = issue.ID + ": " + title
		}
		fmt.Fprintf(&body, "Fixes %s\n\n", issue.ID)
	}
	body.WriteString("## Changes\n\n")
	for _, s := range lines {
		if s != "" {
			fmt.Fprintf(&body, "- %s\n", s)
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
}

// findPR returns the newest PR for a branch, or nil.
func findPR(dir, branch string) *pullRequest {
	cmd := exec.Command("gh", "pr", "list", "--head", branch, "--state", "all", "--json", "number,state,url,headRefOid", "--limit", "1")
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
