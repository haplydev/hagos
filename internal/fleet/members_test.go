package fleet

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

func membersHome(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir()) // never your ~/.ssh
	t.Setenv("HAGOS_MACHINE", "hub-1")
	t.Setenv("HAGOS_MACHINES", "[]")
}

func mustInvite(t *testing.T, in Invite, ttl time.Duration) string {
	t.Helper()
	token, _, err := NewInvite(in, ttl)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func joinCode(err error) int {
	if je := (*JoinError)(nil); errors.As(err, &je) {
		return je.Code
	}
	return 0
}

func TestJoin(t *testing.T) {
	membersHome(t)
	now := time.Now()
	maxLoad := 1.5
	token := mustInvite(t, Invite{Group: "pool", Account: "personal", MaxAgents: 2, MaxLoad: &maxLoad, Uses: 2, Forget: 600}, time.Hour)
	if data, _ := os.ReadFile(invitesPath()); strings.Contains(string(data), token) {
		t.Fatal("the token itself is kept on disk")
	}
	vm := func(n int) (Caller, string) {
		return Caller{NodeID: "n" + strconv.Itoa(n), Node: "box.tail.ts.net"}, "100.64.0." + strconv.Itoa(n)
	}
	req := JoinRequest{Token: token, Name: "Box_1", User: "dev", Version: "v1"}
	taken := []string{"hub-1", "vm-1"}

	c1, ip1 := vm(11)
	ans, err := Join(c1, ip1, req, taken, now)
	if err != nil || ans.Name != "box-1" || ans.Hub != "hub-1" || ans.Forget != 600 {
		t.Fatalf("join = %+v, %v", ans, err)
	}
	// Again (every boot): the same name, and no use of the invite.
	if ans, err := Join(c1, ip1, req, taken, now.Add(time.Minute)); err != nil || ans.Name != "box-1" {
		t.Fatalf("join again = %+v, %v", ans, err)
	}
	if in := Invites(); len(in) != 1 || in[0].Uses != 1 {
		t.Fatalf("invites after one machine = %+v", in)
	}
	// Another machine that wants the same name gets the next free one.
	c2, ip2 := vm(12)
	if ans, err := Join(c2, ip2, req, taken, now); err != nil || ans.Name != "box-1-2" {
		t.Fatalf("second = %+v, %v", ans, err)
	}
	// The invite is used up: a third machine gets a no, the two stay.
	c3, ip3 := vm(13)
	if _, err := Join(c3, ip3, req, taken, now); joinCode(err) != http.StatusForbidden {
		t.Fatalf("third: %v", err)
	}
	if len(Invites()) != 0 {
		t.Errorf("a used-up invite is still listed: %+v", Invites())
	}
	// A member whose invite is gone can still join again.
	if ans, err := Join(c2, ip2, req, taken, now); err != nil || ans.Name != "box-1-2" {
		t.Fatalf("second again = %+v, %v", ans, err)
	}

	cfg := config.Config{Machines: map[string]config.MachineConfig{"vm-1": {Target: "dev@vm-1"}}}
	ms := Machines(cfg)
	if len(ms) != 4 || ms[2].Name != "box-1" || !ms[2].Member || ms[2].Target != "dev@100.64.0.11" ||
		ms[2].Cfg.Group != "pool" || ms[2].Cfg.Account != "personal" || ms[2].Cfg.MaxAgents != 2 || ms[2].Cfg.LoadLimit() != 1.5 {
		t.Fatalf("machines = %+v", ms)
	}
	if group, err := MachinesFor(cfg, "pool"); err != nil || len(group) != 2 {
		t.Errorf("--on pool = %+v, %v", group, err)
	}
	if st := loadAPIState("box-1"); st.Addr != "100.64.0.11:8401" {
		t.Errorf("api of box-1 = %+v", st)
	}

	if name, err := Leave("n11"); err != nil || name != "box-1" {
		t.Fatalf("leave = %q, %v", name, err)
	}
	if name, err := Leave("n11"); err != nil || name != "" {
		t.Errorf("leave twice = %q, %v", name, err)
	}
	if ok, err := RemoveMember("box-1-2"); !ok || err != nil {
		t.Errorf("remove = %v, %v", ok, err)
	}
	if len(Members()) != 0 || IsJoinHub() {
		t.Errorf("members left: %+v", Members())
	}
}

func TestJoinRefuses(t *testing.T) {
	membersHome(t)
	now := time.Now()
	token := mustInvite(t, Invite{Uses: -1}, time.Minute)
	ok := Caller{NodeID: "n1", Node: "box.tail.ts.net"}
	cases := []struct {
		name   string
		caller Caller
		ip     string
		req    JoinRequest
		at     time.Time
		code   int
	}{
		{"a wrong token", ok, "100.64.0.5", JoinRequest{Token: "nope", Name: "a", User: "dev"}, now, 403},
		{"no token", ok, "100.64.0.5", JoinRequest{Name: "a", User: "dev"}, now, 403},
		{"run out", ok, "100.64.0.5", JoinRequest{Token: token, Name: "a", User: "dev"}, now.Add(2 * time.Minute), 403},
		{"nobody", Caller{}, "100.64.0.5", JoinRequest{Token: token, Name: "a", User: "dev"}, now, 403},
		{"a user that is an ssh option", ok, "100.64.0.5", JoinRequest{Token: token, Name: "a", User: "-oProxyCommand=x"}, now, 400},
		{"a user with a space", ok, "100.64.0.5", JoinRequest{Token: token, Name: "a", User: "dev x"}, now, 400},
		{"no user", ok, "100.64.0.5", JoinRequest{Token: token, Name: "a"}, now, 400},
	}
	for _, c := range cases {
		if _, err := Join(c.caller, c.ip, c.req, nil, c.at); joinCode(err) != c.code {
			t.Errorf("%s: %v, want %d", c.name, err, c.code)
		}
	}
	if len(Members()) != 0 {
		t.Fatalf("members after refusals: %+v", Members())
	}
	// No name asked for: the tailnet name. A name that is taken or means
	// something else moves on; a very long one is cut.
	for i, c := range []struct{ ask, want string }{
		{"", "box"}, {"local", "local-2"}, {"hub-1", "hub-1-2"}, {"../../etc/passwd", "etc-passwd"},
		{strings.Repeat("x", 200), strings.Repeat("x", 40)},
	} {
		ans, err := Join(Caller{NodeID: "m" + strconv.Itoa(i), Node: "box.tail.ts.net"}, "100.64.1."+strconv.Itoa(i),
			JoinRequest{Token: token, Name: c.ask, User: "dev"}, []string{"hub-1"}, now)
		if err != nil || ans.Name != c.want {
			t.Errorf("name %q = %q, %v; want %q", c.ask, ans.Name, err, c.want)
		}
	}
	if _, _, err := NewInvite(Invite{Uses: 0}, time.Hour); err == nil {
		t.Error("an invite for no machine")
	}
	if _, _, err := NewInvite(Invite{Uses: 1}, 0); err == nil {
		t.Error("an invite without a time limit")
	}
}

// Ten machines at once, an invite for three: three get in, each with its
// own name.
func TestJoinAtOnce(t *testing.T) {
	membersHome(t)
	token := mustInvite(t, Invite{Uses: 3}, time.Hour)
	var wg sync.WaitGroup
	var mu sync.Mutex
	names := map[string]bool{}
	for i := range 10 {
		wg.Go(func() {
			ans, err := Join(Caller{NodeID: "n" + strconv.Itoa(i)}, "100.64.0."+strconv.Itoa(i+1),
				JoinRequest{Token: token, Name: "box", User: "dev"}, nil, time.Now())
			if err == nil {
				mu.Lock()
				names[ans.Name] = true
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(names) != 3 || len(Members()) != 3 || !names["box"] || !names["box-2"] || !names["box-3"] {
		t.Fatalf("joined: %v, members: %+v", names, Members())
	}
}

// The first machine of a group cannot take the group's name: --on box
// would then mean that one machine, and the others would never be picked.
func TestJoinNameIsNotAGroup(t *testing.T) {
	membersHome(t)
	token := mustInvite(t, Invite{Group: "box", Uses: -1}, time.Hour)
	mustInvite(t, Invite{Group: "other", Uses: 1}, time.Hour)
	for i, c := range []struct{ ask, want string }{{"box", "box-2"}, {"box", "box-3"}, {"other", "other-2"}} {
		ans, err := Join(Caller{NodeID: "n" + strconv.Itoa(i)}, "100.64.0."+strconv.Itoa(i+1),
			JoinRequest{Token: token, Name: c.ask, User: "dev"}, nil, time.Now())
		if err != nil || ans.Name != c.want {
			t.Errorf("join as %q = %q, %v; want %q", c.ask, ans.Name, err, c.want)
		}
	}
	if group, err := MachinesFor(config.Config{}, "box"); err != nil || len(group) != 3 {
		t.Errorf("--on box = %+v, %v; want the three members", group, err)
	}
}

// An invite that ran out is nothing to listen for, though its file stays.
func TestIsJoinHubAfterInvitesRanOut(t *testing.T) {
	membersHome(t)
	mustInvite(t, Invite{Uses: 1}, time.Nanosecond)
	time.Sleep(time.Millisecond)
	if _, err := os.Stat(invitesPath()); err != nil {
		t.Fatal(err)
	}
	if IsJoinHub() || ServesAPI() {
		t.Error("still a join hub with only an invite that ran out")
	}
	mustInvite(t, Invite{Uses: 1}, time.Hour)
	if !IsJoinHub() {
		t.Error("no join hub with a fresh invite")
	}
}

func TestRevokeInvites(t *testing.T) {
	membersHome(t)
	a := mustInvite(t, Invite{Uses: 1}, time.Hour)
	mustInvite(t, Invite{Uses: 1}, time.Hour)
	if n, err := RevokeInvites("nope"); n != 0 || err != nil {
		t.Errorf("revoke nope = %d, %v", n, err)
	}
	if n, err := RevokeInvites(hashToken(a)[:8]); n != 1 || err != nil {
		t.Errorf("revoke = %d, %v", n, err)
	}
	if _, err := Join(Caller{NodeID: "n1"}, "100.64.0.1", JoinRequest{Token: a, Name: "a", User: "dev"}, nil, time.Now()); joinCode(err) != 403 {
		t.Errorf("join with a revoked invite: %v", err)
	}
	if n, _ := RevokeInvites("all"); n != 1 || len(Invites()) != 0 || IsJoinHub() {
		t.Errorf("revoke all = %d, left %+v", n, Invites())
	}
}

func TestForgetGone(t *testing.T) {
	membersHome(t)
	start := time.Now()
	short := mustInvite(t, Invite{Uses: -1, Forget: 300}, time.Hour)
	never := mustInvite(t, Invite{Uses: -1}, time.Hour)
	join := func(id, token, name string, at time.Time) {
		t.Helper()
		if _, err := Join(Caller{NodeID: id}, "100.64.0.1", JoinRequest{Token: token, Name: name, User: "dev"}, nil, at); err != nil {
			t.Fatal(err)
		}
	}
	join("n1", short, "gone", start)
	join("n2", short, "up", start)
	join("n3", never, "kept", start)
	var a awayTimes
	online := func(name string) bool { return name == "up" }
	now := start
	look := func(d time.Duration) []string {
		now = now.Add(d)
		return a.forgetGone(online, now)
	}
	for range 5 { // the first look counts nothing, then 4 minutes away
		if gone := look(time.Minute); len(gone) != 0 {
			t.Fatalf("forgot %v after %s", gone, now.Sub(start))
		}
	}
	// The hub slept for eight hours: that is not eight hours away.
	if gone := look(8 * time.Hour); len(gone) != 0 {
		t.Fatalf("forgot %v after the hub slept", gone)
	}
	// It joins again (a reboot): from zero.
	join("n1", short, "gone", now)
	for range 4 {
		if gone := look(time.Minute); len(gone) != 0 {
			t.Fatalf("forgot %v right after it joined again", gone)
		}
	}
	if gone := look(time.Minute); len(gone) != 0 {
		t.Fatalf("forgot %v a minute early", gone)
	}
	if gone := look(time.Minute); len(gone) != 1 || gone[0] != "gone" {
		t.Fatalf("forgot %v, want gone", gone)
	}
	var names []string
	for _, m := range Members() {
		names = append(names, m.Name)
	}
	if strings.Join(names, " ") != "kept up" {
		t.Errorf("members left: %v", names)
	}
	if len(a.away) != 2 {
		t.Errorf("away still counts a forgotten member: %v", a.away)
	}
}

// A member is a Herdr machine on the hub while it is a member, so Herdr's
// sidebar shows it (#174). One you saved yourself is left alone.
func TestMemberHerdrMachine(t *testing.T) {
	membersHome(t)
	var calls []string
	real := runTool
	runTool = func(_ context.Context, name string, args ...string) error {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return nil
	}
	t.Cleanup(func() { runTool = real })
	token := mustInvite(t, Invite{Uses: -1}, time.Hour)
	for i, name := range []string{"box", "mine"} {
		if _, err := Join(Caller{NodeID: "n" + strconv.Itoa(i)}, "100.64.0."+strconv.Itoa(i+1), JoinRequest{Token: token, Name: name, User: "dev"}, nil, time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	// Herdr knows neither: box is added; "mine" is a Herdr machine of yours
	// for another target.
	t.Setenv("HAGOS_MACHINES", `[{"id":"h9","label":"mine","target":"me@laptop","enabled":true}]`)
	if err := SaveHerdrMachine("box"); err != nil {
		t.Fatal(err)
	}
	if err := SaveHerdrMachine("mine"); err == nil {
		t.Error("saved over your own Herdr machine")
	}
	if want := "ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new -o ConnectTimeout=10 dev@100.64.0.1 true; herdr machine add dev@100.64.0.1 --label box"; strings.Join(calls, "; ") != want {
		t.Fatalf("herdr calls %q, want %q", calls, want)
	}

	// Once Herdr has it, a join again (every boot) adds nothing.
	calls = nil
	t.Setenv("HAGOS_MACHINES", `[{"id":"h1","label":"box","target":"dev@100.64.0.1","enabled":true},{"id":"h9","label":"mine","target":"me@laptop","enabled":true}]`)
	if err := SaveHerdrMachine("box"); err != nil || len(calls) != 0 {
		t.Fatalf("saved it again: %v %v", calls, err)
	}

	// box joins again as another user: the hub replaces the entry it saved.
	if _, err := Join(Caller{NodeID: "n0"}, "100.64.0.1", JoinRequest{Token: token, Name: "box", User: "root"}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := SaveHerdrMachine("box"); err != nil {
		t.Fatal(err)
	}
	if want := "herdr machine remove h1; ssh -o BatchMode=yes -o StrictHostKeyChecking=accept-new -o ConnectTimeout=10 root@100.64.0.1 true; herdr machine add root@100.64.0.1 --label box"; strings.Join(calls, "; ") != want {
		t.Fatalf("herdr calls %q, want %q", calls, want)
	}

	// Removed or forgotten: its Herdr machine goes, yours stays.
	calls = nil
	t.Setenv("HAGOS_MACHINES", `[{"id":"h2","label":"box","target":"root@100.64.0.1","enabled":true},{"id":"h9","label":"mine","target":"me@laptop","enabled":true}]`)
	for _, name := range []string{"box", "mine"} {
		if _, err := RemoveMember(name); err != nil {
			t.Fatal(err)
		}
	}
	if want := "herdr machine remove h2"; strings.Join(calls, "; ") != want {
		t.Fatalf("herdr calls %q, want %q", calls, want)
	}
}

// A member's host key goes by its node ID, so a new machine at a gone one's
// address never meets the old key; when it is forgotten, its keys go (#178).
func TestMemberHostKeys(t *testing.T) {
	membersHome(t)
	var calls []string
	real := runTool
	runTool = func(_ context.Context, name string, args ...string) error {
		if name == "ssh-keygen" {
			calls = append(calls, strings.Join(args, " "))
		}
		return nil
	}
	t.Cleanup(func() { runTool = real })
	token := mustInvite(t, Invite{Uses: -1}, time.Hour)
	if _, err := Join(Caller{NodeID: "nAbC"}, "100.64.0.7", JoinRequest{Token: token, Name: "box", User: "dev"}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	m := Members()[0].Machine()
	args := strings.Join(m.SSHArgs(false), " ")
	if !strings.Contains(args, "HostKeyAlias=hagos-node-nabc") || !strings.Contains(args, "UserKnownHostsFile="+MembersKnownHosts()) {
		t.Fatalf("ssh args do not key the host by node: %s", args)
	}
	if args := strings.Join((Machine{Name: "vm", Target: "dev@vm"}).SSHArgs(false), " "); strings.Contains(args, "HostKeyAlias") {
		t.Errorf("a machine from machine add got a host key alias: %s", args)
	}

	home, _ := os.UserHomeDir()
	for _, f := range []string{MembersKnownHosts(), home + "/.ssh/known_hosts"} {
		if err := os.MkdirAll(f[:strings.LastIndex(f, "/")], 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := RemoveMember("box"); err != nil {
		t.Fatal(err)
	}
	want := "-R hagos-node-nabc -f " + MembersKnownHosts() + "; -R 100.64.0.7 -f " + home + "/.ssh/known_hosts"
	if got := strings.Join(calls, "; "); got != want {
		t.Errorf("ssh-keygen calls:\n got  %s\n want %s", got, want)
	}
}

// A machine joins over HTTP: the invite lets it in though it is no hub of
// this machine, and nothing else of the API opens to it.
func TestJoinOverHTTP(t *testing.T) {
	membersHome(t)
	token := mustInvite(t, Invite{Group: "pool", Uses: 1, Forget: 600}, time.Hour)
	s := NewAPIServer(APIDeps{
		Info:  func() NodeInfo { return NodeInfo{Protocol: ProtocolVersion} },
		Taken: func() []string { return []string{"hub-1"} },
	})
	s.hubs = func() []Hub { return nil }
	s.whois = func(_ context.Context, addr string) (Caller, error) {
		if strings.HasPrefix(addr, "127.0.0.1:") {
			return Caller{NodeID: "nBOX", Node: "box.tail.ts.net"}, nil
		}
		return Caller{}, errors.New("not a node on the tailnet")
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	whoIs = func(_ context.Context, a string) (Caller, error) {
		if a != addr {
			return Caller{}, errors.New("not a node on the tailnet")
		}
		return Caller{NodeID: "nHUB", Node: "hub-1.tail.ts.net"}, nil
	}
	self := "nBOX"
	selfID = func(context.Context) (string, error) { return self, nil }
	defer func() { whoIs, selfID = WhoIs, TailscaleID }()
	ctx := context.Background()

	if _, _, err := JoinHub(ctx, addr, JoinRequest{Token: "wrong", Name: "box", User: "dev"}); err == nil || !strings.Contains(err.Error(), "hagos machine invite") {
		t.Fatalf("a wrong token: %v", err)
	}
	ans, hub, err := JoinHub(ctx, addr, JoinRequest{Token: token, Name: "hub-1", User: "dev"})
	if err != nil || ans.Name != "hub-1-2" || hub.ID != "nHUB" || hub.Name != "hub-1" || hub.Addr != addr {
		t.Fatalf("join = %+v, %+v, %v", ans, hub, err)
	}
	if ms := Members(); len(ms) != 1 || ms[0].Target != "dev@127.0.0.1" || ms[0].ID != "nBOX" {
		t.Fatalf("members = %+v", ms)
	}
	// A member is no hub: the rest of the API stays shut.
	req, _ := http.NewRequest("GET", srv.URL+"/v1/info", nil)
	req.Header.Set(ProtocolHeader, strconv.Itoa(ProtocolVersion))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("GET /v1/info for a member = %d", resp.StatusCode)
	}
	// The hub cannot join itself.
	self = "nHUB"
	if _, _, err := JoinHub(ctx, addr, JoinRequest{Token: token, Name: "box", User: "dev"}); err == nil || !strings.Contains(err.Error(), "this machine") {
		t.Errorf("the hub joins itself: %v", err)
	}
	self = "nBOX"
	// A machine with another protocol hears that it is the one to update.
	old, _ := http.NewRequest("POST", srv.URL+"/v1/join", strings.NewReader("{}"))
	old.Header.Set("Content-Type", "application/json")
	old.Header.Set(ProtocolHeader, "1")
	if resp, err := http.DefaultClient.Do(old); err != nil {
		t.Fatal(err)
	} else {
		msg, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusPreconditionFailed || !strings.Contains(string(msg), "it needs the Hagos build the hub has") {
			t.Errorf("another protocol = %d %s", resp.StatusCode, msg)
		}
	}
	// A hub that is not on the tailnet (as whois sees it) is not joined.
	if _, _, err := JoinHub(ctx, "127.0.0.1:1", JoinRequest{Token: token, Name: "box", User: "dev"}); err == nil || !strings.Contains(err.Error(), "not a machine on this tailnet") {
		t.Errorf("an unknown hub: %v", err)
	}
	if err := LeaveHub(ctx, addr); err != nil || len(Members()) != 0 {
		t.Fatalf("leave: %v, members %+v", err, Members())
	}
	if err := LeaveHub(ctx, addr); err != nil {
		t.Errorf("leave twice: %v", err)
	}
}

func TestHubAddr(t *testing.T) {
	for in, want := range map[string]string{
		"100.64.0.1":             "100.64.0.1 8401",
		"100.64.0.1:9000":        "100.64.0.1 9000",
		"http://hub.ts.net:8401": "hub.ts.net 8401",
		"hub":                    "hub 8401",
	} {
		h, p, err := HubAddr(in)
		if err != nil || h+" "+p != want {
			t.Errorf("HubAddr(%q) = %q %q, %v", in, h, p, err)
		}
	}
	for _, bad := range []string{"", "hub/x", "a b"} {
		if _, _, err := HubAddr(bad); err == nil {
			t.Errorf("HubAddr(%q) took it", bad)
		}
	}
}

func TestRemoveHub(t *testing.T) {
	membersHome(t)
	if err := AddHub(Hub{ID: "n1", Name: "a", Addr: "100.64.0.1:8401", Forget: 600}); err != nil {
		t.Fatal(err)
	}
	if err := AddHub(Hub{ID: "n2", Name: "b"}); err != nil {
		t.Fatal(err)
	}
	// The hub it joined syncs it later: still a hub it joined.
	if err := AddHub(Hub{ID: "n1", Name: "a"}); err != nil {
		t.Fatal(err)
	}
	if hubs := LoadHubs(); len(hubs) != 2 || hubs[1].Addr != "100.64.0.1:8401" || hubs[1].Forget != 600 {
		t.Fatalf("hubs = %+v", hubs)
	}
	if err := RemoveHub("n1"); err != nil || len(LoadHubs()) != 1 || !ServesAPI() {
		t.Fatalf("remove n1: %v, %+v", err, LoadHubs())
	}
	if err := RemoveHub("n2"); err != nil || ServesAPI() {
		t.Fatalf("remove n2: %v, serves %v", err, ServesAPI())
	}
	if err := RemoveHub("n2"); err != nil {
		t.Errorf("remove twice: %v", err)
	}
}

// A tunneled machine on the tailnet (userspace Tailscale) keeps an ssh
// target, for Herdr's sidebar and machine sync; one off the tailnet has none.
func TestJoinTunnelSSHTarget(t *testing.T) {
	membersHome(t)
	token := mustInvite(t, Invite{Group: "modal", Uses: 3}, time.Hour)
	target := func(name string) string {
		for _, m := range Members() {
			if m.Name == name {
				return m.Target
			}
		}
		t.Fatalf("no member %s", name)
		return ""
	}

	onTailnet := Caller{NodeID: "n1", Node: "modal-1.tail.ts.net"}
	if _, err := Join(onTailnet, "100.64.0.9", JoinRequest{Token: token, Name: "modal-1", User: "dev", Tunnel: true}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := target("modal-1"); got != "dev@100.64.0.9" {
		t.Errorf("on the tailnet: target %q, want dev@100.64.0.9", got)
	}

	if _, err := Join(Caller{}, "203.0.113.5", JoinRequest{Token: token, Name: "box-1", User: "dev", Tunnel: true}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := target("box-1"); got != "" {
		t.Errorf("off the tailnet: target %q, want none", got)
	}
	m := Machine{Name: "box-1", Tunnel: true}
	if _, err := m.Sh(context.Background(), nil, "true"); err == nil || !strings.Contains(err.Error(), "no ssh access") {
		t.Errorf("Sh on a tunnel machine without ssh: %v", err)
	}

	// A user name that is no login name gives no target.
	if _, err := Join(Caller{NodeID: "n3"}, "100.64.0.10", JoinRequest{Token: token, Name: "odd-1", User: "x;rm", Tunnel: true}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := target("odd-1"); got != "" {
		t.Errorf("odd user: target %q, want none", got)
	}
}
