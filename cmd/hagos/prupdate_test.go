package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// Ship to an open PR puts a changed pr.md in its title and body, once,
// keeps the issue link, and keeps what people edited on GitHub.
func TestUpdatePRText(t *testing.T) {
	_, wt, run := gitRepoWithOrigin(t)
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", ".")
	run(wt, "commit", "-qm", "Add b")
	os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755)
	os.WriteFile(filepath.Join(wt, taskFile), []byte("Linear ENG-42 backend only\n"), 0o644)
	r, _ := git.Find(wt)
	tg := &target{repo: r, cfg: config.Default(), path: r.Checkout, branch: r.Branch}
	base := reviewBase(tg)
	const url = "https://github.com/o/r/pull/7"
	pr := &pullRequest{URL: url, State: "OPEN"}

	// A fake gh: view gives view.json, edit is logged.
	bin := t.TempDir()
	view, edits := filepath.Join(bin, "view.json"), filepath.Join(bin, "edits.log")
	gh := "#!/bin/sh\ncase \"$2\" in\n  view) cat '" + view + "' ;;\n  edit) printf '%s\\n' \"$@\" >> '" + edits + "' ;;\nesac\n"
	os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	onGitHub := func(title, body string) {
		data, _ := json.Marshal(map[string]string{"title": title, "body": body})
		os.WriteFile(view, data, 0o644)
	}
	editCount := func() int {
		data, _ := os.ReadFile(edits)
		return strings.Count(string(data), "\nedit\n")
	}
	writePR := func(text string) {
		os.WriteFile(filepath.Join(wt, prFile), []byte(text), 0o644)
		// Written before the newest commit: counts on an open PR.
		old := time.Now().Add(-time.Hour)
		os.Chtimes(filepath.Join(wt, prFile), old, old)
	}

	// The PR as ship opened it.
	a := &app{cfg: config.Default()}
	writePR("# Prune every hour\n\n## Summary\n\npruning runs every hour\n")
	title, body := a.buildPRText(tg, base, "Prune every hour", "## Summary\n\npruning runs every hour", true)
	recordPRSent(tg, prSent{URL: url, File: textHash("Prune every hour", "## Summary\n\npruning runs every hour"), Text: textHash(title, body)})
	onGitHub(title, body)
	if out := captureStdout(t, func() { a.updatePRText(tg, base, pr) }); out != "" || editCount() != 0 {
		t.Fatalf("pr.md did not change, yet: %q, %d edits", out, editCount())
	}

	// The agent changes pr.md: -n says so, and changes nothing.
	writePR("# Keep old runs\n\n## Summary\n\npruning is gone\n")
	a.o.dryRun = true
	out := captureStdout(t, func() { a.updatePRText(tg, base, pr) })
	if !strings.Contains(out, "would update the PR title and body") || !strings.Contains(out, "Fixes ENG-42\n\n## Summary\n\npruning is gone") || editCount() != 0 {
		t.Errorf("dry run: %d edits\n%s", editCount(), out)
	}
	a.o.dryRun = false
	// gh pr edit fails: nothing noted, so the next ship tries again.
	os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\ncase \"$2\" in\n  view) cat '"+view+"' ;;\n  edit) echo 'no access' >&2; exit 1 ;;\nesac\n"), 0o755)
	out = captureStdout(t, func() { a.updatePRText(tg, base, pr) })
	if !strings.Contains(out, "Could not update the PR text (gh pr edit: no access)") {
		t.Errorf("failed edit: %s", out)
	}
	os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755)
	out = captureStdout(t, func() { a.updatePRText(tg, base, pr) })
	data, _ := os.ReadFile(edits)
	if editCount() != 1 || !strings.Contains(string(data), "ENG-42: Keep old runs\n--body\nFixes ENG-42\n\n## Summary\n\npruning is gone") || !strings.Contains(out, "Updated the PR") {
		t.Fatalf("update: %s\n%s", data, out)
	}
	// Once: the next ship sends nothing.
	title, body = a.buildPRText(tg, base, "Keep old runs", "## Summary\n\npruning is gone", true)
	onGitHub(title, strings.ReplaceAll(body, "\n", "\r\n")) // as GitHub may give it back
	captureStdout(t, func() { a.updatePRText(tg, base, pr) })
	if editCount() != 1 {
		t.Errorf("sent the same text again: %d edits", editCount())
	}

	// Someone edits the body on GitHub; then the agent changes pr.md.
	onGitHub(title, body+"\n\nThanks @bob for the idea.")
	writePR("# Keep old runs\n\n## Summary\n\npruning is gone, and so is its flag\n")
	out = captureStdout(t, func() { a.updatePRText(tg, base, pr) })
	if editCount() != 1 || !strings.Contains(out, "edited on GitHub") || !strings.Contains(out, "--force") {
		t.Errorf("GitHub edit not kept: %d edits\n%s", editCount(), out)
	}
	a.o.force = true
	captureStdout(t, func() { a.updatePRText(tg, base, pr) })
	if editCount() != 2 {
		t.Errorf("--force did not replace it: %d edits", editCount())
	}
	a.o.force = false

	// A PR ship did not open (or opened before it kept track): left alone.
	os.Remove(filepath.Join(wt, prSentFile))
	writePR("# Keep old runs\n\n## Summary\n\nshorter\n")
	out = captureStdout(t, func() { a.updatePRText(tg, base, pr) })
	if editCount() != 2 || !strings.Contains(out, "not written by this ship") {
		t.Errorf("unknown PR text: %d edits\n%s", editCount(), out)
	}
	// ... unless it already says what pr.md says: then ship takes it as its own.
	title, body = a.buildPRText(tg, base, "Keep old runs", "## Summary\n\nshorter", true)
	onGitHub(title, body)
	if out := captureStdout(t, func() { a.updatePRText(tg, base, pr) }); out != "" {
		t.Errorf("same text: %q", out)
	}
	if _, ok := readPRSent(tg, url); !ok {
		t.Error("same text: not noted as ship's")
	}
	// Another PR for the branch starts over.
	if _, ok := readPRSent(tg, "https://github.com/o/r/pull/8"); ok {
		t.Error("the note of PR 7 counts for PR 8")
	}

	// pr_description = "commits": no agent text, nothing to update.
	writePR("# Something else\n\nbody\n")
	tg.cfg.PRDescription = "commits"
	if out := captureStdout(t, func() { a.updatePRText(tg, base, pr) }); out != "" || editCount() != 2 {
		t.Errorf("commits: %q", out)
	}
}

