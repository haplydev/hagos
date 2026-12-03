package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/fleet"
	"github.com/hanse/agentctl/internal/mux"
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
	others, _ := fleet.Reachable(fleet.RemoteMachines(a.cfg), watchServiceRunning())
	remoteCh := make(chan []fleet.MachineResult[[]fleet.ListRow], 1)
	go func() { remoteCh <- fleet.EachMachine(others, 6*time.Second, fleet.FetchRows) }()

	agents, err := a.h.Agents()
	if err != nil {
		return err
	}
	wss, _ := a.h.Workspaces()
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
		fmt.Printf("%d more waiting. Run agentctl next again for the next one.\n", len(list)-1)
	}
	if a.h.Name() == "herdr" && os.Getenv("HERDR_ENV") != "1" {
		fmt.Println("Run `herdr` to see it.")
	}
	return nil
}
