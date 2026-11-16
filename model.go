package main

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

// agentChoices are the models and efforts the phone offers for a harness.
// Models are only suggestions: --model takes any name the harness knows.
type agentChoices struct {
	Models  []string `json:"models"`
	Efforts []string `json:"efforts"`
}

// choicesFor takes the herdr kind of a harness.
func choicesFor(kind string) (agentChoices, bool) {
	switch kind {
	case "claude":
		return agentChoices{
			Models:  []string{"anthropic/fable", "anthropic/opus", "anthropic/sonnet", "anthropic/haiku"},
			Efforts: []string{"low", "medium", "high", "xhigh", "max"},
		}, true
	case "codex":
		return codexChoices(), true
	case "pi":
		return agentChoices{Models: piModels(), Efforts: piEfforts}, true
	}
	return agentChoices{}, false
}

var piEfforts = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// harnessProviders are the providers whose models a harness runs. A harness
// that is not here (pi) runs any provider's.
var harnessProviders = map[string][]string{
	"claude": {"anthropic"},
	"codex":  {"openai", "openai-codex"},
}

// harnessModel is the model name a harness takes for provider/model. Claude
// Code and Codex have one provider and take the name without it; pi takes
// provider/model as it is. A name without a provider is the harness's own
// name for a model, and goes to it as it is.
func harnessModel(kind, model string) (string, error) {
	provider, name, qualified := strings.Cut(model, "/")
	providers, one := harnessProviders[kind]
	if !qualified || !one {
		return model, nil
	}
	if !slices.Contains(providers, provider) {
		return "", fmt.Errorf("%s runs %s models only, not %s (pi-coding-agent runs any provider's)", harnessName(kind), providers[0], model)
	}
	return name, nil
}

// effortsFor are the efforts of a harness, without asking pi for its models
// as choicesFor does.
func effortsFor(kind string) ([]string, bool) {
	if kind == "pi" {
		return piEfforts, true
	}
	c, ok := choicesFor(kind)
	return c.Efforts, ok
}

// modelArgs are the harness arguments for a model and an effort ("" for the
// harness's own default). kind is the herdr kind of the harness.
func modelArgs(kind, model, effort string) ([]string, error) {
	if model == "" && effort == "" {
		return nil, nil
	}
	efforts, ok := effortsFor(kind)
	if !ok {
		return nil, fmt.Errorf("agentctl does not know how %s picks a model or effort; put its flags in agent_args", harnessName(kind))
	}
	if effort != "" && !slices.Contains(efforts, effort) {
		return nil, fmt.Errorf("%s has no effort %q (it has %s)", harnessName(kind), effort, strings.Join(efforts, ", "))
	}
	var args []string
	if model != "" {
		name, err := harnessModel(kind, model)
		if err != nil {
			return nil, err
		}
		args = append(args, "--model", name)
	}
	if effort != "" {
		switch kind {
		case "claude":
			args = append(args, "--effort", effort)
		case "codex":
			args = append(args, "-c", "model_reasoning_effort="+effort)
		case "pi":
			args = append(args, "--thinking", effort)
		}
	}
	return args, nil
}

var piCache struct {
	sync.Mutex
	at     time.Time
	models []string
}

// piModels asks pi for the models it can use now (the providers it is logged
// in to), as provider/model. The phone asks often, so the answer is kept for
// ten minutes.
func piModels() []string {
	piCache.Lock()
	defer piCache.Unlock()
	if !piCache.at.IsZero() && time.Since(piCache.at) < 10*time.Minute {
		return piCache.models
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pi", "--list-models")
	cmd.WaitDelay = time.Second // a child that keeps stdout open must not hold up the phone
	out, err := cmd.Output()
	if err != nil {
		out = nil
	}
	piCache.at, piCache.models = time.Now(), parsePiModels(string(out))
	return piCache.models
}

// parsePiModels reads the table of pi --list-models: a header line, then a
// provider and a model on each line.
func parsePiModels(out string) []string {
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
	choices agentChoices
}

// codexChoices reads the models codex lists in its picker from the list it
// keeps in ~/.codex/models_cache.json. The file is large and the phone asks
// often, so it is read again only when it changes.
func codexChoices() agentChoices {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		h, _ := os.UserHomeDir()
		home = filepath.Join(h, ".codex")
	}
	path := filepath.Join(home, "models_cache.json")
	fallback := agentChoices{Efforts: codexEfforts}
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
	choices, ok := parseCodexModels(data)
	if !ok {
		choices = fallback
	}
	codexCache.mtime, codexCache.choices = st.ModTime(), choices
	return choices
}

func parseCodexModels(data []byte) (agentChoices, bool) {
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
		return agentChoices{}, false
	}
	var c agentChoices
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
		return agentChoices{}, false
	}
	return c, true
}
