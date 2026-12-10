package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

// start is one line for Hagos' watch service: an agent on the PR's own
// branch.
type start struct {
	Start  string `json:"start"`
	Key    string `json:"key"`
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	Base   string `json:"base,omitempty"`
}

var errOutput = errors.New("Hagos stopped reading")

// watch runs a round every cfg.Poll seconds until ctx ends.
func watch(ctx context.Context, w *world, cfg config, out io.Writer) error {
	if len(cfg.Repos) == 0 {
		return errors.New("no repos: set repos = [\"myapp\"] in [plugins.renovate]; it runs on none until then")
	}
	if p := oldJob(); p != "" {
		return fmt.Errorf("renovate-fix, the script this plugin replaces, still runs from %s, and both would act on the same PRs. Remove it: %s", p, oldJobFix)
	}
	if err := installSkill(); err != nil {
		fmt.Fprintf(os.Stderr, "could not install the fix-renovate-pr skill: %v\n", err)
	}
	fmt.Fprintf(os.Stderr, "watching Renovate PRs in %s every %ds\n", strings.Join(cfg.Repos, ", "), cfg.Poll)
	enc := json.NewEncoder(out)
	for {
		st, err := loadState()
		if err != nil {
			return err
		}
		r := &round{w: w, cfg: cfg, st: st, out: enc, log: os.Stderr}
		if err := r.run(ctx); err != nil {
			if errors.Is(err, errOutput) {
				return err
			}
			fmt.Fprintln(os.Stderr, err) // try again next time
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Duration(cfg.Poll) * time.Second):
		}
	}
}

// round looks at each repo's PRs once.
type round struct {
	w      *world
	cfg    config
	st     *state
	out    *json.Encoder
	log    io.Writer
	dryRun bool // only say what it would do, and why it skips the rest
}

func (r *round) logf(format string, args ...any) { fmt.Fprintf(r.log, format+"\n", args...) }

// skipf says why it does nothing with a PR, only when asked (check): every
// round would say the same.
func (r *round) skipf(format string, args ...any) {
	if r.dryRun {
		r.logf(format, args...)
	}
}

func (r *round) run(ctx context.Context) error {
	repos, err := r.w.repoPaths(ctx)
	if err != nil {
		return err
	}
	for _, name := range r.cfg.Repos {
		rp, ok := repos[name]
		if !ok {
			r.logf("%s: Hagos knows no repo by that name (hagos repos lists them)", name)
			continue
		}
		if err := r.repo(ctx, name, rp); err != nil {
			if errors.Is(err, errOutput) || ctx.Err() != nil {
				return err
			}
			r.logf("%s: %v", name, err) // the other repos still get their turn
		}
	}
	return nil
}

// repo handles one repo's PRs, as far as its autonomy level lets it:
// release note comments and approvals write to GitHub as you, so they
// need draft; fix agents push to ready PRs, so they need pr.
func (r *round) repo(ctx context.Context, name string, rp repo) error {
	dir := rp.Path
	gh, err := r.w.nameWithOwner(ctx, dir)
	if err != nil {
		return err
	}
	prs, err := r.w.renovatePRs(ctx, dir, r.cfg.Author)
	if err != nil {
		return err
	}
	branches, err := r.w.worktreeBranches(ctx, dir)
	if err != nil {
		return err
	}
	r.skipf("%s: %d open Renovate PRs", gh, len(prs))
	if !rp.allows("pr") {
		r.skipf("%s: no fix agents, autonomy = %s (they push to ready PRs, which needs pr)", gh, rp.Autonomy)
	} else if err := r.fixes(name, gh, prs, branches); err != nil {
		return err
	}
	if r.cfg.Approve && !rp.allows("draft") {
		r.skipf("%s: no approvals, autonomy = %s (approvals on GitHub need draft)", gh, rp.Autonomy)
	} else if r.cfg.Approve {
		r.approvals(ctx, dir, gh, prs)
	}
	if r.cfg.ReleaseNotes && !rp.allows("draft") {
		r.skipf("%s: no release note comments, autonomy = %s (comments on GitHub need draft)", gh, rp.Autonomy)
	} else if r.cfg.ReleaseNotes {
		r.releaseNotes(ctx, dir, gh, prs)
	}
	if r.cfg.ReviewRequests {
		return r.reviews(ctx, name, dir, gh, branches)
	}
	return nil
}

