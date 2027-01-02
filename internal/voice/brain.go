package voice

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/haplydev/hagos/internal/config"
)

// Brain is the model that reads what you said and picks the commands. It
// never talks with you itself.
type Brain interface {
	// Next is the model's next message: commands to run, or its answer.
	Next(ctx context.Context, msgs []Message, commands []Command) (Message, error)
	// Check asks whether its server answers and takes the key. It costs
	// nothing.
	Check(ctx context.Context) error
}

// Message is one message to or from a Brain.
type Message struct {
	Role  string // system, user, assistant, or tool: what a command gave
	Text  string
	Calls []CommandCall // assistant: the commands to run
	ID    string        // tool: the CommandCall.ID it answers
}

// CommandCall is a command the Brain picked.
type CommandCall struct {
	ID, Name string
	Args     json.RawMessage
}

// NewBrain is the brain cfg names.
func NewBrain(cfg config.VoiceConfig) (Brain, error) {
	b := &chatBrain{model: cfg.Brain, base: strings.TrimSuffix(cfg.BrainURL, "/")}
	u, err := url.Parse(cfg.BrainURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme == "https" && u.Host == "api.openai.com" {
		// Only OpenAI gets the key. A server of your own gets none.
		if b.key, err = readKey(OpenAI); err != nil {
			return nil, err
		}
		// Their chat completions take tools only without reasoning.
		b.effort = "none"
	}
	return b, nil
}

// chatBrain uses the chat completions API. OpenAI made it, and most servers
// for local models have it too (Ollama, llama.cpp, LM Studio, MLX).
type chatBrain struct {
	model, base, key, effort string
}

// Check asks for the list of models, which the servers for local models have
// too. Only OpenAI's tells about one: others name theirs in their own ways.
func (b *chatBrain) Check(ctx context.Context) error {
	path := "/models"
	if b.key != "" {
		path += "/" + url.PathEscape(b.model)
	}
	return openAICall(ctx, http.MethodGet, b.base+path, b.key, nil, nil)
}

type chatMessage struct {
	Role    string     `json:"role"`
	Content string     `json:"content"`
	Calls   []chatCall `json:"tool_calls,omitempty"`
	ID      string     `json:"tool_call_id,omitempty"`
}

type chatCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name string `json:"name"`
		Args string `json:"arguments"` // JSON in a string
	} `json:"function"`
}

func (b *chatBrain) Next(ctx context.Context, msgs []Message, commands []Command) (Message, error) {
	body := map[string]any{"model": b.model}
	if b.effort != "" {
		body["reasoning_effort"] = b.effort
	}

	list := make([]chatMessage, len(msgs))
	for i, m := range msgs {
		list[i] = chatMessage{Role: m.Role, Content: m.Text, ID: m.ID}
		for _, c := range m.Calls {
			call := chatCall{ID: c.ID, Type: "function"}
			call.Function.Name, call.Function.Args = c.Name, string(c.Args)
			list[i].Calls = append(list[i].Calls, call)
		}
	}
	body["messages"] = list

	var tools []any
	for _, c := range commands {
		tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
			"name": c.Name, "description": c.Description, "parameters": c.params(),
		}})
	}
	if tools != nil {
		body["tools"] = tools
	}

	var got struct {
		Choices []struct {
			Message struct {
				Content string     // null when it runs commands
				Calls   []chatCall `json:"tool_calls"`
			}
		}
	}
	if err := openAICall(ctx, http.MethodPost, b.base+"/chat/completions", b.key, body, &got); err != nil {
		return Message{}, err
	}
	if len(got.Choices) == 0 {
		return Message{}, errors.New("the model that picks the commands gave no answer")
	}

	m := got.Choices[0].Message
	out := Message{Role: "assistant", Text: strings.TrimSpace(m.Content)}
	for _, c := range m.Calls {
		out.Calls = append(out.Calls, CommandCall{c.ID, c.Function.Name, json.RawMessage(c.Function.Args)})
	}
	return out, nil
}