// A branch can check in links where ship reads and writes its PR files:
// .hagos itself, or the files. Neither may read or change a file outside
// the worktree.
func TestPRFilesStayInWorktree(t *testing.T) {
	for _, link := range []string{"folder", "file"} {
		t.Run(link, func(t *testing.T) {
			wt, outside := t.TempDir(), t.TempDir()
			secret := "# Secret title\n\nsecret body\n"
			for _, f := range []string{"pr.md", "pr-sent.json"} {
				os.WriteFile(filepath.Join(outside, f), []byte(secret), 0o644)
			}
			if link == "folder" {
				os.Symlink(outside, filepath.Join(wt, ".hagos"))
			} else {
				os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755)
				os.Symlink(filepath.Join(outside, "pr.md"), filepath.Join(wt, prFile))
				os.Symlink(filepath.Join(outside, "pr-sent.json"), filepath.Join(wt, prSentFile))
			}
			tg := &target{repo: &git.Repo{Primary: wt}, cfg: config.Default(), path: wt}
			if title, _, ok := parsePRFile(tg); ok {
				t.Errorf("read the PR text outside the worktree: %q", title)
			}
			if fileSinceLastCommit(tg, prFile) {
				t.Error("a file outside the worktree counts as written")
			}
			recordPRSent(tg, prSent{URL: "u", Text: "t"})
			for _, f := range []string{"pr.md", "pr-sent.json"} {
				if data, _ := os.ReadFile(filepath.Join(outside, f)); string(data) != secret {
					t.Errorf("%s outside the worktree changed: %q", f, data)
				}
			}
		})
	}
}

// Only a PR text that is not on the PR yet counts as new.
func TestNewPRFile(t *testing.T) {
	_, wt, _ := gitRepoWithOrigin(t)
	r, _ := git.Find(wt)
	tg := &target{repo: r, cfg: config.Default(), path: r.Checkout, branch: r.Branch}
	pr := &pullRequest{URL: "https://github.com/acme/ui/pull/1"}

	if _, got, ok := newPRFile(tg, pr); ok {
		t.Errorf("no file: %q", got)
	}
	if err := git.WriteIn(wt, prFile, []byte("# A button\n\nFor all.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if title, body, ok := newPRFile(tg, pr); !ok || title != "A button" || body != "For all." {
		t.Errorf("a new file: %q, %q, %v", title, body, ok)
	}

	recordPRSent(tg, prSent{URL: pr.URL, File: textHash("A button", "For all."), Text: "x"})
	if _, got, ok := newPRFile(tg, pr); ok {
		t.Errorf("used before: %q", got)
	}
}
