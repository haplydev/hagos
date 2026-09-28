package main

import (
	"fmt"
	"os"
	"sort"
)

// next focuses the next agent that needs you: first the ones waiting for
// input, then the ones that finished. Running it again moves on to the one
// after, so you can work through them like an inbox.
func (a *app) next() error {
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

	var waiting []Agent
	working := 0
	for _, ag := range agents {
		if _, ok := priority[ag.AgentStatus]; ok {
			waiting = append(waiting, ag)
		} else if ag.AgentStatus == "working" {
			working++
		}
	}
	if len(waiting) == 0 {
		fmt.Printf("Nothing needs you right now (%d working).\n", working)
		return nil
	}
	sort.SliceStable(waiting, func(i, j int) bool {
		pi, pj := priority[waiting[i].AgentStatus], priority[waiting[j].AgentStatus]
		if pi != pj {
			return pi < pj
		}
		return order[waiting[i].WorkspaceID] < order[waiting[j].WorkspaceID]
	})

	// Start after the one you are looking at, so repeated runs cycle.
	pick := waiting[0]
	for i, ag := range waiting {
		if ag.Focused {
			pick = waiting[(i+1)%len(waiting)]
			break
		}
	}
	if err := a.h.Focus(pick.WorkspaceID, pick.TabID); err != nil {
		return err
	}

	what := "needs your input"
	if pick.AgentStatus == "done" {
		what = "is done"
	}
	name := firstNonEmpty(labels[pick.WorkspaceID], pick.Name, pick.PaneID)
	fmt.Printf("%s %s", name, what)
	if desc := describeWork(pick.Kind, pick.Title, pick.Cwd); desc != "" {
		fmt.Printf(" · %s", desc)
	}
	fmt.Println()
	if len(waiting) > 1 {
		fmt.Printf("%d more waiting. Run agentctl next again for the next one.\n", len(waiting)-1)
	}
	if os.Getenv("HERDR_ENV") != "1" {
		fmt.Println("Run `herdr` to see it.")
	}
	return nil
}
