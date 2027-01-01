package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// fake is Hagos, git and claude, and a clock.
type fake struct {
	repos   []repo                       // what hagos repos -o json gives (name, path)
	origins map[string]string            // checkout → origin URL
	heads   map[string]string            // checkout → the sha of origin/HEAD
	files   map[string]map[string]string // checkout → its files, for git archive
	help    string                       // claude --help
	archive map[string]string            // repo → what hagos archive -o json gives
	onAsk   func(args []string)          // runs while the agent looks for an answer

	pick, wiki, answer          string
	pickErr, wikiErr, answerErr error
	fetchErr, extractErr        error
	spawnErr                    error
	startErr                    error      // what hagos --detach fails with
	started                     [][]string // the hagos --detach calls

	calls    []string // "pick", "wiki <dir>", "ask <dir>", "fetch <checkout>", "extract <checkout>"
	stdin    []string // what each claude got on stdin
	args     [][]string
	spawned  [][]string
	now      time.Time
	extracts int
}

func (f *fake) world() *world {
	return &world{
		now: func() time.Time { return f.now },
		run: func(ctx context.Context, dir, stdin, name string, args ...string) (string, error) {
			switch {
			case name == hagos() && args[0] == "repos":
				data, _ := json.Marshal(map[string]any{"repos": f.repos})
				return string(data), nil
			case name == hagos() && args[0] == "archive":
				if out, ok := f.archive[args[2]]; ok {
					return out, nil
				}
				return `{"archive": []}`, nil
			case name == hagos() && args[0] == "--detach":
				f.started = append(f.started, args)
				if f.startErr != nil {
					return "", f.startErr
				}
				return "Queued as #4 (job j1). The watch service starts it within about 10 seconds when there is room.\n", nil
			case name == "git" && args[0] == "remote":
				if u, ok := f.origins[dir]; ok {
					return u + "\n", nil
				}
				return "", errors.New("no such remote")
			case name == "git" && args[0] == "rev-parse" && args[1] == "--verify":
				if sha, ok := f.heads[dir]; ok && strings.HasPrefix(args[3], "refs/remotes/origin/HEAD") {
					return sha + "\n", nil
				}
				return "", errors.New("exit status 1")
			case name == "git" && args[0] == "rev-parse":
				return "origin/main\n", nil
			case name == "git" && args[0] == "fetch":
				f.calls = append(f.calls, "fetch "+dir)
				return "", f.fetchErr
			case name == "git" && args[0] == "log":
				return "abc1234 Add payments\n", nil
			case name == "git" || name == "tar":
				return "ok", nil
			case name == "claude" && args[0] == "--help":
				return f.help, nil
			case name == "claude":
				f.stdin = append(f.stdin, stdin)
				f.args = append(f.args, args)
				switch args[1] {
				case pickPrompt:
					f.calls = append(f.calls, "pick")
					return f.pick, f.pickErr
				case wikiPrompt:
					f.calls = append(f.calls, "wiki "+dir)
					return f.wiki, f.wikiErr
				case askPrompt:
					f.calls = append(f.calls, "ask "+dir)
					if f.onAsk != nil {
						f.onAsk(args)
					}
					return f.answer, f.answerErr
				}
			}
			return "", errors.New("unexpected: " + name + " " + strings.Join(args, " "))
		},
		extract: func(ctx context.Context, path, sha, dir string) error {
			f.calls = append(f.calls, "extract "+path)
			f.extracts++
			if f.extractErr != nil {
				return f.extractErr
			}
			for name, text := range f.files[path] {
				p := filepath.Join(dir, filepath.FromSlash(name))
				os.MkdirAll(filepath.Dir(p), 0o755)
				os.WriteFile(p, []byte(text), 0o644)
			}
			return nil
		},
		spawn: func(args []string) error {
			f.spawned = append(f.spawned, args)
			return f.spawnErr
		},
	}
}

const (
	shaA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// world sets up a state folder and three repos: api and web on GitHub,
// notes not.
func newFake(t *testing.T) *fake {
	t.Helper()
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	t.Setenv("HAGOS_PLUGIN_CONFIG", "")
	t.Setenv("HAGOS_PLUGIN_ON", "true")
	t.Setenv("HAGOS", "hagos")
	return &fake{
		repos: []repo{{Name: "api", Path: "/src/api"}, {Name: "web", Path: "/src/web"}, {Name: "notes", Path: "/src/notes"}},
		origins: map[string]string{
			"/src/api": "git@github.com:acme/api.git",
			"/src/web": "https://github.com/acme/web",
		},
		heads: map[string]string{"/src/api": shaA, "/src/web": shaB, "/src/notes": shaA},
		files: map[string]map[string]string{
			"/src/api": {"src/auth/session.ts": "check()\n", "README.md": "api"},
			"/src/web": {"app/login.tsx": "<Login/>\n"},
		},
		help: "  --tools --restricted --add-dir --permission-mode --no-session-persistence --strict-mcp-config --safe-mode",
		now:  time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC),
	}
}

