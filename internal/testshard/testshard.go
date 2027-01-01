// Package testshard runs the tests of one package in several processes, side
// by side. It is for packages whose tests set environment variables and
// package variables, so t.Parallel is not possible, but mostly wait for other
// programs.
//
// A package turns it on in two places:
//
//	func TestMain(m *testing.M) { os.Exit(testshard.Run(m)) }
//
//	func TestShards(t *testing.T) { testshard.Shards(t) }
//
// Each process runs TestMain again, so temp folders made there are its own.
// With -run, or another flag that picks tests or measures them, all runs in
// one process as usual.
//
// TEST_SHARD=2/3 runs only the second third of the tests, for CI jobs that
// share the work. A package whose tests can run in one process uses RunPart
// instead of Run, and needs no TestShards, for that alone.
package testshard

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// childEnv is set in the processes that Shards starts. It names a folder that
// they share.
const childEnv = "TEST_SHARD_CHILD"

// groupSize is how many tests one process gets at a time. Few, so that the
// slow ones spread out; not one, as each process runs TestMain first.
const groupSize = 8

// passOn are the flags that change how tests run, but not which ones. All
// other flags turn the split off.
var passOn = []string{"test.v", "test.short", "test.count", "test.parallel", "test.timeout", "test.paniconexit0", "test.testlogfile"}

// env is the environment before TestMain changes it. The other processes get
// this one, as their own TestMain changes it again.
var env = os.Environ()

// split is true in the process that hands out the tests.
var split bool

// Shared is a folder for all processes of this run, for things that are slow
// to make. It is "" in a process that is alone.
func Shared() string { return os.Getenv(childEnv) }

