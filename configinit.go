package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

//go:embed examples/config.toml
var exampleConfig string

// configInit asks Claude to study a repo and draft its agentctl config, checks
// the draft, shows it and (after a yes) writes it: as [repos.<name>] in the
// home config, or with --local as <repo>/.agentctl.toml.
func (a *app) configInit() error {
	r := a.r
	if a.o.repo != "" || r == nil {
		var err error
		if r, err = pickRepo(a.cfg, a.o.repo, Task{}); err != nil {
			return err
		}
	}
	if _, err := exec.LookPath("claude"); err != nil {
		return errors.New("config init needs the claude CLI")
	}
	home := filepath.Join(configHome(), "config.toml")
	homeText, _ := os.ReadFile(home)
	dest := home
	if a.o.local {
		dest = filepath.Join(r.Primary, ".agentctl.toml")
	}
	if existing := repoSection(string(homeText), r.Name); existing != "" && !a.o.local {
		fmt.Printf("%s already has [repos.%s]; the new draft replaces it if you say yes.\n\n", tilde(home), r.Name)
	}

	prompt := initPrompt(r, string(homeText))
	fmt.Printf("Asking Claude to study %s. This takes a minute or two...\n", r.Name)
	var section string
	var lastErr error
	for attempt := 1; attempt <= 2; attempt++ {
		out, err := askClaude(r.Primary, prompt)
		if err != nil {
			return err
		}
		section = extractTOML(out)
		if lastErr = checkSection(r, section); lastErr == nil {
			break
		}
		fmt.Printf("The draft had a problem (%v); asking for a fix...\n", lastErr)
		prompt += "\n\nYour previous answer was:\n\n" + section + "\n\nIt has this problem: " + lastErr.Error() + "\nAnswer again with the corrected TOML only."
	}
	if lastErr != nil {
		return fmt.Errorf("could not get a valid config: %w\n\n%s", lastErr, section)
	}

	text := section
	if a.o.local {
		text = toLocal(section, r.Name)
	}
	fmt.Printf("\nDraft for %s:\n\n%s\n", tilde(dest), indent(text))
	if !a.o.yes {
		if !interactive() {
			fmt.Println("Not written (no terminal to ask in). Run again with --yes to write it.")
			return nil
		}
		fmt.Printf("Write it to %s? [Y/n] ", tilde(dest))
		var answer string
		_, _ = fmt.Scanln(&answer)
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "" && a != "y" && a != "yes" {
			fmt.Println("Not written.")
			return nil
		}
	}

	if a.o.local {
		if _, err := os.Stat(dest); err == nil {
			_ = os.Rename(dest, dest+".bak")
		}
		if err := os.WriteFile(dest, []byte(text), 0o644); err != nil {
			return err
		}
	} else {
		if len(homeText) > 0 {
			_ = os.WriteFile(home+".bak", homeText, 0o644)
		}
		if err := os.MkdirAll(filepath.Dir(home), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(home, []byte(replaceSection(string(homeText), r.Name, section)), 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("Wrote %s. Check the result with: agentctl config -r %s\n", tilde(dest), r.Name)
	return nil
}

func initPrompt(r *Repo, homeText string) string {
	var others []string
	for _, name := range sectionNames(homeText) {
		if name != r.Name {
			others = append(others, repoSection(homeText, name))
		}
	}
	examples := "(none yet)"
	if len(others) > 0 {
		examples = strings.Join(others, "\n\n")
	}
	return fmt.Sprintf(`You are setting up agentctl for the repo in the current directory (%[1]s, at %[2]s).

How agentctl works: every task gets its own git worktree at <repo>/.worktrees/<name> on its own branch, with a coding agent in it. Many worktrees run at the same time next to the primary checkout, so each gets a slot number N (1, 2, 3, ...) and its own ports: base + N * port_stride. The ports are written to the worktree's env_file and set in its shells. "prepare" runs before any shell opens in the new worktree (install dependencies, create a database copy); "setup" runs in a shell tab while the agent starts; "teardown" runs on destroy (drop the database). "dev" starts the dev server; "web_port" names the port var the browser should use, which agentctl serves at http://{host} (like eng-12.%[1]s.local) through a local proxy that keeps the Host header. If the app builds absolute URLs or checks CSRF/allowed hosts from settings, use [env] or [files] so each worktree uses http://{host}.

agentctl already does these by itself, so do not add config or comments for them: it adds .worktrees/ (and files it writes) to .git/info/exclude; it only picks a slot whose ports are all free, so clashes with other running apps are handled; the primary checkout keeps its normal ports.

All config keys and placeholders are documented here:

%[3]s

Configs this user already has for other repos (follow their style where it fits):

%[4]s

Study this repo: how dependencies are installed, how the dev server is started, which ports it listens on and where they are set (env files, mise.toml/mise.*.toml, package.json, docker-compose files, Caddyfile, Procfile, mprocs.yaml, Makefile, justfile, bin/ scripts, README, AGENTS.md, CLAUDE.md), which settings a second copy needs to run next to the first, and which database it uses. Look for existing worktree scripts in the repo and match their scheme. Only use commands and files that exist. Shared services (one Postgres, Redis, RabbitMQ) stay shared: do not move their ports. Never copy secret values into the config.

Answer with only one TOML block for [repos.%[1]s] and its sub-tables ([repos.%[1]s.ports], [repos.%[1]s.env], [repos.%[1]s.files]). Put a short comment above each non-obvious choice saying why. Leave out keys where the default is right.`,
		r.Name, r.Primary, exampleConfig, examples)
}

// askClaude runs Claude read-only in the repo and returns its answer.
func askClaude(dir, prompt string) (string, error) {
	cmd := exec.Command("claude", "-p", prompt,
		"--output-format", "json",
		"--permission-mode", "default",
		"--allowedTools", "Read", "Glob", "Grep", "Bash(ls:*)", "Bash(git ls-files:*)", "Bash(git log:*)",
		"--disallowedTools", "Edit", "Write", "NotebookEdit")
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(15 * time.Second):
				fmt.Print(".")
			}
		}
	}()
	out, err := cmd.Output()
	close(done)
	fmt.Println()
	return claudeResult(dir, out, err)
}

