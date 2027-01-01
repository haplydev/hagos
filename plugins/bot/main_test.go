package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/connect/hub"
	"github.com/haplydev/hagos/internal/mention"
	"github.com/haplydev/hagos/internal/ourapp"
)

var t0 = time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

// fake plays GitHub, gh, git and Hagos.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	now time.Time

	// GitHub
	threads   []thread                // newest first, as GitHub gives them
	issues    map[string]*issue       // by owner/name#N
	down      map[string]string       // owner/name#N → the GraphQL error type its read gives
	edits     map[string][]ourapp.Who // who edited a node, oldest first
	renames   map[string][]ourapp.Who // who renamed an issue or PR, by its node
	editsErr  string                  // the GraphQL error type a look at the edits gives
	apps      []string                // logins that are Apps
	postErr   string                  // the GraphQL error type each write gives
	searchErr string                  // the one a search gives
	scopes    string
	whose     string   // the login the bot's token belongs to
	visible   []string // repos the bot sees; all can assign it but the ones in noAssign
	noAssign  []string
	posts     []string // "EYES node", "comment node: text"
	involved  string   // what a search for the bot finds
	older     []string // nodes of comments the issue read leaves out: many are newer
	reads     int      // issue reads
	looks     int      // reads of the notifications
	unchangd  int      // 304 answers

	// the machine
	you       string
	youID     int64 // 0 is 11
	youToken  bool  // gh may be asked for your own token
	noToken   bool
	autonomy  string // of app
	list      string
	queue     string
	pushers   []string
	permErr   error
	promptErr error
	prompts   []string // "worktree: text"
	feedErr   error
	fed       []string // the worktrees hagos feedback ran for

	asker  *asker
	asked  [][]string // what hagos got for questions
	read   string     // the issue the last one gave
	answer string     // what the ask plugin prints
	askErr error
}

