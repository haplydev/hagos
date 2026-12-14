package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/draft"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/phone"
)

// Drafts are ideas written down to start later (internal/draft): not
// queued, no agent. hagos draft <text> saves one; hagos drafts lists them,
// starts one or removes them. The phone app and the Mac app have them too.

// draftAdd saves a draft: the words, or what comes on stdin when there are
// none (pbpaste | hagos draft).
func (a *app) draftAdd(args []string) error {
	text := strings.Join(args, " ")
	if strings.TrimSpace(text) == "" {
		if info, err := os.Stdin.Stat(); err == nil && info.Mode()&os.ModeCharDevice == 0 {
			data, err := io.ReadAll(io.LimitReader(os.Stdin, draft.MaxText+1))
			if err != nil {
				return err
			}
			text = string(data)
		}
	}
	if strings.TrimSpace(text) == "" {
		return errors.New(`usage: hagos draft "the idea" (or pipe it in); hagos drafts lists them`)
	}
	repo := a.draftRepo()
	db, err := draft.DB()
	if err != nil {
		return err
	}
	d, err := draft.Add(db, text, repo)
	if err != nil {
		return err
	}
	where := ""
	if d.Repo != "" {
		where = " for " + d.Repo
	}
	fmt.Printf("Saved draft #%d%s. hagos drafts start %d starts it.\n", d.ID, where, d.ID)
	return nil
}

// draftRepo is the repo of a new draft: none, unless --repo names one. A
// draft is the idea first; the repo can be picked when it starts. Repos
// are owner/name, as the phone lists them.
func (a *app) draftRepo() string {
	if a.o.repo != "" {
		r, err := config.FindRepoByName(a.cfg, a.o.repo)
		if err != nil || r == nil || r.Primary == "" {
			// It may be a repo of another machine; starting it later
			// passes --repo as you gave it.
			fmt.Fprintf(os.Stderr, "note: no repo %q on this machine; the draft keeps the name as given\n", a.o.repo)
			return a.o.repo
		}
		return git.OwnerName(r.Primary)
	}
	return ""
}

