package config

// MachineConfig is one [machines.<label>] section.
type MachineConfig struct {
	Group     string `toml:"group,omitempty"`      // --on <group> picks among these
	Account   string `toml:"account,omitempty"`    // the Claude account it is logged in to
	MaxAgents int    `toml:"max_agents,omitempty"` // placement stops here (0: no limit)
	// MaxWorking stops placement while this many agents work (0: no limit).
	// Idle and done agents leave room.
	MaxWorking int      `toml:"max_working,omitempty"`
	Sleeps     bool     `toml:"sleeps,omitempty"`  // a laptop: picked last
	Repos      []string `toml:"repos,omitempty"`   // repos it takes (default: all it has)
	Target     string   `toml:"target,omitempty"`  // ssh target (machine add writes it; else herdr's)
	Session    string   `toml:"session,omitempty"` // herdr session there (default: default)
}

// Limited tells whether the machine has max_agents or max_working.
func (mc MachineConfig) Limited() bool { return mc.MaxAgents > 0 || mc.MaxWorking > 0 }
