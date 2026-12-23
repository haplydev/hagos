package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/transcripts"
)

// Pools ([pools.<name>] in the hub's config.toml): when queued work finds
// no room, the watch service runs the pool's create with a one-use invite;
// the machine joins, and the queue starts the work there. A pool machine
// with no agents and no worktrees for idle is taken out of the fleet and
// gets destroy. So does one that did not come up within boot, and one that
// left the fleet (forgotten after 10 minutes away, or machine remove).
// See internal/fleet/pools.go and docs/fleet-scale-plan.md, step 5.

const (
	poolTick        = 30 * time.Second
	poolRetry       = 2 * time.Minute  // after a create failed, the next waits this long
	poolForget      = 10 * time.Minute // a pool machine away this long is forgotten, and then deleted
	poolDestroyTime = 10 * time.Minute // a destroy that takes longer is cut off, and tried again
	poolDestroyMax  = 5                // destroys that fail before it is left to you
	poolAskMax      = 10               // asks of an idle machine that fail in a row before you are told
	poolPullTime    = 3 * time.Minute  // the longest the fetch of an idle machine's transcripts runs
	poolPullMax     = 3                // fetches of its transcripts that fail before it is deleted anyway
)

type askFail struct {
	n   int
	why string
}

type poolRunner struct {
	qr *queueRunner // the queue's busy flag: no machine is deleted while it starts work

	mu      sync.Mutex
	running map[string]bool      // machines whose create or destroy runs now, by HAGOS_NAME
	failed  map[string]time.Time // pool → when its create failed last
	errs    map[string]string    // pool → why
	idle    map[string]time.Time // member → since when it is idle
	asks    map[string]askFail   // member → the asks before a delete that failed in a row
	pulls   map[string]int       // member → the fetches of its transcripts that failed in a row
	told    map[string]bool      // pools not in the config any more, logged once
	last    map[string]config.PoolConfig

	// Swapped in tests.
	clock func() time.Time                                                                        // now
	tell  func(title, body string)                                                                // a notification
	view  func() []fleet.MachineView                                                              // what the watch knows of the machines
	run   func(ctx context.Context, command string, env []string) (string, error)                 // runs a pool command
	hub   func(ctx context.Context) (string, error)                                               // where machines join: tailnet ip:port
	ask   func(ctx context.Context, m fleet.Machine, lim fleet.Limits) (fleet.ClaimAnswer, error) // asks a machine for room
	check func(ctx context.Context, m fleet.Machine) (string, error)                              // a self-test's checks on its machine (pooltest.go)
	pull  func(ctx context.Context, m fleet.Machine) error                                        // fetches its transcripts; nil: none
	free  func(m fleet.Machine, id string)                                                        // gives back the room an ask got
}

func newPoolRunner(a *app, qr *queueRunner, fw *fleet.Watch) *poolRunner {
	pr := &poolRunner{qr: qr, run: runPoolCommand, ask: fleet.ClaimRoom, check: checkMachine, pull: pullPoolTranscripts, free: fleet.ReleaseClaim, tell: func(title, body string) { a.tell(title, body, "Ping", "") }, hub: func(ctx context.Context) (string, error) {
		ip, err := fleet.TailnetIP(ctx)
		if err != nil {
			return "", fmt.Errorf("machines join over your tailnet, and Tailscale does not answer here: %w", err)
		}
		return fmt.Sprintf("%s:%d", ip, fleet.APIPort), nil
	}}
	if fw != nil {
		pr.view = fw.View
	}
	return pr
}

func (pr *poolRunner) now() time.Time {
	if pr.clock != nil {
		return pr.clock()
	}
	return time.Now()
}

func (pr *poolRunner) init() {
	if pr.running == nil {
		pr.running, pr.failed, pr.errs, pr.idle, pr.told = map[string]bool{}, map[string]time.Time{}, map[string]string{}, map[string]time.Time{}, map[string]bool{}
		pr.asks, pr.pulls = map[string]askFail{}, map[string]int{}
	}
}

// pools reads the pools from the config as it is now. A config that does
// not load (half edited) gives the pools it had last, so what they made is
// still deleted.
func (pr *poolRunner) pools() map[string]config.PoolConfig {
	cfg, err := config.Load(&git.Repo{})
	return pr.poolsIn(cfg, err == nil)
}

// poolsIn is pools for a config just loaded (loaded: it did load).
func (pr *poolRunner) poolsIn(cfg config.Config, loaded bool) map[string]config.PoolConfig {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	pr.init()
	if loaded {
		pr.last = cfg.Pools
	}
	return pr.last
}

