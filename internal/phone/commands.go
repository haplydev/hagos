package phone

import (
	"bufio"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/harness"
)

// Command is a slash command an agent takes, for the app's / sheet. Name
// has no slash.
type Command struct {
	Name  string `json:"name"`
	About string `json:"about,omitempty"`
}

// The app lists the agent's slash commands, so you do not have to remember
// or type them. They are read from disk each time the sheet opens: the
// agent's harness reads them from the same places.
func (rm *Server) handleCommands(w http.ResponseWriter, r *http.Request) {
	ag, ok := rm.agentFor(r.PathValue("pane"))
	if !ok {
		http.Error(w, "that agent is gone", http.StatusNotFound)
		return
	}
	home, _ := os.UserHomeDir()
	cmds := Commands(ag.Kind, ag.Cwd, home)
	if cmds == nil {
		cmds = []Command{}
	}
	writeJSON(w, map[string]any{"commands": cmds})
}

// Commands are the slash commands an agent of this kind, in the folder cwd,
// takes: the project's first, then the user's and the plugins', then a few
// built in ones. Only Tier1 harnesses (Claude Code and pi) are known; other
// kinds have none, and the app lets you type one. A command whose files
// cannot be read is left out.
func Commands(kind, cwd, home string) []Command {
	var l cmdList
	switch harness.Kind(kind) {
	case "claude":
		if cwd != "" {
			l.add(mdCommands(filepath.Join(cwd, ".claude", "commands"), ""))
			l.add(skillDirs(filepath.Join(cwd, ".claude", "skills"), "", 1))
		}
		if home != "" {
			l.add(mdCommands(filepath.Join(home, ".claude", "commands"), ""))
			l.add(skillDirs(filepath.Join(home, ".claude", "skills"), "", 1))
			l.add(claudePlugins(home, cwd))
		}
		l.add([]Command{
			{"compact", "Compact the conversation, so it uses less context"},
			{"context", "Show how much context is used"},
			{"clear", "Clear the conversation and start again"},
		})
	case "pi":
		// Prompt templates are /name, skills /skill:name. Skill folders are
		// read deeper, as pi does.
		var prompts, skills []string
		if cwd != "" {
			prompts = append(prompts, filepath.Join(cwd, ".pi", "prompts"))
			skills = append(skills, filepath.Join(cwd, ".pi", "skills"), filepath.Join(cwd, ".agents", "skills"))
		}
		if home != "" {
			prompts = append(prompts, filepath.Join(home, ".pi", "agent", "prompts"))
			skills = append(skills, filepath.Join(home, ".pi", "agent", "skills"), filepath.Join(home, ".agents", "skills"))
		}
		for _, d := range prompts {
			l.add(mdCommands(d, ""))
		}
		for _, d := range skills {
			// pi does not load a skill without a description.
			l.add(slices.DeleteFunc(skillDirs(d, "skill:", 3), func(c Command) bool { return c.About == "" }))
		}
		l.add([]Command{
			{"compact", "Compact the context"},
			{"session", "Show the session's information and numbers"},
			{"new", "Start a new session"},
		})
	}
	return l.cmds
}

// maxCommands keeps the sheet and the work behind it small.
const maxCommands = 300

// cmdList keeps the first command of each name, as the harnesses do.
type cmdList struct {
	cmds []Command
	seen map[string]bool
}

func (l *cmdList) add(cmds []Command) {
	if l.seen == nil {
		l.seen = map[string]bool{}
	}
	for _, c := range cmds {
		if len(l.cmds) >= maxCommands {
			return
		}
		if !commandName.MatchString(c.Name) || l.seen[c.Name] {
			continue
		}
		l.seen[c.Name] = true
		l.cmds = append(l.cmds, c)
	}
}

