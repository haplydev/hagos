package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var defaultBoardPrompt = `Explain your work on branch {branch} in Whiteboard, for the person who will review it. Use the Whiteboard tools (call session_get_instructions first).

Cover the changes since {base}: what changed and why, the important flows as diagrams (sequence or entity diagrams where they help), and the decisions you made on your own that the reviewer should check.{issue} Keep it short and link to the code. Do not change any code. When the Whiteboard review is ready, reply with its title.`

// board asks the agent that wrote the code to explain its change on
// Whiteboard (https://github.com/devdotfast/whiteboard), then opens it there.
// The author is the one to ask: it has the context and knows which decisions
// it made on its own.
func (a *app) board(args []string) error {
	var t *target
	var err error
	switch {
	case len(args) == 1:
		t, err = a.resolve(args[0])
	case len(args) == 0 && a.r != nil && a.r.Checkout != a.r.Primary:
		t, err = a.resolve(a.r.Checkout)
	default:
		name, err := a.pickWorktree("board")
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
	if _, err := exec.LookPath("whiteboard"); err != nil {
		return errors.New("board needs Whiteboard: https://dev.fast/install")
	}
	name := filepath.Base(t.path)
	author := a.authorAgent(t, "")
	switch {
	case author == nil:
		return fmt.Errorf("no agent runs in %s to explain the work", name)
	case author.AgentStatus == "working":
		return fmt.Errorf("the agent in %s is still working; run this when it is done", name)
	case author.AgentStatus == "blocked":
		return fmt.Errorf("the agent in %s is waiting for your input; answer it first", name)
	}
	if !hasWhiteboardPlugin(author.Kind) {
		return fmt.Errorf("%s is not connected to Whiteboard yet. Run `whiteboard connect %s` and follow it, then restart the agent in %s (it loads its tools at start)",
			author.Kind, author.Kind, name)
	}

	if out, err := exec.Command("whiteboard", "app", "launch", "--json").CombinedOutput(); err != nil {
		return fmt.Errorf("start Whiteboard: %v: %s", err, strings.TrimSpace(string(out)))
	}
	before := map[string]bool{}
	for _, rv := range whiteboardReviews(t.path) {
		before[rv.ReviewID] = true
	}

	vars := templateVars(t.repo, t.cfg, t.path, t.branch, name)
	vars["base"] = shortRef(t.path, reviewBase(t))
	vars["issue"] = ""
	if task := parseTask([]string{workspaceLabel(a.h, t.ws)}, "", t.cfg); task.ID != "" && task.Kind != "prompt" {
		vars["issue"] = fmt.Sprintf(" Show how the change solves issue %s.", task.ID)
	}
	prompt := expand(firstNonEmpty(t.cfg.Prompts["board"], defaultBoardPrompt), vars)
	if err := a.h.AgentPrompt(author.PaneID, prompt); err != nil {
		return err
	}
	fmt.Printf("Asked %s in %s to explain its work on Whiteboard. Waiting (Ctrl-C stops waiting, the agent keeps going)...\n", author.Kind, name)
	_, _ = a.h.AgentWait(author.PaneID, time.Minute, "working", "blocked")
	for {
		ag, err := a.h.AgentWait(author.PaneID, time.Hour)
		if err != nil {
			return err
		}
		if ag.AgentStatus != "blocked" {
			break
		}
		fmt.Println("The agent is waiting for your input in its tab...")
		if _, err := a.h.AgentWait(author.PaneID, time.Hour, "working"); err != nil {
			return err
		}
	}

	reviews := whiteboardReviews(t.path)
	var picked *whiteboardReview
	for i := range reviews {
		if !before[reviews[i].ReviewID] {
			picked = &reviews[i] // a new one
		}
	}
	if picked == nil && len(reviews) > 0 {
		picked = &reviews[len(reviews)-1] // it updated an existing one
	}
	if picked == nil {
		return fmt.Errorf("no Whiteboard review was made for %s. Check the agent's tab: does it have the Whiteboard tools?", name)
	}
	if out, err := exec.Command("whiteboard", "app", "pick", "--session", picked.ReviewID, "--focus").CombinedOutput(); err != nil {
		return fmt.Errorf("open review %s: %v: %s", picked.ReviewID, err, strings.TrimSpace(string(out)))
	}
	fmt.Printf("Opened %q in Whiteboard.\n", firstNonEmpty(picked.Title, picked.ReviewID))
	return nil
}

type whiteboardReview struct {
	ReviewID string `json:"reviewId"`
	Title    string `json:"title"`
}

// whiteboardReviews lists the Whiteboard reviews for a checkout.
func whiteboardReviews(dir string) []whiteboardReview {
	cmd := exec.Command("whiteboard", "info", "--json")
	cmd.Dir = dir
	out, _ := cmd.Output()
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var ev struct {
			Event   string             `json:"event"`
			Reviews []whiteboardReview `json:"reviews"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Event == "info" {
			return ev.Reviews
		}
	}
	return nil
}

// hasWhiteboardPlugin tells whether the agent kind has the Whiteboard tools.
// Kinds we cannot check are assumed to be set up.
func hasWhiteboardPlugin(kind string) bool {
	var cmd *exec.Cmd
	switch kind {
	case "claude":
		cmd = exec.Command("claude", "plugin", "list")
	case "codex":
		cmd = exec.Command("codex", "plugin", "list")
	default:
		return true
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return true
	}
	return strings.Contains(strings.ToLower(string(out)), "whiteboard")
}
