package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/testgit"
)

func TestMain(m *testing.M) {
	done := testgit.Fast("")
	code := m.Run()
	done()
	os.Exit(code)
}

// gitRepoWithOrigin is a repo with one commit, pushed to a bare origin.
func gitRepoWithOrigin(t *testing.T) (primary, origin string, run func(dir string, args ...string)) {
	dir := t.TempDir()
	run = func(d string, args ...string) {
		cmd := exec.Command("git", append([]string{"-C", d}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	origin = filepath.Join(dir, "origin.git")
	primary = filepath.Join(dir, "repo")
	os.MkdirAll(primary, 0o755)
	run(dir, "init", "-q", "--bare", "-b", "main", origin)
	run(primary, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(primary, "a.txt"), []byte("a\n"), 0o644)
	run(primary, "add", ".")
	run(primary, "commit", "-qm", "init")
	run(primary, "remote", "add", "origin", origin)
	run(primary, "push", "-q", "-u", "origin", "main")
	run(primary, "remote", "set-head", "origin", "main")
	return primary, origin, run
}

func TestRepoChangesSince(t *testing.T) {
	primary, origin, run := gitRepoWithOrigin(t)
	// Someone else pushes to origin from another clone.
	other := filepath.Join(t.TempDir(), "other")
	run(filepath.Dir(other), "clone", "-q", origin, other)
	commit := func(file, msg string) {
		os.WriteFile(filepath.Join(other, file), []byte(msg+"\n"), 0o644)
		run(other, "add", ".")
		run(other, "commit", "-qm", msg)
	}
	r := repo{Name: "repo", Path: primary}
	first := repoChangesSince(r, "", time.Now().Add(-time.Hour), true)
	if first.Ref != "origin/main" || len(first.Commits) != 1 || first.Commits[0].Subject != "init" {
		t.Fatalf("first = %+v", first)
	}

	commit("b.txt", "Add b\n\nBecause b matters.")
	// A merged branch is one change.
	run(other, "checkout", "-qb", "feat")
	commit("c.txt", "c, part 1")
	commit("d.txt", "c, part 2")
	run(other, "checkout", "-q", "main")
	run(other, "merge", "-q", "--no-ff", "-m", "Merge feat", "feat")
	run(other, "push", "-q", "origin", "main")

	rc := repoChangesSince(r, first.Head, time.Now(), true)
	var subjects []string
	for _, c := range rc.Commits {
		subjects = append(subjects, c.Subject)
	}
	if got := strings.Join(subjects, ", "); got != "Merge feat, Add b" || rc.Err != "" {
		t.Errorf("commits = %q (err %q)", got, rc.Err)
	}
	if rc.Commits[1].Body != "Because b matters." || !strings.Contains(rc.Stat, "3 files changed") {
		t.Errorf("body %q, stat %q", rc.Commits[1].Body, rc.Stat)
	}
	// A merge's files are the ones its branch changed.
	if got := fileList(rc.Commits[0].Files, 5); got != "c.txt +1, d.txt +1" {
		t.Errorf("merge files = %q", got)
	}
	if got := fileList(rc.Commits[1].Files, 5); got != "b.txt +3" {
		t.Errorf("files = %q", got)
	}

	// Nothing new since the last digest.
	if again := repoChangesSince(r, rc.Head, time.Now(), false); len(again.Commits) != 0 || again.Head != rc.Head {
		t.Errorf("again = %+v", again)
	}

	// A head that is gone (force push) falls back to time.
	gone := repoChangesSince(r, "0123456789abcdef0123456789abcdef01234567", time.Now().Add(-time.Hour), false)
	run(primary, "config", "user.name", "t")
	run(primary, "config", "user.email", "t@t")
	if !hasMyCommits(rc) {
		t.Error("t made commits here")
	}
	run(primary, "config", "user.name", "Someone Else")
	run(primary, "config", "user.email", "else@example.com")
	if hasMyCommits(rc) {
		t.Error("a repo you only cloned counts as yours")
	}

	if len(gone.Commits) != 3 { // Merge feat, Add b, init
		t.Errorf("by time: %d commits", len(gone.Commits))
	}
}

func TestDigestText(t *testing.T) {
	d := digest{Since: time.Now(), Changes: []repoChanges{
		{Name: "myapp", Commits: []digestCommit{{Subject: "Fix login", Author: "Kari"}, {Subject: "Faster search", Author: "Ola"}}},
		{Name: "broken", Err: "no network"},
		{Name: "api", Commits: []digestCommit{{Subject: "New endpoint", Author: "Kari"}}},
	}}
	d.Text = plainDigest(d)
	if d.title() != "3 changes in 2 repos" {
		t.Errorf("title = %q", d.title())
	}
	want := "## myapp (2 commits)\n\n- Fix login (Kari)\n- Faster search (Ola)\n\n## api (1 commit)\n\n- New endpoint (Kari)"
	if d.Text != want {
		t.Errorf("text = %q", d.Text)
	}
	if full := d.fullText(time.Now()); !strings.Contains(full, "already:**\n\n- broken: no network\n") {
		t.Errorf("full = %q", full)
	}
	prompt := digestPrompt(d, "Kari", true)
	if !strings.Contains(prompt, "I am Kari") || !strings.Contains(prompt, "## myapp") || strings.Contains(prompt, "## broken") {
		t.Errorf("prompt = %s", prompt)
	}
}

func TestPromptDetails(t *testing.T) {
	d := digest{Since: time.Now(), Changes: []repoChanges{{Name: "myapp", Ref: "origin/main", Commits: []digestCommit{
		{Hash: "abc1234", Author: "Kari", Subject: "Queue new work (#41)", Body: "Why.",
			Files: []fileChange{{Path: "queue.go", Added: 120, Deleted: 3}, {Path: "logo.png", Binary: true}, {Path: "old.go", Deleted: 9}}},
	}}}, PRs: []digestPR{{Repo: "myapp", Number: 41,
		Body: "Adds `hagos queue`.\n\n<!-- template -->\n![shot](https://github.com/user-attachments/assets/x)\n\n\nIt waits for a free machine."}}}
	p := digestPrompt(d, "Kari", true)
	for _, want := range []string{"  Files: queue.go +120 -3, logo.png (binary), old.go -9\n", "  Why.\n",
		"  PR description:\n  Adds `hagos queue`.\n  \n  It waits for a free machine.\n"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt has no %q:\n%s", want, p)
		}
	}
	if p := digestPrompt(d, "Kari", false); strings.Contains(p, "  Files:") || strings.Contains(p, "  PR description:") {
		t.Errorf("without details: %s", p)
	}
	if got := fileList(make([]fileChange, 5), 3); !strings.HasSuffix(got, ", and 2 more") {
		t.Errorf("fileList = %q", got)
	}
}

func TestPlainText(t *testing.T) {
	md := "**Two changes.**\n\n## myapp\n\n- **Queue**: `hagos queue` waits, see [docs](https://x.y/z). (#41)"
	want := "Two changes.\n\nmyapp\n\n- Queue: hagos queue waits, see docs. (#41)"
	if got := plainText(md); got != want {
		t.Errorf("plainText = %q", got)
	}
}

func TestSummaryHTML(t *testing.T) {
	md := `**Two changes in two repos.**

## myapp

- **Queue**: ` + "`hagos <queue>`" + ` waits for a machine. (#41, #9)
  - nested & more
    on two lines
- **Login** fix by Ola (#40)

## api (1 commit)
- New <b>endpoint</b> (#41) [docs](https://example.com/a?b=1&c=2) [bad](javascript:alert(1))
Plain line
it&#39;s abc#41`
	link := func(repo string, n int) string {
		if repo == "myapp" && n == 41 || repo == "api" && n == 41 {
			return "https://github.com/o/" + repo + "/pull/41"
		}
		return ""
	}
	got := summaryHTML(md, link)
	for _, want := range []string{
		"<p><strong>Two changes in two repos.</strong></p>",
		"<h2>myapp</h2>",
		"<ul>\n<li><strong>Queue</strong>: <code>hagos &lt;queue&gt;</code> waits for a machine. (<a href=\"https://github.com/o/myapp/pull/41\">#41</a>, #9)<ul>\n<li>nested &amp; more on two lines</li></ul>\n</li>\n<li><strong>Login</strong> fix by Ola (#40)</li></ul>",
		"<h2>api (1 commit)</h2>",
		"New &lt;b&gt;endpoint&lt;/b&gt; (<a href=\"https://github.com/o/api/pull/41\">#41</a>)",
		`<a href="https://example.com/a?b=1&amp;c=2">docs</a> [bad](javascript:alert(1))`,
		"<p>Plain line<br>\nit&amp;#39;s abc#41</p>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
}

func TestShorten(t *testing.T) {
	text := strings.Repeat("a line of text\n", 10)
	got := shorten(text, 40)
	if !strings.HasPrefix(got, "a line of text\na line of text\n…") || len(got) > 40+len("\n… (hagos digest shows all of it)") {
		t.Errorf("shorten = %q", got)
	}
	if shorten("short", 40) != "short" {
		t.Error("short text changed")
	}
}

func TestTrimBody(t *testing.T) {
	body := "Why it changed.\n\nCo-Authored-By: Bot <b@b>\nSigned-off-by: X <x@x>"
	if got := trimBody(body, 100); got != "Why it changed." {
		t.Errorf("trimBody = %q", got)
	}
	if got := trimBody(strings.Repeat("x", 50), 10); got != "xxxxxxxxxx …" {
		t.Errorf("long = %q", got)
	}
}

func TestFitPrompt(t *testing.T) {
	var commits []digestCommit
	for range maxDigestCommits {
		commits = append(commits, digestCommit{Hash: "abc1234", Author: "Kari", Subject: "A change", Body: strings.Repeat("why it changed ", 40)})
	}
	// One repo is about 38 KB with bodies and 1.6 KB without.
	prompt := func(repos int) string {
		d := digest{Since: time.Now()}
		for range repos {
			d.Changes = append(d.Changes, repoChanges{Name: "myapp", Ref: "origin/main", Commits: commits})
		}
		return fitPrompt(d, "Kari")
	}
	const cut = "too many commits)\n"
	for _, tc := range []struct {
		repos        int
		bodies, cuts bool
	}{
		{2, true, false},   // fits as it is
		{10, false, false}, // fits without bodies
		{160, false, true}, // too long even without
	} {
		p := prompt(tc.repos)
		if len(p) > maxPromptBytes+100 || strings.Contains(p, "why it changed") != tc.bodies || strings.HasSuffix(p, cut) != tc.cuts {
			t.Errorf("%d repos: %d bytes, bodies %v, ends %q", tc.repos, len(p), strings.Contains(p, "why it changed"), p[len(p)-40:])
		}
	}
}

func TestPRNumber(t *testing.T) {
	for subject, want := range map[string]int{
		"Queue new work when the machines are full (#41)": 41,
		"Merge pull request #12 from hanse/feat":          12,
		"Fix #12 in the parser":                           0,
		"Bump deps (see owner/repo#3)":                    0,
		"Revert \"Fix login (#40)\" (#44)":                44,
		"Plain commit":                                    0,
	} {
		if got := prNumber(subject); got != want {
			t.Errorf("prNumber(%q) = %d, want %d", subject, got, want)
		}
	}
}

func TestAttachmentLinks(t *testing.T) {
	body := `<p><a href="x"><img src="https://private-user-images.githubusercontent.com/1/2-a.png?jwt=abc&amp;x=1" alt="shot" style="max-width: 100%;"></a></p>
<img alt="badge" src="https://camo.githubusercontent.com/abc/def">
<video src="https://private-user-images.githubusercontent.com/1/3-b.mp4?jwt=def" controls></video>
<img src="https://github.com/user-attachments/assets/1a4249bc">
<img src="https://private-user-images.githubusercontent.com/1/2-a.png?jwt=abc&amp;x=1">
<img src="http://user-images.githubusercontent.com/insecure.png">`
	got := attachmentLinks(body)
	want := []string{
		"https://private-user-images.githubusercontent.com/1/2-a.png?jwt=abc&x=1",
		"https://private-user-images.githubusercontent.com/1/3-b.mp4?jwt=def",
		"https://github.com/user-attachments/assets/1a4249bc",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("links = %q", got)
	}
}

func TestDownloadFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/shot":
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte("png"))
		case "/page":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<html>"))
		case "/svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Write([]byte("<svg><script>alert(1)</script></svg>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	if file, err := downloadFile(context.Background(), srv.URL+"/shot", dir, "app-41-1"); err != nil || file != "app-41-1.png" {
		t.Errorf("shot = %q, %v", file, err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "app-41-1.png")); string(data) != "png" {
		t.Errorf("saved %q", data)
	}
	if _, err := downloadFile(context.Background(), srv.URL+"/page", dir, "app-41-2"); err == nil {
		t.Error("a web page was saved as a picture")
	}
	if _, err := downloadFile(context.Background(), srv.URL+"/gone", dir, "app-41-3"); err == nil {
		t.Error("a 404 was saved")
	}
	if _, err := downloadFile(context.Background(), srv.URL+"/svg", dir, "app-41-4"); err == nil {
		t.Error("an SVG was saved: it could run scripts in the phone app")
	}
	// A stop ends a download at once, and leaves no half file.
	stopped, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := downloadFile(stopped, srv.URL+"/shot", dir, "app-41-5"); err == nil || fileExists(filepath.Join(dir, "app-41-5.png")) {
		t.Errorf("a stopped download: %v", err)
	}

	// All of a digest's downloads, a few at a time, in the PRs' order.
	prs := []digestPR{
		{Repo: "My App", Number: 41, Media: []string{srv.URL + "/shot", srv.URL + "/gone", srv.URL + "/shot"}},
		{Repo: "api", Number: 7, Media: []string{srv.URL + "/shot"}},
	}
	more := t.TempDir()
	downloadMedia(context.Background(), prs, more)
	if got := fmt.Sprint(prs[0].Files, prs[1].Files); got != "[my-app-41-1.png my-app-41-3.png] [api-7-1.png]" {
		t.Errorf("files = %s", got)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("%d files in the folder, want 1", len(entries))
	}
}

func TestDigestPageAndFiles(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	now := time.Date(2026, 11, 13, 7, 0, 0, 0, time.Local)
	d := digest{Since: now.Add(-24 * time.Hour), Text: "Hagos\n- <Queue> work",
		Changes: []repoChanges{{Name: "hagos", Commits: []digestCommit{{Subject: "Queue (#41)"}}}},
		PRs: []digestPR{
			{Repo: "hagos", Number: 41, Title: "Queue & wait", URL: "https://github.com/o/r/pull/41"},
			{Repo: "hagos", Number: 40, Title: "No pictures"},
		}}
	page, err := saveDigest(now, &d)
	if err != nil {
		t.Fatal(err)
	}
	// Pretend the downloads worked.
	dir := filepath.Dir(page)
	os.WriteFile(filepath.Join(dir, "hagos-41-1.png"), []byte("png"), 0o644)
	d.PRs[0].Files = []string{"hagos-41-1.png", "hagos-41-2.mp4"}
	html := digestPage(d.head(now), d.body(), d.PRs)
	for _, want := range []string{"&lt;Queue&gt; work", "#41 Queue &amp; wait", `<img src="hagos-41-1.png"`, `<video src="hagos-41-2.mp4"`,
		`href="../../../../" hidden`} {
		if !strings.Contains(html, want) {
			t.Errorf("page has no %q", want)
		}
	}
	if got := d.attachments("hagos digest open"); got != "\n2 attachments from 1 PR: hagos digest open\n" {
		t.Errorf("attachments = %q", got)
	}
	if strings.Contains(html, "No pictures") || strings.Contains(html, "digest open") {
		t.Error("a PR without pictures is on the page")
	}
	if latestDigestPage() != page {
		t.Errorf("latest = %q", latestDigestPage())
	}
	if text, _ := os.ReadFile(strings.TrimSuffix(dir, "/") + ".md"); !strings.HasPrefix(string(text), "Fri 13 Nov 07:00, 1 change in 1 repo") {
		t.Errorf("text = %q", text)
	}

	// The page that leads the phone app to the newest digest.
	if index, _ := os.ReadFile(filepath.Join(pagesDir(), "index.html")); !strings.Contains(string(index), `url=2026-11-13-0700/"`) {
		t.Errorf("index = %s", index)
	}

	// Old digests go, folder and all.
	for i := range keepDigests + 2 {
		if _, err := saveDigest(now.Add(time.Duration(i+1)*time.Hour), &digest{Since: now}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("the oldest digest's folder is still there")
	}
	if n := len(digestFiles()); n != keepDigests {
		t.Errorf("%d digests kept", n)
	}
}

func TestConfig(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_CONFIG", `{"at": ["06:30"], "repos": ["myapp"]}`)
	c, err := loadConfig()
	if err != nil || c.At[0] != "06:30" || c.Repos[0] != "myapp" || c.Model != "sonnet" {
		t.Errorf("config = %+v, %v", c, err)
	}
	// Without at it comes at 07:00, on the days asked for.
	t.Setenv("HAGOS_PLUGIN_CONFIG", `{"days": ["mon"]}`)
	c, _ = loadConfig()
	thu := time.Date(2026, 11, 12, 8, 0, 0, 0, time.Local)
	if got := c.nextAt(thu); got != time.Date(2026, 11, 16, 7, 0, 0, 0, time.Local) {
		t.Errorf("next = %v", got)
	}
	t.Setenv("HAGOS_PLUGIN_CONFIG", "")
	c, _ = loadConfig()
	if got := c.nextAt(thu); got != time.Date(2026, 11, 13, 7, 0, 0, 0, time.Local) {
		t.Errorf("next = %v", got)
	}
	for conf, want := range map[string]string{
		`{"at": ["7am"]}`:          "plugins.digest.at",
		`{"days": ["monday"]}`:     "plugins.digest.days",
		`{"model": "--dangerous"}`: "plugins.digest.model",
		`{"at": "07:00"}`:          "[plugins.digest]",
	} {
		t.Setenv("HAGOS_PLUGIN_CONFIG", conf)
		if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", conf, err)
		}
	}
}

func TestDescribe(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"describe"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	var d struct {
		Hooks []string `json:"hooks"`
		Page  string   `json:"page"`
	}
	if err := json.Unmarshal(out.Bytes(), &d); err != nil || strings.Join(d.Hooks, ",") != "watch,doctor" || d.Page == "" {
		t.Errorf("describe = %s (%v)", out.String(), err)
	}
}

// fakeWorld is the world without claude, gh or Hagos.
func fakeWorld(repos []repo, notes *[]notice) *world {
	return &world{
		repos: func(context.Context) ([]repo, error) { return repos, nil },
		summarize: func(context.Context, string, digest) (string, error) {
			return "**All good.**\n\n## repo\n\n- **Init**: it starts.", nil
		},
		prs: func(context.Context, []repoChanges) []digestPR { return nil },
		notify: func(n notice) error {
			*notes = append(*notes, n)
			return nil
		},
	}
}

func TestWatchSendsWhenDue(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	primary, _, run := gitRepoWithOrigin(t)
	run(primary, "config", "user.name", "t") // the commits are yours
	var notes []notice
	w := fakeWorld([]repo{{Name: "repo", Path: primary}}, &notes)
	cfg, _ := loadConfig()
	ctx := context.Background()

	// The first look only notes the time: the first digest covers from there.
	start := time.Date(2026, 11, 12, 8, 0, 0, 0, time.Local)
	if err := tick(ctx, w, cfg, start); err != nil || !loadState().Last.Equal(start) {
		t.Fatalf("first tick: %v, last %v", err, loadState().Last)
	}
	// Not due yet.
	if err := tick(ctx, w, cfg, start.Add(time.Hour)); err != nil || len(notes) != 0 {
		t.Fatalf("early tick: %v, %d notes", err, len(notes))
	}
	// Due: the commit from before (since a day back, there was no head) is new.
	st := loadState()
	st.Last = time.Now().Add(-48 * time.Hour)
	saveState(st)
	now := time.Now()
	if err := tick(ctx, w, cfg, now); err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 || notes[0].Title != "1 change in 1 repo" || notes[0].Page != digestStamp(now)+"/" || !strings.Contains(notes[0].Body, "All good.") {
		t.Fatalf("notes = %+v", notes)
	}
	if info, err := readDigest(digestStamp(now), true); err != nil || info.Summary != "All good." {
		t.Errorf("saved = %+v, %v", info, err)
	}
	if st := loadState(); !st.Last.Equal(now) || st.Heads[primary] == "" {
		t.Errorf("state = %+v", st)
	}
	// Nothing new: nothing is sent, but the time moves on.
	later := now.Add(48 * time.Hour)
	if err := tick(ctx, w, cfg, later); err != nil || len(notes) != 1 || !loadState().Last.Equal(later) {
		t.Errorf("again: %v, %d notes", err, len(notes))
	}
}

func TestSendWaitsForAnother(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	unlock, err := lock()
	if err != nil || unlock == nil {
		t.Fatalf("lock: %v", err)
	}
	defer unlock()
	var notes []notice
	w := fakeWorld(nil, &notes)
	cfg, _ := loadConfig()
	if _, err := sendDigest(context.Background(), w, cfg, time.Now()); !errors.Is(err, errBusy) {
		t.Errorf("send while another runs: %v", err)
	}
	// The watch skips it quietly; the one that holds the lock moves Last on.
	st := state{Last: time.Now().Add(-72 * time.Hour)}
	saveState(st)
	if err := tick(context.Background(), w, cfg, time.Now()); err != nil {
		t.Errorf("tick while another runs: %v", err)
	}
}

func TestWatchNotifiesOnStdout(t *testing.T) {
	var out bytes.Buffer
	w := newWorld(&out, true)
	if err := w.notify(notice{Title: "3 changes", Body: "a\nb", Page: "x/"}); err != nil {
		t.Fatal(err)
	}
	var line struct {
		Notify notice `json:"notify"`
	}
	if err := json.Unmarshal(out.Bytes(), &line); err != nil || line.Notify.Title != "3 changes" || line.Notify.Page != "x/" ||
		strings.Count(out.String(), "\n") != 1 {
		t.Errorf("line = %q (%v)", out.String(), err)
	}
}

func TestMigrate(t *testing.T) {
	core := t.TempDir()
	t.Setenv("HAGOS_PLUGIN_STATE", filepath.Join(core, "plugins", "digest"))
	os.MkdirAll(filepath.Join(core, "digests", "2026-11-13-0700"), 0o755)
	os.WriteFile(filepath.Join(core, "digests", "2026-11-13-0700.md"), []byte("Fri 13 Nov 07:00, 1 change in 1 repo\n\n**Hi.**\n"), 0o644)
	os.WriteFile(filepath.Join(core, "digests", "2026-11-13-0700", "index.html"), []byte(oldBackLink+"← Hagos</a><p>hi</p>"), 0o644)
	os.WriteFile(filepath.Join(core, "digest.json"), []byte(`{"last":"2026-11-13T07:00:00Z","heads":{"/r":"abc"}}`), 0o644)
	if err := migrate(); err != nil {
		t.Fatal(err)
	}
	if st := loadState(); st.Heads["/r"] != "abc" || st.Last.IsZero() {
		t.Errorf("state = %+v", st)
	}
	if ids := digestIDs(); len(ids) != 1 || ids[0] != "2026-11-13-0700" || latestDigestPage() == "" {
		t.Errorf("digests = %v", ids)
	}
	if !fileExists(filepath.Join(pagesDir(), "index.html")) {
		t.Error("no index page after the move")
	}
	// The moved page links back to the app from one folder deeper.
	if page, _ := os.ReadFile(latestDigestPage()); !strings.Contains(string(page), `href="../../../../" hidden`) {
		t.Errorf("moved page = %s", page)
	}
	// Once only: new old files are left alone.
	os.WriteFile(filepath.Join(core, "digest.json"), []byte(`{"heads":{"/r":"new"}}`), 0o644)
	if err := migrate(); err != nil || loadState().Heads["/r"] != "abc" {
		t.Errorf("second migrate: %v, %+v", err, loadState())
	}
}

func TestCommands(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	t.Setenv("HAGOS_PLUGIN_ON", "false")
	ctx := context.Background()
	var out bytes.Buffer
	if err := run(ctx, nil, &out, &out); err != nil || !strings.Contains(out.String(), "Add [plugins.digest]") {
		t.Errorf("show without digests: %v %q", err, out.String())
	}
	out.Reset()
	if err := run(ctx, []string{"list", "-o", "json"}, &out, &out); err != nil || strings.TrimSpace(out.String()) != "[]" {
		t.Errorf("list: %v %q", err, out.String())
	}
	if err := run(ctx, []string{"send", "-o", "json"}, &out, &out); err == nil || !strings.Contains(err.Error(), "output format") {
		t.Errorf("send -o json: %v", err)
	}
	if err := run(ctx, []string{"show", "nope"}, &out, &out); err == nil || !strings.Contains(err.Error(), "not a digest") {
		t.Errorf("show nope: %v", err)
	}
	if err := run(ctx, []string{"bogus"}, &out, &out); err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("bogus: %v", err)
	}
	now := time.Date(2026, 11, 13, 7, 0, 0, 0, time.Local)
	d := digest{Since: now.Add(-24 * time.Hour), Text: "**Hi.**", Changes: []repoChanges{{Name: "a", Commits: []digestCommit{{Subject: "x"}}}}}
	if _, err := saveDigest(now, &d); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run(ctx, []string{"-o", "json"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	var info digestInfo
	if err := json.Unmarshal(out.Bytes(), &info); err != nil || info.ID != "2026-11-13-0700" || info.Summary != "Hi." || info.Text == "" {
		t.Errorf("show -o json = %s (%v)", out.String(), err)
	}
}

func TestReadDigest(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	os.MkdirAll(pagesDir(), 0o755)
	// A digest from before digest.json: the name and the first line say it.
	os.WriteFile(filepath.Join(pagesDir(), "2026-11-19-0700.md"),
		[]byte("Thu 19 Nov 07:00, 1 change in 1 repo (since Wed 18 Nov 07:00)\n\n**A small day.**\n\n## myapp\n\n- **Fix**: one.\n"), 0o644)
	old, err := readDigest("2026-11-19-0700", true)
	if err != nil || old.Changes != 1 || old.Repos != 1 || old.Title != "1 change in 1 repo" || old.Summary != "A small day." ||
		!strings.HasPrefix(old.Text, "**A small day.**") || old.At.Hour() != 7 {
		t.Errorf("old digest = %+v, %v", old, err)
	}
	if _, err := readDigest("../x", false); err == nil {
		t.Error("a path was taken as a digest id")
	}
	now := time.Date(2026, 11, 20, 7, 0, 0, 0, time.Local)
	d := digest{Since: now.Add(-24 * time.Hour), Text: "**Two things.**\n\n## myapp\n\n- **New**: a thing. (#4)",
		Changes: []repoChanges{{Name: "myapp", Commits: []digestCommit{{}, {}}}}}
	if _, err := saveDigest(now, &d); err != nil {
		t.Fatal(err)
	}
	if ids := digestIDs(); strings.Join(ids, ",") != "2026-11-19-0700,2026-11-20-0700" {
		t.Errorf("ids = %v", ids)
	}
	g, err := readDigest("2026-11-20-0700", true)
	if err != nil || g.Changes != 2 || g.Repos != 1 || g.Summary != "Two things." || !g.Since.Equal(d.Since) ||
		!strings.Contains(g.Text, "a thing") || g.Page == "" {
		t.Errorf("digest = %+v, %v", g, err)
	}
	if info, _ := readDigest("2026-11-20-0700", false); info.Text != "" || info.Title != "2 changes in 1 repo" {
		t.Errorf("without text = %+v", info)
	}
}

func TestRemoveUnfinished(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	now := time.Date(2026, 11, 13, 7, 0, 0, 0, time.Local)
	d := digest{Since: now, Text: "x", Changes: []repoChanges{{Name: "a", Commits: []digestCommit{{Subject: "x"}}}}}
	if _, err := saveDigest(now, &d); err != nil {
		t.Fatal(err)
	}
	// A run that was stopped after its downloads, before its text.
	stopped := digestFolder(now.Add(time.Hour))
	os.MkdirAll(stopped, 0o755)
	os.WriteFile(filepath.Join(stopped, "a-1-1.png"), []byte("png"), 0o644)
	removeUnfinished()
	if _, err := os.Stat(stopped); !os.IsNotExist(err) {
		t.Error("the stopped run's folder is still there")
	}
	if latestDigestPage() == "" {
		t.Error("a whole digest was removed")
	}
}

// A digest stopped halfway (the watch service stops) saves nothing, so the
// next run makes it whole.
func TestSendStopped(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	primary, _, run := gitRepoWithOrigin(t)
	run(primary, "config", "user.name", "t")
	var notes []notice
	w := fakeWorld([]repo{{Name: "repo", Path: primary}}, &notes)
	ctx, cancel := context.WithCancel(context.Background())
	w.summarize = func(context.Context, string, digest) (string, error) {
		cancel() // stopped while Claude writes
		return "", context.Canceled
	}
	cfg, _ := loadConfig()
	before := state{Last: time.Now().Add(-48 * time.Hour)}
	saveState(before)
	if _, err := sendDigest(ctx, w, cfg, time.Now()); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if st := loadState(); !st.Last.Equal(before.Last) || len(notes) != 0 || len(digestIDs()) != 0 {
		t.Errorf("state %+v, %d notes, %v digests", st, len(notes), digestIDs())
	}
	if dirs, _ := os.ReadDir(pagesDir()); len(dirs) != 0 {
		t.Errorf("left behind: %v", dirs)
	}
}

// The loops and plugins hagos stats says may be better as drafts come
// after the summary. When stats fails, the digest still goes out.
func TestDigestHints(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	primary, _, run := gitRepoWithOrigin(t)
	run(primary, "config", "user.name", "t")
	var notes []notice
	w := fakeWorld([]repo{{Name: "repo", Path: primary}}, &notes)
	w.hints = func(context.Context) ([]hint, error) {
		return []hint{{Repo: "o/app", Kind: "loop", Name: "app/ux`*x*", Merged: 6, FixedLater: 2, Percent: 33}}, nil
	}
	cfg, _ := loadConfig()
	st := state{Last: time.Now().Add(-48 * time.Hour)}
	d := makeDigest(context.Background(), w, cfg, []repo{{Name: "repo", Path: primary}}, st, false, "")
	want := "**Often fixed later (last 30 days), so maybe draft PRs only:**\n\n- `o/app`, loop `app/ux'*x*`: 6 merged, 2 fixed later (33%)\n"
	if !strings.Contains(d.body(), want) {
		t.Errorf("body = %q, want %q in it", d.body(), want)
	}
	if html := digestPage(d.head(time.Now()), d.body(), nil); !strings.Contains(html, "<code>app/ux&#39;*x*</code>") {
		t.Errorf("page = %s", html)
	}

	w.hints = func(context.Context) ([]hint, error) { return nil, errors.New("hagos stats: no such command") }
	d = makeDigest(context.Background(), w, cfg, []repo{{Name: "repo", Path: primary}}, st, false, "")
	if d.commits() == 0 || strings.Contains(d.body(), "Often fixed later") {
		t.Errorf("with stats failing: %d commits, body %q", d.commits(), d.body())
	}
}

// hagosHints keeps the groups stats suggests drafts for, and says when the
// Hagos is too old to have stats.
func TestHagosHints(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "hagos")
	t.Setenv("HAGOS", fake)
	write := func(script string) {
		if err := os.WriteFile(fake, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(`[ "$*" = "stats --dry-run -o json" ] || { echo "args: $*" >&2; exit 1; }
cat <<'JSON'
{"since": "2026-11-14T00:00:00Z", "repos": [{"repo": "o/app", "work": [
  {"kind": "you", "merged": 40, "fixed_later": 20, "percent": 50},
  {"kind": "loop", "name": "app/ux", "merged": 6, "fixed_later": 2, "percent": 33, "suggest": "draft"}]}]}
JSON
`)
	hints, err := hagosHints(context.Background())
	if want := []hint{{Repo: "o/app", Kind: "loop", Name: "app/ux", Merged: 6, FixedLater: 2, Percent: 33}}; err != nil || !reflect.DeepEqual(hints, want) {
		t.Errorf("hints = %+v, %v", hints, err)
	}
	// A Hagos from before stats takes it as a prompt; --dry-run makes it
	// only print what it would do.
	write(`echo "Would start an agent in app on branch you/stats"`)
	if _, err := hagosHints(context.Background()); err == nil || !strings.Contains(err.Error(), "older than this plugin") {
		t.Errorf("an old Hagos: %v", err)
	}
	write(`echo "unknown option --dry-run" >&2; exit 1`)
	if _, err := hagosHints(context.Background()); err == nil || !strings.Contains(err.Error(), "unknown option") {
		t.Errorf("a failing Hagos: %v", err)
	}
}
