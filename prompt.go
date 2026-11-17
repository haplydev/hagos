package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// worktreeArg is the worktree a command is for: name, else the worktree we
// are in, else one picked from a list.
func (a *app) worktreeArg(name, action string) (*target, error) {
	switch {
	case name != "":
		return a.resolve(name)
	case a.r != nil && a.r.Checkout != a.r.Primary:
		return a.resolve(a.r.Checkout)
	}
	picked, err := a.pickWorktree(action)
	if err != nil {
		return nil, err
	}
	return a.resolve(picked)
}

// promptCmd is `agentctl prompt [name] "<text>" [--wait]`: it sends text
// to the agent that works in a worktree (not a reviewer), and with --wait
// waits until it is done and prints its last reply. "-" reads the text
// from stdin.
func (a *app) promptCmd(args []string) error {
	var name, text string
	switch len(args) {
	case 0:
		return errors.New(`usage: agentctl prompt [name] "<text>" [--wait]`)
	case 1:
		text = args[0]
	default:
		name, text = args[0], strings.Join(args[1:], " ")
	}
	if text == "-" {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		text = string(data)
	}
	if strings.TrimSpace(text) == "" {
		return errors.New("the prompt is empty")
	}
	t, err := a.worktreeArg(name, "prompt")
	if err != nil {
		return err
	}
	return a.promptAgent(t, text, a.o.wait)
}

// promptAgent sends text to t's author agent. It refuses when that agent
// is busy, since the text would land in the middle of its turn. Messages
// go to stderr, so stdout is only the reply.
func (a *app) promptAgent(t *target, text string, wait bool) error {
	name := filepath.Base(t.path)
	author := a.authorAgent(t, "")
	switch {
	case author == nil:
		return fmt.Errorf("no agent runs in %s; start one with: agentctl %s", name, t.branch)
	case a.isCaller(author):
		return fmt.Errorf("you are the agent in %s; a prompt to yourself would only wait for you", name)
	case author.AgentStatus == "working":
		return fmt.Errorf("the agent in %s is still working; run this when it is done", name)
	case author.AgentStatus == "blocked":
		return fmt.Errorf("the agent in %s is waiting for your input; answer it first", name)
	}
	sent := time.Now()
	if err := a.h.AgentPrompt(author.PaneID, text); err != nil {
		return err
	}
	if !wait {
		fmt.Fprintf(os.Stderr, "Sent to %s in %s.\n", author.Kind, name)
		return nil
	}
	fmt.Fprintf(os.Stderr, "Sent to %s in %s. Waiting (Ctrl-C stops waiting, the agent keeps going)...\n", author.Kind, name)
	if err := a.waitForAgent(author.PaneID); err != nil {
		return err
	}
	if reply := lastReply(author.Kind, t.path, text, sent); reply != "" {
		fmt.Println(reply)
		return nil
	}
	fmt.Fprintf(os.Stderr, "The agent in %s is done. Its reply is in its tab.\n", name)
	return nil
}

// lastReply is the text of the agent's answer to sent, from a session log
// of the worktree written since `since`. A reviewer of the same harness
// logs to the same folder, so only a log with our prompt in it counts.
// Only harnesses whose logs agentctl reads (Claude Code, Pi) have one;
// else "".
func lastReply(kind, worktree, sent string, since time.Time) string {
	h, _ := harnessFor(kind)
	if h.sessions == nil {
		return ""
	}
	// Subagents keep their logs in folders below; the agent's own are here.
	logs, _ := filepath.Glob(filepath.Join(h.sessions(worktree), "*.jsonl"))
	type log struct {
		path string
		at   time.Time
	}
	var fresh []log
	for _, path := range logs {
		if info, err := os.Stat(path); err == nil && !info.ModTime().Before(since.Add(-time.Second)) {
			fresh = append(fresh, log{path, info.ModTime()})
		}
	}
	slices.SortFunc(fresh, func(a, b log) int { return b.at.Compare(a.at) })
	for _, l := range fresh {
		if reply, ok := logReply(l.path, sent); ok {
			return reply
		}
	}
	return ""
}

// promptMark is what of a prompt we look for in a log: its first line,
// which a harness keeps as it is.
func promptMark(text string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	first = strings.TrimSpace(first)
	if r := []rune(first); len(r) > 80 {
		first = string(r[:80])
	}
	return first
}

