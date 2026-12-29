package main

// Questions get answers, not worktrees. hagos "does X still use Y?" is
// answered by the ask plugin, from a read-only copy of the default branch
// and notes about finished work: no worktree, branch, ports or Herdr
// workspace. Then you can start work on the answer (Do it), or ask more.
// --ask and --work choose by hand.

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// factWords start a question that asks for a fact: "does our install add
// the mac app?", "is this still needed?", "where do we check the token?".
// Can, could, should, would, will, why and how are not here: "can we make
// X faster?", "should we say it in the copy?" and "why did the build
// fail?" most often ask for work, not for an answer.
var factWords = map[string]bool{
	"do": true, "does": true, "did": true, "is": true, "are": true, "was": true, "were": true,
	"has": true, "have": true, "had": true, "where": true, "what": true, "which": true,
	"who": true, "whose": true, "when": true,
	"don't": true, "doesn't": true, "didn't": true, "isn't": true, "aren't": true, "wasn't": true,
	"weren't": true, "hasn't": true, "haven't": true, "what's": true, "where's": true, "who's": true,
}

// questionMax is the longest prompt that can be taken as a question. A
// longer one gives context, and most likely a task with it.
const questionMax = 300

// isQuestion tells whether text asks for a fact: one sentence, that ends
// with "?" and starts with a word in factWords. "What if ...?" and "what
// about ...?" are ideas to try, so they are not.
func isQuestion(text string) bool {
	t := strings.TrimSpace(strings.ReplaceAll(text, "’", "'"))
	if len(t) > questionMax || !strings.HasSuffix(t, "?") || strings.ContainsAny(t, "\n\r") {
		return false
	}
	for _, end := range []string{". ", "! ", "? ", ": "} {
		if strings.Contains(t, end) {
			return false // more than one sentence
		}
	}
	words := strings.Fields(strings.ToLower(t))
	if len(words) < 2 {
		return false
	}
	first := strings.TrimRight(words[0], ",")
	if first == "what" && (words[1] == "if" || words[1] == "about") {
		return false
	}
	return factWords[first]
}

// workFlags are the options given that only mean something for work in
// a worktree.
func (o options) workFlags() []string {
	var flags []string
	add := func(on bool, flag string) {
		if on {
			flags = append(flags, flag)
		}
	}
	add(o.here, "--here")
	add(o.branch != "", "-b")
	add(o.base != "", "--base")
	add(o.ship == "true", "--ship")
	add(o.ship == "false", "--no-ship")
	add(o.detach, "--detach")
	add(len(o.attach) > 0, "--attach")
	add(o.followUp != "", "--follow-up")
	add(len(o.set) > 0, "-c")
	add(len(o.labels) > 0, "--label")
	add(o.on != "", "--on")
	add(o.harness != "", "-H")
	add(o.model != "", "-m")
	add(o.effort != "", "-e")
	add(o.now, "--now")
	add(o.focus, "-f")
	add(o.draft, "--draft")
	add(o.noSetup, "--no-setup")
	add(o.forceKind != "", "--"+o.forceKind)
	add(o.job != "", "--job")
	add(o.claim != "", "--claim")
	add(o.wip != "", "--wip")
	add(len(o.startAfter) > 0, "--start-after")
	add(len(o.mergeAfter) > 0, "--merge-after")
	return flags
}

// answers tells whether this start answers a question instead of starting
// work: --ask, or a question (isQuestion) that a person typed at a
// terminal (attended), with no option for work. Loops, plugins, the queue,
// the phone app and agents (also in a tab whose harness gives them a
// terminal) always start work.
func (o options) answers() (bool, error) {
	if o.ask && o.work {
		return false, errors.New("--ask answers, --work starts work: pick one")
	}
	if len(o.args) == 0 || !isStart(o) {
		if o.ask {
			return false, errors.New(`--ask takes a question: hagos --ask "is this still needed?"`)
		}
		return false, nil
	}
	if o.work {
		return false, nil
	}
	if flags := o.workFlags(); len(flags) > 0 {
		if o.ask {
			verb := "mean"
			if len(flags) == 1 {
				verb = "means"
			}
			return false, fmt.Errorf("--ask answers without a worktree, so %s %s nothing there: drop it, or use --work", strings.Join(flags, ", "), verb)
		}
		return false, nil
	}
	return o.ask || (attended() && isQuestion(strings.Join(o.args, " "))), nil
}

