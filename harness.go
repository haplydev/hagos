package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// A harness is the agent CLI that runs the model: Claude Code, Codex, pi,
// Antigravity. The model is named apart from it, as provider/model, so one
// harness can run another provider's model (pi or Antigravity with a Claude
// model).
//
// Everything agentctl knows about a harness is in its entry in harnesses.
// To add one, add an entry; the rest of agentctl (start, --model and
// --effort, the phone, doctor, completion, cost, skill, extension) reads it
// from here.
// herdr must know the kind (herdr agent start --help lists them), since it
// starts the agent and tells when it waits.
type harness struct {
	name string // in the config and -H: claude-code
	kind string // the herdr agent kind, which is also its program: claude

	// providers are the providers whose models it runs, and it takes the
	// model name without the provider. nil: it runs any provider's and
	// takes provider/model as it is.
	providers []string
	model     bool                  // it takes --model
	efforts   func() []string       // what --effort takes; nil: agentctl cannot set it
	effort    func(string) []string // the CLI arguments for an effort
	models    func() []string       // the models the phone suggests, as provider/model

	promptFlag string // the flag before the first prompt; "": it is the last argument

	// skillDir is where it reads user skills, from home. When setupDir (from
	// home) is set, the skill is only installed once that folder is there:
	// the harness makes it on its first run.
	skillDir, setupDir string

	// extensionDir is where it loads extensions (TypeScript) from home: the
	// agentctl one gives it /destroy, which runs without the model. The
	// same setupDir rule holds. "": it has no such extensions.
	extensionDir string

	// logs returns the session log files of a worktree (with subagents for
	// cost, without them for reading the last reply), cost what one log cost
	// in USD, and reply what the agent answered to a prompt ("": to the
	// last prompt in the log). nil: agentctl cannot read its logs.
	logs  func(dir string, subagents bool) []string
	cost  func(path string) float64
	reply func(path, sent string) (logTurn, bool)

	// trust marks a worktree as trusted (on) or not (off), for harnesses
	// that ask about every new folder.
	trust func(primary, worktree string, on bool)

	// title reads a conversation title for a worktree when the harness does
	// not put one in its terminal title.
	title func(dir string) string

	titlePrefix string // what it puts in the terminal title before it has a topic
	rexApp      string // what it calls itself in Rex's status records
}

var harnesses = []harness{
	{
		name: "claude-code", kind: "claude",
		providers: []string{"anthropic"}, model: true,
		efforts:  list("low", "medium", "high", "xhigh", "max"),
		effort:   flag("--effort"),
		models:   list("anthropic/fable", "anthropic/opus", "anthropic/sonnet", "anthropic/haiku"),
		skillDir: ".claude/skills",
		logs:     jsonlLogs(claudeLogDir), cost: sessionCost, reply: logReply,
		titlePrefix: "Claude Code", rexApp: "claude-code",
	},
	{
		name: "codex", kind: "codex",
		providers: []string{"openai", "openai-codex"}, model: true,
		efforts:  func() []string { return codexChoices().Efforts },
		effort:   func(e string) []string { return []string{"-c", "model_reasoning_effort=" + e} },
		models:   func() []string { return codexChoices().Models },
		skillDir: ".codex/skills", setupDir: ".codex",
		rexApp: "codex",
	},
	{
		name: "pi-coding-agent", kind: "pi",
		model:    true,
		efforts:  list(piEfforts...),
		effort:   flag("--thinking"),
		models:   piModels,
		skillDir: ".pi/agent/skills", setupDir: ".pi/agent",
		extensionDir: ".pi/agent/extensions",
		logs:         jsonlLogs(piLogDir), cost: piSessionCost, reply: logReply,
		titlePrefix: "π - ",
	},
	{
		// oh-my-pi, a fork of pi that keeps its flags. Its thinking levels
		// are taken to be pi's.
		name: "oh-my-pi", kind: "omp",
		model:    true,
		efforts:  list(piEfforts...),
		effort:   flag("--thinking"),
		skillDir: ".omp/agent/skills", setupDir: ".omp/agent",
	},
	{
		// opencode reads skills in ~/.claude/skills too, so it needs no
		// copy of its own. Its first argument is a folder, not a prompt.
		name: "opencode", kind: "opencode",
		model:      true,
		promptFlag: "--prompt",
	},
	{
		name: "antigravity", kind: "agy",
		providers: []string{"google", "anthropic", "openai"}, model: true,
		efforts:    list("low", "medium", "high", "xhigh", "max"),
		effort:     flag("--effort"),
		models:     agyModels,
		promptFlag: "-i",
		skillDir:   ".gemini/config/skills", setupDir: ".gemini", // made on its first run
		logs: agyLogFiles, cost: agySessionCost, reply: agyLogReply,
		trust:       agyTrust,
		title:       agyTitle,
		titlePrefix: "Antigravity", rexApp: "antigravity",
	},
}

