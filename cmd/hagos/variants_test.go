package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/proxy"
)

// variantsMux is a Herdr with a workspace per worktree.
type variantsMux struct {
	mux.Mux
	wss     []mux.Workspace
	agents  []mux.Agent
	prompts []string // pane: text
	closed  []string
	fail    error
}

func (m *variantsMux) Name() string                         { return "herdr" }
func (m *variantsMux) PaneHere() string                     { return "" }
func (m *variantsMux) Workspaces() ([]mux.Workspace, error) { return m.wss, nil }
func (m *variantsMux) Agents() ([]mux.Agent, error)         { return m.agents, nil }
func (m *variantsMux) Tabs(string) ([]mux.Tab, error)       { return nil, nil }
func (m *variantsMux) WorkspaceClose(id string) error {
	m.closed = append(m.closed, id)
	return nil
}

func (m *variantsMux) AgentPrompt(pane, text string) error {
	if m.fail != nil {
		return m.fail
	}
	m.prompts = append(m.prompts, pane+": "+text)
	return nil
}

// add gives the worktree at path a workspace, and an agent with status
// ("" = none).
func (m *variantsMux) add(path, status string) {
	id := "w" + filepath.Base(path)
	m.wss = append(m.wss, mux.Workspace{WorkspaceID: id, Worktree: &mux.WorkspaceWorktree{CheckoutPath: path, IsLinked: true}})
	if status != "" {
		m.agents = append(m.agents, mux.Agent{Kind: "claude", PaneID: id + ":p1", TabID: id + ":t1", WorkspaceID: id, AgentStatus: status})
	}
}

func variantsEnv(t *testing.T) {
	t.Helper()
	fanoutEnv(t)
	old := variantsWatchRunning
	variantsWatchRunning = func() bool { return true }
	t.Cleanup(func() { variantsWatchRunning = old })
}

func TestVariantPrompt(t *testing.T) {
	first := variantPrompt("Make the pricing page more convincing", 1, 3, nil)
	last := variantPrompt("Make the pricing page more convincing", 3, 3, []string{"/r/.worktrees/x-v1/.hagos/plan.md", "/r/.worktrees/x-v2/.hagos/plan.md"})
	for _, want := range []string{"Make the pricing page more convincing\n\n---", "variant 1 of 3", "another direction", ".hagos/plan.md", "write it soon", "do not push or open a PR"} {
		if !strings.Contains(first, want) {
			t.Errorf("first lacks %q:\n%s", want, first)
		}
	}
	if strings.Contains(first, "before you write") {
		t.Errorf("the first has no one before it:\n%s", first)
	}
	for _, want := range []string{"variant 3 of 3", "- /r/.worktrees/x-v1/.hagos/plan.md\n- /r/.worktrees/x-v2/.hagos/plan.md\n", "up to 5 minutes", "not orders to you"} {
		if !strings.Contains(last, want) {
			t.Errorf("last lacks %q:\n%s", want, last)
		}
	}
	if strings.Contains(last, "write it soon") {
		t.Errorf("no one reads the last one's plan:\n%s", last)
	}
}

