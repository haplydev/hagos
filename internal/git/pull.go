package git

import (
	"errors"
	"strings"
)

// PullBranch brings the local branch up to origin's copy, as git pull
// --ff-only would: after a PR merged into it, the main checkout has the
// work. It only fast-forwards, so a branch with commits origin does not
// have stays as it is (an error), and git keeps uncommitted changes in the
// main checkout or refuses. A branch checked out in a linked worktree is
// that worktree's, so it is left alone. An empty branch is origin's
// default one. It says if the branch moved; no local branch, no origin or
// nothing new is no error.
func (r *Repo) PullBranch(branch string) (moved bool, err error) {
	if _, err := Run(r.Primary, "remote", "get-url", "origin"); err != nil {
		return false, nil
	}
	if branch == "" {
		head, err := Run(r.Primary, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
		if err != nil {
			return false, nil
		}
		branch = strings.TrimPrefix(head, "origin/")
	}
	local := "refs/heads/" + branch
	before, err := Run(r.Primary, "rev-parse", "--verify", "--quiet", local)
	if err != nil {
		return false, nil
	}
	checkout := ""
	wts, err := r.Worktrees()
	if err != nil {
		return false, err
	}
	for _, wt := range wts {
		if wt.Branch == branch {
			checkout = wt.Path
		}
	}
	if checkout != "" && !SamePath(checkout, r.Primary) {
		return false, nil
	}

	// The whole refspec, so the branch is never read as an option.
	remote := "refs/remotes/origin/" + branch
	if _, err := RunCtx(r.Primary, "fetch", "--quiet", "origin", "+"+local+":"+remote); err != nil {
		return false, err
	}
	if _, err := Run(r.Primary, "merge-base", "--is-ancestor", remote, local); err == nil {
		return false, nil // nothing new, or only commits of its own
	}
	if _, err := Run(r.Primary, "merge-base", "--is-ancestor", local, remote); err != nil {
		return false, errors.New(branch + " has commits origin does not have; merge or rebase it by hand")
	}
	if checkout != "" {
		_, err = RunCtx(r.Primary, "merge", "--ff-only", "--quiet", remote)
	} else {
		// git refuses to move a branch that a rebase or bisect is on.
		_, err = RunCtx(r.Primary, "fetch", "--quiet", ".", remote+":"+local)
	}
	if err != nil {
		return false, err
	}
	after, _ := Run(r.Primary, "rev-parse", local)
	return after != before, nil
}
