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
