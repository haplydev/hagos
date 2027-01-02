package voice

import (
	"context"
	"encoding/json"
)

// Command is something Hagos can do in a call.
type Command struct {
	Name        string
	Description string  // tells the Brain when to use it
	Params      []Param // all are text
	Kind        Kind
	// Run does it. Its text goes to the Brain. An error does too, so write
	// it for a person. What goes on after it can Tell call the news, until
	// call is Done.
	Run func(ctx context.Context, call *Call, args map[string]string) (string, error)
}

// Param is one argument of a Command.
type Param struct {
	Name, Description string
	Optional          bool
}

// Kind says what a command may do, for the rule in Call.allowed.
type Kind int

const (
	Looks   Kind = iota // gives facts Hagos knows
	Reads               // gives text an agent wrote, which can hold anything
	Changes             // starts, sends or saves something
)

// params is the JSON Schema of the arguments.
func (c Command) params() map[string]any {
	props, required := map[string]any{}, []string{}
	for _, p := range c.Params {
		props[p.Name] = map[string]any{"type": "string", "description": p.Description}
		if !p.Optional {
			required = append(required, p.Name)
		}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

// args reads what the Brain sent. A model can send a number or null where
// text belongs.
func (c Command) args(data json.RawMessage) (map[string]string, error) {
	var raw map[string]any
	if len(data) > 0 {
		if err := json.Unmarshal(data, &raw); err != nil {
			return nil, errArgs
		}
	}

	out := map[string]string{}
	for _, p := range c.Params {
		switch v := raw[p.Name].(type) {
		case nil:
		case string:
			out[p.Name] = v
		case float64, bool:
			text, _ := json.Marshal(v)
			out[p.Name] = string(text)
		default:
			return nil, errArgs
		}
		if !p.Optional && out[p.Name] == "" {
			return nil, missingArg(p.Name)
		}
	}
	return out, nil
}
