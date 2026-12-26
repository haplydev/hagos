package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/sent"
	"github.com/haplydev/hagos/internal/transcripts"
)

// copiedLog writes Hagos' copy of a session log, and returns where it is.
func copiedLog(t *testing.T, rel string, lines ...string) string {
	t.Helper()
	p := filepath.Join(transcripts.Dir(), filepath.FromSlash(rel))
	writeLines(t, p, lines...)
	return p
}

// claudeLine is a line of a Claude Code log from a session in dir. more is
// put in the record, like `"isSidechain":true,`.
func claudeLine(role, dir, at, more, text string) string {
	content, _ := json.Marshal([]map[string]string{{"type": "text", "text": text}})
	return fmt.Sprintf(`{"type":%q,%s"cwd":%q,"timestamp":%q,"message":{"role":%q,"content":%s}}`, role, more, dir, at, role, content)
}

// foundInLogs searches the transcripts of repo ("" for all), and gives each
// match as <harness>:<from>:<text>.
func foundInLogs(t *testing.T, repo string, args ...string) []string {
	t.Helper()
	ix, err := transcripts.OpenIndex()
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if err := updateIndex(context.Background(), ix, func(string) {}); err != nil {
		t.Fatal(err)
	}

	words := searchWords(args)
	results, err := searchTranscripts(context.Background(), ix, loadArchive(repo), repo, indexQuery(words), words)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, r := range results {
		for _, m := range r.Matches {
			got = append(got, r.Harness+":"+m.From+":"+m.Text)
		}
	}
	return got
}

func TestTranscriptReader(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	const at = "2026-12-01T10:00:00Z"
	dir := "/src/shop/.worktrees/a"
	copiedLog(t, "claude/projects/w/s.jsonl",
		claudeLine("user", dir, at, "", "Your task is in .hagos/prompt-owl-0a1b2c3d.md. Read it and do what it says."),
		claudeLine("user", dir, at, "", "my owl <system-reminder>note owl</system-reminder>"),
		claudeLine("user", dir, at, `"isMeta":true,`, "meta owl"),
		claudeLine("user", dir, at, "", "<command-name>owl</command-name>"),
		claudeLine("assistant", dir, at, "", "claude owl"),
		`{"type":"user","timestamp":"`+at+`","message":{"role":"user","content":[{"type":"tool_result","content":"tool owl"}]}}`,
		`{"type":"assistant","timestamp":"`+at+`","message":{"role":"assistant","content":[{"type":"tool_use","input":{"command":"grep owl"}}]}}`)
	copiedLog(t, "claude/projects/w/s2.jsonl",
		claudeLine("user", dir, at, "", "Your task is in .hagos/prompt-owl-0a1b2c3d.md. Read it and do what it says.\n\nand feed the owl"))
	copiedLog(t, "claude/projects/w/s/subagents/agent-1.jsonl",
		claudeLine("user", dir, at, `"isSidechain":true,`, "side owl"))
	copiedLog(t, "pi/sessions/p.jsonl",
		`{"type":"session","cwd":"/src/shop/.worktrees/a"}`,
		`{"type":"message","timestamp":"`+at+`","message":{"role":"assistant","content":[{"type":"text","text":"pi owl"}]}}`)

	meta := `{"type":"session_meta","payload":{"cwd":"/src/shop/.worktrees/a"%s}}`
	codexText := `{"type":"response_item","timestamp":"` + at + `","payload":{"type":"message","role":%q,"content":[{"type":%q,"text":%q}]}}`
	copiedLog(t, "codex/sessions/c.jsonl",
		fmt.Sprintf(meta, ""),
		fmt.Sprintf(codexText, "user", "input_text", "# AGENTS.md instructions\nowl rules"),
		fmt.Sprintf(codexText, "assistant", "output_text", "codex owl"),
		`{"type":"event_msg","timestamp":"`+at+`","payload":{"type":"agent_message","message":"codex owl"}}`)
	copiedLog(t, "codex/sessions/guardian.jsonl",
		fmt.Sprintf(meta, `,"parent_thread_id":"x"`),
		fmt.Sprintf(codexText, "assistant", "output_text", "guardian owl"))

	agy := "antigravity/brain/c1/.system_generated/logs/"
	copiedLog(t, agy+"transcript.jsonl", `{"type":"PLANNER_RESPONSE","created_at":"`+at+`","content":"short owl"}`)
	copiedLog(t, agy+"transcript_full.jsonl",
		`{"type":"USER_INPUT","created_at":"`+at+`","content":"<USER_REQUEST>\nasked owl\n</USER_REQUEST>"}`,
		`{"type":"PLANNER_RESPONSE","created_at":"`+at+`","content":"full owl"}`,
		`{"type":"GENERIC","created_at":"`+at+`","content":"output owl"}`)

	got := foundInLogs(t, "", "owl")
	slices.Sort(got)
	want := []string{
		"antigravity:agent:full owl", "antigravity:you:asked owl",
		"claude:agent:claude owl", "claude:agent:side owl", "claude:you:and feed the owl", "claude:you:my owl",
		"codex:agent:codex owl",
		"pi:agent:pi owl",
	}
	if !slices.Equal(got, want) {
		t.Errorf("found %q\nwant  %q", got, want)
	}
}

