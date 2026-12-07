package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

//go:embed prompt.md
var agentPrompt string

// runURLPrefix starts the link of a broken check, which the plugin's own
// resolve turns into the agent's context.
const runURLPrefix = "https://agentctl.invalid/smoke/"

// retryAfter is how long a failed check waits before it checks again: one
// failure may be a page that was still starting.
var retryAfter = time.Minute

// watchEvery is how often the watch looks for a check that is due.
var watchEvery = 5 * time.Second

var errOutput = errors.New("agentctl stopped reading")

// line is one line for agentctl's watch service.
type line struct {
	Start  string            `json:"start,omitempty"`
	Key    string            `json:"key,omitempty"`
	Repo   string            `json:"repo,omitempty"`
	Ship   bool              `json:"ship,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
	Notify *notification     `json:"notify,omitempty"`
}

type notification struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Page  string `json:"page,omitempty"`
}

// watch runs the checks when they are due, one at a time, until ctx ends.
func watch(ctx context.Context, w *world, cfg config, out, log io.Writer) error {
	var names []string
	for _, r := range cfg.Repos {
		names = append(names, r.Name)
	}
	if len(names) == 0 {
		fmt.Fprintln(log, `no repos to check: add [plugins.smoke.repos."owner/name"] with url and pages`)
	} else {
		fmt.Fprintf(log, "checks %s %s after a deploy\n", strings.Join(names, ", "), cfg.Wait)
	}
	if s, err := read(); err == nil {
		writePages(s, "")
	}
	enc := json.NewEncoder(out)
	for {
		if err := tick(ctx, w, cfg, enc, log); err != nil {
			if errors.Is(err, errOutput) {
				return err
			}
			if ctx.Err() != nil {
				return nil
			}
			fmt.Fprintln(log, err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(watchEvery):
		}
	}
}

// tick runs the check that is due first, if one is.
func tick(ctx context.Context, w *world, cfg config, out *json.Encoder, log io.Writer) error {
	s, err := read()
	if err != nil {
		return err
	}
	now := w.now()
	var due *check
	for _, c := range s.Checks {
		if c.State == stateWaiting && !c.Due.After(now) && (due == nil || c.Due.Before(due.Due)) {
			due = c
		}
	}
	if due == nil {
		return nil
	}
	rc, ok := cfg.repo(due.Repo)
	if !ok {
		return update(func(s *state) error {
			if c := s.find(due.ID); c != nil && c.State == stateWaiting {
				c.State, c.Problem = stateSkipped, "the repo is no longer in [plugins.smoke]"
			}
			return nil
		})
	}
	fmt.Fprintf(log, "%s: checking %d pages of %s (deploy %s, try %d)\n", due.ID, len(rc.Pages), rc.Name, short(due.Commit), due.Tries+1)
	res := runCheck(ctx, w, cfg, rc, due.ID, due.Commit)
	if ctx.Err() != nil {
		return nil // stopped: the check stays waiting and runs again
	}
	var local repo
	var haveLocal bool
	if res.failed() || res.Problem != "" {
		if repos, err := w.repos(ctx); err == nil {
			local, haveLocal = localRepo(repos, rc.Name)
		} else {
			fmt.Fprintln(log, err)
		}
	}
	var gone []string
	var after *state
	err = update(func(s *state) error {
		c := s.find(due.ID)
		if c == nil {
			return nil
		}
		c.Pages, c.Command, c.Problem, c.Checked = res.Pages, res.Command, res.Problem, w.now()
		c.Tries++
		if c.State != stateWaiting {
			return nil // a newer deploy came while it ran: what it saw is old
		}
		if err := settle(s, c, cfg, local, haveLocal, out, log, w.now()); err != nil {
			return err
		}
		gone = s.prune(w.now())
		after = s
		return nil
	})
	removePages(gone)
	if after != nil {
		writePages(after, due.ID)
	}
	return err
}

// settle decides what a try means: fine, try again, or broken. A broken
// check starts an agent, unless one works on the same target already.
func settle(s *state, c *check, cfg config, local repo, haveLocal bool, out *json.Encoder, log io.Writer, now time.Time) error {
	switch {
	case c.Problem != "" && c.Tries < 2:
		c.Due = now.Add(retryAfter)
		fmt.Fprintf(log, "%s: could not check: %s (tries again in %s)\n", c.ID, c.Problem, retryAfter)
		return nil
	case c.Problem != "":
		c.State = stateError
		fmt.Fprintf(log, "%s: could not check: %s\n", c.ID, c.Problem)
		return emit(out, line{Notify: &notification{Title: "Smoke could not check " + c.Repo, Body: c.Problem + "\nagentctl plugin smoke doctor says more.", Page: c.ID + "/"}})
	case !c.failed():
		c.State = stateOK
		fmt.Fprintf(log, "%s: all %d pages fine\n", c.ID, len(c.Pages))
		if cfg.NotifyOK {
			return emit(out, line{Notify: &notification{Title: fmt.Sprintf("%s works after the deploy", c.Repo), Body: fmt.Sprintf("%d pages fine on %s.", len(c.Pages), c.Env), Page: c.ID + "/"}})
		}
		return nil
	case c.Tries < 2:
		c.Due = now.Add(retryAfter)
		fmt.Fprintf(log, "%s: %s; checks again in %s\n", c.ID, oneLine(c.summary(), 300), retryAfter)
		return nil
	}
	body := c.summary()
	if a, ok := s.Agents[c.target()]; ok && a.Check != c.ID {
		c.Waits = a.Check
		body += "\nThe agent from " + a.Check + " still works on it."
	} else if !haveLocal {
		body += "\nagentctl has no checkout of " + c.Repo + ", so no agent starts."
	} else {
		if err := emit(out, line{Start: runURLPrefix + c.ID, Key: "smoke " + c.ID, Repo: local.Name, Ship: cfg.Ship, Labels: map[string]string{"smoke": c.ID}}); err != nil {
			return err
		}
		c.Agent, c.Local = true, local.Name
		s.Agents[c.target()] = openAgent{Check: c.ID, At: now}
		body += "\nAn agent works on it."
	}
	c.State = stateBroken
	fmt.Fprintf(log, "%s: broken: %s\n", c.ID, oneLine(body, 500))
	return emit(out, line{Notify: &notification{Title: fmt.Sprintf("%s: the deploy broke %s", c.Repo, c.brokenWhat()), Body: body, Page: c.ID + "/"}})
}

func emit(out *json.Encoder, l line) error {
	if err := out.Encode(l); err != nil {
		return fmt.Errorf("%w: %v", errOutput, err)
	}
	return nil
}

// result is what one try saw.
type result struct {
	Pages   []pageResult
	Command *commandResult
	Problem string
}

func (r result) failed() bool {
	c := check{Pages: r.Pages, Command: r.Command}
	return c.failed()
}

// runCheck opens the pages of rc, and runs its command.
func runCheck(ctx context.Context, w *world, cfg config, rc repoConfig, id, commit string) result {
	var res result
	bin, err := w.findBrowser(cfg.Browser)
	if err != nil {
		res.Problem = err.Error()
		return res
	}
	var urls []string
	for _, p := range rc.Pages {
		urls = append(urls, rc.pageURL(p))
	}
	dir := filepath.Join(pagesDir(), id)
	if err := mkdir(dir); err != nil {
		res.Problem = err.Error()
		return res
	}
	pages, err := w.browse(ctx, bin, urls, dir, rc.Ignore)
	if err != nil && len(pages) == 0 {
		res.Problem = err.Error()
		return res
	}
	for i := range pages {
		if i < len(rc.Pages) {
			pages[i].Path = rc.Pages[i]
		}
		judge(&pages[i], rc)
	}
	res.Pages = pages
	if rc.Command != "" {
		// A command that cannot run says nothing about the app: it is
		// noted, and the pages decide.
		repos, err := w.repos(ctx)
		local, ok := localRepo(repos, rc.Name)
		switch {
		case err != nil:
			res.Command = &commandResult{Command: rc.Command, Output: "not run: " + err.Error()}
			return res
		case !ok:
			res.Command = &commandResult{Command: rc.Command, Output: "not run: agentctl has no checkout of " + rc.Name + " to run it in"}
			return res
		}
		cr := w.command(ctx, local.Path, rc.Command, []string{"SMOKE_URL=" + rc.URL, "SMOKE_COMMIT=" + commit, "SMOKE_ENV=" + rc.Env, "SMOKE_REPO=" + rc.Name})
		res.Command = &cr
	}
	return res
}

// judge drops the errors the config ignores, and says why the page
// failed: no answer, an error status, or errors left.
func judge(p *pageResult, rc repoConfig) {
	var errs []string
	for _, e := range p.Errors {
		if !slices.ContainsFunc(rc.Ignore, func(re *regexp.Regexp) bool { return re.MatchString(e) }) {
			errs = append(errs, e)
		}
	}
	p.Errors = errs
	switch {
	case p.Problem != "":
	case p.Status >= 400:
		p.Problem = fmt.Sprintf("answered %d", p.Status)
	case len(errs) == 1:
		p.Problem = "1 console error"
	case len(errs) > 1:
		p.Problem = fmt.Sprintf("%d console errors", len(errs))
	}
}

// summary is what failed, a line per page, for a notification.
func (c *check) summary() string {
	if c.Problem != "" {
		return c.Problem
	}
	var lines []string
	for _, p := range c.Pages {
		if p.Problem == "" {
			continue
		}
		l := p.Path + ": " + p.Problem
		if len(p.Errors) > 0 {
			l += ": " + oneLine(p.Errors[0], 200)
		}
		lines = append(lines, l)
	}
	if c.Command != nil && c.Command.Problem != "" {
		lines = append(lines, "the command "+c.Command.Problem)
	}
	return strings.Join(lines, "\n")
}

// brokenWhat is the failing pages in a few words, from the config.
func (c *check) brokenWhat() string {
	var paths []string
	for _, p := range c.Pages {
		if p.Problem != "" {
			paths = append(paths, p.Path)
		}
	}
	if c.Command != nil && c.Command.Problem != "" {
		paths = append(paths, "the command")
	}
	switch {
	case len(paths) == 0:
		return "nothing"
	case len(paths) > 3:
		return fmt.Sprintf("%s and %d more", strings.Join(paths[:2], ", "), len(paths)-2)
	}
	return strings.Join(paths, ", ")
}

// checkNow checks a repo's pages at once and prints what it saw. It keeps
// nothing and starts nothing.
func checkNow(ctx context.Context, w *world, cfg config, name string, out io.Writer) error {
	rc, ok := cfg.repo(name)
	if !ok {
		var names []string
		for _, r := range cfg.Repos {
			names = append(names, r.Name)
		}
		if len(names) == 0 {
			return fmt.Errorf(`no repos in [plugins.smoke]: add [plugins.smoke.repos."%s"] with url and pages`, name)
		}
		return fmt.Errorf("%s is not in [plugins.smoke]; these are: %s", name, strings.Join(names, ", "))
	}
	// One folder for these: they are not kept.
	id := "now"
	_ = os.RemoveAll(filepath.Join(pagesDir(), id))
	res := runCheck(ctx, w, cfg, rc, id, "")
	c := &check{ID: id, Repo: rc.Name, Env: rc.Env, Pages: res.Pages, Command: res.Command, Problem: res.Problem}
	printCheck(out, c, filepath.Join(pagesDir(), id))
	if c.Problem != "" || c.failed() {
		return errors.New("the check failed")
	}
	return nil
}

func printCheck(out io.Writer, c *check, dir string) {
	if c.Problem != "" {
		fmt.Fprintf(out, "could not check: %s\n", c.Problem)
	}
	for _, p := range c.Pages {
		state := "ok"
		if p.Problem != "" {
			state = p.Problem
		}
		fmt.Fprintf(out, "%s  %s  (%s, %s)\n", p.URL, state, statusText(p.Status), p.Took)
		for _, e := range p.Errors {
			fmt.Fprintf(out, "    %s\n", oneLine(e, 300))
		}
	}
	if cr := c.Command; cr != nil {
		state := "ok"
		if cr.Problem != "" {
			state = cr.Problem
		}
		fmt.Fprintf(out, "command %q  %s  (%s)\n", cr.Command, state, cr.Took)
		if cr.Problem != "" && cr.Output != "" {
			lines := strings.Split(strings.TrimRight(cr.Output, "\n"), "\n")
			for _, l := range lines[max(0, len(lines)-20):] {
				fmt.Fprintf(out, "    %s\n", oneLine(l, 300))
			}
		}
	}
	if len(c.Pages) > 0 {
		fmt.Fprintf(out, "screenshots: %s\n", dir)
	}
}

func statusText(n int) string {
	if n == 0 {
		return "no status"
	}
	return fmt.Sprint(n)
}

// list prints the last checks.
func list(out io.Writer) error {
	s, err := read()
	if err != nil {
		return err
	}
	if len(s.Checks) == 0 {
		fmt.Fprintln(out, "no checks yet")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CHECK\tDEPLOYED\tCOMMIT\tSTATE\tWHAT")
	checks := s.Checks[max(0, len(s.Checks)-30):]
	for _, c := range slices.Backward(checks) {
		what := ""
		switch {
		case c.State == stateBroken:
			what = c.brokenWhat()
			if c.Agent {
				what += " (agent started)"
			} else if c.Waits != "" {
				what += " (agent of " + c.Waits + ")"
			}
		case c.State == stateWaiting && c.Tries > 0:
			what = "failed once, checks again " + c.Due.Local().Format("15:04:05")
		case c.State == stateWaiting:
			what = "checks " + c.Due.Local().Format("15:04:05")
		case c.Problem != "":
			what = c.Problem
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", c.ID, c.At.Local().Format("Jan 2 15:04"), short(c.Commit), c.State, oneLine(what, 120))
	}
	return tw.Flush()
}
