package main

import (
	"os/exec"

	"github.com/hanse/agentctl/internal/git"
	"github.com/hanse/agentctl/internal/mux"
)

// The "diff" tab runs hunk on everything the branch changed: commits,
// uncommitted edits and new files, against where the branch started. hunk
// --watch reloads on file changes and when the base ref moves, and the watch
// service moves the ref when the branch gets a new base (a rebase).

// diffBaseRef is per worktree: refs/worktree/* are not shared between them.
const diffBaseRef = "refs/worktree/agentctl-base"

const diffCommand = "hunk diff " + diffBaseRef + " --watch"

func hasHunk() bool {
	_, err := exec.LookPath("hunk")
	return err == nil
}

// setDiffBase points the base ref at the branch's merge-base with origin's
// default branch. With create false it only moves a ref that exists.
func setDiffBase(t *target, create bool) error {
	cur, err := git.Run(t.path, "rev-parse", "--verify", "--quiet", diffBaseRef)
	if err != nil && !create {
		return nil
	}
	if base := reviewBase(t); base != cur {
		_, err := git.Run(t.path, "update-ref", diffBaseRef, base)
		return err
	}
	return nil
}

// updateDiffBases keeps the base ref of every open worktree current.
func (a *app) updateDiffBases(wss []mux.Workspace) {
	for _, w := range wss {
		if w.Worktree == nil || !w.Worktree.IsLinked {
			continue
		}
		r, err := git.Find(w.Worktree.CheckoutPath)
		if err != nil {
			continue
		}
		_ = setDiffBase(&target{repo: r, path: r.Checkout, branch: r.Branch}, false)
	}
}
