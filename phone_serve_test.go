package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/phone"
)

// fakeServe puts a tailscale on PATH whose serve status sends the phone
// app's port to target, and that writes what it is asked to a log.
func fakeServe(t *testing.T, target string) (log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "log")
	status := `{"TCP":{"8400":{"HTTPS":true}},"Web":{"mac.tail1.ts.net:8400":{"Handlers":{"/":{"Proxy":"` + target + `"}}},"mac.tail1.ts.net:8443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8399"}}}}}`
	script := "#!/bin/sh\necho \"$*\" >> " + log + "\n" +
		"if [ \"$1 $2\" = \"serve status\" ]; then echo '" + status + "'; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// An older Hagos put the phone app on the tailnet without the path key:
// the watch service sets it up again with the key, once.
func TestMovePhoneServe(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	log := fakeServe(t, "http://127.0.0.1:8399")
	movePhoneServe()
	key, err := phone.ReadPathKey()
	if err != nil || key == "" {
		t.Fatalf("no key after the move: %q, %v", key, err)
	}
	got, _ := os.ReadFile(log)
	want := "serve status --json\nserve --bg --yes --https=8400 http://127.0.0.1:8399/" + key + "\n"
	if string(got) != want {
		t.Errorf("tailscale was asked\n%s\nwant\n%s", got, want)
	}

	// Set up with the key already: nothing to do. The other port that
	// goes to 8399 is not the phone app's.
	log = fakeServe(t, phoneTarget(key))
	movePhoneServe()
	if got, _ := os.ReadFile(log); strings.TrimSpace(string(got)) != "serve status --json" {
		t.Errorf("tailscale was asked %q; want only the status", got)
	}
}
