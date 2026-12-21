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

// round checks npm once and starts upgrades for new releases and newly
// discovered consumers.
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

	byName := map[string]use{}
	var failed []string
	for _, u := range uses {
		byName[u.Name] = u
		for _, msg := range u.skipped {
			r.skipf("%s: %s", u.Name, msg)
		}
		if u.err != nil {
			r.logf("%s: cannot scan, will retry next poll: %v", u.Name, u.err)
			if r.cfg.app(u.Name) {
				failed = append(failed, u.Name)
			}
			continue
		}
		if r.dryRun {
			r.showUses(u)
		}
	}

	apps := watched(uses, r.cfg)
	// An approval branch is saved before its start is printed. Keep the
	// previous poll's versions and consumers on disk until all starts succeed.
	versions := maps.Clone(r.st.Versions)
	consumers := map[string]map[string]bool{}
	fresh := map[string]bool{} // app+" "+pkg added this round
	for _, pkg := range slices.Sorted(maps.Keys(apps)) {
		rel, err := r.w.npmRelease(ctx, pkg, "latest")
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			r.logf("%s: %v", pkg, err)
			consumers[pkg] = r.st.Consumers[pkg] // retry new consumers next time
			continue
		}
		consumers[pkg] = r.consider(pkg, rel, apps[pkg], fresh, versions)
	}
	r.approvals(ctx, byName)
	if err := r.startPending(ctx, byName, fresh); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.dryRun {
		return nil
	}

	// Remember the baseline even for apps we couldn't scan. When a new
	// release arrives, leave them out so they can catch up on recovery.
	for pkg, v := range versions {
		_, seen := parseVersion(r.st.Versions[pkg])
		if !r.cfg.follows(pkg) || (seen && v != r.st.Versions[pkg]) {
			continue
		}
		if _, polled := consumers[pkg]; !polled {
			consumers[pkg] = map[string]bool{} // last visible app in a scope went away
		}
		if consumers[pkg] == nil {
			continue // npm failed and there is no consumer history yet
		}
		previous := r.st.Consumers[pkg]
		for _, app := range failed {
			handled, recorded := previous[app]
			switch {
			case !seen:
				consumers[pkg][app] = true // the first poll is quiet for every app
			case previous == nil:
				consumers[pkg][app] = false // defer the old scanner check
			case recorded:
				consumers[pkg][app] = handled
			}
		}
	}

	// After a crash Hagos skips replayed keys and Ripple reuses their branches.
	r.st.Versions = versions
	r.st.Consumers = consumers
	return r.st.save()
}

func (r *round) showUses(u use) {
	suffix := ""
	if !r.cfg.app(u.Name) {
		suffix = " (not in repos)"
	}
	for _, pkg := range slices.Sorted(maps.Keys(u.sources)) {
		for _, d := range u.sources[pkg] {
			r.logf("%s: uses %s %q in %q%s", u.Name, pkg, d.spec, d.file, suffix)
		}
	}
}

// consider records which apps saw this release. A package's first poll
// sets a baseline. A later poll can find an app that missed the release.
func (r *round) consider(pkg string, rel release, apps []use, fresh map[string]bool, versions map[string]string) map[string]bool {
	current := map[string]bool{}
	for _, u := range apps {
		current[u.Name] = true
	}

	latest, _ := parseVersion(rel.Version)
	seen, ok := parseVersion(r.st.Versions[pkg])
	previous := r.st.Consumers[pkg]
	newRelease := seen.less(latest)
	switch {
	case !ok:
		r.skipf("%s: %s on npm; noted, an agent starts with the next version", pkg, rel.Version)
		versions[pkg] = rel.Version
		return current
	case latest.less(seen):
		r.skipf("%s: %s on npm is older than %s", pkg, rel.Version, seen)
		return previous
	case newRelease:
		r.logf("%s: new version %s (was %s)", pkg, rel.Version, seen)
		versions[pkg] = rel.Version
	default:
		r.skipf("%s: %s on npm, no new version", pkg, rel.Version)
	}

	for _, u := range apps {
		have, known := specVersion(u.Deps[pkg])
		if known && !have.less(latest) {
			r.skipf("%s: has %s %s already", u.Name, pkg, have)
			continue
		}

		from := seen.String()
		if !newRelease {
			// An older pending upgrade can predate a failed scan. Replace
			// it with the release the app missed while it was unavailable.
			handled, recorded := previous[u.Name]
			if handled || r.st.Pending[u.Name][pkg].Version == rel.Version {
				continue
			}
			if (previous == nil || recorded) && u.previouslyBehind(pkg, latest) {
				continue
			}
			if !known {
				r.skipf("%s: cannot tell whether %s %q needs to catch up", u.Name, pkg, u.Deps[pkg])
				continue
			}
			from = have.String()
			r.logf("%s: newly discovered, catching up on %s %s", u.Name, pkg, rel.Version)
		}

		r.st.want(u.Name, pkg, pendingUp{Version: rel.Version, From: from, GitHead: rel.GitHead, GitHub: rel.GitHub})
		fresh[u.Name+" "+pkg] = true
	}
	return current
}

// Older state files only tracked versions. Avoid replaying upgrades the
// old scanner would have requested for the root or its workspaces.
func (u use) previouslyBehind(pkg string, latest version) bool {
	for _, d := range u.sources[pkg] {
		if d.standalone {
			continue
		}
		if v, ok := specVersion(d.spec); !ok || v.less(latest) {
			return true
		}
	}
	return false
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
			case u.err != nil && r.cfg.app(app) && r.cfg.follows(pkg):
				continue // keep it until the scan succeeds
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
			if u.err != nil {
				r.logf("%s: cannot scan after fetch, will retry next poll: %v", app, u.err)
				continue
			}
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

// watched groups eligible apps by package. Always ask npm about packages
// named explicitly, even when no apps use them yet.
func watched(uses []use, cfg config) map[string][]use {
	pkgs := map[string][]use{}
	for _, p := range cfg.Packages {
		if npmNameRe.MatchString(p) {
			pkgs[p] = nil
		}
	}
	for _, u := range uses {
		if cfg.app(u.Name) {
			for p := range u.Deps {
				pkgs[p] = append(pkgs[p], u)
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
	parts = append(parts, "Check every project in this repo that uses these packages. Read what changed. Fix what breaks, and use the new things where they help.",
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
