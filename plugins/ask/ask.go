package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed pick-prompt.md
var pickPrompt string

//go:embed ask-prompt.md
var askPrompt string

const (
	// askTimeout is how long the agent may look for an answer.
	askTimeout = 10 * time.Minute
	// pickTimeout is how long the cheap model may take to pick the repos.
	pickTimeout = 2 * time.Minute
	// questionMax keeps a question to what fits in a prompt.
	questionMax = 4000
	// aboutMax is how much of each wiki (or README) the picking model reads.
	aboutMax = 1500
	// threadTurns and threadMax are how many earlier questions and answers
	// a follow-up takes along, and how many bytes of them at most.
	threadTurns = 4
	threadMax   = 24 << 10
	// issueMax is the most of an issue (--issue) that goes in the prompt.
	issueMax = 1 << 20
)

// askOpts are the arguments of ask.
type askOpts struct {
	question string
	repos    []string // --repo: look here, pick none
	json     bool     // -o json
	save     string   // --save <id>: write the answer for the phone app
	keep     bool     // --keep: save the answer for the phone app under a new id
	follow   string   // --follow <id>: a follow-up to that saved answer
	issue    string   // --issue <file>: the issue the question is on, as JSON; the answer is posted there
}

func parseAsk(args []string) (askOpts, error) {
	var o askOpts
	var words []string
	value := func(i *int, flag string) (string, error) {
		if *i+1 >= len(args) {
			return "", fmt.Errorf("%s needs a value", flag)
		}
		*i++
		return args[*i], nil
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			words = append(words, args[i+1:]...)
			i = len(args)
		case a == "--repo" || a == "-r":
			v, err := value(&i, a)
			if err != nil {
				return o, err
			}
			o.repos = append(o.repos, splitList(v)...)
		case strings.HasPrefix(a, "--repo="):
			o.repos = append(o.repos, splitList(strings.TrimPrefix(a, "--repo="))...)
		case a == "-o" || a == "--output":
			v, err := value(&i, a)
			if err != nil {
				return o, err
			}
			if v != "json" {
				return o, fmt.Errorf("ask prints text, or JSON with -o json; not -o %s", v)
			}
			o.json = true
		case a == "--save":
			v, err := value(&i, a)
			if err != nil {
				return o, err
			}
			if !answerID.MatchString(v) {
				return o, fmt.Errorf("--save: %q is no answer id", v)
			}
			o.save = v
		case a == "--keep":
			o.keep = true
		case a == "--follow":
			v, err := value(&i, a)
			if err != nil {
				return o, err
			}
			if !answerID.MatchString(v) {
				return o, fmt.Errorf("--follow: %q is no answer id", v)
			}
			o.follow = v
		case a == "--issue":
			v, err := value(&i, a)
			if err != nil {
				return o, err
			}
			o.issue = v
		case strings.HasPrefix(a, "-") && len(words) == 0:
			return o, fmt.Errorf("unknown flag %s\n\nusage: hagos ask [--repo a,b] [-o json] <question>", a)
		default:
			words = append(words, a)
		}
	}
	o.question = strings.TrimSpace(strings.Join(words, " "))
	switch {
	case o.question == "":
		return o, errors.New(`usage: hagos ask [--repo a,b] [-o json] <question>, like hagos ask "where do we check the session token?"`)
	case len(o.question) > questionMax:
		return o, fmt.Errorf("the question is %d bytes; at most %d", len(o.question), questionMax)
	case o.keep && o.save != "":
		return o, errors.New("--keep makes a new id, and --save names one; drop one of them")
	case o.issue != "" && (len(o.repos) != 1 || o.keep || o.save != "" || o.follow != ""):
		return o, errors.New("--issue needs one --repo, the issue's, and goes with no --keep, --save or --follow")
	}
	return o, nil
}

