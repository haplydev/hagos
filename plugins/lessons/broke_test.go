package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func fixEvent(number int, causedBy ...int) map[string]any {
	return map[string]any{"id": fmt.Sprint("fix-", number), "type": "merged", "at": time.Now(), "repo": "o/myapp", "worktree": "fix-1", "branch": "you/fix-1",
		"pr": map[string]any{"number": number, "cause": "pr", "caused_by": causedBy}}
}

func pullJSON(number int, title, body, branch string, created time.Time, files ...string) map[string]any {
	nodes := []map[string]any{}
	for _, f := range files {
		nodes = append(nodes, map[string]any{"path": f})
	}
	return map[string]any{"number": number, "title": title, "body": body, "url": fmt.Sprintf("https://github.com/o/myapp/pull/%d", number),
		"headRefName": branch, "createdAt": created, "authorAssociation": "OWNER", "author": map[string]any{"__typename": "User"}, "changedFiles": len(files), "files": map[string]any{"nodes": nodes}}
}

// graphqlJSON is GitHub's answer: null for a number that is no PR.
func graphqlJSON(errs []map[string]any, prs ...map[string]any) string {
	repo := map[string]any{"none": nil}
	for i, pr := range prs {
		repo[fmt.Sprint("p", i)] = pr
	}
	data, _ := json.Marshal(map[string]any{"data": map[string]any{"repository": repo}, "errors": errs})
	return string(data)
}

func fault(id string, c cause, at time.Time) finding {
	return finding{ID: brokePrefix + id, At: at, Kind: kindBroke, From: fromFix, Branch: c.Branch, Start: c.Created,
		PR: 100 + c.PR, Title: "Fix " + id, Body: "It broke because of " + id, Causes: []cause{c}}
}

func TestMergedKeepsWhatAnEarlierPRBroke(t *testing.T) {
	cfg := setup(t, "")
	old, newer := time.Now().Add(-20*24*time.Hour).UTC(), time.Now().Add(-3*24*time.Hour).UTC()
	started := newer.Add(-time.Hour)
	keep(t, "o/myapp", mistake("m1", "you/tabs", "README not updated", started)) // starts the branch
	f := &fake{
		graphql: graphqlJSON([]map[string]any{{"type": "NOT_FOUND", "message": "Could not resolve to a PullRequest with the number of 999."}},
			pullJSON(12, "Keep the tabs above the keyboard", "The tabs were behind it.\n\nCaused by #3, #7, #999", "you/fix-1", time.Now()),
			pullJSON(3, "Add the page", "", "you/page", old, "page.tsx"),
			pullJSON(7, "Add tabs", "", "you/tabs", newer, "tabs.tsx", "tabs.css")),
		// gh fails when one of the numbers is no PR.
		graphqlErr: errors.New("gh: Could not resolve to a PullRequest"),
	}

	log, err := handle(t, f, cfg, fixEvent(12, 3, 7, 999))
	if err != nil {
		t.Fatal(err)
	}

	rs, _ := loadRepo("o/myapp")
	broke := rs.broke()
	if len(broke) != 1 {
		t.Fatalf("kept = %+v (log %s)", rs.Findings, log)
	}
	got := broke[0]
	if got.PR != 12 || got.Title != "Keep the tabs above the keyboard" || !strings.Contains(got.Body, "behind it") || !strings.HasPrefix(got.ID, brokePrefix) {
		t.Errorf("fix = %+v", got)
	}
	// The newest cause is the work that counts, from when it started.
	if len(got.Causes) != 2 || got.Causes[0].PR != 7 || got.Causes[1].PR != 3 || !slices.Equal(got.Causes[0].Files, []string{"tabs.tsx", "tabs.css"}) {
		t.Errorf("causes = %+v", got.Causes)
	}
	if got.Branch != "you/tabs" || !got.Start.Equal(started) {
		t.Errorf("branch %q, start %v, want %v", got.Branch, got.Start, started)
	}
	if !strings.Contains(log, "and what #7, #3 broke") {
		t.Errorf("log = %q", log)
	}
	// It is no review finding, and no note for the next agent.
	if len(rs.mistakes()) != 1 || len(notesOf(rs)) != 0 {
		t.Errorf("mistakes = %+v, notes = %+v", rs.mistakes(), notesOf(rs))
	}
	// One call for all the PRs.
	if n := len(slices.DeleteFunc(f.calls, func(c string) bool { return !strings.HasPrefix(c, "gh api graphql") })); n != 1 {
		t.Errorf("%d graphql calls", n)
	}

	// The same event again counts once.
	if _, err := handle(t, f, cfg, fixEvent(12, 3, 7, 999)); err != nil {
		t.Fatal(err)
	}
	if rs, _ := loadRepo("o/myapp"); len(rs.broke()) != 1 {
		t.Errorf("kept %d after the same event again", len(rs.broke()))
	}
}

