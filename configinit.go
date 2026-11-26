package main

import (
	"context"
	_ "embed"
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
	helper := helperHarness(a.cfg)
	if helper == "" {
		return errors.New("config init needs the claude or agy CLI")
	}
	who := helperDisplayName(helper)
	home := filepath.Join(configHome(), "config.toml")
	homeText, _ := os.ReadFile(home)
	dest := home
	if a.o.local {
		dest = filepath.Join(r.Primary, ".agentctl.toml")
	}
	if err := validTOML(string(homeText)); err != nil {
		return fmt.Errorf("%s is not valid TOML: %v\nFix it first: agentctl config edit", tilde(home), err)
	}
	existing := repoSection(string(homeText), r.Name)
	localPath := filepath.Join(r.Primary, ".agentctl.toml")
	localText, _ := os.ReadFile(localPath)
	if err := validTOML(string(localText)); err != nil {
		if !a.o.local {
			return fmt.Errorf("%s is not valid TOML: %v\nFix it, or replace it with: agentctl config init --local", tilde(localPath), err)
		}
		fmt.Printf("%s is not valid TOML (%v). The new config replaces it.\n\n", tilde(localPath), err)
	}
	if existing != "" && a.o.local {
		if done, err := a.copyToLocal(r, home, existing); done || err != nil {
			return err
		}
	}
	if len(localText) > 0 && !a.o.local {
		if done, err := a.copyToHome(r, home, string(homeText), existing, string(localText)); done || err != nil {
			return err
		}
	}
	promptHome, promptLocal := string(homeText), string(localText)
	// Ask before Claude spends minutes on it: improve what is there, or start over.
	if ((!a.o.local && existing != "") || (a.o.local && len(localText) > 0)) && !a.o.yes && interactive() {
		fmt.Printf("%s already has config for %s.\n", tilde(dest), r.Name)
		fmt.Print("Improve it (i), start over (s) or quit (q)? [I/s/q] ")
		var answer string
		_, _ = fmt.Scanln(&answer)
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "", "i", "improve":
		case "s":
			// Claude gets the other repos as examples but not this one.
			promptHome, promptLocal = removeSection(promptHome, r.Name), ""
		default:
			fmt.Println("Not changed.")
			return nil
		}
		fmt.Println()
	}
	if repoSection(promptHome, r.Name) != "" || promptLocal != "" {
		fmt.Printf("%s starts from the config this repo already has.\n", who)
	}

	prompt := initPrompt(r, promptHome, promptLocal)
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

	text := section
	if a.o.local {
		text = toLocal(section, r.Name)
	}
	fmt.Printf("\nDraft for %s:\n\n%s\n", tilde(dest), indent(text))
	switch {
	case !a.o.local && existing != "":
		fmt.Printf("\nThis replaces the current [repos.%s] in %s (old file kept as .bak).\n", r.Name, tilde(home))
	case a.o.local && len(localText) > 0:
		fmt.Printf("\nThis replaces the current %s (kept as .bak).\n", tilde(dest))
	}
	if a.o.local && existing != "" {
		fmt.Printf("[repos.%s] in %s stays and still applies; this file wins where both set a key.\n", r.Name, tilde(home))
	}
	if !a.o.yes {
		if !interactive() {
			fmt.Println("Not written (no terminal to ask in). Run again with --yes to write it.")
			return nil
		}
		if !confirm("Write it to " + tilde(dest) + "?") {
			fmt.Println("Not written.")
			return nil
		}
	}

	if a.o.local {
		if err := writeTOML(dest, text); err != nil {
			return err
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(home), 0o755); err != nil {
			return err
		}
		if err := writeTOML(home, replaceSection(string(homeText), r.Name, section)); err != nil {
			return err
		}
	}
	fmt.Printf("Wrote %s. Check the result with: agentctl config -r %s\n", tilde(dest), r.Name)
	return nil
}