// fixWait is why a PR with failed checks gets no fix agent, or "".
// failed says if a check failed at all. Cancelled runs do not count:
// Renovate's rebases cancel them all the time.
func fixWait(p pr, renovateLogin string) (failed bool, wait string) {
	var bad []string
	for _, c := range p.Checks {
		switch c.result() {
		case "FAILURE", "TIMED_OUT", "ERROR", "STARTUP_FAILURE":
			bad = append(bad, c.name())
		}
	}
	if len(bad) == 0 {
		return false, ""
	}
	// Renovate updates the PR once the new version is old enough. Only
	// Renovate's own comment counts: others may quote it, and stay.
	young := slices.ContainsFunc(p.Checks, func(c check) bool {
		return c.name() == "renovate/stability-days" && c.result() != "SUCCESS"
	}) || slices.ContainsFunc(p.Comments, func(c prComment) bool {
		return c.Author.Login == renovateLogin && strings.Contains(c.Body, "Minimum Release Age threshold")
	})
	if young {
		return true, "waits on the minimum release age"
	}
	if !slices.ContainsFunc(bad, func(n string) bool { return !strings.HasPrefix(n, "renovate/") }) {
		return true, "only Renovate's own checks failed, so no test or build broke: that needs a human"
	}
	return true, ""
}

// fixes starts an agent on each PR with a failed check: one per head
// commit, and cfg.Tries per PR in all, so a fix that keeps failing does not
// loop.
func (r *round) fixes(name, gh string, prs []pr, branches map[string]bool) error {
	started := 0
	for _, p := range prs {
		if p.IsDraft {
			continue
		}
		key := fmt.Sprintf("%s#%d", gh, p.Number)
		failed, wait := fixWait(p, r.cfg.login())
		switch {
		case !failed:
			continue
		case wait != "":
			r.skipf("%s: no fix, %s (%s)", key, wait, p.URL)
		case branches[p.HeadRefName]:
			r.skipf("%s: no fix, a worktree for %s is there", key, p.HeadRefName)
		case has(r.st.Fixes, key+" "+p.HeadRefOid):
			r.skipf("%s: no fix, an agent had %s already", key, short(p.HeadRefOid))
		case r.st.tries(key) >= r.cfg.Tries:
			r.skipf("%s: no fix, gave up after %d agents (%s)", key, r.st.tries(key), p.URL)
		case started >= r.cfg.MaxFixes:
			r.skipf("%s: no fix this round, started %d already", key, r.cfg.MaxFixes)
		default:
			started++
			r.logf("%s: start a fix agent on %s (%s)", key, p.HeadRefName, p.URL)
			text := fmt.Sprintf("Fix the failing CI on Renovate PR %s. Use the fix-renovate-pr skill.", p.URL)
			if err := r.emit(start{Start: text, Key: "fix " + key + " " + p.HeadRefOid, Repo: name, Branch: p.HeadRefName, Base: "origin/" + p.HeadRefName}); err != nil {
				return err
			}
			r.st.Fixes = append(r.st.Fixes, key+" "+p.HeadRefOid)
			r.save()
		}
	}
	return nil
}

// approveWait is why a PR is not approved, or "".
func approveWait(p pr, bot string) string {
	switch {
	case p.IsDraft:
		return "a draft"
	case p.ReviewDecision != "REVIEW_REQUIRED":
		return "needs no review"
	case len(p.Checks) == 0:
		return "has no checks"
	}
	for _, c := range p.Checks {
		switch c.result() {
		case "SUCCESS", "NEUTRAL", "SKIPPED":
		default:
			return "not every check is green" // pending counts too: a later round approves it
		}
	}
	if !onlyBy(p, bot) {
		return "has commits not from Renovate, so a human reviews it"
	}
	if major(p) {
		return "a major update"
	}
	return ""
}

// onlyBy: every commit has authors, and they are all bot. A commit with
// no known author (none listed, or one with no GitHub login) does not count
// as Renovate's.
func onlyBy(p pr, bot string) bool {
	if len(p.Commits) == 0 || p.HeadRefOid == "" {
		return false
	}
	for _, c := range p.Commits {
		if len(c.Authors) == 0 {
			return false
		}
		for _, a := range c.Authors {
			if a.Login != bot {
				return false
			}
		}
	}
	return true
}

// major: Renovate labels it, or names its group branch renovate/major-*.
func major(p pr) bool {
	return p.hasLabel("major") || strings.HasPrefix(p.HeadRefName, "renovate/major-")
}

