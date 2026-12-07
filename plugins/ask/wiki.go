package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"
)

//go:embed wiki-prompt.md
var wikiPrompt string

// wikiTimeout is how long the agent may take for one wiki.
const wikiTimeout = 15 * time.Minute

// makeWiki writes the wiki of r from the commit at sha: a read-only agent
// reads a copy of the files. An old wiki and the commits since it go
// along, so the agent changes what changed.
func makeWiki(ctx context.Context, w *world, cfg config, r repo, sha, label string) error {
	dir, done, err := w.wikiCopy(ctx, r, sha)
	if err != nil {
		return err
	}
	defer done()
	s, err := read()
	if err != nil {
		return err
	}
	data := map[string]string{"repo": r.Name, "github": r.GitHub, "commit": sha, "ref": label}
	if old := readWiki(r.Name); old != "" {
		data["last_wiki"] = old
		if ws := s.Wikis[r.Name]; ws != nil {
			data["commits_since"] = w.commitsSince(ctx, r.Path, ws.SHA, sha)
		}
	}
	text, err := w.agent(ctx, cfg.WikiModel, dir, nil, wikiPrompt, data, wikiTimeout)
	if err != nil {
		return err
	}
	text = cutWiki(text)
	if text == "" {
		return errors.New("the agent wrote no wiki")
	}
	if err := writeFile(wikiPath(r.Name), []byte(text+"\n")); err != nil {
		return err
	}
	return update(func(s *state) {
		s.Wikis[r.Name] = &wikiState{GitHub: r.GitHub, SHA: sha, Label: label, Checked: w.now()}
		delete(s.Failed, r.Name)
	})
}

// cutWiki keeps the page from its first heading (a model may say a line
// before it), and at most wikiMax bytes.
func cutWiki(text string) string {
	text = strings.TrimSpace(text)
	if i := strings.Index(text, "# "); i > 0 && (text[i-1] == '\n') {
		text = text[i:]
	}
	if len(text) > wikiMax {
		text = cutBytes(text, wikiMax)
		if i := strings.LastIndexByte(text, '\n'); i > 0 {
			text = text[:i]
		}
	}
	return strings.TrimSpace(text)
}

// retryAfter is how long the watch waits before it tries a failed wiki
// again.
const retryAfter = 6 * time.Hour

// reposEvery is how often the watch asks agentctl for the repos.
const reposEvery = 10 * time.Minute

// watchEvery is how often the watch looks for a wiki to make. It makes one
// at a time.
var watchEvery = time.Minute

// next is the repo whose wiki to make now, and whether to fetch first:
// first the repos with none, then those with a PR merged since their wiki
// was checked, when it was checked every_hours ago or more.
func next(cfg config, s *state, repos []repo, now time.Time) (r repo, fetch, ok bool) {
	var stale []repo
	for _, r := range repos {
		if !cfg.wants(r) {
			continue
		}
		if f, failed := s.Failed[r.Name]; failed && now.Sub(f.At) < retryAfter {
			continue
		}
		ws := s.Wikis[r.Name]
		if ws == nil || readWiki(r.Name) == "" {
			return r, false, true
		}
		if s.mergedAt(r).After(ws.Checked) && now.Sub(ws.Checked) >= time.Duration(cfg.EveryHours)*time.Hour {
			stale = append(stale, r)
		}
	}
	if len(stale) > 0 {
		return stale[0], true, true
	}
	return repo{}, false, false
}

// refresh makes r's wiki, or marks it checked when the commit is the one
// it was made from.
func refresh(ctx context.Context, w *world, cfg config, r repo, fetch bool, log io.Writer) error {
	if fetch {
		if err := w.fetch(ctx, r.Path); err != nil {
			fmt.Fprintf(log, "%s: %v (making the wiki from what is here)\n", r.Name, err)
		}
	}
	sha, label, err := w.head(ctx, r.Path)
	if err != nil {
		return err
	}
	s, err := read()
	if err != nil {
		return err
	}
	if ws := s.Wikis[r.Name]; ws != nil && ws.SHA == sha && readWiki(r.Name) != "" {
		return update(func(s *state) {
			if ws := s.Wikis[r.Name]; ws != nil {
				ws.Checked = w.now()
			}
		})
	}
	fmt.Fprintf(log, "%s: making the wiki from %s at %s\n", r.Name, label, short(sha))
	if err := makeWiki(ctx, w, cfg, r, sha, label); err != nil {
		return err
	}
	fmt.Fprintf(log, "%s: wiki made\n", r.Name)
	return nil
}

// watch makes the missing and old wikis, one at a time. It only returns
// when agentctl stops it.
func watch(ctx context.Context, w *world, cfg config, log io.Writer) error {
	which := "all repos"
	if len(cfg.Repos) > 0 {
		which = strings.Join(cfg.Repos, ", ")
	}
	fmt.Fprintf(log, "makes wikis of %s with %s, and again after a merge, at most every %dh\n", which, cfg.WikiModel, cfg.EveryHours)
	if err := writePage(); err != nil {
		fmt.Fprintf(log, "the page for the phone app: %v\n", err)
	}
	var repos []repo
	var reposAt time.Time
	for {
		now := w.now()
		if now.Sub(reposAt) >= reposEvery {
			rs, err := w.repos(ctx)
			if err != nil {
				fmt.Fprintf(log, "%v\n", err)
			} else {
				repos, reposAt = rs, now
			}
			pruneSnapshots(now)
		}
		tick(ctx, w, cfg, repos, log)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(watchEvery):
		}
	}
}

