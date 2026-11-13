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
	"time"
)

// DigestConfig is [digest]: each morning the watch service sends you a
// summary of what changed in your repos since the last one.
type DigestConfig struct {
	At    []string `toml:"at,omitempty"`    // times of day (default ["07:00"])
	Days  []string `toml:"days,omitempty"`  // the days it is sent (default: every day)
	Repos []string `toml:"repos,omitempty"` // only these repos (default: every repo agentctl finds)
	Model string   `toml:"model,omitempty"` // the Claude model that writes it (default sonnet)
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
}

// gitTimeout keeps a fetch that hangs (network, a prompt) from stopping the digest.
const gitTimeout = 2 * time.Minute

func gitCtx(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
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
	// First parent: a merged PR is one change, not every commit in it.
	out, err := git(r.Path, append([]string{"log", "--first-parent", "-n", strconv.Itoa(maxDigestCommits),
		"--format=%h%x1f%an%x1f%s%x1f%b%x1e"}, rangeArgs...)...)
	if err != nil {
		rc.Err = err.Error()
		return rc
	}
	for rec := range strings.SplitSeq(out, "\x1e") {
		f := strings.SplitN(strings.TrimSpace(rec), "\x1f", 4)
		if len(f) < 3 {
			continue
		}
		c := digestCommit{Hash: f[0], Author: f[1], Subject: f[2]}
		if len(f) == 4 {
			c.Body = strings.TrimSpace(f[3])
		}
		rc.Commits = append(rc.Commits, c)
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
	if out, err := claudeDigest(cfg.Digest.model(), d); err == nil && strings.TrimSpace(out) != "" {
		text = strings.TrimSpace(out)
	} else if err != nil {
		fmt.Fprintf(os.Stderr, "digest: %v\n", err)
	}
	downloads.Wait()
	d.Text = text
	return d
}

// plainDigest lists the commits, for when Claude cannot write the summary.
func plainDigest(d digest) string {
	var b strings.Builder
	for _, rc := range d.Changes {
		if len(rc.Commits) == 0 {
			continue
		}
		fmt.Fprintf(&b, "%s (%s)\n", rc.Name, plural(len(rc.Commits), "commit"))
		for _, c := range rc.Commits {
			fmt.Fprintf(&b, "- %s (%s)\n", c.Subject, c.Author)
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

// digestPrompt gives Claude the commits and asks for a short summary.
func digestPrompt(d digest, me string, bodies bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, `Write my morning summary of what changed in my git repos since %s. Below are the commits that landed on each repo's main branch.

- Start with one line that sums it all up.
- Then, for each repo with changes, its name on its own line and 1 to 5 short bullets ("- ") about what changed and why it matters. Group commits by topic, do not list them one by one.
- Say who did it when it was not me (I am %s).
- Plain text for a phone notification: no Markdown headers, bold or links. At most about 20 lines.
- Write in English, with short, simple words. Answer with only the summary.

`, d.Since.Format("Mon 2 Jan 15:04"), firstNonEmpty(me, "the repo owner"))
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
			if body := trimBody(c.Body, 600); bodies && body != "" {
				b.WriteString(indent(body))
				b.WriteString("\n")
			}
		}
		if len(rc.Commits) == maxDigestCommits {
			fmt.Fprintf(&b, "(only the newest %d commits)\n", maxDigestCommits)
		}
		b.WriteString("\n")
	}
	return b.String()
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
const maxPromptBytes = 200_000

// fitPrompt is the prompt, without commit bodies when it is too long, and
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
	head := "\nCould not fetch these, so they show what was there already:\n"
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
	if err := os.WriteFile(dir+".md", []byte(d.fullText(now)), 0o644); err != nil {
		_ = os.RemoveAll(dir) // without the .md, pruning would never find it
		return "", err
	}
	page := filepath.Join(dir, "index.html")
	if err := os.WriteFile(page, []byte(digestPage(d.head(now), d.body(), d.PRs)), 0o644); err != nil {
		return "", err
	}
	files := digestFiles()
	for _, f := range files[:max(0, len(files)-keepDigests)] {
		_ = os.Remove(f)
		_ = os.RemoveAll(strings.TrimSuffix(f, ".md"))
	}
	return page, nil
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
	notifyLink(d.title(), shorten(d.body(), pushLimit)+d.attachments("tap to see them"), "Glass", "file://"+page, "api/digest/")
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
	switch action {
	case "show":
		files := digestFiles()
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
		fmt.Print(string(data))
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
			fmt.Print(d.fullText(time.Now()))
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
		fmt.Print(full)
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
	return fmt.Errorf("unknown digest action %q (show, send, open)", action)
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
