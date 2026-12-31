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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/ourapp"
)

// world is what the plugin reads outside itself: Hagos, git and gh.
// Tests replace run and now.
type world struct {
	run     func(ctx context.Context, dir, stdin, name string, args ...string) (string, error)
	now     func() time.Time
	origins map[string]string // owner/name by checkout, as it does not change
}

func newWorld() *world { return &world{run: execRun, now: time.Now} }

// callTimeout is how long one gh or Hagos call may take.
const callTimeout = 60 * time.Second

// execRun runs a program and gives its stdout, or an error with its stderr.
func execRun(ctx context.Context, dir, stdin, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GH_PROMPT_DISABLED=1")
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
	Autonomy string `json:"autonomy"` // local, draft, pr, automerge; "" from a Hagos before autonomy, which has no ceiling
}

// autonomyLevels are Hagos' autonomy levels, from least to most.
var autonomyLevels = []string{"local", "draft", "pr", "automerge"}

// allows tells whether the repo's autonomy level is level or more. An
// unknown level allows nothing: it may be a new one, lower than local.
func (r repo) allows(level string) bool {
	if r.Autonomy == "" {
		return true
	}
	have := slices.Index(autonomyLevels, r.Autonomy)
	return have >= 0 && have >= slices.Index(autonomyLevels, level)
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

// githubRemote is owner/name in a GitHub remote URL (https or ssh).
var githubRemote = regexp.MustCompile(`^(?:https://(?:[^@/]+@)?github\.com/|(?:ssh://)?git@github\.com[:/])([\w.-]+/[\w.-]+?)(?:\.git)?/?$`)

// github is the checkout's repo on GitHub (owner/name, from origin), or ""
// when it has none. It asks git, not GitHub, and only once per checkout.
func (w *world) github(ctx context.Context, dir string) string {
	if n, ok := w.origins[dir]; ok {
		return n
	}
	out, err := w.run(ctx, dir, "", "git", "remote", "get-url", "origin")
	n := ""
	if m := githubRemote.FindStringSubmatch(strings.TrimSpace(out)); err == nil && m != nil {
		n = m[1]
	}
	if w.origins == nil {
		w.origins = map[string]string{}
	}
	w.origins[dir] = n
	return n
}

// viewer is who gh is logged in as.
func (w *world) viewer(ctx context.Context) (string, error) {
	out, err := w.run(ctx, "", "", "gh", "api", "user", "--jq", ".login")
	if err != nil {
		return "", err
	}
	login := strings.TrimSpace(out)
	if login == "" {
		return "", fmt.Errorf("gh api user said nothing")
	}
	return login, nil
}

// issue is one issue as the search gives it.
type issue struct {
	Number    int       `json:"number"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Author    *login    `json:"author"` // nil for a deleted account
	Repo      struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	Labels struct {
		Nodes []label `json:"nodes"`
	} `json:"labels"`
	Assignees struct {
		Nodes []login `json:"nodes"`
	} `json:"assignees"`
	Timeline struct {
		Nodes []timelineItem `json:"nodes"`
	} `json:"timelineItems"`
}

type login struct {
	Login string `json:"login"`
	Type  string `json:"__typename"` // User, Bot, ...
}

// isOurApp tells whether l is one of the GitHub Apps of Hagos itself.
func (l *login) isOurApp() bool {
	return l != nil && (&ourapp.Who{Login: l.Login, Type: l.Type}).IsApp()
}

type label struct {
	Name string `json:"name"`
}

// timelineItem is a LabeledEvent or an AssignedEvent.
type timelineItem struct {
	Type      string    `json:"__typename"`
	CreatedAt time.Time `json:"createdAt"`
	Label     *label    `json:"label"`
	Assignee  *login    `json:"assignee"`
	Actor     *login    `json:"actor"` // who added the label or made the assignment
}

// page is what one search found.
type page struct {
	Count  int     `json:"issueCount"`
	Issues []issue `json:"nodes"`
}

// pageSize is how many issues one search gives.
const pageSize = 50

// timelineMax is how many of an issue's last events it reads.
const timelineMax = 20

var issueFields = `... on Issue {
      number createdAt updatedAt
      author { login __typename }
      repository { nameWithOwner }
      labels(first: 30) { nodes { name } }
      assignees(first: 10) { nodes { login } }
      timelineItems(last: ` + strconv.Itoa(timelineMax) + `, itemTypes: [LABELED_EVENT, ASSIGNED_EVENT]) {
        nodes {
          __typename
          ... on LabeledEvent { createdAt actor { login __typename } label { name } }
          ... on AssignedEvent { createdAt actor { login __typename } assignee { ... on User { login } } }
        }
      }
    }`

// search runs the searches in one GraphQL call, and says who you are.
// The queries go in as variables, so nothing in them can change the
// GraphQL around them.
func (w *world) search(ctx context.Context, queries []string) (string, []page, error) {
	var vars, fields []string
	args := []string{"api", "graphql"}
	for i, q := range queries {
		vars = append(vars, fmt.Sprintf("$q%d: String!", i))
		fields = append(fields, fmt.Sprintf("s%d: search(type: ISSUE, query: $q%d, first: %d) { issueCount nodes { %s } }", i, i, pageSize, issueFields))
		args = append(args, "-f", fmt.Sprintf("q%d=%s", i, q))
	}
	query := fmt.Sprintf("query(%s) { viewer { login } %s }", strings.Join(vars, ", "), strings.Join(fields, " "))
	args = append(args, "-f", "query="+query)
	out, err := w.run(ctx, "", "", "gh", args...)
	if err != nil {
		return "", nil, err
	}
	var res struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		return "", nil, fmt.Errorf("gh api graphql: %w", err)
	}
	var viewer login
	if err := json.Unmarshal(res.Data["viewer"], &viewer); err != nil || viewer.Login == "" {
		return "", nil, fmt.Errorf("gh api graphql: no viewer in the answer")
	}
	pages := make([]page, len(queries))
	for i := range queries {
		raw := res.Data[fmt.Sprintf("s%d", i)]
		if err := json.Unmarshal(raw, &pages[i]); err != nil || raw == nil {
			return "", nil, fmt.Errorf("gh api graphql: no search %d in the answer", i)
		}
	}
	return viewer.Login, pages, nil
}

// graphql runs one query with gh, as you.
func (w *world) graphql(ctx context.Context, query string, vars map[string]any, out any) error {
	args := []string{"api", "graphql", "-f", "query=" + query}
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		switch v := vars[k].(type) {
		case nil:
		case int:
			args = append(args, "-F", fmt.Sprintf("%s=%d", k, v))
		default:
			args = append(args, "-f", fmt.Sprintf("%s=%v", k, v))
		}
	}
	answer, err := w.run(ctx, "", "", "gh", args...)
	if err != nil {
		return err
	}
	var res struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(answer), &res); err != nil {
		return fmt.Errorf("gh api graphql: %w", err)
	}
	return json.Unmarshal(res.Data, out)
}

// busyIssues is the GitHub issues (lower-case owner/name#N) that have work,
// and where: a worktree whose PR is not merged or closed, or a place in the
// queue. You started it by hand or from the phone, or the bot plugin or a
// loop did.
func (w *world) busyIssues(ctx context.Context) (map[string]string, error) {
	busy, err := w.queuedIssues(ctx)
	if err != nil {
		return nil, err
	}
	out, err := w.run(ctx, "", "", hagos(), "list", "-o", "json", "--all")
	if err != nil {
		return nil, err
	}
	var rows []struct {
		Name       string `json:"name"`
		GitHub     string `json:"github"`
		IsWorktree bool   `json:"is_worktree"`
		Task       *struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"task"`
		PR *struct {
			State string `json:"state"`
		} `json:"pr"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return nil, fmt.Errorf("hagos list -o json: %w", err)
	}
	for _, r := range rows {
		if !r.IsWorktree || r.Task == nil || r.Task.Kind != "github" || (r.PR != nil && (strings.EqualFold(r.PR.State, "merged") || strings.EqualFold(r.PR.State, "closed"))) {
			continue
		}
		id := r.Task.ID // #30, or owner/name#30 for an issue in another repo
		if strings.HasPrefix(id, "#") {
			if r.GitHub == "" {
				continue
			}
			id = r.GitHub + id
		}
		busy[strings.ToLower(id)] = r.Name
	}
	return busy, nil
}

var (
	issueRef  = regexp.MustCompile(`^([\w.-]+/[\w.-]+)?#([0-9]+)$`)
	issueLink = regexp.MustCompile(`^https://github\.com/([\w.-]+/[\w.-]+)/issues/([0-9]+)`)
)

// queuedIssues is the GitHub issues that wait in Hagos' queue. One that
// could not start is no work.
func (w *world) queuedIssues(ctx context.Context) (map[string]string, error) {
	out, err := w.run(ctx, "", "", hagos(), "queue", "list", "-o", "json")
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID      int      `json:"id"`
		Task    string   `json:"task"`
		Primary string   `json:"primary"` // the repo's checkout here
		Args    []string `json:"args"`
		Failed  string   `json:"failed"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return nil, fmt.Errorf("hagos queue list -o json: %w", err)
	}

	queued := map[string]string{}
	for _, r := range rows {
		if r.Failed != "" {
			continue
		}
		task, _, _ := strings.Cut(r.Task, " ")
		for i, a := range r.Args {
			// The bot plugin's work has a link as its task, and the issue in its label.
			if v, ok := strings.CutPrefix(a, "bot="); ok && i > 0 && r.Args[i-1] == "--label" {
				task = v
			}
		}
		m := issueRef.FindStringSubmatch(task)
		if m == nil {
			m = issueLink.FindStringSubmatch(task)
		}
		if m == nil {
			continue
		}
		in := m[1]
		if in == "" && r.Primary != "" {
			in = w.github(ctx, r.Primary)
		}
		if in != "" {
			queued[strings.ToLower(in+"#"+m[2])] = fmt.Sprintf("#%d in the queue", r.ID)
		}
	}
	return queued, nil
}
