package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/transcripts"
)

// fakePool is a pool runner whose commands, clock, view and notifications
// are the test's.
type fakePool struct {
	*poolRunner
	mu     sync.Mutex
	now    time.Time
	ran    []string            // "create name" and "destroy name", in order
	env    map[string][]string // the env of the last create, by HAGOS_NAME
	fails  map[string]error    // "create" or "destroy": what the command gives
	views  []fleet.MachineView
	told   []string
	full   string        // what the machine says when asked for room ("": yes)
	asked  int           // how many times it was asked
	askEr  error         // the ask fails with this, when set
	hold   chan struct{} // destroy waits for it to close, when set
	pullEr error         // fetching the transcripts fails with this, when set
	pulled []string      // the machines whose transcripts were fetched
	freed  []string      // the claims given back
}

func newFakePool(t *testing.T, qr *queueRunner) *fakePool {
	t.Helper()
	fp := &fakePool{now: time.Now(), env: map[string][]string{}, fails: map[string]error{}}
	fp.poolRunner = newPoolRunner(nil, qr, nil)
	fp.clock = func() time.Time { fp.mu.Lock(); defer fp.mu.Unlock(); return fp.now }
	fp.tell = func(title, body string) { fp.mu.Lock(); fp.told = append(fp.told, title); fp.mu.Unlock() }
	fp.view = func() []fleet.MachineView { fp.mu.Lock(); defer fp.mu.Unlock(); return slices.Clone(fp.views) }
	fp.hub = func(context.Context) (string, error) { return "100.64.0.1:8401", nil }
	fp.run = func(_ context.Context, command string, env []string) (string, error) {
		name := ""
		for _, e := range env {
			if v, ok := strings.CutPrefix(e, "HAGOS_NAME="); ok {
				name = v
			}
		}
		fp.mu.Lock()
		fp.ran = append(fp.ran, command+" "+name)
		if command == "create" {
			fp.env[name] = env
		}
		hold, err := fp.hold, fp.fails[command]
		fp.mu.Unlock()
		if hold != nil && command == "destroy" {
			<-hold
		}
		return "it said no\n", err
	}
	fp.ask = func(_ context.Context, m fleet.Machine, lim fleet.Limits) (fleet.ClaimAnswer, error) {
		fp.mu.Lock()
		defer fp.mu.Unlock()
		fp.asked++
		if fp.askEr != nil {
			return fleet.ClaimAnswer{}, fp.askEr
		}
		if lim.MaxAgents != 1 {
			return fleet.ClaimAnswer{}, errors.New("asked with other limits than max_agents 1")
		}
		if fp.full != "" {
			return fleet.ClaimAnswer{Full: fp.full}, nil
		}
		return fleet.ClaimAnswer{ID: "c1"}, nil
	}
	fp.pull = func(_ context.Context, m fleet.Machine) error {
		fp.mu.Lock()
		defer fp.mu.Unlock()
		fp.pulled = append(fp.pulled, m.Name)
		return fp.pullEr
	}
	fp.free = func(m fleet.Machine, id string) { fp.mu.Lock(); fp.freed = append(fp.freed, id); fp.mu.Unlock() }
	if qr != nil {
		qr.pools = fp.poolRunner
	}
	return fp
}

// settle waits for the creates and destroys that run.
func (fp *fakePool) settle(t *testing.T) {
	t.Helper()
	if !background.wait(5 * time.Second) {
		t.Fatal("pool commands still run")
	}
}

func (fp *fakePool) later(d time.Duration) {
	fp.mu.Lock()
	fp.now = fp.now.Add(d)
	fp.mu.Unlock()
}

func (fp *fakePool) commands() []string {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	out := slices.Clone(fp.ran)
	fp.ran = nil
	return out
}

func envOf(env []string, key string) string {
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, key+"="); ok {
			return v
		}
	}
	return ""
}

