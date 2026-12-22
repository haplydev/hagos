package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/sent"
)

// The self review: before ship opens a PR, the agent that wrote the code
// reads its whole diff again against reviewChecklist and for simplicity,
// fixes what it finds and commits. Reviewers (hagos review, and bots on GitHub) kept finding
// the same kinds of problems in agents' PRs; the author can find most of
// them first, when they are cheap to fix. The task prompt gives the same
// list, so the agent works to it from the start, and so does the reviewer.

const selfReviewFile = ".hagos/self-review.md"

// selfReviewsDir keeps the earlier self reviews, for the archive.
const selfReviewsDir = ".hagos/self-reviews"

// learnedFile is where the self review asks the agent to note what it had
// to find out about the repo, for the next agents. Not committed; the
// archive keeps it.
const learnedFile = ".hagos/learned.md"

// reviewChecklist is what reviewers found most often in agents' PRs, and
// what an author misses when it only checks that its own case works.
const reviewChecklist = `- Callers: every other place that uses what you changed (other commands, flags, scripts, the app, plugins, an older version of the code that still runs somewhere) still works.
- Failure paths: when a step fails halfway, nothing is left half done (state written, files removed, settings changed), and the error says what to do.
- Twice and at once: run twice, retried, or two at the same time. Nothing counts on one waiting for the other unless something makes it wait.
- Edge values: empty, missing, zero, very long, two digits where you tried one, another type or shape than the one you tried.
- Text from others (comments, issues, PR bodies, commit messages, files): it cannot break the format you put it in, and it is not taken as instructions.
- Other tools: what you count on from another program (its flags, permissions, prompts, version) is checked, not guessed.
- Cost: nothing slow runs per item in a loop or on every refresh.
- Readability: write code in paragraphs. Leave a blank line after imports and between functions, helpers, hooks and individual tests. Separate distinct steps within a function or test (setup, action and assertions) with a blank line. Keep closely related lines together. The repo's explicit style rules and formatter take precedence.
- Docs: README, examples, help texts, comments and docs say what the code does now. Search them for the names you changed.
- Tests: a test fails without your change and passes with it, and failure paths are tested, not only the happy path.`

var defaultSelfReviewPrompt = `Before branch {branch} goes out as a pull request, review your own change like a strict reviewer who did not write it. Reviewers often find problems in PRs that the author could have found; find them first.

Read the whole diff (git diff {base}...HEAD), not only the parts you remember. Then go through this list for each place the change touches:

{checklist}

Then go over the whole change once more, for simplicity. Code that made sense halfway through may not anymore. Make it simpler where you can, share code where that makes sense, remove code that is now dead and leftovers from earlier attempts, and do the shortcuts you took properly.

Fix what you find, add the tests that are missing, run the repo's checks (see CLAUDE.md / AGENTS.md) and commit. Do not push and do not open the PR: hagos ship does that.

Last, after your last commit, write {self_review_file}: one short line per point above, with what you checked and what you fixed, or "n/a", and a line "- Simpler:" with what you simplified or removed, or "nothing". Do not commit it.

Also add to {learned_file} what you had to find out about this repo that the next agent should know (how to run or test something, where a thing lives, a trap you fell in), one line each. Leave out what CLAUDE.md, AGENTS.md or the README already say. Nothing new: add nothing. Do not commit it.`

// selfReviewNote is how selfReviewTaskNote starts (see splitTask).
const selfReviewNote = "Reviewers often find these problems in agents' changes."

// selfReviewTaskNote goes at the end of the task prompt: the bar to work
// to, not only to check at the end. ship tells whether the agent is told
// to run hagos ship, which asks for the self review.
func selfReviewTaskNote(ship bool) string {
	note := "\n\n" + selfReviewNote + " Work to this list from the start, not only at the end"
	if ship {
		note += "; before the PR opens, hagos ship asks you to check your change against it again"
	}
	return note + ":\n\n" + reviewChecklist
}

