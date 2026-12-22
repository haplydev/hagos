package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
)

// A pool's self-test finds what breaks a pool before real work does: an
// expired Tailscale key, a full cloud, a token that stopped working, a tool
// the machines miss. The watch service makes a machine with the pool as for
// work, and once it is online the hub runs `hagos node selftest` there:
// doctor, a tiny Claude prompt, and gh with its token. You get a
// notification either way, and the machine is deleted as soon as it is
// idle. `hagos machine test <pool>` asks for one; a pool's test times
// ([pools.<name>] test = ["03:00"]) run it each day.

const (
	poolCheckTime   = 5 * time.Minute  // how long the checks on a test machine may take
	poolTestPickup  = 90 * time.Second // the watch looks every 30 s; longer: it does not run
	poolTestMaxWait = 10 * time.Minute // after boot, how long machine test waits for the checks
)

// tests starts the self-tests that were asked for, or whose time came, and
// ends the ones of pools that are not in the config any more.
func (pr *poolRunner) tests(pools map[string]config.PoolConfig) {
	now := pr.now()
	var start []string
	var gone []string
	_ = fleet.UpdatePoolTests(func(tests map[string]fleet.PoolTest) {
		for _, name := range config.SortedKeys(pools) {
			t := tests[name]
			if at := pools[name].LastTestAt(now); !at.IsZero() && t.Requested.Before(at) && !t.Running() {
				t = fleet.PoolTest{Requested: now, Steps: []string{"the test of " + at.Format("15:04")}}
				tests[name] = t
			}
			if t.Running() && t.Started.IsZero() {
				start = append(start, name)
			}
		}
		for name, t := range tests {
			if _, ok := pools[name]; !ok && t.Running() {
				t.Done, t.Steps = now, append(t.Steps, "pool "+name+" is not in the config")
				tests[name] = t
				gone = append(gone, name)
			}
		}
	})
	for _, name := range gone {
		logf("pool %s: its self-test ends: the pool is not in the config", name)
	}
	for _, name := range start {
		pr.startTest(name, pools[name])
	}
}

// startTest makes the test machine of pool. A pool with all its machines
// has no room for one.
func (pr *poolRunner) startTest(pool string, p config.PoolConfig) {
	have := 0
	for _, pm := range fleet.PoolMachines() {
		if pm.Pool == pool && pm.Gone == "" {
			have++
		}
	}
	if have >= p.Max {
		// Not a failure: the pool made those machines. No notification.
		why := fmt.Sprintf("skipped: the pool has all its machines (max %d), so there is no room for a test machine", p.Max)
		_ = fleet.UpdatePoolTests(func(tests map[string]fleet.PoolTest) {
			t := tests[pool]
			t.Done, t.Skipped, t.Steps = pr.now(), true, append(t.Steps, why)
			tests[pool] = t
		})
		logf("pool %s: self-test %s", pool, why)
		return
	}
	// Started before create runs: the next tick must not start it again.
	_ = fleet.UpdatePoolTests(func(tests map[string]fleet.PoolTest) {
		t := tests[pool]
		t.Started = pr.now()
		tests[pool] = t
	})
	name, err := pr.make(pool, p, true)
	if err != nil {
		pr.endTest(pool, "", false, "could not start create: "+err.Error())
		return
	}
	pr.testStep(pool, name, "making "+name+" with create")
}

// testStep adds a step to pool's test, when it is the test of machine
// ("": any).
func (pr *poolRunner) testStep(pool, machine, step string) {
	_ = fleet.UpdatePoolTests(func(tests map[string]fleet.PoolTest) {
		t := tests[pool]
		if !t.Running() || machine != "" && t.Machine != "" && t.Machine != machine {
			return
		}
		if machine != "" {
			t.Machine = machine
		}
		t.Steps = append(t.Steps, step)
		tests[pool] = t
	})
}

// endTest ends pool's test of machine ("": the one that runs), and tells
// you how it went. A test that ended already is left as it is.
func (pr *poolRunner) endTest(pool, machine string, ok bool, why string) {
	ended := false
	_ = fleet.UpdatePoolTests(func(tests map[string]fleet.PoolTest) {
		t := tests[pool]
		if !t.Running() || machine != "" && t.Machine != "" && t.Machine != machine {
			return
		}
		t.Done, t.OK, t.Steps, ended = pr.now(), ok, append(t.Steps, why), true
		tests[pool] = t
	})
	if !ended {
		return
	}
	if ok {
		logf("pool %s: self-test passed: %s", pool, why)
		pr.tell("Pool "+pool+" self-test passed", config.Truncate(why, 200))
		return
	}
	logf("pool %s: self-test failed: %s", pool, why)
	pr.tell("Pool "+pool+" self-test failed", config.Truncate(why, 200))
}

