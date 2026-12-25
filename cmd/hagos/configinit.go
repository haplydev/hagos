package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/haplydev/hagos"
	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// configInit asks Claude to study a repo and draft its hagos config, checks
// the draft, shows it and (after a yes) writes it: as [repos.<name>] in the
// home config (or as the repo's file in ~/.config/hagos/repos), or with
// --local as <repo>/hagos.toml (or the .hagos.toml the repo has).
func (a *app) configInit() error {
	r := a.r
	if a.o.repo != "" || r == nil {
		var err error
		if r, err = pickRepo(a.cfg, a.o.repo, Task{}); err != nil {
			return err
		}
	}
	helper := helperHarness(a.cfg)
	if helper == "" {
		return errors.New("config init needs the claude or agy CLI")
	}
	who := helperDisplayName(helper)
	// home is where this repo's home config is: config.toml or its own file.
	home, own := config.HomeRepoFile(r.Name)
	for _, f := range []string{filepath.Join(config.ConfigHome(), "config.toml"), home} {
		data, _ := os.ReadFile(f)
		if err := config.ValidTOML(string(data)); err != nil {
			fix := "hagos config edit"
			if f == home && own {
				fix = "open it in your editor"
			}
			return fmt.Errorf("%s is not valid TOML: %v\nFix it first: %s", config.Tilde(f), err, fix)
		}
	}
	homeText, err := config.HomeText() // every repo's home config, for examples
	if err != nil {
		return err
	}
	dest := home
	if a.o.local {
		dest = config.RepoConfigPath(r.Primary)
	}
	existing := config.HomeRepoText(r.Name)
	localPath := config.RepoConfigPath(r.Primary)
	localText, _ := os.ReadFile(localPath)
	if err := config.ValidTOML(string(localText)); err != nil {
		if !a.o.local {
			return fmt.Errorf("%s is not valid TOML: %v\nFix it, or replace it with: hagos config init --local", config.Tilde(localPath), err)
		}
		fmt.Printf("%s is not valid TOML (%v). The new config replaces it.\n\n", config.Tilde(localPath), err)
	}
	if existing != "" && a.o.local {
		if done, err := a.copyToLocal(r, home, existing); done || err != nil {
			return err
		}
	}
	if len(localText) > 0 && !a.o.local {
		if done, err := a.copyToHome(r, existing, string(localText)); done || err != nil {
			return err
		}
	}
	promptHome, promptLocal := homeText, string(localText)
	// Ask before Claude spends minutes on it: improve what is there, or start over.
	if ((!a.o.local && existing != "") || (a.o.local && len(localText) > 0)) && !a.o.yes && interactive() {
		fmt.Printf("%s already has config for %s.\n", config.Tilde(dest), r.Name)
		fmt.Print("Improve it (i), start over (s) or quit (q)? [I/s/q] ")
		var answer string
		_, _ = fmt.Scanln(&answer)
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "", "i", "improve":
		case "s":
			// Claude gets the other repos as examples but not this one.
			promptHome, promptLocal = config.RemoveSection(promptHome, r.Name), ""
		default:
			fmt.Println("Not changed.")
			return nil
		}
		fmt.Println()
	}
	if config.RepoSection(promptHome, r.Name) != "" || promptLocal != "" {
		fmt.Printf("%s starts from the config this repo already has.\n", who)
	}

	prompt := initPrompt(r, filepath.Base(localPath), promptHome, promptLocal)
	fmt.Printf("Asking %s to study %s. This takes a minute or two...\n", who, r.Name)
	var section string
	var lastErr error
	for attempt := 1; attempt <= 2; attempt++ {
		out, err := askHelper(context.Background(), helper, r.Primary, prompt, os.Stdout)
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

	if a.o.local {
		section = withoutMergeRule(section)
	}

	text := section
	if a.o.local || own {
		text = config.ToLocal(section, r.Name)
	}
	fmt.Printf("\nDraft for %s:\n\n%s\n", config.Tilde(dest), config.Indent(text))
	switch {
	case !a.o.local && existing != "":
		fmt.Printf("\nThis replaces the current config for %s in %s (old file kept as .bak).\n", r.Name, config.Tilde(home))
	case a.o.local && len(localText) > 0:
		fmt.Printf("\nThis replaces the current %s (kept as .bak).\n", config.Tilde(dest))
	}
	if a.o.local && existing != "" {
		fmt.Printf("The config for %s in %s stays and still applies; this file wins where both set a key.\n", r.Name, config.Tilde(home))
	}
	if !a.o.yes {
		if !interactive() {
			fmt.Println("Not written (no terminal to ask in). Run again with --yes to write it.")
			return nil
		}
		if !config.Confirm("Write it to " + config.Tilde(dest) + "?") {
			fmt.Println("Not written.")
			return nil
		}
	}

	if a.o.local {
		if err := config.WriteTOML(dest, text); err != nil {
			return err
		}
	} else if _, err := config.WriteHomeRepo(r.Name, existing, section); err != nil {
		return err
	}
	fmt.Printf("Wrote %s. Check the result with: hagos config -r %s\n", config.Tilde(dest), r.Name)
	return nil
}

