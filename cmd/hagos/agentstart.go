package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"syscall"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/harness"
	"github.com/haplydev/hagos/internal/mux"
)

// checkHeld gives an error when macOS holds a program the harness needs, so
// its agent would hang or do nothing. Each start asks before it makes or
// closes anything. A variable, as tests must not run the real CLIs.
var checkHeld = func(kind string) error {
	h, ok := harness.For(kind)
	if !ok {
		return nil // Hagos does not know if it takes --version
	}
	return h.CheckHeld()
}

// herdr's `agent start` returns once the agent is ready for input, which
// takes Claude about 4 seconds, and a shorter --timeout loses the agent's
// name. So a detached Hagos waits for it instead, and Hagos itself
// returns right away. You get a notification when the agent does not start
// or waits for input (a trust or login prompt).

const startJobEnv = "HAGOS_START_JOB"

type startJob struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Pane    string   `json:"pane"`
	Args    []string `json:"args"`
	Session string   `json:"session"`
	Backend string   `json:"backend"`
}

func (a *app) startInBackground(name, kind, pane string, args []string) error {
	return detachStart(startJob{Name: name, Kind: kind, Pane: pane, Args: args, Session: a.o.session, Backend: a.h.Name()})
}

// detachStart runs j in a detached Hagos. A variable for tests, where Hagos
// is the test program.
var detachStart = func(j startJob) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	job, err := json.Marshal(j)
	if err != nil {
		return err
	}
	cmd := exec.Command(self, "__start-agent")
	cmd.Dir, _ = os.UserHomeDir()
	cmd.Env = append(os.Environ(), startJobEnv+"="+string(job))
	// No stdout or stderr: whoever reads ours (the phone app) would wait for it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // survives Hagos exiting
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// startAgentJob is the detached part: `hagos __start-agent`.
func (a *app) startAgentJob() error {
	var job startJob
	if err := json.Unmarshal([]byte(config.Getenv(startJobEnv)), &job); err != nil || job.Name == "" {
		return errors.New("__start-agent is run by Hagos itself")
	}
	h := mux.New(job.Backend, job.Session)
	blocked, err := h.AgentStart(job.Name, job.Kind, job.Pane, job.Args)
	switch {
	case err != nil:
		notify(job.Name+" did not start", err.Error(), "Ping", "")
	case blocked:
		notifyAgent("blocked", job.Pane, job.Name+" needs your input", job.Kind+" waits at startup (trust or login prompt?)", "Ping", job.Name)
	}
	return err
}
