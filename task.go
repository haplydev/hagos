package main

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Task is what the agent should work on, parsed from the positional args.
type Task struct {
	Kind  string // "", "linear", "sentry", "issue" (either one), "prompt"
	ID    string // issue identifier, or the URL we got
	Title string // slug hint from a URL, used in the branch name
	Notes string // free text after the issue, passed on to the agent
}

var (
	linearLike = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,9}-[0-9]+$`)
	sentryLike = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(-[A-Za-z0-9_]+)*-[0-9A-Za-z]+$`)
)

// parseTask decides what the args mean. force is "linear" or "sentry" from
// --linear / --sentry.
func parseTask(args []string, force string, cfg Config) Task {
	if len(args) == 0 {
		return Task{}
	}
	first, rest := args[0], strings.Join(args[1:], " ")

	if t, ok := parseURL(first); ok {
		t.Notes = rest
		return t
	}
	// An issue ID ends in a part with a digit (ENG-123, MYAPP-1A3), or is
	// written in capitals: Sentry suffixes can be letters only (NAVEGANTE-API-EM).
	// That keeps words like refactor-auth from being taken as an ID.
	last := first[strings.LastIndex(first, "-")+1:]
	isID := sentryLike.MatchString(first) && (strings.ContainsAny(last, "0123456789") || first == strings.ToUpper(first))
	if strings.ContainsAny(first, " \t\n") || !isID {
		return Task{Kind: "prompt", Notes: strings.Join(args, " ")}
	}

	id := strings.ToUpper(first)
	t := Task{ID: id, Notes: rest}
	prefix := id[:strings.LastIndex(id, "-")]
	switch {
	case force != "":
		t.Kind = force
	case containsFold(cfg.LinearTeams, prefix):
		t.Kind = "linear"
	case containsFold(cfg.SentryProjects, prefix):
		t.Kind = "sentry"
	case linearLike.MatchString(id) && len(cfg.LinearTeams) > 0:
		// Teams are configured and this is not one of them: most likely Sentry.
		t.Kind = "sentry"
	case linearLike.MatchString(id):
		// TEAM-123 is valid for both Linear and Sentry. Let the agent look it up.
		t.Kind = "issue"
	default:
		// Letters in the suffix (MYAPP-1A3) or several dashes (MYAPP-JS-19E)
		// only fit Sentry short IDs.
		t.Kind = "sentry"
	}
	return t
}

func parseURL(s string) (Task, bool) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return Task{}, false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	switch {
	case strings.HasSuffix(u.Host, "linear.app"):
		// https://linear.app/<workspace>/issue/<ID>/<title-slug>
		for i, p := range parts {
			if p == "issue" && i+1 < len(parts) {
				t := Task{Kind: "linear", ID: strings.ToUpper(parts[i+1])}
				if i+2 < len(parts) {
					t.Title = parts[i+2]
				}
				return t, true
			}
		}
		return Task{Kind: "linear", ID: s}, true
	case strings.Contains(u.Host, "sentry"):
		// https://<org>.sentry.io/issues/<numeric id>/
		for i, p := range parts {
			if p == "issues" && i+1 < len(parts) {
				return Task{Kind: "sentry", ID: s, Title: parts[i+1]}, true
			}
		}
		return Task{Kind: "sentry", ID: s}, true
	}
	return Task{Kind: "prompt", Notes: s}, true
}

func containsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, s) })
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(s string, max int) string {
	s = strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > max {
		s = strings.TrimRight(s[:max], "-")
		if i := strings.LastIndex(s, "-"); i > max/2 {
			s = s[:i]
		}
	}
	return s
}

// Branch is the default branch name for a task (before branch_prefix).
func (t Task) Branch(now time.Time) string {
	switch t.Kind {
	case "linear", "issue":
		if strings.HasPrefix(t.ID, "http") {
			break
		}
		return slugify(strings.TrimSpace(t.ID+" "+t.Title), 50)
	case "sentry":
		if strings.HasPrefix(t.ID, "http") {
			return "sentry-" + slugify(t.Title, 40)
		}
		return "sentry-" + slugify(t.ID, 40)
	case "prompt":
		words := strings.Fields(t.Notes)
		if len(words) > 6 {
			words = words[:6]
		}
		if s := slugify(strings.Join(words, " "), 40); s != "" {
			return s
		}
	}
	return "agent-" + now.Format("0102-1504")
}

// Label is the short name shown for the workspace in herdr.
func (t Task) Label(branch string) string {
	if (t.Kind == "linear" || t.Kind == "issue" || t.Kind == "sentry") && !strings.HasPrefix(t.ID, "http") {
		return t.ID
	}
	return branch
}

