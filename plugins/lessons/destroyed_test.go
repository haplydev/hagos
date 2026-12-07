package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func destroyedEvent() map[string]any {
	return map[string]any{"id": "d", "type": "destroyed", "machine": "vm-1", "repo": "o/myapp", "worktree": "eng-1", "branch": "you/eng-1"}
}

func archiveJSON(learned string, messages ...string) string {
	var ms []map[string]any
	for _, m := range messages {
		ms = append(ms, map[string]any{"text": m})
	}
	data, _ := json.Marshal(map[string]any{
		"id": "myapp/eng-1-20261207-100000", "name": "eng-1", "repo": "myapp", "github": "o/myapp", "branch": "you/eng-1",
		"task": map[string]any{"title": "Add b"}, "pr": map[string]any{"number": 7},
		"your_messages": ms, "learned": learned, "files": []string{"learned.md"},
	})
	return string(data)
}

func TestDestroyedKeepsLearnedAndYourMessages(t *testing.T) {
	cfg := setup(t, "")
	f := &fake{archive: archiveJSON("# Learned\n\n- `make check` runs the same checks as CI\n* tests need TZ=UTC\n\n```\n1. the API is on :8080\n",
		"no, put b in its own folder", "  ", "ship it")}
	log, err := handle(t, f, cfg, destroyedEvent())
	if err != nil {
		t.Fatal(err)
	}
	// The archive is on the machine that removed the worktree.
	if len(f.calls) != 1 || f.calls[0] != "agentctl archive show eng-1@vm-1 --all -o json" {
		t.Errorf("calls = %v", f.calls)
	}
	fs := kept(t, "o/myapp")
	var titles []string
	for _, x := range fs {
		titles = append(titles, x.Title)
		if x.Kind != kindFact || x.From != fromAgent || x.Branch != "you/eng-1" || x.PR != 7 {
			t.Errorf("fact = %+v", x)
		}
	}
	if got := strings.Join(titles, "|"); got != "`make check` runs the same checks as CI|tests need TZ=UTC|the API is on :8080" {
		t.Errorf("facts = %s", got)
	}
	rs, _ := loadRepo("o/myapp")
	if len(rs.Pending) != 1 || strings.Join(rs.Pending[0].Messages, "|") != "no, put b in its own folder|ship it" || rs.Pending[0].Task != "Add b" {
		t.Fatalf("pending = %+v", rs.Pending)
	}
	if !strings.Contains(log, "kept 3 new facts") || !strings.Contains(log, "2 messages to eng-1 wait for the model") {
		t.Errorf("log = %q", log)
	}
	// The hook asks the model nothing: it has 30 seconds.
	if len(f.asked) != 0 {
		t.Errorf("asked the model in the hook")
	}

	// The same event again keeps nothing twice.
	if _, err := handle(t, f, cfg, destroyedEvent()); err != nil {
		t.Fatal(err)
	}
	if rs, _ := loadRepo("o/myapp"); len(rs.Pending) != 1 || len(rs.Findings) != 3 {
		t.Errorf("again: %d pending, %d findings", len(rs.Pending), len(rs.Findings))
	}

	// The watch asks the model; the messages go to it as JSON data.
	f.model = "```json\n" + `{"keep": [{"n": 1, "kind": "mistake", "lesson": "Put new code in its own folder."}, {"n": 1, "kind": "fact"}, {"n": 9, "kind": "fact", "lesson": "made up"}]}` + "\n```"
	var out, wlog bytes.Buffer
	now := time.Now()
	newTicker(f, cfg, now, &out, &wlog).readPending(context.Background(), now)
	if len(f.asked) != 1 || !json.Valid([]byte(f.asked[0])) || !strings.Contains(f.asked[0], `"task": "Add b"`) {
		t.Errorf("asked = %v", f.asked)
	}
	rs, _ = loadRepo("o/myapp")
	if len(rs.Pending) != 0 || len(rs.Findings) != 4 {
		t.Fatalf("after the watch: %d pending, %+v", len(rs.Pending), rs.Findings)
	}
	c := rs.Findings[3]
	if c.From != fromYou || c.Kind != kindMistake || c.Title != "Put new code in its own folder." || c.Body != "no, put b in its own folder" || c.PR != 7 {
		t.Errorf("correction = %+v", c)
	}
	if !strings.Contains(wlog.String(), "kept 1 correction of 2 messages to you/eng-1") {
		t.Errorf("watch log = %q", wlog.String())
	}

	// notes has the facts and the correction, newest first; not the
	// mistakes reviews found.
	addFindings(t, "o/myapp", "README not updated")
	var nout bytes.Buffer
	if err := run(context.Background(), f.world(), []string{"notes", "o/myapp", "-o", "json"}, nil, &nout, &nout); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Repo  string `json:"repo"`
		Notes []note `json:"notes"`
	}
	if err := json.Unmarshal(nout.Bytes(), &got); err != nil {
		t.Fatalf("%v\n%s", err, nout.String())
	}
	if got.Repo != "o/myapp" || len(got.Notes) != 4 || got.Notes[0].From != fromYou || got.Notes[0].Said != "no, put b in its own folder" {
		t.Errorf("notes = %+v", got)
	}
	for _, n := range got.Notes {
		if n.Text == "README not updated" {
			t.Error("notes has a review finding")
		}
	}
}

