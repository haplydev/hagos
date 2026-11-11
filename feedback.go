package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PR feedback: what other people write on a pull request goes to the agent
// that wrote the code.
//
//  1. agentctl feedback (or the watch service, for repos with pr_feedback)
//     fetches the PR's unresolved review threads, reviews and comments that
//     the agent has not had yet: yours too, but not the replies agentctl
//     posted for the agent (bots only when in pr_feedback_bots, or all bots
//     when that list is empty).
//  2. They go into .agentctl/pr-feedback.md, and the agent is asked to act
//     on them: fix, commit, and write one reply per item into
//     .agentctl/pr-replies.json. It posts nothing on GitHub itself; it
//     runs agentctl ship when it is done.
//  3. agentctl ship pushes, then posts those replies, so reviewers only read
//     "fixed" once the fix is on GitHub.

const (
	feedbackFile      = ".agentctl/pr-feedback.md"
	feedbackStateFile = ".agentctl/pr-feedback.json"
	repliesFile       = ".agentctl/pr-replies.json"
	feedbackTick      = 5           // watch loops (of watchInterval) between looks at the agents: 10 seconds
	feedbackEvery     = time.Minute // between fetches of one worktree's PR from GitHub

	// replyMark ends every reply agentctl posts. The agent's replies are
	// posted as you, so this is what tells them from your own comments.
	replyMark = "<!-- agentctl:reply -->"
)

var defaultFeedbackPrompt = `People left comments on your pull request {pr_url}. They are in ` + feedbackFile + `. For each one: fix it when it is right; when you disagree, or it needs me to decide, say so instead of changing code. A comment that asks for nothing (thanks, a note) needs no change and no reply. Run the relevant tests and commit the fixes. Then write one short reply per item into ` + repliesFile + `, as a JSON list of {"reply_to": <the number after "reply to" in the item's heading>, "body": "<what you changed, or why not>"}. Do not commit .agentctl files, and do not post on GitHub yourself. Then run agentctl ship: it pushes and posts your replies.`

// feedbackItem is one thing to act on: a review thread, a review's summary
// or a PR comment.
type feedbackItem struct {
	Kind   string   // thread, review, comment
	ID     int64    // what a reply goes to: a thread's first comment, or the review or comment
	IDs    []int64  // the comments in it that count, to remember as sent
	Author string   // who to answer
	Where  string   // file:line for a thread
	State  string   // a review's state (changes requested, ...)
	Lines  []string // "@who: text", oldest first
	URL    string
}

// feedbackState remembers, per worktree, what the agent already got and what
// a reply goes to.
type feedbackState struct {
	Sent     []int64           `json:"sent"`
	Notified []int64           `json:"notified,omitempty"` // told you about, with no agent to send them to
	Items    map[string]sentTo `json:"items,omitempty"`    // by reply_to
}

type sentTo struct {
	Kind   string `json:"kind"`
	Author string `json:"author"`
}

func loadFeedback(worktree string) feedbackState {
	var st feedbackState
	if data, err := os.ReadFile(filepath.Join(worktree, feedbackStateFile)); err == nil {
		_ = json.Unmarshal(data, &st)
	}
	if st.Items == nil {
		st.Items = map[string]sentTo{}
	}
	return st
}

func saveFeedback(worktree string, st feedbackState) {
	data, _ := json.MarshalIndent(st, "", "  ")
	_ = writeIn(worktree, feedbackStateFile, append(data, '\n'), 0o644)
}

var prURLPath = regexp.MustCompile(`github\.com/([^/]+)/([^/]+)/pull/([0-9]+)`)

const feedbackQuery = `query($owner: String!, $repo: String!, $n: Int!) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $n) {
      author { login }
      reviewThreads(first: 100) { nodes { isResolved path line originalLine
        comments(first: 50) { nodes { databaseId author { login __typename } body url } } } }
      reviews(first: 100) { nodes { databaseId author { login __typename } state body url } }
      comments(first: 100) { nodes { databaseId author { login __typename } body url } }
    }
  }
}`

type ghAuthor struct {
	Login    string `json:"login"`
	Typename string `json:"__typename"`
}

type ghNote struct {
	ID     int64     `json:"databaseId"`
	Author *ghAuthor `json:"author"`
	Body   string    `json:"body"`
	URL    string    `json:"url"`
	State  string    `json:"state"`
}

