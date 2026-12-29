package main

import (
	"context"
	"fmt"
	"sync"
	"time"
)

type reviewApp interface {
	Check(context.Context) error
	Installation(context.Context, string, map[string]string) (int64, error)
	Token(context.Context, string, map[string]string) (string, error)
}

var reviewPermissions = map[string]string{"pull_requests": "write"}

// Open the key only when a review is ready, once per poll so rotation
// takes effect without restarting watch. A user token can serve the whole
// poll, but an App token is only good for its own repo.
func (w *world) reviewerTokens(ctx context.Context, cfg config) func(string) (string, error) {
	if cfg.appConfig.ID == 0 {
		token := sync.OnceValues(func() (string, error) { return w.reviewer(ctx, cfg.ApproveAs) })
		return func(string) (string, error) { return token() }
	}

	client := sync.OnceValues(func() (reviewApp, error) { return w.newApp(cfg.appConfig) })
	return func(repo string) (string, error) {
		app, err := client()
		if err != nil {
			return "", err
		}
		return app.Token(ctx, repo, reviewPermissions)
	}
}

// Keep doctor read-only. Check grants in parallel within the plugin's
// time budget, keeping the results in the same order as the branch rules.
func (w *world) doctorApp(ctx context.Context, cfg config, repos []reviewRepo) []doctorLine {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	app, err := w.newApp(cfg.appConfig)
	if err == nil {
		err = app.Check(ctx)
	}
	if err != nil {
		return []doctorLine{{Text: err.Error(), Fix: "check [github_app] and the private key at " + cfg.appConfig.KeyFile}}
	}

	lines := make([]doctorLine, len(repos)+1)
	lines[0] = doctorLine{OK: true, Text: "authenticated as " + cfg.ApproveAs}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 6)
	for i, repo := range repos {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			_, err := app.Installation(ctx, repo.github, reviewPermissions)
			if err != nil {
				lines[i+1] = doctorLine{Text: repo.name + ": " + err.Error(),
					Fix: fmt.Sprintf("install %s on %s and grant Pull requests read and write", cfg.appConfig.Slug, repo.github)}
				return
			}
			lines[i+1] = doctorLine{OK: true, Text: repo.name + ": " + cfg.ApproveAs + " has pull requests write access on " + repo.github}
		})
	}
	wg.Wait()
	return lines
}
