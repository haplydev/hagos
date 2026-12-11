package phone

import (
	"net/http"
	"sync"
	"time"
)

// MachineRow is one machine as hagos machine list shows it, for GET
// /api/machines.
type MachineRow struct {
	Name       string   `json:"name"`
	Local      bool     `json:"local"`            // this machine
	Member     bool     `json:"member,omitempty"` // joined by itself (hagos node join)
	Group      string   `json:"group,omitempty"`
	Account    string   `json:"account,omitempty"`
	Status     string   `json:"status"` // online, offline, needs sync, no watch
	Via        string   `json:"via"`    // how the hub asks it: api, tunnel, ssh; "" when offline
	Agents     int      `json:"agents"`
	Working    int      `json:"working"`
	MaxAgents  int      `json:"maxAgents"`  // 0: no limit
	MaxWorking int      `json:"maxWorking"` // 0: no limit
	Load       float64  `json:"load"`
	CPUs       int      `json:"cpus"`
	Version    string   `json:"version"`
	Repos      []string `json:"repos"`
}

// machinesTTL is how long the machines are kept: asking each one can take
// up to 8 seconds, and the Mac app asks every few seconds.
const machinesTTL = 10 * time.Second

// machineCache keeps the last answer of Deps.Machines.
type machineCache struct {
	mu   sync.Mutex
	rows []MachineRow
	at   time.Time
	busy bool
	// first makes calls that come before there is an answer wait for one
	// fetch, not each do their own.
	first sync.Mutex
}

// handleMachines gives the machines and how they are. The first call waits
// for them; later ones get what is kept, and an old answer starts a new
// look in the background.
func (rm *Server) handleMachines(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"machines": rm.machineRows()})
}

func (rm *Server) machineRows() []MachineRow {
	if rm.deps.Machines == nil {
		return []MachineRow{}
	}
	c := &rm.machines
	c.mu.Lock()
	if c.rows == nil {
		c.mu.Unlock()
		c.first.Lock()
		c.mu.Lock()
		if c.rows == nil {
			c.mu.Unlock()
			rows := rm.fetchMachines()
			c.mu.Lock()
			c.rows, c.at = rows, time.Now()
		}
		c.first.Unlock()
	} else if time.Since(c.at) > machinesTTL && !c.busy {
		c.busy = true
		go func() {
			rows := rm.fetchMachines()
			c.mu.Lock()
			c.rows, c.at, c.busy = rows, time.Now(), false
			c.mu.Unlock()
		}()
	}
	rows := c.rows
	c.mu.Unlock()
	return rows
}

func (rm *Server) fetchMachines() []MachineRow {
	rows := rm.deps.Machines()
	if rows == nil {
		rows = []MachineRow{}
	}
	return rows
}
