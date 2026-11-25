package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		return s, fmt.Errorf("git %s: %s", strings.Join(args, " "), s)
	}
	return s, nil
}

// Repo describes where we are: the checkout we run in and the primary
// checkout that owns all worktrees.
type Repo struct {
	Checkout string // toplevel of the current checkout
	Primary  string // toplevel of the main worktree
	Name     string // directory name of the primary checkout
	Branch   string // current branch in Checkout ("" when detached)
}

func findRepo(cwd string) (*Repo, error) {
	top, err := git(cwd, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("not inside a git repository")
	}
	common, err := git(cwd, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	primary := top
	if filepath.Base(common) == ".git" {
		primary = filepath.Dir(common)
	}
	branch, _ := git(cwd, "symbolic-ref", "--quiet", "--short", "HEAD")
	return &Repo{Checkout: top, Primary: primary, Name: filepath.Base(primary), Branch: branch}, nil
}

// linked tells whether Checkout is a linked worktree, not the primary.
func (r *Repo) linked() bool {
	return r.Checkout != "" && r.Primary != "" && !samePath(r.Checkout, r.Primary)
}

// main is the repo as seen from its primary checkout.
func (r *Repo) main() *Repo {
	if !r.linked() {
		return r
	}
	branch, _ := git(r.Primary, "symbolic-ref", "--quiet", "--short", "HEAD")
	return &Repo{Checkout: r.Primary, Primary: r.Primary, Name: r.Name, Branch: branch}
}

// worktree is the repo as seen from its worktree wt.
func (r *Repo) worktree(wt GitWorktree) *Repo {
	return &Repo{Checkout: wt.Path, Primary: r.Primary, Name: r.Name, Branch: wt.Branch}
}

type GitWorktree struct {
	Path   string
	Branch string
}

func (r *Repo) Worktrees() ([]GitWorktree, error) {
	out, err := git(r.Primary, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var list []GitWorktree
	var cur *GitWorktree
	for line := range strings.SplitSeq(out, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			list = append(list, GitWorktree{Path: strings.TrimPrefix(line, "worktree ")})
			cur = &list[len(list)-1]
		case strings.HasPrefix(line, "branch ") && cur != nil:
			cur.Branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		}
	}
	return list, nil
}

func (r *Repo) FindWorktree(branch string) *GitWorktree {
	wts, _ := r.Worktrees()
	for _, wt := range wts {
		if wt.Branch == branch {
			return &wt
		}
	}
	return nil
}

// PruneWorktree makes git forget wt, whose folder is gone. git worktree
// prune skips a locked worktree, so it fails when git still lists wt after.
func (r *Repo) PruneWorktree(wt GitWorktree) error {
	if _, err := git(r.Primary, "worktree", "prune"); err != nil {
		return err
	}
	wts, err := r.Worktrees()
	if err != nil {
		return err
	}
	for _, w := range wts {
		if w.Path == wt.Path {
			return fmt.Errorf("the worktree at %s is gone, but git keeps it (locked?); run: git -C %s worktree unlock %s && git -C %s worktree prune", tilde(wt.Path), shellQuote(r.Primary), shellQuote(wt.Path), shellQuote(r.Primary))
		}
	}
	return nil
}

// ExcludePath adds a file path (relative to any checkout) to the shared
// .git/info/exclude unless git already ignores it.
func (r *Repo) ExcludePath(checkout, rel string) error {
	if _, err := git(checkout, "check-ignore", "-q", rel); err == nil {
		return nil
	}
	common, err := git(r.Primary, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(common, "info", "exclude"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "\n# added by agentctl\n/%s\n", filepath.ToSlash(rel))
	return err
}

// ExcludeDir makes sure a worktree dir inside the repo does not show up as
// untracked, using the local .git/info/exclude (never committed).
func (r *Repo) ExcludeDir(dir string) error {
	rel, err := filepath.Rel(r.Primary, dir)
	if err != nil || strings.HasPrefix(rel, "..") {
		return nil
	}
	if _, err := git(r.Primary, "check-ignore", "-q", rel+"/x"); err == nil {
		return nil
	}
	common, err := git(r.Primary, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	path := filepath.Join(common, "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "\n# added by agentctl\n/%s/\n", filepath.ToSlash(rel))
	return err
}
