package main

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
)

type fakeReviewApp struct {
	opens  int
	tokens []string
	err    error
}

func (a *fakeReviewApp) Check(context.Context) error { return nil }

func (a *fakeReviewApp) Installation(_ context.Context, repo string, permissions map[string]string) (int64, error) {
	if repo != "team/app" || !maps.Equal(permissions, map[string]string{"pull_requests": "write"}) {
		return 0, errors.New("unexpected scope")
	}
	return 19, a.err
}

func (a *fakeReviewApp) Token(ctx context.Context, repo string, permissions map[string]string) (string, error) {
	a.tokens = append(a.tokens, repo)
	if _, err := a.Installation(ctx, repo, permissions); err != nil {
		return "", err
	}
	return "app-token", nil
}

func appReviewerConfig(t *testing.T) config {
	t.Helper()
	t.Setenv("HAGOS_GITHUB_APP", `{"id":17,"slug":"hagos-bot","key_file":"/test.pem"}`)
	return cfg(t, strings.Replace(approveConfig, "hagos-bot", "app/hagos-bot", 1))
}

func TestAppReviewerConfig(t *testing.T) {
	c := appReviewerConfig(t)
	if c.appConfig.ID != 17 {
		t.Fatal("no App")
	}
	for _, env := range []string{"", "{}", `{"id":17,"slug":"other","key_file":"/test.pem"}`,
		`{"id":17,"slug":"hagos-bot","key_file":"relative.pem"}`} {
		t.Setenv("HAGOS_GITHUB_APP", env)
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "github_app") {
			t.Errorf("App metadata %s: %v", env, err)
		}
	}
	if cfg(t, approveConfig).appConfig.ID != 0 {
		t.Error("a bare login picked the App")
	}
}

func TestAppReviewerPerRepository(t *testing.T) {
	app := &fakeReviewApp{}
	f := &fake{app: app}
	token := f.world().reviewerTokens(t.Context(), appReviewerConfig(t))

	if _, err := token("other/app"); err == nil {
		t.Error("accepted an uninstalled repo")
	}
	if got, err := token("team/app"); err != nil || got != "app-token" {
		t.Errorf("failure carried over: %v", err)
	}
	if got, err := token("another/app"); err == nil || got != "" {
		t.Error("reused another repo's token")
	}
	if app.opens != 1 || !slices.Equal(app.tokens, []string{"other/app", "team/app", "another/app"}) {
		t.Errorf("app calls: %+v", app)
	}
}

func TestAppReviewerDoctor(t *testing.T) {
	f := setup(t)
	f.app = &fakeReviewApp{}
	f.repos[1].Autonomy = "automerge"
	f.origin = "git@github.com:team/app.git"
	c := appReviewerConfig(t)
	for _, problem := range []error{nil, errors.New("missing permission")} {
		f.app.err = problem
		f.pulls = []string{`{"data":{"r0":{"defaultBranchRef":{"name":"main",` + classicDismissal + `}}}}`}
		lines := doctor(t.Context(), f.world(), c)

		last := lines[len(lines)-1]
		if last.OK != (problem == nil) || !strings.Contains(last.Text, "delemarked") ||
			(problem != nil && (!strings.Contains(last.Text, problem.Error()) || last.Fix == "")) ||
			len(f.app.tokens) > 0 || len(f.posts) > 0 || f.count("gh auth") > 0 {
			t.Errorf("doctor: %+v, app %+v", lines, f.app)
		}
	}
}
