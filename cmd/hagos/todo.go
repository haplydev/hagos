package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/todo"
)

// Steps only you can do (internal/todo). An agent adds one with hagos todo
// add and says if it comes before or after the merge. You tick it off here
// or in the phone app. One to do before the merge holds auto merge and the
// Merge button.

const todoUsage = `hagos todo [list] [--all] [-o json], add "<step>" --before-merge or --after-merge, done <n>..., reopen <n>...`

// checkTodo keeps the options of hagos todo add away from the rest.
func (o options) checkTodo() error {
	if !o.beforeMerge && !o.afterMerge {
		return nil
	}
	if len(o.args) < 2 || o.args[0] != "todo" || o.args[1] != "add" {
		return errors.New(`--before-merge and --after-merge are for hagos todo add "<step>"`)
	}
	if o.beforeMerge && o.afterMerge {
		return errors.New("--before-merge and --after-merge: pick one")
	}
	return nil
}

func (a *app) todoCmd(args []string) error {
	sub := "list"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	if a.o.repo != "" {
		return errors.New("hagos todo takes no --repo: the list has the steps of every repo, and add takes the repo you are in")
	}
	if sub != "list" && sub != "ls" && (a.o.all || a.o.output != "") {
		return errors.New("--all and -o are for hagos todo list")
	}

	switch sub {
	case "list", "ls":
		if len(args) > 0 {
			return errors.New(`hagos todo list takes no arguments; to add a step: hagos todo add "<step>"`)
		}
		return a.todoList()
	case "add":
		return a.todoAdd(strings.Join(args, " "))
	case "done", "reopen":
		return todoTick(sub == "done", args)
	}
	return fmt.Errorf("unknown todo command %q; usage: %s", sub, todoUsage)
}

func (a *app) todoList() error {
	db, err := todo.DB()
	if err != nil {
		return err
	}
	list, err := todo.List(db, a.o.all)
	if err != nil {
		return err
	}

	switch a.o.output {
	case "":
		printSteps(os.Stdout, list, time.Now())
		return nil
	case "json":
		return json.NewEncoder(os.Stdout).Encode(list)
	}
	return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
}

// printSteps prints each step whole: you need all of it to do it.
func printSteps(w io.Writer, list []todo.Step, now time.Time) {
	if len(list) == 0 {
		fmt.Fprintln(w, "No steps for you. Agents add one when only you can do it.")
		return
	}

	open := false
	for _, s := range list {
		open = open || s.Done.IsZero()
		facts := []string{fmt.Sprintf("#%d", s.ID)}
		switch {
		case !s.Done.IsZero():
		case s.BeforeMerge:
			facts = append(facts, "before the merge")
		case s.Path != "": // the worktree is there, so maybe it is too early
			facts = append(facts, "after the merge")
		}
		for _, v := range []string{s.Repo, s.Name, s.PR} {
			if v != "" {
				facts = append(facts, v)
			}
		}
		if s.Done.IsZero() {
			facts = append(facts, config.ShortDuration(now.Sub(s.Created))+" ago")
		} else {
			facts = append(facts, "done "+config.ShortDuration(now.Sub(s.Done))+" ago")
		}

		fmt.Fprintln(w, termSafe(strings.Join(facts, "  ")))
		for line := range strings.SplitSeq(termSafe(s.Text), "\n") {
			fmt.Fprintln(w, strings.TrimRight("    "+line, " "))
		}
		fmt.Fprintln(w)
	}
	if open {
		fmt.Fprintln(w, "hagos todo done <n> ticks one off.")
	}
}

