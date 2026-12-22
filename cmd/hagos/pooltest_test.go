package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
)

const testPool = "[pools.cloud]\ncreate = \"create\"\ndestroy = \"destroy\"\nmax = 2\nmax_agents = 1\n"

func askTest(t *testing.T, pool string) {
	t.Helper()
	if err := fleet.UpdatePoolTests(func(tests map[string]fleet.PoolTest) {
		tests[pool] = fleet.PoolTest{Requested: time.Now(), Steps: []string{"asked"}}
	}); err != nil {
		t.Fatal(err)
	}
}

// joinTestMachine joins the test machine and puts it online, idle, in the
// view.
func joinTestMachine(t *testing.T, fp *fakePool) fleet.PoolMachine {
	t.Helper()
	pms := fleet.PoolMachines()
	if len(pms) != 1 || !pms[0].Test {
		t.Fatalf("pool machines: %+v, want one test machine", pms)
	}
	ans, err := fleet.Join(fleet.Caller{NodeID: "n1", Node: "x"}, "100.64.0.2", fleet.JoinRequest{
		Token: envOf(fp.env[pms[0].Name], "HAGOS_JOIN_TOKEN"), Name: pms[0].Name, User: "dev",
	}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rows := []fleet.ListRow{}
	fp.mu.Lock()
	fp.views = []fleet.MachineView{{Name: ans.Name, Online: true, Info: &fleet.NodeInfo{}, Rows: &rows}}
	fp.mu.Unlock()
	return pms[0]
}

func told(fp *fakePool) []string {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	return slices.Clone(fp.told)
}

func TestPoolSelfTestPasses(t *testing.T) {
	poolHome(t, testPool)
	fp := newFakePool(t, nil)
	checked := 0
	fp.check = func(_ context.Context, m fleet.Machine) (string, error) {
		checked++
		return "  ✓ all good\n", nil
	}
	askTest(t, "cloud")

	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 1 || !strings.HasPrefix(ran[0], "create cloud-") {
		t.Fatalf("ran %q, want one create", ran)
	}
	// The next tick does not start it again.
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 0 {
		t.Fatalf("second tick ran %q", ran)
	}
	pm := joinTestMachine(t, fp)
	fp.tick()
	fp.settle(t)
	tst := fleet.PoolTests()["cloud"]
	if checked != 1 || !tst.OK || tst.Done.IsZero() || tst.Machine != pm.Name {
		t.Fatalf("after it came online: checked %d, test %+v", checked, tst)
	}
	if got := told(fp); len(got) != 1 || got[0] != "Pool cloud self-test passed" {
		t.Errorf("told %q", got)
	}
	// Tested and idle: it goes at once, not after idle (15m).
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 1 || ran[0] != "destroy "+pm.Name {
		t.Fatalf("after the test: ran %q, want destroy of %s", ran, pm.Name)
	}
	if checked != 1 {
		t.Errorf("checked %d times, want once", checked)
	}
}

func TestPoolSelfTestFails(t *testing.T) {
	poolHome(t, testPool)

	t.Run("a check", func(t *testing.T) {
		fp := newFakePool(t, nil)
		fp.check = func(context.Context, fleet.Machine) (string, error) {
			return "  ✓ git\n  ✗ gh is not logged in (ship and gc need it)\n    → gh auth login\n  ✗ Claude answers with its token: exit status 1\n", errors.New("exit status 1")
		}
		askTest(t, "cloud")
		fp.tick()
		fp.settle(t)
		pm := joinTestMachine(t, fp)
		fp.tick()
		fp.settle(t)
		tst := fleet.PoolTests()["cloud"]
		last := tst.Steps[len(tst.Steps)-1]
		if tst.OK || tst.Done.IsZero() || last != pm.Name+": gh is not logged in (ship and gc need it); Claude answers with its token: exit status 1" {
			t.Fatalf("test %+v", tst)
		}
		if got := told(fp); len(got) != 1 || got[0] != "Pool cloud self-test failed" {
			t.Errorf("told %q", got)
		}
		fp.tick() // tested: it goes
		fp.settle(t)
		fp.commands()
		if len(fleet.PoolMachines()) != 0 {
			t.Fatalf("left: %+v", fleet.PoolMachines())
		}
	})

	t.Run("create", func(t *testing.T) {
		fp := newFakePool(t, nil)
		fp.fails["create"] = errors.New("exit status 1")
		askTest(t, "cloud")
		fp.tick()
		fp.settle(t)
		tst := fleet.PoolTests()["cloud"]
		if tst.OK || tst.Done.IsZero() || !strings.Contains(tst.Steps[len(tst.Steps)-1], "it said no") {
			t.Fatalf("test %+v", tst)
		}
		// The test tells you, once; the queue's next create is not held back.
		if got := told(fp); len(got) != 1 || got[0] != "Pool cloud self-test failed" {
			t.Errorf("told %q", got)
		}
		if fp.errs["cloud"] != "" {
			t.Errorf("a failed test create holds the queue back: %q", fp.errs["cloud"])
		}
		if ran := fp.commands(); len(ran) != 2 || !strings.HasPrefix(ran[1], "destroy ") {
			t.Errorf("ran %q, want create, then destroy of what it may have made", ran)
		}
	})

	t.Run("join", func(t *testing.T) {
		fp := newFakePool(t, nil)
		askTest(t, "cloud")
		fp.tick()
		fp.settle(t)
		fp.later(16 * time.Minute)
		fp.tick()
		fp.settle(t)
		tst := fleet.PoolTests()["cloud"]
		if tst.OK || !strings.Contains(tst.Steps[len(tst.Steps)-1], "did not join within 15m") {
			t.Fatalf("test %+v", tst)
		}
		fp.commands()
	})

	t.Run("no room", func(t *testing.T) {
		fp := newFakePool(t, nil)
		for range 2 {
			if err := fleet.UpdatePoolMachines(func(l []fleet.PoolMachine) []fleet.PoolMachine {
				return append(l, fleet.PoolMachine{Pool: "cloud", Name: fleet.PoolMachineName("cloud"), Created: time.Now()})
			}); err != nil {
				t.Fatal(err)
			}
		}
		askTest(t, "cloud")
		fp.tick()
		fp.settle(t)
		tst := fleet.PoolTests()["cloud"]
		if tst.OK || !tst.Skipped || tst.Done.IsZero() || !strings.Contains(tst.Steps[len(tst.Steps)-1], "no room") {
			t.Fatalf("test %+v", tst)
		}
		// A busy pool works: no "failed" notification each day.
		if got := told(fp); len(got) != 0 {
			t.Errorf("told %q", got)
		}
		if ran := fp.commands(); slices.ContainsFunc(ran, func(c string) bool { return strings.HasPrefix(c, "create") }) {
			t.Errorf("made a machine past max: %q", ran)
		}
	})
}

// A test makes a machine only while the queue is not starting work: the
// queue's grow counts the machines and makes one too.
func TestPoolSelfTestWaitsForTheQueue(t *testing.T) {
	poolHome(t, testPool)
	fp := newFakePool(t, nil)
	fp.qr = &queueRunner{}
	fp.qr.busy.Store(true)
	askTest(t, "cloud")
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 0 {
		t.Fatalf("made a machine while the queue was busy: %q", ran)
	}
	fp.qr.busy.Store(false)
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 1 || !strings.HasPrefix(ran[0], "create ") {
		t.Fatalf("ran %q, want the create once the queue is free", ran)
	}
	if fp.qr.busy.Load() {
		t.Error("the tick kept the queue busy")
	}
}

func TestPoolSelfTestTimes(t *testing.T) {
	poolHome(t, testPool+"test = [\"03:00\"]\n")
	fp := newFakePool(t, nil)
	fp.check = func(context.Context, fleet.Machine) (string, error) { return "", nil }
	day := time.Date(2026, 12, 10, 2, 0, 0, 0, time.Local)
	fp.now = day
	// A test of yesterday's 03:00 is due: it runs once.
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 1 {
		t.Fatalf("ran %q, want the create of yesterday's test", ran)
	}
	_ = fleet.UpdatePoolTests(func(tests map[string]fleet.PoolTest) { // it ended
		tst := tests["cloud"]
		tst.Done = day
		tests["cloud"] = tst
	})
	_ = fleet.UpdatePoolMachines(func([]fleet.PoolMachine) []fleet.PoolMachine { return nil })
	fp.later(30 * time.Minute)
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 0 {
		t.Fatalf("02:30: ran %q, want nothing (the 03:00 of today is not yet)", ran)
	}
	fp.later(31 * time.Minute)
	fp.tick()
	fp.settle(t)
	if ran := fp.commands(); len(ran) != 1 {
		t.Fatalf("03:01: ran %q, want today's create", ran)
	}
}

func TestPoolSelfTestWritesNothingWithoutPools(t *testing.T) {
	poolHome(t, "")
	fp := newFakePool(t, nil)
	fp.tick()
	if _, err := os.Stat(config.StateDir() + "/fleet/pool-tests.json"); err == nil {
		t.Error("pool-tests.json written for a hub without pools")
	}
}

func TestSelftestFailures(t *testing.T) {
	if got := selftestFailures("  ✓ a\n  ✗ b is missing\n    → fix\n  ✗ c\n", errors.New("x")); got != "b is missing; c" {
		t.Errorf("got %q", got)
	}
	if got := selftestFailures("ssh: connect to host vm: Connection refused\n", errors.New("exit status 255")); got != "the checks did not run: ssh: connect to host vm: Connection refused" {
		t.Errorf("got %q", got)
	}
}

func TestMachineTestHelp(t *testing.T) {
	poolHome(t, "")
	a := &app{}
	for _, args := range [][]string{{"--help"}, {"-h"}, {}, {"a", "b"}} {
		err := a.machineTest(args)
		if err == nil || err.Error() != machineTestUsage {
			t.Errorf("machine test %q: got %v, want the usage", args, err)
		}
	}
	if err := a.machineTest([]string{"nosuch"}); err == nil || !strings.Contains(err.Error(), `no pool "nosuch"`) {
		t.Errorf("machine test nosuch: got %v", err)
	}
}