// copyToLocal offers to copy the repo's section from the home config to
// <repo>/hagos.toml as it is, without asking Claude. The home config is
// not changed. It reports whether it is done; false means go on and ask
// Claude for a new draft.
func (a *app) copyToLocal(r *git.Repo, home, section string) (bool, error) {
	dest := config.RepoConfigPath(r.Primary)
	// path only means something in the home config, where Hagos finds repos.
	rest, _ := splitPath(section)
	rest = withoutMergeRule(rest)
	text := config.ToLocal(strings.TrimRight(rest, "\n")+"\n", r.Name)
	fmt.Printf("%s already has config for %s. Copied to %s it becomes:\n\n%s\n\n", config.Tilde(home), r.Name, config.Tilde(dest), config.Indent(text))
	if _, err := os.Stat(dest); err == nil {
		fmt.Printf("This replaces %s (kept as .bak).\n", config.Tilde(dest))
	}
	if !a.o.yes {
		if !interactive() {
			fmt.Println("Not copied (no terminal to ask in). Run again with --yes to copy it.")
			return true, nil
		}
		if !config.Confirm("Copy it? No asks Claude for a new draft instead.") {
			fmt.Println()
			return false, nil
		}
	}

	if err := config.WriteTOML(dest, text); err != nil {
		return true, err
	}
	fmt.Printf("Copied to %s. The config for %s in %s is not changed; the local file wins where both set a key.\n", config.Tilde(dest), r.Name, config.Tilde(home))
	fmt.Printf("Check the result with: hagos config -r %s\n", r.Name)
	return true, nil
}

// copyToHome offers to copy <repo>/hagos.toml (or .hagos.toml) to [repos.<name>] in the
// home config as it is, without asking Claude. The local file is not changed.
// It reports whether it is done; false means go on and ask Claude.
func (a *app) copyToHome(r *git.Repo, existing, localText string) (bool, error) {
	home, own := config.HomeRepoFile(r.Name)
	local := config.RepoConfigPath(r.Primary)
	section := config.FromLocal(localText, r.Name)
	header := "[repos." + config.TOMLKey(r.Name) + "]\n"
	if _, rule := splitMergeRule(existing); rule != "" {
		section = strings.Replace(section, header, header+rule+"\n", 1)
	}
	if _, path := splitPath(existing); path != "" {
		section = strings.Replace(section, header, header+path+"\n", 1)
	}
	if err := checkSection(r, section); err != nil {
		fmt.Printf("%s can not be copied to the home config: %v\n\n", config.Tilde(local), err)
		return false, nil
	}
	shown := section
	if own {
		shown = config.ToLocal(section, r.Name)
	}
	fmt.Printf("%s exists. Copied to %s it becomes:\n\n%s\n\n", config.Tilde(local), config.Tilde(home), config.Indent(shown))
	if existing != "" {
		fmt.Printf("This replaces the current config for %s in %s (old file kept as .bak).\n", r.Name, config.Tilde(home))
	}
	if !a.o.yes {
		if !interactive() {
			fmt.Println("Not copied (no terminal to ask in). Run again with --yes to copy it.")
			return true, nil
		}
		if !config.Confirm("Copy it? No asks Claude for a new draft instead.") {
			fmt.Println()
			return false, nil
		}
	}

	if _, err := config.WriteHomeRepo(r.Name, existing, section); err != nil {
		return true, err
	}
	fmt.Printf("Copied to %s. %s is not changed and still wins where both set a key; delete it if the home config should apply.\n", config.Tilde(home), config.Tilde(local))
	fmt.Printf("Check the result with: hagos config -r %s\n", r.Name)
	return true, nil
}

