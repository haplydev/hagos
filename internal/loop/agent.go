package loop

import (
	"fmt"
	"strings"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/harness"
)

// Agent is a harness, model and effort you picked for one run or for a
// new loop's template. The empty Agent keeps what the loop has.
type Agent struct {
	Harness string `json:"harness,omitempty"` // "": the loop's harness
	Model   string `json:"model,omitempty"`   // provider/model; "": the harness's own
	Effort  string `json:"effort,omitempty"`  // "": the harness's own
}

// IsZero tells whether nothing was picked.
func (a Agent) IsZero() bool { return a == Agent{} }

// WithAgent is d with the agent you picked. A harness replaces the loop's
// model and effort too, also with none: they were for the loop's harness.
// Without a harness, a model or effort replaces only that one.
func (d Def) WithAgent(a Agent) Def {
	l := &d.Loop
	if h := harness.Name(a.Harness); h != "" {
		l.Harness, l.Model, l.Effort = h, a.Model, a.Effort
		return d
	}
	if a.Model != "" {
		l.Model = a.Model
	}
	if a.Effort != "" {
		l.Effort = a.Effort
	}
	return d
}

// CheckAgent says why the loop's model or effort does not work with its
// harness (or the repo's, when the loop has none).
func (d Def) CheckAgent() error {
	kind := harness.Kind(config.FirstNonEmpty(d.Loop.HarnessName(), d.Cfg.Harness))
	_, err := harness.ModelArgs(kind, d.Loop.Model, d.Loop.Effort)
	return err
}

// keys are the template's lines for the agent, and the keys they replace.
// A harness replaces the model and effort the helper may have written.
func (a Agent) keys() (lines, drop []string) {
	if a.IsZero() {
		return nil, nil
	}
	set := map[string]string{"harness": harness.Name(a.Harness), "model": a.Model, "effort": a.Effort}
	keys := []string{"harness", "model", "effort"}
	for _, k := range keys {
		if set[k] != "" {
			lines = append(lines, k+" = "+config.TOMLString(set[k]))
			drop = append(drop, k)
		}
	}
	if set["harness"] != "" {
		drop = keys
	}
	return lines, drop
}

// Want is what the helper is told about the agent.
func (a Agent) Want() string {
	_, drop := a.keys()
	if drop == nil {
		return ""
	}
	return fmt.Sprintf("Hagos writes %s in the settings itself, so leave them out.", strings.Join(drop, ", "))
}

// SetAgent writes the agent in a template's settings, over the keys the
// helper may have set for it.
func SetAgent(text string, a Agent) (string, error) {
	lines, drop := a.keys()
	return setKeys(text, lines, drop)
}
