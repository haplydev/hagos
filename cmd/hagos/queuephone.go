package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/loop"
	"github.com/haplydev/hagos/internal/phone"
)

// phoneQueue is the queue for the phone app, as hagos queue lists it.
func phoneQueue() ([]phone.QueueItem, error) {
	st, err := loadQueue()
	if err != nil {
		return nil, err
	}
	// Like waitingFor, but look up all of them in one pass.
	needed := map[string]bool{}
	for _, it := range st.Items {
		if it.Failed == "" {
			for _, c := range it.After {
				if c.Job != "" && c.Worktree == "" {
					needed[c.Job] = true
				}
			}
		}
	}

	items := make([]phone.QueueItem, 0, len(st.Items))
	for _, it := range st.Items {
		items = append(items, phone.QueueItem{
			ID:       it.ID,
			Added:    it.Added,
			Repo:     it.Repo,
			On:       it.On,
			Task:     it.displayTask(),
			Status:   it.status(),
			Waits:    it.Waits,
			Failed:   it.Failed,
			Version:  it.phoneVersion(needed[it.Job]),
			Editable: it.editablePrompt(nil),
			Loop:     it.Loop != "",
			Needed:   needed[it.Job],
		})
	}
	return items, nil
}

// The phone sends back the version it saw. Only moves depend on the order
// and only removals depend on the warning about other pieces waiting.
func (it *queueItem) phoneVersion(needed bool) string {
	return fmt.Sprintf("%d/%t/%s", it.order, needed, it.phoneDigest())
}

func (it *queueItem) phoneDigest() string {
	h := sha256.New()
	fmt.Fprintf(h, "%s/%s/%s", it.key(), it.status(), it.Task)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (st *queueState) matchesPhoneVersion(it *queueItem, action, seen string) bool {
	order, rest, _ := strings.Cut(seen, "/")
	needed, digest, _ := strings.Cut(rest, "/")
	if digest != it.phoneDigest() {
		return false
	}
	switch action {
	case "edit":
		return true
	case "remove":
		return needed == strconv.FormatBool(len(st.waitingFor(it.Job)) > 0)
	default:
		return order == strconv.Itoa(it.order)
	}
}

// Only replace a plain prompt that the phone shows in full. Issues and
// links have their own meaning, and generated work can have a display
// title or instructions that need to stay with it.
func (it *queueItem) editablePrompt(flags *[]string) bool {
	if !it.waiting() || it.Loop != "" || it.Title != "" {
		return false
	}
	o, err := parseArgsKeepingFlags(it.Args, flags)
	if err != nil || !isStart(o) || len(o.args) == 0 || strings.Join(o.args, " ") != it.Task {
		return false
	}
	for _, key := range []string{loop.LabelKey, "plugin", variantsLabel, fanoutLabel, workstreamLeadLabel} {
		if o.labels[key] != "" || it.Labels[key] != "" {
			return false
		}
	}
	return parseTask(o.args, o.forceKind, config.Config{}).Kind == "prompt"
}

func (it *queueItem) editPrompt(text string) error {
	var flags []string
	if !it.editablePrompt(&flags) {
		return errors.New("only a waiting plain prompt can be edited")
	}
	// One literal argument, even if it starts with a flag. Hagos still
	// recognizes commands and issue IDs after "--".
	args := append(flags, "--", text)
	o, err := parseArgs(args)
	if err != nil || !isStart(o) || text == "version" || parseTask(o.args, o.forceKind, config.Config{}).Kind != "prompt" {
		return errors.New("describe what to do in words, without a Hagos command, issue ID or link on its own")
	}
	it.Task, it.Args = text, args
	return nil
}

// Swap only waiting items. Failed and starting work has no turn to take.
func (st *queueState) move(it *queueItem, action string) error {
	if !it.waiting() {
		return errors.New("only waiting work can move")
	}
	step := -1
	if action == "down" {
		step = 1
	}
	moved := false
	from := slices.Index(st.Items, it)
	for i := from + step; i >= 0 && i < len(st.Items); i += step {
		if !st.Items[i].waiting() {
			continue
		}
		st.Items[i], st.Items[from] = it, st.Items[i]
		moved = true
		if action != "front" {
			break
		}
		from = i
	}
	if !moved {
		return errors.New("there is no waiting item to move past. Check the queue again")
	}
	st.order++
	return nil
}

func changePhoneQueue(id int, action, version, text string) (string, error) {
	var msg string
	err := changeQueue(func(st *queueState) error {
		it := st.find(id)
		switch {
		case it == nil:
			return fmt.Errorf("#%d has already left the queue", id)
		case it.status() == "starting":
			return fmt.Errorf("#%d is already starting", id)
		case !st.matchesPhoneVersion(it, action, version):
			return fmt.Errorf("the queue changed. Check #%d again", id)
		}

		switch action {
		case "remove":
			st.drop(it)
			msg = fmt.Sprintf("Removed #%d from the queue.", id)
			if it.Loop != "" {
				msg = "Skipped the pending run of " + it.Loop + "."
			}
		case "edit":
			msg = fmt.Sprintf("Saved the prompt for #%d.", id)
			return it.editPrompt(text)
		case "front", "up", "down":
			msg = fmt.Sprintf("Moved #%d %s.", id, action)
			if action == "front" {
				msg = fmt.Sprintf("Moved #%d to the front.", id)
			}
			return st.move(it, action)
		default:
			return errors.New("unknown queue action")
		}
		return nil
	})
	return msg, err
}
