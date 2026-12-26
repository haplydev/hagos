package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"text/tabwriter"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/transcripts"
)

// Transcripts: Hagos keeps a copy of every agent session log for good
// (internal/transcripts). The watch service copies what is new every
// transcriptTick, destroy and gc before they archive a worktree, and a
// hub fetches the copies of its machines every transcriptPullTick and
// before a pool machine is deleted.

const (
	transcriptTick     = 5 * time.Minute
	transcriptPullTick = 10 * time.Minute
	// transcriptSyncTime is the longest the watch's sync runs: the first
	// one copies every log there is. The next one goes on from there.
	transcriptSyncTime = 30 * time.Minute
	// transcriptPullTime is the longest one pull from one machine runs.
	transcriptPullTime = 30 * time.Minute
	// transcriptRemoveTime is the longest machine remove fetches.
	transcriptRemoveTime = 5 * time.Minute
)

// transcriptArchiveWait is how long an archive waits for a sync that runs.
// That sync copies the worktree's logs too. A var for tests.
var transcriptArchiveWait = 30 * time.Second

// transcriptLog logs what the watch copied, and an error once, until it
// changes: a log it may not read fails each time. Used from one goroutine.
type transcriptLog map[string]string

func (tl transcriptLog) log(from string, st transcripts.Stats, err error) {
	if st.Files > 0 {
		kept := ""
		if st.Kept > 0 {
			kept = fmt.Sprintf(", and kept the old copy of %s", config.Plural(st.Kept, "rewritten log"))
		}
		logf("transcripts: copied %s (%s) from %s%s", config.Plural(st.Files, "log"), formatBytes(st.Bytes), from, kept)
	}
	if err == nil {
		err = st.Err()
	}
	why := ""
	if err != nil {
		why = err.Error()
	}
	if why != "" && tl[from] != why {
		logf("transcripts from %s: %s (tried again at the next sync)", from, why)
	}
	tl[from] = why
}

// syncTranscripts is the watch's sync of this machine's logs.
func (tl transcriptLog) syncTranscripts() {
	ctx, cancel := context.WithTimeout(context.Background(), transcriptSyncTime)
	defer cancel()
	st, err := transcripts.Sync(ctx)
	tl.log("this machine", st, err)
	tl.index(ctx)
}

// index reads what was copied into the index of hagos archive search
// --transcripts. It logs an error once, until it changes, as log does.
func (tl transcriptLog) index(ctx context.Context) {
	why := ""
	if err := indexTranscripts(ctx, func(s string) { logf("transcripts: %s", s) }); err != nil {
		why = err.Error()
	}
	if why != "" && tl["index"] != why {
		logf("transcripts: %s (tried again at the next sync)", why)
	}
	tl["index"] = why
}

// pullMachineTranscripts fetches m's new transcripts over its node API:
// fleet.ErrNoAPI only when it has none at all, transcripts.ErrNotServed
// when its Hagos is older. An API that failed a moment ago (m.API then
// also says ErrNoAPI, for a while) is a failed fetch, not "nothing to
// fetch".
func pullMachineTranscripts(ctx context.Context, m fleet.Machine) (transcripts.Stats, error) {
	st, err := transcripts.Pull(ctx, m.Name, func(ctx context.Context, path string) (*http.Response, error) {
		return m.API(ctx, http.MethodGet, path, nil, nil)
	})
	if errors.Is(err, fleet.ErrNoAPI) && !m.NoAPI() {
		_, why := m.APIStatus()
		err = fmt.Errorf("its node API failed a moment ago: %s", config.FirstNonEmpty(why, "it did not answer"))
	}
	return st, err
}

// pullTranscripts is the hub's fetch from every machine it reaches.
func (tl transcriptLog) pullTranscripts(fw *fleet.Watch) {
	for _, m := range fw.Online() {
		ctx, cancel := context.WithTimeout(context.Background(), transcriptPullTime)
		st, err := pullMachineTranscripts(ctx, m)
		cancel()
		if errors.Is(err, fleet.ErrNoAPI) {
			err = nil // reached over ssh only: nothing to fetch
		}
		tl.log(m.Name, st, err)
	}
}