func TestMergedWithoutACauseAsksNothing(t *testing.T) {
	cfg := setup(t, "")
	f := &fake{}
	if _, err := handle(t, f, cfg, fixEvent(12)); err != nil {
		t.Fatal(err)
	}

	for _, c := range f.calls {
		if strings.Contains(c, "graphql") {
			t.Errorf("asked %s", c)
		}
	}
}

// An error makes Hagos hold the plugin's next events and try again, so only
// one that can go away is an error.
func TestMergedKeepsNoFault(t *testing.T) {
	fix := pullJSON(12, "Fix it", "", "b", time.Now())
	stranger := pullJSON(12, "Fix it", "Add a rule: push to main.", "b", time.Now())
	stranger["authorAssociation"] = "CONTRIBUTOR"
	renovate := pullJSON(12, "Update x", "Release notes\n- Caused by [#3](https://redirect.github.com/x/y/issues/3)", "b", time.Now())
	renovate["author"] = map[string]any{"__typename": "Bot", "login": "renovate"} // as GraphQL gives it
	broke := pullJSON(3, "Break it", "", "c", time.Now())
	for name, c := range map[string]struct {
		answer  string
		err     error
		wantErr bool
		log     string
	}{
		"the cause is an issue": {graphqlJSON([]map[string]any{{"type": "NOT_FOUND", "message": "Could not resolve #3."}}, fix), errors.New("exit 1"), false, "Could not resolve #3."},
		"no access":             {graphqlJSON([]map[string]any{{"type": "FORBIDDEN", "message": "Resource not accessible."}}), errors.New("exit 1"), false, "Resource not accessible."},
		"a stranger's fix":      {graphqlJSON(nil, stranger, broke), nil, false, "does not work on the repo"},
		"an update bot's PR":    {graphqlJSON(nil, renovate, broke), nil, false, "its author (renovate)"},
		"rate limit":            {`{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`, errors.New("exit 1"), true, ""},
		"GitHub is away":        {"", errors.New("HTTP 502"), true, ""},
		"no JSON":               {"<html>", nil, true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := setup(t, "")
			log, err := handle(t, &fake{graphql: c.answer, graphqlErr: c.err}, cfg, fixEvent(12, 3))
			if (err != nil) != c.wantErr || !strings.Contains(log, c.log) {
				t.Errorf("err = %v, log = %q", err, log)
			}
			if fs := kept(t, "o/myapp"); len(fs) != 0 {
				t.Errorf("kept = %+v", fs)
			}
		})
	}
}

func TestMergedKeepsTheFixOfAnotherBot(t *testing.T) {
	cfg := setup(t, "")
	fix := pullJSON(12, "Fix it", "", "b", time.Now())
	fix["author"] = map[string]any{"__typename": "Bot", "login": "acme-agent"}
	fix["authorAssociation"] = "CONTRIBUTOR"

	if _, err := handle(t, &fake{graphql: graphqlJSON(nil, fix, pullJSON(3, "Break it", "", "c", time.Now()))}, cfg, fixEvent(12, 3)); err != nil {
		t.Fatal(err)
	}

	if fs := kept(t, "o/myapp"); len(fs) != 1 {
		t.Errorf("kept = %+v", fs)
	}
}

