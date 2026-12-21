package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
)

// start is one line for Hagos' watch service: an agent in an app.
type start struct {
	Start  string            `json:"start"`
	Key    string            `json:"key"`
	Repo   string            `json:"repo"`
	Branch string            `json:"branch,omitempty"`
	Ship   bool              `json:"ship,omitempty"`
	Labels map[string]string `json:"labels"`
}

var errOutput = errors.New("Hagos stopped reading")

// watch runs a round every cfg.Poll seconds until ctx ends.
func watch(ctx context.Context, w *world, cfg config, out, log io.Writer) error {
	if len(cfg.Packages) == 0 {
		return errNoPackages
	}
	lock, err := lockWatch()
	if err != nil {
		return err
	}
	defer lock.Close()

	fmt.Fprintf(log, "following %s on npm every %ds\n", strings.Join(cfg.Packages, ", "), cfg.Poll)
	enc := json.NewEncoder(out)
	for {
		st, err := loadState()
		if err != nil {
			return err
		}
		r := &round{w: w, cfg: cfg, st: st, out: enc, log: log}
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

// round looks at npm once, and starts an agent in each app that uses a
// package with a new version.
type round struct {
	w      *world
	cfg    config
	st     *state
	out    *json.Encoder
	log    io.Writer
	dryRun bool // only say what it would do, and why it skips the rest

	heads map[string]string // gitHead by package@version, asked once a round
	prs   map[string]string // PR URL by owner/name@commit
}

func (r *round) logf(format string, args ...any) { fmt.Fprintf(r.log, format+"\n", args...) }

// skipf says why it does nothing, only when asked (check): every round
// would say the same.
func (r *round) skipf(format string, args ...any) {
	if r.dryRun {
		r.logf(format, args...)
	}
}

// upgrade is one package for one app.
type upgrade struct {
	pkg string
	pendingUp
	have string // the app's version, when its spec names one
}

func (r *round) run(ctx context.Context) error {
	repos, err := r.w.repos(ctx)
	if err != nil {
		return err
	}
	for _, name := range r.cfg.Repos {
		if !slices.ContainsFunc(repos, func(x repo) bool { return x.Name == name }) {
			r.logf("%s: Hagos knows no repo by that name (hagos repos lists them)", name)
		}
	}
	uses := r.w.scanRepos(ctx, repos, r.cfg)
	slices.SortFunc(uses, func(a, b use) int { return strings.Compare(a.Name, b.Name) })

	// New versions on npm.
	found := map[string]pendingUp{}
	for _, pkg := range slices.Sorted(maps.Keys(watched(uses, r.cfg))) {
		rel, err := r.w.npmRelease(ctx, pkg, "latest")
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			r.logf("%s: %v", pkg, err) // the other packages still get their turn
			continue
		}
		latest, _ := parseVersion(rel.Version)
		seen, ok := parseVersion(r.st.Versions[pkg])
		switch {
		case !ok:
			// The first look: what is on npm now is old news.
			r.skipf("%s: %s on npm; noted, an agent starts with the next version", pkg, rel.Version)
			r.st.Versions[pkg] = rel.Version
		case !seen.less(latest):
			r.skipf("%s: %s on npm, no new version", pkg, rel.Version)
		default:
			r.logf("%s: new version %s (was %s)", pkg, rel.Version, seen)
			found[pkg] = pendingUp{Version: rel.Version, From: seen.String(), GitHead: rel.GitHead, GitHub: rel.GitHub}
		}
	}

	// Each app that uses one gets it, now or when its earlier ripple work
	// for that package is done.
	fresh := map[string]bool{} // app+" "+pkg added this round
	byName := map[string]use{}
	for _, u := range uses {
		byName[u.Name] = u
		for _, pkg := range slices.Sorted(maps.Keys(u.Deps)) {
			n, ok := found[pkg]
			switch {
			case !ok:
				continue
			case !r.cfg.app(u.Name):
				r.skipf("%s: uses %s, but is not in repos", u.Name, pkg)
				continue
			}
			latest, _ := parseVersion(n.Version)
			if have, ok := specVersion(u.Deps[pkg]); ok && !have.less(latest) {
				r.skipf("%s: has %s %s already", u.Name, pkg, u.Deps[pkg])
				continue
			}
			r.st.want(u.Name, pkg, n)
			fresh[u.Name+" "+pkg] = true
		}
	}
	r.approvals(ctx, byName)
	if err := r.startPending(ctx, byName, fresh); err != nil {
		return err
	}

	if r.dryRun {
		return nil
	}
	// Advance versions only after printing every start. After a crash
	// Hagos skips replayed keys, and we still know their original branches.
	for pkg, n := range found {
		r.st.Versions[pkg] = n.Version
	}
	return r.st.save()
}

// startPending starts the upgrades that wait, in each app whose earlier
// ripple work for the package is done. Right before a start it fetches
// origin, and leaves out what the app has by then.
func (r *round) startPending(ctx context.Context, apps map[string]use, fresh map[string]bool) error {
	if len(r.st.Pending) == 0 {
		return nil
	}
	busy, err := r.w.ripples(ctx)
	if err != nil {
		return fmt.Errorf("which ripple work is open: %w", err) // better wait than start a second agent
	}
	for _, app := range slices.Sorted(maps.Keys(r.st.Pending)) {
		u, known := apps[app]
		var ready []string
		for _, pkg := range slices.Sorted(maps.Keys(r.st.Pending[app])) {
			p := r.st.Pending[app][pkg]
			switch {
			case !known || !r.cfg.app(app) || u.Deps[pkg] == "":
				r.logf("%s: no longer uses %s (or is not in repos); %s is dropped", app, pkg, p.Version)
				r.st.done(app, pkg)
			case !p.valid():
				r.logf("%s: the state has a bad upgrade of %s; dropped", app, pkg)
				r.st.done(app, pkg)
			case busy[app][pkg] != "":
				f := r.skipf
				if fresh[app+" "+pkg] {
					f = r.logf
				}
				f("%s: %s %s waits until the ripple work in %s is done", app, pkg, p.Version, busy[app][pkg])
			default:
				ready = append(ready, pkg)
			}
		}
		if len(ready) == 0 {
			continue
		}
		// The checkout is not pulled, and origin may have the upgrade
		// merged since the last fetch.
		if err := r.w.fetch(ctx, u.Path); err != nil {
			r.logf("%s: %v (going on with what origin had)", app, err)
		} else {
			u = r.w.scan(ctx, u.repo, r.cfg)
		}
		var ups []upgrade
		for _, pkg := range ready {
			p := r.st.Pending[app][pkg]
			latest, _ := parseVersion(p.Version)
			have, ok := specVersion(u.Deps[pkg])
			if u.Deps[pkg] == "" || (ok && !have.less(latest)) {
				r.skipf("%s: has %s %s already", app, pkg, firstNonEmpty(u.Deps[pkg], "(gone)"))
				r.st.done(app, pkg)
				continue
			}
			up := upgrade{pkg: pkg, pendingUp: p}
			if ok {
				up.have = have.String()
			}
			ups = append(ups, up)
		}
		if len(ups) == 0 {
			continue
		}
		if err := r.start(ctx, u.repo, ups); err != nil {
			return err
		}
		for _, up := range ups {
			r.st.done(app, up.pkg)
		}
	}
	return nil
}

// valid says if what the state file has can go into a prompt.
func (p pendingUp) valid() bool {
	_, okV := parseVersion(p.Version)
	_, okF := parseVersion(p.From)
	return okV && okF && (p.GitHead == "" || shaRe.MatchString(p.GitHead)) && (p.GitHub == "" || githubRepo(p.GitHub) == p.GitHub)
}

// watched is the packages to ask npm about: the ones the config names,
// and each one of a scope that an app uses.
func watched(uses []use, cfg config) map[string]bool {
	pkgs := map[string]bool{}
	for _, p := range cfg.Packages {
		if npmNameRe.MatchString(p) {
			pkgs[p] = true
		}
	}
	for _, u := range uses {
		if cfg.app(u.Name) {
			for p := range u.Deps {
				pkgs[p] = true
			}
		}
	}
	return pkgs
}

// labelMax is how long a label may be (Hagos takes 200 bytes).
const labelMax = 200

func rippleLabel(names []string) string {
	label := strings.Join(names, ",")
	if len(label) > labelMax {
		label = names[0] + fmt.Sprintf(",+%d more", len(names)-1)
		label = label[:min(len(label), labelMax)] // npm names are ASCII
	}
	return label
}

// start prints the start of one agent in app, for all its upgrades.
func (r *round) start(ctx context.Context, repo repo, ups []upgrade) error {
	app := repo.Name
	var names []string
	for _, up := range ups {
		names = append(names, up.pkg+"@"+up.Version)
	}
	label := rippleLabel(names)

	s := start{
		Start:  r.prompt(ctx, ups),
		Key:    "ripple " + app + " " + strings.Join(names, " "),
		Repo:   app,
		Ship:   r.cfg.Ship,
		Labels: map[string]string{"ripple": label},
	}

	if r.cfg.ApproveAs != "" {
		gh := r.w.origin(ctx, repo.Path)
		switch {
		case repo.Autonomy != "automerge":
			r.logf("%s: no approval, autonomy = %q (needs automerge)", app, repo.Autonomy)
		case gh == "":
			r.logf("%s: no approval, cannot identify origin on github.com", app)
		default:
			s.Branch = r.st.reviewBranch(app, gh, ups)
		}
	}

	if r.dryRun {
		r.logf("%s: would start an agent (ripple=%s): %s", app, label, s.Start)
		return nil
	}
	if s.Branch != "" {
		// Hagos may accept the line even if this round never finishes.
		// Save the branch while the upgrade is still pending for replay.
		if err := r.st.save(); err != nil {
			return fmt.Errorf("%s: cannot save the Ripple approval branch before starting: %w", app, err)
		}
	}
	r.logf("%s: start an agent for %s", app, strings.Join(names, ", "))
	if err := r.out.Encode(s); err != nil {
		return fmt.Errorf("%w: %v", errOutput, err)
	}
	return nil
}

// Reuse the original random branch when replaying the same app and
// package versions. Hagos starts only the first line for that key.
func (st *state) reviewBranch(app, gh string, ups []upgrade) string {
	packages := make(map[string]string, len(ups))
	for _, up := range ups {
		packages[up.pkg] = up.Version
	}
	for branch, task := range st.Reviews {
		if task.App == app && strings.EqualFold(task.GitHub, gh) && maps.Equal(task.Packages, packages) {
			return branch
		}
	}

	if st.Reviews == nil {
		st.Reviews = map[string]reviewTask{}
	}
	branch := "ripple/upgrade-" + strings.ToLower(rand.Text()[:16])
	st.Reviews[branch] = reviewTask{App: app, GitHub: gh, Started: time.Now(), Packages: packages}
	return branch
}

// prompt is the task for the app's agent. Everything in it comes from
// npm and is checked first: package names, versions, owner/name and
// commits.
func (r *round) prompt(ctx context.Context, ups []upgrade) string {
	var parts, libs []string
	for _, up := range ups {
		from := ""
		if up.have != "" {
			from = " from " + up.have
		}
		parts = append(parts, fmt.Sprintf("Upgrade %s%s to %s.", up.pkg, from, up.Version))
		if w := r.whatChanged(ctx, up); w != "" {
			parts = append(parts, w)
		}
		libs = append(libs, up.pkg)
	}
	parts = append(parts, "Read what changed. Fix what breaks, and use the new things where they help.",
		fmt.Sprintf("If you find a bug in %s, fix it in the library: start work in its repo with Hagos, and do not work around it here.", strings.Join(libs, " or ")))
	return strings.Join(parts, " ")
}

// whatChanged says where the agent reads what changed: the PR the version
// was published from, and the commits since the app's version.
func (r *round) whatChanged(ctx context.Context, up upgrade) string {
	gh := up.GitHub
	if gh == "" {
		return fmt.Sprintf("npm view %s has where its code is.", up.pkg)
	}
	var parts []string
	if up.GitHead != "" {
		if pr := r.prOf(ctx, gh, up.GitHead); pr != "" {
			parts = append(parts, "The PR: "+pr+".")
		}
		from := firstNonEmpty(up.have, up.From)
		if head := r.gitHead(ctx, up.pkg, from); head != "" && head != up.GitHead {
			parts = append(parts, fmt.Sprintf("All changes since %s: https://github.com/%s/compare/%s...%s", from, gh, head, up.GitHead)+".")
		}
	}
	if len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("What changed is in https://github.com/%s (its releases and merged PRs).", gh))
	}
	return strings.Join(parts, " ")
}

// gitHead is the commit pkg@version was published from, or "".
func (r *round) gitHead(ctx context.Context, pkg, version string) string {
	key := pkg + "@" + version
	if h, ok := r.heads[key]; ok {
		return h
	}
	rel, err := r.w.npmRelease(ctx, pkg, version)
	if err != nil {
		r.logf("%s: %v", key, err)
	}
	if r.heads == nil {
		r.heads = map[string]string{}
	}
	r.heads[key] = rel.GitHead
	return rel.GitHead
}

// prOf is the PR that brought commit into gh, or "".
func (r *round) prOf(ctx context.Context, gh, commit string) string {
	key := gh + "@" + commit
	if u, ok := r.prs[key]; ok {
		return u
	}
	u, err := r.w.prOf(ctx, gh, commit)
	if err != nil {
		r.logf("%s: which PR: %v", key, err)
	}
	if r.prs == nil {
		r.prs = map[string]string{}
	}
	r.prs[key] = u
	return u
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
