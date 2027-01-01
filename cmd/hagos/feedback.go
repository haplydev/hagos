package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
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
	"syscall"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/ourapp"
	"github.com/haplydev/hagos/internal/sent"
)

// PR feedback: what other people write on a pull request goes to the agent
// that wrote the code.
//
//  1. hagos feedback (or the watch service, for repos with auto_pr_feedback)
//     fetches the PR's unresolved review threads, reviews and comments that
//     the agent has not had yet: yours too, but not the replies Hagos
//     posted for the agent (bots only when in pr_feedback_bots, or all bots
//     when that list is empty). People count when they may change the
//     repo (the owner, or members and collaborators who may push) or
//     opened the PR; what others write is only listed (held), so a
//     stranger's comment on a public repo does not start work. A bot's
//     comment that may answer them is held too (markRelays), and what our
//     own GitHub Apps wrote or edited (fromOurApp). The watch does not
//     wake the agent for only a bot's approval (onlyApprovals).
//  2. They go into .hagos/pr-feedback.md, and the agent is asked to act
//     on them: fix, commit, and write one reply per item into
//     .hagos/pr-replies.json. It posts nothing on GitHub itself; it
//     runs hagos ship when it is done.
//  3. hagos ship pushes, then posts those replies, so reviewers only read
//     "fixed" once the fix is on GitHub.
//
// A PR that has merge conflicts with its base goes the same way: the agent
// is asked to merge the base in and ship, once for each pushed commit.

const (
	feedbackFile      = ".hagos/pr-feedback.md"
	feedbackStateFile = ".hagos/pr-feedback.json"
	repliesFile       = ".hagos/pr-replies.json"
	feedbackTick      = 5           // watch loops (of watchInterval) between looks at the agents: 10 seconds
	feedbackEvery     = time.Minute // between fetches of one worktree's PR from GitHub

	// replyMark ends every reply Hagos posts. The agent's replies are
	// posted as you, so this is what tells them from your own comments.
	replyMark = ourapp.ReplyMark
	// oldReplyMark ends the replies posted before the rename (agentctl).
	oldReplyMark = "<!-- agentctl:reply -->"
)

// isOwnReply tells whether a PR comment is a reply Hagos posted.
func isOwnReply(body string) bool {
	return strings.Contains(body, replyMark) || strings.Contains(body, oldReplyMark)
}

var defaultFeedbackPrompt = `People left comments on your pull request {pr_url}. They are in {file}. For each one: fix it when it is right; when you disagree, or it needs me to decide, say so instead of changing code. A comment that asks for nothing (thanks, a note) needs no change and no reply. Run the relevant tests and commit the fixes. Then write one short reply per item into ` + repliesFile + `, as a JSON list of {"reply_to": <the number after "reply to" in the item's heading>, "body": "<what you changed, or why not>"}. When your fixes make the PR title or body wrong, update ` + prFile + ` to say what the PR does now. Do not commit .hagos files, and do not post on GitHub yourself. Then run hagos ship: it pushes, posts your replies and puts a changed ` + prFile + ` in the PR.`

var defaultConflictPrompt = `Your pull request {pr_url} has merge conflicts with {base}. Fix them now: run git fetch origin, then git merge origin/{base} (do not rebase, the branch is pushed). Resolve the conflicts so that both sides still work, run the relevant tests and commit the merge. Then run hagos ship to push it. If you cannot tell which side is right, ask me instead of guessing.`

// feedbackItem is one thing to act on: a review thread, a review's summary
// or a PR comment.
type feedbackItem struct {
	Kind   string   // thread, review, comment
	ID     int64    // what a reply goes to: a thread's first comment, or the review or comment
	IDs    []int64  // the comments in it that count, to remember as sent
	Author string   // who to answer
	Where  string   // file:line for a thread
	State  string   // a review's state (changes requested, ...)
	Bot    bool     // a bot wrote the review or comment
	Lines  []string // "@who: text", oldest first
	URL    string
}

// feedbackState remembers, per worktree, what the agent already got and what
// a reply goes to.
type feedbackState struct {
	Sent     []int64 `json:"sent"`
	Notified []int64 `json:"notified,omitempty"` // told you about, with no agent to send them to
	// NotifiedApp is the ones you were told our own App wrote or edited. It
	// may edit a comment you were told about before.
	NotifiedApp []int64 `json:"notified_app,omitempty"`
	// Approvals are the bots' approvals the watch did not wake the agent
	// for. A later push can make GitHub call them dismissed.
	Approvals []int64 `json:"approvals,omitempty"`
	// The PR's last commit when its merge conflicts went to the agent, and
	// when you were told about them with no agent there. Once per commit.
	Conflict         string            `json:"conflict,omitempty"`
	ConflictNotified string            `json:"conflict_notified,omitempty"`
	Items            map[string]sentTo `json:"items,omitempty"` // by reply_to
}

type sentTo struct {
	Kind   string `json:"kind"`
	Author string `json:"author"`
}

func loadFeedback(worktree string) feedbackState {
	var st feedbackState
	if data, err := git.ReadIn(worktree, feedbackStateFile); err == nil {
		_ = json.Unmarshal(data, &st)
	}
	if st.Items == nil {
		st.Items = map[string]sentTo{}
	}
	return st
}

func saveFeedback(worktree string, st feedbackState) {
	data, _ := json.MarshalIndent(st, "", "  ")
	_ = git.WriteIn(worktree, feedbackStateFile, append(data, '\n'), 0o644)
}

var prURLPath = regexp.MustCompile(`github\.com/([^/]+)/([^/]+)/pull/([0-9]+)`)

