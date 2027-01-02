package mux

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPlainLifecycle(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	p := Plain{}

	if p.Name() != "plain" {
		t.Fatalf("Name = %q", p.Name())
	}
	if err := p.Installed(); err != nil {
		t.Fatalf("Installed: %v", err)
	}

	repo := t.TempDir()
	wt := filepath.Join(t.TempDir(), "feat-1")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}

	// Open worktree and verify idempotency on second open.
	o1, err := p.WorktreeOpen(repo, wt, "feat-1")
	if err != nil {
		t.Fatalf("WorktreeOpen: %v", err)
	}
	o2, err := p.WorktreeOpen(repo, wt, "feat-1")
	if err != nil {
		t.Fatalf("WorktreeOpen 2: %v", err)
	}
	if o1.Workspace.WorkspaceID != o2.Workspace.WorkspaceID {
		t.Fatalf("expected same workspace ID, got %s vs %s", o1.Workspace.WorkspaceID, o2.Workspace.WorkspaceID)
	}
	if o1.Workspace.Worktree == nil || !o1.Workspace.Worktree.IsLinked {
		t.Fatalf("expected linked worktree metadata, got %+v", o1.Workspace.Worktree)
	}

	// Create agent tab with env and run a plain process agent.
	tab, err := p.TabCreate(o1.Workspace.WorkspaceID, wt, "agent", map[string]string{"MY_TEST_VAR": "hello-plain"})
	if err != nil {
		t.Fatalf("TabCreate: %v", err)
	}
	if err := p.TabRename(tab.Tab.TabID, "claude"); err != nil {
		t.Fatalf("TabRename: %v", err)
	}
	tabs, err := p.Tabs(o1.Workspace.WorkspaceID)
	if err != nil || len(tabs) != 2 {
		t.Fatalf("Tabs: %+v, %v", tabs, err)
	}

	// Fake agent binary that sleeps briefly, prints env and args, and exits.
	binDir := t.TempDir()
	fakeAgent := filepath.Join(binDir, "fake-agent")
	script := "#!/bin/sh\necho \"args=$* var=$MY_TEST_VAR ws=$HAGOS_PLAIN_WORKSPACE pane=$HAGOS_PLAIN_PANE\"\nsleep 0.2\nprintf '\\033[32mdone-line\\033[0m\\n'\n"
	if err := os.WriteFile(fakeAgent, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	blocked, err := p.AgentStart("worker-1", "fake-agent", tab.RootPane.PaneID, []string{"fix", "bug"})
	if err != nil || blocked {
		t.Fatalf("AgentStart: blocked=%v err=%v", blocked, err)
	}

	// While running, status should be working and AgentPrompt should refuse.
	agents, err := p.Agents()
	if err != nil || len(agents) != 1 || agents[0].Name != "worker-1" {
		t.Fatalf("Agents: %+v, %v", agents, err)
	}
	if agents[0].AgentStatus == "working" {
		if err := p.AgentPrompt("worker-1", "too early"); err == nil {
			t.Errorf("expected error prompting a working agent")
		}
	}

	// Wait until done.
	ag, err := p.AgentWait("worker-1", 5*time.Second)
	if err != nil {
		t.Fatalf("AgentWait: %v", err)
	}
	if ag.AgentStatus != "done" {
		t.Fatalf("expected done, got %s", ag.AgentStatus)
	}

	// ReadScreen with and without ANSI.
	plainOut, err := p.ReadScreen(tab.RootPane.PaneID, false, false)
	if err != nil {
		t.Fatalf("ReadScreen plain: %v", err)
	}
	if !strings.Contains(string(plainOut), "args=fix bug var=hello-plain") {
		t.Errorf("unexpected output: %q", string(plainOut))
	}
	if !strings.Contains(string(plainOut), "ws="+o1.Workspace.WorkspaceID) || !strings.Contains(string(plainOut), "pane="+tab.RootPane.PaneID) {
		t.Errorf("missing plain env vars in output: %q", string(plainOut))
	}
	if strings.Contains(string(plainOut), "\x1b[") {
		t.Errorf("expected ANSI stripped: %q", string(plainOut))
	}
	ansiOut, err := p.ReadScreen(tab.RootPane.PaneID, true, true)
	if err != nil || !strings.Contains(string(ansiOut), "\x1b[32m") {
		t.Errorf("expected ANSI preserved: %q, %v", string(ansiOut), err)
	}

	// Follow-up AgentPrompt once done.
	if err := p.AgentPrompt("worker-1", "second turn"); err != nil {
		t.Fatalf("AgentPrompt: %v", err)
	}
	if _, err := p.AgentWait("worker-1", 5*time.Second); err != nil {
		t.Fatalf("AgentWait 2: %v", err)
	}
	out2, _ := p.ReadScreen(tab.RootPane.PaneID, true, false)
	if !strings.Contains(string(out2), "args=second turn") {
		t.Errorf("expected second turn in output: %q", string(out2))
	}

	// WorkspaceClose removes workspace and cleans up log.
	if err := p.WorkspaceClose(o1.Workspace.WorkspaceID); err != nil {
		t.Fatalf("WorkspaceClose: %v", err)
	}
	wss, err := p.Workspaces()
	if err != nil || len(wss) != 0 {
		t.Fatalf("expected 0 workspaces after close, got %+v, %v", wss, err)
	}
	if _, err := os.Stat(plainLogPath(tab.RootPane.PaneID)); !os.IsNotExist(err) {
		t.Errorf("expected pane log removed, got %v", err)
	}
}

