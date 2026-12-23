package main

import (
	"bufio"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/workstream"
)

// Which repos a new workstream gets (#363). Hagos guesses from the goal, the
// repo you are in, and the repos that went together before. You get the guess
// as a list with ticks, and change it. There are no groups to keep up to
// date: the memory is the old workstreams, and the work agents started in
// other repos (the event log).

const (
	pastWindow = 180 * 24 * time.Hour // how far back the event log is read
	// An agent that started work in more repos than this did the same
	// thing in many, which says nothing about which go together.
	pastMaxRepos = 8
	// Each issue ID in the goal reads the config of every repo.
	goalMaxIDs = 5
)

// repoGuess is a repo in the list.
type repoGuess struct {
	repo   config.KnownRepo
	ticked bool
	why    string // "" when Hagos knows nothing about it for this goal
}

// startRepos are the repos a new workstream starts with: --repos, --like, or
// what you tick. dropped are the ones Hagos had ticked and you did not take.
func (a *app) startRepos(db *sql.DB, goal string) (repos, dropped []workstream.Repo, err error) {
	if a.o.repos != "" || a.o.like != "" {
		if repos, err = a.workstreamRepos(strings.Split(a.o.repos, ",")); err != nil {
			return nil, nil, err
		}
		if a.o.like != "" {
			more, err := a.reposLike(db, a.o.like)
			if err != nil {
				return nil, nil, err
			}
			repos = append(repos, more...)
		}
		if a.o.goNow && len(repos) == 0 {
			return nil, nil, errors.New("--go lets the lead start work at once, so say where: --repos a,b")
		}
		return repos, nil, nil
	}

	if a.o.goNow && !attended() {
		return nil, nil, errors.New("--go lets the lead start work at once, so say where: --repos a,b")
	}
	guesses, err := a.guessRepos(db, goal)
	if err != nil {
		return nil, nil, err
	}
	picked, err := a.pickRepos(goal, guesses)
	if err != nil {
		return nil, nil, err
	}
	if a.o.goNow && len(picked) == 0 {
		return nil, nil, errors.New("--go lets the lead start work at once, so tick a repo, or give --repos a,b")
	}

	var yes, no []config.KnownRepo
	for i, g := range guesses {
		if slices.Contains(picked, i) {
			yes = append(yes, g.repo)
		} else if g.ticked {
			no = append(no, g.repo)
		}
	}
	return streamRepos(yes), streamRepos(no), nil
}

func streamRepos(repos []config.KnownRepo) []workstream.Repo {
	return eachRepo(repos, func(kr config.KnownRepo) workstream.Repo { return streamRepo(kr.Name, kr.Path) })
}

// reposLike are the repos of the workstream called name, as they are now.
func (a *app) reposLike(db *sql.DB, name string) ([]workstream.Repo, error) {
	w, err := workstream.Get(db, name)
	if err != nil {
		return nil, err
	}
	book := newRepoBook(config.WorkRepos(a.cfg))

	var repos, gone []workstream.Repo
	for _, r := range w.Repos {
		if i := book.find(r); i >= 0 {
			repos = append(repos, streamRepo(book.repos[i].Name, book.repos[i].Path))
		} else if r.Path == "" {
			repos = append(repos, r) // only another machine has it
		} else {
			gone = append(gone, r)
		}
	}
	if len(repos) == 0 {
		return nil, fmt.Errorf("%s has no repos that are here now (%s). Name them with --repos a,b", name, config.OrDash(workstream.Names(w.Repos)))
	}
	if len(gone) > 0 {
		fmt.Printf("Not here any more, so left out: %s\n", workstream.Names(gone))
	}
	return repos, nil
}

// --- the guess ---

