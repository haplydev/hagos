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
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// state is what the plugin remembers between digests.
type state struct {
	Last  time.Time         `json:"last"`  // when the last digest was made (or the plugin first ran)
	Heads map[string]string `json:"heads"` // repo path: the commit the last digest went up to
}

func stateFile() string { return filepath.Join(stateDir(), "state.json") }

func loadState() state {
	var st state
	if data, err := os.ReadFile(stateFile()); err == nil {
		_ = json.Unmarshal(data, &st)
	}
	if st.Heads == nil {
		st.Heads = map[string]string{}
	}
	return st
}

func saveState(st state) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(stateFile(), data, 0o644)
}

// repo is one repo Hagos knows, as hagos repos -o json gives it.
type repo struct {
	Name string `json:"name"`
	Path string `json:"path"`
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

// gitRun runs git in dir, without a prompt for a password, and gives its
// output without the newline at the end.
func gitRun(dir string, args ...string) (string, error) {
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

// gitHubSlug is owner/name of a GitHub remote URL, or "".
func gitHubSlug(remote string) string {
	for _, p := range []string{"git@github.com:", "ssh://git@github.com/"} {
		if after, ok := strings.CutPrefix(remote, p); ok {
			remote = "https://github.com/" + after
		}
	}
	rest, ok := strings.CutPrefix(remote, "https://github.com/")
	if !ok {
		return ""
	}
	rest = strings.TrimSuffix(strings.TrimSuffix(rest, "/"), ".git")
	if strings.Count(rest, "/") != 1 {
		return ""
	}
	return rest
}

// digestRepos are the repos the digest looks at.
func digestRepos(cfg config, all []repo) []repo {
	if len(cfg.Repos) == 0 {
		return all
	}
	return slices.DeleteFunc(slices.Clone(all), func(r repo) bool { return !slices.Contains(cfg.Repos, r.Name) })
}

// maxDigestCommits is how many commits of one repo the summary is made from.
const maxDigestCommits = 60

// repoChangesSince fetches origin and reads the commits on its default branch
// after head (the last digest's), or after since when there is no head.
func repoChangesSince(r repo, head string, since time.Time, fetch bool) repoChanges {
	rc := repoChanges{Name: r.Name, Path: r.Path, Ref: "HEAD"}
	if origin, err := gitRun(r.Path, "remote", "get-url", "origin"); err == nil {
		rc.Slug = gitHubSlug(origin)
		if fetch {
			if out, err := gitRun(r.Path, "fetch", "--quiet", "origin"); err != nil {
				rc.Err = firstLine(firstNonEmpty(out, err.Error())) // still report what we have
			}
		}
		if ref, err := gitRun(r.Path, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
			rc.Ref = ref
		}
	}
	h, err := gitRun(r.Path, "rev-parse", "--verify", "--quiet", rc.Ref+"^{commit}")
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
		if _, err := gitRun(r.Path, "merge-base", "--is-ancestor", head, h); err == nil {
			rangeArgs = []string{head + ".." + h}
		}
	}
	// First parent: a merged PR is one change, not every commit in it. That
	// also makes --numstat show a merge's files against its first parent.
	out, err := gitRun(r.Path, append([]string{"log", "--first-parent", "--numstat", "-n", strconv.Itoa(maxDigestCommits),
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
		if stat, err := gitRun(r.Path, "diff", "--shortstat", oldest+"^", h); err == nil {
			rc.Stat = stat
		}
	}
	return rc
}

// hasMyCommits is true when you (git user.name or user.email in the repo)
// made a commit on its default branch, or when that cannot be told.
func hasMyCommits(rc repoChanges) bool {
	name, _ := gitRun(rc.Path, "config", "user.name")
	email, _ := gitRun(rc.Path, "config", "user.email")
	if name == "" && email == "" {
		return true
	}
	args := []string{"log", "-1", "--format=%h", "--fixed-strings"}
	for _, who := range []string{name, email} {
		if who != "" {
			args = append(args, "--author="+who)
		}
	}
	out, err := gitRun(rc.Path, append(args, rc.Ref)...)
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
	Hints   []hint     // loops and plugins whose PRs often needed a fix later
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
func makeDigest(ctx context.Context, w *world, cfg config, repos []repo, st state, fetch bool, mediaDir string) digest {
	d := digest{Since: st.Last, Heads: map[string]string{}}
	if d.Since.IsZero() {
		d.Since = time.Now().Add(-24 * time.Hour)
	}
	repos = digestRepos(cfg, repos)
	all := make([]repoChanges, len(repos))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8) // fetch a few at a time
	for i, r := range repos {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			rc := repoChangesSince(r, st.Heads[r.Path], d.Since, fetch)
			// Without a repos list, only your own repos: not the ones you cloned to read.
			if len(cfg.Repos) == 0 && (len(rc.Commits) > 0 || rc.Err != "") && !hasMyCommits(rc) {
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
	d.PRs = w.prs(ctx, d.Changes)
	if w.hints != nil {
		hints, err := w.hints(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "digest: %v\n", err)
		}
		d.Hints = hints
	}
	// The links GitHub signed last minutes, and Claude can take that long.
	var downloads sync.WaitGroup
	if mediaDir != "" && d.mediaCount() > 0 {
		if err := os.MkdirAll(mediaDir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "digest: %v\n", err)
		} else {
			downloads.Go(func() { downloadMedia(ctx, d.PRs, mediaDir) })
		}
	}
	text := plainDigest(d)
	if out, err := w.summarize(ctx, cfg.Model, d); err == nil && strings.TrimSpace(out) != "" {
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

// claudeDigest asks Claude, without tools, to write the summary. When ctx
// ends (the watch service stops), claude is stopped too.
func claudeDigest(ctx context.Context, model string, d digest) (string, error) {
	if _, err := exec.LookPath("claude"); err != nil {
		return "", errors.New("claude is not on PATH, so the digest lists the commits")
	}
	me, _ := gitRun(".", "config", "--global", "user.name")
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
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
	return claudeResult(out, err)
}

// claudeResult is the text of claude -p --output-format json, or why there
// is none.
func claudeResult(out []byte, err error) (string, error) {
	var res struct {
		Result  string `json:"result"`
		IsError bool   `json:"is_error"`
	}
	if jerr := json.Unmarshal(out, &res); jerr != nil {
		if err != nil {
			msg := ""
			if ee, ok := errors.AsType[*exec.ExitError](err); ok {
				msg = firstLine(string(ee.Stderr))
			}
			return "", fmt.Errorf("claude: %s", firstNonEmpty(msg, err.Error()))
		}
		return "", fmt.Errorf("claude did not answer with JSON: %w", jerr)
	}
	if res.IsError || err != nil {
		why := firstLine(res.Result)
		if why == "" && err != nil {
			why = err.Error()
		}
		return "", fmt.Errorf("claude failed: %s", firstNonEmpty(why, "no message"))
	}
	return res.Result, nil
}

// maxPromptBytes keeps the prompt well inside the model's context.
const maxPromptBytes = 200_000

// fitPrompt is the prompt, without the details when it is too long, and
// cut at a line end when even that is too long.
func fitPrompt(d digest, me string) string {
	p := digestPrompt(d, me, true)
	if len(p) <= maxPromptBytes {
		return p
	}
	p = digestPrompt(d, me, false)
	if len(p) <= maxPromptBytes {
		return p
	}
	cut := strings.LastIndex(p[:maxPromptBytes], "\n")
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
	return strings.TrimSpace(text[:cut]) + "\n… (hagos digest shows all of it)"
}

// fullText is the saved digest: the summary, then any repo that could not be read.
func (d digest) fullText(now time.Time) string {
	return d.head(now) + "\n\n" + d.body() + d.attachments("hagos digest open")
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
	head = "\n**Often fixed later (last 30 days), so maybe draft PRs only:**\n\n"
	for _, h := range d.Hints {
		fmt.Fprintf(&b, "%s- `%s`, %s `%s`: %d merged, %d fixed later (%d%%)\n", head, codeText(h.Repo), h.Kind, codeText(h.Name), h.Merged, h.FixedLater, h.Percent)
		head = ""
	}
	return b.String()
}

// codeText is a name from labels or a loop for inside a code span: one
// line, and no backtick to end it.
func codeText(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "`", "'")), " ")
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
