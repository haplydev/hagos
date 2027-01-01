package testshard

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// sample runs go test on testdata/sample. It gives what go test printed, and
// for each test that ran, the process it ran in.
func sample(t *testing.T, reads, shard string, flags ...string) (string, map[string]string, error) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "ran")
	cmd := exec.Command("go", append(append([]string{"test"}, flags...), "./testdata/sample")...)
	cmd.Env = append(os.Environ(), "SAMPLE_RAN="+log, "SAMPLE_READS="+reads, "TEST_SHARD="+shard)
	out, err := cmd.CombinedOutput()

	ran := map[string]string{}
	data, _ := os.ReadFile(log)
	for line := range strings.Lines(string(data)) {
		name, pid, _ := strings.Cut(strings.TrimSpace(line), " ")
		if ran[name] != "" {
			t.Errorf("%s ran twice", name)
		}
		ran[name] = pid
	}
	return string(out), ran, err
}

func processes(ran map[string]string) int {
	pids := map[string]bool{}
	for _, pid := range ran {
		pids[pid] = true
	}
	return len(pids)
}

func TestAllTestsRunOnce(t *testing.T) {
	out, ran, err := sample(t, "sample_test.go", "", "-count=1")
	if err != nil || len(ran) != 10 || processes(ran) != 2 {
		t.Errorf("%d tests in %d processes (%v), want 10 in 2:\n%s", len(ran), processes(ran), err, out)
	}
}

func TestShardsTogetherAreAll(t *testing.T) {
	t.Run("split", testShardsTogether)

	// RunPart keeps them in one process.
	t.Run("part", func(t *testing.T) {
		t.Setenv("SAMPLE_PART", "1")
		testShardsTogether(t)
		if _, ran, err := sample(t, "sample_test.go", "1/2", "-count=1"); err != nil || processes(ran) != 1 {
			t.Errorf("%d processes (%v), want 1", processes(ran), err)
		}
		if out, ran, err := sample(t, "sample_test.go", "3/2", "-count=1"); err == nil || len(ran) != 0 || !strings.Contains(out, `TEST_SHARD="3/2"`) {
			t.Errorf("a wrong shard: %v, ran %v:\n%s", err, ran, out)
		}
	})
}

func testShardsTogether(t *testing.T) {
	all := map[string]bool{}
	for i := 1; i <= 3; i++ {
		out, ran, err := sample(t, "sample_test.go", fmt.Sprintf("%d/3", i), "-count=1")
		if err != nil || len(ran) < 3 || len(ran) > 4 {
			t.Errorf("shard %d ran %d tests (%v):\n%s", i, len(ran), err, out)
		}
		for name := range ran {
			if all[name] {
				t.Errorf("%s is in two shards", name)
			}
			all[name] = true
		}
	}

	if len(all) != 10 {
		t.Errorf("the shards ran %d tests, want 10", len(all))
	}
}