func list(xs ...string) func() []string { return func() []string { return xs } }

func flag(name string) func(string) []string {
	return func(v string) []string { return []string{name, v} }
}

// harnessFor finds a harness by its name or its herdr kind. ok is false for
// one agentctl does not know: then name and kind are s, and it has nothing
// else (herdr starts more kinds than agentctl knows).
func harnessFor(s string) (h harness, ok bool) {
	for _, h := range harnesses {
		if s == h.name || s == h.kind {
			return h, true
		}
	}
	return harness{name: s, kind: s}, false
}

// harnessName is the name of a harness from its name or its herdr kind
// ("claude" was the name before).
func harnessName(s string) string { h, _ := harnessFor(s); return h.name }

// harnessKind is the herdr agent kind of a harness, which is its program.
func harnessKind(s string) string { h, _ := harnessFor(s); return h.kind }

func harnessNames() []string {
	var names []string
	for _, h := range harnesses {
		names = append(names, h.name)
	}
	return names
}

// harnessKinds are the programs of the harnesses agentctl knows.
func harnessKinds() []string {
	var kinds []string
	for _, h := range harnesses {
		kinds = append(kinds, h.kind)
	}
	return kinds
}

// kind is the herdr agent kind of the configured harness.
func (c Config) kind() string { return harnessKind(c.Harness) }

// installed tells whether its program is on PATH.
func (h harness) installed() bool { _, err := exec.LookPath(h.kind); return err == nil }

// promptArgs are the arguments that give it its first prompt.
func (h harness) promptArgs(prompt string) []string {
	if h.promptFlag != "" {
		return []string{h.promptFlag, prompt}
	}
	return []string{prompt}
}

// skillPath is where the agentctl skill goes for it, "" when it needs none
// or is not set up yet.
func (h harness) skillPath(home string) string {
	if h.skillDir == "" || !h.setUp(home) {
		return ""
	}
	return filepath.Join(home, h.skillDir, "agentctl", "SKILL.md")
}

// extensionPath is where the agentctl extension goes for it, "" when it
// takes none or is not set up yet.
func (h harness) extensionPath(home string) string {
	if h.extensionDir == "" || !h.setUp(home) {
		return ""
	}
	return filepath.Join(home, h.extensionDir, "agentctl.ts")
}

// setUp tells whether its setupDir is there, when it has one.
func (h harness) setUp(home string) bool {
	if h.setupDir == "" {
		return true
	}
	info, err := os.Stat(filepath.Join(home, h.setupDir))
	return err == nil && info.IsDir()
}

// cleanTitle takes away what the harness puts in its terminal title that is
// not about the work. A prefix that does not end in a space is only taken
// away when it is the whole title: "Claude Code plugin hooks" is a topic.
func (h harness) cleanTitle(title string) string {
	if h.titlePrefix != "" {
		if rest, ok := strings.CutPrefix(title, h.titlePrefix); ok && (rest == "" || strings.HasSuffix(h.titlePrefix, " ")) {
			return strings.TrimSpace(rest)
		}
	}
	return title
}

// anyProvider are the harnesses that run any provider's models.
func anyProvider() []string {
	var names []string
	for _, h := range harnesses {
		if h.model && h.providers == nil {
			names = append(names, h.name)
		}
	}
	return names
}

// trustOff takes a worktree out of every harness's trusted folders.
func trustOff(primary, worktree string) {
	for _, h := range harnesses {
		if h.trust != nil {
			h.trust(primary, worktree, false)
		}
	}
}

func hasHarness(kind string) bool { return slices.Contains(harnessKinds(), kind) }
