package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/git"
)

func TestDigestConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	dir := filepath.Join(home, "agentctl")
	os.MkdirAll(dir, 0o755)
	write := func(name, text string) { os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644) }

	write("config.toml", "[digest]\nat = [\"06:30\"]\nrepos = [\"myapp\"]\n")
	cfg, err := config.Load(&git.Repo{})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Digest == nil || cfg.Digest.At[0] != "06:30" || cfg.Digest.Repos[0] != "myapp" || cfg.Digest.ModelName() != "sonnet" {
		t.Errorf("digest = %+v", cfg.Digest)
	}

	// Without at it comes at 07:00.
	if got := (config.DigestConfig{}).Schedule().NextAt(time.Date(2026, 11, 12, 8, 0, 0, 0, time.Local)); got != time.Date(2026, 11, 13, 7, 0, 0, 0, time.Local) {
		t.Errorf("next = %v", got)
	}

	write("config.toml", "[digest]\nat = [\"7am\"]\n")
	if _, err := config.Load(&git.Repo{}); err == nil || !strings.Contains(err.Error(), "digest.at") {
		t.Errorf("bad at: %v", err)
	}

	write("config.toml", "[repos.myapp.digest]\nat = [\"07:00\"]\n")
	if _, err := config.Load(&git.Repo{}); err == nil || !strings.Contains(err.Error(), "top level") {
		t.Errorf("digest in a repo: %v", err)
	}

	// The hub's digest is the hub's: it does not run on the machines it syncs to.
	write("config.toml", "")
	write(config.HubConfigFile, "[digest]\n")
	if cfg, err := config.Load(&git.Repo{}); err != nil || cfg.Digest != nil {
		t.Errorf("hub digest = %+v, %v", cfg.Digest, err)
	}

	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, ".agentctl.toml"), []byte("[digest]\n"), 0o644)
	if _, err := config.Load(&git.Repo{Primary: repo, Name: "x"}); err == nil || !strings.Contains(err.Error(), "home config") {
		t.Errorf("digest in .agentctl.toml: %v", err)
	}
}

func TestRepoChangesSince(t *testing.T) {
	primary, _, run := gitRepoWithOrigin(t)
	// Someone else pushes to origin from another clone.
	other := filepath.Join(t.TempDir(), "other")
	origin := filepath.Join(filepath.Dir(primary), "origin.git")
	run(filepath.Dir(other), "clone", "-q", origin, other)
	commit := func(file, msg string) {
		os.WriteFile(filepath.Join(other, file), []byte(msg+"\n"), 0o644)
		run(other, "add", ".")
		run(other, "commit", "-qm", msg)
	}
	r := config.KnownRepo{Name: "repo", Path: primary}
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
		Body: "Adds `agentctl queue`.\n\n<!-- template -->\n![shot](https://github.com/user-attachments/assets/x)\n\n\nIt waits for a free machine."}}}
	p := digestPrompt(d, "Kari", true)
	for _, want := range []string{"  Files: queue.go +120 -3, logo.png (binary), old.go -9\n", "  Why.\n",
		"  PR description:\n  Adds `agentctl queue`.\n  \n  It waits for a free machine.\n"} {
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
	md := "**Two changes.**\n\n## myapp\n\n- **Queue**: `agentctl queue` waits, see [docs](https://x.y/z). (#41)"
	want := "Two changes.\n\nmyapp\n\n- Queue: agentctl queue waits, see docs. (#41)"
	if got := plainText(md); got != want {
		t.Errorf("plainText = %q", got)
	}
}

