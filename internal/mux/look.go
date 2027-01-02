package mux

import (
	"sync"
	"time"
)

// LookRetry is how long a Snapshotter waits before retrying Looker.Look
// after it failed while individual calls worked (an older Herdr without
// `herdr api snapshot`).
const LookRetry = 10 * time.Minute

// Snapshotter reads what a Mux has open in one Look() call when the backend
// implements Looker, falling back to individual calls for backends (or older
// Herdr builds) that do not. Safe for concurrent use; a nil Snapshotter
// tries Looker.Look on every call without caching fallback state.
type Snapshotter struct {
	mu         sync.Mutex
	eachFrom   time.Time
	warned     bool
	OnFallback func(err error)
}

func (s *Snapshotter) canTryLook(now time.Time) bool {
	if s == nil {
		return true
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eachFrom.IsZero() || now.Sub(s.eachFrom) >= LookRetry
}

// NoteFallback records that Looker.Look failed with err while individual
// calls succeeded, so Try skips Looker.Look for LookRetry. Only Herdr backs
// off (an older herdr without `api snapshot`); other backends run the same
// call for Look and Agents, so a transient failure retries Look next time.
func (s *Snapshotter) NoteFallback(h Mux, err error) {
	if s == nil || err == nil || h == nil || h.Name() != "herdr" {
		return
	}

	s.mu.Lock()
	s.eachFrom = time.Now()
	var notify func(error)
	if !s.warned && s.OnFallback != nil {
		s.warned = true
		notify = s.OnFallback
	}
	s.mu.Unlock()

	if notify != nil {
		notify(err)
	}
}

// Try attempts a single Looker.Look call if h implements Looker and is not in
// fallback backoff. On success it returns (&look, nil). If Looker.Look fails
// it returns (nil, err); the caller should fall back to individual calls and
// call NoteFallback(h, err) if those succeed. If h is not a Looker or is in
// fallback backoff it returns (nil, nil).
func (s *Snapshotter) Try(h Mux) (*Look, error) {
	l, ok := h.(Looker)
	if !ok || !s.canTryLook(time.Now()) {
		return nil, nil
	}

	look, err := l.Look()
	if err != nil {
		return nil, err
	}
	return &look, nil
}

// Look reads agents, workspaces and the tabs of linked worktrees that have
// an agent, in one Looker.Look call when supported.
func (s *Snapshotter) Look(h Mux) (Look, error) {
	look, failedLook := s.Try(h)
	if look != nil {
		look.Tabs = FilterTabs(look.Tabs, WorktreesWithAgent(look.Workspaces, look.Agents))
		return *look, nil
	}

	agents, err := h.Agents()
	if err != nil {
		return Look{}, err
	}
	s.NoteFallback(h, failedLook)

	wss, err := h.Workspaces()
	if err != nil {
		return Look{}, err
	}
	return Look{Agents: agents, Workspaces: wss, Tabs: WorktreeTabs(h, wss, agents)}, nil
}

// WorktreesWithAgent returns the IDs of linked worktree workspaces (not main
// checkouts) that have at least one agent.
func WorktreesWithAgent(wss []Workspace, agents []Agent) map[string]bool {
	hasAgent := map[string]bool{}
	for _, ag := range agents {
		hasAgent[ag.WorkspaceID] = true
	}

	ids := map[string]bool{}
	for _, w := range wss {
		if w.Worktree != nil && w.Worktree.IsLinked && hasAgent[w.WorkspaceID] {
			ids[w.WorkspaceID] = true
		}
	}
	return ids
}

// FilterTabs returns a new slice containing only the tabs whose WorkspaceID
// is in ids.
func FilterTabs(tabs []Tab, ids map[string]bool) []Tab {
	var out []Tab
	for _, tab := range tabs {
		if ids[tab.WorkspaceID] {
			out = append(out, tab)
		}
	}
	return out
}

// WorktreeTabs reads the tabs of each linked worktree workspace that has an agent.
func WorktreeTabs(h Mux, wss []Workspace, agents []Agent) []Tab {
	ids := WorktreesWithAgent(wss, agents)
	var all []Tab
	for _, w := range wss {
		if !ids[w.WorkspaceID] {
			continue
		}
		tabs, _ := h.Tabs(w.WorkspaceID)
		for _, tab := range tabs {
			if tab.WorkspaceID == "" {
				tab.WorkspaceID = w.WorkspaceID
			}
			all = append(all, tab)
		}
	}
	return all
}

// ReviewTabs returns the IDs of all "review" tabs in tabs.
func ReviewTabs(tabs []Tab) map[string]bool {
	ids := map[string]bool{}
	for _, tab := range tabs {
		if tab.Label == "review" {
			ids[tab.TabID] = true
		}
	}
	return ids
}

// WorktreeReviewTabs returns the IDs of "review" tabs in linked worktree
// workspaces that have an agent.
func WorktreeReviewTabs(wss []Workspace, agents []Agent, tabs []Tab) map[string]bool {
	ids := WorktreesWithAgent(wss, agents)
	out := map[string]bool{}
	for _, tab := range tabs {
		if tab.Label == "review" && ids[tab.WorkspaceID] {
			out[tab.TabID] = true
		}
	}
	return out
}
