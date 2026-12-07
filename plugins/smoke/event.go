package main

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// event is what agentctl's event hook sends on stdin (the fields we use).
type event struct {
	ID    string    `json:"id"`
	Type  string    `json:"type"`
	At    time.Time `json:"at"`
	Repo  string    `json:"repo"` // GitHub owner/name
	Start string    `json:"start"`
	Task  *struct {
		Plugin string            `json:"plugin"`
		ID     string            `json:"id"`
		Labels map[string]string `json:"labels"`
	} `json:"task"`
	Deploy *struct {
		Number   int64  `json:"number"`
		Commit   string `json:"commit"`
		Previous string `json:"previous"`
		Env      string `json:"env"`
		App      string `json:"app"`
		Rollback bool   `json:"rollback"`
	} `json:"deploy"`
	PRs        []eventPR `json:"prs"`
	PRsUnknown string    `json:"prs_unknown"`
}

// eventPR is a PR that went live. Its title is other people's text.
type eventPR struct {
	Number int    `json:"number"`
	URL    string `json:"url,omitempty"`
	Title  string `json:"title,omitempty"`
	Commit string `json:"commit,omitempty"`
}

var shaRe = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// handleEvent notes a deploy to check, or that an agent it started is
// done. The checks run in the watch: the event hook has 30 seconds.
func handleEvent(w *world, cfg config, r io.Reader, log io.Writer) error {
	var ev event
	if err := json.NewDecoder(r).Decode(&ev); err != nil {
		return fmt.Errorf("reading the event: %w", err)
	}
	switch ev.Type {
	case "deployed":
		return noteDeploy(w, cfg, ev, log)
	case "merged", "closed", "destroyed", "failed":
		id := ""
		if ev.Task != nil {
			id = ev.Task.Labels["smoke"]
		}
		if rest, ok := strings.CutPrefix(ev.Start, runURLPrefix); ok && id == "" {
			id = rest
		}
		if id == "" {
			return nil
		}
		return update(func(s *state) error {
			for k, a := range s.Agents {
				if a.Check == id {
					delete(s.Agents, k)
				}
			}
			return nil
		})
	}
	return nil
}

// noteDeploy adds a check for a deploy of a repo in the config. A newer
// deploy of the same repo, env and app makes the checks that still wait
// old news: they would check the new version and blame the old.
func noteDeploy(w *world, cfg config, ev event, log io.Writer) error {
	d := ev.Deploy
	if d == nil {
		return nil
	}
	rc, ok := cfg.repo(ev.Repo)
	if !ok || d.Env != rc.Env || (rc.App != "" && d.App != rc.App) {
		return nil
	}
	if !shaRe.MatchString(d.Commit) {
		return fmt.Errorf("deployed: %q is no commit", oneLine(d.Commit, 80))
	}
	if !shaRe.MatchString(d.Previous) {
		d.Previous = ""
	}
	at := ev.At
	if at.IsZero() {
		at = w.now()
	}
	c := &check{
		ID:         checkID(rc.Name, d.Number, ev.ID),
		Event:      ev.ID,
		Repo:       rc.Name,
		Number:     d.Number,
		Commit:     d.Commit,
		Previous:   d.Previous,
		Env:        d.Env,
		App:        oneLine(d.App, 100),
		Rollback:   d.Rollback,
		PRsUnknown: oneLine(ev.PRsUnknown, 300),
		At:         at,
		Due:        at.Add(cfg.Wait),
		State:      stateWaiting,
	}
	for _, p := range ev.PRs[:min(len(ev.PRs), prsMax)] {
		if p.Number <= 0 {
			continue
		}
		p.Title = oneLine(p.Title, 200)
		if !strings.HasPrefix(p.URL, "https://github.com/") {
			p.URL = ""
		}
		if !shaRe.MatchString(p.Commit) {
			p.Commit = ""
		}
		c.PRs = append(c.PRs, p)
	}
	var gone []string
	err := update(func(s *state) error {
		for _, o := range s.Checks {
			if o.ID == c.ID || (ev.ID != "" && o.Event == ev.ID) {
				return nil // the same event again
			}
		}
		for _, o := range s.Checks {
			if o.State == stateWaiting && o.target() == c.target() {
				o.State = stateSkipped
				o.Problem = "a newer deploy came first: " + c.ID
			}
		}
		s.Checks = append(s.Checks, c)
		gone = s.prune(w.now())
		return nil
	})
	if err != nil {
		return err
	}
	removePages(gone)
	fmt.Fprintf(log, "%s: deploy %s of %s noted; checks %d pages at %s\n", c.ID, short(c.Commit), c.Repo, len(rc.Pages), c.Due.Local().Format("15:04:05"))
	return nil
}

// prsMax is the most PRs a check keeps.
const prsMax = 50

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// checkID names a check: the repo and the deploy's number, which agentctl
// gives each deploy once. It goes in a URL and a folder name.
func checkID(repo string, number int64, eventID string) string {
	_, name, _ := strings.Cut(repo, "/")
	slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
	slug = cut(slug, 40)
	if slug == "" {
		slug = "repo"
	}
	if number > 0 {
		return slug + "-" + strconv.FormatInt(number, 10)
	}
	ev := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(eventID), ""), "-")
	if ev == "" {
		ev = randomID()
	}
	return slug + "-" + cut(ev, 26)
}

var checkIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,80}$`)