// copyToLocal offers to copy the repo's section from the home config to
// <repo>/.agentctl.toml as it is, without asking Claude. The home config is
// not changed. It reports whether it is done; false means go on and ask
// Claude for a new draft.
func (a *app) copyToLocal(r *Repo, home, section string) (bool, error) {
	dest := filepath.Join(r.Primary, ".agentctl.toml")
	// path only means something in the home config, where agentctl finds repos.
	rest, _ := splitPath(section)
	text := toLocal(strings.TrimRight(rest, "\n")+"\n", r.Name)
	fmt.Printf("%s already has [repos.%s]. Copied to %s it becomes:\n\n%s\n\n", tilde(home), r.Name, tilde(dest), indent(text))
	if _, err := os.Stat(dest); err == nil {
		fmt.Printf("This replaces %s (kept as .bak).\n", tilde(dest))
	}
	if !a.o.yes {
		if !interactive() {
			fmt.Println("Not copied (no terminal to ask in). Run again with --yes to copy it.")
			return true, nil
		}
		if !confirm("Copy it? No asks Claude for a new draft instead.") {
			fmt.Println()
			return false, nil
		}
	}

	if err := writeTOML(dest, text); err != nil {
		return true, err
	}
	fmt.Printf("Copied to %s. [repos.%s] in %s is not changed; the local file wins where both set a key.\n", tilde(dest), r.Name, tilde(home))
	fmt.Printf("Check the result with: agentctl config -r %s\n", r.Name)
	return true, nil
}

// copyToHome offers to copy <repo>/.agentctl.toml to [repos.<name>] in the
// home config as it is, without asking Claude. The local file is not changed.
// It reports whether it is done; false means go on and ask Claude.
func (a *app) copyToHome(r *Repo, home, homeText, existing, localText string) (bool, error) {
	local := filepath.Join(r.Primary, ".agentctl.toml")
	section := fromLocal(localText, r.Name)
	if _, path := splitPath(existing); path != "" {
		header := "[repos." + r.Name + "]\n"
		section = strings.Replace(section, header, header+path+"\n", 1)
	}
	if err := checkSection(r, section); err != nil {
		fmt.Printf("%s can not be copied to the home config: %v\n\n", tilde(local), err)
		return false, nil
	}
	fmt.Printf("%s exists. Copied to %s it becomes:\n\n%s\n\n", tilde(local), tilde(home), indent(section))
	if existing != "" {
		fmt.Printf("This replaces the current [repos.%s] in %s (old file kept as .bak).\n", r.Name, tilde(home))
	}
	if !a.o.yes {
		if !interactive() {
			fmt.Println("Not copied (no terminal to ask in). Run again with --yes to copy it.")
			return true, nil
		}
		if !confirm("Copy it? No asks Claude for a new draft instead.") {
			fmt.Println()
			return false, nil
		}
	}

	if err := os.MkdirAll(filepath.Dir(home), 0o755); err != nil {
		return true, err
	}
	if err := writeTOML(home, replaceSection(homeText, r.Name, section)); err != nil {
		return true, err
	}
	fmt.Printf("Copied to %s. %s is not changed and still wins where both set a key; delete it if the home config should apply.\n", tilde(home), tilde(local))
	fmt.Printf("Check the result with: agentctl config -r %s\n", r.Name)
	return true, nil
}

// writeTOML writes a config file and keeps the old one as .bak. It only
// writes if the result parses, so a bug in the section editing can not leave
// a broken config behind.
func writeTOML(path, text string) error {
	if err := validTOML(text); err != nil {
		return fmt.Errorf("not written: the result for %s would not be valid TOML (%v). This is a bug in agentctl", tilde(path), err)
	}
	if old, err := os.ReadFile(path); err == nil && len(old) > 0 {
		if err := os.WriteFile(path+".bak", old, 0o644); err != nil {
			return err
		}
	}
	return os.WriteFile(path, []byte(text), 0o644)
}

func validTOML(text string) error {
	var v map[string]any
	_, err := toml.Decode(text, &v)
	return err
}

// confirm asks a question where Enter means yes.
func confirm(question string) bool {
	fmt.Print(question + " [Y/n] ")
	var answer string
	_, _ = fmt.Scanln(&answer)
	a := strings.ToLower(strings.TrimSpace(answer))
	return a == "" || a == "y" || a == "yes"
}

var pathLine = regexp.MustCompile(`(?m)^[ \t]*path[ \t]*=.*\n?`)

// splitPath takes the path key out of a [repos.<name>] section. It belongs in
// the home config: that is how agentctl finds repos outside repos_dirs.
func splitPath(section string) (rest, path string) {
	top := section
	if locs := headerLocs(section); len(locs) >= 2 {
		top = section[:locs[1][0]]
	}
	loc := pathLine.FindStringIndex(top)
	if loc == nil || inString(stringRanges(section), loc[0]) {
		return section, ""
	}
	return section[:loc[0]] + section[loc[1]:], strings.TrimSpace(section[loc[0]:loc[1]])
}

