package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"text/tabwriter"
	"time"
)

// DigestConfig is [digest]: each morning the watch service sends you a
// summary of what changed in your repos since the last one.
type DigestConfig struct {
	At      []string `toml:"at,omitempty"`      // times of day (default ["07:00"])
	Days    []string `toml:"days,omitempty"`    // the days it is sent (default: every day)
	Repos   []string `toml:"repos,omitempty"`   // only these repos (default: every repo agentctl finds)
	Harness string   `toml:"harness,omitempty"` // claude-code or antigravity (default: the configured harness, else whichever is installed)
	Model   string   `toml:"model,omitempty"`   // the model that writes it (default sonnet for Claude, agy's default for Antigravity)
}

func (d DigestConfig) check() error {
	return d.schedule().check()
}

// schedule is the digest's times as a loop's, so it runs on the same rules.
func (d DigestConfig) schedule() LoopConfig {
	at := d.At
	if len(at) == 0 {
		at = []string{"07:00"}
	}
	return LoopConfig{At: at, Days: d.Days}
}

func (d DigestConfig) model() string { return firstNonEmpty(d.Model, "sonnet") }

// digestState is what the watch service remembers between digests.
type digestState struct {
	Last  time.Time         `json:"last"`  // when the last digest was made (or [digest] first seen)
	Heads map[string]string `json:"heads"` // repo path: the commit the last digest went up to
}

func digestStateFile() string { return filepath.Join(stateDir(), "digest.json") }
func digestDir() string       { return filepath.Join(stateDir(), "digests") }

func loadDigestState() digestState {
	var st digestState
	if data, err := os.ReadFile(digestStateFile()); err == nil {
		_ = json.Unmarshal(data, &st)
	}
	if st.Heads == nil {
		st.Heads = map[string]string{}
	}
	return st
}

func saveDigestState(st digestState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(stateDir(), 0o755); err != nil {
		return err
	}
	tmp := digestStateFile() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, digestStateFile())
}

// repoChanges is what landed on one repo's default branch.
type repoChanges struct {
	Name    string
	Path    string
	Slug    string // owner/name on GitHub, or ""
	Ref     string // origin/main, or HEAD for a repo without origin
	Head    string // the commit Ref is at now
	Commits []digestCommit
	Stat    string // git diff --shortstat
	Err     string // why it could not be read
}

type digestCommit struct {
	Hash, Author, Subject, Body string
	Files                       []fileChange // what it changed (a merge: against its first parent)
}

// fileChange is one file of a commit, from git log --numstat.
type fileChange struct {
	Path           string
	Added, Deleted int
	Binary         bool
}

func (f fileChange) String() string {
	switch {
	case f.Binary:
		return f.Path + " (binary)"
	case f.Deleted == 0:
		return fmt.Sprintf("%s +%d", f.Path, f.Added)
	case f.Added == 0:
		return fmt.Sprintf("%s -%d", f.Path, f.Deleted)
	}
	return fmt.Sprintf("%s +%d -%d", f.Path, f.Added, f.Deleted)
}

// parseNumstat reads the lines git log --numstat writes for one commit.
func parseNumstat(s string) []fileChange {
	var files []fileChange
	for line := range strings.SplitSeq(s, "\n") {
		f := strings.SplitN(strings.TrimSpace(line), "\t", 3)
		if len(f) != 3 {
			continue
		}
		fc := fileChange{Path: f[2]}
		if f[0] == "-" {
			fc.Binary = true
		} else {
			fc.Added, _ = strconv.Atoi(f[0])
			fc.Deleted, _ = strconv.Atoi(f[1])
		}
		files = append(files, fc)
	}
	return files
}

// gitTimeout keeps a fetch that hangs (network, a prompt) from stopping the digest.
const gitTimeout = 2 * time.Minute

func gitCtx(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.WaitDelay = 5 * time.Second // the kill stops git, not an ssh it started that holds the output
	out, err := cmd.CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		return s, fmt.Errorf("git %s: %s", strings.Join(args, " "), firstNonEmpty(s, err.Error()))
	}
	return s, nil
}