var defaultPrompts = map[string]string{
	"linear": `Work on Linear issue {id}.

Fetch the issue (description, comments, linked issues) with your Linear tools. Understand what is asked and look at the relevant code, then implement it. Run the relevant tests and linters. When you are done, give a short summary of what you changed and what I should check.`,

	"sentry": `Investigate Sentry issue {id}.

Fetch the issue and its latest events (stack trace, breadcrumbs, tags) with your Sentry tools. Find the root cause in this codebase and fix it, with a regression test where it makes sense. If it is not a real bug or cannot be fixed in code, explain why instead of changing code. When you are done, summarize the root cause and the fix.`,

	"issue": `Work on issue {id}.

It is either a Linear issue or a Sentry short ID. Look it up with your Linear tools first, and with your Sentry tools if Linear does not have it. For a Linear issue: implement what it asks. For a Sentry issue: find the root cause and fix it, with a regression test where it makes sense. Run the relevant tests and linters. When you are done, give a short summary of what you changed and what I should check.`,

	"prompt": `{notes}`,
}

// Prompt builds the initial prompt for the agent, or "" to start it empty.
func (t Task) Prompt(cfg Config, vars map[string]string, portEnv map[string]string) string {
	if t.Kind == "" {
		return ""
	}
	tmpl := cfg.Prompts[t.Kind]
	if tmpl == "" {
		tmpl = defaultPrompts[t.Kind]
	}
	v := map[string]string{"id": t.ID, "notes": t.Notes}
	for k, val := range vars {
		v[k] = val
	}
	p := expand(tmpl, v)
	if t.Kind != "prompt" && t.Notes != "" && !strings.Contains(tmpl, "{notes}") {
		p += "\n\nExtra instructions: " + t.Notes
	}
	if cfg.AutoReview {
		p += "\n\nWhen you finish a piece of work, commit it with a clear message. Each commit gets an automatic code review, and the findings come back to you."
	}
	if len(portEnv) > 0 {
		var kv []string
		for _, k := range sortedKeys(portEnv) {
			kv = append(kv, k+"="+portEnv[k])
		}
		p += fmt.Sprintf("\n\n(Context: you are in a git worktree on branch %s. It has its own dev server ports so it can run next to other checkouts: %s. These are set in your environment and in %s.)",
			vars["branch"], strings.Join(kv, ", "), cfg.EnvFile)
		if cfg.WebPort != "" && cfg.Dev != "" && vars["host"] != "" {
			p += fmt.Sprintf(" (When the dev server runs, started with `agentctl dev`, the app is at %s.)", cfg.webURL(vars["host"]))
		}
	}
	return p
}

const taskFile = ".agentctl/task"

// Summary is a one line description of the task, for agentctl list.
func (t Task) Summary() string {
	switch t.Kind {
	case "linear":
		return strings.TrimSpace("Linear " + t.ID + " " + t.Notes)
	case "sentry":
		return strings.TrimSpace("Sentry " + t.ID + " " + t.Notes)
	case "issue":
		return strings.TrimSpace(t.ID + " " + t.Notes)
	}
	return strings.Join(strings.Fields(t.Notes), " ")
}

// saveTask remembers what an agent was started with, in the worktree.
func saveTask(r *Repo, worktree string, t Task) {
	summary := t.Summary()
	if summary == "" {
		return
	}
	if err := os.MkdirAll(filepath.Join(worktree, ".agentctl"), 0o755); err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(worktree, taskFile), []byte(summary+"\n"), 0o644)
	_ = r.ExcludePath(worktree, ".agentctl/")
}

// describeWork picks the best short description of what goes on in a worktree:
// the agent's own terminal title (Claude and Codex set it to a summary of
// the conversation), else the task it was started with.
func describeWork(agentKind, title, worktree string) string {
	title = strings.TrimSpace(title)
	if i := strings.LastIndex(title, " | "); i > 0 {
		title = title[:i] // codex adds " | <folder>"
	}
	if rest, ok := strings.CutPrefix(title, "π - "); ok {
		title = rest // pi's title is "π - <folder>" until it has a topic
	}
	if title == filepath.Base(worktree) {
		title = "" // just the folder name says nothing
	}
	generic := title == "" || strings.EqualFold(title, agentKind) || strings.EqualFold(title, "Claude Code") ||
		strings.HasPrefix(strings.ToLower(title), strings.ToLower(agentKind)+" ") || // the shell's "claude '...'"
		strings.HasPrefix(title, "~") || strings.HasPrefix(title, "/")
	if !generic {
		return title
	}
	if data, err := os.ReadFile(filepath.Join(worktree, taskFile)); err == nil {
		return strings.TrimSpace(string(data))
	}
	return ""
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}
