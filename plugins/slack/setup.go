package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const keychainService = "hagos-slack"

// The names from before the rename (agentctl), read when the new ones have
// no token.
const (
	oldKeychainService = "agentctl-slack"
	oldTokenEnv        = "AGENTCTL_SLACK_TOKEN"
)

// loadToken finds your Slack user token: HAGOS_SLACK_TOKEN, else the
// keychain (macOS), else a file only you can read (Linux).
func loadToken() (string, error) {
	for _, k := range []string{"HAGOS_SLACK_TOKEN", oldTokenEnv} {
		if t := strings.TrimSpace(os.Getenv(k)); t != "" {
			return t, nil
		}
	}
	if runtime.GOOS == "darwin" {
		for _, service := range []string{keychainService, oldKeychainService} {
			out, err := exec.Command("security", "find-generic-password", "-s", service, "-a", os.Getenv("USER"), "-w").Output()
			if err == nil && strings.TrimSpace(string(out)) != "" {
				return strings.TrimSpace(string(out)), nil
			}
		}
	}
	if data, err := os.ReadFile(tokenFile()); err == nil && strings.TrimSpace(string(data)) != "" {
		return strings.TrimSpace(string(data)), nil
	}
	return "", errNoToken
}

func tokenFile() string { return filepath.Join(stateDir(), "token") }

func saveToken(token string) (where string, err error) {
	if runtime.GOOS == "darwin" {
		// Through security's stdin, so the token is not in the process list.
		cmd := exec.Command("security", "-i")
		cmd.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -U -s %s -a %s -w %s\n", keychainService, os.Getenv("USER"), token))
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("keychain: %v: %s", err, out)
		}
		return "the keychain (" + keychainService + ")", nil
	}
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return "", err
	}
	return tokenFile(), os.WriteFile(tokenFile(), []byte(token+"\n"), 0o600)
}

func manifest() string {
	m := map[string]any{
		"display_information": map[string]any{
			"name":        "Hagos",
			"description": "Starts a coding agent on a thread when you react with 👀",
		},
		"oauth_config": map[string]any{"scopes": map[string]any{"user": append(slices.Clone(scopes), writeScopes...)}},
		"settings": map[string]any{
			"org_deploy_enabled":     false,
			"socket_mode_enabled":    false,
			"token_rotation_enabled": false,
		},
	}
	data, _ := json.MarshalIndent(m, "", "  ")
	return string(data)
}

// setup walks you through making the Slack app, and stores its token.
func setup() error {
	fmt.Printf(`Make a Slack app for Hagos (once):

1. Open https://api.slack.com/apps?new_app=1, pick "From a manifest" and
   your workspace, and paste this:

%s

2. Create, then "Install to <workspace>" and Allow. An admin may have to
   approve it first.
3. Copy the "User OAuth Token" (xoxp-...) from "OAuth & Permissions".

`, manifest())
	fmt.Print("Paste the token here (it does not show): ")
	token, err := readSecret()
	fmt.Println()
	if err != nil {
		return err
	}
	if !strings.HasPrefix(token, "xoxp-") {
		return fmt.Errorf("that is not a user token (xoxp-...); the bot token (xoxb-) cannot see your reactions")
	}
	c := &client{token: token, base: "https://slack.com/api/", http: &http.Client{Timeout: 30 * time.Second}}
	_, team, granted, err := c.me()
	if err != nil {
		return err
	}
	if missing := missingScopes(granted, scopes); len(missing) > 0 {
		return fmt.Errorf("the token lacks %s: add them under User Token Scopes, install the app again, and run setup again", strings.Join(missing, ", "))
	}
	where, err := saveToken(token)
	if err != nil {
		return err
	}
	fmt.Printf("The token works for %s. It is in %s.\n\n", team, where)
	fmt.Print(`Turn the plugin on in ~/.config/hagos/config.toml (hagos config edit):

  [plugins.slack]
  channels = { "team-checkout" = "myapp" }   # channel → repo, before [repo_routes] and default_repo

The watch service picks it up within a minute. React with :eyes: on a
post, and an agent starts on its thread.
`)
	return nil
}

// readSecret reads a line from the terminal without showing it.
func readSecret() (string, error) {
	stty := func(arg string) error {
		cmd := exec.Command("stty", arg)
		cmd.Stdin = os.Stdin
		return cmd.Run()
	}
	if stty("-echo") == nil {
		defer func() { _ = stty("echo") }()
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func missingScopes(granted, need []string) []string {
	var missing []string
	for _, s := range need {
		if !slices.Contains(granted, s) {
			missing = append(missing, s)
		}
	}
	return missing
}

// doctorLine is one check for hagos doctor.
type doctorLine struct {
	OK   bool   `json:"ok"`
	Text string `json:"text"`
	Fix  string `json:"fix,omitempty"`
}

func doctor(w io.Writer, cfg config) error {
	enc := json.NewEncoder(w)
	c, err := newClient()
	if err != nil {
		return enc.Encode(doctorLine{Text: "no Slack token", Fix: "hagos plugin slack setup"})
	}
	return doctorWith(c, enc, cfg)
}

func doctorWith(c *client, enc *json.Encoder, cfg config) error {
	user, team, granted, err := c.me()
	if err != nil {
		return enc.Encode(doctorLine{Text: "the Slack token does not work: " + err.Error(), Fix: "hagos plugin slack setup"})
	}
	if err := enc.Encode(doctorLine{OK: true, Text: fmt.Sprintf("Slack token works (%s in %s)", c.userName(user), team)}); err != nil {
		return err
	}
	if missing := missingScopes(granted, cfg.needScopes()); len(missing) > 0 {
		return enc.Encode(doctorLine{Text: "the Slack app lacks " + strings.Join(missing, ", "),
			Fix: "add them under User Token Scopes on api.slack.com/apps, install it again, then hagos plugin slack setup"})
	}
	return nil
}