// askedAnswer is what hagos-ask ask -o json --keep prints, as far as
// hagos uses it.
type askedAnswer struct {
	ID     string `json:"id"`
	Answer string `json:"answer"`
	Repos  []struct {
		Name string `json:"name"`
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		// Finished is how many removed worktrees it had notes about.
		Finished int `json:"finished"`
	} `json:"repos"`
	Links []struct {
		Ref  string `json:"ref"`
		URL  string `json:"url"`
		File string `json:"file"`
	} `json:"links"`
	Work string `json:"work"` // the prompt that starts work on it
}

// errNoAskPlugin is a question with no ask plugin to answer it. quiet:
// you turned the plugin off, so the start need not say why it is work.
type errNoAskPlugin struct {
	err   error
	quiet bool
}

func (e errNoAskPlugin) Error() string { return e.err.Error() }

// askWait is how long hagos waits for the ask plugin. It gives up on its
// own before: 2 minutes to pick the repos, 10 to answer.
const askWait = 15 * time.Minute

// runAskPlugin runs the ask plugin with args and gives what it prints.
// What it says on the way (Looking in api…) goes to stderr. Tests replace
// it.
var runAskPlugin = func(a *app, args ...string) ([]byte, error) {
	table := a.cfg.Plugins["ask"]
	command, _ := table["command"].(string)
	path, err := pluginProgram("ask", command)
	if err != nil {
		return nil, errNoAskPlugin{err: err}
	}
	ctx, cancel := context.WithTimeout(context.Background(), askWait)
	defer cancel()
	cmd := newPlugin("ask", path, a.cfg).command(ctx, args...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, errors.New("the ask plugin took too long")
	}
	if _, ok := errors.AsType[*exec.ExitError](err); ok {
		return nil, errAlreadyShownAsk
	}
	return out, err
}

// errAlreadyShownAsk: the plugin printed its error to stderr already.
var errAlreadyShownAsk = errors.New("the ask plugin failed (its error is above)")

// answerQuestion answers the start's text with the ask plugin. At a
// terminal it then offers to start work on the answer, or to ask more.
// It gives errNoAskPlugin when the plugin is not installed.
func (a *app) answerQuestion(in io.Reader, out io.Writer) error {
	if on, ok := a.cfg.Plugins["ask"]["on"].(bool); ok && !on && !a.o.ask {
		return errNoAskPlugin{err: errors.New("the ask plugin is off in the config ([plugins.ask] on = false)"), quiet: true}
	}
	question := strings.TrimSpace(strings.Join(a.o.args, " "))
	repo := a.o.repo
	if repo == "" && a.r != nil {
		repo = a.r.Name
	}
	where := "all your repos"
	if repo != "" {
		where = repo
	}
	if a.o.dryRun {
		fmt.Fprintf(out, "Would answer %q from %s with the ask plugin, without a worktree (--work starts work instead).\n", question, where)
		return nil
	}
	args := []string{"ask", "-o", "json", "--keep"}
	if repo != "" {
		args = append(args, "--repo", repo)
	}
	if a.o.output == "json" {
		data, err := runAskPlugin(a, append(args, "--", question)...)
		if err == nil {
			_, err = out.Write(data)
		}
		return err
	}
	fmt.Fprintf(out, "A question: answering it from %s without a worktree (hagos --work starts work instead).\n", where)
	ans, err := a.ask(append(args, "--", question))
	if err != nil {
		return err
	}
	printAsked(out, ans)
	if !attended() {
		return nil // nobody to answer the prompt
	}
	lines := bufio.NewScanner(in)
	for {
		fmt.Fprint(out, "\nd: do it (start work on this)  ·  or type a follow-up question  ·  Enter: done\n> ")
		if !lines.Scan() {
			fmt.Fprintln(out)
			return lines.Err()
		}
		line := strings.TrimSpace(lines.Text())
		switch strings.ToLower(line) {
		case "":
			return nil
		case "d", "do it", "do":
			return a.doIt(ans)
		}
		next, err := a.ask([]string{"ask", "-o", "json", "--keep", "--follow", ans.ID, "--", line})
		if err != nil {
			fmt.Fprintln(out, "hagos:", err)
			continue
		}
		ans = next
		printAsked(out, ans)
	}
}

