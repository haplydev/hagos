package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/phone"
)

// fakeServe puts a tailscale on PATH for the Mac mac.tail1.ts.net, whose
// serve status has the given Web entries, and that writes what it is asked
// (but status) to a log.
func fakeServe(t *testing.T, web string) (log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "log")
	status := `{"BackendState":"Running","CertDomains":["mac.tail1.ts.net"],"Self":{"DNSName":"mac.tail1.ts.net."}}`
	serve := `{"TCP":{"8400":{"HTTPS":true}},"Web":{` + web + `}}`
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = status ]; then echo '" + status + "'; exit 0; fi\n" +
		"echo \"$*\" >> " + log + "\n" +
		"if [ \"$1 $2\" = \"serve status\" ]; then echo '" + serve + "'; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func webEntry(hostPort, target string) string {
	return `"` + hostPort + `":{"Handlers":{"/":{"Proxy":"` + target + `"}}}`
}

// An older Hagos put the phone app on the tailnet without the path key:
// the watch service sets it up again with the key, once.
func TestMovePhoneServe(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	log := fakeServe(t, webEntry("mac.tail1.ts.net:8400", "http://127.0.0.1:8399"))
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

	for name, web := range map[string]string{
		// Set up with the key already. The other port that goes to 8399
		// is not the phone app's.
		"moved": webEntry("mac.tail1.ts.net:8400", phoneTarget(key)) + "," + webEntry("mac.tail1.ts.net:8443", "http://127.0.0.1:8399"),
		// hagos phone off took it off this name; tailscale serve still has
		// it under the Mac's old name. That must not turn it on again.
		"off": webEntry("old-name.tail1.ts.net:8400", "http://127.0.0.1:8399"),
	} {
		log := fakeServe(t, web)
		movePhoneServe()
		if got, _ := os.ReadFile(log); strings.TrimSpace(string(got)) != "serve status --json" {
			t.Errorf("%s: tailscale was asked %q; want only the status", name, got)
		}
	}
}