// What Hagos sent to the agent is not yours, while the worktree is there and
// after it is archived.
func TestTranscriptSentPrompts(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	live := filepath.Join(dir, "shop", ".worktrees", "live")
	if err := os.MkdirAll(live, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := sent.Record(live, sent.FromPrompt, "Review the owl diff"); err != nil {
		t.Fatal(err)
	}
	list, err := os.ReadFile(filepath.Join(live, sent.File))
	if err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(dir, "shop", ".worktrees", "gone")
	saveArchived(t, archived{Name: "gone", Repo: "shop", Path: gone}, 5, map[string]string{"sent.jsonl": string(list)})

	for name, dir := range map[string]string{"live": live, "gone": gone} {
		copiedLog(t, "claude/projects/"+name+"/s.jsonl",
			claudeLine("user", dir, "2026-12-01T10:00:00Z", "", "Review the\nowl diff"),
			claudeLine("user", filepath.Join(dir, "api"), "2026-12-01T10:00:00Z", "", name+" owl"))
	}

	got := foundInLogs(t, "shop", "owl")
	slices.Sort(got)
	if want := []string{"claude:you:gone owl", "claude:you:live owl"}; !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
}

func TestSearchTranscriptsWords(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	at := "2026-12-01T10:00:00Z"
	dir := "/src/shop/.worktrees/a"
	copiedLog(t, "claude/projects/w/s.jsonl",
		claudeLine("assistant", dir, at, "", "The Blåbær colour\n\nuse TZ=UTC here && there"),
		claudeLine("assistant", dir, at, "", `say "cheese" to theme pickers`),
		// The words of a phrase are there, but not as it was typed.
		claudeLine("assistant", dir, at, "", "TZ UTC"))

	for _, c := range []struct {
		args []string
		want int
	}{
		{[]string{"blåbær", "COLOUR"}, 1},
		{[]string{"blabær"}, 0},
		{[]string{"blåb"}, 1},                 // the start of a word
		{[]string{"åbær"}, 0},                 // not the start
		{[]string{"colour", "here"}, 0},       // two paragraphs
		{[]string{"theme picker"}, 1},         // a phrase, and the start of its last word
		{[]string{"picker theme"}, 0},         // another order
		{[]string{"tz=utc"}, 1},               // a sign in a word
		{[]string{"here", "&&"}, 1},           // a word that is only signs
		{[]string{"cheese", "&&"}, 0},         // that is not there
		{[]string{`"cheese"`}, 1},             // quotes, as they were written
		{[]string{"cheese", "OR", "nope"}, 0}, // no query language
	} {
		if got := foundInLogs(t, "", c.args...); len(got) != c.want {
			t.Errorf("search %q = %q, want %d", c.args, got, c.want)
		}
	}
	if q := indexQuery([]string{"&&", "—"}); q != "" {
		t.Errorf("only signs: %q, want no query", q)
	}
}

func TestArchiveSearchTranscriptsCmd(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	dir := "/src/shop/.worktrees/a"
	log := copiedLog(t, "claude/projects/w/s.jsonl",
		claudeLine("user", dir, "2026-12-01T10:00:00Z", "", "keep the \x1b[31m owl"),
		claudeLine("assistant", dir, "2026-12-01T11:00:00Z", "", "the owl stays"))
	resumed := copiedLog(t, "claude/projects/w/s2.jsonl",
		claudeLine("user", dir, "2026-12-08T10:00:00Z", "", "a later owl"),
		claudeLine("assistant", dir, "2026-12-01T11:00:00Z", "", "the owl stays")) // told once, here
	copiedLog(t, "claude/projects/w/other.jsonl",
		claudeLine("user", "/src/private/.worktrees/x", "2026-12-02T10:00:00Z", "", "a secret owl"))
	copiedLog(t, "machines/vm-1/claude/projects/w/s.jsonl",
		claudeLine("user", dir, "2026-12-03T10:00:00Z", "", "a far owl"))
	// The first one is s.jsonl's: it is the first removed after it. Then the
	// worktree was made again, and still runs.
	saveArchived(t, archived{Name: "a", Repo: "shop", Path: dir,
		PR: &archivedPR{Number: 4, URL: "https://github.com/o/shop/pull/4", State: "MERGED", Title: "Birds"}}, 2, nil)
	saveArchived(t, archived{Name: "a", Repo: "shop", Path: dir, PR: &archivedPR{Title: "Later birds"}}, 4, nil)

	a := &app{r: &git.Repo{Name: "shop"}, o: options{transcripts: true}}
	search := func(args ...string) string {
		t.Helper()
		return captureStdout(t, func() {
			if err := a.archiveCmd(append([]string{"search"}, args...)); err != nil {
				t.Error(err)
			}
		})
	}

	day := func(s string) string {
		at, _ := time.Parse(time.RFC3339, s)
		return at.Local().Format("2006-01-02")
	}
	want := day("2026-12-08T10:00:00Z") + "  " + dir + " (claude)\n  you: a later owl\n  agent: the owl stays\n  " + resumed + "\n\n" +
		day("2026-12-03T10:00:00Z") + "  " + dir + " (claude on vm-1)\n  you: a far owl\n  " + filepath.Join(transcripts.MachineDir("vm-1"), "claude/projects/w/s.jsonl") + "\n\n" +
		day("2026-12-01T10:00:00Z") + "  shop/a-20261202-120000 (claude)\n  Birds\n  https://github.com/o/shop/pull/4 (merged)\n  you: keep the [31m owl\n  " + log + "\n"
	if got := search("owl"); got != want {
		t.Errorf("search:\n%s\nwant:\n%s", got, want)
	}
	if out := search("fox"); !strings.Contains(out, "Nothing you or an agent wrote") || !strings.Contains(out, "--all") {
		t.Errorf("nothing found: %s", out)
	}
	if err := a.archiveCmd([]string{"search", "&&"}); err == nil {
		t.Error("only signs: no error")
	}

	a.o.all, a.o.output = true, "json"
	var got struct{ Results []transcriptResult }
	if err := json.Unmarshal([]byte(search("owl")), &got); err != nil || len(got.Results) != 4 {
		t.Fatalf("--all -o json: %v %+v", err, got)
	}
	if r := got.Results[3]; r.Session != log || r.Repo != "shop" || r.Archive != "shop/a-20261202-120000" || r.PR.Number != 4 || r.Matches[0].From != "you" {
		t.Errorf("-o json: %+v", r)
	}
	if out := search("fox"); strings.TrimSpace(out) != "{\n  \"results\": []\n}" {
		t.Errorf("nothing found with -o json: %s", out)
	}
}

func TestTranscriptsFlag(t *testing.T) {
	t.Setenv(agentEnvVar, "")
	for _, c := range []struct {
		argv  []string
		agent string
		want  string // in the error, "" for none
	}{
		{[]string{"archive", "search", "owl"}, "1", ""},
		{[]string{"archive", "search", "--transcripts", "owl"}, "", ""},
		{[]string{"archive", "search", "--transcripts", "owl"}, "1", "agents do not search the transcripts"},
		{[]string{"archive", "search", "--transcripts", "owl", "--on", "vm-1"}, "1", "agents do not search the transcripts"},
		{[]string{"archive", "--transcripts"}, "", "--transcripts is for hagos archive search"},
		{[]string{"list", "--transcripts"}, "", "--transcripts is for hagos archive search"},
		{[]string{"fix the login bug", "--transcripts"}, "", "--transcripts is for hagos archive search"},
	} {
		t.Setenv(agentEnvVar, c.agent)
		o, err := parseArgs(c.argv)
		if err == nil {
			err = o.checkTranscripts()
		}
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%q as agent %q: %v, want %q", c.argv, c.agent, err, c.want)
		}
	}
}

