package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/store"
	"github.com/haplydev/hagos/internal/todo"
)

func openSteps(t *testing.T) []todo.Step {
	t.Helper()
	db, err := todo.DB()
	if err != nil {
		t.Fatal(err)
	}
	list, err := todo.List(db, false)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// runTodo runs hagos todo as the shell would, in repo r.
func runTodo(t *testing.T, r *git.Repo, argv ...string) (string, error) {
	t.Helper()
	o, err := parseArgs(append([]string{"todo"}, argv...))
	if err == nil {
		err = o.checkTodo()
	}
	if err != nil {
		return "", err
	}
	out := captureStdout(t, func() { err = (&app{o: o, r: r}).todoCmd(o.args[1:]) })
	return out, err
}

// ghListsPRs puts a gh on PATH that answers gh pr list with prs.
func ghListsPRs(t *testing.T, prs string) {
	t.Helper()
	bin := gitOnlyPath(t)
	gh := "#!/bin/sh\ncase \"$1 $2\" in 'pr list') echo '" + prs + "';; *) exit 1;; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

func TestTodoAddInWorktree(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	tg, _ := selfReviewSetup(t)
	ghListsPRs(t, `[]`)

	// The agent must say when.
	if _, err := runTodo(t, tg.repo, "add", "make", "a", "key"); err == nil || !strings.Contains(err.Error(), "--before-merge") {
		t.Errorf("add without a choice: %v", err)
	}
	if _, err := runTodo(t, tg.repo, "add", "x", "--before-merge", "--after-merge"); err == nil {
		t.Error("add takes both choices")
	}
	if steps := openSteps(t); len(steps) != 0 {
		t.Fatalf("steps = %+v", steps)
	}

	out, err := runTodo(t, tg.repo, "add", "make", "a", "key", "--before-merge")
	if err != nil || !strings.Contains(out, "Added step #1") || !strings.Contains(out, "does not merge the PR") || strings.Contains(out, "machine") {
		t.Errorf("add = %q, %v", out, err)
	}
	steps := openSteps(t)
	if len(steps) != 1 || steps[0].Text != "make a key" || !steps[0].BeforeMerge || steps[0].Path != tg.path ||
		steps[0].Name != filepath.Base(tg.path) || steps[0].Repo != git.OwnerName(tg.repo.Primary) || steps[0].PR != "" {
		t.Errorf("steps = %+v", steps)
	}

	ghListsPRs(t, `[{"number":7,"state":"OPEN","url":"https://github.com/o/r/pull/7"}]`)
	out, err = runTodo(t, tg.repo, "add", "make a key", "--after-merge")
	if err != nil || !strings.Contains(out, "#1 says this already") || strings.Contains(out, "does not merge") {
		t.Errorf("add again = %q, %v", out, err)
	}
	if steps := openSteps(t); len(steps) != 1 || steps[0].BeforeMerge || steps[0].PR != "https://github.com/o/r/pull/7" {
		t.Errorf("steps = %+v", steps)
	}

	ghListsPRs(t, `[{"number":7,"state":"MERGED","url":"https://github.com/o/r/pull/7"}]`)
	if _, err := runTodo(t, tg.repo, "add", "too late", "--before-merge"); err == nil || !strings.Contains(err.Error(), "merged already") {
		t.Errorf("before a merge that is done: %v", err)
	}
}

func TestTodoAddElsewhere(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	primary := &git.Repo{Name: "app", Primary: "/dev/me/app", Checkout: "/dev/me/app"}

	for _, r := range []*git.Repo{nil, primary} {
		if _, err := runTodo(t, r, "add", "x", "--before-merge"); err == nil || !strings.Contains(err.Error(), "in that worktree") {
			t.Errorf("--before-merge outside a worktree: %v", err)
		}
	}
	if _, err := runTodo(t, primary, "add", "renew the domain"); err != nil {
		t.Error(err)
	}
	if _, err := runTodo(t, nil, "add", " "); err == nil {
		t.Error("an empty step is saved")
	}
	if steps := openSteps(t); len(steps) != 1 || steps[0].Repo != "me/app" || steps[0].Path != "" {
		t.Errorf("steps = %+v", steps)
	}
}

// On a machine a hub added, the agent is told that the list goes with it.
func TestTodoAddOnMember(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINE", "vm-1")
	if err := os.MkdirAll(filepath.Dir(fleet.MachineNameFile()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fleet.MachineNameFile(), []byte("vm-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := runTodo(t, nil, "add", "make a key")
	if err != nil || !strings.Contains(out, "on vm-1") || !strings.Contains(out, "last reply") {
		t.Errorf("add = %q, %v", out, err)
	}

	db, _ := todo.DB()
	if _, _, err := todo.Add(db, todo.Step{Text: "x", Path: "/w/a", BeforeMerge: true}); err != nil {
		t.Fatal(err)
	}
	if b := stepsBlock("/w/a", ""); !strings.HasSuffix(b.next, "hagos todo done 2 --on vm-1") {
		t.Errorf("next = %q", b.next)
	}
}

func TestTodoListAndTick(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if out, err := runTodo(t, nil); err != nil || !strings.Contains(out, "No steps for you") {
		t.Errorf("empty list = %q, %v", out, err)
	}
	if out, err := runTodo(t, nil, "-o", "json"); err != nil || strings.TrimSpace(out) != "[]" {
		t.Errorf("empty json = %q, %v", out, err)
	}

	db, _ := todo.DB()
	for _, s := range []todo.Step{
		{Text: "make a key\nand \x1b[31mpaste it", Repo: "me/app", Name: "eng-1", Path: "/w/eng-1", PR: "https://github.com/me/app/pull/7", BeforeMerge: true},
		{Text: "call the bank"},
		{Text: "run the workflow", Repo: "me/app", Path: "/w/eng-1"},
	} {
		if _, _, err := todo.Add(db, s); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runTodo(t, nil)
	if err != nil || !strings.Contains(out, "#3  after the merge  me/app  ") || strings.Contains(out, "#2  after") || !strings.Contains(out, "#1  before the merge  me/app  eng-1  https://github.com/me/app/pull/7  ") ||
		!strings.Contains(out, "\n    make a key\n    and [31mpaste it\n") || strings.Contains(out, "\x1b") {
		t.Errorf("list = %q, %v", out, err)
	}

	for _, bad := range [][]string{{"done"}, {"done", "x"}, {"done", "0"}, {"done", "1", "9"}, {"list", "1"}, {"what"}, {"done", "1", "--all"}, {"-r", "app"}, {"-o", "yaml"}} {
		if _, err := runTodo(t, nil, bad...); err == nil {
			t.Errorf("hagos todo %q works", bad)
		}
	}
	if steps := openSteps(t); len(steps) != 3 {
		t.Errorf("a refused command changed the list: %+v", steps)
	}

	if out, err := runTodo(t, nil, "done", "#1", "2", "3"); err != nil || !strings.Contains(out, "hagos todo reopen 1") {
		t.Errorf("done = %q, %v", out, err)
	}
	if out, _ := runTodo(t, nil, "--all"); !strings.Contains(out, "#1  me/app") || !strings.Contains(out, "  done ") {
		t.Errorf("list --all = %q", out)
	}
	if _, err := runTodo(t, nil, "reopen", "2"); err != nil {
		t.Error(err)
	}
	out, _ = runTodo(t, nil, "-o", "json")
	var list []todo.Step
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list) != 1 || list[0].ID != 2 {
		t.Errorf("json = %s, %v", out, err)
	}
}

// The options of add are refused everywhere else, also where new work starts.
func TestTodoOptions(t *testing.T) {
	for _, argv := range [][]string{{"fix it", "--before-merge"}, {"ship", "--after-merge"}, {"todo", "--before-merge"}, {"todo", "done", "1", "--after-merge"}} {
		o, err := parseArgs(argv)
		if err != nil {
			t.Fatal(err)
		}
		if o.checkTodo() == nil {
			t.Errorf("%q is taken", argv)
		}
	}
}

// A step to do before the merge holds auto merge until you tick it off.
func TestStepHoldsMerge(t *testing.T) {
	tg, head, log := mergeEnv(t, true, "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Cleanup(func() { forgetMerge(tg.path) })
	const url = "https://github.com/o/r/pull/7"
	merge := func() (merged bool, out string) {
		out = captureStdout(t, func() {
			merged = (&app{}).mergeIfSettled(tg, "feat", url, cleanPull(head), nil, true, 0)
		})
		return merged, out
	}

	db, _ := todo.DB()
	for _, s := range []todo.Step{
		{Text: "make a key", Path: tg.path, BeforeMerge: true},
		{Text: "run the workflow", Path: tg.path},
		{Text: "of another one", Path: filepath.Join(filepath.Dir(tg.path), "other"), BeforeMerge: true},
	} {
		if _, _, err := todo.Add(db, s); err != nil {
			t.Fatal(err)
		}
	}
	if merged, out := merge(); merged || !strings.Contains(out, "not merged yet: a step only you can do comes first") {
		t.Fatalf("merged = %v, %s", merged, out)
	}
	if pr := waitingPR(tg.path, tg.branch, ""); pr == nil || !strings.HasSuffix(pr.Wait.Next, "hagos todo done 1") {
		t.Errorf("the phone does not say what to do: %+v", pr)
	}
	if note := shipStepsNote(tg.path, url); !strings.Contains(note, "(make a key)") {
		t.Errorf("ship says %q", note)
	}

	if err := todo.Tick(db, true, 1); err != nil {
		t.Fatal(err)
	}
	if merged, out := merge(); !merged {
		t.Errorf("not merged after the step is done: %s", out)
	}
	if data, _ := os.ReadFile(log); !strings.Contains(string(data), "mergePullRequest") {
		t.Errorf("gh calls: %s", data)
	}
	if note := shipStepsNote(tg.path, url); note != "" {
		t.Errorf("ship says %q", note)
	}
}

// When the list cannot be read, a step may be on it.
func TestUnreadableStepsHoldMerge(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	if err := os.MkdirAll(store.Path(), 0o755); err != nil { // a folder in its place
		t.Fatal(err)
	}
	if b := stepsBlock("/w/a", ""); !strings.Contains(b.reason, "cannot read") || b.next == "" || b.detail == "" {
		t.Errorf("block = %+v", b)
	}
}

// Steps stay when the worktree goes, and let go of its name.
func TestStepsOutliveWorktree(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	tg, _ := selfReviewSetup(t)
	tg.ws = ""
	db, _ := todo.DB()
	if _, _, err := todo.Add(db, todo.Step{Text: "make a key", Name: "feat", Path: tg.path, BeforeMerge: true}); err != nil {
		t.Fatal(err)
	}

	captureStdout(t, func() {
		if err := (&app{}).removeFiles(tg, true); err != nil {
			t.Fatal(err)
		}
	})
	if steps := openSteps(t); len(steps) != 1 || steps[0].Name != "feat" || steps[0].Path != "" || steps[0].BeforeMerge {
		t.Errorf("steps = %+v", steps)
	}
	if b := stepsBlock(tg.path, ""); b.reason != "" {
		t.Errorf("the next worktree with this name waits: %+v", b)
	}
}

// ship notes the PR on the steps, also when it takes over from a closed one,
// and says that a step comes first.
func TestShipNotesPROnSteps(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	a, _, _, wt, run := autoGCEnv(t, "herdr")
	writeSettings(t, wt, "auto_merge = true\nself_review = false\npr_description = \"commits\"\n")
	gh := `#!/bin/sh
case "$1 $2" in
  "pr list") echo '[{"number":6,"state":"CLOSED","url":"https://github.com/o/r/pull/6"}]' ;;
  "pr create") echo https://github.com/o/r/pull/7 ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	a.r = r
	run(wt, "branch", "-q", "-u", "origin/"+r.Branch)

	db, _ := todo.DB()
	for _, s := range []todo.Step{
		{Text: "make a key", Path: r.Checkout, PR: "https://github.com/o/r/pull/6", BeforeMerge: true},
		{Text: "run the workflow", Path: r.Checkout},
	} {
		if _, _, err := todo.Add(db, s); err != nil {
			t.Fatal(err)
		}
	}

	out := captureStdout(t, func() { err = a.ship(nil) })
	if err != nil || !strings.Contains(out, "Hagos does not merge it now: a step only you can do comes first (make a key). When it is done: hagos todo done 1") {
		t.Errorf("ship = %v, %s", err, out)
	}
	for _, s := range openSteps(t) {
		if s.PR != "https://github.com/o/r/pull/7" {
			t.Errorf("step = %+v", s)
		}
	}
}

// hagos todo --on vm-1 is vm-1's list. An older Hagos there stops at --todo,
// and does not start an agent on the words.
func TestTodoOnMachine(t *testing.T) {
	t.Setenv("HAGOS_MACHINE", "mac")
	t.Setenv("HAGOS_PROTOCOL", "")
	t.Setenv("HAGOS_SSH", "")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	bin := t.TempDir()
	log := filepath.Join(bin, "ssh.log")
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+log+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	argv := []string{"todo", "done", "3", "--on", "vm-1"}
	o, err := parseArgs(argv)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{o: o, cfg: config.Default()}
	a.cfg.Machines = map[string]config.MachineConfig{"vm-1": {Target: "vm-1"}}
	if routed, err := a.route(argv); !routed || err != nil {
		t.Fatalf("route = %v, %v", routed, err)
	}
	sent, _ := os.ReadFile(log)
	if !strings.Contains(string(sent), "--todo") || strings.Contains(string(sent), "--on") {
		t.Errorf("sent %s", sent)
	}

	// This Hagos takes the option.
	if o, err := parseArgs([]string{"--todo", "todo", "done", "3"}); err != nil || len(o.args) != 3 {
		t.Errorf("parseArgs = %+v, %v", o.args, err)
	}
}

// A worktree you removed with git, not with Hagos: a new one at its path
// starts without its steps.
func TestNewWorktreeHasNoOldSteps(t *testing.T) {
	primary, wt, run := worktreeConfigEnv(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	db, _ := todo.DB()
	if _, _, err := todo.Add(db, todo.Step{Text: "make a key", Name: "feat", Path: wt, BeforeMerge: true}); err != nil {
		t.Fatal(err)
	}
	run(primary, "worktree", "remove", "--force", wt)

	r, err := git.Find(primary)
	if err != nil {
		t.Fatal(err)
	}
	o := startOptions(t, "-b", "you/feat")
	cfg, err := o.startConfig(r)
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop at herdr")
	a := &app{o: o, r: r, cfg: cfg, h: openMux{err: stop}}
	captureStdout(t, func() { err = a.launch(Task{}) })
	if !errors.Is(err, stop) || !config.DirExists(wt) {
		t.Fatalf("launch: %v", err)
	}

	if b := stepsBlock(wt, ""); b.reason != "" {
		t.Errorf("the new worktree waits for an old step: %+v", b)
	}
	if steps := openSteps(t); len(steps) != 1 || steps[0].Name != "feat" || steps[0].Path != "" {
		t.Errorf("steps = %+v", steps)
	}
}
