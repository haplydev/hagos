package main

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/phone"
)

func TestMaybeCommand(t *testing.T) {
	yes := [][]string{
		{"pool", "list"},
		{"fleet", "list"},
		{"status"},
		{"fix", "tests"},
		{"make", "it", "better"},
		{"--repo", "api", "pool", "list"},
		{"--on", "vm-1", "pool", "list"},
		{"-b", "x", "-m", "opus", "pool", "list"},
		{"--detach", "pool", "list"},
		{"--here", "status"},
		{"--", "pool", "list"},
		{"refactor-auth"},
		{"__version"}, // no internal command
		{"rydd", "opp"},
		{"øk", "farten"},
	}
	no := [][]string{
		{},
		{""},
		{"-b", "x"},
		{"fix tests"}, // quotes
		{"fix", "the login"},
		{"fix", "the", "login", "bug"},
		// Issues and links.
		{"412"},
		{"#30"},
		{"github", "30"},
		{"issue-30"},
		{"ENG-123"},
		{"ENG-123", "backend", "only"},
		{"acme/app#30", "backend"},
		{"https://github.com/acme/app/pull/7", "fix", "it"},
		{"--linear", "ENG-1"},
		// No name of a command.
		{"/cleanup"},
		{"./notes.md"},
		{"agent-1117-0937"},
		// Commands.
		{"list"},
		{"queue", "rm", "1"},
		{"version"},
		{"__complete", "go"},
		// Says it is work, or starts none.
		{"--work", "status"},
		{"--ask", "status"},
		{"--follow-up", "399", "fix", "it"},
		{"-n", "pool", "list"},
		{"--help", "pool"},
		// From a loop, a plugin or the queue.
		{"--label", "plugin=x", "cleanup"},
		{"--job", "j1", "cleanup"},
		{"--claim", "c1", "cleanup"},
	}

	check := func(cases [][]string, want bool) {
		for _, argv := range cases {
			o, err := parseArgs(argv)
			if err != nil {
				t.Fatalf("%q: %v", argv, err)
			}
			if got := o.maybeCommand(); got != want {
				t.Errorf("%q: maybeCommand = %v", argv, got)
			}
		}
	}
	check(yes, true)
	check(no, false)
}

func TestCheckBareWordsAsksAPerson(t *testing.T) {
	argv := []string{"--ship", "quue", "list"}
	o, err := parseArgs(argv)
	if err != nil {
		t.Fatal(err)
	}

	for answer, want := range map[string]bool{"y\n": true, "YES\n": true, "\n": false, "n\n": false, "": false, "yeah no\n": false} {
		var out bytes.Buffer
		got, err := o.checkBareWords(argv, true, strings.NewReader(answer), &out)
		if (err == nil) != want {
			t.Errorf("answer %q: %q, %v", answer, got, err)
		}
		if want && !slices.Equal(got, []string{"--work", "--ship", "quue", "list"}) {
			t.Errorf("answer %q: it goes on with %q", answer, got)
		}
		if err != nil && !errors.Is(err, fleet.ErrAlreadyShown) {
			t.Errorf("answer %q: err = %v", answer, err)
		}
		if ask := "\"quue list\" is not a command. Did you mean hagos queue?\nStart an agent on it? [y/N] "; !strings.HasPrefix(out.String(), ask) {
			t.Errorf("it asks %q", out.String())
		}
		if strings.Contains(out.String(), "Nothing started.") == want {
			t.Errorf("answer %q: it says %q", answer, out.String())
		}
	}
}

func TestCheckBareWordsIsAnErrorForAgents(t *testing.T) {
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"pool", "list"}, []string{`"pool list" is not a command. No agent is started.`, "in quotes: hagos 'pool list'"}},
		{[]string{"cost"}, []string{`"cost" is not a command.`, "hagos --work 'cost'"}},
		{[]string{"fix", "a\x1b[2J"}, []string{`"fix a[2J"`}},
	} {
		var out bytes.Buffer
		argv, err := options{args: c.args}.checkBareWords(c.args, false, strings.NewReader("y\n"), &out)
		if argv != nil || err == nil || out.Len() > 0 {
			t.Fatalf("%q: %q, %v, printed %q", c.args, argv, err, out.String())
		}
		for _, want := range c.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%q: %q does not say %q", c.args, err, want)
			}
		}
	}
}

func TestCheckBareWordsLeavesATask(t *testing.T) {
	argv := []string{"--ship", "fix tests"}
	o, err := parseArgs(argv)
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	got, err := o.checkBareWords(argv, true, strings.NewReader(""), &out)
	if err != nil || !slices.Equal(got, argv) || out.Len() > 0 {
		t.Errorf("got %q, %v, printed %q", got, err, out.String())
	}
}

// Without the check this puts work in the queue, or starts an agent.
func TestRunRefusesBareWords(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	old := interactive
	t.Cleanup(func() { interactive = old })

	// An agent is no person, also when its harness gives it a terminal.
	for _, terminal := range []bool{false, true} {
		interactive = func() bool { return terminal }
		t.Setenv(agentEnvVar, "1")
		if err := run([]string{"-r", "no-such-repo", "pool", "list"}); err == nil || !strings.Contains(err.Error(), "is not a command") {
			t.Errorf("terminal %v: %v", terminal, err)
		}
	}
}

// The queue starts what was checked before, also from an older Hagos.
func TestQueuedBareWordsStart(t *testing.T) {
	it := &queueItem{Repo: "api", Args: []string{"cleanup"}}

	o, err := parseArgs(it.nowArgs(""))
	if err != nil {
		t.Fatal(err)
	}
	if o.maybeCommand() || !slices.Equal(o.args, []string{"cleanup"}) {
		t.Errorf("nowArgs = %q", it.nowArgs(""))
	}
}

// What you type on the phone, a draft and a plugin's start are always a task.
func TestPhoneTextIsNoCommand(t *testing.T) {
	for _, text := range []string{"cleanup", "http timeouts", "httpd crashes", "https", "fix tests", "ENG-123 backend"} {
		args, err := phone.StartArgs(text, "", "", "", "", false, isNonPromptWord, subcommands)
		if err != nil {
			t.Fatal(err)
		}

		o, err := parseArgs(args)
		if err != nil {
			t.Fatal(err)
		}
		if o.maybeCommand() {
			t.Errorf("%q is taken for a command: %q", text, args)
		}
	}
}

func TestNearCommand(t *testing.T) {
	for word, want := range map[string]string{
		"quue":        "queue",
		"log":         "logs",
		"destory":     "destroy",
		"Statss":      "stats",
		"transcritps": "transcripts",
		"pool":        "",
		"fix":         "",
		"add":         "",
		"x":           "",
	} {
		if got := nearCommand(word); got != want {
			t.Errorf("nearCommand(%q) = %q, want %q", word, got, want)
		}
	}
}
