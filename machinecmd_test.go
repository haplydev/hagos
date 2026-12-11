package main

import (
	"errors"
	"reflect"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/phone"
)

// machineRow is what machine list prints and the Mac app shows.
func TestMachineRow(t *testing.T) {
	cfg := config.MachineConfig{MaxAgents: 4, MaxWorking: 2, Group: "g"}
	info := &fleet.NodeInfo{Agents: 3, Working: 1, Load: 1.5, CPUs: 8, Version: "v1", Watch: true, Via: "api",
		Repos: []fleet.NodeRepo{{Name: "hagos"}, {Name: "site"}}}
	for _, tt := range []struct {
		name string
		res  fleet.MachineResult[*fleet.NodeInfo]
		want phone.MachineRow
	}{
		{"online", fleet.MachineResult[*fleet.NodeInfo]{Machine: fleet.Machine{Name: "vm-1", Cfg: cfg}, Val: info},
			phone.MachineRow{Name: "vm-1", Group: "g", Status: "online", Via: "api", Agents: 3, Working: 1, MaxAgents: 4, MaxWorking: 2,
				Load: 1.5, CPUs: 8, Version: "v1", Repos: []string{"hagos", "site"}}},
		{"offline", fleet.MachineResult[*fleet.NodeInfo]{Machine: fleet.Machine{Name: "vm-2"}, Err: errors.New("timeout")},
			phone.MachineRow{Name: "vm-2", Status: "offline", Repos: []string{}}},
		{"needs sync", fleet.MachineResult[*fleet.NodeInfo]{Machine: fleet.Machine{Name: "vm-3"}, Err: errors.New("run hagos machine sync vm-3")},
			phone.MachineRow{Name: "vm-3", Status: "needs sync", Repos: []string{}}},
		{"no watch", fleet.MachineResult[*fleet.NodeInfo]{Machine: fleet.Machine{Name: "vm-4"}, Val: &fleet.NodeInfo{Version: "v1"}},
			phone.MachineRow{Name: "vm-4", Status: "no watch", Version: "v1", Repos: []string{}}},
		{"this one needs no watch", fleet.MachineResult[*fleet.NodeInfo]{Machine: fleet.Machine{Name: "mac", Local: true}, Val: &fleet.NodeInfo{}},
			phone.MachineRow{Name: "mac", Local: true, Status: "online", Repos: []string{}}},
	} {
		if got := machineRow(tt.res); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tt.name, got, tt.want)
		}
	}
}
