package main

import (
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The saved digests are in the plugin's pages folder, which the phone app
// serves at api/plugins/digest/ (docs/plugins-plan.md, "page"):
//
//	pages/index.html          sends you on to the newest digest
//	pages/<stamp>.md          a digest's text
//	pages/<stamp>/index.html  its page, next to the PRs' pictures and videos
//	pages/<stamp>/digest.json its facts, for list and show -o json

func stateDir() string {
	if d := os.Getenv("AGENTCTL_PLUGIN_STATE"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "agentctl", "plugins", "digest")
}

func pagesDir() string { return filepath.Join(stateDir(), "pages") }

// keepDigests is how many old digests stay in the pages folder.
const keepDigests = 30

// digestStamp names one digest: <stamp>.md is its text, and the folder
// <stamp>/ its page with the PRs' attachments.
func digestStamp(now time.Time) string { return now.Format("2006-01-02-1504") }

var digestStampRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-\d{4}$`)

// digestFolder is where the digest made at now keeps its page and the PRs'
// attachments.
func digestFolder(now time.Time) string { return filepath.Join(pagesDir(), digestStamp(now)) }

// saveDigest writes the digest's text and its page, next to the PRs'
// attachments (makeDigest downloaded them), and removes the oldest digests.
// It returns the page's path.
func saveDigest(now time.Time, d *digest) (string, error) {
	dir := digestFolder(now)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// The facts of the first line as fields, for digest list -o json.
	info := digestInfo{ID: digestStamp(now), At: now, Since: d.Since, Changes: d.commits(), Repos: d.repos(), Title: d.title()}
	if data, err := json.Marshal(info); err == nil {
		_ = os.WriteFile(filepath.Join(dir, digestInfoFile), append(data, '\n'), 0o644)
	}
	page := filepath.Join(dir, "index.html")
	if err := os.WriteFile(page, []byte(digestPage(d.head(now), d.body(), d.PRs)), 0o644); err != nil {
		_ = os.RemoveAll(dir) // without the .md, pruning would never find it
		return "", err
	}
	// The .md comes last and whole: a digest without it is not one.
	if err := writeFileAtomic(dir+".md", []byte(d.fullText(now)), 0o644); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	files := digestFiles()
	for _, f := range files[:max(0, len(files)-keepDigests)] {
		_ = os.Remove(f)
		_ = os.RemoveAll(strings.TrimSuffix(f, ".md"))
	}
	if err := writeIndex(); err != nil {
		fmt.Fprintf(os.Stderr, "digest: the page that leads to the newest digest: %v\n", err)
	}
	return page, nil
}

// writeIndex writes pages/index.html, which sends the phone app on to the
// newest digest's page. Without one, the app shows no link.
func writeIndex() error {
	page := latestDigestPage()
	index := filepath.Join(pagesDir(), "index.html")
	if page == "" {
		err := os.Remove(index)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	stamp := filepath.Base(filepath.Dir(page))
	text := fmt.Sprintf(`<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="refresh" content="0; url=%[1]s/">
<title>Morning summary</title></head>
<body><p><a href="%[1]s/">The newest morning summary</a></p></body></html>
`, html.EscapeString(stamp))
	return writeFileAtomic(index, []byte(text), 0o644)
}

// digestInfo is one saved digest, as digest list and digest show -o json
// print it.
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
	dir := filepath.Join(pagesDir(), id)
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

// latestDigestPage is the newest digest's page, or "".
func latestDigestPage() string {
	files := digestFiles()
	if len(files) == 0 {
		return ""
	}
	page := filepath.Join(strings.TrimSuffix(files[len(files)-1], ".md"), "index.html")
	if !fileExists(page) {
		return ""
	}
	return page
}

// digestFiles are the saved digests, oldest first.
func digestFiles() []string {
	files, _ := filepath.Glob(filepath.Join(pagesDir(), "*.md"))
	slices.Sort(files)
	return files
}

// removeUnfinished removes the folders of digests that have no .md: a run
// that was stopped (the watch service stopped, or the config changed)
// after it downloaded the pictures but before it saved the text. Pruning
// only finds digests by their .md, so nothing else would remove them. Call
// it with the lock held, so no run is busy with one.
func removeUnfinished() {
	dirs, _ := os.ReadDir(pagesDir())
	for _, e := range dirs {
		if e.IsDir() && digestStampRe.MatchString(e.Name()) && !fileExists(filepath.Join(pagesDir(), e.Name()+".md")) {
			_ = os.RemoveAll(filepath.Join(pagesDir(), e.Name()))
		}
	}
}

// oldBackLink is the link back to the phone app on a page from before the
// digest was a plugin, when it was served from api/digests/<stamp>/.
const oldBackLink = `<a class="back" href="../../../" hidden>`

// fixBackLinks points the back links of moved pages to the app again: they
// are one folder deeper now (api/plugins/digest/<stamp>/).
func fixBackLinks() {
	pages, _ := filepath.Glob(filepath.Join(pagesDir(), "*", "index.html"))
	for _, page := range pages {
		data, err := os.ReadFile(page)
		if err != nil || !strings.Contains(string(data), oldBackLink) {
			continue
		}
		fixed := strings.Replace(string(data), oldBackLink, `<a class="back" href="../../../../" hidden>`, 1)
		_ = writeFileAtomic(page, []byte(fixed), 0o644)
	}
}

// lock makes sure only one digest is made at a time: the watch service's
// and one you send from a terminal would both send the same changes. It
// returns nil when another holds it.
func lock() (func(), error) {
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(stateDir(), "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, nil
	}
	return func() { f.Close() }, nil
}

// migrate moves the digests and their state from where agentctl kept them
// before the digest was a plugin (~/.local/state/agentctl/digest.json and
// digests/), so the next digest goes on from the last one. It only runs
// when the plugin has no state of its own yet.
func migrate() error {
	dir := stateDir()
	if filepath.Base(filepath.Dir(dir)) != "plugins" || fileExists(stateFile()) {
		return nil
	}
	core := filepath.Dir(filepath.Dir(dir))
	old := filepath.Join(core, "digest.json")
	if !fileExists(old) {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(pagesDir()); os.IsNotExist(err) {
		if err := os.Rename(filepath.Join(core, "digests"), pagesDir()); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("moving the old digests: %w", err)
		}
		fixBackLinks()
		_ = writeIndex()
	}
	// Last: once state.json is there, this never runs again.
	if err := os.Rename(old, stateFile()); err != nil && !fileExists(stateFile()) { // another run of the plugin may have moved it
		return fmt.Errorf("moving the digest state: %w", err)
	}
	return nil
}
