package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/connect"
	"github.com/haplydev/hagos/internal/connect/hub"
)

// fakeConnect plays GitHub's device flow and Connect, with one repo that has
// the remote github.com/team/app.
type fakeConnect struct {
	me      connect.Me // who logs in
	reached []string
	repos   int // questions about repos
	install int // the question from which the App is installed
	status  int // what Connect answers about repos, when not 0
	logins  int
	forgot  int
	opened  []string
}

func newFakeConnect(t *testing.T) (*fakeConnect, *app) {
	t.Helper()
	f := &fakeConnect{me: connect.Me{ID: 11, Login: "alice"}, reached: []string{"team/app"}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)

	oldGitHub, oldOpen, oldWait, oldPoll, oldFleet, oldUnit := hub.GitHub, openURL, installWait, installPoll, fleetMachine, hub.DevicePollUnit
	t.Cleanup(func() {
		hub.GitHub, openURL, installWait, installPoll, fleetMachine, hub.DevicePollUnit = oldGitHub, oldOpen, oldWait, oldPoll, oldFleet, oldUnit
	})
	hub.GitHub = srv.URL
	hub.DevicePollUnit = time.Millisecond
	openURL = func(url string) error { f.opened = append(f.opened, url); return nil }
	installWait, installPoll = 5*time.Second, time.Millisecond
	fleetMachine = func() bool { return false }

	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_CONNECT_URL", srv.URL)
	if err := os.MkdirAll(config.ConfigHome(), 0o755); err != nil {
		t.Fatal(err)
	}

	bin := gitOnlyPath(t)
	for name, script := range map[string]string{
		"hagos-bot": "exit 0",
		"gh": `case "$*" in
*memberships*) echo team ;;
*) echo "11 alice" ;;
esac`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":/bin:/usr/bin")

	repos := t.TempDir()
	repo := filepath.Join(repos, "app")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitOut(t, repo, "init", "-q")
	gitOut(t, repo, "remote", "add", "origin", "git@github.com:team/app.git")
	return f, &app{cfg: config.Config{ReposDirs: []string{repos}}}
}

func (f *fakeConnect) serve(w http.ResponseWriter, r *http.Request) {
	say := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch r.URL.Path {
	case "/login/device/code":
		f.logins++
		say(map[string]any{"device_code": "dev", "user_code": "ABCD-1234", "verification_uri": hub.GitHub + "/login/device", "expires_in": 900, "interval": 1})
	case "/login/oauth/access_token":
		say(map[string]any{"access_token": "ghu_1", "refresh_token": "ghr_1", "expires_in": 28800})
	case "/v1/info":
		say(connect.Info{ClientID: "login-app", App: "hagos-bot"})
	case "/v1/whoami":
		say(f.me)
	case "/v1/repos":
		f.repos++
		if f.status != 0 {
			http.Error(w, "no", f.status)
			return
		}
		out := connect.Repos{Repos: []string{}}
		if f.repos >= f.install {
			out.Repos = f.reached
		}
		say(out)
	case "/v1/forget":
		f.forgot++
		w.WriteHeader(http.StatusNoContent)
	}
}

