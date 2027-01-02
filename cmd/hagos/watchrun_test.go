package main

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/mux"
)

// eventually waits until ok, 5 seconds at most.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// A part that panics runs again on its next turn, and a part that hangs
// holds up nobody else.
func TestEveryIsolatesParts(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var panics, others atomic.Int32
	hang := make(chan struct{})
	every(ctx, "panics", time.Millisecond, func() {
		panics.Add(1)
		panic("boom")
	})
	every(ctx, "hangs", time.Millisecond, func() { <-hang })
	every(ctx, "other", time.Millisecond, func() { others.Add(1) })
	eventually(t, "the panicking part to run again", func() bool { return panics.Load() >= 3 })
	eventually(t, "the other part to run beside the one that hangs", func() bool { return others.Load() >= 3 })

	// A stop waits for the parts, but not for ever for one that hangs.
	cancel()
	if background.wait(50 * time.Millisecond) {
		t.Error("the stop did not wait for the part that hangs")
	}
	close(hang)
	if !background.wait(5 * time.Second) {
		t.Fatal("the parts did not stop")
	}
	n := others.Load()
	time.Sleep(20 * time.Millisecond)
	if others.Load() != n {
		t.Error("a part ran after the stop")
	}
}

func TestReviewAuthorPane(t *testing.T) {
	agents := []mux.Agent{
		{WorkspaceID: "work", TabID: "review", PaneID: "hidden"},
		{WorkspaceID: "other", TabID: "main", PaneID: "wrong"},
		{WorkspaceID: "work", TabID: "main", PaneID: "author"},
	}
	tabs := map[string]bool{"review": true}
	if reviewAuthorPane("work", agents, tabs) != "author" || reviewAuthorPane("work", agents[:2], tabs) != "" {
		t.Fatal("review did not open the visible author or fall back to the hub")
	}
}

// A wake runs onWake at once, between the runs of fn, never beside them.
func TestEveryOrWake(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		background.wait(5 * time.Second)
	}()
	q := newReviewQueue()
	var mu sync.Mutex
	var running bool
	var woken atomic.Int32
	enter := func() {
		mu.Lock()
		defer mu.Unlock()
		if running {
			t.Error("onWake and fn ran at the same time")
		}
		running = true
	}
	leave := func() {
		mu.Lock()
		running = false
		mu.Unlock()
	}
	everyOr(ctx, "reviews", time.Hour, q.wake, func() {
		enter()
		defer leave()
		for _, review := range q.take() {
			if review.pane != "pane-"+review.label {
				t.Error("review lost its phone destination")
			}
			woken.Add(1)
		}
	}, func() {})
	// add never waits, also with a wake already pending.
	w := mux.Workspace{WorkspaceID: "w1"}
	q.add(w, "a", "pane-a")
	q.add(w, "b", "pane-b")
	q.add(w, "c", "pane-c")
	eventually(t, "the three finished reviews", func() bool { return woken.Load() == 3 })
}

// markUnpushed works on the tabs the watch loop read, and renames only the
// author's tab.
func TestMarkUnpushedUsesTabs(t *testing.T) {
	m := &renameMux{}
	a := &app{h: m}
	dir := t.TempDir()
	wss := []mux.Workspace{{WorkspaceID: "w1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: dir, IsLinked: true}}}
	agents := []mux.Agent{{TabID: "w1:t1", WorkspaceID: "w1"}, {TabID: "w1:t2", WorkspaceID: "w1"}}
	tabs := []mux.Tab{
		{TabID: "w1:t1", WorkspaceID: "w1", Label: "eng-1 ⇡2"}, // no commits to push in dir: the mark goes
		{TabID: "w1:t2", WorkspaceID: "w1", Label: "review ⇡2"},
	}
	a.markUnpushed(wss, agents, tabs, reviewTabsOf([]mux.Tab{{TabID: "w1:t2", Label: "review"}}))
	if len(m.renamed) != 1 || m.renamed[0] != "w1:t1=eng-1" {
		t.Errorf("renamed = %q", m.renamed)
	}
}

type renameMux struct {
	mux.Mux
	renamed []string
}

func (m *renameMux) TabRename(tabID, label string) error {
	m.renamed = append(m.renamed, tabID+"="+label)
	return nil
}
