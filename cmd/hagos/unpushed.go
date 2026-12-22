package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// The watch service puts "⇡N" on an agent's tab while its branch has commits
// that are not on origin yet, so you do not merge the PR without them.

const unpushedMark = " ⇡"

// unpushed counts the commits on the branch that origin's copy of it does not
// have. A branch that was never pushed counts as 0: it has no PR yet.
func unpushed(dir, branch string) int {
	if branch == "" {
		return 0
	}
	n, err := git.Run(dir, "rev-list", "--count", "refs/remotes/origin/"+branch+"..HEAD")
	if err != nil {
		return 0
	}
	c, _ := strconv.Atoi(n)
	return c
}

// unpushedLabel is the tab label with the mark for n commits (none for 0).
func unpushedLabel(label string, n int) string {
	if i := strings.Index(label, unpushedMark); i >= 0 {
		label = label[:i]
	}
	if n > 0 {
		label += fmt.Sprintf("%s%d", unpushedMark, n)
	}
	return label
}

// markUnpushed updates the mark on the tab of every author agent in a
// worktree. tabs are the tabs of the worktrees with an agent.
func (a *app) markUnpushed(wss []mux.Workspace, agents []mux.Agent, tabs []mux.Tab, reviewTabs map[string]bool) {
	agentTabs := map[string]bool{}
	for _, ag := range agents {
		if !reviewTabs[ag.TabID] {
			agentTabs[ag.TabID] = true
		}
	}
	byWS := map[string][]mux.Tab{}
	for _, tab := range tabs {
		byWS[tab.WorkspaceID] = append(byWS[tab.WorkspaceID], tab)
	}
	for _, w := range wss {
		if w.Worktree == nil || !w.Worktree.IsLinked {
			continue
		}
		n := -1 // counted when the workspace has an agent tab
		for _, tab := range byWS[w.WorkspaceID] {
			if !agentTabs[tab.TabID] {
				continue
			}
			if n < 0 {
				branch, _ := git.Run(w.Worktree.CheckoutPath, "symbolic-ref", "--quiet", "--short", "HEAD")
				n = unpushed(w.Worktree.CheckoutPath, branch)
			}
			if want := unpushedLabel(tab.Label, n); want != tab.Label {
				_ = a.h.TabRename(tab.TabID, want)
			}
		}
	}
}
