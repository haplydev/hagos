package draft

import (
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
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

func TestAddListUpdateRemove(t *testing.T) {
	db := testDB(t)
	if got, err := List(db); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v, %v", got, err)
	}
	a, err := Add(db, "  first idea\r\nwith a second line \n", "")
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != 1 || a.Text != "first idea\nwith a second line" || a.Repo != "" || a.Created.IsZero() {
		t.Errorf("Add = %+v", a)
	}
	b, err := Add(db, "second", " me/app ")
	if err != nil || b.Repo != "me/app" {
		t.Fatalf("Add = %+v, %v", b, err)
	}
	got, err := List(db)
	if err != nil || len(got) != 2 || got[0].ID != b.ID || got[1].ID != a.ID {
		t.Fatalf("List = %+v, %v; want newest first", got, err)
	}

	u, err := Update(db, a.ID, "first idea, better", "me/other")
	if err != nil || u.Text != "first idea, better" || u.Repo != "me/other" || !u.Created.Equal(a.Created) {
		t.Errorf("Update = %+v, %v", u, err)
	}
	if g, err := Get(db, a.ID); err != nil || g.Text != u.Text || g.Repo != u.Repo {
		t.Errorf("Get = %+v, %v", g, err)
	}
	if _, err := Update(db, 99, "x", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("Update of a missing draft: %v", err)
	}
	if _, err := Update(db, a.ID, " ", ""); err == nil {
		t.Error("Update to empty text works")
	}

	missing, err := Remove(db, a.ID, 99)
	if err != nil || len(missing) != 1 || missing[0] != 99 {
		t.Errorf("Remove = %v, %v", missing, err)
	}
	if got, _ := List(db); len(got) != 1 || got[0].ID != b.ID {
		t.Errorf("after Remove: %+v", got)
	}
	// A number is not given out again, even the newest one.
	c, _ := Add(db, "third", "")
	if _, err := Remove(db, c.ID); err != nil {
		t.Fatal(err)
	}
	if d, _ := Add(db, "fourth", ""); d.ID == c.ID {
		t.Errorf("number %d given out twice", d.ID)
	}
	if n, err := RemoveAll(db); err != nil || n != 2 {
		t.Errorf("RemoveAll = %d, %v", n, err)
	}
}

func TestBadText(t *testing.T) {
	db := testDB(t)
	for name, text := range map[string]string{
		"empty":    "",
		"spaces":   " \n\t ",
		"too long": strings.Repeat("x", MaxText+1),
		"not utf8": "a\xffb",
	} {
		if _, err := Add(db, text, ""); err == nil {
			t.Errorf("%s: Add works", name)
		}
	}
	if _, err := Add(db, "idea", "a\nb"); err == nil {
		t.Error("a repo with a new line works")
	}
	if _, err := Add(db, strings.Repeat("x", MaxText), ""); err != nil {
		t.Errorf("at the limit: %v", err)
	}
	// Text from others is kept as it is: quotes, SQL, markup.
	odd := `'); DROP TABLE drafts; -- <b>"x"</b>`
	d, err := Add(db, odd, "")
	if err != nil {
		t.Fatal(err)
	}
	if g, err := Get(db, d.ID); err != nil || g.Text != odd {
		t.Errorf("Get = %q, %v", g.Text, err)
	}
}

func TestTakeRestore(t *testing.T) {
	db := testDB(t)
	a, _ := Add(db, "idea", "me/app")
	got, err := Take(db, a.ID)
	if err != nil || got.Text != "idea" || got.Repo != "me/app" {
		t.Fatalf("Take = %+v, %v", got, err)
	}
	if _, err := Take(db, a.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Take twice: %v", err)
	}
	// Another draft meanwhile; the taken one keeps its number when put back.
	b, _ := Add(db, "other", "")
	got.Text = "idea, as started"
	if err := Restore(db, got); err != nil {
		t.Fatal(err)
	}
	r, err := Get(db, a.ID)
	if err != nil || r.Text != "idea, as started" || r.Repo != "me/app" || !r.Created.Equal(a.Created) {
		t.Errorf("restored = %+v, %v", r, err)
	}
	if list, _ := List(db); len(list) != 2 || list[0].ID != b.ID {
		t.Errorf("List = %+v", list)
	}
	// No number: a new draft.
	if err := Restore(db, Draft{Text: "loose"}); err != nil {
		t.Fatal(err)
	}
	if list, _ := List(db); len(list) != 3 || list[0].Text != "loose" {
		t.Errorf("List = %+v", list)
	}
}

// Many take the same draft at once: one gets it.
func TestTakeAtOnce(t *testing.T) {
	db := testDB(t)
	a, _ := Add(db, "idea", "")
	var wg sync.WaitGroup
	var mu sync.Mutex
	won := 0
	for range 8 {
		wg.Go(func() {
			if _, err := Take(db, a.ID); err == nil {
				mu.Lock()
				won++
				mu.Unlock()
			} else if !errors.Is(err, ErrNotFound) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if won != 1 {
		t.Errorf("%d took it, want 1", won)
	}
}
