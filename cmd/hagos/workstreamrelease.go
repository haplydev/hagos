package main

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/store"
)

// When a piece is released, for --start-after ui=released (#365). npm knows
// the commit each version was published from (gitHead): when the merge commit
// of the piece is in the one of the latest version, others can install it. A
// repo with no package on npm is released when a tag on GitHub has the commit.
//
// A release is not taken back, as a deploy is. So once it is seen it is kept
// in the state database, and what is shown on every refresh needs no network.

const (
	npmTimeout  = 20 * time.Second
	releaseKeep = 30 * 24 * time.Hour // then npm is asked again, if someone still waits

	// upgradesLabel names the packages a piece waits for. The ripple plugin
	// starts no upgrade of them in the piece's repo (plugins/ripple/world.go).
	upgradesLabel = "upgrades"
)

// releaseRetry is how long the last answer counts while it is not released.
var releaseRetry = 2 * time.Minute

var (
	npmNameRe = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*$`)
	commitRe  = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// releasePackages are the packages of the repo in dir that npm can tell the
// commit of. With none of them its tags say what is released. It refuses a
// repo that has no tag either: a piece would wait for ever.
func releasePackages(dir, repo string) ([]string, error) {
	made, err := readPackages(context.Background(), dir, repoPackages{})
	if err != nil {
		return nil, err
	}
	heads, err := npmHeads(dir, made.Makes)
	if err != nil {
		return nil, fmt.Errorf("Hagos cannot ask npm what %s has released: %w", repo, err)
	}

	var commits []string
	for _, head := range heads {
		if head != "" {
			commits = append(commits, head)
		}
	}
	// One fetch for all. Its error does not matter: an example app can have the
	// name of a package of others, and that commit is never here.
	_ = haveCommits(dir, commits...)

	var packages []string
	for _, name := range config.SortedKeys(heads) {
		if head := heads[name]; head != "" && hasCommit(dir, head) {
			packages = append(packages, name)
		}
	}
	if len(packages) > 0 {
		return packages, nil
	}

	tags, err := remoteTags(dir)
	if err != nil {
		return nil, err
	}
	if len(tags) == 0 {
		return nil, fmt.Errorf("Hagos cannot see when %s is released: it has no package on npm that says which commit it is from, and no tag on GitHub. Use =merged, or make a first release", repo)
	}
	return nil, nil
}

// released tells whether c's PR is in a release. quick asks no network.
func released(db *sql.DB, c afterPiece, quick bool) (bool, error) {
	var seen int
	if err := db.QueryRow(`SELECT COUNT(*) FROM releases WHERE sha = ?`, c.Commit).Scan(&seen); err != nil {
		return false, err
	}
	if seen > 0 || quick {
		return seen > 0, nil
	}

	key := c.Path + "|" + c.Packages + "|" + c.Commit
	if ask, ok := releaseAsks.last(key); ok {
		return false, ask.err
	}
	so, err := askRelease(c)
	if !so {
		releaseAsks.keep(key, orderAsk{err: err, at: time.Now()})
		return false, err
	}
	return true, keepRelease(db, c.Commit, time.Now())
}

func keepRelease(db *sql.DB, sha string, now time.Time) error {
	return store.Tx(db, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM releases WHERE at < ?`, now.Add(-releaseKeep).Unix()); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT OR REPLACE INTO releases (sha, at) VALUES (?, ?)`, sha, now.Unix())
		return err
	})
}

// releaseAsks are the last answers that said no. The queue, the merges and the
// phone app's Merge button share them.
var releaseAsks releaseCache

type releaseCache struct {
	mu   sync.Mutex
	asks map[string]orderAsk
}

func (r *releaseCache) last(key string) (orderAsk, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ask, ok := r.asks[key]
	return ask, ok && time.Since(ask.at) < releaseRetry
}

func (r *releaseCache) keep(key string, ask orderAsk) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.asks == nil {
		r.asks = map[string]orderAsk{}
	}
	for k, old := range r.asks {
		if time.Since(old.at) >= releaseRetry {
			delete(r.asks, k)
		}
	}
	r.asks[key] = ask
}

// askRelease asks npm, or GitHub for the tags. Of a repo with more packages
// one that has the commit is enough: Hagos cannot tell which one a PR is for.
func askRelease(c afterPiece) (bool, error) {
	if c.Packages == "" {
		return inATag(c.Path, c.Commit)
	}

	names := strings.Split(c.Packages, ",")
	heads, err := npmHeads(c.Path, names)
	failed := []error{err}
	asked := map[string]bool{}
	for _, name := range names {
		head, known := heads[name]
		if !known || asked[head] {
			continue
		}
		asked[head] = true
		if head == "" {
			failed = append(failed, fmt.Errorf("npm does not say which commit the latest %s is from", name))
			continue
		}

		err := haveCommits(c.Path, c.Commit, head)
		so := false
		if err == nil {
			so, err = isAncestor(c.Path, c.Commit, head)
		}
		if so {
			return true, nil
		}
		failed = append(failed, err)
	}
	return false, inOneLine(failed)
}

// inOneLine is errors.Join for a place with one line, like why a piece waits.
func inOneLine(errs []error) error {
	var texts []string
	for _, err := range errs {
		if err != nil {
			texts = append(texts, oneLine(err.Error()))
		}
	}
	if len(texts) == 0 {
		return nil
	}
	return errors.New(strings.Join(texts, "; "))
}

// npmHeads is npmHead for each name. The ones npm did not answer for are not in
// it, and in the error.
func npmHeads(dir string, names []string) (map[string]string, error) {
	type answer struct {
		head string
		err  error
	}
	answers := make([]answer, len(names))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			answers[i].head, answers[i].err = npmHead(dir, name)
		})
	}
	wg.Wait()

	heads := map[string]string{}
	var errs []error
	for i, a := range answers {
		if a.err != nil {
			errs = append(errs, a.err)
			continue
		}
		heads[names[i]] = a.head
	}
	return heads, inOneLine(errs)
}

// npmHead is the commit the latest version of a package was published from, or
// "" when it is not on npm or npm does not know. It runs npm in the repo, so
// its .npmrc (a private registry) counts.
func npmHead(dir, name string) (string, error) {
	if !npmNameRe.MatchString(name) {
		return "", nil // npm takes no such name
	}
	ctx, cancel := context.WithTimeout(context.Background(), npmTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "npm", "view", name+"@latest", "--json")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "NO_UPDATE_NOTIFIER=1", "npm_config_update_notifier=false")
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()

	var says struct {
		GitHead string `json:"gitHead"`
		Error   struct {
			Code    string `json:"code"`
			Summary string `json:"summary"`
		} `json:"error"`
	}
	bad := json.Unmarshal(out, &says)
	switch {
	case says.Error.Code == "E404":
		return "", nil
	case ctx.Err() != nil:
		return "", fmt.Errorf("npm view %s: no answer in %s", name, npmTimeout)
	case err != nil:
		return "", fmt.Errorf("npm view %s: %s", name, config.Truncate(termSafe(oneLine(cmp.Or(says.Error.Summary, err.Error()))), 200))
	case bad != nil:
		return "", fmt.Errorf("npm view %s: %w", name, bad)
	case !commitRe.MatchString(says.GitHead):
		return "", nil
	}
	return says.GitHead, nil
}

// remoteTags are the names of the tags on origin.
func remoteTags(dir string) (map[string]bool, error) {
	out, err := git.Output(context.Background(), dir, "", "ls-remote", "--tags", "origin")
	if err != nil {
		return nil, err
	}
	tags := map[string]bool{}
	for line := range strings.Lines(out) {
		if _, ref, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok {
			tags[strings.TrimSuffix(strings.TrimPrefix(ref, "refs/tags/"), "^{}")] = true
		}
	}
	return tags, nil
}

// inATag tells whether a tag on origin has the commit. One that is only here
// is not released yet.
func inATag(dir, commit string) (bool, error) {
	if _, err := git.RunCtx(dir, "fetch", "--quiet", "origin"); err != nil { // the tags come with it
		return false, err
	}
	out, err := git.Run(dir, "tag", "--contains", commit)
	if err != nil || out == "" {
		return false, err
	}
	remote, err := remoteTags(dir)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(strings.Fields(out), func(tag string) bool { return remote[tag] }), nil
}

// markUpgrades gives the piece the label with the packages it waits for. rest
// is argv with it.
func (a *app) markUpgrades(argv []string, after []afterPiece) (rest []string) {
	label := addUpgrades("", after)
	if label == "" || a.o.labels[upgradesLabel] != "" {
		return argv
	}

	if a.o.labels == nil {
		a.o.labels = map[string]string{}
	}
	a.o.labels[upgradesLabel] = label
	return append([]string{"--label=" + upgradesLabel + "=" + label}, argv...)
}

// addUpgrades is label with the packages in after too. None goes from it: the
// piece was told that it does the upgrade itself.
func addUpgrades(label string, after []afterPiece) string {
	var packages []string
	if label != "" {
		packages = strings.Split(label, ",")
	}
	for _, c := range after {
		if c.Packages != "" {
			packages = append(packages, strings.Split(c.Packages, ",")...)
		}
	}
	slices.Sort(packages)
	return strings.Join(slices.Compact(packages), ",")
}

// releaseWatch looks for the releases that merges here wait for. The queue asks
// by itself, but of a PR nobody merges by itself only this look tells hagos
// workstream show and the phone app that its turn has come.
type releaseWatch struct {
	told string // the last error, told once
}

func (w *releaseWatch) tick() {
	text := ""
	if err := lookForReleases(); err != nil {
		text = err.Error()
	}
	if text != "" && text != w.told {
		logf("cannot see if a piece is released: %s", text)
	}
	w.told = text
}

func lookForReleases() error {
	seen, _ := readEventState() // none yet: then nothing was followed before
	var errs []error
	for _, key := range config.SortedKeys(seen.Worktrees) {
		wt := seen.Worktrees[key]
		if wt.Machine != fleet.LocalName() || wt.Task == nil || wt.Task.Labels[workstreamLabel] == "" || prEndReason(wt.PR, wt.PRState) != "" {
			continue
		}
		order, err := readMergeOrder(wt.Path)
		if order == nil || err != nil || !slices.ContainsFunc(order.After, func(c afterPiece) bool { return c.State == afterReleased }) {
			continue // ws show says it when the order cannot be read
		}

		evs, err := readEventLog(order.Read)
		if err != nil {
			return err
		}
		db, err := store.Default()
		if err != nil {
			return err
		}
		order.see(evs)
		for _, c := range order.After {
			if c.State != afterReleased || !c.Merged || c.Commit == "" {
				continue
			}
			if _, err := released(db, c, false); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", c.Piece, err))
			}
		}
	}
	return inOneLine(errs)
}