func newFake(t *testing.T) *fake {
	t.Helper()
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	t.Setenv("HAGOS_PLUGIN_CONFIG", "")
	t.Setenv("HAGOS", "hagos")

	f := &fake{t: t, now: t0, issues: map[string]*issue{}, down: map[string]string{}, scopes: "gist, read:org, repo", whose: "my-bot",
		visible: []string{"hanse/app"}, you: "hanse", autonomy: "automerge", list: "[]", queue: "[]",
		asker: newAsker(), answer: `{"answer": "Yes. The list can be empty.", "links": []}`}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) serve(rw http.ResponseWriter, r *http.Request) {
	if token := r.Header.Get("Authorization"); token != "Bearer bot-token" && !(f.youToken && token == "Bearer your-token") {
		rw.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch r.URL.Path {
	case "/user":
		rw.Header().Set("X-OAuth-Scopes", f.scopes)
		_ = json.NewEncoder(rw).Encode(actor{f.whose})
	case "/notifications":
		f.looks++
		since, err := time.Parse(time.RFC3339, r.URL.Query().Get("since"))
		if err != nil || r.URL.Query().Get("participating") != "true" || r.URL.Query().Get("all") != "true" {
			f.t.Errorf("notifications asked with %s", r.URL.RawQuery)
		}
		var got []thread
		for _, t := range f.threads {
			if !t.UpdatedAt.Before(since) {
				got = append(got, t)
			}
		}
		data, _ := json.Marshal(got)
		etag := fmt.Sprintf(`"%s"`, hexID(string(data)+since.String()))
		rw.Header().Set("ETag", etag)
		rw.Header().Set("X-Poll-Interval", "90")
		if r.Header.Get("If-None-Match") == etag {
			f.unchangd++
			rw.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = rw.Write(data)
	case "/graphql":
		f.graphql(rw, r)
	default:
		f.t.Errorf("unknown call %s", r.URL.Path)
	}
}

func (f *fake) graphql(rw http.ResponseWriter, r *http.Request) {
	var q struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	_ = json.NewDecoder(r.Body).Decode(&q)
	answer := func(data any, kind string) {
		res := map[string]any{"data": data}
		if kind != "" {
			res["errors"] = []map[string]string{{"type": kind, "message": "no: " + kind}}
		}
		_ = json.NewEncoder(rw).Encode(res)
	}

	switch {
	case strings.Contains(q.Query, "addReaction"), strings.Contains(q.Query, "addComment"):
		if f.postErr == "" {
			post := fmt.Sprintf("%v %v", q.Variables["content"], q.Variables["id"])
			if strings.Contains(q.Query, "addComment") {
				post = fmt.Sprintf("comment %v: %v", q.Variables["id"], q.Variables["body"])
			}
			f.posts = append(f.posts, post)
		}
		answer(nil, f.postErr)
	case strings.Contains(q.Query, "userContentEdits"):
		if f.editsErr != "" {
			answer(nil, f.editsErr)
			return
		}
		answer(f.texts(q.Variables), "")
	case strings.Contains(q.Query, "... on IssueComment"):
		f.reads++
		if node := f.commentNode(fmt.Sprint(q.Variables["id"])); node != nil {
			answer(map[string]any{"node": node}, "")
			return
		}
		answer(map[string]any{"node": nil}, "NOT_FOUND")
	case strings.Contains(q.Query, "reviewThreads(first"):
		f.reads++
		answer(map[string]any{"node": map[string]any{"reviewThreads": f.threadPage(q.Variables)}}, "")
	case strings.Contains(q.Query, "search("):
		if q.Variables["q"] != "involves:my-bot -author:my-bot updated:>=2026-11-22" {
			f.t.Errorf("searched for %v", q.Variables["q"])
		}
		nodes := []map[string]string{}
		if f.involved != "" {
			nodes = append(nodes, map[string]string{"url": f.involved})
		}
		answer(map[string]any{"search": map[string]any{"nodes": nodes}}, f.searchErr)
	case strings.Contains(q.Query, "assignableUsers"):
		data, kind := map[string]any{}, ""
		for i := 0; q.Variables[fmt.Sprintf("o%d", i)] != nil; i++ {
			name := fmt.Sprintf("%v/%v", q.Variables[fmt.Sprintf("o%d", i)], q.Variables[fmt.Sprintf("n%d", i)])
			key := fmt.Sprintf("r%d", i)
			switch {
			case !slices.Contains(f.visible, name):
				data[key], kind = nil, "NOT_FOUND"
			case slices.Contains(f.noAssign, name):
				data[key] = map[string]any{"assignableUsers": map[string]any{"nodes": []actor{{"my-bot-2"}}}}
			default:
				data[key] = map[string]any{"assignableUsers": map[string]any{"nodes": []actor{{"My-Bot"}}}}
			}
		}
		answer(data, kind)
	default:
		f.reads++
		name := fmt.Sprintf("%v/%v", q.Variables["owner"], q.Variables["name"])
		key := fmt.Sprintf("%s#%v", name, q.Variables["number"])
		if kind := f.down[key]; kind != "" {
			answer(map[string]any{"repository": nil}, kind)
			return
		}
		answer(map[string]any{"repository": map[string]any{"nameWithOwner": name, "issueOrPullRequest": f.newest(f.issues[key])}}, "")
	}
}

// newest is the issue without the comments in older.
func (f *fake) newest(is *issue) *issue {
	if is == nil || len(f.older) == 0 {
		return is
	}
	left := func(all []comment) []comment {
		return slices.DeleteFunc(slices.Clone(all), func(c comment) bool { return slices.Contains(f.older, c.Node) })
	}

	some := *is
	some.Comments.Nodes, some.Reviews.Nodes = left(is.Comments.Nodes), left(is.Reviews.Nodes)
	some.ReviewThreads.Nodes = slices.Clone(is.ReviewThreads.Nodes)
	for i := range some.ReviewThreads.Nodes {
		th := &some.ReviewThreads.Nodes[i]
		th.Comments.Nodes = left(th.Comments.Nodes)
	}
	return &some
}

// threadPage answers a look at a PR's review threads, one at a time.
func (f *fake) threadPage(vars map[string]any) any {
	from := 0
	if after, ok := vars["after"].(string); ok {
		_, _ = fmt.Sscan(after, &from)
	}
	for _, is := range f.issues {
		if all := is.ReviewThreads.Nodes; is.Node == vars["id"] && from < len(all) {
			return map[string]any{"pageInfo": map[string]any{"hasNextPage": from+1 < len(all), "endCursor": fmt.Sprint(from + 1)}, "nodes": all[from : from+1]}
		}
	}
	return map[string]any{"pageInfo": map[string]any{}, "nodes": []any{}}
}

// commentNode answers a look at one comment or review, or nil.
func (f *fake) commentNode(node string) any {
	for _, is := range f.issues {
		all := map[string][]comment{"IssueComment": is.Comments.Nodes, "PullRequestReview": is.Reviews.Nodes}
		for _, th := range is.ReviewThreads.Nodes {
			all["PullRequestReviewComment"] = append(all["PullRequestReviewComment"], th.Comments.Nodes...)
		}
		for kind, comments := range all {
			for _, c := range comments {
				if c.Node == node {
					return struct {
						comment
						Type string            `json:"__typename"`
						On   map[string]string `json:"on"`
					}{c, kind, map[string]string{"id": is.Node}}
				}
			}
		}
	}
	return nil
}

// texts answers the questions of internal/ourapp. Edits come two at a time.
func (f *fake) texts(vars map[string]any) map[string]any {
	from := 0
	if after, ok := vars["after"].(string); ok {
		_, _ = fmt.Sscan(after, &from)
	}
	text := func(node, url, body string, author *actor) map[string]any {
		all := f.edits[node]
		to := min(from+2, len(all))
		edits := []map[string]any{}
		for _, w := range all[min(from, to):to] {
			edits = append(edits, map[string]any{"editor": w})
		}
		t := map[string]any{"id": node, "url": url, "body": body,
			"userContentEdits": map[string]any{"pageInfo": map[string]any{"hasNextPage": to < len(all), "endCursor": fmt.Sprint(to)}, "nodes": edits}}
		if author != nil {
			kind := "User"
			if slices.Contains(f.apps, author.Login) {
				kind = "Bot"
			}
			t["author"] = ourapp.Who{Login: author.Login, Type: kind}
		}
		return t
	}
	list := func(comments []comment) map[string]any {
		nodes := []map[string]any{}
		for _, c := range comments {
			nodes = append(nodes, text(c.Node, c.URL, c.Body, c.Author))
		}
		return map[string]any{"pageInfo": map[string]any{}, "nodes": nodes}
	}
	// GitHub has the comments on lines in a review.
	reviews := func(is *issue) map[string]any {
		var lines []comment
		for _, th := range is.ReviewThreads.Nodes {
			lines = append(lines, th.Comments.Nodes...)
		}
		all := list(append([]comment{{Node: "R_lines"}}, is.Reviews.Nodes...))
		for i, n := range all["nodes"].([]map[string]any) {
			n["comments"] = list(nil)
			if i == 0 {
				n["comments"] = list(lines)
			}
		}
		return all
	}

	if number, ok := vars["number"]; ok {
		is := f.issues[fmt.Sprintf("%v/%v#%v", vars["owner"], vars["name"], number)]
		renames := []map[string]any{}
		for _, w := range f.renames[is.Node] {
			renames = append(renames, map[string]any{"actor": w})
		}
		th := text(is.Node, is.URL, is.Body, is.Author)
		th["__typename"], th["timelineItems"], th["comments"] = is.Type, map[string]any{"nodes": renames}, list(is.Comments.Nodes)
		return map[string]any{"repository": map[string]any{"issueOrPullRequest": th}}
	}
	for _, is := range f.issues {
		if is.Node == vars["id"] && is.Type == "PullRequest" {
			return map[string]any{"node": map[string]any{"reviews": reviews(is)}}
		}
		all := []comment{{Node: is.Node, URL: is.URL, Author: is.Author}}
		all = append(append(all, is.Comments.Nodes...), is.Reviews.Nodes...)
		for _, th := range is.ReviewThreads.Nodes {
			all = append(all, th.Comments.Nodes...)
		}
		for _, c := range all {
			if c.Node == vars["id"] {
				return map[string]any{"node": text(c.Node, c.URL, c.Body, c.Author)}
			}
		}
	}
	return map[string]any{"node": nil}
}

func (f *fake) run(_ context.Context, dir, name string, args ...string) (string, error) {
	line := name + " " + strings.Join(args, " ")
	switch {
	case line == "gh auth token --hostname github.com" && f.youToken:
		return "your-token\n", nil
	case strings.HasPrefix(line, "gh auth token"):
		if f.noToken || args[len(args)-1] != "my-bot" {
			return "", errors.New("gh auth: no oauth token found")
		}
		return "bot-token\n", nil
	case strings.Contains(line, "/collaborators/"):
		if f.permErr != nil {
			return "", f.permErr
		}
		for _, p := range f.pushers {
			if strings.Contains(line, "/collaborators/"+p+"/") {
				return "write\n", nil
			}
		}
		return "read\n", nil
	case strings.HasPrefix(line, "gh api") && strings.Contains(line, `\(.id)`):
		return fmt.Sprintf("%d %s\n", cmp.Or(f.youID, 11), f.you), nil
	case strings.HasPrefix(line, "gh api"):
		return f.you + "\n", nil
	case name == "git":
		if dir == "/r/app" {
			return "git@github.com:hanse/app.git\n", nil
		}
		return "https://github.com/hanse/other\n", nil
	case line == "hagos repos -o json":
		return fmt.Sprintf(`{"repos":[{"name":"app","path":"/r/app","autonomy":%q},{"name":"other","path":"/r/other","autonomy":"pr"}]}`, f.autonomy), nil
	case line == "hagos list -o json --all --fleet":
		return f.list, nil
	case line == "hagos queue list -o json":
		return f.queue, nil
	case strings.HasPrefix(line, "hagos prompt"):
		if f.promptErr != nil {
			return "", f.promptErr
		}
		f.prompts = append(f.prompts, args[1]+": "+args[2])
		return "", nil
	case strings.HasPrefix(line, "hagos feedback "):
		if f.feedErr != nil {
			return "", f.feedErr
		}
		f.fed = append(f.fed, strings.Join(args[1:], " "))
		return "", nil
	}
	return "", fmt.Errorf("unknown command: %s", line)
}

func (f *fake) world() *world {
	return &world{run: f.run, ask: f.ask, asker: f.asker, now: func() time.Time { return f.now }, api: f.srv.URL, hub: &hub.Client{}}
}

// ask plays the ask plugin. It runs next to the rounds: wait for f.asker.all
// before you look at what it got.
func (f *fake) ask(_ context.Context, args ...string) (string, error) {
	f.asked = append(f.asked, args)
	if at := slices.Index(args, "--issue"); at >= 0 {
		data, _ := os.ReadFile(args[at+1])
		f.read = string(data)
	}
	return f.answer, f.askErr
}

const botConfig = `{"login": "my-bot"}`

// first runs the first round, which only notes the time.
func (f *fake) first(cfgJSON string) *fake {
	f.t.Helper()
	if starts, _, _ := f.round(cfgJSON); len(starts) != 0 {
		f.t.Fatalf("the first round started %v", starts)
	}
	f.now = f.now.Add(time.Minute)
	return f
}

// round runs one watch round, and gives the starts and notifications it
// printed, and its log.
func (f *fake) round(cfgJSON string) ([]start, []notification, string) {
	f.t.Helper()
	starts, notes, log, err := f.roundErr(cfgJSON)
	if err != nil {
		f.t.Fatalf("round: %v\n%s", err, log)
	}
	return starts, notes, log
}

func (f *fake) roundErr(cfgJSON string) ([]start, []notification, string, error) {
	f.t.Helper()
	f.t.Setenv("HAGOS_PLUGIN_CONFIG", cfgJSON)
	cfg, err := loadConfig()
	if err != nil {
		f.t.Fatal(err)
	}
	st, err := loadState()
	if err != nil {
		f.t.Fatal(err)
	}
	w := f.world()
	var out, log bytes.Buffer
	r := &round{w: w, bot: w.bot(cfg.Login), say: w.voice(cfg.Login), cfg: cfg, st: st, out: json.NewEncoder(&out), log: &log}
	runErr := r.run(f.t.Context())
	starts, notes := printed(f.t, &out)
	return starts, notes, log.String(), runErr
}

// printed is what a round printed for Hagos.
func printed(t *testing.T, out io.Reader) (starts []start, notes []notification) {
	t.Helper()
	dec := json.NewDecoder(out)
	for dec.More() {
		var line struct {
			start
			Notify *notification `json:"notify"`
		}
		if err := dec.Decode(&line); err != nil {
			t.Fatal(err)
		}
		if line.Notify != nil {
			notes = append(notes, *line.Notify)
		} else {
			starts = append(starts, line.start)
		}
	}
	return starts, notes
}

// issue adds an open issue by you, from before the bot watched.
func (f *fake) issue(n int) *issue {
	is := &issue{Type: "Issue", Node: fmt.Sprintf("I_%d", n), ID: fmt.Sprint(1000 + n), Number: n, Title: "Crash on empty list", State: "OPEN",
		URL: fmt.Sprintf("https://github.com/hanse/app/issues/%d", n), CreatedAt: t0.Add(-24 * time.Hour), Author: &actor{"hanse"}}
	f.issues[fmt.Sprintf("hanse/app#%d", n)] = is
	return is
}

// touched tells the bot that something happened on hanse/app#n now.
func (f *fake) touched(n int) {
	kind, path := "Issue", "issues"
	if f.issues[fmt.Sprintf("hanse/app#%d", n)].Type == "PullRequest" {
		kind, path = "PullRequest", "pulls"
	}
	f.threadAt(n, kind, path, f.now)
}

func (f *fake) threadAt(n int, kind, path string, at time.Time) {
	th := thread{ID: fmt.Sprint(n), UpdatedAt: at}
	th.Subject.Type, th.Subject.URL = kind, fmt.Sprintf("https://api.github.com/repos/hanse/app/%s/%d", path, n)
	th.Repo.FullName = "hanse/app"
	f.threads = slices.DeleteFunc(f.threads, func(t thread) bool { return t.ID == th.ID })
	f.threads = append([]thread{th}, f.threads...)
}

// says adds a comment on hanse/app#n, now.
func (f *fake) says(n, id int, who, body string) {
	is := f.issues[fmt.Sprintf("hanse/app#%d", n)]
	is.Comments.Nodes = append(is.Comments.Nodes, comment{Node: fmt.Sprintf("C_%d", id), ID: fmt.Sprint(id),
		URL: fmt.Sprintf("%s#issuecomment-%d", is.URL, id), Body: body, CreatedAt: f.now, Author: &actor{who}})
	f.touched(n)
}

// assigns assigns the bot to hanse/app#n, now.
func (f *fake) assigns(n int, who string) {
	is := f.issues[fmt.Sprintf("hanse/app#%d", n)]
	is.Assignees.Nodes = []actor{{"My-Bot"}}
	is.Timeline.Nodes = append(is.Timeline.Nodes, assignment{Node: fmt.Sprintf("AE_%d_%d", n, len(is.Timeline.Nodes)), CreatedAt: f.now, Actor: &actor{who}, Assignee: &actor{"My-Bot"}})
	f.touched(n)
}

func (f *fake) wantPosts(want ...string) {
	f.t.Helper()
	if !slices.Equal(f.posts, want) {
		f.t.Errorf("posts = %q\nwant %q", f.posts, want)
	}
}

func resolveStart(t *testing.T, s start) *resolved {
	t.Helper()
	r, err := resolve(s.Start)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestMentions(t *testing.T) {
	for _, c := range []struct {
		body, rest string
		ok         bool
	}{
		{"@my-bot fix the empty list case", "fix the empty list case", true},
		{"Hey @My-Bot, please", ", please", true},
		{"first line\r\n(@my-bot)\r\n", ")", true},
		{"@my-bot", "", true},
		{"thanks @my-bot.", ".", true},
		{"``` not a fence ``` @my-bot go", "go", true},
		{"one ` only @my-bot go", "go", true},
		{"`a` and `b` @my-bot go", "go", true},
		{"```\n@my-bot no\n```\n@my-bot yes", "yes", true},
		{"@my-bot-2 fix this", "", false},
		{"mail me@my-bot now", "", false},
		{"https://example.com/@my-bot", "", false},
		{"@my-bot/team look", "", false},
		{"> @my-bot fix this\n\nno, don't", "", false},
		{"write `@my-bot fix` in a comment", "", false},
		{"write ``a ` @my-bot fix`` in a comment", "", false},
		{"```sh\n@my-bot fix\n```", "", false},
		{"~~~\n```\n@my-bot fix\n~~~", "", false},
		{"````\n```\n@my-bot fix\n````", "", false},
		{"```\n@my-bot never closed", "", false},
		{"<!-- @my-bot\nfix -->", "", false},
		{"", "", false},
	} {
		rest, ok := mention.In(c.body, "my-bot")
		if rest != c.rest || ok != c.ok {
			t.Errorf("mention.In(%q) = %q, %v; want %q, %v", c.body, rest, ok, c.rest, c.ok)
		}
	}
}

func TestSplitIsTheWordAlone(t *testing.T) {
	for rest, want := range map[string]bool{"split": true, ": Split.": true, "split the parser in two files": false, "": false, "splitting": false} {
		if mention.IsWord(rest, "split") != want {
			t.Errorf("mention.IsWord(%q, split) = %v", rest, !want)
		}
	}
}

func TestMentionStartsWorkOnTheIssue(t *testing.T) {
	f := newFake(t)
	f.issue(12)
	f.first(botConfig)

	f.says(12, 77, "hanse", "@my-bot fix the empty list case\n```\n# not a heading\n```")
	starts, notes, _ := f.round(botConfig)
	if len(starts) != 1 || len(notes) != 0 {
		t.Fatalf("starts = %+v, notes = %+v", starts, notes)
	}
	s := starts[0]
	if s.Start != "https://hagos.invalid/bot/c77" || s.Key != "hanse/app#12 c77" || s.Repo != "app" || !s.Ship || s.Labels["bot"] != "hanse/app#12" {
		t.Errorf("start = %+v", s)
	}
	f.wantPosts("EYES C_77")

	r := resolveStart(t, s)
	if r.Task != "hanse/app#12" || r.Title != "Crash on empty list" || r.Repo != "app" || r.Prompt != "" {
		t.Errorf("resolved = %+v", r)
	}
	if !strings.Contains(r.Context, `"text": "@my-bot fix the empty list case\n`+"```"+`\n# not a heading`) || strings.Contains(r.Context, "\n# not a heading") {
		t.Errorf("the comment must stay inside its JSON string:\n%s", r.Context)
	}

	// The same comment again, also after an edit or a new state of the thread.
	for range 3 {
		f.now = f.now.Add(time.Hour)
		f.touched(12)
		if starts, _, _ := f.round(botConfig); len(starts) != 0 {
			t.Fatalf("started again: %+v", starts)
		}
	}
}

func TestAssignmentStartsWork(t *testing.T) {
	f := newFake(t)
	f.issue(12)
	f.issue(13)
	f.assigns(13, "hanse") // before the bot watched
	f.now = f.now.Add(time.Minute)
	f.first(botConfig)

	f.now = f.now.Add(time.Minute)
	f.touched(13)
	f.assigns(12, "hanse")
	starts, _, _ := f.round(botConfig)
	if len(starts) != 1 || starts[0].Labels["bot"] != "hanse/app#12" {
		t.Fatalf("starts = %+v", starts)
	}
	f.wantPosts("EYES I_12")
	if r := resolveStart(t, starts[0]); r.Task != "hanse/app#12" || r.Context != "" {
		t.Errorf("resolved = %+v", r)
	}
}

func TestUnassignedAgainStartsNothing(t *testing.T) {
	f := newFake(t)
	f.issue(12)
	f.first(botConfig)

	f.assigns(12, "hanse")
	f.issues["hanse/app#12"].Assignees.Nodes = nil
	if starts, _, _ := f.round(botConfig); len(starts) != 0 {
		t.Errorf("starts = %+v", starts)
	}
}

func TestAssignedAndMentionedAtOnceIsOneStart(t *testing.T) {
	f := newFake(t).first(botConfig)

	is := f.issue(12)
	is.CreatedAt, is.Body = f.now, "@my-bot please"
	f.assigns(12, "hanse")
	f.says(12, 77, "hanse", "@my-bot and add a test")
	starts, _, _ := f.round(botConfig)
	if len(starts) != 1 || starts[0].Key != "hanse/app#12 i1012" {
		t.Fatalf("starts = %+v", starts)
	}
	f.wantPosts("EYES I_12", "EYES C_77", "EYES I_12")
	if r := resolveStart(t, starts[0]); !strings.Contains(r.Context, "please") || !strings.Contains(r.Context, "add a test") {
		t.Errorf("context = %s", r.Context)
	}
}

func TestWhoMayAsk(t *testing.T) {
	for _, c := range []struct {
		name, config, who string
		permErr           error
		want              int
	}{
		{"you", botConfig, "Hanse", nil, 1},
		{"a stranger", botConfig, "mallory", nil, 0},
		{"allow", `{"login": "@my-bot", "allow": ["@Alice"]}`, "alice", nil, 1},
		{"allow_write, can push", `{"login": "my-bot", "allow_write": true}`, "bob", nil, 1},
		{"allow_write, can only read", `{"login": "my-bot", "allow_write": true}`, "mallory", nil, 0},
		{"allow_write, GitHub will not tell", `{"login": "my-bot", "allow_write": true}`, "bob", errors.New("gh api: HTTP 403"), 0},
		{"can push, without allow_write", botConfig, "bob", nil, 0},
		{"an app", `{"login": "my-bot", "allow_write": true}`, "renovate[bot]", nil, 0},
		{"the bot itself", `{"login": "my-bot", "allow": ["my-bot"]}`, "my-bot", nil, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			f.pushers, f.permErr = []string{"bob"}, c.permErr
			f.issue(12)
			f.first(c.config)

			f.says(12, 77, c.who, "@my-bot fix this")
			starts, notes, _ := f.round(c.config)
			if len(starts) != c.want || len(notes) != 0 {
				t.Errorf("starts = %+v, notes = %+v", starts, notes)
			}
			if c.want == 0 {
				f.wantPosts() // a stranger does not learn that the bot reads this
			}
		})
	}
}

func TestCommentSomeoneElseEdited(t *testing.T) {
	for editor, want := range map[string]int{"hanse": 1, "alice": 1, "mallory": 0} {
		t.Run(editor, func(t *testing.T) {
			const cfg = `{"login": "my-bot", "allow": ["alice"]}`
			f := newFake(t)
			is := f.issue(12)
			f.first(cfg)

			f.says(12, 77, "hanse", "@my-bot fix this")
			is.Comments.Nodes[0].Editor = &actor{editor}
			if starts, _, _ := f.round(cfg); len(starts) != want {
				t.Errorf("starts = %+v, want %d", starts, want)
			}
		})
	}
}

func TestAnAgentsCommentIsNoRequest(t *testing.T) {
	f := newFake(t)
	f.issue(12)
	f.first(botConfig)

	f.says(12, 77, "hanse", "I told @my-bot to fix it\n\n"+ourapp.ReplyMark)
	if starts, _, _ := f.round(botConfig); len(starts) != 0 {
		t.Errorf("starts = %+v", starts)
	}
}

func TestSplit(t *testing.T) {
	f := newFake(t)
	f.issue(12)
	f.first(botConfig)

	f.says(12, 77, "hanse", "@my-bot split")
	starts, _, _ := f.round(botConfig)
	if len(starts) != 1 || starts[0].Ship || starts[0].Labels["bot-split"] != "hanse/app#12" {
		t.Fatalf("starts = %+v", starts)
	}
	if r := resolveStart(t, starts[0]); r.Task != "" || !strings.Contains(r.Prompt, "Split GitHub issue hanse/app#12") || r.Title != "split #12 Crash on empty list" ||
		!strings.Contains(r.Prompt, "`gh issue view 12 -R hanse/app && gh issue view 12 -R hanse/app --comments`") {
		t.Errorf("resolved = %+v", r)
	}
}

func TestRefusals(t *testing.T) {
	for _, c := range []struct {
		name, config, autonomy, body string
		closed                       bool
		want                         string // in the comment, or in the notification
		comment                      bool
	}{
		{"a split without autonomy", botConfig, "draft", "@my-bot split", false, "needs `pr`", true},
		{"closed", botConfig, "pr", "@my-bot fix", true, "issue is closed", true},
		{"closed, and may not comment", botConfig, "local", "@my-bot fix", true, "issue is closed", false},
		{"not one of repos, and may not comment", `{"login": "my-bot", "repos": ["other"]}`, "local", "@my-bot fix", false, "not set up", false},
		{"not one of repos", `{"login": "my-bot", "repos": ["other"]}`, "pr", "@my-bot fix", false, "not set up", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			f.autonomy = c.autonomy
			is := f.issue(12)
			f.first(c.config)

			if c.closed {
				is.State = "CLOSED"
			}
			f.says(12, 77, "hanse", c.body)
			starts, notes, _ := f.round(c.config)
			if len(starts) != 0 || len(f.posts) == 0 || f.posts[0] != "CONFUSED C_77" {
				t.Fatalf("starts = %+v, posts = %q", starts, f.posts)
			}
			if c.comment {
				if len(f.posts) != 2 || !strings.HasPrefix(f.posts[1], "comment I_12: ") || !strings.Contains(f.posts[1], c.want) || !strings.HasSuffix(f.posts[1], ourapp.ReplyMark) || len(notes) != 0 {
					t.Errorf("posts = %q, notes = %+v", f.posts, notes)
				}
			} else if len(f.posts) != 1 || len(notes) != 1 || !strings.Contains(notes[0].Body, c.want) {
				t.Errorf("posts = %q, notes = %+v", f.posts, notes)
			}

			// Once.
			f.now = f.now.Add(time.Minute)
			if _, notes, _ := f.round(c.config); len(f.posts) > 2 || len(notes) != 0 {
				t.Errorf("answered twice: %q, %+v", f.posts, notes)
			}
		})
	}
}

func TestRefusalThatGitHubDoesNotTakeIsANotification(t *testing.T) {
	f := newFake(t)
	f.issue(12).State = "CLOSED"
	f.first(botConfig)

	f.postErr = "FORBIDDEN"
	f.says(12, 77, "hanse", "@my-bot fix")
	if _, notes, _ := f.round(botConfig); len(notes) != 1 || !strings.Contains(notes[0].Body, "closed") {
		t.Errorf("notes = %+v", notes)
	}
}

func TestAgentThatWorksOnTheIssueGetsTheComment(t *testing.T) {
	const working = `[{"name":"gh-12-crash","machine":"vm-1","pane":"w1:p2","github":"hanse/app","is_worktree":true,"task":{"kind":"github","id":"#12"},"pr":{"state":"open"}}]`
	f := newFake(t)
	f.issue(12)
	f.list = working
	f.first(botConfig)

	f.promptErr = errors.New("hagos prompt: the agent in gh-12-crash is still working")
	f.says(12, 77, "hanse", "@my-bot also fix nil")
	starts, _, log := f.round(botConfig)
	if len(starts) != 0 || !strings.Contains(log, "still working") {
		t.Fatalf("starts = %+v, log = %s", starts, log)
	}
	f.wantPosts()

	// It logs why it waits once, and tries again though GitHub has no news.
	f.now = f.now.Add(time.Minute)
	if _, _, log := f.round(botConfig); strings.Contains(log, "still working") {
		t.Errorf("logged again: %s", log)
	}
	f.promptErr = nil
	f.now = f.now.Add(time.Minute)
	f.round(botConfig)
	if len(f.prompts) != 1 || !strings.HasPrefix(f.prompts[0], "gh-12-crash@vm-1: ") || !strings.Contains(f.prompts[0], "@my-bot also fix nil") {
		t.Fatalf("prompts = %q", f.prompts)
	}
	f.wantPosts("EYES C_77")

	f.now = f.now.Add(time.Minute)
	f.round(botConfig)
	if len(f.prompts) != 1 {
		t.Errorf("sent twice: %q", f.prompts)
	}

	// After the merge, a new comment is new work.
	f.list = strings.Replace(working, `"open"`, `"merged"`, 1)
	f.says(12, 78, "hanse", "@my-bot it still crashes")
	if starts, _, _ := f.round(botConfig); len(starts) != 1 {
		t.Errorf("starts = %+v", starts)
	}
}

func TestLongFollowUpIsCut(t *testing.T) {
	long := ask{Issue: "hanse/app#12", Author: "hanse", URL: "https://github.com/hanse/app/issues/12", Text: strings.Repeat("æ", 65000)}
	got := followUp(slices.Repeat([]ask{long}, 20))
	if n := strings.Count(got, "æ"); n != promptTextMax {
		t.Errorf("%d characters of comments in the prompt, want %d", n, promptTextMax)
	}
	if strings.Count(got, `"cut": true`) != 20 {
		t.Error("it does not say that the comments are cut")
	}
}

func TestWaitsForADayAtMost(t *testing.T) {
	f := newFake(t)
	f.issue(12)
	f.queue = `[{"id":4,"task":"#12","primary":"/r/app"}]`
	f.first(botConfig)

	f.says(12, 77, "hanse", "@my-bot also fix nil")
	if starts, _, log := f.round(botConfig); len(starts) != 0 || !strings.Contains(log, "in the queue") {
		t.Fatalf("starts = %+v, log = %s", starts, log)
	}
	f.now = f.now.Add(25 * time.Hour)
	f.round(botConfig)
	if len(f.posts) != 2 || f.posts[0] != "CONFUSED C_77" || !strings.Contains(f.posts[1], "in a day") {
		t.Errorf("posts = %q", f.posts)
	}
}

func TestSecondAskWhileTheFirstStarts(t *testing.T) {
	f := newFake(t)
	f.issue(12)
	f.first(botConfig)

	f.says(12, 77, "hanse", "@my-bot fix")
	if starts, _, _ := f.round(botConfig); len(starts) != 1 {
		t.Fatalf("starts = %+v", starts)
	}
	f.now = f.now.Add(time.Minute)
	f.says(12, 78, "hanse", "@my-bot and add a test")
	if starts, _, log := f.round(botConfig); len(starts) != 0 || !strings.Contains(log, "is starting") {
		t.Fatalf("starts = %+v, log = %s", starts, log)
	}

	// In the queue it has the bot's link, and the issue in its label. When
	// it could not start there, the ask is new work.
	f.now = f.now.Add(starting)
	f.queue = `[{"id":4,"task":"https://hagos.invalid/bot/c77","args":["--label","plugin=bot","--label","bot=hanse/app#12"]}]`
	if starts, _, _ := f.round(botConfig); len(starts) != 0 {
		t.Fatalf("starts = %+v", starts)
	}
	f.queue = strings.Replace(f.queue, `"id":4`, `"id":4,"failed":"no such repo"`, 1)
	if starts, _, _ := f.round(botConfig); len(starts) != 1 {
		t.Errorf("starts = %+v", starts)
	}
}

// The agent is told of no comment while it works. When its PR merges first,
// the issue is closed by the time the comment gets its turn.
func TestAskThatWaitedUntilTheIssueClosed(t *testing.T) {
	const working = `[{"name":"gh-12-crash","github":"hanse/app","is_worktree":true,"task":{"kind":"github","id":"#12"},"pr":{"state":"open"}}]`
	f := newFake(t)
	is := f.issue(12)
	f.list = working
	f.first(botConfig)

	f.promptErr = errors.New("hagos prompt: the agent in gh-12-crash is still working")
	f.says(12, 77, "hanse", "@my-bot also fix nil")
	f.round(botConfig)

	// The PR merged. GitHub does not answer about the issue: it waits.
	f.now = f.now.Add(10 * time.Minute)
	f.list, is.State = strings.Replace(working, `"open"`, `"merged"`, 1), "CLOSED"
	f.down["hanse/app#12"] = "INTERNAL"
	if starts, _, log := f.round(botConfig); len(starts) != 0 || !strings.Contains(log, "waits: is it still open") {
		t.Fatalf("starts = %+v, log = %s", starts, log)
	}
	f.wantPosts()

	delete(f.down, "hanse/app#12")
	f.now = f.now.Add(time.Minute)
	starts, _, _ := f.round(botConfig)
	if len(starts) != 0 || len(f.posts) != 2 || f.posts[0] != "CONFUSED C_77" || !strings.Contains(f.posts[1], "issue is closed") {
		t.Errorf("starts = %+v, posts = %q", starts, f.posts)
	}
}

// Hagos did not answer in the round that found the ask, so nothing says why
// it waits.
func TestAskFromAFailedRoundOnAnIssueThatClosed(t *testing.T) {
	f := newFake(t)
	is := f.issue(12)
	f.first(botConfig)

	f.list = "not JSON"
	f.says(12, 77, "hanse", "@my-bot fix")
	if starts, _, _, err := f.roundErr(botConfig); err == nil || len(starts) != 0 {
		t.Fatalf("starts = %+v, err = %v", starts, err)
	}

	f.now = f.now.Add(time.Minute)
	f.list, is.State = "[]", "CLOSED"
	starts, _, _ := f.round(botConfig)
	if len(starts) != 0 || len(f.posts) != 2 || f.posts[0] != "CONFUSED C_77" || !strings.Contains(f.posts[1], "issue is closed") {
		t.Errorf("starts = %+v, posts = %q", starts, f.posts)
	}
}

func TestAskThatWaitedStartsOnAnOpenIssue(t *testing.T) {
	f := newFake(t)
	f.issue(12)
	f.queue = `[{"id":4,"task":"#12","primary":"/r/app"}]`
	f.first(botConfig)

	f.says(12, 77, "hanse", "@my-bot also fix nil")
	f.round(botConfig)

	f.now = f.now.Add(10 * time.Minute)
	f.queue = "[]"
	if starts, _, _ := f.round(botConfig); len(starts) != 1 {
		t.Errorf("starts = %+v", starts)
	}
}

func TestMaxPerHour(t *testing.T) {
	const cfg = `{"login": "my-bot", "max_per_hour": 2}`
	f := newFake(t)
	for n := range 4 {
		f.issue(n + 1)
	}
	f.first(cfg)

	for n := range 4 {
		f.says(n+1, 71+n, "hanse", "@my-bot fix")
	}
	starts, notes, _ := f.round(cfg)
	if len(starts) != 2 || len(notes) != 1 || !strings.Contains(notes[0].Body, "max_per_hour") {
		t.Fatalf("starts = %+v, notes = %+v", starts, notes)
	}
	f.now = f.now.Add(time.Minute)
	if starts, notes, _ := f.round(cfg); len(starts)+len(notes) != 0 {
		t.Fatalf("starts = %+v, notes = %+v", starts, notes)
	}
	f.now = f.now.Add(time.Hour)
	if starts, _, _ := f.round(cfg); len(starts) != 2 {
		t.Errorf("starts = %+v", starts)
	}
}

func TestQuietRoundIsOne304(t *testing.T) {
	f := newFake(t)
	f.issue(12)
	f.first(botConfig)
	f.says(12, 77, "hanse", "@my-bot fix")
	f.round(botConfig)

	// The ETag counts once the notification is old and the cursor stands still.
	f.now = f.now.Add(time.Hour)
	for range 3 {
		f.round(botConfig)
	}
	reads, same := f.reads, f.unchangd
	f.round(botConfig)
	if f.reads != reads || f.unchangd != same+1 {
		t.Errorf("a quiet round read %d issues, and got %d answers 304", f.reads-reads, f.unchangd-same)
	}
}

func TestCommentThatShowsUpAfterItsNotification(t *testing.T) {
	f := newFake(t)
	is := f.issue(12)
	f.first(botConfig)

	f.says(12, 77, "hanse", "@my-bot fix")
	late := is.Comments.Nodes
	is.Comments.Nodes = nil
	f.round(botConfig)
	is.Comments.Nodes = late
	f.now = f.now.Add(time.Minute)
	if starts, _, _ := f.round(botConfig); len(starts) != 1 {
		t.Errorf("starts = %+v", starts)
	}
}

func TestReadThatFailsIsTriedAgain(t *testing.T) {
	f := newFake(t)
	f.issue(12)
	f.issue(13)
	f.first(botConfig)

	f.down["hanse/app#12"] = "RATE_LIMITED"
	f.says(12, 77, "hanse", "@my-bot fix")
	f.says(13, 78, "hanse", "@my-bot fix")
	starts, _, _, err := f.roundErr(botConfig)
	if err == nil || len(starts) != 1 || starts[0].Labels["bot"] != "hanse/app#13" {
		t.Fatalf("starts = %+v, err = %v", starts, err)
	}

	delete(f.down, "hanse/app#12")
	f.now = f.now.Add(time.Hour)
	if starts, _, _ := f.round(botConfig); len(starts) != 1 || starts[0].Labels["bot"] != "hanse/app#12" {
		t.Errorf("starts = %+v", starts)
	}
}

func TestIssueThatIsGoneIsLeftAlone(t *testing.T) {
	f := newFake(t)
	f.issue(12)
	f.first(botConfig)

	f.down["hanse/app#12"] = "NOT_FOUND"
	f.touched(12)
	if _, _, log := f.round(botConfig); !strings.Contains(log, "hanse/app#12: left alone") {
		t.Errorf("log = %s", log)
	}
	f.now = f.now.Add(time.Hour)
	f.round(botConfig)
	reads := f.reads
	f.round(botConfig)
	if f.reads != reads {
		t.Error("read it again")
	}
}

func TestGhLoggedInAsTheBotStartsNothing(t *testing.T) {
	f := newFake(t)
	f.issue(12)
	f.first(botConfig)

	f.you = "my-bot"
	f.says(12, 77, "hanse", "@my-bot fix")
	starts, _, _, err := f.roundErr(botConfig)
	if len(starts) != 0 || err == nil || !strings.Contains(err.Error(), "gh auth switch") {
		t.Fatalf("starts = %+v, err = %v", starts, err)
	}
	f.you = "hanse"
	if starts, _, _ := f.round(botConfig); len(starts) != 1 {
		t.Errorf("starts = %+v", starts)
	}
}

func TestCheckChangesNothing(t *testing.T) {
	f := newFake(t)
	f.issue(12)
	f.issue(13)
	f.says(12, 77, "hanse", "@my-bot fix")
	f.says(13, 78, "mallory", "@my-bot fix")
	t.Setenv("HAGOS_PLUGIN_CONFIG", botConfig)

	var out bytes.Buffer
	if err := run(t.Context(), f.world(), []string{"check"}, nil, &out, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"has not run yet", "hanse/app#12: @hanse mentioned the bot; would start an agent in app", "hanse/app#13: @mallory mentioned the bot, but may not"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	f.wantPosts()
	if files, _ := os.ReadDir(stateDir()); len(files) != 0 {
		t.Errorf("it wrote %v", files)
	}
}

// answered starts work from a comment, and sends the event for it.
func answered(t *testing.T, f *fake, body, ev string) error {
	t.Helper()
	f.issue(12)
	f.first(botConfig)
	f.says(12, 77, "hanse", body)
	if starts, _, _ := f.round(botConfig); len(starts) != 1 {
		t.Fatalf("starts = %+v", starts)
	}
	f.posts = nil
	return f.event(ev)
}

func (f *fake) event(ev string) error {
	var log bytes.Buffer
	return run(f.t.Context(), f.world(), []string{"event"}, strings.NewReader(ev), &log, &log)
}

const (
	ourTask  = `"task":{"kind":"github","id":"#12","plugin":"bot","link":"https://hagos.invalid/bot/c77"}`
	ourSplit = `"task":{"kind":"plugin","id":"https://hagos.invalid/bot/c77","plugin":"bot"}`
)

func TestEventAnswersOnce(t *testing.T) {
	for _, c := range []struct{ name, body, ev, want string }{
		{"pr", "@my-bot fix", `{"type":"pr",` + ourTask + `}`, "ROCKET C_77"},
		{"a turn is no news", "@my-bot fix", `{"type":"done",` + ourTask + `}`, ""},
		{"a split is done", "@my-bot split", `{"type":"done",` + ourSplit + `}`, "ROCKET C_77"},
		{"someone else's work", "@my-bot fix", `{"type":"pr","task":{"id":"#12"}}`, ""},
		{"a request it does not know", "@my-bot fix", `{"type":"pr","task":{"link":"https://hagos.invalid/bot/c99"}}`, ""},
		{"a path is no request", "@my-bot fix", `{"type":"pr","task":{"link":"https://hagos.invalid/bot/../state"}}`, ""},
		{"no task", "@my-bot fix", `{"type":"pr"}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			if err := answered(t, f, c.body, c.ev); err != nil {
				t.Fatal(err)
			}
			if err := f.event(c.ev); err != nil {
				t.Fatal(err)
			}
			if c.want == "" {
				f.wantPosts()
			} else {
				f.wantPosts(c.want)
			}
		})
	}
}

func TestFailedStart(t *testing.T) {
	const ev = `{"type":"failed","start":"https://hagos.invalid/bot/c77","error":"/Users/hanse/secret: no such file"}`
	f := newFake(t)
	if err := answered(t, f, "@my-bot fix", ev); err != nil {
		t.Fatal(err)
	}
	if len(f.posts) != 2 || f.posts[0] != "CONFUSED C_77" || !strings.Contains(f.posts[1], "could not start") || strings.Contains(f.posts[1], "secret") {
		t.Errorf("posts = %q", f.posts)
	}

	// Under local, the bot reacts but does not write.
	f = newFake(t)
	f.autonomy = "local"
	if err := answered(t, f, "@my-bot fix", ev); err != nil {
		t.Fatal(err)
	}
	f.wantPosts("CONFUSED C_77")
}

func TestAskAgainRightAfterAFailedStart(t *testing.T) {
	f := newFake(t)
	if err := answered(t, f, "@my-bot fix", `{"type":"failed","start":"https://hagos.invalid/bot/c77"}`); err != nil {
		t.Fatal(err)
	}

	f.now = f.now.Add(time.Minute)
	f.says(12, 78, "hanse", "@my-bot try again")
	if starts, _, log := f.round(botConfig); len(starts) != 1 {
		t.Errorf("starts = %+v\n%s", starts, log)
	}
}

func TestEventTriesAgainOnlyWhenItHelps(t *testing.T) {
	const ev = `{"type":"pr",` + ourTask + `}`
	f := newFake(t)
	f.postErr = "RATE_LIMITED"
	if err := answered(t, f, "@my-bot fix", ev); err == nil {
		t.Error("a rate limit must come back, so Hagos sends the event again")
	}
	f.postErr = "NOT_FOUND"
	if err := f.event(ev); err != nil {
		t.Errorf("a comment that is gone holds back the next events: %v", err)
	}
}

func TestDoctor(t *testing.T) {
	for _, c := range []struct {
		name, config string
		change       func(*fake)
		want         []string
		ok           bool
	}{
		{"fine", botConfig, func(f *fake) {
			f.issue(12)
			f.touched(12)
		}, []string{"takes requests from hanse", "reads the notifications", "assigned and mentioned in hanse/app", "cannot see 1 other"}, true},
		{"mentions only", botConfig, func(f *fake) { f.noAssign = f.visible }, []string{"can be mentioned, not assigned"}, true},
		{"nobody asked yet", botConfig, func(*fake) {}, []string{"has none yet"}, true},
		{"notifications off", botConfig, func(f *fake) { f.involved = "https://github.com/hanse/app/issues/12" }, []string{"no notifications, not for https://github.com/hanse/app/issues/12"}, false},
		{"search fails", botConfig, func(f *fake) { f.searchErr = "RATE_LIMITED" }, []string{"does not say if it should"}, false},
		{"no login set", `{}`, func(*fake) {}, []string{"set login"}, false},
		{"not logged in", botConfig, func(f *fake) { f.noToken = true }, []string{"gh has no login for my-bot"}, false},
		{"another's token", botConfig, func(f *fake) { f.whose = "hanse" }, []string{"belongs to hanse"}, false},
		{"scopes", botConfig, func(f *fake) { f.scopes = "gist, public_repo" }, []string{"lacks the scope repo"}, false},
		{"gh is the bot", botConfig, func(f *fake) { f.you = "My-Bot" }, []string{"as the bot"}, false},
		{"a repo it cannot see", `{"login": "my-bot", "repos": ["other"]}`, func(*fake) {}, []string{"cannot see hanse/other"}, false},
		{"a repo Hagos does not know", `{"login": "my-bot", "repos": ["app", "nope"]}`, func(*fake) {}, []string{`knows no repo "nope"`}, false},
		{"sees nothing", botConfig, func(f *fake) { f.visible = nil }, []string{"none of your repos"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			c.change(f)
			t.Setenv("HAGOS_PLUGIN_CONFIG", c.config)
			cfg, err := loadConfig()
			if err != nil {
				t.Fatal(err)
			}

			var text strings.Builder
			ok := true
			for _, l := range doctor(t.Context(), f.world(), cfg) {
				fmt.Fprintln(&text, l.Text)
				ok = ok && l.OK
				if !l.OK && l.Fix == "" {
					t.Errorf("no fix for %q", l.Text)
				}
			}
			for _, want := range c.want {
				if !strings.Contains(text.String(), want) {
					t.Errorf("no %q in:\n%s", want, text.String())
				}
			}
			if ok != c.ok {
				t.Errorf("ok = %v:\n%s", ok, text.String())
			}
		})
	}
}

func TestSetup(t *testing.T) {
	f := newFake(t)
	var out bytes.Buffer
	if err := run(t.Context(), f.world(), []string{"setup", "@my-bot"}, nil, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `login = "my-bot"`) {
		t.Errorf("out = %s", out.String())
	}

	f.noToken = true
	out.Reset()
	if err := run(t.Context(), f.world(), []string{"setup", "my-bot"}, nil, &out, &out); err == nil || !strings.Contains(out.String(), "gh auth login") {
		t.Errorf("err = %v, out = %s", err, out.String())
	}
	if err := run(t.Context(), f.world(), []string{"setup", "my bot; rm"}, nil, &out, &out); err == nil {
		t.Error("took a login that is none")
	}
}

func TestTokenStaysOnGitHub(t *testing.T) {
	c := &client{api: "https://api.github.com"}
	if got := c.nextPage(`<https://evil.example/notifications?page=2>; rel="next"`); got != "" {
		t.Errorf("next page = %q", got)
	}
	if got := c.nextPage(`<https://api.github.com/notifications?page=2>; rel="next", <https://api.github.com/notifications?page=9>; rel="last"`); got != "https://api.github.com/notifications?page=2" {
		t.Errorf("next page = %q", got)
	}
}

func TestDescribeNeedsNoConfig(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_CONFIG", "")
	var out bytes.Buffer
	if err := run(t.Context(), nil, []string{"describe"}, nil, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"^https://hagos\\.invalid/bot/"`) {
		t.Errorf("describe = %s", out.String())
	}
}
