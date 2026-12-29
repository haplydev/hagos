package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/githubapp"
)

// world connects Ripple to Hagos, npm, git and GitHub.
type world struct {
	newApp       func(githubapp.Config) (reviewApp, error)
	run          func(ctx context.Context, dir, stdin, name string, args ...string) (string, error)
	ghAs         func(ctx context.Context, token string, args ...string) (string, error)
	trees        map[string]treeCache // what a repo's package.json files say, by folder, while its commit stays
	approvalWait map[string]string    // last watch message for each branch still waiting
}

func newWorld() *world {
	return &world{run: execRun, ghAs: ghAs, newApp: func(cfg githubapp.Config) (reviewApp, error) {
		return githubapp.New(cfg)
	}}
}

// callTimeout is how long one npm or gh call may take.
const callTimeout = 60 * time.Second

// execRun runs a program and gives its stdout, or an error with its stderr.
func execRun(ctx context.Context, dir, stdin, name string, args ...string) (string, error) {
	return runEnv(ctx, dir, stdin, nil, name, args...)
}

// ghAs scopes the reviewer's token to this child. Never switch gh's
// active account, put the token on the command line or log its output.
func ghAs(ctx context.Context, token string, args ...string) (string, error) {
	return runEnv(ctx, "", "", []string{"GH_TOKEN=" + token}, "gh", args...)
}

func runEnv(ctx context.Context, dir, stdin string, env []string, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GH_PROMPT_DISABLED=1", "NO_UPDATE_NOTIFIER=1", "npm_config_update_notifier=false")
	cmd.Env = append(cmd.Env, env...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), fmt.Errorf("%s %s: %s", name, firstWord(args), firstLine(msg))
	}
	return out.String(), nil
}

func firstWord(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// hagos is the hagos that runs this plugin.
func hagos() string {
	if a := os.Getenv("HAGOS"); a != "" {
		return a
	}
	return "hagos"
}

// repo is one repo Hagos knows.
type repo struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Autonomy string `json:"autonomy"`
}

