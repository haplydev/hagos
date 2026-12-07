package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// world is what the plugin reads and changes outside itself: agentctl.
// Tests replace run.
type world struct {
	run func(ctx context.Context, stdin, name string, args ...string) (string, error)
}

func newWorld() *world { return &world{run: execRun} }

// execRun runs a program with stdin and gives its stdout, or an error with
// its stderr.
func execRun(ctx context.Context, stdin, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), fmt.Errorf("%s %s: %s", name, strings.Join(args, " "), msg)
	}
	return out.String(), nil
}

// agentctl is the agentctl that runs this plugin.
func agentctl() string {
	if a := os.Getenv("AGENTCTL"); a != "" {
		return a
	}
	return "agentctl"
}

// planLimits is one tool's plan limits, as agentctl usage -o json gives
// them.
type planLimits struct {
	Tool    string       `json:"tool"`
	Plan    string       `json:"plan"`
	Windows []planWindow `json:"windows"`
}

type planWindow struct {
	Name     string    `json:"name"` // 5h, 7d
	Used     float64   `json:"used_percent"`
	ResetsAt time.Time `json:"resets_at"`
}

func (w *world) limits(ctx context.Context) ([]planLimits, error) {
	out, err := w.run(ctx, "", agentctl(), "usage", "-o", "json")
	if err != nil {
		return nil, err
	}
	var u struct {
		Limits []planLimits `json:"limits"`
	}
	if err := json.Unmarshal([]byte(out), &u); err != nil {
		return nil, fmt.Errorf("agentctl usage -o json: %w", err)
	}
	return u.Limits, nil
}

// loop is a loop as agentctl loop list -o json gives it.
type loop struct {
	Key    string `json:"key"` // repo/name
	Paused bool   `json:"paused"`
	On     bool   `json:"on"`
	CanRun bool   `json:"can_run"` // on, and this machine runs it
}

// loops is the loops this machine's config knows. A hub's list has the
// loops other machines run too, but their paused state lives there.
func (w *world) loops(ctx context.Context) ([]loop, error) {
	out, err := w.run(ctx, "", agentctl(), "loop", "list", "-o", "json")
	if err != nil {
		return nil, err
	}
	var loops []loop
	if err := json.Unmarshal([]byte(out), &loops); err != nil {
		return nil, fmt.Errorf("agentctl loop list -o json: %w", err)
	}
	return loops, nil
}

// pause pauses the loop with key, or resumes it.
func (w *world) pause(ctx context.Context, key string, pause bool) error {
	if key == "" || strings.HasPrefix(key, "-") || strings.ContainsAny(key, " \t\n") {
		return fmt.Errorf("no loop key I can pass on: %q", key)
	}
	sub := "resume"
	if pause {
		sub = "pause"
	}
	_, err := w.run(ctx, "", agentctl(), "loop", sub, key)
	return err
}

// notify shows a notification here and on the phone, with agentctl notify.
func (w *world) notify(ctx context.Context, title, body string) error {
	data, _ := json.Marshal(map[string]string{"title": title, "body": body})
	_, err := w.run(ctx, string(data), agentctl(), "notify")
	return err
}