func (a *app) todoAdd(text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New(`usage: hagos todo add "<step>" --before-merge or --after-merge`)
	}

	s := todo.Step{Text: text, BeforeMerge: a.o.beforeMerge}
	if a.r != nil && a.r.Primary != "" {
		s.Repo = git.OwnerName(a.r.Primary)
	}
	inWorktree := a.r != nil && a.r.Checkout != "" && a.r.Checkout != a.r.Primary
	switch {
	case !inWorktree && a.o.beforeMerge:
		return errors.New("--before-merge holds the PR of a worktree, so run it in that worktree")
	case inWorktree && !a.o.beforeMerge && !a.o.afterMerge:
		return errors.New("say when the step must be done: --before-merge (Hagos does not merge the PR until it is ticked off) or --after-merge")
	case inWorktree:
		s.Path, s.Name = a.r.Checkout, filepath.Base(a.r.Checkout)
		if pr := findPR(a.r.Checkout, a.r.Branch); pr != nil && pr.State != "CLOSED" {
			if pr.State == "MERGED" && s.BeforeMerge {
				return fmt.Errorf("PR #%d is merged already; add the step with --after-merge", pr.Number)
			}
			s.PR = pr.URL
		}
	}

	db, err := todo.DB()
	if err != nil {
		return err
	}
	s, added, err := todo.Add(db, s)
	if err != nil {
		return err
	}

	if added {
		fmt.Printf("Added step #%d. hagos todo lists it.\n", s.ID)
	} else {
		fmt.Printf("Step #%d says this already. hagos todo lists it.\n", s.ID)
	}
	if s.BeforeMerge {
		fmt.Println("Hagos does not merge the PR until it is ticked off.")
	}
	if on := memberName(); on != "" {
		fmt.Printf("The list is on %s and goes when that machine goes, so write the step in your last reply too.\n", on)
	}
	return nil
}

func todoTick(done bool, args []string) error {
	if len(args) == 0 {
		return errors.New("which one? Give its number from hagos todo")
	}
	var ids []int
	for _, s := range args {
		id, err := strconv.Atoi(strings.TrimPrefix(s, "#"))
		if err != nil || id <= 0 {
			return fmt.Errorf("%q is not the number of a step (see hagos todo)", s)
		}
		ids = append(ids, id)
	}

	db, err := todo.DB()
	if err != nil {
		return err
	}
	if err := todo.Tick(db, done, ids...); err != nil {
		return fmt.Errorf("%w (see hagos todo --all). Nothing is changed", err)
	}
	for _, id := range ids {
		if done {
			fmt.Printf("Ticked off #%d. hagos todo reopen %d takes it back.\n", id, id)
		} else {
			fmt.Printf("#%d is open again.\n", id)
		}
	}
	return nil
}

// memberName is what a hub calls this machine, or "" when no hub added it.
func memberName() string {
	if _, err := os.Stat(fleet.MachineNameFile()); err != nil {
		return ""
	}
	return fleet.LocalName()
}

// stepsBlock is the wait for the steps to do before the PR at url, of the
// worktree at path, merges. url is "" when there is no PR yet. It also waits
// when the list cannot be read: better late than merged too early.
func stepsBlock(path, url string) mergeBlock {
	db, err := todo.DB()
	var steps []todo.Step
	if err == nil {
		steps, err = todo.Holding(db, path, url)
	}
	if err != nil {
		return mergeBlock{reason: "Hagos cannot read the steps for you", detail: err.Error(), next: "Run hagos todo to see why."}
	}
	if len(steps) == 0 {
		return mergeBlock{}
	}

	b := mergeBlock{reason: "a step only you can do comes first"}
	if len(steps) > 1 {
		b.reason = fmt.Sprintf("%d steps only you can do come first", len(steps))
	}
	var texts, ids []string
	for _, s := range steps {
		texts = append(texts, config.Truncate(strings.Join(strings.Fields(termSafe(s.Text)), " "), 60))
		ids = append(ids, strconv.Itoa(s.ID))
	}
	cmd := "hagos todo done " + strings.Join(ids, " ")
	if on := memberName(); on != "" {
		cmd += " --on " + on
	}
	b.detail = shortList(texts)
	b.next = "When it is done: " + cmd
	return b
}

// shipStepsNote is what ship says of the steps to do before the merge, or "".
func shipStepsNote(path, url string) string {
	b := stepsBlock(path, url)
	if b.reason == "" {
		return ""
	}
	return "Hagos does not merge it now: " + b.reason + " (" + b.detail + "). " + b.next
}

// linkSteps notes the PR at url on the worktree's open steps. old is the
// closed PR it takes over from, or "".
func linkSteps(path, url, old string) {
	db, err := todo.DB()
	if err == nil {
		err = todo.SetPR(db, path, url, old)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "! could not note the PR on the steps for you (hagos todo): %v\n", err)
	}
}

// releaseSteps lets go of the steps of a worktree that is gone: they stay
// on the list, but hold no merge.
func releaseSteps(path string) {
	db, err := todo.DB()
	if err == nil {
		err = todo.Release(db, path)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "! the steps of the old worktree at %s (hagos todo) can still hold a merge: %v\n", config.Tilde(path), err)
	}
}