// guessRepos are all repos Hagos knows, the likely ones first and ticked.
func (a *app) guessRepos(db *sql.DB, goal string) ([]repoGuess, error) {
	book := newRepoBook(config.WorkRepos(a.cfg))
	past, err := pastWorks(db, book, time.Now())
	if err != nil {
		return nil, err
	}

	var top []repoGuess
	known := map[int]bool{}
	add := func(i int, ticked bool, why string) {
		if i >= 0 && !known[i] {
			known[i] = true
			top = append(top, repoGuess{repo: book.repos[i], ticked: ticked, why: why})
		}
	}

	var seeds []int // what the goal is about for sure
	for _, i := range book.namedIn(goal) {
		add(i, true, "named in the goal")
		seeds = append(seeds, i)
	}
	if a.r != nil {
		here := slices.IndexFunc(book.repos, func(kr config.KnownRepo) bool { return config.SamePath(kr.Path, a.r.Primary) })
		if here >= 0 && !known[here] {
			if p := lastWith(past, here); p != nil && slices.Contains(p.unused, here) {
				add(here, false, "you are in it, but did not use it in "+p.title())
			} else {
				add(here, true, "you are in it")
				seeds = append(seeds, here)
			}
		}
	}

	for _, p := range past {
		with := slices.IndexFunc(seeds, func(i int) bool { return slices.Contains(p.used, i) })
		var why string
		switch {
		case with >= 0:
			why = "with " + book.repos[seeds[with]].Name + " in " + p.title()
		case samePrompt(goal, p.goal):
			why = "in " + p.title() + ", a goal like this one"
		default:
			continue
		}
		for _, i := range p.used {
			// You chose a workstream's repos. An agent that needed another
			// repo once may never need it again.
			add(i, !p.byAgent || with < 0 || timesWith(past, seeds, i) > 1, why)
		}
		for _, i := range p.unused {
			add(i, false, "not used in "+p.title())
		}
	}

	slices.SortStableFunc(top, func(x, y repoGuess) int {
		switch {
		case x.ticked == y.ticked:
			return 0
		case x.ticked:
			return -1
		}
		return 1
	})
	for i, kr := range book.repos {
		if !known[i] {
			top = append(top, repoGuess{repo: kr})
		}
	}
	return top, nil
}

// pastWork is work that went over more repos before. The repos are places in
// the repoBook.
type pastWork struct {
	goal         string
	at           time.Time
	used, unused []int
	byAgent      bool // an agent started it in the other repos, not a workstream
}

func (p pastWork) title() string {
	return fmt.Sprintf("%q (%s)", config.Truncate(termSafe(oneLine(p.goal)), 40), p.at.Local().Format("Jan 2"))
}

// lastWith is the newest work that says something about repo i, or nil.
func lastWith(past []pastWork, i int) *pastWork {
	for n, p := range past {
		if slices.Contains(p.used, i) || slices.Contains(p.unused, i) {
			return &past[n]
		}
	}
	return nil
}

// timesWith counts the work that was in repo i and in one of seeds.
func timesWith(past []pastWork, seeds []int, i int) int {
	n := 0
	for _, p := range past {
		if slices.Contains(p.used, i) && slices.ContainsFunc(seeds, func(s int) bool { return slices.Contains(p.used, s) }) {
			n++
		}
	}
	return n
}

// pastWorks is what is remembered, the newest first: the workstreams, and
// the agents that started work in other repos.
func pastWorks(db *sql.DB, book *repoBook, now time.Time) ([]pastWork, error) {
	streams, err := workstream.List(db, true)
	if err != nil {
		return nil, err
	}
	var past []pastWork
	for _, w := range streams {
		if w.Forgotten {
			continue
		}
		used, unused := w.Used()
		p := pastWork{goal: w.Goal, at: w.Created, used: book.findAll(used), unused: book.findAll(unused)}
		if !w.Ended.IsZero() {
			p.at = w.Ended
		}
		past = append(past, p)
	}

	starts, err := readStarts(now.Add(-pastWindow).UnixNano())
	if err != nil {
		return nil, err
	}
	past = append(past, pastChildren(starts, book)...)
	slices.SortStableFunc(past, func(x, y pastWork) int { return y.at.Compare(x.at) })
	return past, nil
}

