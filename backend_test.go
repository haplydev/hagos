package main

import (
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/mux"
)

// Hagos asks for the program of the backend it uses, not always herdr:
// with Rex, herdr need not be installed.
func TestRunNeedsTheBackendInUse(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("PATH", gitOnlyPath(t)) // neither herdr nor rex
	t.Chdir(home)

	t.Setenv(mux.BackendEnv, "herdr")
	if err := run([]string{"list"}); err == nil || !strings.Contains(err.Error(), "herdr is not installed") {
		t.Errorf("herdr: %v", err)
	}
	t.Setenv(mux.BackendEnv, "rex")
	err := run([]string{"list"})
	if err == nil || !strings.Contains(err.Error(), "rex is not installed") || strings.Contains(err.Error(), "herdr") {
		t.Errorf("rex: %v", err)
	}
	t.Setenv(mux.BackendEnv, "plain")
	if err := run([]string{"list"}); err != nil {
		t.Errorf("plain needs no external multiplexer: %v", err)
	}
}

// Only herdr is run in a terminal; inside it there is nothing to say.
func TestAttachHint(t *testing.T) {
	t.Setenv("HERDR_ENV", "")
	if got := attachHint(mux.Herdr{}); !strings.Contains(got, "herdr") {
		t.Errorf("outside herdr: %q", got)
	}
	t.Setenv("HERDR_ENV", "1")
	if got := attachHint(mux.Herdr{}); got != "" {
		t.Errorf("inside herdr: %q", got)
	}
	if got := attachHint(mux.Rex{}); got != "" {
		t.Errorf("rex: %q", got)
	}
	if got := attachHint(mux.Plain{}); got != "" {
		t.Errorf("plain: %q", got)
	}
}

// doctor checks the backend in use: with Rex it does not fail on herdr.
func TestDoctorChecksTheBackendInUse(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", gitOnlyPath(t))
	d := &doctorReport{}
	out := captureStdout(t, func() { d.checkBackend(mux.Rex{}) })
	if d.fails != 1 || !strings.Contains(out, "rex is not installed") || strings.Contains(out, "herdr") {
		t.Errorf("rex missing: fails %d, %q", d.fails, out)
	}
	d = &doctorReport{}
	out = captureStdout(t, func() { d.checkBackend(mux.Herdr{}) })
	if d.fails != 1 || !strings.Contains(out, "herdr not found") {
		t.Errorf("herdr missing: fails %d, %q", d.fails, out)
	}
	d = &doctorReport{}
	out = captureStdout(t, func() { d.checkBackend(mux.Plain{}) })
	if d.fails != 0 || !strings.Contains(out, "plain answers") {
		t.Errorf("plain: fails %d, %q", d.fails, out)
	}
}
