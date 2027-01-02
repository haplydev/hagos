package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// --model and --effort pick the model and how hard it thinks. A model is
// named provider/model (anthropic/opus, openai/gpt-5.2-codex), the same for
// every harness. Each harness CLI takes them its own way.

// AgentChoices are the models and efforts the phone offers for a harness.
// Models are only suggestions: --model takes any name the harness knows.
type AgentChoices struct {
	Models  []string `json:"models"`
	Efforts []string `json:"efforts"`
}

// ChoicesFor takes the herdr kind of a harness. ok is false when Hagos
// can pick neither its model nor its effort.
func ChoicesFor(kind string) (c AgentChoices, ok bool) {
	h, _ := For(kind)
	if h.Models != nil {
		c.Models = h.Models()
	}
	c.Efforts, _ = EffortsFor(kind)
	return c, h.Model || h.Efforts != nil
}

// PiEfforts are the thinking effort levels pi supports.
var PiEfforts = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// HarnessModel is the model name a harness takes for provider/model. Claude
// Code and Codex have one provider and take the name without it; pi takes
// provider/model as it is. A name without a provider is the harness's own
// name for a model, and goes to it as it is.
func HarnessModel(kind, model string) (string, error) {
	h, _ := For(kind)
	provider, name, qualified := strings.Cut(model, "/")
	if !qualified || h.Providers == nil {
		return model, nil
	}
	if !slices.Contains(h.Providers, provider) {
		var shown []string
		for _, p := range h.Providers {
			if len(shown) == 0 || !strings.HasPrefix(p, shown[0]+"-") {
				shown = append(shown, p)
			}
		}
		return "", fmt.Errorf("%s runs %s models only, not %s (%s runs any provider's)", h.Name, strings.Join(shown, ", "), model, strings.Join(AnyProvider(), ", "))
	}
	return name, nil
}

// EffortsFor are the efforts of a harness, without asking it for its models
// as ChoicesFor does.
func EffortsFor(kind string) ([]string, bool) {
	h, _ := For(kind)
	if h.Efforts == nil {
		return nil, false
	}
	return h.Efforts(), true
}

// ModelArgs are the harness arguments for a model and an effort ("" for the
// harness's own default). kind is the herdr kind of the harness.
func ModelArgs(kind, model, effort string) ([]string, error) {
	h, _ := For(kind)
	var args []string
	if model != "" {
		if !h.Model {
			return nil, fmt.Errorf("Hagos does not know how %s picks a model; put its flags in agent_args", h.Name)
		}
		name, err := HarnessModel(kind, model)
		if err != nil {
			return nil, err
		}
		args = append(args, "--model", name)
	}
	if effort != "" {
		efforts, ok := EffortsFor(kind)
		if !ok {
			return nil, fmt.Errorf("Hagos does not know how %s picks an effort; put its flags in agent_args", h.Name)
		}
		if !slices.Contains(efforts, effort) {
			return nil, fmt.Errorf("%s has no effort %q (it has %s)", h.Name, effort, strings.Join(efforts, ", "))
		}
		args = append(args, h.Effort(effort)...)
	}
	return args, nil
}

type modelCache struct {
	sync.Mutex
	at     time.Time
	models []string
}

var piCache, agyCache, grokCache modelCache

// The phone asks often. Keep each CLI's answer for ten minutes, and longer
// while the command fails or takes too long on a busy machine.
func (c *modelCache) list(program, arg string, timeout time.Duration, parse func(string) []string) []string {
	c.Lock()
	defer c.Unlock()
	if time.Since(c.at) < 10*time.Minute {
		return c.models
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, arg)
	cmd.WaitDelay = time.Second // a child that keeps stdout open must not hold up the phone
	out, err := cmd.Output()
	c.at = time.Now()
	if err == nil {
		c.models = parse(string(out))
	}
	return c.models
}

// PiModels asks pi for the models it can use now, as provider/model.
func PiModels() []string {
	return piCache.list("pi", "--list-models", 5*time.Second, ParsePiModels)
}

// ParsePiModels reads the table of pi --list-models: a header line, then a
// provider and a model on each line.
func ParsePiModels(out string) []string {
	var models []string
	for i, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 2 {
			continue
		}
		models = append(models, f[0]+"/"+f[1])
	}
	return models
}