// approvals approves green PRs only Renovate wrote. With a bare approve and
// no comment.
func (r *round) approvals(ctx context.Context, dir, gh string, prs []pr) {
	for _, p := range prs {
		key := fmt.Sprintf("%s#%d", gh, p.Number)
		if why := approveWait(p, r.cfg.bot()); why != "" {
			if why != "needs no review" {
				r.skipf("%s: no approval, %s", key, why)
			}
			continue
		}
		if has(r.st.Approved, key+" "+p.HeadRefOid) {
			r.skipf("%s: approved %s already, waits for another review", key, short(p.HeadRefOid))
			continue
		}
		r.logf("%s: approve (%s)", key, p.URL)
		if r.dryRun {
			continue
		}
		if err := r.w.approve(ctx, dir, gh, p.Number, p.HeadRefOid); err != nil {
			r.logf("%s: %v", key, err)
			continue
		}
		r.st.Approved = append(r.st.Approved, key+" "+p.HeadRefOid)
		r.save()
	}
}

// releaseNotes asks Claude once per minor or major PR what its release notes
// mean for the code, and comments when it found something. Patches rarely
// bring anything to adopt.
func (r *round) releaseNotes(ctx context.Context, dir, gh string, prs []pr) {
	read := 0
	for _, p := range prs {
		if p.IsDraft || !(p.hasLabel("minor") || major(p)) {
			continue
		}
		key := fmt.Sprintf("%s#%d", gh, p.Number)
		if has(r.st.Read, key) {
			continue
		}
		if read >= r.cfg.MaxReads {
			r.skipf("%s: release notes next round, read %d already", key, r.cfg.MaxReads)
			continue
		}
		read++
		r.logf("%s: read the release notes (%s)", key, p.URL)
		if r.dryRun {
			continue
		}
		ideas, err := r.w.readReleaseNotes(ctx, dir, gh, p, r.cfg.FetchDomains)
		if err != nil {
			r.logf("%s: %v", key, err)
			continue
		}
		if worthAComment(ideas) {
			r.logf("%s: comment with what it found", key)
			if err := r.w.comment(ctx, dir, p.Number, strings.TrimSpace(ideas)); err != nil {
				r.logf("%s: %v", key, err)
				continue // read again next round
			}
		}
		r.st.Read = append(r.st.Read, key)
		r.save()
	}
}

// worthAComment: Claude answers NOTHING (maybe in backticks) when nothing
// in the release notes touches our code. An empty answer is no comment
// either.
func worthAComment(answer string) bool {
	s := strings.Trim(strings.TrimSpace(answer), "`")
	return strings.TrimSpace(s) != "" && strings.TrimSpace(s) != "NOTHING"
}

// reviews starts a review agent on each PR that asks you for a review: one
// per head commit, so a request after new pushes gets a fresh review once the
// old worktree is gone. Not forks (no branch to check out) or Renovate's.
func (r *round) reviews(ctx context.Context, name, dir, gh string, branches map[string]bool) error {
	prs, err := r.w.reviewRequests(ctx, dir)
	if err != nil {
		return err
	}
	started := 0
	for _, p := range prs {
		if p.FromFork || p.Author.Login == r.cfg.Author {
			continue
		}
		key := fmt.Sprintf("%s#%d", gh, p.Number)
		switch {
		case branches[p.HeadRefName]:
			r.skipf("%s: no review, a worktree for %s is there", key, p.HeadRefName)
		case has(r.st.Reviews, key+" "+p.HeadRefOid):
			r.skipf("%s: no review, an agent had %s already", key, short(p.HeadRefOid))
		case started >= r.cfg.MaxReviews:
			r.skipf("%s: review next round, started %d already", key, r.cfg.MaxReviews)
		default:
			started++
			r.logf("%s: start a review agent on %s (%s)", key, p.HeadRefName, p.URL)
			text := fmt.Sprintf("Review PR %s for me. First give a high-level summary of what the PR changes and why. Then review it with the code-review skill. Keep everything here; post nothing on GitHub and push nothing.", p.URL)
			if err := r.emit(start{Start: text, Key: "review " + key + " " + p.HeadRefOid, Repo: name, Branch: p.HeadRefName, Base: "origin/" + p.HeadRefName}); err != nil {
				return err
			}
			r.st.Reviews = append(r.st.Reviews, key+" "+p.HeadRefOid)
			r.save()
		}
	}
	return nil
}

func (r *round) emit(s start) error {
	if r.dryRun {
		return nil
	}
	if err := r.out.Encode(s); err != nil {
		return fmt.Errorf("%w: %v", errOutput, err)
	}
	return nil
}

// save keeps the state after each start or comment. When it fails, Hagos
// still starts nothing twice (it keeps the keys), but a comment may come
// again, so it says so.
func (r *round) save() {
	if r.dryRun {
		return
	}
	if err := r.st.save(); err != nil {
		r.logf("could not save what it did, so it may do it again: %v", err)
	}
}

func short(sha string) string { return sha[:min(7, len(sha))] }
