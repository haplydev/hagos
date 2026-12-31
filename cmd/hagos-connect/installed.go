package main

import (
	"context"
	"fmt"
	"maps"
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
	// when an installation changes, so a new one does not wait for this.
	missAge = time.Minute
	// listTime is the most time one list may take.
	listTime = 30 * time.Second
)

// installed knows where the App is: from one list of all installations, and
// one of the repos in each. To ask with the App's key for each name would let
// a few users take the calls it has for all.
type installed struct {
	reading  sync.Mutex // held while it reads the installations, so that is done once
	mu       sync.Mutex // for what is below; never held while it asks GitHub
	accounts map[string]int64
	at       time.Time
	repos    map[int64]*repoList
}

// repoList is the repos of one installation. It has its own lock, so one
// with very many repos holds up only those who ask about them.
type repoList struct {
	mu      sync.Mutex // held while it reads the list
	token   string     // only for who may do what in these repos
	tokenAt time.Time
	names   map[string]bool
	at      time.Time
}

// forget lets the next question about the installation read its lists again.
func (in *installed) forget(installation int64) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.at = time.Time{}
	delete(in.repos, installation)
}

func (in *installed) account(owner string) (id int64, at time.Time) {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.accounts[owner], in.at
}

func (in *installed) list(installation int64) *repoList {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.repos[installation] == nil {
		in.repos[installation] = &repoList{}
	}
	return in.repos[installation]
}

func fresh(at, now time.Time, has bool) bool {
	age := listAge
	if !has {
		age = missAge
	}
	return now.Sub(at) < age
}

// installation is the App's installation on the account, or 0.
func (g *github) installation(ctx context.Context, owner string, now time.Time) (int64, error) {
	in := &g.installed
	if id, at := in.account(owner); fresh(at, now, id != 0) {
		return id, nil
	}
	in.reading.Lock()
	defer in.reading.Unlock()
	if id, at := in.account(owner); fresh(at, now, id != 0) { // someone else read it
		return id, nil
	}

	ctx, cancel := context.WithTimeout(ctx, listTime)
	defer cancel()
	all, err := g.app.Installations(ctx, permissions)
	if err != nil {
		return 0, err
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	in.accounts, in.at = all, now
	has := map[int64]bool{}
	for _, id := range all {
		has[id] = true
	}
	maps.DeleteFunc(in.repos, func(id int64, _ *repoList) bool { return !has[id] })
	return all[owner], nil
}

// tokenFor gives a token to ask who may do what in the repo, or "" when the
// App is not there.
func (g *github) tokenFor(ctx context.Context, repo string, now time.Time) (string, error) {
	repo = strings.ToLower(repo)
	owner, _, _ := strings.Cut(repo, "/")
	id, err := g.installation(ctx, owner, now)
	if id == 0 || err != nil {
		return "", err
	}

	l := g.installed.list(id)
	l.mu.Lock()
	defer l.mu.Unlock()
	if !fresh(l.at, now, l.names[repo]) {
		if err := g.readRepos(ctx, id, l, now); err != nil {
			return "", err
		}
	}
	if !l.names[repo] {
		return "", nil
	}
	return l.token, nil
}

// readRepos reads which repos the installation has. Only the token costs a
// call with the App's key, the rest are the installation's own.
func (g *github) readRepos(ctx context.Context, installation int64, l *repoList, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, listTime)
	defer cancel()
	if !fresh(l.tokenAt, now, true) {
		token, err := g.app.MetadataToken(ctx, installation)
		if err != nil {
			return err
		}
		l.token, l.tokenAt = token, now
	}

	const perPage = 100
	names := map[string]bool{}
	for page := 1; ; page++ {
		var res struct {
			Repos []struct {
				Name string `json:"full_name"`
			} `json:"repositories"`
		}
		if _, err := g.do(ctx, http.MethodGet, fmt.Sprintf("/installation/repositories?per_page=%d&page=%d", perPage, page), l.token, nil, &res); err != nil {
			l.tokenAt = time.Time{} // it may be the token
			return err
		}
		for _, r := range res.Repos {
			names[strings.ToLower(r.Name)] = true
		}
		if len(res.Repos) < perPage {
			l.names, l.at = names, now
			return nil
		}
	}
}

// reads tells whether the App is on the repo and the user may read it.
func (g *github) reads(ctx context.Context, repo, login string, now time.Time) (bool, error) {
	token, err := g.tokenFor(ctx, repo, now)
	if token == "" || err != nil {
		return false, err
	}
	access, err := g.access(ctx, token, repo, login)
	return err == nil && access != "none" && access != "", err
}
