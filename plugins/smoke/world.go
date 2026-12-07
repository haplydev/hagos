package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// world is what the plugin reads and runs outside itself: agentctl, git,
// the browser and the repo's command. Tests replace the funcs.
type world struct {
	run func(ctx context.Context, dir, name string, args ...string) (string, error)
	now func() time.Time
	// browse opens each URL in the browser bin, with its screenshot in
	// dir, and says what it saw. Errors that match ignore are left out.
	browse func(ctx context.Context, bin string, urls []string, dir string, ignore []*regexp.Regexp) ([]pageResult, error)
	// command runs a check's command in dir with env, and gives its
	// output and exit code.
	command func(ctx context.Context, dir, command string, env []string) commandResult
	// home is the user's home, where it looks for Playwright's browsers.
	home string
	// lookPath finds a program on the PATH.
	lookPath func(string) (string, error)
}

func newWorld() *world {
	home, _ := os.UserHomeDir()
	return &world{run: execRun, now: time.Now, browse: browse, command: runCommand, home: home, lookPath: exec.LookPath}
}

// callTimeout is how long one call to agentctl or git may take.
const callTimeout = 60 * time.Second

func execRun(ctx context.Context, dir, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return out.String(), fmt.Errorf("%s %s: %s", filepath.Base(name), strings.Join(args[:min(len(args), 1)], " "), oneLine(msg, 300))
	}
	return out.String(), nil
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
	Name   string `json:"name"` // the folder name
	Path   string `json:"path"` // its main checkout
	GitHub string `json:"-"`    // owner/name, or "" when origin is not on GitHub
}

// repos are the repos agentctl finds, with their GitHub names.
func (w *world) repos(ctx context.Context) ([]repo, error) {
	out, err := w.run(ctx, "", agentctl(), "repos", "-o", "json")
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
		url, _ := w.run(ctx, rp.Path, "git", "remote", "get-url", "origin")
		rp.GitHub = githubName(strings.TrimSpace(url))
		repos = append(repos, rp)
	}
	return repos, nil
}

// localRepo is the checkout of the GitHub repo name.
func localRepo(repos []repo, name string) (repo, bool) {
	for _, r := range repos {
		if r.GitHub != "" && strings.EqualFold(r.GitHub, name) {
			return r, true
		}
	}
	return repo{}, false
}

var githubURL = regexp.MustCompile(`^(?:https?://|ssh://)?(?:[^@/]+@)?github\.com[:/]([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?/?$`)

func githubName(url string) string {
	m := githubURL.FindStringSubmatch(url)
	if m == nil {
		return ""
	}
	return m[1] + "/" + m[2]
}

// findBrowser is the Chrome to use: the one in the config, else Google
// Chrome, Chromium, Playwright's newest, or one on the PATH.
func (w *world) findBrowser(configured string) (string, error) {
	if configured != "" {
		if p, err := w.lookPath(configured); err == nil {
			return p, nil
		}
		return "", fmt.Errorf("browser %q is no program", configured)
	}
	cands := []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		filepath.Join(w.home, "Applications/Google Chrome.app/Contents/MacOS/Google Chrome"),
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
	}
	// Playwright's browsers (npx playwright install), the newest first.
	for _, pattern := range []string{
		"Library/Caches/ms-playwright/chromium_headless_shell-*/chrome-headless-shell-*/chrome-headless-shell",
		"Library/Caches/ms-playwright/chromium-*/chrome-mac*/Chromium.app/Contents/MacOS/Chromium",
		".cache/ms-playwright/chromium_headless_shell-*/chrome-headless-shell-*/chrome-headless-shell",
		".cache/ms-playwright/chromium-*/chrome-linux*/chrome",
	} {
		found, _ := filepath.Glob(filepath.Join(w.home, pattern))
		slices.SortFunc(found, func(a, b string) int { return playwrightBuild(b) - playwrightBuild(a) })
		cands = append(cands, found...)
	}
	for _, c := range cands {
		if info, err := os.Stat(c); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return c, nil
		}
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome-headless-shell"} {
		if p, err := w.lookPath(name); err == nil {
			return p, nil
		}
	}
	return "", errors.New("found no Chrome or Chromium")
}

var buildRe = regexp.MustCompile(`ms-playwright/[a-z_]+-([0-9]+)/`)

// playwrightBuild is the number in chromium-1255, for the newest first.
func playwrightBuild(path string) int {
	m := buildRe.FindStringSubmatch(filepath.ToSlash(path))
	if m == nil {
		return 0
	}
	n := 0
	fmt.Sscanf(m[1], "%d", &n)
	return n
}

// tryBrowser starts the browser once, to know it works.
func (w *world) tryBrowser(ctx context.Context, bin string) error {
	_, err := w.browse(ctx, bin, nil, "", nil)
	return err
}

// browse is the real browse: one Chrome for all the pages, a new tab for
// each.
func browse(ctx context.Context, bin string, urls []string, dir string, ignore []*regexp.Regexp) ([]pageResult, error) {
	b, err := launch(ctx, bin)
	if err != nil {
		return nil, err
	}
	defer b.close()
	var res []pageResult
	for i, u := range urls {
		shot := ""
		if dir != "" {
			shot = filepath.Join(dir, fmt.Sprintf("%d.jpg", i+1))
		}
		res = append(res, b.visit(ctx, u, shot, ignore))
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
	}
	return res, nil
}

// commandTimeout is how long the command may run.
const commandTimeout = 10 * time.Minute

// outputMax is how much of the command's output a check keeps: the end,
// where test runners say what failed.
const outputMax = 6000

// runCommand runs command with sh in dir. It gets its own process group, so
// a timeout stops the browsers a test runner started too.
func runCommand(ctx context.Context, dir, command string, env []string) commandResult {
	res := commandResult{Command: command}
	start := time.Now()
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	tail := &tailWriter{n: outputMax}
	cmd.Stdout, cmd.Stderr = tail, tail
	if err := cmd.Start(); err != nil {
		res.Problem = "did not start: " + err.Error()
		return res
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	var err error
	select {
	case err = <-waited:
	case <-ctx.Done():
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		err = <-waited
		res.Problem = fmt.Sprintf("did not end in %s", commandTimeout)
		if ctx.Err() != context.DeadlineExceeded {
			res.Problem = "stopped"
		}
	}
	res.Took = time.Since(start).Round(time.Second).String()
	res.Output = tail.String()
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			res.Exit = exit.ExitCode()
		} else {
			res.Exit = -1
		}
		if res.Problem == "" {
			res.Problem = fmt.Sprintf("ended with exit code %d", res.Exit)
		}
	}
	return res
}

// tailWriter keeps the last n bytes written to it.
type tailWriter struct {
	buf []byte
	n   int
}

func (t *tailWriter) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > 2*t.n {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-t.n:]...)
	}
	return len(p), nil
}

func (t *tailWriter) String() string {
	b := t.buf
	if len(b) > t.n {
		b = b[len(b)-t.n:]
		for len(b) > 0 && !utf8.RuneStart(b[0]) {
			b = b[1:]
		}
	}
	return strings.ToValidUTF8(string(b), "?")
}

// oneLine puts other people's text on one line, with no control
// characters (ESC could carry terminal escape sequences), at most n bytes.
func oneLine(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return cut(s, n) + "…"
	}
	return s
}

// cut is s cut to at most n bytes, on a rune.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func short(sha string) string { return cut(sha, 7) }

func lower(s string) string { return strings.ToLower(s) }