// digestRepos are the repos the digest looks at.
func digestRepos(cfg Config) []knownRepo {
	repos := knownRepos(cfg)
	if want := cfg.Digest.Repos; len(want) > 0 {
		repos = slices.DeleteFunc(repos, func(r knownRepo) bool { return !slices.Contains(want, r.Name) })
	}
	return repos
}

// maxDigestCommits is how many commits of one repo the summary is made from.
const maxDigestCommits = 60

// repoChangesSince fetches origin and reads the commits on its default branch
// after head (the last digest's), or after since when there is no head.
func repoChangesSince(r knownRepo, head string, since time.Time, fetch bool) repoChanges {
	rc := repoChanges{Name: r.Name, Path: r.Path, Ref: "HEAD"}
	if origin, err := git(r.Path, "remote", "get-url", "origin"); err == nil {
		rc.Slug = githubSlug(origin)
		if fetch {
			if out, err := gitCtx(r.Path, "fetch", "--quiet", "origin"); err != nil {
				rc.Err = firstLine(firstNonEmpty(out, err.Error())) // still report what we have
			}
		}
		if ref, err := git(r.Path, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
			rc.Ref = ref
		}
	}
	h, err := git(r.Path, "rev-parse", "--verify", "--quiet", rc.Ref+"^{commit}")
	if err != nil {
		return rc // an empty repo
	}
	rc.Head = h
	if head == h {
		return rc
	}
	// The old head can be gone (a force push): then go by time.
	rangeArgs := []string{"--since=" + strconv.FormatInt(since.Unix(), 10), rc.Ref}
	if head != "" {
		if _, err := git(r.Path, "merge-base", "--is-ancestor", head, h); err == nil {
			rangeArgs = []string{head + ".." + h}
		}
	}
	// First parent: a merged PR is one change, not every commit in it. That
	// also makes --numstat show a merge's files against its first parent.
	out, err := git(r.Path, append([]string{"log", "--first-parent", "--numstat", "-n", strconv.Itoa(maxDigestCommits),
		"--format=%x1e%h%x1f%an%x1f%s%x1f%b%x1f"}, rangeArgs...)...)
	if err != nil {
		rc.Err = err.Error()
		return rc
	}
	for rec := range strings.SplitSeq(out, "\x1e") {
		f := strings.SplitN(strings.TrimSpace(rec), "\x1f", 5)
		if len(f) < 5 {
			continue
		}
		rc.Commits = append(rc.Commits, digestCommit{Hash: f[0], Author: f[1], Subject: f[2],
			Body: strings.TrimSpace(f[3]), Files: parseNumstat(f[4])})
	}
	if len(rc.Commits) > 0 {
		oldest := rc.Commits[len(rc.Commits)-1].Hash
		if stat, err := git(r.Path, "diff", "--shortstat", oldest+"^", h); err == nil {
			rc.Stat = stat
		}
	}
	return rc
}

// hasMyCommits is true when you (git user.name or user.email in the repo)
// made a commit on its default branch, or when that cannot be told.
func hasMyCommits(rc repoChanges) bool {
	name, _ := git(rc.Path, "config", "user.name")
	email, _ := git(rc.Path, "config", "user.email")
	if name == "" && email == "" {
		return true
	}
	args := []string{"log", "-1", "--format=%h", "--fixed-strings"}
	for _, who := range []string{name, email} {
		if who != "" {
			args = append(args, "--author="+who)
		}
	}
	out, err := git(rc.Path, append(args, rc.Ref)...)
	return err != nil || out != ""
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}

// digest is one summary, ready to send.
type digest struct {
	Since   time.Time
	Changes []repoChanges // only repos with commits or errors
	Heads   map[string]string
	Text    string     // the summary (Claude's, or the plain commit list)
	PRs     []digestPR // the merged PRs, with the attachments in their descriptions
}

func (d digest) commits() int {
	n := 0
	for _, rc := range d.Changes {
		n += len(rc.Commits)
	}
	return n
}

func (d digest) repos() int {
	n := 0
	for _, rc := range d.Changes {
		if len(rc.Commits) > 0 {
			n++
		}
	}
	return n
}

// title is the notification title: "12 changes in 3 repos".
func (d digest) title() string {
	return fmt.Sprintf("%s in %s", plural(d.commits(), "change"), plural(d.repos(), "repo"))
}

