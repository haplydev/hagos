package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
)

// start is one line for agentctl's watch service: an agent in an app.
type start struct {
	Start  string            `json:"start"`
	Key    string            `json:"key"`
	Repo   string            `json:"repo"`
	Ship   bool              `json:"ship,omitempty"`
	Labels map[string]string `json:"labels"`
}

var errOutput = errors.New("agentctl stopped reading")

// watch runs a round every cfg.Poll seconds until ctx ends.
func watch(ctx context.Context, w *world, cfg config, out, log io.Writer) error {
	if len(cfg.Packages) == 0 {
		return errNoPackages
	}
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

// news is a package with a version newer than the one we saw last.
type news struct {
	pkg  string
	from string // the version we saw last
	rel  release
}

// upgrade is one package for one app.
type upgrade struct {
	news
	have string // the app's version, when its spec names one
}

func (r *round) run(ctx context.Context) error {
	repos, err := r.w.repos(ctx)
	if err != nil {
		return err
	}
	for _, name := range r.cfg.Repos {
		if !slices.ContainsFunc(repos, func(x repo) bool { return x.Name == name }) {
			r.logf("%s: agentctl knows no repo by that name (agentctl repos lists them)", name)
		}
	}
	uses := scanRepos(repos, r.cfg)

	pkgs := watched(uses, r.cfg)

	found := map[string]news{}
	noted := false
	for _, pkg := range slices.Sorted(maps.Keys(pkgs)) {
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
			noted = true
		case !seen.less(latest):
			r.skipf("%s: %s on npm, no new version", pkg, rel.Version)
		default:
			r.logf("%s: new version %s (was %s)", pkg, rel.Version, seen)
			found[pkg] = news{pkg: pkg, from: seen.String(), rel: rel}
		}
	}

	slices.SortFunc(uses, func(a, b use) int { return strings.Compare(a.Name, b.Name) })
	for _, u := range uses {
		var ups []upgrade
		for _, pkg := range slices.Sorted(maps.Keys(u.Deps)) {
			n, ok := found[pkg]
			if !ok {
				continue
			}
			latest, _ := parseVersion(n.rel.Version)
			have, ok := specVersion(u.Deps[pkg])
			switch {
			case ok && !have.less(latest):
				r.skipf("%s: has %s %s already", u.Name, pkg, u.Deps[pkg])
				continue
			case !r.cfg.app(u.Name):
				r.skipf("%s: uses %s, but is not in repos", u.Name, pkg)
				continue
			}
			up := upgrade{news: n}
			if ok {
				up.have = have.String()
			}
			ups = append(ups, up)
		}
		if len(ups) == 0 {
			continue
		}
		if err := r.start(ctx, u.Name, ups); err != nil {
			return err
		}
	}

	if r.dryRun || (len(found) == 0 && !noted) {
		return nil
	}
	// Only now: a crash before this starts the same work again next time,
	// and agentctl skips what it started already (the key).
	for pkg, n := range found {
		r.st.Versions[pkg] = n.rel.Version
	}
	return r.st.save()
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

// labelMax is how long a label may be (agentctl takes 200 bytes).
const labelMax = 200

// start prints the start of one agent in app, for all its upgrades.
func (r *round) start(ctx context.Context, app string, ups []upgrade) error {
	var names []string
	for _, up := range ups {
		names = append(names, up.pkg+"@"+up.rel.Version)
	}
	label := strings.Join(names, ",")
	if len(label) > labelMax {
		label = names[0] + fmt.Sprintf(",+%d more", len(names)-1)
		label = label[:min(len(label), labelMax)] // npm names are ASCII
	}
	s := start{
		Start:  r.prompt(ctx, ups),
		Key:    "ripple " + app + " " + strings.Join(names, " "),
		Repo:   app,
		Ship:   r.cfg.Ship,
		Labels: map[string]string{"ripple": label},
	}
	if r.dryRun {
		r.logf("%s: would start an agent (ripple=%s): %s", app, label, s.Start)
		return nil
	}
	r.logf("%s: start an agent for %s", app, strings.Join(names, ", "))
	if err := r.out.Encode(s); err != nil {
		return fmt.Errorf("%w: %v", errOutput, err)
	}
	return nil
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
		parts = append(parts, fmt.Sprintf("Upgrade %s%s to %s.", up.pkg, from, up.rel.Version))
		if w := r.whatChanged(ctx, up); w != "" {
			parts = append(parts, w)
		}
		libs = append(libs, up.pkg)
	}
	parts = append(parts, "Read what changed. Fix what breaks, and use the new things where they help.",
		fmt.Sprintf("If you find a bug in %s, fix it in the library: start work in its repo with agentctl, and do not work around it here.", strings.Join(libs, " or ")))
	return strings.Join(parts, " ")
}

// whatChanged says where the agent reads what changed: the PR the version
// was published from, and the commits since the app's version.
func (r *round) whatChanged(ctx context.Context, up upgrade) string {
	gh := up.rel.GitHub
	if gh == "" {
		return fmt.Sprintf("npm view %s has where its code is.", up.pkg)
	}
	var parts []string
	if up.rel.GitHead != "" {
		if pr := r.prOf(ctx, gh, up.rel.GitHead); pr != "" {
			parts = append(parts, "The PR: "+pr+".")
		}
		from := firstNonEmpty(up.have, up.from)
		if head := r.gitHead(ctx, up.pkg, from); head != "" && head != up.rel.GitHead {
			parts = append(parts, fmt.Sprintf("All changes since %s: https://github.com/%s/compare/%s...%s", from, gh, head, up.rel.GitHead)+".")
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