func TestDestroyedWithNothingToLearn(t *testing.T) {
	for name, f := range map[string]*fake{
		"nothing written":   {archive: archiveJSON("")},
		"removed by hand":   {archiveErr: errors.New("agentctl archive: nothing in the archive is called eng-1 (agentctl archive --all lists it)")},
		"machine gone":      {archiveErr: errors.New(`agentctl archive: no machine called "vm-1" (machines: mac)`)},
		"an older one":      {archive: strings.Replace(archiveJSON("- x", "y"), "you/eng-1", "you/eng-1-old", 1)},
		"another repo's":    {archive: strings.Replace(archiveJSON("- x", "y"), `"github":"o/myapp"`, `"github":"o/other"`, 1)},
		"an older agentctl": {archive: `{"id": "", "branch": "you/eng-1"}`},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := setup(t, "")
			if _, err := handle(t, f, cfg, destroyedEvent()); err != nil {
				t.Fatal(err) // asking again would not help
			}
			if repos, _ := allRepos(); len(repos) != 0 {
				t.Errorf("kept %+v", repos[0])
			}
		})
	}
	// The machine is away: agentctl sends the event again later.
	cfg := setup(t, "")
	if _, err := handle(t, &fake{archiveErr: errors.New("agentctl archive: ssh: connect to host vm-1: timed out")}, cfg, destroyedEvent()); err == nil {
		t.Error("want an error, so agentctl tries again")
	}
	// A repo not in repos is not read.
	cfg = setup(t, `{"repos":["other"]}`)
	f := &fake{}
	if _, err := handle(t, f, cfg, destroyedEvent()); err != nil || len(f.calls) != 0 {
		t.Errorf("not in repos: %v, calls %v", err, f.calls)
	}
}

func TestPendingWhenTheModelFails(t *testing.T) {
	cfg := setup(t, "")
	f := &fake{archive: archiveJSON("", "always use pnpm")}
	if _, err := handle(t, f, cfg, destroyedEvent()); err != nil {
		t.Fatal(err)
	}
	var out, log bytes.Buffer
	now := time.Now()
	tk := newTicker(f, cfg, now, &out, &log)
	for _, bad := range []struct {
		model string
		err   error
	}{{err: errors.New("claude: rate limited")}, {model: "I can't"}} {
		f.model, f.modelErr = bad.model, bad.err
		tk.failed = map[string]time.Time{}
		tk.readPending(context.Background(), now)
		if rs, _ := loadRepo("o/myapp"); len(rs.Pending) != 1 || len(rs.Findings) != 0 {
			t.Errorf("%v %q: %d pending, %d findings", bad.err, bad.model, len(rs.Pending), len(rs.Findings))
		}
	}
	if !strings.Contains(log.String(), "again in 1h0m0s") {
		t.Errorf("log = %q", log.String())
	}
	// It waits before it asks again.
	f.model, f.modelErr = `{"keep": [{"n": 1, "kind": "fact", "lesson": "Use pnpm."}]}`, nil
	asked := len(f.asked)
	tk.readPending(context.Background(), now.Add(time.Minute))
	if len(f.asked) != asked {
		t.Error("asked again at once")
	}
	tk.readPending(context.Background(), now.Add(retryAfter))
	if rs, _ := loadRepo("o/myapp"); len(rs.Pending) != 0 || len(rs.Findings) != 1 || rs.Findings[0].Kind != kindFact {
		t.Errorf("later: %+v", rs)
	}
	// Nothing that holds beyond the task: the messages go, nothing kept.
	cfg = setup(t, "")
	f = &fake{archive: archiveJSON("", "ship it"), model: `{"keep": []}`}
	handle(t, f, cfg, destroyedEvent())
	newTicker(f, cfg, now, &out, &log).readPending(context.Background(), now)
	if rs, _ := loadRepo("o/myapp"); len(rs.Pending) != 0 || len(rs.Findings) != 0 {
		t.Errorf("nothing to keep: %+v", rs)
	}
}