// tick makes at most one wiki.
func tick(ctx context.Context, w *world, cfg config, repos []repo, log io.Writer) {
	s, err := read()
	if err != nil {
		fmt.Fprintf(log, "%v\n", err)
		return
	}
	r, fetch, ok := next(cfg, s, repos, w.now())
	if !ok {
		return
	}
	if err := refresh(ctx, w, cfg, r, fetch, log); err != nil {
		if ctx.Err() != nil {
			return // stopped: try again next time
		}
		fmt.Fprintf(log, "%s: no wiki: %v (tries again in %s)\n", r.Name, err, retryAfter)
		if err := update(func(s *state) { s.Failed[r.Name] = failure{At: w.now(), Error: err.Error()} }); err != nil {
			fmt.Fprintf(log, "%v\n", err)
		}
	}
}

// event is what agentctl's event hook sends on stdin (the fields we use).
type event struct {
	Type string    `json:"type"`
	At   time.Time `json:"at"`
	Repo string    `json:"repo"` // owner/name, or the folder name off GitHub
}

// mergedKeep is how long a merge is remembered: longer than any every_hours.
const mergedKeep = 60 * 24 * time.Hour

// handleEvent marks the wiki of a repo with a merged PR as old. The watch
// makes it again: the event hook has 30 seconds, a wiki takes minutes.
func handleEvent(r io.Reader) error {
	var ev event
	if err := json.NewDecoder(r).Decode(&ev); err != nil {
		return fmt.Errorf("reading the event: %w", err)
	}
	if ev.Type != "merged" || strings.TrimSpace(ev.Repo) == "" {
		return nil
	}
	at := ev.At
	if at.IsZero() {
		at = time.Now()
	}
	return update(func(s *state) {
		k := strings.ToLower(ev.Repo)
		if at.After(s.Merged[k]) {
			s.Merged[k] = at
		}
		for k, t := range s.Merged {
			if time.Since(t) > mergedKeep {
				delete(s.Merged, k)
			}
		}
	})
}

// wikiCmd lists the wikis, prints one, or makes one now.
func wikiCmd(ctx context.Context, w *world, cfg config, args []string, stdout, stderr io.Writer) error {
	makeNow := false
	var names []string
	for _, a := range args {
		switch {
		case a == "--make":
			makeNow = true
		case strings.HasPrefix(a, "-"):
			return fmt.Errorf("unknown flag %s\n\nusage: agentctl plugin ask wiki [--make] [repo]", a)
		default:
			names = append(names, a)
		}
	}
	if len(names) > 1 || (makeNow && len(names) == 0) {
		return errors.New("usage: agentctl plugin ask wiki [--make] [repo]")
	}
	repos, err := w.repos(ctx)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return listWikis(cfg, repos, w.now(), stdout)
	}
	r, err := findRepo(repos, names[0])
	if err != nil {
		return err
	}
	if !makeNow {
		text := readWiki(r.Name)
		if text == "" {
			return fmt.Errorf("%s has no wiki yet: agentctl plugin ask wiki --make %s", r.Name, r.Name)
		}
		fmt.Fprint(stdout, text)
		return nil
	}
	if err := refresh(ctx, w, cfg, r, true, stderr); err != nil {
		_ = update(func(s *state) { s.Failed[r.Name] = failure{At: w.now(), Error: err.Error()} })
		return err
	}
	fmt.Fprint(stdout, readWiki(r.Name))
	return nil
}

// findRepo is the repo called name (or owner/name).
func findRepo(repos []repo, name string) (repo, error) {
	for _, r := range repos {
		if strings.EqualFold(r.Name, name) || (r.GitHub != "" && strings.EqualFold(r.GitHub, name)) {
			return r, nil
		}
	}
	names := make([]string, 0, len(repos))
	for _, r := range repos {
		names = append(names, r.Name)
	}
	slices.Sort(names)
	return repo{}, fmt.Errorf("no repo called %q; agentctl knows: %s", name, strings.Join(names, ", "))
}

// listWikis prints each repo and its wiki: from which commit and when,
// whether a merge made it old, and why the last try failed.
func listWikis(cfg config, repos []repo, now time.Time, out io.Writer) error {
	s, err := read()
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tWIKI\tNOTE")
	for _, r := range repos {
		if !cfg.wants(r) {
			continue
		}
		wiki, note := "none", ""
		if ws := s.Wikis[r.Name]; ws != nil && readWiki(r.Name) != "" {
			wiki = fmt.Sprintf("%s at %s, %s ago", ws.Label, short(ws.SHA), ago(now.Sub(ws.Checked)))
			if s.mergedAt(r).After(ws.Checked) {
				note = "a PR was merged since"
			}
		}
		if f, ok := s.Failed[r.Name]; ok {
			note = "failed " + ago(now.Sub(f.At)) + " ago: " + firstLine(f.Error)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", termSafe(r.Name), wiki, termSafe(note))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if !cfg.on {
		fmt.Fprintln(out, "\n[plugins.ask] is not in the config, so the watch service makes no wikis. Questions use the READMEs.")
	}
	return nil
}

func ago(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return cutBytes(s, 120)
}

// termSafe drops control characters but newline and tab: model output
// and errors must not move the cursor or change the terminal.
func termSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || (r >= 0x20 && r != 0x7f && !(r >= 0x80 && r < 0xa0)) {
			return r
		}
		return -1
	}, s)
}

// cutBytes cuts s to at most n bytes, at a rune.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
