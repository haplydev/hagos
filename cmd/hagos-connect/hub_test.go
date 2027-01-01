package main

import (
	"errors"
	"testing"

	"github.com/haplydev/hagos/internal/connect"
	"github.com/haplydev/hagos/internal/connect/hub"
	"github.com/haplydev/hagos/internal/ourapp"
)

// TestHubClient runs the client that hubs use against the server.
func TestHubClient(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	f := newFake(t)
	ctx := t.Context()

	info, err := hub.Info(ctx, f.url)
	if err != nil || info != (connect.Info{ClientID: "login-app", App: "hagos-bot"}) {
		t.Fatalf("info = %+v, %v", info, err)
	}
	if _, err := hub.Whoami(ctx, f.url, "ghu_junk"); !errors.Is(err, hub.ErrLoggedOut) {
		t.Errorf("junk: %v", err)
	}
	me, err := hub.Whoami(ctx, f.url, "ghu_alice")
	if err != nil || me != alice {
		t.Fatalf("whoami = %+v, %v", me, err)
	}

	l := &hub.Login{URL: f.url, App: info.App, ClientID: info.ClientID, Hub: hub.NewID(), User: me, Since: f.clock(), Access: "ghu_alice"}
	if err := l.Save(ctx); err != nil {
		t.Fatal(err)
	}
	c := new(hub.Client)
	if got, err := c.Repos(ctx, []string{"team/app", "team/other", "else/where"}); err != nil || len(got) != 1 || got[0] != "team/app" {
		t.Errorf("repos = %v, %v", got, err)
	}

	if e, err := c.Next(ctx); e != nil || err != nil {
		t.Fatalf("nothing yet: %+v, %v", e, err)
	}
	f.says("C_1", alice, "@hagos-bot fix this")
	e, err := c.Next(ctx)
	if err != nil || e == nil || e.Repo != "team/app" || e.Number != 7 || e.Node != "C_1" || e.Kind != connect.Comment {
		t.Fatalf("event = %+v, %v", e, err)
	}
	for range 2 { // twice is fine
		if err := c.Take(ctx, e.ID, true); err != nil {
			t.Errorf("take: %v", err)
		}
	}
	if err := c.Take(ctx, "no-such-event", true); !errors.Is(err, hub.ErrTaken) {
		t.Errorf("take of another: %v", err)
	}

	if err := c.React(ctx, e.Ticket, "EYES"); err != nil {
		t.Errorf("react: %v", err)
	}
	if err := c.Refuse(ctx, e.Ticket, ourapp.Code(ourapp.Fork)); err != nil {
		t.Errorf("refuse: %v", err)
	}
	if err := c.Answer(ctx, e.Ticket, "Yes."); err != nil {
		t.Errorf("answer: %v", err)
	}
	f.wantPosts("EYES C_1", said("fork"), "comment I_7: "+ourapp.Reply("alice", "Yes.")+"\n\n"+ourapp.ReplyMark)
	if err := c.Refuse(ctx, e.Ticket+"x", ourapp.Code(ourapp.Fork)); !hub.Permanent(err) {
		t.Errorf("a false ticket: %v", err)
	}

	if removed, err := c.Off(ctx); !removed || err != nil {
		t.Errorf("off = %v, %v", removed, err)
	}
	if known, err := f.s.store.forget(ctx, alice.ID, l.Hub); known || err != nil {
		t.Errorf("Connect still knows the hub (%v)", err)
	}
}
