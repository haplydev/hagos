package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// --model and --effort pick the agent's model and how hard it thinks. Each
// agent CLI takes them its own way.

// agentChoices are the models and efforts the phone offers for an agent kind.
// Models are only suggestions: --model takes any name the agent knows.
type agentChoices struct {
	Models  []string `json:"models"`
	Efforts []string `json:"efforts"`
}

func choicesFor(kind string) (agentChoices, bool) {
	switch kind {
	case "claude":
		return agentChoices{
			Models:  []string{"fable", "opus", "sonnet", "haiku"},
			Efforts: []string{"low", "medium", "high", "xhigh", "max"},
		}, true
	case "codex":
		return codexChoices(), true
	case "pi":
		return agentChoices{Efforts: []string{"off", "minimal", "low", "medium", "high", "xhigh"}}, true
	}
	return agentChoices{}, false
}

// modelArgs are the agent arguments for a model and an effort ("" for the
// agent's own default).
func modelArgs(kind, model, effort string) ([]string, error) {
	if model == "" && effort == "" {
		return nil, nil
	}
	choices, ok := choicesFor(kind)
	if !ok {
		return nil, fmt.Errorf("agentctl does not know how %s picks a model or effort; put its flags in agent_args", kind)
	}
	if effort != "" && !slices.Contains(choices.Efforts, effort) {
		return nil, fmt.Errorf("%s has no effort %q (it has %s)", kind, effort, strings.Join(choices.Efforts, ", "))
	}
	var args []string
	if model != "" {
		args = append(args, "--model", model)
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
		c.Models = append(c.Models, m.Slug)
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