// pastChildren finds the agents in starts (the oldest first) that started
// work in other repos. The pieces of a workstream are not in it: that has a
// memory of its own.
func pastChildren(starts []pluginEvent, book *repoBook) []pastWork {
	type family struct {
		work  pastWork
		repos []string // as the events name them
	}
	families := map[string]*family{}
	var order []string
	parents := map[string]pluginEvent{} // by worktree, the last start

	for _, ev := range starts {
		if ev.Worktree != "" {
			parents[ev.Worktree] = ev
		}
		if ev.Task == nil || ev.Task.Labels[parentLabel] == "" || ev.Task.Labels[workstreamLabel] != "" {
			continue
		}
		name := ev.Task.Labels[parentLabel]
		parent := parents[name]
		repo := config.FirstNonEmpty(ev.Task.Labels[parentRepoLabel], parent.Repo) // the label is not in old events
		if repo == "" {
			continue
		}

		key := repo + "|" + name
		f := families[key]
		if f == nil {
			f = &family{work: pastWork{goal: name, byAgent: true}, repos: []string{repo}}
			if parent.Task != nil && strings.TrimSpace(parent.Task.Text) != "" {
				f.work.goal = parent.Task.Text
			}
			families[key] = f
			order = append(order, key)
		}
		f.work.at = ev.At
		if !slices.Contains(f.repos, ev.Repo) {
			f.repos = append(f.repos, ev.Repo)
		}
	}

	var past []pastWork
	for _, key := range order {
		f := families[key]
		if len(f.repos) < 2 || len(f.repos) > pastMaxRepos {
			continue
		}
		var repos []workstream.Repo
		for _, name := range f.repos {
			r := workstream.Repo{Name: name[strings.LastIndex(name, "/")+1:]}
			if strings.Contains(name, "/") {
				r.GitHub = name
			}
			repos = append(repos, r)
		}
		f.work.used = book.findAll(repos)
		past = append(past, f.work)
	}
	return past
}

// --- finding a repo again ---

// repoBook is the repos on this machine, to find one by what was written down
// about it earlier.
type repoBook struct {
	repos []config.KnownRepo
	slugs []string        // owner/name on GitHub, or ""
	roots func() []string // their first commits. Slower, so only when needed
}

func newRepoBook(repos []config.KnownRepo) *repoBook {
	return &repoBook{
		repos: repos,
		slugs: eachRepo(repos, func(kr config.KnownRepo) string { return git.RepoSlug(kr.Path) }),
		roots: sync.OnceValue(func() []string {
			return eachRepo(repos, func(kr config.KnownRepo) string { return git.RootCommit(kr.Path) })
		}),
	}
}

// eachRepo asks git something about each repo, side by side.
func eachRepo[T any](repos []config.KnownRepo, ask func(config.KnownRepo) T) []T {
	out := make([]T, len(repos))
	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for i, kr := range repos {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			out[i] = ask(kr)
		})
	}
	wg.Wait()
	return out
}

// find is the place of r in the book, or -1 when it is not here any more. It
// may have another folder, name or owner now: then its first commit finds it.
func (b *repoBook) find(r workstream.Repo) int {
	if r.Path != "" {
		if i := slices.IndexFunc(b.repos, func(kr config.KnownRepo) bool { return kr.Path == r.Path }); i >= 0 {
			return i
		}
	}
	if i := b.bySlug(r.GitHub); i >= 0 {
		return i
	}
	byName := func(kr config.KnownRepo) bool { return kr.Name == r.Name }
	if r.Root == "" {
		return slices.IndexFunc(b.repos, byName)
	}

	var same []int
	for i, root := range b.roots() {
		if root == r.Root {
			same = append(same, i)
		}
	}
	if len(same) == 1 {
		return same[0]
	}
	for _, i := range same { // a fork has the same first commit
		if byName(b.repos[i]) {
			return i
		}
	}
	return -1
}

func (b *repoBook) findAll(repos []workstream.Repo) []int {
	var out []int
	for _, r := range repos {
		if i := b.find(r); i >= 0 && !slices.Contains(out, i) {
			out = append(out, i)
		}
	}
	return out
}

