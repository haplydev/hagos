// Command agentctl-whiteboard is the agentctl plugin for Whiteboard
// (https://github.com/devdotfast/whiteboard): the agent that wrote the code
// explains its change there, and the review opens. The author is the one
// to ask: it has the context and knows which decisions it made on its own.
//
// It works from outside agentctl, as docs/plugins-plan.md says, and does
// not import it: `agentctl info -o json` tells it about the worktree, and
// `agentctl prompt --wait` asks the agent.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

const usage = `agentctl-whiteboard: the agentctl plugin for Whiteboard (dev.fast)

  agentctl plugin whiteboard board [name]   the agent explains its change on
                                            Whiteboard, which then opens it
  agentctl-whiteboard doctor                check Whiteboard and the agent's plugin
  agentctl-whiteboard describe              what this plugin can do

Inside a worktree, [name] can be left out. Set [prompts] board in the
agentctl config to change what the agent is asked. For doctor, add an
empty [plugins.whiteboard] table to ~/.config/agentctl/config.toml.
`

var defaultBoardPrompt = `Explain your work on branch {branch} in Whiteboard, for the person who will review it. Use the Whiteboard tools (call session_get_instructions first).

Cover the changes since {base}: what changed and why, the important flows as diagrams (sequence or entity diagrams where they help), and the decisions you made on your own that the reviewer should check.{issue} Keep it short and link to the code. Do not change any code. When the Whiteboard review is ready, reply with its title.`

// errShown is an error the command we ran has already printed.
var errShown = errors.New("")

