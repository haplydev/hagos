package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/git"
)

// The digest shows the pictures and videos from the descriptions of the PRs
// it covers. GitHub signs attachment links for a few minutes only, so the
// digest downloads them when it is made, next to a page that shows them:
// digests/<stamp>/index.html.

// digestPR is a merged PR the digest covers, with its attachments.
type digestPR struct {
	Repo   string   `json:"repo"`
	Number int      `json:"number"`
	Title  string   `json:"title"`
	URL    string   `json:"url"`
	Body   string   `json:"-"`     // the description, in Markdown, for the summary
	Media  []string `json:"-"`     // signed links, valid for minutes
	Files  []string `json:"files"` // the downloaded copies, in the digest's folder
}

// prNumberRe finds the PR in a squash commit ("Fix login (#41)") or a merge
// commit ("Merge pull request #41 from ...").
var prNumberRe = regexp.MustCompile(`\(#(\d+)\)\s*$|^Merge pull request #(\d+)\b`)

func prNumber(subject string) int {
	m := prNumberRe.FindStringSubmatch(subject)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(config.FirstNonEmpty(m[1], m[2]))
	return n
}

var mediaSrc = regexp.MustCompile(`<(?:img|video)\b[^>]*?\ssrc="([^"]+)"`)

// attachmentLinks are the pictures and videos people put in a PR description,
// from GitHub's HTML of it. Badges and other outside images (camo) are left out.
func attachmentLinks(bodyHTML string) []string {
	var links []string
	for _, m := range mediaSrc.FindAllStringSubmatch(bodyHTML, -1) {
		link := html.UnescapeString(m[1])
		u, err := url.Parse(link)
		if err != nil || u.Scheme != "https" {
			continue
		}
		ok := u.Host == "private-user-images.githubusercontent.com" || u.Host == "user-images.githubusercontent.com" ||
			(u.Host == "github.com" && strings.HasPrefix(u.Path, "/user-attachments/"))
		if ok && !slices.Contains(links, link) {
			links = append(links, link)
		}
	}
	return links
}

// Limits, so one PR full of videos does not fill the disk.
const (
	maxMediaPerPR    = 8
	maxDigestMedia   = 60
	maxMediaBytes    = 50 << 20
	maxDigestPRCheck = 40 // PRs asked about per repo
)

// digestPRs reads the PRs behind the commits from GitHub, with gh: one
// question per repo. A repo not on GitHub, or without gh, has none.
func digestPRs(changes []repoChanges) []digestPR {
	if _, err := exec.LookPath("gh"); err != nil {
		return nil
	}
	var prs []digestPR
	for _, rc := range changes {
		if rc.Slug == "" {
			continue
		}
		var numbers []int
		for _, c := range rc.Commits {
			if n := prNumber(c.Subject); n > 0 && !slices.Contains(numbers, n) && len(numbers) < maxDigestPRCheck {
				numbers = append(numbers, n)
			}
		}
		if len(numbers) == 0 {
			continue
		}
		found, err := fetchPRs(rc.Slug, numbers)
		if err != nil {
			fmt.Fprintf(os.Stderr, "digest: PRs of %s: %v\n", rc.Name, err)
		}
		for _, pr := range found {
			pr.Repo = rc.Name
			prs = append(prs, pr)
		}
	}
	return prs
}

