// Command agentctl-budget is the agentctl plugin that keeps room in the
// plan limits for your own work. Loops use the same plan as you. When a
// plan limit (5 hours, a week) gets near full, it pauses the loops this
// machine runs, and resumes them when the limit resets. It only resumes the
// loops it paused itself. With max_worktree_usd, it sends a notification
// when one worktree costs more than that. It talks to agentctl as
// docs/plugins-plan.md says, and does not import agentctl.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"
)

const usage = `agentctl-budget: the agentctl plugin that keeps room in the plan limits for your own work

  agentctl-budget check     show the plan limits, the loops it holds, and what the next round would do (changes nothing)
  agentctl-budget resume    resume the loops it paused now, and forget them (before you turn it off)
  agentctl-budget doctor    check agentctl and the config
  agentctl-budget watch     look at the plan limits every poll seconds (the watch service runs it)
  agentctl-budget event     a notification when a worktree costs more than max_worktree_usd (agentctl runs it)
  agentctl-budget describe  what this plugin can do

Run them as agentctl plugin budget <command>. Turn it on in
~/.config/agentctl/config.toml:

  [plugins.budget]
  pause_at = 80              # percent of a plan limit; default 80
  tools = ["claude-code"]    # whose plan limits count, as agentctl usage names them; the default
  poll = 120                 # seconds between looks; default 120
  max_worktree_usd = 30      # a notification when one worktree costs more (API prices); default 0, off
`

// config is [plugins.budget], which agentctl gives as JSON.
type config struct {
	PauseAt float64  `json:"pause_at"` // percent
	Tools   []string `json:"tools"`    // default claude-code
	Poll    int      `json:"poll"`     // seconds between rounds
	// MaxWorktreeUSD is the cost of one worktree that gives a
	// notification. 0 is off.
	MaxWorktreeUSD float64 `json:"max_worktree_usd"`
}

func loadConfig() (config, error) {
	var c config
	if s := os.Getenv("AGENTCTL_PLUGIN_CONFIG"); s != "" {
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return c, fmt.Errorf("the [plugins.budget] config: %w", err)
		}
	}
	if c.PauseAt == 0 {
		c.PauseAt = 80
	}
	if c.PauseAt < 0 || c.PauseAt > 100 {
		return c, fmt.Errorf("pause_at: %v is no percent from 1 to 100", c.PauseAt)
	}
	var tools []string
	for _, t := range c.Tools {
		if t = strings.TrimSpace(t); t != "" && !slices.Contains(tools, t) {
			tools = append(tools, t)
		}
	}
	if len(tools) == 0 {
		// The harness loops run with when the config names none. A full
		// Codex plan says nothing about room for Claude.
		tools = []string{"claude-code"}
	}
	c.Tools = tools
	if c.Poll <= 0 {
		c.Poll = 120
	}
	c.Poll = max(c.Poll, 30) // agentctl usage reads the session files each round
	if c.MaxWorktreeUSD < 0 {
		return c, fmt.Errorf("max_worktree_usd: %v is less than 0 (0 turns it off)", c.MaxWorktreeUSD)
	}
	return c, nil
}

// counts says if the limits of tool count.
func (c config) counts(tool string) bool { return slices.Contains(c.Tools, tool) }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, newWorld(), os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, w *world, args []string, stdout, stderr io.Writer) error {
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
		// agentctl keeps this answer while the program stays the same, so
		// it does not depend on the config: without max_worktree_usd the
		// event hook only forgets destroyed worktrees.
		return enc.Encode(map[string]any{"hooks": []string{"watch", "event", "doctor"}, "events": []string{"done", "blocked", "destroyed"}})
	case "watch":
		return watch(ctx, w, cfg, stderr)
	case "event":
		return handleEvent(ctx, w, cfg, os.Stdin, stderr)
	case "check":
		return check(ctx, w, cfg, stdout, time.Now())
	case "resume":
		return resumeAll(ctx, w, stdout)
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

func doctor(ctx context.Context, w *world, cfg config) []doctorLine {
	tools := strings.Join(cfg.Tools, ", ")
	lines := []doctorLine{{OK: true, Text: fmt.Sprintf("pauses the loops at %v%% of a plan limit of %s", cfg.PauseAt, tools)}}
	if cfg.MaxWorktreeUSD > 0 {
		lines = append(lines, doctorLine{OK: true, Text: "a notification when a worktree costs more than " + usd(cfg.MaxWorktreeUSD)})
	}
	limits, err := w.limits(ctx)
	switch {
	case err != nil:
		lines = append(lines, doctorLine{Text: err.Error(), Fix: "make install (agentctl and its plugins from the same build)"})
	case len(windows(cfg, limits)) == 0:
		lines = append(lines, doctorLine{Text: "no plan limits seen for " + tools, Fix: "agentctl usage --install, then use the agent once; agentctl usage shows them"})
	default:
		lines = append(lines, doctorLine{OK: true, Text: fmt.Sprintf("%d plan limits to watch", len(windows(cfg, limits)))})
	}
	loops, err := w.loops(ctx)
	if err != nil {
		return append(lines, doctorLine{Text: err.Error()})
	}
	n := 0
	for _, l := range loops {
		if l.On && l.CanRun {
			n++
		}
	}
	lines = append(lines, doctorLine{OK: true, Text: fmt.Sprintf("%d loops on this machine", n)})
	if st, err := loadState(); err != nil {
		lines = append(lines, doctorLine{Text: err.Error()})
	} else if len(st.Paused) > 0 {
		lines = append(lines, doctorLine{OK: true, Text: "paused now: " + strings.Join(sortedKeys(st.Paused), ", ")})
	}
	return lines
}
