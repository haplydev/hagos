package phone

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hanse/agentctl/internal/mux"
)

// write makes the files, each path relative to root, with their parent
// folders.
func write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, text := range files {
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func names(cmds []Command) string {
	var out []string
	for _, c := range cmds {
		out = append(out, c.Name)
	}
	return strings.Join(out, " ")
}

func TestClaudeCommands(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	plugin := filepath.Join(home, ".claude", "plugins", "cache", "m", "tools", "1.0")
	off := filepath.Join(home, ".claude", "plugins", "cache", "m", "off", "1.0")
	other := filepath.Join(home, ".claude", "plugins", "cache", "m", "other", "1.0")
	write(t, cwd, map[string]string{
		".claude/commands/deploy.md":          "---\ndescription: Deploy it\n---\nGo.\n",
		".claude/skills/tdd/SKILL.md":         "---\nname: tdd\ndescription: Project TDD\n---\n",
		".claude/settings.json":               `{"enabledPlugins": {"other@m": true}}`,
		".claude/settings.local.json":         `{"enabledPlugins": {"tools@m": true}}`,
		".claude/commands/notes.txt":          "not a command",
		".claude/commands/sub/nested.md":      "A folder only sorts them\n",
		".claude/commands/a/b/c/deep.md":      "Too deep\n",
		".claude/skills/has space/SKILL.md":   "---\ndescription: x\n---\n",
		".claude/skills/no-skill-file/README": "",
	})
	write(t, home, map[string]string{
		".claude/commands/plain.md":     "# Say hello\n\nMore text.\n",
		".claude/skills/tdd/SKILL.md":   "---\nname: tdd\ndescription: The user's TDD\n---\n",
		".claude/skills/long/SKILL.md":  "---\nname: \"long\"\ndescription: >\n  Folded over\n  two lines.\nother: x\n---\n",
		".claude/skills/quiet/SKILL.md": "---\nname: quiet\nuser-invocable: false\ndescription: Only for the model\n---\n",
		".claude/settings.json":         `{"enabledPlugins": {"tools@m": false, "off@m": false}}`,
		".claude/plugins/installed_plugins.json": `{"version": 2, "plugins": {
			"tools@m": [{"scope": "user", "installPath": "` + plugin + `"}],
			"off@m": [{"scope": "user", "installPath": "` + off + `"}],
			"other@m": [{"scope": "project", "projectPath": "/somewhere/else", "installPath": "` + other + `"}]}}`,
	})
	write(t, plugin, map[string]string{
		".claude-plugin/plugin.json": `{"name": "kit", "skills": ["./extra/review", "../../escape"], "commands": "./more"}`,
		"skills/grill/SKILL.md":      "---\nname: grill\ndescription: Grill me\n---\n",
		"extra/review/SKILL.md":      "---\ndescription: Review it\n---\n",
		"commands/cards.md":          "---\ndescription: Test cards\n---\n",
		"more/hi.md":                 "Say hi\n",
		"../../escape/SKILL.md":      "---\nname: escape\n---\n", // outside the plugin
	})
	write(t, off, map[string]string{"skills/nope/SKILL.md": "---\nname: nope\n---\n"})
	write(t, other, map[string]string{"skills/nope/SKILL.md": "---\nname: nope\n---\n"})

	cmds := Commands("claude", cwd, home, filepath.Join(home, ".claude"))
	want := "deploy nested tdd plain long kit:grill kit:review kit:cards kit:hi compact context clear"
	if got := names(cmds); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	about := map[string]string{}
	for _, c := range cmds {
		about[c.Name] = c.About
	}
	for name, want := range map[string]string{
		"deploy": "Deploy it", "nested": "A folder only sorts them", "tdd": "Project TDD", "plain": "Say hello", "long": "Folded over two lines.",
		"kit:review": "Review it", "kit:hi": "Say hi",
	} {
		if about[name] != want {
			t.Errorf("%s: about = %q, want %q", name, about[name], want)
		}
	}
	// The harness's name finds it as well as its kind.
	if got := names(Commands("claude-code", cwd, home, filepath.Join(home, ".claude"))); got != want {
		t.Errorf("claude-code: got %s", got)
	}
}

func TestPiCommands(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	write(t, cwd, map[string]string{
		".pi/prompts/check.md":               "---\ndescription: Check it\n---\nCheck.\n",
		".agents/skills/group/deep/SKILL.md": "---\nname: deep\ndescription: Found in a folder of skills\n---\n",
		".pi/skills/no-description/SKILL.md": "---\nname: no-description\n---\n",
		".pi/skills/check/SKILL.md":          "---\nname: check\ndescription: A skill, not the prompt\n---\n",
	})
	write(t, home, map[string]string{
		".pi/agent/prompts/check.md":         "The user's, which the project's hides\n",
		".pi/agent/skills/agentctl/SKILL.md": "---\nname: agentctl\ndescription: Manage it\n---\n",
	})
	want := "check skill:check skill:deep skill:agentctl compact session new"
	if got := names(Commands("pi", cwd, home, "")); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestCommandsNone(t *testing.T) {
	// A harness agentctl does not know the commands of, and folders that
	// are not there: no commands, and no error.
	if got := Commands("codex", t.TempDir(), t.TempDir(), t.TempDir()); len(got) != 0 {
		t.Errorf("codex: %v", got)
	}
	if got := names(Commands("claude", "", "", "")); got != "compact context clear" {
		t.Errorf("no folders: %s", got)
	}
}

func TestShort(t *testing.T) {
	long := strings.Repeat("ø", 200)
	if got := short(long); len([]rune(got)) != 160 || !strings.HasSuffix(got, "…") {
		t.Errorf("short of 200 = %d runes", len([]rune(got)))
	}
	if got := short(" a\n\tb "); got != "a b" {
		t.Errorf("got %q", got)
	}
}

// agentsMux is a mux with only these agents.
type agentsMux struct {
	mux.Mux
	agents []mux.Agent
}

func (m agentsMux) Agents() ([]mux.Agent, error) { return m.agents, nil }

func TestHandleCommands(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	// Claude Code's own folder can be elsewhere: the user's commands are
	// read from there, not from ~/.claude.
	claudeDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	write(t, claudeDir, map[string]string{"commands/mine.md": "Mine\n"})
	write(t, home, map[string]string{".claude/commands/unused.md": "Not read\n"})
	write(t, cwd, map[string]string{".claude/commands/deploy.md": "Deploy\n"})
	rm := New(Deps{Mux: agentsMux{agents: []mux.Agent{
		{PaneID: "w1:p1", Kind: "claude", Cwd: cwd},
		{PaneID: "w1:p2", Kind: "codex", Cwd: cwd},
	}}})
	h := rm.Mux()
	get := func(pane string) (int, string) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/agents/"+pane+"/commands", nil))
		return w.Code, w.Body.String()
	}
	code, body := get("w1:p1")
	var r struct{ Commands []Command }
	if code != 200 || json.Unmarshal([]byte(body), &r) != nil || names(r.Commands) != "deploy mine compact context clear" {
		t.Errorf("claude: %d %s", code, body)
	}
	// None is an empty list, not null, so the app can read it as one.
	if code, body := get("w1:p2"); code != 200 || strings.TrimSpace(body) != `{"commands":[]}` {
		t.Errorf("codex: %d %s", code, body)
	}
	if code, _ := get("w1:p9"); code != http.StatusNotFound {
		t.Errorf("a gone agent: %d", code)
	}
}

// The agent can write to its worktree: a FIFO there must not hang the list
// (opening one blocks until someone writes to it).
func TestCommandsSkipFIFO(t *testing.T) {
	cwd := t.TempDir()
	write(t, cwd, map[string]string{".claude/commands/ok.md": "Fine\n"})
	for _, p := range []string{".claude/commands/fifo.md", ".claude/settings.json"} {
		if err := syscall.Mkfifo(filepath.Join(cwd, p), 0o644); err != nil {
			t.Skip("no FIFOs here:", err)
		}
	}
	os.MkdirAll(filepath.Join(cwd, ".claude", "skills", "pipe"), 0o755)
	syscall.Mkfifo(filepath.Join(cwd, ".claude", "skills", "pipe", "SKILL.md"), 0o644)
	done := make(chan string, 1)
	go func() { done <- names(Commands("claude", cwd, "", "")) }()
	select {
	case got := <-done:
		if got != "ok compact context clear" {
			t.Errorf("got %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Commands hangs on a FIFO")
	}
	// The folders themselves can be FIFOs too. os.ReadDir opens a folder
	// with O_DIRECTORY, so a FIFO fails at once and does not block.
	cwd = t.TempDir()
	os.MkdirAll(filepath.Join(cwd, ".claude"), 0o755)
	for _, p := range []string{".claude/commands", ".claude/skills"} {
		if err := syscall.Mkfifo(filepath.Join(cwd, p), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	go func() { done <- names(Commands("claude", cwd, "", "")) }()
	select {
	case got := <-done:
		if got != "compact context clear" {
			t.Errorf("FIFO folders: got %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Commands hangs on a FIFO folder")
	}
}

// A link to a big folder costs little: the list stops after maxLooks.
func TestCommandsLooksAreCapped(t *testing.T) {
	home := t.TempDir()
	files := map[string]string{}
	for i := range maxLooks + 100 {
		files[fmt.Sprintf(".pi/agent/prompts/p%05d.md", i)] = "x\n"
	}
	write(t, home, files)
	got := Commands("pi", "", home, "")
	// All of the budget goes on the first folder; the built in ones still come.
	if n := len(got); n > maxCommands || n < 3 || got[n-1].Name != "new" {
		t.Errorf("%d commands, last %+v", n, got[len(got)-1])
	}
	f := &finder{left: maxLooks}
	f.mdCommands(filepath.Join(home, ".pi", "agent", "prompts"), "", 1)
	if f.left != 0 {
		t.Errorf("left = %d after a folder bigger than the budget", f.left)
	}
	if _, err := f.open(filepath.Join(home, ".pi", "agent", "prompts", "p00000.md")); err == nil {
		t.Error("opened a file with no looks left")
	}
}
