package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/usage"
)

// agyLogReply reads what Antigravity answered after the last USER_INPUT with
// sent in it, or with sent "" after the last USER_INPUT.
func agyLogReply(path, sent string) (turn logTurn, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return turn, false
	}
	defer f.Close()
	mark := promptMark(sent)
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"USER_INPUT"`)) || bytes.Contains(line, []byte(`"PLANNER_RESPONSE"`)) {
			var s usage.AgyStep
			if json.Unmarshal(line, &s) == nil {
				switch {
				case s.Type == "USER_INPUT":
					if turn.first == "" {
						turn.first = s.Content
					}
					if mark == "" || strings.Contains(s.Content, mark) {
						ok, turn.reply, turn.at = true, "", time.Time{}
					}
				case s.Type == "PLANNER_RESPONSE" && ok && strings.TrimSpace(s.Content) != "":
					turn.reply = strings.TrimSpace(s.Content)
					turn.at, _ = time.Parse(time.RFC3339, s.CreatedAt)
				}
			}
		}
		if err != nil {
			break
		}
	}
	return turn, ok
}

// agyRequest is a prompt in Antigravity's log: what you wrote is in the tag,
// and its own notes (the time, changed settings) come after it.
var agyRequest = regexp.MustCompile(`(?s)^\s*<USER_REQUEST>(.*)</USER_REQUEST>`)

// agyPromptText is what you wrote, without what Antigravity adds.
func agyPromptText(content string) string {
	if m := agyRequest.FindStringSubmatch(content); m != nil {
		content = m[1]
	}
	return strings.TrimSpace(content)
}

// agyReadLogFrom is readLogFrom for an Antigravity transcript: its prompts
// (USER_INPUT) and answers (PLANNER_RESPONSE), each step with its index as
// id.
func agyReadLogFrom(path string, from int64, f func(logMessage)) int64 {
	file, err := os.Open(path)
	if err != nil {
		return from
	}
	defer file.Close()
	if _, err := file.Seek(from, io.SeekStart); err != nil {
		return from
	}

	end := from
	r := bufio.NewReaderSize(file, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		whole := err == nil
		if bytes.Contains(line, []byte(`"USER_INPUT"`)) || bytes.Contains(line, []byte(`"PLANNER_RESPONSE"`)) {
			var s usage.AgyStep
			if json.Unmarshal(line, &s) == nil {
				whole = true
				at, _ := time.Parse(time.RFC3339, s.CreatedAt)
				id := "step-" + strconv.Itoa(s.StepIndex)
				switch text := strings.TrimSpace(s.Content); {
				case text == "":
				case s.Type == "USER_INPUT":
					f(logMessage{role: "user", id: id, text: agyPromptText(text), at: at})
				case s.Type == "PLANNER_RESPONSE":
					f(logMessage{role: "assistant", id: id, text: text, at: at, full: true})
				}
			}
		}
		if whole {
			end += int64(len(line))
		}
		if err != nil {
			break
		}
	}
	return end
}

// helperHarness picks the CLI Hagos uses for read-only repo helper tasks
// (config init, drafting loop templates): the configured harness when it is
// Claude Code or Antigravity and installed, else whichever of the two is on
// PATH. The digest plugin stays on Claude only, since agy has no flag that
// turns all tools off for untrusted commit/PR text.
func helperHarness(cfg config.Config) string {
	order := []string{"claude", "agy"}
	if cfg.Kind() == "agy" {
		order = []string{"agy", "claude"}
	}
	for _, kind := range order {
		if _, err := exec.LookPath(kind); err == nil {
			return kind
		}
	}
	return ""
}

func helperDisplayName(kind string) string {
	if kind == "agy" {
		return "Antigravity"
	}
	return "Claude"
}

// askHelper runs a read-only prompt with either Claude Code or Antigravity.
func askHelper(ctx context.Context, kind, dir, prompt string, dots io.Writer) (string, error) {
	if kind == "agy" {
		return askAgy(ctx, dir, prompt, dots)
	}
	return askClaude(ctx, dir, prompt, dots)
}

// agyReadOnlySettings blocks shell commands, file writes, web/browser actions,
// downloads, MCP tools and unsandboxed execution for this session only (never
// saved), leaving agy's built-in file and search readers so it can study a repo
// without changing anything, exfiltrating data, or running commands.
const agyReadOnlySettings = `{"permissions":{"deny":["command(*)","write_file(*)","read_url(*)","execute_url(*)","download_url(*)","mcp(*)","unsandboxed(*)"]}}`

// askAgy runs Antigravity read-only in dir (`agy -p`) and returns its answer.
// It writes a dot to dots every 15 seconds, so you see it is still busy.
func askAgy(ctx context.Context, dir, prompt string, dots io.Writer) (string, error) {
	cmd := exec.CommandContext(ctx, "agy", "-p", prompt,
		"--output-format", "json",
		"--disable-slash-commands",
		"--settings", agyReadOnlySettings)
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-time.After(15 * time.Second):
				fmt.Fprint(dots, ".")
			}
		}
	}()
	out, err := cmd.Output()
	close(done)
	fmt.Fprintln(dots)
	if ctx.Err() == context.DeadlineExceeded {
		return "", errors.New("agy did not answer in time")
	}
	return agyResult(dir, out, err)
}

// agyResult reads the JSON answer from `agy -p --output-format json`. On
// error agy may print a plain line before the JSON object, so the last JSON
// line counts too.
func agyResult(dir string, out []byte, runErr error) (string, error) {
	var res struct {
		Status   string `json:"status"`
		Response string `json:"response"`
		Error    string `json:"error"`
	}
	parsed := json.Unmarshal(bytes.TrimSpace(out), &res) == nil
	if !parsed {
		for _, line := range slices.Backward(bytes.Split(out, []byte("\n"))) {
			line = bytes.TrimSpace(line)
			if bytes.HasPrefix(line, []byte("{")) && json.Unmarshal(line, &res) == nil {
				parsed = true
				break
			}
		}
	}
	if !parsed {
		if runErr == nil {
			return "", errors.New("agy: could not read its answer")
		}
		msg := fmt.Sprintf("agy failed (%v)", runErr)
		if s := strings.TrimSpace(string(out)); s != "" {
			msg += ":\n\n" + config.Indent(s)
		}
		return "", errors.New(msg)
	}
	if runErr == nil && res.Status == "SUCCESS" {
		return res.Response, nil
	}
	var b strings.Builder
	b.WriteString("agy failed")
	if runErr != nil {
		fmt.Fprintf(&b, " (%v)", runErr)
	}
	b.WriteString(":\n\n")
	if s := strings.TrimSpace(config.FirstNonEmpty(res.Error, res.Response)); s != "" {
		b.WriteString(config.Indent(s))
		b.WriteString("\n")
	} else {
		b.WriteString("  (no message)\n")
	}
	fmt.Fprintf(&b, "\nTo check that Antigravity works here, run: cd %s && agy -p hi", config.Tilde(dir))
	return "", errors.New(b.String())
}
