package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runFlyDestroy runs examples/pools/fly.sh destroy with a fake fly that
// lists list (or fails with listErr) and answers destroy with destroyOut
// (failing when destroyFails). It gives the script's exit error, its
// output, and the IDs it asked fly to destroy.
func runFlyDestroy(t *testing.T, list, listErr, destroyOut string, destroyFails bool, env ...string) (error, string, []string) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}
	dir := t.TempDir()
	write := func(name, s string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("list.json", list)
	write("list.err", listErr)
	write("destroy.out", destroyOut)
	destroyExit := "0"
	if destroyFails {
		destroyExit = "1"
	}
	fly := `#!/bin/sh
d=$(dirname "$0")
case "$1 $2" in
"machine list")
	if [ -s "$d/list.err" ]; then cat "$d/list.err" >&2; exit 1; fi
	echo "a warning" >&2
	cat "$d/list.json" ;;
"machine destroy")
	for a; do last=$a; done
	echo "$last" >>"$d/destroyed"
	cat "$d/destroy.out"
	exit ` + destroyExit + ` ;;
*) echo "unexpected: $*" >&2; exit 9 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "fly"), []byte(fly), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "../../examples/pools/fly.sh", "destroy")
	cmd.Env = append([]string{
		"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"FLY_APP=pool-app", "HAGOS_NAME=fly-abc123", "HAGOS_POOL=fly",
	}, env...)
	out, err := cmd.CombinedOutput()
	data, _ := os.ReadFile(filepath.Join(dir, "destroyed"))
	return err, string(out), strings.Fields(string(data))
}

func TestFlyPoolDestroy(t *testing.T) {
	ours := `{"id":"m1","name":"fly-abc123","config":{"metadata":{"hagos-pool":"fly","hagos-owner":"alice"}}}`
	other := `{"id":"m2","name":"web","config":{"metadata":{}}}`
	notPools := `{"id":"m3","name":"fly-abc123","config":{"metadata":{"fly_platform_version":"v2"}}}`
	otherPool := `{"id":"m4","name":"fly-abc123","config":{"metadata":{"hagos-pool":"fly2"}}}`
	noConfig := `{"id":"m5","name":"fly-abc123"}`
	// Only an owner, and that owner is named like the pool.
	ownerOnly := `{"id":"m6","name":"fly-abc123","config":{"metadata":{"hagos-owner":"fly"}}}`
	newline := `{"id":"m7","name":"fly-abc123","config":{"metadata":{"hagos-pool":"x\nok m1"}}}`

	for _, tc := range []struct {
		name, list, listErr, destroyOut string
		destroyFails                    bool
		env                             []string
		ok                              bool
		destroyed                       []string
		says                            string
	}{
		{name: "ours", list: "[" + ours + "," + other + "]", ok: true, destroyed: []string{"m1"}},
		{name: "not there", list: "[" + other + "]", ok: true},
		{name: "empty app", list: "[]", ok: true},
		{name: "no pool metadata", list: "[" + notPools + "]", says: "not a machine of pool fly"},
		{name: "another pool", list: "[" + otherPool + "]", says: `hagos-pool="fly2"`},
		{name: "no config", list: "[" + noConfig + "]", says: "not a machine of pool fly"},
		{name: "owner but no pool", list: "[" + ownerOnly + "]", says: `hagos-pool="")`},
		{name: "newline in metadata", list: "[" + newline + "]", says: `hagos-pool="x\nok m1"`},
		// One of two machines of that name is not the pool's: none goes.
		{name: "two, one not ours", list: "[" + ours + "," + notPools + "]", says: "not a machine of pool fly"},
		{name: "owner matches", list: "[" + ours + "]", env: []string{"HAGOS_OWNER=alice"}, ok: true, destroyed: []string{"m1"}},
		{name: "owner differs", list: "[" + ours + "]", env: []string{"HAGOS_OWNER=bob"}, says: "not yours"},
		{name: "fly does not answer", listErr: "Error: unauthorized", says: "unauthorized"},
		{name: "deleted in the meantime", list: "[" + ours + "]", destroyOut: "Error: machine m1 not found", destroyFails: true, ok: true, destroyed: []string{"m1"}},
		{name: "destroy fails", list: "[" + ours + "]", destroyOut: "Error: timeout", destroyFails: true, destroyed: []string{"m1"}, says: "timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err, out, destroyed := runFlyDestroy(t, tc.list, tc.listErr, tc.destroyOut, tc.destroyFails, tc.env...)
			if (err == nil) != tc.ok {
				t.Errorf("err = %v, want ok %v; output:\n%s", err, tc.ok, out)
			}
			if strings.Join(destroyed, " ") != strings.Join(tc.destroyed, " ") {
				t.Errorf("destroyed %q, want %q; output:\n%s", destroyed, tc.destroyed, out)
			}
			if tc.says != "" && !strings.Contains(out, tc.says) {
				t.Errorf("output %q does not say %q", out, tc.says)
			}
		})
	}
}

func TestFlyPoolNeedsApp(t *testing.T) {
	cmd := exec.Command("sh", "../../examples/pools/fly.sh", "destroy")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HAGOS_NAME=fly-abc123"}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "FLY_APP") {
		t.Errorf("no FLY_APP: err %v, output %q", err, out)
	}
}

// fakeModal is a modal package for modal-pool.py: Sandbox.list gives the
// Sandboxes in FAKE_SANDBOXES (JSON: id and tags), filtered by tags as Modal
// does unless FAKE_NO_FILTER is set, and terminate writes the ID to
// FAKE_LOG. FAKE_NO_APP makes the app unknown, FAKE_AUTH a login error.
const fakeModal = `import json, os

