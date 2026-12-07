// Command agentctl-slack is the agentctl plugin for Slack. React with 👀 on
// a post and an agent starts on its thread; `agentctl <Slack link>` does the
// same by hand. It talks to agentctl as docs/plugins-plan.md says, and does
// not import agentctl.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const usage = `agentctl-slack: the agentctl plugin for Slack

  agentctl-slack setup       make the Slack app and store its token
  agentctl-slack doctor      check the token
  agentctl-slack resolve URL print a Slack thread as agentctl's context
  agentctl-slack watch       print work for each new reaction (the watch service runs it)
  agentctl-slack event       answer in Slack for an agentctl event on stdin (the watch service runs it)
  agentctl-slack describe    what this plugin can do

Turn it on in ~/.config/agentctl/config.toml:

  [plugins.slack]
  emoji = "eyes"                          # the reaction that starts an agent
  channels = { "team-checkout" = "myapp" } # channel name or ID → repo (an issue in the thread wins)
  reply = true                            # reply in the thread with the PR (posts as you)
  merged_emoji = "white_check_mark"       # react on the message when the PR is merged
`

// config is [plugins.slack], which agentctl gives as JSON.
type config struct {
	Emoji    string            `json:"emoji"`    // without colons; default eyes
	Channels map[string]string `json:"channels"` // channel name or ID → repo
	External bool              `json:"external"` // also Slack Connect channels
	Poll     int               `json:"poll"`     // seconds between checks; default 30
	Ship     bool              `json:"ship"`     // the agent opens a PR when done

	// Answers in Slack, as you. Off unless set.
	Reply       bool   `json:"reply"`        // reply in the thread with the PR
	MergedEmoji string `json:"merged_emoji"` // react on the message when the PR is merged
}

func loadConfig() (config, error) {
	var c config
	if s := os.Getenv("AGENTCTL_PLUGIN_CONFIG"); s != "" {
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return c, fmt.Errorf("the [plugins.slack] config: %w", err)
		}
	}
	c.Emoji = strings.Trim(c.Emoji, ":")
	c.MergedEmoji = strings.Trim(c.MergedEmoji, ":")
	if c.Emoji == "" {
		c.Emoji = "eyes"
	}
	if c.Poll <= 0 {
		c.Poll = 30
	}
	c.Poll = max(c.Poll, 10) // reactions.list allows about 20 calls a minute
	return c, nil
}

// repoFor is the repo for a channel, by ID or name, or "".
func (c config) repoFor(ch channel) string {
	for _, k := range []string{ch.ID, ch.Name, "#" + ch.Name} {
		if r := c.Channels[k]; r != "" && k != "" && k != "#" {
			return r
		}
	}
	return ""
}

// stateDir is where the plugin keeps what it has seen and the user names.
func stateDir() string {
	if d := os.Getenv("AGENTCTL_PLUGIN_STATE"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "agentctl", "plugins", "slack")
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	switch args[0] {
	case "describe":
		d := map[string]any{
			"hooks": []string{"watch", "resolve", "doctor"},
			"urls":  []string{`^https://[^/]+\.slack\.com/archives/`},
		}
		if evs := cfg.events(); len(evs) > 0 {
			d["hooks"] = []string{"watch", "resolve", "doctor", "event"}
			d["events"] = evs
		}
		return printJSON(d)
	case "event":
		c, err := newClient()
		if err != nil {
			return err
		}
		return handleEvent(c, cfg, os.Stdin)
	case "resolve":
		if len(args) != 2 {
			return fmt.Errorf("usage: agentctl-slack resolve <Slack link>")
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		r, err := resolve(c, cfg, args[1])
		if err != nil {
			return err
		}
		return printJSON(r)
	case "watch":
		c, err := newClient()
		if err != nil {
			return err
		}
		return watch(c, cfg, os.Stdout)
	case "doctor":
		return doctor(os.Stdout, cfg)
	case "setup":
		return setup()
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n\n%s", args[0], usage)
}

func printJSON(v any) error {
	return json.NewEncoder(os.Stdout).Encode(v)
}
