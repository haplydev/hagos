package loop

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// How often a new loop runs, when you pick it (hagos loop suggest, the
// phone's New loop): every day, every week or after each merge. Hagos
// writes those keys in the template itself, over what the helper wrote:
// the helper only writes the prompt and the other keys.

// OftenChoices are the values Often.Every takes, in the order they are
// offered. "" lets the helper pick.
var OftenChoices = []string{"day", "week", "merge"}

// OftenLabels are how the choices read, in the order of OftenChoices.
var OftenLabels = []string{"Every day", "Every week", "After each merge"}

// mergeEvery is how often a loop that runs after each merge looks for
// one.
const mergeEvery = "1h"

// Often is a schedule you picked for a new loop.
type Often struct {
	Every  string    // day, week or merge; "" lets the helper pick
	At     time.Time // day and week: the time of day (the hour) and the weekday it runs
	Branch string    // merge: the branch merges go to
	Loop   string    // merge: the loop's name, for the file with the last commit it saw
}

// NewOften is the schedule every (day, week, merge or "") for the loop
// name of r, at the hour and weekday of at. For merge it reads r's default
// branch.
func NewOften(r *git.Repo, name, every string, at time.Time) (Often, error) {
	if every != "" && !slices.Contains(OftenChoices, every) {
		return Often{}, fmt.Errorf("how often %q is not one of %s", every, strings.Join(OftenChoices, ", "))
	}
	if err := CheckName(name); err != nil {
		return Often{}, err
	}
	o := Often{Every: every, At: at, Loop: name}
	if every == "merge" {
		o.Branch = "main"
		if head, err := git.RunCtx(r.Primary, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
			o.Branch = strings.TrimPrefix(head, "origin/")
		}
	}
	return o, nil
}

// Label is how the schedule reads: "every day at 09:00".
func (o Often) Label() string {
	switch o.Every {
	case "day":
		return "every day at " + o.hour()
	case "week":
		return "every " + o.At.Weekday().String() + " at " + o.hour()
	case "merge":
		return "after each merge to " + o.Branch + " (it looks every hour)"
	}
	return ""
}

func (o Often) hour() string { return fmt.Sprintf("%02d:00", o.At.Hour()) }

// keys are the template's lines for the schedule, and the keys they
// replace.
func (o Often) keys() (lines, drop []string) {
	switch o.Every {
	case "day":
		return []string{"at = [" + config.TOMLString(o.hour()) + "]"}, []string{"every", "at", "days"}
	case "week":
		return []string{"at = [" + config.TOMLString(o.hour()) + "]", "days = [" + config.TOMLString(config.LoopWeekdays[o.At.Weekday()]) + "]"},
			[]string{"every", "at", "days"}
	case "merge":
		return []string{"every = " + config.TOMLString(mergeEvery), "check = " + config.TOMLString(o.mergeCheck())},
			[]string{"every", "at", "days", "check", "backoff"}
	}
	return nil, nil
}

// mergeCheck passes when the branch has another commit than at the last
// look. It keeps the commit it saw in the repo's git folder, per loop, so
// one merge starts one run, and merges while the Mac slept start one run
// when it wakes. The first look only notes the commit: turning the loop on
// starts no run. backoff would make the looks rarer, so it is left out.
func (o Often) mergeCheck() string {
	return "git fetch -q origin " + config.ShellQuote(o.Branch) +
		" && new=$(git rev-parse " + config.ShellQuote("origin/"+o.Branch) + ")" +
		" && seen=\"$(git rev-parse --git-common-dir)/" + seenFile(o.Loop) + "\"" +
		" && { old=$(cat \"$seen\" 2>/dev/null); echo \"$new\" > \"$seen\" && [ -n \"$old\" ] && [ \"$new\" != \"$old\" ]; }"
}

// seenFile is the file in the repo's git folder with the commit the merge
// check of loop name saw last.
func seenFile(name string) string { return "hagos-loop-" + name + "-seen" }

// forgetSeen removes the commit the merge check of loop name in r saw
// last, if it has one.
func forgetSeen(r *git.Repo, name string) {
	if CheckName(name) != nil {
		return
	}
	if dir, err := git.RunCtx(r.Primary, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil {
		_ = os.Remove(filepath.Join(dir, seenFile(name)))
	}
}

// Want is what the helper is told about the schedule.
func (o Often) Want() string {
	if o.Every == "" {
		return ""
	}
	_, drop := o.keys()
	return fmt.Sprintf("It runs %s. Hagos writes %s in the settings itself, so leave them out.", o.Label(), strings.Join(drop, ", "))
}

// SetOften writes the schedule in a template's settings, over the keys
// the helper may have set for it.
func SetOften(text string, o Often) (string, error) {
	lines, drop := o.keys()
	return setKeys(text, lines, drop)
}

// setKeys writes lines in a template's settings, and takes out the keys
// in drop that were there. No lines: text as it is.
func setKeys(text string, lines, drop []string) (string, error) {
	if lines == nil {
		return text, nil
	}
	front, prompt := config.SplitFrontMatter(text)
	if empty := config.FrontMatter + "\n" + config.FrontMatter + "\n"; strings.HasPrefix(text, empty) {
		front, prompt = "", strings.TrimPrefix(text, empty) // settings with nothing in them
	} else if front == "" {
		return "", fmt.Errorf("it must start with the settings between %s lines", config.FrontMatter)
	}
	var keep []string
	skip := "" // the end of a value that goes over more lines
	for line := range strings.SplitSeq(strings.TrimRight(front, "\n"), "\n") {
		if front == "" {
			break
		}
		if skip != "" {
			if strings.Contains(line, skip) {
				skip = ""
			}
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || !slices.Contains(drop, strings.TrimSpace(key)) {
			keep = append(keep, line)
			continue
		}
		value = strings.TrimSpace(value)
		switch {
		case strings.HasPrefix(value, `"""`) && strings.Count(value, `"""`) == 1:
			skip = `"""`
		case strings.HasPrefix(value, "'''") && strings.Count(value, "'''") == 1:
			skip = "'''"
		case strings.HasPrefix(value, "[") && !strings.Contains(value, "]"):
			skip = "]"
		}
	}
	// Before any [table]: a key after one would be in it.
	at := len(keep)
	for i, line := range keep {
		if strings.HasPrefix(strings.TrimSpace(line), "[") {
			at = i
			break
		}
	}
	keep = slices.Insert(keep, at, lines...)
	return config.FrontMatter + "\n" + strings.Join(keep, "\n") + "\n" + config.FrontMatter + "\n" + prompt, nil
}
