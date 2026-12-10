package main

import (
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/loop"
)

func TestTasklessBranch(t *testing.T) {
	// Work without a task gets agent-<date>-<time>, which looks like an
	// issue ID, but ship must not link it.
	if b := (Task{}).Branch(time.Date(2026, 11, 17, 9, 37, 0, 0, time.UTC)); !taskless.MatchString("you/"+b) || !taskless.MatchString("you/"+b+"-ab12") {
		t.Errorf("taskless does not match %q", b)
	}
	if taskless.MatchString("you/agent-123") || taskless.MatchString("you/eng-1117-0937") {
		t.Error("taskless matches an issue branch")
	}
}

func TestLoopStartArgsParse(t *testing.T) {
	s := loop.Start{
		Def:    loop.Def{Name: "ux", Repo: &git.Repo{Name: "myapp", Primary: "/dev/myapp"}, Loop: config.LoopConfig{Model: "opus"}},
		Run:    &loop.Run{Branch: "you/loop-ux-1025-1415-2"},
		Prompt: "Fix the UX.",
	}
	// The label is one parseArgs takes, and it is in the task.
	o, err := parseArgs(s.Args(""))
	if err != nil || o.labels[loop.LabelKey] != "myapp/ux" {
		t.Errorf("parseArgs: %v, labels %v", err, o.labels)
	}
}
