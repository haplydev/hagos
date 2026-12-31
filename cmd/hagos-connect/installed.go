package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// listAge is how long it uses a list of installations or repos. A token
	// may be that old when the list is read, and lives for an hour, so this
	// must be under half of that.
	listAge = 25 * time.Minute
	// missAge is how old a list must be before it is read again for a name
	// that is not in it, so made-up names cost next to nothing. GitHub tells
	// when an installation changes, so a new one does not wait for this. It
	// is also how long it remembers that a list could not be read.
	missAge = time.Minute
	// listTime is the most time one list may take.
	listTime = 2 * time.Minute
)

// installed knows where the App is: from one list of all installations, and
// one of the repos in each. To ask with the App's key for each name would let
// a few users take the calls it has for all.
type installed struct {
	accounts list[int64] // the installation of each account

	mu    sync.Mutex
	repos map[int64]*repoList // by installation
}

type repoList struct {
	list[bool]

	tokenMu sync.Mutex
	token   string // only for who may do what in these repos
	tokenAt time.Time
}

// forget lets the next question about the installation read its repos again.
func (in *installed) forget(installation int64) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if l := in.repos[installation]; l != nil {
		l.expire()
	}
}

func (in *installed) of(installation int64) *repoList {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.repos[installation] == nil {
		in.repos[installation] = &repoList{}
	}
	return in.repos[installation]
}

// list is a list from GitHub, by names in lower case. It is read in the
// background, once for all who ask: one who hangs up stops nothing, so
// nobody can make it start over and over.
type list[V any] struct {
	mu      sync.Mutex
	names   map[string]V
	at      time.Time
	err     error         // of the last read
	reading chan struct{} // closed when the read is done; nil when none runs
	changed bool          // expired since the read began
}

func (l *list[V]) expire() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.at = time.Time{}
	l.changed = true
}

// get looks a name up, and first reads the list when it is too old. It waits
// for two reads at most: changes that come all the time must not keep it.
func (l *list[V]) get(ctx context.Context, name string, now func() time.Time, read func(context.Context) (map[string]V, error)) (v V, has bool, err error) {
	for reads := 0; ; reads++ {
		l.mu.Lock()
		v, has = l.names[name]
		age := missAge
		if has && l.err == nil {
			age = listAge
		}
		if now().Sub(l.at) < age || reads == 2 {
			err = l.err
			l.mu.Unlock()
			return v, has && err == nil, err
		}
		if l.reading == nil {
			l.reading, l.changed = make(chan struct{}), false
			go l.read(context.WithoutCancel(ctx), now, read)
		}
		done := l.reading
		l.mu.Unlock()

		select {
		case <-done:
		case <-ctx.Done():
			return v, false, ctx.Err()
		}
	}
}

func (l *list[V]) read(ctx context.Context, now func() time.Time, read func(context.Context) (map[string]V, error)) {
	ctx, cancel := context.WithTimeout(ctx, listTime)
	defer cancel()
	names, err := read(ctx)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err == nil {
		l.names = names
	}
	l.err, l.at = err, now()
	if l.changed {
		l.at = time.Time{} // what it read may be from before the change
	}
	close(l.reading)
	l.reading = nil
}

// tokenFor gives a token to ask who may do what in the repo, or "" when the
// App is not there.
func (g *github) tokenFor(ctx context.Context, repo string) (string, error) {
	repo = strings.ToLower(repo)
	owner, _, _ := strings.Cut(repo, "/")
	id, has, err := g.installed.accounts.get(ctx, owner, g.now, g.readAccounts)
	if !has || err != nil {
		return "", err
	}
	l := g.installed.of(id)
	_, has, err = l.get(ctx, repo, g.now, func(ctx context.Context) (map[string]bool, error) { return g.readRepos(ctx, id, l) })
	if !has || err != nil {
		return "", err
	}
	l.tokenMu.Lock()
	defer l.tokenMu.Unlock()
	return l.token, nil
}

func (g *github) readAccounts(ctx context.Context) (map[string]int64, error) {
	all, err := g.app.Installations(ctx, permissions)
	if err != nil {
		return nil, err
	}
	has := map[int64]bool{}
	for _, id := range all {
		has[id] = true
	}
	g.installed.mu.Lock()
	defer g.installed.mu.Unlock()
	for id := range g.installed.repos {
		if !has[id] {
			delete(g.installed.repos, id)
		}
	}
	return all, nil
}

// readRepos reads which repos the installation has. Only the token costs a
// call with the App's key, the rest are the installation's own.
func (g *github) readRepos(ctx context.Context, installation int64, l *repoList) (map[string]bool, error) {
	names := map[string]bool{}
	l.tokenMu.Lock()
	token, tokenAt := l.token, l.tokenAt
	l.tokenMu.Unlock()
	if g.now().Sub(tokenAt) >= listAge {
		var err error
		tokenAt = g.now()
		token, err = g.app.MetadataToken(ctx, installation)
		if status(err) == http.StatusNotFound {
			return names, nil // uninstalled since the list of installations
		}
		if err != nil {
			return nil, err
		}
		l.setToken(token, tokenAt)
	}

	const perPage = 100
	for page := 1; ; page++ {
		var res struct {
			Repos []struct {
				Name string `json:"full_name"`
			} `json:"repositories"`
		}
		if _, err := g.do(ctx, http.MethodGet, fmt.Sprintf("/installation/repositories?per_page=%d&page=%d", perPage, page), token, nil, &res); err != nil {
			if status(err) == http.StatusUnauthorized {
				l.setToken("", time.Time{})
			}
			return nil, err
		}
		for _, r := range res.Repos {
			names[strings.ToLower(r.Name)] = true
		}
		if len(res.Repos) < perPage {
			return names, nil
		}
	}
}

func (l *repoList) setToken(token string, at time.Time) {
	l.tokenMu.Lock()
	defer l.tokenMu.Unlock()
	l.token, l.tokenAt = token, at
}

// reads tells whether the App is on the repo and the user may read it. An
// error means that it does not know.
func (g *github) reads(ctx context.Context, repo, login string) (bool, error) {
	token, err := g.tokenFor(ctx, repo)
	if token == "" || err != nil {
		return false, err
	}
	access, err := g.access(ctx, token, repo, login)
	if permanent(err) {
		return false, nil // the repo or the user is gone
	}
	return err == nil && access != "none" && access != "", err
}
