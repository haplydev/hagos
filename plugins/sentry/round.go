package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// start is one line for agentctl's watch service: an agent on an issue.
type start struct {
	Start  string            `json:"start"`
	Key    string            `json:"key"`
	Repo   string            `json:"repo"`
	Ship   bool              `json:"ship,omitempty"`
	Labels map[string]string `json:"labels"`
}

var errOutput = errors.New("agentctl stopped reading")

// kinds is what Sentry calls the issues that are news.
var kinds = []string{"new", "regressed"}

// watch runs a round every cfg.Poll seconds until ctx ends.
func watch(ctx context.Context, w *world, cfg config, out, log io.Writer) error {
	if len(cfg.Projects) == 0 {
		return errNoProjects
	}
	var names []string
	for _, p := range cfg.Projects {
		names = append(names, p.name())
	}
	fmt.Fprintf(log, "watching %s for new and regressed issues every %ds\n", strings.Join(names, ", "), cfg.Poll)
	warnRepos(ctx, w, cfg, log)
	enc := json.NewEncoder(out)
	told := map[string]bool{}
	for {
		st, err := loadState()
		if err != nil {
			return err
		}
		r := &round{w: w, cfg: cfg, st: st, out: enc, log: log, told: told}
		if err := r.run(ctx); err != nil {
			if errors.Is(err, errOutput) {
				return err
			}
			fmt.Fprintln(log, err) // try again next time
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Duration(cfg.Poll) * time.Second):
		}
	}
}

// round asks Sentry once, and starts work on the issues that are news.
type round struct {
	w      *world
	cfg    config
	st     *state
	out    *json.Encoder
	log    io.Writer
	dryRun bool            // only say what it would do, and why it skips the rest
	told   map[string]bool // what the watch log has said already, so it says it once
}

func (r *round) logf(format string, args ...any) { fmt.Fprintf(r.log, format+"\n", args...) }

// skipf says why it does nothing, only when asked (check): every round
// would say the same.
func (r *round) skipf(format string, args ...any) {
	if r.dryRun {
		r.logf(format, args...)
	}
}

// tellf says it once per key in the watch log, and always in check.
func (r *round) tellf(key, format string, args ...any) {
	if r.dryRun || !r.told[key] {
		r.logf(format, args...)
	}
	if r.told != nil {
		r.told[key] = true
	}
}

// found is one issue a search gave. Its title and short ID are other
// people's text: they only go to the log, on one line.
type found struct {
	key, kind string
	p         project
	is        issue
}

func (f found) name() string {
	return fmt.Sprintf("%s %s (%s, %d events: %s)", f.p.name(), shorten(oneLine(firstNonEmpty(f.is.ShortID, f.is.ID)), 40), f.kind, f.is.Count, shorten(oneLine(f.is.Title), 80))
}