// poolFor names the pool that may make a machine for it ("" for none): one
// --on allows (none, any, or the pool), with the repo's account, that takes
// the repo. Loop runs run here, so no pool is for them.
func poolFor(it *queueItem, repoCfg config.Config, pools map[string]config.PoolConfig) string {
	if it.Loop != "" {
		return ""
	}
	for _, name := range config.SortedKeys(pools) {
		p := pools[name]
		switch {
		case it.On != "" && it.On != "any" && it.On != name:
		case repoCfg.Account != "" && p.Account != repoCfg.Account:
		case len(p.Repos) > 0 && !config.ContainsFold(p.Repos, it.Repo):
		default:
			return name
		}
	}
	return ""
}

// grow makes machines for the work that waits for each pool (want: how many
// items), and says, by pool, what it does about it.
func (pr *poolRunner) grow(pools map[string]config.PoolConfig, want map[string]int) map[string]string {
	pr.mu.Lock()
	pr.init()
	pr.mu.Unlock()
	status := map[string]string{}
	for _, name := range config.SortedKeys(want) {
		p, ok := pools[name]
		if !ok || want[name] == 0 {
			continue
		}
		have, starting := 0, 0
		for _, pm := range fleet.PoolMachines() {
			if pm.Pool == name {
				have++
				if !pm.Ready && pm.Gone == "" {
					starting++
				}
			}
		}
		// How many machines the work needs: one per max_agents (or
		// max_working) items; a machine with no limit takes all.
		need := 1
		if per := cmpOr(p.MaxAgents, p.MaxWorking); per > 0 {
			need = (want[name] + per - 1) / per
		}
		n := min(need-starting, p.Max-have)
		pr.mu.Lock()
		failedAt, why := pr.failed[name], pr.errs[name]
		pr.mu.Unlock()
		switch {
		case n > 0 && pr.now().Sub(failedAt) < poolRetry:
			status[name] = fmt.Sprintf("pool %s could not make a machine (%s); it tries again at %s", name, why, failedAt.Add(poolRetry).Format("15:04"))
			continue
		case n <= 0 && starting == 0:
			status[name] = fmt.Sprintf("pool %s has all its machines (max %d)", name, p.Max)
			continue
		}
		for range n {
			if _, err := pr.make(name, p, false); err != nil {
				pr.fail(name, err.Error())
				status[name] = fmt.Sprintf("pool %s could not make a machine: %v", name, err)
				break
			}
			starting++
		}
		if status[name] == "" {
			status[name] = fmt.Sprintf("pool %s: %s on the way", name, config.Plural(starting, "machine"))
		}
	}
	return status
}

func cmpOr(a, b int) int {
	if a > 0 {
		return a
	}
	return b
}

// fail notes that a create of pool failed, and tells you when it is the
// first time since one worked.
func (pr *poolRunner) fail(pool, why string) {
	pr.mu.Lock()
	first := pr.errs[pool] == ""
	pr.failed[pool], pr.errs[pool] = pr.now(), config.Truncate(config.LastLine(why), 200)
	pr.mu.Unlock()
	logf("pool %s: could not make a machine: %s", pool, why)
	if first {
		pr.tell("Pool "+pool+" could not make a machine", config.Truncate(config.LastLine(why), 200))
	}
}

