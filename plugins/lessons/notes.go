package main

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

const notesMax = 30

// note is one fact or correction of a repo, for the next agent.
type note struct {
	ID     string    `json:"id"`
	Kind   string    `json:"kind"` // mistake or fact
	From   string    `json:"from"` // (you), or (agent) for learned.md
	Text   string    `json:"text"`
	Said   string    `json:"said,omitempty"` // what you wrote, when text is the model's line for it
	At     time.Time `json:"at"`
	Branch string    `json:"branch,omitempty"`
	PR     int       `json:"pr,omitempty"`
}

// notesOf are the facts and your corrections no weekly agent had yet,
// newest first, at most notesMax. A fact two agents found is there once.
func notesOf(rs *repoState) []note {
	fs := slices.Clone(rs.unused())
	slices.SortStableFunc(fs, func(a, b finding) int { return b.At.Compare(a.At) })
	seen := map[string]bool{}
	out := []note{}
	for _, f := range fs {
		if f.Kind != kindFact && f.From != fromYou {
			continue // the mistakes reviews and PR comments found
		}
		n := note{ID: f.ID, Kind: f.Kind, From: f.From, Text: f.Title, At: f.At, Branch: f.Branch, PR: f.PR}
		if f.From == fromYou {
			n.Said = f.Body
		} else if f.Body != "" {
			n.Text = f.Body // the title is cut
		}
		key := strings.ToLower(oneLine(n.Text))
		if seen[key] || len(out) == notesMax {
			continue
		}
		seen[key] = true
		out = append(out, n)
	}
	return out
}

// notes is `agentctl-lessons notes <owner/name> [-o json]`. A repo it
// keeps nothing of has no notes; that is no error, so a program can ask
// for any repo.
func notes(args []string, out io.Writer) error {
	repo, output := "", ""
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "-o" || a == "--output":
			if i+1 == len(args) {
				return fmt.Errorf("%s needs a format (json)", a)
			}
			i++
			output = args[i]
		case strings.HasPrefix(a, "-o=") || strings.HasPrefix(a, "--output="):
			_, output, _ = strings.Cut(a, "=")
		case strings.HasPrefix(a, "-o") && len(a) > 2 && !strings.HasPrefix(a, "--"):
			output = a[2:]
		case strings.HasPrefix(a, "-"):
			return fmt.Errorf("unknown flag %s\n\nusage: agentctl plugin lessons notes <owner/name> [-o json]", a)
		case repo == "":
			repo = a
		default:
			return fmt.Errorf("usage: agentctl plugin lessons notes <owner/name> [-o json]")
		}
	}
	if repo == "" {
		return fmt.Errorf("usage: agentctl plugin lessons notes <owner/name> [-o json]")
	}
	if output != "" && output != "json" {
		return fmt.Errorf("unknown output format %q (supported: json)", output)
	}
	unlock, err := lock()
	if err != nil {
		return err
	}
	repos, err := allRepos()
	unlock()
	if err != nil {
		return err
	}
	rs, err := pickRepo(repos, repo)
	if err != nil {
		return err
	}
	ns := []note{}
	name := repo
	if rs != nil {
		ns, name = notesOf(rs), rs.Repo
	}
	if output == "json" {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{"repo": name, "notes": ns})
	}
	if len(ns) == 0 {
		fmt.Fprintf(out, "No notes for %s yet: they come from learned.md and what you write to agents, once their worktrees are removed.\n", name)
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	for _, n := range ns {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", n.At.Local().Format("Jan 2"), n.Kind, n.From, truncate(n.Text, 200))
	}
	return tw.Flush()
}

// pickRepo is the one repo name means: owner/name, or only the name when
// one repo has it. nil when none has.
func pickRepo(repos []*repoState, name string) (*repoState, error) {
	var short []*repoState
	for _, rs := range repos {
		if strings.EqualFold(rs.Repo, name) {
			return rs, nil
		}
		if (config{Repos: []string{name}}).wants(rs.Repo) {
			short = append(short, rs)
		}
	}
	switch len(short) {
	case 0:
		return nil, nil
	case 1:
		return short[0], nil
	}
	var names []string
	for _, rs := range short {
		names = append(names, rs.Repo)
	}
	return nil, fmt.Errorf("%s is more than one repo: %s", name, strings.Join(names, ", "))
}