// poolHome is a hub whose own machine is full (max_agents 1, one agent),
// with the pool cloud in its config.
func poolHome(t *testing.T, pool string) *app {
	t.Helper()
	fakeStarts(t)
	t.Setenv("HAGOS_MACHINE", "hub")
	// The hub has the repo, as it has the work it queues.
	repos := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repos, "myapp", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeHomeConfig(t, fmt.Sprintf("repos_dirs = [%q]\n\n[machines.local]\nmax_agents = 1\n\n%s", repos, pool))
	return &app{cfg: config.Config{Machines: map[string]config.MachineConfig{"local": {MaxAgents: 1}}, ReposDirs: []string{repos}},
		h: agentsMux{agents: []mux.Agent{{Name: "a"}}}}
}

func queueWork(t *testing.T, n int, on string) {
	t.Helper()
	if err := updateQueue(func(st *queueState) {
		for range n {
			st.Last++
			st.Items = append(st.Items, &queueItem{ID: st.Last, Repo: "myapp", On: on, Task: "fix it", Args: []string{"--", "fix it"}})
		}
	}); err != nil {
		t.Fatal(err)
	}
}

// A busy hub gives its work to a pool, as a full one does. A loop run stays
// on the hub, so no machine is made for it.
func TestPoolMakesMachineForBusyHub(t *testing.T) {
	a := poolHome(t, "[pools.cloud]\ncreate = \"create\"\ndestroy = \"destroy\"\nmax = 2\nmax_agents = 1\n")
	a.h = agentsMux{} // no agents: the hub is not full
	setLoad(t, 3)
	qr := &queueRunner{a: a}
	fp := newFakePool(t, qr)
	queueWork(t, 2, "")
	if err := updateQueue(func(st *queueState) {
		st.Items[1].Loop = "myapp/ux"
	}); err != nil {
		t.Fatal(err)
	}

	qr.startNext()
	fp.settle(t)

	if pms := fleet.PoolMachines(); len(pms) != 1 {
		t.Errorf("one task and one loop run made %d machines, want 1: %+v", len(pms), pms)
	}
	items := testQueue(t).Items
	if items[0].Waits != "pool cloud: 1 machine on the way" {
		t.Errorf("the task waits: %q", items[0].Waits)
	}
	if items[1].Go || !strings.HasPrefix(items[1].Waits, "hub is busy") {
		t.Errorf("the loop run: %+v", items[1])
	}
}

