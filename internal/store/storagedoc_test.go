package store

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestTablesInStorageDoc fails when the state database has a table that
// docs/storage.md does not list, or the doc has the wrong number of
// migrations. The row says what the table holds, who writes it and when its
// rows go.
func TestTablesInStorageDoc(t *testing.T) {
	b, err := os.ReadFile("../../docs/storage.md")
	if err != nil {
		t.Fatal(err)
	}
	// Only the part about state.db: the files have a table of their own.
	_, doc, _ := strings.Cut(string(b), "## In SQLite today")
	doc, _, found := strings.Cut(doc, "\n## ")
	if !found {
		t.Fatal(`docs/storage.md has no "## In SQLite today" with a heading after it; change this test too`)
	}

	db, err := open(filepath.Join(t.TempDir(), FileName), migrations)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(doc, "\n| `"+name+"` |") {
			t.Errorf("docs/storage.md does not list the table %q. Add a row under \"In SQLite today\": what it holds, who writes it, and when its rows go.", name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	words := []string{"No", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine", "Ten", "Eleven", "Twelve"}
	said := regexp.MustCompile(`(\w+) migrations so far`).FindStringSubmatch(doc)
	switch n := len(migrations); {
	case said == nil:
		t.Error(`docs/storage.md does not say "<number> migrations so far" any more; change this test too`)
	case n >= len(words):
		t.Errorf("there are %d migrations: add the word for it to this test", n)
	case said[1] != words[n]:
		t.Errorf("docs/storage.md says %q, but there are %d", said[0], n)
	}
}