class exception:
    class NotFoundError(Exception): pass
    class AuthError(Exception): pass

class _App:
    app_id = "ap-1"

class App:
    @staticmethod
    def lookup(name, create_if_missing=False):
        if os.environ.get("FAKE_AUTH"):
            raise exception.AuthError("Token missing")
        if os.environ.get("FAKE_NO_APP"):
            raise exception.NotFoundError(name)
        assert name == os.environ.get("MODAL_APP", "hagos-pool"), name
        return _App()

class _Sandbox:
    def __init__(self, d):
        self.object_id, self._tags = d["id"], d["tags"]
    def get_tags(self):
        return dict(self._tags)
    def terminate(self):
        with open(os.environ["FAKE_LOG"], "a") as f:
            f.write(self.object_id + "\n")

class Sandbox:
    @staticmethod
    def list(app_id=None, tags=None):
        for d in json.loads(os.environ.get("FAKE_SANDBOXES", "[]")):
            if os.environ.get("FAKE_NO_FILTER") or all(d["tags"].get(k) == v for k, v in (tags or {}).items()):
                yield _Sandbox(d)
`

func TestModalPoolDestroy(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	ours := `{"id":"sb-1","tags":{"hagos-pool":"modal","hagos-name":"modal-abc123","hagos-owner":"alice"}}`
	otherName := `{"id":"sb-2","tags":{"hagos-pool":"modal","hagos-name":"modal-zzz999"}}`
	otherPool := `{"id":"sb-3","tags":{"hagos-pool":"modal2","hagos-name":"modal-abc123"}}`
	untagged := `{"id":"sb-4","tags":{}}`

	for _, tc := range []struct {
		name       string
		sandboxes  string
		env        []string
		ok         bool
		terminated string
		says       string
	}{
		{name: "ours", sandboxes: "[" + ours + "," + otherName + "," + otherPool + "," + untagged + "]", ok: true, terminated: "sb-1"},
		{name: "not there", sandboxes: "[" + otherName + "]", ok: true},
		{name: "no app", env: []string{"FAKE_NO_APP=1"}, ok: true},
		// Modal's filter fails to filter: our own check still holds.
		{name: "unfiltered list", sandboxes: "[" + ours + "," + otherPool + "]", env: []string{"FAKE_NO_FILTER=1"}, says: "not modal-abc123 of pool modal"},
		{name: "owner matches", sandboxes: "[" + ours + "]", env: []string{"HAGOS_OWNER=alice"}, ok: true, terminated: "sb-1"},
		{name: "owner differs", sandboxes: "[" + ours + "]", env: []string{"HAGOS_OWNER=bob"}, says: "not yours"},
		{name: "bad owner", env: []string{"HAGOS_OWNER=a b"}, says: "HAGOS_OWNER must be"},
		{name: "no login", env: []string{"FAKE_AUTH=1"}, says: "modal setup"},
		{name: "no name", env: []string{"HAGOS_NAME="}, says: "HAGOS_NAME is not set"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "modal"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "modal", "__init__.py"), []byte(fakeModal), 0o644); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(dir, "log")
			// python3 itself, not uv: no download, and the fake modal is found.
			cmd := exec.Command(python, "../../examples/pools/modal-pool.py", "destroy")
			cmd.Env = append([]string{
				"PATH=" + os.Getenv("PATH"), "PYTHONPATH=" + dir, "FAKE_LOG=" + log,
				"FAKE_SANDBOXES=" + tc.sandboxes, "HAGOS_NAME=modal-abc123", "HAGOS_POOL=modal",
			}, tc.env...)
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.ok {
				t.Errorf("err = %v, want ok %v; output:\n%s", err, tc.ok, out)
			}
			data, _ := os.ReadFile(log)
			if got := strings.Join(strings.Fields(string(data)), " "); got != tc.terminated {
				t.Errorf("terminated %q, want %q; output:\n%s", got, tc.terminated, out)
			}
			if tc.says != "" && !strings.Contains(string(out), tc.says) {
				t.Errorf("output %q does not say %q", out, tc.says)
			}
		})
	}
}
