package harness

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeCodex puts a codex on PATH that takes only the -c keys in known, the
// way Codex refuses a key it does not know.
func fakeCodex(t *testing.T, known string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"[ \"$1\" = -c ] || exit 2\n" +
		"[ \"$3 $4\" = \"features list\" ] || exit 2\n" +
		"case \"$2\" in " + known + ") exit 0 ;; esac\n" +
		"echo \"Error: unknown configuration field\" >&2; exit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A finished Codex turn keeps its steps on the screen, so the phone can show
// them; an older Codex, or a user who chose in Codex's config, gets nothing.
func TestCodexArgs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)

	fakeCodex(t, "tui.collapse_turn_details=false")
	if got := strings.Join(CodexArgs(), " "); got != "-c tui.collapse_turn_details=false" {
		t.Errorf("a Codex that knows the setting: %q", got)
	}
	h, _ := For("codex")
	if got := strings.Join(h.Args(), " "); got != "-c tui.collapse_turn_details=false" {
		t.Errorf("the codex harness: %q", got)
	}

	fakeCodex(t, "tui.something_else=1")
	if got := CodexArgs(); got != nil {
		t.Errorf("an older Codex refuses keys it does not know: %q", got)
	}

	t.Setenv("PATH", t.TempDir())
	if got := CodexArgs(); got != nil {
		t.Errorf("no codex: %q", got)
	}

	fakeCodex(t, "tui.collapse_turn_details=false")
	for _, c := range []struct {
		config string
		want   bool // the user chose
	}{
		{"[tui]\ncollapse_turn_details = true\n", true},
		{"[tui]\ncollapse_turn_details = false\n", true},
		{"[tui]\nanimations = false\n", false},
		{"model = \"gpt-6\"\n", false},
		{"not toml [", false},
	} {
		if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(c.config), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := CodexArgs() == nil; got != c.want {
			t.Errorf("config %q: left to the user = %v, want %v", c.config, got, c.want)
		}
	}
}
