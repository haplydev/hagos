package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// keep adds fs to repo's state, as events would.
func keep(t *testing.T, repo string, fs ...finding) {
	t.Helper()
	rs, _ := loadRepo(repo)
	rs.add(fs)
	if err := rs.save(time.Now()); err != nil {
		t.Fatal(err)
	}
}

func mistake(id, branch, title string, at time.Time) finding {
	return finding{ID: id, At: at, Kind: kindMistake, From: "review", Branch: branch, Title: title}
}

func TestWeeklyRunHasThreeSections(t *testing.T) {
	cfg := setup(t, "")
	slot := lastSlot(time.Now(), cfg.weekday, cfg.hour)
	at := slot.Add(-24 * time.Hour)
	keep(t, "o/myapp",
		mistake("m1", "a", "README not updated", at),
		mistake("m2", "b", "README still old", at),
		finding{ID: "f1", At: at, Kind: kindFact, From: fromAgent, Branch: "a", Title: "tests need TZ=UTC"},
		finding{ID: "f2", At: at, Kind: kindFact, From: fromAgent, Branch: "b", Title: "set TZ=UTC when you run the tests"},
		finding{ID: "f3", At: at, Kind: kindFact, From: fromAgent, Branch: "c", Title: "the API is on :8080"},
		finding{ID: "y1", At: at, Kind: kindMistake, From: fromYou, Branch: "c", Title: "Do not change files in db/migrations.", Body: "no, don't touch the migrations"},
	)
	f := &fake{models: []string{
		`{"groups":[{"name":"docs not updated","ids":["m1","m2"]}]}`,
		`{"groups":[{"name":"Run the tests with TZ=UTC","ids":["f1","f2"]},{"name":"API port","ids":["f3"]}]}`,
	}}
	var out, log bytes.Buffer
	now := slot.Add(5 * time.Minute)
	if err := newTicker(f, cfg, slot.AddDate(0, 0, -3), &out, &log).tick(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	ss := starts(t, out.String())
	if len(ss) != 1 {
		t.Fatalf("starts = %q (log %s)", out.String(), log.String())
	}
	// One call for the mistakes and one for the facts; your correction
	// needs none, and is in neither.
	if len(f.asked) != 2 || !strings.Contains(f.asked[0], "README still old") || strings.Contains(f.asked[0], "TZ=UTC") || strings.Contains(f.asked[0], "migrations") ||
		!strings.Contains(f.asked[1], "TZ=UTC") || strings.Contains(f.asked[1], "README") || strings.Contains(f.asked[1], "migrations") {
		t.Errorf("asked = %q", f.asked)
	}
	if !strings.Contains(log.String(), "1 kind of mistake, 1 fact and 1 correction from you (5 findings)") {
		t.Errorf("log = %s", log.String())
	}
	res, err := resolve(ss[0].Start)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"kind": "docs not updated"`, `"fact": "Run the tests with TZ=UTC"`, `"agents": 2`,
		`"lesson": "Do not change files in db/migrations."`, `"said": "no, don't touch the migrations"`} {
		if !strings.Contains(res.Context, want) {
			t.Errorf("context lacks %s:\n%s", want, res.Context)
		}
	}
	// A fact one agent found waits; and with no rules yet, no table.
	if strings.Contains(res.Context, ":8080") || strings.Contains(res.Context, "Did the rules work") {
		t.Errorf("context:\n%s", res.Context)
	}
	for _, want := range []string{"1 kind of mistake, 1 fact and 1 correction from you", "A check before a rule", "heading of their own", "One is enough"} {
		if !strings.Contains(res.Prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, res.Prompt)
		}
	}
	// What the agent got is used, and no longer a note.
	rs, _ := loadRepo("o/myapp")
	if u := rs.unused(); len(u) != 1 || u[0].ID != "f3" {
		t.Errorf("unused = %+v", u)
	}
	if ns := notesOf(rs); len(ns) != 1 || ns[0].ID != "f3" {
		t.Errorf("notes = %+v", ns)
	}
}

// You said it: one correction is enough, and no model is asked.
func TestOneCorrectionStartsAnAgent(t *testing.T) {
	cfg := setup(t, "")
	slot := lastSlot(time.Now(), cfg.weekday, cfg.hour)
	keep(t, "o/myapp", finding{ID: "y1", At: slot.Add(-time.Hour), Kind: kindFact, From: fromYou, Title: "Use pnpm, not npm."})
	f := &fake{}
	var out, log bytes.Buffer
	if err := newTicker(f, cfg, slot.AddDate(0, 0, -3), &out, &log).tick(context.Background(), slot.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if ss := starts(t, out.String()); len(ss) != 1 || len(f.asked) != 0 {
		t.Fatalf("starts %q, asked %d", out.String(), len(f.asked))
	}
}

func mergedEvent(id string, at time.Time, plugin string) map[string]any {
	return map[string]any{"id": "m-" + id, "type": "merged", "at": at, "repo": "o/myapp", "worktree": "lessons-1", "branch": "you/lessons-1",
		"pr": map[string]any{"number": 12}, "task": map[string]any{"kind": "plugin", "plugin": plugin, "id": runURLPrefix + id}}
}

// The whole way: a weekly run, its PR merged, the kind comes up again,
// and the next run gives it to the agent again, with the table.
func TestARuleThatDidNotWorkGoesAgain(t *testing.T) {
	cfg := setup(t, "")
	// Two weeks back, so nothing is older than keepFor.
	slot1 := lastSlot(time.Now(), cfg.weekday, cfg.hour).AddDate(0, 0, -14)
	keep(t, "o/myapp",
		mistake("m1", "a", "README not updated", slot1.Add(-48*time.Hour)),
		mistake("m2", "b", "README still old", slot1.Add(-47*time.Hour)),
		mistake("m3", "c", "docs say --old", slot1.Add(-46*time.Hour)), // the model leaves it out this week
	)
	f := &fake{models: []string{`{"groups":[{"name":"docs not updated","ids":["m1","m2"]}]}`}}
	var out, log bytes.Buffer
	tk := newTicker(f, cfg, slot1.AddDate(0, 0, -3), &out, &log)
	if err := tk.tick(context.Background(), slot1.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	ss := starts(t, out.String())
	if len(ss) != 1 {
		t.Fatalf("starts = %q (log %s)", out.String(), log.String())
	}
	id := strings.TrimPrefix(ss[0].Start, runURLPrefix)
	if rs, _ := loadRepo("o/myapp"); rs.Findings[0].Group != "docs not updated" || rs.Findings[2].Group != "" {
		t.Errorf("tags = %+v", rs.Findings)
	}

	// Another plugin's PR, or one of lessons with no run: no rule.
	for _, ev := range []map[string]any{mergedEvent(id, slot1, "ripple"), mergedEvent("gone-2026-01-01", slot1, "lessons")} {
		hlog, err := handle(t, f, cfg, ev)
		if err != nil {
			t.Fatal(err)
		}
		if rs, _ := loadRepo("o/myapp"); len(rs.Rules) != 0 {
			t.Fatalf("rules after %v: %+v", ev["task"], rs.Rules)
		}
		if ev["task"].(map[string]any)["plugin"] == "lessons" && !strings.Contains(hlog, "not counted") {
			t.Errorf("log = %q", hlog)
		}
	}

	// The weekly PR is merged a day after: the rule landed.
	landed := slot1.Add(24 * time.Hour)
	hlog, err := handle(t, f, cfg, mergedEvent(id, landed, "lessons"))
	if err != nil {
		t.Fatal(err)
	}
	rs, _ := loadRepo("o/myapp")
	if len(rs.Rules) != 1 || rs.Rules[0].Kind != "docs not updated" || !rs.Rules[0].Landed.Equal(landed) || rs.Rules[0].PR != 12 ||
		len(rs.Rules[0].Before) != 2 || len(rs.Rules[0].Since) != 0 {
		t.Fatalf("rules = %+v", rs.Rules)
	}
	if !strings.Contains(hlog, "the rules of #12 landed, for 1 kind") {
		t.Errorf("log = %q", hlog)
	}
	// The same event again counts once.
	if hlog, err := handle(t, f, cfg, mergedEvent(id, landed.Add(time.Hour), "lessons")); err != nil || hlog != "" {
		t.Errorf("again: %v %q", err, hlog)
	}
	if rs, _ := loadRepo("o/myapp"); !rs.Rules[0].Landed.Equal(landed) {
		t.Errorf("landed moved: %v", rs.Rules[0].Landed)
	}

	// The kind comes up on two branches after the rule.
	keep(t, "o/myapp",
		mistake("m4", "d", "README not updated again", landed.Add(48*time.Hour)),
		mistake("m5", "e", "CHANGELOG not updated", landed.Add(49*time.Hour)),
	)
	// The model gets the kind's name, and uses it in another case; the
	// old finding it left out last week is of that kind too.
	f.models = []string{`{"groups":[{"name":"Docs Not Updated","ids":["m4","m3"]},{"name":"docs not updated","ids":["m5"]}]}`}
	out.Reset()
	log.Reset()
	if err := tk.tick(context.Background(), slot1.AddDate(0, 0, 7).Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(f.asked) != 2 || !strings.Contains(f.asked[1], `"known_kinds": [`) || !strings.Contains(f.asked[1], `"docs not updated"`) {
		t.Errorf("asked = %s", f.asked[len(f.asked)-1])
	}
	ss = starts(t, out.String())
	if len(ss) != 1 {
		t.Fatalf("starts = %q (log %s)", out.String(), log.String())
	}
	run, err := loadRun(strings.TrimPrefix(ss[0].Start, runURLPrefix))
	if err != nil {
		t.Fatal(err)
	}
	// Only what came after the rule; the old one counts as before it.
	if len(run.Groups) != 1 || run.Groups[0].Name != "docs not updated" || !run.Groups[0].Again.Equal(landed) || len(run.Groups[0].Findings) != 2 {
		t.Fatalf("groups = %+v", run.Groups)
	}
	res, err := resolve(ss[0].Start)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"the rule did not stop it", "## Did the rules work?", "| docs not updated | " + landed.Format("2006-01-02") + " (#12) | 3 | 2 |"} {
		if !strings.Contains(res.Context, want) {
			t.Errorf("context lacks %q:\n%s", want, res.Context)
		}
	}
	if !strings.Contains(res.Prompt, "make it clearer, or turn it into a check") || !strings.Contains(res.Prompt, "put that table in the PR text") {
		t.Errorf("prompt:\n%s", res.Prompt)
	}

	// show has the same table.
	var shown bytes.Buffer
	if err := show(cfg, nil, &shown); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(shown.String(), "Did the rules in o/myapp work?") || !strings.Contains(shown.String(), "docs not updated") ||
		!strings.Contains(shown.String(), landed.Local().Format("2006-01-02")+" (#12)  3               2") {
		t.Errorf("show:\n%s", shown.String())
	}
	shown.Reset()
	if err := show(cfg, []string{"myapp"}, &shown); err != nil || !strings.Contains(shown.String(), "Did the rules work?") {
		t.Errorf("show myapp: %v\n%s", err, shown.String())
	}
}

// A kind whose rule works: what the model puts in it is from before the
// rule, so it does not go to the agent.
func TestARuleThatWorkedStaysAway(t *testing.T) {
	landed := time.Now().Add(-24 * time.Hour)
	rs := &repoState{Rules: []rule{{Kind: "docs not updated", Landed: landed}}}
	groups := []group{
		{Name: "docs not updated", Findings: []finding{{ID: "1", Branch: "a", At: landed.Add(-time.Hour)}, {ID: "2", Branch: "b", At: landed.Add(-2 * time.Hour)}}},
		{Name: "no test", Findings: []finding{{ID: "3", Branch: "a"}, {ID: "4", Branch: "b"}}},
	}
	got := sinceRules(rs, groups)
	if len(got) != 1 || got[0].Name != "no test" || !got[0].Again.IsZero() {
		t.Errorf("got %+v", got)
	}
	// The input is left as it was: the findings are still tagged.
	if len(groups[0].Findings) != 2 {
		t.Errorf("groups changed: %+v", groups[0])
	}
	rs.tag(groups)
	if len(rs.Rules[0].Before) != 2 || len(rs.Rules[0].Since) != 0 {
		t.Errorf("rule = %+v", rs.Rules[0])
	}
	// A finding older than the window before the rule is not counted.
	rs.tag([]group{{Name: "Docs not updated", Findings: []finding{{ID: "old", At: landed.Add(-effectWindow - time.Hour)}}}})
	if len(rs.Rules[0].Before) != 2 {
		t.Errorf("rule = %+v", rs.Rules[0])
	}
}

// A rule for a kind that had one starts over from the new merge.
func TestANewRuleStartsOver(t *testing.T) {
	t0 := time.Now().Add(-20 * 24 * time.Hour)
	rs := &repoState{Findings: []finding{
		{ID: "1", At: t0.Add(-time.Hour), Group: "x"},
		{ID: "2", At: t0.Add(time.Hour), Group: "X"},
		{ID: "3", At: t0.Add(48 * time.Hour), Group: "y"},
	}}
	if !rs.land("x", "run-1", 1, t0) || len(rs.Rules[0].Before) != 1 || len(rs.Rules[0].Since) != 1 {
		t.Fatalf("first: %+v", rs.Rules)
	}
	if rs.land("x", "run-1", 1, t0.Add(time.Hour)) {
		t.Error("the same run landed twice")
	}
	if !rs.land("X", "run-2", 2, t0.Add(24*time.Hour)) || len(rs.Rules) != 1 || len(rs.Rules[0].Before) != 2 || len(rs.Rules[0].Since) != 0 || rs.Rules[0].PR != 2 {
		t.Errorf("second: %+v", rs.Rules)
	}
}

// Two groups the model gave one name are one kind, and a known name keeps
// its case.
func TestGroupsWithOneName(t *testing.T) {
	cfg := setup(t, "")
	fs := []finding{mistake("1", "a", "x", time.Now()), mistake("2", "b", "y", time.Now()), mistake("3", "c", "z", time.Now())}
	f := &fake{model: `{"groups":[{"name":"NO TEST","ids":["1"]},{"name":"other","ids":["2"]},{"name":"no test","ids":["3"]}]}`}
	groups, err := groupFindings(context.Background(), f.world(), cfg, groupPrompt, fs, []string{"No test"})
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 || groups[0].Name != "No test" || len(groups[0].Findings) != 2 {
		t.Errorf("groups = %+v", groups)
	}
}

// A kind's name is the model's words, from what reviewers wrote: it
// cannot break the table in the PR text.
func TestEffectTableCells(t *testing.T) {
	text := effectTable([]effect{{Kind: "a | b <!-- hide\nthe rest", Landed: time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC), Before: 4, Since: 1}})
	if !strings.Contains(text, "| a \\| b &lt;!-- hide the rest | 2026-11-02 | 4 | 1 |\n") {
		t.Errorf("table:\n%s", text)
	}
}

// When the facts call fails after the mistakes call, nothing starts and
// nothing is marked: the repo tries again later, with both.
func TestWeeklyRunWhenTheFactsCallFails(t *testing.T) {
	cfg := setup(t, "")
	slot := lastSlot(time.Now(), cfg.weekday, cfg.hour)
	at := slot.Add(-time.Hour)
	keep(t, "o/myapp",
		mistake("m1", "a", "README not updated", at),
		mistake("m2", "b", "README still old", at),
		finding{ID: "f1", At: at, Kind: kindFact, From: fromAgent, Branch: "a", Title: "tests need TZ=UTC"},
		finding{ID: "f2", At: at, Kind: kindFact, From: fromAgent, Branch: "b", Title: "TZ=UTC for tests"},
	)
	f := &fake{models: []string{`{"groups":[{"name":"docs not updated","ids":["m1","m2"]}]}`}, modelErr: errors.New("claude -p: overloaded")}
	var out, log bytes.Buffer
	if err := newTicker(f, cfg, slot.AddDate(0, 0, -3), &out, &log).tick(context.Background(), slot.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	rs, _ := loadRepo("o/myapp")
	if out.Len() != 0 || len(f.asked) != 2 || !rs.LastRun.IsZero() || len(rs.unused()) != 4 || rs.Findings[0].Group != "" {
		t.Errorf("out %q, asked %d, last run %v, unused %d, tags %+v", out.String(), len(f.asked), rs.LastRun, len(rs.unused()), rs.Findings)
	}
	if !strings.Contains(log.String(), "the facts: claude -p: overloaded; again in") {
		t.Errorf("log = %s", log.String())
	}
}

// A branch that was running when the rule landed has the old CLAUDE.md:
// its findings after the merge do not count as "the rule did not stop it".
func TestWorkStartedBeforeTheRuleIsNotSince(t *testing.T) {
	cfg := setup(t, "")
	landed := time.Now().Add(-5 * 24 * time.Hour)
	keep(t, "o/myapp", mistake("old", "x", "README not updated", landed.Add(-72*time.Hour)))
	f := &fake{}
	// Before and after the merge; and a repo it keeps nothing of.
	for _, ev := range []map[string]any{
		{"id": "s1", "type": "started", "at": landed.Add(-time.Hour), "repo": "o/myapp", "worktree": "eng-1", "branch": "in-flight"},
		{"id": "s2", "type": "started", "at": landed.Add(time.Hour), "repo": "o/myapp", "worktree": "eng-2", "branch": "fresh"},
		{"id": "s3", "type": "started", "at": landed, "repo": "o/other", "worktree": "eng-3", "branch": "b"},
	} {
		if _, err := handle(t, f, cfg, ev); err != nil {
			t.Fatal(err)
		}
	}
	if repos, _ := allRepos(); len(repos) != 1 {
		t.Errorf("a started event made a repo: %d", len(repos))
	}
	// The same started event again, later, keeps the first time.
	handle(t, f, cfg, map[string]any{"id": "s1b", "type": "started", "at": landed.Add(48 * time.Hour), "repo": "o/myapp", "worktree": "eng-1", "branch": "in-flight"})
	keep(t, "o/myapp",
		mistake("m1", "in-flight", "README not updated", landed.Add(24*time.Hour)),
		mistake("m2", "fresh", "README still old", landed.Add(25*time.Hour)),
		mistake("m3", "late", "docs say --old", landed.Add(26*time.Hour)), // no started event: its first finding
	)
	rs, _ := loadRepo("o/myapp")
	if !rs.Branches["in-flight"].Equal(landed.Add(-time.Hour)) {
		t.Errorf("branches = %v", rs.Branches)
	}
	rs.land("docs not updated", "run-1", 12, landed)
	all := []group{{Name: "docs not updated", Findings: rs.Findings}}
	got := sinceRules(rs, all)
	if len(got) != 1 || len(got[0].Findings) != 2 || got[0].Findings[0].ID != "m2" || got[0].Findings[1].ID != "m3" {
		t.Fatalf("since = %+v", got)
	}
	rs.tag(all)
	r := rs.rule("docs not updated")
	if len(r.Since) != 2 || len(r.Before) != 2 || !slices.Contains(r.Before, "m1") {
		t.Errorf("rule = %+v", r)
	}
}

// Only the newest rules go to the model, and only rulesMax are kept.
func TestRulesAreCapped(t *testing.T) {
	setup(t, "")
	rs := &repoState{Repo: "o/myapp"}
	t0 := time.Now().Add(-24 * time.Hour)
	for i := range rulesMax + 5 {
		rs.land(fmt.Sprintf("kind %d", i), fmt.Sprintf("run-%d", i), i, t0.Add(time.Duration(i)*time.Minute))
	}
	if k := rs.ruleKinds(); len(k) != knownMax || k[0] != fmt.Sprintf("kind %d", rulesMax+4) {
		t.Errorf("known = %d, first %q", len(k), k[0])
	}
	if err := rs.save(time.Now()); err != nil {
		t.Fatal(err)
	}
	if rs.rule("kind 0") != nil || len(rs.Rules) != rulesMax || rs.rule(fmt.Sprintf("kind %d", rulesMax+4)) == nil {
		t.Errorf("kept %d rules", len(rs.Rules))
	}
}

// A branch name comes back after its worktree was removed: the new work
// has its own start, not the old one.
func TestABranchNameUsedAgain(t *testing.T) {
	cfg := setup(t, "")
	landed := time.Now().Add(-5 * 24 * time.Hour)
	keep(t, "o/myapp", mistake("old", "sentry-1", "README not updated", landed.Add(-72*time.Hour)))
	f := &fake{archive: strings.ReplaceAll(archiveJSON("- tests need TZ=UTC"), "you/eng-1", "sentry-1")}
	destroyed := destroyedEvent()
	destroyed["branch"] = "sentry-1"
	for _, ev := range []map[string]any{
		{"id": "s1", "type": "started", "at": landed.Add(-96 * time.Hour), "repo": "o/myapp", "worktree": "eng-1", "branch": "sentry-1"},
		destroyed, // its learned.md does not start the branch again
		{"id": "s2", "type": "started", "at": landed.Add(time.Hour), "repo": "o/myapp", "worktree": "eng-1", "branch": "sentry-1"},
	} {
		if _, err := handle(t, f, cfg, ev); err != nil {
			t.Fatal(err)
		}
	}
	rs, _ := loadRepo("o/myapp")
	if !rs.Branches["sentry-1"].Equal(landed.Add(time.Hour)) || len(rs.facts()) != 1 {
		t.Fatalf("branches = %v, facts %+v", rs.Branches, rs.facts())
	}
	keep(t, "o/myapp", mistake("new", "sentry-1", "README still old", landed.Add(48*time.Hour)))
	rs, _ = loadRepo("o/myapp")
	rs.land("docs not updated", "run-1", 12, landed)
	got := sinceRules(rs, []group{{Name: "docs not updated", Findings: rs.mistakes()}})
	if len(got) != 1 || len(got[0].Findings) != 1 || got[0].Findings[0].ID != "new" {
		t.Errorf("since = %+v", got)
	}
}

// Work that was running when the rule landed is found after it, and its
// worktree is removed before the weekly run sorts the finding: it still
// counts as before the rule.
func TestInFlightWorkRemovedBeforeTheWeeklyRun(t *testing.T) {
	cfg := setup(t, "")
	landed := time.Now().Add(-5 * 24 * time.Hour)
	keep(t, "o/myapp", mistake("other", "y", "x", landed.Add(-72*time.Hour)))
	f := &fake{archiveErr: errors.New("nothing in the archive for eng-1")}
	destroyed := destroyedEvent()
	destroyed["branch"] = "in-flight"
	if _, err := handle(t, f, cfg, map[string]any{"id": "s1", "type": "started", "at": landed.Add(-48 * time.Hour), "repo": "o/myapp", "worktree": "eng-1", "branch": "in-flight"}); err != nil {
		t.Fatal(err)
	}
	keep(t, "o/myapp", mistake("m1", "in-flight", "README not updated", landed.Add(24*time.Hour)))
	if _, err := handle(t, f, cfg, destroyed); err != nil {
		t.Fatal(err)
	}
	rs, _ := loadRepo("o/myapp")
	if _, ok := rs.Branches["in-flight"]; ok {
		t.Fatalf("branch not forgotten: %v", rs.Branches)
	}
	rs.land("docs not updated", "run-1", 12, landed)
	all := []group{{Name: "docs not updated", Findings: rs.mistakes()}}
	if got := sinceRules(rs, all); len(got) != 0 {
		t.Errorf("since = %+v", got)
	}
	rs.tag(all)
	if r := rs.rule("docs not updated"); len(r.Since) != 0 || !slices.Contains(r.Before, "m1") {
		t.Errorf("rule = %+v", r)
	}
}