// make starts create for a new machine of pool, and gives its name; test:
// for a self-test. The machine is in pools.json before create runs, so a
// watch that stops meanwhile deletes it later (it never joins in time, or
// joins and is idle).
func (pr *poolRunner) make(pool string, p config.PoolConfig, test bool) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	hub, err := pr.hub(ctx)
	cancel()
	if err != nil {
		return "", err
	}
	// A read that fails still lets the machine have tokens: its setup gets
	// them once the keychain answers.
	tokens := false
	if p.Account != "" {
		stored, err := loadTokens(p.Account)
		if err != nil {
			logf("pool %s: %v", pool, err)
		}
		tokens = err != nil || len(stored) > 0
	}
	if p.Account != "" && !tokens {
		logf("pool %s: no tokens stored for account %s, so its machines get none from here (hagos machine tokens %s)", pool, p.Account, p.Account)
	}
	token, in, err := fleet.NewInvite(fleet.Invite{
		Uses: 1, Pool: pool, Group: pool, Account: p.Account, MaxAgents: p.MaxAgents, MaxWorking: p.MaxWorking, MaxLoad: p.MaxLoad,
		Repos: p.Repos, Forget: int(poolForget / time.Second), Tokens: tokens,
	}, p.BootTime())
	if err != nil {
		return "", err
	}
	pm := fleet.PoolMachine{Pool: pool, Name: fleet.PoolMachineName(pool), Invite: in.ID, Created: pr.now(), Test: test, Destroy: p.Destroy, Idle: p.Idle, Boot: p.Boot}
	if err := fleet.UpdatePoolMachines(func(list []fleet.PoolMachine) []fleet.PoolMachine { return append(list, pm) }); err != nil {
		fleet.RevokeInvite(in.ID)
		return "", err
	}
	pr.setRunning(pm.Name, true)
	logf("pool %s: making %s", pool, pm.Name)
	goSafe("pool create", func() {
		// destroy takes the machine over below, running flag and all; this
		// clears it only when that did not happen (a panic).
		handedOver := false
		defer func() {
			if !handedOver {
				pr.setRunning(pm.Name, false)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), p.BootTime())
		defer cancel()
		env := append(poolEnv(pm), withOldNames("HAGOS_HUB="+hub, "HAGOS_JOIN_TOKEN="+token)...)
		out, err := pr.run(ctx, p.Create, env)
		if err == nil {
			pr.mu.Lock()
			delete(pr.errs, pool)
			pr.mu.Unlock()
			logf("pool %s: create made %s; it joins next", pool, pm.Name)
			if test {
				pr.testStep(pool, pm.Name, "create made "+pm.Name+"; it joins next")
			}
			return
		}
		fleet.RevokeInvite(in.ID)
		why := fmt.Sprintf("create for %s: %v%s", pm.Name, err, outputTail(out))
		if test {
			// The test tells you; the queue's next create is not held back.
			logf("pool %s: could not make a machine: %s", pool, why)
			pr.endTest(pool, pm.Name, false, why)
		} else {
			pr.fail(pool, why)
		}
		// It may be half made, or even joined (create ran out of time
		// after the machine was up): destroy deletes what there is, and
		// takes the member out.
		if m, joined := fleet.MemberOf(fleet.Members(), in.ID); joined {
			pm.Member = m.Name
		}
		handedOver = true
		pr.destroyRunning(pm, p, "create failed")
	})
	return pm.Name, nil
}

func (pr *poolRunner) setRunning(name string, on bool) {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	pr.init()
	if on {
		pr.running[name] = true
	} else {
		delete(pr.running, name)
	}
}

func (pr *poolRunner) isRunning(name string) bool {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	return pr.running[name]
}

// poolEnv is the environment of a pool's commands.
func poolEnv(pm fleet.PoolMachine) []string {
	return append(os.Environ(), withOldNames("HAGOS_POOL="+pm.Pool, "HAGOS_NAME="+pm.Name)...)
}

// withOldNames gives each HAGOS_ variable also under its old AGENTCTL_
// name: a pool's commands and a plugin may be your own, written before the
// rename.
func withOldNames(vars ...string) []string {
	out := slices.Clone(vars)
	for _, v := range vars {
		k, val, _ := strings.Cut(v, "=")
		if old := config.OldEnvName(k); old != "" {
			out = append(out, old+"="+val)
		}
	}
	return out
}

// outputTail is the end of what a command printed, for the log.
func outputTail(out string) string {
	out = strings.TrimSpace(config.ShellNoise.ReplaceAllString(out, ""))
	if out == "" {
		return ""
	}
	lines := strings.Split(out, "\n")
	if len(lines) > 10 {
		lines = lines[len(lines)-10:]
	}
	return "\n  " + strings.Join(lines, "\n  ")
}

// destroy takes the machine out of the fleet and runs the pool's destroy
// for it. One that fails is tried again on later ticks, a little later
// each time, and left to you after a few.
func (pr *poolRunner) destroy(pm fleet.PoolMachine, p config.PoolConfig, why string) {
	pr.mu.Lock()
	pr.init()
	busy := pr.running[pm.Name]
	pr.running[pm.Name] = true
	pr.mu.Unlock()
	if busy {
		return // a create or destroy runs for it
	}
	pr.destroyRunning(pm, p, why)
}

