package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeExec(t *testing.T, path, script string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestInstallTools(t *testing.T) {
	dir, bin := t.TempDir(), t.TempDir()
	log := filepath.Join(bin, "log")
	writeExec(t, filepath.Join(bin, "mise"), "#!/bin/sh\necho \"$* in $(pwd) PORT=$PORT\" >> "+log+"\nexit ${FAKE_EXIT:-0}\n")
	env := []string{"PATH=" + bin, "PORT=8110"}
	t.Setenv("PATH", bin)

	// No config: mise is not run.
	var out bytes.Buffer
	if err := installTools(dir, env, &out); err != nil || out.Len() != 0 {
		t.Fatalf("no config: %v, %q", err, out.String())
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("no config: mise ran")
	}

	// A config: mise install runs in the worktree, with its env.
	if err := os.WriteFile(filepath.Join(dir, ".tool-versions"), []byte("go 1.27.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := installTools(dir, env, &out); err != nil {
		t.Fatalf("with config: %v", err)
	}
	got, _ := os.ReadFile(log)
	real, _ := filepath.EvalSymlinks(dir)
	if want := "install --yes in " + real + " PORT=8110\n"; string(got) != want && string(got) != strings.Replace(want, real, dir, 1) {
		t.Fatalf("mise ran as %q, want %q", got, want)
	}

	// mise fails: the start fails, and says which file.
	failEnv := append(env, "FAKE_EXIT=1")
	if err := installTools(dir, failEnv, &out); err == nil || !strings.Contains(err.Error(), ".tool-versions") {
		t.Fatalf("mise fails: %v", err)
	}

	// No mise: a warning, and the start goes on.
	t.Setenv("PATH", t.TempDir())
	out.Reset()
	if err := installTools(dir, env, &out); err != nil || !strings.Contains(out.String(), "mise is not installed") {
		t.Fatalf("no mise: %v, %q", err, out.String())
	}
}

func TestMiseConfig(t *testing.T) {
	dir := t.TempDir()
	if got := miseConfig(dir); got != "" {
		t.Fatalf("empty: %q", got)
	}
	// A folder by that name is no config.
	if err := os.MkdirAll(filepath.Join(dir, "mise.toml"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := miseConfig(dir); got != "" {
		t.Fatalf("folder: %q", got)
	}
	writeExec(t, filepath.Join(dir, ".config", "mise", "config.toml"), "[tools]\n")
	if got := miseConfig(dir); got != ".config/mise/config.toml" {
		t.Fatalf("got %q", got)
	}
}

func TestEnsureMise(t *testing.T) {
	home, bin := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/bash")
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	calls := filepath.Join(home, "curl-calls")
	// A fake curl: the "installer" it saves makes ~/.local/bin/mise, or
	// does not with FAKE_NO_MISE.
	writeExec(t, filepath.Join(bin, "curl"), `#!/bin/sh
echo "$@" >> "$HOME/curl-calls"
[ -n "$FAKE_CURL_FAIL" ] && { echo "curl: (6) Could not resolve host" >&2; exit 6; }
cat > "$3" <<'EOF'
[ -n "$FAKE_NO_MISE" ] && exit 0
mkdir -p "$HOME/.local/bin" && printf '#!/bin/sh\n' > "$HOME/.local/bin/mise" && chmod +x "$HOME/.local/bin/mise"
EOF
`)
	rc := filepath.Join(home, ".bashrc")

	// The download fails: an error, and no PATH line.
	t.Setenv("FAKE_CURL_FAIL", "1")
	if err := ensureMise(); err == nil || !strings.Contains(err.Error(), "Could not resolve host") {
		t.Fatalf("download fails: %v", err)
	}
	t.Setenv("FAKE_CURL_FAIL", "")
	// The installer runs but makes no mise: an error.
	t.Setenv("FAKE_NO_MISE", "1")
	if err := ensureMise(); err == nil || !strings.Contains(err.Error(), "is not there") {
		t.Fatalf("no mise made: %v", err)
	}
	t.Setenv("FAKE_NO_MISE", "")
	if data, _ := os.ReadFile(rc); strings.Contains(string(data), miseShimsRCLine) {
		t.Fatal("a failed install put the shims in PATH")
	}

	// It works, and again changes nothing.
	for range 2 {
		if err := ensureMise(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "mise")); err != nil {
		t.Fatal("no mise installed")
	}
	data, _ := os.ReadFile(calls)
	if n := strings.Count(string(data), "\n"); n != 3 {
		t.Fatalf("curl ran %d times, want 3 (two failed, one install):\n%s", n, data)
	}
	if !strings.Contains(string(data), "-o") || !strings.Contains(string(data), miseInstaller) {
		t.Fatalf("curl args: %s", data)
	}
	data, _ = os.ReadFile(rc)
	if n := strings.Count(string(data), miseShimsRCLine); n != 1 {
		t.Fatalf(".bashrc has the shims line %d times, want 1:\n%s", n, data)
	}

	// mise from elsewhere (apt, Homebrew): nothing is downloaded.
	if err := os.Remove(filepath.Join(home, ".local", "bin", "mise")); err != nil {
		t.Fatal(err)
	}
	writeExec(t, filepath.Join(bin, "mise"), "#!/bin/sh\n")
	if err := ensureMise(); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(calls); strings.Count(string(data), "\n") != 3 {
		t.Fatalf("downloaded with mise on PATH:\n%s", data)
	}
}
