package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeTools puts fake agentctl, whiteboard, claude and git on the PATH.
// Each writes what it was asked to calls.log. agentctl info answers info;
// whiteboard lists no reviews until agentctl prompt ran, then one.
func fakeTools(t *testing.T, info string) (dir, wt string) {
	t.Helper()
	dir = t.TempDir()
	wt = filepath.Join(dir, "eng-1")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	info = strings.ReplaceAll(info, "WT", wt)
	os.WriteFile(filepath.Join(dir, "info.json"), []byte(info), 0o644)
	scripts := map[string]string{
		"agentctl": `echo "agentctl $*" >> "$D/calls.log"
case "$1" in
info) cat "$D/info.json" ;;
prompt) printf '%s' "$5" > "$D/prompt.txt"; touch "$D/prompted"; echo "Review: Checkout" ;;
esac`,
		"whiteboard": `echo "whiteboard $*" >> "$D/calls.log"
case "$1" in
version) echo "1.2.3" ;;
info) if [ -f "$D/prompted" ]; then echo '{"event":"info","reviews":[{"reviewId":"old","title":"Old"},{"reviewId":"r1","title":"Checkout"}]}'; else echo '{"event":"info","reviews":[{"reviewId":"old","title":"Old"}]}'; fi ;;
esac`,
		"claude": `echo "whiteboard@dev-fast  enabled"`,
		"agy":    `echo "whiteboard  enabled"`,
		"git":    `echo abc1234`,
	}
	for name, body := range scripts {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\nD="+dir+"\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AGENTCTL", filepath.Join(dir, "agentctl"))
	return dir, wt
}

const infoJSON = `{"name":"eng-1","machine":"mac","path":"WT","branch":"you/eng-1","base":"abc1234def",
"issue":{"kind":"linear","id":"ENG-1"},"agent":{"kind":"claude","status":"idle"},
"vars":{"branch":"you/eng-1","repo":"myapp"},"prompts":{}}`

func calls(dir string) string {
	data, _ := os.ReadFile(filepath.Join(dir, "calls.log"))
	return string(data)
}

// board asks the author with agentctl prompt --wait, then opens the new review.
func TestBoard(t *testing.T) {
	dir, wt := fakeTools(t, infoJSON)
	if err := board("eng-1"); err != nil {
		t.Fatal(err)
	}
	log := calls(dir)
	for _, want := range []string{"agentctl info -o json eng-1", "agentctl prompt --wait -- " + wt + " Explain", "whiteboard app launch --json", "whiteboard app pick --session r1 --focus"} {
		if !strings.Contains(log, want) {
			t.Errorf("no %q in:\n%s", want, log)
		}
	}
	prompt, _ := os.ReadFile(filepath.Join(dir, "prompt.txt"))
	for _, want := range []string{"branch you/eng-1 in Whiteboard", "changes since abc1234:", "solves issue ENG-1."} {
		if !strings.Contains(string(prompt), want) {
			t.Errorf("prompt lacks %q:\n%s", want, prompt)
		}
	}
}

// [prompts] board from the config wins, with its placeholders.
func TestBoardOwnPrompt(t *testing.T) {
	dir, _ := fakeTools(t, strings.Replace(infoJSON, `"prompts":{}`, `"prompts":{"board":"- Draw {repo} on {branch} since {base}."}`, 1))
	if err := board(""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(calls(dir), "agentctl info -o json\n") {
		t.Errorf("with no name, info gets none:\n%s", calls(dir))
	}
	if prompt, _ := os.ReadFile(filepath.Join(dir, "prompt.txt")); string(prompt) != "- Draw myapp on you/eng-1 since abc1234." {
		t.Errorf("prompt = %q", prompt)
	}
}

// A busy agent, or none, is refused before Whiteboard starts.
func TestBoardRefuses(t *testing.T) {
	for _, c := range []struct{ agent, want string }{
		{`{"kind":"claude","status":"working"}`, "the agent in eng-1 is still working"},
		{`{"kind":"claude","status":"blocked"}`, "the agent in eng-1 is waiting for your input"},
		{`null`, "no agent runs in eng-1"},
	} {
		dir, _ := fakeTools(t, strings.Replace(infoJSON, `{"kind":"claude","status":"idle"}`, c.agent, 1))
		err := board("eng-1")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("err = %v, want %q", err, c.want)
		}
		if log := calls(dir); strings.Contains(log, "whiteboard app") || strings.Contains(log, "agentctl prompt") {
			t.Errorf("started anyway:\n%s", log)
		}
	}
	// On another machine: the path is not here.
	fakeTools(t, strings.Replace(infoJSON, `"path":"WT"`, `"path":"/nowhere/eng-1"`, 1))
	if err := board("eng-1@vm-1"); err == nil || !strings.Contains(err.Error(), "this Mac only") {
		t.Errorf("err = %v", err)
	}
}

func TestDescribeAndDoctor(t *testing.T) {
	fakeTools(t, infoJSON)
	var buf bytes.Buffer
	if err := doctor(&buf); err != nil {
		t.Fatal(err)
	}
	var lines []doctorLine
	for l := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
		var d doctorLine
		if err := json.Unmarshal([]byte(l), &d); err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		lines = append(lines, d)
	}
	if runtime.GOOS != "darwin" {
		if len(lines) != 1 || !lines[0].OK {
			t.Errorf("off the Mac: %+v", lines)
		}
		return
	}
	if len(lines) != 2 || !lines[0].OK || lines[0].Text != "whiteboard 1.2.3" || !lines[1].OK {
		t.Errorf("doctor = %+v", lines)
	}
	os.WriteFile(filepath.Join(filepath.Dir(os.Getenv("AGENTCTL")), "claude"), []byte("#!/bin/sh\necho other@x\n"), 0o755)
	buf.Reset()
	doctor(&buf)
	if !strings.Contains(buf.String(), `"fix":"whiteboard connect claude"`) {
		t.Errorf("no fix for claude without the plugin: %s", buf.String())
	}
	if !hasWhiteboardPlugin("agy") {
		t.Error("expected agy whiteboard plugin to be detected")
	}
	os.WriteFile(filepath.Join(filepath.Dir(os.Getenv("AGENTCTL")), "agy"), []byte("#!/bin/sh\necho No plugins installed.\n"), 0o755)
	if hasWhiteboardPlugin("agy") {
		t.Error("expected missing agy whiteboard plugin to be reported")
	}
}
