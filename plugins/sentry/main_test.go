package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fake plays the Sentry CLI and agentctl.
type fake struct {
	repos  []string
	issues map[string][]issue // "org kind" → what the search gives
	errs   map[string]error   // org → the error its search gives
	now    time.Time
	calls  []string
}

func (f *fake) run(ctx context.Context, name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	switch {
	case name == "agentctl":
		var rows []map[string]string
		for _, r := range f.repos {
			rows = append(rows, map[string]string{"name": r})
		}
		b, _ := json.Marshal(map[string]any{"repos": rows})
		return string(b), nil
	case name == "sentry" && args[0] == "--version":
		return "0.47.0\n", nil
	case name == "sentry" && args[0] == "api":
		// organizations/<org>/issues/?query=...
		path, rawQuery, _ := strings.Cut(args[1], "?")
		org := strings.Split(path, "/")[1]
		if err := f.errs[org]; err != nil {
			return "", err
		}
		q, _ := url.ParseQuery(rawQuery)
		kind := ""
		for w := range strings.FieldsSeq(q.Get("query")) {
			if k, ok := strings.CutPrefix(w, "is:"); ok && k != "unresolved" {
				kind = k
			}
		}
		b, _ := json.Marshal(f.issues[org+" "+kind])
		return string(b), nil
	}
	return "", errors.New("unknown program " + name)
}

func (f *fake) world() *world { return &world{run: f.run, now: func() time.Time { return f.now }} }

func (f *fake) count(prefix string) int {
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func newFake() *fake {
	return &fake{repos: []string{"myapp", "api"}, issues: map[string][]issue{}, errs: map[string]error{}, now: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)}
}

func mkIssue(id, short, slug string, count int) issue {
	is := issue{ID: id, ShortID: short, Title: "TypeError: x is undefined", Count: flexInt(count), Permalink: "https://my-org.sentry.io/issues/" + id + "/"}
	is.Project.Slug = slug
	return is
}

// setup gives the plugin a config and a state folder of its own.
func setup(t *testing.T, cfg string) config {
	t.Helper()
	t.Setenv("AGENTCTL_PLUGIN_STATE", t.TempDir())
	t.Setenv("AGENTCTL_PLUGIN_CONFIG", cfg)
	t.Setenv("AGENTCTL", "agentctl")
	c, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const baseConfig = `{"projects": {"my-org/myapp-web": "myapp", "my-org/api": "api"}, "min_events": 5, "max_per_day": 2}`

// round runs one round as the watch does, and gives the lines it printed
// and its log.
func runRound(t *testing.T, f *fake, cfg config) ([]start, string) {
	t.Helper()
	st, err := loadState()
	if err != nil {
		t.Fatal(err)
	}
	var out, log bytes.Buffer
	r := &round{w: f.world(), cfg: cfg, st: st, out: json.NewEncoder(&out), log: &log, told: map[string]bool{}}
	if err := r.run(context.Background()); err != nil {
		t.Fatalf("round: %v\n%s", err, log.String())
	}
	var starts []start
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		var s start
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			t.Fatalf("not a start line: %s", sc.Text())
		}
		starts = append(starts, s)
	}
	return starts, log.String()
}

func startTexts(starts []start) []string {
	var s []string
	for _, x := range starts {
		s = append(s, x.Start)
	}
	return s
}