type ghPullFeedback struct {
	Author        ghAuthor `json:"author"`
	ReviewThreads struct {
		Nodes []struct {
			IsResolved   bool   `json:"isResolved"`
			Path         string `json:"path"`
			Line         int    `json:"line"`
			OriginalLine int    `json:"originalLine"`
			Comments     struct {
				Nodes []ghNote `json:"nodes"`
			} `json:"comments"`
		} `json:"nodes"`
	} `json:"reviewThreads"`
	Reviews struct {
		Nodes []ghNote `json:"nodes"`
	} `json:"reviews"`
	Comments struct {
		Nodes []ghNote `json:"nodes"`
	} `json:"comments"`
}

func fetchPullFeedback(dir, prURL string) (*ghPullFeedback, error) {
	m := prURLPath.FindStringSubmatch(prURL)
	if m == nil {
		return nil, fmt.Errorf("not a GitHub pull request: %s", prURL)
	}
	cmd := exec.Command("gh", "api", "graphql", "-f", "query="+feedbackQuery, "-f", "owner="+m[1], "-f", "repo="+m[2], "-F", "n="+m[3])
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			return nil, fmt.Errorf("gh api graphql: %s", strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, err
	}
	var resp struct {
		Data struct {
			Repository struct {
				PullRequest *ghPullFeedback `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &resp); err != nil || resp.Data.Repository.PullRequest == nil {
		return nil, fmt.Errorf("unexpected answer from GitHub for %s", prURL)
	}
	return resp.Data.Repository.PullRequest, nil
}

// feedbackItems picks what needs the agent: unresolved threads with a
// comment that counts, and reviews and comments that say something. Your
// own count too; the replies agentctl posted (replyMark) do not. With bots
// set, only those bots count; with none, all do. sent leaves out what the
// agent already had (nil: all).
func feedbackItems(pr *ghPullFeedback, sent []int64, bots []string) []feedbackItem {
	counts := func(n ghNote) bool {
		a := n.Author
		if a == nil || strings.Contains(n.Body, replyMark) {
			return false
		}
		login := strings.TrimSuffix(a.Login, "[bot]")
		if a.Typename != "Bot" && login == a.Login {
			return true
		}
		return len(bots) == 0 || slices.ContainsFunc(bots, func(b string) bool { return strings.EqualFold(strings.TrimSuffix(b, "[bot]"), login) })
	}
	login := func(a *ghAuthor) string {
		if a == nil {
			return "ghost"
		}
		return a.Login
	}
	isNew := func(id int64) bool { return !slices.Contains(sent, id) }
	var items []feedbackItem
	for _, th := range pr.ReviewThreads.Nodes {
		if th.IsResolved || len(th.Comments.Nodes) == 0 {
			continue
		}
		first := th.Comments.Nodes[0]
		it := feedbackItem{Kind: "thread", ID: first.ID, Author: login(first.Author), URL: first.URL, Where: th.Path}
		if line := firstPositive(th.Line, th.OriginalLine); line > 0 {
			it.Where += ":" + strconv.Itoa(line)
		}
		fresh := false
		for _, c := range th.Comments.Nodes {
			it.Lines = append(it.Lines, "@"+login(c.Author)+": "+strings.TrimSpace(strings.ReplaceAll(c.Body, replyMark, "")))
			if counts(c) {
				it.IDs = append(it.IDs, c.ID)
				fresh = fresh || isNew(c.ID)
			}
		}
		if fresh {
			items = append(items, it)
		}
	}
	for _, kind := range []string{"review", "comment"} {
		nodes := pr.Reviews.Nodes
		if kind == "comment" {
			nodes = pr.Comments.Nodes
		}
		for _, n := range nodes {
			if !counts(n) || strings.TrimSpace(n.Body) == "" || n.State == "PENDING" || !isNew(n.ID) {
				continue
			}
			items = append(items, feedbackItem{Kind: kind, ID: n.ID, IDs: []int64{n.ID}, Author: login(n.Author),
				State: strings.ToLower(strings.ReplaceAll(n.State, "_", " ")), Lines: []string{strings.TrimSpace(n.Body)}, URL: n.URL})
		}
	}
	return items
}

// postedBefore finds the replies agentctl posted before it marked them
// (replyMark): your notes on the PR that are a reply this worktree posted.
// A thread reply was posted as the body alone, the others as "@who body"
// paragraphs of one comment; a note that only has the same words in it is
// yours. Without this every open PR's agent would get its old replies once.
func postedBefore(worktree string, pr *ghPullFeedback) []int64 {
	files, _ := filepath.Glob(filepath.Join(worktree, ".agentctl", "pr-replies-posted-*.json"))
	var bodies []*regexp.Regexp
	for _, f := range files {
		var replies []prReply
		if data, err := readIn(worktree, filepath.Join(".agentctl", filepath.Base(f))); err == nil && json.Unmarshal(data, &replies) == nil {
			for _, r := range replies {
				if b := strings.TrimSpace(r.Body); b != "" {
					bodies = append(bodies, regexp.MustCompile(`(^|\n\n)(@\S+ )?`+regexp.QuoteMeta(b)+`($|\n\n)`))
				}
			}
		}
	}
	if len(bodies) == 0 {
		return nil
	}
	var ids []int64
	mine := func(n ghNote) {
		if n.Author != nil && n.Author.Login == pr.Author.Login &&
			slices.ContainsFunc(bodies, func(b *regexp.Regexp) bool { return b.MatchString(strings.TrimSpace(n.Body)) }) {
			ids = append(ids, n.ID)
		}
	}
	for _, th := range pr.ReviewThreads.Nodes {
		for _, c := range th.Comments.Nodes {
			mine(c)
		}
	}
	for _, c := range pr.Comments.Nodes {
		mine(c)
	}
	return ids
}

func firstPositive(ns ...int) int {
	for _, n := range ns {
		if n > 0 {
			return n
		}
	}
	return 0
}

// renderFeedback is the file the agent reads.
func renderFeedback(prURL string, items []feedbackItem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Comments on %s\n\nWrite your replies into %s (see the prompt). Each heading says what to reply to.\n", prURL, repliesFile)
	for i, it := range items {
		switch it.Kind {
		case "thread":
			fmt.Fprintf(&b, "\n## %d. %s (reply to %d)\n\n", i+1, it.Where, it.ID)
		case "review":
			fmt.Fprintf(&b, "\n## %d. Review by @%s, %s (reply to %d)\n\n", i+1, it.Author, it.State, it.ID)
		default:
			fmt.Fprintf(&b, "\n## %d. Comment by @%s (reply to %d)\n\n", i+1, it.Author, it.ID)
		}
		for _, l := range it.Lines {
			fmt.Fprintf(&b, "%s\n\n", l)
		}
		fmt.Fprintf(&b, "%s\n", it.URL)
	}
	return b.String()
}

// isCaller says whether this command was run by the agent itself, in its pane.
func (a *app) isCaller(ag *Agent) bool {
	if ag == nil || a.h == nil {
		return false
	}
	pane := a.h.PaneHere()
	return pane != "" && ag.PaneID == pane
}

// handOver writes the items for the agent and asks it to act on them.
func (a *app) handOver(t *target, author *Agent, prURL string, items []feedbackItem) error {
	if err := writeIn(t.path, feedbackFile, []byte(renderFeedback(prURL, items)), 0o644); err != nil {
		return err
	}
	_ = t.repo.ExcludePath(t.path, ".agentctl/")
	prompt := expand(firstNonEmpty(t.cfg.Prompts["feedback"], defaultFeedbackPrompt), map[string]string{"pr_url": prURL})
	if a.isCaller(author) {
		// The agent looked by itself: answer it here, not by typing into its own pane.
		fmt.Printf("%s\n\n%s", prompt, renderFeedback(prURL, items))
	} else if err := a.h.AgentPrompt(author.PaneID, prompt); err != nil {
		return err
	}
	st := loadFeedback(t.path)
	for _, it := range items {
		st.Sent = append(st.Sent, it.IDs...)
		st.Items[strconv.FormatInt(it.ID, 10)] = sentTo{Kind: it.Kind, Author: it.Author}
	}
	saveFeedback(t.path, st)
	return nil
}

// feedback is `agentctl feedback [name] [--all] [--show]`.
func (a *app) feedback(args []string) error {
	var t *target
	var err error
	switch {
	case len(args) == 1:
		t, err = a.resolve(args[0])
	case len(args) == 0 && a.r != nil && a.r.Checkout != a.r.Primary:
		t, err = a.resolve(a.r.Checkout)
	default:
		name, perr := a.pickWorktree("feedback")
		if perr != nil {
			return perr
		}
		t, err = a.resolve(name)
	}
	if err != nil {
		return err
	}
	name := filepath.Base(t.path)
	if _, err := exec.LookPath("gh"); err != nil {
		return errors.New("feedback needs the GitHub CLI (gh)")
	}
	pr := findPR(t.path, t.branch)
	if pr == nil || pr.State != "OPEN" {
		return fmt.Errorf("%s has no open pull request", name)
	}
	pull, err := fetchPullFeedback(t.path, pr.URL)
	if err != nil {
		return err
	}
	sent := loadFeedback(t.path).Sent
	if a.o.all {
		sent = nil
	}
	items := feedbackItems(pull, slices.Concat(sent, postedBefore(t.path, pull)), t.cfg.PRFeedbackBots)
	if len(items) == 0 {
		fmt.Printf("No new comments on %s (--all sends every unresolved one again).\n", pr.URL)
		return nil
	}
	if a.o.show || a.o.dryRun {
		fmt.Print(renderFeedback(pr.URL, items))
		return nil
	}
	author := a.authorAgent(t, "")
	switch {
	case author == nil:
		fmt.Print(renderFeedback(pr.URL, items))
		return fmt.Errorf("no agent runs in %s to send them to; start one with: agentctl %s", name, t.branch)
	case author.AgentStatus == "blocked" && !a.isCaller(author):
		return fmt.Errorf("the agent in %s is waiting for input; answer it first, then run agentctl feedback %s", name, name)
	}
	if err := a.handOver(t, author, pr.URL, items); err != nil {
		return err
	}
	if a.isCaller(author) {
		return nil
	}
	fmt.Printf("Sent %s from %s to %s. It fixes, commits and runs agentctl ship, which pushes and posts its replies.\n",
		plural(len(items), "comment"), pr.URL, firstNonEmpty(author.Name, author.PaneID))
	return nil
}

// --- in the watch service ---

var feedbackRunning sync.Mutex

// prCheck is what GitHub last said about a worktree's PR.
type prCheck struct {
	at   time.Time
	url  string
	pull *ghPullFeedback // nil: no open PR
}

// feedbackChecks is by worktree path. Only prFeedback's goroutine uses it,
// under feedbackRunning.
var feedbackChecks = map[string]*prCheck{}

// prFeedback checks the open PRs of worktrees whose repo has pr_feedback,
// and hands new comments to the author once it is idle. The watch loop
// calls it every few seconds, so an agent gets them right after it goes
// idle; GitHub is only asked once per feedbackEvery for each worktree. It
// runs beside the watch loop: gh calls take a while.
func (a *app) prFeedback(wss []Workspace, agents []Agent, reviewTabs map[string]bool, since map[string]time.Time) {
	if !feedbackRunning.TryLock() {
		return // the last check is still going
	}
	go func() {
		defer feedbackRunning.Unlock()
		if _, err := exec.LookPath("gh"); err != nil {
			return
		}
		live := map[string]bool{}
		defer maps.DeleteFunc(feedbackChecks, func(path string, _ *prCheck) bool { return !live[path] }) // worktrees that are gone
		for _, w := range wss {
			if w.Worktree == nil || !w.Worktree.IsLinked {
				continue
			}
			t, err := targetFor(w)
			if err != nil || !t.cfg.PRFeedback || t.branch == "" {
				continue
			}
			live[t.path] = true
			var author *Agent
			busy := false
			for i, ag := range agents {
				if ag.WorkspaceID != w.WorkspaceID {
					continue
				}
				if reviewTabs[ag.TabID] {
					busy = busy || ag.AgentStatus == "working" || ag.AgentStatus == "blocked"
				} else if author == nil {
					author = &agents[i]
				}
			}
			if busy || loadAuto(t.path).SendWaiting {
				continue // a review round goes first
			}
			if _, err := os.Stat(filepath.Join(t.path, destroyRequestFile)); err == nil {
				continue
			}
			c := feedbackChecks[t.path]
			if c == nil || time.Since(c.at) >= feedbackEvery {
				c = &prCheck{at: time.Now()}
				feedbackChecks[t.path] = c
				if found := findPR(t.path, t.branch); found != nil && found.State == "OPEN" {
					pull, err := fetchPullFeedback(t.path, found.URL)
					if err != nil {
						fmt.Printf("%s  %s: PR comments: %v\n", time.Now().Format("15:04:05"), filepath.Base(t.path), err)
						continue
					}
					c.url, c.pull = found.URL, pull
				}
			}
			if c.pull == nil {
				continue
			}
			// What the agent got since the fetch (it may have looked itself) is in Sent.
			st := loadFeedback(t.path)
			items := feedbackItems(c.pull, slices.Concat(st.Sent, postedBefore(t.path, c.pull)), t.cfg.PRFeedbackBots)
			if len(items) == 0 {
				continue
			}
			label := firstNonEmpty(w.Label, filepath.Base(t.path))
			name := filepath.Base(t.path)
			settled := author != nil && (author.AgentStatus == "idle" || author.AgentStatus == "done") &&
				time.Since(since[author.PaneID+"|"+author.Kind]) >= authorSettle
			if settled {
				if err := a.handOver(t, author, c.url, items); err == nil {
					a.tell(label+": "+plural(len(items), "PR comment")+" sent to the agent", "It fixes, commits and runs agentctl ship.", "Glass", name)
				}
				continue
			}
			if author == nil {
				// Tell once; agentctl feedback sends them when you start an agent.
				var fresh []int64
				for _, it := range items {
					for _, id := range it.IDs {
						if !slices.Contains(st.Notified, id) {
							fresh = append(fresh, id)
						}
					}
				}
				if len(fresh) > 0 {
					st.Notified = append(st.Notified, fresh...)
					saveFeedback(t.path, st)
					a.tell(label+": new PR comments", "No agent runs there. agentctl feedback "+name+" sends them to one.", "Ping", name)
				}
			}
			// A busy agent gets them on a later check.
		}
	}()
}

// --- replies, posted by ship ---

type prReply struct {
	ReplyTo int64  `json:"reply_to"`
	Body    string `json:"body"`
}

// postReplies posts the agent's replies after ship pushed: answers in their
// review threads, and one PR comment for the rest. Posted replies move
// aside, so they never go twice.
func (a *app) postReplies(t *target, prURL string) {
	data, err := readIn(t.path, repliesFile)
	if err != nil {
		return
	}
	var replies []prReply
	if err := json.Unmarshal(data, &replies); err != nil {
		fmt.Printf("! %s is not a JSON list of replies (%v); not posted\n", repliesFile, err)
		return
	}
	m := prURLPath.FindStringSubmatch(prURL)
	if m == nil || len(replies) == 0 {
		return
	}
	st := loadFeedback(t.path)
	var general []string
	posted, failed := 0, 0
	for _, r := range replies {
		body := strings.TrimSpace(r.Body)
		if body == "" {
			continue
		}
		to, ok := st.Items[strconv.FormatInt(r.ReplyTo, 10)]
		if ok && to.Kind == "thread" {
			cmd := exec.Command("gh", "api", "-X", "POST",
				fmt.Sprintf("repos/%s/%s/pulls/%s/comments/%d/replies", m[1], m[2], m[3], r.ReplyTo), "-f", "body="+body+"\n\n"+replyMark)
			cmd.Dir = t.path
			if out, err := cmd.CombinedOutput(); err != nil {
				fmt.Printf("! reply to comment %d not posted: %s\n", r.ReplyTo, strings.TrimSpace(string(out)))
				failed++
				continue
			}
			posted++
			continue
		}
		if ok && to.Author != "" {
			body = "@" + to.Author + " " + body
		}
		general = append(general, body)
	}
	if len(general) > 0 {
		cmd := exec.Command("gh", "pr", "comment", m[3], "--body", strings.Join(general, "\n\n")+"\n\n"+replyMark)
		cmd.Dir = t.path
		if out, err := cmd.CombinedOutput(); err != nil {
			fmt.Printf("! PR comment not posted: %s\n", strings.TrimSpace(string(out)))
			failed++
		} else {
			posted += len(general)
		}
	}
	if failed == 0 {
		_ = os.Rename(filepath.Join(t.path, repliesFile),
			filepath.Join(t.path, ".agentctl", "pr-replies-posted-"+time.Now().Format("20060102-150405")+".json"))
	}
	switch {
	case posted == 1:
		fmt.Printf("Posted 1 reply on %s\n", prURL)
	case posted > 1:
		fmt.Printf("Posted %d replies on %s\n", posted, prURL)
	}
}

// newCommentsNote says, after ship pushed to an open PR, that the PR has
// comments the agent has not had, so nobody has to remember to look.
func newCommentsNote(t *target, prURL string) {
	pull, err := fetchPullFeedback(t.path, prURL)
	if err != nil {
		return
	}
	if n := len(feedbackItems(pull, slices.Concat(loadFeedback(t.path).Sent, postedBefore(t.path, pull)), t.cfg.PRFeedbackBots)); n > 0 {
		name := filepath.Base(t.path)
		fmt.Printf("The PR has %s. If you are the agent in %s: run agentctl feedback and address them. If not: agentctl feedback %s sends them to it.\n",
			plural(n, "new comment"), name, name)
	}
}

// pendingReplies are the replies ship would post.
func pendingReplies(worktree string) []prReply {
	var replies []prReply
	if data, err := readIn(worktree, repliesFile); err == nil {
		_ = json.Unmarshal(data, &replies)
	}
	return replies
}
