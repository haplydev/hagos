package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// herdrPRs reads herdr workspace list. The sidebar also has checkouts
// the watch doesn't follow, often many more than the linked worktrees.
// Ask about those together, with the same selection as gh pr view.
func herdrPRs(in io.Reader, out io.Writer) error {
	var list struct {
		Result struct {
			Workspaces []mux.Workspace `json:"workspaces"`
		} `json:"result"`
	}
	if err := json.NewDecoder(in).Decode(&list); err != nil {
		return err
	}
	dirs := map[string]prKey{}
	var due []prKey
	for _, w := range list.Result.Workspaces {
		if w.Worktree == nil || w.Worktree.CheckoutPath == "" {
			continue
		}
		dir := w.Worktree.CheckoutPath
		branch, err := git.RunCtx(dir, "symbolic-ref", "--quiet", "--short", "HEAD")
		if err != nil || strings.TrimLeft(branch, "0123456789") == "" {
			continue // gh pr view takes a number as a PR number
		}
		k := pollKey(dir, branch)
		if k.slug == "" {
			continue // the script leaves this one to gh pr view
		}
		dirs[dir] = k
		due = append(due, k)
	}
	answers := (&prPoller{sidebar: true}).look(due, nil)

	// Use the same line as the tab bar's cache. Include the branch so
	// switching while GitHub answers can't put a PR on the wrong one.
	lines := map[string]map[string]string{}
	for dir, k := range dirs {
		// An error, like no PR, shows as empty. Don't turn a rate
		// limit into one more request per workspace.
		pr := answers[k].pr
		line := ""
		if pr.Number != 0 {
			line = fmt.Sprintf("%s %s %d %s", pr.State, config.FirstNonEmpty(pr.ReviewDecision, "-"), pr.Number, pr.URL)
		}
		lines[dir] = map[string]string{k.branch: line}
	}
	return json.NewEncoder(out).Encode(lines)
}
