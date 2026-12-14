package phone

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// New repos, made from the phone: a folder with git init, a README.md and
// one commit, so worktrees have something to start from.

var repoNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// CheckRepoName says what is wrong with a name for a new repo, or nil.
func CheckRepoName(name string) error {
	if !repoNameRe.MatchString(name) || strings.HasSuffix(name, ".git") || strings.Contains(name, "..") {
		return fmt.Errorf("%q is not a good repo name: use letters, digits, - _ and .", name)
	}
	return nil
}

// NewRepoDirs are the folders a new repo can go in: new_repos_dir first,
// then the folders known repos sit in, the most used first. With no repos
// at all, the first repos_dirs folder there is.
func NewRepoDirs(cfg config.Config, repos []config.KnownRepo) []string {
	var dirs []string
	if cfg.NewReposDir != "" {
		dirs = append(dirs, filepath.Clean(config.ExpandHome(cfg.NewReposDir)))
	}
	count := map[string]int{}
	for _, kr := range repos {
		count[filepath.Dir(kr.Path)]++
	}
	others := config.SortedKeys(count)
	sort.SliceStable(others, func(i, j int) bool { return count[others[i]] > count[others[j]] })
	for _, d := range others {
		if !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	if len(dirs) == 0 {
		for _, d := range cfg.ReposDirs {
			if info, err := os.Stat(config.ExpandHome(d)); err == nil && info.IsDir() {
				return []string{filepath.Clean(config.ExpandHome(d))}
			}
		}
	}
	return dirs
}

// CreateRepo makes dir/name a git repo with a README.md and a first
// commit. When something fails, the folder goes again.
func CreateRepo(dir, name string) (path string, err error) {
	if err := CheckRepoName(name); err != nil {
		return "", err
	}
	path = filepath.Join(dir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("%s is there already", config.Tilde(path))
		}
		return "", err
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(path)
		}
	}()
	if err := os.WriteFile(filepath.Join(path, "README.md"), []byte("# "+name+"\n"), 0o644); err != nil {
		return "", err
	}
	for _, args := range [][]string{
		{"init", "--quiet"},
		{"add", "README.md"},
		// No signing: a key that asks for a passphrase would hang here.
		{"-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "Initial commit"},
	} {
		if _, err := git.RunCtx(path, args...); err != nil {
			return "", err
		}
	}
	return path, nil
}

// UnpushedNewRepo says if path is a repo as CreateRepo leaves it, not
// pushed yet: one commit, "Initial commit", and no origin, or an origin
// with no branches (gh made the GitHub repo, but the push failed). Only
// then may the phone try the GitHub step again on a folder that is there.
func UnpushedNewRepo(path string) bool {
	// A real folder: a symlink could point the push at any repo.
	if info, err := os.Lstat(path); err != nil || !info.IsDir() {
		return false
	}
	if top, err := git.Run(path, "rev-parse", "--show-toplevel"); err != nil || !config.SamePath(top, path) {
		return false
	}
	if log, err := git.Run(path, "log", "--format=%s", "-n", "2"); err != nil || log != "Initial commit" {
		return false
	}
	if !hasOrigin(path) {
		return true
	}
	heads, err := git.RunCtx(path, "ls-remote", "--heads", "origin")
	return err == nil && heads == ""
}

func hasOrigin(path string) bool {
	_, err := git.Run(path, "remote", "get-url", "origin")
	return err == nil
}

// GitHubName is the GitHub repo a new repo in dir gets: owner/name when
// dir is <somewhere>/github.com/<owner>, else name (your own account).
func GitHubName(dir, name string) string {
	if filepath.Base(filepath.Dir(dir)) == "github.com" {
		return filepath.Base(dir) + "/" + name
	}
	return name
}

// PushToGitHub makes a private GitHub repo for path with gh and pushes
// to it, as origin. When origin is there already (an earlier try made the
// GitHub repo, but its push failed), it only pushes.
func PushToGitHub(path, ghName string) error {
	if hasOrigin(path) {
		if _, err := git.RunCtx(path, "push", "-u", "origin", "HEAD"); err != nil {
			return err
		}
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), git.Timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, "gh", "repo", "create", ghName, "--private", "--source", path, "--remote", "origin", "--push")
		cmd.Dir = path
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		cmd.WaitDelay = 5 * time.Second
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("gh repo create %s: %v: %s", ghName, err, strings.TrimSpace(string(out)))
		}
	}
	_, _ = git.RunCtx(path, "remote", "set-head", "origin", "--auto") // new branches start from origin/HEAD
	return nil
}

// PushByHand is what to run on the Mac to finish the GitHub step.
func PushByHand(path, ghName string) string {
	if hasOrigin(path) {
		return fmt.Sprintf("cd %s && git push -u origin HEAD", config.Tilde(path))
	}
	return fmt.Sprintf("cd %s && gh repo create %s --private --source . --remote origin --push", config.Tilde(path), ghName)
}