// commandName is a name the app may send as /name. Anything else (a space,
// a newline, a quote from a folder name) is left out, so a name cannot
// carry more than the command into the agent's prompt.
var commandName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,99}$`)

// mdCommands are the .md files right in dir, each a command named after the
// file, with prefix before it.
func mdCommands(dir, prefix string) []Command {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Command
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".md")
		if !ok || name == "" {
			continue
		}
		fm, body, err := readFrontmatter(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		out = append(out, Command{prefix + name, short(config.FirstNonEmpty(fm["description"], body))})
	}
	return out
}

// skillDirs are the folders under dir with a SKILL.md, depth folders deep at
// most. The name is the frontmatter's name, or the folder's. A skill with
// user-invocable: false is not a command.
func skillDirs(dir, prefix string, depth int) []Command {
	var out []Command
	var walk func(d string, left int)
	walk = func(d string, left int) {
		ents, err := os.ReadDir(d)
		if err != nil {
			return
		}
		for _, e := range ents {
			p := filepath.Join(d, e.Name())
			// os.Stat follows links: skills are often linked in.
			if fi, err := os.Stat(p); err != nil || !fi.IsDir() || strings.HasPrefix(e.Name(), ".") {
				continue
			}
			if c, ok := skillAt(p, prefix); ok {
				out = append(out, c)
				continue
			}
			if left > 1 {
				walk(p, left-1)
			}
		}
	}
	walk(dir, depth)
	return out
}

// skillAt is the skill in the folder dir, when it has a SKILL.md.
func skillAt(dir, prefix string) (Command, bool) {
	fm, _, err := readFrontmatter(filepath.Join(dir, "SKILL.md"))
	if err != nil || fm["user-invocable"] == "false" {
		return Command{}, false
	}
	name := fm["name"]
	if name == "" {
		name = filepath.Base(dir)
	}
	return Command{prefix + name, short(fm["description"])}, true
}

// claudePlugins are the skills and commands of the Claude Code plugins that
// are installed for the user (or for this folder) and turned on, named
// plugin:name.
func claudePlugins(home, cwd string) []Command {
	var installed struct {
		Plugins map[string][]struct {
			Scope       string `json:"scope"`
			InstallPath string `json:"installPath"`
			ProjectPath string `json:"projectPath"`
		} `json:"plugins"`
	}
	data, err := os.ReadFile(filepath.Join(home, ".claude", "plugins", "installed_plugins.json"))
	if err != nil || json.Unmarshal(data, &installed) != nil {
		return nil
	}
	// The project's settings win over the user's, and the local ones over both.
	enabled := map[string]bool{}
	files := []string{filepath.Join(home, ".claude", "settings.json")}
	if cwd != "" {
		files = append(files, filepath.Join(cwd, ".claude", "settings.json"), filepath.Join(cwd, ".claude", "settings.local.json"))
	}
	for _, f := range files {
		var s struct {
			EnabledPlugins map[string]bool `json:"enabledPlugins"`
		}
		if data, err := os.ReadFile(f); err == nil && json.Unmarshal(data, &s) == nil {
			maps.Copy(enabled, s.EnabledPlugins)
		}
	}
	keys := make([]string, 0, len(installed.Plugins))
	for k := range installed.Plugins {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var out []Command
	for _, key := range keys {
		if !enabled[key] {
			continue
		}
		for _, in := range installed.Plugins[key] {
			if in.InstallPath == "" || in.Scope != "user" && (cwd == "" || filepath.Clean(in.ProjectPath) != filepath.Clean(cwd)) {
				continue
			}
			out = append(out, pluginCommands(in.InstallPath, key)...)
			break
		}
	}
	return out
}

// pluginCommands are one plugin's skills and commands: those in its skills
// and commands folders, and the extra paths its plugin.json names.
func pluginCommands(dir, key string) []Command {
	var manifest struct {
		Name     string          `json:"name"`
		Skills   json.RawMessage `json:"skills"`
		Commands json.RawMessage `json:"commands"`
	}
	if data, err := os.ReadFile(filepath.Join(dir, ".claude-plugin", "plugin.json")); err == nil {
		_ = json.Unmarshal(data, &manifest)
	}
	name := manifest.Name
	if name == "" {
		name, _, _ = strings.Cut(key, "@")
	}
	prefix := name + ":"
	out := skillDirs(filepath.Join(dir, "skills"), prefix, 1)
	for _, p := range manifestPaths(manifest.Skills) {
		p = filepath.Join(dir, p)
		if c, ok := skillAt(p, prefix); ok {
			out = append(out, c)
		} else {
			out = append(out, skillDirs(p, prefix, 1)...)
		}
	}
	out = append(out, mdCommands(filepath.Join(dir, "commands"), prefix)...)
	for _, p := range manifestPaths(manifest.Commands) {
		p = filepath.Join(dir, p)
		if name, ok := strings.CutSuffix(filepath.Base(p), ".md"); ok {
			if fm, body, err := readFrontmatter(p); err == nil {
				out = append(out, Command{prefix + name, short(config.FirstNonEmpty(fm["description"], body))})
			}
		} else {
			out = append(out, mdCommands(p, prefix)...)
		}
	}
	return out
}

// manifestPaths reads a plugin.json path field: one path or a list of them. Paths
// that leave the plugin's folder are dropped.
func manifestPaths(raw json.RawMessage) []string {
	var list []string
	if json.Unmarshal(raw, &list) != nil {
		var one string
		if json.Unmarshal(raw, &one) != nil || one == "" {
			return nil
		}
		list = []string{one}
	}
	return slices.DeleteFunc(list, func(p string) bool {
		return !filepath.IsLocal(filepath.Clean(p))
	})
}

// readFrontmatter reads the simple key: value lines between the --- lines
// at the top of a Markdown file, and the first line of text after them.
// Only the start of the file is read.
func readFrontmatter(path string) (map[string]string, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, 16<<10))
	fm := map[string]string{}
	in, first := false, true
	var block string // the key of a > or | value, whose lines follow
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), " \t\r")
		if first {
			first = false
			if line == "---" {
				in = true
				continue
			}
		}
		if in {
			if line == "---" {
				in = false
				continue
			}
			if block != "" && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") || line == "") {
				fm[block] = strings.TrimSpace(fm[block] + " " + strings.TrimSpace(line))
				continue
			}
			block = ""
			k, v, ok := strings.Cut(line, ":")
			if !ok || k == "" || k[0] == ' ' || k[0] == '#' {
				continue
			}
			v = strings.TrimSpace(v)
			if v != "" && strings.Trim(v, ">|-+") == "" {
				block, v = k, ""
			}
			fm[k] = unquote(v)
			continue
		}
		if t := strings.TrimSpace(strings.TrimLeft(line, "# ")); t != "" {
			return fm, t, nil
		}
	}
	return fm, "", sc.Err()
}

func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
		return v[1 : len(v)-1]
	}
	return v
}

// short is the start of an about text, on one line.
func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= 160 {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:159])) + "…"
}