// go test may not take the result of one part for another, or for all tests.
func TestPartIsNotCachedForOthers(t *testing.T) {
	// Old, as go test does not cache what read a file from the last two seconds.
	reads := filepath.Join(t.TempDir(), "reads")
	if err := os.WriteFile(reads, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(reads, old, old); err != nil {
		t.Fatal(err)
	}

	for _, part := range []string{"", "1"} {
		// The same environment each time, apart from TEST_SHARD.
		log := filepath.Join(t.TempDir(), "ran")
		for _, c := range []struct {
			shard  string
			cached bool
		}{{"1/2", false}, {"1/2", true}, {"2/2", false}, {"", false}, {"", true}} {
			cmd := exec.Command("go", "test", "./testdata/sample")
			cmd.Env = append(os.Environ(), "SAMPLE_PART="+part, "SAMPLE_RAN="+log, "SAMPLE_READS="+reads, "TEST_SHARD="+c.shard)
			out, err := cmd.CombinedOutput()
			if cached := strings.Contains(string(out), "(cached)"); err != nil || cached != c.cached {
				t.Errorf("SAMPLE_PART=%q TEST_SHARD=%q: cached %v (%v), want %v:\n%s", part, c.shard, cached, err, c.cached, out)
			}
		}
	}
}

// -count=2 runs each test twice, not twice in each of two rounds.
func TestCount(t *testing.T) {
	log := filepath.Join(t.TempDir(), "ran")
	cmd := exec.Command("go", "test", "-count=2", "./testdata/sample")
	cmd.Env = append(os.Environ(), "SAMPLE_RAN="+log, "SAMPLE_READS=sample_test.go", "TEST_SHARD=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}

	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "\n"); n != 20 {
		t.Errorf("the 10 tests ran %d times together, want 20", n)
	}
}

// A test that fails in another process fails the package, and says why.
func TestFailureShows(t *testing.T) {
	out, _, err := sample(t, "no-such-file", "", "-count=1")
	if err == nil || !strings.Contains(out, "--- FAIL: Test10") || !strings.Contains(out, "cannot read:") {
		t.Errorf("err %v, output:\n%s", err, out)
	}
	if strings.Contains(out, "Test01 (") {
		t.Errorf("the tests that passed are shown too:\n%s", out)
	}
}

func TestOneProcessWithRun(t *testing.T) {
	out, ran, err := sample(t, "sample_test.go", "", "-count=1", "-run=Test0")
	if err != nil || len(ran) != 9 || processes(ran) != 1 {
		t.Errorf("%d tests in %d processes (%v), want 9 in 1:\n%s", len(ran), processes(ran), err, out)
	}

	out, ran, err = sample(t, "sample_test.go", "1/3", "-count=1", "-run=Test0")
	if err == nil || len(ran) != 0 || !strings.Contains(out, "TEST_SHARD does not work together with -run") {
		t.Errorf("TEST_SHARD with -run: %v, ran %v:\n%s", err, ran, out)
	}
}

// go test keeps a result until a file that the tests read changes. The tests
// read it in another process, so go test does not see that by itself.
func TestCacheSeesFiles(t *testing.T) {
	// In the module: go test looks at no other files. Old, as it does not
	// cache what read a file from the last two seconds.
	f, err := os.CreateTemp("testdata", "cache-test-*.txt")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	t.Cleanup(func() { os.Remove(f.Name()) })
	reads, err := filepath.Abs(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	write := func(text string, age time.Duration) {
		t.Helper()
		if err := os.WriteFile(reads, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(reads, time.Now().Add(-age), time.Now().Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	// The same environment each time, or go test runs them again for that.
	log := filepath.Join(t.TempDir(), "ran")
	cached := func() bool {
		t.Helper()
		cmd := exec.Command("go", "test", "./testdata/sample")
		cmd.Env = append(os.Environ(), "SAMPLE_RAN="+log, "SAMPLE_READS="+reads, "TEST_SHARD=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return strings.Contains(string(out), "(cached)")
	}

	write("one", time.Hour)
	if cached() {
		t.Error("cached the first time")
	}
	if !cached() {
		t.Error("not cached when nothing changed")
	}
	write("other", time.Minute)
	if cached() {
		t.Error("cached after the file changed")
	}
}

func TestPick(t *testing.T) {
	tests := []string{"a", "b", "c", "d", "e"}
	if got, err := pick(tests, "2/3"); err != nil || !slices.Equal(got, []string{"b", "e"}) {
		t.Errorf("2/3 = %v, %v", got, err)
	}
	if got, err := pick(tests, "9/12"); err != nil || len(got) != 0 {
		t.Errorf("more shards than tests: %v, %v", got, err)
	}

	for _, bad := range []string{"0/3", "4/3", "2", "a/b", "1/", "1/0", "1/2/3"} {
		if got, err := pick(tests, bad); err == nil {
			t.Errorf("%q = %v, want an error", bad, got)
		}
	}
}