func TestPoolMakesMachinesForTheQueue(t *testing.T) {
	a := poolHome(t, "[pools.cloud]\ncreate = \"create\"\ndestroy = \"destroy\"\nmax = 2\nmax_agents = 1\nmax_load = 1.5\naccount = \"work\"\n")
	qr := &queueRunner{a: a}
	fp := newFakePool(t, qr)
	queueWork(t, 3, "")

	qr.startNext()
	fp.settle(t)
	pms := fleet.PoolMachines()
	if len(pms) != 2 {
		t.Fatalf("3 items for a pool of max 2 made %d machines, want 2: %+v", len(pms), pms)
	}
	ran := fp.commands()
	if len(ran) != 2 || !strings.HasPrefix(ran[0], "create cloud-") {
		t.Fatalf("ran %q, want two creates", ran)
	}
	env := fp.env[pms[0].Name]
	if envOf(env, "HAGOS_HUB") != "100.64.0.1:8401" || envOf(env, "HAGOS_JOIN_TOKEN") == "" || envOf(env, "HAGOS_POOL") != "cloud" {
		t.Errorf("create's env has no hub, token or pool: %q", env)
	}
	// One-use invites with the pool's settings, so the machine that joins
	// is in the pool's group with its limits.
	invites := fleet.Invites()
	if len(invites) != 2 || invites[0].Uses != 1 || invites[0].Pool != "cloud" || invites[0].Group != "cloud" || invites[0].MaxAgents != 1 || invites[0].MaxLoad == nil || *invites[0].MaxLoad != 1.5 || invites[0].Account != "work" || invites[0].Forget == 0 {
		t.Errorf("invites = %+v, want one use each, for pool cloud", invites)
	}
	for _, it := range testQueue(t).Items {
		if it.Waits != "pool cloud: 2 machines on the way" {
			t.Errorf("#%d waits: %q", it.ID, it.Waits)
		}
	}

	// The next pass makes no more: they are on the way, and max is 2.
	qr.lastFleet = time.Time{}
	qr.startNext()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 0 || len(fleet.PoolMachines()) != 2 {
		t.Errorf("second pass ran %q, has %d machines; want nothing more", ran, len(fleet.PoolMachines()))
	}

	// One joins and comes online, the other never joins.
	ans, err := fleet.Join(fleet.Caller{NodeID: "n1", Node: "x"}, "100.64.0.2", fleet.JoinRequest{
		Token: envOf(fp.env[pms[0].Name], "HAGOS_JOIN_TOKEN"), Name: pms[0].Name, User: "dev",
	}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if ms, _ := fleet.MachinesFor(config.Config{}, "cloud"); len(ms) != 1 || ms[0].Pool != "cloud" {
		t.Fatalf("--on cloud = %+v, want the machine that joined, of pool cloud", ms)
	}
	rows := []fleet.ListRow{{Name: "myapp", IsWorktree: false}}
	fp.views = []fleet.MachineView{{Name: ans.Name, Online: true, Info: &fleet.NodeInfo{Agents: 1}, Rows: &rows}}
	fp.tick()
	fp.settle(t)
	if pm := fleet.PoolMachines()[0]; !pm.Ready || pm.Member != ans.Name {
		t.Fatalf("after it came online: %+v, want ready, member %s", pm, ans.Name)
	}

	// With an agent it is not idle; without, it is after idle (15m).
	fp.later(20 * time.Minute)
	fp.tick()
	fp.settle(t)
	ran = fp.commands()
	if len(ran) != 1 || ran[0] != "destroy "+pms[1].Name {
		t.Fatalf("after 20m: ran %q, want only destroy of %s, which never joined", ran, pms[1].Name)
	}
	fp.views[0].Info = &fleet.NodeInfo{Agents: 0}
	fp.tick()
	fp.later(14 * time.Minute)
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 0 {
		t.Fatalf("idle for 14m: ran %q, want nothing", ran)
	}
	// The queue starts work: nothing is found idle meanwhile.
	qr.busy.Store(true)
	fp.later(2 * time.Minute)
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 0 {
		t.Fatalf("while the queue starts work: ran %q, want nothing", ran)
	}
	qr.busy.Store(false)
	// The view says idle, but the machine gave room for a start (a direct
	// one, cloning): it stays, and counts idle from zero.
	fp.full = "full (1/1 agents)"
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 0 {
		t.Fatalf("while the machine has a claim out: ran %q, want nothing", ran)
	}
	fp.full = ""
	fp.tick()
	fp.later(14 * time.Minute)
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 0 {
		t.Fatalf("idle again for 14m: ran %q, want nothing", ran)
	}
	fp.later(2 * time.Minute)
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 1 || ran[0] != "destroy "+pms[0].Name {
		t.Fatalf("idle for 16m: ran %q, want destroy of %s", ran, pms[0].Name)
	}
	if len(fleet.Members()) != 0 || len(fleet.PoolMachines()) != 0 {
		t.Errorf("after destroy: members %+v, pool machines %+v; want none", fleet.Members(), fleet.PoolMachines())
	}
}

func TestPoolKeepsMachinesWithWork(t *testing.T) {
	rows := func(rs ...fleet.ListRow) *[]fleet.ListRow { return &rs }
	info := &fleet.NodeInfo{}
	for _, c := range []struct {
		v    fleet.MachineView
		idle bool
	}{
		{fleet.MachineView{Online: true, Info: info, Rows: rows(fleet.ListRow{Name: "myapp"})}, true},
		{fleet.MachineView{Online: true, Info: info, Rows: rows(fleet.ListRow{Name: "fix", IsWorktree: true})}, false}, // work, maybe unpushed
		{fleet.MachineView{Online: true, Info: &fleet.NodeInfo{Agents: 1}, Rows: rows()}, false},
		{fleet.MachineView{Online: true, Info: info}, false},                // rows not known yet
		{fleet.MachineView{Online: false, Info: info, Rows: rows()}, false}, // offline: forget deletes it
		{fleet.MachineView{Online: true, HerdrDown: true, Info: info, Rows: rows()}, false},
	} {
		if got := poolIdle(c.v); got != c.idle {
			t.Errorf("poolIdle(%+v) = %v, want %v", c.v, got, c.idle)
		}
	}
}

func TestPoolCreateFails(t *testing.T) {
	a := poolHome(t, "[pools.cloud]\ncreate = \"create\"\ndestroy = \"destroy\"\nmax = 3\n")
	qr := &queueRunner{a: a}
	fp := newFakePool(t, qr)
	fp.fails["create"] = errors.New("exit status 1")
	queueWork(t, 1, "")

	// A slow destroy after the failed create: the ticks meanwhile start no
	// second one.
	fp.hold = make(chan struct{})
	qr.startNext()
	deadline := time.Now().Add(5 * time.Second)
	for len(fleet.PoolMachines()) == 0 || fleet.PoolMachines()[0].Gone == "" {
		if time.Now().After(deadline) {
			t.Fatal("no destroy after the failed create")
		}
		time.Sleep(10 * time.Millisecond)
	}
	fp.later(time.Minute)
	fp.tick()
	fp.tick()
	close(fp.hold)
	fp.settle(t)
	// It may be half made: destroy runs, and nothing is left.
	if ran := fp.commands(); len(ran) != 2 || !strings.HasPrefix(ran[0], "create ") || !strings.HasPrefix(ran[1], "destroy ") {
		t.Fatalf("ran %q, want create, then destroy", ran)
	}
	if len(fleet.PoolMachines()) != 0 || len(fleet.Invites()) != 0 {
		t.Errorf("left %+v and invites %+v, want nothing", fleet.PoolMachines(), fleet.Invites())
	}
	if len(fp.told) != 1 {
		t.Errorf("told %q, want one notification", fp.told)
	}
	// It waits before the next try, and says so.
	qr.lastFleet = time.Time{}
	qr.startNext()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 0 {
		t.Errorf("right after a failed create: ran %q, want nothing", ran)
	}
	if w := testQueue(t).Items[0].Waits; !strings.Contains(w, "could not make a machine") || !strings.Contains(w, "it said no") {
		t.Errorf("waits %q, want why", w)
	}
	fp.later(poolRetry)
	qr.lastFleet = time.Time{}
	qr.startNext()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 2 {
		t.Errorf("after %s: ran %q, want another try", poolRetry, ran)
	}
	if len(fp.told) != 1 {
		t.Errorf("told %q, want no second notification while it keeps failing", fp.told)
	}
}

// A pool put in the config while the watch service runs: its a.cfg is the
// config it started with, and work sent to the pool by name must still
// wait for it, not fail as a machine that is not there.
func TestPoolAddedWhileWatchRuns(t *testing.T) {
	a := poolHome(t, "[pools.cloud]\ncreate = \"create\"\ndestroy = \"destroy\"\nmax = 1\n")
	if len(a.cfg.Pools) != 0 {
		t.Fatal("the watch's own config must not have the pool")
	}
	qr := &queueRunner{a: a}
	fp := newFakePool(t, qr)
	queueWork(t, 1, "cloud")

	qr.startNext()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 1 || !strings.HasPrefix(ran[0], "create cloud-") {
		t.Errorf("ran %q, want a create", ran)
	}
	it := testQueue(t).Items[0]
	if it.Failed != "" || it.Waits != "pool cloud: 1 machine on the way" {
		t.Errorf("#1 failed %q, waits %q; want it to wait for the machine", it.Failed, it.Waits)
	}

	// Half edited, the config does not load: the work waits for it, and
	// does not fail.
	writeHomeConfig(t, "[pools.cloud\n")
	queueWork(t, 1, "cloud")
	qr.lastFleet = time.Time{}
	qr.startNext()
	fp.settle(t)
	for _, it := range testQueue(t).Items {
		if it.Failed != "" || !strings.Contains(it.Waits, "does not load") {
			t.Errorf("with a config that does not load: #%d failed %q, waits %q; want it to wait for the config", it.ID, it.Failed, it.Waits)
		}
	}
}

func TestPoolDestroyFails(t *testing.T) {
	poolHome(t, "[pools.cloud]\ncreate = \"create\"\ndestroy = \"destroy\"\nmax = 3\n")
	fp := newFakePool(t, nil)
	fp.fails["destroy"] = errors.New("exit status 1")
	pm := fleet.PoolMachine{Pool: "cloud", Name: "cloud-abc", Invite: "x", Created: fp.now}
	if err := fleet.UpdatePoolMachines(func(l []fleet.PoolMachine) []fleet.PoolMachine { return append(l, pm) }); err != nil {
		t.Fatal(err)
	}
	fp.later(16 * time.Minute) // never joined
	for range poolDestroyMax {
		fp.tick()
		fp.settle(t)
		fp.tick() // too soon for the next try
		fp.settle(t)
		fp.later(poolDestroyMax * time.Minute)
	}
	if ran := fp.commands(); len(ran) != poolDestroyMax {
		t.Errorf("ran %q, want %d destroys", ran, poolDestroyMax)
	}
	if len(fleet.PoolMachines()) != 0 || len(fp.told) != 1 {
		t.Errorf("after %d failed destroys: left %+v, told %q; want it left to you, and told", poolDestroyMax, fleet.PoolMachines(), fp.told)
	}
}

func TestPoolFor(t *testing.T) {
	pools := map[string]config.PoolConfig{
		"cloud": {Account: "work"},
		"home":  {Repos: []string{"site"}},
	}
	for _, c := range []struct {
		on, repo, account, loop, want string
	}{
		{"", "myapp", "work", "", "cloud"},
		{"any", "myapp", "", "", "cloud"},
		{"home", "site", "", "", "home"},
		{"home", "myapp", "", "", ""}, // home takes only site
		{"vm-1", "myapp", "", "", ""}, // --on another machine
		{"", "myapp", "play", "", ""}, // the repo needs another account
		{"", "site", "play", "", ""},  // home has no account
		{"", "myapp", "", "a/b", ""},  // loops run on the hub
		{"", "site", "", "", "cloud"}, // the first, by name
	} {
		it := &queueItem{On: c.on, Repo: c.repo, Loop: c.loop}
		if got := poolFor(it, config.Config{Account: c.account}, pools); got != c.want {
			t.Errorf("poolFor(on %q, %s, account %q) = %q, want %q", c.on, c.repo, c.account, got, c.want)
		}
	}
}

func TestPoolSummary(t *testing.T) {
	got := poolSummary([]fleet.PoolMachine{{Pool: "b", Ready: true}, {Pool: "a"}, {Pool: "a", Ready: true, Gone: "idle"}, {Pool: "a", Ready: true}})
	want := []string{"Pool a: 3 machines (1 on the way, 1 being deleted).", "Pool b: 1 machine."}
	if !slices.Equal(got, want) {
		t.Errorf("poolSummary = %q, want %q", got, want)
	}
}

func TestRunPoolCommand(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	out, err := runPoolCommand(context.Background(), `echo "$HAGOS_NAME"`, []string{"HAGOS_NAME=cloud-x", "PATH=/bin:/usr/bin"})
	if err != nil || !strings.Contains(out, "cloud-x") {
		t.Errorf("runPoolCommand = %q, %v; want the name", out, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = runPoolCommand(ctx, "sleep 30 & sleep 30", []string{"PATH=/bin:/usr/bin"})
	if err == nil || !strings.Contains(err.Error(), "too long") || time.Since(start) > 10*time.Second {
		t.Errorf("a command past its time: %v after %s, want it stopped", err, time.Since(start))
	}
}

// The queue starts work on a pool machine with `--on <machine> --claim A`.
// That start asks the machine for no second claim: one nobody uses would
// count as room taken for 5 minutes, and the pool would make machines for
// nothing.
func TestQueueStartOnPoolMachineClaimsOnce(t *testing.T) {
	fakeStarts(t)
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	ssh := filepath.Join(dir, "ssh")
	script := "#!/bin/sh\necho \"$*\" >> " + calls + "\ncat >/dev/null\necho '{\"id\":\"0123456789abcdef\",\"agents\":0,\"working\":0}'\n"
	if err := os.WriteFile(ssh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HAGOS_SSH", ssh)
	t.Setenv("HAGOS_PROTOCOL", "")
	token, _, err := fleet.NewInvite(fleet.Invite{Uses: 1, Pool: "cloud", Group: "cloud"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fleet.Join(fleet.Caller{NodeID: "n1"}, "100.64.0.2", fleet.JoinRequest{Token: token, Name: "cloud-abc", User: "dev"}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	claims := func() int {
		data, _ := os.ReadFile(calls)
		return strings.Count(string(data), "claim")
	}
	a := &app{h: agentsMux{}}
	a.o.claim = "aaaaaaaaaaaaaaaa" // the queue's
	if p, err := a.place("cloud-abc", "myapp", config.Config{}); err != nil || p.Claim != "" || claims() != 0 {
		t.Errorf("queue start: %+v, %v, %d claims asked; want none", p, err, claims())
	}
	a.o.claim = ""
	if p, err := a.place("cloud-abc", "myapp", config.Config{}); err != nil || p.Claim == "" || claims() != 1 {
		t.Errorf("your own --on start: %+v, %v, %d claims asked; want one", p, err, claims())
	}
}

// An idle machine that does not answer the ask before its delete stays,
// and after a while you are told, once.
func TestPoolAskFails(t *testing.T) {
	poolHome(t, "[pools.cloud]\ncreate = \"create\"\ndestroy = \"destroy\"\nmax = 3\n")
	fp := newFakePool(t, nil)
	token, in, err := fleet.NewInvite(fleet.Invite{Uses: 1, Pool: "cloud", Group: "cloud"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pm := fleet.PoolMachine{Pool: "cloud", Name: "cloud-abc", Invite: in.ID, Created: fp.now}
	if err := fleet.UpdatePoolMachines(func(l []fleet.PoolMachine) []fleet.PoolMachine { return append(l, pm) }); err != nil {
		t.Fatal(err)
	}
	if _, err := fleet.Join(fleet.Caller{NodeID: "n1"}, "100.64.0.2", fleet.JoinRequest{Token: token, Name: "cloud-abc", User: "dev"}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	rows := []fleet.ListRow{}
	fp.views = []fleet.MachineView{{Name: "cloud-abc", Online: true, Info: &fleet.NodeInfo{}, Rows: &rows}}
	fp.askEr = errors.New("ssh: connection refused")
	fp.tick() // idle from now
	fp.later(16 * time.Minute)
	for range poolAskMax + 3 {
		fp.tick()
		fp.later(poolTick)
	}
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 0 || fp.asked != poolAskMax+3 {
		t.Errorf("ran %q after %d asks, want nothing deleted while it does not answer", ran, fp.asked)
	}
	if len(fp.told) != 1 {
		t.Errorf("told %q, want one notification", fp.told)
	}
	// It answers again: deleted.
	fp.askEr = nil
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 1 || ran[0] != "destroy cloud-abc" {
		t.Errorf("once it answers: ran %q, want destroy", ran)
	}
}

// An idle machine's transcripts are fetched before it is deleted. A fetch
// that fails holds the delete, poolPullMax times; then it goes anyway, and
// you are told.
func TestPoolFetchesTranscriptsFirst(t *testing.T) {
	poolHome(t, "[pools.cloud]\ncreate = \"create\"\ndestroy = \"destroy\"\nmax = 3\n")
	fp := newFakePool(t, nil)
	token, in, err := fleet.NewInvite(fleet.Invite{Uses: 1, Pool: "cloud", Group: "cloud"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pm := fleet.PoolMachine{Pool: "cloud", Name: "cloud-abc", Invite: in.ID, Created: fp.now}
	if err := fleet.UpdatePoolMachines(func(l []fleet.PoolMachine) []fleet.PoolMachine { return append(l, pm) }); err != nil {
		t.Fatal(err)
	}
	if _, err := fleet.Join(fleet.Caller{NodeID: "n1"}, "100.64.0.2", fleet.JoinRequest{Token: token, Name: "cloud-abc", User: "dev"}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	rows := []fleet.ListRow{}
	fp.views = []fleet.MachineView{{Name: "cloud-abc", Online: true, Info: &fleet.NodeInfo{}, Rows: &rows}}
	fp.pullEr = errors.New("node API: connection reset")
	fp.tick() // idle from now
	fp.later(16 * time.Minute)
	for range poolPullMax - 1 {
		fp.tick()
		fp.later(poolTick)
	}
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 0 {
		t.Errorf("ran %q, want no delete while its transcripts are not fetched", ran)
	}
	if len(fp.pulled) != poolPullMax-1 || len(fp.freed) != poolPullMax-1 || len(fp.told) != 0 {
		t.Errorf("fetched %v, gave back %v, told %q", fp.pulled, fp.freed, fp.told)
	}
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 1 || ran[0] != "destroy cloud-abc" {
		t.Errorf("after %d failed fetches: ran %q, want destroy anyway", poolPullMax, ran)
	}
	if len(fp.told) != 1 || !strings.Contains(fp.told[0], "transcripts") {
		t.Errorf("told %q, want one notification about the transcripts", fp.told)
	}
}

func TestPoolFetchTranscriptsOlderMachine(t *testing.T) {
	poolHome(t, "[pools.cloud]\ncreate = \"create\"\ndestroy = \"destroy\"\nmax = 3\n")
	fp := newFakePool(t, nil)
	token, in, err := fleet.NewInvite(fleet.Invite{Uses: 1, Pool: "cloud", Group: "cloud"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pm := fleet.PoolMachine{Pool: "cloud", Name: "cloud-abc", Invite: in.ID, Created: fp.now}
	if err := fleet.UpdatePoolMachines(func(l []fleet.PoolMachine) []fleet.PoolMachine { return append(l, pm) }); err != nil {
		t.Fatal(err)
	}
	if _, err := fleet.Join(fleet.Caller{NodeID: "n1"}, "100.64.0.2", fleet.JoinRequest{Token: token, Name: "cloud-abc", User: "dev"}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	rows := []fleet.ListRow{}
	fp.views = []fleet.MachineView{{Name: "cloud-abc", Online: true, Info: &fleet.NodeInfo{}, Rows: &rows}}
	fp.pullEr = transcripts.ErrNotServed // nothing to fetch: no reason to wait
	fp.tick()
	fp.later(16 * time.Minute)
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 1 || ran[0] != "destroy cloud-abc" || len(fp.freed) != 0 || len(fp.told) != 0 {
		t.Errorf("ran %q, gave back %v, told %q; want destroy right away", ran, fp.freed, fp.told)
	}
}

// A pool taken out of the config still deletes the machines it made, once
// they are idle, with the destroy it had when it made them. A record from
// before records kept it is left alone.
func TestPoolRemovedFromConfig(t *testing.T) {
	poolHome(t, "")
	fp := newFakePool(t, nil)
	token, in, err := fleet.NewInvite(fleet.Invite{Uses: 1, Pool: "cloud", Group: "cloud"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := fleet.Join(fleet.Caller{NodeID: "n1", Node: "x"}, "100.64.0.2", fleet.JoinRequest{Token: token, Name: "cloud-abc", User: "dev"}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	old := fleet.PoolMachine{Pool: "cloud", Name: "cloud-old", Invite: "y", Created: fp.now}
	pm := fleet.PoolMachine{Pool: "cloud", Name: "cloud-abc", Invite: in.ID, Created: fp.now, Destroy: "destroy", Idle: "10m"}
	if err := fleet.UpdatePoolMachines(func(l []fleet.PoolMachine) []fleet.PoolMachine { return append(l, old, pm) }); err != nil {
		t.Fatal(err)
	}
	rows := []fleet.ListRow{{Name: "fix", IsWorktree: true}}
	fp.views = []fleet.MachineView{{Name: ans.Name, Online: true, Info: &fleet.NodeInfo{}, Rows: &rows}}
	fp.tick()
	fp.later(30 * time.Minute)
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 0 {
		t.Fatalf("with a worktree on it: ran %q, want nothing", ran)
	}
	rows = nil
	fp.tick()
	fp.later(11 * time.Minute)
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 1 || ran[0] != "destroy cloud-abc" {
		t.Fatalf("idle for 11m: ran %q, want destroy of cloud-abc only", ran)
	}
	if left := fleet.PoolMachines(); len(left) != 1 || left[0].Name != "cloud-old" {
		t.Errorf("left %+v, want only cloud-old, whose record has no destroy", left)
	}
}
