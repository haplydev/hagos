package harness

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Harness is the agent CLI that runs the model. The model is named apart
// from it, as provider/model, so one harness can run another provider's
// model (pi or Antigravity with a Claude model).
//
// Everything Hagos knows about a harness's identity, flags, skills and
// model choices is in its entry in harnesses. herdr must know the kind
// (herdr agent start --help lists them), since it starts the agent and tells
// when it waits.
//
// A new harness starts here as Tier2. For headless runs, see mux/plain.go.
// It gets its first prompt, the Hagos skill and --model/--effort,
// and herdr tells its status. Reading its logs (cost, last_reply) or giving
// it a destroy command is code Hagos must keep up with each release of the CLI,
// so only Tier1 harnesses get that promise. The site lists each harness too
// (site_test.go checks it): add its tile and logo there.
type Harness struct {
	Name string // in the config and -H: claude-code
	Kind string // the herdr agent kind, which is also its program: claude
	Tier Tier

	// Providers are the providers whose models it runs, and it takes the
	// model name without the provider. nil: it runs any provider's and
	// takes provider/model as it is.
	Providers []string
	Model     bool                  // it takes --model
	Efforts   func() []string       // what --effort takes; nil: Hagos cannot set it
	Effort    func(string) []string // the CLI arguments for an effort
	Models    func() []string       // the models the phone suggests, as provider/model

	PromptFlag string          // the flag before the first prompt; "": it is the last argument
	Args       func() []string // arguments it always gets, before agent_args; nil: none

	// Helpers are the other programs it needs to work, from the path of its
	// own (CheckHeld tries them too). nil: none.
	Helpers func(path string) []string

	// SkillDir is where it reads user skills, from home. When SetupDir (from
	// home) is set, the skill is only installed once that folder is there:
	// the harness makes it on its first run.
	SkillDir, SetupDir string

	// ExtensionDir is where it loads extensions (TypeScript) from home: the
	// Hagos one gives it /destroy, which runs without the model (Pi). The
	// same SetupDir rule holds. "": it has no such extensions.
	ExtensionDir string

	TitlePrefix string // what it puts in the terminal title before it has a topic
	RexApp      string // what it calls itself in Rex's status records
}

// Tier is how much Hagos promises for a harness.
type Tier int

const (
	// TierOther is a herdr agent kind Hagos does not know: it starts,
	// with the prompt as its last argument, and that is all.
	TierOther Tier = iota
	// Tier1 harnesses get all Hagos has: cost and last_reply from their
	// session logs, destroy without the model (/hagos destroy in Claude
	// Code, /destroy in Pi), and fixture tests and
	// doctor checks that catch it when an update changes their log format.
	Tier1
	// Tier2 harnesses start with a prompt, the skill and --model/--effort,
	// and herdr tells their status. Anything more Hagos reads from them
	// (logs, model lists, plan limits) is best effort: it may stop working
	// when the CLI changes, and hagos doctor says so when it notices.
	Tier2
)

func (t Tier) String() string {
	switch t {
	case Tier1:
		return "tier 1"
	case Tier2:
		return "tier 2"
	}
	return "other"
}

var harnesses = []Harness{
	{
		Name: "claude-code", Kind: "claude", Tier: Tier1,
		Providers: []string{"anthropic"}, Model: true,
		Efforts:     list("low", "medium", "high", "xhigh", "max"),
		Effort:      flag("--effort"),
		Models:      list("anthropic/fable", "anthropic/opus", "anthropic/sonnet", "anthropic/haiku"),
		SkillDir:    ".claude/skills",
		TitlePrefix: "Claude Code", RexApp: "claude-code",
	},
	{
		Name: "codex", Kind: "codex", Tier: Tier2,
		Providers: []string{"openai", "openai-codex"}, Model: true,
		Efforts:  func() []string { return CodexChoices().Efforts },
		Effort:   func(e string) []string { return []string{"-c", "model_reasoning_effort=" + e} },
		Models:   func() []string { return CodexChoices().Models },
		Args:     CodexArgs,
		Helpers:  codexHelpers,
		SkillDir: ".codex/skills", SetupDir: ".codex",
		RexApp: "codex",
	},
	{
		Name: "pi-coding-agent", Kind: "pi", Tier: Tier1,
		Model:    true,
		Efforts:  list(PiEfforts...),
		Effort:   flag("--thinking"),
		Models:   PiModels,
		SkillDir: ".pi/agent/skills", SetupDir: ".pi/agent",
		ExtensionDir: ".pi/agent/extensions",
		TitlePrefix:  "π - ",
	},
	{
		Name: "antigravity", Kind: "agy", Tier: Tier2,
		Providers: []string{"google", "anthropic", "openai"}, Model: true,
		Efforts:    list("low", "medium", "high", "xhigh", "max"),
		Effort:     flag("--effort"),
		Models:     AgyModels,
		PromptFlag: "-i",
		SkillDir:   ".gemini/config/skills", SetupDir: ".gemini", // made on its first run
		TitlePrefix: "Antigravity", RexApp: "antigravity",
	},
	{
		Name: "grok-build", Kind: "grok", Tier: Tier2,
		Providers: []string{"xai"}, Model: true,
		Efforts: list("low", "medium", "high", "xhigh", "max"),
		Effort:  flag("--effort"),
		Models:  GrokModels,
		// A task like "models" or "--help" must stay a positional prompt.
		PromptFlag: "--",
		SkillDir:   ".grok/skills", SetupDir: ".grok",
	},
}

