package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/transcripts"
)

func TestTranscriptsCmd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	log := filepath.Join(home, ".claude", "projects", "-w", "s.jsonl")
	writeLines(t, log, `{"type":"user"}`)
	member := filepath.Join(transcripts.MachineDir("vm-1"), "codex", "sessions", "r.jsonl")
	os.MkdirAll(filepath.Dir(member), 0o700)
	os.WriteFile(member, []byte("{}\n{}\n"), 0o600)

	a := &app{}
	out := captureStdout(t, func() {
		if err := a.transcriptsCmd([]string{"sync"}); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(out, "Copied 1 new or longer log") {
		t.Errorf("sync:\n%s", out)
	}
	if cp, ok := transcripts.Path(log); !ok || !fileExists(cp) {
		t.Errorf("no copy of %s at %s", log, cp)
	}

	out = captureStdout(t, func() {
		if err := a.transcriptsCmd(nil); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(out, "this machine  claude") || !strings.Contains(out, "vm-1          codex") {
		t.Errorf("list:\n%s", out)
	}

	a.o.output = "json"
	out = captureStdout(t, func() {
		if err := a.transcriptsCmd([]string{"list"}); err != nil {
			t.Error(err)
		}
	})
	var got struct {
		Transcripts []transcriptsGroup `json:"transcripts"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	if len(got.Transcripts) != 2 || got.Transcripts[0].Machine != "" || got.Transcripts[1].Machine != "vm-1" ||
		len(got.Transcripts[1].Tools) != 1 || got.Transcripts[1].Tools[0].Files != 1 {
		t.Errorf("json: %+v", got)
	}

	a.o.output = ""
	out = captureStdout(t, func() {
		if err := a.transcriptsCmd([]string{"path"}); err != nil {
			t.Error(err)
		}
	})
	if strings.TrimSpace(out) != transcripts.Dir() {
		t.Errorf("path: %q", out)
	}
	for _, args := range [][]string{{"nope"}, {"list", "extra"}} {
		if err := a.transcriptsCmd(args); err == nil {
			t.Errorf("%v: no error", args)
		}
	}
}

func TestFormatBytes(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 999: "999 B", 1000: "1.0 kB", 2_100_000_000: "2.1 GB", 5_000_000_000_000_000: "5.0 PB"} {
		if got := formatBytes(n); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