// Run is m.Run, but it hands the tests out to other processes when all tests
// of the package are to run.
func Run(m *testing.M) int {
	if os.Getenv(childEnv) != "" {
		return m.Run()
	}
	if !flag.Parsed() {
		flag.Parse()
	}

	if other := otherFlag(); other != "" {
		if os.Getenv("TEST_SHARD") != "" {
			return refuse(other)
		}
		return m.Run()
	}

	split = true
	if err := flag.Set("test.run", "^TestShards$"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return m.Run()
}

// RunPart is m.Run, for only the tests that TEST_SHARD picks when it is set.
func RunPart(m *testing.M) int {
	shard := os.Getenv("TEST_SHARD")
	if os.Getenv(childEnv) != "" {
		return m.Run()
	}
	if shard == "" {
		return noteShard(m.Run())
	}
	if !flag.Parsed() {
		flag.Parse()
	}
	if other := otherFlag(); other != "" {
		return refuse(other)
	}

	tests, err := list(append(slices.Clone(env), childEnv+"="+os.TempDir()))
	if err == nil {
		tests, err = pick(tests, shard)
	}
	if err == nil {
		err = flag.Set("test.run", only(tests))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return noteShard(m.Run())
}

// noteShard tells go test that the result depends on TEST_SHARD. Go notes only
// what is read inside m.Run, and RunPart reads it before. Without this, go test
// takes the result of one part for all the others, and says "(cached)".
func noteShard(code int) int {
	path := flag.Lookup("test.testlogfile").Value.String()
	if path == "" {
		return code // go test does not keep this result
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err == nil {
		_, err = f.WriteString("getenv TEST_SHARD\n")
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "note TEST_SHARD for go test:", err)
		return 2
	}
	return code
}

// otherFlag is a flag that someone gave and that is not in passOn, or "".
func otherFlag() string {
	other := ""
	flag.Visit(func(f *flag.Flag) {
		if !slices.Contains(passOn, f.Name) {
			other = f.Name
		}
	})
	return other
}

func refuse(other string) int {
	fmt.Fprintf(os.Stderr, "TEST_SHARD does not work together with -%s\n", strings.TrimPrefix(other, "test."))
	return 2
}

// only is the -run that runs these tests and no others.
func only(tests []string) string { return "^(" + strings.Join(tests, "|") + ")$" }

// Shards runs all other tests of the package, in as many processes as
// -parallel says (the number of CPUs by default). It does nothing when Run
// did not split the tests.
func Shards(t *testing.T) {
	if !split {
		t.Skip("the tests run in one process")
	}
	shared, logs := t.TempDir(), t.TempDir()
	env := append(slices.Clone(env), childEnv+"="+shared)
	tests, err := list(env)
	if err != nil {
		t.Fatal(err)
	}
	if tests, err = pick(tests, os.Getenv("TEST_SHARD")); err != nil {
		t.Fatal(err)
	}

	groups := make(chan []string)
	var wg sync.WaitGroup
	var mu sync.Mutex // for what the processes print
	for range parallel() {
		wg.Go(func() {
			for group := range groups {
				out, err := run(t, env, group, filepath.Join(logs, group[0]))
				mu.Lock()
				if err != nil || testing.Verbose() {
					os.Stdout.Write(out)
				}
				if err != nil {
					t.Errorf("%s: %v", strings.Join(group, ", "), err)
				}
				mu.Unlock()
			}
		})
	}
	for group := range slices.Chunk(tests, groupSize) {
		groups <- group
	}
	close(groups)
	wg.Wait()

	if err := replay(logs); err != nil {
		t.Error(err)
	}
}

// testName is what Go runs with -run. Benchmarks are in the list too.
var testName = regexp.MustCompile(`^(Test|Example|Fuzz)\w*$`)

// list gives the names of all tests in this program, except TestShards.
func list(env []string) ([]string, error) {
	cmd := exec.Command(os.Args[0], "-test.list=.")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list the tests: %w", err)
	}

	var tests []string
	for line := range strings.Lines(string(out)) {
		name := strings.TrimSpace(line)
		if testName.MatchString(name) && name != "TestShards" {
			tests = append(tests, name)
		}
	}
	return tests, nil
}

// pick gives the tests of one shard, such as 2/3. It takes every third test,
// not a third of the list: tests of one file are often equally slow. "" is all.
func pick(tests []string, shard string) ([]string, error) {
	if shard == "" {
		return tests, nil
	}
	a, b, _ := strings.Cut(shard, "/")
	i, err1 := strconv.Atoi(a)
	n, err2 := strconv.Atoi(b)
	if err1 != nil || err2 != nil || i < 1 || i > n {
		return nil, fmt.Errorf("TEST_SHARD=%q: want a part and how many there are, such as 1/3", shard)
	}

	var mine []string
	for k := i - 1; k < len(tests); k += n {
		mine = append(mine, tests[k])
	}
	return mine, nil
}

// parallel is how many processes run at once.
func parallel() int {
	n, err := strconv.Atoi(flag.Lookup("test.parallel").Value.String())
	if err != nil || n < 1 {
		return 1
	}
	return n
}

// run runs some tests in a new process, and gives what it printed.
func run(t *testing.T, env, tests []string, log string) ([]byte, error) {
	args := []string{"-test.run=" + only(tests), "-test.testlogfile=" + log}
	// These have their own value there. The count has none: TestShards itself
	// already runs that many times.
	own := []string{"test.testlogfile", "test.timeout", "test.count"}
	flag.Visit(func(f *flag.Flag) {
		if slices.Contains(passOn, f.Name) && !slices.Contains(own, f.Name) {
			args = append(args, "-"+f.Name+"="+f.Value.String())
		}
	})
	if deadline, ok := t.Deadline(); ok {
		// A little before our own: then it is the process with the test that
		// hangs which says so, and none is left behind.
		left := max(time.Until(deadline)-5*time.Second, time.Second)
		args = append(args, "-test.timeout="+left.String())
	}

	cmd := exec.CommandContext(t.Context(), os.Args[0], args...)
	cmd.Env = env
	// A program that a test left running can hold the output open.
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	return out, err
}

// replay reads in this process what the tests read in theirs. go test notes
// which variables and files a test reads, and runs it again when one of them
// changes. It sees only this process, so without this it would call the
// package "(cached)" after a change in a file that only the tests read.
func replay(logs string) error {
	root, err := moduleRoot()
	if err != nil {
		return err
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	files, err := os.ReadDir(logs)
	if err != nil {
		return err
	}

	seen := map[string]bool{}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(logs, f.Name()))
		if err != nil {
			return err
		}
		dir := wd
		for line := range bytes.Lines(data) {
			op, name, _ := strings.Cut(strings.TrimSuffix(string(line), "\n"), " ")
			if op != "getenv" && !filepath.IsAbs(name) {
				name = filepath.Join(dir, name)
			}
			if op == "chdir" {
				dir = name
			}
			if seen[op+name] {
				continue
			}
			seen[op+name] = true

			// go test looks only at files in the module too.
			inside := name == root || strings.HasPrefix(name, root+string(filepath.Separator))
			switch {
			case op == "getenv" && name != childEnv:
				_ = os.Getenv(name)
			case op == "stat" && inside:
				_, _ = os.Stat(name)
			case op == "open" && inside:
				if f, err := os.Open(name); err == nil {
					f.Close()
				}
			}
		}
	}
	return nil
}

func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		up := filepath.Dir(dir)
		if up == dir {
			return "", errors.New("found no go.mod above the package")
		}
		dir = up
	}
}
