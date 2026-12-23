package config

import "fmt"

// DefaultMaxLoad is max_load when it is not set. At 1 all CPUs are busy, as
// one agent's test run can make them; over 2, as much again waits for a CPU.
const DefaultMaxLoad = 2.0

// MachineConfig is one [machines.<label>] section.
type MachineConfig struct {
	Group     string `toml:"group,omitempty"`      // --on <group> picks among these
	Account   string `toml:"account,omitempty"`    // the Claude account it is logged in to
	MaxAgents int    `toml:"max_agents,omitempty"` // placement stops here (0: no limit)
	// MaxWorking stops placement while this many agents work (0: no limit).
	// Idle and done agents leave room.
	MaxWorking int `toml:"max_working,omitempty"`
	// MaxLoad stops placement while the machine's load per CPU (the
	// 1-minute average) is over this, also when it is under max_agents and
	// max_working. nil: DefaultMaxLoad; 0: the load does not matter.
	MaxLoad *float64 `toml:"max_load,omitempty"`
	Sleeps  bool     `toml:"sleeps,omitempty"`  // a laptop: picked last
	Repos   []string `toml:"repos,omitempty"`   // repos it takes (default: all it has)
	Target  string   `toml:"target,omitempty"`  // ssh target (machine add writes it; else herdr's)
	Session string   `toml:"session,omitempty"` // herdr session there (default: default)
}

// Limited tells whether the machine has max_agents or max_working.
func (mc MachineConfig) Limited() bool { return mc.MaxAgents > 0 || mc.MaxWorking > 0 }

// Paced tells whether the queue starts one thing a minute on the machine: it
// has a limit, and a new agent does not count for max_working or max_load at
// once.
func (mc MachineConfig) Paced() bool { return mc.Limited() || mc.LoadLimit() > 0 }

// LoadLimit is the load per CPU over which the machine gets no new work (0:
// no limit).
func (mc MachineConfig) LoadLimit() float64 {
	if mc.MaxLoad == nil {
		return DefaultMaxLoad
	}
	return *mc.MaxLoad
}

// CheckMaxLoad says what is wrong with load as a max_load, if anything.
func CheckMaxLoad(load float64) error {
	if load >= 0 && load <= 1000 { // not so for nan
		return nil
	}
	return fmt.Errorf("%g is not a load per CPU: use a number like 1.5, or 0 when the load does not matter", load)
}
