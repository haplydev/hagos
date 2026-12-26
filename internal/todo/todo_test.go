package todo

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	db, err := DB()
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func add(t *testing.T, db *sql.DB, s Step) Step {
	t.Helper()
	s, _, err := Add(db, s)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func ids(steps []Step) []int {
	var out []int
	for _, s := range steps {
		out = append(out, s.ID)
	}
	return out
}

func wantList(t *testing.T, db *sql.DB, all bool, want ...int) {
	t.Helper()
	list, err := List(db, all)
	if err != nil || !slices.Equal(ids(list), want) {
		t.Errorf("List(all %v) = %v, %v; want %v", all, ids(list), err, want)
	}
}

func wantHolding(t *testing.T, db *sql.DB, path, url string, want ...int) {
	t.Helper()
	steps, err := Holding(db, path, url)
	if err != nil || !slices.Equal(ids(steps), want) {
		t.Errorf("Holding(%s, %s) = %v, %v; want %v", path, url, ids(steps), err, want)
	}
}

func TestAddAndList(t *testing.T) {
	db := testDB(t)
	wantList(t, db, false)

	one := add(t, db, Step{Text: "  run the workflow\r\nTag on main\n", Repo: "me/app", Name: "eng-1", Path: "/w/eng-1"})
	if one.Text != "run the workflow\nTag on main" || one.Created.IsZero() || one.BeforeMerge {
		t.Errorf("Add = %+v", one)
	}
	add(t, db, Step{Text: "make a key", Path: "/w/eng-1", BeforeMerge: true})
	add(t, db, Step{Text: "call the bank"})
	wantList(t, db, false, 2, 3, 1) // what holds a merge first, then the newest

	for name, text := range map[string]string{"empty": " \n", "too long": strings.Repeat("x", MaxText+1), "not text": "a\xff"} {
		if _, _, err := Add(db, Step{Text: text}); err == nil {
			t.Errorf("a step that is %s is saved", name)
		}
	}
}

// An agent that runs the command again adds nothing, but can change its mind.
func TestAddTwice(t *testing.T) {
	db := testDB(t)
	step := Step{Text: "make a key", Repo: "me/app", Path: "/w/eng-1"}
	add(t, db, step)

	step.BeforeMerge, step.PR = true, "pr/7"
	again, added, err := Add(db, step)
	if err != nil || added || again.ID != 1 || !again.BeforeMerge || again.PR != "pr/7" {
		t.Errorf("Add again = %+v, %v, %v", again, added, err)
	}
	wantHolding(t, db, "/w/eng-1", "pr/7", 1)

	step.Path = "/w/eng-2"
	if _, added, err := Add(db, step); err != nil || !added {
		t.Errorf("the same step from another worktree: %v, %v", added, err)
	}
	if err := Tick(db, true, 1); err != nil {
		t.Fatal(err)
	}
	step.Path = "/w/eng-1"
	if _, added, err := Add(db, step); err != nil || !added {
		t.Errorf("a step that was done and is needed again: %v, %v", added, err)
	}
}

func TestAddAtOnce(t *testing.T) {
	db := testDB(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, _, err := Add(db, Step{Text: "make a key"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	wantList(t, db, false, 1)
}

func TestTick(t *testing.T) {
	db := testDB(t)
	for _, text := range []string{"a", "b", "c"} {
		add(t, db, Step{Text: text})
	}

	if err := Tick(db, true, 1, 9); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "#9") {
		t.Errorf("Tick with a missing step: %v", err)
	}
	wantList(t, db, false, 3, 2, 1) // all or nothing

	for range 2 { // twice is fine
		if err := Tick(db, true, 1, 3); err != nil {
			t.Fatal(err)
		}
	}
	wantList(t, db, false, 2)

	if err := Tick(db, false, 3); err != nil {
		t.Fatal(err)
	}
	wantList(t, db, false, 3, 2)
	wantList(t, db, true, 3, 2, 1)
}

func TestOldDoneStepsGo(t *testing.T) {
	db := testDB(t)
	add(t, db, Step{Text: "long ago"})
	add(t, db, Step{Text: "yesterday"})
	add(t, db, Step{Text: "open"})
	for id, ago := range map[int]time.Duration{1: KeepDone + time.Hour, 2: 24 * time.Hour} {
		if _, err := db.Exec(`UPDATE todos SET done = ? WHERE id = ?`, time.Now().Add(-ago).Unix(), id); err != nil {
			t.Fatal(err)
		}
	}
	// An open step stays, however old it is.
	if _, err := db.Exec(`UPDATE todos SET created = 1 WHERE id = 3`); err != nil {
		t.Fatal(err)
	}

	wantList(t, db, true, 3, 2)
	add(t, db, Step{Text: "new"})
	wantList(t, db, true, 4, 3, 2)
	if err := Tick(db, false, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("the old step is still in the table: %v", err)
	}
}

func TestHolding(t *testing.T) {
	db := testDB(t)
	add(t, db, Step{Text: "before", Path: "/w/a", BeforeMerge: true})
	add(t, db, Step{Text: "after", Path: "/w/a"})
	add(t, db, Step{Text: "elsewhere", Path: "/w/b", BeforeMerge: true})
	add(t, db, Step{Text: "yours"})
	wantHolding(t, db, "/w/a", "pr/7", 1)
	wantHolding(t, db, "/w/a", "", 1)
	wantHolding(t, db, "/w/c", "pr/7")

	// The PR is noted on all the open steps of the worktree. Another PR from
	// it is not held by them, unless it takes over from this one.
	if err := SetPR(db, "/w/a", "pr/7", ""); err != nil {
		t.Fatal(err)
	}
	list, _ := List(db, false)
	for _, s := range list {
		if (s.PR == "pr/7") != (s.Path == "/w/a") {
			t.Errorf("after SetPR: %+v", s)
		}
	}
	wantHolding(t, db, "/w/a", "pr/8")
	if err := SetPR(db, "/w/a", "pr/8", ""); err != nil {
		t.Fatal(err)
	}
	wantHolding(t, db, "/w/a", "pr/8")
	if err := SetPR(db, "/w/a", "pr/8", "pr/7"); err != nil {
		t.Fatal(err)
	}
	wantHolding(t, db, "/w/a", "pr/8", 1)

	if err := Tick(db, true, 1); err != nil {
		t.Fatal(err)
	}
	wantHolding(t, db, "/w/a", "pr/8")
}

// The steps outlive the worktree, but do not hold the PR of the next one
// with the same name.
func TestRelease(t *testing.T) {
	db := testDB(t)
	add(t, db, Step{Text: "make a key", Name: "a", Path: "/w/a", BeforeMerge: true})
	add(t, db, Step{Text: "make a key", Name: "b", Path: "/w/b", BeforeMerge: true})
	add(t, db, Step{Text: "done", Name: "a", Path: "/w/a", BeforeMerge: true})
	if err := Tick(db, true, 3); err != nil {
		t.Fatal(err)
	}

	if err := Release(db, "/w/a"); err != nil {
		t.Fatal(err)
	}
	wantHolding(t, db, "/w/a", "")
	wantHolding(t, db, "/w/b", "", 2)
	list, err := List(db, false)
	if err != nil || len(list) != 2 || list[1].Name != "a" || list[1].BeforeMerge {
		t.Errorf("after Release: %+v, %v", list, err)
	}

	if err := Tick(db, false, 3); err != nil {
		t.Fatal(err)
	}
	wantHolding(t, db, "/w/a", "") // opened again, it holds nothing
}