// The weekly run groups the mistakes apart from the facts, and facts of
// one agent are no group.
func TestWeeklyRunLeavesTheFacts(t *testing.T) {
	cfg := setup(t, "")
	f := &fake{archive: archiveJSON("- tests need TZ=UTC\n- the API is on :8080")}
	handle(t, f, cfg, destroyedEvent())
	addFindings(t, "o/myapp", "README not updated")
	rs, _ := loadRepo("o/myapp")
	if got := rs.mistakes(); len(got) != 1 || got[0].Title != "README not updated" {
		t.Errorf("mistakes = %+v", got)
	}
	// Two facts of one agent are not two mistakes, and not a fact two
	// agents found: no model, no agent.
	var out bytes.Buffer
	if err := check(context.Background(), f.world(), cfg, nil, &out); err != nil || len(f.asked) != 0 {
		t.Errorf("check: %v, asked %d\n%s", err, len(f.asked), out.String())
	}
}

// A file from before kind: its findings were all mistakes.
func TestOldFileHasMistakes(t *testing.T) {
	setup(t, "")
	data, _ := json.Marshal(map[string]any{"repo": "o/myapp", "findings": []map[string]any{{"id": "1", "at": time.Now(), "from": "review", "title": "x"}}})
	os.MkdirAll(stateDir()+"/repos", 0o700)
	os.WriteFile(repoFile("o/myapp"), data, 0o600)
	if fs := kept(t, "o/myapp"); len(fs) != 1 || fs[0].Kind != kindMistake {
		t.Errorf("kept = %+v", fs)
	}
	if repos, _ := allRepos(); len(repos) != 1 || repos[0].Findings[0].Kind != kindMistake {
		t.Errorf("allRepos = %+v", repos)
	}
}

func TestNotes(t *testing.T) {
	setup(t, "")
	rs, _ := loadRepo("o/myapp")
	now := time.Now()
	var fs []finding
	for i := range notesMax + 5 {
		fs = append(fs, finding{ID: fmt.Sprint("f", i), At: now.Add(time.Duration(i) * time.Minute), Kind: kindFact, From: fromAgent, Title: fmt.Sprint("fact ", i)})
	}
	// The same fact from two agents is one note; a used one is none.
	fs = append(fs, finding{ID: "dup", At: now.Add(time.Hour), Kind: kindFact, From: fromAgent, Title: "Fact 34"},
		finding{ID: "used", At: now.Add(2 * time.Hour), Kind: kindMistake, From: fromYou, Title: "in a weekly PR", Used: "run-1"},
		finding{ID: "long", At: now.Add(3 * time.Hour), Kind: kindFact, From: fromAgent, Title: strings.Repeat("x", titleMax+10)})
	fs[len(fs)-1].Body = fs[len(fs)-1].Title
	rs.add(fs)
	rs.save(now)
	ns := notesOf(rs)
	if len(ns) != notesMax || ns[0].ID != "long" || len(ns[0].Text) != titleMax+10 || ns[1].ID != "dup" || ns[2].ID != "f33" {
		t.Errorf("notes: %d, first %+v %+v %+v", len(ns), ns[0].ID, ns[1].ID, ns[2].ID)
	}

	var out bytes.Buffer
	w := (&fake{}).world()
	for _, args := range [][]string{{"notes", "myapp"}, {"notes", "o/myapp", "-ojson"}, {"notes", "o/myapp", "--output=json"}} {
		out.Reset()
		if err := run(context.Background(), w, args, nil, &out, &out); err != nil || !strings.Contains(out.String(), "fact 33") {
			t.Errorf("%v: %v\n%s", args, err, out.String())
		}
	}
	// A repo with nothing kept has no notes, and that is no error.
	out.Reset()
	if err := run(context.Background(), w, []string{"notes", "o/new", "-o", "json"}, nil, &out, &out); err != nil || !strings.Contains(out.String(), `"notes": []`) {
		t.Errorf("o/new: %v %s", err, out.String())
	}
	for _, args := range [][]string{{"notes"}, {"notes", "a", "b"}, {"notes", "a", "-o", "yaml"}, {"notes", "a", "-x"}, {"notes", "a", "-o"}} {
		if err := run(context.Background(), w, args, nil, &out, &out); err == nil {
			t.Errorf("%v: want an error", args)
		}
	}
	// Only the name, when two owners have it, is not enough.
	other, _ := loadRepo("p/myapp")
	other.add([]finding{{ID: "x", At: now, Title: "x"}})
	other.save(now)
	if err := run(context.Background(), w, []string{"notes", "myapp"}, nil, &out, &out); err == nil || !strings.Contains(err.Error(), "more than one repo") {
		t.Errorf("myapp in two owners: %v", err)
	}
}
