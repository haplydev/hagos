package main

import (
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/fleet"
)

// The setup cache is for a member as it is saved, not for its name: a name
// used again, another account or other repos get a setup of their own.
func TestSetupCacheIsPerGrant(t *testing.T) {
	tokens := map[string]map[string]string{
		"personal": {"GH_TOKEN": "gh-personal"},
		"work":     {"GH_TOKEN": "gh-work", "LINEAR_API_KEY": "lin-work"},
	}
	builds := 0
	c := newSetupCache(func(m fleet.Member) (fleet.Setup, error) {
		builds++
		s := fleet.Setup{Config: "repos: " + strings.Join(m.Repos, ",")}
		if m.Tokens {
			s.Tokens = tokens[m.Account]
		}
		return s, nil
	})
	joined := time.Now()
	personal := fleet.Member{Name: "box", ID: "n1", Invite: "aaaa", Account: "personal", Tokens: true, Joined: joined, Seen: joined}

	get := func(m fleet.Member) fleet.Setup {
		t.Helper()
		s, err := c.get(m)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := get(personal); s.Tokens["GH_TOKEN"] != "gh-personal" {
		t.Fatalf("personal: %+v", s)
	}
	get(personal)
	if builds != 1 {
		t.Fatalf("the same member twice: %d builds, want 1", builds)
	}

	// The name goes to another machine, of another account, at once.
	work := fleet.Member{Name: "box", ID: "n2", Invite: "bbbb", Account: "work", Tokens: true, Joined: joined, Seen: joined}
	if s := get(work); s.Tokens["GH_TOKEN"] != "gh-work" || s.Tokens["LINEAR_API_KEY"] != "lin-work" {
		t.Fatalf("the next machine called box got: %+v", s)
	}

	// The same machine with another invite: other repos, no tokens.
	narrow := personal
	narrow.Invite, narrow.Repos, narrow.Tokens = "cccc", []string{"hobby"}, false
	if s := get(narrow); len(s.Tokens) != 0 || s.Config != "repos: hobby" {
		t.Fatalf("after a grant without tokens, for hobby only: %+v", s)
	}
	if builds != 3 {
		t.Fatalf("%d builds, want 3", builds)
	}

	// Old entries go.
	for k, e := range c.byKey {
		e.at = e.at.Add(-2 * setupCacheFor)
		c.byKey[k] = e
	}
	get(narrow)
	if builds != 4 || len(c.byKey) != 1 {
		t.Errorf("after a minute: %d builds, %d entries", builds, len(c.byKey))
	}
}
