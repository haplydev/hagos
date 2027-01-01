package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/haplydev/hagos/internal/connect/hub"
)

// world is what the plugin reads outside itself: Hagos, git, gh and
// GitHub. Tests replace all of it.
type world struct {
	run func(ctx context.Context, dir, name string, args ...string) (string, error)
	ask func(ctx context.Context, args ...string) (string, error) // hagos with args that ask an agent
	now func() time.Time
	api string
	hub *hub.Client // Hagos Connect

	asker *asker // the questions it answers now

	origins map[string]string     // owner/name by checkout, as it does not change
	writers map[string]permission // by "owner/name login"
}

func newWorld() *world {
	return &world{run: execRun, ask: execAsk, asker: newAsker(), now: time.Now, api: "https://api.github.com", hub: &hub.Client{}}
}

// callTimeout is how long one call to GitHub, gh or Hagos may take.
const callTimeout = 60 * time.Second

// execRun runs a program and gives its stdout, or an error with its stderr.
func execRun(ctx context.Context, dir, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = dir
	out, said, err := output(cmd)
	if err != nil {
		return out, fmt.Errorf("%s %s: %s", name, args[0], firstLine(said))
	}
	return out, nil
}

// execAsk runs hagos for a question. That starts programs of its own, which
// must stop with it.
func execAsk(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, askWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, hagos(), args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 2 * time.Second

	out, said, err := output(cmd)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "", fmt.Errorf("the ask plugin took more than %s", askWait)
	case err != nil:
		// What it did comes first, and the error last.
		return "", fmt.Errorf("the ask plugin: %s", said[strings.LastIndex(said, "\n")+1:])
	}
	return out, nil
}

// output runs cmd and gives its stdout. said is what it wrote on stderr when
// it fails, or the error when that is nothing.
func output(cmd *exec.Cmd) (out, said string, err error) {
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GH_PROMPT_DISABLED=1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err = cmd.Run(); err != nil {
		said = firstNonEmpty(strings.TrimSpace(stderr.String()), err.Error())
	}
	return stdout.String(), said, err
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// hagos is the hagos that runs this plugin.
func hagos() string { return firstNonEmpty(os.Getenv("HAGOS"), "hagos") }

// errNoLogin: the bot has no GitHub user of its own, as with Connect.
var errNoLogin = errors.New("[plugins.bot] has no login")

// bot is GitHub as the bot sees it.
func (w *world) bot(login string) *client {
	return &client{api: w.api, login: login, http: &http.Client{Timeout: callTimeout}, token: func(ctx context.Context) (string, error) {
		if login == "" {
			return "", errNoLogin // gh would give your own token
		}
		out, err := w.run(ctx, "", "gh", "auth", "token", "--hostname", "github.com", "--user", login)
		token := strings.TrimSpace(out)
		if err != nil || token == "" {
			return "", fmt.Errorf("gh has no login for %s on this machine (hagos plugin bot setup %s says how)", login, login)
		}
		return token, nil
	}}
}

// you is GitHub as you see it. Only to read: what it writes is yours.
func (w *world) you() *client {
	return &client{api: w.api, http: &http.Client{Timeout: callTimeout}, token: func(ctx context.Context) (string, error) {
		out, err := w.run(ctx, "", "gh", "auth", "token", "--hostname", "github.com")
		token := strings.TrimSpace(out)
		if err != nil || token == "" {
			return "", fmt.Errorf("gh has no login on this machine: gh auth login")
		}
		return token, nil
	}}
}

// viewer is who gh is logged in as: you.
func (w *world) viewer(ctx context.Context) (string, error) {
	out, err := w.run(ctx, "", "gh", "api", "--hostname", "github.com", "user", "--jq", ".login")
	if err != nil {
		return "", err
	}
	login := strings.TrimSpace(out)
	if login == "" {
		return "", fmt.Errorf("gh api user said nothing")
	}
	return login, nil
}

// viewerID is viewer, with GitHub's number: a login can change.
func (w *world) viewerID(ctx context.Context) (id int64, login string, err error) {
	out, err := w.run(ctx, "", "gh", "api", "--hostname", "github.com", "user", "--jq", `"\(.id) \(.login)"`)
	if err != nil {
		return 0, "", err
	}
	if _, err := fmt.Sscan(out, &id, &login); err != nil || id <= 0 {
		return 0, "", errors.New("gh api user did not say who you are")
	}
	return id, login, nil
}

type permission struct {
	push bool
	at   time.Time
}

// mayPush tells whether login may push to the repo. It asks as you: only
// someone who may push can ask. The answer is kept for 10 minutes.
func (w *world) mayPush(ctx context.Context, ownerName, login string) (bool, error) {
	key := strings.ToLower(ownerName + " " + login)
	if p, ok := w.writers[key]; ok && w.now().Sub(p.at) < 10*time.Minute {
		return p.push, nil
	}
	if !loginRe.MatchString(login) {
		return false, nil // an app, like renovate[bot]
	}

	out, err := w.run(ctx, "", "gh", "api", "--hostname", "github.com", "repos/"+ownerName+"/collaborators/"+login+"/permission", "--jq", ".permission")
	if err != nil && !strings.Contains(err.Error(), "HTTP 403") && !strings.Contains(err.Error(), "HTTP 404") {
		return false, err
	}
	level := strings.TrimSpace(out)
	if err != nil {
		level = "" // GitHub will not tell you, now or in a minute: not allowed
	}
	if w.writers == nil {
		w.writers = map[string]permission{}
	}
	p := permission{push: level == "admin" || level == "write", at: w.now()}
	w.writers[key] = p
	return p.push, nil
}

// repo is one repo Hagos knows.
type repo struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Autonomy string `json:"autonomy"` // local, draft, pr, automerge
}