// makeDigest reads what changed in every repo since the last digest and
// writes the summary. With mediaDir, it downloads the attachments of the
// PRs there while Claude writes; otherwise it saves nothing.
func makeDigest(cfg Config, st digestState, fetch bool, mediaDir string) digest {
	d := digest{Since: st.Last, Heads: map[string]string{}}
	if d.Since.IsZero() {
		d.Since = time.Now().Add(-24 * time.Hour)
	}
	repos := digestRepos(cfg)
	all := make([]repoChanges, len(repos))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8) // fetch a few at a time
	for i, r := range repos {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			rc := repoChangesSince(r, st.Heads[r.Path], d.Since, fetch)
			// Without a repos list, only your own repos: not the ones you cloned to read.
			if len(cfg.Digest.Repos) == 0 && (len(rc.Commits) > 0 || rc.Err != "") && !hasMyCommits(rc) {
				rc.Commits, rc.Err = nil, ""
			}
			all[i] = rc
		})
	}
	wg.Wait()
	for i, rc := range all {
		if rc.Head != "" {
			d.Heads[rc.Path] = rc.Head
		} else if h, ok := st.Heads[repos[i].Path]; ok {
			d.Heads[repos[i].Path] = h
		}
		if len(rc.Commits) > 0 || rc.Err != "" {
			d.Changes = append(d.Changes, rc)
		}
	}
	if d.commits() == 0 {
		return d
	}
	d.PRs = digestPRs(d.Changes)
	// The links GitHub signed last minutes, and Claude can take that long.
	var downloads sync.WaitGroup
	if mediaDir != "" && d.mediaCount() > 0 {
		if err := os.MkdirAll(mediaDir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "digest: %v\n", err)
		} else {
			downloads.Go(func() { downloadMedia(d.PRs, mediaDir) })
		}
	}
	text := plainDigest(d)
	if out, err := writeDigest(cfg, d); err == nil && strings.TrimSpace(out) != "" {
		text = strings.TrimSpace(out)
	} else if err != nil {
		fmt.Fprintf(os.Stderr, "digest: %v\n", err)
	}
	downloads.Wait()
	d.Text = text
	return d
}

