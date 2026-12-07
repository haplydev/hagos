package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

// The phone app shows pages/index.html as "Ask". The page posts a question
// to the phone action, which starts `ask --save <id>` in the background
// and answers at once; the page then reads pages/answers/<id>.json until
// the answer is there.

//go:embed page.html
var pageHTML string

// answersKeep is how many answers the page keeps.
const answersKeep = 30

var answerID = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9a-f]{12}$`)

func pagesDir() string   { return filepath.Join(stateDir(), "pages") }
func answersDir() string { return filepath.Join(pagesDir(), "answers") }

// writePage puts the page in place, so the phone app links to it.
func writePage() error {
	path := filepath.Join(pagesDir(), "index.html")
	if old, err := os.ReadFile(path); err == nil && string(old) == pageHTML {
		return nil
	}
	return writeFile(path, []byte(pageHTML))
}

// savedAnswer is pages/answers/<id>.json.
type savedAnswer struct {
	ID       string    `json:"id"`
	Status   string    `json:"status"` // working, done or failed
	Question string    `json:"question"`
	At       time.Time `json:"at"`
	Error    string    `json:"error,omitempty"`
	*answer
}

func saveAnswer(id, question string, a *answer, askErr error, now time.Time) error {
	s := savedAnswer{ID: id, Status: "done", Question: question, At: now, answer: a}
	if askErr != nil {
		s.Status, s.Error, s.answer = "failed", askErr.Error(), nil
	}
	return writeAnswer(s)
}

func writeAnswer(s savedAnswer) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(answersDir(), s.ID+".json"), data)
}

// phoneQuestion is what the page posts.
type phoneQuestion struct {
	Question string `json:"question"`
	Repo     string `json:"repo"`
}

var repoArg = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._/-]*$`)

// phoneAsk starts a question from the phone app in the background, and
// prints its id. agentctl gives it 30 seconds; an answer takes minutes.
func phoneAsk(w *world, stdin io.Reader, stdout io.Writer) error {
	var q phoneQuestion
	if err := json.NewDecoder(io.LimitReader(stdin, 64<<10)).Decode(&q); err != nil {
		return fmt.Errorf("reading the question: %w", err)
	}
	q.Question, q.Repo = strings.TrimSpace(q.Question), strings.TrimSpace(q.Repo)
	switch {
	case q.Question == "":
		return errors.New("no question")
	case len(q.Question) > questionMax:
		return fmt.Errorf("the question is %d bytes; at most %d", len(q.Question), questionMax)
	case q.Repo != "" && !repoArg.MatchString(q.Repo):
		return fmt.Errorf("%q is no repo name", q.Repo)
	}
	if err := writePage(); err != nil {
		return err
	}
	now := w.now()
	id := now.UTC().Format("20060102-150405") + "-" + randomID()
	if err := writeAnswer(savedAnswer{ID: id, Status: "working", Question: q.Question, At: now}); err != nil {
		return err
	}
	if err := addToIndex(id); err != nil {
		return err
	}
	args := []string{"ask", "--save", id}
	if q.Repo != "" {
		args = append(args, "--repo", q.Repo)
	}
	args = append(args, "--", q.Question)
	if err := w.spawn(args); err != nil {
		_ = saveAnswer(id, q.Question, nil, err, now)
		return err
	}
	return json.NewEncoder(stdout).Encode(map[string]string{"id": id})
}

// addToIndex puts id last in answers/index.json, and removes the answers
// past the last answersKeep.
func addToIndex(id string) error {
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	path := filepath.Join(answersDir(), "index.json")
	var ids []string
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &ids)
	}
	ids = slices.DeleteFunc(append(ids, id), func(s string) bool { return !answerID.MatchString(s) })
	if n := len(ids) - answersKeep; n > 0 {
		for _, old := range ids[:n] {
			_ = os.Remove(filepath.Join(answersDir(), old+".json"))
		}
		ids = ids[n:]
	}
	data, _ := json.Marshal(ids)
	return writeFile(path, data)
}

// spawnSelf runs this plugin with args in the background, in its own
// session, so it lives on when agentctl stops waiting for the action.
// Its environment (the config, the state folder) is ours.
func spawnSelf(args []string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(self, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