func readConfig(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(homeConfig())
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

func writeConfig(t *testing.T, text string) {
	t.Helper()
	if err := os.WriteFile(homeConfig(), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// runConnect runs hagos connect, and gives what it printed.
func runConnect(t *testing.T, a *app, args ...string) (string, error) {
	t.Helper()
	var err error
	out := captureStdout(t, func() { err = a.connectCmd(args) })
	return out, err
}

func TestConnect(t *testing.T) {
	f, a := newFakeConnect(t)
	f.install = 3
	out, err := runConnect(t, a)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"ABCD-1234", "logged in as alice", "https://github.com/apps/hagos-bot/installations/new", "hagos-bot reaches team/app", "@hagos-bot fix this", "hagos watch --install"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if got := readConfig(t); got != "[plugins.bot]\nconnect = true\n" {
		t.Errorf("config = %q", got)
	}
	if !slices.Equal(f.opened, []string{hub.GitHub + "/login/device", "https://github.com/apps/hagos-bot/installations/new"}) {
		t.Errorf("opened %q", f.opened)
	}
	first, err := hub.Load()
	if err != nil {
		t.Fatal(err)
	}

	// Again: nothing is missing.
	if out, err := runConnect(t, a); err != nil || f.logins != 1 || len(f.opened) != 2 {
		t.Errorf("again: %v, %d logins\n%s", err, f.logins, out)
	}
	if again, _ := hub.Load(); again == nil || again.Hub != first.Hub {
		t.Error("another hub the second time")
	}

	// Off takes all of it back, and is fine twice.
	if out, err := runConnect(t, a, "off"); err != nil || f.forgot != 1 {
		t.Errorf("off: %v\n%s", err, out)
	}
	if got := readConfig(t); strings.TrimSpace(got) != "" {
		t.Errorf("config after off = %q", got)
	}
	for _, name := range []string{"connect.json", "connect.lock"} {
		if _, err := os.Stat(filepath.Join(config.ConfigHome(), name)); !os.IsNotExist(err) {
			t.Errorf("%s is still there", name)
		}
	}
	if out, err := runConnect(t, a, "off"); err != nil || !strings.Contains(out, "not connected") {
		t.Errorf("off again: %v\n%s", err, out)
	}
}

func TestConnectStopsWithTheConfigAsItWas(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(f *fakeConnect, t *testing.T)
		want  string
		login bool // it keeps the login for the next try
	}{
		"another user in the browser":     {func(f *fakeConnect, _ *testing.T) { f.me = connect.Me{ID: 22, Login: "bob"} }, "same user", false},
		"Connect is down after the login": {func(f *fakeConnect, _ *testing.T) { f.status = http.StatusBadGateway }, "HTTP 502", true},
		"no bot plugin": {func(_ *fakeConnect, t *testing.T) {
			bin, _, _ := strings.Cut(os.Getenv("PATH"), ":")
			if err := os.Remove(filepath.Join(bin, "hagos-bot")); err != nil {
				t.Fatal(err)
			}
		}, "not installed", false},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := newFakeConnect(t)
			tc.setup(f, t)
			out, err := runConnect(t, a)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v\n%s", err, out)
			}
			if got := readConfig(t); got != "" {
				t.Errorf("config = %q", got)
			}
			if _, err := hub.Load(); (err == nil) != tc.login {
				t.Errorf("login: %v", err)
			}
		})
	}
}

// A member can only ask the owner, so there is nothing to wait for. The
// config is ready for when they say yes.
func TestConnectOwnerMustInstall(t *testing.T) {
	f, a := newFakeConnect(t)
	f.reached = nil
	bin, _, _ := strings.Cut(os.Getenv("PATH"), ":")
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\ncase \"$*\" in\n*memberships*) ;;\n*) echo '11 alice' ;;\nesac\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runConnect(t, a)
	if err != nil || f.repos != 1 || !strings.Contains(out, "asks an owner") || !strings.Contains(readConfig(t), "connect = true") {
		t.Errorf("%v, asked %d times\n%s", err, f.repos, out)
	}
}

func TestConnectSaysWhatHappensToYourBot(t *testing.T) {
	_, a := newFakeConnect(t)
	writeConfig(t, "[plugins.bot]\nlogin = \"my-bot\"\n")
	a.cfg.Plugins = map[string]map[string]any{"bot": {"login": "my-bot"}}

	out, err := runConnect(t, a)
	if err != nil || !strings.Contains(out, "@my-bot is now only for approvals") {
		t.Errorf("%v\n%s", err, out)
	}
}

// With very many repos, one more look would come after the wait is over.
func TestConnectDoesNotSayItWaitsWhenItCannot(t *testing.T) {
	f, a := newFakeConnect(t)
	f.reached = nil
	installWait = time.Second // one repo: a look each second

	out, err := runConnect(t, a)
	if err != nil || f.repos != 1 || strings.Contains(out, "Waiting") || !strings.Contains(out, "reaches none of your repos yet") {
		t.Errorf("%v, asked %d times\n%s", err, f.repos, out)
	}
}

