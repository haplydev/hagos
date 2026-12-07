package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func cfgMax(usd float64) config {
	c := cfg80()
	c.MaxWorktreeUSD = usd
	return c
}

func sendEvent(t *testing.T, f *fake, cfg config, ev string) (string, error) {
	t.Helper()
	var log bytes.Buffer
	err := handleEvent(context.Background(), f.world(), cfg, strings.NewReader(ev), &log)
	return log.String(), err
}

const (
	doneUnder = `{"type":"done","machine":"vm-1","repo":"hanse/app","worktree":"fix-login","cost_usd":29.5}`
	doneOver  = `{"type":"done","machine":"vm-1","repo":"hanse/app","worktree":"fix-login","cost_usd":31.2}`
	destroyed = `{"type":"destroyed","machine":"vm-1","repo":"hanse/app","worktree":"fix-login"}`
)

// A worktree over max_worktree_usd gets one notification, however many
// done and blocked events come after. Once destroyed, new work with the
// same name gets one too.
func TestNotifiesOncePerWorktree(t *testing.T) {
	setup(t)
	f := &fake{}
	cfg := cfgMax(30)
	if _, err := sendEvent(t, f, cfg, doneUnder); err != nil || len(f.notified) != 0 {
		t.Fatalf("under: %v, %v", err, f.notified)
	}
	log, err := sendEvent(t, f, cfg, doneOver)
	if err != nil || len(f.notified) != 1 {
		t.Fatalf("over: %v, %v", err, f.notified)
	}
	var n map[string]string
	if err := json.Unmarshal([]byte(f.notified[0]), &n); err != nil {
		t.Fatal(err)
	}
	if n["title"] != "fix-login cost $31.20" || n["body"] != "More than max_worktree_usd ($30) in hanse/app. On vm-1." {
		t.Errorf("notification = %+v", n)
	}
	if !strings.Contains(log, "hanse/app/fix-login@vm-1: costs $31.20") {
		t.Errorf("log = %q", log)
	}

	// The same event again, a later turn, and a blocked: nothing new.
	for _, ev := range []string{doneOver, strings.Replace(doneOver, "31.2", "45", 1), strings.Replace(doneOver, `"done"`, `"blocked"`, 1)} {
		if _, err := sendEvent(t, f, cfg, ev); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.notified) != 1 {
		t.Fatalf("notified = %v", f.notified)
	}

	// The same name on another machine is another worktree.
	if _, err := sendEvent(t, f, cfg, strings.Replace(doneOver, "vm-1", "mac", 1)); err != nil || len(f.notified) != 2 {
		t.Fatalf("other machine: %v, %v", err, f.notified)
	}

	if _, err := sendEvent(t, f, cfg, destroyed); err != nil {
		t.Fatal(err)
	}
	st, err := loadState()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := st.Notified["hanse/app/fix-login@vm-1"]; ok || len(st.Notified) != 1 {
		t.Fatalf("notified after destroyed = %v", st.Notified)
	}
	if _, err := sendEvent(t, f, cfg, doneOver); err != nil || len(f.notified) != 3 {
		t.Fatalf("new work, same name: %v, %v", err, f.notified)
	}
}

// Without max_worktree_usd it sends nothing, and a destroyed worktree it
// never noted changes no state.
func TestNotifyOff(t *testing.T) {
	setup(t)
	f := &fake{}
	for _, ev := range []string{doneOver, destroyed, `{"type":"done","worktree":"x","cost_usd":30}`} {
		if _, err := sendEvent(t, f, cfgMax(0), ev); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.notified) != 0 {
		t.Fatalf("notified = %v", f.notified)
	}
	// Exactly the limit is not more than it.
	if _, err := sendEvent(t, f, cfgMax(30), `{"type":"done","repo":"r","worktree":"x","cost_usd":30}`); err != nil || len(f.notified) != 0 {
		t.Fatalf("at the limit: %v, %v", err, f.notified)
	}
	if _, err := loadState(); err != nil {
		t.Fatal(err)
	}
}

// A notification that fails is an error, so agentctl sends the event
// again, and it is not kept as sent.
func TestNotifyFailsTriesAgain(t *testing.T) {
	setup(t)
	f := &fake{notifyErr: errors.New("agentctl notify: no")}
	if _, err := sendEvent(t, f, cfgMax(30), doneOver); err == nil {
		t.Fatal("no error")
	}
	f.notifyErr = nil
	if _, err := sendEvent(t, f, cfgMax(30), doneOver); err != nil || len(f.notified) != 1 {
		t.Fatalf("again: %v, %v", err, f.notified)
	}
}

// A state it cannot read is an error, not a second notification later.
func TestNotifyBadState(t *testing.T) {
	setup(t)
	if err := os.WriteFile(stateFile(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fake{}
	if _, err := sendEvent(t, f, cfgMax(30), doneOver); err == nil || len(f.notified) != 0 {
		t.Fatalf("err = %v, notified = %v", err, f.notified)
	}
}

// The watch's rounds keep the worktrees it noted.
func TestRoundKeepsNotified(t *testing.T) {
	setup(t)
	f := &fake{limits: claude(85, 40), loops: someLoops()}
	if _, err := sendEvent(t, f, cfgMax(30), doneOver); err != nil {
		t.Fatal(err)
	}
	roundAt(t, f, cfg80(), now)
	f.limits = claude(10, 10)
	roundAt(t, f, cfg80(), now.Add(3*time.Hour))
	st, err := loadState()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Notified) != 1 || len(st.Paused) != 0 {
		t.Fatalf("state = %+v", st)
	}
}

func TestDescribeAsksForEvents(t *testing.T) {
	setup(t)
	var out bytes.Buffer
	if err := run(context.Background(), (&fake{}).world(), []string{"describe"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"event"`) || !strings.Contains(out.String(), `"events":["done","blocked","destroyed"]`) {
		t.Errorf("describe = %s", out.String())
	}
}

func TestCheckNamesNotified(t *testing.T) {
	setup(t)
	f := &fake{limits: claude(10, 10)}
	if _, err := sendEvent(t, f, cfgMax(30), doneOver); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := check(context.Background(), f.world(), cfgMax(30), &out, now); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "more than $30; sent for hanse/app/fix-login@vm-1.") {
		t.Errorf("out = %q", out.String())
	}
}

// destroyed may never come. A worktree noted more than goneAfter ago is
// dropped by the round, and gets a notification again until then.
func TestOldNotifiedIsForgotten(t *testing.T) {
	setup(t)
	old := time.Now().Add(-goneAfter - time.Hour)
	st := &state{Notified: map[string]time.Time{"hanse/app/fix-login@vm-1": old, "hanse/app/new@vm-1": time.Now()}}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	f := &fake{limits: claude(10, 10)}
	if _, err := sendEvent(t, f, cfgMax(30), doneOver); err != nil || len(f.notified) != 1 {
		t.Fatalf("old entry: %v, %v", err, f.notified)
	}

	st = &state{Notified: map[string]time.Time{"hanse/app/old@vm-1": now.Add(-goneAfter - time.Hour), "hanse/app/new@vm-1": now}}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	roundAt(t, f, cfg80(), now)
	got, err := loadState()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Notified["hanse/app/old@vm-1"]; ok || len(got.Notified) != 1 {
		t.Fatalf("notified = %v", got.Notified)
	}
}