var pathLine = regexp.MustCompile(`(?m)^[ \t]*path[ \t]*=.*\n?`)

// splitPath takes the path key out of a [repos.<name>] section. It belongs in
// the home config: that is how Hagos finds repos outside repos_dirs.
func splitPath(section string) (rest, path string) {
	top := section
	if locs := config.HeaderLocs(section); len(locs) >= 2 {
		top = section[:locs[1][0]]
	}
	loc := pathLine.FindStringIndex(top)
	if loc == nil || config.InString(config.StringRanges(section), loc[0]) {
		return section, ""
	}
	return section[:loc[0]] + section[loc[1]:], strings.TrimSpace(section[loc[0]:loc[1]])
}

// splitMergeRule takes merge_checks and merge_command out of a [repos.<name>]
// section. They too belong in the home config: an agent can write the repo's
// own file, and must not choose what its PR has to pass.
func splitMergeRule(section string) (rest, rule string) {
	parts := config.Statements(section)
	var keep, take []string
	inTable := false
	for i, part := range parts {
		if strings.HasPrefix(strings.TrimSpace(part), "[") {
			if inTable { // a sub-table: no keys of the repo from here
				keep = append(keep, parts[i:]...)
				break
			}
			inTable = true
		}
		key, _, _ := strings.Cut(part, "=")
		if key = strings.TrimSpace(key); key == "merge_checks" || key == "merge_command" {
			take = append(take, part)
		} else {
			keep = append(keep, part)
		}
	}
	return strings.Join(keep, "\n"), strings.Join(take, "\n")
}

// withoutMergeRule is section for the repo's own file, and says what it left
// out.
func withoutMergeRule(section string) string {
	rest, rule := splitMergeRule(section)
	if rule != "" {
		fmt.Println("merge_checks and merge_command stay in the home config: an agent can write the repo's own file.")
	}
	return rest
}