// checkTest runs the checks on a test machine that came online, and marks it
// tested: it goes as soon as it is idle.
func (pr *poolRunner) checkTest(pm fleet.PoolMachine, m fleet.Machine) {
	key := "check " + pm.Name
	pr.mu.Lock()
	pr.init()
	busy := pr.running[key]
	pr.running[key] = true
	pr.mu.Unlock()
	if busy {
		return
	}
	pr.testStep(pm.Pool, pm.Name, fmt.Sprintf("%s joined in %s; checking it", pm.Name, config.ShortDuration(pr.now().Sub(pm.Created))))
	goSafe("pool self-test", func() {
		defer pr.setRunning(key, false)
		ctx, cancel := context.WithTimeout(context.Background(), poolCheckTime)
		out, err := pr.check(ctx, m)
		cancel()
		_ = fleet.UpdatePoolMachines(func(list []fleet.PoolMachine) []fleet.PoolMachine {
			for i := range list {
				if list[i].Name == pm.Name {
					list[i].Tested = true
				}
			}
			return list
		})
		if err == nil {
			pr.endTest(pm.Pool, pm.Name, true, fmt.Sprintf("%s was made, joined in %s, and its checks passed (doctor, Claude, gh). It is deleted when idle.",
				pm.Name, config.ShortDuration(pr.now().Sub(pm.Created))))
			return
		}
		pr.endTest(pm.Pool, pm.Name, false, pm.Name+": "+selftestFailures(out, err))
	})
}

// selftestFailures is what failed in the output of node selftest: its ✗
// lines, or the error when it has none.
func selftestFailures(out string, err error) string {
	var fails []string
	for line := range strings.Lines(out) {
		if l := strings.TrimSpace(line); strings.HasPrefix(l, "✗") {
			fails = append(fails, strings.TrimSpace(strings.TrimPrefix(l, "✗")))
		}
	}
	if len(fails) == 0 {
		return "the checks did not run: " + config.FirstNonEmpty(config.LastLine(strings.TrimSpace(out)), err.Error())
	}
	return strings.Join(fails, "; ")
}

// checkMachine runs node selftest on m.
func checkMachine(ctx context.Context, m fleet.Machine) (string, error) {
	out, err := m.Output(ctx, nil, "node", "selftest")
	return string(out), err
}

// nodeSelftest is what a pool's self-test runs on its new machine: doctor,
// and that the tokens work, as doctor only sees that they are there.
func (a *app) nodeSelftest() error {
	failed := a.doctor() != nil
	fmt.Println("\nTokens at work")
	run := func(what string, args ...string) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.WaitDelay = 5 * time.Second
		out, err := cmd.CombinedOutput()
		if err != nil {
			failed = true
			fmt.Printf("  ✗ %s: %v %s\n", what, err, config.Truncate(config.LastLine(strings.TrimSpace(string(out))), 200))
			return
		}
		fmt.Printf("  ✓ %s\n", what)
	}
	run("gh works with its token (gh api user)", "gh", "api", "user", "--jq", ".login")
	if a.cfg.Kind() == "claude" {
		run("Claude answers with its token (a tiny prompt to haiku)", "claude", "-p", "--model", "haiku", "Reply with just: ok")
	}
	if failed {
		return errors.New("the self-test found problems")
	}
	return nil
}

// machineTestLine is the line of machine test in machineUsage too.
const machineTestLine = `  hagos machine test <pool>                make a machine with the pool, check
                                              it (doctor, Claude, gh) and delete it`

const machineTestUsage = "usage:\n" + machineTestLine

// machineTest is `hagos machine test <pool>`: it asks the watch service for
// a self-test of the pool, and shows it until it is done.
func (a *app) machineTest(args []string) error {
	// -h, --help and other flags are not pool names: pool names are keys
	// in config.toml, and do not start with a dash.
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return errors.New(machineTestUsage)
	}
	pool := args[0]
	p, ok := a.cfg.Pools[pool]
	if !ok {
		return fmt.Errorf("no pool %q in ~/.config/hagos/config.toml (pools: %s)", pool, config.OrDash(strings.Join(config.SortedKeys(a.cfg.Pools), ", ")))
	}
	asked := time.Now()
	if err := fleet.UpdatePoolTests(func(tests map[string]fleet.PoolTest) {
		if t := tests[pool]; t.Running() {
			asked = t.Requested
			return
		}
		tests[pool] = fleet.PoolTest{Requested: asked, Steps: []string{"asked for by hagos machine test"}}
	}); err != nil {
		return err
	}
	fmt.Printf("Testing pool %s: the watch service makes a machine, checks it and deletes it. Ctrl-C stops the waiting, not the test.\n", pool)
	shown := 0
	deadline := asked.Add(p.BootTime() + poolTestMaxWait)
	for {
		t := fleet.PoolTests()[pool]
		if t.Requested.Before(asked) {
			return errors.New("the test was taken back (pool-tests.json changed)")
		}
		for ; shown < len(t.Steps); shown++ {
			fmt.Println("  " + t.Steps[shown])
		}
		switch {
		case !t.Done.IsZero() && t.OK:
			return nil
		case !t.Done.IsZero() && t.Skipped:
			return errors.New("the test did not run; try again when the pool has room")
		case !t.Done.IsZero():
			return fleet.ErrAlreadyShown
		case t.Started.IsZero() && time.Since(asked) > poolTestPickup:
			return errors.New("the watch service has not started the test: is it running? (hagos doctor) It starts it when it runs")
		case time.Now().After(deadline):
			return fmt.Errorf("no result after %s; the watch log says more", config.ShortDuration(time.Since(asked)))
		}
		time.Sleep(2 * time.Second)
	}
}

// testMachineGone ends the test of a test machine that went before its
// checks ran.
func (pr *poolRunner) testMachineGone(pm fleet.PoolMachine, why string) {
	if pm.Test && !pm.Tested {
		pr.endTest(pm.Pool, pm.Name, false, pm.Name+": "+why)
	}
}