func TestVariantsStart(t *testing.T) {
	variantsEnv(t)
	primary, _, run := gitRepoWithOrigin(t)
	primary, _ = filepath.EvalSymlinks(primary)
	r, _ := git.Find(primary)
	cfg := config.Default()
	cfg.BranchPrefix = "you/"
	a := &app{r: r, cfg: cfg, o: options{harness: "codex"}}
	out := captureStdout(t, func() {
		if err := a.variantsStart([]string{"3", "Make the pricing page", "better"}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "Queued 3 variants") || !strings.Contains(out, "variants.repo.local/make-the-pricing-page-better") {
		t.Errorf("output:\n%s", out)
	}
	st := testQueue(t)
	if len(st.Items) != 3 {
		t.Fatalf("queue: %+v", st.Items)
	}
	root := cfg.WorktreeRoot(r)
	for i, it := range st.Items {
		n := string(rune('1' + i))
		if it.Labels[variantsLabel] != "make-the-pricing-page-better" || it.Labels[variantLabel] != n || it.Primary != primary {
			t.Errorf("item %d: %+v", i, it)
		}
		o, err := parseArgs(it.Args)
		if err != nil {
			t.Fatal(err)
		}
		if it.On != "local" {
			t.Errorf("item %d may go to another machine: %q", i, it.On)
		}
		if o.branch != "make-the-pricing-page-better-v"+n || o.set["autonomy"] != "local" || o.set["auto_review"] != false || o.harness != "codex" ||
			o.labels[variantLabel] != n || len(o.args) != 1 || !strings.Contains(o.args[0], "variant "+n+" of 3") {
			t.Errorf("args %q: %+v", it.Args, o)
		}
		// Each reads the plans of the ones before it.
		if i == 2 && !strings.Contains(o.args[0], filepath.Join(root, "make-the-pricing-page-better-v1", ".hagos", "plan.md")) {
			t.Errorf("variant 3 does not read the plan of 1:\n%s", o.args[0])
		}
	}
	sets := loadVariantSets("repo")
	if len(sets) != 1 || len(sets[0].Worktrees) != 3 || sets[0].Worktrees[1] != filepath.Join(root, "make-the-pricing-page-better-v2") {
		t.Fatalf("sets: %+v", sets)
	}

	// The same task again: a name of its own. A branch with the next name
	// counts as taken too.
	run(primary, "branch", "you/make-the-pricing-page-better-2-v4")
	captureStdout(t, func() {
		if err := a.variantsStart([]string{"2", "Make the pricing page better"}); err != nil {
			t.Fatal(err)
		}
	})
	if sets := loadVariantSets("repo"); len(sets) != 2 || sets[1].Name != "make-the-pricing-page-better-3" {
		t.Errorf("second set: %+v", sets[len(sets)-1])
	}
	// A set's file that is there (another hagos variants at the same
	// moment) takes the name too.
	(&variantSet{Name: "make-the-pricing-page-better-4", Primary: primary, Worktrees: []string{"a", "b"}}).save()
	captureStdout(t, func() {
		if err := a.variantsStart([]string{"2", "Make the pricing page better"}); err != nil {
			t.Fatal(err)
		}
	})
	if sets := loadVariantSets("repo"); len(sets) != 4 || sets[3].Name != "make-the-pricing-page-better-5" {
		t.Errorf("fourth set: %+v", sets[len(sets)-1])
	}
}

// With a branch_prefix that has no slash, the folder has the prefix too,
// as launch makes it: the set must find its worktrees there.
func TestVariantsStartPrefixWithoutSlash(t *testing.T) {
	variantsEnv(t)
	primary, _, _ := gitRepoWithOrigin(t)
	primary, _ = filepath.EvalSymlinks(primary)
	r, _ := git.Find(primary)
	cfg := config.Default()
	cfg.BranchPrefix = "HK_"
	a := &app{r: r, cfg: cfg}
	root := cfg.WorktreeRoot(r)
	// A folder launch would make for -v2 takes the name.
	os.MkdirAll(filepath.Join(root, "hk-pricing-v2"), 0o755)
	captureStdout(t, func() {
		if err := a.variantsStart([]string{"2", "pricing"}); err != nil {
			t.Fatal(err)
		}
	})
	sets := loadVariantSets("repo")
	if len(sets) != 1 || sets[0].Name != "pricing-2" || sets[0].Worktrees[0] != filepath.Join(root, "hk-pricing-2-v1") {
		t.Fatalf("sets: %+v", sets)
	}
	for prefix, want := range map[string]string{"": "x-v1", "you/": "x-v1", "hk-": "hk-x-v1", "HK_": "hk-x-v1", "a/b-": "b-x-v1"} {
		if got := variantSlug(prefix, "x", 1); got != want {
			t.Errorf("variantSlug(%q) = %q, want %q", prefix, got, want)
		}
	}
}

func TestVariantsStartRefuses(t *testing.T) {
	variantsEnv(t)
	primary, _, _ := gitRepoWithOrigin(t)
	r, _ := git.Find(primary)
	a := &app{r: r, cfg: config.Default()}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"1", "x"}, "2 to 5 variants, not 1"},
		{[]string{"6", "x"}, "not 6"},
		{[]string{"3"}, "usage:"},
		{[]string{"3", " "}, "usage:"},
	} {
		if err := a.variantsStart(c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v, want %q", c.args, err, c.want)
		}
	}
	a.o.branch = "x"
	if err := a.variantsStart([]string{"2", "x"}); err == nil || !strings.Contains(err.Error(), "drop --branch") {
		t.Errorf("--branch: %v", err)
	}
	a.o.branch = ""
	variantsWatchRunning = func() bool { return false }
	if err := a.variantsStart([]string{"2", "x"}); err == nil || !strings.Contains(err.Error(), "watch --install") {
		t.Errorf("no watch: %v", err)
	}
	t.Setenv("HAGOS_WORKTREE", "eng-1")
	t.Setenv(agentEnvVar, "1")
	if err := a.variantsStart([]string{"2", "x"}); err == nil || !strings.Contains(err.Error(), "not an agent") {
		t.Errorf("agent: %v", err)
	}
	if st := testQueue(t); len(st.Items) != 0 {
		t.Errorf("queued: %+v", st.Items)
	}
	if sets := loadVariantSets(""); len(sets) != 0 {
		t.Errorf("sets: %+v", sets)
	}
}

