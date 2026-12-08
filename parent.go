package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/fleet"
)

// Parent agents (#144): an agent splits a big task, starts children with
// agentctl, waits for them with agentctl wait, and joins the work. A start
// from inside an agent's worktree is a child of that agent: it gets the
// label parent=<the worktree>, and limits keep a parent from starting
// without end.

const (
	parentLabel        = "parent"
	defaultMaxChildren = 5
	// The agent's env: its own parent, and its autonomy, for the starts
	// it makes.
	parentEnv   = "AGENTCTL_PARENT"
	autonomyEnv = "AGENTCTL_AUTONOMY"
)

// parentName is the worktree of the agent this runs in, or "": the agent's
// tab only, not the shell tab next to it, where you work.
func parentName() string {
	if os.Getenv(agentEnvVar) == "" {
		return ""
	}
	return os.Getenv("AGENTCTL_WORKTREE")
}

// isStart tells whether args start new work, not a command.
func isStart(o options) bool {
	return len(o.args) == 0 || !(subcommands[o.args[0]] || strings.HasPrefix(o.args[0], "__"))
}

// childArgs are argv for a start made inside an agent's worktree: with
// the label parent=<that worktree>, unless it has one, and no more
// autonomy than the agent has. A child cannot start children. argv is as
// it was outside an agent.
func childArgs(argv []string, o options) ([]string, error) {
	me := parentName()
	if me == "" || !isStart(o) {
		return argv, nil
	}
	if p := os.Getenv(parentEnv); p != "" {
		return nil, fmt.Errorf("this agent was started by %s, and a child agent starts no agents of its own: do the work here, or tell %s what to split", p, p)
	}
	var extra []string
	if o.labels[parentLabel] == "" {
		extra = append(extra, "--label="+parentLabel+"="+me)
	}
	if level := os.Getenv(autonomyEnv); level != "" && !o.here {
		extra = append(extra, "-c", "autonomy="+level) // -c only lowers it
	}
	return append(extra, argv...), nil
}

// childEnv is what an agent gets for the starts it makes.
func (a *app) childEnv(env map[string]string, task Task) {
	if p := task.Labels[parentLabel]; p != "" {
		env[parentEnv] = p
	}
	env[autonomyEnv] = a.cfg.AutonomyLevel()
}

// checkChildren refuses a start from inside an agent that has
// max_children children already: live worktrees and queued starts.
func (a *app) checkChildren() error {
	me := parentName()
	if me == "" || !isStart(a.o) {
		return nil
	}
	limit := a.cfg.MaxChildren
	if limit <= 0 {
		limit = defaultMaxChildren
	}
	rows, _ := a.allRows()
	var kids []string
	for _, r := range rows {
		if r.Task != nil && r.Task.Labels[parentLabel] == me {
			kids = append(kids, r.Name)
		}
	}
	if q, err := loadQueue(); err == nil {
		for _, it := range q.Items {
			if it.Failed == "" && slices.Contains(it.Args, "--label="+parentLabel+"="+me) {
				kids = append(kids, "queued "+it.Task)
			}
		}
	}
	if len(kids) >= limit {
		return fmt.Errorf("%s has %d child agents already (max_children = %d): %s. Wait for them (agentctl wait --label %s=%s) and remove the ones that are done first",
			me, len(kids), limit, strings.Join(kids, ", "), parentLabel, me)
	}
	return nil
}

// allRows are the rows of list --all, of this machine and the others.
func (a *app) allRows() ([]fleet.ListRow, error) {
	others := fleet.RemoteMachines(a.cfg)
	done := make(chan []fleet.MachineResult[[]fleet.ListRow], 1)
	go func() { done <- fleet.RowsOf(others, 6*time.Second) }()
	rows, err := a.listRows(true)
	for _, res := range <-done {
		if res.Err == nil {
			for _, r := range res.Val {
				r.Machine = res.Machine.Name
				rows = append(rows, r)
			}
		}
	}
	return rows, err
}

// withLabels are the rows started with all of labels.
func withLabels(rows []fleet.ListRow, labels map[string]string) []fleet.ListRow {
	if len(labels) == 0 {
		return rows
	}
	return slices.DeleteFunc(rows, func(r fleet.ListRow) bool { return !hasLabels(r.Task, labels) })
}

// hasLabels tells whether r was started with all of labels.
func hasLabels(task *fleet.EventTask, labels map[string]string) bool {
	for k, v := range labels {
		if task == nil || task.Labels[k] != v {
			return false
		}
	}
	return true
}

