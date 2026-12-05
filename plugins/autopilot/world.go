package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// world is what the plugin reads and changes outside itself: agentctl and
// claude. Tests replace run.
type world struct {
	run func(ctx context.Context, stdin, name string, args ...string) (string, error)
}

func newWorld() *world { return &world{run: execRun} }

// execRun runs a program and gives its stdout, or an error with its stderr.
func execRun(ctx context.Context, stdin, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), fmt.Errorf("%s %s: %s", name, firstWord(args), msg)
	}
	return out.String(), nil
}

func firstWord(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// agentctl is the agentctl that runs this plugin.
func agentctl() string {
	if a := os.Getenv("AGENTCTL"); a != "" {
		return a
	}
	return "agentctl"
}

// task is what a worktree was started with, as events and info give it.
type task struct {
	Kind   string            `json:"kind"`
	ID     string            `json:"id"`
	Plugin string            `json:"plugin"`
	Title  string            `json:"title"`
	Text   string            `json:"text"`
	Labels map[string]string `json:"labels"`
}

// startedBy is the loop or plugin that started the work, or "" for your
// own: a loop's runs have loop=<repo>/<name>, a plugin's watch starts
// plugin=<name>, and a link a plugin resolved has task.plugin.
func (t *task) startedBy() string {
	switch {
	case t == nil:
		return ""
	case t.Labels["loop"] != "":
		return "loop " + t.Labels["loop"]
	case t.Labels["plugin"] != "":
		return "plugin " + t.Labels["plugin"]
	case t.Plugin != "":
		return "plugin " + t.Plugin
	}
	return ""
}

type pr struct {
	Number int    `json:"number"`
	URL    string `json:"url,omitempty"`
	Title  string `json:"title,omitempty"`
}

// info is the part of `agentctl info -o json` we use.
type info struct {
	Name    string     `json:"name"`
	Machine string     `json:"machine"`
	Branch  string     `json:"branch"`
	Started *time.Time `json:"started_at"` // when the worktree got its task
	Task    *task      `json:"task"`
	// Autonomy is the worktree's level: local, draft, pr or automerge.
	// "" is an agentctl from before it, which has no ceiling.
	Autonomy string `json:"autonomy"`
	Agent    *struct {
		Kind   string `json:"kind"`
		Status string `json:"status"`
	} `json:"agent"`
	LastReply *struct {
		Text      string     `json:"text"`
		Truncated bool       `json:"truncated"`
		At        *time.Time `json:"at"`
	} `json:"last_reply"`
}

func (w *world) info(ctx context.Context, name string) (*info, error) {
	out, err := w.run(ctx, "", agentctl(), "info", name, "-o", "json")
	if err != nil {
		return nil, err
	}
	var in info
	if err := json.Unmarshal([]byte(out), &in); err != nil {
		return nil, fmt.Errorf("agentctl info -o json: %w (is agentctl older than this plugin? make install)", err)
	}
	return &in, nil
}

// prompt sends text to the agent in the worktree, and does not wait: the
// event hook has 30 seconds.
func (w *world) prompt(ctx context.Context, name, text string) error {
	_, err := w.run(ctx, "", agentctl(), "prompt", name, text)
	return err
}

//go:embed prompt.md
var decidePrompt string

// askTimeout is how long the model may take. The event hook has 30
// seconds in all, and agentctl info takes a few of them.
const askTimeout = 20 * time.Second

// question is what the model judges. It goes as JSON, so text in it cannot
// end the data and start what looks like our instructions.
type question struct {
	Task  string `json:"task"`
	PR    *pr    `json:"pr,omitempty"`
	Reply string `json:"reply"`
}

// ask tells whether the model says answer is right for q. Only YES and NO
// come back from it; what goes to the agent is always answer, never the
// model's words, so a reply that talks the model round gets at most a yes.
func (w *world) ask(ctx context.Context, cfg config, q question) (yes bool, said string, err error) {
	data, _ := json.MarshalIndent(q, "", "  ")
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	// No tools, no MCP servers, no CLAUDE.md, hooks or plugins, and no
	// session left behind: it only reads the JSON on stdin.
	out, err := w.run(ctx, string(data), "claude", "-p", strings.ReplaceAll(decidePrompt, "{answer}", cfg.Answer),
		"--model", cfg.Model, "--tools", "", "--strict-mcp-config", "--safe-mode", "--no-session-persistence")
	if err != nil {
		return false, "", err
	}
	said = strings.TrimSpace(out)
	word := strings.ToUpper(strings.Trim(firstWord(strings.Fields(said)), ".,!*\"'`"))
	return word == "YES", said, nil
}
