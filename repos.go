package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// pickRepo decides which repo to use when Hagos runs outside one:
//  1. --repo NAME|PATH
//  2. the issue ID belongs to exactly one repo
//  3. a picker (fzf, or a numbered list) with default_repo first
//  4. default_repo, when there is no terminal to ask in
func pickRepo(cfg config.Config, flag string, task Task) (*git.Repo, error) {
	repos := config.KnownRepos(cfg)
	if flag != "" {
		return config.FindRepoByName(cfg, flag)
	}
	if len(repos) == 0 {
		return nil, fmt.Errorf("not inside a git repository, and no repos found in %s", strings.Join(cfg.ReposDirs, ", "))
	}

	candidates := repos
	owners := issueRepos(repos, task)
	if len(owners) == 1 {
		fmt.Fprintf(os.Stderr, "%s belongs to %s\n", task.ID, owners[0].Name)
		return git.Find(owners[0].Path)
	} else if len(owners) > 1 && task.Kind != "github" {
		candidates = owners
	}

	// default_repo goes first, so Enter in the picker takes it.
	for i, kr := range candidates {
		if kr.Name == cfg.DefaultRepo && i > 0 {
			candidates = append([]config.KnownRepo{kr}, append(candidates[:i:i], candidates[i+1:]...)...)
			break
		}
	}
	if !interactive() {
		for _, kr := range candidates {
			if kr.Name == cfg.DefaultRepo {
				return git.Find(kr.Path)
			}
		}
		return nil, errors.New("not inside a git repository: pass --repo NAME or set default_repo")
	}
	kr, err := choose(candidates, task)
	if err != nil {
		return nil, err
	}
	return git.Find(kr.Path)
}

// issueRepos lists the repos task's issue belongs to; none for a task
// that is no issue.
func issueRepos(repos []config.KnownRepo, task Task) []config.KnownRepo {
	switch {
	case task.Kind == "github":
		return githubOwners(repos, task.Repo)
	case task.ID != "" && !strings.HasPrefix(task.ID, "http"):
		return issueOwners(repos, task.ID)
	}
	return nil
}

