package main

import (
	"context"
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
// the answer is there. A question hagos answers instead of starting work
// (`ask --keep`) is saved there too. Under each answer, Do it posts to the
// work action, which starts work on it, and Ask more posts a follow-up to
// the phone action.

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
	// Worked is when Do it started work on the answer: once is enough.
	Worked *time.Time `json:"worked,omitempty"`
	*answer
}

// newAnswerID is a new id for a saved answer: the time, and a random
// part so two at once differ.
func newAnswerID(now time.Time) string {
	return now.UTC().Format("20060102-150405") + "-" + randomID()
}

// loadAnswer reads pages/answers/<id>.json.
func loadAnswer(id string) (savedAnswer, error) {
	var s savedAnswer
	if !answerID.MatchString(id) {
		return s, fmt.Errorf("%q is no answer id", id)
	}
	data, err := os.ReadFile(filepath.Join(answersDir(), id+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return s, fmt.Errorf("no answer %s: the last %d are kept", id, answersKeep)
	}
	if err != nil {
		return s, err
	}
	// json fills an embedded pointer to an unexported type only when it
	// is there.
	s.answer = &answer{}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, fmt.Errorf("answer %s: %w", id, err)
	}
	if s.Status != "done" {
		s.answer = nil
		return s, nil
	}
	// The saved file has the question and the id once, at the top.
	s.answer.Question, s.answer.ID = s.Question, s.ID
	return s, nil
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
	Follow   string `json:"follow"` // Ask more: the id of the answer this follows up on
}

var repoArg = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._/-]*$`)

// phoneAsk starts a question from the phone app in the background, and
// prints its id. Hagos gives it 30 seconds; an answer takes minutes.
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
	if q.Follow != "" {
		before, err := loadAnswer(q.Follow)
		if err != nil {
			return err
		}
		if before.Status != "done" {
			return errors.New("that answer is not done: ask more when it is")
		}
	}
	if err := writePage(); err != nil {
		return err
	}
	now := w.now()
	id := newAnswerID(now)
	if err := addToIndex(savedAnswer{ID: id, Status: "working", Question: q.Question, At: now}, true); err != nil {
		return err
	}
	args := []string{"ask", "--save", id}
	if q.Repo != "" {
		args = append(args, "--repo", q.Repo)
	}
	if q.Follow != "" {
		args = append(args, "--follow", q.Follow)
	}
	args = append(args, "--", q.Question)
	if err := w.spawn(args); err != nil {
		_ = saveAnswer(id, q.Question, nil, err, now)
		return err
	}
	return json.NewEncoder(stdout).Encode(map[string]string{"id": id})
}

// maxWorking is how many questions from the phone may be answered at
// once: each runs a model for minutes, and a double tap should not pay
// twice.
const maxWorking = 2

// lostAfter is when an answer still working is taken as lost (the Mac
// slept, or the process was stopped): the ask gives up after about 12
// minutes. The page uses the same.
const lostAfter = 20 * time.Minute

// working tells if the saved answer id is still being made.
func working(id string, now time.Time) bool {
	var s struct {
		Status string    `json:"status"`
		At     time.Time `json:"at"`
	}
	data, err := os.ReadFile(filepath.Join(answersDir(), id+".json"))
	if err != nil || json.Unmarshal(data, &s) != nil {
		return false
	}
	return s.Status == "working" && now.Sub(s.At) < lostAfter
}

// errBusy is a question while maxWorking others are still answered.
var errBusy = fmt.Errorf("%d questions are still being answered; ask again when one is done", maxWorking)

// addToIndex writes the working answer a and puts it last in
// answers/index.json, unless limit and maxWorking others are working. It
// removes the answers past the last answersKeep, but never one still
// working.
func addToIndex(a savedAnswer, limit bool) error {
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
	ids = slices.DeleteFunc(ids, func(s string) bool { return !answerID.MatchString(s) })
	busy := 0
	for _, id := range ids {
		if working(id, a.At) {
			busy++
		}
	}
	if limit && busy >= maxWorking {
		return errBusy
	}
	if err := writeAnswer(a); err != nil {
		return err
	}
	ids = append(ids, a.ID)
	for i := 0; len(ids) > answersKeep && i < len(ids); {
		if working(ids[i], a.At) {
			i++
			continue
		}
		_ = os.Remove(filepath.Join(answersDir(), ids[i]+".json"))
		ids = slices.Delete(ids, i, i+1)
	}
	data, _ := json.Marshal(ids)
	return writeFile(path, data)
}

// spawnSelf runs this plugin with args in the background, in its own
// session, so it lives on when Hagos stops waiting for the action.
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

// workTimeout is how long hagos may take to put the work in the queue.
// Hagos gives the action 30 seconds.
const workTimeout = 25 * time.Second

// phoneWork is Do it under an answer on the page: it starts work on the
// answer, with the question and the answer as the prompt, in the first
// repo it was read in. hagos --detach puts it in the queue, which the
// watch service starts within seconds, so this answers at once. An answer
// gets work once: a second tap, or two at once, is refused.
func phoneWork(ctx context.Context, w *world, stdin io.Reader, stdout io.Writer) error {
	var in struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(io.LimitReader(stdin, 64<<10)).Decode(&in); err != nil {
		return fmt.Errorf("reading the answer id: %w", err)
	}
	s, err := markWorked(in.ID, w.now(), true)
	if err != nil {
		return err
	}
	r := s.Repos[0]
	ctx, cancel := context.WithTimeout(ctx, workTimeout)
	defer cancel()
	out, err := w.run(ctx, "", "", hagos(), "--detach", "--work", "--repo", r.Name, "--", workPrompt(s.answer))
	if err != nil {
		if _, uerr := markWorked(in.ID, w.now(), false); uerr != nil {
			err = fmt.Errorf("%w (and %v)", err, uerr)
		}
		return err
	}
	msg := "Work on it starts in " + r.Name + "."
	if line, _, _ := strings.Cut(strings.TrimSpace(out), "\n"); line != "" {
		msg += " " + line
	}
	return json.NewEncoder(stdout).Encode(map[string]string{"message": msg})
}

// markWorked sets (on) or clears the time Do it started work on the saved
// answer id, under the lock. Setting it fails when it is set: work on
// the answer started already.
func markWorked(id string, now time.Time, on bool) (savedAnswer, error) {
	unlock, err := lock()
	if err != nil {
		return savedAnswer{}, err
	}
	defer unlock()
	s, err := loadAnswer(id)
	if err != nil {
		return s, err
	}
	switch {
	case !on:
		s.Worked = nil
	case s.Status != "done" || s.answer == nil || len(s.Repos) == 0:
		return s, errors.New("that answer is not done: there is nothing to work on yet")
	case s.Worked != nil:
		return s, fmt.Errorf("work on this answer started at %s", s.Worked.Local().Format("15:04"))
	default:
		s.Worked = &now
	}
	return s, writeAnswer(s)
}