func TestPlainFailurePaths(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	p := Plain{}

	if err := p.WorkspaceClose("pw-missing"); err == nil {
		t.Error("expected error closing missing workspace")
	}
	if err := p.TabClose("pt-missing"); err == nil {
		t.Error("expected error closing missing tab")
	}
	if _, err := p.PaneCwd("pp-missing"); err == nil {
		t.Error("expected error for missing pane cwd")
	}
	if _, err := p.ReadScreen("pp-missing", false, false); err == nil {
		t.Error("expected error for missing pane screen")
	}
	if _, err := p.AgentStart("a", "nonexistent-binary-xyz-123", "pp-1", nil); err == nil {
		t.Error("expected error for missing agent binary")
	}

	o, err := p.WorkspaceCreate(t.TempDir(), "ws")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.SendKeys(o.RootPane.PaneID, "enter"); err == nil {
		t.Error("expected error for unsupported SendKeys")
	}
	if err := p.SendKeys(o.RootPane.PaneID, "ctrl+c"); err != nil {
		t.Errorf("ctrl+c on idle pane should succeed: %v", err)
	}
}

func TestPlainGrokSessions(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("GROK_HOME", t.TempDir())
	t.Setenv("TEST_GROK_CWD", url.PathEscape(dir))
	const fake = `#!/bin/sh
printf '%s\n' "$@"
if [ "$1" = --session-id ]; then
  path="$GROK_HOME/sessions/$TEST_GROK_CWD/$2"
  mkdir -p "$path"
  [ "$7" = "--single=fail" ] && exit 1
  echo '{}' > "$path/summary.json"
fi
`
	if err := os.WriteFile(filepath.Join(bin, "grok"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}

	p := Plain{}
	w, err := p.WorkspaceCreate(dir, "ws")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.WorkspaceClose(w.Workspace.WorkspaceID) })

	var authorID string
	for _, name := range []string{"author", "review", "failed"} {
		tab, err := p.TabCreate(w.Workspace.WorkspaceID, dir, name, nil)
		if err != nil {
			t.Fatal(err)
		}
		pane := tab.RootPane.PaneID
		args := []string{"--model", "grok-5-beta", "--effort", "high"}
		switch name {
		case "author":
			args = append(args, "--", "--first task")
		case "failed":
			args = append(args, "--", "fail")
		}
		if _, err := p.AgentStart(name, "grok", pane, args); err != nil {
			t.Fatal(err)
		}
		if name == "review" {
			// A start without a task waits for a prompt.
			if err := p.AgentPrompt(name, "--first task"); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := p.AgentWait(name, 5*time.Second); err != nil {
			t.Fatal(err)
		}

		out, err := p.ReadScreen(pane, true, false)
		lines := strings.Split(string(out), "\n")
		if err != nil || len(lines) < 3 || lines[0] != "--session-id" || lines[1] == "" || lines[1] == authorID {
			t.Fatalf("%s: %q, %v", name, out, err)
		}
		id := lines[1]
		if name == "author" {
			authorID = id
		}

		if err := p.AgentPrompt(name, "next task"); err != nil {
			t.Fatal(err)
		}
		if _, err := p.AgentWait(name, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		const flags = "\n--model\ngrok-5-beta\n--effort\nhigh\n--single="
		want := "--session-id\n" + id + flags + "--first task\n--resume\n" + id + flags + "next task\n"
		if name == "failed" {
			// A login failure leaves no summary.json. The next prompt
			// must start a fresh session instead of resuming that ID.
			got, err := p.ReadScreen(pane, true, false)
			lines := strings.Split(string(got), "\n")
			if err != nil || len(lines) < 10 || lines[8] == "" || lines[8] == id {
				t.Fatalf("retry: %q, %v", got, err)
			}
			want = "--session-id\n" + id + flags + "fail\n--session-id\n" + lines[8] + flags + "next task\n"
		}
		if got, err := p.ReadScreen(pane, true, false); err != nil || string(got) != want {
			t.Errorf("%s: %q, %v, want %q", name, got, err, want)
		}
	}
}

func TestPlainAgentArgs(t *testing.T) {
	if got := strings.Join(plainAgentArgs("claude", []string{"--model", "opus", "hi"}), " "); got != "-p --model opus hi" {
		t.Errorf("claude: %q", got)
	}
	if got := strings.Join(plainAgentArgs("claude", []string{"-p", "hi"}), " "); got != "-p hi" {
		t.Errorf("claude already -p: %q", got)
	}
	if got := strings.Join(plainAgentArgs("codex", []string{"hi"}), " "); got != "exec hi" {
		t.Errorf("codex: %q", got)
	}
	if got := strings.Join(plainAgentArgs("codex", []string{"exec", "hi"}), " "); got != "exec hi" {
		t.Errorf("codex already exec: %q", got)
	}
	if got := strings.Join(plainAgentArgs("pi", []string{"hi"}), " "); got != "-p hi" {
		t.Errorf("pi: %q", got)
	}
	if got := strings.Join(plainAgentArgs("agy", []string{"--model", "gemini", "-i", "hi"}), " "); got != "--model gemini -p hi" {
		t.Errorf("agy: %q", got)
	}
	if got := strings.Join(plainAgentArgs("agy", []string{"--model", "gemini", "-i=hi"}), " "); got != "--model gemini -p=hi" {
		t.Errorf("agy -i=: %q", got)
	}
	if got := strings.Join(plainAgentArgs("agy", []string{"--model", "gemini", "--prompt-interactive=hi"}), " "); got != "--model gemini -p=hi" {
		t.Errorf("agy --prompt-interactive=: %q", got)
	}
	if got := strings.Join(plainAgentArgs("agy", []string{"--model", "gemini", "hi"}), " "); got != "--model gemini -p hi" {
		t.Errorf("agy positional: %q", got)
	}
	if got := strings.Join(plainAgentArgs("agy", []string{"--model", "gemini", "-p=hi"}), " "); got != "--model gemini -p=hi" {
		t.Errorf("agy already -p=: %q", got)
	}

	flags := plainKeepFlags("claude", []string{"--permission-mode", "acceptEdits", "--model", "opus", "first prompt"})
	if got := strings.Join(plainPromptArgs("claude", flags, "more"), " "); got != "-p -c --permission-mode acceptEdits --model opus more" {
		t.Errorf("claude prompt with flags: %q", got)
	}
	noPromptFlags := plainKeepFlags("claude", []string{"--model", "opus"})
	if got := strings.Join(noPromptFlags, " "); got != "--model opus" {
		t.Errorf("claude flags without prompt lost flag value: %q", got)
	}
	cFlags := plainKeepFlags("codex", []string{"-c", "model_reasoning_effort=high", "first"})
	if got := strings.Join(plainPromptArgs("codex", cFlags, "more"), " "); got != "exec resume --last -c model_reasoning_effort=high more" {
		t.Errorf("codex prompt with flags: %q", got)
	}
	pFlags := plainKeepFlags("pi", []string{"--model", "sonnet", "first"})
	if got := strings.Join(plainPromptArgs("pi", pFlags, "more"), " "); got != "-p -c --model sonnet more" {
		t.Errorf("pi prompt with flags: %q", got)
	}
	aFlags := plainKeepFlags("agy", []string{"--model", "gemini", "-i", "first"})
	if got := strings.Join(plainPromptArgs("agy", aFlags, "more"), " "); got != "-c --model gemini -p more" {
		t.Errorf("agy prompt with flags: %q", got)
	}
	if got := strings.Join(plainPromptArgs("agy", nil, "more"), " "); got != "-c -p more" {
		t.Errorf("agy prompt without flags: %q", got)
	}
	midFlags := plainKeepFlags("agy", []string{"-i", "first", "--print-timeout", "30s", "-c"})
	if got := strings.Join(plainPromptArgs("agy", midFlags, "more"), " "); got != "-c --print-timeout 30s -p more" {
		t.Errorf("agy mid prompt flag: %q", got)
	}
	eqFlags := plainKeepFlags("agy", []string{"--model", "gemini", "--prompt-interactive=first"})
	if got := strings.Join(plainPromptArgs("agy", eqFlags, "more"), " "); got != "-c --model gemini -p more" {
		t.Errorf("agy = prompt flag: %q", got)
	}

	// PID reuse guard: our own PID is alive, so a mismatched start time must return false.
	if pidMatches(os.Getpid(), "Mon Jan  1 00:00:00 1990") {
		t.Errorf("expected pidMatches to reject mismatched start time for live PID")
	}
	if !pidMatches(os.Getpid(), procStartTime(os.Getpid())) {
		t.Errorf("expected pidMatches to accept matching start time for live PID")
	}
}
