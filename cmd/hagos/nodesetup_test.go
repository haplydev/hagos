package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

// In a container there is no systemd: node setup (machine sync) must not
// try to install the watch service, which waits and then fails there.
func TestNodeSetupWithoutServiceManager(t *testing.T) {
	old := noServiceManager
	noServiceManager = func() bool { return true }
	t.Cleanup(func() { noServiceManager = old })

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.WriteString("{}")
	w.Close()
	oldIn, oldOut := os.Stdin, os.Stdout
	outR, outW, _ := os.Pipe()
	os.Stdin, os.Stdout = r, outW
	err = (&app{}).nodeSetup()
	os.Stdin, os.Stdout = oldIn, oldOut
	outW.Close()
	out, _ := io.ReadAll(outR)
	if err != nil {
		t.Fatalf("node setup: %v (output %q)", err, out)
	}
	if !strings.Contains(string(out), "no systemd here") {
		t.Errorf("output %q does not say why the watch service is left alone", out)
	}
}
