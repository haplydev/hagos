package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/fleet"
	"github.com/hanse/agentctl/internal/git"
	"github.com/hanse/agentctl/internal/usage"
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
// Only harnesses whose logs agentctl reads (Claude Code, Pi, Antigravity)
// have one; else "".
func lastReply(kind, worktree, sent string, since time.Time) string {
	if promptMark(sent) == "" {
		return "" // "" would match any prompt
	}
	hooks := hooksFor(kind)
	if hooks.logs == nil || hooks.reply == nil {
		return ""
	}
	for _, path := range newestLogs(hooks.logs(worktree, false), since.Add(-time.Second)) {
		if turn, ok := hooks.reply(path, sent); ok {
			return turn.reply
		}
	}
	return ""
}

// newestLogs are the logs changed since `since`, newest first.
func newestLogs(logs []string, since time.Time) []string {
	type log struct {
		path string
		at   time.Time
	}
	var fresh []log
	for _, path := range logs {
		if info, err := os.Stat(path); err == nil && !info.ModTime().Before(since) {
			fresh = append(fresh, log{path, info.ModTime()})
		}
	}
	slices.SortFunc(fresh, func(a, b log) int { return b.at.Compare(a.at) })
	paths := make([]string, len(fresh))
	for i, l := range fresh {
		paths[i] = l.path
	}
	return paths
}

// logTurn is what a session log says about a prompt and the answer to it.
type logTurn struct {
	first string    // the first prompt in the log: tells a reviewer's session from the author's
	reply string    // what the agent answered; "" when it has not yet
	at    time.Time // when it answered; zero when the log does not say
}

// replyMax is how many characters of a reply info -o json gives: the end,
// where an agent asks what it wants to know.
const replyMax = 4000

// infoReply is the agent's last reply in `agentctl info -o json`.
type infoReply struct {
	Text      string     `json:"text"`
	Truncated bool       `json:"truncated,omitempty"` // Text is only the last replyMax characters
	At        *time.Time `json:"at,omitempty"`        // when it answered, if the log says
}

