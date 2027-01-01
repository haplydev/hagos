package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/manifest"
)

// Which repos use each other (#363), from the npm packages in their
// package.json files. To read all repos takes about a second, too long for a
// list that must open at once. So what they said last is saved, and the watch
// service keeps it fresh.

const (
	packagesTick = time.Hour
	// Without a watch service, the list itself reads again what is older.
	packagesOld = 24 * time.Hour
	// How long the list waits for that. It opens without the rest.
	packagesWait = 3 * time.Second
	// The watch service has more time, as nobody waits for it.
	packagesWatchWait = 2 * time.Minute
)

// repoPackages is what the package.json files of a repo say.
type repoPackages struct {
	Commit  string    `json:"commit,omitempty"` // "" for a repo with no origin
	Checked time.Time `json:"checked"`
	Makes   []string  `json:"makes,omitempty"` // the packages others can install
	Uses    []string  `json:"uses,omitempty"`  // the packages of others
}

// packagesFile has the repoPackages of each repo, by path. It is a cache:
// when two write at once the last one wins, and the other's repos are read
// again.
func packagesFile() string { return filepath.Join(config.StateDir(), "repo-packages.json") }

func loadPackages() map[string]repoPackages {
	saved := map[string]repoPackages{}
	data, err := os.ReadFile(packagesFile())
	if err != nil || json.Unmarshal(data, &saved) != nil || saved == nil {
		return map[string]repoPackages{} // read them all again
	}
	return saved
}

// packagesOf is what each of repos makes and uses, by path. The ones that
// were not looked at for old are looked at now. A repo that cannot be read
// keeps what it had, and is in the error.
func packagesOf(ctx context.Context, repos []config.KnownRepo, old time.Duration) (map[string]repoPackages, error) {
	saved := loadPackages()
	now := time.Now()

	type answer struct {
		repoPackages
		err error
	}
	answers := eachRepo(repos, func(kr config.KnownRepo) answer {
		had, ok := saved[kr.Path]
		if age := now.Sub(had.Checked); ok && age >= 0 && age < old {
			return answer{repoPackages: had}
		}
		got, err := readPackages(ctx, kr.Path, had)
		if err != nil {
			return answer{had, fmt.Errorf("%s: %w", kr.Name, err)}
		}
		got.Checked = now
		return answer{repoPackages: got}
	})

	// Only the repos that are here, so one that is gone leaves the file.
	all := map[string]repoPackages{}
	var errs []error
	for i, kr := range repos {
		a := answers[i]
		if a.err != nil {
			errs = append(errs, a.err)
		}
		if !a.Checked.IsZero() {
			all[kr.Path] = a.repoPackages
		}
	}

	same := func(x, y repoPackages) bool { return x.Checked.Equal(y.Checked) }
	if !maps.EqualFunc(all, saved, same) {
		if err := savePackages(all); err != nil {
			errs = append(errs, err)
		}
	}
	return all, errors.Join(errs...)
}

func savePackages(all map[string]repoPackages) error {
	data, err := json.Marshal(all)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(config.StateDir(), 0o755); err != nil {
		return err
	}
	return config.WriteFileAtomic(packagesFile(), data, 0o600)
}

// readPackages reads the repo in dir, or gives had when it is still at the
// same commit.
func readPackages(ctx context.Context, dir string, had repoPackages) (repoPackages, error) {
	commit := manifest.Commit(ctx, git.Output, dir)
	if commit != "" && commit == had.Commit {
		return had, nil
	}
	files, _, err := manifest.Read(ctx, git.Output, dir, commit)
	if err != nil {
		return repoPackages{}, err
	}

	makes, uses := packagesIn(files)
	return repoPackages{Commit: commit, Makes: slices.Sorted(maps.Keys(makes)), Uses: slices.Sorted(maps.Keys(uses))}, nil
}

// packagesIn are the packages files make for others, and the ones of others
// that they use.
func packagesIn(files []manifest.Manifest) (makes, uses map[string]bool) {
	own := map[string]bool{}
	makes, uses = map[string]bool{}, map[string]bool{}
	for _, m := range files {
		if m.Name != "" {
			own[m.Name] = true
			if m.Private != true {
				makes[m.Name] = true
			}
		}
		for _, deps := range []map[string]string{m.Dependencies, m.DevDependencies, m.OptionalDependencies} {
			for name := range deps {
				uses[name] = true
			}
		}
	}
	maps.DeleteFunc(uses, func(name string, _ bool) bool { return own[name] })
	return makes, uses
}

// packagesWatch keeps the saved packages fresh.
type packagesWatch struct {
	a    *app
	told string // the last error, told once
}

func (w *packagesWatch) tick(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, packagesWatchWait)
	defer cancel()
	_, err := packagesOf(ctx, config.WorkRepos(w.a.cfg), 0)
	if errors.Is(ctx.Err(), context.Canceled) {
		return // the watch stops
	}

	text := ""
	if err != nil {
		text = oneLine(err.Error())
	}
	if text != "" && text != w.told {
		logf("cannot read which packages all repos use: %s", text)
	}
	w.told = text
}

// uses is, for each repo in the book, the places of the repos whose packages
// it has.
func (b *repoBook) uses(packages map[string]repoPackages) [][]int {
	makers := map[string][]int{}
	for i, kr := range b.repos {
		for _, name := range packages[kr.Path].Makes {
			makers[name] = append(makers[name], i)
		}
	}

	out := make([][]int, len(b.repos))
	for i, kr := range b.repos {
		for _, name := range packages[kr.Path].Uses {
			out[i] = append(out[i], makers[name]...)
		}
		slices.Sort(out[i])
		out[i] = slices.Compact(out[i])
	}
	return out
}
