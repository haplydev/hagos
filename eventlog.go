package main

// The event log: every event the watch service finds, one JSON line each in
// events.jsonl, also when no plugin asked for it. `agentctl events` reads
// it, so a program that was down can catch up from where it was.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/fleet"
	"github.com/hanse/agentctl/internal/usage"
)

const (
	eventLogKeep  = 30 * 24 * time.Hour // older events are removed
	eventLogPrune = time.Hour           // how often the watch looks for them
)

func eventLogFile() string { return filepath.Join(config.StateDir(), "events.jsonl") }

var eventLogPruned time.Time

// logEvent adds ev to the event log. A notification is a message to you,
// not something that happened to the work, so it is left out. The caller
// holds the event bus lock.
func logEvent(ev pluginEvent) {
	if ev.Type == "notify" {
		return
	}
	data, err := json.Marshal(ev)
	if err != nil || os.MkdirAll(config.StateDir(), 0o700) != nil {
		return
	}
	if time.Since(eventLogPruned) > eventLogPrune {
		eventLogPruned = time.Now()
		pruneEventLog(time.Now().Add(-eventLogKeep))
	}
	// One write of one line, so a line from another agentctl (a start
	// that failed in a terminal) does not end up inside it.
	f, err := os.OpenFile(eventLogFile(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(data, '\n'))
	_ = f.Close()
}

// pruneEventLog removes the events from before the time.
func pruneEventLog(before time.Time) {
	evs, err := readEventLog(0)
	if err != nil || len(evs) == 0 || !evs[0].At.Before(before) {
		return
	}
	var out []byte
	for _, ev := range evs {
		if ev.At.Before(before) {
			continue
		}
		data, _ := json.Marshal(ev)
		out = append(out, append(data, '\n')...)
	}
	_ = config.WriteFileAtomic(eventLogFile(), out, 0o600)
}

// eventNanos is the time in an event's id, which is also the cursor.
func eventNanos(id string) int64 {
	head, _, _ := strings.Cut(id, "-")
	n, _ := strconv.ParseInt(head, 10, 64)
	return n
}

// readEventLog is the events after the cursor time, oldest first.
func readEventLog(after int64) ([]pluginEvent, error) {
	f, err := os.Open(eventLogFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []pluginEvent
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var ev pluginEvent
		// A line cut short by a crash is skipped.
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.ID == "" || eventNanos(ev.ID) <= after {
			continue
		}
		out = append(out, ev)
	}
	return out, sc.Err()
}

var eventCursorRe = regexp.MustCompile(`^\d{16,}-[0-9a-f]+$`)

// parseSince turns --since into a cursor time: the cursor of an earlier
// answer (an event id), a time (RFC 3339), or how long ago (90m, 24h, 7d).
func parseSince(s string, now time.Time) (int64, error) {
	switch {
	case s == "":
		return 0, nil
	case eventCursorRe.MatchString(s):
		return eventNanos(s), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UnixNano(), nil
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.ParseFloat(days, 64); err == nil && n >= 0 {
			return now.Add(-time.Duration(n * 24 * float64(time.Hour))).UnixNano(), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now.Add(-d).UnixNano(), nil
	}
	return 0, fmt.Errorf("--since %q is not a cursor, a time (2026-11-21T07:00:00Z) or how long ago (90m, 24h, 7d)", s)
}

// eventsOutput is `agentctl events -o json`.
type eventsOutput struct {
	Events []pluginEvent `json:"events"`
	Cursor string        `json:"cursor"` // --since for the next call
}

func printEvents(out eventsOutput) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// eventsCmd is `agentctl events [--since <cursor>] [-o json]`: what happened
// to the work, as the watch service wrote it down.
func (a *app) eventsCmd(args []string) error {
	if len(args) > 0 {
		return errors.New("usage: agentctl events [--since <cursor | time | 24h>] [--label key=value] [-o json]")
	}
	if a.o.output != "" && a.o.output != "json" {
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	}
	now := time.Now()
	after, err := parseSince(a.o.since, now)
	if err != nil {
		return err
	}
	evs, err := readEventLog(after)
	if err != nil {
		return err
	}
	// The cursor is the last event read, also one --label left out.
	lastRead := ""
	if len(evs) > 0 {
		lastRead = evs[len(evs)-1].ID
	}
	evs = slices.DeleteFunc(evs, func(e pluginEvent) bool { return !hasLabels(e.Task, a.o.labels) })
	if a.o.output == "json" {
		out := eventsOutput{Events: evs, Cursor: a.o.since}
		switch {
		case lastRead != "":
			out.Cursor = lastRead
		case !eventCursorRe.MatchString(a.o.since):
			// Nothing yet: the next call asks from here, not for it all.
			if after == 0 {
				after = now.UnixNano()
			}
			out.Cursor = fmt.Sprintf("%d-0", after)
		}
		if out.Events == nil {
			out.Events = []pluginEvent{}
		}
		return printEvents(out)
	}
	if len(evs) == 0 {
		fmt.Println("No events. The watch service writes them down as they happen (agentctl watch --install).")
		if !watchServiceRunning() {
			fmt.Println("! The watch service is not running.")
		}
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "WHEN\tEVENT\tREPO\tWORKTREE\tWHAT")
	for _, ev := range evs {
		where := ev.Worktree
		if ev.Machine != "" && ev.Machine != fleet.LocalName() && where != "" {
			where += "@" + ev.Machine
		}
		// The text is other people's (a build log, a PR title): no
		// escapes for the terminal, and one line.
		what := strings.Join(strings.Fields(termSafe(ev.describe())), " ")
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", ev.At.Local().Format("Jan 2 15:04"), ev.Type, config.OrDash(ev.Repo), config.OrDash(where), truncate(what, 80))
	}
	return tw.Flush()
}

// describe is the event's own facts on one line, for agentctl events.
func (ev pluginEvent) describe() string {
	pr := ""
	if ev.PR != nil {
		pr = strings.TrimSpace(fmt.Sprintf("#%d %s", ev.PR.Number, ev.PR.Title))
	}
	switch ev.Type {
	case "started":
		if ev.Task != nil {
			return config.FirstNonEmpty(ev.Task.Title, ev.Task.Text, ev.Task.ID, "-")
		}
	case "blocked", "done":
		return strings.TrimSpace(ev.Agent + " " + usage.FormatUSD(ev.CostUSD, ev.CostUSD > 0))
	case "review":
		if ev.Review != nil && ev.Review.Count > 0 {
			return config.Plural(ev.Review.Count, "finding")
		}
		return "clean"
	case "failed":
		return config.FirstNonEmpty(ev.Error, ev.Start, "-")
	case "loop_run":
		if ev.Loop != nil {
			return strings.TrimSpace(ev.Loop.Key + ": " + ev.Loop.Result + " " + pr)
		}
	case "deployed", "deploy_failed":
		if d := ev.Deploy; d != nil {
			s := deployWhere(d.Env, d.App) + " " + shortSHA(d.Commit) + ": "
			switch {
			case ev.Type == "deploy_failed":
				s += config.FirstNonEmpty(ev.Error, "failed")
			case d.Rollback:
				s += "rollback"
			case len(ev.PRs) == 0 && ev.PRsUnknown != "":
				s += "PRs unknown"
			case len(ev.PRs) == 0:
				s += "no PRs"
			default:
				var nums []string
				for _, p := range ev.PRs {
					nums = append(nums, fmt.Sprintf("#%d", p.Number))
				}
				s += strings.Join(nums, " ")
				if ev.PRsUnknown != "" {
					s += ", maybe more"
				}
			}
			return s
		}
	}
	return config.OrDash(pr)
}
