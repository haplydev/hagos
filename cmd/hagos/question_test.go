package main

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

func TestIsQuestion(t *testing.T) {
	yes := []string{
		"Does our homebrew install add both the cli and the mac app?",
		"do I need @types/cookie-parser in the lockfile?",
		"is this still needed?",
		"Where do we check the session token?",
		"What's the default port?",
		"isn’t the config loaded twice?",
		"  Which repo has the payments code?  ",
	}
	no := []string{
		"",
		"?",
		"is?",
		"fix the flaky test",
		"Can we improve the login page?",
		"why did the build fail?",
		"Should we make it clearer in the copy that the agents know the CLIs?",
		"How does the queue work?",
		"What if we cached the wikis?",
		"what about a dark mode?",
		"Is it broken. Fix it?",
		"The sidebar broke. Is it the theme change?",
		"is this needed?\nAnd that?",
		"Does it work: the login?",
		"Do a thorough review of this component library",
		"is " + strings.Repeat("x", questionMax) + "?",
	}
	for _, s := range yes {
		if !isQuestion(s) {
			t.Errorf("%q is a question", s)
		}
	}
	for _, s := range no {
		if isQuestion(s) {
			t.Errorf("%q is no question", s)
		}
	}
}

func TestAnswers(t *testing.T) {
	old := interactive
	t.Cleanup(func() { interactive = old })
	cases := []struct {
		argv     []string
		terminal bool
		want     bool
		err      string
	}{
		{argv: []string{"is this still needed?"}, terminal: true, want: true},
		{argv: []string{"is", "this", "still", "needed?"}, terminal: true, want: true},
		{argv: []string{"-r", "api", "is this still needed?"}, terminal: true, want: true},
		{argv: []string{"-n", "is this still needed?"}, terminal: true, want: true},
		// No terminal: a loop, a plugin, the queue or the phone.
		{argv: []string{"is this still needed?"}},
		// Asks for work.
		{argv: []string{"why did the build fail?"}, terminal: true},
		{argv: []string{"fix it"}, terminal: true},
		{argv: []string{"--work", "is this still needed?"}, terminal: true},
		{argv: []string{"-b", "x", "is this still needed?"}, terminal: true},
		{argv: []string{"--ship", "is this still needed?"}, terminal: true},
		{argv: []string{"--detach", "is this still needed?"}, terminal: true},
		{argv: []string{"--label", "a=b", "is this still needed?"}, terminal: true},
		{argv: []string{"-m", "opus", "is this still needed?"}, terminal: true},
		// Commands are no questions.
		{argv: []string{"list"}, terminal: true},
		{argv: []string{"ask", "is this still needed?"}, terminal: true},
		// --ask: any text, also without a terminal.
		{argv: []string{"--ask", "fix it"}, want: true},
		{argv: []string{"--ask", "-o", "json", "why?"}, want: true},
		{argv: []string{"--ask", "--work", "x?"}, err: "pick one"},
		{argv: []string{"--ask"}, err: "takes a question"},
		{argv: []string{"--ask", "list"}, err: "takes a question"},
		{argv: []string{"--ask", "-b", "x", "--ship", "is it?"}, err: "-b, --ship mean nothing"},
	}
	t.Setenv(agentEnvVar, "")
	for _, c := range cases {
		interactive = func() bool { return c.terminal }
		o, err := parseArgs(c.argv)
		if err != nil {
			t.Fatalf("%q: %v", c.argv, err)
		}
		got, err := o.answers()
		switch {
		case c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)):
			t.Errorf("%q: err = %v, want %q", c.argv, err, c.err)
		case c.err == "" && err != nil:
			t.Errorf("%q: %v", c.argv, err)
		case got != c.want:
			t.Errorf("%q (terminal %v): answers = %v", c.argv, c.terminal, got)
		}
	}
}

// fakeAsk replaces the ask plugin and the start of work.
type fakeAsk struct {
	answers   []string // what each ask prints, in turn
	err       error
	workedErr error // what hagos-ask worked fails with
	startErr  error // what the start of work fails with
	calls     [][]string
	started   [][]string
}

func (f *fakeAsk) install(t *testing.T, terminal bool) {
	t.Helper()
	oldRun, oldStart, oldTerm := runAskPlugin, startWork, interactive
	t.Cleanup(func() { runAskPlugin, startWork, interactive = oldRun, oldStart, oldTerm })
	interactive = func() bool { return terminal }
	t.Setenv(agentEnvVar, "")
	runAskPlugin = func(a *app, args ...string) ([]byte, error) {
		f.calls = append(f.calls, args)
		if args[0] == "worked" {
			return nil, f.workedErr
		}
		if f.err != nil {
			return nil, f.err
		}
		if len(f.answers) == 0 {
			return nil, errors.New("no more answers")
		}
		out := f.answers[0]
		f.answers = f.answers[1:]
		return []byte(out), nil
	}
	startWork = func(argv []string) error {
		f.started = append(f.started, argv)
		return f.startErr
	}
}

