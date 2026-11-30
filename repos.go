package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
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
	roots := cfg.ReposDirs
	if cfg.NewReposDir != "" { // where the phone makes repos, so they are found too
		roots = append(slices.Clone(roots), cfg.NewReposDir)
	}
	for _, root := range roots {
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

// reposCmd lists the repos agentctl knows: how many agents run in each, its
// worktrees, and which config files set it up.
func (a *app) reposCmd() error {
	if a.o.output != "" && a.o.output != "json" {
		return fmt.Errorf("agentctl repos prints a table, or JSON with -o json; not -o %s", a.o.output)
	}
	repos := knownRepos(a.cfg)
	if a.o.output == "json" {
		return reposJSON(os.Stdout, repos, a.cfg.DefaultRepo)
	}
	if len(repos) == 0 {
		fmt.Printf("No repos found in %s. Set repos_dirs, or path in [repos.<name>].\n", strings.Join(a.cfg.ReposDirs, ", "))
		return nil
	}
	// A workspace with an agent counts once, also while a reviewer runs next to it.
	busy := map[string]map[string]bool{}
	wss, wsErr := a.h.Workspaces()
	agents, agErr := a.h.Agents()
	byID := map[string]Workspace{}
	for _, w := range wss {
		byID[w.WorkspaceID] = w
	}
	for _, ag := range agents {
		w := byID[ag.WorkspaceID]
		if w.Worktree == nil {
			continue
		}
		root := w.Worktree.RepoRoot
		if busy[root] == nil {
			busy[root] = map[string]bool{}
		}
		busy[root][ag.WorkspaceID] = true
	}
	herdrOK := wsErr == nil && agErr == nil

	// Each repo takes a few git calls; look them up side by side.
	lines := make([]string, len(repos))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i, kr := range repos {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			name := kr.Name
			if name == a.cfg.DefaultRepo {
				name += " (default)"
			}
			agentCount := "-"
			if herdrOK {
				n := 0
				for root, ws := range busy {
					if samePath(root, kr.Path) {
						n += len(ws)
					}
				}
				agentCount = strconv.Itoa(n)
			}
			worktrees, config := "-", "-"
			if r, err := findRepo(kr.Path); err == nil {
				if wts, err := r.Worktrees(); err == nil {
					n := 0
					for _, wt := range wts {
						if !samePath(wt.Path, r.Primary) && !strings.Contains(wt.Path, "/.git/") {
							n++
						}
					}
					worktrees = strconv.Itoa(n)
				}
				config = configWhere(a.cfgFor(r).Sources)
			}
			lines[i] = strings.Join([]string{name, agentCount, worktrees, config, tilde(kr.Path)}, "\t")
		})
	}
	wg.Wait()
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tAGENTS\tWORKTREES\tCONFIG\tPATH")
	for _, line := range lines {
		fmt.Fprintln(tw, line)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if !herdrOK {
		fmt.Println("\n! Herdr did not answer, so AGENTS is unknown.")
	}
	return nil
}

// repoJSON is one repo in `agentctl repos -o json`, for programs (plugins)
// that need a repo's checkout.
type repoJSON struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Default bool   `json:"default,omitempty"`
}

// reposJSON prints {"repos": [...]}: no herdr or git calls, so it is cheap
// to ask often.
func reposJSON(w io.Writer, repos []knownRepo, defaultRepo string) error {
	out := struct {
		Repos []repoJSON `json:"repos"`
	}{Repos: []repoJSON{}}
	for _, kr := range repos {
		out.Repos = append(out.Repos, repoJSON{Name: kr.Name, Path: kr.Path, Default: kr.Name == defaultRepo})
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// configWhere says which config files set up a repo: its section in the home
// config, its own .agentctl.toml, both, or none.
func configWhere(sources []string) string {
	var home, local bool
	for _, s := range sources {
		switch {
		case strings.HasSuffix(s, "]"):
			home = true
		case filepath.Base(s) == ".agentctl.toml":
			local = true
		}
	}
	switch {
	case home && local:
		return "home+local"
	case home:
		return "home"
	case local:
		return "local"
	}
	return "-"
}
