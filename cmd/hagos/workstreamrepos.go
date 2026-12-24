package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/workstream"
)

// Which repos a new workstream gets (#363). Hagos guesses from the goal, the
// repo you are in, the repos that went together before, and the ones that use
// each other (repopackages.go). You get the guess as a list with ticks, and
// change it. There are no groups to keep up to date: the memory is the old
// workstreams, and the work agents started in other repos (the event log).

const (
	pastWindow = 180 * 24 * time.Hour // how far back the event log is read
	// An agent that started work in more repos than this did the same
	// thing in many, which says nothing about which go together.
	pastMaxRepos = 8
	// Each issue ID in the goal reads the config of every repo.
	goalMaxIDs = 5
	// A library that more repos use says nothing about which of them.
	maxUsers = 5
)

// repoGuess is a repo in the list.
type repoGuess struct {
	repo   config.KnownRepo
	name   string // its folder name, and more when another repo has the same
	ticked bool
	why    string // "" when Hagos knows nothing about it for this goal
	unsure bool   // the goal names it, or another one with the same name

	// listed is what the workstream's list has of it, when the list of one
	// that is there is changed.
	listed *workstream.Repo
}

var errGoWhere = errors.New("--go lets the lead start work at once, so say where: --repos a,b")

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
		return repos, nil, nil
	}

	if a.o.goNow && !attended() {
		return nil, nil, errGoWhere // nobody has seen the guess
	}
	guesses, err := a.guessRepos(db, goal, nil, attended())
	if err != nil {
		return nil, nil, err
	}
	picked, err := a.pickRepos(goal, guesses)
	if err != nil {
		return nil, nil, err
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
// packages also puts the repos that use each other on top. They are never
// ticked, so only a list that someone sees needs them. of is the workstream
// whose list is changed, nil for a new one: what is on the list comes first,
// and says which others are likely.
func (a *app) guessRepos(db *sql.DB, goal string, of *workstream.Workstream, packages bool) ([]repoGuess, error) {
	book := newRepoBook(config.WorkRepos(a.cfg))
	past, err := pastWorks(db, book, of, time.Now())
	if err != nil {
		return nil, err
	}

	var ticked, maybe, rest []repoGuess
	var on []int // the places of the ticked ones
	known := map[int]bool{}
	add := func(i int, tick bool, why string) {
		if known[i] {
			return // what is newer or surer came first
		}
		known[i] = true
		g := repoGuess{repo: book.repos[i], name: book.label(i), ticked: tick, why: why}
		if tick {
			ticked = append(ticked, g)
			on = append(on, i)
		} else {
			maybe = append(maybe, g)
		}
	}

	place := func(primary string) int {
		return slices.IndexFunc(book.repos, func(kr config.KnownRepo) bool { return config.SamePath(kr.Path, primary) })
	}

	var seeds []int // what the goal is about for sure
	if of != nil {
		for _, r := range of.Repos {
			if i := book.find(r); i >= 0 && !known[i] {
				add(i, true, "on the list")
				ticked[len(ticked)-1].listed = &r
				seeds = append(seeds, i)
			}
		}
	}
	if a.from != nil {
		if i := place(a.from.repo.Primary); i >= 0 {
			add(i, true, filepath.Base(a.from.path)+" is in it")
			seeds = append(seeds, i)
		}
	}
	named, unsure := book.namedIn(goal)
	for _, i := range named {
		if !known[i] {
			add(i, true, "named in the goal")
			seeds = append(seeds, i)
		}
	}
	if a.r != nil {
		if here := place(a.r.Primary); here >= 0 && !known[here] {
			if p := lastWith(past, here); p != nil && slices.Contains(p.unused, here) {
				add(here, false, "you are in it, but did not use it in "+p.title())
			} else {
				add(here, true, "you are in it")
				seeds = append(seeds, here)
			}
		}
	}

	var like []pastWork // the past work that says something about this goal
	var whys []string
	times := map[int]int{} // in how much of it a repo was used
	for _, p := range past {
		if with := slices.IndexFunc(seeds, func(i int) bool { return slices.Contains(p.used, i) }); with >= 0 {
			whys = append(whys, "with "+book.label(seeds[with])+" in "+p.title())
		} else if samePrompt(goal, p.goal) {
			whys = append(whys, "in "+p.title()+", a goal like this one")
		} else {
			continue
		}
		like = append(like, p)
		for _, i := range p.used {
			times[i]++
		}
	}
	for n, p := range like {
		for _, i := range p.used {
			// You chose a workstream's repos. An agent that needed another
			// repo once may never need it again.
			add(i, !p.byAgent || times[i] > 1, whys[n])
		}
		for _, i := range p.unused {
			add(i, false, "not used in "+p.title())
		}
	}
	for _, i := range unsure {
		if !known[i] {
			add(i, false, "named in the goal, but another repo has the same name")
			maybe[len(maybe)-1].unsure = true
		}
	}

	if packages && len(on) > 0 {
		uses := book.uses(packagesNow(book.repos))

		for _, i := range on {
			for _, lib := range uses[i] {
				add(lib, false, book.label(i)+" uses it")
			}
		}

		for _, lib := range seeds {
			var users []int
			for i := range uses {
				if slices.Contains(uses[i], lib) {
					users = append(users, i)
				}
			}
			if len(users) <= maxUsers {
				for _, i := range users {
					add(i, false, "uses "+book.label(lib))
				}
			}
		}
	}

	for i, kr := range book.repos {
		if !known[i] {
			rest = append(rest, repoGuess{repo: kr, name: book.label(i)})
		}
	}
	return slices.Concat(ticked, maybe, rest), nil
}

// packagesNow is packagesOf for the list, which must not wait long.
func packagesNow(repos []config.KnownRepo) map[string]repoPackages {
	ctx, cancel := context.WithTimeout(context.Background(), packagesWait)
	defer cancel()
	packages, err := packagesOf(ctx, repos, packagesOld)
	if err != nil {
		fmt.Fprintf(os.Stderr, "The list may miss repos that use each other: %s\n", config.Truncate(termSafe(oneLine(err.Error())), 200))
	}
	return packages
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

// pastWorks is what is remembered, the newest first: the workstreams, and
// the agents that started work in other repos. of is not in it: it is the
// work the guess is for.
func pastWorks(db *sql.DB, book *repoBook, of *workstream.Workstream, now time.Time) ([]pastWork, error) {
	streams, err := workstream.List(db, true)
	if err != nil {
		return nil, err
	}
	var past []pastWork
	for _, w := range streams {
		if w.Forgotten || (of != nil && w.Name == of.Name) {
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
	same := b.byName(r.Name)
	if r.Root != "" {
		var roots []int
		for i, root := range b.roots() {
			if root == r.Root {
				roots = append(roots, i)
			}
		}
		if len(roots) == 1 {
			return roots[0]
		}
		// A fork has the same first commit, so then the name counts too.
		same = slices.DeleteFunc(same, func(i int) bool { return !slices.Contains(roots, i) })
	}
	if len(same) == 1 {
		return same[0]
	}
	return -1 // with more than one, any of them could be wrong
}

// byName are the repos with that folder name.
func (b *repoBook) byName(name string) []int {
	var out []int
	for i, kr := range b.repos {
		if strings.EqualFold(kr.Name, name) {
			out = append(out, i)
		}
	}
	return out
}

// label is the name of repo i in the list. When another repo has the same
// it is owner/name, and the path for one without, or with two clones of it.
func (b *repoBook) label(i int) string {
	kr, slug := b.repos[i], b.slugs[i]
	same := b.byName(kr.Name)
	if len(same) == 1 {
		return kr.Name
	}

	clone := slices.ContainsFunc(same, func(j int) bool { return j != i && strings.EqualFold(b.slugs[j], slug) })
	if slug == "" || clone {
		return config.Tilde(kr.Path)
	}
	return slug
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

// splitList splits s at spaces and commas.
func splitList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

var githubRepoLink = regexp.MustCompile(`(?i)^https?://github\.com/([\w.-]+/[\w.-]+)`)

// namedIn are the repos goal names, in its order: by name, as owner/name or
// owner/name#12, with a link to GitHub, or with an issue ID of the repo.
// unsure are the ones with a name that more repos have.
func (b *repoBook) namedIn(goal string) (named, unsure []int) {
	add := func(i int) {
		if i >= 0 && !slices.Contains(named, i) {
			named = append(named, i)
		}
	}

	ids := map[string]bool{}
	for _, word := range splitList(goal) {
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
		if same := b.byName(word); len(same) > 0 {
			if len(same) == 1 {
				add(same[0])
			} else {
				unsure = append(unsure, same...)
			}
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
	return named, unsure
}

// --- the list ---

// pickRepos shows the list and gives the places you ticked. Without a person
// at a terminal it takes the ticked ones, and says so.
func (a *app) pickRepos(goal string, guesses []repoGuess) ([]int, error) {
	if !attended() {
		var picked []int
		var unsure []string
		for i, g := range guesses {
			if g.ticked {
				picked = append(picked, i)
				fmt.Printf("takes %s: %s\n", g.name, g.why)
			} else if g.unsure {
				unsure = append(unsure, g.name)
			}
		}
		if a.from != nil && !slices.ContainsFunc(guesses, func(g repoGuess) bool { return config.SamePath(g.repo.Path, a.from.repo.Primary) }) {
			// Outside repos_dirs, so not in the list. workstreamStart adds it.
			fmt.Printf("takes %s: %s is in it\n", a.from.repo.Name, filepath.Base(a.from.path))
		}
		none := len(picked) == 0 && a.from == nil
		if none && len(unsure) > 0 {
			return nil, fmt.Errorf("which repos? The goal has a name that more than one has: %s. Say which with --repos", strings.Join(unsure, ", "))
		}
		for _, name := range unsure {
			fmt.Printf("leaves out %s: named in the goal, but another repo has the same name (say which with --repos)\n", name)
		}
		if none {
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
		wide = max(wide, utf8.RuneCountInString(g.name))
	}
	lines := make([]string, len(guesses))
	for i, g := range guesses {
		lines[i] = fmt.Sprintf("%-*s\t%s", wide, g.name, config.FirstNonEmpty(g.why, config.Tilde(g.repo.Path)))
	}
	return lines
}

func listHeader(goal string) string {
	return "Repos for: " + config.Truncate(termSafe(oneLine(goal)), 70)
}

// fzfEnter is what Enter does. fzf gives the line under the cursor when
// nothing is ticked: right after you typed to find one, but not when you
// took all ticks off. So a tick also clears what you typed (fzfTick).
const fzfEnter = `enter:transform:test "$FZF_SELECT_COUNT" = 0 && test -z "$FZF_QUERY" && echo "become(true)" || echo accept`

const fzfTick = "--bind=space:toggle+clear-query,tab:toggle+down+clear-query,shift-tab:toggle+up+clear-query"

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
		fzfTick, "--bind=change:first", "--bind=" + fzfEnter}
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
		words := splitList(line)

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
				names = append(names, guesses[i].name)
			}
		}
		fmt.Fprintf(out, "Ticked: %s\n", config.OrDash(strings.Join(names, ", ")))
	}
}