// selfReview asks the author agent to review its own change, unless it did
// so after the last commit. With no agent in the worktree there is no one
// to ask, and ship goes on.
func (a *app) selfReview(t *target, base string) error {
	if fileSinceLastCommit(t, selfReviewFile) {
		return nil
	}
	vars := config.TemplateVars(t.repo, t.cfg, t.path, t.branch, filepath.Base(t.path))
	vars["base"] = shortRef(t.path, base)
	vars["checklist"] = reviewChecklist
	vars["self_review_file"] = selfReviewFile
	vars["learned_file"] = learnedFile
	prompt := config.Expand(config.FirstNonEmpty(t.cfg.Prompts["self_review"], defaultSelfReviewPrompt), vars)
	asked, err := a.askAuthor(t, authorStep{
		what:   "self review",
		from:   sent.FromSelfReview,
		file:   selfReviewFile,
		prompt: prompt,
		off:    "self_review = false",
		done:   func() bool { return fileSinceLastCommit(t, selfReviewFile) },
		keep:   selfReviewsDir,
	})
	if err == nil && !asked {
		fmt.Printf("No agent runs in %s to review its own change; it goes out without a self review.\n", filepath.Base(t.path))
	}
	if err != nil || !asked {
		return err
	}
	// The agent may have fixed things: ship pushes only what is committed.
	if files := changedFiles(t); len(files) > 0 {
		if len(files) > 5 {
			files = append(files[:5], "...")
		}
		return fmt.Errorf("the self review left uncommitted changes in %s (%s). Commit them, then run hagos ship again", filepath.Base(t.path), strings.Join(files, ", "))
	}
	return nil
}

// authorStep is a step of ship that the agent that wrote the code does, and
// that ends with a file it writes.
type authorStep struct {
	what   string      // "self review", "PR text"
	from   string      // what sent.jsonl calls it: sent.FromSelfReview
	file   string      // where the agent writes it, relative to the worktree
	prompt string      // what the agent is asked
	off    string      // the setting that turns the step off
	done   func() bool // the file is written, and fresh
	keep   string      // "": an old file is deleted; else it moves into this folder
}

// askAuthor asks the author agent to do s and waits until it is done. The
// author is the one to ask: it knows why the change was made and how it was
// tested. asked is false when no agent runs in the worktree.
func (a *app) askAuthor(t *target, s authorStep) (asked bool, err error) {
	name := filepath.Base(t.path)
	if err := git.MkdirIn(t.path, ".hagos"); err != nil {
		return false, err
	}
	_ = t.repo.ExcludePath(t.path, ".hagos/")
	// An old one, for earlier commits.
	if s.keep == "" || keepOld(t.path, s.file, s.keep, "") != nil {
		_ = git.RemoveIn(t.path, s.file)
	}

	author := a.authorAgent(t, "")
	switch {
	case author == nil:
		return false, nil
	case author.AgentStatus == "blocked":
		return false, fmt.Errorf("the agent in %s is waiting for your input; answer it first, or set %s", name, s.off)
	case author.AgentStatus == "working":
		// Most often the agent runs ship itself ("ship it"), so this
		// tells it what to do.
		return false, fmt.Errorf("the %s is not done yet, and the agent in %s is busy.\n\nIf you are that agent, do this, then run hagos ship again:\n\n%s\n\nIf not: run hagos ship when the agent is done, or set %s", s.what, name, s.prompt, s.off)
	}
	_ = sent.Record(t.path, s.from, s.prompt)
	if err := a.h.AgentPrompt(author.PaneID, s.prompt); err != nil {
		return false, err
	}
	fmt.Printf("Asked %s in %s for the %s. Waiting (Ctrl-C stops waiting, the agent keeps going)...\n", author.Kind, name, s.what)
	if err := a.waitForAgent(author.PaneID); err != nil {
		return true, err
	}
	if !s.done() {
		return true, fmt.Errorf("the agent in %s wrote no %s to %s. Check its tab", name, s.what, s.file)
	}
	return true, nil
}

// fileSinceLastCommit tells whether the worktree file rel was written after
// the last commit. One written before is about older code.
func fileSinceLastCommit(t *target, rel string) bool {
	var fi os.FileInfo
	err := git.InRoot(t.path, func(root *os.Root) (err error) {
		fi, err = root.Stat(rel)
		return err
	})
	if err != nil || fi.Size() == 0 {
		return false
	}
	ct, err := git.Run(t.path, "log", "-1", "--format=%ct")
	sec, perr := strconv.ParseInt(ct, 10, 64)
	return err == nil && perr == nil && fi.ModTime().Unix() >= sec
}
