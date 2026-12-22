package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/fleet"
)

// Each setup is made for the member as it is now: a name used again at once
// by a machine of another account, or the same machine with other repos,
// gets its own, not the one made for the member before.
func TestSetupFollowsTheMember(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", t.TempDir())
	_ = os.MkdirAll(filepath.Join(dir, "hagos"), 0o700)
	text := "[repos.camino]\naccount = \"work\"\ndev = \"work-dev\"\n\n[repos.hobby]\ndev = \"hobby-dev\"\n"
	if err := os.WriteFile(filepath.Join(dir, "hagos", "config.toml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	setup := (&app{}).setupDeps().Setup
	config := func(m fleet.Member) string {
		t.Helper()
		s, err := setup(m)
		if err != nil {
			t.Fatal(err)
		}
		return s.Config
	}
	now := time.Now()
	personal := fleet.Member{Name: "box", ID: "n1", Invite: "aaaa", Account: "personal", Joined: now, Seen: now}
	if c := config(personal); strings.Contains(c, "work-dev") || !strings.Contains(c, "hobby-dev") {
		t.Fatalf("personal:\n%s", c)
	}
	work := fleet.Member{Name: "box", ID: "n2", Invite: "bbbb", Account: "work", Joined: now, Seen: now}
	if c := config(work); !strings.Contains(c, "work-dev") {
		t.Fatalf("the next machine called box, of account work:\n%s", c)
	}
	narrow := work
	narrow.Invite, narrow.Repos = "cccc", []string{"hobby"}
	if c := config(narrow); strings.Contains(c, "work-dev") || !strings.Contains(c, "hobby-dev") {
		t.Fatalf("the same machine with an invite for hobby only:\n%s", c)
	}
}