func TestConnectBotIsOff(t *testing.T) {
	_, a := newFakeConnect(t)
	writeConfig(t, "[plugins.bot]\non = false\n")
	a.cfg.Plugins = map[string]map[string]any{"bot": {"on": false}}

	out, err := runConnect(t, a)
	if err != nil || !strings.Contains(out, "on = false, so nothing starts") || readConfig(t) != "[plugins.bot]\non = false\nconnect = true\n" {
		t.Errorf("%v\n%s\n%s", err, out, readConfig(t))
	}
}

func TestConnectShow(t *testing.T) {
	_, a := newFakeConnect(t)
	a.o.show = true
	if out, err := runConnect(t, a); err != nil || !strings.Contains(out, "not connected") {
		t.Errorf("before: %v\n%s", err, out)
	}
	a.o.show = false
	if _, err := runConnect(t, a); err != nil {
		t.Fatal(err)
	}

	a.o.show = true
	before := readConfig(t)
	out, err := runConnect(t, a)
	if err != nil || !strings.Contains(out, "as alice") || !strings.Contains(out, "reaches team/app") || readConfig(t) != before {
		t.Errorf("after: %v\n%s", err, out)
	}
}

func TestConnectRefusesWhatItCannotUse(t *testing.T) {
	for name, tc := range map[string]struct {
		o    options
		args []string
	}{
		"--on":       {o: options{on: "vm-1"}},
		"--repo":     {o: options{repo: "app"}},
		"--here":     {o: options{here: true}},
		"--all":      {o: options{all: true}},
		"a prompt":   {args: []string{"the", "form"}},
		"off --show": {o: options{show: true}, args: []string{"off"}},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := newFakeConnect(t)
			a.o = tc.o
			if out, err := runConnect(t, a, tc.args...); err == nil || f.logins != 0 {
				t.Errorf("no error\n%s", out)
			}
		})
	}
}

func TestSetBotConnect(t *testing.T) {
	for name, tc := range map[string]struct{ before, on, off string }{
		"no config": {"", "[plugins.bot]\nconnect = true\n", ""},
		"a bot of yours": {"harness = \"claude\"\n\n[plugins.bot]\nlogin = \"my-bot\" # mine\n\n[plugins.ask]\nmodel = \"sonnet\"\n",
			"harness = \"claude\"\n\n[plugins.bot]\nlogin = \"my-bot\" # mine\nconnect = true\n\n[plugins.ask]\nmodel = \"sonnet\"\n",
			"harness = \"claude\"\n\n[plugins.bot]\nlogin = \"my-bot\" # mine\n\n[plugins.ask]\nmodel = \"sonnet\"\n"},
		"it was false": {"[plugins.bot]\nconnect = false\nship = false\n", "[plugins.bot]\nconnect = true\nship = false\n", "[plugins.bot]\nship = false\n"},
	} {
		t.Run(name, func(t *testing.T) {
			newFakeConnect(t)
			writeConfig(t, tc.before)
			if changed, err := setBotConnect(true); !changed || err != nil || readConfig(t) != tc.on {
				t.Fatalf("on = %v, %v\n%s", changed, err, readConfig(t))
			}
			if changed, err := setBotConnect(true); changed || err != nil {
				t.Errorf("on again = %v, %v", changed, err)
			}
			if changed, err := setBotConnect(false); !changed || err != nil || strings.TrimSpace(readConfig(t)) != strings.TrimSpace(tc.off) {
				t.Errorf("off = %v, %v\n%s", changed, err, readConfig(t))
			}
		})
	}

	for _, text := range []string{"[plugins]\nbot = { login = \"my-bot\" }\n", "[broken\n"} {
		t.Run(fmt.Sprintf("%.20q", text), func(t *testing.T) {
			newFakeConnect(t)
			writeConfig(t, text)
			if _, err := setBotConnect(true); err == nil || readConfig(t) != text {
				t.Errorf("err = %v, config = %q", err, readConfig(t))
			}
		})
	}
}