// claudeResult reads the JSON answer from claude -p. Claude prints why it
// failed on stdout, not stderr, so that is where the error message comes from.
func claudeResult(dir string, out []byte, runErr error) (string, error) {
	var res struct {
		IsError        bool   `json:"is_error"`
		Subtype        string `json:"subtype"`
		Result         string `json:"result"`
		TerminalReason string `json:"terminal_reason"`
		APIStatus      int    `json:"api_error_status"`
		Denials        []struct {
			ToolName string `json:"tool_name"`
		} `json:"permission_denials"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		if runErr == nil {
			return "", fmt.Errorf("claude: could not read its answer: %v", err)
		}
		msg := fmt.Sprintf("claude failed (%v)", runErr)
		if s := strings.TrimSpace(string(out)); s != "" {
			msg += ":\n\n" + indent(s)
		}
		return "", errors.New(msg)
	}
	if runErr == nil && !res.IsError && res.Subtype == "success" {
		return res.Result, nil
	}

	var b strings.Builder
	b.WriteString("claude failed")
	if runErr != nil {
		fmt.Fprintf(&b, " (%v)", runErr)
	}
	b.WriteString(":\n\n")
	if s := strings.TrimSpace(res.Result); s != "" {
		b.WriteString(indent(s) + "\n")
	} else {
		b.WriteString("  (no message)\n")
	}
	var details []string
	if res.Subtype != "" && res.Subtype != "success" {
		details = append(details, "type: "+res.Subtype)
	}
	if res.TerminalReason != "" && res.TerminalReason != "completed" {
		details = append(details, "reason: "+res.TerminalReason)
	}
	if res.APIStatus != 0 {
		details = append(details, fmt.Sprintf("API status: %d", res.APIStatus))
	}
	if len(details) > 0 {
		b.WriteString("\n  " + strings.Join(details, ", ") + "\n")
	}
	if len(res.Denials) > 0 {
		seen := map[string]bool{}
		var tools []string
		for _, d := range res.Denials {
			if !seen[d.ToolName] {
				seen[d.ToolName] = true
				tools = append(tools, d.ToolName)
			}
		}
		fmt.Fprintf(&b, "  Denied tools: %s\n", strings.Join(tools, ", "))
	}
	fmt.Fprintf(&b, "\nTo check that Claude works here, run: cd %s && claude -p hi", tilde(dir))
	return "", errors.New(b.String())
}

var tomlFence = regexp.MustCompile("(?s)```(?:toml)?\\s*\\n(.*?)```")

// extractTOML takes the TOML block out of an answer.
func extractTOML(out string) string {
	if m := tomlFence.FindAllStringSubmatch(out, -1); len(m) > 0 {
		return strings.TrimSpace(m[len(m)-1][1]) + "\n"
	}
	return strings.TrimSpace(out) + "\n"
}

// checkSection makes sure the draft parses, only has [repos.<name>] and only
// uses known keys, by loading it the way agentctl will.
func checkSection(r *Repo, section string) error {
	var raw map[string]any
	if _, err := toml.Decode(section, &raw); err != nil {
		return fmt.Errorf("not valid TOML: %v", err)
	}
	repos, ok := raw["repos"].(map[string]any)
	if len(raw) != 1 || !ok || len(repos) != 1 || repos[r.Name] == nil {
		return fmt.Errorf("it must contain only [repos.%s] and its sub-tables", r.Name)
	}
	dir, err := os.MkdirTemp("", "agentctl-init")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := os.MkdirAll(filepath.Join(dir, "agentctl"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "agentctl", "config.toml"), []byte(section), 0o644); err != nil {
		return err
	}
	old, had := os.LookupEnv("XDG_CONFIG_HOME")
	os.Setenv("XDG_CONFIG_HOME", dir)
	defer func() {
		if had {
			os.Setenv("XDG_CONFIG_HOME", old)
		} else {
			os.Unsetenv("XDG_CONFIG_HOME")
		}
	}()
	_, err = loadConfig(&Repo{Primary: dir, Name: r.Name})
	return err
}

var tableHeader = regexp.MustCompile(`(?m)^\s*\[\[?\s*([^\]]+?)\s*\]\]?\s*$`)

// sectionBounds finds [repos.<name>] and its sub-tables in config text,
// including the comment lines right above it.
func sectionBounds(text, name string) (start, end int, ok bool) {
	prefix := "repos." + name
	locs := tableHeader.FindAllStringSubmatchIndex(text, -1)
	for i, loc := range locs {
		key := strings.Trim(text[loc[2]:loc[3]], `"`)
		if key != prefix {
			continue
		}
		start, end = loc[0], len(text)
		for _, next := range locs[i+1:] {
			k := text[next[2]:next[3]]
			if k != prefix && !strings.HasPrefix(k, prefix+".") {
				end = next[0]
				break
			}
		}
		// Take comment lines directly above the header along.
		for start > 0 {
			prev := strings.LastIndex(text[:start-1], "\n") + 1
			if !strings.HasPrefix(strings.TrimSpace(text[prev:start]), "#") {
				break
			}
			start = prev
		}
		// Comments at the end belong to whatever table comes next.
		body := strings.TrimRight(text[start:end], "\n ")
		for {
			last := strings.LastIndex(body, "\n")
			if last < 0 || !strings.HasPrefix(strings.TrimSpace(body[last+1:]), "#") {
				break
			}
			body = strings.TrimRight(body[:last], "\n ")
		}
		return start, start + len(body), true
	}
	return 0, 0, false
}

