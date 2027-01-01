package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/connect"
)

// fake plays GitHub's login pages and Connect.
type fake struct {
	mu      sync.Mutex
	url     string
	good    string   // the token Connect takes
	refresh string   // the refresh token GitHub takes, once
	made    int      // tokens made
	answers []string // what the device flow says first
	calls   []string // to Connect: "path body"
	status  int      // what Connect answers, when not 0
	wait    string   // its Retry-After
	onMade  func()   // runs when GitHub made a token, before it answers
}

func newFake(t *testing.T) *fake {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	f := &fake{good: "ghu_0", refresh: "ghr_0"}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	old := GitHub
	GitHub = srv.URL
	t.Cleanup(func() { GitHub = old })
	return f
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	say := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch r.URL.Path {
	case "/login/device/code":
		say(map[string]any{"device_code": "dev", "user_code": "ABCD-1234", "verification_uri": GitHub + "/login/device", "expires_in": 900, "interval": 1})
		return
	case "/login/oauth/access_token":
		if len(f.answers) > 0 {
			say(map[string]string{"error": f.answers[0]})
			f.answers = f.answers[1:]
			return
		}
		if r.FormValue("grant_type") == "refresh_token" && r.FormValue("refresh_token") != f.refresh {
			say(map[string]string{"error": "bad_refresh_token"})
			return
		}
		f.made++
		f.good, f.refresh = fmt.Sprintf("ghu_%d", f.made), fmt.Sprintf("ghr_%d", f.made)
		if f.onMade != nil {
			f.onMade()
			time.Sleep(50 * time.Millisecond)
		}
		say(map[string]any{"access_token": f.good, "refresh_token": f.refresh, "expires_in": 28800})
		return
	}

	var body json.RawMessage
	_ = json.NewDecoder(r.Body).Decode(&body)
	if r.Header.Get("Authorization") != "Bearer "+f.good {
		http.Error(w, "GitHub does not know this login", http.StatusUnauthorized)
		return
	}
	f.calls = append(f.calls, strings.TrimSpace(r.URL.Path+" "+string(body)))
	if f.status != 0 {
		w.Header().Set("Retry-After", f.wait)
		http.Error(w, "no:\x1b[31m "+http.StatusText(f.status)+"\nmore", f.status)
		return
	}
	switch r.URL.Path {
	case "/v1/whoami":
		say(connect.Me{ID: 11, Login: "alice"})
	case "/v1/repos":
		say(connect.Repos{Repos: []string{"team/app"}})
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// login saves a login whose token ends then.
func (f *fake) login(t *testing.T, expires time.Time) {
	t.Helper()
	l := &Login{URL: f.url, App: "hagos-bot", ClientID: "app", Hub: "hub-hub-hub-hub-1", User: connect.Me{ID: 11, Login: "alice"},
		Since: time.Now(), Access: "ghu_0", Refresh: "ghr_0", Expires: expires}
	if err := l.Save(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestDeviceFlow(t *testing.T) {
	f := newFake(t)
	f.answers = []string{"authorization_pending"}
	code, err := StartLogin(t.Context(), "app")
	if err != nil || code.User != "ABCD-1234" {
		t.Fatalf("code = %+v, %v", code, err)
	}
	code.interval = time.Millisecond

	token, err := code.Wait(t.Context(), "app")
	if err != nil || token.Access != "ghu_1" || token.Refresh != "ghr_1" || time.Until(token.Expires) < 7*time.Hour {
		t.Errorf("token = %+v, %v", token, err)
	}

	for answer, want := range map[string]string{"access_denied": "said no", "expired_token": "too old", "device_flow_disabled": "device_flow_disabled"} {
		f.answers = []string{answer}
		if _, err := code.Wait(t.Context(), "app"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", answer, err)
		}
	}
}

func TestLoginFile(t *testing.T) {
	f := newFake(t)
	if _, err := Load(); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("no file: %v", err)
	}
	f.login(t, time.Time{})
	info, err := os.Stat(File())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v", info.Mode(), err)
	}

	for _, data := range []string{"", "{", "{}", `{"url": "http://evil.example", "app": "hagos-bot", "client_id": "a", "hub": "h", "user": {"id": 1, "login": "a"}, "since": "2027-01-01T00:00:00Z", "access_token": "x"}`} {
		if err := os.WriteFile(File(), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if l, err := Load(); err == nil {
			t.Errorf("%q gave %+v", data, l)
		}
	}
}

func TestCheckURL(t *testing.T) {
	for url, ok := range map[string]bool{
		DefaultURL: true, "https://connect.hagos.dev/": true, "http://127.0.0.1:8080": true, "http://localhost:8080": true, "http://[::1]:8080": true,
		"http://connect.hagos.dev": false, "http://localhost.evil.example": false, "https://me@connect.hagos.dev": false, "https://x.example/path": false, "connect.hagos.dev": false, "": false,
	} {
		if err := CheckURL(url); (err == nil) != ok {
			t.Errorf("%q: %v", url, err)
		}
	}
}

func TestOldTokenIsMadeNewOnce(t *testing.T) {
	f := newFake(t)
	f.login(t, time.Now().Add(time.Minute))

	// The watch service and hagos connect at the same time: GitHub takes the
	// refresh token once.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := new(Client).Me(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	l, err := Load()
	if err != nil || f.made != 1 || l.Access != "ghu_1" || l.Refresh != "ghr_1" || l.Hub != "hub-hub-hub-hub-1" {
		t.Errorf("made %d, login %+v, %v", f.made, l, err)
	}
}

func TestStoppedWhileTheTokenIsMadeNew(t *testing.T) {
	f := newFake(t)
	f.login(t, time.Now().Add(time.Minute))
	ctx, stop := context.WithCancel(t.Context())
	f.onMade = stop
	_, _ = new(Client).Me(ctx)
	if l, err := Load(); err != nil || f.made != 1 || l.Access != "ghu_1" {
		t.Errorf("the new token is lost: %+v, %v (made %d)", l, err, f.made)
	}
}

func TestOffWhileAnotherWaitsForTheLock(t *testing.T) {
	f := newFake(t)
	f.login(t, time.Now().Add(time.Minute))
	unlock, err := lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	waited := make(chan error, 1)
	go func() {
		_, err := new(Client).Me(t.Context())
		waited <- err
	}()
	time.Sleep(100 * time.Millisecond)
	for _, file := range []string{File(), lockFile()} {
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	unlock()

	if err := <-waited; !errors.Is(err, ErrNotConnected) || f.made != 0 {
		t.Errorf("err = %v, %d tokens made", err, f.made)
	}
	if _, err := os.Stat(lockFile()); !os.IsNotExist(err) {
		t.Error("the lock file is left")
	}
}

func TestTokenConnectRefuses(t *testing.T) {
	f := newFake(t)
	f.login(t, time.Now().Add(time.Hour))
	c := new(Client)

	f.good = "another"
	if me, err := c.Me(t.Context()); err != nil || me.Login != "alice" || f.made != 1 {
		t.Errorf("not made new: %+v, %v (made %d)", me, err, f.made)
	}

	// Taken back on GitHub: the refresh token does not work either.
	f.good, f.refresh = "another", "another"
	if _, err := c.Me(t.Context()); !errors.Is(err, ErrLoggedOut) || !Permanent(err) {
		t.Errorf("err = %v", err)
	}
}

func TestErrors(t *testing.T) {
	f := newFake(t)
	f.login(t, time.Time{})
	c := new(Client)
	for status, permanent := range map[int]bool{http.StatusGone: true, http.StatusForbidden: true, http.StatusTooManyRequests: false, http.StatusBadGateway: false} {
		f.status, f.wait = status, "60"
		err := c.React(t.Context(), "ticket", "EYES")
		e, ok := errors.AsType[*Error](err)
		if !ok || Permanent(err) != permanent || e.Wait != time.Minute || strings.ContainsAny(err.Error(), "\x1b\n") {
			t.Errorf("%d: %#v", status, err)
		}
	}
	f.status = http.StatusConflict
	if err := c.Take(t.Context(), "e1", true); !errors.Is(err, ErrTaken) {
		t.Errorf("take = %v", err)
	}
}

func TestReposInPieces(t *testing.T) {
	f := newFake(t)
	f.login(t, time.Time{})
	if got, err := new(Client).Repos(t.Context(), make([]string, connect.MaxRepos+1)); err != nil || len(got) != 2 || len(f.calls) != 2 {
		t.Errorf("repos = %v, %v in %d calls", got, err, len(f.calls))
	}
	if got, err := new(Client).Repos(t.Context(), nil); err != nil || got != nil || len(f.calls) != 2 {
		t.Errorf("no repos: %v, %v in %d calls", got, err, len(f.calls))
	}
}

func TestOff(t *testing.T) {
	gone := func(t *testing.T) {
		t.Helper()
		for _, file := range []string{File(), lockFile()} {
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Errorf("%s is still there", file)
			}
		}
	}

	t.Run("with an old token", func(t *testing.T) {
		f := newFake(t)
		f.login(t, time.Now().Add(-time.Hour))
		if removed, err := new(Client).Off(t.Context()); !removed || err != nil {
			t.Fatalf("off = %v, %v", removed, err)
		}
		gone(t)
		if len(f.calls) != 1 || f.calls[0] != `/v1/forget {"hub":"hub-hub-hub-hub-1"}` {
			t.Errorf("calls = %q", f.calls)
		}
		if removed, err := new(Client).Off(t.Context()); removed || !errors.Is(err, ErrNotConnected) {
			t.Errorf("again = %v, %v", removed, err)
		}
		gone(t)
	})

	t.Run("Connect is down", func(t *testing.T) {
		f := newFake(t)
		f.login(t, time.Time{})
		f.status = http.StatusBadGateway
		if removed, err := new(Client).Off(t.Context()); !removed || err == nil {
			t.Errorf("off = %v, %v", removed, err)
		}
		gone(t)
	})

	t.Run("a file it can't read", func(t *testing.T) {
		f := newFake(t)
		f.login(t, time.Time{})
		if err := os.WriteFile(File(), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if removed, err := new(Client).Off(t.Context()); !removed || err == nil {
			t.Errorf("off = %v, %v", removed, err)
		}
		gone(t)
	})
}
