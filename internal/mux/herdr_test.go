package mux

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A shell still starting can eat typed text, so the agent is only typed
// once a probe has run; a mangled probe is cleared and typed again.
func TestWaitShellPrompt(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	herdr := `#!/bin/sh
echo "$*" >> "` + log + `"
case "$*" in
  *"wait-output"*)
    n=$(grep -c wait-output "` + log + `")
    if [ "$n" -lt 2 ]; then echo '{"error":{"code":"timeout","message":"no match"}}' >&2; exit 1; fi
    echo '{"result":{}}' ;;
  *) echo '{"result":{}}' ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "herdr"), []byte(herdr), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if !(Herdr{}).waitShellPrompt("w1:p1") {
		t.Fatal("the shell answered the second probe")
	}
	data, _ := os.ReadFile(log)
	var steps []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		f := strings.Fields(line)
		steps = append(steps, f[0]+" "+f[1])
	}
	want := []string{"pane run", "pane wait-output", "pane send-keys", "pane run", "pane wait-output"}
	if !reflect.DeepEqual(steps, want) {
		t.Errorf("calls = %q, want %q", steps, want)
	}
	if !strings.Contains(string(data), `agentctl""-ready`) || !strings.Contains(string(data), "ctrl+c") {
		t.Errorf("calls:\n%s", data)
	}
}

// fakeHerdr puts a herdr on PATH that prints out.
func fakeHerdr(t *testing.T, out string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "herdr"), []byte("#!/bin/sh\ncat <<'JSON'\n"+out+"\nJSON\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// One herdr call gives agents, workspaces and tabs, as agent list,
// workspace list and tab list name them.
func TestHerdrLook(t *testing.T) {
	fakeHerdr(t, `{"id":"cli:api:snapshot","result":{"type":"snapshot","snapshot":{
		"agents":[{"name":"eng-1","agent":"claude","agent_status":"idle","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/x"}],
		"workspaces":[{"workspace_id":"w1","label":"x","worktree":{"checkout_path":"/x","repo_root":"/r","is_linked_worktree":true}}],
		"tabs":[{"tab_id":"w1:t1","workspace_id":"w1","label":"review"}],
		"panes":[],"layouts":[],"protocol":22,"version":"0.9.5"}}}`)
	look, err := Herdr{}.Look()
	if err != nil {
		t.Fatal(err)
	}
	if len(look.Agents) != 1 || look.Agents[0].Kind != "claude" || look.Agents[0].TabID != "w1:t1" {
		t.Errorf("agents = %+v", look.Agents)
	}
	if len(look.Workspaces) != 1 || look.Workspaces[0].Worktree == nil || !look.Workspaces[0].Worktree.IsLinked {
		t.Errorf("workspaces = %+v", look.Workspaces)
	}
	if len(look.Tabs) != 1 || look.Tabs[0].Label != "review" || look.Tabs[0].WorkspaceID != "w1" {
		t.Errorf("tabs = %+v", look.Tabs)
	}
}

// An answer of another shape is an error, not "nothing is open": that would
// take every local name down and forget every agent's status.
func TestHerdrLookOtherShape(t *testing.T) {
	for _, out := range []string{
		`{"result":{"type":"snapshot","state":{"agents":[]}}}`,
		`{"result":{"snapshot":{"agents":[],"workspaces":[]}}}`,
	} {
		fakeHerdr(t, out)
		if look, err := (Herdr{}).Look(); err == nil {
			t.Errorf("%s: no error, look %+v", out, look)
		}
	}
	// Nothing open is fine.
	fakeHerdr(t, `{"result":{"snapshot":{"agents":[],"workspaces":[],"tabs":[]}}}`)
	if _, err := (Herdr{}).Look(); err != nil {
		t.Errorf("nothing open: %v", err)
	}
}