func (b *repoBook) bySlug(slug string) int {
	if slug == "" {
		return -1
	}
	if i := slices.IndexFunc(b.slugs, func(s string) bool { return strings.EqualFold(s, slug) }); i >= 0 {
		return i
	}
	// One without an origin may still be in a folder like github.com/acme/shop.
	return slices.IndexFunc(b.repos, func(kr config.KnownRepo) bool { return strings.EqualFold(git.OwnerName(kr.Path), slug) })
}

var githubRepoLink = regexp.MustCompile(`(?i)^https?://github\.com/([\w.-]+/[\w.-]+)`)

// namedIn are the repos goal names, in its order: by name, as owner/name or
// owner/name#12, with a link to GitHub, or with an issue ID of the repo.
func (b *repoBook) namedIn(goal string) []int {
	var out []int
	add := func(i int) {
		if i >= 0 && !slices.Contains(out, i) {
			out = append(out, i)
		}
	}

	ids := map[string]bool{}
	for _, word := range strings.FieldsFunc(goal, func(r rune) bool { return r == ',' || strings.ContainsRune(" \t\r\n", r) }) {
		word = strings.Trim(word, "\"'`“”‘’«»()[]{}<>.;:!?*_")
		word = strings.TrimSuffix(strings.TrimSuffix(word, "'s"), "’s")
		if m := githubRepoLink.FindStringSubmatch(word); m != nil {
			add(b.bySlug(strings.TrimSuffix(m[1], ".git")))
			continue
		}
		if slug, _, _ := strings.Cut(word, "#"); strings.Contains(slug, "/") && !strings.Contains(slug, "://") {
			add(b.bySlug(slug))
			continue
		}
		if i := slices.IndexFunc(b.repos, func(kr config.KnownRepo) bool { return strings.EqualFold(kr.Name, word) }); i >= 0 {
			add(i)
			continue
		}

		id := word
		if t, ok := parseURL(word); ok {
			if id = t.ID; t.Kind != "linear" {
				continue
			}
		}
		if !linearLike.MatchString(id) || id != strings.ToUpper(id) || ids[id] || len(ids) == goalMaxIDs {
			continue
		}
		ids[id] = true
		if owners := issueOwners(b.repos, id); len(owners) == 1 {
			add(slices.Index(b.repos, owners[0]))
		}
	}
	return out
}

// --- the list ---

// pickRepos shows the list and gives the places you ticked. Without a person
// at a terminal it takes the ticked ones, and says so.
func (a *app) pickRepos(goal string, guesses []repoGuess) ([]int, error) {
	if !attended() {
		var picked []int
		for i, g := range guesses {
			if g.ticked {
				picked = append(picked, i)
				fmt.Printf("takes %s: %s\n", g.repo.Name, g.why)
			}
		}
		if len(picked) == 0 {
			return nil, errors.New(`which repos? Nothing in the goal or in earlier work says it. Name them: hagos workstream "goal" --repos a,b`)
		}
		return picked, nil
	}
	if len(guesses) == 0 {
		return nil, nil // the lead's plan can name one on another machine
	}

	if fzf, err := exec.LookPath("fzf"); err == nil {
		picked, err := tickInFzf(fzf, goal, guesses)
		if !errors.Is(err, errFzfOld) {
			return picked, err
		}
		fmt.Fprintln(os.Stderr, "This fzf is too old to show the list with ticks, so here it is with numbers.")
	}
	return tickByNumber(os.Stdin, os.Stderr, goal, guesses)
}

var (
	errNoPick = errors.New("no repos picked, so nothing started")
	errFzfOld = errors.New("fzf does not know these options")
)

// guessLines is a line for each guess: the name, a tab, and what is known.
func guessLines(guesses []repoGuess) []string {
	wide := 0
	for _, g := range guesses {
		wide = max(wide, utf8.RuneCountInString(g.repo.Name))
	}
	lines := make([]string, len(guesses))
	for i, g := range guesses {
		lines[i] = fmt.Sprintf("%-*s\t%s", wide, g.repo.Name, config.FirstNonEmpty(g.why, config.Tilde(g.repo.Path)))
	}
	return lines
}

