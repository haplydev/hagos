package main

// A prompt you type again becomes a loop. When you start the same prompt
// (or almost the same) in a repo for the third time in a week, the watch
// service asks if it should be a loop. hagos loop suggest lists those
// prompts, and makes the loop from one: you pick how often, and Claude or
// Antigravity writes the template from the prompt, as loop add does from
// what you say the loop should do. All from the event log's started
// events.

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/loop"
	"github.com/haplydev/hagos/internal/phone"
)

const (
	repeatTimes  = 3                   // starts of the same prompt that make it a loop
	repeatWindow = 7 * 24 * time.Hour  // in this time
	repeatQuiet  = 30 * 24 * time.Hour // a prompt you were asked about is not asked about again for this long
	repeatWords  = 3                   // a prompt with fewer words than this (not counting small words) is never "the same task"
	// Two prompts are the same when this share of their words (of all
	// the words in either) is in both.
	repeatShare = 0.8
)

// smallWords say little about what a prompt asks for: "review this
// library" and "review the library" are the same prompt.
var smallWords = map[string]bool{"a": true, "an": true, "the": true, "this": true, "that": true, "these": true,
	"those": true, "of": true, "to": true, "in": true, "on": true, "for": true, "and": true, "or": true, "is": true,
	"it": true, "its": true, "with": true, "at": true, "by": true, "from": true, "as": true, "be": true, "our": true,
	"my": true, "your": true, "we": true, "i": true, "me": true, "you": true, "please": true}

// promptWords are the words of a prompt, in lower case, without
// punctuation and small words, each once.
func promptWords(s string) map[string]bool {
	words := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if !smallWords[w] {
			words[w] = true
		}
	}
	return words
}

// samePrompt says if a and b are the same prompt, or almost: most of
// their words are the same.
func samePrompt(a, b string) bool {
	wa, wb := promptWords(a), promptWords(b)
	if len(wa) < repeatWords || len(wb) < repeatWords {
		return false
	}
	both := 0
	for w := range wa {
		if wb[w] {
			both++
		}
	}
	return float64(both) >= repeatShare*float64(len(wa)+len(wb)-both)
}

// handPrompt says if ev is the start of a prompt a person typed: not an
// issue or a link, not a loop's run, a plugin's work, a variant, or work
// an agent started (a fanout's too).
func handPrompt(ev pluginEvent) bool {
	if ev.Type != "started" || ev.Task == nil || ev.Task.Kind != "prompt" || strings.TrimSpace(ev.Task.Text) == "" {
		return false
	}
	for _, label := range []string{loop.LabelKey, "plugin", variantsLabel, parentLabel} {
		if ev.Task.Labels[label] != "" {
			return false
		}
	}
	return true
}

// promptRepeat is a prompt started more than once in a repo.
type promptRepeat struct {
	Repo   string      `json:"repo"`   // owner/name, else the repo's folder name
	Prompt string      `json:"prompt"` // as at the last start
	ID     string      `json:"id"`     // the last start's event: hagos loop suggest <id>
	Starts []time.Time `json:"starts"` // oldest first
	ids    []string
}

// promptRepeats groups the starts of hand typed prompts in evs (oldest
// first) by repo and prompt. A worktree counts once. The groups come in
// the order of their last start.
func promptRepeats(evs []pluginEvent) []promptRepeat {
	var out []promptRepeat
	seen := map[string]bool{}
	for _, ev := range evs {
		key := ev.Machine + "|" + ev.Repo + "|" + ev.Worktree
		if !handPrompt(ev) || seen[key] {
			continue
		}
		seen[key] = true
		i := slices.IndexFunc(out, func(g promptRepeat) bool { return g.Repo == ev.Repo && samePrompt(g.Prompt, ev.Task.Text) })
		if i < 0 {
			out = append(out, promptRepeat{Repo: ev.Repo})
			i = len(out) - 1
		}
		g := &out[i]
		g.Prompt, g.ID = ev.Task.Text, ev.ID
		g.Starts = append(g.Starts, ev.At)
		g.ids = append(g.ids, ev.ID)
	}
	slices.SortStableFunc(out, func(a, b promptRepeat) int { return a.Starts[len(a.Starts)-1].Compare(b.Starts[len(b.Starts)-1]) })
	return out
}

// readStarts is the started events after the cursor time, oldest first.
func readStarts(after int64) ([]pluginEvent, error) {
	db, err := eventLogDB()
	if db == nil {
		return nil, err
	}
	// The JSON is json.Marshal's, so the type is written just so; the
	// LIKE keeps from reading every other event.
	rows, err := db.Query(`SELECT event FROM events WHERE at > ? AND event LIKE '%"type":"started"%' ORDER BY at, seq`, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pluginEvent
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var ev pluginEvent
		if json.Unmarshal([]byte(data), &ev) == nil && ev.Type == "started" {
			out = append(out, ev)
		}
	}
	return out, rows.Err()
}

