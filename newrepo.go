package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// New repos, made from the phone: a folder with git init, a README.md and
// one commit, so worktrees have something to start from.

var repoNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// checkRepoName says what is wrong with a name for a new repo, or nil.
func checkRepoName(name string) error {
	if !repoNameRe.MatchString(name) || strings.HasSuffix(name, ".git") || strings.Contains(name, "..") {
		return fmt.Errorf("%q is not a good repo name: use letters, digits, - _ and .", name)
	}
	return nil
}

// newRepoDirs are the folders a new repo can go in: new_repos_dir first,
// then the folders known repos sit in, the most used first. With no repos
// at all, the first repos_dirs folder there is.
func newRepoDirs(cfg Config, repos []knownRepo) []string {
	var dirs []string
	if cfg.NewReposDir != "" {
		dirs = append(dirs, filepath.Clean(expandHome(cfg.NewReposDir)))
	}
	count := map[string]int{}
	for _, kr := range repos {
		count[filepath.Dir(kr.Path)]++
	}
	others := sortedKeys(count)
	sort.SliceStable(others, func(i, j int) bool { return count[others[i]] > count[others[j]] })
	for _, d := range others {
		if !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	if len(dirs) == 0 {
		for _, d := range cfg.ReposDirs {
			if info, err := os.Stat(expandHome(d)); err == nil && info.IsDir() {
				return []string{filepath.Clean(expandHome(d))}
			}
		}
	}
	return dirs
}

// createRepo makes dir/name a git repo with a README.md and a first
// commit. When something fails, the folder goes again.
func createRepo(dir, name string) (path string, err error) {
	if err := checkRepoName(name); err != nil {
		return "", err
	}
	path = filepath.Join(dir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("%s is there already", tilde(path))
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
		if _, err := git(path, args...); err != nil {
			return "", err
		}
	}
	return path, nil
}

// unpushedNewRepo says if path is a repo as createRepo leaves it, with no
// origin yet: one commit, "Initial commit". Only then may the phone try
// the GitHub step again on a folder that is there.
func unpushedNewRepo(path string) bool {
	if top, err := git(path, "rev-parse", "--show-toplevel"); err != nil || !samePath(top, path) {
		return false
	}
	if _, err := git(path, "remote", "get-url", "origin"); err == nil {
		return false
	}
	log, err := git(path, "log", "--format=%s", "-n", "2")
	return err == nil && log == "Initial commit"
}

// githubName is the GitHub repo a new repo in dir gets: owner/name when
// dir is <somewhere>/github.com/<owner>, else name (your own account).
func githubName(dir, name string) string {
	if filepath.Base(filepath.Dir(dir)) == "github.com" {
		return filepath.Base(dir) + "/" + name
	}
	return name
}

// pushToGitHub makes a private GitHub repo for path with gh and pushes
// to it, as origin.
func pushToGitHub(path, ghName string) error {
	cmd := exec.Command("gh", "repo", "create", ghName, "--private", "--source", path, "--remote", "origin", "--push")
	cmd.Dir = path
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("gh repo create %s: %v: %s", ghName, err, strings.TrimSpace(string(out)))
	}
	_, _ = git(path, "remote", "set-head", "origin", "--auto") // new branches start from origin/HEAD
	return nil
}
