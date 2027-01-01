package ourapp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// An agent's answer to a question is free text, so it can't be in the list of
// fixed answers. A hub knows the ones it gave itself, and takes no others.

// replyAbout is what an agent's answer begins with: who asked for it, so
// nobody takes it for the words of Hagos. Said.Has reads it. Like the fixed
// answers, don't change it: add a new one next to it.
const replyAbout = ", from an agent that can only read the code. It can be wrong. To start work on this, mention me in a new comment and say what to do."

// The logins of GitHub Enterprise Managed Users have a _.
var replyHead = regexp.MustCompile(`^> Answer for @[A-Za-z0-9_-]+` + regexp.QuoteMeta(replyAbout) + `\n\n`)

// Reply is the comment with an agent's answer to a question of the user
// asker. ReplyMark goes after it, as after all comments.
func Reply(asker, text string) string {
	return "> Answer for @" + asker + replyAbout + "\n\n" + plain(text)
}

// plain is text as GitHub gives it back.
func plain(text string) string {
	return strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
}

// saidKept is how many answers a hub knows.
const saidKept = 5000

// Said is the file with the answers to questions that this hub let the App
// post: a hash of each, the oldest first. "" knows none.
type Said string

// SaidFile is where the bot plugin keeps them. state is the state folder of
// any plugin: they are next to each other.
func SaidFile(state string) Said {
	return Said(filepath.Join(filepath.Dir(state), "bot", "said.json"))
}

func saidHash(text string) string {
	sum := sha256.Sum256([]byte(plain(text)))
	return hex.EncodeToString(sum[:])
}

func (s Said) read() ([]string, error) {
	if s == "" {
		return nil, nil
	}
	data, err := os.ReadFile(string(s))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all []string
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, fmt.Errorf("%s: %w (remove it; then nothing starts on issues with an older answer of the bot)", string(s), err)
	}
	return all, nil
}

// Add notes the text of an answer, before the App posts it. Only one process
// may write the file: the watch of the bot plugin.
func (s Said) Add(text string) error {
	all, err := s.read()
	if err != nil {
		return err
	}
	hash := saidHash(text)
	if slices.Contains(all, hash) {
		return nil
	}
	all = append(all, hash)
	data, err := json.Marshal(all[max(0, len(all)-saidKept):])
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(string(s)), 0o700); err != nil {
		return err
	}
	tmp := string(s) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, string(s)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// Has tells whether body is a comment with one of the answers, and nothing
// more. A file it can't read has none: then the text counts as unknown.
func (s Said) Has(body string) bool {
	body = plain(strings.TrimSuffix(plain(body), ReplyMark))
	head := replyHead.FindString(body)
	if head == "" {
		return false
	}
	all, err := s.read()
	return err == nil && slices.Contains(all, saidHash(body[len(head):]))
}