const answer1 = `{"id":"20261214-120000-aaaaaaaaaaaa","answer":"Yes, in src/a.go:3.\u001b[2J","repos":[{"name":"myapp","ref":"origin/main","sha":"3f2a1b9c0d"}],"links":[{"ref":"myapp/src/a.go:3","url":"https://github.com/o/myapp/blob/3f2a1b9c0d/src/a.go#L3"}],"work":"is it used?\n\nI asked this as a question first..."}`
const answer2 = `{"id":"20261214-120100-bbbbbbbbbbbb","answer":"Only there.","repos":[{"name":"api","ref":"origin/main","sha":"1234567","finished":12}],"work":"and elsewhere?\n\n..."}`

// An agent whose harness gives its commands a terminal is no person: its
// question starts work (a child), and --ask asks nothing after the answer.
func TestAgentTabIsNoPerson(t *testing.T) {
	f := &fakeAsk{answers: []string{answer1}}
	f.install(t, true)
	t.Setenv(agentEnvVar, "1")
	o, _ := parseArgs([]string{"is this still needed?"})
	if got, _ := o.answers(); got {
		t.Error("an agent's question is answered")
	}
	a := &app{o: options{args: []string{"is it used?"}, ask: true}}
	var out bytes.Buffer
	if err := a.answerQuestion(strings.NewReader("d\n"), &out); err != nil || len(f.started) != 0 || strings.Contains(out.String(), "do it") {
		t.Errorf("err %v, started %q, output:\n%s", err, f.started, out.String())
	}
}

// [plugins.ask] on = false: a typed question starts work; --ask still asks.
func TestAskPluginOff(t *testing.T) {
	f := &fakeAsk{answers: []string{answer1}}
	f.install(t, true)
	cfg := config.Config{Plugins: map[string]map[string]any{"ask": {"on": false}}}
	a := &app{o: options{args: []string{"is it used?"}}, cfg: cfg}
	var off errNoAskPlugin
	if err := a.answerQuestion(strings.NewReader(""), &bytes.Buffer{}); !errors.As(err, &off) || !off.quiet || len(f.calls) != 0 {
		t.Errorf("err %v, calls %q", err, f.calls)
	}
	a.o.ask = true
	if err := a.answerQuestion(strings.NewReader(""), &bytes.Buffer{}); err != nil || len(f.calls) != 1 {
		t.Errorf("--ask: err %v, calls %q", err, f.calls)
	}
}

// d marks the answer first: when the phone started work on it already,
// nothing starts. A failed start clears the mark.
func TestDoItMarksFirst(t *testing.T) {
	f := &fakeAsk{answers: []string{answer1}, workedErr: errors.New("work on this answer started at 12:03")}
	f.install(t, true)
	a := &app{o: options{args: []string{"is it used?"}}, r: &git.Repo{Name: "myapp"}}
	if err := a.answerQuestion(strings.NewReader("d\n"), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "started at 12:03") || len(f.started) != 0 {
		t.Errorf("err %v, started %q", err, f.started)
	}
	f = &fakeAsk{answers: []string{answer1}, startErr: errors.New("no room")}
	f.install(t, true)
	if err := a.answerQuestion(strings.NewReader("d\n"), &bytes.Buffer{}); err == nil || len(f.started) != 1 {
		t.Errorf("err %v, started %q", err, f.started)
	}
	if want := []string{"worked", "--undo", "20261214-120000-aaaaaaaaaaaa"}; !slices.Equal(f.calls[len(f.calls)-1], want) {
		t.Errorf("calls %q", f.calls)
	}
}

