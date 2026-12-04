package config

// DigestConfig is [digest]: each morning the watch service sends you a
// summary of what changed in your repos since the last one.
type DigestConfig struct {
	At    []string `toml:"at,omitempty"`    // times of day (default ["07:00"])
	Days  []string `toml:"days,omitempty"`  // the days it is sent (default: every day)
	Repos []string `toml:"repos,omitempty"` // only these repos (default: every repo agentctl finds)
	Model string   `toml:"model,omitempty"` // the Claude model that writes it (default sonnet)
}

// Check validates the digest schedule.
func (d DigestConfig) Check() error {
	return d.Schedule().Check()
}

// Schedule is the digest's times as a loop's, so it runs on the same rules.
func (d DigestConfig) Schedule() LoopConfig {
	at := d.At
	if len(at) == 0 {
		at = []string{"07:00"}
	}
	return LoopConfig{At: at, Days: d.Days}
}

// ModelName returns the configured Claude model or "sonnet".
func (d DigestConfig) ModelName() string { return FirstNonEmpty(d.Model, "sonnet") }