// localName is the name of the repo's own config file, like hagos.toml.
func initPrompt(r *git.Repo, localName, homeText, localText string) string {
	var others []string
	for _, name := range config.SectionNames(homeText) {
		if name != r.Name {
			others = append(others, config.RepoSection(homeText, name))
		}
	}
	examples := "(none yet)"
	if len(others) > 0 {
		examples = strings.Join(others, "\n\n")
	}
	var current []string
	if s := config.RepoSection(homeText, r.Name); s != "" {
		current = append(current, "From the home config:\n\n"+s)
	}
	if s := strings.TrimSpace(localText); s != "" {
		current = append(current, "From "+localName+" in the repo (same keys without the [repos."+r.Name+"] prefix; it wins over the home config):\n\n"+s)
	}
	start := ""
	if len(current) > 0 {
		start = "\n\nThis repo already has config. Use it as the starting point: the user may have written or fixed parts of it by hand, so keep what is there and keep its comments, unless the repo shows it is wrong. Then fill in what is missing. Keep a path key if there is one.\n\n" + strings.Join(current, "\n\n")
	}
	return fmt.Sprintf(`You are setting up Hagos for the repo in the current directory (%[1]s, at %[2]s).

How Hagos works: every task gets its own git worktree at <repo>/.worktrees/<name> on its own branch, with a coding agent in it. Many worktrees run at the same time next to the primary checkout, so each gets a slot number N (1, 2, 3, ...) and its own ports: base + N * port_stride. The ports are written to the worktree's env_file and set in its shells. "prepare" runs before any shell opens in the new worktree (install dependencies, create a database copy: Postgres' CREATE DATABASE ... TEMPLATE fails when anything is connected to the source, like the dev server on main or TimescaleDB's workers, which connect to the template during the copy when timescaledb is in shared_preload_libraries; then use createdb, pg_dump -f to a file, psql -v ON_ERROR_STOP=1 -f that file, and rm -f the file (it is a full copy of the database), joined with &&: prepare runs with sh -c and no pipefail, so in pg_dump | psql a failed pg_dump still passes); "setup" runs in a shell tab while the agent starts; "teardown" runs on destroy (drop the database). "dev" starts the dev server; "web_port" names the port var the browser should use, which Hagos serves at http://{host} (like eng-12.%[1]s.local) through a local proxy that keeps the Host header. If the app builds absolute URLs or checks CSRF/allowed hosts from settings, use [env] or [files] so each worktree uses http://{host}.

hagos already does these by itself, so do not add config or comments for them: it adds .worktrees/ (and files it writes) to .git/info/exclude; it only picks a slot whose ports are all free, so clashes with other running apps are handled; the primary checkout keeps its normal ports.

All config keys and placeholders are documented here:

%[3]s

Configs this user already has for other repos (follow their style where it fits):

%[4]s

Study this repo: how dependencies are installed, how the dev server is started, which ports it listens on and where they are set (env files, mise.toml/mise.*.toml, package.json, docker-compose files, Caddyfile, Procfile, mprocs.yaml, Makefile, justfile, bin/ scripts, README, AGENTS.md, CLAUDE.md), which settings a second copy needs to run next to the first, and which database it uses. Look for existing worktree scripts in the repo and match their scheme. Only use commands and files that exist. Shared services (one Postgres, Redis, RabbitMQ) stay shared: do not move their ports. Never copy secret values into the config.

Answer with only one TOML block for [repos.%[1]s] and its sub-tables ([repos.%[1]s.ports], [repos.%[1]s.env], [repos.%[1]s.files]). Put a short comment above each non-obvious choice saying why. Leave out keys where the default is right.%[5]s`,
		r.Name, r.Primary, hagos.ExampleConfig, examples, start)
}

// askClaude runs Claude read-only in the repo and returns its answer. It
// writes a dot to dots every 15 seconds, so you see it is still busy.
func askClaude(ctx context.Context, dir, prompt string, dots io.Writer) (string, error) {
	cmd := exec.CommandContext(ctx, "claude", "-p", prompt,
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
				fmt.Fprint(dots, ".")
			}
		}
	}()
	out, err := cmd.Output()
	close(done)
	fmt.Fprintln(dots)
	if ctx.Err() == context.DeadlineExceeded {
		return "", errors.New("claude did not answer in time")
	}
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
			msg += ":\n\n" + config.Indent(s)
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
		b.WriteString(config.Indent(s))
		b.WriteString("\n")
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
		fmt.Fprintf(&b, "\n  %s\n", strings.Join(details, ", "))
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
	fmt.Fprintf(&b, "\nTo check that Claude works here, run: cd %s && claude -p hi", config.Tilde(dir))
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
// uses known keys, by loading it the way Hagos will.
func checkSection(r *git.Repo, section string) error {
	var raw map[string]any
	if _, err := toml.Decode(section, &raw); err != nil {
		return fmt.Errorf("not valid TOML: %v", err)
	}
	repos, ok := raw["repos"].(map[string]any)
	if len(raw) != 1 || !ok || len(repos) != 1 || repos[r.Name] == nil {
		return fmt.Errorf("it must contain only [repos.%s] and its sub-tables", r.Name)
	}
	dir, err := os.MkdirTemp("", "hagos-init")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := os.MkdirAll(filepath.Join(dir, "hagos"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "hagos", "config.toml"), []byte(section), 0o644); err != nil {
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
	_, err = config.Load(&git.Repo{Primary: dir, Name: r.Name})
	return err
}