func main() {
	if err := run(os.Args[1:]); err != nil {
		if err != errShown {
			fmt.Fprintln(os.Stderr, "agentctl-whiteboard:", err)
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	switch args[0] {
	case "describe":
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"hooks": []string{"doctor"}})
	case "doctor":
		return doctor(os.Stdout)
	case "board":
		if len(args) > 2 {
			return errors.New("usage: agentctl plugin whiteboard board [name]")
		}
		return board(strings.Join(args[1:], ""))
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n\n%s", args[0], usage)
}

// agentctl is the agentctl that runs this plugin (it says so in AGENTCTL),
// else the one on the PATH.
func agentctl(args ...string) *exec.Cmd {
	return exec.Command(firstNonEmpty(os.Getenv("AGENTCTL"), "agentctl"), args...)
}

// worktree is what `agentctl info -o json` says. Only what board uses.
type worktree struct {
	Name    string `json:"name"`
	Machine string `json:"machine"`
	Path    string `json:"path"`
	Branch  string `json:"branch"`
	Base    string `json:"base"`
	Issue   *struct {
		ID string `json:"id"`
	} `json:"issue"`
	Agent *struct {
		Kind   string `json:"kind"`
		Status string `json:"status"`
	} `json:"agent"`
	Vars    map[string]string `json:"vars"`
	Prompts map[string]string `json:"prompts"`
}

// info asks agentctl about a worktree. With no name it is the one we are
// in, or agentctl lets you pick one (on the terminal, so stdin and stderr
// stay ours).
func info(name string) (*worktree, error) {
	args := []string{"info", "-o", "json"}
	if name != "" {
		args = append(args, name)
	}
	cmd := agentctl(args...)
	cmd.Stdin, cmd.Stderr = os.Stdin, os.Stderr
	out, err := cmd.Output()
	if err != nil {
		if _, ok := errors.AsType[*exec.ExitError](err); ok {
			return nil, errShown
		}
		return nil, err
	}
	var wt worktree
	if err := json.Unmarshal(out, &wt); err != nil {
		return nil, fmt.Errorf("agentctl info did not answer with JSON (is agentctl older than this plugin?): %w", err)
	}
	return &wt, nil
}

func board(name string) error {
	if _, err := exec.LookPath("whiteboard"); err != nil {
		return errors.New("board needs Whiteboard: https://dev.fast/install")
	}
	wt, err := info(name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(wt.Path); err != nil {
		return fmt.Errorf("%s is on %s; board works for worktrees on this Mac only (Whiteboard is a Mac app)", wt.Name, wt.Machine)
	}
	// agentctl prompt refuses these too, but we would have started the app.
	switch {
	case wt.Agent == nil:
		return fmt.Errorf("no agent runs in %s to explain the work", wt.Name)
	case wt.Agent.Status == "working":
		return fmt.Errorf("the agent in %s is still working; run this when it is done", wt.Name)
	case wt.Agent.Status == "blocked":
		return fmt.Errorf("the agent in %s is waiting for your input; answer it first", wt.Name)
	}
	if !hasWhiteboardPlugin(wt.Agent.Kind) {
		return fmt.Errorf("%s is not connected to Whiteboard yet. Run `whiteboard connect %s` and follow it, then restart the agent in %s (it loads its tools at start)",
			wt.Agent.Kind, wt.Agent.Kind, wt.Name)
	}

	if out, err := exec.Command("whiteboard", "app", "launch", "--json").CombinedOutput(); err != nil {
		return fmt.Errorf("start Whiteboard: %v: %s", err, strings.TrimSpace(string(out)))
	}
	before := map[string]bool{}
	for _, rv := range reviews(wt.Path) {
		before[rv.ReviewID] = true
	}

	vars := wt.Vars
	if vars == nil {
		vars = map[string]string{}
	}
	vars["base"] = shortRef(wt.Path, wt.Base)
	vars["issue"] = ""
	if wt.Issue != nil && wt.Issue.ID != "" {
		vars["issue"] = fmt.Sprintf(" Show how the change solves issue %s.", wt.Issue.ID)
	}
	prompt := expand(firstNonEmpty(wt.Prompts["board"], defaultBoardPrompt), vars)

	// It says on stderr that it waits; its reply on stdout is the title,
	// which we find in Whiteboard anyway.
	// After --: [prompts] board may start with a dash.
	cmd := agentctl("prompt", "--wait", "--", wt.Path, prompt)
	cmd.Stdout, cmd.Stderr = io.Discard, os.Stderr
	if err := cmd.Run(); err != nil {
		if _, ok := errors.AsType[*exec.ExitError](err); ok {
			return errShown
		}
		return err
	}

	all := reviews(wt.Path)
	var picked *review
	for i := range all {
		if !before[all[i].ReviewID] {
			picked = &all[i] // a new one
		}
	}
	if picked == nil && len(all) > 0 {
		picked = &all[len(all)-1] // it updated an existing one
	}
	if picked == nil {
		return fmt.Errorf("no Whiteboard review was made for %s. Check the agent's tab: does it have the Whiteboard tools?", wt.Name)
	}
	if out, err := exec.Command("whiteboard", "app", "pick", "--session", picked.ReviewID, "--focus").CombinedOutput(); err != nil {
		return fmt.Errorf("open review %s: %v: %s", picked.ReviewID, err, strings.TrimSpace(string(out)))
	}
	fmt.Printf("Opened %q in Whiteboard.\n", firstNonEmpty(picked.Title, picked.ReviewID))
	return nil
}

type review struct {
	ReviewID string `json:"reviewId"`
	Title    string `json:"title"`
}

// reviews lists the Whiteboard reviews for a checkout.
func reviews(dir string) []review {
	cmd := exec.Command("whiteboard", "info", "--json")
	cmd.Dir = dir
	out, _ := cmd.Output()
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var ev struct {
			Event   string   `json:"event"`
			Reviews []review `json:"reviews"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) == nil && ev.Event == "info" {
			return ev.Reviews
		}
	}
	return nil
}

// pluginLists is the command that lists a harness's plugins, by herdr
// agent kind, to look for Whiteboard's.
var pluginLists = map[string][]string{
	"claude": {"claude", "plugin", "list"},
	"codex":  {"codex", "plugin", "list"},
	"agy":    {"agy", "plugin", "list"},
}

// hasWhiteboardPlugin tells whether the agent kind has the Whiteboard tools.
// Kinds we cannot check are taken to be set up.
func hasWhiteboardPlugin(kind string) bool {
	list := pluginLists[kind]
	if len(list) == 0 {
		return true
	}
	out, err := exec.Command(list[0], list[1:]...).CombinedOutput()
	if err != nil {
		return true
	}
	return strings.Contains(strings.ToLower(string(out)), "whiteboard")
}

type doctorLine struct {
	OK   bool   `json:"ok"`
	Text string `json:"text"`
	Fix  string `json:"fix,omitempty"`
}

// doctor checks that Whiteboard is installed, and that Claude has its
// tools, which board needs.
func doctor(w io.Writer) error {
	enc := json.NewEncoder(w)
	if runtime.GOOS != "darwin" {
		return enc.Encode(doctorLine{OK: true, Text: "not on a Mac: Whiteboard is a Mac app, so board runs on the Mac"})
	}
	out, err := exec.Command("whiteboard", "version").CombinedOutput()
	if err != nil {
		return enc.Encode(doctorLine{Text: "whiteboard is not installed", Fix: "https://dev.fast/install"})
	}
	if err := enc.Encode(doctorLine{OK: true, Text: "whiteboard " + firstLine(string(out))}); err != nil {
		return err
	}
	if _, err := exec.LookPath("claude"); err != nil {
		return nil
	}
	if !hasWhiteboardPlugin("claude") {
		return enc.Encode(doctorLine{Text: "claude is not connected to Whiteboard (board needs it)", Fix: "whiteboard connect claude"})
	}
	return enc.Encode(doctorLine{OK: true, Text: "claude is connected to Whiteboard"})
}

func shortRef(dir, sha string) string {
	cmd := exec.Command("git", "rev-parse", "--short", sha)
	cmd.Dir = dir
	if out, err := cmd.Output(); err == nil {
		return strings.TrimSpace(string(out))
	}
	return sha
}

func expand(s string, vars map[string]string) string {
	for k, v := range vars {
		s = strings.ReplaceAll(s, "{"+k+"}", v)
	}
	return s
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}