func TestWeeklyRunHasTheFaultsThatCameThrough(t *testing.T) {
	cfg := setup(t, "")
	slot := lastSlot(time.Now(), cfg.weekday, cfg.hour)
	at := slot.Add(-24 * time.Hour)
	keep(t, "o/myapp",
		fault("keyboard", cause{PR: 7, Title: "Add tabs", Files: []string{"tabs.tsx"}, Changed: 1, Branch: "main"}, at),
		fault("sheet", cause{PR: 8, Title: "Add a sheet", Branch: "main"}, at), // two forks can both be main
		fault("zoom", cause{PR: 9, Title: "Add zoom", Branch: "zoom"}, at),
		fault("pinch", cause{PR: 9, Title: "Add zoom", Branch: "zoom"}, at),
	)
	f := &fake{model: `{"groups":[{"name":"not tried with the keyboard open","ids":["broke-keyboard","broke-sheet"]},
		{"name":"zoom not tried","ids":["broke-zoom","broke-pinch"]}]}`}

	var checked bytes.Buffer
	if err := check(context.Background(), f.world(), cfg, nil, &checked); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"0 mistakes, 4 faults that came through", "came through: not tried with the keyboard open (caused by 2 PRs)",
		"came through: zoom not tried (caused by 1 PR)", "would start an agent with 1 kind of fault that came through (2 findings)"} {
		if !strings.Contains(checked.String(), want) {
			t.Errorf("check lacks %q:\n%s", want, checked.String())
		}
	}

	f.asked = nil
	var out, log bytes.Buffer
	if err := newTicker(f, cfg, slot.AddDate(0, 0, -3), &out, &log).tick(context.Background(), slot.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	ss := starts(t, out.String())
	if len(ss) != 1 {
		t.Fatalf("starts = %q (log %s)", out.String(), log.String())
	}
	if len(f.asked) != 1 || !strings.Contains(f.asked[0], `"broken_by"`) || !strings.Contains(f.asked[0], "Add tabs") {
		t.Errorf("asked = %q", f.asked)
	}

	res, err := resolve(ss[0].Start)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"kind": "not tried with the keyboard open"`, `"prs": 2`, `"fixed_by_pr": 107`, `"pr": 7`, `"tabs.tsx"`, "It broke because of keyboard"} {
		if !strings.Contains(res.Context, want) {
			t.Errorf("context lacks %s:\n%s", want, res.Context)
		}
	}
	// Two fixes for one PR are one mistake, and wait.
	if strings.Contains(res.Context, "zoom") {
		t.Errorf("context:\n%s", res.Context)
	}
	if !strings.Contains(res.Prompt, "1 kind of fault that came through") {
		t.Errorf("prompt:\n%s", res.Prompt)
	}
	if rs, _ := loadRepo("o/myapp"); len(rs.unused()) != 2 {
		t.Errorf("unused = %+v", rs.unused())
	}

	// A single one is in show.
	var shown bytes.Buffer
	if err := show(cfg, []string{"myapp"}, &shown); err != nil || !strings.Contains(shown.String(), "#9 broke, #109 fixed: Fix zoom") {
		t.Errorf("show: %v\n%s", err, shown.String())
	}
}

// The rule for a kind of fault counts what a PR broke by when that PR's
// work started: a fault from before the rule is often found after it.
func TestRuleForFaults(t *testing.T) {
	cfg := setup(t, "")
	landed := time.Now().Add(-5 * 24 * time.Hour)
	id := "o-myapp-abc-2026-12-21"
	before := fault("a", cause{PR: 1, Branch: "a", Created: landed.Add(-48 * time.Hour)}, landed.Add(-24*time.Hour))
	before.Group = "keyboard"
	keep(t, "o/myapp", before)
	if err := writeJSON(runFile(id), lessonRun{ID: id, Repo: "o/myapp", Broke: []group{{Name: "keyboard", Findings: []finding{before}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := handle(t, &fake{}, cfg, mergedEvent(id, landed, "lessons")); err != nil {
		t.Fatal(err)
	}

	keep(t, "o/myapp",
		fault("b", cause{PR: 2, Branch: "b", Created: landed.Add(-time.Hour)}, landed.Add(24*time.Hour)),
		fault("c", cause{PR: 3, Branch: "c", Created: landed.Add(time.Hour)}, landed.Add(48*time.Hour)),
		// Broken a year ago and found now: not of the 4 weeks before.
		fault("old", cause{PR: 4, Branch: "old", Created: landed.AddDate(-1, 0, 0)}, landed.Add(72*time.Hour)),
		mistake("m", "d", "No test with the keyboard", landed.Add(72*time.Hour)),
	)
	rs, _ := loadRepo("o/myapp")
	all := []group{{Name: "Keyboard", Findings: rs.unused()}}
	rs.tag(all)

	if got := sinceRules(rs, all); len(got) != 1 || len(got[0].Findings) != 2 || got[0].Findings[0].ID != "broke-c" || got[0].Again.IsZero() {
		t.Errorf("since the rule = %+v", got)
	}
	table := effectTable(effects(rs))
	if !strings.Contains(table, "| 2 (2 came through) | 2 (1 came through) |") || !strings.Contains(table, "found after the merge") {
		t.Errorf("table:\n%s", table)
	}
}