func TestAnswerQuestionDoIt(t *testing.T) {
	f := &fakeAsk{answers: []string{answer1, answer2}}
	f.install(t, true)
	a := &app{o: options{args: []string{"is it used?"}}, r: &git.Repo{Name: "myapp"}}
	var out bytes.Buffer
	if err := a.answerQuestion(strings.NewReader("and elsewhere?\nd\n"), &out); err != nil {
		t.Fatal(err)
	}
	if want := []string{"ask", "-o", "json", "--keep", "--repo", "myapp", "--", "is it used?"}; !slices.Equal(f.calls[0], want) {
		t.Errorf("first ask %q", f.calls[0])
	}
	if want := []string{"ask", "-o", "json", "--keep", "--follow", "20261214-120000-aaaaaaaaaaaa", "--", "and elsewhere?"}; !slices.Equal(f.calls[1], want) {
		t.Errorf("follow-up %q", f.calls[1])
	}
	// Do it starts work on the last answer, in the repo it read.
	if want := []string{"--work", "--repo", "api", "--", "and elsewhere?\n\n..."}; len(f.started) != 1 || !slices.Equal(f.started[0], want) {
		t.Errorf("started %q", f.started)
	}
	if want := []string{"worked", "20261214-120100-bbbbbbbbbbbb"}; !slices.Equal(f.calls[2], want) {
		t.Errorf("marked %q", f.calls[2])
	}
	s := out.String()
	for _, want := range []string{"Yes, in src/a.go:3.", "Read in myapp (origin/main at 3f2a1b9).", "myapp/src/a.go:3  https://github.com/", "Only there.",
		"Read in api (origin/main at 1234567), and in what 12 earlier worktrees did.", "d: do it"} {
		if !strings.Contains(s, want) {
			t.Errorf("output has no %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "\x1b") {
		t.Error("the answer's escape codes reach the terminal")
	}
}

func TestAnswerQuestionDoneAndFailures(t *testing.T) {
	// Enter, or the end of stdin, is done: no work.
	for _, in := range []string{"\n", ""} {
		f := &fakeAsk{answers: []string{answer1}}
		f.install(t, true)
		a := &app{o: options{args: []string{"is it used?"}}, r: &git.Repo{Name: "myapp"}}
		if err := a.answerQuestion(strings.NewReader(in), &bytes.Buffer{}); err != nil || len(f.started) != 0 {
			t.Errorf("%q: err %v, started %q", in, err, f.started)
		}
	}
	// Do it in the repo it was read in, from here: no --repo.
	f := &fakeAsk{answers: []string{answer1}}
	f.install(t, true)
	a := &app{o: options{args: []string{"is it used?"}}, r: &git.Repo{Name: "myapp"}}
	if err := a.answerQuestion(strings.NewReader("do it\n"), &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if len(f.started) != 1 || slices.Contains(f.started[0], "--repo") {
		t.Errorf("started %q", f.started)
	}
	// A follow-up that fails says so, and the first answer still counts.
	f = &fakeAsk{answers: []string{answer1}}
	f.install(t, true)
	var out bytes.Buffer
	if err := a.answerQuestion(strings.NewReader("more?\nd\n"), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "hagos: no more answers") || len(f.started) != 1 || f.started[0][len(f.started[0])-1] != "is it used?\n\nI asked this as a question first..." {
		t.Errorf("started %q, output:\n%s", f.started, out.String())
	}
	// No terminal (--ask from a script): the answer, and no question after.
	f = &fakeAsk{answers: []string{answer1}}
	f.install(t, false)
	out.Reset()
	if err := a.answerQuestion(strings.NewReader("d\n"), &out); err != nil || len(f.started) != 0 || strings.Contains(out.String(), "do it") {
		t.Errorf("err %v, started %q, output:\n%s", err, f.started, out.String())
	}
	// Outside a repo: all repos. -o json prints the plugin's JSON.
	f = &fakeAsk{answers: []string{answer1}}
	f.install(t, false)
	out.Reset()
	a = &app{o: options{args: []string{"x?"}, output: "json"}}
	if err := a.answerQuestion(strings.NewReader(""), &out); err != nil || out.String() != answer1 || slices.Contains(f.calls[0], "--repo") {
		t.Errorf("err %v, calls %q, output %q", err, f.calls, out.String())
	}
	// -n asks nothing.
	f = &fakeAsk{}
	f.install(t, true)
	out.Reset()
	a = &app{o: options{args: []string{"is it?"}, dryRun: true, repo: "api"}}
	if err := a.answerQuestion(strings.NewReader(""), &out); err != nil || len(f.calls) != 0 || !strings.Contains(out.String(), "Would answer \"is it?\" from api") {
		t.Errorf("err %v, calls %q, output %q", err, f.calls, out.String())
	}
	// The plugin fails: the error, no work.
	f = &fakeAsk{err: errors.New("no repo api")}
	f.install(t, true)
	a = &app{o: options{args: []string{"is it?"}, repo: "api"}}
	if err := a.answerQuestion(strings.NewReader("d\n"), &bytes.Buffer{}); err == nil {
		t.Error("no error")
	}
	// An answer with no text, or no JSON, is an error.
	for _, bad := range []string{`{"answer":""}`, `nope`} {
		f = &fakeAsk{answers: []string{bad}}
		f.install(t, true)
		a = &app{o: options{args: []string{"is it?"}}}
		if err := a.answerQuestion(strings.NewReader("d\n"), &bytes.Buffer{}); err == nil || len(f.started) != 0 {
			t.Errorf("%s: err %v, started %q", bad, err, f.started)
		}
	}
}

// A question with no ask plugin starts work, unless --ask asked for an
// answer.
func TestQuestionWithoutAskPlugin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("XDG_STATE_HOME", home)
	t.Setenv("PATH", gitOnlyPath(t)) // no hagos-ask
	t.Chdir(home)
	old, oldTerm := startWork, interactive
	t.Cleanup(func() { startWork, interactive = old, oldTerm })
	interactive = func() bool { return true }
	t.Setenv(agentEnvVar, "")
	var started [][]string
	startWork = func(argv []string) error {
		started = append(started, argv)
		return nil
	}
	var err error
	err = run([]string{"-r", "nope", "is this still needed?"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"--work", "-r", "nope", "is this still needed?"}; len(started) != 1 || !slices.Equal(started[0], want) {
		t.Errorf("started %q", started)
	}
	started = nil
	err = run([]string{"--ask", "-r", "nope", "is this still needed?"})
	if err == nil || !strings.Contains(err.Error(), "hagos-ask is not installed") || len(started) != 0 {
		t.Errorf("--ask: err %v, started %q", err, started)
	}
}
