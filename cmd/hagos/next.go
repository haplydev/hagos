package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/mux"
)

// waiting is an agent that needs you, here or on another machine.
type waiting struct {
	key      string // what the last pick is remembered by
	status   string
	label    string
	desc     string
	local    *mux.Agent
	m        fleet.Machine // another machine (Name != "")
	name     string        // its worktree there
	order    int
	focused  bool
	priority int
}

// next focuses the next agent that needs you: first the ones waiting for
// input, then the ones that finished, this machine's before the others'.
// Running it again moves on to the one after, so you can work through them
// like an inbox.
func (a *app) next() error {
	remoteCh := make(chan []fleet.MachineResult[[]fleet.ListRow], 1)
	go func() { remoteCh <- fleet.RowsOf(fleet.RemoteMachines(a.cfg), 6*time.Second) }()

	var agents []mux.Agent
	var wss []mux.Workspace
	if look, failedLook := a.looker.Try(a.h); look != nil {
		agents, wss = look.Agents, look.Workspaces
	} else {
		var err error
		agents, err = a.h.Agents()
		if err != nil {
			return err
		}
		a.looker.NoteFallback(a.h, failedLook)
		wss, _ = a.h.Workspaces()
	}
	order, labels := map[string]int{}, map[string]string{}
	for i, w := range wss {
		order[w.WorkspaceID], labels[w.WorkspaceID] = i, w.Label
	}
	priority := map[string]int{"blocked": 0, "done": 1}

	var list []waiting
	working := 0
	for _, ag := range agents {
		if p, ok := priority[ag.AgentStatus]; ok {
			list = append(list, waiting{key: "|" + ag.PaneID, status: ag.AgentStatus, priority: p, local: &ag,
				label: config.FirstNonEmpty(labels[ag.WorkspaceID], ag.Name, ag.PaneID), desc: describeWork(ag.Kind, ag.Title, ag.Cwd),
				order: order[ag.WorkspaceID], focused: ag.Focused})
		} else if ag.AgentStatus == "working" {
			working++
		}
	}
	for i, res := range <-remoteCh {
		for j, r := range res.Val {
			if p, ok := priority[r.Status]; ok && res.Err == nil {
				list = append(list, waiting{key: res.Machine.Name + "|" + r.Pane, status: r.Status, priority: p, m: res.Machine, name: r.Name,
					label: r.Name + "@" + res.Machine.Name, desc: r.Description, order: 1000*(i+1) + j})
			} else if r.Status == "working" {
				working++
			}
		}
	}
	if len(list) == 0 {
		fmt.Printf("Nothing needs you right now (%d working).\n", working)
		return nil
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].priority != list[j].priority {
			return list[i].priority < list[j].priority
		}
		return list[i].order < list[j].order
	})

	// Start after the one you are looking at, or else after the last pick,
	// so repeated runs cycle.
	lastFile := filepath.Join(config.StateDir(), "next-last")
	last, _ := os.ReadFile(lastFile)
	pick := list[0]
	start := -1
	for i, w := range list {
		if w.focused {
			start = i
		}
	}
	if start < 0 {
		for i, w := range list {
			if w.key == string(last) {
				start = i
			}
		}
	}
	if start >= 0 {
		pick = list[(start+1)%len(list)]
	}
	if pick.local != nil {
		if err := a.h.Focus(pick.local.WorkspaceID, pick.local.TabID); err != nil {
			return err
		}
	} else if err := pick.m.Run("go", pick.name); err != nil {
		return err
	}
	_ = os.MkdirAll(config.StateDir(), 0o755)
	_ = os.WriteFile(lastFile, []byte(pick.key), 0o644)

	what := "needs your input"
	if pick.status == "done" {
		what = "is done"
	}
	fmt.Printf("%s %s", pick.label, what)
	if pick.desc != "" && pick.desc != "-" {
		fmt.Printf(" · %s", pick.desc)
	}
	fmt.Println()
	if len(list) > 1 {
		fmt.Printf("%d more waiting. Run hagos next again for the next one.\n", len(list)-1)
	}
	if hint := attachHint(a.h); hint != "" {
		fmt.Println(hint)
	}
	return nil
}