// githubOwners lists the repos whose origin is the GitHub repo owner/repo.
func githubOwners(repos []config.KnownRepo, ownerRepo string) []config.KnownRepo {
	if ownerRepo == "" {
		return nil
	}
	var owners []config.KnownRepo
	for _, kr := range repos {
		origin, err := git.Run(kr.Path, "remote", "get-url", "origin")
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
func issueOwners(repos []config.KnownRepo, id string) []config.KnownRepo {
	prefix := strings.ToUpper(id[:strings.LastIndex(id, "-")])
	// Configured teams/projects beat name matches, and a longer name beats a
	// shorter one: MYAPP-ADMIN-1A is myapp-admin, not myapp.
	var owners []config.KnownRepo
	best := 0
	for _, kr := range repos {
		cfg, err := config.Load(&git.Repo{Primary: kr.Path, Name: kr.Name})
		if err != nil {
			continue
		}
		name, score := strings.ToUpper(kr.Name), 0
		switch {
		case config.ContainsFold(cfg.LinearTeams, prefix) || config.ContainsFold(cfg.SentryProjects, prefix):
			score = 1000
		case prefix == name || strings.HasPrefix(prefix, name+"-"):
			score = len(name)
		}
		switch {
		case score > best:
			owners, best = []config.KnownRepo{kr}, score
		case score > 0 && score == best:
			owners = append(owners, kr)
		}
	}
	return owners
}

// interactive tells whether a person is at a terminal. Tests replace it.
var interactive = func() bool {
	for _, f := range []*os.File{os.Stdin, os.Stderr} {
		info, err := f.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice == 0 {
			return false
		}
	}
	return true
}

func choose(repos []config.KnownRepo, task Task) (config.KnownRepo, error) {
	header := "Pick a repo"
	if what := config.FirstNonEmpty(task.ID, task.Notes); what != "" {
		header += " for: " + what
	}
	if fzf, err := exec.LookPath("fzf"); err == nil {
		var in strings.Builder
		for _, kr := range repos {
			fmt.Fprintf(&in, "%s\t%s\n", kr.Name, config.Tilde(kr.Path))
		}
		cmd := exec.Command(fzf, "--height=40%", "--reverse", "--delimiter=\t", "--tabstop=24",
			"--prompt=repo> ", "--header="+header)
		cmd.Stdin, cmd.Stderr = strings.NewReader(in.String()), os.Stderr
		out, err := cmd.Output()
		if err != nil {
			return config.KnownRepo{}, errors.New("no repo picked")
		}
		line, _, _ := strings.Cut(string(out), "\n")
		_, picked, _ := strings.Cut(line, "\t")
		picked = strings.TrimSpace(picked)
		for _, kr := range repos {
			if config.Tilde(kr.Path) == picked {
				return kr, nil
			}
		}
		return config.KnownRepo{}, errors.New("no repo picked")
	}

	fmt.Fprintln(os.Stderr, header)
	for i, kr := range repos {
		fmt.Fprintf(os.Stderr, "  %2d  %-24s %s\n", i+1, kr.Name, config.Tilde(kr.Path))
	}
	fmt.Fprint(os.Stderr, "Number [1]: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	n := 1
	if s := strings.TrimSpace(line); s != "" {
		var err error
		if n, err = strconv.Atoi(s); err != nil || n < 1 || n > len(repos) {
			return config.KnownRepo{}, errors.New("no repo picked")
		}
	}
	return repos[n-1], nil
}

// reposCmd lists the repos Hagos knows: how many agents run in each, its
// worktrees, and which config files set it up.
func (a *app) reposCmd() error {
	if a.o.output != "" && a.o.output != "json" {
		return fmt.Errorf("hagos repos prints a table, or JSON with -o json; not -o %s", a.o.output)
	}
	repos := config.KnownRepos(a.cfg)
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
	byID := map[string]mux.Workspace{}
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
					if config.SamePath(root, kr.Path) {
						n += len(ws)
					}
				}
				agentCount = strconv.Itoa(n)
			}
			worktrees, cfgWhere, autonomy := "-", "-", "-"
			if r, err := git.Find(kr.Path); err == nil {
				if wts, err := r.Worktrees(); err == nil {
					n := 0
					for _, wt := range wts {
						if !config.SamePath(wt.Path, r.Primary) && !strings.Contains(wt.Path, "/.git/") {
							n++
						}
					}
					worktrees = strconv.Itoa(n)
				}
				if cfg, err := config.Load(r); err == nil || config.IsWorktreeConfigError(err) {
					cfgWhere, autonomy = configWhere(cfg.Sources), cfg.AutonomyLevel()
				}
			}
			lines[i] = strings.Join([]string{name, agentCount, worktrees, autonomy, cfgWhere, config.Tilde(kr.Path)}, "\t")
		})
	}
	wg.Wait()
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tAGENTS\tWORKTREES\tAUTONOMY\tCONFIG\tPATH")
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

// repoJSON is one repo in `hagos repos -o json`, for programs (plugins)
// that need a repo's checkout, and what they may do there unattended.
type repoJSON struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Default bool   `json:"default,omitempty"`
	// Autonomy is the repo's level (local, draft, pr or automerge): the
	// most a plugin may do there without a person. A repo whose config
	// does not load gets local.
	Autonomy string `json:"autonomy"`
}

// reposJSON prints {"repos": [...]}: no herdr or git calls, only config
// files, so it is cheap to ask often.
func reposJSON(w io.Writer, repos []config.KnownRepo, defaultRepo string) error {
	out := struct {
		Repos []repoJSON `json:"repos"`
	}{Repos: []repoJSON{}}
	for _, kr := range repos {
		autonomy := config.AutonomyLocal // a broken config gives no more than the least
		if cfg, err := config.Load(&git.Repo{Primary: kr.Path, Checkout: kr.Path, Name: kr.Name}); err == nil {
			autonomy = cfg.AutonomyLevel()
		}
		out.Repos = append(out.Repos, repoJSON{Name: kr.Name, Path: kr.Path, Default: kr.Name == defaultRepo, Autonomy: autonomy})
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// configWhere says which config files set up a repo: its section in the home
// config, its own .hagos.toml, both, or none.
func configWhere(sources []string) string {
	var home, local bool
	for _, s := range sources {
		switch {
		case strings.HasSuffix(s, "]"):
			home = true
		case filepath.Base(s) == config.RepoConfigFile, filepath.Base(s) == config.OldRepoConfigFile:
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
