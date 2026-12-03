package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"syscall"

	"github.com/hanse/agentctl/internal/mux"
)

// herdr's `agent start` returns once the agent is ready for input, which
// takes Claude about 4 seconds, and a shorter --timeout loses the agent's
// name. So a detached agentctl waits for it instead, and agentctl itself
// returns right away. You get a notification when the agent does not start
// or waits for input (a trust or login prompt).

const startJobEnv = "AGENTCTL_START_JOB"

type startJob struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Pane    string   `json:"pane"`
	Args    []string `json:"args"`
	Session string   `json:"session"`
	Backend string   `json:"backend"`
}

func (a *app) startInBackground(name, kind, pane string, args []string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	job, err := json.Marshal(startJob{Name: name, Kind: kind, Pane: pane, Args: args, Session: a.o.session, Backend: a.h.Name()})
	if err != nil {
		return err
	}
	cmd := exec.Command(self, "__start-agent")
	cmd.Dir, _ = os.UserHomeDir()
	cmd.Env = append(os.Environ(), startJobEnv+"="+string(job))
	// No stdout or stderr: whoever reads ours (the phone app) would wait for it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // survives agentctl exiting
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// startAgentJob is the detached part: `agentctl __start-agent`.
func (a *app) startAgentJob() error {
	var job startJob
	if err := json.Unmarshal([]byte(os.Getenv(startJobEnv)), &job); err != nil || job.Name == "" {
		return errors.New("__start-agent is run by agentctl itself")
	}
	h := mux.New(job.Backend, job.Session)
	blocked, err := h.AgentStart(job.Name, job.Kind, job.Pane, job.Args)
	switch {
	case err != nil:
		notify(job.Name+" did not start", err.Error(), "Ping", "")
	case blocked:
		notify(job.Name+" needs your input", job.Kind+" waits at startup (trust or login prompt?)", "Ping", job.Name)
	}
	return err
}