func cfgOf(t *testing.T, conf string) config {
	t.Helper()
	t.Setenv("HAGOS_PLUGIN_CONFIG", conf)
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestConfig(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_ON", "")
	c := cfgOf(t, "")
	if c.Model != "sonnet" || c.WikiModel != "haiku" || c.MaxRepos != 3 || c.EveryHours != 24 || !c.on {
		t.Errorf("defaults = %+v", c)
	}
	c = cfgOf(t, `{"model":"opus","repos":[" api ","api","acme/web"],"max_repos":1}`)
	if c.Model != "opus" || c.MaxRepos != 1 || !slices.Equal(c.Repos, []string{"api", "acme/web"}) {
		t.Errorf("config = %+v", c)
	}
	if !c.wants(repo{Name: "web", GitHub: "acme/web"}) || c.wants(repo{Name: "notes"}) {
		t.Error("wants by name or owner/name")
	}
	for _, bad := range []string{`{"model":"--tools Bash"}`, `{"wiki_model":"a b"}`, `{"max_repos":"x"}`} {
		t.Setenv("HAGOS_PLUGIN_CONFIG", bad)
		if _, err := loadConfig(); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
	t.Setenv("HAGOS_PLUGIN_ON", "false")
	if c := cfgOf(t, ""); c.on {
		t.Error("off in the config, but on")
	}
}

func TestGitHubName(t *testing.T) {
	for url, want := range map[string]string{
		"git@github.com:acme/api.git":          "acme/api",
		"https://github.com/acme/web":          "acme/web",
		"https://github.com/acme/web.git/":     "acme/web",
		"ssh://git@github.com/acme/my.repo":    "acme/my.repo",
		"https://gitlab.com/acme/api.git":      "",
		"https://github.com.evil.com/acme/api": "",
		"":                                     "",
	} {
		if got := githubName(url); got != want {
			t.Errorf("githubName(%q) = %q, want %q", url, got, want)
		}
	}
}

func TestParseAsk(t *testing.T) {
	o, err := parseAsk([]string{"--repo", "api, web", "-o", "json", "--", "where", "is", "-x", "set?"})
	if err != nil || o.question != "where is -x set?" || !slices.Equal(o.repos, []string{"api", "web"}) || !o.json {
		t.Errorf("parseAsk = %+v, %v", o, err)
	}
	o, err = parseAsk([]string{"--repo=api", "what", "--repo", "web"})
	if err != nil || o.question != "what" || !slices.Equal(o.repos, []string{"api", "web"}) {
		t.Errorf("flags after words = %+v, %v", o, err)
	}
	for _, bad := range [][]string{
		{}, {"--"}, {"  "}, {"--repo"}, {"-o", "yaml", "q"}, {"--bogus", "q"},
		{"--save", "../../x", "q"}, {strings.Repeat("x", questionMax+1)},
		{"--follow", "x", "q"}, {"--follow"}, {"--issue"}, {"--issue", "x", "q"}, {"--issue", "x", "--repo", "a,b", "q"}, {"--issue", "x", "--repo", "a", "--keep", "q"},
		{"--keep", "--save", "20261207-120000-aaaaaaaaaaaa", "q"},
	} {
		if _, err := parseAsk(bad); err == nil {
			t.Errorf("parseAsk(%q): no error", bad)
		}
	}
}

func TestAskPicksAndLinks(t *testing.T) {
	f := newFake(t)
	cfg := cfgOf(t, `{"max_repos":2}`)
	os.MkdirAll(filepath.Dir(wikiPath("api")), 0o700)
	os.WriteFile(wikiPath("api"), []byte("# api\n\nThe backend: login, sessions."), 0o600)
	f.pick = "Sure:\n[\"API\", \"nope\", \"api\"]"
	f.answer = "It is checked in api/src/auth/session.ts:1-3 (see also api/src/made/up.ts:9, /x/api/src/auth/session.ts:2, web/app/login.tsx:1 and api/src/auth/session.ts:0)."
	var out, log bytes.Buffer
	if err := askCmd(context.Background(), f.world(), cfg, []string{"where is the session token checked?"}, &out, &log); err != nil {
		t.Fatal(err)
	}
	// More repos than max_repos: the cheap model picks, from the wiki or
	// the README. Its made-up names and doubles are dropped.
	if f.calls[0] != "pick" || !strings.Contains(f.stdin[0], "The backend: login") || !strings.Contains(f.stdin[0], `"max_repos": 2`) {
		t.Errorf("pick: %q %q", f.calls, f.stdin[0])
	}
	snap := filepath.Join(stateDir(), "snapshots", key("api"), shaA)
	if want := []string{"pick", "extract /src/api", "ask " + snap}; !slices.Equal(f.calls, want) {
		t.Errorf("calls = %q, want %q", f.calls, want)
	}
	// The agent only reads: Read, Grep and Glob, restricted to its folder.
	args := strings.Join(f.args[1], " ")
	for _, want := range []string{"--tools Read,Grep,Glob", "--restricted", "--strict-mcp-config", "--permission-mode dontAsk", "--model sonnet"} {
		if !strings.Contains(args, want) {
			t.Errorf("claude args %q: no %q", args, want)
		}
	}
	if !strings.Contains(f.stdin[1], snap) || !strings.Contains(f.stdin[1], "The backend") {
		t.Errorf("the agent's data: %s", f.stdin[1])
	}
	// Only places in the repos asked, that are files there.
	want := "  api/src/auth/session.ts:1-3  https://github.com/acme/api/blob/" + shaA + "/src/auth/session.ts#L1-L3\n"
	if !strings.HasSuffix(out.String(), "Read in api (origin/main at aaaaaaa).\n"+want) {
		t.Errorf("out = %q", out.String())
	}
	if !strings.Contains(log.String(), "Looking in api") {
		t.Errorf("log = %q", log.String())
	}
}

func TestAskRepoFlagAndJSON(t *testing.T) {
	f := newFake(t)
	cfg := cfgOf(t, "")
	f.answer = "In notes/a.md:2 and web/app/login.tsx:1."
	f.files["/src/notes"] = map[string]string{"a.md": "x\ny\n"}
	var out bytes.Buffer
	if err := askCmd(context.Background(), f.world(), cfg, []string{"--repo", "acme/web,notes", "-o", "json", "q"}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(f.calls, "pick") {
		t.Error("picked with --repo")
	}
	// The first repo is the working folder, the next one is added.
	webSnap := filepath.Join(stateDir(), "snapshots", key("web"), shaB)
	notesSnap := filepath.Join(stateDir(), "snapshots", key("notes"), shaA)
	if !slices.Contains(f.calls, "ask "+webSnap) || !strings.Contains(strings.Join(f.args[0], " "), "--add-dir "+notesSnap) {
		t.Errorf("calls %q args %q", f.calls, f.args)
	}
	var a answer
	if err := json.Unmarshal(out.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	if a.Picked || len(a.Repos) != 2 || a.Repos[0].GitHub != "acme/web" || len(a.Links) != 2 {
		t.Fatalf("answer = %+v", a)
	}
	// notes is not on GitHub: the file in its checkout.
	if a.Links[0].File != filepath.FromSlash("/src/notes/a.md") || a.Links[0].URL != "" || a.Links[1].URL == "" {
		t.Errorf("links = %+v", a.Links)
	}
	// A copy that is there is used again.
	n := f.extracts
	if err := askCmd(context.Background(), f.world(), cfg, []string{"--repo", "web", "q"}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if f.extracts != n {
		t.Error("copied the repo again")
	}
}

func TestAskFew(t *testing.T) {
	f := newFake(t)
	f.answer = "No."
	// Not more repos than max_repos: all of them, no picking.
	if err := askCmd(context.Background(), f.world(), cfgOf(t, ""), []string{"q"}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(f.calls, "pick") || len(f.args) != 1 || strings.Count(strings.Join(f.args[0], " "), "--add-dir") != 2 {
		t.Errorf("calls %q args %q", f.calls, f.args)
	}
}

func TestAskFails(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fake)
		args  []string
		conf  string
		want  string
	}{
		{"no repo fits", func(f *fake) { f.pick = "[]" }, []string{"q"}, `{"max_repos":1}`, "no repo seems to fit"},
		{"pick fails", func(f *fake) { f.pickErr = errors.New("claude -p: not logged in") }, []string{"q"}, `{"max_repos":1}`, "not logged in (name them with --repo)"},
		{"unknown repo", func(f *fake) {}, []string{"--repo", "nope", "q"}, "", `no repo called "nope"; Hagos knows: api, notes, web`},
		{"no repos", func(f *fake) {}, []string{"q"}, `{"repos":["other"]}`, "no repos to look in"},
		{"empty repo", func(f *fake) { delete(f.heads, "/src/api") }, []string{"--repo", "api", "q"}, "", "api: no commit to read"},
		{"copy fails", func(f *fake) { f.extractErr = errors.New("disk full") }, []string{"--repo", "api", "q"}, "", "copying api at aaaaaaa: disk full"},
		{"agent fails", func(f *fake) { f.answerErr = errors.New("took too long") }, []string{"--repo", "api", "q"}, "", "took too long"},
		{"no answer", func(f *fake) {}, []string{"--repo", "api", "q"}, "", "no answer"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			c.setup(f)
			err := askCmd(context.Background(), f.world(), cfgOf(t, c.conf), c.args, &bytes.Buffer{}, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want %q", err, c.want)
			}
			// A copy that failed leaves nothing half made.
			if c.name == "copy fails" {
				if ents, _ := os.ReadDir(filepath.Join(stateDir(), "snapshots", key("api"))); len(ents) != 0 {
					t.Errorf("left %v", ents)
				}
			}
		})
	}
}

func TestFindLinks(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "a b"), 0o755)
	os.WriteFile(filepath.Join(dir, "main.go"), nil, 0o644)
	os.MkdirAll(filepath.Join(dir, "pkg"), 0o755)
	repos := []askedRepo{{Name: "api", GitHub: "acme/api", SHA: shaA, dir: dir}}
	links := findLinks("api/main.go:10-4, `api/main.go:10-4`, api/pkg:1, api/../main.go:1, xapi/main.go:2, api/main.go:3-9", repos)
	if len(links) != 2 || links[0].Ref != "api/main.go:10-4" || links[0].End != 0 || links[1].End != 9 {
		t.Fatalf("links = %+v", links)
	}
	if links[1].URL != "https://github.com/acme/api/blob/"+shaA+"/main.go#L3-L9" {
		t.Errorf("url = %s", links[1].URL)
	}
	if got := githubLink("o/r", shaA, "a b/c#d.go", 1, 0); got != "https://github.com/o/r/blob/"+shaA+"/a%20b/c%23d.go#L1" {
		t.Errorf("escaped = %s", got)
	}
}

func TestWatchMakesWikis(t *testing.T) {
	f := newFake(t)
	cfg := cfgOf(t, `{"repos":["api","web"],"every_hours":6}`)
	w := f.world()
	repos, err := w.repos(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	f.wiki = "Here is the page:\n# api\n\nThe backend."
	var log bytes.Buffer
	tick(context.Background(), w, cfg, repos, &log)
	// One a tick, the first without a wiki, from a copy, without a fetch.
	// The copy is only for the wiki: it is gone after.
	tmp := filepath.Join(stateDir(), "snapshots", key("api"), ".tmp-")
	if len(f.calls) != 2 || f.calls[0] != "extract /src/api" || !strings.HasPrefix(f.calls[1], "wiki "+tmp) {
		t.Fatalf("calls = %q", f.calls)
	}
	if _, err := os.Stat(strings.TrimPrefix(f.calls[1], "wiki ")); err == nil {
		t.Error("the wiki's copy is kept")
	}
	if got := readWiki("api"); got != "# api\n\nThe backend.\n" {
		t.Errorf("wiki = %q", got)
	}
	if args := strings.Join(f.args[0], " "); !strings.Contains(args, "--model haiku") || !strings.Contains(args, "--tools Read,Grep,Glob") {
		t.Errorf("wiki args = %q", args)
	}
	f.calls = nil
	tick(context.Background(), w, cfg, repos, &log)
	if len(f.calls) != 2 || !strings.HasPrefix(f.calls[1], "wiki "+filepath.Join(stateDir(), "snapshots", key("web"), ".tmp-")) {
		t.Fatalf("second tick: %q", f.calls)
	}
	// All made, nothing merged: nothing to do. notes is not in repos.
	f.calls = nil
	tick(context.Background(), w, cfg, repos, &log)
	if len(f.calls) != 0 {
		t.Fatalf("third tick: %q", f.calls)
	}

	// A merge in acme/api: not before every_hours after the wiki.
	merged := func(repo string, at time.Time) {
		ev, _ := json.Marshal(map[string]any{"type": "merged", "repo": repo, "at": at})
		if err := handleEvent(bytes.NewReader(ev)); err != nil {
			t.Fatal(err)
		}
	}
	merged("acme/api", f.now.Add(time.Hour))
	if err := handleEvent(strings.NewReader(`{"type":"pr","repo":"acme/web"}`)); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(2 * time.Hour)
	tick(context.Background(), w, cfg, repos, &log)
	if len(f.calls) != 0 {
		t.Fatalf("before every_hours: %q", f.calls)
	}
	// After it: fetch, and the same commit only marks it checked.
	f.now = f.now.Add(5 * time.Hour)
	tick(context.Background(), w, cfg, repos, &log)
	if !slices.Equal(f.calls, []string{"fetch /src/api"}) {
		t.Fatalf("same commit: %q", f.calls)
	}
	f.calls = nil
	tick(context.Background(), w, cfg, repos, &log)
	if len(f.calls) != 0 {
		t.Fatalf("checked, still: %q", f.calls)
	}
	// A new commit: the wiki is made again, from the old one and the
	// commits since. A fetch that fails goes on with what is there.
	merged("ACME/api", f.now.Add(time.Minute))
	f.now = f.now.Add(7 * time.Hour)
	f.heads["/src/api"] = shaB
	f.fetchErr = errors.New("offline")
	f.wiki = "# api\n\nThe backend, with payments."
	f.stdin = nil
	tick(context.Background(), w, cfg, repos, &log)
	if len(f.stdin) != 1 || !strings.Contains(f.stdin[0], "The backend.") || !strings.Contains(f.stdin[0], "abc1234 Add payments") {
		t.Fatalf("calls %q stdin %q", f.calls, f.stdin)
	}
	s, _ := read()
	if ws := s.Wikis["api"]; ws.SHA != shaB || !ws.Checked.Equal(f.now) || readWiki("api") != "# api\n\nThe backend, with payments.\n" {
		t.Errorf("wiki state = %+v", ws)
	}
	if !strings.Contains(log.String(), "offline (making the wiki from what is here)") {
		t.Errorf("log = %q", log.String())
	}
}

func TestWatchWikiFails(t *testing.T) {
	f := newFake(t)
	cfg := cfgOf(t, `{"repos":["api"]}`)
	w := f.world()
	repos, _ := w.repos(context.Background())
	f.wiki = "   "
	var log bytes.Buffer
	tick(context.Background(), w, cfg, repos, &log)
	if !strings.Contains(log.String(), "api: no wiki: the agent wrote no wiki") {
		t.Errorf("log = %q", log.String())
	}
	// Not again each minute.
	f.calls = nil
	f.now = f.now.Add(time.Hour)
	tick(context.Background(), w, cfg, repos, &log)
	if len(f.calls) != 0 {
		t.Errorf("tried again at once: %q", f.calls)
	}
	f.now = f.now.Add(retryAfter)
	f.wiki = "# api"
	tick(context.Background(), w, cfg, repos, &log)
	s, _ := read()
	if readWiki("api") == "" || len(s.Failed) != 0 {
		t.Errorf("after the retry: %q %+v", readWiki("api"), s.Failed)
	}
	var out bytes.Buffer
	if err := listWikis(cfg, repos, f.now, &out); err != nil || !strings.Contains(out.String(), "api   origin/main at aaaaaaa, 0m ago") {
		t.Errorf("list = %q, %v", out.String(), err)
	}
}

func TestCutWiki(t *testing.T) {
	if got := cutWiki("ok:\n# a\n## b"); got != "# a\n## b" {
		t.Errorf("preamble: %q", got)
	}
	if got := cutWiki("text with # inside\nmore"); got != "text with # inside\nmore" {
		t.Errorf("no heading: %q", got)
	}
	long := "# a\n" + strings.Repeat("ééé\n", wikiMax)
	if got := cutWiki(long); len(got) > wikiMax || !strings.HasSuffix(got, "ééé") {
		t.Errorf("long: %d %q", len(got), got[len(got)-10:])
	}
}

func TestWikiCmd(t *testing.T) {
	f := newFake(t)
	cfg := cfgOf(t, "")
	f.wiki = "# web"
	var out bytes.Buffer
	if err := wikiCmd(context.Background(), f.world(), cfg, []string{"web"}, &out, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "wiki --make web") {
		t.Errorf("no wiki yet: %v", err)
	}
	if err := wikiCmd(context.Background(), f.world(), cfg, []string{"--make", "acme/web"}, &out, &bytes.Buffer{}); err != nil || out.String() != "# web\n" {
		t.Fatalf("make: %q, %v", out.String(), err)
	}
	if !slices.Contains(f.calls, "fetch /src/web") {
		t.Errorf("no fetch: %q", f.calls)
	}
	for _, bad := range [][]string{{"--make"}, {"a", "b"}, {"--x"}} {
		if err := wikiCmd(context.Background(), f.world(), cfg, bad, &out, &bytes.Buffer{}); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestPhoneAsk(t *testing.T) {
	f := newFake(t)
	var out bytes.Buffer
	if err := phoneAsk(f.world(), strings.NewReader(`{"question":" where? ","repo":"api"}`), &out); err != nil {
		t.Fatal(err)
	}
	var r struct{ ID string }
	json.Unmarshal(out.Bytes(), &r)
	if !answerID.MatchString(r.ID) {
		t.Fatalf("id = %q", out.String())
	}
	if want := []string{"ask", "--save", r.ID, "--repo", "api", "--", "where?"}; len(f.spawned) != 1 || !slices.Equal(f.spawned[0], want) {
		t.Errorf("spawned %q", f.spawned)
	}
	if page, _ := os.ReadFile(filepath.Join(pagesDir(), "index.html")); string(page) != pageHTML {
		t.Error("no page")
	}
	type savedJSON struct {
		Status, Question, Error, Answer string
		Links                           []link
	}
	saved := func(id string) savedJSON {
		var s savedJSON
		data, _ := os.ReadFile(filepath.Join(answersDir(), id+".json"))
		json.Unmarshal(data, &s)
		return s
	}
	if s := saved(r.ID); s.Status != "working" || s.Question != "where?" {
		t.Errorf("saved = %+v", s)
	}
	// The background ask writes its answer there.
	f.answer = "api/src/auth/session.ts:1"
	if err := askCmd(context.Background(), f.world(), cfgOf(t, ""), f.spawned[0][1:], &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if s := saved(r.ID); s.Status != "done" || s.Answer == "" || len(s.Links) != 1 {
		t.Errorf("done = %+v", s)
	}
	// And its error.
	f.answerErr = errors.New("took too long")
	askCmd(context.Background(), f.world(), cfgOf(t, ""), f.spawned[0][1:], &bytes.Buffer{}, &bytes.Buffer{})
	if s := saved(r.ID); s.Status != "failed" || s.Error == "" || s.Answer != "" {
		t.Errorf("failed = %+v", s)
	}

	// Bad questions start nothing.
	for _, in := range []string{`{"question":""}`, `{"question":"q","repo":"--x"}`, `{"question":"q","repo":"a b"}`, `nope`} {
		if err := phoneAsk(f.world(), strings.NewReader(in), &out); err == nil {
			t.Errorf("%s: no error", in)
		}
	}
	if len(f.spawned) != 1 {
		t.Errorf("spawned %d", len(f.spawned))
	}
	// A start that fails is saved as failed.
	f.spawnErr = errors.New("no such file")
	out.Reset()
	if err := phoneAsk(f.world(), strings.NewReader(`{"question":"q"}`), &out); err == nil {
		t.Error("no error")
	}
	ids := readIndex(t)
	if s := saved(ids[len(ids)-1]); s.Status != "failed" || s.Error != "no such file" {
		t.Errorf("start failed = %+v", s)
	}
}

func readIndex(t *testing.T) []string {
	t.Helper()
	var ids []string
	data, _ := os.ReadFile(filepath.Join(answersDir(), "index.json"))
	json.Unmarshal(data, &ids)
	return ids
}

func TestAnswersKept(t *testing.T) {
	f := newFake(t)
	ask := func() string {
		t.Helper()
		var out bytes.Buffer
		if err := phoneAsk(f.world(), strings.NewReader(`{"question":"q"}`), &out); err != nil {
			t.Fatal(err)
		}
		var r struct{ ID string }
		json.Unmarshal(out.Bytes(), &r)
		return r.ID
	}
	// The first stays working: it is kept past answersKeep while it is.
	running := ask()
	var first string
	for i := range answersKeep + 2 {
		f.now = f.now.Add(time.Second)
		id := ask()
		saveAnswer(id, "q", &answer{Answer: "a"}, nil, f.now)
		if i == 0 {
			first = id
		}
	}
	ids := readIndex(t)
	if len(ids) != answersKeep || !slices.Contains(ids, running) || slices.Contains(ids, first) {
		t.Errorf("kept %d, the running one %v, the first done one %v", len(ids), slices.Contains(ids, running), slices.Contains(ids, first))
	}
	if _, err := os.Stat(filepath.Join(answersDir(), first+".json")); err == nil {
		t.Error("the oldest answer is still there")
	}
	// Two working: a third waits. One lost (20 minutes) does not count.
	second := ask()
	var out bytes.Buffer
	if err := phoneAsk(f.world(), strings.NewReader(`{"question":"q"}`), &out); !errors.Is(err, errBusy) {
		t.Errorf("a third at once: %v", err)
	}
	if len(f.spawned) != answersKeep+4 {
		t.Errorf("spawned %d", len(f.spawned))
	}
	f.now = f.now.Add(lostAfter)
	saveAnswer(second, "q", &answer{Answer: "a"}, nil, f.now)
	ask()
	// The lost one is pruned now like the others.
	for range answersKeep {
		f.now = f.now.Add(time.Second)
		saveAnswer(ask(), "q", &answer{Answer: "a"}, nil, f.now)
	}
	if slices.Contains(readIndex(t), running) {
		t.Error("a lost answer is kept for ever")
	}
}

func TestPruneSnapshots(t *testing.T) {
	f := newFake(t)
	w := f.world()
	old, err := w.snapshot(context.Background(), repo{Name: "api", Path: "/src/api"}, shaA)
	if err != nil {
		t.Fatal(err)
	}
	fresh, _ := w.snapshot(context.Background(), repo{Name: "api", Path: "/src/api"}, shaB)
	day := f.now.Add(-25 * time.Hour)
	os.Chtimes(old, day, day)
	pruneSnapshots(time.Now())
	if _, err := os.Stat(old); err == nil {
		t.Error("an old copy is kept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("a copy read now is gone")
	}
}

func TestDoctorAndDescribe(t *testing.T) {
	f := newFake(t)
	cfg := cfgOf(t, "")
	lines := doctor(context.Background(), f.world(), cfg)
	if len(lines) != 2 || !lines[1].OK {
		t.Errorf("doctor = %+v", lines)
	}
	f.help = "--tools"
	if lines := doctor(context.Background(), f.world(), cfg); lines[1].OK || lines[1].Fix != "claude update" {
		t.Errorf("an old claude: %+v", lines[1])
	}
	var out bytes.Buffer
	if err := run(context.Background(), f.world(), []string{"describe"}, nil, &out, &out); err != nil {
		t.Fatal(err)
	}
	var d struct {
		Hooks, Events, Actions []string
		Page                   string
	}
	json.Unmarshal(out.Bytes(), &d)
	if !slices.Equal(d.Events, []string{"merged"}) || !slices.Equal(d.Actions, []string{"phone", "work"}) || d.Page != "Ask" || !slices.Contains(d.Hooks, "watch") {
		t.Errorf("describe = %s", out.String())
	}
}

func TestCopyDropsOutsideLinks(t *testing.T) {
	f := newFake(t)
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o600)
	w := f.world()
	extract := w.extract
	w.extract = func(ctx context.Context, path, sha, dir string) error {
		if err := extract(ctx, path, sha, dir); err != nil {
			return err
		}
		os.MkdirAll(filepath.Join(dir, "docs"), 0o755)
		os.Symlink(filepath.Join(outside, "secret"), filepath.Join(dir, "abs"))
		os.Symlink("../../../secret", filepath.Join(dir, "docs", "up"))
		os.Symlink("up", filepath.Join(dir, "docs", "chain"))
		os.Symlink("../README.md", filepath.Join(dir, "docs", "readme"))
		return nil
	}
	dir, err := w.snapshot(context.Background(), repo{Name: "api", Path: "/src/api"}, shaA)
	if err != nil {
		t.Fatal(err)
	}
	for name, kept := range map[string]bool{"abs": false, "docs/up": false, "docs/chain": true, "docs/readme": true, "README.md": true} {
		if _, err := os.Lstat(filepath.Join(dir, name)); (err == nil) != kept {
			t.Errorf("%s: kept %v, want %v", name, err == nil, kept)
		}
	}
	// chain points at up, which is gone: it leads nowhere now.
	if _, err := os.Stat(filepath.Join(dir, "docs", "chain")); err == nil {
		t.Error("docs/chain still leads somewhere")
	}
}

func TestPrintAnswerTermSafe(t *testing.T) {
	var out bytes.Buffer
	printAnswer(&out, &answer{Answer: "red \x1b[31mtext\x1b]0;title\x07 ok\n\tnext", Repos: []askedRepo{{Name: "api", Ref: "origin/main", SHA: shaA}}})
	if strings.ContainsAny(out.String(), "\x1b\x07") || !strings.HasPrefix(out.String(), "red [31mtext]0;title ok\n\tnext\n") {
		t.Errorf("out = %q", out.String())
	}
}

// hagos "a question?" asks with --keep: the answer is saved for the
// phone app, and the JSON has its id and the prompt for work. A follow-up
// gets the thread and the repos of the answer before it.
func TestKeepAndFollow(t *testing.T) {
	f := newFake(t)
	cfg := cfgOf(t, "")
	f.answer = "Yes, in api/src/auth/session.ts:1."
	var out bytes.Buffer
	if err := askCmd(context.Background(), f.world(), cfg, []string{"--keep", "--repo", "api", "-o", "json", "--", "is the token checked?"}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var first answer
	if err := json.Unmarshal(out.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if !answerID.MatchString(first.ID) || !slices.Equal(readIndex(t), []string{first.ID}) {
		t.Fatalf("id %q, index %q", first.ID, readIndex(t))
	}
	if s, err := loadAnswer(first.ID); err != nil || s.Status != "done" || s.Answer != f.answer {
		t.Errorf("saved = %+v, %v", s, err)
	}
	for _, want := range []string{"is the token checked?\n\nI asked this as a question first", "(api at origin/main aaaaaaa)", "The answer:\nYes, in api/src/auth/session.ts:1."} {
		if !strings.Contains(first.Work, want) {
			t.Errorf("work prompt has no %q:\n%s", want, first.Work)
		}
	}
	if page, _ := os.ReadFile(filepath.Join(pagesDir(), "index.html")); string(page) != pageHTML {
		t.Error("no page")
	}

	// The follow-up: no --repo, so the repos of the answer before.
	f.answer = "Only there."
	out.Reset()
	if err := askCmd(context.Background(), f.world(), cfg, []string{"--keep", "--follow", first.ID, "-o", "json", "--", "and in web?"}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var next answer
	json.Unmarshal(out.Bytes(), &next)
	if next.Follows != first.ID || len(next.Thread) != 1 || next.Thread[0].Question != "is the token checked?" || len(next.Repos) != 1 || next.Repos[0].Name != "api" {
		t.Errorf("follow-up = %+v", next)
	}
	if in := f.stdin[len(f.stdin)-1]; !strings.Contains(in, `"earlier"`) || !strings.Contains(in, "Yes, in api/src/auth/session.ts:1.") {
		t.Errorf("the agent did not get the thread: %s", in)
	}
	if !strings.Contains(next.Work, "What I asked before it") || !strings.Contains(next.Work, "Question: is the token checked?") || !strings.HasPrefix(next.Work, "and in web?") {
		t.Errorf("work prompt:\n%s", next.Work)
	}
	// A failed answer, or one that is not there, takes no follow-up.
	saveAnswer(first.ID, "q", nil, errors.New("took too long"), f.now)
	for _, id := range []string{first.ID, "20261207-120000-000000000000"} {
		if err := askCmd(context.Background(), f.world(), cfg, []string{"--follow", id, "q"}, &bytes.Buffer{}, &bytes.Buffer{}); err == nil {
			t.Errorf("follow %s: no error", id)
		}
	}
	// --keep has no limit: you wait for it at the terminal.
	for range maxWorking + 1 {
		addToIndex(savedAnswer{ID: newAnswerID(f.now), Status: "working", Question: "q", At: f.now}, true)
	}
	if err := askCmd(context.Background(), f.world(), cfg, []string{"--keep", "--repo", "api", "q"}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Errorf("--keep while others work: %v", err)
	}
}

func TestCutThread(t *testing.T) {
	var long []turn
	for i := range 6 {
		long = append(long, turn{Question: strconv.Itoa(i), Answer: "a"})
	}
	if got := cutThread(long); len(got) != threadTurns || got[0].Question != "2" {
		t.Errorf("cut = %+v", got)
	}
	big := []turn{{"old", strings.Repeat("x", threadMax)}, {"new", "a"}}
	if got := cutThread(big); len(got) != 1 || got[0].Question != "new" {
		t.Errorf("too big = %+v", got)
	}
	one := cutThread([]turn{{"q", strings.Repeat("é", threadMax)}})
	if len(one) != 1 || len(one[0].Question)+len(one[0].Answer) > threadMax || !utf8.ValidString(one[0].Answer) {
		t.Errorf("one too big: %d bytes", len(one[0].Answer))
	}
}

// Do it on the page starts work once, through the queue; a failed start
// can be tried again.
func TestPhoneWork(t *testing.T) {
	f := newFake(t)
	f.answer = "Yes."
	var out bytes.Buffer
	if err := askCmd(context.Background(), f.world(), cfgOf(t, ""), []string{"--keep", "--repo", "web", "-o", "json", "is it used?"}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	var a answer
	json.Unmarshal(out.Bytes(), &a)
	body := `{"id":"` + a.ID + `"}`

	f.startErr = errors.New("hagos --detach: the queue is broken")
	if err := run(context.Background(), f.world(), []string{"work"}, strings.NewReader(body), &out, &out); err == nil {
		t.Fatal("no error")
	}
	if s, _ := loadAnswer(a.ID); s.Worked != nil {
		t.Error("a failed start is kept as started")
	}
	f.startErr = nil
	out.Reset()
	if err := run(context.Background(), f.world(), []string{"work"}, strings.NewReader(body), &out, &out); err != nil {
		t.Fatal(err)
	}
	want := []string{"--detach", "--work", "--repo", "web", "--", a.Work}
	if len(f.started) != 2 || !slices.Equal(f.started[1], want) {
		t.Errorf("started %q", f.started)
	}
	var msg struct{ Message string }
	if json.Unmarshal(out.Bytes(), &msg); !strings.Contains(msg.Message, "starts in web. Queued as #4") {
		t.Errorf("message = %q", out.String())
	}
	if s, _ := loadAnswer(a.ID); s.Worked == nil {
		t.Error("not kept as started")
	}
	// Twice: refused, nothing started.
	if err := phoneWork(context.Background(), f.world(), strings.NewReader(body), &out); err == nil || !strings.Contains(err.Error(), "started at") {
		t.Errorf("twice: %v", err)
	}
	// hagos marks the answers it started work on itself.
	saveAnswer(a.ID, a.Question, &a, nil, f.now)
	if err := run(context.Background(), f.world(), []string{"worked", a.ID}, nil, &out, &out); err != nil {
		t.Fatal(err)
	}
	if err := phoneWork(context.Background(), f.world(), strings.NewReader(body), &out); err == nil {
		t.Error("Do it after hagos started work")
	}
	// A start hagos failed clears its mark: Do it works again.
	if err := run(context.Background(), f.world(), []string{"worked", "--undo", a.ID}, nil, &out, &out); err != nil {
		t.Fatal(err)
	}
	if s, _ := loadAnswer(a.ID); s.Worked != nil {
		t.Error("--undo kept the mark")
	}
	if err := run(context.Background(), f.world(), []string{"worked", "--bogus", a.ID}, nil, &out, &out); err == nil {
		t.Error("worked --bogus: no error")
	}
	if err := run(context.Background(), f.world(), []string{"worked", a.ID}, nil, &out, &out); err != nil {
		t.Fatal(err)
	}
	// Not done, not there, or no id: nothing starts.
	working := newAnswerID(f.now)
	addToIndex(savedAnswer{ID: working, Status: "working", Question: "q", At: f.now}, true)
	for _, in := range []string{`{"id":"` + working + `"}`, `{"id":"20261207-120000-000000000000"}`, `{"id":"../x"}`, `{}`, `nope`} {
		if err := phoneWork(context.Background(), f.world(), strings.NewReader(in), &out); err == nil {
			t.Errorf("%s: no error", in)
		}
	}
	if len(f.started) != 2 {
		t.Errorf("started %d", len(f.started))
	}
}

// Ask more on the page: the phone action passes --follow, for an answer
// that is done.
func TestPhoneAskMore(t *testing.T) {
	f := newFake(t)
	f.answer = "Yes."
	var out bytes.Buffer
	askCmd(context.Background(), f.world(), cfgOf(t, ""), []string{"--keep", "--repo", "api", "-o", "json", "q"}, &out, &bytes.Buffer{})
	var a answer
	json.Unmarshal(out.Bytes(), &a)
	out.Reset()
	if err := phoneAsk(f.world(), strings.NewReader(`{"question":"more?","follow":"`+a.ID+`"}`), &out); err != nil {
		t.Fatal(err)
	}
	if got := f.spawned[0]; !slices.Contains(got, "--follow") || got[slices.Index(got, "--follow")+1] != a.ID {
		t.Errorf("spawned %q", got)
	}
	saveAnswer(a.ID, "q", nil, errors.New("x"), f.now)
	for _, in := range []string{`{"question":"more?","follow":"` + a.ID + `"}`, `{"question":"more?","follow":"nope"}`} {
		if err := phoneAsk(f.world(), strings.NewReader(in), &out); err == nil {
			t.Errorf("%s: no error", in)
		}
	}
}

// The answer goes on GitHub, so it gets no notes from the archive, and shows
// no path of this machine.
func TestAskOnAnIssue(t *testing.T) {
	f := newFake(t)
	f.archive = map[string]string{"api": archiveOf(t, map[string]any{"id": "a1", "repo": "api", "name": "x", "your_messages": []map[string]string{{"text": "secret words"}}})}
	snap := filepath.Join(stateDir(), "snapshots", key("api"), shaA)
	f.answer = "Yes: " + snap + "/src/auth/session.ts:1."
	issue := filepath.Join(t.TempDir(), "issue.json")
	write := func(text string) {
		if err := os.WriteFile(issue, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ask := func() (answer, error) {
		var out bytes.Buffer
		var a answer
		err := askCmd(t.Context(), f.world(), cfgOf(t, ""), []string{"--repo", "api", "--issue", issue, "-o", "json", "--", "should we do this?"}, &out, &bytes.Buffer{})
		if err == nil {
			err = json.Unmarshal(out.Bytes(), &a)
		}
		return a, err
	}

	write(`{"title": "Drop the old header"}`)
	a, err := ask()
	if err != nil || a.Answer != "Yes: api/src/auth/session.ts:1." || len(a.Links) != 1 || a.Repos[0].Finished != 0 {
		t.Errorf("answer = %+v, %v", a, err)
	}
	if !strings.Contains(f.stdin[0], "Drop the old header") || strings.Contains(f.stdin[0], "history") || len(historyLeft(t)) != 0 {
		t.Errorf("the agent got %s", f.stdin[0])
	}

	for _, bad := range []string{"no json", `"` + strings.Repeat("x", issueMax) + `"`} {
		write(bad)
		if _, err := ask(); err == nil {
			t.Errorf("%.10s: no error", bad)
		}
	}

	// Without origin/HEAD it would read commits that are not pushed.
	write("{}")
	w := f.world()
	run := w.run
	w.run = func(ctx context.Context, dir, stdin, name string, args ...string) (string, error) {
		if name == "git" && args[0] == "rev-parse" && args[1] == "--abbrev-ref" {
			return "my-branch\n", nil
		}
		return run(ctx, dir, stdin, name, args...)
	}
	err = askCmd(t.Context(), w, cfgOf(t, ""), []string{"--repo", "api", "--issue", issue, "q"}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "remote set-head origin --auto") {
		t.Errorf("no origin/HEAD: %v", err)
	}
}
