package fleet

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A member that joins with another invite takes its grant (account,
// repos) and a use of it, as a new machine would. Its own invite again is
// a retry and takes nothing.
func TestJoinWithAnotherInviteTakesAUse(t *testing.T) {
	membersHome(t)
	now := time.Now()
	first := mustInvite(t, Invite{Account: "personal", Uses: 2}, time.Hour)
	second := mustInvite(t, Invite{Account: "work", Repos: []string{"camino"}, Uses: 1}, time.Hour)
	c := Caller{NodeID: "n1", Node: "box.tail.ts.net"}
	join := func(token string) {
		t.Helper()
		if _, err := Join(c, "100.64.0.1", JoinRequest{Token: token, Name: "box", User: "dev"}, nil, now); err != nil {
			t.Fatal(err)
		}
	}
	uses := func(id string) int {
		for _, in := range Invites() {
			if in.ID == id {
				return in.Uses
			}
		}
		return 0
	}
	firstID, secondID := hashToken(first)[:8], hashToken(second)[:8]

	join(first)
	join(first)
	if uses(firstID) != 1 {
		t.Fatalf("a retry with the same invite took a use: %+v", Invites())
	}
	join(second)
	if ms := Members(); len(ms) != 1 || ms[0].Account != "work" || ms[0].Invite != secondID || len(ms[0].Repos) != 1 {
		t.Fatalf("member after the second invite: %+v", ms)
	}
	if uses(secondID) != 0 {
		t.Fatalf("the one-use invite is still out: %+v", Invites())
	}
	// It is used up: another machine cannot come in with it.
	if _, err := Join(Caller{NodeID: "n2"}, "100.64.0.2", JoinRequest{Token: second, Name: "other", User: "dev"}, nil, now); joinCode(err) != http.StatusForbidden {
		t.Fatalf("a second machine on a one-use invite: %v", err)
	}
	// Going back to the first invite is a new grant again: it takes its
	// last use.
	join(first)
	if uses(firstID) != 0 {
		t.Fatalf("back to the first invite took no use: %+v", Invites())
	}
}

// A join that fails between its two writes leaves no member that came in
// for free, and no invite that lost a use for nobody.
func TestJoinFailsBetweenWrites(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes anywhere")
	}
	membersHome(t)
	now := time.Now()
	token := mustInvite(t, Invite{Uses: 1}, time.Hour)
	req := JoinRequest{Token: token, Name: "box", User: "dev"}

	// The member cannot be saved: the use goes back.
	if err := os.WriteFile(membersDir(), []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Join(Caller{NodeID: "n1"}, "100.64.0.1", req, nil, now); err == nil {
		t.Fatal("joined without a members dir")
	}
	if in := Invites(); len(in) != 1 || in[0].Uses != 1 {
		t.Fatalf("invite after a member that was not saved: %+v", in)
	}
	if err := os.Remove(membersDir()); err != nil {
		t.Fatal(err)
	}

	// The use cannot be taken: no member.
	if err := os.MkdirAll(membersDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	fleetDir := filepath.Dir(invitesPath())
	if err := os.Chmod(fleetDir, 0o500); err != nil {
		t.Fatal(err)
	}
	_, err := Join(Caller{NodeID: "n1"}, "100.64.0.1", req, nil, now)
	_ = os.Chmod(fleetDir, 0o700)
	if err == nil {
		t.Fatal("joined with an invite that could not be written")
	}
	if ms := Members(); len(ms) != 0 {
		t.Fatalf("a member whose use was not taken: %+v", ms)
	}

	// Both work again: one machine gets in, the next does not.
	if _, err := Join(Caller{NodeID: "n1"}, "100.64.0.1", req, nil, now); err != nil {
		t.Fatal(err)
	}
	if _, err := Join(Caller{NodeID: "n2"}, "100.64.0.2", req, nil, now); joinCode(err) != http.StatusForbidden {
		t.Fatalf("a second machine on a one-use invite: %v", err)
	}
}