func splitList(s string) []string {
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// answer is what ask gives, and what -o json prints.
type answer struct {
	Question string      `json:"question"`
	Repos    []askedRepo `json:"repos"`
	Picked   bool        `json:"picked"` // the model picked the repos (no --repo, and more than max_repos)
	Answer   string      `json:"answer"`
	Links    []link      `json:"links"`

	// ID is the saved answer's id, with --keep or --save: --follow takes
	// it, and the phone app shows the answer under it.
	ID string `json:"id,omitempty"`
	// Follows is the saved answer this one follows up on, and Thread the
	// questions and answers before this one, the oldest first.
	Follows string `json:"follows,omitempty"`
	Thread  []turn `json:"thread,omitempty"`
	// Work is the prompt that starts work on the answer: the question, the
	// answer and the thread. hagos and the page's Do it button use it.
	Work string `json:"work,omitempty"`
}

// turn is an earlier question and its answer in a thread.
type turn struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// askedRepo is a repo the agent looked in, at which commit.
type askedRepo struct {
	Name   string `json:"name"`
	GitHub string `json:"github,omitempty"`
	SHA    string `json:"sha"`
	Ref    string `json:"ref"` // like origin/main
	Wiki   bool   `json:"wiki"`
	// Finished is how many removed worktrees the agent had notes about.
	Finished int `json:"finished,omitempty"`

	path, dir string     // the main checkout, and the copy the agent read
	work      []finished // the work in the notes
}

// link is a place in the code the answer cites, which is there, or a PR in
// the notes about finished work.
type link struct {
	Ref  string `json:"ref"` // as the answer wrote it: api/src/auth.ts:42, or api#12
	Repo string `json:"repo"`
	Path string `json:"path,omitempty"`
	Line int    `json:"line,omitempty"`
	End  int    `json:"end,omitempty"`
	PR   int    `json:"pr,omitempty"` // for a PR, which has no path and line
	// URL is the file at that commit on GitHub, or the PR; File is the file
	// in the repo's main checkout, for a repo not on GitHub.
	URL  string `json:"url,omitempty"`
	File string `json:"file,omitempty"`
}

func askCmd(ctx context.Context, w *world, cfg config, args []string, stdout, stderr io.Writer) error {
	o, err := parseAsk(args)
	if err != nil {
		return err
	}
	if o.keep {
		// Like a question from the phone, but no limit: you wait for it.
		now := w.now()
		o.save = newAnswerID(now)
		if err := addToIndex(savedAnswer{ID: o.save, Status: "working", Question: o.question, At: now}, false); err != nil {
			return err
		}
		if err := writePage(); err != nil {
			fmt.Fprintln(stderr, err)
		}
	}
	a, err := ask(ctx, w, cfg, o, stderr)
	if a != nil && o.save != "" {
		a.ID = o.save
	}
	if o.save != "" {
		if serr := saveAnswer(o.save, o.question, a, err, w.now()); serr != nil {
			fmt.Fprintln(stderr, serr)
		}
	}
	if err != nil {
		return err
	}
	if o.json {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(a)
	}
	printAnswer(stdout, a)
	return nil
}

// ask picks the repos, copies them at their default branch, and lets a
// read-only agent answer, from them and from notes about the work done there
// before. What it does goes to log.
func ask(ctx context.Context, w *world, cfg config, o askOpts, log io.Writer) (*answer, error) {
	a := &answer{Question: o.question, Links: []link{}}
	var issue json.RawMessage
	if o.issue != "" {
		var err error
		if issue, err = readIssue(o.issue); err != nil {
			return nil, err
		}
	}
	if o.follow != "" {
		before, err := loadAnswer(o.follow)
		if err != nil {
			return nil, err
		}
		if before.Status != "done" || before.answer == nil {
			return nil, fmt.Errorf("answer %s has no answer to follow up on (it is %s)", o.follow, before.Status)
		}
		a.Follows = o.follow
		a.Thread = cutThread(append(slices.Clone(before.Thread), turn{Question: before.Question, Answer: before.Answer}))
		if len(o.repos) == 0 {
			for _, r := range before.Repos {
				o.repos = append(o.repos, r.Name)
			}
		}
	}
	all, err := w.repos(ctx)
	if err != nil {
		return nil, err
	}
	var chosen []repo
	switch {
	case len(o.repos) > 0:
		for _, name := range o.repos {
			r, err := findRepo(all, name)
			if err != nil {
				return nil, err
			}
			if !slices.ContainsFunc(chosen, func(c repo) bool { return c.Name == r.Name }) {
				chosen = append(chosen, r)
			}
		}
	default:
		var wanted []repo
		for _, r := range all {
			if cfg.wants(r) {
				wanted = append(wanted, r)
			}
		}
		if len(wanted) == 0 {
			return nil, errors.New("no repos to look in: hagos repos finds none, or repos in [plugins.ask] names none of them")
		}
		chosen = wanted
		if len(wanted) > cfg.MaxRepos {
			if chosen, err = pick(ctx, w, cfg, o.question, wanted); err != nil {
				return nil, err
			}
			a.Picked = true
		}
	}
	names := make([]string, len(chosen))
	for i, r := range chosen {
		names[i] = r.Name
	}
	fmt.Fprintf(log, "Looking in %s…\n", strings.Join(names, ", "))

	// The watch does this too, but only runs with [plugins.ask] in the config.
	pruneSnapshots(w.now())

	var dirs, histories []string
	var data []map[string]string
	for _, r := range chosen {
		sha, label, err := w.head(ctx, r.Path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", r.Name, err)
		}
		if o.issue != "" && !strings.HasPrefix(label, "origin/") {
			return nil, fmt.Errorf("%s has no origin/HEAD, so the answer could show commits that are not pushed: git -C %s remote set-head origin --auto", r.Name, r.Path)
		}
		dir, err := w.snapshot(ctx, r, sha)
		if err != nil {
			return nil, err
		}
		wiki := readWiki(r.Name)

		// Without the notes the code can still answer most questions. They
		// have your words to agents, so an answer that others read gets none.
		var history string
		var work []finished
		if o.issue == "" {
			var done func()
			history, work, done, err = w.history(ctx, r)
			if err != nil {
				fmt.Fprintf(log, "%s: answering without what was done before: %v\n", r.Name, err)
			}
			defer done()
		}

		a.Repos = append(a.Repos, askedRepo{Name: r.Name, GitHub: r.GitHub, SHA: sha, Ref: label, Wiki: wiki != "",
			Finished: len(work), path: r.Path, dir: dir, work: work})
		dirs = append(dirs, dir)
		about := map[string]string{"name": r.Name, "folder": dir, "commit": sha, "ref": label, "wiki": wiki}
		if history != "" {
			about["history"] = history
			histories = append(histories, history)
		}
		data = append(data, about)
	}
	in := map[string]any{"question": o.question, "repos": data}
	if len(a.Thread) > 0 {
		in["earlier"] = a.Thread
	}
	if issue != nil {
		in["issue"] = issue
	}
	text, err := w.agent(ctx, cfg.Model, dirs[0], append(dirs[1:], histories...), askPrompt, in, askTimeout)
	if err != nil {
		return nil, err
	}
	if text == "" {
		return nil, errors.New("the agent gave no answer")
	}
	if o.issue != "" {
		// The folder is a path on this machine.
		text = strings.ReplaceAll(text, dirs[0], chosen[0].Name)
	}
	a.Answer = text
	a.Links = append(findLinks(text, a.Repos), findPRLinks(text, a.Repos)...)
	a.Work = workPrompt(a)
	return a, nil
}

// readIssue reads the JSON of the issue a question is on.
func readIssue(path string) (json.RawMessage, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("--issue: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, issueMax+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("--issue: %w", err)
	case len(data) > issueMax:
		return nil, fmt.Errorf("--issue: %s is more than %d bytes", path, issueMax)
	case !json.Valid(data):
		return nil, fmt.Errorf("--issue: %s is no JSON", path)
	}
	return data, nil
}

// cutThread keeps the last threadTurns turns, and drops the oldest until
// they fit in threadMax bytes. The last one always stays, cut if it must.
func cutThread(t []turn) []turn {
	if len(t) > threadTurns {
		t = t[len(t)-threadTurns:]
	}
	size := func() int {
		n := 0
		for _, x := range t {
			n += len(x.Question) + len(x.Answer)
		}
		return n
	}
	for len(t) > 1 && size() > threadMax {
		t = t[1:]
	}
	if len(t) == 1 && size() > threadMax {
		t = []turn{{Question: t[0].Question, Answer: cutBytes(t[0].Answer, max(threadMax-len(t[0].Question), 0))}}
	}
	return t
}

// workPrompt is the prompt that starts work on an answer: the question
// first (the branch is named from it), then what was answered. It says
// the answer may be wrong: the agent that wrote it could only read.
func workPrompt(a *answer) string {
	var from []string
	for _, r := range a.Repos {
		from = append(from, fmt.Sprintf("%s at %s %s", r.Name, r.Ref, short(r.SHA)))
	}
	var b strings.Builder
	b.WriteString(a.Question)
	fmt.Fprintf(&b, "\n\nI asked this as a question first, and an agent that can only read answered it from the code (%s). Now act on it: make the change the question and the answer lead to. Check the answer in the code first, as it may be wrong or out of date. If it says something must run to find out (the tests, a build, the app), run it. If it is still not clear what to change, ask me.\n", strings.Join(from, ", "))
	if earlierWork(a.Repos) != "" {
		b.WriteString("\nIt also had notes about finished work, so it can quote what I told other agents. Do not copy those words to a commit or a PR.\n")
	}
	if len(a.Thread) > 0 {
		b.WriteString("\nWhat I asked before it, and the answers:\n")
		for _, t := range a.Thread {
			fmt.Fprintf(&b, "\nQuestion: %s\n\nAnswer:\n%s\n", t.Question, t.Answer)
		}
	}
	fmt.Fprintf(&b, "\nThe answer:\n%s\n", a.Answer)
	return b.String()
}

// pick asks the cheap model which repos fit the question, from the start
// of each wiki, or of the README when there is no wiki yet.
func pick(ctx context.Context, w *world, cfg config, question string, repos []repo) ([]repo, error) {
	type about struct {
		Name  string `json:"name"`
		About string `json:"about"`
	}
	var abouts []about
	for _, r := range repos {
		text := readWiki(r.Name)
		if text == "" {
			text = readme(r.Path)
		}
		abouts = append(abouts, about{Name: r.Name, About: cutBytes(text, aboutMax)})
	}
	said, err := w.model(ctx, cfg.WikiModel, pickPrompt, map[string]any{"question": question, "max_repos": cfg.MaxRepos, "repos": abouts}, pickTimeout)
	if err != nil {
		return nil, fmt.Errorf("picking the repos: %w (name them with --repo)", err)
	}
	var names []string
	if i, j := strings.Index(said, "["), strings.LastIndex(said, "]"); i >= 0 && j > i {
		_ = json.Unmarshal([]byte(said[i:j+1]), &names)
	}
	var chosen []repo
	for _, n := range names {
		i := slices.IndexFunc(repos, func(r repo) bool { return strings.EqualFold(r.Name, strings.TrimSpace(n)) })
		if i >= 0 && !slices.ContainsFunc(chosen, func(c repo) bool { return c.Name == repos[i].Name }) {
			chosen = append(chosen, repos[i])
		}
		if len(chosen) == cfg.MaxRepos {
			break
		}
	}
	if len(chosen) == 0 {
		return nil, errors.New("no repo seems to fit the question; name one with --repo")
	}
	return chosen, nil
}

// readme is the start of the README in a repo's main checkout, or "".
func readme(path string) string {
	for _, name := range []string{"README.md", "README", "readme.md", "Readme.md", "README.markdown", "README.rst", "README.txt"} {
		if text := readHead(filepath.Join(path, name), aboutMax); text != "" {
			return text
		}
	}
	return ""
}

// citeRe is a place in the code as the prompt asks for it:
// <repo>/<path>:<line> or :<from>-<to>.
var citeRe = regexp.MustCompile(`([A-Za-z0-9._-]+)/([A-Za-z0-9._/@+~-]+):([0-9]+)(?:-([0-9]+))?`)

// findLinks are the places text cites in the repos asked, that are files
// in the copy the agent read. A path the model made up gets no link.
func findLinks(text string, repos []askedRepo) []link {
	links := []link{}
	seen := map[string]bool{}
	for _, m := range citeRe.FindAllStringSubmatchIndex(text, -1) {
		if m[0] > 0 && isPathByte(text[m[0]-1]) {
			continue // part of a longer path
		}
		name, path, ref := text[m[2]:m[3]], text[m[4]:m[5]], text[m[0]:m[1]]
		i := slices.IndexFunc(repos, func(r askedRepo) bool { return r.Name == name })
		if i < 0 || seen[ref] || !filepath.IsLocal(path) {
			continue
		}
		r := repos[i]
		if info, err := os.Stat(filepath.Join(r.dir, filepath.FromSlash(path))); err != nil || !info.Mode().IsRegular() {
			continue
		}
		l := link{Ref: ref, Repo: name, Path: path}
		l.Line, _ = strconv.Atoi(text[m[6]:m[7]])
		if m[8] >= 0 {
			l.End, _ = strconv.Atoi(text[m[8]:m[9]])
		}
		if l.Line < 1 {
			continue
		}
		if l.End <= l.Line {
			l.End = 0
		}
		if r.GitHub != "" {
			l.URL = githubLink(r.GitHub, r.SHA, path, l.Line, l.End)
		} else {
			l.File = filepath.Join(r.path, filepath.FromSlash(path))
		}
		seen[ref] = true
		links = append(links, l)
	}
	return links
}

func isPathByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.IndexByte("._/-", b) >= 0
}

// githubLink is the file at sha on GitHub, at the line or lines.
func githubLink(gh, sha, path string, line, end int) string {
	parts := strings.Split(path, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	u := fmt.Sprintf("https://github.com/%s/blob/%s/%s#L%d", gh, sha, strings.Join(parts, "/"), line)
	if end > 0 {
		u += fmt.Sprintf("-L%d", end)
	}
	return u
}

// printAnswer prints the answer, where it was read, and the links.
func printAnswer(out io.Writer, a *answer) {
	fmt.Fprintln(out, termSafe(a.Answer))
	fmt.Fprintln(out)
	var from []string
	for _, r := range a.Repos {
		from = append(from, fmt.Sprintf("%s (%s at %s)", r.Name, r.Ref, short(r.SHA)))
	}
	fmt.Fprintf(out, "Read in %s%s.\n", strings.Join(from, ", "), earlierWork(a.Repos))
	if len(a.Links) == 0 {
		return
	}
	width := 0
	for _, l := range a.Links {
		width = max(width, len(l.Ref))
	}
	for _, l := range a.Links {
		fmt.Fprintf(out, "  %-*s  %s\n", width, l.Ref, orElse(l.URL, l.File))
	}
}