// fetchPRs asks GitHub for some PRs of one repo, in the order given. PRs it
// does not know (a number from another repo) are left out.
func fetchPRs(slug string, numbers []int) ([]digestPR, error) {
	owner, name, _ := strings.Cut(slug, "/")
	var q strings.Builder
	q.WriteString("query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {")
	for _, n := range numbers {
		fmt.Fprintf(&q, " pr%d: pullRequest(number: %d) { number title url body bodyHTML }", n, n)
	}
	q.WriteString(" } }")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// A missing PR makes gh fail, but the others are still in the answer.
	out, runErr := exec.CommandContext(ctx, "gh", "api", "graphql", "-f", "query="+q.String(),
		"-f", "owner="+owner, "-f", "name="+name).Output()
	var res struct {
		Data struct {
			Repository map[string]*struct {
				Number   int    `json:"number"`
				Title    string `json:"title"`
				URL      string `json:"url"`
				Body     string `json:"body"`
				BodyHTML string `json:"bodyHTML"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		if runErr != nil {
			return nil, fmt.Errorf("%s", git.GHError(runErr))
		}
		return nil, err
	}
	var prs []digestPR
	for _, n := range numbers {
		p := res.Data.Repository["pr"+strconv.Itoa(n)]
		if p == nil {
			continue
		}
		pr := digestPR{Number: p.Number, Title: p.Title, URL: p.URL, Body: p.Body, Media: attachmentLinks(p.BodyHTML)}
		if len(pr.Media) > maxMediaPerPR {
			pr.Media = pr.Media[:maxMediaPerPR]
		}
		prs = append(prs, pr)
	}
	return prs, nil
}

func (d digest) mediaCount() int {
	n := 0
	for _, pr := range d.PRs {
		n += len(pr.Media)
	}
	return n
}

// downloadMedia saves each PR's attachments in dir, as <repo>-<pr>-<n>.<ext>,
// a few at a time, before their links run out. One that fails is left out.
func downloadMedia(prs []digestPR, dir string) {
	type job struct {
		pr   int
		name string
		link string
		file string
	}
	var jobs []*job
	for i, pr := range prs {
		for j, link := range pr.Media {
			if len(jobs) < maxDigestMedia {
				jobs = append(jobs, &job{pr: i, name: fmt.Sprintf("%s-%d-%d", config.Slugify(pr.Repo, 40), pr.Number, j+1), link: link})
			}
		}
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for _, jb := range jobs {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			file, err := downloadFile(jb.link, dir, jb.name)
			if err != nil {
				pr := prs[jb.pr]
				fmt.Fprintf(os.Stderr, "digest: %s #%d: %v\n", pr.Repo, pr.Number, err)
			}
			jb.file = file
		})
	}
	wg.Wait()
	for _, jb := range jobs {
		if jb.file != "" {
			prs[jb.pr].Files = append(prs[jb.pr].Files, jb.file)
		}
	}
}

// downloadFile saves link in dir as name plus the extension of its type, and
// returns the file name. Only images and videos are kept.
func downloadFile(link, dir, name string) (string, error) {
	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Get(link)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s", resp.Status)
	}
	// Only types we know: an SVG (or HTML) could run scripts where it is served.
	typ, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	ext := mediaExt(typ)
	if ext == "" {
		return "", fmt.Errorf("not a picture or video we keep (%s)", config.FirstNonEmpty(typ, "no type"))
	}
	file := name + ext
	f, err := os.Create(filepath.Join(dir, file))
	if err != nil {
		return "", err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, maxMediaBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxMediaBytes {
		err = fmt.Errorf("larger than %d MB", maxMediaBytes>>20)
	}
	if err != nil {
		_ = os.Remove(filepath.Join(dir, file))
		return "", err
	}
	return file, nil
}

func mediaExt(typ string) string {
	switch typ {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "video/mp4":
		return ".mp4"
	case "video/quicktime":
		return ".mov"
	case "video/webm":
		return ".webm"
	}
	return ""
}

func isVideo(file string) bool {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".mp4", ".mov", ".webm":
		return true
	}
	return false
}

// digestPage is the digest as a web page: the summary (Markdown), then the PRs with
// their pictures and videos, which are files next to it.
func digestPage(head, text string, prs []digestPR) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Morning summary</title>
<style>
:root { color-scheme: light dark; --bg: #fff; --fg: #1f2328; --faint: #656d76; --line: #d0d7de; --accent: #0969da; --code: #eff1f3; }
@media (prefers-color-scheme: dark) { :root { --bg: #0d1117; --fg: #e6edf3; --faint: #8d96a0; --line: #30363d; --accent: #4493f8; --code: #262c36; } }
body { margin: 0; background: var(--bg); color: var(--fg); font: 16px/1.5 -apple-system, system-ui, sans-serif; }
main { max-width: 760px; margin: 0 auto; padding: 16px 16px 48px; }
a { color: var(--accent); }
.back { display: inline-block; margin-bottom: 8px; text-decoration: none; }
.head { color: var(--faint); font-size: 14px; }
.text { overflow-wrap: anywhere; }
.text > p:first-child { font-size: 18px; }
.text h2 { font-size: 20px; margin: 28px 0 8px; }
.text h3, .text h4 { font-size: 17px; margin: 20px 0 6px; }
.text ul { margin: 8px 0; padding-left: 22px; }
.text li { margin: 6px 0; }
.text li > ul { margin: 4px 0; }
code { font: 14px ui-monospace, SFMono-Regular, Menlo, monospace; background: var(--code); padding: 1px 5px; border-radius: 4px; }
h2.media { font-size: 18px; margin: 32px 0 8px; border-top: 1px solid var(--line); padding-top: 16px; }
h3 { font-size: 16px; margin: 20px 0 8px; }
h3 .repo { color: var(--faint); font-weight: normal; }
img, video { display: block; max-width: 100%%; height: auto; margin: 0 0 12px; border: 1px solid var(--line); border-radius: 6px; }
</style></head><body><main>
`)
	// From the phone app (/api/digests/<stamp>/) back to it; not for the file on the Mac.
	b.WriteString(`<a class="back" href="../../../" hidden>← agentctl</a>
<script>if (location.protocol !== "file:") document.querySelector(".back").hidden = false;</script>
`)
	links := map[string]string{}
	for _, pr := range prs {
		links[pr.Repo+"#"+strconv.Itoa(pr.Number)] = pr.URL
	}
	link := func(repo string, n int) string { return links[repo+"#"+strconv.Itoa(n)] }
	fmt.Fprintf(&b, "<p class=\"head\">%s</p>\n<div class=\"text\">\n%s</div>\n", html.EscapeString(head), summaryHTML(text, link))
	shown := false
	for _, pr := range prs {
		if len(pr.Files) == 0 {
			continue
		}
		if !shown {
			b.WriteString("<h2 class=\"media\">From the pull requests</h2>\n")
			shown = true
		}
		fmt.Fprintf(&b, "<h3><span class=\"repo\">%s</span> <a href=\"%s\">#%d %s</a></h3>\n",
			html.EscapeString(pr.Repo), html.EscapeString(pr.URL), pr.Number, html.EscapeString(pr.Title))
		for _, f := range pr.Files {
			src := html.EscapeString(url.PathEscape(f))
			if isVideo(f) {
				fmt.Fprintf(&b, "<video src=\"%s\" controls playsinline preload=\"metadata\"></video>\n", src)
			} else {
				fmt.Fprintf(&b, "<a href=\"%s\"><img src=\"%s\" alt=\"\" loading=\"lazy\"></a>\n", src, src)
			}
		}
	}
	b.WriteString("</main></body></html>\n")
	return b.String()
}

// handleDigestLatest sends the phone app to the newest digest's page.
func handleDigestLatest(w http.ResponseWriter, _ *http.Request) {
	page := latestDigestPage()
	if page == "" {
		http.Error(w, "no digest yet", http.StatusNotFound)
		return
	}
	stamp := filepath.Base(filepath.Dir(page))
	// Relative, so it works wherever the app is served (http.Redirect makes it absolute).
	w.Header().Set("Location", "../digests/"+stamp+"/")
	w.WriteHeader(http.StatusFound)
}

var digestFileRe = regexp.MustCompile(`^[\w-]+\.[a-z0-9]+$`)

// handleDigestFile sends a digest's page or one of its pictures and videos.
// http.ServeFile answers range requests, which phones need for video.
func handleDigestFile(w http.ResponseWriter, r *http.Request) {
	stamp, file := r.PathValue("stamp"), config.FirstNonEmpty(r.PathValue("file"), "index.html")
	if !digestStampRe.MatchString(stamp) || !digestFileRe.MatchString(file) {
		http.Error(w, "no such file", http.StatusNotFound)
		return
	}
	path := filepath.Join(digestDir(), stamp, file)
	if _, err := os.Stat(path); err != nil {
		http.Error(w, "no such file", http.StatusNotFound)
		return
	}
	if file == "index.html" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		data, _ := os.ReadFile(path)
		_, _ = w.Write(data)
		return
	}
	// The files are other people's. Even one that is not what it says must
	// not run scripts as the app.
	// img-src and media-src 'self' let a picture or video opened on its own show.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'; sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, path)
}
