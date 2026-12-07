package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// world is what the plugin reads outside itself: agentctl, git, tar and
// claude. Tests replace them.
type world struct {
	run func(ctx context.Context, dir, stdin, name string, args ...string) (string, error)
	// extract writes the files of commit sha of the repo at path to dir.
	extract func(ctx context.Context, path, sha, dir string) error
	// spawn runs this plugin with args in the background.
	spawn func(args []string) error
	now   func() time.Time
}

func newWorld() *world {
	return &world{run: execRun, extract: gitArchive, spawn: spawnSelf, now: time.Now}
}

// execRun runs a program and gives its stdout, or an error with its stderr.
func execRun(ctx context.Context, dir, stdin, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if ctx.Err() != nil {
			msg = "took too long"
		} else if msg == "" {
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

// gitArchive writes the tracked files of sha to dir: git archive into tar.
// Nothing in the repo changes (no worktree, no index).
func gitArchive(ctx context.Context, path, sha, dir string) error {
	archive := exec.CommandContext(ctx, "git", "-C", path, "archive", "--format=tar", sha)
	untar := exec.CommandContext(ctx, "tar", "-x", "-f", "-", "-C", dir)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		return err
	}
	untar.Stdin = pipe
	var aerr, terr bytes.Buffer
	archive.Stderr, untar.Stderr = &aerr, &terr
	if err := untar.Start(); err != nil {
		return fmt.Errorf("tar: %w", err)
	}
	if err := archive.Run(); err != nil {
		_ = untar.Wait()
		return fmt.Errorf("git archive: %s", orElse(strings.TrimSpace(aerr.String()), err.Error()))
	}
	if err := untar.Wait(); err != nil {
		return fmt.Errorf("tar: %s", orElse(strings.TrimSpace(terr.String()), err.Error()))
	}
	return nil
}

func orElse(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// agentctl is the agentctl that runs this plugin.
func agentctl() string {
	if a := os.Getenv("AGENTCTL"); a != "" {
		return a
	}
	return "agentctl"
}

// repo is one repo agentctl knows.
type repo struct {
	Name   string `json:"name"`             // the folder name
	Path   string `json:"path"`             // its main checkout
	GitHub string `json:"github,omitempty"` // owner/name, or "" when origin is not on GitHub
}

// repos are the repos agentctl finds, with their GitHub names.
func (w *world) repos(ctx context.Context) ([]repo, error) {
	out, err := w.run(ctx, "", "", agentctl(), "repos", "-o", "json")
	if err != nil {
		return nil, err
	}
	var r struct {
		Repos []repo `json:"repos"`
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, fmt.Errorf("agentctl repos -o json: %w", err)
	}
	var repos []repo
	for _, rp := range r.Repos {
		if rp.Name == "" || rp.Path == "" {
			continue
		}
		url, _ := w.run(ctx, rp.Path, "", "git", "remote", "get-url", "origin")
		rp.GitHub = githubName(strings.TrimSpace(url))
		repos = append(repos, rp)
	}
	return repos, nil
}

var githubURL = regexp.MustCompile(`^(?:https?://|ssh://)?(?:[^@/]+@)?github\.com[:/]([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?/?$`)

// githubName is owner/name of a GitHub remote URL, or "".
func githubName(url string) string {
	m := githubURL.FindStringSubmatch(url)
	if m == nil {
		return ""
	}
	return m[1] + "/" + m[2]
}

// head is the commit the wiki and the answers read: origin's default
// branch, or HEAD of the checkout when there is no origin/HEAD. label says
// which, like origin/main.
func (w *world) head(ctx context.Context, path string) (sha, label string, err error) {
	for _, ref := range []string{"refs/remotes/origin/HEAD", "HEAD"} {
		out, err := w.run(ctx, path, "", "git", "rev-parse", "--verify", "--quiet", ref+"^{commit}")
		if sha = strings.TrimSpace(out); err == nil && shaRe.MatchString(sha) {
			label, _ = w.run(ctx, path, "", "git", "rev-parse", "--abbrev-ref", ref)
			return sha, orElse(strings.TrimSpace(label), "HEAD"), nil
		}
	}
	return "", "", errors.New("no commit to read (an empty repo?)")
}

var shaRe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// fetchTimeout keeps a fetch that hangs (network, a prompt) from holding
// the watch.
const fetchTimeout = 2 * time.Minute

// fetch gets origin's new commits, so a wiki made after a merge has them.
// The main checkout itself is left as it is.
func (w *world) fetch(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	_, err := w.run(ctx, path, "", "git", "fetch", "--quiet", "origin")
	return err
}

// commitsSince are the subjects of the commits from old to sha, newest
// first, at most 50: what changed since the last wiki.
func (w *world) commitsSince(ctx context.Context, path, old, sha string) string {
	if old == "" || old == sha || !shaRe.MatchString(old) {
		return ""
	}
	out, err := w.run(ctx, path, "", "git", "log", "--format=%h %s", "--max-count=50", old+".."+sha)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// readOnly are claude's flags for an agent that only reads: Read, Grep and
// Glob in its folders and nothing else, no MCP servers, nothing that asks,
// and no session left behind. --restricted keeps the file tools inside the
// folders and leaves out the user's and the repo's settings (and hooks).
func readOnly(model string, dirs []string) []string {
	args := []string{"--model", model, "--tools", "Read,Grep,Glob", "--restricted", "--strict-mcp-config",
		"--permission-mode", "dontAsk", "--no-session-persistence"}
	for _, d := range dirs {
		args = append(args, "--add-dir", d)
	}
	return args
}

// agent runs a read-only claude in dir (and dirs), with prompt and data
// as JSON on stdin. It gives what claude said.
func (w *world) agent(ctx context.Context, model, dir string, dirs []string, prompt string, data any, timeout time.Duration) (string, error) {
	in, _ := json.MarshalIndent(data, "", "  ")
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := w.run(ctx, dir, string(in), "claude", append([]string{"-p", prompt}, readOnly(model, dirs)...)...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// model runs claude with no tools at all: it only reads the JSON on stdin.
func (w *world) model(ctx context.Context, model, prompt string, data any, timeout time.Duration) (string, error) {
	in, _ := json.MarshalIndent(data, "", "  ")
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := w.run(ctx, os.TempDir(), string(in), "claude", "-p", prompt,
		"--model", model, "--tools", "", "--strict-mcp-config", "--safe-mode", "--no-session-persistence")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// readHead is the start of a file, or "".
func readHead(path string, n int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, int64(n)))
	return string(b)
}