// latestReply is the agent's answer to the last prompt in the newest
// session log of the worktree, skipping the logs of reviewers (their first
// prompt has review in it). nil when the harness has no log agentctl reads,
// or the agent has not answered the last prompt yet. While the agent works,
// it is what it has said so far.
func latestReply(kind, worktree, review string) *infoReply {
	hooks := hooksFor(kind)
	if hooks.logs == nil || hooks.reply == nil {
		return nil
	}
	for _, path := range newestLogs(hooks.logs(worktree, false), time.Time{}) {
		turn, ok := hooks.reply(path, "")
		if !ok || (review != "" && strings.Contains(turn.first, review)) {
			continue
		}
		if turn.reply == "" {
			return nil
		}
		r := &infoReply{Text: turn.reply}
		if runes := []rune(turn.reply); len(runes) > replyMax {
			r.Text, r.Truncated = strings.TrimSpace(string(runes[len(runes)-replyMax:])), true
		}
		if !turn.at.IsZero() {
			r.At = &turn.at
		}
		return r
	}
	return nil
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
// sent in it, or with sent "" after the last prompt. ok is false when the
// log has no such message. Claude Code writes
// {"type":"assistant","message":{...}}, one line per content block with
// the same message id; Pi writes {"type":"message","message":{...}}. Both
// have message.role and message.content, and a timestamp.
func logReply(path, sent string) (turn logTurn, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return turn, false
	}
	defer f.Close()
	mark := promptMark(sent)
	var parts []string
	lastID := ""
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"assistant"`)) || bytes.Contains(line, []byte(`"user"`)) {
			var e struct {
				Sidechain bool   `json:"isSidechain"`
				Meta      bool   `json:"isMeta"`
				Summary   bool   `json:"isCompactSummary"`
				Timestamp string `json:"timestamp"`
				Message   struct {
					ID      string          `json:"id"`
					Role    string          `json:"role"`
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &e) == nil && !e.Sidechain {
				text := contentText(e.Message.Content)
				switch {
				case e.Message.Role == "user" && text != "":
					prompt := isPrompt(text, e.Meta || e.Summary)
					if prompt && turn.first == "" {
						turn.first = text
					}
					if (mark == "" && prompt) || (mark != "" && strings.Contains(text, mark)) {
						ok, parts, lastID, turn.at = true, nil, "", time.Time{}
					}
				case e.Message.Role == "assistant" && ok && text != "":
					if e.Message.ID == "" || e.Message.ID != lastID {
						parts = nil
					}
					parts = append(parts, text)
					lastID = e.Message.ID
					turn.at, _ = time.Parse(time.RFC3339, e.Timestamp)
				}
			}
		}
		if err != nil {
			break
		}
	}
	turn.reply = strings.TrimSpace(strings.Join(parts, "\n\n"))
	return turn, ok
}

// isPrompt tells a prompt from the other user messages with text that
// Claude Code logs: notes it adds itself (meta, summaries), slash commands
// and their output, and shell commands run in its pane (!cmd) and their
// output.
func isPrompt(text string, meta bool) bool {
	return !meta && !strings.HasPrefix(text, "<command-") && !strings.HasPrefix(text, "<local-command-") && !strings.HasPrefix(text, "<bash-")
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
	Base    string            `json:"base"`                 // where the branch left origin's default branch
	GitHub  string            `json:"github,omitempty"`     // owner/name
	Started *time.Time        `json:"started_at,omitempty"` // when the agent got its task
	CostUSD float64           `json:"cost_usd,omitempty"`   // what the worktree's sessions cost, at API prices
	Task    *fleet.EventTask  `json:"task,omitempty"`       // what it was started with
	Work    workSummary       `json:"work"`                 // what the branch has that its base has not
	Issue   *infoIssue        `json:"issue,omitempty"`
	Agent   *infoAgent        `json:"agent,omitempty"` // the author agent, not a reviewer
	Vars    map[string]string `json:"vars"`            // the {placeholders} prompts and commands take
	Prompts map[string]string `json:"prompts"`         // [prompts] for this repo
	// Autonomy is the most unattended work may do in this worktree:
	// local, draft, pr or automerge. Plugins (autopilot) follow it.
	Autonomy string `json:"autonomy"`

	// LastReply is what the author agent answered its last prompt, from its
	// session log. Left out when it has not answered yet, or its harness
	// has no log agentctl reads (Codex, and harnesses agentctl does not know).
	LastReply *infoReply `json:"last_reply,omitempty"`
}

// workSummary is the work on a branch, as git tells it.
type workSummary struct {
	BaseBranch  string       `json:"base_branch"`  // origin's default branch: main
	Commits     []workCommit `json:"commits"`      // newest first, without merges; at most workCommitsMax
	CommitCount int          `json:"commit_count"` // all of them
	Files       int          `json:"files"`        // changed since the base, committed
	Insertions  int          `json:"insertions"`
	Deletions   int          `json:"deletions"`
	Uncommitted int          `json:"uncommitted"` // files changed and not committed
}

type workCommit struct {
	SHA     string    `json:"sha"`
	At      time.Time `json:"at"`
	Author  string    `json:"author"`
	Subject string    `json:"subject"`
	Body    string    `json:"body,omitempty"`
}

const workCommitsMax = 50

// workOf reads what t's branch has since base, the commit it left origin's
// default branch at.
func workOf(t *target, base string) workSummary {
	w := workSummary{Commits: []workCommit{}, Uncommitted: len(changedFiles(t))}
	if ref, err := git.Run(t.path, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		w.BaseBranch = strings.TrimPrefix(ref, "origin/")
	} else {
		w.BaseBranch = primaryBranch(t.repo)
	}
	if base == "HEAD" {
		return w // no base found: nothing to compare with
	}
	if n, err := git.Run(t.path, "rev-list", "--count", "--no-merges", base+"..HEAD"); err == nil {
		w.CommitCount, _ = strconv.Atoi(n)
	}
	// %x1f between the fields and %x1e after each commit: a message can
	// hold anything else.
	out, _ := git.Run(t.path, "log", "--no-merges", fmt.Sprintf("--max-count=%d", workCommitsMax),
		"--format=%H%x1f%cI%x1f%an%x1f%s%x1f%b%x1e", base+"..HEAD")
	for rec := range strings.SplitSeq(out, "\x1e") {
		f := strings.Split(strings.TrimSpace(rec), "\x1f")
		if len(f) != 5 {
			continue
		}
		at, _ := time.Parse(time.RFC3339, f[1])
		w.Commits = append(w.Commits, workCommit{SHA: f[0], At: at, Author: f[2], Subject: f[3], Body: strings.TrimSpace(f[4])})
	}
	if out, err := git.Run(t.path, "diff", "--numstat", base, "HEAD"); err == nil {
		w.Files, w.Insertions, w.Deletions = numstatTotals(out)
	}
	return w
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
	in := worktreeInfo{Name: name, Machine: fleet.LocalName(), Repo: t.repo.Name, Path: t.path, Branch: t.branch,
		Base: reviewBase(t), Vars: config.TemplateVars(t.repo, t.cfg, t.path, t.branch, name), Prompts: t.cfg.Prompts,
		GitHub: git.RepoSlug(t.repo.Primary), Task: readTaskJSON(t.path), Autonomy: t.cfg.AutonomyLevel()}
	in.Work = workOf(t, in.Base)
	if at, ok := git.AgentStarted(t.path); ok && t.path != t.repo.Primary {
		in.Started = &at
	}
	if t.path != t.repo.Primary {
		// As in list: the main checkout's logs are all your own sessions.
		costs := usage.LoadCostCache()
		if usd, ok := costs.WorktreeCost(t.path); ok {
			in.CostUSD = config.RoundUSD(usd)
		}
		costs.Save()
	}
	if in.Prompts == nil {
		in.Prompts = map[string]string{}
	}
	if task := a.issueOf(t); task.ID != "" {
		in.Issue = &infoIssue{Kind: task.Kind, ID: task.ID}
	}
	kind := t.cfg.Kind()
	if ag := a.authorAgent(t, ""); ag != nil {
		in.Agent = &infoAgent{Name: ag.Name, Kind: ag.Kind, Status: ag.AgentStatus, Pane: ag.PaneID}
		kind = ag.Kind
	}
	if a.o.output == "json" {
		if t.path != t.repo.Primary {
			in.LastReply = latestReply(kind, t.path, reviewMark(t.cfg))
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(in)
	}
	fmt.Printf("name:    %s\nrepo:    %s\npath:    %s\nbranch:  %s\nbase:    %s\n", in.Name, in.Repo, config.Tilde(in.Path), config.OrDash(in.Branch), shortRef(t.path, in.Base))
	if w := in.Work; w.CommitCount > 0 {
		fmt.Printf("work:    %s, %s changed (+%d -%d)\n", config.Plural(w.CommitCount, "commit"), config.Plural(w.Files, "file"), w.Insertions, w.Deletions)
	}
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

// numstatTotals adds up git diff --numstat: files, lines added and lines
// deleted. A binary file counts as a file with no lines.
func numstatTotals(out string) (files, added, deleted int) {
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.SplitN(strings.TrimSpace(line), "\t", 3)
		if len(f) != 3 {
			continue
		}
		files++
		a, _ := strconv.Atoi(f[0])
		d, _ := strconv.Atoi(f[1])
		added += a
		deleted += d
	}
	return files, added, deleted
}