// destroyRunning is destroy for a machine the caller marked running; the
// mark goes when destroy is done.
func (pr *poolRunner) destroyRunning(pm fleet.PoolMachine, p config.PoolConfig, why string) {
	_ = fleet.UpdatePoolMachines(func(list []fleet.PoolMachine) []fleet.PoolMachine {
		for i := range list {
			if list[i].Name == pm.Name && list[i].Gone == "" {
				list[i].Gone = why
			}
		}
		return list
	})
	if pm.Member != "" {
		if _, err := fleet.RemoveMember(pm.Member); err != nil {
			logf("pool %s: %s is still in the fleet: %v", pm.Pool, pm.Member, err)
		}
	}
	logf("pool %s: deleting %s (%s)", pm.Pool, pm.Name, why)
	goSafe("pool destroy", func() {
		defer pr.setRunning(pm.Name, false)
		ctx, cancel := context.WithTimeout(context.Background(), poolDestroyTime)
		out, err := pr.run(ctx, p.Destroy, poolEnv(pm))
		cancel()
		pr.mu.Lock()
		delete(pr.idle, pm.Member)
		pr.mu.Unlock()
		tries, left := 0, false
		_ = fleet.UpdatePoolMachines(func(list []fleet.PoolMachine) []fleet.PoolMachine {
			out := list[:0]
			for _, o := range list {
				if o.Name == pm.Name {
					if err == nil {
						continue
					}
					o.Tries++
					o.Last, tries = pr.now(), o.Tries
					if left = o.Tries >= poolDestroyMax; left {
						continue
					}
				}
				out = append(out, o)
			}
			return out
		})
		if err == nil {
			logf("pool %s: deleted %s", pm.Pool, pm.Name)
			return
		}
		logf("pool %s: destroy for %s failed (try %d of %d): %v%s", pm.Pool, pm.Name, tries, poolDestroyMax, err, outputTail(out))
		if left {
			pr.tell("Pool "+pm.Pool+" could not delete "+pm.Name,
				"destroy failed "+strconv.Itoa(poolDestroyMax)+" times; delete it by hand. See the watch log")
		}
	})
}

// tick looks at what the pools made: it notes machines that joined and came
// online, and deletes the ones that are idle, did not come up, or left the
// fleet.
func (pr *poolRunner) tick() {
	pools := pr.pools()
	// No machine is found idle while the queue starts work: the start may
	// be for it, and its agent is not there yet. And a test makes a
	// machine only then: the queue's grow counts the pool's machines and
	// makes one too, and both at once could make one past max.
	queueFree := pr.qr == nil || pr.qr.busy.CompareAndSwap(false, true)
	if queueFree && pr.qr != nil {
		defer pr.qr.busy.Store(false)
	}
	if queueFree {
		pr.tests(pools) // else on the next tick, 30 s later
	}
	if len(fleet.PoolMachines()) == 0 {
		return
	}
	view := map[string]fleet.MachineView{}
	if pr.view != nil {
		for _, v := range pr.view() {
			view[v.Name] = v
		}
	}
	members := fleet.Members()
	now := pr.now()
	type goner struct {
		pm  fleet.PoolMachine
		p   config.PoolConfig
		why string
	}
	type idler struct {
		goner
		m fleet.Machine
	}
	var gone []goner
	var idle []idler   // to ask first
	var checks []idler // test machines that came online: their checks run
	_ = fleet.UpdatePoolMachines(func(list []fleet.PoolMachine) []fleet.PoolMachine {
		for i := range list {
			pm := &list[i]
			p, ok := poolOf(pools, *pm)
			if !ok || p.Create == "" {
				pr.mu.Lock()
				if !pr.told[pm.Pool] {
					pr.told[pm.Pool] = true
					if ok {
						logf("pool %s is not in the config any more: its machines are deleted once they are idle (%s)", pm.Pool, pm.Name)
					} else {
						logf("pool %s is not in the config any more: delete its machines by hand, or put it back (%s)", pm.Pool, pm.Name)
					}
				}
				pr.mu.Unlock()
			}
			if !ok {
				continue
			}
			if pr.isRunning(pm.Name) {
				continue
			}
			if pm.Gone != "" {
				// A destroy that failed: again, a minute later per try.
				if now.Sub(pm.Last) >= time.Duration(pm.Tries)*time.Minute {
					gone = append(gone, goner{*pm, p, pm.Gone})
				}
				continue
			}
			m, joined := fleet.MemberOf(members, pm.Invite)
			switch {
			case joined:
				pm.Member = m.Name
				v := view[m.Name]
				if v.Online && v.Info != nil {
					pm.Ready = true
				}
				if !pm.Ready {
					if now.Sub(pm.Created) > p.BootTime() {
						gone = append(gone, goner{*pm, p, "it joined, but the hub could not reach it within " + p.BootTime().String()})
					}
					continue
				}
				if pm.Test && !pm.Tested {
					checks = append(checks, idler{goner{*pm, p, ""}, m.Machine()})
				}
				if !poolIdle(v) {
					pr.setIdle(m.Name, time.Time{})
					continue
				}
				since := pr.setIdle(m.Name, now)
				idleFor := p.IdleTime()
				if pm.Test && pm.Tested {
					idleFor = 0 // a test machine goes once its checks ran, unless work came to it
				}
				if queueFree && now.Sub(since) >= idleFor {
					idle = append(idle, idler{goner{*pm, p, "idle for " + config.ShortDuration(now.Sub(since))}, m.Machine()})
				}
			case pm.Member != "":
				gone = append(gone, goner{*pm, p, "it left the fleet"})
			case now.Sub(pm.Created) > p.BootTime():
				gone = append(gone, goner{*pm, p, "it did not join within " + p.BootTime().String()})
			}
		}
		return list
	})
	// The view can be seconds old, and does not know the room a machine
	// gave for a start that runs (a clone, an agent on its way). So ask
	// the machine: under its start lock it counts its agents and the room
	// it gave, and says yes only when both are none. Its claim then stops
	// the starts that ask with limits; one that asks with none (a pool
	// without limits, --now, --on the machine) is still said yes to. So
	// the machine goes out of the fleet right after the yes, before the
	// next one is asked.
	for _, c := range idle {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		ans, err := pr.ask(ctx, c.m, fleet.Limits{MaxAgents: 1})
		cancel()
		switch {
		case err != nil:
			pr.askFailed(c.pm, c.m.Name, err)
		case ans.Full != "":
			pr.askAnswered(c.m.Name)
			pr.setIdle(c.m.Name, time.Time{}) // work is on its way
		default:
			pr.askAnswered(c.m.Name)
			if !pr.pullTranscripts(c.pm, c.m) {
				pr.free(c.m, ans.ID) // the next tick asks again
				continue
			}
			pr.destroy(c.pm, c.p, c.why)
		}
	}
	for _, c := range checks {
		pr.checkTest(c.pm, c.m)
	}
	for _, g := range gone {
		pr.testMachineGone(g.pm, g.why)
		pr.destroy(g.pm, g.p, g.why)
	}
}

