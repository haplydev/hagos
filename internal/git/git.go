package git

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Timeout keeps a git network command (fetch, push, ls-remote) that hangs from
// blocking background tasks.
const Timeout = 2 * time.Minute

// TaskFile is the plain-text task summary written into a worktree on start.
const TaskFile = ".hagos/task"

// Run runs git in dir and returns its trimmed combined output.
func Run(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		return s, fmt.Errorf("git %s: %s", strings.Join(args, " "), s)
	}
	return s, nil
}

// RunCtx runs git in dir with Timeout and GIT_TERMINAL_PROMPT=0 so network
// calls never hang waiting for credentials.
func RunCtx(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.WaitDelay = 5 * time.Second // the kill stops git, not an ssh it started that holds the output
	out, err := cmd.CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		return s, fmt.Errorf("git %s: %s", strings.Join(args, " "), cmp.Or(s, err.Error()))
	}
	return s, nil
}

// Output runs git in dir with stdin and gives its stdout as it is, for output
// a program reads. It stops when ctx is done, or after Timeout.
func Output(ctx context.Context, dir, stdin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %s", args[0], GHError(err))
	}
	return string(out), nil
}

// Repo describes where we are: the checkout we run in and the primary
// checkout that owns all worktrees.
type Repo struct {
	Checkout string // toplevel of the current checkout
	Primary  string // toplevel of the main worktree
	Name     string // directory name of the primary checkout
	Branch   string // current branch in Checkout ("" when detached)
}

// Find locates the git repository containing cwd. The watch service calls it
// hundreds of times a minute, so it asks git all of it in one process.
func Find(cwd string) (*Repo, error) {
	// --show-toplevel comes first: --path-format changes what is after it.
	// --abbrev-ref=loose shortens a branch name as symbolic-ref --short does.
	cmd := exec.Command("git", "-C", cwd, "rev-parse", "--show-toplevel",
		"--path-format=absolute", "--git-common-dir", "--abbrev-ref=loose", "HEAD")
	out, err := cmd.Output()
	if len(out) == 0 {
		return nil, fmt.Errorf("not inside a git repository")
	}

	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if err != nil || len(lines) != 3 {
		return findSlow(cwd)
	}

	top, common, branch := lines[0], lines[1], lines[2]
	if branch == "HEAD" { // detached
		branch = ""
	}
	return newRepo(top, common, branch), nil
}

// findSlow is Find with one git process for each answer, for when they cannot
// be told apart in one: no commit yet, a branch called HEAD, a newline in the
// path.
func findSlow(cwd string) (*Repo, error) {
	top, err := Run(cwd, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("not inside a git repository")
	}
	common, err := Run(cwd, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, err
	}
	branch, _ := Run(cwd, "symbolic-ref", "--quiet", "--short", "HEAD")
	return newRepo(top, common, branch), nil
}

// newRepo is the repo whose checkout is top and whose git folder is common.
func newRepo(top, common, branch string) *Repo {
	primary := top
	if filepath.Base(common) == ".git" {
		primary = filepath.Dir(common)
	}
	return &Repo{Checkout: top, Primary: primary, Name: filepath.Base(primary), Branch: branch}
}

// Linked tells whether Checkout is a linked worktree, not the primary.
func (r *Repo) Linked() bool {
	return r.Checkout != "" && r.Primary != "" && !SamePath(r.Checkout, r.Primary)
}

// PrimaryRepo is the repo as seen from its primary checkout, without its branch.
func (r *Repo) PrimaryRepo() *Repo {
	return &Repo{Checkout: r.Primary, Primary: r.Primary, Name: r.Name}
}

// WorktreeRepo is the repo as seen from its worktree wt.
func (r *Repo) WorktreeRepo(wt Worktree) *Repo {
	return &Repo{Checkout: wt.Path, Primary: r.Primary, Name: r.Name, Branch: wt.Branch}
}

// PrimaryBranch is the branch currently checked out in the primary worktree.
func (r *Repo) PrimaryBranch() string {
	b, _ := Run(r.Primary, "symbolic-ref", "--quiet", "--short", "HEAD")
	return b
}

// Worktree is one entry of `git worktree list`.
type Worktree struct {
	Path   string
	Branch string
}

// Worktrees lists all worktrees of the repository.
func (r *Repo) Worktrees() ([]Worktree, error) {
	out, err := Run(r.Primary, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var list []Worktree
	var cur *Worktree
	for line := range strings.SplitSeq(out, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			list = append(list, Worktree{Path: strings.TrimPrefix(line, "worktree ")})
			cur = &list[len(list)-1]
		case strings.HasPrefix(line, "branch ") && cur != nil:
			cur.Branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		}
	}
	return list, nil
}