func TestConfig(t *testing.T) {
	c := setup(t, `{"projects": {"my-org/myapp-web": "myapp"}}`)
	if c.MinEvents != 10 || c.MaxPerDay != 3 || c.Poll != 300 || !c.Ship || c.CLI != "sentry" {
		t.Errorf("defaults: %+v", c)
	}
	if len(c.Projects) != 1 || c.Projects[0] != (project{Org: "my-org", Slug: "myapp-web", Repo: "myapp"}) {
		t.Errorf("projects: %+v", c.Projects)
	}

	c = setup(t, `{"projects": {"o/p": "r"}, "ship": false, "poll": 5}`)
	if c.Ship || c.Poll != 60 {
		t.Errorf("ship = false and a short poll: %+v", c)
	}

	for _, bad := range []string{
		`{"projects": {"myapp-web": "myapp"}}`,
		`{"projects": {"My-Org/web": "myapp"}}`,
		`{"projects": {"o/p?x=1": "myapp"}}`,
		`{"projects": {"o/p": ""}}`,
		`{"projects": {"o/p": "--repo"}}`,
		`{"projects": {"o/p": "r"}, "min_events": -1}`,
		`{"projects": {"o/p": "r"}, "max_per_day": -1}`,
		`{"projects": ["o/p"]}`,
	} {
		t.Setenv("AGENTCTL_PLUGIN_CONFIG", bad)
		if _, err := loadConfig(); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}

func TestNoProjects(t *testing.T) {
	setup(t, `{}`)
	f := newFake()
	var out bytes.Buffer
	if err := run(context.Background(), f.world(), []string{"watch"}, &out, &out); !errors.Is(err, errNoProjects) {
		t.Errorf("watch with no projects: %v", err)
	}
	if err := run(context.Background(), f.world(), []string{"doctor"}, &out, &out); err != nil || !strings.Contains(out.String(), `"ok":false`) {
		t.Errorf("doctor with no projects: %v %s", err, out.String())
	}
}

func TestFirstLookStartsNothingThenNewIssuesStart(t *testing.T) {
	cfg := setup(t, baseConfig)
	f := newFake()
	f.issues["my-org new"] = []issue{mkIssue("100", "MYAPP-WEB-1A", "myapp-web", 50)}

	starts, log := runRound(t, f, cfg)
	if len(starts) != 0 {
		t.Fatalf("the first look started %v", startTexts(starts))
	}
	if !strings.Contains(log, "first look") {
		t.Errorf("log: %s", log)
	}

	// A new issue after the first look starts work; the old one does not.
	f.now = f.now.Add(5 * time.Minute)
	f.issues["my-org new"] = append(f.issues["my-org new"], mkIssue("101", "API-2B", "api", 7))
	starts, _ = runRound(t, f, cfg)
	if len(starts) != 1 {
		t.Fatalf("starts: %v", startTexts(starts))
	}
	want := start{Start: "API-2B", Key: "sentry my-org:101", Repo: "api", Ship: true, Labels: map[string]string{"sentry": "API-2B"}}
	if got := starts[0]; got.Start != want.Start || got.Key != want.Key || got.Repo != want.Repo || got.Ship != want.Ship || got.Labels["sentry"] != "API-2B" || len(got.Labels) != 1 {
		t.Errorf("start = %+v, want %+v", got, want)
	}

	// Each issue once: the next rounds start nothing, also when it
	// regresses after a fix.
	f.now = f.now.Add(48 * time.Hour)
	if starts, _ := runRound(t, f, cfg); len(starts) != 0 {
		t.Errorf("started again: %v", startTexts(starts))
	}
	f.issues["my-org new"] = nil
	f.issues["my-org regressed"] = []issue{mkIssue("101", "API-2B", "api", 9)}
	if starts, _ := runRound(t, f, cfg); len(starts) != 0 {
		t.Errorf("a started issue that regressed started again: %v", startTexts(starts))
	}
}

func TestShipOff(t *testing.T) {
	cfg := setup(t, `{"projects": {"my-org/api": "api"}, "ship": false, "min_events": 1}`)
	f := newFake()
	runRound(t, f, cfg)
	f.issues["my-org new"] = []issue{mkIssue("1", "API-1A", "api", 3)}
	starts, _ := runRound(t, f, cfg)
	if len(starts) != 1 || starts[0].Ship {
		t.Errorf("starts: %+v", starts)
	}
}

func TestMinEvents(t *testing.T) {
	cfg := setup(t, baseConfig)
	f := newFake()
	runRound(t, f, cfg)

	f.issues["my-org new"] = []issue{mkIssue("200", "MYAPP-WEB-3C", "myapp-web", 4)}
	if starts, _ := runRound(t, f, cfg); len(starts) != 0 {
		t.Fatalf("started under min_events: %v", startTexts(starts))
	}
	// It waits, and starts when it has enough events.
	f.issues["my-org new"] = []issue{mkIssue("200", "MYAPP-WEB-3C", "myapp-web", 5)}
	if starts, _ := runRound(t, f, cfg); len(starts) != 1 {
		t.Fatalf("at min_events: %v", startTexts(starts))
	}
}

func TestMaxPerDay(t *testing.T) {
	cfg := setup(t, baseConfig)
	f := newFake()
	runRound(t, f, cfg)

	f.issues["my-org new"] = []issue{
		mkIssue("1", "API-1A", "api", 10),
		mkIssue("2", "API-2A", "api", 30),
		mkIssue("3", "API-3A", "api", 20),
	}
	f.issues["my-org regressed"] = []issue{mkIssue("4", "MYAPP-WEB-4A", "myapp-web", 40)}
	starts, log := runRound(t, f, cfg)
	if got := strings.Join(startTexts(starts), " "); got != "MYAPP-WEB-4A API-2A" {
		t.Errorf("starts = %q, want the 2 with the most events", got)
	}
	if strings.Count(log, "waits") != 2 {
		t.Errorf("log should say the other two wait:\n%s", log)
	}

	// Within 24 hours of those, nothing more.
	f.now = f.now.Add(23 * time.Hour)
	if starts, _ := runRound(t, f, cfg); len(starts) != 0 {
		t.Errorf("started over max_per_day: %v", startTexts(starts))
	}

	f.now = f.now.Add(2 * time.Hour)
	starts, _ = runRound(t, f, cfg)
	if got := strings.Join(startTexts(starts), " "); got != "API-3A API-1A" {
		t.Errorf("the next day: %q", got)
	}
}

func TestWaitLogOnce(t *testing.T) {
	cfg := setup(t, `{"projects": {"my-org/api": "api"}, "max_per_day": 1, "min_events": 1}`)
	f := newFake()
	var out, log bytes.Buffer
	told := map[string]bool{}
	rr := func() {
		st, _ := loadState()
		r := &round{w: f.world(), cfg: cfg, st: st, out: json.NewEncoder(&out), log: &log, told: told}
		if err := r.run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	rr()
	f.issues["my-org new"] = []issue{mkIssue("1", "API-1A", "api", 3), mkIssue("2", "API-2A", "api", 2)}
	rr()
	rr()
	rr()
	if n := strings.Count(log.String(), "waits"); n != 1 {
		t.Errorf("the wait was logged %d times, want once:\n%s", n, log.String())
	}
}

func TestNotedIssueThatRegressesStarts(t *testing.T) {
	cfg := setup(t, baseConfig)
	f := newFake()
	f.issues["my-org new"] = []issue{mkIssue("300", "API-9Z", "api", 50)}
	runRound(t, f, cfg) // noted as new

	if starts, _ := runRound(t, f, cfg); len(starts) != 0 {
		t.Fatalf("a noted issue started while still new: %v", startTexts(starts))
	}
	// It comes back after it was resolved: that is news.
	f.issues["my-org new"] = nil
	f.issues["my-org regressed"] = []issue{mkIssue("300", "API-9Z", "api", 50)}
	starts, _ := runRound(t, f, cfg)
	if len(starts) != 1 || starts[0].Start != "API-9Z" {
		t.Errorf("starts: %v", startTexts(starts))
	}
}

func TestNotedIssueGoneThenBackIsNews(t *testing.T) {
	cfg := setup(t, baseConfig)
	f := newFake()
	f.issues["my-org regressed"] = []issue{mkIssue("400", "API-4D", "api", 50)}
	runRound(t, f, cfg)

	// No longer regressed: forgotten.
	f.issues["my-org regressed"] = nil
	runRound(t, f, cfg)
	if st, _ := loadState(); len(st.Noted) != 0 {
		t.Fatalf("noted: %v", st.Noted)
	}
	// It regresses again later.
	f.issues["my-org regressed"] = []issue{mkIssue("400", "API-4D", "api", 50)}
	if starts, _ := runRound(t, f, cfg); len(starts) != 1 {
		t.Errorf("starts: %v", startTexts(starts))
	}
}

func TestNotedKeptWhenSearchIsFull(t *testing.T) {
	cfg := setup(t, baseConfig)
	f := newFake()
	f.issues["my-org new"] = []issue{mkIssue("500", "API-5E", "api", 50)}
	runRound(t, f, cfg)

	// The search gives as many as it may, without the noted one: it may
	// still be there, so it stays noted.
	var many []issue
	for i := range searchLimit {
		many = append(many, mkIssue(fmt.Sprint(1000+i), fmt.Sprintf("API-%dX", i), "api", 1))
	}
	f.issues["my-org new"] = many
	runRound(t, f, cfg)
	f.issues["my-org new"] = []issue{mkIssue("500", "API-5E", "api", 50)}
	if starts, _ := runRound(t, f, cfg); len(starts) != 0 {
		t.Errorf("a noted issue started after a full search: %v", startTexts(starts))
	}
}

func TestSearchErrorLeavesOrgAlone(t *testing.T) {
	cfg := setup(t, `{"projects": {"my-org/api": "api", "other/web": "myapp"}, "min_events": 1}`)
	f := newFake()
	f.errs["other"] = errors.New("sentry api: Not found")
	_, log := runRound(t, f, cfg)
	if !strings.Contains(log, "other: sentry api: Not found") {
		t.Errorf("log: %s", log)
	}
	st, _ := loadState()
	if !st.Projects["other/web"].IsZero() || st.Projects["my-org/api"].IsZero() {
		t.Errorf("only the org that answered gets its first look: %v", st.Projects)
	}

	// When it answers, its first look only notes.
	delete(f.errs, "other")
	f.issues["other new"] = []issue{mkIssue("600", "WEB-6F", "web", 9)}
	f.issues["my-org new"] = []issue{mkIssue("601", "API-6G", "api", 9)}
	starts, _ := runRound(t, f, cfg)
	if got := strings.Join(startTexts(starts), " "); got != "API-6G" {
		t.Errorf("starts = %q", got)
	}
}

func TestProjectPutBackGetsFirstLookAgain(t *testing.T) {
	cfg := setup(t, baseConfig)
	f := newFake()
	runRound(t, f, cfg)

	only := cfg
	only.Projects = cfg.Projects[:1] // my-org/api
	runRound(t, f, only)
	if st, _ := loadState(); !st.Projects["my-org/myapp-web"].IsZero() {
		t.Fatalf("a project gone from the config is kept: %v", st.Projects)
	}
	f.issues["my-org new"] = []issue{mkIssue("700", "MYAPP-WEB-7H", "myapp-web", 50)}
	if starts, _ := runRound(t, f, cfg); len(starts) != 0 {
		t.Errorf("a project put back started old issues: %v", startTexts(starts))
	}
}

func TestOtherProjectsAndBadIDsAreSkipped(t *testing.T) {
	cfg := setup(t, baseConfig)
	f := newFake()
	runRound(t, f, cfg)
	f.issues["my-org new"] = []issue{
		mkIssue("800", "SECRET-1A", "secret", 99),   // a project not in the config
		mkIssue("80x", "API-8A", "api", 99),         // no numeric ID
		mkIssue("801", "API-8B\nrm -rf", "api", 99), // a short ID that is not one, and its link is fine
	}
	bad := mkIssue("802", "api 8c", "api", 99)
	bad.Permalink = "https://evil.example/issues/802/"
	f.issues["my-org new"] = append(f.issues["my-org new"], bad)

	starts, log := runRound(t, f, cfg)
	if got := strings.Join(startTexts(starts), " "); got != "https://my-org.sentry.io/issues/801/" {
		t.Errorf("starts = %q", got)
	}
	if starts[0].Labels["sentry"] != "801" {
		t.Errorf("label: %v", starts[0].Labels)
	}
	if !strings.Contains(log, "no short ID or link") {
		t.Errorf("log: %s", log)
	}
}

func TestStartText(t *testing.T) {
	for _, c := range []struct {
		short, link, id, want string
	}{
		{"MYAPP-WEB-3A", "", "1", "MYAPP-WEB-3A"},
		{"myapp-web-3a", "", "1", "MYAPP-WEB-3A"},
		{"NAVEGANTE-API-EM", "", "1", "NAVEGANTE-API-EM"},
		// MYAPP-12 could be Linear: the link says Sentry.
		{"MYAPP-12", "https://my-org.sentry.io/issues/42/", "42", "https://my-org.sentry.io/issues/42/"},
		{"MYAPP-12", "https://sentry.example.com/organizations/my-org/issues/42/", "42", "https://sentry.example.com/organizations/my-org/issues/42/"},
		// The link is for another issue, or not Sentry's.
		{"MYAPP-12", "https://my-org.sentry.io/issues/43/", "42", ""},
		{"MYAPP-12", "https://example.com/issues/42/", "42", ""},
		{"MYAPP-12", "http://my-org.sentry.io/issues/42/", "42", ""},
		{"-X-1", "", "1", ""},
		{"", "", "1", ""},
	} {
		got, ok := startText(issue{ID: c.id, ShortID: c.short, Permalink: c.link})
		if got != c.want || ok != (c.want != "") {
			t.Errorf("startText(%q, %q) = %q, %v; want %q", c.short, c.link, got, ok, c.want)
		}
	}
}

func TestCheckSavesAndStartsNothing(t *testing.T) {
	setup(t, baseConfig)
	f := newFake()
	f.issues["my-org new"] = []issue{mkIssue("900", "API-9A", "api", 50)}
	var out bytes.Buffer
	if err := run(context.Background(), f.world(), []string{"check"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "not watched yet") {
		t.Errorf("check: %s", out.String())
	}
	if _, err := os.Stat(stateFile()); !os.IsNotExist(err) {
		t.Errorf("check wrote the state: %v", err)
	}

	// After a real first look, check says what it would start.
	cfg, _ := loadConfig()
	runRound(t, f, cfg)
	f.issues["my-org new"] = append(f.issues["my-org new"], mkIssue("901", "API-9B", "api", 50))
	out.Reset()
	before, _ := os.ReadFile(stateFile())
	if err := run(context.Background(), f.world(), []string{"check"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "would start an agent in api: API-9B") || !strings.Contains(out.String(), "API-9A") {
		t.Errorf("check: %s", out.String())
	}
	if strings.Contains(out.String(), `"start"`) {
		t.Errorf("check printed a start line: %s", out.String())
	}
	after, _ := os.ReadFile(stateFile())
	if !bytes.Equal(before, after) {
		t.Error("check changed the state")
	}
}

func TestBadStateIsAnError(t *testing.T) {
	cfg := setup(t, baseConfig)
	if err := os.WriteFile(stateFile(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := watch(context.Background(), newFake().world(), cfg, &out, &out)
	if err == nil || !strings.Contains(err.Error(), "fix or remove it") {
		t.Errorf("watch with a bad state: %v", err)
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestStoppedReadingEndsWatch(t *testing.T) {
	cfg := setup(t, `{"projects": {"my-org/api": "api"}, "min_events": 1}`)
	f := newFake()
	runRound(t, f, cfg)
	f.issues["my-org new"] = []issue{mkIssue("1", "API-1A", "api", 3)}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var log bytes.Buffer
	err := watch(ctx, f.world(), cfg, brokenWriter{}, &log)
	if !errors.Is(err, errOutput) {
		t.Errorf("watch = %v, want errOutput", err)
	}
	// Not counted as started: the next watch starts it.
	if st, _ := loadState(); len(st.Started) != 0 {
		t.Errorf("started: %v", st.Started)
	}
}

func TestDoctor(t *testing.T) {
	cfg := setup(t, `{"projects": {"my-org/api": "api", "other/web": "gone"}}`)
	f := newFake()
	f.errs["other"] = errors.New("sentry api: Invalid query. Project(s) web do not exist")
	lines := doctor(context.Background(), f.world(), cfg)
	var text []string
	for _, l := range lines {
		if l.OK {
			t.Errorf("ok line with problems: %+v", l)
		}
		text = append(text, l.Text)
	}
	got := strings.Join(text, "\n")
	if !strings.Contains(got, "other: sentry api: Invalid query") || !strings.Contains(got, `agentctl knows no repo "gone"`) {
		t.Errorf("doctor:\n%s", got)
	}

	cfg = setup(t, `{"projects": {"my-org/api": "api"}}`)
	lines = doctor(context.Background(), f.world(), cfg)
	if len(lines) != 1 || !lines[0].OK {
		t.Errorf("doctor: %+v", lines)
	}
	// The search asks for one issue only.
	if f.count("sentry api organizations/my-org/issues/") == 0 || !strings.Contains(strings.Join(f.calls, "\n"), "limit=1") {
		t.Errorf("calls: %v", f.calls)
	}
}

func TestDescribe(t *testing.T) {
	setup(t, `{}`)
	var out bytes.Buffer
	if err := run(context.Background(), newFake().world(), []string{"describe"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != `{"hooks":["watch","doctor"]}` {
		t.Errorf("describe: %s", out.String())
	}
}

func TestSearchQuery(t *testing.T) {
	f := newFake()
	cfg := config{CLI: "sentry"}
	if _, err := f.world().issues(context.Background(), cfg.CLI, "my-org", "regressed", []project{{Org: "my-org", Slug: "a"}, {Org: "my-org", Slug: "b-web"}}, searchLimit); err != nil {
		t.Fatal(err)
	}
	_, raw, _ := strings.Cut(f.calls[0], "?")
	q, _ := url.ParseQuery(raw)
	if q.Get("query") != "is:unresolved is:regressed project:[a, b-web]" || q.Get("statsPeriod") != "7d" || q.Get("limit") != "100" || q.Get("sort") != "freq" {
		t.Errorf("query: %v", q)
	}
}

func TestFlexInt(t *testing.T) {
	var v struct {
		A flexInt `json:"a"`
		B flexInt `json:"b"`
		C flexInt `json:"c"`
	}
	if err := json.Unmarshal([]byte(`{"a": "12", "b": 7, "c": null}`), &v); err != nil || v.A != 12 || v.B != 7 || v.C != 0 {
		t.Errorf("%+v %v", v, err)
	}
	if err := json.Unmarshal([]byte(`{"a": "many"}`), &v); err == nil {
		t.Error("no error for a count that is no number")
	}
}

func TestWhy(t *testing.T) {
	err := errors.New("exit status 60")
	if got := why(`{"detail": "Invalid query.\nProject(s) nope"}`, "WARN tls\nsomething", err); got != "Invalid query. Project(s) nope" {
		t.Errorf("why from stdout = %q", got)
	}
	if got := why("", "[tls] WARN custom CA\n  silence it\nError: not logged in\n", err); got != "Error: not logged in" {
		t.Errorf("why from stderr = %q", got)
	}
	if got := why("", "", err); got != "exit status 60" {
		t.Errorf("why with nothing = %q", got)
	}
}

func TestStateFolder(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AGENTCTL_PLUGIN_STATE", filepath.Join(dir, "x"))
	st, err := loadState()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "x", "state.json")); err != nil {
		t.Error(err)
	}
}

func TestOneLineDropsControlCharacters(t *testing.T) {
	if got := oneLine("ValueError: invalid id '\x1b]0;pwned\x07x'\n\tat foo"); got != "ValueError: invalid id ' ]0;pwned x' at foo" {
		t.Errorf("oneLine = %q", got)
	}
}

func TestFirstLookCutAtLimit(t *testing.T) {
	cfg := setup(t, `{"projects": {"my-org/api": "api"}, "min_events": 1, "max_per_day": 10}`)
	f := newFake()
	withFirstSeen := func(is issue, at string) issue {
		is.Lifetime = &struct {
			FirstSeen string `json:"firstSeen"`
		}{at}
		return is
	}
	// The first look's search is full: the issue ranked lower is not in it.
	var many []issue
	for i := range searchLimit {
		many = append(many, withFirstSeen(mkIssue(fmt.Sprint(1000+i), fmt.Sprintf("API-%dX", i), "api", 100), "2026-12-05T08:00:00Z"))
	}
	f.issues["my-org new"] = many
	runRound(t, f, cfg) // f.now is 2026-12-06 09:00

	f.now = f.now.Add(time.Hour)
	f.issues["my-org new"] = []issue{
		withFirstSeen(mkIssue("2000", "API-OLD1", "api", 500), "2026-12-04T10:00:00.488000Z"), // there before the first look
		withFirstSeen(mkIssue("2001", "API-NEW1", "api", 400), "2026-12-06T09:30:00Z"),        // after it
	}
	starts, _ := runRound(t, f, cfg)
	if got := strings.Join(startTexts(starts), " "); got != "API-NEW1" {
		t.Errorf("starts = %q, want only the issue first seen after the first look", got)
	}
}

func TestCheckSaysWhenNothingToStart(t *testing.T) {
	cfg := setup(t, `{"projects": {"my-org/myapp-web": "myapp", "my-org/api": "api", "other/web": "myapp"}, "min_events": 5, "max_per_day": 2}`)
	f := newFake()
	runRound(t, f, cfg) // the first look, with no issues

	check := func() string {
		t.Helper()
		var out bytes.Buffer
		if err := run(context.Background(), f.world(), []string{"check"}, &out, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	out := check()
	for _, want := range []string{
		"my-org/api: 0 new or regressed issues\n",
		"my-org/myapp-web: 0 new or regressed issues\n",
		"other/web: 0 new or regressed issues\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("check does not say %q:\n%s", want, out)
		}
	}

	// One that would start, one under min_events; an org that fails gets
	// its error, not a count.
	f.issues["my-org new"] = []issue{mkIssue("950", "API-9X", "api", 50), mkIssue("951", "API-9Y", "api", 1)}
	f.issues["my-org regressed"] = []issue{mkIssue("952", "MYAPP-WEB-9Z", "myapp-web", 1)}
	f.errs["other"] = errors.New("sentry api: Not found")
	out = check()
	for _, want := range []string{
		"my-org/api: 2 new or regressed issues, 1 would start\n",
		"my-org/myapp-web: 1 new or regressed issue\n",
		"other: sentry api: Not found\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("check does not say %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "other/web: 0") {
		t.Errorf("a project whose org failed got a count:\n%s", out)
	}

	// A search cut at its limit gives a count that may be low.
	delete(f.errs, "other")
	f.issues = map[string][]issue{}
	for i := range searchLimit {
		f.issues["other new"] = append(f.issues["other new"], mkIssue(fmt.Sprint(2000+i), fmt.Sprintf("WEB-%dX", i), "web", 1))
	}
	out = check()
	if want := fmt.Sprintf("other/web: %d or more new or regressed issues (the search for other hit Sentry's limit of %d)\n", searchLimit, searchLimit); !strings.Contains(out, want) {
		t.Errorf("check does not say %q:\n%s", want, out)
	}
	if !strings.Contains(out, "my-org/api: 0 new or regressed issues\n") {
		t.Errorf("a cut search in one org changed another org's count:\n%s", out)
	}

	// The watch log stays quiet on an empty round.
	delete(f.errs, "other")
	f.issues = map[string][]issue{}
	if _, log := runRound(t, f, cfg); log != "" {
		t.Errorf("the watch logged an empty round: %q", log)
	}
}