// repos is the repos Hagos knows, each name once.
func (w *world) repos(ctx context.Context) ([]repo, error) {
	out, err := w.run(ctx, "", "", hagos(), "repos", "-o", "json")
	if err != nil {
		return nil, err
	}
	var r struct {
		Repos []repo `json:"repos"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, fmt.Errorf("hagos repos -o json: %w (is Hagos older than this plugin? brew upgrade hagos, or make install)", err)
	}
	seen := map[string]bool{}
	var repos []repo
	for _, x := range r.Repos {
		if x.Name != "" && x.Path != "" && !seen[x.Name] {
			seen[x.Name] = true
			repos = append(repos, x)
		}
	}
	return repos, nil
}

// release is one version of a package on npm.
type release struct {
	Version string
	GitHead string // the commit it was published from, when npm knows it
	GitHub  string // owner/name, when the package says its repo is on GitHub
}

// npmRelease asks npm about pkg at version (or a tag, like latest). It
// uses npm, not the registry's URL, so your .npmrc (a private registry, a
// token) counts.
func (w *world) npmRelease(ctx context.Context, pkg, version string) (release, error) {
	out, err := w.run(ctx, "", "", "npm", "view", pkg+"@"+version, "--json")
	if err != nil {
		return release{}, err
	}
	var m struct {
		Version    string          `json:"version"`
		GitHead    string          `json:"gitHead"`
		Repository json.RawMessage `json:"repository"`
	}
	out = strings.TrimSpace(out)
	if strings.HasPrefix(out, "[") {
		// A range that matches more than one version gives a list. A tag
		// or a version gives one, but take the last to be safe.
		var list []json.RawMessage
		if err := json.Unmarshal([]byte(out), &list); err != nil || len(list) == 0 {
			return release{}, fmt.Errorf("npm view %s@%s: no version", pkg, version)
		}
		out = string(list[len(list)-1])
	}
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		return release{}, fmt.Errorf("npm view %s@%s: %w", pkg, version, err)
	}
	if _, ok := parseVersion(m.Version); !ok {
		return release{}, fmt.Errorf("npm view %s@%s: %q is no version", pkg, version, m.Version)
	}
	r := release{Version: m.Version}
	if shaRe.MatchString(m.GitHead) {
		r.GitHead = m.GitHead
	}
	// repository is {"type":"git","url":"..."} or, in old packages, a string.
	var repoURL string
	var obj struct {
		URL string `json:"url"`
	}
	if json.Unmarshal(m.Repository, &obj) == nil && obj.URL != "" {
		repoURL = obj.URL
	} else {
		_ = json.Unmarshal(m.Repository, &repoURL)
	}
	r.GitHub = githubRepo(repoURL)
	return r, nil
}

var (
	shaRe       = regexp.MustCompile(`^[0-9a-f]{40}$`)
	ghNameRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	githubURLRe = regexp.MustCompile(`^(?:git\+)?(?:https?|ssh|git)://(?:git@)?github\.com[/:]([^/]+/[^/#?]+?)(?:\.git)?/?(?:#.*)?$`)
)

// githubRepo is owner/name from a package's repository URL, or "" when it
// is not on GitHub.
func githubRepo(u string) string {
	u = strings.TrimSpace(u)
	var name string
	switch {
	case strings.HasPrefix(u, "github:"):
		name = strings.TrimSuffix(strings.TrimPrefix(u, "github:"), ".git")
	case strings.HasPrefix(u, "git@github.com:"):
		name = strings.TrimSuffix(strings.TrimPrefix(u, "git@github.com:"), ".git")
	default:
		if m := githubURLRe.FindStringSubmatch(u); m != nil {
			name = m[1]
		} else if !strings.Contains(u, ":") {
			name = u // the owner/name shorthand
		}
	}
	if !ghNameRe.MatchString(name) || strings.Contains(name, "..") {
		return ""
	}
	return name
}

// prOf is the URL of the PR that brought commit into gh (owner/name), or
// "" when there is none: a release pushed to main has no PR.
func (w *world) prOf(ctx context.Context, gh, commit string) (string, error) {
	out, err := w.run(ctx, "", "", "gh", "api", "repos/"+gh+"/commits/"+commit+"/pulls", "--jq", "[.[] | select(.merged_at != null) | .number] | first")
	if err != nil {
		return "", err
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil || n <= 0 {
		return "", nil
	}
	return fmt.Sprintf("https://github.com/%s/pull/%d", gh, n), nil
}

// fetch updates the repo's copy of origin, so the next scan sees what was
// merged since. Agents start from origin, not from the checkout.
func (w *world) fetch(ctx context.Context, dir string) error {
	_, err := w.run(ctx, dir, "", "git", "fetch", "--quiet", "origin")
	return err
}

// upgradesLabel is what Hagos puts on a piece of a workstream that waits for
// the release of a library: the packages, with a comma between them. That piece
// does the upgrade.
const upgradesLabel = "upgrades"

// upgrading is the packages each app has work for that is not done, ripple's
// own or a piece of a workstream: a worktree whose PR is not merged or closed,
// on any machine, or work that waits in the queue. By app, then package, the
// worktree or queue item.
func (w *world) upgrading(ctx context.Context) (map[string]map[string]string, error) {
	busy := map[string]map[string]string{}
	add := func(app string, labels map[string]string, who string) {
		var pkgs []string
		for item := range strings.SplitSeq(labels["ripple"], ",") {
			// pkg@version; a cut label ends in "+N more", which names none.
			if i := strings.LastIndex(item, "@"); i > 0 {
				pkgs = append(pkgs, item[:i])
			}
		}
		if label := labels[upgradesLabel]; label != "" {
			pkgs = append(pkgs, strings.Split(label, ",")...)
		}
		for _, pkg := range pkgs {
			if app == "" {
				continue
			}
			if busy[app] == nil {
				busy[app] = map[string]string{}
			}
			busy[app][pkg] = who
		}
	}
	// The queue first: work that leaves it between the two looks is in the list
	// by then. The list has all machines, and fails when it does not know what one
	// of them has: better wait than start a second agent.
	out, err := w.run(ctx, "", "", hagos(), "queue", "list", "-o", "json")
	if err != nil {
		return nil, err
	}
	var queue []struct {
		ID     int               `json:"id"`
		Repo   string            `json:"repo"`
		Args   []string          `json:"args"`
		Labels map[string]string `json:"labels"`
		Status string            `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &queue); err != nil {
		return nil, fmt.Errorf("hagos queue list -o json: %w", err)
	}
	for _, q := range queue {
		if q.Status == "failed" {
			continue // it will not start
		}
		labels := map[string]string{}
		maps.Copy(labels, q.Labels)
		maps.Copy(labels, argLabels(q.Args))
		add(q.Repo, labels, fmt.Sprintf("queue #%d", q.ID))
	}

	out, err = w.run(ctx, "", "", hagos(), "list", "-o", "json", "--all", "--fleet")
	if err != nil {
		return nil, err
	}
	var rows []struct {
		Name       string `json:"name"`
		Repo       string `json:"repo"`
		IsWorktree bool   `json:"is_worktree"`
		Task       *struct {
			Labels map[string]string `json:"labels"`
		} `json:"task"`
		PR *struct {
			State string `json:"state"`
		} `json:"pr"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return nil, fmt.Errorf("hagos list -o json: %w", err)
	}
	for _, r := range rows {
		if !r.IsWorktree || r.Task == nil || (r.PR != nil && (strings.EqualFold(r.PR.State, "merged") || strings.EqualFold(r.PR.State, "closed"))) {
			continue
		}
		add(r.Repo, r.Task.Labels, r.Name)
	}
	return busy, nil
}

// argLabels are the labels in the arguments of a start: --label k=v, or
// --label=k=v.
func argLabels(args []string) map[string]string {
	labels := map[string]string{}
	for i, a := range args {
		if a == "--" {
			break // the prompt
		}
		kv, ok := strings.CutPrefix(a, "--label=")
		if !ok && i > 0 && args[i-1] == "--label" {
			kv, ok = a, true
		}
		if k, v, found := strings.Cut(kv, "="); ok && found {
			labels[k] = v
		}
	}
	return labels
}
