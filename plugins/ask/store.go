package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// state is what the plugin keeps in state.json, next to the wikis.
type state struct {
	// Wikis are the repos that have a wiki, by repo name.
	Wikis map[string]*wikiState `json:"wikis"`
	// Merged is when a PR was last merged in a repo, by the event's repo
	// (owner/name, or the folder name off GitHub), in lower case.
	Merged map[string]time.Time `json:"merged"`
	// Failed is when making a repo's wiki last failed, and why, so the
	// watch does not try it again each minute.
	Failed map[string]failure `json:"failed"`
}

// wikiState is one repo's wiki.
type wikiState struct {
	GitHub string `json:"github,omitempty"`
	SHA    string `json:"sha"`   // the commit it was made from
	Label  string `json:"label"` // which ref that was, like origin/main
	// Checked is when it was made, or found up to date after a merge.
	Checked time.Time `json:"checked"`
}

type failure struct {
	At    time.Time `json:"at"`
	Error string    `json:"error"`
}

func stateDir() string {
	if d := os.Getenv("AGENTCTL_PLUGIN_STATE"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "agentctl", "plugins", "ask")
}

// lock keeps the event hook, the watch and the commands from writing
// state.json at the same time: they are separate processes. Hold it only
// while reading and writing files, never while asking git or claude.
func lock() (unlock func(), err error) {
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(stateDir(), "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

func loadState() (*state, error) {
	s := &state{}
	data, err := os.ReadFile(filepath.Join(stateDir(), "state.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, s); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Join(stateDir(), "state.json"), err)
		}
	}
	if s.Wikis == nil {
		s.Wikis = map[string]*wikiState{}
	}
	if s.Merged == nil {
		s.Merged = map[string]time.Time{}
	}
	if s.Failed == nil {
		s.Failed = map[string]failure{}
	}
	return s, nil
}

func (s *state) save() error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(stateDir(), "state.json"), data)
}

// update loads the state under the lock, lets f change it, and saves it.
func update(f func(s *state)) error {
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	s, err := loadState()
	if err != nil {
		return err
	}
	f(s)
	return s.save()
}

// read loads the state under the lock.
func read() (*state, error) {
	unlock, err := lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	return loadState()
}

// mergedAt is when a PR of r was last merged, or zero.
func (s *state) mergedAt(r repo) time.Time {
	a := s.Merged[strings.ToLower(r.Name)]
	if b := s.Merged[strings.ToLower(r.GitHub)]; r.GitHub != "" && b.After(a) {
		return b
	}
	return a
}

// writeFile writes data to a temporary file and moves it into place, so
// a reader never sees half a file.
func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp-" + randomID()
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func randomID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// key is the file name for a repo: readable, with a hash so two names
// that slug the same do not share one.
func key(name string) string {
	sum := sha256.Sum256([]byte(name))
	slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(slug) > 40 {
		slug = slug[:40]
	}
	return slug + "-" + hex.EncodeToString(sum[:4])
}

func wikiPath(name string) string { return filepath.Join(stateDir(), "wikis", key(name)+".md") }

// readWiki is the wiki of a repo, or "".
func readWiki(name string) string {
	data, err := os.ReadFile(wikiPath(name))
	if err != nil {
		return ""
	}
	return string(data)
}

// wikiMax is the most of a wiki we keep: the agent is asked for a short
// one, and every question reads all of their starts.
const wikiMax = 16 << 10

// snapshotKeep is how long a copy of a repo no one has read is kept.
const snapshotKeep = 24 * time.Hour

// snapshot is a copy of the files of sha of r, in the state folder: the
// agents read it, not the main checkout, which may be on another branch or
// behind. A copy that is there is used again. Two at once each make their
// own and the first to finish wins, so neither reads half a copy.
func (w *world) snapshot(ctx context.Context, r repo, sha string) (string, error) {
	dir := filepath.Join(stateDir(), "snapshots", key(r.Name), sha)
	if _, err := os.Stat(dir); err == nil {
		now := w.now()
		_ = os.Chtimes(dir, now, now) // read now: keep it a day more
		return dir, nil
	}
	tmp, err := w.copyTo(ctx, r, sha, filepath.Join(stateDir(), "snapshots", key(r.Name)))
	if err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dir); err != nil {
		os.RemoveAll(tmp)
		if _, serr := os.Stat(dir); serr == nil {
			return dir, nil // another one was first
		}
		return "", err
	}
	return dir, nil
}

// copyTo makes a copy of the files of sha of r in a new folder in parent.
// Links that lead out of the copy are left out: the agent's --restricted
// does not follow them either, but a copy without them does not depend on
// that.
func (w *world) copyTo(ctx context.Context, r repo, sha, parent string) (string, error) {
	tmp := filepath.Join(parent, ".tmp-"+randomID())
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return "", err
	}
	err := w.extract(ctx, r.Path, sha, tmp)
	if err == nil {
		err = dropOutsideLinks(tmp)
	}
	if err != nil {
		os.RemoveAll(tmp)
		return "", fmt.Errorf("copying %s at %s: %w", r.Name, short(sha), err)
	}
	return tmp, nil
}

// wikiCopy is a copy of r at sha for one wiki, which the caller removes
// when done: a wiki is made once per commit, so it is not kept.
func (w *world) wikiCopy(ctx context.Context, r repo, sha string) (dir string, done func(), err error) {
	dir, err = w.copyTo(ctx, r, sha, filepath.Join(stateDir(), "snapshots", key(r.Name)))
	if err != nil {
		return "", nil, err
	}
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

// dropOutsideLinks removes the symlinks in dir whose target is outside
// it, or absolute. A link to a link inside that leads out is removed
// itself.
func dropOutsideLinks(dir string) error {
	return filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.Type()&os.ModeSymlink == 0 {
			return err
		}
		target, err := os.Readlink(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, filepath.Join(filepath.Dir(path), target))
		if filepath.IsAbs(target) || err != nil || !filepath.IsLocal(rel) {
			return os.Remove(path)
		}
		return nil
	})
}

// pruneSnapshots removes the copies no one has read for a day, and the
// half-made ones a crash left.
func pruneSnapshots(now time.Time) {
	repos, _ := os.ReadDir(filepath.Join(stateDir(), "snapshots"))
	for _, rd := range repos {
		base := filepath.Join(stateDir(), "snapshots", rd.Name())
		shas, _ := os.ReadDir(base)
		for _, s := range shas {
			info, err := s.Info()
			if err == nil && now.Sub(info.ModTime()) > snapshotKeep {
				_ = os.RemoveAll(filepath.Join(base, s.Name()))
			}
		}
		_ = os.Remove(base) // only when empty
	}
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