func (a *app) draftsCmd(argv, args []string) error {
	sub := "list"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	db, err := draft.DB()
	if err != nil {
		return err
	}
	switch sub {
	case "list", "ls":
		if len(args) > 0 {
			return errors.New("hagos drafts list takes no arguments; to save one: hagos draft <text>")
		}
		list, err := draft.List(db)
		if err != nil {
			return err
		}
		switch a.o.output {
		case "":
			return printDrafts(os.Stdout, list, time.Now())
		case "json":
			return json.NewEncoder(os.Stdout).Encode(list)
		}
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	case "show":
		ids, err := draftIDs(args)
		if err != nil {
			return err
		}
		for i, id := range ids {
			d, err := draft.Get(db, id)
			if err != nil {
				return err
			}
			if i > 0 {
				fmt.Println()
			}
			fmt.Println(d.Text)
		}
		return nil
	case "rm", "remove", "drop":
		if a.o.all {
			if len(args) > 0 {
				return errors.New("give numbers or --all, not both")
			}
			n, err := draft.RemoveAll(db)
			if err == nil {
				fmt.Printf("Removed %d draft%s.\n", n, plural(n))
			}
			return err
		}
		ids, err := draftIDs(args)
		if err != nil {
			return err
		}
		missing, err := draft.Remove(db, ids...)
		if err != nil {
			return err
		}
		if len(missing) > 0 {
			var s []string
			for _, id := range missing {
				s = append(s, "#"+strconv.Itoa(id))
			}
			return fmt.Errorf("no such draft: %s (see hagos drafts)", strings.Join(s, ", "))
		}
		return nil
	case "start", "run":
		ids, err := draftIDs(args)
		if err != nil {
			return err
		}
		if len(ids) != 1 {
			return errors.New("usage: hagos drafts start <n> [options], like -H codex or --ship")
		}
		return a.draftStart(db, argv, ids[0])
	}
	return fmt.Errorf("unknown drafts command %q (list, show <n>, start <n>, rm <n>... or rm --all); to save one: hagos draft <text>", sub)
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func draftIDs(args []string) ([]int, error) {
	if len(args) == 0 {
		return nil, errors.New("which one? Give its number from hagos drafts")
	}
	var ids []int
	for _, s := range args {
		id, err := strconv.Atoi(strings.TrimPrefix(s, "#"))
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("%q is not a draft number (see hagos drafts)", s)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func printDrafts(w io.Writer, list []draft.Draft, now time.Time) error {
	if len(list) == 0 {
		_, err := fmt.Fprintln(w, `No drafts. hagos draft "the idea" saves one for later, without starting an agent.`)
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "#\tADDED\tREPO\tDRAFT")
	for _, d := range list {
		// One line each: the first line of the text, with a mark when
		// there is more.
		first, rest, _ := strings.Cut(d.Text, "\n")
		first = strings.Join(strings.Fields(first), " ")
		if strings.TrimSpace(rest) != "" {
			first += " …"
		}
		fmt.Fprintf(tw, "%d\t%s ago\t%s\t%s\n", d.ID, config.ShortDuration(now.Sub(d.Created)), config.OrDash(d.Repo), truncate(first, 70))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	_, err := fmt.Fprintln(w, "\nhagos drafts show <n> prints one, start <n> starts it, rm <n> removes it.")
	return err
}

// runHagos runs Hagos with args in this terminal. Tests replace it.
var runHagos = func(args []string) error {
	self, err := os.Executable()
	if err != nil {
		self = "hagos"
	}
	// Ctrl-C goes to the start, which stops; this process lives on to put
	// the draft back.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	cmd := exec.Command(self, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// draftStart starts a draft like hagos <text> would, with the options
// given (hagos drafts start 3 -H codex). The draft is taken out first, so
// two starts of it at once start it once, and put back when the start
// fails.
func (a *app) draftStart(db *sql.DB, argv []string, id int) error {
	// A dry run starts nothing, so the draft stays where it is.
	if a.o.dryRun {
		d, err := draft.Get(db, id)
		if err != nil {
			return err
		}
		start, err := draftArgs(d, a.o.repo == "")
		if err != nil {
			return err
		}
		return runHagos(append(draftOptions(argv, id), start...))
	}
	d, err := draft.Take(db, id)
	if err != nil {
		return err
	}
	start, err := draftArgs(d, a.o.repo == "")
	if err == nil {
		err = runHagos(append(draftOptions(argv, id), start...))
	}
	if err != nil {
		if rerr := draft.Restore(db, d); rerr != nil {
			return fmt.Errorf("%w; and the draft could not be put back (%v), its text:\n%s", err, rerr, d.Text)
		}
		if _, ok := errors.AsType[*exec.ExitError](err); ok {
			// Hagos showed why.
			fmt.Fprintf(os.Stderr, "The draft is kept as #%d.\n", d.ID)
			return fleet.ErrAlreadyShown
		}
		return fmt.Errorf("%w (the draft is kept as #%d)", err, d.ID)
	}
	return nil
}

// draftArgs are Hagos' arguments for starting d, after the options:
// --repo (when withRepo and d has one), then the task as the phone splits
// it (an issue ID or link first), but with the text's line breaks kept: a
// draft is often a longer idea, or a list.
func draftArgs(d draft.Draft, withRepo bool) ([]string, error) {
	repo := ""
	if withRepo {
		repo = d.Repo
	}
	args, err := phone.StartArgs(d.Text, repo, "", "", "", false, isNonPromptWord, subcommands)
	if err != nil {
		return nil, err
	}
	task := args[slices.Index(args, "--")+1:]
	switch len(task) {
	case 1: // a prompt: all of it
		task[0] = d.Text
	case 2: // an issue ID or link, and notes after it
		task[1] = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(d.Text), task[0]))
	}
	return args, nil
}

// draftOptions are the options of a draft's start: --work, as you start
// it to work on it, also when it is a question, and draftStartOptions.
func draftOptions(argv []string, id int) []string {
	return append([]string{"--work"}, draftStartOptions(argv, id)...)
}

// draftStartOptions is argv without "drafts start <n>" and the output
// format: the options for the new work.
func draftStartOptions(argv []string, id int) []string {
	want := []func(string) bool{
		func(s string) bool { return s == "drafts" || s == "draft" },
		func(s string) bool { return s == "start" || s == "run" },
		func(s string) bool { n, err := strconv.Atoi(strings.TrimPrefix(s, "#")); return err == nil && n == id },
	}
	var out []string
	for i := 0; i < len(argv); i++ {
		s := argv[i]
		switch {
		case len(want) > 0 && want[0](s):
			want = want[1:]
			continue
		case s == "-o" || s == "--output":
			i++
			continue
		case strings.HasPrefix(s, "--output="), strings.HasPrefix(s, "-o") && !strings.HasPrefix(s, "--"):
			continue
		}
		out = append(out, s)
	}
	return out
}

// isNonPromptWord tells whether word is an issue ID or link, not the
// start of a prompt.
func isNonPromptWord(word string) bool {
	t := parseTask([]string{word}, "", config.Config{})
	return t.Kind != "prompt" || strings.HasPrefix(word, "http")
}