const feedbackQuery = `query($owner: String!, $repo: String!, $n: Int!, $comments: Boolean!, $rollup: Boolean!, $checks: Boolean!, $endCursor: String) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $n) {
      id number author { login } isDraft state headRefName
      mergeable mergeStateStatus baseRefName headRefOid reviewDecision isInMergeQueue
      repository { squashMergeAllowed rebaseMergeAllowed }
      commits(last: 1) @include(if: $rollup) { nodes { commit {
        oid statusCheckRollup { state contexts(first: 100, after: $endCursor) @include(if: $checks) {
          pageInfo { hasNextPage endCursor }
          nodes {
            ... on CheckRun { id name status conclusion url startedAt checkSuite { app { slug } } }
            ... on StatusContext { context state targetUrl }
          }
        } }
      } } }
      reviewThreads(first: 100) { nodes { isResolved path line originalLine
        comments(first: 50) @include(if: $comments) { nodes { databaseId author { login __typename } authorAssociation body url createdAt lastEditedAt editor { login __typename } } } } }
      reviews(first: 100) @include(if: $comments) { nodes { databaseId author { login __typename } authorAssociation state body url createdAt lastEditedAt editor { login __typename } } }
      comments(first: 100) @include(if: $comments) { nodes { databaseId author { login __typename } authorAssociation body url createdAt lastEditedAt editor { login __typename } } }
      timelineItems(itemTypes: [COMMENT_DELETED_EVENT], last: 50) @include(if: $comments) { nodes { ... on CommentDeletedEvent { createdAt deletedCommentAuthor { login __typename } } } }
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
	Assoc  string    `json:"authorAssociation"` // OWNER, MEMBER, COLLABORATOR, CONTRIBUTOR, NONE, ...
	Body   string    `json:"body"`
	URL    string    `json:"url"`
	State  string    `json:"state"`
	At     time.Time `json:"createdAt"`
	Edited time.Time `json:"lastEditedAt"` // zero when never edited
	Editor *ghAuthor `json:"editor"`       // who edited it last; nil for nobody
	// Relay: a bot's note that may answer someone who cannot change the
	// repo (markRelays), so it is held like theirs.
	Relay bool `json:"-"`
}

type ghThread struct {
	IsResolved   bool   `json:"isResolved"`
	Path         string `json:"path"`
	Line         int    `json:"line"`
	OriginalLine int    `json:"originalLine"`
	Comments     struct {
		Nodes []ghNote `json:"nodes"`
	} `json:"comments"`
}

// ghDelete is a PR comment someone deleted: when, and whose it was (nil:
// a deleted account). GitHub keeps these for PR comments, not for review
// comments.
type ghDelete struct {
	At     time.Time `json:"createdAt"`
	Author *ghAuthor `json:"deletedCommentAuthor"`
}

type ghPullFeedback struct {
	ID          string `json:"id"`
	Number      int    `json:"number"`
	State       string `json:"state"`
	HeadRefName string `json:"headRefName"`
	Commits     struct {
		Nodes []checkCommit `json:"nodes"`
	} `json:"commits"`
	Author    ghAuthor `json:"author"`
	IsDraft   bool     `json:"isDraft"`
	Mergeable string   `json:"mergeable"` // MERGEABLE, CONFLICTING or UNKNOWN (GitHub has not looked yet)
	// CLEAN (or HAS_HOOKS) when GitHub can merge it now: checks pass,
	// threads resolved, no conflicts. BLOCKED, UNSTABLE, BEHIND, DIRTY, ...
	// when not.
	MergeStateStatus string `json:"mergeStateStatus"`
	ReviewDecision   string `json:"reviewDecision"` // APPROVED, REVIEW_REQUIRED, CHANGES_REQUESTED, or "" when no review is needed
	InMergeQueue     bool   `json:"isInMergeQueue"`
	Repo             struct {
		Squash bool `json:"squashMergeAllowed"`
		Rebase bool `json:"rebaseMergeAllowed"`
	} `json:"repository"`
	BaseRefName string `json:"baseRefName"`
	HeadRefOid  string `json:"headRefOid"` // the PR's last commit
	// Without comments asked for, the threads have none.
	ReviewThreads struct {
		Nodes []ghThread `json:"nodes"`
	} `json:"reviewThreads"`
	Reviews struct {
		Nodes []ghNote `json:"nodes"`
	} `json:"reviews"`
	Comments struct {
		Nodes []ghNote `json:"nodes"`
	} `json:"comments"`
	// Deletes are deleted PR comments; onlyWriters keeps those of people
	// who may not push.
	Deletes struct {
		Nodes []ghDelete `json:"nodes"`
	} `json:"timelineItems"`
}

type feedbackFields struct {
	comments, checks, merge bool
}

func fetchPullFeedback(dir, prURL string, fields feedbackFields) (*ghPullFeedback, error) {
	m := prURLPath.FindStringSubmatch(prURL)
	if m == nil {
		return nil, fmt.Errorf("not a GitHub pull request: %s", prURL)
	}
	args := []string{"api", "graphql", "-f", "query=" + feedbackQuery, "-f", "owner=" + m[1], "-f", "repo=" + m[2], "-F", "n=" + m[3],
		"-F", "rollup=" + strconv.FormatBool(fields.merge || fields.checks),
		"-F", "comments=" + strconv.FormatBool(fields.comments), "-F", "checks=" + strconv.FormatBool(fields.checks)}
	if fields.checks {
		args = append(args, "--paginate")
	}
	out, err := ghOutput(dir, args...)
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			return nil, fmt.Errorf("gh api graphql: %s", strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, err
	}
	pr, err := decodePullFeedback(out)
	if err != nil {
		return nil, fmt.Errorf("unexpected answer from GitHub for %s: %w", prURL, err)
	}
	if fields.checks {
		if err := markNotStarted(dir, pr); err != nil {
			return nil, err
		}
	}
	onlyWriters(pr, dir, m[1]+"/"+m[2])
	if fields.comments {
		if err := keepRelays(prURL, pr); err != nil {
			return nil, err
		}
	}
	return pr, nil
}

// gh --paginate returns one object per page. Only checks paginate. Don't
// combine results across a push, or act on an incomplete set of checks.
func decodePullFeedback(out []byte) (*ghPullFeedback, error) {
	d := json.NewDecoder(bytes.NewReader(out))
	var pr *ghPullFeedback
	var checks []ghCheck
	for {
		var resp struct {
			Data struct {
				Repository struct {
					PullRequest *ghPullFeedback `json:"pullRequest"`
				} `json:"repository"`
			} `json:"data"`
		}
		if err := d.Decode(&resp); err != nil {
			return nil, err
		}
		page := resp.Data.Repository.PullRequest
		if page == nil {
			return nil, errors.New("no pull request")
		}
		if pr != nil && (pr.HeadRefOid != page.HeadRefOid || len(page.Commits.Nodes) != 1) {
			return nil, errors.New("PR head changed during pagination")
		}
		pr = page
		if len(pr.Commits.Nodes) == 0 {
			return pr, nil // no checks requested
		}
		commit := &pr.Commits.Nodes[0].Commit
		if commit.OID == "" || commit.OID != pr.HeadRefOid {
			return nil, errors.New("checks are for a different commit")
		}
		c := &commit.Rollup.Contexts
		checks = append(checks, c.Nodes...)
		if !c.PageInfo.HasNextPage {
			c.Nodes = checks
			return pr, nil
		}
	}
}

// onlyWriters clears the association of each MEMBER and COLLABORATOR of
// the PR's notes who may not push to the repo slug. The association says
// how someone is tied to the repo, not what they may do: a member of the
// org may only read it, as may a collaborator. GitHub is asked once per
// person (the PR's author needs no asking); when it cannot tell, they do
// not count. Of the deleted comments, it keeps those of people who may not
// push (and of deleted accounts).
func onlyWriters(pr *ghPullFeedback, dir, slug string) {
	may := map[string]bool{}
	check := func(n *ghNote) {
		if !isPerson(*n) || (n.Assoc != "MEMBER" && n.Assoc != "COLLABORATOR") || n.Author.Login == pr.Author.Login {
			return
		}
		ok, asked := may[n.Author.Login]
		if !asked {
			ok = mayPush(dir, slug, n.Author.Login)
			may[n.Author.Login] = ok
		}
		if !ok {
			n.Assoc = ""
		}
	}
	for i := range pr.ReviewThreads.Nodes {
		for j := range pr.ReviewThreads.Nodes[i].Comments.Nodes {
			check(&pr.ReviewThreads.Nodes[i].Comments.Nodes[j])
		}
	}
	for i := range pr.Reviews.Nodes {
		check(&pr.Reviews.Nodes[i])
	}
	for i := range pr.Comments.Nodes {
		check(&pr.Comments.Nodes[i])
	}
	pr.Deletes.Nodes = slices.DeleteFunc(pr.Deletes.Nodes, func(d ghDelete) bool {
		if !strangerDelete(pr, d) {
			return true
		}
		if d.Author == nil {
			return false
		}
		ok, asked := may[d.Author.Login]
		if !asked {
			ok = mayPush(dir, slug, d.Author.Login)
			may[d.Author.Login] = ok
		}
		return ok
	})
}

// pushers keeps, per repo and login, whether GitHub said they may push,
// for pushersTTL: the watch fetches a PR each minute, and a person's
// rights seldom change.
var pushers = struct {
	sync.Mutex
	m map[string]pusherAt
}{m: map[string]pusherAt{}}

type pusherAt struct {
	ok  bool
	at  time.Time
	ttl time.Duration
}

// An answer is kept 10 minutes. An error (GitHub down, or you may not ask
// on this repo) is kept 3, so a repo where asking fails is not asked again
// on each fetch, and a short outage passes soon.
const pushersTTL, pushersErrTTL = 10 * time.Minute, 3 * time.Minute

// mayPush tells whether login may push to the repo slug (write, maintain
// or admin). When GitHub does not say, they may not.
func mayPush(dir, slug, login string) bool {
	key := slug + " " + login
	pushers.Lock()
	c, ok := pushers.m[key]
	pushers.Unlock()
	if ok && time.Since(c.at) < c.ttl {
		return c.ok
	}
	perm, err := askPermission(dir, slug, login)
	c = pusherAt{ok: err == nil && (perm == "admin" || perm == "write"), at: time.Now(), ttl: pushersTTL}
	if err != nil {
		c.ttl = pushersErrTTL
	}
	pushers.Lock()
	pushers.m[key] = c
	pushers.Unlock()
	return c.ok
}

// askPermission asks GitHub for login's permission on the repo slug:
// admin, write (maintain too), read (triage too) or none. Only someone who
// may push to the repo can ask.
var askPermission = func(dir, slug, login string) (string, error) {
	out, err := ghOutput(dir, "api", "repos/"+slug+"/collaborators/"+login+"/permission", "--jq", ".permission")
	return strings.TrimSpace(string(out)), err
}

// trustedAssoc are the authorAssociation values of people who may change
// the repo, so their comments may start work. fetchPullFeedback keeps
// MEMBER and COLLABORATOR only for those who may push (onlyWriters).
var trustedAssoc = []string{"OWNER", "MEMBER", "COLLABORATOR"}

// isPerson tells a person's note from a bot's.
func isPerson(n ghNote) bool {
	return n.Author != nil && n.Author.Typename != "Bot" && !strings.HasSuffix(n.Author.Login, "[bot]")
}

// isOurApp tells whether a is one of the GitHub Apps of Hagos itself.
func isOurApp(a *ghAuthor) bool {
	return a != nil && (&ourapp.Who{Login: a.Login, Type: a.Typename}).IsApp()
}

// fromOurApp tells whether one of our Apps wrote the note, or edited it
// last: an App may edit what people wrote.
func fromOurApp(n ghNote) bool { return isOurApp(n.Author) || isOurApp(n.Editor) }

// trustedPerson: a person who may change the repo, or who opened the PR
// (you, on your own PRs).
func trustedPerson(pr *ghPullFeedback, n ghNote) bool {
	return isPerson(n) && (slices.Contains(trustedAssoc, n.Assoc) || (pr.Author.Login != "" && n.Author.Login == pr.Author.Login))
}

// isHeld tells whether no agent may read the note's text: a person's who may
// not change the repo, one whose author is gone (a deleted account
// shows as ghost, and anyone can comment and then delete it), a bot's
// that may answer them (Relay), or one with words of our own App.
func isHeld(pr *ghPullFeedback, n ghNote) bool {
	return n.Relay || fromOurApp(n) || ((n.Author == nil || isPerson(n)) && !trustedPerson(pr, n))
}

// markRelays marks the bots' notes that may answer a held note. Some bots
// (AI reviewers) answer anyone who calls them, so a stranger could ask one
// to write their orders to the agent. A bot's note is held when:
//
//   - it comes after a held note in the same thread;
//   - it comes after a held note anywhere that calls a bot: names it
//     (@login), gives a /command, or is a person's that was edited (the
//     edit may have taken the call out after the bot answered);
//   - it names someone (@login) who is not trusted on the PR: bots start
//     their answer with @caller, and this still holds when the caller
//     deleted the call;
//   - it was written before someone who may not push deleted a PR
//     comment (Deletes): that may have been the call;
//   - it was held before (known: from keepRelays), as a deleted call is
//     gone from GitHub.
//
// A bot's note counts by its last edit, as a bot may also rewrite an old
// note when asked; when GitHub gives no time, it counts as after. A bot's
// note that is held calls other bots in turn, so this goes on until
// nothing new is held.
func markRelays(pr *ghPullFeedback, known []int64) {
	var notes []*ghNote
	for i := range pr.ReviewThreads.Nodes {
		for j := range pr.ReviewThreads.Nodes[i].Comments.Nodes {
			notes = append(notes, &pr.ReviewThreads.Nodes[i].Comments.Nodes[j])
		}
	}
	for i := range pr.Reviews.Nodes {
		notes = append(notes, &pr.Reviews.Nodes[i])
	}
	for i := range pr.Comments.Nodes {
		notes = append(notes, &pr.Comments.Nodes[i])
	}
	isBot := func(n ghNote) bool { return n.Author != nil && !isPerson(n) }
	// Who a bot may name: the PR's author, trusted people, and bots.
	named := map[string]bool{strings.ToLower(pr.Author.Login): true}
	for _, n := range notes {
		if isBot(*n) || trustedPerson(pr, *n) {
			named[strings.ToLower(strings.TrimSuffix(n.Author.Login, "[bot]"))] = true
		}
	}
	mentions := map[string]*regexp.Regexp{}
	deletedAfter := func(n ghNote) bool {
		return slices.ContainsFunc(pr.Deletes.Nodes, func(d ghDelete) bool {
			return strangerDelete(pr, d) && (n.At.IsZero() || d.At.IsZero() || n.At.Before(d.At))
		})
	}
	for _, n := range notes {
		if isBot(*n) && (slices.Contains(known, n.ID) || deletedAfter(*n) ||
			slices.ContainsFunc(mentioned(n.Body), func(l string) bool { return !named[l] })) {
			n.Relay = true
		}
	}
	for changed := true; changed; {
		changed = false
		hold := func(n *ghNote) {
			if !n.Relay {
				n.Relay, changed = true, true
			}
		}
		for i := range pr.ReviewThreads.Nodes {
			held := false
			for j := range pr.ReviewThreads.Nodes[i].Comments.Nodes {
				c := &pr.ReviewThreads.Nodes[i].Comments.Nodes[j]
				if held && isBot(*c) {
					hold(c)
				}
				held = held || isHeld(pr, *c)
			}
		}
		var calls []ghNote
		for _, n := range notes {
			if isHeld(pr, *n) {
				calls = append(calls, *n)
			}
		}
		for _, n := range notes {
			if n.Relay || !isBot(*n) {
				continue
			}
			at := n.Edited
			if at.IsZero() {
				at = n.At
			}
			re, ok := mentions[n.Author.Login]
			if !ok {
				re = botMention(n.Author.Login)
				mentions[n.Author.Login] = re
			}
			if slices.ContainsFunc(calls, func(c ghNote) bool {
				return (c.At.IsZero() || at.IsZero() || at.After(c.At)) && ((!isBot(c) && !c.Edited.IsZero()) || callsBot(c.Body, re))
			}) {
				hold(n)
			}
		}
	}
}

// strangerDelete tells whether a deleted comment may have been a
// stranger's: a person's other than the PR's author, or a deleted
// account's. Bots delete their own old comments often.
func strangerDelete(pr *ghPullFeedback, d ghDelete) bool {
	if d.Author == nil {
		return true
	}
	return d.Author.Typename != "Bot" && !strings.HasSuffix(d.Author.Login, "[bot]") && d.Author.Login != pr.Author.Login
}

// relays are the IDs of a PR's bot notes that were held as relays, kept so
// they stay held when the stranger deletes the call. They live in the
// state folder, not in the worktree: the agent can not change them, and
// they outlive a worktree made again.
type relays struct {
	PR  string  `json:"pr"`
	IDs []int64 `json:"ids"`
}

func relaysFile(prURL string) string {
	return filepath.Join(config.StateDir(), "pr-relays", fmt.Sprintf("%x.json", sha256.Sum256([]byte(prURL))))
}

// keepRelays marks the PR's relays (markRelays), with the ones held before,
// and adds the new ones to relaysFile, under pr-relays.lock, as the watch
// and hagos feedback may both do it at once. A file it can not read is an
// error: without it, an answer to a deleted call would reach the agent.
func keepRelays(prURL string, pr *ghPullFeedback) error {
	dir := filepath.Dir(relaysFile(prURL))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("held bot comments: %w", err)
	}
	lock, err := os.OpenFile(filepath.Join(config.StateDir(), "pr-relays.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("held bot comments: %w", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("held bot comments: %w", err)
	}
	st := relays{PR: prURL}
	path := relaysFile(prURL)
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &st); err != nil || st.PR != prURL {
			return fmt.Errorf("cannot read the held bot comments in %s: remove it to start over", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("held bot comments: %w", err)
	}
	markRelays(pr, st.IDs)
	n := len(st.IDs)
	add := func(note ghNote) {
		if note.Relay && !slices.Contains(st.IDs, note.ID) {
			st.IDs = append(st.IDs, note.ID)
		}
	}
	for _, th := range pr.ReviewThreads.Nodes {
		for _, c := range th.Comments.Nodes {
			add(c)
		}
	}
	for _, note := range slices.Concat(pr.Reviews.Nodes, pr.Comments.Nodes) {
		add(note)
	}
	if len(st.IDs) == n {
		return nil
	}
	data, _ := json.Marshal(st)
	if err := config.WriteFileAtomic(path, data, 0o600); err != nil {
		return fmt.Errorf("held bot comments: %w", err)
	}
	return nil
}

// codeSpans are fenced code blocks and inline code: an @ in them is code
// (a decorator, an npm scope), not a person.
var codeSpans = regexp.MustCompile("(?s)```.*?```|`[^`\n]*`")

// mentioned are the logins a text names (@login), lower case, without
// [bot]. An @ inside a word (an email), inside code, or followed by a /
// (@org/team, @types/node) names nobody.
func mentioned(body string) []string {
	body = codeSpans.ReplaceAllString(body, " ")
	isLogin := func(c byte) bool {
		return c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	var logins []string
	for i := 0; i < len(body); i++ {
		if body[i] != '@' || (i > 0 && (isLogin(body[i-1]) || body[i-1] == '_' || body[i-1] == '.' || body[i-1] == '@')) {
			continue
		}
		j := i + 1
		for j < len(body) && isLogin(body[j]) {
			j++
		}
		login := body[i+1 : j]
		if strings.HasPrefix(body[j:], "[bot]") {
			j += len("[bot]")
		}
		if login == "" || login[0] == '-' || (j < len(body) && (body[j] == '/' || body[j] == '_')) {
			continue
		}
		logins = append(logins, strings.ToLower(login))
		i = j - 1
	}
	return logins
}

// slashCommand is a line that starts with a /command, as bots take them
// (/review, /gemini review).
var slashCommand = regexp.MustCompile(`(?m)^\s*/[A-Za-z]`)

// botMention matches the bot login named in a text: @login, with or
// without [bot], in any case.
func botMention(login string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(^|[^\w-])@` + regexp.QuoteMeta(strings.TrimSuffix(login, "[bot]")) + `(\[bot\])?($|[^\w-])`)
}

// callsBot tells whether body calls a bot: names it (mention, from
// botMention) or gives any /command.
func callsBot(body string, mention *regexp.Regexp) bool {
	return slashCommand.MatchString(body) || mention.MatchString(body)
}

func noteLogin(a *ghAuthor) string {
	if a == nil {
		return "ghost"
	}
	return a.Login
}

// heldLine stands in, in the agent's file, for a comment of someone who
// may not change the repo, of a bot that may answer them, or with words of
// our own App.
func heldLine(n ghNote) string {
	if fromOurApp(n) {
		return "@" + noteLogin(n.Author) + ": (not shown: the GitHub App of Hagos wrote or edited it; a person reads it on GitHub)"
	}
	if n.Relay {
		return "@" + noteLogin(n.Author) + ": (not shown: it may answer someone who cannot change this repo; a person reads it on GitHub)"
	}
	return "@" + noteLogin(n.Author) + ": (not shown: @" + noteLogin(n.Author) + " cannot change this repo; a person reads it on GitHub)"
}

// feedbackItems picks what needs the agent: unresolved threads with a
// comment that counts, and reviews and comments that say something. Your
// own count too; the replies Hagos posted (replyMark) do not. People count
// when they may change the repo (trustedPerson). With bots set, only those
// bots count; with none, all do, but never our own Apps. sent leaves out
// what the agent already had (nil: all). Comments of other people are held:
// see heldItems.
func feedbackItems(pr *ghPullFeedback, sent []int64, bots []string) []feedbackItem {
	counts := func(n ghNote) bool {
		a := n.Author
		if a == nil || n.Relay || fromOurApp(n) || isOwnReply(n.Body) {
			return false
		}
		if isPerson(n) {
			return trustedPerson(pr, n)
		}
		login := strings.TrimSuffix(a.Login, "[bot]")
		return len(bots) == 0 || slices.ContainsFunc(bots, func(b string) bool { return strings.EqualFold(strings.TrimSuffix(b, "[bot]"), login) })
	}
	isNew := func(id int64) bool { return !slices.Contains(sent, id) }
	var items []feedbackItem
	for _, th := range pr.ReviewThreads.Nodes {
		if th.IsResolved || len(th.Comments.Nodes) == 0 {
			continue
		}
		first := th.Comments.Nodes[0]
		it := feedbackItem{Kind: "thread", ID: first.ID, Author: noteLogin(first.Author), URL: first.URL, Where: th.Path}
		if line := firstPositive(th.Line, th.OriginalLine); line > 0 {
			it.Where += ":" + strconv.Itoa(line)
		}
		fresh := false
		for _, c := range th.Comments.Nodes {
			if isHeld(pr, c) {
				it.Lines = append(it.Lines, heldLine(c))
				continue
			}
			it.Lines = append(it.Lines, "@"+noteLogin(c.Author)+": "+strings.TrimSpace(strings.NewReplacer(replyMark, "", oldReplyMark, "").Replace(c.Body)))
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
			items = append(items, feedbackItem{Kind: kind, ID: n.ID, IDs: []int64{n.ID}, Author: noteLogin(n.Author), Bot: !isPerson(n),
				State: strings.ToLower(strings.ReplaceAll(n.State, "_", " ")), Lines: []string{strings.TrimSpace(n.Body)}, URL: n.URL})
		}
	}
	return items
}

// onlyApprovals tells whether all that is new on the PR is bots' reviews
// that approve it. They ask for nothing, so they are no reason to wake the
// agent or to wait with the merge; it gets them with the next comment that
// is. It goes by the state on GitHub, not by the words: a wish that is only
// in an approval's text waits too. A person who approves may still ask for
// something, so theirs do not count here.
func (st feedbackState) onlyApprovals(items []feedbackItem, conflict string) bool {
	if len(items) == 0 || conflict != "" {
		return false
	}

	return !slices.ContainsFunc(items, func(it feedbackItem) bool {
		approves := it.State == "approved" || (it.State == "dismissed" && slices.Contains(st.Approvals, it.ID))
		return it.Kind != "review" || !it.Bot || !approves
	})
}

// leaveApprovals remembers the approvals the agent is not woken for, and
// says so in the watch output, once for each. While hagos feedback sends
// comments (feedbackLock) it does nothing: the next look does it.
func leaveApprovals(worktree, label string, items []feedbackItem) {
	unlock, err := lockFeedback(worktree)
	if err != nil {
		return
	}
	defer unlock()

	st := loadFeedback(worktree)
	n := len(st.Approvals)
	for _, it := range items {
		if slices.Contains(st.Approvals, it.ID) {
			continue
		}
		st.Approvals = append(st.Approvals, it.ID)
		fmt.Printf("%s  %s: @%s approved the PR, the agent is not woken for that: %s\n", time.Now().Format("15:04:05"), label, it.Author, it.URL)
	}

	if len(st.Approvals) > n {
		saveFeedback(worktree, st)
	}
}

// heldNote is a comment no agent gets: its author may not change the
// repo, it is a bot's that may answer them (Relay), or our own App wrote or
// edited it (App).
type heldNote struct {
	ID     int64
	Author string
	URL    string
	Relay  bool
	App    bool
}

// heldItems are the comments of people who may not change the repo, and
// of bots that may answer them, and what our own App wrote or edited, in
// open threads, reviews and PR comments.
// They never go to an agent, as anyone can comment on a public repo; a
// person reads them on GitHub and passes on what is right. Only their
// links are listed, not their text, as an agent may run hagos feedback
// itself. replyMark does not hide one: Hagos posts as you, and anyone can
// write the mark. The fixed answers of our own App are not listed: there is
// nothing in them to pass on.
func heldItems(pr *ghPullFeedback) []heldNote {
	var held []heldNote
	add := func(n ghNote) {
		if isOurApp(n.Author) && ourapp.IsAnswer(n.Body) {
			return
		}
		if isHeld(pr, n) && strings.TrimSpace(n.Body) != "" && n.State != "PENDING" {
			held = append(held, heldNote{ID: n.ID, Author: noteLogin(n.Author), URL: n.URL, Relay: n.Relay, App: fromOurApp(n)})
		}
	}
	for _, th := range pr.ReviewThreads.Nodes {
		if !th.IsResolved {
			for _, c := range th.Comments.Nodes {
				add(c)
			}
		}
	}
	for _, n := range slices.Concat(pr.Reviews.Nodes, pr.Comments.Nodes) {
		add(n)
	}
	return held
}

// heldFrom says who held comments are from.
func heldFrom(held []heldNote) string {
	var people, relays, app bool
	for _, h := range held {
		switch {
		case h.App:
			app = true
		case h.Relay:
			relays = true
		default:
			people = true
		}
	}

	var from []string
	if people || relays {
		from = append(from, "people who cannot change the repo")
	}
	if relays {
		from = append(from, "bots that may answer them")
	}
	if app {
		from = append(from, "the GitHub App of Hagos")
	}
	return strings.Join(from, ", or ")
}

// renderHeld lists held comments for a person: who, and the link.
func renderHeld(held []heldNote) string {
	if len(held) == 0 {
		return ""
	}
	var b strings.Builder
	them := "them"
	if len(held) == 1 {
		them = "it"
	}
	fmt.Fprintf(&b, "%s from %s, so no agent gets %s. Read %s on GitHub, and tell the agent yourself what is right:\n",
		config.Plural(len(held), "comment"), heldFrom(held), them, them)
	for _, h := range held {
		why := ""
		switch {
		case h.App:
			why = " (the GitHub App of Hagos wrote or edited it)"
		case h.Relay:
			why = " (may answer someone who cannot change the repo)"
		}
		fmt.Fprintf(&b, "  @%s %s%s\n", h.Author, h.URL, why)
	}
	return b.String()
}

// postedBefore finds the replies Hagos posted before it marked them
// (replyMark): your notes on the PR that are a reply this worktree posted.
// A thread reply was posted as the body alone, the others as "@who body"
// paragraphs of one comment; a note that only has the same words in it is
// yours. Without this every open PR's agent would get its old replies once.
func postedBefore(worktree string, pr *ghPullFeedback) []int64 {
	files, _ := filepath.Glob(filepath.Join(worktree, ".hagos", "pr-replies-posted-*.json"))
	var bodies []*regexp.Regexp
	for _, f := range files {
		var replies []prReply
		if data, err := git.ReadIn(worktree, filepath.Join(".hagos", filepath.Base(f))); err == nil && json.Unmarshal(data, &replies) == nil {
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

// conflictBase is the branch the PR has merge conflicts with, or "" when it
// has none or the agent was already told (told: the PR commit it was told
// for). A fix only counts once it is pushed, so the agent is not asked
// again between its merge commit and ship.
func conflictBase(pr *ghPullFeedback, told string) string {
	if pr.Mergeable != "CONFLICTING" || (told != "" && told == pr.HeadRefOid) {
		return ""
	}
	return config.FirstNonEmpty(pr.BaseRefName, "main")
}

// feedbackWhat says what goes to the agent: "2 comments and merge conflicts".
func feedbackWhat(items int, noun, conflict string) string {
	var parts []string
	if items > 0 {
		parts = append(parts, config.Plural(items, noun))
	}
	if conflict != "" {
		parts = append(parts, "merge conflicts with "+conflict)
	}
	return strings.Join(parts, " and ")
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
			fmt.Fprintf(&b, "%s\n\n", noHeadings(l))
		}
		fmt.Fprintf(&b, "%s\n", it.URL)
	}
	return b.String()
}

// noHeadings escapes the lines of a comment that would be Markdown headings,
// so a comment cannot start an item of its own ("## 2. x (reply to 5)") in the
// file: the agent and the PR COMMENTS card read the headings as the items.
func noHeadings(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		rest := strings.TrimLeft(l, " ")
		if strings.HasPrefix(rest, "#") && len(l)-len(rest) <= 3 {
			lines[i] = l[:len(l)-len(rest)] + `\` + rest
		}
	}
	return strings.Join(lines, "\n")
}

// feedbackCopy is where a copy of the feedback file goes:
// .hagos/pr-feedback-<hash>.md, named by its content.
func feedbackCopy(shown string) string {
	sum := sha256.Sum256([]byte(shown))
	return ".hagos/pr-feedback-" + hex.EncodeToString(sum[:4]) + ".md"
}

// isCaller says whether this command was run by the agent itself, in its pane.
func (a *app) isCaller(ag *mux.Agent) bool {
	if ag == nil || a.h == nil {
		return false
	}
	pane := a.h.PaneHere()
	return pane != "" && ag.PaneID == pane
}

// feedbackLock is held while comments go to the agent, so the watch and a
// hagos feedback (yours, or the bot plugin's) do not both send them.
const feedbackLock = ".hagos/pr-feedback.lock"

// errSentAlready: someone else gave the agent all of it since we looked.
var errSentAlready = errors.New("the agent has these comments already")

// lockFeedback takes the worktree's feedbackLock. It does not wait: the one
// that has it may be slow, and the watch must go on.
func lockFeedback(worktree string) (unlock func(), err error) {
	err = git.InRoot(worktree, func(root *os.Root) error {
		if err := root.MkdirAll(filepath.Dir(feedbackLock), 0o755); err != nil {
			return err
		}
		f, err := root.OpenFile(feedbackLock, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return fmt.Errorf("comments are going to the agent in %s right now; try again in a moment", filepath.Base(worktree))
			}
			return err
		}
		unlock = func() { f.Close() }
		return nil
	})
	return unlock, err
}

// notSentYet leaves out what the agent got since items and conflict were
// picked.
func notSentYet(st feedbackState, items []feedbackItem, conflict, head string) ([]feedbackItem, string) {
	var left []feedbackItem
	for _, it := range items {
		if slices.ContainsFunc(it.IDs, func(id int64) bool { return !slices.Contains(st.Sent, id) }) {
			left = append(left, it)
		}
	}
	if st.Conflict != "" && st.Conflict == head {
		conflict = ""
	}
	return left, conflict
}

// handOver writes the items for the agent and asks it to act on them, and
// on the PR's merge conflicts with the branch conflict ("": none). The
// conflicts come first: the merge can change what a comment is about. It
// gives errSentAlready when the agent has all of it by now (not with --all).
func (a *app) handOver(t *target, author *mux.Agent, pull *ghPullFeedback, prURL string, items []feedbackItem, conflict string) error {
	unlock, err := lockFeedback(t.path)
	if err != nil {
		return err
	}
	defer unlock()
	if !a.o.all {
		items, conflict = notSentYet(loadFeedback(t.path), items, conflict, pull.HeadRefOid)
		if len(items) == 0 && conflict == "" {
			return errSentAlready
		}
	}

	var prompts []string
	if conflict != "" {
		prompts = append(prompts, config.Expand(config.FirstNonEmpty(t.cfg.Prompts["conflict"], defaultConflictPrompt), map[string]string{"pr_url": prURL, "base": conflict}))
	}
	shown := ""
	if len(items) > 0 {
		shown = renderFeedback(prURL, items)
		if err := git.WriteIn(t.path, feedbackFile, []byte(shown), 0o644); err != nil {
			return err
		}
		// The prompt names a copy, so each round's prompt row keeps showing that
		// round's comments. A [prompts] feedback override can still read feedbackFile.
		file := feedbackCopy(shown)
		if err := git.WriteIn(t.path, file, []byte(shown), 0o644); err != nil {
			return err
		}
		_ = t.repo.ExcludePath(t.path, ".hagos/")
		prompts = append(prompts, config.Expand(config.FirstNonEmpty(t.cfg.Prompts["feedback"], defaultFeedbackPrompt), map[string]string{"pr_url": prURL, "file": file}))
	}
	prompt := strings.Join(prompts, "\n\n")
	if a.isCaller(author) {
		// The agent looked by itself: answer it here, not by typing into its own pane.
		fmt.Println(prompt)
		if shown != "" {
			fmt.Printf("\n%s", shown)
		}
	} else if err := a.sendFeedback(t, author, prompt); err != nil {
		return err
	}
	st := loadFeedback(t.path)
	if conflict != "" {
		st.Conflict = pull.HeadRefOid
	}
	for _, it := range items {
		st.Sent = append(st.Sent, it.IDs...)
		st.Items[strconv.FormatInt(it.ID, 10)] = sentTo{Kind: it.Kind, Author: it.Author}
	}
	saveFeedback(t.path, st)
	return nil
}

func (a *app) sendFeedback(t *target, author *mux.Agent, prompt string) error {
	_ = sent.Record(t.path, sent.FromFeedback, prompt)
	return a.h.AgentPrompt(author.PaneID, prompt)
}

// feedback is `hagos feedback [name] [--all] [--show]`.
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
	if !a.o.show && !a.o.dryRun && a.reviewerRunning(t) {
		// As in the watch: a review round goes first, so the author does not
		// fix comments while the reviewer reads the code.
		return fmt.Errorf("a reviewer is running in %s; run hagos feedback %s again when the review is done (--show lists the comments now)", name, name)
	}
	if !a.o.show && !a.o.dryRun && reviewWaiting(t) {
		return fmt.Errorf("the findings of the review in %s wait for the agent, and go first; hagos review %s --send hands them over now, then run hagos feedback %s again (--show lists the comments now)", name, name, name)
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return errors.New("feedback needs the GitHub CLI (gh)")
	}
	pr := findPR(t.path, t.branch)
	if pr == nil || pr.State != "OPEN" {
		return fmt.Errorf("%s has no open pull request", name)
	}
	if err := othersFeedback(t.path, pr); err != nil && !a.o.show && !a.o.dryRun {
		return err
	}
	pull, err := fetchPullFeedback(t.path, pr.URL, feedbackFields{comments: true})
	if err != nil {
		return err
	}
	st := loadFeedback(t.path)
	if a.o.all {
		st.Sent, st.Conflict = nil, ""
	}
	items := feedbackItems(pull, slices.Concat(st.Sent, postedBefore(t.path, pull)), t.cfg.PRFeedbackBots)
	conflict := conflictBase(pull, st.Conflict)
	fmt.Print(renderHeld(heldItems(pull)))
	if len(items) == 0 && conflict == "" {
		fmt.Printf("No new comments on %s (--all sends every unresolved one again).\n", pr.URL)
		return nil
	}
	show := func() {
		if conflict != "" {
			fmt.Printf("%s has merge conflicts with %s.\n", pr.URL, conflict)
		}
		if len(items) > 0 {
			fmt.Print(renderFeedback(pr.URL, items))
		}
	}
	if a.o.show || a.o.dryRun {
		show()
		return nil
	}
	author := a.authorAgent(t, "")
	switch {
	case author == nil:
		show()
		return fmt.Errorf("no agent runs in %s to send them to; start one with: %s", name, restartCommand(t))
	case author.AgentStatus == "blocked" && !a.isCaller(author):
		return fmt.Errorf("the agent in %s is waiting for input; answer it first, then run hagos feedback %s", name, name)
	}
	if err := a.handOver(t, author, pull, pr.URL, items, conflict); errors.Is(err, errSentAlready) {
		fmt.Printf("The agent got the new comments on %s just now.\n", pr.URL)
		return nil
	} else if err != nil {
		return err
	}
	if a.isCaller(author) {
		return nil
	}
	fmt.Printf("Sent %s from %s to %s. It fixes, commits and runs hagos ship, which pushes and posts its replies.\n",
		feedbackWhat(len(items), "comment", conflict), pr.URL, config.FirstNonEmpty(author.Name, author.PaneID))
	return nil
}

// --- in the watch service ---

var feedbackRunning sync.Mutex

// prCheck is what GitHub last said about a worktree's PR.
type prCheck struct {
	branch string
	at     time.Time
	url    string
	pull   *ghPullFeedback // nil: no open PR
}

// feedbackChecks is by worktree path. Only prFeedback's goroutine uses it,
// under feedbackRunning.
var feedbackChecks = map[string]*prCheck{}

// othersFeedback says why hagos feedback sends a PR's comments to no
// agent: another person opened it (a review agent sits on their branch), so
// the comments are for them. You, in a terminal, may still send them.
func othersFeedback(dir string, pr *pullRequest) error {
	if attended() {
		return nil
	}
	switch other, err := someoneElses(dir, pr.Author); {
	case !other:
		return nil
	case err != nil:
		return fmt.Errorf("cannot tell whose PR %s is: %v", pr.URL, err)
	default:
		return fmt.Errorf("%s is @%s's PR, not yours: its comments are for its author, so Hagos sends them to no agent (--show lists them)", pr.URL, pr.Author.Login)
	}
}

// watchSkips tells whether the watch leaves a PR's comments alone: another
// person opened it. When gh cannot say who you are it skips your PRs too, so
// it prints the error, and a broken gh login shows in the watch output.
func watchSkips(dir string, pr *pullRequest) bool {
	other, err := someoneElses(dir, pr.Author)
	if err != nil {
		fmt.Printf("%s  %s: whose PR: %v\n", time.Now().Format("15:04:05"), filepath.Base(dir), err)
	}
	return other
}

// prFeedback checks open PRs (only yours and bots') and hands comments
// and merge conflicts (auto_pr_feedback) or failed checks (auto_fix_checks)
// to the idle author. Both need autonomy pr or more. For a piece of a
// workstream it looks at the checks always, so its lead can be told. It also
// merges a PR ship marked for auto_merge once it is settled
// (mergeIfSettled), and tells you when GitHub does not start the checks
// (tellNotStarted). The watch service calls it every 10 seconds, so an
// agent gets them right after it goes idle; GitHub is only asked once per
// feedbackEvery for each worktree. It runs beside the watch loop: gh calls
// take a while.
func (a *app) prFeedback(wss []mux.Workspace, latest func() *watchLook) {
	if !feedbackRunning.TryLock() {
		return // the last check is still going
	}
	goSafe("PR feedback", func() {
		defer feedbackRunning.Unlock()
		if _, err := exec.LookPath("gh"); err != nil {
			return
		}
		live := map[string]bool{}
		// Retain waits only for the same open, marked PR. A review or
		// the author can start work even between two GitHub fetches.
		type watchedPR struct {
			url, head string
			busy      bool
		}
		watching := map[string]watchedPR{}
		defer func() { // worktrees that are gone
			maps.DeleteFunc(feedbackChecks, func(path string, _ *prCheck) bool { return !live[path] })
			maps.DeleteFunc(mergeTried, func(path string, _ mergeRefusal) bool { return !live[path] })
			maps.DeleteFunc(mergeTold, func(path string, _ string) bool { return !live[path] })
			mergeCommands.keep(func(path string) bool { return live[path] })
			mergeWait.Range(func(path, value any) bool {
				pr, wait := watching[path.(string)], value.(mergeObservation)
				if pr.url != wait.url || pr.head != wait.head || (pr.busy && wait.block.next != "") {
					mergeWait.Delete(path)
				}
				return true
			})
		}()

		// Collect the branches due for a lookup before asking GitHub.
		type work struct {
			t             *target
			label, marked string
			key           prKey
			due           bool
			checks        bool // look at the PR checks
		}
		var todo []work
		var keys []prKey
		for _, w := range wss {
			if w.Worktree == nil || !w.Worktree.IsLinked {
				continue
			}
			t, err := targetFor(w)
			if err != nil {
				a.tellBroken(w.Worktree.CheckoutPath, err)
				continue
			}
			item := work{t: t, label: w.Label}
			if t.cfg.AutoMergeOn() {
				item.marked = markedForMerge(t.path)
			}
			if item.marked == "" { // merged by you, or auto_merge is off now
				mergeCommands.forget(t.path)
			}
			item.checks = t.cfg.FixChecksOn() || leadWantsChecks(t.path)
			if !t.cfg.PRFeedbackOn() && !item.checks && item.marked == "" {
				continue
			}
			if t.branch == "" || live[t.path] {
				continue
			}
			live[t.path] = true
			c := feedbackChecks[t.path]
			item.due = c == nil || c.branch != t.branch || time.Since(c.at) >= feedbackEvery
			if item.due && a.prs != nil {
				item.key = pollKey(t.path, t.branch)
				if item.key.slug != "" {
					keys = append(keys, item.key)
				}
			}
			todo = append(todo, item)
		}

		var answers map[prKey]prAnswer
		if len(keys) > 0 {
			answers = a.prs.look(keys, nil)
		}
		for _, item := range todo {
			t, marked := item.t, item.marked
			feedbackOn, checksOn, mergeOn := t.cfg.PRFeedbackOn(), item.checks, marked != ""
			c := feedbackChecks[t.path]
			fetched := false // c.pull is from just now
			if item.due {
				c = &prCheck{at: time.Now(), branch: t.branch}
				feedbackChecks[t.path] = c
				if a.prs.paused() {
					continue
				}

				var found *pullRequest
				if item.key.slug == "" {
					found = findPR(t.path, t.branch)
				} else {
					ans := answers[item.key]
					found = ans.pr.summary()
					if found == nil || found.State != "OPEN" {
						c.at = ans.at // don't add another minute to a cached answer
					}
				}
				if found == nil {
					continue
				}
				if found.State != "OPEN" {
					mergeCommands.forget(t.path)
					forgetPRState(found.URL, found.State)
					continue
				}
				if watchSkips(t.path, found) {
					continue
				}
				pull, err := fetchPullFeedback(t.path, found.URL, feedbackFields{comments: feedbackOn, checks: checksOn || mergeOn, merge: mergeOn})
				if err != nil {
					a.prs.noteRateLimit(err)
					fmt.Printf("%s  %s: PR feedback: %v\n", time.Now().Format("15:04:05"), filepath.Base(t.path), err)
					continue
				}
				if pull.State != "OPEN" || pull.HeadRefName != t.branch {
					mergeCommands.forget(t.path)
					forgetPRState(found.URL, pull.State)
					continue
				}
				c.url, c.pull, fetched = found.URL, pull, true

				if checksOn || mergeOn {
					if err := a.tellNotStarted(c.url, pull, t.repo.Primary, filepath.Base(t.path)); err != nil {
						fmt.Printf("%s  %s: checks GitHub did not start: %v\n", time.Now().Format("15:04:05"), filepath.Base(t.path), err)
					}
				}

				// Also while a review runs, so no lead is told of checks
				// that are over.
				if item.checks {
					failed, pending := pull.failedChecks()
					pass := !pending && len(failed) == 0 && len(pull.notStarted()) == 0
					if c.url == marked && t.cfg.MergeCommand != "" {
						pass = pass && mergeCommands.passed(t, c.url, pull.HeadRefOid)
					}
					if err := notStuck(c.url, pull.HeadRefOid, pass); err != nil {
						fmt.Printf("%s  %s: failed checks: %v\n", time.Now().Format("15:04:05"), filepath.Base(t.path), err)
					}
				}
			}
			if c.pull == nil {
				continue
			}
			// GitHub can be slow. A reviewer or the author may have started
			// working since this round began.
			look := latest()
			if look == nil || time.Since(look.at) >= lookStale {
				continue
			}
			var author *mux.Agent
			busy := false
			for i, ag := range look.agents {
				if ag.WorkspaceID != t.ws {
					continue
				}
				if look.reviewTabs[ag.TabID] {
					busy = busy || ag.AgentStatus == "working" || ag.AgentStatus == "blocked"
				} else if author == nil {
					author = &look.agents[i]
				}
			}
			if busy || reviewWaiting(t) {
				continue // a review round goes first
			}
			if _, err := os.Stat(filepath.Join(t.path, destroyRequestFile)); err == nil {
				continue
			}
			// What the agent got since the fetch (it may have looked itself) is in Sent.
			st := loadFeedback(t.path)
			var items []feedbackItem
			conflict := ""
			if feedbackOn {
				items = feedbackItems(c.pull, slices.Concat(st.Sent, postedBefore(t.path, c.pull)), t.cfg.PRFeedbackBots)
				conflict = conflictBase(c.pull, st.Conflict)
			}
			label := config.FirstNonEmpty(item.label, filepath.Base(t.path))
			name := filepath.Base(t.path)
			if st.onlyApprovals(items, conflict) {
				leaveApprovals(t.path, label, items)
				items = nil
			}
			idle := author != nil && (author.AgentStatus == "idle" || author.AgentStatus == "done")
			settled := idle && time.Since(look.since[author.PaneID+"|"+author.Kind]) >= authorSettle
			if c.url == marked {
				watching[t.path] = watchedPR{url: marked, head: c.pull.HeadRefOid, busy: author != nil && !idle}
				mergeCommands.check(t.path, c.pull.HeadRefOid, author != nil && !idle)
			}
			if feedbackOn && fetched {
				a.tellHeld(t, label, name, c.pull)
			}
			if checksOn && fetched {
				failed, pending := c.pull.failedChecks()
				// Feedback can itself lead to a push. Give it priority
				// and check the new head before asking for a CI fix. With no
				// agent nothing is sent, so there is nothing to wait for.
				first := author != nil && (len(items) > 0 || conflict != "")
				if !pending && len(failed) > 0 && !first {
					if err := a.fixFailedChecks(t, label, c, author, settled, failed); err != nil {
						fmt.Printf("%s  %s: failed checks: %v\n", time.Now().Format("15:04:05"), label, err)
					}
				}
			}
			// Reading a reply changes done to idle and restarts authorSettle.
			// Keep the last observation for this head until we can check again.
			if mergeOn && fetched && (!idle || settled) {
				// Only on what GitHub said just now, so no comment from the
				// last minute is missed; at most once a minute.
				waiting := len(items)
				if conflict != "" {
					waiting++
				}
				if a.mergeIfSettled(t, label, c.url, c.pull, author, settled, waiting) {
					c.pull = nil
					continue
				}
			}
			if len(items) == 0 && conflict == "" {
				continue
			}
			if settled {
				if err := a.handOver(t, author, c.pull, c.url, items, conflict); err == nil {
					a.tell(label+": "+feedbackWhat(len(items), "PR comment", conflict)+" sent to the agent", "It fixes, commits and runs hagos ship.", "Glass", name)
				}
				continue
			}
			if author == nil {
				// Tell once; hagos feedback sends them when you start an agent.
				var fresh []int64
				for _, it := range items {
					for _, id := range it.IDs {
						if !slices.Contains(st.Notified, id) {
							fresh = append(fresh, id)
						}
					}
				}
				if conflict != "" && st.ConflictNotified == c.pull.HeadRefOid {
					conflict = ""
				}
				if len(fresh) > 0 || conflict != "" {
					st.Notified = append(st.Notified, fresh...)
					if conflict != "" {
						st.ConflictNotified = c.pull.HeadRefOid
					}
					saveFeedback(t.path, st)
					what := "new PR comments"
					if len(fresh) == 0 {
						what = "merge conflicts with " + conflict
					}
					a.tell(label+": "+what, "No agent runs there. hagos feedback "+name+" sends them to one.", "Ping", name)
				}
			}
			// A busy agent gets them on a later check.
		}
	})
}

// tellHeld tells you once about each comment that no agent gets
// (heldItems), and once more when our own App edited it since.
func (a *app) tellHeld(t *target, label, name string, pull *ghPullFeedback) {
	st := loadFeedback(t.path)
	fresh := st.untold(heldItems(pull))
	if len(fresh) == 0 {
		return
	}
	saveFeedback(t.path, st)
	a.tell(label+": "+config.Plural(len(fresh), "PR comment")+" for you", "From "+heldFrom(fresh)+", so no agent gets them. hagos feedback "+name+" --show lists them.", "Ping", name)
}

// untold picks the held comments you were not told about yet, and marks
// them as told.
func (st *feedbackState) untold(held []heldNote) []heldNote {
	var fresh []heldNote
	for _, h := range held {
		told := &st.Notified
		if h.App {
			told = &st.NotifiedApp
		}
		if !slices.Contains(*told, h.ID) {
			*told = append(*told, h.ID)
			fresh = append(fresh, h)
		}
	}
	return fresh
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
	data, err := git.ReadIn(t.path, repliesFile)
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
		_ = git.InRoot(t.path, func(root *os.Root) error {
			return root.Rename(repliesFile, filepath.Join(".hagos", "pr-replies-posted-"+time.Now().Format("20060102-150405")+".json"))
		})
	}
	switch {
	case posted == 1:
		fmt.Printf("Posted 1 reply on %s\n", prURL)
	case posted > 1:
		fmt.Printf("Posted %d replies on %s\n", posted, prURL)
	}
}

// newCommentsNote says, after ship pushed to an open PR, that the PR has
// comments the agent has not had (not when they are onlyApprovals) or merge
// conflicts, so nobody has to remember to look. GitHub often has not looked
// for conflicts yet right after a push; the next hagos feedback finds them
// then.
func newCommentsNote(t *target, prURL string) {
	pull, err := fetchPullFeedback(t.path, prURL, feedbackFields{comments: true})
	if err != nil {
		return
	}
	st := loadFeedback(t.path)
	items := feedbackItems(pull, slices.Concat(st.Sent, postedBefore(t.path, pull)), t.cfg.PRFeedbackBots)
	conflict := conflictBase(pull, st.Conflict)
	if st.onlyApprovals(items, conflict) {
		return
	}
	if what := feedbackWhat(len(items), "new comment", conflict); what != "" {
		name := filepath.Base(t.path)
		fmt.Printf("The PR has %s. If you are the agent in %s: run hagos feedback and address them. If not: hagos feedback %s sends them to it.\n",
			what, name, name)
	}
}

// pendingReplies are the replies ship would post.
func pendingReplies(worktree string) []prReply {
	var replies []prReply
	if data, err := git.ReadIn(worktree, repliesFile); err == nil {
		_ = json.Unmarshal(data, &replies)
	}
	return replies
}