func (r *round) run(ctx context.Context) error {
	now := r.w.now()
	orgs := r.cfg.orgs()
	var news []found
	// For check's summary: what each project's search gave, the projects
	// whose search was cut at its limit (they may have more), and the
	// projects that had their first look or no answer, which have a line
	// of their own.
	issues := map[string]int{}
	cut := map[string]bool{}
	would := map[string]int{}
	ownLine := map[string]bool{}
	for _, org := range slices.Sorted(maps.Keys(orgs)) {
		list, complete, err := r.search(ctx, org, orgs[org])
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			r.logf("%s: %v", org, err) // the other orgs still get their turn
			for _, p := range orgs[org] {
				ownLine[p.name()] = true
			}
			continue
		}
		if !complete {
			for _, p := range orgs[org] {
				cut[p.name()] = true
			}
		}
		seen := map[string]string{} // key → kind, in this round's searches
		noted := map[string]int{}   // project → issues noted on its first look
		for _, f := range list {
			seen[f.key] = f.kind
			issues[f.p.name()]++
			switch {
			case r.st.Projects[f.p.name()].IsZero():
				// The first look: what is there now is old news.
				r.st.Noted[f.key] = f.kind
				noted[f.p.name()]++
				r.skipf("%s: there already at the first look; noted, not started", f.name())
			case !r.st.Started[f.key].At.IsZero():
				r.skipf("%s: started already %s", f.name(), r.st.Started[f.key].At.Local().Format("2006-01-02 15:04"))
			case r.st.Noted[f.key] == f.kind:
				r.skipf("%s: there already at the first look", f.name())
			case f.kind == "new" && seenBefore(f.is, r.st.Projects[f.p.name()]):
				// The first look notes only what its search gave, at most
				// searchLimit; an issue ranked lower was there too.
				r.skipf("%s: first seen before the first look", f.name())
			case int(f.is.Count) < r.cfg.MinEvents:
				r.skipf("%s: starts at %d events (min_events)", f.name(), r.cfg.MinEvents)
			default:
				news = append(news, f)
			}
		}
		for _, p := range orgs[org] {
			if !r.st.Projects[p.name()].IsZero() {
				continue
			}
			r.st.Projects[p.name()] = now
			ownLine[p.name()] = true
			if r.dryRun {
				r.logf("%s: not watched yet; the first round notes the %d new or regressed issues there, and starts work on issues after that", p.name(), noted[p.name()])
			} else {
				r.logf("%s: first look, %d new or regressed issues noted; issues from now on start work", p.name(), noted[p.name()])
			}
		}
		// An issue that is no longer new or regressed is forgotten, so it
		// is news when it comes back. Not when a search was cut at its
		// limit: an issue missing from it may still be there.
		if complete {
			for key, kind := range r.st.Noted {
				if strings.HasPrefix(key, org+":") && seen[key] != kind {
					delete(r.st.Noted, key)
				}
			}
		}
	}
	r.forgetGone()

	// The most events first, and at most max_per_day in 24 hours.
	slices.SortStableFunc(news, func(a, b found) int { return int(b.is.Count) - int(a.is.Count) })
	room := r.cfg.MaxPerDay - r.st.startedSince(now.Add(-24*time.Hour))
	for _, f := range news {
		text, ok := startText(f.is)
		if !ok {
			r.tellf(f.key+" bad", "%s: Sentry gave no short ID or link agentctl can start; skipped", f.name())
			continue
		}
		if room <= 0 {
			r.tellf(f.key+" wait", "%s: waits; %d started in the last 24 hours (max_per_day)", f.name(), r.cfg.MaxPerDay)
			continue
		}
		if err := r.start(f, text, now); err != nil {
			return err
		}
		would[f.p.name()]++
		room--
	}

	if r.dryRun {
		// Check always says something, also when there is nothing to
		// start. The watch log stays quiet then.
		for _, p := range r.cfg.Projects {
			if ownLine[p.name()] {
				continue
			}
			n := issues[p.name()]
			count := fmt.Sprintf("%d new or regressed %s", n, plural(n, "issue"))
			if cut[p.name()] {
				// Sentry gave as many as it may: there can be more.
				count = fmt.Sprintf("%d or more new or regressed issues (the search for %s hit Sentry's limit of %d)", n, p.Org, searchLimit)
			}
			line := fmt.Sprintf("%s: %s", p.name(), count)
			if n := would[p.name()]; n > 0 {
				line += fmt.Sprintf(", %d would start", n)
			}
			r.logf("%s", line)
		}
		return nil
	}
	return r.st.save()
}

// search asks Sentry for the new and the regressed issues of the org's
// projects. complete is false when a search gave as many as it may.
func (r *round) search(ctx context.Context, org string, projects []project) (list []found, complete bool, err error) {
	bySlug := map[string]project{}
	for _, p := range projects {
		bySlug[p.Slug] = p
	}
	complete = true
	have := map[string]bool{}
	for _, kind := range kinds {
		issues, err := r.w.issues(ctx, r.cfg.CLI, org, kind, projects, searchLimit)
		if err != nil {
			return nil, false, err
		}
		if len(issues) >= searchLimit {
			complete = false
		}
		for _, is := range issues {
			p, ok := bySlug[is.Project.Slug]
			key := issueKey(org, is.ID)
			if !ok || !numericRe.MatchString(is.ID) || have[key] {
				continue
			}
			have[key] = true
			list = append(list, found{key: key, kind: kind, p: p, is: is})
		}
	}
	return list, complete, nil
}