func repoSection(text, name string) string {
	if s, e, ok := sectionBounds(text, name); ok {
		return text[s:e]
	}
	return ""
}

func replaceSection(text, name, section string) string {
	section = strings.TrimRight(section, "\n")
	if s, e, ok := sectionBounds(text, name); ok {
		return text[:s] + section + text[e:]
	}
	if strings.TrimSpace(text) == "" {
		return section + "\n"
	}
	return strings.TrimRight(text, "\n") + "\n\n" + section + "\n"
}

func sectionNames(text string) []string {
	var names []string
	seen := map[string]bool{}
	for _, m := range tableHeader.FindAllStringSubmatch(text, -1) {
		parts := strings.SplitN(strings.Trim(m[1], `"`), ".", 3)
		if len(parts) >= 2 && parts[0] == "repos" && !seen[parts[1]] {
			seen[parts[1]] = true
			names = append(names, parts[1])
		}
	}
	return names
}

// toLocal turns a [repos.<name>] section into a stand-alone .agentctl.toml.
func toLocal(section, name string) string {
	prefix := "repos." + name
	return tableHeader.ReplaceAllStringFunc(section, func(h string) string {
		m := tableHeader.FindStringSubmatch(h)
		key := strings.Trim(m[1], `"`)
		switch {
		case key == prefix:
			return "# agentctl config for " + name
		case strings.HasPrefix(key, prefix+"."):
			return "[" + strings.TrimPrefix(key, prefix+".") + "]"
		}
		return h
	})
}

func indent(s string) string {
	return "  " + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n  ")
}