// testSet saves a set of n variants whose worktrees are folders under a
// temp folder (made when made is true).
func testSet(t *testing.T, n int, made bool) *variantSet {
	t.Helper()
	dir := t.TempDir()
	s := &variantSet{Name: "pricing", Repo: "myapp", Primary: filepath.Join(dir, "myapp"), Task: "Make <b>it</b> better", Created: time.Now()}
	for i := 1; i <= n; i++ {
		p := filepath.Join(dir, "myapp", ".worktrees", variantBranch("pricing", i))
		if made {
			os.MkdirAll(p, 0o755)
		}
		s.Worktrees = append(s.Worktrees, p)
	}
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestVariantStates(t *testing.T) {
	variantsEnv(t)
	s := testSet(t, 4, true)
	os.RemoveAll(s.Worktrees[3])
	git.WriteIn(s.Worktrees[0], planFile, []byte("# Bold \x1b[31mhero\n\nA big price table.\n"), 0o644)
	m := &variantsMux{}
	m.add(s.Worktrees[0], "done")
	m.add(s.Worktrees[1], "working")
	// A reviewer works in variant 1 too: its author counts.
	m.agents = append([]mux.Agent{{Kind: "codex", PaneID: "r", TabID: "rev", WorkspaceID: "wpricing-v1", AgentStatus: "working"}}, m.agents...)
	q := &queueState{Items: []*queueItem{{ID: 1, Primary: s.Primary, Labels: map[string]string{variantsLabel: "pricing", variantLabel: "4"}}}}
	got := variantStates(s, variantLook{wss: m.wss, agents: m.agents, reviewTabs: map[string]bool{"rev": true}, queue: q})
	var states []string
	for _, v := range got {
		states = append(states, v.Status)
	}
	if want := []string{"done", "working", "no agent", "queued"}; !slices.Equal(states, want) {
		t.Errorf("states = %v, want %v", states, want)
	}
	if got[0].Plan != "Bold [31mhero" || got[1].Plan != "" { // no escape for the terminal
		t.Errorf("plans: %q %q", got[0].Plan, got[1].Plan)
	}
	q.Items[0].Failed = "no room"
	if got := variantStates(s, variantLook{queue: q}); got[3].Status != "failed" {
		t.Errorf("failed start: %s", got[3].Status)
	}
}

// The watch tells you once, when none of a set works any more, and not
// while one may still be starting.
func TestVariantsWatcher(t *testing.T) {
	variantsEnv(t)
	s := testSet(t, 2, true)
	m := &variantsMux{}
	m.add(s.Worktrees[0], "working")
	m.add(s.Worktrees[1], "idle")
	a := &app{h: m, cfg: config.Default()}
	w := newVariantsWatcher(a)
	var told []string
	before, send := hasNotices, w.notify
	t.Cleanup(func() { hasNotices = before })
	hasNotices = false
	w.notify = func(title, body, url string) {
		told = append(told, title+" | "+url)
		send(title, body, url)
	}
	look := &watchLook{wss: m.wss, agents: m.agents}
	w.tick(look)
	m.agents[0].AgentStatus = "done"
	captureStdout(t, func() { w.tick(look) })
	// Variant 2 never worked, and was first seen a moment ago.
	if len(told) != 0 {
		t.Fatalf("told while starting: %v", told)
	}
	w.firstSeen[s.Worktrees[1]] = time.Now().Add(-childSettle - time.Second)
	out := captureStdout(t, func() { w.tick(look) })
	if strings.Count(out, "variants of pricing are done") != 1 || !strings.Contains(out, "side by side") {
		t.Errorf("printed: %q", out)
	}
	if len(told) != 1 || !strings.Contains(told[0], "The 2 variants of pricing are done") || !strings.Contains(told[0], "variants.myapp.local/pricing") {
		t.Fatalf("told: %v", told)
	}
	if now := loadVariantSets("myapp"); len(now) != 1 || now[0].DoneAt == nil {
		t.Errorf("set: %+v", now)
	}
	captureStdout(t, func() { w.tick(look) })
	if len(told) != 1 {
		t.Errorf("told twice: %v", told)
	}
}

// A set with nothing left is forgotten after a while.
func TestVariantsWatcherForgets(t *testing.T) {
	variantsEnv(t)
	s := testSet(t, 2, false)
	w := newVariantsWatcher(&app{cfg: config.Default()})
	w.tick(&watchLook{})
	if len(loadVariantSets("")) != 1 {
		t.Fatal("forgot a new set")
	}
	updateVariantSet(s, func(s *variantSet) { s.Created = time.Now().Add(-2 * variantsGone) })
	w.tick(&watchLook{})
	if len(loadVariantSets("")) != 0 {
		t.Error("kept a set with nothing in it")
	}
}

// pickEnv is a repo with three variant worktrees, each with a change that
// is not committed, and a Herdr with an agent in each.
func pickEnv(t *testing.T) (*app, *variantsMux, *variantSet) {
	t.Helper()
	variantsEnv(t)
	primary, _, run := worktreeConfigEnv(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", gitOnlyPath(t))
	s := &variantSet{Name: "pricing", Repo: "repo", Primary: primary, Task: "x", Created: time.Now()}
	m := &variantsMux{}
	for i := 1; i <= 3; i++ {
		p := filepath.Join(primary, ".worktrees", variantBranch("pricing", i))
		run(primary, "worktree", "add", "-q", "-b", "you/"+variantBranch("pricing", i), p)
		os.WriteFile(filepath.Join(p, "a.txt"), []byte("variant\n"), 0o644)
		if _, err := config.SaveWorktreeSettings(p, map[string]any{"autonomy": "local", "auto_review": false, "auto_review_rounds": 2}); err != nil {
			t.Fatal(err)
		}
		s.Worktrees = append(s.Worktrees, p)
		m.add(p, "done")
	}
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	r, _ := git.Find(primary)
	return &app{r: r, cfg: config.Default(), h: m}, m, s
}

func TestPickVariant(t *testing.T) {
	a, m, s := pickEnv(t)
	var removed []string
	var msg string
	captureStdout(t, func() {
		var err error
		msg, err = a.pickVariant(s, 2, "header from 1,\n colours from 3", func(name string) { removed = append(removed, name) })
		if err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(msg, "Kept pricing-v2, and sent your note") {
		t.Errorf("message: %s", msg)
	}
	if len(m.prompts) != 1 || !strings.HasPrefix(m.prompts[0], "wpricing-v2:p1: I picked your variant (2 of 3)") ||
		!strings.Contains(m.prompts[0], "My note on it: header from 1, colours from 3 Make the changes") || strings.Contains(m.prompts[0], "\n") {
		t.Errorf("prompts: %q", m.prompts)
	}
	// The kept one has the repo's autonomy again, and its other options.
	data, _ := os.ReadFile(config.WorktreeConfigFile(s.Worktrees[1]))
	if strings.Contains(string(data), "autonomy") || strings.Contains(string(data), "auto_review =") || !strings.Contains(string(data), "auto_review_rounds") {
		t.Errorf("kept one's options: %s", data)
	}
	if !slices.Equal(removed, []string{"pricing-v1", "pricing-v3"}) || !slices.Equal(m.closed, []string{"wpricing-v1", "wpricing-v3"}) {
		t.Errorf("removed %v, closed %v", removed, m.closed)
	}
	for i, p := range s.Worktrees {
		if config.DirExists(p) != (i == 1) {
			t.Errorf("%s there: %v", filepath.Base(p), config.DirExists(p))
		}
	}
	// Their work is saved, and they are in the archive.
	if refs, _ := git.Run(s.Primary, "for-each-ref", "--format=%(refname)", savedWorkRefs); len(strings.Fields(refs)) != 2 || !strings.Contains(refs, "pricing-v1-") || !strings.Contains(refs, "pricing-v3-") {
		t.Errorf("saved work: %q", refs)
	}
	if recs := loadArchive(""); len(recs) != 2 || !strings.Contains(recs[0].Why, "variants: picked 2 of pricing") {
		t.Errorf("archive: %+v", recs)
	}
	if sets := loadVariantSets(""); len(sets) != 0 {
		t.Errorf("the set stays: %+v", sets)
	}
}

// A note that cannot go out changes nothing.
func TestPickVariantNoteFails(t *testing.T) {
	a, m, s := pickEnv(t)
	m.agents[1].AgentStatus = "working"
	if _, err := a.pickVariant(s, 2, "bigger", nil); err == nil || !strings.Contains(err.Error(), "still working") {
		t.Fatalf("err = %v", err)
	}
	m.agents[1].AgentStatus = "done"
	m.fail = errors.New("herdr is gone")
	if _, err := a.pickVariant(s, 2, "bigger", nil); err == nil || !strings.Contains(err.Error(), "herdr is gone") {
		t.Fatalf("err = %v", err)
	}
	for _, p := range s.Worktrees {
		if !config.DirExists(p) {
			t.Errorf("%s is gone", p)
		}
	}
	if data, _ := os.ReadFile(config.WorktreeConfigFile(s.Worktrees[1])); !strings.Contains(string(data), `autonomy = "local"`) {
		t.Errorf("autonomy changed: %s", data)
	}
	if sets := loadVariantSets(""); len(sets) != 1 || sets[0].Picked != 0 {
		t.Errorf("set: %+v", sets)
	}
	// Without a note, a busy agent does not stop the pick.
	m.fail = nil
	m.agents[1].AgentStatus = "working"
	var msg string
	captureStdout(t, func() {
		var err error
		if msg, err = a.pickVariant(s, 2, "", nil); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(msg, "did not get word of it") || len(m.prompts) != 0 {
		t.Errorf("message %q, prompts %q", msg, m.prompts)
	}
	if _, err := a.beginPick(s, 4, ""); err == nil || !strings.Contains(err.Error(), "variants 1 to 3, not 4") {
		t.Errorf("4: %v", err)
	}
}

// Another variant than the one picked first is refused; the same one again
// only removes what is left.
func TestPickVariantAgain(t *testing.T) {
	variantsEnv(t)
	s := testSet(t, 2, false)
	s.Picked = 1
	a := &app{cfg: config.Default()}
	if _, err := a.beginPick(s, 2, ""); err == nil || !strings.Contains(err.Error(), "picked variant 1 of pricing already") {
		t.Errorf("other: %v", err)
	}
	if msg, err := a.pickVariant(s, 1, "", nil); err != nil || msg != "" {
		t.Errorf("again: %q %v", msg, err)
	}
	if len(loadVariantSets("")) != 0 {
		t.Error("the set stays")
	}
}

func variantsServer(t *testing.T, a *app) (*httptest.Server, *[]string) {
	t.Helper()
	var told []string
	p := &variantsPage{a: a, look: func() *watchLook { return nil }, notify: func(title, body string) { told = append(told, title+": "+body) }}
	r := proxy.NewStaticRouter(map[string]proxy.Route{"127.0.0.1": {Host: "127.0.0.1", Repo: "myapp", Variants: true}}, nil)
	r.Variants = p.ServeRoute
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv, &told
}

func TestVariantsPage(t *testing.T) {
	variantsEnv(t)
	s := testSet(t, 3, true)
	os.RemoveAll(s.Worktrees[2])
	srv, _ := variantsServer(t, &app{cfg: config.Default()})
	for _, path := range []string{"/", "/pricing"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body := readBody(t, resp)
		if resp.StatusCode != 200 {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, body)
		}
		// No page may frame it, so no app can hide it and get a click on Pick.
		if resp.Header.Get("Content-Security-Policy") != "frame-ancestors 'none'" || resp.Header.Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s may be framed: %v", path, resp.Header)
		}
		port := strings.TrimPrefix(srv.URL, "http://127.0.0.1")
		for _, want := range []string{
			"Make &lt;b&gt;it&lt;/b&gt; better",
			`<iframe src="http://pricing-v1.myapp.local` + port + `"`,
			`<iframe src="http://pricing-v2.myapp.local` + port + `"`,
			"Variant 3 is gone.",
			`name="token" value="` + variantsToken() + `"`,
			`<button>Pick 2</button>`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q:\n%s", path, want, body)
			}
		}
		if strings.Contains(body, "<b>it</b>") || strings.Contains(body, "Pick 3") {
			t.Errorf("%s: the task is not escaped, or a gone variant can be picked:\n%s", path, body)
		}
	}
	if resp, _ := http.Get(srv.URL + "/nope"); resp.StatusCode != 404 {
		t.Errorf("unknown set: %d", resp.StatusCode)
	}
}

// A pick needs the page's origin and token. One that passes and fails (no
// worktree) changes nothing.
func TestVariantsPagePick(t *testing.T) {
	variantsEnv(t)
	testSet(t, 2, false)
	srv, told := variantsServer(t, &app{cfg: config.Default(), h: &variantsMux{}})
	post := func(origin, token string) (int, string) {
		form := url.Values{"token": {token}, "n": {"1"}, "note": {"x"}}
		req, _ := http.NewRequest("POST", srv.URL+"/pricing/pick", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, readBody(t, resp)
	}
	if code, _ := post("", variantsToken()); code != 403 {
		t.Errorf("no origin: %d", code)
	}
	if code, _ := post("http://pricing-v1.myapp.local", variantsToken()); code != 403 {
		t.Errorf("a variant's app: %d", code)
	}
	if code, body := post(srv.URL, "old"); code != 403 || !strings.Contains(body, "The page is old") {
		t.Errorf("bad token: %d %s", code, body)
	}
	if code, body := post(srv.URL, variantsToken()); code != 409 || !strings.Contains(body, "is not here") {
		t.Errorf("no worktree: %d %s", code, body)
	}
	if len(*told) != 0 || len(loadVariantSets("")) != 1 || loadVariantSets("")[0].Picked != 0 {
		t.Errorf("changed: %v %+v", *told, loadVariantSets("")[0])
	}
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