// poolOf is the pool config for a machine the pool made: the one in the
// config, or, when the pool is not there any more, what the machine's record
// kept of it (no create then, so it makes nothing new). ok is false for a
// record from before the records kept it.
func poolOf(pools map[string]config.PoolConfig, pm fleet.PoolMachine) (config.PoolConfig, bool) {
	if p, ok := pools[pm.Pool]; ok {
		return p, true
	}
	if pm.Destroy == "" {
		return config.PoolConfig{}, false
	}
	return config.PoolConfig{Destroy: pm.Destroy, Idle: pm.Idle, Boot: pm.Boot}, true
}

// askFailed notes that an idle machine did not answer the ask before its
// delete. It is logged when the reason changes, and after poolAskMax in a
// row you are told: a machine that looks idle and cannot be asked is never
// deleted, and costs money.
func (pr *poolRunner) askFailed(pm fleet.PoolMachine, name string, err error) {
	pr.mu.Lock()
	f := pr.asks[name]
	f.n++
	changed := f.why != err.Error()
	f.why = err.Error()
	pr.asks[name] = f
	pr.mu.Unlock()
	if changed {
		logf("pool %s: %s looks idle, but does not answer when asked for room, so it is not deleted: %v", pm.Pool, name, err)
	}
	if f.n == poolAskMax {
		pr.tell("Pool "+pm.Pool+": "+name+" cannot be deleted",
			"It looks idle, but has not answered for "+config.ShortDuration(poolAskMax*poolTick)+". Look at it, or delete it by hand: hagos machine remove "+name+", then destroy it")
	}
}

// pullPoolTranscripts fetches the new transcripts of an idle pool
// machine, before it is deleted with them.
func pullPoolTranscripts(ctx context.Context, m fleet.Machine) error {
	st, err := pullMachineTranscripts(ctx, m)
	if st.Files > 0 {
		logf("transcripts: fetched %s (%s) from %s", config.Plural(st.Files, "log"), formatBytes(st.Bytes), m.Name)
	}
	if err == nil {
		err = st.Err()
	}
	return err
}