// logReply reads what the agent answered after the last user message with
// sent in it. ok is false when the log has no such message. Claude Code
// writes {"type":"assistant","message":{...}}, one line per content block
// with the same message id; Pi writes {"type":"message","message":{...}}.
// Both have message.role and message.content.
func logReply(path, sent string) (reply string, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	mark := promptMark(sent)
	var parts []string
	lastID := ""
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if strings.Contains(string(line), `"assistant"`) || strings.Contains(string(line), `"user"`) {
			var e struct {
				Sidechain bool `json:"isSidechain"`
				Message   struct {
					ID      string          `json:"id"`
					Role    string          `json:"role"`
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &e) == nil && !e.Sidechain {
				text := contentText(e.Message.Content)
				switch {
				case e.Message.Role == "user" && mark != "" && strings.Contains(text, mark):
					ok, parts, lastID = true, nil, ""
				case e.Message.Role == "assistant" && ok && text != "":
					if e.Message.ID == "" || e.Message.ID != lastID {
						parts = nil
					}
					parts = append(parts, text)
					lastID = e.Message.ID
				}
			}
		}
		if err != nil {
			break
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n")), ok
}

// contentText is the text in a message's content: a string, or blocks of
// which only the text ones count.
func contentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &blocks)
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, strings.TrimSpace(b.Text))
		}
	}
	return strings.Join(parts, "\n\n")
}

// worktreeInfo is `agentctl info -o json`: what a plugin needs to know about
// a worktree to work on it from outside core.
type worktreeInfo struct {
	Name    string            `json:"name"`
	Machine string            `json:"machine"`
	Repo    string            `json:"repo"`
	Path    string            `json:"path"`
	Branch  string            `json:"branch"`
	Base    string            `json:"base"` // where the branch left origin's default branch
	Issue   *infoIssue        `json:"issue,omitempty"`
	Agent   *infoAgent        `json:"agent,omitempty"` // the author agent, not a reviewer
	Vars    map[string]string `json:"vars"`            // the {placeholders} prompts and commands take
	Prompts map[string]string `json:"prompts"`         // [prompts] for this repo
}

type infoIssue struct {
	Kind string `json:"kind"` // linear, sentry, issue (either one), github
	ID   string `json:"id"`
}

type infoAgent struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"` // the herdr kind: claude, codex, pi
	Status string `json:"status"`
	Pane   string `json:"pane"`
}

// info is `agentctl info [name] [-o json]`.
func (a *app) info(args []string) error {
	if len(args) > 1 {
		return errors.New("usage: agentctl info [name] [-o json]")
	}
	if a.o.output != "" && a.o.output != "json" {
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	}
	t, err := a.worktreeArg(strings.Join(args, ""), "info")
	if err != nil {
		return err
	}
	name := filepath.Base(t.path)
	in := worktreeInfo{Name: name, Machine: localName(), Repo: t.repo.Name, Path: t.path, Branch: t.branch,
		Base: reviewBase(t), Vars: templateVars(t.repo, t.cfg, t.path, t.branch, name), Prompts: t.cfg.Prompts}
	if in.Prompts == nil {
		in.Prompts = map[string]string{}
	}
	if task := a.issueOf(t); task.ID != "" {
		in.Issue = &infoIssue{Kind: task.Kind, ID: task.ID}
	}
	if ag := a.authorAgent(t, ""); ag != nil {
		in.Agent = &infoAgent{Name: ag.Name, Kind: ag.Kind, Status: ag.AgentStatus, Pane: ag.PaneID}
	}
	if a.o.output == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(in)
	}
	fmt.Printf("name:    %s\nrepo:    %s\npath:    %s\nbranch:  %s\nbase:    %s\n", in.Name, in.Repo, tilde(in.Path), orDash(in.Branch), shortRef(t.path, in.Base))
	if in.Issue != nil {
		fmt.Printf("issue:   %s\n", in.Issue.ID)
	}
	if in.Agent != nil {
		fmt.Printf("agent:   %s (%s)\n", in.Agent.Kind, in.Agent.Status)
	} else {
		fmt.Println("agent:   -")
	}
	return nil
}
