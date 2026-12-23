package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/haplydev/hagos/internal/git"
)

// Ship to an open PR also updates its title and body when the agent
// changed prFile since ship last used it: review fixes and PR comments
// change what a PR does, and a squash merge takes its commit text from the
// body. prSentFile keeps what ship last wrote, so the same text is not
// sent again, and so ship sees edits people made on GitHub and keeps them.

const prSentFile = ".hagos/pr-sent.json"

// prSent is what ship last wrote as a PR's text. Hashes, as the text itself
// is on GitHub.
type prSent struct {
	URL  string `json:"url"`  // the PR; a new PR starts over
	File string `json:"file"` // hash of the prFile title and body it used; "" for the commit list
	Text string `json:"text"` // hash of the title and body it wrote
}

// textHash hashes a PR title and body. GitHub's editor saves CRLF, and
// spaces at the ends do not count.
func textHash(title, body string) string {
	norm := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }
	sum := sha256.Sum256([]byte(norm(title) + "\n" + norm(body)))
	return hex.EncodeToString(sum[:])
}

// readPRSent reads what ship last wrote to the PR at url.
func readPRSent(t *target, url string) (prSent, bool) {
	var s prSent
	data, err := git.ReadIn(t.path, prSentFile)
	if err != nil || json.Unmarshal(data, &s) != nil || s.URL != url || s.Text == "" {
		return prSent{}, false
	}
	return s, true
}

// shippedPR is the URL of the PR ship last wrote from a worktree, or "".
func shippedPR(worktree string) string {
	var s prSent
	if data, err := git.ReadIn(worktree, prSentFile); err != nil || json.Unmarshal(data, &s) != nil {
		return ""
	}
	if !strings.HasPrefix(s.URL, "https://") {
		return "" // an agent can write the file: never a flag for gh
	}
	return s.URL
}

// recordPRSent notes what ship wrote to a PR. A failure only warns: the
// PR is written.
func recordPRSent(t *target, s prSent) {
	data, _ := json.Marshal(s)
	err := git.MkdirIn(t.path, ".hagos")
	if err == nil {
		_ = t.repo.ExcludePath(t.path, ".hagos/")
		err = git.WriteIn(t.path, prSentFile, data, 0o644) // a link there must not write outside
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Could not note the PR text in %s (%v); the next ship may take it for an edit on GitHub.\n", prSentFile, err)
	}
}

// viewPRText is the PR's title and body as they are on GitHub now.
func viewPRText(dir, url string) (title, body string, err error) {
	cmd := exec.Command("gh", "pr", "view", url, "--json", "title,body")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			return "", "", fmt.Errorf("gh pr view: %s", strings.TrimSpace(string(ee.Stderr)))
		}
		return "", "", err
	}
	var v struct{ Title, Body string }
	if err := json.Unmarshal(out, &v); err != nil {
		return "", "", fmt.Errorf("gh pr view: %w", err)
	}
	return v.Title, v.Body, nil
}

// updatePRText sets an open PR's title and body from prFile when the agent
// changed it since ship last used it (with -n: says it would). It leaves a
// text that was edited on GitHub since, or that ship did not write, unless
// --force. It is called after the push, so the text matches the code on
// GitHub; a failure is a note, as the push is done.
//
// On an open PR, prFile counts whenever its text differs from what ship
// last used, also when it was written before the newest commit: the PR
// already shows the older text, so a changed file is newer than that,
// whatever the order of commits. The rule for a new PR (written after the
// last commit) would make the agent write it again after every fix.
func (a *app) updatePRText(t *target, base string, pr *pullRequest) {
	fileTitle, fileBody, ok := newPRFile(t, pr)
	if !ok {
		return
	}
	last, known := readPRSent(t, pr.URL)
	title, body := a.buildPRText(t, base, fileTitle, fileBody, true)
	ghTitle, ghBody, err := viewPRText(t.path, pr.URL)
	if err != nil {
		fmt.Printf("Could not read the PR text, so it stays as it is: %v\n", err)
		return
	}
	now := textHash(ghTitle, ghBody)
	sent := prSent{URL: pr.URL, File: textHash(fileTitle, fileBody), Text: textHash(title, body)}
	switch {
	case now == sent.Text:
		if !a.o.dryRun {
			recordPRSent(t, sent) // it says this already
		}
		return
	case a.o.force:
	case !known:
		fmt.Printf("The PR text was not written by this ship, so %s is not put in it. hagos ship --force replaces the PR title and body with it.\n", prFile)
		return
	case now != last.Text:
		fmt.Printf("The PR title or body was edited on GitHub since ship wrote it, so ship keeps it and does not put %s in it. hagos ship --force replaces it.\n", prFile)
		return
	}
	if a.o.dryRun {
		fmt.Printf("would update the PR title and body from %s:\n\n%s\n\n%s\n", prFile, title, body)
		return
	}
	cmd := exec.Command("gh", "pr", "edit", pr.URL, "--title", title, "--body", body)
	cmd.Dir = t.path
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Printf("Could not update the PR text (gh pr edit: %s). Run hagos ship again to retry.\n", strings.TrimSpace(string(out)))
		return
	}
	recordPRSent(t, sent)
	fmt.Printf("Updated the PR title and body from %s.\n", prFile)
}

// newPRFile is the text in prFile when it may go on the open PR: ship has
// not used it yet. checkPrivateNames checks the same text.
func newPRFile(t *target, pr *pullRequest) (title, body string, ok bool) {
	if t.cfg.PRDescription == "commits" {
		return "", "", false
	}
	title, body, ok = parsePRFile(t)
	if !ok {
		return "", "", false
	}
	if last, known := readPRSent(t, pr.URL); known && last.File == textHash(title, body) {
		return "", "", false
	}
	return title, body, true
}