func list(xs ...string) func() []string { return func() []string { return xs } }

func flag(name string) func(string) []string {
	return func(v string) []string { return []string{name, v} }
}

// All returns a copy of the known harnesses list.
func All() []Harness {
	return slices.Clone(harnesses)
}

// For finds a harness by its name or its herdr kind. ok is false for
// one Hagos does not know: then Name and Kind are s, its Tier is
// TierOther, and it has nothing else (herdr starts more kinds than Hagos
// knows).
func For(s string) (h Harness, ok bool) {
	for _, h := range harnesses {
		if s == h.Name || s == h.Kind {
			return h, true
		}
	}
	return Harness{Name: s, Kind: s}, false
}

// Name is the name of a harness from its name or its herdr kind
// ("claude" was the name before).
func Name(s string) string { h, _ := For(s); return h.Name }

// Kind is the herdr agent kind of a harness, which is its program.
func Kind(s string) string { h, _ := For(s); return h.Kind }

// Names returns the canonical names of all known harnesses.
func Names() []string {
	var names []string
	for _, h := range harnesses {
		names = append(names, h.Name)
	}
	return names
}

// Kinds are the programs of the harnesses Hagos knows.
func Kinds() []string {
	var kinds []string
	for _, h := range harnesses {
		kinds = append(kinds, h.Kind)
	}
	return kinds
}

// RexKind maps what an agent calls itself in Rex status records to its kind.
func RexKind(app string) string {
	for _, h := range harnesses {
		if h.RexApp != "" && h.RexApp == app {
			return h.Kind
		}
	}
	return ""
}

// Installed tells whether its program is on PATH.
func (h Harness) Installed() bool { _, err := exec.LookPath(h.Kind); return err == nil }

// OwnArgs are the arguments it always gets (Args), nil for none.
func (h Harness) OwnArgs() []string {
	if h.Args == nil {
		return nil
	}
	return h.Args()
}

// PromptArgs are the arguments that give it its first prompt.
func (h Harness) PromptArgs(prompt string) []string {
	if h.PromptFlag != "" {
		return []string{h.PromptFlag, prompt}
	}
	return []string{prompt}
}

// SkillPath is where the Hagos skill goes for it, "" when it needs none
// or is not set up yet.
func (h Harness) SkillPath(home string) string {
	if h.SkillDir == "" || !h.SetUp(home) {
		return ""
	}
	return filepath.Join(home, h.SkillDir, "hagos", "SKILL.md")
}

// ExtensionPath is where the Hagos extension goes for it, "" when it
// takes none or is not set up yet.
func (h Harness) ExtensionPath(home string) string {
	if h.ExtensionDir == "" || !h.SetUp(home) {
		return ""
	}
	return filepath.Join(home, h.ExtensionDir, "hagos.ts")
}

// SetUp tells whether its SetupDir is there, when it has one.
func (h Harness) SetUp(home string) bool {
	if h.SetupDir == "" {
		return true
	}
	info, err := os.Stat(filepath.Join(home, h.SetupDir))
	return err == nil && info.IsDir()
}

// CleanTitle takes away what the harness puts in its terminal title that is
// not about the work. A prefix that does not end in a space is only taken
// away when it is the whole title: "Claude Code plugin hooks" is a topic.
func (h Harness) CleanTitle(title string) string {
	if h.TitlePrefix != "" {
		if rest, ok := strings.CutPrefix(title, h.TitlePrefix); ok && (rest == "" || strings.HasSuffix(h.TitlePrefix, " ")) {
			return strings.TrimSpace(rest)
		}
	}
	return title
}

// AnyProvider are the harnesses that run any provider's models.
func AnyProvider() []string {
	var names []string
	for _, h := range harnesses {
		if h.Model && h.Providers == nil {
			names = append(names, h.Name)
		}
	}
	return names
}

// Has reports whether kind is a known harness kind.
func Has(kind string) bool { return slices.Contains(Kinds(), kind) }
