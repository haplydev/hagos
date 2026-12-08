package config

import (
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// PoolConfig is one [pools.<name>] section: machines the hub's watch service
// makes when queued work finds no room, and deletes when they have been idle.
// agentctl knows no cloud: it runs your create and destroy commands, with
// AGENTCTL_NAME (and for create AGENTCTL_HUB and AGENTCTL_JOIN_TOKEN) in
// their environment. See docs/fleet-scale-plan.md, step 5.
type PoolConfig struct {
	Create     string   `toml:"create"`                // makes the machine AGENTCTL_NAME, which joins with the invite
	Destroy    string   `toml:"destroy"`               // deletes the machine AGENTCTL_NAME
	Max        int      `toml:"max"`                   // machines at once; follow what the account may run, not the cloud budget
	Idle       string   `toml:"idle,omitempty"`        // a machine with no agents and no worktrees this long is deleted (default 15m)
	Boot       string   `toml:"boot,omitempty"`        // how long create and join may take before the machine is deleted (default 15m)
	Account    string   `toml:"account,omitempty"`     // its machines are logged in to this account, and get its tokens
	MaxAgents  int      `toml:"max_agents,omitempty"`  // per machine (0: no limit, and then one machine takes all)
	MaxWorking int      `toml:"max_working,omitempty"` // per machine
	Repos      []string `toml:"repos,omitempty"`       // the repos it makes machines for (default: all)
}

// Default times of a pool.
const (
	PoolIdle = 15 * time.Minute
	PoolBoot = 15 * time.Minute
)

// IdleTime is how long a machine of the pool may be idle.
func (p PoolConfig) IdleTime() time.Duration { return poolTime(p.Idle, PoolIdle) }

// BootTime is how long a new machine may take to be there.
func (p PoolConfig) BootTime() time.Duration { return poolTime(p.Boot, PoolBoot) }

func poolTime(s string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d
	}
	return def
}

// checkPool says what is wrong with the pool called name.
func checkPool(name string, p PoolConfig) error {
	if Slugify(name, 30) != name || name == "local" || name == "any" || name == "all" {
		return fmt.Errorf("pools.%s: a pool's name is its group (--on %s) and starts its machines' names: use lower case letters, digits and -, and not local, any or all", name, name)
	}
	if p.Create == "" || p.Destroy == "" {
		return fmt.Errorf("pools.%s: needs create and destroy (the commands that make and delete a machine)", name)
	}
	if p.Max < 1 {
		return fmt.Errorf("pools.%s: max: how many machines at once (at least 1)", name)
	}
	if p.MaxAgents < 0 || p.MaxWorking < 0 {
		return fmt.Errorf("pools.%s: max_agents and max_working cannot be below 0", name)
	}
	for key, s := range map[string]string{"idle": p.Idle, "boot": p.Boot} {
		if s == "" {
			continue
		}
		d, err := time.ParseDuration(s)
		if err != nil || d < 2*time.Minute {
			return fmt.Errorf("pools.%s: %s = %q: a time of at least 2m, like 15m (the watch service looks every 30 seconds)", name, key, s)
		}
	}
	return nil
}

// unknownPoolKey finds a key no pool setting has, like a typo (max_agent).
func unknownPoolKey(md toml.MetaData, p toml.Primitive) error {
	var raw map[string]map[string]toml.Primitive
	if err := md.PrimitiveDecode(p, &raw); err != nil {
		return fmt.Errorf("pools: %w", err)
	}
	known := map[string]bool{}
	t := reflect.TypeFor[PoolConfig]()
	for field := range t.Fields() {
		key, _, _ := strings.Cut(field.Tag.Get("toml"), ",")
		known[key] = true
	}
	for _, name := range SortedKeys(raw) {
		for _, key := range SortedKeys(raw[name]) {
			if !known[key] {
				return fmt.Errorf("pools.%s: unknown key %q", name, key)
			}
		}
	}
	return nil
}