func TestWorkOfDir(t *testing.T) {
	home := t.TempDir()
	primary := filepath.Join(home, "shop")
	elsewhere := filepath.Join(home, "trees", "x")
	for _, dir := range []string{filepath.Join(primary, ".git"), filepath.Join(primary, "api"), filepath.Join(elsewhere, "api"), filepath.Join(home, "plain")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeLines(t, filepath.Join(elsewhere, ".git"), "gitdir: "+primary+"/.git/worktrees/x")

	for _, c := range []struct {
		dir        string
		here       bool
		root, repo string
	}{
		{"/gone/shop/.worktrees/eng-1/api", true, "/gone/shop/.worktrees/eng-1", "shop"},
		{"/gone/shop/.worktrees/eng-1", false, "/gone/shop/.worktrees/eng-1", "shop"},
		{filepath.Join(primary, "api"), true, primary, "shop"},
		{filepath.Join(primary, "api"), false, "", ""}, // that folder is on another machine
		{filepath.Join(elsewhere, "api"), true, elsewhere, "shop"},
		{filepath.Join(home, "plain"), true, "", ""},
		{"", true, "", ""},
	} {
		if root, repo := workOfDir(c.dir, c.here); root != c.root || repo != c.repo {
			t.Errorf("workOfDir(%q, %v) = %q, %q, want %q, %q", c.dir, c.here, root, repo, c.root, c.repo)
		}
	}
}

// The watch says once why the index fails, not every 5 minutes.
func TestIndexLog(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	writeLines(t, transcripts.IndexPath(), strings.Repeat("not a database ", 100))
	tl := transcriptLog{}

	out := captureStdout(t, func() {
		tl.index(context.Background())
		tl.index(context.Background())
	})
	if strings.Count(out, "the index of the transcripts") != 1 {
		t.Errorf("logged:\n%s", out)
	}
}