func listHeader(goal string) string {
	return "Repos for: " + config.Truncate(termSafe(oneLine(goal)), 70)
}

// fzfEnter is what Enter does. fzf gives the line under the cursor when
// nothing is ticked: right after you typed to find one, but not when you
// took all ticks off.
const fzfEnter = `enter:transform:test "$FZF_SELECT_COUNT" = 0 && test -z "$FZF_QUERY" && echo "become(true)" || echo accept`

func tickInFzf(fzf, goal string, guesses []repoGuess) ([]int, error) {
	var in strings.Builder
	var ticks []string
	for i, line := range guessLines(guesses) {
		fmt.Fprintf(&in, "%d\t%s\n", i, line)
		if guesses[i].ticked {
			ticks = append(ticks, fmt.Sprintf("pos(%d)+select", i+1))
		}
	}
	args := []string{"--multi", "--with-shell=sh -c", "--height=60%", "--reverse", "--delimiter=\t", "--with-nth=2..", "--nth=1", "--tabstop=2", "--marker=x ", "--prompt=repos> ",
		"--header=" + listHeader(goal) + "\ntype to find more, space to tick, enter to start. With no ticks the lead's plan says which",
		"--bind=space:toggle", "--bind=change:first", "--bind=" + fzfEnter}
	if len(ticks) > 0 {
		args = append(args, "--bind=load:"+strings.Join(ticks, "+")+"+first")
	}
	cmd := exec.Command(fzf, args...)
	cmd.Stdin, cmd.Stderr = strings.NewReader(in.String()), os.Stderr
	out, err := cmd.Output()
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.ExitCode() == 2 {
		return nil, errFzfOld
	}
	if err != nil {
		return nil, errNoPick
	}

	var picked []int
	for line := range strings.Lines(string(out)) {
		n, _, _ := strings.Cut(strings.TrimSpace(line), "\t")
		i, err := strconv.Atoi(n)
		if err != nil || i < 0 || i >= len(guesses) {
			return nil, fmt.Errorf("fzf gave a line Hagos did not expect: %q", line)
		}
		picked = append(picked, i)
	}
	slices.Sort(picked)
	return picked, nil
}

// tickByNumber is the list without fzf: numbers switch the ticks, and an
// empty line starts.
func tickByNumber(in io.Reader, out io.Writer, goal string, guesses []repoGuess) ([]int, error) {
	ticked := make([]bool, len(guesses))
	fmt.Fprintln(out, listHeader(goal))
	for i, line := range guessLines(guesses) {
		mark := " "
		if ticked[i] = guesses[i].ticked; ticked[i] {
			mark = "x"
		}
		fmt.Fprintf(out, "  %2d  [%s] %s\n", i+1, mark, strings.Replace(line, "\t", "  ", 1))
	}

	r := bufio.NewReader(in)
	for {
		fmt.Fprint(out, "Numbers to tick or untick (2 5), enter to start: ")
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, errNoPick
		}
		words := strings.FieldsFunc(line, func(r rune) bool { return r == ',' || strings.ContainsRune(" \t\r\n", r) })

		var picked []int
		if len(words) == 0 {
			for i, on := range ticked {
				if on {
					picked = append(picked, i)
				}
			}
			return picked, nil
		}
		for _, word := range words {
			if n, err := strconv.Atoi(word); err != nil || n < 1 || n > len(guesses) {
				fmt.Fprintf(out, "%s is not a number in the list.\n", word)
			} else {
				ticked[n-1] = !ticked[n-1]
			}
		}
		var names []string
		for i, on := range ticked {
			if on {
				names = append(names, guesses[i].repo.Name)
			}
		}
		fmt.Fprintf(out, "Ticked: %s\n", config.OrDash(strings.Join(names, ", ")))
	}
}
