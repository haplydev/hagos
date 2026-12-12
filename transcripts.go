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
	"sync"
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
	// transcriptArchiveWait is how long an archive waits for a sync that
	// runs. That sync copies the worktree's logs too.
	transcriptArchiveWait = 30 * time.Second
)

// syncTranscripts is the watch's sync: it logs what it copied and what
// failed.
func syncTranscripts() {
	ctx, cancel := context.WithTimeout(context.Background(), transcriptSyncTime)
	defer cancel()
	st, err := transcripts.Sync(ctx)
	logTranscripts("this machine", st, err)
}

func logTranscripts(from string, st transcripts.Stats, err error) {
	if st.Files > 0 {
		kept := ""
		if st.Kept > 0 {
			kept = fmt.Sprintf(", and kept the old copy of %s", config.Plural(st.Kept, "rewritten log"))
		}
		logf("transcripts: copied %s (%s) from %s%s", config.Plural(st.Files, "log"), formatBytes(st.Bytes), from, kept)
	}
	if err != nil {
		logf("transcripts from %s: %v (the next sync goes on from there)", from, err)
	}
	if e := st.Err(); e != nil {
		logf("transcripts from %s: %v", from, e)
	}
}

// pullMachineTranscripts fetches m's new transcripts over its node API:
// fleet.ErrNoAPI when it has none, transcripts.ErrNotServed when its
// Hagos is older.
func pullMachineTranscripts(ctx context.Context, m fleet.Machine) (transcripts.Stats, error) {
	st, err := transcripts.Pull(ctx, m.Name, func(ctx context.Context, path string) (*http.Response, error) {
		return m.API(ctx, http.MethodGet, path, nil, nil)
	})
	return st, err
}

// transcriptPuller is the hub's fetch from every machine it reaches. It
// logs a machine's error once, until it changes.
type transcriptPuller struct {
	mu   sync.Mutex
	told map[string]string
}

func (tp *transcriptPuller) tick(fw *fleet.Watch) {
	if fw == nil {
		return
	}
	for _, m := range fw.Online() {
		ctx, cancel := context.WithTimeout(context.Background(), transcriptPullTime)
		st, err := pullMachineTranscripts(ctx, m)
		cancel()
		why := ""
		switch {
		case errors.Is(err, fleet.ErrNoAPI):
			// reached over ssh only: nothing to fetch
		case err != nil:
			why = err.Error()
		}
		tp.mu.Lock()
		if tp.told == nil {
			tp.told = map[string]string{}
		}
		changed := tp.told[m.Name] != why
		tp.told[m.Name] = why
		tp.mu.Unlock()
		if why == "" {
			logTranscripts(m.Name, st, nil)
		} else if changed {
			logf("transcripts from %s: %s", m.Name, why)
		}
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
// the copies are. A sync that runs already copies them, so it waits for
// that one only a while.
func archiveTranscripts(worktree string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), transcriptArchiveWait)
	_, _ = transcripts.Sync(ctx) // what fails is copied by the watch's next sync
	cancel()
	var out []string
	for _, hooks := range mainHarnessHooks {
		if hooks.logs == nil {
			continue
		}
		for _, log := range hooks.logs(worktree, true) {
			if p, ok := transcripts.Path(log); ok && fileExists(p) {
				out = append(out, p)
			}
		}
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
