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
	cmd := exec.Command("sh", "examples/pools/fly.sh", "destroy")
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
	cmd := exec.Command("sh", "examples/pools/fly.sh", "destroy")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HAGOS_NAME=fly-abc123"}
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "FLY_APP") {
		t.Errorf("no FLY_APP: err %v, output %q", err, out)
	}
}
