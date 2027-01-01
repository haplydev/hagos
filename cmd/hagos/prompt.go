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

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/sent"
	"github.com/haplydev/hagos/internal/usage"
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

// promptCmd is `hagos prompt [name] "<text>" [--wait]`: it sends text
// to the agent that works in a worktree (not a reviewer), and with --wait
// waits until it is done and prints its last reply. "-" reads the text
// from stdin.
func (a *app) promptCmd(args []string) error {
	var name, text string
	switch len(args) {
	case 0:
		return errors.New(`usage: hagos prompt [name] "<text>" [--wait]`)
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

// restartCommand is the command that starts an agent again in t's worktree.
// -b adds branch_prefix to a name without a slash, unless --base is
// origin/<name>: so a branch like fix-login gets that --base, and the name
// stays as it is.
func restartCommand(t *target) string {
	cmd := "hagos -r " + t.repo.Name + " -b " + t.branch
	if !strings.Contains(t.branch, "/") {
		cmd += " --base origin/" + t.branch
	}
	return cmd
}

// promptAgent sends text to t's author agent. It refuses when that agent
// is busy, since the text would land in the middle of its turn. Messages
// go to stderr, so stdout is only the reply.
func (a *app) promptAgent(t *target, text string, wait bool) error {
	name := filepath.Base(t.path)
	author := a.authorAgent(t, "")
	if err := a.cannotPrompt(t, author, "run this"); err != nil {
		return err
	}
	_ = sent.Record(t.path, sent.FromPrompt, text)
	at := time.Now()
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
	if reply := lastReply(author.Kind, t.path, text, at); reply != "" {
		fmt.Println(reply)
		return nil
	}
	fmt.Fprintf(os.Stderr, "The agent in %s is done. Its reply is in its tab.\n", name)
	return nil
}

// cannotPrompt says why author, t's author agent, cannot take a prompt
// now: it is busy, and the text would land in the middle of its turn. retry
// is what the person does when it is done ("run this").
func (a *app) cannotPrompt(t *target, author *mux.Agent, retry string) error {
	name := filepath.Base(t.path)
	switch {
	case author == nil:
		return fmt.Errorf("no agent runs in %s; start one with: %s", name, restartCommand(t))
	case a.isCaller(author):
		return fmt.Errorf("you are the agent in %s; a prompt to yourself would only wait for you", name)
	case author.AgentStatus == "working":
		return fmt.Errorf("the agent in %s is still working; %s when it is done", name, retry)
	case author.AgentStatus == "blocked":
		return fmt.Errorf("the agent in %s is waiting for your input; answer it first", name)
	}
	return nil
}

// lastReply is the text of the agent's answer to sent, from a session log
// of the worktree written since `since`. A reviewer of the same harness
// logs to the same folder, so only a log with our prompt in it counts.
// Only harnesses with a reply hook (Claude Code, Pi, Antigravity)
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
	limit usageStop // the answer is that the plan's usage limit stopped it
}

// usageStop tells whether a usage limit of the plan stopped an agent. Claude
// Code goes on by itself a minute or two after the reset.
type usageStop struct {
	hit    bool
	resets time.Time // zero when the log does not say
}

// replyMax is how many characters of a reply info -o json gives: the end,
// where an agent asks what it wants to know.
const replyMax = 4000

// infoReply is the agent's last reply in `hagos info -o json`.
type infoReply struct {
	Text      string     `json:"text"`
	Truncated bool       `json:"truncated,omitempty"` // Text is only the last replyMax characters
	At        *time.Time `json:"at,omitempty"`        // when it answered, if the log says
	limit     usageStop
}

// latestReply is the agent's answer to the last prompt in the newest
// session log of the worktree, skipping the logs of reviewers
// (isReviewerSession). nil when the harness has no reply hook,
// or the agent has not answered the last prompt yet. While the agent works,
// it is what it has said so far.
func latestReply(kind, worktree, review string) *infoReply {
	hooks := hooksFor(kind)
	if hooks.logs == nil || hooks.reply == nil {
		return nil
	}
	for _, path := range newestLogs(hooks.logs(worktree, false), time.Time{}) {
		turn, ok := hooks.reply(path, "")
		if !ok || isReviewerSession(turn.first, review, worktree) {
			continue
		}
		if turn.reply == "" {
			return nil
		}
		r := &infoReply{Text: turn.reply, limit: turn.limit}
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
// log has no such message.
func logReply(path, sent string) (turn logTurn, ok bool) {
	mark := promptMark(sent)
	var parts []string
	lastID := ""
	readLog(path, func(m logMessage) {
		switch {
		case m.role == "user":
			prompt := isPrompt(m.text, m.meta)
			if prompt && turn.first == "" {
				turn.first = m.text
			}
			if (mark == "" && prompt) || (mark != "" && strings.Contains(m.text, mark)) {
				ok, parts, lastID, turn.at, turn.limit = true, nil, "", time.Time{}, usageStop{}
			}
		case m.role == "assistant" && ok:
			if m.id == "" || m.id != lastID {
				parts = nil
			}
			parts = append(parts, m.text)
			lastID = m.id
			turn.at, turn.limit = m.at, m.limit
		}
	})
	turn.reply = strings.TrimSpace(strings.Join(parts, "\n\n"))
	return turn, ok
}

// logMessage is a message with text in a session log.
type logMessage struct {
	role string // user, assistant
	id   string // the message id: Claude Code logs each content block of a message on its own line
	text string
	meta bool      // a note the harness added itself (meta, compact summary)
	at   time.Time // zero when the log does not say
	// full: text is all of message id so far, so a later line with that
	// id takes its place (an Antigravity step that is logged again).
	// Else a later line adds to it (Claude Code logs a block per line).
	full     bool
	format   string // which Codex record carried the message
	progress bool   // a Codex update before the final answer
	limit    usageStop
}

// readLog calls f for each message with text in a Claude Code or Pi
// session log, in order, without the ones of subagents (sidechains).
// Claude Code writes {"type":"assistant","message":{...}}, one line per
// content block with the same message id; Pi writes
// {"type":"message","message":{...}}. Both have message.role and
// message.content, and a timestamp. Other records can have a message too:
// Claude Code's api-request-blob is a copy of what it sent to the API. A log
// it can not open has no messages.
func readLog(path string, f func(logMessage)) {
	readLogFrom(path, 0, f)
}

// readLogFrom is readLog from byte from on. It returns where it stopped:
// after the last whole line, so a line the harness is still writing is read
// again the next time.
func readLogFrom(path string, from int64, f func(logMessage)) int64 {
	return readLogSides(path, from, func(m logMessage, side bool) {
		if !side {
			f(m)
		}
	})
}

// readLogSides is readLogFrom with the messages of subagents too: side is
// true for them.
func readLogSides(path string, from int64, f func(m logMessage, side bool)) int64 {
	return readLogLines(path, from, func(line []byte) { readLogLine(line, f) })
}

// readLogLine calls f when line is a message with text.
func readLogLine(line []byte, f func(m logMessage, side bool)) {
	if !mayHaveText(line) {
		return
	}
	var e struct {
		Type      string `json:"type"`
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
	if json.Unmarshal(line, &e) != nil || !slices.Contains([]string{"user", "assistant", "message"}, e.Type) {
		return
	}
	if text := contentText(e.Message.Content); text != "" {
		at, _ := time.Parse(time.RFC3339, e.Timestamp)
		f(logMessage{role: e.Message.Role, id: e.Message.ID, text: text, meta: e.Meta || e.Summary, at: at, limit: logLimit(line)}, e.Sidechain)
	}
}

// mayHaveText is false when line is not a message with text, without reading
// its JSON, which is slow. Most of a big log can be such lines: screenshots
// the agent looked at, and copies of what Claude Code sent to the API. It
// counts on a harness not to escape plain letters (\u0074ext).
func mayHaveText(line []byte) bool {
	if bytes.HasPrefix(line, []byte(`{"type":"api-request-blob"`)) {
		return false
	}
	if !bytes.Contains(line, []byte(`"user"`)) && !bytes.Contains(line, []byte(`"assistant"`)) {
		return false
	}

	// contentText reads blocks of type "text", or content that is a string.
	if bytes.Contains(line, []byte(`"text"`)) {
		return true
	}
	for {
		_, rest, ok := bytes.Cut(line, []byte(`"content"`))
		if !ok {
			return false
		}
		value, ok := bytes.CutPrefix(bytes.TrimLeft(rest, " \t"), []byte(":"))
		if ok && bytes.HasPrefix(bytes.TrimLeft(value, " \t"), []byte(`"`)) {
			return true
		}
		line = rest
	}
}

// logLimit reads from a message in a Claude Code log whether it is the one
// Claude Code writes itself when the plan's usage limit stops a turn.
func logLimit(line []byte) usageStop {
	if !bytes.Contains(line, []byte(`"usage_limit_reached"`)) {
		return usageStop{}
	}

	var e struct {
		Error string          `json:"apiError"`
		Quota json.RawMessage `json:"quotaLimits"`
	}
	if json.Unmarshal(line, &e) != nil || e.Error != "usage_limit_reached" {
		return usageStop{}
	}

	var quota struct {
		Resets int64 `json:"resetsAt"` // Unix seconds
	}
	if json.Unmarshal(e.Quota, &quota) != nil || quota.Resets <= 0 {
		return usageStop{hit: true}
	}
	return usageStop{hit: true, resets: time.Unix(quota.Resets, 0)}
}

// readLogLines returns the offset after the last complete JSONL record.
// A writer can finish a record before it writes its newline.
func readLogLines(path string, from int64, f func([]byte)) int64 {
	file, err := os.Open(path)
	if err != nil {
		return from
	}
	defer file.Close()
	if _, err := file.Seek(from, io.SeekStart); err != nil {
		return from
	}

	end := from
	r := bufio.NewReaderSize(file, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if err == nil || (len(line) != 0 && json.Valid(line)) {
			f(line)
			end += int64(len(line))
		}
		if err != nil {
			break
		}
	}
	return end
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

// worktreeInfo is `hagos info -o json`: what a plugin needs to know about
// a worktree to work on it from outside core.
type worktreeInfo struct {
	Name    string            `json:"name"`
	Machine string            `json:"machine"`
	Pool    string            `json:"pool,omitempty"` // the pool that made the machine: nobody watches it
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
	// PlanGate is which work writes a plan first: off, unattended or all.
	PlanGate string `json:"plan_gate"`
	// Plan is what the agent wrote to .hagos/plan.md; left out when it
	// has not.
	Plan *infoPlan `json:"plan,omitempty"`

	// The settings for the worktree's PR feedback and auto review, from the
	// config files and the worktree's -c, as the watch service reads them.
	AutoPRFeedback   bool     `json:"auto_pr_feedback"` // on, and autonomy is pr or more
	AutoFixChecks    bool     `json:"auto_fix_checks"`
	PRFeedbackBots   []string `json:"pr_feedback_bots"` // the bots whose comments count; empty: all bots
	AutoReview       bool     `json:"auto_review"`
	AutoReviewRounds int      `json:"auto_review_rounds"` // the most automatic rounds per branch
	// Reviewing is true while a reviewer works in the worktree, or waits
	// for input in its review tab. hagos feedback refuses then.
	Reviewing bool `json:"reviewing"`
	// ReviewWaiting is true while an auto review's findings wait to go to
	// the author (auto_review on): they go first, and feedback refuses.
	ReviewWaiting bool `json:"review_waiting"`

	// LastReply is what the author agent answered its last prompt, from its
	// session log. Left out when it has not answered yet, or its harness
	// has no reply hook (Codex and harnesses Hagos does not know).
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
	w := workSummary{BaseBranch: baseBranch(t), Commits: []workCommit{}, Uncommitted: len(changedFiles(t))}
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

// info is `hagos info [name] [-o json]`.
func (a *app) info(args []string) error {
	if len(args) > 1 {
		return errors.New("usage: hagos info [name] [-o json]")
	}
	if a.o.output != "" && a.o.output != "json" {
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	}
	t, err := a.worktreeArg(strings.Join(args, ""), "info")
	if err != nil {
		return err
	}
	name := filepath.Base(t.path)
	in := worktreeInfo{Name: name, Machine: fleet.LocalName(), Pool: fleet.ThisPool(), Repo: t.repo.Name, Path: t.path, Branch: t.branch,
		Base: reviewBase(t), Vars: config.TemplateVars(t.repo, t.cfg, t.path, t.branch, name), Prompts: t.cfg.Prompts,
		GitHub: git.RepoSlug(t.repo.Primary), Task: readTaskJSON(t.path), Autonomy: t.cfg.AutonomyLevel(), PlanGate: t.cfg.PlanGateLevel(),
		AutoPRFeedback: t.cfg.PRFeedbackOn(), AutoFixChecks: t.cfg.FixChecksOn(), PRFeedbackBots: slices.Clone(t.cfg.PRFeedbackBots), AutoReview: t.cfg.AutoReview,
		AutoReviewRounds: t.cfg.AutoRounds, Reviewing: a.reviewerRunning(t), ReviewWaiting: reviewWaiting(t)}
	if in.PRFeedbackBots == nil {
		in.PRFeedbackBots = []string{}
	}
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
	if t.path != t.repo.Primary {
		in.Plan = readPlan(t.path)
	}
	if a.o.output == "json" {
		if t.path != t.repo.Primary {
			in.LastReply = latestReply(kind, t.path, reviewMark(t.cfg))
			if in.Plan != nil {
				in.Plan.Ready = planWaits(kind, t.path, reviewMark(t.cfg), in.Plan.At)
			}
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
	if p := in.Plan; p != nil {
		fmt.Printf("plan:    %s, written %s, confidence %s\n", planFile, p.At.Local().Format("2006-01-02 15:04"), planConfidenceText(p.Confidence))
	}
	if in.Agent != nil {
		fmt.Printf("agent:   %s (%s)\n", in.Agent.Kind, in.Agent.Status)
	} else {
		fmt.Println("agent:   -")
	}
	switch {
	case in.Reviewing:
		fmt.Println("review:  running")
	case in.ReviewWaiting:
		fmt.Println("review:  findings wait for the agent")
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
