package main

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/loop"
)

func TestPhoneQueuePriority(t *testing.T) {
	log := fakeStarts(t)
	setLoad(t, 0)
	writeHomeConfig(t, "[machines.local]\nmax_working = 1\n")
	for _, task := range []string{"one", "two", "three"} {
		it := &queueItem{Added: time.Now(), Repo: "app", Task: task, Job: "j" + task, Args: []string{"--", task}}
		if _, err := addToQueue(it); err != nil {
			t.Fatal(err)
		}
	}
	first := testQueue(t)
	third := first.find(3)
	qr := &queueRunner{a: &app{h: agentsMux{}}}

	if _, err := changePhoneQueue(3, "up", third.phoneVersion(false), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := changePhoneQueue(3, "up", third.phoneVersion(false), ""); err == nil {
		t.Fatal("a retried tap moved the task again")
	}
	if qr.start(first.find(1), fleet.Placement{}) {
		t.Fatal("claimed work using the old order")
	}
	if got := testQueue(t).Items; got[0].ID != 1 || got[1].ID != 3 || got[2].ID != 2 {
		t.Fatalf("up: %v", got)
	}

	if _, err := changePhoneQueue(3, "down", testQueue(t).find(3).phoneVersion(false), ""); err != nil {
		t.Fatal(err)
	}
	if got := testQueue(t).Items[2].ID; got != 3 {
		t.Fatalf("down: last is #%d", got)
	}
	if _, err := changePhoneQueue(3, "front", testQueue(t).find(3).phoneVersion(false), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := addToQueue(&queueItem{Added: time.Now(), Task: "four"}); err != nil {
		t.Fatal(err)
	}

	items, err := phoneQueue()
	if err != nil || len(items) != 4 || items[0].ID != 3 || items[1].ID != 1 || items[2].ID != 2 || items[3].ID != 4 || !items[0].Added.Equal(third.Added) {
		t.Fatalf("front then append: %+v, %v", items, err)
	}
	qr.startNext()
	out, err := os.ReadFile(log)
	if err != nil || !strings.Contains(string(out), "--job jthree ") || !strings.Contains(string(out), "-- three") || testQueue(t).find(3) != nil {
		t.Fatalf("start in priority order: %q, %v", out, err)
	}
}

func TestPhoneQueueEditAndRemoveAfterMove(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for _, task := range []string{"one", "two", "three"} {
		if _, err := addToQueue(&queueItem{Added: time.Now(), Task: task, Args: []string{"--", task}}); err != nil {
			t.Fatal(err)
		}
	}
	seen, err := phoneQueue()
	if err != nil || len(seen) != 3 {
		t.Fatalf("queue: %+v, %v", seen, err)
	}

	// Another phone moves #3 while the editor for #1 and the removal
	// confirmation for #2 are open.
	if _, err := changePhoneQueue(3, "front", seen[2].Version, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := changePhoneQueue(1, "down", seen[0].Version, ""); err == nil {
		t.Fatal("moved a task using the old order")
	}
	if _, err := changePhoneQueue(1, "edit", seen[0].Version, "updated"); err != nil {
		t.Errorf("save after move: %v", err)
	}
	if _, err := changePhoneQueue(2, "remove", seen[1].Version, ""); err != nil {
		t.Errorf("remove after move: %v", err)
	}
	if _, err := changePhoneQueue(1, "remove", seen[0].Version, ""); err == nil {
		t.Fatal("removed the edited prompt using its old version")
	}

	got, err := phoneQueue()
	if err != nil || len(got) != 2 || got[0].ID != 3 || got[1].ID != 1 || got[1].Task != "updated" {
		t.Fatalf("queue after edit and removal: %+v, %v", got, err)
	}
}

func TestPhoneQueueChangeWhileAnotherPieceWaits(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	first := ot.after("button=merged")
	seen, err := phoneQueue()
	if err != nil || len(seen) != 1 || !seen[0].Editable || seen[0].Needed {
		t.Fatalf("first piece: %+v, %v", seen, err)
	}

	// The editor and removal confirmation opened before #2 needed #1.
	ot.after("1=merged")
	if _, err := changePhoneQueue(1, "remove", seen[0].Version, ""); err == nil {
		t.Fatal("removed a piece without warning about its new dependent")
	}
	if _, err := changePhoneQueue(1, "edit", seen[0].Version, "use the new button"); err != nil {
		t.Fatal(err)
	}
	seen, err = phoneQueue()
	if err != nil || len(seen) != 2 || !seen[0].Needed || seen[0].Task != "use the new button" {
		t.Fatalf("dependent piece: %+v, %v", seen, err)
	}

	// Now #2 waits for a different piece. Only the removal warning changed.
	ot.must("after", "2", "button=merged")
	if _, err := changePhoneQueue(1, "remove", seen[0].Version, ""); err == nil {
		t.Fatal("accepted a stale removal warning")
	}
	if _, err := changePhoneQueue(1, "down", seen[0].Version, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := changePhoneQueue(1, "edit", seen[0].Version, "style the button"); err != nil {
		t.Fatal(err)
	}

	got := testQueue(t).find(1)
	if got == nil || got.Task != "style the button" || got.Job != first.Job || !reflect.DeepEqual(got.After, first.After) {
		t.Fatalf("edited piece: %+v", got)
	}
}

func TestPhoneQueueEdit(t *testing.T) {
	log := fakeStarts(t)
	setLoad(t, 0)
	const task = "do this"
	flags := []string{"--label", "why=this", "--ship", "--attach", "/tmp/this", "-m", "this"}
	argv := append([]string{"do"}, flags...)
	it := &queueItem{Added: time.Now(), Repo: "app", Job: "job", Task: task, Args: append(argv, "this")}
	if _, err := addToQueue(it); err != nil {
		t.Fatal(err)
	}
	old := testQueue(t).find(1)
	v := old.phoneVersion(false)

	for _, invalid := range []string{"destroy", "version", "__migrate", "ENG-123", "https://hagos.invalid/test/run"} {
		if _, err := changePhoneQueue(1, "edit", v, invalid); err == nil {
			t.Fatalf("edited prompt to %q", invalid)
		}
	}
	const text = "--on remote\ncheck 'quotes' and $(whoami)"
	if _, err := changePhoneQueue(1, "edit", v, text); err != nil {
		t.Fatal(err)
	}
	if _, err := changePhoneQueue(1, "edit", v, "lost change"); err == nil {
		t.Fatal("stale edit replaced the prompt")
	}
	got := testQueue(t).find(1)
	if !slices.Equal(got.Args, append(flags, "--", text)) || got.Task != text || got.Job != it.Job || got.Repo != it.Repo || !got.Added.Equal(it.Added) {
		t.Fatalf("edit lost start options: %+v", got)
	}
	o, err := parseArgs(got.nowArgs(""))
	if err != nil || !slices.Equal(o.args, []string{text}) || o.on != "" || o.model != "this" || o.job != "job" {
		t.Fatalf("manual start: %+v, %v", o, err)
	}
	qr := &queueRunner{a: &app{h: agentsMux{}}}
	if qr.start(old, fleet.Placement{}) {
		t.Fatal("claimed the old prompt")
	}
	qr.startNext()
	if data, err := os.ReadFile(log); err != nil || !strings.Contains(string(data), "--on remote") || strings.Contains(string(data), task) {
		t.Fatalf("watch start: %q, %v", data, err)
	}
}

func TestPhoneQueueRemoval(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	now := time.Now()
	const key = "app/audit"
	if err := loop.Update(func(s *loop.State) {
		e := s.Entry(key)
		e.Due, e.Asked, e.DueAgent = true, 3, loop.Agent{Harness: "codex"}
	}); err != nil {
		t.Fatal(err)
	}
	if err := updateQueue(func(st *queueState) {
		st.Last = 6
		st.Items = []*queueItem{
			{ID: 1, Added: now, Loop: key, Task: "loop audit"},
			{ID: 2, Added: now, Task: "broken", Failed: "missing repo"},
			{ID: 3, Added: now, Task: "starting", Starting: now},
			{ID: 4, Added: now, Task: "https://hagos.invalid/test/run", Args: []string{"--", "https://hagos.invalid/test/run"}, Job: "job"},
			{ID: 5, Added: now, Task: "ENG-123", Args: []string{"ENG-123"}, After: []afterPiece{{Job: "job"}}},
			{ID: 6, Added: now, Task: "a run", Args: []string{"--label=plugin=a", "--", "a run"}},
		}
	}); err != nil {
		t.Fatal(err)
	}

	items, err := phoneQueue()
	if err != nil || len(items) != 6 || !items[3].Needed {
		t.Fatalf("queue: %+v, %v", items, err)
	}
	for _, q := range items {
		if _, err := changePhoneQueue(q.ID, "edit", q.Version, "my task"); err == nil || q.Editable {
			t.Fatalf("edited %+v", q)
		}
	}
	for _, action := range []string{"remove", "front", "down"} {
		if _, err := changePhoneQueue(3, action, items[2].Version, ""); err == nil {
			t.Errorf("%s allowed for a starting task", action)
		}
	}
	if _, err := changePhoneQueue(4, "up", items[3].Version, ""); err != nil {
		t.Fatal(err)
	}
	moved := testQueue(t)
	if moved.Items[0].ID != 4 || moved.Items[3].ID != 1 || !reflect.DeepEqual(moved.find(5).After, []afterPiece{{Job: "job"}}) {
		t.Fatal("move did not skip failed and starting tasks, or changed a dependency")
	}

	// If skipping a run cannot be saved, it must not leave the queue.
	if err := os.Mkdir(loop.File()+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	v := moved.find(1).phoneVersion(false)
	if _, err := changePhoneQueue(1, "remove", v, ""); err == nil || testQueue(t).find(1) == nil || !loop.Load().Entry(key).Due {
		t.Fatal("failed loop removal lost work")
	}
	if err := os.Remove(loop.File() + ".tmp"); err != nil {
		t.Fatal(err)
	}
	if _, err := changePhoneQueue(1, "remove", v, ""); err != nil {
		t.Fatal(err)
	}
	syncLoopQueue(map[string]loop.Def{key: {Name: "audit", Repo: &git.Repo{Name: "app"}}}, nil) // stale tick
	if e := loop.Load().Entry(key); e.Due || e.Asked != 0 || !e.DueAgent.IsZero() || len(testQueue(t).Items) != 5 {
		t.Fatalf("pending runs still there: %+v", e)
	}
	if _, err := changePhoneQueue(2, "remove", moved.find(2).phoneVersion(false), ""); err != nil || testQueue(t).find(2) != nil {
		t.Fatalf("remove failed work: %v", err)
	}
}

func TestPhoneQueueConcurrentEdits(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	it := &queueItem{Added: time.Now(), Task: "original", Args: []string{"--work", "--", "original"}}
	if _, err := addToQueue(it); err != nil {
		t.Fatal(err)
	}

	version := it.phoneVersion(false)
	results := make(chan error, 2)
	for _, text := range []string{"first edit", "second edit"} {
		go func() {
			_, err := changePhoneQueue(it.ID, "edit", version, text)
			results <- err
		}()
	}

	if a, b := <-results, <-results; (a == nil) == (b == nil) {
		t.Fatalf("want one saved edit and one conflict, got %v and %v", a, b)
	}
	got := testQueue(t).find(it.ID)
	if got.Task == it.Task || !slices.Equal(got.Args, []string{"--work", "--", got.Task}) {
		t.Fatalf("inconsistent prompt: %+v", got)
	}
}

func TestPhoneQueueReusedNumber(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	old := &queueItem{Added: time.Now(), Task: "same"}
	if _, err := addToQueue(old); err != nil {
		t.Fatal(err)
	}
	v := old.phoneVersion(false)
	if _, err := changePhoneQueue(1, "remove", v, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := addToQueue(&queueItem{Added: old.Added.Add(time.Second), Task: old.Task}); err != nil {
		t.Fatal(err)
	}

	if _, err := changePhoneQueue(1, "remove", v, ""); err == nil {
		t.Fatal("removed replacement")
	}
	qr := &queueRunner{}
	if qr.letGo(old, false) || testQueue(t).same(old) != nil {
		t.Fatal("claimed replacement")
	}
}