func initPrompt(r *Repo, homeText, localText string) string {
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
	var current []string
	if s := repoSection(homeText, r.Name); s != "" {
		current = append(current, "From the home config:\n\n"+s)
	}
	if s := strings.TrimSpace(localText); s != "" {
		current = append(current, "From .agentctl.toml in the repo (same keys without the [repos."+r.Name+"] prefix; it wins over the home config):\n\n"+s)
	}
	start := ""
	if len(current) > 0 {
		start = "\n\nThis repo already has config. Use it as the starting point: the user may have written or fixed parts of it by hand, so keep what is there and keep its comments, unless the repo shows it is wrong. Then fill in what is missing. Keep a path key if there is one.\n\n" + strings.Join(current, "\n\n")
	}
	return fmt.Sprintf(`You are setting up agentctl for the repo in the current directory (%[1]s, at %[2]s).

How agentctl works: every task gets its own git worktree at <repo>/.worktrees/<name> on its own branch, with a coding agent in it. Many worktrees run at the same time next to the primary checkout, so each gets a slot number N (1, 2, 3, ...) and its own ports: base + N * port_stride. The ports are written to the worktree's env_file and set in its shells. "prepare" runs before any shell opens in the new worktree (install dependencies, create a database copy: Postgres' CREATE DATABASE ... TEMPLATE fails when anything is connected to the source, like the dev server on main or TimescaleDB's workers, which connect to the template during the copy when timescaledb is in shared_preload_libraries; then use createdb and pg_dump | psql); "setup" runs in a shell tab while the agent starts; "teardown" runs on destroy (drop the database). "dev" starts the dev server; "web_port" names the port var the browser should use, which agentctl serves at http://{host} (like eng-12.%[1]s.local) through a local proxy that keeps the Host header. If the app builds absolute URLs or checks CSRF/allowed hosts from settings, use [env] or [files] so each worktree uses http://{host}.

agentctl already does these by itself, so do not add config or comments for them: it adds .worktrees/ (and files it writes) to .git/info/exclude; it only picks a slot whose ports are all free, so clashes with other running apps are handled; the primary checkout keeps its normal ports.

All config keys and placeholders are documented here:

%[3]s

Configs this user already has for other repos (follow their style where it fits):

%[4]s

Study this repo: how dependencies are installed, how the dev server is started, which ports it listens on and where they are set (env files, mise.toml/mise.*.toml, package.json, docker-compose files, Caddyfile, Procfile, mprocs.yaml, Makefile, justfile, bin/ scripts, README, AGENTS.md, CLAUDE.md), which settings a second copy needs to run next to the first, and which database it uses. Look for existing worktree scripts in the repo and match their scheme. Only use commands and files that exist. Shared services (one Postgres, Redis, RabbitMQ) stay shared: do not move their ports. Never copy secret values into the config.

Answer with only one TOML block for [repos.%[1]s] and its sub-tables ([repos.%[1]s.ports], [repos.%[1]s.env], [repos.%[1]s.files]). Put a short comment above each non-obvious choice saying why. Leave out keys where the default is right.%[5]s`,
		r.Name, r.Primary, exampleConfig, examples, start)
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
		b.WriteString(indent(s))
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

// headerLocs finds table headers like tableHeader.FindAllStringSubmatchIndex,
// but skips lines inside strings: a [files] entry often holds a whole file,
// and its "[env]" line is not a header.
func headerLocs(text string) [][]int {
	strs := stringRanges(text)
	var locs [][]int
	for _, loc := range tableHeader.FindAllStringSubmatchIndex(text, -1) {
		if !inString(strs, loc[0]+strings.Index(text[loc[0]:], "[")) {
			locs = append(locs, loc)
		}
	}
	return locs
}

// replaceHeaders is tableHeader.ReplaceAllStringFunc without the lines inside
// strings.
func replaceHeaders(text string, f func(h, key string) string) string {
	var b strings.Builder
	last := 0
	for _, loc := range headerLocs(text) {
		b.WriteString(text[last:loc[0]])
		b.WriteString(f(text[loc[0]:loc[1]], text[loc[2]:loc[3]]))
		last = loc[1]
	}
	return b.String() + text[last:]
}

// stringRanges finds where the TOML strings in text are, as [start, end).
func stringRanges(text string) [][2]int {
	var ranges [][2]int
	for i := 0; i < len(text); {
		switch c := text[i]; {
		case c == '#':
			j := strings.IndexByte(text[i:], '\n')
			if j < 0 {
				return ranges
			}
			i += j
		case strings.HasPrefix(text[i:], `"""`) || strings.HasPrefix(text[i:], `'''`):
			q, j := text[i:i+3], i+3
			for {
				k := strings.Index(text[j:], q)
				if k < 0 {
					j = len(text)
					break
				}
				if j += k; q == `"""` && escaped(text, j) {
					j++
					continue
				}
				// Up to two quotes right before the closing ones belong to the string.
				for n := 0; n < 2 && j+3 < len(text) && text[j+3] == q[0]; n++ {
					j++
				}
				j += 3
				break
			}
			ranges = append(ranges, [2]int{i, j})
			i = j
		case c == '"' || c == '\'':
			j := i + 1
			for j < len(text) && text[j] != c && text[j] != '\n' {
				if c == '"' && text[j] == '\\' {
					j++
				}
				j++
			}
			ranges = append(ranges, [2]int{i, j + 1})
			i = j + 1
		default:
			i++
		}
	}
	return ranges
}

// escaped reports whether text[i] comes after an odd number of backslashes.
func escaped(text string, i int) bool {
	n := 0
	for i-n > 0 && text[i-n-1] == '\\' {
		n++
	}
	return n%2 == 1
}

func inString(ranges [][2]int, i int) bool {
	for _, r := range ranges {
		if i >= r[0] && i < r[1] {
			return true
		}
	}
	return false
}

// sectionBounds finds [repos.<name>] and its sub-tables in config text,
// including the comment lines right above it.
func sectionBounds(text, name string) (start, end int, ok bool) {
	return tableBounds(text, "repos."+name)
}

// tableBounds finds the [prefix] table and its subtables in text.
func tableBounds(text, prefix string) (start, end int, ok bool) {
	prefix = strings.ReplaceAll(prefix, `"`, "") // [machines."10.0.0.1"] is machines.10.0.0.1
	locs := headerLocs(text)
	for i, loc := range locs {
		key := strings.ReplaceAll(text[loc[2]:loc[3]], `"`, "")
		if key != prefix {
			continue
		}
		// The match can take blank lines above the header along; start at its line.
		start, end = strings.LastIndex(text[:loc[0]+strings.Index(text[loc[0]:], "[")], "\n")+1, len(text)
		for _, next := range locs[i+1:] {
			k := strings.ReplaceAll(text[next[2]:next[3]], `"`, "")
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
	return replaceTable(text, "repos."+name, section)
}

// replaceTable puts section in place of the [prefix] table, or at the end.
func replaceTable(text, prefix, section string) string {
	section = strings.TrimRight(section, "\n")
	if s, e, ok := tableBounds(text, prefix); ok {
		return text[:s] + section + text[e:]
	}
	if strings.TrimSpace(text) == "" {
		return section + "\n"
	}
	return strings.TrimRight(text, "\n") + "\n\n" + section + "\n"
}

func removeSection(text, name string) string {
	return removeTable(text, "repos."+name)
}

// removeTable takes the [prefix] table and its subtables out of text.
func removeTable(text, prefix string) string {
	s, e, ok := tableBounds(text, prefix)
	if !ok {
		return text
	}
	before, after := strings.TrimRight(text[:s], "\n"), strings.TrimLeft(text[e:], "\n")
	switch {
	case before == "":
		return after
	case after == "":
		return before + "\n"
	}
	return before + "\n\n" + after
}

func sectionNames(text string) []string {
	var names []string
	seen := map[string]bool{}
	for _, loc := range headerLocs(text) {
		parts := strings.SplitN(strings.Trim(text[loc[2]:loc[3]], `"`), ".", 3)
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
	return replaceHeaders(section, func(h, key string) string {
		key = strings.Trim(key, `"`)
		switch {
		case key == prefix:
			return keepSpace(h, "# agentctl config for "+name)
		case strings.HasPrefix(key, prefix+"."):
			return keepSpace(h, "["+strings.TrimPrefix(key, prefix+".")+"]")
		}
		return h
	})
}

// fromLocal turns a stand-alone .agentctl.toml into a [repos.<name>] section.
func fromLocal(text, name string) string {
	prefix := "repos." + name
	text = strings.Replace(text, "# agentctl config for "+name+"\n", "", 1)
	text = replaceHeaders(text, func(h, key string) string {
		return strings.Replace(h, key, prefix+"."+key, 1)
	})
	return "[" + prefix + "]\n" + strings.TrimLeft(text, "\n")
}

// keepSpace swaps the header in a tableHeader match for repl, keeping the
// blank lines the match took along around it.
func keepSpace(h, repl string) string {
	start, end := strings.Index(h, "["), strings.LastIndex(h, "]")+1
	return h[:start] + repl + h[end:]
}

func indent(s string) string {
	return "  " + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n  ")
}