// forgetGone drops what it keeps about projects no longer in the config,
// so a project put back gets a first look again. The issues it started
// stay: it never starts one twice.
func (r *round) forgetGone() {
	inConfig := map[string]bool{}
	orgs := map[string]bool{}
	for _, p := range r.cfg.Projects {
		inConfig[p.name()] = true
		orgs[p.Org] = true
	}
	for name := range r.st.Projects {
		if !inConfig[name] {
			delete(r.st.Projects, name)
		}
	}
	for key := range r.st.Noted {
		if org, _, _ := strings.Cut(key, ":"); !orgs[org] {
			delete(r.st.Noted, key)
		}
	}
}

// start prints the start of one agent on the issue.
func (r *round) start(f found, text string, now time.Time) error {
	// A label is at most 200 bytes; both of these are shorter.
	label := firstNonEmpty(cleanShortID(f.is.ShortID), f.is.ID)
	s := start{
		Start:  text,
		Key:    "sentry " + f.key,
		Repo:   f.p.Repo,
		Ship:   r.cfg.Ship,
		Labels: map[string]string{"sentry": label},
	}
	if r.dryRun {
		r.logf("%s: would start an agent in %s: %s", f.name(), f.p.Repo, text)
		return nil
	}
	r.logf("%s: start an agent in %s", f.name(), f.p.Repo)
	if err := r.out.Encode(s); err != nil {
		return fmt.Errorf("%w: %v", errOutput, err)
	}
	r.st.Started[f.key] = startedIssue{At: now, ShortID: cleanShortID(f.is.ShortID), Repo: f.p.Repo, Kind: f.kind}
	delete(r.st.Noted, f.key)
	return nil
}

var (
	numericRe = regexp.MustCompile(`^[0-9]{1,20}$`)
	// shortIDRe is a Sentry short ID that agentctl reads as one: the
	// project in capitals, then a suffix (MYAPP-WEB-3A).
	shortIDRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*(-[A-Z0-9_]+)*-[A-Z0-9]+$`)
	// linearLikeRe is a short ID agentctl may also take for a Linear
	// issue (MYAPP-12): the agent would look in Linear first.
	linearLikeRe = regexp.MustCompile(`^[A-Z][A-Z0-9]{0,9}-[0-9]+$`)
	// permalinkRe is the link to an issue, which agentctl takes as Sentry
	// when the host has "sentry" in it.
	permalinkRe = regexp.MustCompile(`^https://[a-z0-9.-]*sentry[a-z0-9.-]*(:[0-9]+)?/(organizations/[a-z0-9_-]+/)?issues/([0-9]+)/?$`)
)

// seenBefore says if Sentry first saw the issue before t.
func seenBefore(is issue, t time.Time) bool {
	first, ok := is.firstSeen()
	return ok && first.Before(t)
}

// cleanShortID is the short ID in capitals, or "" when it is not one.
func cleanShortID(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	if len(s) > 100 || !shortIDRe.MatchString(s) {
		return ""
	}
	return s
}

// startText is what to start: the short ID, as you would type it, or the
// issue's link when agentctl could read the ID as a Linear issue. Both come
// from Sentry, and are checked, as they go on agentctl's command line.
func startText(is issue) (string, bool) {
	if id := cleanShortID(is.ShortID); id != "" && !linearLikeRe.MatchString(id) {
		return id, true
	}
	if m := permalinkRe.FindStringSubmatch(is.Permalink); m != nil && m[3] == is.ID {
		if _, err := url.Parse(is.Permalink); err == nil {
			return is.Permalink, true
		}
	}
	return "", false
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}

func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Cut on a rune, not in the middle of one.
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