func TestSummaryHTML(t *testing.T) {
	md := `**Two changes in two repos.**

## myapp

- **Queue**: ` + "`agentctl <queue>`" + ` waits for a machine. (#41, #9)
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
		"<ul>\n<li><strong>Queue</strong>: <code>agentctl &lt;queue&gt;</code> waits for a machine. (<a href=\"https://github.com/o/myapp/pull/41\">#41</a>, #9)<ul>\n<li>nested &amp; more on two lines</li></ul>\n</li>\n<li><strong>Login</strong> fix by Ola (#40)</li></ul>",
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
	if !strings.HasPrefix(got, "a line of text\na line of text\n…") || len(got) > 40+len("\n… (agentctl digest shows all of it)") {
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
	if file, err := downloadFile(srv.URL+"/shot", dir, "app-41-1"); err != nil || file != "app-41-1.png" {
		t.Errorf("shot = %q, %v", file, err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "app-41-1.png")); string(data) != "png" {
		t.Errorf("saved %q", data)
	}
	if _, err := downloadFile(srv.URL+"/page", dir, "app-41-2"); err == nil {
		t.Error("a web page was saved as a picture")
	}
	if _, err := downloadFile(srv.URL+"/gone", dir, "app-41-3"); err == nil {
		t.Error("a 404 was saved")
	}
	if _, err := downloadFile(srv.URL+"/svg", dir, "app-41-4"); err == nil {
		t.Error("an SVG was saved: it could run scripts in the phone app")
	}

	// All of a digest's downloads, a few at a time, in the PRs' order.
	prs := []digestPR{
		{Repo: "My App", Number: 41, Media: []string{srv.URL + "/shot", srv.URL + "/gone", srv.URL + "/shot"}},
		{Repo: "api", Number: 7, Media: []string{srv.URL + "/shot"}},
	}
	more := t.TempDir()
	downloadMedia(prs, more)
	if got := fmt.Sprint(prs[0].Files, prs[1].Files); got != "[my-app-41-1.png my-app-41-3.png] [api-7-1.png]" {
		t.Errorf("files = %s", got)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("%d files in the folder, want 1", len(entries))
	}
}

func TestDigestPageAndFiles(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	now := time.Date(2026, 11, 13, 7, 0, 0, 0, time.Local)
	d := digest{Since: now.Add(-24 * time.Hour), Text: "agentctl\n- <Queue> work",
		Changes: []repoChanges{{Name: "agentctl", Commits: []digestCommit{{Subject: "Queue (#41)"}}}},
		PRs: []digestPR{
			{Repo: "agentctl", Number: 41, Title: "Queue & wait", URL: "https://github.com/o/r/pull/41"},
			{Repo: "agentctl", Number: 40, Title: "No pictures"},
		}}
	page, err := saveDigest(now, &d)
	if err != nil {
		t.Fatal(err)
	}
	// Pretend the downloads worked.
	dir := filepath.Dir(page)
	os.WriteFile(filepath.Join(dir, "agentctl-41-1.png"), []byte("png"), 0o644)
	d.PRs[0].Files = []string{"agentctl-41-1.png", "agentctl-41-2.mp4"}
	html := digestPage(d.head(now), d.body(), d.PRs)
	for _, want := range []string{"&lt;Queue&gt; work", "#41 Queue &amp; wait", `<img src="agentctl-41-1.png"`, `<video src="agentctl-41-2.mp4"`,
		`href="../../../" hidden`} {
		if !strings.Contains(html, want) {
			t.Errorf("page has no %q", want)
		}
	}
	if got := d.attachments("agentctl digest open"); got != "\n2 attachments from 1 PR: agentctl digest open\n" {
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

	// The phone app serves the page and its files, and nothing else.
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/digest/", handleDigestLatest)
	mux.HandleFunc("GET /api/digests/{stamp}/{file...}", handleDigestFile)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	if w := get("/api/digest/"); w.Code != http.StatusFound || w.Header().Get("Location") != "../digests/2026-11-13-0700/" {
		t.Errorf("latest: %d %q", w.Code, w.Header().Get("Location"))
	}
	if w := get("/api/digests/2026-11-13-0700/"); w.Code != 200 || !strings.Contains(w.Body.String(), "&lt;Queue&gt;") {
		t.Errorf("page: %d", w.Code)
	}
	if w := get("/api/digests/2026-11-13-0700/agentctl-41-1.png"); w.Code != 200 || w.Body.String() != "png" ||
		!strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("picture: %d %q %v", w.Code, w.Body.String(), w.Header())
	}
	for _, bad := range []string{"/api/digests/2026-11-13-0700/missing.png", "/api/digests/x/index.html",
		"/api/digests/2026-11-13-0700/..%2f..%2fdigest.json", "/api/digests/2026-11-13-0700/a/b.png"} {
		if w := get(bad); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", bad, w.Code)
		}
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