// pullTranscripts fetches what is new in an idle machine's transcripts,
// before it goes: true when it may be deleted. The machine said yes to the
// ask just before, so no start that asks goes there meanwhile. A fetch
// that fails holds the delete for the next tick, poolPullMax times; then
// it goes anyway, and you are told: a machine that is never deleted costs
// money. One with no node API, or an older Hagos, has nothing to fetch.
// The queue starts nothing meanwhile (tick holds its busy flag); the hub
// fetched up to 10 minutes ago, so this is mostly only what came since.
func (pr *poolRunner) pullTranscripts(pm fleet.PoolMachine, m fleet.Machine) bool {
	if pr.pull == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), poolPullTime)
	err := pr.pull(ctx, m)
	cancel()
	pr.mu.Lock()
	pr.init()
	if err == nil || errors.Is(err, fleet.ErrNoAPI) || errors.Is(err, transcripts.ErrNotServed) {
		delete(pr.pulls, m.Name)
		pr.mu.Unlock()
		if err != nil {
			logf("pool %s: no transcripts fetched from %s before it is deleted: %v", pm.Pool, m.Name, err)
		}
		return true
	}
	pr.pulls[m.Name]++
	n := pr.pulls[m.Name]
	if n >= poolPullMax {
		delete(pr.pulls, m.Name)
	}
	pr.mu.Unlock()
	if n < poolPullMax {
		logf("pool %s: %s is idle, but its transcripts could not be fetched, so it is not deleted yet (try %d of %d): %v", pm.Pool, m.Name, n, poolPullMax, err)
		return false
	}
	logf("pool %s: deleting %s without all its transcripts: %v", pm.Pool, m.Name, err)
	pr.tell("Pool "+pm.Pool+": "+m.Name+"'s transcripts were not all fetched",
		"It was idle, and the fetch failed "+strconv.Itoa(poolPullMax)+" times, so it is deleted anyway. See the watch log")
	return true
}

// askAnswered forgets the failed asks of the machine called name.
func (pr *poolRunner) askAnswered(name string) {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	delete(pr.asks, name)
}

// setIdle notes that the member called name is idle (now), or not (zero),
// and gives since when it is.
func (pr *poolRunner) setIdle(name string, now time.Time) time.Time {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	pr.init()
	if now.IsZero() {
		delete(pr.idle, name)
		delete(pr.asks, name) // not idle: no ask
		return now
	}
	if since, ok := pr.idle[name]; ok {
		return since
	}
	pr.idle[name] = now
	return now
}

// poolIdle tells whether a machine has nothing to lose: online, no agents,
// and no worktrees (work lives in worktrees; one there keeps the machine
// until you destroy it, or gc does).
func poolIdle(v fleet.MachineView) bool {
	if !v.Online || v.HerdrDown || v.Info == nil || v.Rows == nil || v.Info.Agents > 0 {
		return false
	}
	return !slices.ContainsFunc(*v.Rows, func(r fleet.ListRow) bool { return r.IsWorktree })
}

// runPoolCommand runs a pool's create or destroy through your login shell,
// as a terminal would, so it finds hcloud, fly or docker. The timeout stops
// all it started.
func runPoolCommand(ctx context.Context, command string, env []string) (string, error) {
	cmd := config.LoginShell(ctx, command)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		err = errors.New("it took too long, and was stopped")
	}
	return string(out), err
}

// poolSummary says, per pool, what it has made: a line for hagos queue.
func poolSummary(list []fleet.PoolMachine) []string {
	type count struct{ all, coming, going int }
	by := map[string]*count{}
	for _, pm := range list {
		c := by[pm.Pool]
		if c == nil {
			c = &count{}
			by[pm.Pool] = c
		}
		c.all++
		switch {
		case pm.Gone != "":
			c.going++
		case !pm.Ready:
			c.coming++
		}
	}
	var out []string
	for _, name := range config.SortedKeys(by) {
		c := by[name]
		line := fmt.Sprintf("Pool %s: %s", name, config.Plural(c.all, "machine"))
		var parts []string
		if c.coming > 0 {
			parts = append(parts, fmt.Sprintf("%d on the way", c.coming))
		}
		if c.going > 0 {
			parts = append(parts, fmt.Sprintf("%d being deleted", c.going))
		}
		if len(parts) > 0 {
			line += " (" + strings.Join(parts, ", ") + ")"
		}
		out = append(out, line+".")
	}
	return out
}
