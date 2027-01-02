package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/BurntSushi/toml"
)

// VoiceConfig is [voice] in the hub's own config.toml: how you talk with
// Hagos in a call (internal/voice). The keys of the services are not here:
// `hagos phone voice key` keeps them.
type VoiceConfig struct {
	Provider       string `toml:"provider,omitempty"`        // what you talk with: see voice.Providers
	Model          string `toml:"model,omitempty"`           // its model; "" for the provider's own
	Voice          string `toml:"voice,omitempty"`           // its voice, by name; "" for the provider's own
	Language       string `toml:"language,omitempty"`        // like "Norwegian"; "" follows you
	Brain          string `toml:"brain,omitempty"`           // the model that picks the commands
	BrainURL       string `toml:"brain_url,omitempty"`       // where it runs: a server with OpenAI's chat completions API
	MonthlyMinutes int    `toml:"monthly_minutes,omitempty"` // how long you can talk each month
}

// DefaultVoice is [voice] before any file is applied.
func DefaultVoice() VoiceConfig {
	return VoiceConfig{
		Provider:       "gpt-live",
		Brain:          "gpt-6-luna",
		BrainURL:       "https://api.openai.com/v1",
		MonthlyMinutes: 300,
	}
}

// applyVoice reads [voice]. Only the hub's own config.toml can have it: a
// repo, or the hub's config on another machine, must not choose who hears
// you.
func (c *Config) applyVoice(md toml.MetaData, p toml.Primitive) error {
	if c.layer == "hub" {
		return nil
	}
	if c.layer != "own" || c.table != "" {
		return errors.New("put [voice] at the top level of the home config")
	}

	var keys map[string]toml.Primitive
	if err := md.PrimitiveDecode(p, &keys); err != nil {
		return fmt.Errorf("voice: %w", err)
	}
	known := map[string]bool{"provider": true, "model": true, "voice": true, "language": true, "brain": true, "brain_url": true, "monthly_minutes": true}
	for _, k := range SortedKeys(keys) {
		if !known[k] {
			return fmt.Errorf("voice: unknown key %q", k)
		}
	}

	if err := md.PrimitiveDecode(p, &c.Voice); err != nil {
		return fmt.Errorf("voice: %w", err)
	}
	return c.Voice.check()
}

func (v VoiceConfig) check() error {
	u, err := url.Parse(v.BrainURL)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil || u.RawQuery != "" {
		return errors.New("voice: brain_url must be an address like https://api.openai.com/v1 or http://localhost:8080/v1")
	}
	if strings.TrimSpace(v.Provider) == "" || strings.TrimSpace(v.Brain) == "" {
		return errors.New("voice: provider and brain cannot be empty; remove the key for the default")
	}
	if v.MonthlyMinutes < 1 {
		return errors.New("voice: monthly_minutes must be 1 or more; to turn calls off, run hagos phone voice off")
	}
	return nil
}

// formatVoice prints [voice] for Format: nothing when nobody changed it.
func formatVoice(v VoiceConfig) string {
	if v == DefaultVoice() {
		return ""
	}

	var b strings.Builder
	b.WriteString("\n[voice]\n")
	for _, kv := range [][2]string{
		{"provider", v.Provider}, {"model", v.Model}, {"voice", v.Voice}, {"language", v.Language},
		{"brain", v.Brain}, {"brain_url", v.BrainURL},
	} {
		if kv[1] != "" {
			fmt.Fprintf(&b, "%s = %s\n", kv[0], TOMLString(kv[1]))
		}
	}
	fmt.Fprintf(&b, "monthly_minutes = %d\n", v.MonthlyMinutes)
	return b.String()
}
