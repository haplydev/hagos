package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// world is what the plugin reads outside itself: agentctl, git, gh and
// claude. Tests replace run.
type world struct {
	run func(ctx context.Context, dir, stdin, name string, args ...string) (string, error)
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

// agentctl is the agentctl that runs this plugin.
func agentctl() string {
	if a := os.Getenv("AGENTCTL"); a != "" {
		return a
	}
	return "agentctl"
}

// reviewFinding is one finding, as agentctl review --show -o json and the
// review event give it.
type reviewFinding struct {
	N        int    `json:"n"`
	Title    string `json:"title"`
	Severity string `json:"severity"`
	Where    string `json:"where"`
	Body     string `json:"body"`
}

// review reads the worktree's review file, with the text of each finding,
// through agentctl: the worktree may be on another machine.
func (w *world) review(ctx context.Context, name string) ([]reviewFinding, error) {
	out, err := w.run(ctx, "", "", agentctl(), "review", name, "--show", "-o", "json")
	if err != nil {
		return nil, err
	}
	var r struct {
		Findings []reviewFinding `json:"findings"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, fmt.Errorf("agentctl review --show -o json: %w", err)
	}
	return r.Findings, nil
}

// archived is what agentctl archive show -o json gives of a removed
// worktree (the fields we use).
type archived struct {
	ID     string `json:"id"` // <repo>/<folder>: one per removal
	Repo   string `json:"repo"`
	GitHub string `json:"github"`
	Branch string `json:"branch"`
	Task   *struct {
		Title string `json:"title"`
		Text  string `json:"text"`
	} `json:"task"`
	PR *struct {
		Number int `json:"number"`
	} `json:"pr"`
	YourMessages []struct {
		Text string `json:"text"`
	} `json:"your_messages"`
	Learned string `json:"learned"` // the text of learned.md
}

// errNotArchived is a worktree with no archive: removed by hand, or the
// archive failed. Asking again does not help.
var errNotArchived = errors.New("not in the archive")

// archive reads the archive of a removed worktree (name@machine), through
// agentctl: each machine keeps the archive of what it removed. --all, so
// the repo the watch runs in is not looked in first.
func (w *world) archive(ctx context.Context, name string) (*archived, error) {
	out, err := w.run(ctx, "", "", agentctl(), "archive", "show", name, "--all", "-o", "json")
	if err != nil {
		// What agentctl says when it has no such record, or no longer
		// knows the machine.
		if msg := err.Error(); strings.Contains(msg, "nothing in the archive") || strings.Contains(msg, "no machine called") {
			return nil, fmt.Errorf("%w: %v", errNotArchived, err)
		}
		return nil, err
	}
	var a archived
	if err := json.Unmarshal([]byte(out), &a); err != nil {
		return nil, fmt.Errorf("agentctl archive show -o json: %w", err)
	}
	return &a, nil
}

// ghRepo is owner/name as GitHub writes it, so it is safe in a gh api path.
var ghRepo = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// comment is a PR comment, a review comment on a line, or a review's text.
type comment struct {
	ID   int64 `json:"id"`
	User struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
	Body      string `json:"body"`
	Path      string `json:"path"`
	Line      int    `json:"line"`
	URL       string `json:"html_url"`
	InReplyTo int64  `json:"in_reply_to_id"` // a line comment that answers another
	// Association is what the author is to the repo: OWNER, MEMBER,
	// COLLABORATOR, CONTRIBUTOR, NONE, ...
	Association string `json:"author_association"`
	kind        string // issue, line, review
}

// prComments are the comments on PR n of repo (owner/name), of all three
// kinds, oldest first per kind.
func (w *world) prComments(ctx context.Context, repo string, n int) ([]comment, error) {
	if !ghRepo.MatchString(repo) || n <= 0 {
		return nil, fmt.Errorf("no GitHub PR: %q #%d", repo, n)
	}
	var all []comment
	for _, k := range []struct{ kind, path string }{
		{"issue", fmt.Sprintf("repos/%s/issues/%d/comments", repo, n)},
		{"line", fmt.Sprintf("repos/%s/pulls/%d/comments", repo, n)},
		{"review", fmt.Sprintf("repos/%s/pulls/%d/reviews", repo, n)},
	} {
		out, err := w.run(ctx, "", "", "gh", "api", "--paginate", k.path)
		if err != nil {
			return nil, err
		}
		// --paginate prints one JSON array per page.
		dec := json.NewDecoder(strings.NewReader(out))
		for {
			var page []comment
			if err := dec.Decode(&page); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				return nil, fmt.Errorf("gh api %s: %w", k.path, err)
			}
			for _, c := range page {
				c.kind = k.kind
				all = append(all, c)
			}
		}
	}
	return all, nil
}

type knownRepo struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// localRepo is the name agentctl knows repo by (owner/name on GitHub) on
// this machine, from the origin of each checkout. A repo not found here
// keeps its last part: agentctl looks for it on the other machines.
func (w *world) localRepo(ctx context.Context, repo string) string {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return repo
	}
	out, err := w.run(ctx, "", "", agentctl(), "repos", "-o", "json")
	if err == nil {
		var r struct {
			Repos []knownRepo `json:"repos"`
		}
		_ = json.Unmarshal([]byte(out), &r)
		// The one with the same name first: most often it is that one.
		slices.SortStableFunc(r.Repos, func(a, b knownRepo) int {
			return cmp.Compare(boolInt(!strings.EqualFold(a.Name, name)), boolInt(!strings.EqualFold(b.Name, name)))
		})
		for _, kr := range r.Repos {
			url, err := w.run(ctx, kr.Path, "", "git", "remote", "get-url", "origin")
			if err == nil && strings.EqualFold(githubName(url), owner+"/"+name) {
				return kr.Name
			}
		}
	}
	return name
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// githubName is owner/name of a GitHub remote URL, or "".
func githubName(url string) string {
	url = strings.TrimSuffix(strings.TrimSpace(url), ".git")
	for _, p := range []string{"git@github.com:", "https://github.com/", "ssh://git@github.com/"} {
		if rest, ok := strings.CutPrefix(url, p); ok && ghRepo.MatchString(rest) {
			return rest
		}
	}
	return ""
}

// notify shows a notification here and on the phone, with agentctl notify.
func (w *world) notify(ctx context.Context, title, body string) error {
	data, _ := json.Marshal(map[string]string{"title": title, "body": body})
	_, err := w.run(ctx, "", string(data), agentctl(), "notify")
	return err
}

// ask gives the model prompt with data on stdin, and its answer. No tools,
// no MCP servers, no CLAUDE.md, hooks or plugins, and no session left
// behind: it only reads the data.
func (w *world) ask(ctx context.Context, model, prompt, data string, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return w.run(ctx, "", data, "claude", "-p", prompt,
		"--model", model, "--tools", "", "--strict-mcp-config", "--safe-mode", "--no-session-persistence")
}