// HasWorktrees tells whether the repo with its main checkout at primary may
// have linked worktrees, without starting git: git keeps each in
// .git/worktrees, and removes that folder with the last one. It is false only
// when that is sure, so also true for a folder it cannot read.
func HasWorktrees(primary string) bool {
	gitDir := filepath.Join(primary, ".git")
	if _, err := os.Lstat(filepath.Join(gitDir, "HEAD")); err != nil {
		return true // not a main checkout, or not there now
	}

	_, err := os.Lstat(filepath.Join(gitDir, "worktrees"))
	return !errors.Is(err, fs.ErrNotExist)
}

// FindWorktree returns the worktree checked out on branch, or nil.
func (r *Repo) FindWorktree(branch string) *Worktree {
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
func (r *Repo) PruneWorktree(wt Worktree) error {
	if _, err := Run(r.Primary, "worktree", "prune"); err != nil {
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
	if _, err := Run(checkout, "check-ignore", "-q", rel); err == nil {
		return nil
	}
	common, err := Run(r.Primary, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(common, "info", "exclude"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "\n# added by Hagos\n/%s\n", filepath.ToSlash(rel))
	return err
}

// ExcludeDir makes sure a worktree dir inside the repo does not show up as
// untracked, using the local .git/info/exclude (never committed).
func (r *Repo) ExcludeDir(dir string) error {
	rel, err := filepath.Rel(r.Primary, dir)
	if err != nil || strings.HasPrefix(rel, "..") {
		return nil
	}
	if _, err := Run(r.Primary, "check-ignore", "-q", rel+"/x"); err == nil {
		return nil
	}
	common, err := Run(r.Primary, "rev-parse", "--path-format=absolute", "--git-common-dir")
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
	_, err = fmt.Fprintf(f, "\n# added by Hagos\n/%s/\n", filepath.ToSlash(rel))
	return err
}

// OwnerName is a repo as owner/name, the owner being the folder it sits in.
func OwnerName(primary string) string {
	return filepath.Base(filepath.Dir(primary)) + "/" + filepath.Base(primary)
}

// GitHubHTTPS turns git@github.com:o/r.git into https://github.com/o/r.git.
func GitHubHTTPS(u string) string {
	for _, p := range []string{"git@github.com:", "ssh://git@github.com/"} {
		if after, ok := strings.CutPrefix(u, p); ok {
			return "https://github.com/" + after
		}
	}
	return u
}

// GitHubSlug is owner/repo of a GitHub remote URL, or "".
func GitHubSlug(remote string) string {
	rest, ok := strings.CutPrefix(GitHubHTTPS(remote), "https://github.com/")
	if !ok {
		return ""
	}
	rest = strings.TrimSuffix(strings.TrimSuffix(rest, "/"), ".git")
	if strings.Count(rest, "/") != 1 {
		return ""
	}
	return rest
}

// RepoSlug is owner/name of the repo's origin on GitHub, or "".
func RepoSlug(primary string) string {
	origin, err := RunCtx(primary, "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	return GitHubSlug(origin)
}

// RootCommit is the first commit of the repo's checked out branch, or "". It
// is the same after the repo gets another name or folder. A fork has the same
// one.
func RootCommit(primary string) string {
	out, err := RunCtx(primary, "rev-list", "--max-parents=0", "HEAD")
	if err != nil {
		return ""
	}
	return out[strings.LastIndex(out, "\n")+1:] // with more than one, the oldest is last
}

// GHError is the first line gh printed on stderr, or the error.
func GHError(err error) string {
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && len(ee.Stderr) > 0 {
		line, _, _ := strings.Cut(strings.TrimSpace(string(ee.Stderr)), "\n")
		return line
	}
	return err.Error()
}

// AgentStarted is when the agent in the worktree dir started. Hagos
// writes .hagos/task each time it starts an agent, also in a worktree
// it opens again. Without it (an empty task), it is when git made the
// worktree: git worktree add writes the .git file once. ok is false when
// it has neither, as in a main checkout, where .git is a folder.
func AgentStarted(dir string) (t time.Time, ok bool) {
	// The worktree's files are the agent's, so do not follow links out of it.
	_ = InRoot(dir, func(root *os.Root) error {
		for _, name := range []string{TaskFile, ".git"} {
			if info, err := root.Lstat(name); err == nil && info.Mode().IsRegular() {
				t, ok = info.ModTime(), true
				return nil
			}
		}
		return nil
	})
	return t, ok
}

// WorktreeBorn is when git made the worktree at dir: git worktree add
// writes its .git file once. A worktree removed and made again at the same
// path has another. ok is false in a main checkout (.git is a folder).
func WorktreeBorn(dir string) (t time.Time, ok bool) {
	_ = InRoot(dir, func(root *os.Root) error {
		if info, err := root.Lstat(".git"); err == nil && info.Mode().IsRegular() {
			t, ok = info.ModTime(), true
		}
		return nil
	})
	return t, ok
}

// SamePath tells whether a and b are the same file or folder, also through a
// link.
func SamePath(a, b string) bool {
	if a == b {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

func tilde(p string) string {
	home, _ := os.UserHomeDir()
	if home != "" && strings.HasPrefix(p, home+"/") {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
