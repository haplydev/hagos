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

// world is what the plugin reads and changes outside itself: Hagos and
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

// hagos is the hagos that runs this plugin.
func hagos() string {
	if a := os.Getenv("HAGOS"); a != "" {
		return a
	}
	return "hagos"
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

// startedBy is the loop, plugin or setting that started the work, or "" for
// your own: a loop's runs have loop=<repo>/<name>, a plugin's watch starts
// plugin=<name>, auto_fix_main starts main-failed=<commit>, and a link a plugin
// resolved has task.plugin.
func (t *task) startedBy() string {
	switch {
	case t == nil:
		return ""
	case t.Labels["loop"] != "":
		return "loop " + t.Labels["loop"]
	case t.Labels["plugin"] != "":
		return "plugin " + t.Labels["plugin"]
	case t.Labels["main-failed"] != "":
		return "auto_fix_main"
	case t.Plugin != "":
		return "plugin " + t.Plugin
	}
	return ""
}

// piece is the workstream the work is a piece of, or "". Its lead hears when
// the agent stops, and answers: with an answer from here too, the agent would
// get two.
func (t *task) piece() string {
	if t == nil {
		return ""
	}
	return t.Labels["workstream"]
}

type pr struct {
	Number int    `json:"number"`
	URL    string `json:"url,omitempty"`
	Title  string `json:"title,omitempty"`
}

// info is the part of `hagos info -o json` we use.
type info struct {
	Name    string     `json:"name"`
	Machine string     `json:"machine"`
	Branch  string     `json:"branch"`
	GitHub  string     `json:"github"`     // owner/name
	Started *time.Time `json:"started_at"` // when the worktree got its task
	Task    *task      `json:"task"`
	// Autonomy is the worktree's level: local, draft, pr or automerge.
	// "" is a Hagos from before it, which has no ceiling.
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
	// PlanGate is off, unattended or all; "" is a Hagos from before it.
	PlanGate string `json:"plan_gate"`
	Plan     *plan  `json:"plan"` // what the agent wrote to .hagos/plan.md
}

// plan is info's plan.
type plan struct {
	Text      string    `json:"text"`
	Truncated bool      `json:"truncated"`
	At        time.Time `json:"at"`
	// Confidence is N of its last line "confidence: N/5", or 0.
	Confidence int `json:"confidence"`
	// Ready: the agent waits for an answer to it.
	Ready bool `json:"ready"`
}

// waitsOnPlan tells whether the agent stopped to wait for an answer to its
// plan, under plan_gate. A plan.md in work without the gate is the agent's
// own notes, and its stop is a normal one.
func (in *info) waitsOnPlan() bool {
	return in.PlanGate != "" && in.PlanGate != "off" && in.Plan != nil && in.Plan.Ready
}

func (w *world) info(ctx context.Context, name string) (*info, error) {
	out, err := w.run(ctx, "", hagos(), "info", name, "-o", "json")
	if err != nil {
		return nil, err
	}
	var in info
	if err := json.Unmarshal([]byte(out), &in); err != nil {
		return nil, fmt.Errorf("hagos info -o json: %w (is Hagos older than this plugin? brew upgrade hagos, or make install)", err)
	}
	return &in, nil
}

// prompt sends text to the agent in the worktree, and does not wait: the
// event hook has 30 seconds.
func (w *world) prompt(ctx context.Context, name, text string) error {
	_, err := w.run(ctx, "", hagos(), "prompt", name, text)
	return err
}

// notify shows a notification here and on the phone, with hagos notify.
func (w *world) notify(ctx context.Context, title, body string) error {
	data, _ := json.Marshal(map[string]string{"title": title, "body": body})
	_, err := w.run(ctx, string(data), hagos(), "notify")
	return err
}

// note is one fact or correction of a repo, as the lessons plugin gives it.
type note struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // fact or mistake
	From string `json:"from"` // (you) or (agent)
	Text string `json:"text"`
}

// notesTimeout is how long lessons may take for its notes. It locks its
// store, and a weekly run may hold that.
const notesTimeout = 5 * time.Second

// notes are repo's notes from the lessons plugin. With lessons not
// installed there are none, and that is an error the gate goes on without.
func (w *world) notes(ctx context.Context, repo string) ([]note, error) {
	if repo == "" || strings.HasPrefix(repo, "-") || strings.ContainsAny(repo, " \t\n") {
		return nil, fmt.Errorf("no repo name I can pass on: %q", repo)
	}
	ctx, cancel := context.WithTimeout(ctx, notesTimeout)
	defer cancel()
	out, err := w.run(ctx, "", hagos(), "plugin", "lessons", "notes", repo, "-o", "json")
	if err != nil {
		return nil, err
	}
	var r struct {
		Notes []note `json:"notes"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, fmt.Errorf("hagos plugin lessons notes -o json: %w", err)
	}
	return r.Notes, nil
}

//go:embed prompt.md
var decidePrompt string

//go:embed plan-prompt.md
var planPrompt string

// askTimeout is how long the model may take. The event hook has 30
// seconds in all, and hagos info takes a few of them.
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
	said, err = w.model(ctx, cfg, strings.ReplaceAll(decidePrompt, "{answer}", cfg.Answer), q)
	if err != nil {
		return false, "", err
	}
	word := strings.ToUpper(strings.Trim(firstWord(strings.Fields(said)), ".,!*\"'`"))
	return word == "YES", said, nil
}

// model runs the model with prompt, and data as JSON on stdin. It gives
// what the model said.
func (w *world) model(ctx context.Context, cfg config, prompt string, data any) (string, error) {
	in, _ := json.MarshalIndent(data, "", "  ")
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	// No tools, no MCP servers, no CLAUDE.md, hooks or plugins, and no
	// session left behind: it only reads the JSON on stdin.
	out, err := w.run(ctx, string(in), "claude", "-p", prompt,
		"--model", cfg.Model, "--tools", "", "--strict-mcp-config", "--safe-mode", "--no-session-persistence")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}
