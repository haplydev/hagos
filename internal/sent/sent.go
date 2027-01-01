// Package sent keeps a list of the prompts Hagos sends to an agent, in
// the worktree's .hagos/sent.jsonl: when, from where, and a hash of the
// text. The archive uses it to tell what you typed to an agent from what
// Hagos typed for you (your_messages), and so does the reviewer's prompt. Free text you type on the phone
// is not written, so it counts as yours.
package sent

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/git"
)

// File is where the list is, relative to the worktree.
const File = ".hagos/sent.jsonl"

// readMax is how much of the file Hashes reads. A line is about 120
// bytes, so this is many thousands of prompts.
const readMax = 4 << 20

// From says which part of Hagos sent a prompt.
const (
	FromStart      = "start"       // the task prompt an agent starts with
	FromSelfReview = "self_review" // hagos ship's self review
	FromPRText     = "pr_text"     // hagos ship's PR text
	FromReview     = "review"      // review findings
	FromReviewer   = "reviewer"    // the prompt a reviewer starts with
	FromFeedback   = "feedback"    // PR comments, merge conflicts and failed checks
	FromPrompt     = "prompt"      // hagos prompt (plugins too)
	FromPhone      = "phone"       // the phone's Actions sheet and Ship it
	FromPick       = "pick"        // notes from the element picker in the app
	FromComments   = "comments"    // your comments on lines of the diff
)

// Entry is one line of the file.
type Entry struct {
	At     time.Time `json:"at"`
	From   string    `json:"from,omitempty"`
	SHA256 string    `json:"sha256"`
}

// Hash is the hash of text as a session log has it. Harnesses and herdr
// may change line breaks and spaces (herdr takes one line), so only the
// words count.
func Hash(text string) string {
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(text), " ")))
	return hex.EncodeToString(sum[:])
}

// Record adds text to worktree's list. Write it before the prompt goes
// out: a prompt that failed to send leaves a line that matches nothing you
// typed, while one sent and not written would count as yours. Lines are
// short and appended in one write, so two at once do not mix.
func Record(worktree, from, text string) error {
	if worktree == "" || strings.TrimSpace(text) == "" {
		return nil
	}
	line, err := json.Marshal(Entry{At: time.Now().UTC().Truncate(time.Second), From: from, SHA256: Hash(text)})
	if err != nil {
		return err
	}
	err = git.InRoot(worktree, func(root *os.Root) error {
		if err := root.MkdirAll(filepath.Dir(File), 0o755); err != nil {
			return err
		}
		if err := regular(root); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		// os.Root on macOS sometimes says "no such file" when two make
		// the file at once (Go 1.27); a second try finds it.
		var f *os.File
		var err error
		for range 5 {
			f, err = root.OpenFile(File, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
			if !errors.Is(err, fs.ErrNotExist) {
				break
			}
		}
		if err != nil {
			return err
		}
		if _, err := f.Write(append(line, '\n')); err != nil {
			f.Close()
			return err
		}
		return f.Close()
	})
	if err != nil {
		return err
	}
	if r, err := git.Find(worktree); err == nil {
		_ = r.ExcludePath(worktree, ".hagos/")
	}
	return nil
}

// Last is when Hagos last sent a prompt to worktree's agent (to the
// second), or zero when the list is missing or empty. A reviewer's start
// prompt does not count: it went to another agent.
func Last(worktree string) time.Time {
	var last time.Time
	each(worktree, func(e Entry) {
		if e.From != FromReviewer && e.At.After(last) {
			last = e.At
		}
	})
	return last
}

// Hashes are the hashes in worktree's list. A missing file is an empty
// list; lines that are not an entry are skipped.
func Hashes(worktree string) map[string]bool {
	out := map[string]bool{}
	for hash := range Sources(worktree) {
		out[hash] = true
	}
	return out
}

// HashesIn are the hashes in the list at path: the archive's copy of a
// worktree's list.
func HashesIn(path string) map[string]bool {
	out := map[string]bool{}
	file, err := os.Open(path)
	if err != nil {
		return out
	}
	defer file.Close()

	_ = eachIn(file, func(e Entry) {
		if e.SHA256 != "" {
			out[e.SHA256] = true
		}
	})
	return out
}

// Sources says which part of Hagos sent each prompt in worktree's list
// (FromStart, ...), by the prompt's hash.
func Sources(worktree string) map[string]string {
	out := map[string]string{}
	each(worktree, func(e Entry) {
		if e.SHA256 != "" {
			out[e.SHA256] = e.From
		}
	})
	return out
}

// regular says why the list can not be opened. The agent can write in that
// folder, and opening a pipe hangs until someone opens its other end.
func regular(root *os.Root) error {
	info, err := root.Stat(File)
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a file", File)
	}
	return err
}

// each calls f with each entry in worktree's list, in order. Lines that are
// not an entry are skipped.
func each(worktree string, f func(Entry)) {
	_ = git.InRoot(worktree, func(root *os.Root) error {
		if err := regular(root); err != nil {
			return err
		}
		file, err := root.Open(File)
		if err != nil {
			return err
		}
		defer file.Close()
		return eachIn(file, f)
	})
}

// eachIn calls f with each entry in r. A line too long is an error: the
// lines before it still count.
func eachIn(r io.Reader, f func(Entry)) error {
	sc := bufio.NewScanner(io.LimitReader(r, readMax))
	sc.Buffer(make([]byte, 0, 4096), 64<<10)
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			f(e)
		}
	}
	return sc.Err()
}
