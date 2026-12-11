package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// world is what the plugin reads and changes outside itself: Hagos, git,
// gh and claude. Tests replace run.
type world struct {
	run   func(ctx context.Context, dir, stdin, name string, args ...string) (string, error)
	names map[string]string // owner/name by checkout, as it does not change
}

func newWorld() *world { return &world{run: execRun} }

// execRun runs a program and gives its stdout, or an error with its stderr.
func execRun(ctx context.Context, dir, stdin, name string, args ...string) (string, error) {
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
		return out.String(), fmt.Errorf("%s %s: %s", name, firstWord(args), msg)
	}
	return out.String(), nil
}

func firstWord(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// hagos is the hagos that runs this plugin.
func hagos() string {
	if a := os.Getenv("HAGOS"); a != "" {
		return a
	}
	return "hagos"
}

// repo is one repo Hagos knows: its checkout and its autonomy level.
type repo struct {
	Path     string
	Autonomy string // local, draft, pr, automerge; "" from a Hagos before autonomy, which has no ceiling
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

// repoPaths is each repo Hagos knows, by name.
func (w *world) repoPaths(ctx context.Context) (map[string]repo, error) {
	out, err := w.run(ctx, "", "", hagos(), "repos", "-o", "json")
	if err != nil {
		return nil, err
	}
	var r struct {
		Repos []struct {
			Name     string `json:"name"`
			Path     string `json:"path"`
			Autonomy string `json:"autonomy"`
		} `json:"repos"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, fmt.Errorf("hagos repos -o json: %w (is Hagos older than this plugin? brew upgrade hagos, or make install)", err)
	}
	repos := map[string]repo{}
	for _, x := range r.Repos {
		if _, dup := repos[x.Name]; !dup {
			repos[x.Name] = repo{Path: x.Path, Autonomy: x.Autonomy}
		}
	}
	return repos, nil
}

// nameWithOwner is the repo on GitHub, owner/name.
func (w *world) nameWithOwner(ctx context.Context, dir string) (string, error) {
	if n := w.names[dir]; n != "" {
		return n, nil
	}
	out, err := w.run(ctx, dir, "", "gh", "repo", "view", "--json", "nameWithOwner", "--jq", ".nameWithOwner")
	n := strings.TrimSpace(out)
	if err != nil || n == "" {
		return "", fmt.Errorf("which GitHub repo: %v", firstNonEmpty(fmt.Sprint(err), "gh said nothing"))
	}
	if w.names == nil {
		w.names = map[string]string{}
	}
	w.names[dir] = n
	return n, nil
}

// check is one CI check of a PR: a check run (name, conclusion) or a commit
// status (context, state).
type check struct {
	Name       string `json:"name"`
	Context    string `json:"context"`
	Conclusion string `json:"conclusion"`
	State      string `json:"state"`
}

func (c check) name() string { return firstNonEmpty(c.Name, c.Context) }

// result is how the check ended: "" while it runs.
func (c check) result() string { return firstNonEmpty(c.Conclusion, c.State) }

type login struct {
	Login string `json:"login"`
}

// pr is a Renovate PR as gh pr list gives it.
type pr struct {
	Number         int     `json:"number"`
	HeadRefName    string  `json:"headRefName"`
	HeadRefOid     string  `json:"headRefOid"`
	URL            string  `json:"url"`
	IsDraft        bool    `json:"isDraft"`
	ReviewDecision string  `json:"reviewDecision"`
	Checks         []check `json:"statusCheckRollup"`
	Commits        []struct {
		Authors []login `json:"authors"`
	} `json:"commits"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Comments []prComment `json:"comments"`
}

type prComment struct {
	Author login  `json:"author"`
	Body   string `json:"body"`
}

func (p pr) hasLabel(name string) bool {
	for _, l := range p.Labels {
		if l.Name == name {
			return true
		}
	}
	return false
}

func (w *world) renovatePRs(ctx context.Context, dir, author string) ([]pr, error) {
	out, err := w.run(ctx, dir, "", "gh", "pr", "list", "--author", author, "--state", "open", "--limit", "30",
		"--json", "number,headRefName,headRefOid,url,isDraft,statusCheckRollup,reviewDecision,commits,labels,comments")
	if err != nil {
		return nil, err
	}
	var prs []pr
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return nil, fmt.Errorf("gh pr list: %w", err)
	}
	return prs, nil
}

// reviewPR is a PR that asks you for a review.
type reviewPR struct {
	Number      int    `json:"number"`
	HeadRefName string `json:"headRefName"`
	HeadRefOid  string `json:"headRefOid"`
	URL         string `json:"url"`
	FromFork    bool   `json:"isCrossRepository"`
	Author      login  `json:"author"`
}

// reviewRequests is the open PRs that ask you, not your team, for a review:
// a team request would start an agent for each PR the team is asked on.
func (w *world) reviewRequests(ctx context.Context, dir string) ([]reviewPR, error) {
	out, err := w.run(ctx, dir, "", "gh", "pr", "list", "--state", "open", "--search", "user-review-requested:@me", "--limit", "30",
		"--json", "number,headRefName,headRefOid,url,isCrossRepository,author")
	if err != nil {
		return nil, err
	}
	var prs []reviewPR
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return nil, fmt.Errorf("gh pr list: %w", err)
	}
	return prs, nil
}

// worktreeBranches is the branches checked out in the repo's worktrees.
func (w *world) worktreeBranches(ctx context.Context, dir string) (map[string]bool, error) {
	out, err := w.run(ctx, dir, "", "git", "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	branches := map[string]bool{}
	for line := range strings.SplitSeq(out, "\n") {
		if b, ok := strings.CutPrefix(line, "branch refs/heads/"); ok {
			branches[b] = true
		}
	}
	return branches, nil
}

// approve approves commit sha of PR n in repo gh, with no comment (PR
// comments carry no footer). The review names the commit that was checked,
// and is not sent when the head moved since: then the approval would be for
// code no round looked at. A later round checks the new head.
func (w *world) approve(ctx context.Context, dir, gh string, n int, sha string) error {
	head, err := w.run(ctx, dir, "", "gh", "pr", "view", strconv.Itoa(n), "--json", "headRefOid", "--jq", ".headRefOid")
	if err != nil {
		return err
	}
	if head = strings.TrimSpace(head); head != sha {
		return fmt.Errorf("not approved: the PR moved from %s to %s since it was checked", short(sha), short(head))
	}
	_, err = w.run(ctx, dir, "", "gh", "api", "--method", "POST", "repos/"+gh+"/pulls/"+strconv.Itoa(n)+"/reviews",
		"-f", "event=APPROVE", "-f", "commit_id="+sha)
	return err
}

func (w *world) comment(ctx context.Context, dir string, n int, body string) error {
	_, err := w.run(ctx, dir, body, "gh", "pr", "comment", strconv.Itoa(n), "--body-file", "-")
	return err
}

//go:embed release-notes-prompt.md
var releaseNotesPrompt string

// readTimeout is how long Claude may read one PR's release notes.
const readTimeout = 20 * time.Minute

// readReleaseNotes asks Claude what the release notes in the PR's body mean
// for the code, in a throwaway checkout of the PR's head, so it sees the
// update with any fixes pushed to it. The release notes are other people's
// text, so Claude gets read-only tools.
func (w *world) readReleaseNotes(ctx context.Context, dir, repo string, p pr, domains []string) (string, error) {
	body, err := w.run(ctx, dir, "", "gh", "pr", "view", strconv.Itoa(p.Number), "--json", "body", "--jq", ".body")
	if err != nil {
		return "", err
	}
	if _, err := w.run(ctx, dir, "", "git", "fetch", "--quiet", "origin",
		"+refs/heads/"+p.HeadRefName+":refs/remotes/origin/"+p.HeadRefName); err != nil {
		return "", err
	}
	// In the state folder, not a temp one: a checkout left by a crash is
	// found and removed next time.
	checkout := filepath.Join(stateDir(), "checkouts", strings.ReplaceAll(repo, "/", "-")+"-"+strconv.Itoa(p.Number))
	w.removeCheckout(dir, checkout)
	if err := os.MkdirAll(filepath.Dir(checkout), 0o700); err != nil {
		return "", err
	}
	if _, err := w.run(ctx, dir, "", "git", "worktree", "add", "--quiet", "--detach", checkout, "refs/remotes/origin/"+p.HeadRefName); err != nil {
		return "", err
	}
	defer w.removeCheckout(dir, checkout)
	rctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	return w.run(rctx, checkout, body, "claude", claudeArgs(domains)...)
}

// claudeArgs lets Claude read only the checkout, and fetch only from
// domains: the release notes are other people's text, and could ask it to
// send our code somewhere. In dontAsk mode, what is not allowed is denied.
func claudeArgs(domains []string) []string {
	args := []string{"-p", releaseNotesPrompt, "--model", "opus", "--tools", "Read", "Grep", "Glob", "WebFetch",
		"--allowedTools", "Read(./**)", "Grep(./**)", "Glob(./**)"}
	for _, d := range domains {
		args = append(args, "WebFetch(domain:"+d+")")
	}
	return append(args, "--permission-mode", "dontAsk", "--strict-mcp-config", "--no-session-persistence")
}

// removeCheckout removes a throwaway checkout, also one git no longer knows.
func (w *world) removeCheckout(dir, checkout string) {
	if _, err := os.Stat(checkout); err != nil {
		return
	}
	ctx := context.Background() // also after ctx is done, so nothing is left
	_, _ = w.run(ctx, dir, "", "git", "worktree", "remove", "--force", checkout)
	_ = os.RemoveAll(checkout)
	_, _ = w.run(ctx, dir, "", "git", "worktree", "prune")
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