// busy is a status of an agent that still works on its own.
func busy(status string) bool { return status == "working" || status == "starting" }

const waitUsage = "usage: agentctl wait --label key=value [--label ...] [--timeout 2h] [-o json]"

// waitCmd is agentctl wait: until no agent with the labels works any
// more (each is done, waits for an answer, or is gone), and none is
// queued. Then it lists them.
func (a *app) waitCmd(args []string) error {
	if len(args) > 0 || len(a.o.labels) == 0 {
		return errors.New(waitUsage)
	}
	if a.o.output != "" && a.o.output != "json" {
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	}
	timeout := 2 * time.Hour
	if a.o.timeout != "" {
		d, err := time.ParseDuration(a.o.timeout)
		if err != nil || d <= 0 {
			return fmt.Errorf("--timeout %q: give a duration like 30m or 2h", a.o.timeout)
		}
		timeout = d
	}
	end := time.Now().Add(timeout)
	last := ""
	for {
		rows, err := a.allRows()
		if err != nil {
			return err
		}
		var mine []fleet.ListRow
		var working []string
		for _, r := range rows {
			if r.IsWorktree && hasLabels(r.Task, a.o.labels) {
				mine = append(mine, r)
				if busy(r.Status) {
					working = append(working, r.Name)
				}
			}
		}
		if q, err := loadQueue(); err == nil {
			for _, it := range q.Items {
				if it.Failed == "" && queuedWith(it.Args, a.o.labels) {
					working = append(working, "queued: "+it.Task)
				}
			}
		}
		if len(mine) == 0 && len(working) == 0 {
			return fmt.Errorf("no work with %s (agentctl list -o json shows the labels)", labelText(a.o.labels))
		}
		if len(working) == 0 {
			return printWaited(mine, a.o.output == "json")
		}
		if now := strings.Join(working, ", "); now != last {
			fmt.Fprintf(os.Stderr, "%s  waiting for %s\n", time.Now().Format("15:04:05"), now)
			last = now
		}
		if time.Now().After(end) {
			return fmt.Errorf("still working after %s: %s", timeout, last)
		}
		time.Sleep(waitEvery)
	}
}

var waitEvery = 15 * time.Second

// queuedWith tells whether queued args have all of labels.
func queuedWith(args []string, labels map[string]string) bool {
	o, err := parseArgs(args)
	if err != nil {
		return false
	}
	for k, v := range labels {
		if o.labels[k] != v {
			return false
		}
	}
	return true
}

func labelText(labels map[string]string) string {
	var parts []string
	for _, k := range config.SortedKeys(labels) {
		parts = append(parts, k+"="+labels[k])
	}
	return strings.Join(parts, " ")
}

func printWaited(rows []fleet.ListRow, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(os.Stdout).Encode(rows)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATUS\tBRANCH\tPR")
	for _, r := range rows {
		name, pr := r.Name, "-"
		if r.Machine != "" && r.Machine != fleet.LocalName() {
			name += "@" + r.Machine
		}
		if r.PR != nil {
			pr = r.PR.URL
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", name, r.Status, r.Branch, pr)
	}
	return tw.Flush()
}

// treeOrder puts each child right after its parent, named "└ child". A
// child whose parent is not in rows stays where it is.
func treeOrder(rows []fleet.ListRow) []fleet.ListRow {
	key := func(r fleet.ListRow) string { return r.Machine + "|" + r.Name }
	names := map[string]bool{}
	for _, r := range rows {
		names[r.Name] = true
	}
	parentOf := func(r fleet.ListRow) string {
		if r.Task == nil {
			return ""
		}
		if p := r.Task.Labels[parentLabel]; p != "" && p != r.Name && names[p] {
			return p
		}
		return ""
	}
	kids := map[string][]fleet.ListRow{}
	for _, r := range rows {
		if p := parentOf(r); p != "" {
			kids[p] = append(kids[p], r)
		}
	}
	out := make([]fleet.ListRow, 0, len(rows))
	placed := map[string]bool{}
	for _, r := range rows {
		if parentOf(r) != "" || placed[key(r)] {
			continue
		}
		out = append(out, r)
		placed[key(r)] = true
		for _, k := range kids[r.Name] {
			if !placed[key(k)] {
				placed[key(k)] = true
				k.Name = "└ " + k.Name
				out = append(out, k)
			}
		}
	}
	for _, r := range rows { // a child of a child: as it is
		if !placed[key(r)] {
			out = append(out, r)
		}
	}
	return out
}
