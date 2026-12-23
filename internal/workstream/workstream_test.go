package workstream

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestWorkstreams(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	db, err := DB()
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().Truncate(time.Second)
	shop := Repo{Name: "shop", Path: t.TempDir()}
	for i, name := range []string{"second", "first"} {
		w := Workstream{Name: name, Goal: "do " + name, Repos: []Repo{shop}, Created: now.Add(-time.Duration(i) * time.Hour)}
		if err := Create(db, w); err != nil {
			t.Fatal(err)
		}
	}
	if err := Create(db, Workstream{Name: "first"}); !errors.Is(err, ErrExists) {
		t.Errorf("the same name again: %v", err)
	}
	if _, err := Get(db, "none"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such: %v", err)
	}

	w, err := Update(db, "first", func(w *Workstream) error { w.Went = now; return nil })
	if err != nil || w.Status() != Active {
		t.Errorf("go: %s, %v", w.Status(), err)
	}
	if _, err := Update(db, "first", func(w *Workstream) error { w.Goal = "x"; return errors.New("no") }); err == nil {
		t.Error("a change that fails gave no error")
	}
	if w, _ = Get(db, "first"); w.Goal != "do first" || !w.Has(shop) {
		t.Errorf("a change that failed was saved: %+v", w)
	}

	if _, err := Update(db, "first", func(w *Workstream) error { w.Ended = now; return nil }); err != nil {
		t.Fatal(err)
	}
	if list, err := List(db, false); err != nil || len(list) != 1 || list[0].Name != "second" {
		t.Errorf("list: %+v, %v", list, err)
	}
	if list, err := List(db, true); err != nil || len(list) != 2 || list[0].Name != "first" {
		t.Errorf("list with ended: %+v, %v", list, err)
	}
	if err := Create(db, Workstream{Name: "first"}); !errors.Is(err, ErrExists) {
		t.Errorf("the name of one that ended: %v", err)
	}

	if err := Forget(db, "second"); err != nil {
		t.Fatal(err)
	}
	if _, err := Get(db, "second"); !errors.Is(err, ErrNotFound) {
		t.Errorf("forgotten: %v", err)
	}
}

func TestStatus(t *testing.T) {
	now := time.Now()
	for want, w := range map[string]Workstream{
		Planning: {},
		Active:   {Went: now},
		Paused:   {Went: now, Paused: now},
		Ended:    {Went: now, Paused: now, Ended: now},
	} {
		if got := w.Status(); got != want {
			t.Errorf("%+v is %s, want %s", w, got, want)
		}
	}
}

func TestAddRepos(t *testing.T) {
	dir := t.TempDir()
	w := Workstream{Repos: []Repo{{Name: "ui", Path: dir}, {Name: "far"}}}

	added := w.Add(Repo{Name: "ui", Path: dir}, Repo{Name: "ui", Path: t.TempDir()}, Repo{Name: "far"}, Repo{Name: "shop"}, Repo{Name: "shop"})
	if Names(added) != "ui, shop" || Names(w.Repos) != "ui, far, ui, shop" {
		t.Errorf("added %q, now %q", Names(added), Names(w.Repos))
	}
}

// Two that add a repo at once both get in.
func TestUpdateAtOnce(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	db, err := DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := Create(db, Workstream{Name: "x"}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			if _, err := Update(db, "x", func(w *Workstream) error {
				w.Add(Repo{Name: fmt.Sprint("r", i)})
				return nil
			}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()

	if w, err := Get(db, "x"); err != nil || len(w.Repos) != 10 {
		t.Errorf("%d repos, %v", len(w.Repos), err)
	}
}

func TestUsed(t *testing.T) {
	shop, ui, deploy := Repo{Name: "shop"}, Repo{Name: "ui"}, Repo{Name: "deploy"}
	w := Workstream{Repos: []Repo{shop, ui, deploy}}
	check := func(what, used, unused string) {
		t.Helper()
		if u, n := w.Used(); Names(u) != used || Names(n) != unused {
			t.Errorf("%s: used %s, not used %s", what, Names(u), Names(n))
		}
	}
	check("runs", "shop, ui, deploy", "")

	w.Drop(ui)
	w.Drop(ui)
	check("one taken off", "shop, deploy", "ui")
	w.Add(ui)
	check("and on again", "shop, deploy, ui", "")

	w.Ended = time.Now()
	w.Drop(deploy)
	check("ended without work", "", "deploy")
	w.Pieces = []Piece{{Repo: "shop", Status: "merged"}, {Repo: "ui", Status: "closed"}}
	check("ended", "shop", "deploy, ui")
	w.Pieces[1] = Piece{Repo: "ui", Status: "working", Open: true}
	check("ended with work still open", "shop, ui", "deploy")
}
