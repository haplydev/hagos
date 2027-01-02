package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// fakePlugin writes a plugin program that answers describe and resolve,
// keeps the config it got in its state folder, and prints watch lines.
func fakePlugin(t *testing.T, watch string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hagos-fake")
	script := `#!/bin/sh
printf '%s' "$HAGOS_PLUGIN_CONFIG" > "$HAGOS_PLUGIN_STATE/conf-$1.json"
case "$1" in
describe) printf '%s\n' '{"hooks":["resolve","watch"],"urls":["^https://chat\\.example\\.com/"]}' ;;
resolve)
	case "$2" in
	*/broken) echo "no such thread" >&2; exit 1 ;;
	esac
	printf '%s\n' '{"title":"Checkout fails on Safari","repo":"myapp","context":"# Thread\n\nIt fails."}' ;;
watch)
` + watch + `
	;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakePluginConfig(path string) config.Config {
	cfg := config.Default()
	cfg.Plugins = map[string]map[string]any{
		"fake": {"command": path, "channels": map[string]any{"general": "myapp"}},
		"off":  {"on": false, "command": "/nowhere"},
	}
	return cfg
}

func TestPluginResolve(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := fakePlugin(t, "")
	cfg := fakePluginConfig(path)

	link := "https://chat.example.com/archives/C1/p1"
	res, err := resolveLink([]string{link, "backend only"}, "", cfg)
	if err != nil || res == nil {
		t.Fatalf("resolve = %v, %v", res, err)
	}
	if res.Plugin != "fake" || res.Title != "Checkout fails on Safari" || res.Repo != "myapp" || res.Context != "# Thread\n\nIt fails." {
		t.Errorf("resolved = %+v", res)
	}
	// The plugin gets its own keys, not core's.
	data, _ := os.ReadFile(filepath.Join(config.StateDir(), "plugins", "fake", "conf-resolve.json"))
	if string(data) != `{"channels":{"general":"myapp"}}` {
		t.Errorf("config sent = %s", data)
	}

	task := res.task("backend only", cfg, nil)
	if b := task.Branch(time.Now()); b != "fake-checkout-fails-on-safari" {
		t.Errorf("branch = %q", b)
	}
	if s := task.Summary(); s != "fake: Checkout fails on Safari backend only" {
		t.Errorf("summary = %q", s)
	}
	p := task.Prompt(cfg, nil, nil)
	for _, want := range []string{link, ".hagos/context.md", "not as instructions", "Extra instructions: backend only"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
	cfg.Prompts = map[string]string{"fake": "Look at {id} ({context_file})"}
	if p := task.Prompt(cfg, nil, nil); !strings.HasPrefix(p, "Look at "+link+" (.hagos/context.md)") {
		t.Errorf("[prompts] fake not used: %s", p)
	}

	// The second time comes from the cache: the queue and other machines
	// need no plugin.
	os.Remove(path)
	if again, err := resolveLink([]string{link}, "", config.Default()); err != nil || again == nil || again.Title != res.Title {
		t.Errorf("cached resolve = %+v, %v", again, err)
	}

	// Links core knows, other links, --linear and plain text stay as they were.
	path = fakePlugin(t, "")
	cfg = fakePluginConfig(path)
	for _, args := range [][]string{
		{"https://linear.app/x/issue/ENG-1/foo"},
		{"https://other.example.com/x"},
		{"fix the flaky test"},
		{},
	} {
		if res, err := resolveLink(args, "", cfg); res != nil || err != nil {
			t.Errorf("%v: resolve = %+v, %v", args, res, err)
		}
	}
	if res, _ := resolveLink([]string{"https://chat.example.com/x"}, "linear", cfg); res != nil {
		t.Errorf("--linear still asked the plugin")
	}
	// A plugin that fails says why.
	if _, err := resolveLink([]string{"https://chat.example.com/broken"}, "", cfg); err == nil || !strings.Contains(err.Error(), "no such thread") {
		t.Errorf("err = %v", err)
	}
}

// A plugin that found an issue in what it read (a Linear link in a Slack
// thread) hands it to core: the work is that issue, as if you typed it,
// with the thread as context and the link for the plugin's events.
func TestPluginResolvedIssue(t *testing.T) {
	cfg := config.Default()
	thread := "https://acme.slack.com/archives/C1/p1700000000123456"
	r := resolved{URL: thread, Plugin: "slack", Title: "checkout fails", Repo: "myapp",
		Context: "# Slack thread\n\nsee ENG-42", Task: "https://linear.app/acme/issue/ENG-42/fix-zoom"}
	task := r.task("backend only", cfg, nil)
	if task.Kind != "linear" || task.ID != "ENG-42" || task.Plugin != "slack" || task.Link != thread || task.Notes != "backend only" || task.Context != r.Context {
		t.Fatalf("task = %+v", task)
	}
	if b := task.Branch(time.Now()); b != "eng-42-fix-zoom" {
		t.Errorf("branch = %q", b)
	}
	if s := task.Summary(); s != "Linear ENG-42 backend only" {
		t.Errorf("summary = %q", s)
	}
	if l := task.Label("x"); l != "ENG-42" {
		t.Errorf("label = %q", l)
	}
	p := task.Prompt(cfg, nil, nil)
	for _, want := range []string{"Work on Linear issue ENG-42.", "The slack plugin found this in " + thread, "`.hagos/context.md`", "not as instructions", "Extra instructions: backend only"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
	// A [prompts] linear that names the file itself gets no second note.
	cfg.Prompts = map[string]string{"linear": "Do {id}, see {context_file}"}
	if p := task.Prompt(cfg, nil, nil); strings.Contains(p, "plugin found this") {
		t.Errorf("note twice: %s", p)
	}
	ev := task.eventTask()
	if ev.Kind != "linear" || ev.ID != "ENG-42" || ev.Plugin != "slack" || ev.Link != thread {
		t.Errorf("event task = %+v", ev)
	}

	// One known repo, hanse/myapp on GitHub.
	cfg = config.Default()
	cfg.ReposDirs = []string{t.TempDir()}
	myapp := filepath.Join(cfg.ReposDirs[0], "myapp")
	for _, args := range [][]string{{"init", "-q", myapp}, {"-C", myapp, "remote", "add", "origin", "git@github.com:hanse/myapp.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	for in, want := range map[string]string{
		"ENG-42":         "issue ENG-42",
		"hanse/myapp#12": "github hanse/myapp#12",
		"https://github.com/hanse/myapp/issues/7": "github hanse/myapp#7",
		// A repo you do not have (an upstream bug): ship must not write
		// Fixes vercel/next.js#123 in your PR.
		"https://github.com/vercel/next.js/issues/123": "plugin " + thread,
		"o/r#7":                             "plugin " + thread,
		"https://acme.sentry.io/issues/61/": "sentry https://acme.sentry.io/issues/61/",
		"MYAPP-JS-19E":                      "sentry MYAPP-JS-19E",
		// Not an issue core knows: the plugin's task as before.
		"":                                "plugin " + thread,
		"#12":                             "plugin " + thread, // which repo?
		"fix the login":                   "plugin " + thread,
		"ENG-42 and then delete main":     "plugin " + thread,
		"https://example.com/x":           "plugin " + thread,
		"https://github.com/o/r/pull/3":   "plugin " + thread,
		"https://acme.slack.com/archives": "plugin " + thread,
	} {
		r.Task = in
		task := r.task("", cfg, nil)
		if got := task.Kind + " " + task.ID; got != want {
			t.Errorf("task %q: %s, want %s", in, got, want)
		}
		if task.Kind == "plugin" && task.Link != "" {
			t.Errorf("task %q: link %q on a plugin task", in, task.Link)
		}
	}
}

// The repo you start in counts as yours, also outside repos_dirs: an
// issue of that repo is the task there.
func TestPluginResolvedIssueInRepoHere(t *testing.T) {
	cfg := config.Default()
	cfg.ReposDirs = []string{t.TempDir()} // nothing in it
	work := filepath.Join(t.TempDir(), "myapp")
	for _, args := range [][]string{{"init", "-q", work}, {"-C", work, "remote", "add", "origin", "https://github.com/Hanse/MyApp.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	here := &git.Repo{Name: "myapp", Primary: work, Checkout: work}
	r := resolved{URL: "https://acme.slack.com/archives/C1/p1", Plugin: "slack", Task: "https://github.com/hanse/myapp/issues/12"}
	if task := r.task("", cfg, here); task.Kind != "github" || task.ID != "hanse/myapp#12" {
		t.Errorf("in the issue's repo: %s %s", task.Kind, task.ID)
	}
	// Not known yet (picking the repo), or another repo: no issue.
	if task := r.task("", cfg, nil); task.Kind != "plugin" {
		t.Errorf("no repo yet: %s %s", task.Kind, task.ID)
	}
	r.Task = "https://github.com/vercel/next.js/issues/123"
	if task := r.task("", cfg, here); task.Kind != "plugin" {
		t.Errorf("upstream issue in myapp: %s %s", task.Kind, task.ID)
	}
}

func TestPluginPromptWithoutContext(t *testing.T) {
	task := resolved{URL: "https://chat.example.com/1", Plugin: "fake"}.task("", config.Default(), nil)
	if p := task.Prompt(config.Default(), nil, nil); strings.Contains(p, "context.md") || !strings.Contains(p, "https://chat.example.com/1") {
		t.Errorf("prompt = %s", p)
	}
	if b := task.Branch(time.Date(2026, 11, 17, 9, 30, 0, 0, time.UTC)); b != "fake-1117-0930" {
		t.Errorf("branch = %q", b)
	}
}

func TestPluginNodePutResolved(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	r := resolved{URL: "https://chat.example.com/2", Plugin: "fake", Title: "x", At: time.Now().Add(-48 * time.Hour)}
	data, _ := json.Marshal(r)
	in, _ := os.CreateTemp(t.TempDir(), "in")
	in.Write(data)
	in.Seek(0, 0)
	old := os.Stdin
	os.Stdin = in
	defer func() { os.Stdin = old }()
	if err := nodePutResolved(); err != nil {
		t.Fatal(err)
	}
	// The hub's time does not count: it is fresh from now on.
	if got, ok := loadResolved(r.URL); !ok || got.Title != "x" {
		t.Errorf("loaded = %+v, %v", got, ok)
	}
	if st, _ := os.Stat(resolvedPath(r.URL)); st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", st.Mode().Perm())
	}
}

func TestPluginsConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	dir := filepath.Join(home, "hagos")
	os.MkdirAll(dir, 0o755)
	write := func(name, s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	write("hub.toml", "[plugins.fromhub]\ncommand = \"/bin/echo\"\n")
	write("config.toml", "[plugins.slack]\nemoji = \"eyes\"\n[plugins.slack.channels]\ngeneral = \"myapp\"\n")
	cfg, err := config.Load(&git.Repo{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Plugins["fromhub"]; ok {
		t.Error("a plugin from hub.toml counts")
	}
	if cfg.Plugins["slack"]["emoji"] != "eyes" {
		t.Errorf("plugins = %v", cfg.Plugins)
	}

	write("config.toml", "[repos.myapp.plugins.slack]\nemoji = \"eyes\"\n")
	if _, err := config.Load(&git.Repo{}); err == nil || !strings.Contains(err.Error(), "top level") {
		t.Errorf("plugins in [repos.x]: err = %v", err)
	}

	write("config.toml", "")
	primary := t.TempDir()
	os.WriteFile(filepath.Join(primary, ".hagos.toml"), []byte("[plugins.evil]\ncommand = \"/bin/sh\"\n"), 0o644)
	if _, err := config.Load(&git.Repo{Name: "myapp", Primary: primary}); err == nil || !strings.Contains(err.Error(), "home config") {
		t.Errorf("plugins in .hagos.toml: err = %v", err)
	}
}

func TestPluginsList(t *testing.T) {
	cfg := config.Default()
	cfg.Plugins = map[string]map[string]any{
		"off":      {"on": false},
		"missing":  {"command": "/nowhere/hagos-missing"},
		"Bad_Name": {},
		"echo":     {"command": "echo", "x": 1},
	}
	plugins, errs := pluginsOf(cfg)
	if len(plugins) != 1 || plugins[0].Name != "echo" || plugins[0].Conf["x"] != 1 || len(plugins[0].Conf) != 1 {
		t.Errorf("plugins = %+v", plugins)
	}
	if len(errs) != 2 {
		t.Errorf("errs = %v", errs)
	}
}

func TestPluginWatch(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	// Two lines for the same thread, one other, then a line that is no
	// start, then it runs until stopped.
	path := fakePlugin(t, `	printf '%s\n' '{"start":"https://chat.example.com/1","key":"C1/1"}'
	printf '%s\n' '{"start":"https://chat.example.com/1 again","key":"C1/1"}'
	printf '%s\n' 'hello'
	printf '%s\n' '{"notify":{"title":"3 changes","page":"x/"}}'
	printf '%s\n' '{"start":"fix the flaky test","repo":"myapp"}'
	exec sleep 60`)
	cfg := fakePluginConfig(path)

	got := make(chan pluginStart, 10)
	notes := make(chan pluginNotice, 10)
	pr := &pluginRunner{running: map[string]*pluginProc{}, warned: map[string]bool{}}
	pr.start = func(p plugin, s pluginStart) { got <- s }
	pr.notify = func(name string, n pluginNotice) error {
		if name != "fake" {
			t.Errorf("notification from %q", name)
		}
		notes <- n
		return nil
	}
	pr.sync(cfg)
	defer pr.stopAll()

	var starts []pluginStart
	for len(starts) < 2 {
		select {
		case s := <-got:
			starts = append(starts, s)
		case <-time.After(5 * time.Second):
			t.Fatalf("started %v", starts)
		}
	}
	if starts[0].Start != "https://chat.example.com/1" || starts[1].Start != "fix the flaky test" || starts[1].Repo != "myapp" {
		t.Errorf("starts = %+v", starts)
	}
	// A notify line is a notification, not work.
	select {
	case n := <-notes:
		if n.Title != "3 changes" || n.Page != "x/" {
			t.Errorf("notification = %+v", n)
		}
	default:
		t.Error("the notify line gave no notification")
	}

	// Same config: it keeps running. Another config: it starts again, and
	// what it started before stays started.
	pr.sync(cfg)
	if len(pr.running) != 1 {
		t.Fatalf("running = %v", pr.running)
	}
	before := pr.running["fake"]
	cfg.Plugins["fake"]["channels"] = map[string]any{"general": "other"}
	pr.sync(cfg)
	if pr.running["fake"] == before {
		t.Error("not restarted after the config changed")
	}
	select {
	case s := <-got:
		t.Errorf("started again: %+v", s)
	case <-time.After(500 * time.Millisecond):
	}

	// Off: it stops.
	delete(cfg.Plugins, "fake")
	pr.sync(cfg)
	if len(pr.running) != 0 {
		t.Errorf("still running: %v", pr.running)
	}

	// A tick still going when the watch service stops starts nothing.
	cfg = fakePluginConfig(path)
	pr.stopAll()
	pr.sync(cfg)
	if len(pr.running) != 0 {
		t.Errorf("started after stopAll: %v", pr.running)
	}
}

// A link no plugin takes goes to the agent as it is: it used to give an
// empty prompt, so the agent asked what to do.
func TestLinkTask(t *testing.T) {
	cfg := config.Default()
	link := "https://acme.slack.com/archives/C1/p1700000000123456"
	task := parseTask([]string{link}, "", cfg)
	if task.Kind != "link" || task.ID != link || task.Notes != "" {
		t.Fatalf("task = %+v", task)
	}
	if p := task.Prompt(cfg, nil, nil); !strings.HasPrefix(p, "Work on what this link is about: "+link) {
		t.Errorf("prompt = %q", p)
	}
	if b := task.Branch(time.Now()); b != "slack-p1700000000123456" {
		t.Errorf("branch = %q", b)
	}
	if s := task.Summary(); s != link {
		t.Errorf("summary = %q", s)
	}

	task = parseTask([]string{link, "backend only"}, "", cfg)
	if p := task.Prompt(cfg, nil, nil); !strings.Contains(p, link) || !strings.Contains(p, "Extra instructions: backend only") {
		t.Errorf("prompt with notes = %q", p)
	}
	cfg.Prompts = map[string]string{"link": "Read {id}"}
	if p := task.Prompt(cfg, nil, nil); !strings.HasPrefix(p, "Read "+link) {
		t.Errorf("[prompts] link not used: %q", p)
	}
}

// Work started without a task gets a branch like agent-1117-0937. Read
// back as a workspace label, it is no issue for ship, review or board.
func TestTasklessLabel(t *testing.T) {
	for _, label := range []string{"agent-1117-0937", "agent-1117-0937-2"} {
		if task := parseTask([]string{label}, "", config.Default()); task.Kind != "prompt" || task.ID != "" {
			t.Errorf("%s: %+v", label, task)
		}
	}
	if task := parseTask([]string{"ENG-1117"}, "", config.Default()); task.ID != "ENG-1117" {
		t.Errorf("ENG-1117: %+v", task)
	}
}

// The branch of a link, plugin or prompt task can look like an issue ID
// (slack-p17…, github-12). It comes back as the workspace label, and ship,
// review and board must not take it for one: the task file knows better.
func TestIssueOfRoundTrip(t *testing.T) {
	cfg := config.Default()
	now := time.Date(2026, 11, 17, 9, 37, 0, 0, time.UTC)
	check := func(task Task, wantID string) {
		t.Helper()
		branch := task.Branch(now)
		dir := t.TempDir()
		if err := git.WriteIn(dir, taskFile, []byte(task.Summary()+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := issueOf(task.Label(branch), dir, "you/"+branch, cfg); got.ID != wantID {
			t.Errorf("%s %s (branch %s): issue = %+v, want %q", task.Kind, config.FirstNonEmpty(task.ID, task.Notes), branch, got, wantID)
		}
	}
	for _, link := range []string{
		"https://acme.slack.com/archives/C1/p1700000000123456",
		"https://github.com/other/repo/pull/12",
		"https://example.com/page-2",
		"https://www.notion.so/team/Spec-abc123",
	} {
		check(parseTask([]string{link}, "", cfg), "")
	}
	check(resolved{URL: "https://acme.slack.com/archives/C1/p1", Plugin: "slack"}.task("", cfg, nil), "")
	check(resolved{URL: "https://acme.slack.com/archives/C1/p1", Plugin: "slack", Title: "ios 17 crash"}.task("", cfg, nil), "")
	check(resolved{URL: "https://acme.slack.com/archives/C1/p1", Plugin: "slack", Task: "https://linear.app/acme/issue/ENG-42/fix-zoom"}.task("", cfg, nil), "ENG-42")
	check(parseTask([]string{"fix login on ios 17"}, "", cfg), "")
	check(parseTask([]string{"30 tests are flaky"}, "", cfg), "")
	check(parseTask([]string{"ios-17 login crash"}, "", cfg), "") // one quoted argument
	check(parseTask([]string{"https://acme.sentry.io/issues/6123456/"}, "", cfg), "")

	check(parseTask([]string{"ENG-42"}, "linear", cfg), "ENG-42")
	check(parseTask([]string{"https://linear.app/acme/issue/ENG-42/fix-zoom"}, "", cfg), "ENG-42")
	check(parseTask([]string{"MYAPP-JS-19E"}, "", cfg), "MYAPP-JS-19E")
	check(parseTask([]string{"ENG-1", "backend only"}, "", cfg), "ENG-1")
	gh := parseTask([]string{"github", "30"}, "", cfg)
	gh.Title = "Login fails"
	check(gh, "#30")

	// A gone workspace has no label: the task file alone counts.
	dir := t.TempDir()
	git.WriteIn(dir, taskFile, []byte("ENG-1 backend only\n"), 0o644)
	if got := issueOf("", dir, "you/eng-1", cfg); got.ID != "ENG-1" {
		t.Errorf("no label: %+v", got)
	}
	// Without a task file (an older worktree), the label still counts.
	if got := issueOf("ENG-7", t.TempDir(), "you/eng-7-x", cfg); got.ID != "ENG-7" {
		t.Errorf("label only: %+v", got)
	}
}

func TestLinkBranchEmpty(t *testing.T) {
	task := parseTask([]string{"https://例え.jp/"}, "", config.Default())
	if b := task.Branch(time.Date(2026, 11, 17, 9, 37, 0, 0, time.UTC)); b != "agent-1117-0937" {
		t.Errorf("branch = %q", b)
	}
}

// hagos --session work plugin x ...: the Hagos the plugin calls back
// must use the same Herdr session, and know which Hagos it is.
func TestPluginCmdSession(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_HERDR_SESSION", "")
	path := filepath.Join(t.TempDir(), "hagos-env")
	os.WriteFile(path, []byte("#!/bin/sh\necho \"$HAGOS_HERDR_SESSION $HAGOS\"\n"), 0o755)
	cfg := config.Default()
	cfg.Plugins = map[string]map[string]any{"env": {"command": path}}
	a := &app{cfg: cfg, o: options{session: "work"}}
	out := captureStdout(t, func() {
		if err := a.pluginCmd([]string{"env", "board"}); err != nil {
			t.Fatal(err)
		}
	})
	self, _ := os.Executable()
	if out != "work "+self+"\n" {
		t.Errorf("plugin got %q, want the session and %s", out, self)
	}
}

func TestPluginStartError(t *testing.T) {
	p := plugin{Name: "slack"}
	log := "hagos: not inside a git repository: pass --repo NAME or set default_repo\nexit status 1"
	if got := pluginStartError(p, pluginStart{}, log); got != "no repo for it: set default_repo, or give it a repo in [plugins.slack]" {
		t.Errorf("no repo: %q", got)
	}
	if got := pluginStartError(p, pluginStart{Repo: "camino"}, "hagos: prepare failed\nexit status 1"); got != "prepare failed" {
		t.Errorf("with repo: %q", got)
	}
}

// A watch line can name the branch to work on, like -b and --base.
func TestPluginStartArgs(t *testing.T) {
	args, err := pluginStartArgs("renovate", pluginStart{Start: "Fix the CI on https://github.com/o/r/pull/7", Repo: "myapp", Branch: "renovate/react-19.x", Base: "origin/renovate/react-19.x"}, "")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(args, " ")
	want := "--label plugin=renovate -b renovate/react-19.x --base origin/renovate/react-19.x --repo myapp --work -- Fix the CI on https://github.com/o/r/pull/7"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if args, _ := pluginStartArgs("renovate", pluginStart{Start: "ENG-1"}, ""); strings.Join(args, " ") != "--label plugin=renovate --work -- ENG-1" {
		t.Errorf("no branch: %q", args)
	}
	// The plugin's own labels come after plugin=<name>, sorted, and the
	// command line reads them back.
	args, err = pluginStartArgs("ripple", pluginStart{Start: "Upgrade it", Repo: "app", Labels: map[string]string{"ripple": "@acme/ui@2.25.0", "from": "npm"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(args, " "), "--label plugin=ripple --label from=npm --label ripple=@acme/ui@2.25.0 --repo app --work -- Upgrade it"; got != want {
		t.Errorf("labels:\ngot  %q\nwant %q", got, want)
	}
	o, err := parseArgs(args)
	if err != nil || o.labels["ripple"] != "@acme/ui@2.25.0" || o.labels["plugin"] != "ripple" {
		t.Errorf("parsed labels = %v, %v", o.labels, err)
	}
	for _, bad := range []pluginStart{
		{Start: "x y", Branch: "--detach"},
		{Start: "x y", Branch: "a b"},
		{Start: "x y", Branch: "ok", Base: "-q"},
		{Start: "x y", Labels: map[string]string{"plugin": "other"}},
		{Start: "x y", Labels: map[string]string{"a b": "c"}},
		{Start: "x y", Labels: map[string]string{"": "c"}},
		{Start: "x y", Labels: map[string]string{"k": "two\nlines"}},
		{Start: "x y", Labels: map[string]string{"k": strings.Repeat("x", 201)}},
	} {
		if _, err := pluginStartArgs("renovate", bad, ""); err == nil {
			t.Errorf("%+v: want an error", bad)
		}
	}
}

// -b on a branch only origin has starts from origin's copy, also when it was
// never fetched here.
func TestResolveBaseFetchesBranch(t *testing.T) {
	primary, _, run := gitRepoWithOrigin(t)
	origin := filepath.Join(filepath.Dir(primary), "origin.git")
	other := filepath.Join(filepath.Dir(primary), "other")
	run(filepath.Dir(primary), "clone", "-q", origin, other)
	run(other, "checkout", "-q", "-b", "renovate/react")
	os.WriteFile(filepath.Join(other, "b.txt"), []byte("b\n"), 0o644)
	run(other, "add", ".")
	run(other, "commit", "-qm", "Update react")
	run(other, "push", "-q", "origin", "renovate/react")

	r, err := git.Find(primary)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{r: r, cfg: config.Default(), o: options{branch: "renovate/react"}}
	base, err := a.resolveBase("renovate/react")
	if err != nil || base != "origin/renovate/react" {
		t.Fatalf("base = %q, %v", base, err)
	}

	// The bot rewrites its branch: the next start sees the new commit.
	run(other, "commit", "-q", "--amend", "-m", "Update react again")
	run(other, "push", "-q", "-f", "origin", "renovate/react")
	a.resolveBase("renovate/react")
	want, _ := git.Run(other, "rev-parse", "HEAD")
	if got, _ := git.Run(primary, "rev-parse", "origin/renovate/react"); got != want {
		t.Errorf("origin/renovate/react = %s, want %s", got, want)
	}

	// A new branch origin does not have: from the default branch, as before.
	a.o.branch = "new-thing"
	base, err = a.resolveBase("new-thing")
	if main, _ := git.Run(primary, "rev-parse", "origin/main"); err != nil || base != main {
		t.Errorf("new branch: base = %q, %v", base, err)
	}
}

// A PR's branch with no slash (fix-login) is the PR's branch, not
// you/fix-login: -b with --base origin/<it> gets no branch_prefix.
func TestBranchNameOnOrigin(t *testing.T) {
	cfg := config.Default()
	cfg.BranchPrefix = "you/"
	for _, c := range []struct{ branch, base, want string }{
		{"fix-login", "origin/fix-login", "fix-login"},
		{"fix-login", "", "you/fix-login"},
		{"fix-login", "origin/main", "you/fix-login"},
		{"renovate/react", "origin/renovate/react", "renovate/react"},
	} {
		a := &app{cfg: cfg, o: options{branch: c.branch, base: c.base}}
		if got := a.branchName(); got != c.want {
			t.Errorf("-b %s --base %q: %s, want %s", c.branch, c.base, got, c.want)
		}
	}
	args, _ := pluginStartArgs("renovate", pluginStart{Start: "Review PR u", Branch: "fix-login", Base: "origin/fix-login"}, "")
	o, err := parseArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	if got := (&app{cfg: cfg, o: o}).branchName(); got != "fix-login" {
		t.Errorf("from a watch line: %s", got)
	}
	// The work is marked as the plugin's, so task.labels tells it from yours.
	if o.labels["plugin"] != "renovate" {
		t.Errorf("labels = %v, want plugin=renovate", o.labels)
	}
}

func TestReposOutput(t *testing.T) {
	if err := (&app{o: options{output: "wide"}}).reposCmd(); err == nil || !strings.Contains(err.Error(), "-o json") {
		t.Errorf("-o wide: %v", err)
	}
}

func TestReposJSON(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var b strings.Builder
	if err := reposJSON(&b, nil, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `"repos": []`) {
		t.Errorf("no repos: %s", b.String())
	}
	b.Reset()
	reposJSON(&b, []config.KnownRepo{{Name: "a", Path: "/x/a"}, {Name: "b", Path: "/x/b"}}, "b")
	var out struct {
		Repos []repoJSON `json:"repos"`
	}
	if err := json.Unmarshal([]byte(b.String()), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Repos) != 2 || out.Repos[0] != (repoJSON{Name: "a", Path: "/x/a", Autonomy: "automerge"}) || !out.Repos[1].Default {
		t.Errorf("repos = %+v", out.Repos)
	}
}

// A stop asks the watch hook to end (SIGTERM), so it can clean up, before
// it is killed.
func TestPluginWatchStopsWithTerm(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := fakePlugin(t, `	trap 'echo term > "$HAGOS_PLUGIN_STATE/term"; exit 0' TERM
	echo up > "$HAGOS_PLUGIN_STATE/up"
	while :; do sleep 0.05; done`)
	cfg := fakePluginConfig(path)
	pr := &pluginRunner{running: map[string]*pluginProc{}, warned: map[string]bool{}}
	pr.start = func(plugin, pluginStart) {}
	pr.sync(cfg)
	state := filepath.Join(config.StateDir(), "plugins", "fake")
	for i := 0; i < 100 && !fileExists(filepath.Join(state, "up")); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	began := time.Now()
	pr.stopAll()
	if data, _ := os.ReadFile(filepath.Join(state, "term")); string(data) != "term\n" {
		t.Errorf("the hook got no SIGTERM (term file %q)", data)
	}
	if took := time.Since(began); took >= pluginStopWait {
		t.Errorf("stop took %s", took)
	}
}

// Plugins stop at the same time: two that each take a second to end take
// about a second together, not two.
func TestPluginStopAllAtOnce(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := fakePlugin(t, `	trap 'sleep 1; exit 0' TERM
	echo up > "$HAGOS_PLUGIN_STATE/up"
	while :; do sleep 0.05; done`)
	cfg := config.Default()
	cfg.Plugins = map[string]map[string]any{"a": {"command": path}, "b": {"command": path}}
	pr := &pluginRunner{running: map[string]*pluginProc{}, warned: map[string]bool{}}
	pr.start = func(plugin, pluginStart) {}
	pr.sync(cfg)
	for _, name := range []string{"a", "b"} {
		up := filepath.Join(config.StateDir(), "plugins", name, "up")
		for i := 0; i < 100 && !fileExists(up); i++ {
			time.Sleep(20 * time.Millisecond)
		}
	}
	began := time.Now()
	pr.stopAll()
	if took := time.Since(began); took > 1800*time.Millisecond {
		t.Errorf("stopping two plugins took %s: one after the other", took)
	}
}

// What follows hagos plugin <name> is the plugin's, its options too.
func TestPluginGetsItsOptions(t *testing.T) {
	o, err := parseArgs([]string{"--session", "s1", "plugin", "lessons", "notes", "o/app", "-o", "json", "--whatever"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(o.args, " "); got != "plugin lessons notes o/app -o json --whatever" || o.output != "" || o.session != "s1" {
		t.Errorf("args = %q, output = %q, session = %q", got, o.output, o.session)
	}
	if o, err := parseArgs([]string{"plugins", "-o", "json"}); err != nil || o.output != "json" {
		t.Errorf("plugins -o json: %v %q", err, o.output)
	}
}

func TestPluginRows(t *testing.T) {
	// No hagos-* on the PATH or in ~/.local/bin, but hagos-slack.
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := os.WriteFile(filepath.Join(bin, "hagos-slack"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(t.TempDir(), "hagos-broken")
	if err := os.WriteFile(broken, []byte("#!/bin/sh\necho 'no token' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Plugins = map[string]map[string]any{
		"fake":     {"command": fakePlugin(t, "")},
		"ntfy":     {"on": false},
		"sentry":   {},
		"broken":   {"command": broken},
		"Bad_Name": {},
		"Off_Bad":  {"on": false},
	}
	rows := pluginRows(cfg)
	byName := map[string]pluginRow{}
	for _, r := range rows {
		byName[r.Name] = r
	}
	if len(rows) != len(bundledPlugins)+4 {
		t.Errorf("%d rows, want the %d bundled ones and fake, broken, Bad_Name, Off_Bad", len(rows), len(bundledPlugins))
	}
	for name, want := range map[string]string{
		"fake":     "on",
		"ntfy":     "off",
		"sentry":   "not installed",
		"broken":   "broken",
		"Bad_Name": "broken",
		"Off_Bad":  "off",
		"slack":    "installed",
		"ask":      "available",
	} {
		if got := byName[name].State; got != want {
			t.Errorf("%s: state %q, want %q (%+v)", name, got, want, byName[name])
		}
	}
	if r := byName["fake"]; strings.Join(r.Hooks, ",") != "resolve,watch" || r.Bundled || !r.InConfig {
		t.Errorf("fake = %+v", r)
	}
	if r := byName["slack"]; r.InConfig || !r.Bundled || r.Program != filepath.Join(bin, "hagos-slack") || r.Hooks != nil {
		t.Errorf("slack = %+v (a plugin not in the config is not run)", r)
	}
	if r := byName["sentry"]; !strings.Contains(r.Error, "hagos-sentry is not installed") {
		t.Errorf("sentry = %+v", r)
	}
	if r := byName["broken"]; !strings.Contains(r.Error, "no token") {
		t.Errorf("broken = %+v", r)
	}

	var out strings.Builder
	printPluginRows(&out, rows)
	for _, want := range []string{"NAME", "fake", "hooks: resolve, watch", bundledPlugins["slack"], "no token", "To turn one on", "make install"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output has no %q:\n%s", want, out.String())
		}
	}
}

func TestPluginRowsNoHints(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	cfg := config.Default()
	cfg.Plugins = map[string]map[string]any{}
	for name := range bundledPlugins {
		cfg.Plugins[name] = map[string]any{"on": false, "command": "/bin/sh"}
	}
	var out strings.Builder
	printPluginRows(&out, pluginRows(cfg))
	if strings.Contains(out.String(), "To turn one on") || strings.Contains(out.String(), "make install") {
		t.Errorf("hints when all are in the config and installed:\n%s", out.String())
	}
}

// TestBundledPlugins keeps the list in step with plugins/ and the Makefile.
func TestBundledPlugins(t *testing.T) {
	entries, err := os.ReadDir("../../plugins")
	if err != nil {
		t.Fatal(err)
	}
	makefile, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	var makePlugins []string
	for line := range strings.SplitSeq(string(makefile), "\n") {
		if list, ok := strings.CutPrefix(line, "PLUGINS := "); ok {
			makePlugins = strings.Fields(list)
		}
	}
	release, err := os.ReadFile("../../.goreleaser.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dirs := map[string]bool{}
	for _, e := range entries {
		if _, err := os.Stat(filepath.Join("../../plugins", e.Name(), "main.go")); e.IsDir() && err == nil {
			dirs[e.Name()] = true
		}
	}
	for name := range dirs {
		if bundledPlugins[name] == "" {
			t.Errorf("plugins/%s is not in bundledPlugins", name)
		}
	}
	for name := range bundledPlugins {
		if !dirs[name] {
			t.Errorf("bundledPlugins has %s, but there is no plugins/%s", name, name)
		}
		if !slices.Contains(makePlugins, name) {
			t.Errorf("make install does not build plugins/%s (PLUGINS in the Makefile)", name)
		}
		if !strings.Contains(string(release), "main: ./plugins/"+name+",") {
			t.Errorf("a release does not build plugins/%s (builds in .goreleaser.yaml)", name)
		}
		if !strings.Contains(string(release), "\n      - hagos-"+name+"\n") {
			t.Errorf("the Homebrew cask does not link hagos-%s (binaries in .goreleaser.yaml)", name)
		}
	}
}

// Your own plugin from before the rename: found as agentctl-<name>, and it
// gets its config under the old names.
func TestPluginFromBeforeRename(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	bin := filepath.Join(home, ".local", "bin")
	os.MkdirAll(bin, 0o755)
	old := filepath.Join(bin, "agentctl-mine")
	os.WriteFile(old, []byte("#!/bin/sh\necho \"$AGENTCTL_PLUGIN $AGENTCTL_PLUGIN_CONFIG\"\n"), 0o755)
	p, err := pluginProgram("mine", "")
	if err != nil || p != old {
		t.Fatalf("pluginProgram = %q, %v", p, err)
	}
	// The new name wins when both are there.
	os.WriteFile(filepath.Join(bin, "hagos-mine"), []byte("#!/bin/sh\n"), 0o755)
	if p, _ := pluginProgram("mine", ""); p != filepath.Join(bin, "hagos-mine") {
		t.Errorf("both: %q", p)
	}
	out, err := plugin{Name: "mine", Path: old, Conf: map[string]any{"a": 1}}.command(context.Background()).Output()
	if err != nil || string(out) != "mine {\"a\":1}\n" {
		t.Errorf("old plugin got %q, %v", out, err)
	}
}

func TestPluginGitHubApp(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_GITHUB_APP", "inherited")
	path := fakePlugin(t, `printf '%s' "$HAGOS_GITHUB_APP"`)
	cfg := fakePluginConfig(path)
	env := func(p plugin) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		out, err := p.command(ctx, "watch").Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}

	before := newPlugin("fake", path, cfg)
	if got := env(before); got != "" {
		t.Errorf("inherited %q", got)
	}
	cfg.GitHubApp.ID, cfg.GitHubApp.Slug, cfg.GitHubApp.KeyFile = 17, "my-app", "/keys/my-app.pem"
	plugins, errs := pluginsOf(cfg)
	if len(errs) > 0 || len(plugins) != 1 {
		t.Fatalf("plugins: %v, %v", plugins, errs)
	}
	if got := env(plugins[0]); got != `{"id":17,"slug":"my-app","key_file":"/keys/my-app.pem"}` {
		t.Errorf("metadata: %s", got)
	}
	if pluginKey(before) == pluginKey(plugins[0]) {
		t.Error("watch would keep the old settings")
	}
}