// ask runs the ask plugin and reads its answer.
func (a *app) ask(args []string) (*askedAnswer, error) {
	data, err := runAskPlugin(a, args...)
	if err != nil {
		return nil, err
	}
	var ans askedAnswer
	if err := json.Unmarshal(data, &ans); err != nil {
		return nil, fmt.Errorf("the ask plugin's answer: %w", err)
	}
	if ans.Answer == "" {
		return nil, errors.New("the ask plugin gave no answer")
	}
	return &ans, nil
}

// printAsked prints the answer, where it was read, and the links, as hagos
// ask does.
func printAsked(out io.Writer, ans *askedAnswer) {
	fmt.Fprintf(out, "\n%s\n\n", termSafe(ans.Answer))
	var from []string
	finished := 0
	for _, r := range ans.Repos {
		from = append(from, fmt.Sprintf("%s (%s at %s)", r.Name, r.Ref, r.SHA[:min(len(r.SHA), 7)]))
		finished += r.Finished
	}
	if len(from) > 0 {
		earlier := ""
		if finished > 0 {
			earlier = ", and in what " + config.Plural(finished, "earlier worktree") + " did"
		}
		fmt.Fprintf(out, "Read in %s%s.\n", termSafe(strings.Join(from, ", ")), earlier)
	}
	width := 0
	for _, l := range ans.Links {
		width = max(width, len(l.Ref))
	}
	for _, l := range ans.Links {
		fmt.Fprintf(out, "  %-*s  %s\n", width, termSafe(l.Ref), termSafe(cmp.Or(l.URL, l.File)))
	}
}

// doIt starts work on the answer, as if you typed hagos --work with the
// question and the answer as the prompt, in the repo it was read in. It
// marks the answer as started in the ask plugin first, as the phone app's
// Do it does, so the two never both start work on it; a failed start
// clears the mark.
func (a *app) doIt(ans *askedAnswer) error {
	if ans.Work == "" {
		return errors.New("the ask plugin gave no prompt to start work with: start it with hagos --work")
	}
	argv := []string{"--work"}
	switch {
	case a.o.repo != "":
		argv = append(argv, "--repo", a.o.repo)
	case len(ans.Repos) > 0 && (a.r == nil || ans.Repos[0].Name != a.r.Name):
		argv = append(argv, "--repo", ans.Repos[0].Name)
	}
	if ans.ID != "" {
		if _, err := runAskPlugin(a, "worked", ans.ID); err != nil {
			return fmt.Errorf("no work started: %w (hagos --work starts it anyway)", err)
		}
	}
	err := startWork(append(argv, "--", ans.Work))
	if err != nil && ans.ID != "" {
		if _, uerr := runAskPlugin(a, "worked", "--undo", ans.ID); uerr != nil {
			fmt.Fprintln(os.Stderr, "hagos: the answer stays marked as started:", uerr)
		}
	}
	return err
}

// startWork starts work with argv, as hagos argv does. Tests replace it.
var startWork func(argv []string) error

func init() { startWork = run }