// autonomyLevels are Hagos' autonomy levels, from least to most.
var autonomyLevels = []string{"local", "draft", "pr", "automerge"}

// allows tells whether the repo's autonomy level is level or more. A level
// it does not know allows nothing.
func (r repo) allows(level string) bool {
	have := slices.Index(autonomyLevels, r.Autonomy)
	return have >= 0 && have >= slices.Index(autonomyLevels, level)
}

// repos is the repos Hagos knows with an origin on GitHub, by lower-case
// owner/name. Of two checkouts of one repo, the first gets the work.
func (w *world) repos(ctx context.Context) (map[string]repo, error) {
	out, err := w.run(ctx, "", hagos(), "repos", "-o", "json")
	if err != nil {
		return nil, err
	}
	var r struct {
		Repos []repo `json:"repos"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, fmt.Errorf("hagos repos -o json: %w", err)
	}

	known := map[string]repo{}
	for _, x := range r.Repos {
		gh := strings.ToLower(w.github(ctx, x.Path))
		if _, dup := known[gh]; gh != "" && !dup {
			known[gh] = x
		}
	}
	return known, nil
}

// githubRemote is owner/name in a GitHub remote URL (https or ssh).
var githubRemote = regexp.MustCompile(`^(?:https://(?:[^@/]+@)?github\.com/|(?:ssh://)?git@github\.com[:/])([\w.-]+/[\w.-]+?)(?:\.git)?/?$`)

// github is the checkout's repo on GitHub (owner/name, from origin), or ""
// when it has none. It asks git, not GitHub, and only once per checkout.
func (w *world) github(ctx context.Context, dir string) string {
	if n, ok := w.origins[dir]; ok || dir == "" {
		return n
	}
	out, err := w.run(ctx, dir, "git", "remote", "get-url", "origin")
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

// work is what goes on for an issue or a PR.
type work struct {
	Worktree string // repo/name, with @machine when it is on another one
	Machine  string // the other machine it is on; "" for this one
	State    workState
}

// workState is how far the work is. When more than one worktree has the same
// branch or PR, the highest one wins.
type workState int

const (
	noWork       workState = iota
	offlineEmpty           // no agent ran there when its machine last answered
	stopped                // a worktree with no agent
	queued                 // it waits in the queue
	offline                // an agent ran there when its machine last answered
	running                // a worktree with an agent
)

// better is the work to answer to: on a tie a, the first one.
func better(a, b work) work {
	if b.State > a.State {
		return b
	}
	return a
}

// labelKey is the label on work on an issue, with the issue as its value.
const labelKey = "bot"

// branchKey is the key in works for a branch of the repo gh (owner/name).
func branchKey(gh, branch string) string { return strings.ToLower(gh) + " " + branch }

// works is the issues and PRs (lower-case owner/name#N) that have a worktree
// whose PR is not merged or closed, on any machine, or wait in the queue. Also
// the branches (branchKey), whatever PR Hagos last saw there: it may not know a
// new one yet.
func (w *world) works(ctx context.Context) (map[string]work, error) {
	busy := map[string]work{}
	if err := w.queued(ctx, busy); err != nil {
		return nil, err
	}

	out, err := w.run(ctx, "", hagos(), "list", "-o", "json", "--all", "--fleet")
	if err != nil {
		return nil, err
	}
	var rows []struct {
		Name       string `json:"name"`
		Machine    string `json:"machine"` // "" for this one
		Repo       string `json:"repo"`
		Pane       string `json:"pane"`    // the agent's; "" when none runs
		Offline    bool   `json:"offline"` // the last known row of a machine that does not answer
		Branch     string `json:"branch"`
		GitHub     string `json:"github"`
		IsWorktree bool   `json:"is_worktree"`
		Task       *struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"task"`
		PR *struct {
			Number int    `json:"number"`
			State  string `json:"state"`
		} `json:"pr"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return nil, fmt.Errorf("hagos list -o json: %w", err)
	}
	for _, r := range rows {
		if !r.IsWorktree {
			continue
		}
		// The name alone may be in more repos: Renovate has the same branch
		// names in all of them.
		name := r.Name
		if r.Repo != "" && r.Repo != "-" {
			name = r.Repo + "/" + name
		}
		if r.Machine != "" {
			name += "@" + r.Machine
		}
		w := work{Worktree: name, Machine: r.Machine}
		switch {
		case r.Offline && r.Pane == "":
			w.State = offlineEmpty
		case r.Offline:
			w.State = offline
		case r.Pane == "":
			w.State = stopped
		default:
			w.State = running
		}
		// This machine's rows come first, so they win a tie.
		add := func(key string) { busy[key] = better(busy[key], w) }
		if r.GitHub != "" {
			add(branchKey(r.GitHub, r.Branch))
		}

		if r.PR != nil && (strings.EqualFold(r.PR.State, "merged") || strings.EqualFold(r.PR.State, "closed")) {
			continue
		}
		if r.Task != nil && r.Task.Kind == "github" {
			if key := issueKey(r.Task.ID, r.GitHub); key != "" {
				add(key)
			}
		}
		if r.PR != nil && r.GitHub != "" {
			add(issueKey(fmt.Sprintf("#%d", r.PR.Number), r.GitHub))
		}
	}
	return busy, nil
}

// queued adds the issues and branches that wait in Hagos' queue to busy. One
// that could not start is no work: you may ask again.
func (w *world) queued(ctx context.Context, busy map[string]work) error {
	out, err := w.run(ctx, "", hagos(), "queue", "list", "-o", "json")
	if err != nil {
		return err
	}
	var rows []struct {
		Task    string   `json:"task"`
		Primary string   `json:"primary"`
		Args    []string `json:"args"`
		Failed  string   `json:"failed"`
	}
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		return fmt.Errorf("hagos queue list -o json: %w", err)
	}
	for _, r := range rows {
		if r.Failed != "" {
			continue
		}
		// Work the bot started has a link as its task, and the issue in its label.
		first, _, _ := strings.Cut(r.Task, " ")
		here := w.github(ctx, r.Primary)
		for i, a := range r.Args {
			if i > 0 && r.Args[i-1] == "-b" && here != "" {
				busy[branchKey(here, a)] = work{State: queued}
			}
			if v, ok := strings.CutPrefix(a, labelKey+"="); ok && i > 0 && r.Args[i-1] == "--label" {
				first = v
			}
		}
		if key := issueKey(first, here); key != "" {
			busy[key] = work{State: queued}
		}
	}
	return nil
}

var (
	issueRef  = regexp.MustCompile(`^([\w.-]+/[\w.-]+)?#([0-9]+)$`)
	issueLink = regexp.MustCompile(`^https://github\.com/([\w.-]+/[\w.-]+)/issues/([0-9]+)`)
)

// issueKey is owner/name#N in lower case for an issue as people type it
// (#12, owner/name#12, a link), or "". here is the repo #12 is in.
func issueKey(s, here string) string {
	m := issueRef.FindStringSubmatch(s)
	if m == nil {
		m = issueLink.FindStringSubmatch(s)
	}
	if m == nil || m[1] == "" && here == "" {
		return ""
	}
	return strings.ToLower(firstNonEmpty(m[1], here) + "#" + m[2])
}