// eventByID is the event with that id in the event log.
func eventByID(id string) (pluginEvent, error) {
	var ev pluginEvent
	db, err := eventLogDB()
	if db == nil {
		return ev, err
	}
	var data string
	err = db.QueryRow(`SELECT event FROM events WHERE id = ?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return ev, fmt.Errorf("no event %s in the event log (hagos loop suggest lists the prompts you started again)", id)
	}
	if err != nil {
		return ev, err
	}
	return ev, json.Unmarshal([]byte(data), &ev)
}

// --- asking once ---

// loopOffer is a prompt you were asked about, in loop-offers.json.
type loopOffer struct {
	Repo   string    `json:"repo"`
	Prompt string    `json:"prompt"`
	At     time.Time `json:"at"`
}

func loopOffersFile() string { return filepath.Join(config.StateDir(), "loop-offers.json") }

func loadLoopOffers() []loopOffer {
	var offers []loopOffer
	if data, err := os.ReadFile(loopOffersFile()); err == nil {
		_ = json.Unmarshal(data, &offers)
	}
	return offers
}

// offerLoopNotify shows the notification; tests replace it.
var offerLoopNotify = func(title, body, macBody, appPath string) {
	phone.NotifyURL(title, body, appPath)
	emitEvent(pluginEvent{Type: "notify", Title: title, Body: body})
	printNotice(title, macBody)
	showNotice(title, macBody, "Glass", "hagos-loop-offer", nil)
}

// offerLoops asks, for each started event in evs that is the third start
// of the same prompt in a week, if it should be a loop. Each prompt is
// asked about once in repeatQuiet. evs are in the event log already.
// Only this machine's starts: the loop is made from the repo here, and
// the machine where the work started asks (a hub does not ask for its
// nodes too).
func offerLoops(evs []pluginEvent, now time.Time) {
	mine := func(ev pluginEvent) bool { return handPrompt(ev) && ev.Machine == fleet.LocalName() }
	if !slices.ContainsFunc(evs, mine) {
		return
	}
	starts, err := readStarts(now.Add(-repeatWindow).UnixNano())
	if err != nil {
		logf("loop offer: %v", err)
		return
	}
	offers := slices.DeleteFunc(loadLoopOffers(), func(o loopOffer) bool { return now.Sub(o.At) > repeatQuiet })
	var asked []promptRepeat
	for _, g := range promptRepeats(starts) {
		fresh := slices.ContainsFunc(evs, func(ev pluginEvent) bool { return mine(ev) && slices.Contains(g.ids, ev.ID) })
		if !fresh || len(g.Starts) < repeatTimes || slices.ContainsFunc(offers, func(o loopOffer) bool {
			return o.Repo == g.Repo && samePrompt(o.Prompt, g.Prompt)
		}) {
			continue
		}
		offers = append(offers, loopOffer{Repo: g.Repo, Prompt: g.Prompt, At: now})
		asked = append(asked, g)
	}
	if len(asked) == 0 {
		return
	}
	// Kept before asking: a watch that stops now does not ask again. Only
	// for you to read: it has your prompts.
	data, _ := json.Marshal(offers)
	if err := config.WriteFileAtomic(loopOffersFile(), data, 0o600); err != nil {
		logf("loop offer: could not keep what was asked: %v", err)
		return
	}
	for _, g := range asked {
		title := fmt.Sprintf("You started this %d times this week", len(g.Starts))
		what := fmt.Sprintf("%q in %s.", config.Truncate(oneLine(g.Prompt), 100), g.Repo)
		offerLoopNotify(title, what+" Make it a loop?", what+" Make it a loop: hagos loop suggest "+g.ID, "#repeat/"+g.ID)
	}
}

// --- hagos loop suggest ---

// suggestDeps writes the template; tests replace it.
var suggestDeps = loopTemplateDeps

// loopSuggest is hagos loop suggest: without an id, the prompts you
// started again in the last week; with one, it makes that prompt a loop.
func (a *app) loopSuggest(args []string) error {
	switch {
	case len(args) == 0:
		return a.listRepeats()
	case len(args) > 2:
		return errors.New("usage: hagos loop suggest [<id> [<name>]]")
	case a.o.output != "":
		return errors.New("-o json is for the list: hagos loop suggest -o json")
	}
	ev, r, err := repeatOf(a.cfg, args[0])
	if err != nil {
		return err
	}
	if !interactive() {
		return errors.New("hagos loop suggest <id> asks how often and shows the draft: run it in a terminal")
	}
	in := bufio.NewReader(os.Stdin)
	fmt.Printf("%s in %s.\nHow often should it run?\n", config.Truncate(fmt.Sprintf("%q", oneLine(ev.Task.Text)), 200), r.Name)
	for i, label := range loop.OftenLabels {
		fmt.Printf("  %d) %s\n", i+1, label)
	}
	fmt.Print("> ")
	line, _ := in.ReadString('\n')
	n, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || n < 1 || n > len(loop.OftenChoices) {
		return errors.New("nothing changed")
	}
	name := ""
	if len(args) == 2 {
		name = args[1]
	}
	if name == "" {
		def := loopNameFor(ev.Task.Text)
		fmt.Printf("Name of the loop [%s]: ", def)
		line, _ := in.ReadString('\n')
		name = config.FirstNonEmpty(strings.TrimSpace(line), def)
	}
	deps := suggestDeps()
	if err := loop.CheckNew(r, name, deps.HelperHarness); err != nil {
		return err
	}
	often, err := loop.NewOften(r, name, loop.OftenChoices[n-1], ev.At.Local())
	if err != nil {
		return err
	}
	text, err := loop.DraftTemplate(context.Background(), r, name, strings.TrimSpace(ev.Task.Text), often, loop.Agent{}, os.Stdout, deps)
	if err != nil {
		return err
	}
	fmt.Printf("\nDraft for %s:\n\n%s\n\nWrite it and turn it on for %s (%s)? [Y/n] ", config.Tilde(loop.TemplatePath(name)), config.Indent(text), r.Name, often.Label())
	line, _ = in.ReadString('\n')
	if yes := strings.ToLower(strings.TrimSpace(line)); yes != "" && yes != "y" && yes != "yes" {
		return errors.New("nothing changed")
	}
	path, err := loop.SaveTemplate(name, text)
	if err != nil {
		return err
	}
	msg, err := loop.Turn(r, name, true, false)
	if err != nil {
		// The template is new, and of no use without the loop.
		_ = os.Remove(path)
		return err
	}
	fmt.Println(msg)
	return nil
}

// loopRepeat is the prompt whose start id is, for the phone's New loop
// sheet.
func loopRepeat(cfg config.Config, id string) (phone.LoopRepeat, error) {
	ev, r, err := repeatOf(cfg, id)
	if err != nil {
		return phone.LoopRepeat{}, err
	}
	return phone.LoopRepeat{Repo: r.Name, Name: loopNameFor(ev.Task.Text), Prompt: strings.TrimSpace(ev.Task.Text), At: ev.At}, nil
}

// repeatOf is the start of a prompt you typed with event id, and its repo
// here.
func repeatOf(cfg config.Config, id string) (pluginEvent, *git.Repo, error) {
	ev, err := eventByID(id)
	if err != nil {
		return ev, nil, err
	}
	if !handPrompt(ev) {
		return ev, nil, fmt.Errorf("%s is not the start of a prompt you typed", id)
	}
	r, err := repoOfEvent(cfg, ev.Repo)
	return ev, r, err
}

// loopNameFor is a name for a loop made from prompt: its first words.
func loopNameFor(prompt string) string {
	words := strings.Fields(prompt)
	return config.FirstNonEmpty(config.Slugify(strings.Join(words[:min(4, len(words))], " "), 30), "repeat")
}

// repoOfEvent is the repo here that an event's repo (owner/name, or the
// folder name) is.
func repoOfEvent(cfg config.Config, repo string) (*git.Repo, error) {
	repos := config.WorkRepos(cfg)
	for _, kr := range repos {
		if kr.Name == repo {
			return git.Find(kr.Path)
		}
	}
	if strings.Contains(repo, "/") {
		for _, kr := range repos {
			if origin, err := git.RunCtx(kr.Path, "remote", "get-url", "origin"); err == nil && git.GitHubSlug(origin) == repo {
				return git.Find(kr.Path)
			}
		}
	}
	return nil, fmt.Errorf("%s is not a repo on this machine (looked in %s)", repo, strings.Join(cfg.ReposDirs, ", "))
}

// listRepeats prints the prompts you started more than once in the
// last week, the most recent first.
func (a *app) listRepeats() error {
	starts, err := readStarts(time.Now().Add(-repeatWindow).UnixNano())
	if err != nil {
		return err
	}
	groups := slices.DeleteFunc(promptRepeats(starts), func(g promptRepeat) bool { return len(g.Starts) < 2 })
	slices.Reverse(groups)
	if a.o.output == "json" {
		if groups == nil {
			groups = []promptRepeat{}
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"prompts": groups})
	}
	if a.o.output != "" {
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	}
	if len(groups) == 0 {
		fmt.Println("You started no prompt twice in the last week.")
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "REPO\tSTARTS\tPROMPT\tID")
	for _, g := range groups {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\n", g.Repo, len(g.Starts), config.Truncate(oneLine(g.Prompt), 60), g.ID)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Println("\nMake one a loop: hagos loop suggest <id>")
	return nil
}
