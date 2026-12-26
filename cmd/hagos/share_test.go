package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/phone"
)

// fakeTailscale puts a tailscale on PATH that serves the ports listed in
// its folder's "served" file. With a "fail" file there, "serve ... off"
// fails and leaves the port served, and with "noserve" nothing new is served.
// It returns that folder.
func fakeTailscale(t *testing.T, served ...string) string {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
dir=$(dirname "$0")
case "$*" in
"serve status --json")
	printf '{"TCP":{'
	sep=""
	for p in $(cat "$dir/served"); do printf '%s"%s":{"HTTPS":true}' "$sep" "$p"; sep=","; done
	printf '}}\n'
	;;
"status --json")
	echo '{"BackendState":"Running","CertDomains":["mac.tail1.ts.net"],"Self":{"DNSName":"mac.tail1.ts.net."}}'
	;;
"serve --bg --yes --https="*)
	if [ -e "$dir/noserve" ]; then echo "Serve is not enabled on your tailnet." >&2; exit 1; fi
	echo "${4#--https=}" >> "$dir/served"
	;;
"serve --yes --https="*" off")
	port=${3#--https=}
	if [ -e "$dir/fail" ]; then echo "error: could not talk to tailscaled" >&2; exit 1; fi
	grep -qx "$port" "$dir/served" || { echo "error: failed to remove web serve: handler does not exist" >&2; exit 1; }
	grep -vx "$port" "$dir/served" > "$dir/served.new"; mv "$dir/served.new" "$dir/served"
	;;
*) echo "unexpected: $*" >&2; exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "served"), []byte(strings.Join(served, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return dir
}

func TestUnserve(t *testing.T) {
	dir := fakeTailscale(t, "8443", "8444")
	if err := unserve(8443); err != nil {
		t.Fatal(err)
	}
	if served := servedPorts(); served[8443] || !served[8444] {
		t.Errorf("served after unserve: %v", served)
	}
	// Off already: done, not an error.
	if err := unserve(8443); err != nil {
		t.Errorf("second unserve: %v", err)
	}
	os.WriteFile(filepath.Join(dir, "fail"), nil, 0o644)
	err := unserve(8444)
	if err == nil || !strings.Contains(err.Error(), "still serves port 8444") || !strings.Contains(err.Error(), "tailscaled") {
		t.Errorf("failed unserve: %v", err)
	}
	// Tailscale does not answer: not known to be off.
	os.Remove(filepath.Join(dir, "tailscale"))
	os.WriteFile(filepath.Join(dir, "tailscale"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	if err := unserve(8444); err == nil {
		t.Error("unserve with Tailscale not answering said it worked")
	}
}

func TestStopSharingRetries(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := fakeTailscale(t, "8443")
	wt := t.TempDir()
	st := config.ShareState{Path: wt, URL: "https://mac.tail1.ts.net:8443", Port: 8443, Backend: 3001}
	if err := config.SaveShare(st); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "fail"), nil, 0o644)
	if _, err := stopSharing(wt); err == nil {
		t.Fatal("stopSharing said it worked while Tailscale still serves the port")
	}
	if _, ok := config.LoadShare(wt); !ok {
		t.Fatal("the share was forgotten while it is still served")
	}
	// The worktree is gone meanwhile (a destroy): the record still is not.
	os.RemoveAll(wt)
	os.Remove(filepath.Join(dir, "fail"))
	shared, err := stopSharing(wt)
	if err != nil || !shared {
		t.Fatalf("retry: shared=%v err=%v", shared, err)
	}
	if _, ok := config.LoadShare(wt); ok {
		t.Error("the share is still recorded after it was turned off")
	}
	if servedPorts()[8443] {
		t.Error("port 8443 is still served")
	}
}

// A worktree writes its own .hagos/share.json: it may turn off its own old
// share, but not the phone app or another worktree's share.
func TestStopSharingLegacy(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	fakeTailscale(t, "443", "8443", "8444", "8445")
	other := t.TempDir()
	config.SaveShare(config.ShareState{Path: other, URL: "https://mac.tail1.ts.net:8444", Port: 8444, Backend: 3002})
	for port, want := range map[string]bool{"8444": false, "8400": false, "443": false, "8445": true} {
		wt := t.TempDir()
		git.WriteIn(wt, config.ShareFile, []byte(`{"url":"https://mac.tail1.ts.net:`+port+`","port":`+port+`}`), 0o644)
		shared, err := stopSharing(wt)
		if err != nil || shared != want {
			t.Errorf("port %s: shared=%v err=%v, want %v", port, shared, err, want)
		}
		if _, err := os.Stat(filepath.Join(wt, config.ShareFile)); !os.IsNotExist(err) {
			t.Errorf("port %s: the old share.json is still there", port)
		}
	}
	if served := servedPorts(); !served[443] || !served[8443] || !served[8444] || served[8445] {
		t.Errorf("served = %v", served)
	}
	if phone.TailPort != 8400 {
		t.Fatalf("this test thinks the phone app is on 8400, not %d", phone.TailPort)
	}
}

// A destroy whose share Tailscale does not turn off stops before anything
// is gone, and the next destroy works.
func TestDestroyKeepsSharedWorktree(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := fakeTailscale(t, "8443")
	_, wt, _ := gitRepoWithOrigin(t)
	r, _ := git.Find(wt)
	config.SaveShare(config.ShareState{Path: wt, URL: "https://mac.tail1.ts.net:8443", Port: 8443, Backend: 3001})
	os.WriteFile(filepath.Join(dir, "fail"), nil, 0o644)
	a := &app{h: gcMux{}}
	tg := &target{repo: r, cfg: config.Default(), path: wt, branch: r.Branch}
	captureStdout(t, func() {
		if err := a.removeWorktree(tg, false, "destroy"); err == nil || !strings.Contains(err.Error(), "still shared") {
			t.Errorf("destroy: %v", err)
		}
	})
	if !config.DirExists(wt) {
		t.Fatal("the worktree was removed while its share is still served")
	}
	os.Remove(filepath.Join(dir, "fail"))
	captureStdout(t, func() {
		if err := a.removeWorktree(tg, false, "destroy"); err != nil {
			t.Fatal(err)
		}
	})
	if config.DirExists(wt) || servedPorts()[8443] {
		t.Error("the second destroy did not finish")
	}
	if _, ok := config.LoadShare(wt); ok {
		t.Error("the share is still recorded")
	}
}

// destroy --force goes on when Tailscale does not turn the share off. The
// record stays, and the watch turns the share off once Tailscale does.
func TestForcedDestroyLeavesShareForWatch(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := fakeTailscale(t, "8443")
	_, wt, _ := gitRepoWithOrigin(t)
	r, _ := git.Find(wt)
	config.SaveShare(config.ShareState{Path: wt, URL: "https://mac.tail1.ts.net:8443", Port: 8443, Backend: 3001})
	os.WriteFile(filepath.Join(dir, "fail"), nil, 0o644)
	a := &app{h: gcMux{}}
	a.o.force = true
	tg := &target{repo: r, cfg: config.Default(), path: wt, branch: r.Branch}
	captureStdout(t, func() {
		if err := a.removeWorktree(tg, false, "destroy --force"); err != nil {
			t.Fatal(err)
		}
	})
	if config.DirExists(wt) {
		t.Fatal("destroy --force did not remove the worktree")
	}
	if _, ok := config.LoadShare(wt); !ok {
		t.Fatal("the share record went, so nothing turns the share off")
	}

	left := &leftShares{}
	left.tick() // Tailscale still fails
	if _, ok := config.LoadShare(wt); !ok || !servedPorts()[8443] {
		t.Fatal("the record went while the port is served")
	}
	os.Remove(filepath.Join(dir, "fail"))
	left.tick()
	if _, ok := config.LoadShare(wt); ok || servedPorts()[8443] {
		t.Error("the watch did not turn off the share of the gone worktree")
	}
}

// destroy --force of a worktree an older Hagos shared keeps that share's
// port in the state folder, so the watch turns it off later. A port that
// file may not turn off is not kept.
func TestForcedDestroyKeepsLegacyShare(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := fakeTailscale(t, "8445")
	os.WriteFile(filepath.Join(dir, "fail"), nil, 0o644)
	a := &app{h: gcMux{}}
	a.o.force = true
	for port, keep := range map[string]bool{"8445": true, "8400": false} {
		_, wt, _ := gitRepoWithOrigin(t)
		r, _ := git.Find(wt)
		git.WriteIn(wt, config.ShareFile, []byte(`{"url":"https://mac.tail1.ts.net:`+port+`","port":`+port+`}`), 0o644)
		tg := &target{repo: r, cfg: config.Default(), path: wt, branch: r.Branch}
		captureStdout(t, func() {
			if err := a.removeWorktree(tg, false, "destroy --force"); err != nil {
				t.Fatal(err)
			}
		})
		if st, ok := config.LoadShare(wt); ok != keep || keep && (st.Port != 8445 || st.Backend != 0) {
			t.Errorf("port %s: kept %+v %v, want kept %v", port, st, ok, keep)
		}
	}
	os.Remove(filepath.Join(dir, "fail"))
	(&leftShares{}).tick()
	if servedPorts()[8445] || len(config.Shares()) != 0 {
		t.Errorf("the watch did not turn off the old share: served %v, records %v", servedPorts(), config.Shares())
	}
}

// A new worktree at the path of one that left a share does not get that
// share: it is turned off first, and while Tailscale does not answer, the
// new worktree is not made.
func TestClearLeftShare(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := fakeTailscale(t, "8443")
	path := filepath.Join(t.TempDir(), "eng-1")
	config.SaveShare(config.ShareState{Path: path, URL: "https://mac.tail1.ts.net:8443", Port: 8443, Backend: 3001})
	os.WriteFile(filepath.Join(dir, "fail"), nil, 0o644)
	if err := clearLeftShare(path); err == nil || !strings.Contains(err.Error(), "still shared") {
		t.Fatalf("with Tailscale failing: %v", err)
	}
	if _, ok := config.LoadShare(path); !ok {
		t.Fatal("the record went while the port is served")
	}
	os.Remove(filepath.Join(dir, "fail"))
	if err := clearLeftShare(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := config.LoadShare(path); ok || servedPorts()[8443] {
		t.Error("the left share is still there for the new worktree")
	}
	// Nothing left: nothing to do, and Tailscale is not asked.
	os.Remove(filepath.Join(dir, "tailscale"))
	if err := clearLeftShare(filepath.Join(t.TempDir(), "eng-2")); err != nil {
		t.Errorf("no record: %v", err)
	}
}

// A new share does not take the port of a gone worktree's record, even
// when Tailscale no longer serves it: leftShares would turn it off.
func TestFreeSharePortSkipsRecords(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	fakeTailscale(t, "8444")
	config.SaveShare(config.ShareState{Path: filepath.Join(t.TempDir(), "gone"), URL: "https://mac.tail1.ts.net:8443", Port: 8443, Backend: 3001})
	if p := freeSharePort(); p == 8443 || p == 8444 {
		t.Errorf("free port = %d, which is taken", p)
	}
}

func TestAppOwnsPort(t *testing.T) {
	primary := t.TempDir()
	wt := filepath.Join(primary, ".worktrees", "feat")
	ls := []devenv.Listener{
		{PID: 1, CWD: wt, Ports: []int{3001, 8080}},
		{PID: 2, CWD: "/usr/local/var/postgres", Ports: []int{5432}},
		{PID: 3, CWD: filepath.Join(primary, "web"), Ports: []int{3000}},
		{PID: 4, CWD: wt, Ports: []int{5432}},
		{PID: 5, CWD: "", Ports: []int{8080}}, // another user's
	}
	cases := []struct {
		dir  string
		skip []string
		port int
		want bool
	}{
		{wt, nil, 3001, true},
		{wt, nil, 5432, false}, // another program listens there too (on 127.0.0.1, say)
		{wt, nil, 8080, false}, // so does another user's
		{wt, nil, 4000, false}, // nothing listens
		{primary, []string{wt}, 3000, true},
		{primary, []string{wt}, 3001, false}, // a worktree's app is not main's
	}
	for _, c := range cases {
		if got := appOwnsPort(ls, c.dir, c.skip, c.port); got != c.want {
			t.Errorf("appOwnsPort(%s, %d) = %v, want %v", c.dir, c.port, got, c.want)
		}
	}
}
