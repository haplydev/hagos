// Command agentctl-autopilot is the agentctl plugin that answers the easy
// stops. An agent on a loop's or a plugin's work stops with "Want me to open
// a PR?" or "Tests pass, done", and someone has to type "yes". This plugin
// hears the done event, asks a cheap model if a yes is what the task
// already says, and if so sends the answer with agentctl prompt, at most a
// few times per worktree. Everything else stays a normal notification.
//
// It is also the plan gate (plan_gate, docs/knowledge-plan.md): when the
// agent stopped on its plan, the model judges the plan with the repo's notes
// from the lessons plugin, and it sends a go-ahead with the notes that fit,
// or asks you. It talks to agentctl as docs/plugins-plan.md says, and does
// not import agentctl.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

const usage = `agentctl-autopilot: the agentctl plugin that answers the easy stops

  agentctl-autopilot check <name>  ask the model about the agent's last reply or plan now (sends nothing)
  agentctl-autopilot doctor        check claude and the config
  agentctl-autopilot event         handle an agentctl event on stdin (the watch service runs it)
  agentctl-autopilot describe      what this plugin can do

Run them as agentctl plugin autopilot <command>. Turn it on in
~/.config/agentctl/config.toml:

  [plugins.autopilot]
  max = 3                              # answers per start of a worktree; default 3
  model = "haiku"                      # the model that decides; default haiku
  answer = "Yes, go on and ship it."   # what it sends; default this
  own = false                          # true: also work you started yourself
  plan = true                          # judge the plans of plan_gate work; default true
  min_confidence = 4                   # go only on a plan with at least confidence: N/5; default 4

It never answers in a repo with autonomy = "local".
`

// config is [plugins.autopilot], which agentctl gives as JSON.
type config struct {
	Max    int    `json:"max"`    // answers per start of a worktree; default 3
	Model  string `json:"model"`  // default haiku
	Answer string `json:"answer"` // what it sends to the agent
	Own    bool   `json:"own"`    // also work without a loop or plugin label
	// Plan: judge the plans of work under plan_gate. nil is the default,
	// true; false leaves plans to you.
	Plan          *bool `json:"plan"`
	MinConfidence int   `json:"min_confidence"` // 1 to 5; default 4
}

// plans tells whether autopilot judges plans.
func (c config) plans() bool { return c.Plan == nil || *c.Plan }

const defaultAnswer = "Yes, go on and ship it."

func loadConfig() (config, error) {
	var c config
	if s := os.Getenv("AGENTCTL_PLUGIN_CONFIG"); s != "" {
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return c, fmt.Errorf("the [plugins.autopilot] config: %w", err)
		}
	}
	if c.Max <= 0 {
		c.Max = 3
	}
	c.Model = strings.TrimSpace(c.Model)
	if c.Model == "" {
		c.Model = "haiku"
	}
	if strings.HasPrefix(c.Model, "-") || strings.ContainsAny(c.Model, " \t\n") {
		return c, fmt.Errorf("model: %q is no model name (like haiku)", c.Model)
	}
	c.Answer = strings.TrimSpace(c.Answer)
	if c.Answer == "" {
		c.Answer = defaultAnswer
	}
	// agentctl would read a leading dash as a flag, and "-" as "read stdin".
	if strings.HasPrefix(c.Answer, "-") {
		return c, fmt.Errorf("answer: %q may not start with a dash", c.Answer)
	}
	if c.MinConfidence == 0 {
		c.MinConfidence = 4
	}
	if c.MinConfidence < 1 || c.MinConfidence > 5 {
		return c, fmt.Errorf("min_confidence: %d is not 1 to 5", c.MinConfidence)
	}
	return c, nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, newWorld(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, w *world, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stdout, usage)
		return nil
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	enc := json.NewEncoder(stdout)
	switch args[0] {
	case "describe":
		return enc.Encode(map[string]any{"hooks": []string{"event", "doctor"}, "events": []string{"done"}})
	case "event":
		return handleEvent(ctx, w, cfg, stdin, stderr)
	case "check":
		if len(args) != 2 {
			return fmt.Errorf("usage: agentctl plugin autopilot check <name>")
		}
		return check(ctx, w, cfg, args[1], stdout)
	case "doctor":
		for _, l := range doctor(ctx, w, cfg) {
			if err := enc.Encode(l); err != nil {
				return err
			}
		}
		return nil
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n\n%s", args[0], usage)
}

// doctorLine is one line of `doctor`, as agentctl doctor reads it.
type doctorLine struct {
	OK   bool   `json:"ok"`
	Text string `json:"text"`
	Fix  string `json:"fix,omitempty"`
}

// doctor checks that claude is there and takes the flags we use. It asks
// the model nothing: that costs money.
func doctor(ctx context.Context, w *world, cfg config) []doctorLine {
	whose := "loop and plugin work"
	if cfg.Own {
		whose = "all work, also your own"
	}
	lines := []doctorLine{{OK: true, Text: fmt.Sprintf("answers %s, at most %d times per start of a worktree, with %s", whose, cfg.Max, cfg.Model)}}
	help, err := w.run(ctx, "", "claude", "--help")
	switch {
	case err != nil:
		lines = append(lines, doctorLine{Text: "claude: " + err.Error(), Fix: "install Claude Code (https://claude.com/claude-code) and log in"})
	case !strings.Contains(help, "--safe-mode") || !strings.Contains(help, "--tools"):
		lines = append(lines, doctorLine{Text: "claude is too old: it has no --safe-mode or --tools", Fix: "claude update"})
	default:
		lines = append(lines, doctorLine{OK: true, Text: "claude is there"})
	}
	if cfg.plans() {
		lines = append(lines, doctorLine{OK: true, Text: fmt.Sprintf("judges the plans of plan_gate work: a go-ahead at confidence %d/5 or more, with the notes of the lessons plugin when it has some", cfg.MinConfidence)})
	} else {
		lines = append(lines, doctorLine{OK: true, Text: "leaves plans to you (plan = false)"})
	}
	return lines
}
