package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/git"
)

func TestRepoFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	write := func(name, text string) {
		t.Helper()
		path := filepath.Join(home, "hagos", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("config.toml", "branch_prefix = \"you/\"\nport_stride = 5\n[repos.other]\nport_stride = 2\n")
	write("repos/app.toml", "# hagos config for app\npath = \"~/src/app\"\nport_stride = 1\nautonomy = \"pr\"\n[ports]\nPORT = 3000\n[loops.nightly]\nprompt = \"tidy up\"\nevery = \"24h\"\n")
	write("repos/lib.toml", "path = \"~/src/lib\"\nport_stride = 3\n")

	cfg, err := Load(&git.Repo{Name: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BranchPrefix != "you/" || cfg.PortStride != 1 || cfg.Ports["PORT"] != 3000 {
		t.Errorf("app: prefix %q, stride %d, ports %v", cfg.BranchPrefix, cfg.PortStride, cfg.Ports)
	}
	if _, ok := cfg.Loops["nightly"]; !ok {
		t.Errorf("app: no nightly loop: %v", cfg.Loops)
	}
	if cfg.AutonomyFrom != "repos/app.toml" {
		t.Errorf("AutonomyFrom = %q", cfg.AutonomyFrom)
	}
	if !slices.Contains(cfg.RepoPaths, "~/src/app") || !slices.Contains(cfg.RepoPaths, "~/src/lib") {
		t.Errorf("RepoPaths = %v", cfg.RepoPaths)
	}
	if want := filepath.Join(home, "hagos", "repos", "app.toml"); !slices.Contains(cfg.Sources, want) {
		t.Errorf("Sources = %v", cfg.Sources)
	}

	// Another repo's file does not apply.
	if cfg, err := Load(&git.Repo{Name: "other"}); err != nil || cfg.PortStride != 2 {
		t.Errorf("other: stride %d, err %v", cfg.PortStride, err)
	}

	// The whole home config as one text, as machine sync sends it.
	text, err := HomeText()
	if err != nil {
		t.Fatal(err)
	}
	if got := SectionNames(text); !slices.Equal(got, []string{"other", "app", "lib"}) {
		t.Errorf("HomeText sections = %v\n%s", got, text)
	}
	if !strings.Contains(text, "[repos.app.ports]\nPORT = 3000") || !strings.Contains(text, "[repos.app.loops.nightly]") {
		t.Errorf("HomeText:\n%s", text)
	}
	if err := ValidTOML(text); err != nil {
		t.Errorf("HomeText is not valid TOML: %v", err)
	}

	// Writes go to the repo's own file, without the prefix.
	old := HomeRepoText("lib")
	path, err := WriteHomeRepo("lib", old, "[repos.lib]\nport_stride = 4\n")
	if err != nil || path != RepoFile("lib") {
		t.Fatalf("WriteHomeRepo: %s, %v", path, err)
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "[repos.lib]") || !strings.Contains(string(data), "port_stride = 4") {
		t.Errorf("lib.toml:\n%s", data)
	}

	// A section that changed since it was read stays.
	before, _ := os.ReadFile(path)
	if _, err := WriteHomeRepo("lib", old, "[repos.lib]\nport_stride = 6\n"); err == nil || !strings.Contains(err.Error(), "changed while this ran") {
		t.Errorf("stale write: %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != string(before) {
		t.Errorf("a stale write changed lib.toml:\n%s", data)
	}

	// A repo in config.toml stays there; a new one gets a file of its own.
	if path, own := HomeRepoFile("other"); own || filepath.Base(path) != "config.toml" {
		t.Errorf("other goes to %s", path)
	}
	if path, own := HomeRepoFile("new"); !own || path != RepoFile("new") {
		t.Errorf("new goes to %s", path)
	}
	if got := HomeRepoText("app"); !strings.HasPrefix(got, "[repos.app]\n") {
		t.Errorf("HomeRepoText(app) = %q", got)
	}
}

func TestRepoFileErrors(t *testing.T) {
	for _, tc := range []struct{ config, file, want string }{
		{"[repos.app]\nport_stride = 1\n", "port_stride = 2\n", "keep one of them"},
		{"", "[plugins.digest]\nat = [\"09:00\"]\n", "top level of config.toml"},
		{"", "[repos.app]\nport_stride = 2\n", "without the [repos.app] header"},
		{"", "no_such_key = 1\n", "unknown key"},
		{"", "port_stride = \n", "repos/app.toml"},
	} {
		home := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", home)
		if err := os.MkdirAll(filepath.Join(home, "hagos", "repos"), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(home, "hagos", "config.toml"), []byte(tc.config), 0o644)
		_ = os.WriteFile(filepath.Join(home, "hagos", "repos", "app.toml"), []byte(tc.file), 0o644)
		_, err := Load(&git.Repo{Name: "app"})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: err = %v, want %q", tc.file, err, tc.want)
		}
	}
}

// A repo name with a dot is a quoted key: [repos."hagos.dev"].
func TestRepoFileDottedName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "hagos", "repos"), 0o755); err != nil {
		t.Fatal(err)
	}
	file := "path = \"~/src/site\"\nport_stride = 7\n[ports]\nPORT = 4000\n"
	if err := os.WriteFile(RepoFile("hagos.dev"), []byte(file), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(&git.Repo{Name: "hagos.dev"})
	if err != nil || cfg.PortStride != 7 || cfg.Ports["PORT"] != 4000 {
		t.Fatalf("stride %d, ports %v, err %v", cfg.PortStride, cfg.Ports, err)
	}
	text, err := HomeText()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(text, "[repos.\"hagos.dev\"]\n") || !strings.Contains(text, "[repos.\"hagos.dev\".ports]") {
		t.Errorf("HomeText:\n%s", text)
	}
	if got := SectionNames(text); !slices.Equal(got, []string{"hagos.dev"}) {
		t.Errorf("SectionNames = %q", got)
	}
	if got := ToLocal(FromLocal(file, "hagos.dev"), "hagos.dev"); got != "# hagos config for hagos.dev\n"+file {
		t.Errorf("round trip:\n%s", got)
	}
	// hagos.dev is not a subtable of hagos: taking one out keeps the other.
	if err := os.WriteFile(RepoFile("hagos"), []byte("port_stride = 3\n[env]\nA = \"b\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if text, err = HomeText(); err != nil {
		t.Fatal(err)
	}
	if got := RepoSection(text, "hagos"); strings.Contains(got, "4000") || !strings.Contains(got, "A = \"b\"") {
		t.Errorf("RepoSection(hagos):\n%s", got)
	}
	if got := RemoveSection(text, "hagos"); !slices.Equal(SectionNames(got), []string{"hagos.dev"}) || !strings.Contains(got, "PORT = 4000") {
		t.Errorf("RemoveSection(hagos):\n%s", got)
	}
	if got := RemoveSection(text, "hagos.dev"); !slices.Equal(SectionNames(got), []string{"hagos"}) || !strings.Contains(got, "A = \"b\"") {
		t.Errorf("RemoveSection(hagos.dev):\n%s", got)
	}
	if cfg, err := Load(&git.Repo{Name: "hagos"}); err != nil || cfg.PortStride != 3 {
		t.Errorf("hagos: stride %d, err %v", cfg.PortStride, err)
	}
	if err := os.Remove(RepoFile("hagos")); err != nil {
		t.Fatal(err)
	}

	// The same repo in config.toml too is found, quoted or not.
	if err := os.WriteFile(filepath.Join(home, "hagos", "config.toml"), []byte("[repos.\"hagos.dev\"]\nport_stride = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(&git.Repo{Name: "hagos.dev"}); err == nil || !strings.Contains(err.Error(), `config.toml has [repos."hagos.dev"] too`) {
		t.Errorf("err = %v", err)
	}
}

// Only the repo's own file is checked for keys; a typo in another repo's
// file does not stop this one.
func TestRepoFileOtherRepoKeys(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "hagos", "repos"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(RepoFile("lib"), []byte("no_such_key = 1\n"), 0o644)
	if _, err := Load(&git.Repo{Name: "app"}); err != nil {
		t.Errorf("app: %v", err)
	}
	if _, err := Load(&git.Repo{Name: "lib"}); err == nil {
		t.Error("lib loads with an unknown key")
	}
}

func TestKeyParts(t *testing.T) {
	for key, want := range map[string][]string{
		"repos.app":               {"repos", "app"},
		`repos."hagos.dev".ports`: {"repos", "hagos.dev", "ports"},
		`repos . 'a.b' . "c\"d"`:  {"repos", "a.b", `c"d`},
		`machines."10.0.0.1"`:     {"machines", "10.0.0.1"},
	} {
		if got := KeyParts(key); !slices.Equal(got, want) {
			t.Errorf("KeyParts(%s) = %q, want %q", key, got, want)
		}
	}
}
