package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/fleet"
)

func TestChildArgs(t *testing.T) {
	parse := func(argv ...string) options {
		o, err := parseArgs(argv)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	argv := []string{"fix the login"}

	// Not in an agent's tab: as it is. Your shell tab has the worktree
	// but not the agent mark.
	t.Setenv("AGENTCTL_WORKTREE", "big-task")
	t.Setenv(agentEnvVar, "")
	if got, err := childArgs(argv, parse(argv...)); err != nil || !slices.Equal(got, argv) {
		t.Errorf("shell tab: %q %v", got, err)
	}

	// In the agent's tab: a child, with no more autonomy.
	t.Setenv(agentEnvVar, "1")
	t.Setenv(autonomyEnv, "draft")
	got, err := childArgs(argv, parse(argv...))
	if want := []string{"--label=parent=big-task", "-c", "autonomy=draft", "fix the login"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("child: %q %v, want %q", got, err, want)
	}
	o := parse(got...)
	if o.labels[parentLabel] != "big-task" || o.args[0] != "fix the login" {
		t.Errorf("parsed: %+v", o)
	}
	cfg := config.Config{Autonomy: "automerge"}
	if err := o.applyTo(&cfg); err != nil || cfg.AutonomyLevel() != "draft" {
		t.Errorf("autonomy = %s, %v", cfg.AutonomyLevel(), err)
	}

	// A label it gives is kept; a command is no start.
	own := []string{"--label", "parent=other", "x"}
	if got, _ := childArgs(own, parse(own...)); strings.Count(strings.Join(got, " "), "parent=") != 1 {
		t.Errorf("own label: %q", got)
	}
	if got, _ := childArgs([]string{"list"}, parse("list")); !slices.Equal(got, []string{"list"}) {
		t.Errorf("list: %q", got)
	}

	// A child starts no children.
	t.Setenv(parentEnv, "big-task")
	if _, err := childArgs(argv, parse(argv...)); err == nil || !strings.Contains(err.Error(), "started by big-task") {
		t.Errorf("grandchild: %v", err)
	}
}

func TestChildEnv(t *testing.T) {
	a := &app{cfg: config.Config{Autonomy: "pr"}}
	env := map[string]string{}
	a.childEnv(env, Task{Labels: map[string]string{parentLabel: "big"}})
	if env[parentEnv] != "big" || env[autonomyEnv] != "pr" {
		t.Errorf("env = %v", env)
	}
	env = map[string]string{}
	a.childEnv(env, Task{})
	if _, ok := env[parentEnv]; ok {
		t.Errorf("no parent: %v", env)
	}
}

func TestTreeOrder(t *testing.T) {
	row := func(name, parent string) fleet.ListRow {
		r := fleet.ListRow{Name: name}
		if parent != "" {
			r.Task = &fleet.EventTask{Labels: map[string]string{parentLabel: parent}}
		}
		return r
	}
	rows := []fleet.ListRow{row("a-1", "big"), row("other", ""), row("big", ""), row("a-2", "big"), row("lost", "gone")}
	var got []string
	for _, r := range treeOrder(rows) {
		got = append(got, r.Name)
	}
	if want := []string{"other", "big", "└ a-1", "└ a-2", "lost"}; !slices.Equal(got, want) {
		t.Errorf("tree = %q, want %q", got, want)
	}
}

func TestQueuedWith(t *testing.T) {
	args := []string{"--label=parent=big", "--label", "team=web", "fix it"}
	if !queuedWith(args, map[string]string{"parent": "big"}) || queuedWith(args, map[string]string{"parent": "other"}) {
		t.Error("queuedWith")
	}
	if !hasLabels(&fleet.EventTask{Labels: map[string]string{"a": "1", "b": "2"}}, map[string]string{"a": "1"}) || hasLabels(nil, map[string]string{"a": "1"}) {
		t.Error("hasLabels")
	}
}