// codexEfforts is what codex takes when its model list is not there yet.
var codexEfforts = []string{"low", "medium", "high", "xhigh"}

var codexCache struct {
	sync.Mutex
	mtime   time.Time
	choices AgentChoices
}

// CodexChoices reads the models codex lists in its picker from the list it
// keeps in ~/.codex/models_cache.json. The file is large and the phone asks
// often, so it is read again only when it changes.
func CodexChoices() AgentChoices {
	path := filepath.Join(CodexHome(), "models_cache.json")
	fallback := AgentChoices{Efforts: codexEfforts}
	st, err := os.Stat(path)
	if err != nil {
		return fallback
	}
	codexCache.Lock()
	defer codexCache.Unlock()
	if st.ModTime().Equal(codexCache.mtime) {
		return codexCache.choices
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fallback
	}
	choices, ok := ParseCodexModels(data)
	if !ok {
		choices = fallback
	}
	codexCache.mtime, codexCache.choices = st.ModTime(), choices
	return choices
}

// ParseCodexModels parses ~/.codex/models_cache.json.
func ParseCodexModels(data []byte) (AgentChoices, bool) {
	var cache struct {
		Models []struct {
			Slug       string `json:"slug"`
			Visibility string `json:"visibility"`
			Levels     []struct {
				Effort string `json:"effort"`
			} `json:"supported_reasoning_levels"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &cache); err != nil {
		return AgentChoices{}, false
	}
	var c AgentChoices
	for _, m := range cache.Models {
		if m.Visibility != "list" || m.Slug == "" {
			continue
		}
		c.Models = append(c.Models, "openai/"+m.Slug)
		for _, l := range m.Levels {
			if l.Effort != "" && !slices.Contains(c.Efforts, l.Effort) {
				c.Efforts = append(c.Efforts, l.Effort)
			}
		}
	}
	if len(c.Models) == 0 {
		return AgentChoices{}, false
	}
	return c, true
}

// AgyModels asks agy for the models available on this machine, as
// provider/model (without the effort suffixes, since --effort picks that).
func AgyModels() []string {
	return agyCache.list("agy", "models", 10*time.Second, ParseAgyModels)
}

// GrokModels uses the signed-in account's list. Beta access varies by account.
func GrokModels() []string {
	return grokCache.list("grok", "models", 10*time.Second, ParseGrokModels)
}

// ParseGrokModels skips the login banner and reads "* id (default)" and
// "- id". Keep other models under their CLI names.
func ParseGrokModels(out string) []string {
	_, list, ok := strings.Cut(out, "Available models:")
	if !ok {
		return nil
	}
	var models []string
	for line := range strings.Lines(list) {
		f := strings.Fields(line)
		if len(f) < 2 || (f[0] != "*" && f[0] != "-") {
			continue
		}
		id := f[1]
		if strings.HasPrefix(id, "-") || strings.Contains(id, "/") {
			continue
		}
		if strings.HasPrefix(id, "grok-") {
			id = "xai/" + id
		}
		if !slices.Contains(models, id) {
			models = append(models, id)
		}
	}
	return models
}

var agyEffortSuffixes = []string{"-xhigh", "-medium", "-high", "-low", "-max"}

// ParseAgyModels reads `agy models` (id<tab>display name), drops the per-effort
// suffixes so each model appears once, and adds its provider prefix.
func ParseAgyModels(out string) []string {
	var models []string
	seen := map[string]bool{}
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		base := f[0]
		for _, suf := range agyEffortSuffixes {
			if trimmed, ok := strings.CutSuffix(base, suf); ok {
				base = trimmed
				break
			}
		}
		var name string
		switch {
		case strings.HasPrefix(base, "gemini-"):
			name = "google/" + base
		case strings.HasPrefix(base, "claude-"):
			name = "anthropic/" + base
		case strings.HasPrefix(base, "gpt-"), strings.HasPrefix(base, "o1-"), strings.HasPrefix(base, "o3-"), strings.HasPrefix(base, "o4-"):
			name = "openai/" + base
		default:
			name = base
		}
		if !seen[name] {
			seen[name] = true
			models = append(models, name)
		}
	}
	return models
}