// plainDigest lists the commits, in Markdown, for when Claude cannot write
// the summary.
func plainDigest(d digest) string {
	var b strings.Builder
	for _, rc := range d.Changes {
		if len(rc.Commits) == 0 {
			continue
		}
		fmt.Fprintf(&b, "## %s (%s)\n\n", rc.Name, plural(len(rc.Commits), "commit"))
		for _, c := range rc.Commits {
			fmt.Fprintf(&b, "- %s (%s)\n", c.Subject, c.Author)
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

// digestPrompt gives Claude the commits and asks for a summary in
// Markdown. With details, it also gets the commit messages, the files they
// changed and the descriptions of the merged PRs.
func digestPrompt(d digest, me string, details bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, `Write my morning summary of what changed in my git repos since %s. Below is what landed on each repo's main branch: the commits, with their messages, the files they changed and, for merged PRs, the PR description.

Write it in Markdown, like this:

**One short line that sums it all up.**

## <repo name, exactly as given below>

- **<Topic>**: what exactly changed or was added, and why it matters. (#41)

Rules:
- Under each repo, 1 to 6 bullets. Group commits by topic, do not list them one by one.
- Each bullet starts with its topic in bold, then 1 to 3 short sentences with the details: new commands, flags, settings, screens and files, what a fix fixes, what now works that did not before. Read the PR descriptions and the file lists for this, not only the titles.
- Put names of commands, flags, settings and files in backticks.
- End the bullet with the PR numbers it is about, like (#41), when there are some.
- Leave out small chores (typos, dependency bumps) unless that is all there is.
- Say who did it when it was not me (I am %s).
- No links, tables, images, or headings other than the repo names. At most about 50 lines.
- Write in English, with short, simple words. Answer with only the summary.

`, d.Since.Format("Mon 2 Jan 15:04"), firstNonEmpty(me, "the repo owner"))
	// By index, and only the fields nobody writes: makeDigest downloads the
	// attachments at the same time, and that sets each PR's Files.
	prBodies := map[string]string{}
	for i := range d.PRs {
		prBodies[d.PRs[i].Repo+"#"+strconv.Itoa(d.PRs[i].Number)] = d.PRs[i].Body
	}
	for _, rc := range d.Changes {
		if len(rc.Commits) == 0 {
			continue
		}
		fmt.Fprintf(&b, "## %s (%s", rc.Name, rc.Ref)
		if rc.Stat != "" {
			fmt.Fprintf(&b, "; %s", rc.Stat)
		}
		b.WriteString(")\n")
		for _, c := range rc.Commits {
			fmt.Fprintf(&b, "* %s %s (%s)\n", c.Hash, c.Subject, c.Author)
			if !details {
				continue
			}
			if files := fileList(c.Files, maxPromptFiles); files != "" {
				b.WriteString(indent("Files: " + files))
				b.WriteString("\n")
			}
			if body := trimBody(c.Body, 600); body != "" {
				b.WriteString(indent(body))
				b.WriteString("\n")
			}
			if body, ok := prBodies[rc.Name+"#"+strconv.Itoa(prNumber(c.Subject))]; ok {
				if body := trimBody(prText(body), 1500); body != "" {
					b.WriteString(indent("PR description:\n" + body))
					b.WriteString("\n")
				}
			}
		}
		if len(rc.Commits) == maxDigestCommits {
			fmt.Fprintf(&b, "(only the newest %d commits)\n", maxDigestCommits)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// maxPromptFiles is how many files of one commit the prompt names.
const maxPromptFiles = 20

// fileList is "a.go +3 -1, b.go +10", with at most n files.
func fileList(files []fileChange, n int) string {
	var parts []string
	for i, f := range files {
		if i == n {
			parts = append(parts, fmt.Sprintf("and %d more", len(files)-n))
			break
		}
		parts = append(parts, f.String())
	}
	return strings.Join(parts, ", ")
}

// prNoise is what a PR description has that tells Claude nothing: HTML
// comments, pictures, videos and links to attachments.
var prNoise = regexp.MustCompile(`(?s)<!--.*?-->|!\[[^\]]*\]\([^)]*\)|<(?:img|video)\b[^>]*>(?:</video>)?|https://(?:github\.com/user-attachments|[\w-]+\.githubusercontent\.com)/\S+`)

// prText is a PR description without the noise.
func prText(body string) string {
	body = prNoise.ReplaceAllString(body, "")
	var keep []string
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimRight(line, " \t\r")
		if line == "" && len(keep) > 0 && keep[len(keep)-1] == "" {
			continue
		}
		keep = append(keep, line)
	}
	return strings.TrimSpace(strings.Join(keep, "\n"))
}

// trimBody keeps the start of a commit message body, without trailers.
func trimBody(body string, n int) string {
	var keep []string
	for line := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(line, "Co-Authored-By:") || strings.HasPrefix(line, "Signed-off-by:") {
			continue
		}
		keep = append(keep, line)
	}
	body = strings.TrimSpace(strings.Join(keep, "\n"))
	if len(body) > n {
		body = strings.TrimSpace(body[:n]) + " …"
	}
	return body
}

// writeDigest asks Claude or Antigravity to write the summary.
func writeDigest(cfg Config, d digest) (string, error) {
	kind := ""
	if cfg.Digest != nil && cfg.Digest.Harness != "" {
		kind = harnessKind(cfg.Digest.Harness)
	}
	if kind == "" {
		kind = helperHarness(cfg)
	}
	switch kind {
	case "agy":
		return agyDigest(cfg.Digest.Model, d)
	case "claude":
		return claudeDigest(cfg.Digest.model(), d)
	case "":
		return "", errors.New("claude or agy is not on PATH, so the digest lists the commits")
	default:
		return "", fmt.Errorf("digest.harness %q is not supported (use claude-code or antigravity)", cfg.Digest.Harness)
	}
}

// agyDigest asks Antigravity to write the summary. agy takes -p as an
// argument (not stdin), so the prompt is kept well below Linux's 128 KB
// per-argument limit.
func agyDigest(model string, d digest) (string, error) {
	if _, err := exec.LookPath("agy"); err != nil {
		return "", errors.New("agy is not on PATH, so the digest lists the commits")
	}
	me, _ := git(".", "config", "--global", "user.name")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	dir := stateDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return askAgy(ctx, dir, fitPromptLimit(d, me, maxAgyPromptBytes), true, model, nil)
}

// claudeDigest asks Claude, without tools, to write the summary.
func claudeDigest(model string, d digest) (string, error) {
	if _, err := exec.LookPath("claude"); err != nil {
		return "", errors.New("claude is not on PATH, so the digest lists the commits")
	}
	me, _ := git(".", "config", "--global", "user.name")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	// On stdin: a week of commits can be more than one argument may hold.
	cmd := exec.CommandContext(ctx, "claude", "-p",
		"--model", model, "--output-format", "json", "--tools", "", "--no-session-persistence")
	cmd.Stdin = strings.NewReader(fitPrompt(d, me))
	// Not in a repo, so no project instructions come along. The user's own
	// ~/.claude/CLAUDE.md still does, and can change the language: that is
	// why the prompt asks for English.
	cmd.Dir = stateDir()
	if err := os.MkdirAll(cmd.Dir, 0o755); err != nil {
		return "", err
	}
	out, err := cmd.Output()
	return claudeResult(cmd.Dir, out, err)
}

// maxPromptBytes keeps the prompt well inside the model's context.
const (
	maxPromptBytes    = 200_000
	maxAgyPromptBytes = 100_000
)

// fitPrompt is the prompt, without the details when it is too long, and
// cut at a line end when even that is too long.
func fitPrompt(d digest, me string) string {
	return fitPromptLimit(d, me, maxPromptBytes)
}

func fitPromptLimit(d digest, me string, limit int) string {
	p := digestPrompt(d, me, true)
	if len(p) <= limit {
		return p
	}
	p = digestPrompt(d, me, false)
	if len(p) <= limit {
		return p
	}
	cut := strings.LastIndex(p[:limit], "\n")
	return p[:cut+1] + "(the rest is cut: too many commits)\n"
}

// pushLimit keeps the text inside what a web push may carry (about 4 KB).
const pushLimit = 2500

// shorten cuts text at a line end to at most n bytes.
func shorten(text string, n int) string {
	if len(text) <= n {
		return text
	}
	cut := strings.LastIndex(text[:n], "\n")
	if cut <= 0 {
		cut = n
	}
	return strings.TrimSpace(text[:cut]) + "\n… (agentctl digest shows all of it)"
}

// fullText is the saved digest: the summary, then any repo that could not be read.
func (d digest) fullText(now time.Time) string {
	return d.head(now) + "\n\n" + d.body() + d.attachments("agentctl digest open")
}

// attachments says how many pictures and videos from the PRs the page has,
// and how to see them, or "".
func (d digest) attachments(how string) string {
	files, prs := 0, 0
	for _, pr := range d.PRs {
		if len(pr.Files) > 0 {
			files += len(pr.Files)
			prs++
		}
	}
	if files == 0 {
		return ""
	}
	return fmt.Sprintf("\n%s from %s: %s\n", plural(files, "attachment"), plural(prs, "PR"), how)
}

// head is the digest's first line: when, how much, and since when.
func (d digest) head(now time.Time) string {
	return fmt.Sprintf("%s, %s (since %s)", now.Format("Mon 2 Jan 15:04"), d.title(), d.Since.Format("Mon 2 Jan 15:04"))
}

// body is the summary, then the repos that could not be fetched.
func (d digest) body() string {
	var b strings.Builder
	b.WriteString(d.Text)
	b.WriteString("\n")
	head := "\n**Could not fetch these, so they show what was there already:**\n\n"
	for _, rc := range d.Changes {
		if rc.Err != "" {
			fmt.Fprintf(&b, "%s- %s: %s\n", head, rc.Name, rc.Err)
			head = ""
		}
	}
	return b.String()
}

// keepDigests is how many old digests stay in the digests folder.
const keepDigests = 30

// digestStamp names one digest: <stamp>.md is its text, and the folder
// <stamp>/ its page with the PRs' attachments.
func digestStamp(now time.Time) string { return now.Format("2006-01-02-1504") }

var digestStampRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-\d{4}$`)

// digestFolder is where the digest made at now keeps its page and the PRs'
// attachments.
func digestFolder(now time.Time) string { return filepath.Join(digestDir(), digestStamp(now)) }

// saveDigest writes the digest's text and its page, next to the PRs'
// attachments (makeDigest downloaded them), and removes the oldest digests.
// It returns the page's path.
func saveDigest(now time.Time, d *digest) (string, error) {
	dir := digestFolder(now)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// The facts of the first line as fields, for digest list -o json.
	// The .md comes last and whole: the watch service sends the digest
	// event when it sees that file, and reads the rest then.
	info := digestInfo{ID: digestStamp(now), At: now, Since: d.Since, Changes: d.commits(), Repos: d.repos(), Title: d.title()}
	if data, err := json.Marshal(info); err == nil {
		_ = os.WriteFile(filepath.Join(dir, digestInfoFile), append(data, '\n'), 0o644)
	}
	page := filepath.Join(dir, "index.html")
	if err := os.WriteFile(page, []byte(digestPage(d.head(now), d.body(), d.PRs)), 0o644); err != nil {
		_ = os.RemoveAll(dir) // without the .md, pruning would never find it
		return "", err
	}
	if err := writeFileAtomic(dir+".md", []byte(d.fullText(now)), 0o644); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	files := digestFiles()
	for _, f := range files[:max(0, len(files)-keepDigests)] {
		_ = os.Remove(f)
		_ = os.RemoveAll(strings.TrimSuffix(f, ".md"))
	}
	return page, nil
}

// digestInfo is one saved digest, as digest list and digest show -o json
// print it and the digest event sends it.
type digestInfo struct {
	ID      string    `json:"id"` // what digest show takes: 2026-11-20-0700
	At      time.Time `json:"at"`
	Since   time.Time `json:"since,omitzero"` // the changes are from then on
	Changes int       `json:"changes"`
	Repos   int       `json:"repos"`
	Title   string    `json:"title"`             // 26 changes in 9 repos
	Summary string    `json:"summary,omitempty"` // the one line that sums it up
	Text    string    `json:"text,omitempty"`    // the Markdown, without the first line (not in digest list)
	Page    string    `json:"page,omitempty"`    // the page with the pictures from the PRs
}

const digestInfoFile = "digest.json"

var (
	digestHeadRe    = regexp.MustCompile(`, ((\d+) changes? in (\d+) repos?)`)
	digestSummaryRe = regexp.MustCompile(`(?m)^\*\*(.+?)\*\*\s*$`)
)

// digestIDs are the saved digests' ids, oldest first.
func digestIDs() []string {
	var ids []string
	for _, f := range digestFiles() {
		if id := strings.TrimSuffix(filepath.Base(f), ".md"); digestStampRe.MatchString(id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// readDigest is the saved digest with the id, with its text when asked.
func readDigest(id string, text bool) (digestInfo, error) {
	if !digestStampRe.MatchString(id) {
		return digestInfo{}, fmt.Errorf("%q is not a digest (agentctl digest list)", id)
	}
	dir := filepath.Join(digestDir(), id)
	md, err := os.ReadFile(dir + ".md")
	if err != nil {
		return digestInfo{}, fmt.Errorf("no digest %s (agentctl digest list)", id)
	}
	head, body, _ := strings.Cut(strings.TrimSpace(string(md)), "\n")
	body = strings.TrimSpace(body)
	var info digestInfo
	if data, err := os.ReadFile(filepath.Join(dir, digestInfoFile)); err != nil || json.Unmarshal(data, &info) != nil {
		// A digest from before digest.json: its name and first line say it.
		info = digestInfo{}
		info.At, _ = time.ParseInLocation("2006-01-02-1504", id, time.Local)
		if m := digestHeadRe.FindStringSubmatch(head); m != nil {
			info.Title = m[1]
			info.Changes, _ = strconv.Atoi(m[2])
			info.Repos, _ = strconv.Atoi(m[3])
		}
	}
	info.ID = id
	if m := digestSummaryRe.FindStringSubmatch(body); m != nil {
		info.Summary = m[1]
	}
	if text {
		info.Text = body
	}
	if page := filepath.Join(dir, "index.html"); fileExists(page) {
		info.Page = page
	}
	return info, nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// digestList is `agentctl digest list [-o json]`: the saved digests, newest
// first.
func (a *app) digestList() error {
	list := []digestInfo{}
	ids := digestIDs()
	for _, id := range slices.Backward(ids) {
		if info, err := readDigest(id, false); err == nil {
			list = append(list, info)
		}
	}
	if a.o.output == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(list)
	}
	if len(list) == 0 {
		fmt.Println("No digest yet.")
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "DIGEST\tCHANGES\tSUMMARY")
	for _, d := range list {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", d.ID, orDash(d.Title), truncate(orDash(d.Summary), 80))
	}
	return tw.Flush()
}

// latestDigestPage is the newest digest's page, or "".
func latestDigestPage() string {
	files := digestFiles()
	if len(files) == 0 {
		return ""
	}
	page := filepath.Join(strings.TrimSuffix(files[len(files)-1], ".md"), "index.html")
	if _, err := os.Stat(page); err != nil {
		return ""
	}
	return page
}

// digestFiles are the saved digests, oldest first.
func digestFiles() []string {
	files, _ := filepath.Glob(filepath.Join(digestDir(), "*.md"))
	slices.Sort(files)
	return files
}

// sendDigest makes a digest, sends it and remembers how far it went. With no
// new commits it sends nothing. It returns the text it saved ("" for none).
func sendDigest(cfg Config) (string, error) {
	st := loadDigestState()
	now := time.Now()
	d := makeDigest(cfg, st, true, digestFolder(now))
	st.Last, st.Heads = now, d.Heads
	if err := saveDigestState(st); err != nil {
		_ = os.RemoveAll(digestFolder(now)) // the attachments, which no .md would ever clean up
		return "", err
	}
	if d.commits() == 0 {
		return "", nil
	}
	page, err := saveDigest(now, &d)
	if err != nil {
		return "", err
	}
	// A tap opens the page: on the Mac the file, on the phone through the app.
	notifyLink(d.title(), shorten(plainText(d.body()), pushLimit)+d.attachments("tap to see them"), "Glass", "file://"+page, "api/digest/")
	return d.fullText(now), nil
}

// digestRunner sends the digest from the watch service when it is due.
type digestRunner struct {
	running atomic.Bool
	warned  string
}

// tick starts a digest when [digest] is on and its time has come since the
// last one. A Mac that slept through it sends it when it wakes.
func (dr *digestRunner) tick() {
	if dr.running.Load() {
		return
	}
	cfg, err := loadConfig(&Repo{})
	if err != nil || cfg.Digest == nil {
		return
	}
	st := loadDigestState()
	now := time.Now()
	if st.Last.IsZero() {
		// Turned on just now: the first digest covers from here.
		st.Last = now
		_ = saveDigestState(st)
		return
	}
	if due := cfg.Digest.schedule().nextAt(st.Last); due.IsZero() || now.Before(due) {
		return
	}
	dr.running.Store(true)
	go func() {
		defer dr.running.Store(false)
		if _, err := sendDigest(cfg); err != nil && err.Error() != dr.warned {
			dr.warned = err.Error()
			fmt.Fprintf(os.Stderr, "%s  digest: %v\n", time.Now().Format("15:04:05"), err)
		}
	}()
}

// digestCmd is `agentctl digest`: show the last digest, or send one now.
func (a *app) digestCmd(args []string) error {
	action := "show"
	if len(args) > 0 {
		action = args[0]
	}
	if a.o.output != "" && (a.o.output != "json" || (action != "show" && action != "list" && action != "ls")) {
		return fmt.Errorf("unknown output format %q (supported: json, with list and show)", a.o.output)
	}
	switch action {
	case "list", "ls":
		return a.digestList()
	case "show":
		files := digestFiles()
		if len(args) > 1 || a.o.output == "json" {
			// One digest by its id; -o json without one is the newest.
			ids := digestIDs()
			id := ""
			switch {
			case len(args) > 1:
				id = args[1]
			case len(ids) > 0:
				id = ids[len(ids)-1]
			default:
				return errors.New("no digest yet")
			}
			info, err := readDigest(id, true)
			if err != nil {
				return err
			}
			if a.o.output == "json" {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(info)
			}
			path := filepath.Join(digestDir(), id+".md")
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			printMarkdown(path, data)
			return nil
		}
		if len(files) == 0 {
			if a.cfg.Digest == nil {
				fmt.Println("No digest yet. Add [digest] to the home config (agentctl config edit) to get one each morning.")
			} else {
				fmt.Printf("No digest yet. The first comes %s.\n", a.nextDigest())
			}
			return nil
		}
		data, err := os.ReadFile(files[len(files)-1])
		if err != nil {
			return err
		}
		printMarkdown(files[len(files)-1], data)
		if a.cfg.Digest != nil {
			fmt.Printf("\nNext: %s\n", a.nextDigest())
		}
		return nil
	case "send", "now":
		if a.cfg.Digest == nil {
			a.cfg.Digest = &DigestConfig{}
		}
		if a.o.dryRun {
			d := makeDigest(a.cfg, loadDigestState(), true, "")
			if d.commits() == 0 {
				fmt.Printf("Nothing new since %s.\n", d.Since.Format("Mon 2 Jan 15:04"))
				return nil
			}
			showMarkdown(d.fullText(time.Now()))
			if n := d.mediaCount(); n > 0 {
				fmt.Printf("\nThe page would get %s from the PRs.\n", plural(n, "attachment"))
			}
			return nil
		}
		fmt.Println("Reading the repos and writing the summary...")
		full, err := sendDigest(a.cfg)
		waitForPushes(15 * time.Second) // they go in the background, and we exit
		if err != nil {
			return err
		}
		if full == "" {
			fmt.Println("Nothing new since the last digest, so nothing was sent.")
			return nil
		}
		if files := digestFiles(); len(files) > 0 {
			printMarkdown(files[len(files)-1], []byte(full))
		} else {
			fmt.Print(full)
		}
		return nil
	case "open":
		page := latestDigestPage()
		if page == "" {
			return errors.New("no digest page yet (agentctl digest send makes one)")
		}
		if runtime.GOOS != "darwin" {
			fmt.Println(page)
			return nil
		}
		return exec.Command("open", page).Run()
	}
	return fmt.Errorf("unknown digest action %q (list, show, send, open)", action)
}

// nextDigest says when the next digest is due.
func (a *app) nextDigest() string {
	st := loadDigestState()
	from := st.Last
	if from.IsZero() {
		from = time.Now()
	}
	next := a.cfg.Digest.schedule().nextAt(from)
	if next.IsZero() {
		return "never (check at and days)"
	}
	if !next.After(time.Now()) {
		return "as soon as the watch service runs"
	}
	return next.Format("Mon 2 Jan 15:04")
}

// showMarkdown prints Markdown that is not in a file, rendered like printMarkdown.
func showMarkdown(text string) {
	tmp, err := os.CreateTemp("", "agentctl-digest-*.md")
	if err != nil {
		fmt.Print(text)
		return
	}
	defer os.Remove(tmp.Name())
	_, _ = tmp.WriteString(text)
	tmp.Close()
	printMarkdown(tmp.Name(), []byte(text))
}

var (
	mdHeading = regexp.MustCompile(`^#{1,6}\s+`)
	mdBold    = regexp.MustCompile(`\*\*(.+?)\*\*`)
	mdCode    = regexp.MustCompile("`([^`]+)`")
	mdLink    = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)\s]+)\)`)
)

// plainText is the Markdown summary as plain text, for a notification,
// which cannot show bold or headings.
func plainText(md string) string {
	var b strings.Builder
	for line := range strings.SplitSeq(md, "\n") {
		line = mdHeading.ReplaceAllString(line, "")
		line = mdBold.ReplaceAllString(line, "$1")
		line = mdCode.ReplaceAllString(line, "$1")
		line = mdLink.ReplaceAllString(line, "$1")
		b.WriteString(line)
		b.WriteString("\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}
