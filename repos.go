package main

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// knownRepo is a primary checkout agentctl can start agents in.
type knownRepo struct {
	Name string
	Path string
}

// knownRepos finds primary checkouts under repos_dirs (default ~/dev, ~/src, ~/code, ~/projects, up to
// four levels deep) plus any [repos.<name>] path from the config.
func knownRepos(cfg Config) []knownRepo {
	seen := map[string]bool{}
	var repos []knownRepo
	add := func(path string) {
		if path, err := filepath.Abs(path); err == nil && !seen[path] {
			seen[path] = true
			repos = append(repos, knownRepo{Name: filepath.Base(path), Path: path})
		}
	}
	for _, p := range cfg.RepoPaths {
		add(expandHome(p))
	}
	for _, root := range cfg.ReposDirs {
		root = expandHome(root)
		base := strings.Count(root, string(os.PathSeparator))
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return nil
			}
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor") {
				return filepath.SkipDir
			}
			if info, err := os.Stat(filepath.Join(path, ".git")); err == nil {
				if info.IsDir() { // a .git file means a linked worktree or submodule
					add(path)
				}
				return filepath.SkipDir
			}
			if strings.Count(path, string(os.PathSeparator))-base >= 4 {
				return filepath.SkipDir
			}
			return nil
		})
	}
	sort.Slice(repos, func(i, j int) bool { return repos[i].Name < repos[j].Name })
	return repos
}

// pickRepo decides which repo to use when agentctl runs outside one:
//  1. --repo NAME|PATH
//  2. the issue ID belongs to exactly one repo
//  3. a picker (fzf, or a numbered list) with default_repo first
//  4. default_repo, when there is no terminal to ask in
func pickRepo(cfg Config, flag string, task Task) (*Repo, error) {
	repos := knownRepos(cfg)
	if flag != "" {
		abs, _ := filepath.Abs(expandHome(flag))
		for _, kr := range repos {
			if kr.Name == flag || kr.Path == abs || strings.HasSuffix(kr.Path, "/"+flag) {
				return findRepo(kr.Path)
			}
		}
		if info, err := os.Stat(abs); err == nil && info.IsDir() {
			return findRepo(abs)
		}
		return nil, fmt.Errorf("no repo called %q (looked in %s)", flag, strings.Join(cfg.ReposDirs, ", "))
	}
	if len(repos) == 0 {
		return nil, fmt.Errorf("not inside a git repository, and no repos found in %s", strings.Join(cfg.ReposDirs, ", "))
	}

	candidates := repos
	if task.Kind == "github" {
		if owners := githubOwners(repos, task.Repo); len(owners) == 1 {
			fmt.Fprintf(os.Stderr, "%s belongs to %s\n", task.ID, owners[0].Name)
			return findRepo(owners[0].Path)
		}
	} else if task.ID != "" && !strings.HasPrefix(task.ID, "http") {
		if owners := issueOwners(repos, task.ID); len(owners) == 1 {
			fmt.Fprintf(os.Stderr, "%s belongs to %s\n", task.ID, owners[0].Name)
			return findRepo(owners[0].Path)
		} else if len(owners) > 1 {
			candidates = owners
		}
	}

	// default_repo goes first, so Enter in the picker takes it.
	for i, kr := range candidates {
		if kr.Name == cfg.DefaultRepo && i > 0 {
			candidates = append([]knownRepo{kr}, append(candidates[:i:i], candidates[i+1:]...)...)
			break
		}
	}
	if !interactive() {
		for _, kr := range candidates {
			if kr.Name == cfg.DefaultRepo {
				return findRepo(kr.Path)
			}
		}
		return nil, errors.New("not inside a git repository: pass --repo NAME or set default_repo")
	}
	kr, err := choose(candidates, task)
	if err != nil {
		return nil, err
	}
	return findRepo(kr.Path)
}

// githubOwners lists the repos whose origin is the GitHub repo owner/repo.
func githubOwners(repos []knownRepo, ownerRepo string) []knownRepo {
	if ownerRepo == "" {
		return nil
	}
	var owners []knownRepo
	for _, kr := range repos {
		origin, err := git(kr.Path, "remote", "get-url", "origin")
		if err != nil {
			continue
		}
		origin = strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(origin, "/"), ".git"))
		want := strings.ToLower(ownerRepo)
		if strings.HasSuffix(origin, "/"+want) || strings.HasSuffix(origin, ":"+want) {
			owners = append(owners, kr)
		}
	}
	return owners
}

// issueOwners lists the repos an issue ID belongs to: its prefix is one of
// the repo's linear_teams or sentry_projects, or starts with the repo name
// (Sentry short IDs start with the project name: MYAPP-2TB, MYAPP-JS-19E).
func issueOwners(repos []knownRepo, id string) []knownRepo {
	prefix := strings.ToUpper(id[:strings.LastIndex(id, "-")])
	// Configured teams/projects beat name matches, and a longer name beats a
	// shorter one: MYAPP-ADMIN-1A is myapp-admin, not myapp.
	var owners []knownRepo
	best := 0
	for _, kr := range repos {
		cfg, err := loadConfig(&Repo{Primary: kr.Path, Name: kr.Name})
		if err != nil {
			continue
		}
		name, score := strings.ToUpper(kr.Name), 0
		switch {
		case containsFold(cfg.LinearTeams, prefix) || containsFold(cfg.SentryProjects, prefix):
			score = 1000
		case prefix == name || strings.HasPrefix(prefix, name+"-"):
			score = len(name)
		}
		switch {
		case score > best:
			owners, best = []knownRepo{kr}, score
		case score > 0 && score == best:
			owners = append(owners, kr)
		}
	}
	return owners
}

func interactive() bool {
	for _, f := range []*os.File{os.Stdin, os.Stderr} {
		info, err := f.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice == 0 {
			return false
		}
	}
	return true
}

func choose(repos []knownRepo, task Task) (knownRepo, error) {
	header := "Pick a repo"
	if what := firstNonEmpty(task.ID, task.Notes); what != "" {
		header += " for: " + what
	}
	if fzf, err := exec.LookPath("fzf"); err == nil {
		var in strings.Builder
		for _, kr := range repos {
			fmt.Fprintf(&in, "%s\t%s\n", kr.Name, tilde(kr.Path))
		}
		cmd := exec.Command(fzf, "--height=40%", "--reverse", "--delimiter=\t", "--tabstop=24",
			"--prompt=repo> ", "--header="+header)
		cmd.Stdin, cmd.Stderr = strings.NewReader(in.String()), os.Stderr
		out, err := cmd.Output()
		if err != nil {
			return knownRepo{}, errors.New("no repo picked")
		}
		line, _, _ := strings.Cut(string(out), "\n")
		_, picked, _ := strings.Cut(line, "\t")
		picked = strings.TrimSpace(picked)
		for _, kr := range repos {
			if tilde(kr.Path) == picked {
				return kr, nil
			}
		}
		return knownRepo{}, errors.New("no repo picked")
	}

	fmt.Fprintln(os.Stderr, header)
	for i, kr := range repos {
		fmt.Fprintf(os.Stderr, "  %2d  %-24s %s\n", i+1, kr.Name, tilde(kr.Path))
	}
	fmt.Fprint(os.Stderr, "Number [1]: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	n := 1
	if s := strings.TrimSpace(line); s != "" {
		var err error
		if n, err = strconv.Atoi(s); err != nil || n < 1 || n > len(repos) {
			return knownRepo{}, errors.New("no repo picked")
		}
	}
	return repos[n-1], nil
}
