package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/git"
)

// pickWorktree lets you choose a worktree with fzf, with a live preview of
// what its agent shows. Used when go/dev/review/prompt/destroy get no name.
func (a *app) pickWorktree(action string) (string, error) {
	fzf, err := exec.LookPath("fzf")
	if err != nil || !interactive() {
		return "", fmt.Errorf("usage: agentctl %s <name> (see agentctl list)", action)
	}
	lines := a.completeNames()
	if len(lines) == 0 {
		return "", errors.New("no worktrees yet (start one with: agentctl ENG-123)")
	}
	var in strings.Builder
	for _, line := range lines {
		name, desc, _ := strings.Cut(line, ":")
		fmt.Fprintf(&in, "%s\t%s\n", name, strings.ReplaceAll(desc, `\:`, ":"))
	}
	self, err := os.Executable()
	if err != nil {
		self = "agentctl"
	}
	cmd := exec.Command(fzf,
		"--height=60%", "--reverse", "--delimiter=\t", "--tabstop=28",
		"--prompt="+action+"> ", "--header=Pick a worktree",
		"--preview="+config.ShellQuote(self)+" __preview {1}", "--preview-window=down,60%,wrap")
	cmd.Stdin, cmd.Stderr = strings.NewReader(in.String()), os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", errors.New("nothing picked")
	}
	name, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\t")
	fmt.Fprintf(os.Stderr, "%s %s\n", action, name) // stdout may be JSON (info -o json)
	return name, nil
}

// preview prints what fzf shows next to a worktree: its state and the
// agent's screen right now, or the latest commits when no agent runs.
func (a *app) preview(args []string) error {
	if len(args) != 1 {
		return nil
	}
	t, err := a.resolve(args[0])
	if err != nil {
		fmt.Println(err)
		return nil
	}
	fmt.Printf("%s  ·  %s  ·  review: %s\n", filepath.Base(t.path), config.OrDash(t.branch), reviewState(t, false))
	if desc := describeWork("", "", t.path); desc != "" {
		fmt.Println(desc)
	}
	fmt.Println(strings.Repeat("─", 60))
	if t.ws != "" {
		if author := a.authorAgent(t, ""); author != nil {
			out, err := a.h.ReadScreen(author.PaneID, false, false)
			if err == nil {
				fmt.Print(strings.TrimRight(stripBlankLines(string(out)), "\n") + "\n")
				return nil
			}
		}
	}
	log, _ := git.Run(t.path, "log", "--oneline", "-8", "--no-decorate")
	fmt.Println("No agent runs here. Latest commits:")
	fmt.Println(log)
	return nil
}

func stripBlankLines(s string) string {
	var keep []string
	for line := range strings.SplitSeq(s, "\n") {
		if strings.TrimSpace(line) != "" {
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "\n")
}
