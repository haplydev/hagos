package main

// A few bare words are more often a wrong command (hagos pool list) than a
// task. So hagos asks before it starts an agent on them, and an agent or a
// script gets an error. Quotes make them a task: the shell takes the quotes
// away, but hagos "fix tests" is one argument and hagos pool list is two.
// One word looks the same with and without quotes, so --work says it is a
// task.

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
)

// bareWordsMax is how many words without quotes hagos asks about. More of
// them read as a task: hagos fix the login bug.
const bareWordsMax = 3

// commandWord is a word that can be the name of a command: not /cleanup,
// ./notes.md or #30.
var commandWord = regexp.MustCompile(`^[\pL_][\pL\pN_-]*$`)

// internalCommands are the ones Hagos runs itself.
var internalCommands = map[string]bool{"__complete": true, "__preview": true, "__start-agent": true, "__migrate": true}

// maybeCommand tells whether the start o may be a mistyped command: a few
// bare words that are no issue or link, and nothing that says it is work.
// Labels, --job and --claim come from programs (loops, plugins, the queue).
func (o options) maybeCommand() bool {
	if o.work || o.ask || o.dryRun || o.help || o.version || o.followUp != "" || o.forceKind != "" ||
		len(o.labels) > 0 || o.job != "" || o.claim != "" {
		return false
	}
	if len(o.args) == 0 || len(o.args) > bareWordsMax || !commandWord.MatchString(o.args[0]) {
		return false
	}
	for _, arg := range o.args {
		if arg == "" || strings.ContainsFunc(arg, unicode.IsSpace) {
			return false // it was in quotes
		}
	}

	first := o.args[0]
	if subcommands[first] || internalCommands[first] || first == "version" {
		return false
	}
	if len(o.args) == 1 && taskless.MatchString(first) {
		return false // the branch of work without a task
	}
	return parseTask(o.args, "", config.Config{}).Kind == "prompt"
}

// checkBareWords stops a start that may be a mistyped command, and else
// gives the argv to go on with. A person (attended) can say yes to it: then
// argv gets --work, so the queue or another machine does not ask again.
func (o options) checkBareWords(argv []string, person bool, in io.Reader, out io.Writer) ([]string, error) {
	if !o.maybeCommand() {
		return argv, nil
	}
	text := oneLine(termSafe(strings.Join(o.args, " ")))
	what := fmt.Sprintf("%q is not a command.", text)
	if near := nearCommand(o.args[0]); near != "" {
		what += " Did you mean hagos " + near + "?"
	}

	if !person {
		how := "put the task in quotes: hagos " + config.ShellQuote(text)
		if len(o.args) == 1 {
			how = "add --work: hagos --work " + config.ShellQuote(text)
		}
		return nil, fmt.Errorf("%s No agent is started. hagos --help lists the commands.\nTo start an agent on it, %s", what, how)
	}

	fmt.Fprintf(out, "%s\nStart an agent on it? [y/N] ", what)
	var answer string
	_, _ = fmt.Fscanln(in, &answer)
	if a := strings.ToLower(answer); a == "y" || a == "yes" {
		return append([]string{"--work"}, argv...), nil
	}
	fmt.Fprintln(out, "Nothing started. hagos --help lists the commands.")
	return nil, fleet.ErrAlreadyShown
}

// nearCommand is the command that word is most likely a typo of, or "".
func nearCommand(word string) string {
	word = strings.ToLower(word)
	limit := 1
	if len(word) >= 8 {
		limit = 2
	}

	best, bestDist := "", limit+1
	for _, name := range config.SortedKeys(subcommands) {
		if len(name) < 3 {
			continue // ls, go, rm, ws: too short to tell
		}
		if d := typos(word, name); d < bestDist {
			best, bestDist = name, d
		}
	}
	return best
}

// typos is how many letters to add, drop, change or swap with the next one
// to get from a to b.
func typos(a, b string) int {
	s, t := []rune(a), []rune(b)
	d := make([][]int, len(s)+1)
	for i := range d {
		d[i] = make([]int, len(t)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}

	for i := 1; i <= len(s); i++ {
		for j := 1; j <= len(t); j++ {
			change := 1
			if s[i-1] == t[j-1] {
				change = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+change)
			if i > 1 && j > 1 && s[i-1] == t[j-2] && s[i-2] == t[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(s)][len(t)]
}
