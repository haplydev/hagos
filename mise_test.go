package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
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

// fakeMise logs each call to log, and prints two tool folders for bin-paths.
// FAKE_INSTALL_EXIT, FAKE_USE_EXIT and FAKE_BINPATHS_EXIT make those fail;
// which fails (no such tool in use) unless FAKE_WHICH_EXIT=0.
func fakeMise(log string) string {
	return `#!/bin/sh
echo "$* in $(pwd) PORT=$PORT" >> "` + log + `"
case "$1" in
install) exit ${FAKE_INSTALL_EXIT:-0} ;;
use) exit ${FAKE_USE_EXIT:-0} ;;
which) exit ${FAKE_WHICH_EXIT:-1} ;;
bin-paths) [ -n "$FAKE_BINPATHS_EXIT" ] && exit 1; printf '/tools/go/bin\n\n/tools/node/bin\n' ;;
esac
`
}

// notFleet makes this no fleet machine for the test, and after it.
func notFleet(t *testing.T, fleet bool) {
	fleetMachine = func() bool { return fleet }
	t.Cleanup(func() { fleetMachine = func() bool { return false } })
}

func TestInstallTools(t *testing.T) {
	dir, bin := t.TempDir(), t.TempDir()
	log := filepath.Join(bin, "log")
	writeExec(t, filepath.Join(bin, "mise"), fakeMise(log))
	env := []string{"PATH=" + bin + ":/usr/bin:/bin", "PORT=8110"}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	notFleet(t, false)

	// No config: mise is not run.
	var out bytes.Buffer
	if paths, err := installTools(dir, env, &out); err != nil || paths != nil || out.Len() != 0 {
		t.Fatalf("no config: %v, %v, %q", paths, err, out.String())
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("no config: mise ran")
	}

	// A config: mise install runs in the worktree, with its env, and the
	// tools' folders come back for PATH.
	if err := os.WriteFile(filepath.Join(dir, ".tool-versions"), []byte("go 1.27.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	paths, err := installTools(dir, env, &out)
	if err != nil || !slices.Equal(paths, []string{"/tools/go/bin", "/tools/node/bin"}) {
		t.Fatalf("with config: %v, %v", paths, err)
	}
	got, _ := os.ReadFile(log)
	real, _ := filepath.EvalSymlinks(dir)
	if !strings.HasPrefix(string(got), "install --yes in "+real+" PORT=8110\n") && !strings.HasPrefix(string(got), "install --yes in "+dir+" PORT=8110\n") {
		t.Fatalf("mise ran as %q", got)
	}

	// mise install fails: the start fails, and says which file and how to
	// skip it.
	if _, err := installTools(dir, append(env, "FAKE_INSTALL_EXIT=1"), &out); err == nil || !strings.Contains(err.Error(), ".tool-versions") || !strings.Contains(err.Error(), "mise = false") {
		t.Fatalf("mise install fails: %v", err)
	}

	// bin-paths fails: the tools are there, so the start goes on.
	out.Reset()
	if paths, err := installTools(dir, append(env, "FAKE_BINPATHS_EXIT=1"), &out); err != nil || paths != nil || !strings.Contains(out.String(), "bin-paths") {
		t.Fatalf("bin-paths fails: %v, %v, %q", paths, err, out.String())
	}

	// No mise, not a fleet machine: a warning, and the start goes on.
	t.Setenv("PATH", "/usr/bin:/bin")
	out.Reset()
	if paths, err := installTools(dir, env, &out); err != nil || paths != nil || !strings.Contains(out.String(), "mise is not installed") {
		t.Fatalf("no mise: %v, %v, %q", paths, err, out.String())
	}
}

// The installer a fake curl saves (its 7th argument) puts a fake mise in
// ~/.local/bin, or none with FAKE_NO_MISE. FAKE_CURL_FAIL makes the
// download fail. Each call is logged in ~/curl-calls.
func fakeCurl(miseScript string) string {
	return `#!/bin/sh
echo "$@" >> "$HOME/curl-calls"
[ -n "$FAKE_CURL_FAIL" ] && { echo "curl: (6) Could not resolve host" >&2; exit 6; }
cat > "$7" <<'INSTALLER'
[ -n "$FAKE_NO_MISE" ] && exit 0
mkdir -p "$HOME/.local/bin"
cat > "$HOME/.local/bin/mise" <<'MISE'
` + miseScript + `MISE
chmod +x "$HOME/.local/bin/mise"
INSTALLER
`
}

func TestInstallToolsInstallsMiseOnFleetMachine(t *testing.T) {
	dir, home, bin := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SHELL", "/bin/bash")
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	notFleet(t, true)
	if err := os.WriteFile(filepath.Join(dir, "mise.toml"), []byte("[tools]\ngo = \"1.27\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(home, "mise-log")
	writeExec(t, filepath.Join(bin, "curl"), fakeCurl(fakeMise(log)))
	env := []string{"PATH=/usr/bin:/bin", "HOME=" + home}

	t.Setenv("FAKE_CURL_FAIL", "1")
	if _, err := installTools(dir, env, io.Discard); err == nil || !strings.Contains(err.Error(), "mise.toml lists") || !strings.Contains(err.Error(), "Could not resolve host") {
		t.Fatalf("install fails: %v", err)
	}
	t.Setenv("FAKE_CURL_FAIL", "")
	paths, err := installTools(dir, env, io.Discard)
	if err != nil || len(paths) != 2 {
		t.Fatalf("after install: %v, %v", paths, err)
	}
	if got, _ := os.ReadFile(log); !strings.HasPrefix(string(got), "install --yes") {
		t.Fatalf("mise from ~/.local/bin did not run: %q", got)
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
	writeExec(t, filepath.Join(bin, "curl"), fakeCurl("#!/bin/sh\n"))
	rc := filepath.Join(home, ".bashrc")

	// The download fails: an error, and no PATH line.
	t.Setenv("FAKE_CURL_FAIL", "1")
	if err := ensureMise(io.Discard); err == nil || !strings.Contains(err.Error(), "Could not resolve host") {
		t.Fatalf("download fails: %v", err)
	}
	t.Setenv("FAKE_CURL_FAIL", "")
	// The installer runs but makes no mise: an error.
	t.Setenv("FAKE_NO_MISE", "1")
	if err := ensureMise(io.Discard); err == nil || !strings.Contains(err.Error(), "is not there") {
		t.Fatalf("no mise made: %v", err)
	}
	t.Setenv("FAKE_NO_MISE", "")
	if data, _ := os.ReadFile(rc); strings.Contains(string(data), miseShimsRCLine) {
		t.Fatal("a failed install put the shims in PATH")
	}

	// It works, and again changes nothing.
	for range 2 {
		if err := ensureMise(io.Discard); err != nil {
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
	if !strings.Contains(string(data), "--max-time") || !strings.Contains(string(data), miseInstaller) {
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
	if err := ensureMise(io.Discard); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(calls); strings.Count(string(data), "\n") != 3 {
		t.Fatalf("downloaded with mise on PATH:\n%s", data)
	}
}

func TestToolsFirstInPath(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	env := map[string]string{"PORT": "8110"}
	if toolsFirstInPath(env, nil) || env["PATH"] != "" {
		t.Fatalf("no tools: %v", env)
	}
	if !toolsFirstInPath(env, []string{"/tools/go/bin", "/tools/node/bin"}) || env["PATH"] != "/tools/go/bin:/tools/node/bin:/usr/bin:/bin" {
		t.Fatalf("from this process: %q", env["PATH"])
	}
	// A PATH from the repo's [env] is kept, behind the tools.
	env = map[string]string{"PATH": "/repo/bin"}
	if !toolsFirstInPath(env, []string{"/tools/go/bin"}) || env["PATH"] != "/tools/go/bin:/repo/bin" {
		t.Fatalf("from [env]: %q", env["PATH"])
	}
}

func TestReusedToolPaths(t *testing.T) {
	dir, home, bin := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin")
	log := filepath.Join(home, "mise-log")
	if got := reusedToolPaths(dir, nil, io.Discard); got != nil {
		t.Fatalf("no config: %v", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "mise.toml"), []byte("[tools]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := reusedToolPaths(dir, nil, io.Discard); got != nil {
		t.Fatalf("no mise: %v", got)
	}
	// mise in ~/.local/bin, as a fleet machine has it: only bin-paths runs.
	writeExec(t, filepath.Join(home, ".local", "bin", "mise"), fakeMise(log))
	if got := reusedToolPaths(dir, nil, io.Discard); !slices.Equal(got, []string{"/tools/go/bin", "/tools/node/bin"}) {
		t.Fatalf("from ~/.local/bin: %v", got)
	}
	// And from PATH.
	writeExec(t, filepath.Join(bin, "mise"), fakeMise(log))
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	if got := reusedToolPaths(dir, nil, io.Discard); len(got) != 2 {
		t.Fatalf("from PATH: %v", got)
	}
	if data, _ := os.ReadFile(log); strings.Contains(string(data), "install") {
		t.Fatalf("a reused worktree ran mise install:\n%s", data)
	}
}

// A pool machine has no node, and a repo may list only pnpm for mise (your
// Mac has node from elsewhere): Hagos installs node there first.
func TestInstallToolsNodeOnFleetMachine(t *testing.T) {
	bin, nodeBin, home := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	log := filepath.Join(bin, "log")
	writeExec(t, filepath.Join(bin, "mise"), fakeMise(log))
	writeExec(t, filepath.Join(nodeBin, "node"), "#!/bin/sh\n")
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	noNode := []string{"PATH=" + bin + ":/usr/bin:/bin"}
	withNode := []string{"PATH=" + nodeBin + ":" + bin + ":/usr/bin:/bin"}
	calls := func() string {
		data, _ := os.ReadFile(log)
		os.Remove(log)
		var cmds []string
		for line := range strings.Lines(string(data)) {
			cmds = append(cmds, strings.SplitN(line, " in ", 2)[0])
		}
		return strings.Join(cmds, "; ")
	}
	repo := func(files ...string) string {
		dir := t.TempDir()
		for _, f := range files {
			if err := os.WriteFile(filepath.Join(dir, f), []byte("{}\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	var out bytes.Buffer

	for _, tc := range []struct {
		name  string
		fleet bool
		files []string
		env   []string
		want  string
	}{
		{"pnpm only, no node", true, []string{"package.json", "mise.toml"}, noNode, "install --yes; which node; use --global --yes node@lts; bin-paths"},
		{"no mise config, no node", true, []string{"package.json"}, noNode, "which node; use --global --yes node@lts; bin-paths"},
		{"node there", true, []string{"package.json", "mise.toml"}, withNode, "install --yes; bin-paths"},
		{"no package.json", true, []string{"mise.toml"}, noNode, "install --yes; bin-paths"},
		{"not a fleet machine", false, []string{"package.json", "mise.toml"}, noNode, "install --yes; bin-paths"},
		{"nothing to do", true, []string{"package.json"}, withNode, ""},
		// mise has node here (the repo lists it, or an earlier start
		// installed it): not again, but its folder still goes in PATH
		// (the watch's PATH has no shims).
		{"node from mise already", true, []string{"package.json", "mise.toml"}, append(slices.Clone(noNode), "FAKE_WHICH_EXIT=0"), "install --yes; which node; bin-paths"},
		{"node from mise already, no mise config", true, []string{"package.json"}, append(slices.Clone(noNode), "FAKE_WHICH_EXIT=0"), "which node; bin-paths"},
		// Another repo's node made a shim, but mise has no node in use
		// here: it is installed.
		{"node shim of another repo", true, []string{"package.json"}, noNode, "which node; use --global --yes node@lts; bin-paths"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notFleet(t, tc.fleet)
			if tc.name == "node shim of another repo" {
				shim := filepath.Join(home, ".local", "share", "mise", "shims", "node")
				writeExec(t, shim, "#!/bin/sh\n")
				defer os.Remove(shim)
			}
			if _, err := installTools(repo(tc.files...), tc.env, &out); err != nil {
				t.Fatal(err)
			}
			if got := calls(); got != tc.want {
				t.Errorf("mise ran %q, want %q", got, tc.want)
			}
		})
	}

	// node does not install: the start fails, and says so.
	notFleet(t, true)
	_, err := installTools(repo("package.json"), append(noNode, "FAKE_USE_EXIT=1"), &out)
	if err == nil || !strings.Contains(err.Error(), "could not install node") {
		t.Errorf("use fails: %v", err)
	}
	if got := calls(); got != "which node; use --global --yes node@lts" {
		t.Errorf("after a failed node install mise ran %q", got)
	}
}

// A resumed worktree of a Node repo on a fleet machine gets node's folder
// too, also when the repo has no mise config.
func TestReusedToolPathsNode(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin")
	writeExec(t, filepath.Join(home, ".local", "bin", "mise"), fakeMise(filepath.Join(home, "log")))
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	notFleet(t, false)
	if got := reusedToolPaths(dir, nil, io.Discard); got != nil {
		t.Fatalf("not a fleet machine: %v", got)
	}
	notFleet(t, true)
	if got := reusedToolPaths(dir, nil, io.Discard); len(got) != 2 {
		t.Fatalf("fleet machine, package.json only: %v", got)
	}
}