// transcriptsCmd is `hagos transcripts [list|sync|path] [-o json]`.
func (a *app) transcriptsCmd(args []string) error {
	sub := "list"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	if len(args) > 0 {
		return errors.New("usage: hagos transcripts [list|sync|path] [-o json]")
	}
	if a.o.output != "" && a.o.output != "json" {
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	}
	switch sub {
	case "list", "ls":
		return printTranscripts(os.Stdout, a.o.output == "json")
	case "sync":
		ctx, cancel := context.WithTimeout(context.Background(), transcriptSyncTime)
		defer cancel()
		st, err := transcripts.Sync(ctx)
		if a.o.output == "json" {
			if e := printJSON(map[string]any{"files": st.Files, "bytes": st.Bytes, "kept": st.Kept, "errors": append([]string{}, st.Errs...)}); e != nil {
				return e
			}
			return err
		}
		fmt.Printf("Copied %s (%s) to %s\n", config.Plural(st.Files, "new or longer log"), formatBytes(st.Bytes), config.Tilde(transcripts.Dir()))
		if st.Kept > 0 {
			fmt.Printf("Kept the old copy of %s the harness rewrote\n", config.Plural(st.Kept, "log"))
		}
		for _, e := range st.Errs {
			fmt.Println("failed: " + termSafe(e))
		}
		return err
	case "path":
		fmt.Println(transcripts.Dir())
		return nil
	}
	return fmt.Errorf("unknown transcripts command %q (list, sync, path)", sub)
}

type transcriptsGroup struct {
	Machine string                `json:"machine"` // "" for this machine
	Dir     string                `json:"dir"`
	Tools   []transcripts.Summary `json:"tools"`
}

func printTranscripts(w io.Writer, asJSON bool) error {
	groups := []transcriptsGroup{{Dir: transcripts.Dir(), Tools: transcripts.Summarize(transcripts.Dir())}}
	entries, _ := os.ReadDir(filepath.Join(transcripts.Dir(), transcripts.MachinesDir))
	for _, e := range entries {
		if e.IsDir() && e.Name()[0] != '.' {
			dir := transcripts.MachineDir(e.Name())
			groups = append(groups, transcriptsGroup{Machine: e.Name(), Dir: dir, Tools: transcripts.Summarize(dir)})
		}
	}
	for i := range groups {
		if groups[i].Tools == nil {
			groups[i].Tools = []transcripts.Summary{}
		}
	}
	if asJSON {
		return printJSON(map[string]any{"transcripts": groups})
	}
	fmt.Fprintf(w, "Every agent session log, kept for good in %s\n\n", config.Tilde(transcripts.Dir()))
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "MACHINE\tHARNESS\tLOGS\tSIZE")
	empty := true
	for _, g := range groups {
		name := config.FirstNonEmpty(g.Machine, "this machine")
		for _, t := range g.Tools {
			empty = false
			fmt.Fprintf(tw, "%s\t%s\t%d\t%s\n", termSafe(name), termSafe(t.Name), t.Files, formatBytes(t.Bytes))
		}
	}
	tw.Flush()
	if empty {
		fmt.Fprintln(w, "  (none yet)")
	}
	fmt.Fprintf(w, "\nThe watch service copies new sessions every %s (hagos transcripts sync: now),\nand a hub fetches its machines' every %s.\n",
		config.ShortDuration(transcriptTick), config.ShortDuration(transcriptPullTick))
	return nil
}

// archiveTranscripts copies the worktree's session logs, and returns where
// the copies are. When another sync holds the lock for longer than
// transcriptArchiveWait (the watch's first one copies everything), it
// still names them: the logs stay where they are, and the watch copies them.
func archiveTranscripts(worktree string) []string {
	var logs, out []string
	for _, hooks := range mainHarnessHooks {
		if hooks.logs == nil {
			continue
		}
		for _, log := range hooks.logs(worktree, true) {
			if p, ok := transcripts.Path(log); ok {
				logs, out = append(logs, log), append(out, p)
			}
		}
	}
	if len(logs) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), transcriptArchiveWait)
		_, _ = transcripts.SyncLogs(ctx, logs) // what fails is copied by the watch's next sync
		cancel()
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// formatBytes: 512 B, 3.4 MB, 2.1 GB.
func formatBytes(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "kMGTP"[exp])
}
