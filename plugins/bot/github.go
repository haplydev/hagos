package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/connect/hub"
	"github.com/haplydev/hagos/internal/ourapp"
)

// client calls GitHub with a token gh keeps: as the bot, or with Connect as
// you, and then only to read. Your own gh login stays the active one, and
// does the work.
type client struct {
	api   string // https://api.github.com; tests use their own server
	login string
	token func(context.Context) (string, error)
	http  *http.Client

	cached string // the token, until GitHub refuses it
}

// apiError is an answer from GitHub that is no success.
type apiError struct {
	Status int
	Kind   string // the type of a GraphQL error: NOT_FOUND, FORBIDDEN, ...
	Msg    string
	limit  bool // a rate limit: it works again later
}

func (e *apiError) Error() string {
	if e.Kind != "" {
		return "GitHub: " + e.Msg
	}
	return fmt.Sprintf("GitHub: HTTP %d: %s", e.Status, e.Msg)
}

// permanent tells whether the same call will fail again: the issue is gone,
// or the bot may not do it.
func permanent(err error) bool {
	if errors.Is(err, errNoLogin) || hub.Permanent(err) {
		return true
	}
	e, ok := errors.AsType[*apiError](err)
	if !ok || e.limit {
		return false
	}
	if e.Kind != "" {
		return slices.Contains([]string{"NOT_FOUND", "FORBIDDEN", "UNPROCESSABLE", "INSUFFICIENT_SCOPES"}, e.Kind)
	}
	return slices.Contains([]int{http.StatusForbidden, http.StatusNotFound, http.StatusGone, http.StatusUnprocessableEntity}, e.Status)
}

// answerMax is the most it reads of one answer.
const answerMax = 32 << 20

func (c *client) do(ctx context.Context, method, target string, header map[string]string, body []byte) (*http.Response, []byte, error) {
	if c.cached == "" {
		token, err := c.token(ctx)
		if err != nil {
			return nil, nil, err
		}
		c.cached = token
	}

	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.cached)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "hagos-bot")
	for k, v := range header {
		req.Header.Set(k, v)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, answerMax))
	if err != nil {
		return nil, nil, err
	}

	if resp.StatusCode == http.StatusUnauthorized {
		c.cached = "" // you may have logged the bot in again since
	}
	if resp.StatusCode >= 400 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		limit := resp.StatusCode == http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "" || resp.Header.Get("X-RateLimit-Remaining") == "0"
		return nil, nil, &apiError{Status: resp.StatusCode, Msg: firstLine(e.Message), limit: limit}
	}
	return resp, data, nil
}

// graphql runs a query. On a GraphQL error it still fills out with what
// GitHub gave.
func (c *client) graphql(ctx context.Context, query string, vars map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return err
	}
	_, data, err := c.do(ctx, http.MethodPost, c.api+"/graphql", map[string]string{"Content-Type": "application/json"}, body)
	if err != nil {
		return err
	}

	var res struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return fmt.Errorf("GitHub's answer: %w", err)
	}
	if out != nil && len(res.Data) > 0 {
		if err := json.Unmarshal(res.Data, out); err != nil {
			return fmt.Errorf("GitHub's answer: %w", err)
		}
	}
	if len(res.Errors) > 0 {
		e := res.Errors[0]
		return &apiError{Status: http.StatusOK, Kind: firstNonEmpty(e.Type, "ERROR"), Msg: firstLine(e.Message), limit: strings.HasPrefix(e.Type, "RATE_LIMIT")}
	}
	return nil
}

// me is the login the token belongs to, and its scopes ("" when GitHub
// does not say, as for a fine-grained token).
func (c *client) me(ctx context.Context) (login, scopes string, err error) {
	resp, data, err := c.do(ctx, http.MethodGet, c.api+"/user", nil, nil)
	if err != nil {
		return "", "", err
	}
	var u struct {
		Login string `json:"login"`
	}
	if err := json.Unmarshal(data, &u); err != nil || u.Login == "" {
		return "", "", errors.New("GitHub did not say whose token it is")
	}
	return u.Login, resp.Header.Get("X-OAuth-Scopes"), nil
}

// thread is a notification: an issue or a PR where something happened.
type thread struct {
	ID        string    `json:"id"`
	UpdatedAt time.Time `json:"updated_at"`
	Subject   struct {
		Type string `json:"type"` // Issue, PullRequest, Release, ...
		URL  string `json:"url"`  // https://api.github.com/repos/o/r/issues/12
	} `json:"subject"`
	Repo struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

var subjectNumber = regexp.MustCompile(`/(?:issues|pulls)/([0-9]+)$`)

type notifications struct {
	Threads []thread
	ETag    string
	Same    bool          // nothing changed since the ETag: Threads is empty
	Wait    time.Duration // how long GitHub asks to wait before the next look
}

// maxPages is the most pages one look reads: of 50 notifications, or of a PR's
// 100 review threads.
const maxPages = 20

// notifications lists the threads the bot takes part in (mentioned,
// assigned) that changed since from, newest first. all=true gives the read
// ones too, so it does not matter who reads them on github.com.
func (c *client) notifications(ctx context.Context, from time.Time, etag string) (notifications, error) {
	var n notifications
	next := c.api + "/notifications?" + url.Values{"participating": {"true"}, "all": {"true"}, "per_page": {"50"},
		"since": {from.UTC().Format(time.RFC3339)}}.Encode()
	for page := 0; next != "" && page < maxPages; page++ {
		header := map[string]string{}
		if page == 0 && etag != "" {
			header["If-None-Match"] = etag
		}
		resp, data, err := c.do(ctx, http.MethodGet, next, header, nil)
		if err != nil {
			return n, err
		}
		if page == 0 {
			n.ETag = resp.Header.Get("ETag")
			if s, err := time.ParseDuration(resp.Header.Get("X-Poll-Interval") + "s"); err == nil {
				n.Wait = min(s, time.Hour)
			}
			if resp.StatusCode == http.StatusNotModified {
				n.Same = true
				return n, nil
			}
		}

		var threads []thread
		if err := json.Unmarshal(data, &threads); err != nil {
			return n, fmt.Errorf("GitHub's notifications: %w", err)
		}
		n.Threads = append(n.Threads, threads...)
		next = c.nextPage(resp.Header.Get("Link"))
	}
	return n, nil
}

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// nextPage is the next page in a Link header. Only one on GitHub's own API:
// the token goes with it.
func (c *client) nextPage(link string) string {
	m := nextLink.FindStringSubmatch(link)
	if m == nil || !strings.HasPrefix(m[1], c.api+"/") {
		return ""
	}
	return m[1]
}

type actor struct {
	Login string `json:"login"`
}

// issue is an issue or a PR, with what people wrote there.
type issue struct {
	Type      string    `json:"__typename"` // Issue, PullRequest
	Node      string    `json:"id"`
	ID        string    `json:"fullDatabaseId"`
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	State     string    `json:"state"` // OPEN, CLOSED, MERGED
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"createdAt"`
	Author    *actor    `json:"author"` // nil for a deleted account
	Editor    *actor    `json:"editor"` // who changed Body last; nil for nobody
	Assignees struct {
		Nodes []actor `json:"nodes"`
	} `json:"assignees"`
	Timeline struct {
		Nodes []assignment `json:"nodes"`
	} `json:"timelineItems"`
	Comments struct {
		Nodes []comment `json:"nodes"`
	} `json:"comments"`

	// Only for an issue.
	Labels struct {
		Nodes []label `json:"nodes"`
	} `json:"labels"`
	Labeled struct {
		Nodes []labeled `json:"nodes"`
	} `json:"labeled"`

	// Only for a PR.
	Branch     string     `json:"headRefName"`
	Draft      bool       `json:"isDraft"`
	Fork       bool       `json:"isCrossRepository"`
	AuthorKind *actorKind `json:"authorKind"`
	Reviews    struct {
		Nodes []comment `json:"nodes"`
	} `json:"reviews"`
	ReviewThreads struct {
		Nodes []reviewThread `json:"nodes"`
	} `json:"reviewThreads"`
}

// actorKind is what an actor is: User, or Bot for an app like Renovate.
type actorKind struct {
	Type string `json:"__typename"`
}

// reviewThread is the comments on one place in a PR's code.
type reviewThread struct {
	Resolved bool `json:"isResolved"`
	Comments struct {
		Nodes []comment `json:"nodes"`
	} `json:"comments"`
}

type assignment struct {
	Node      string    `json:"id"`
	CreatedAt time.Time `json:"createdAt"`
	Actor     *actor    `json:"actor"` // who made it
	Assignee  *actor    `json:"assignee"`
}

type label struct {
	Name string `json:"name"`
}

// labeled is that someone put a label on.
type labeled struct {
	Node      string      `json:"id"`
	CreatedAt time.Time   `json:"createdAt"`
	Actor     *ourapp.Who `json:"actor"`
	Label     label       `json:"label"`
}

type comment struct {
	Node      string    `json:"id"`
	ID        string    `json:"fullDatabaseId"`
	URL       string    `json:"url"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"createdAt"`
	Author    *actor    `json:"author"`
	Editor    *actor    `json:"editor"`
}

const issueQuery = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    nameWithOwner
    issueOrPullRequest(number: $number) {
      __typename
      ... on Issue {
        id fullDatabaseId number title body state url createdAt
        author { login }
        editor { login }
        assignees(first: 20) { nodes { login } }
        timelineItems(last: 20, itemTypes: [ASSIGNED_EVENT]) {
          nodes { ... on AssignedEvent { id createdAt actor { login } assignee { ... on User { login } } } }
        }
        labels(first: 100) { nodes { name } }
        labeled: timelineItems(last: 50, itemTypes: [LABELED_EVENT]) {
          nodes { ... on LabeledEvent { id createdAt actor { login __typename } label { name } } }
        }
        comments(last: 100) { nodes { id fullDatabaseId url body createdAt author { login } editor { login } } }
      }
      ... on PullRequest {
        id fullDatabaseId number title state url createdAt
        headRefName isDraft isCrossRepository
        author { login }
        authorKind: author { __typename }
        comments(last: 100) { nodes { id fullDatabaseId url body createdAt author { login } editor { login } } }
        reviews(last: 50) { nodes { id fullDatabaseId url body createdAt author { login } editor { login } } }
        reviewThreads(last: 100) { nodes { isResolved
          comments(last: 20) { nodes { id fullDatabaseId url body createdAt author { login } editor { login } } } } }
      }
    }
  }
}`

// issue reads an issue or a PR in one call, with its last 100 comments (and
// a PR's last reviews, and the last comments on its lines): the bot looks once a minute, so new ones are among them. With
// Connect it may look days later: see addComment. repo is its
// owner/name as GitHub writes it now (it may have moved).
func (c *client) issue(ctx context.Context, ownerName string, number int) (is *issue, repo string, err error) {
	owner, name, _ := strings.Cut(ownerName, "/")
	var res struct {
		Repository *struct {
			NameWithOwner string `json:"nameWithOwner"`
			Issue         *issue `json:"issueOrPullRequest"`
		} `json:"repository"`
	}
	if err := c.graphql(ctx, issueQuery, map[string]any{"owner": owner, "name": name, "number": number}, &res); err != nil {
		return nil, "", err
	}
	if res.Repository == nil || res.Repository.Issue == nil {
		return nil, "", &apiError{Kind: "NOT_FOUND", Msg: "no issue there"}
	}
	return res.Repository.Issue, res.Repository.NameWithOwner, nil
}

const commentQuery = `query($id: ID!) {
  node(id: $id) {
    __typename
    ... on IssueComment { id fullDatabaseId url body createdAt author { login } editor { login } on: issue { id } }
    ... on PullRequestReview { id fullDatabaseId url body createdAt author { login } editor { login } on: pullRequest { id } }
    ... on PullRequestReviewComment { id fullDatabaseId url body createdAt author { login } editor { login } on: pullRequest { id } }
  }
}`

// addComment reads one comment or review by its node, and puts it in the
// issue or PR: with many newer ones, issue does not get it. It adds nothing
// when it is gone, or is from somewhere else. The issue of a comment on a PR
// is the PR, with the same ID.
func (c *client) addComment(ctx context.Context, is *issue, node string) error {
	var res struct {
		Node *struct {
			comment
			Type string `json:"__typename"`
			On   struct {
				Node string `json:"id"`
			} `json:"on"`
		} `json:"node"`
	}
	err := c.graphql(ctx, commentQuery, map[string]any{"id": node}, &res)
	if e, ok := errors.AsType[*apiError](err); ok && e.Kind == "NOT_FOUND" {
		return nil
	}
	if err != nil {
		return err
	}
	if res.Node == nil || res.Node.On.Node != is.Node {
		return nil
	}

	switch res.Node.Type {
	case "IssueComment":
		is.Comments.Nodes = append(is.Comments.Nodes, res.Node.comment)
	case "PullRequestReview":
		is.Reviews.Nodes = append(is.Reviews.Nodes, res.Node.comment)
	case "PullRequestReviewComment":
		t, err := c.threadOf(ctx, is.Node, node)
		if err != nil || t == nil {
			return err
		}
		t.Comments.Nodes = []comment{res.Node.comment}
		is.ReviewThreads.Nodes = append(is.ReviewThreads.Nodes, *t)
	}
	return nil
}

const threadsQuery = `query($id: ID!, $after: String) {
  node(id: $id) { ... on PullRequest {
    reviewThreads(first: 100, after: $after) { pageInfo { hasNextPage endCursor } nodes { isResolved
      comments(first: 100) { nodes { id } } } }
  } }
}`

// threadOf finds the PR's thread that has the comment, or nil: only the
// thread knows if it is resolved.
func (c *client) threadOf(ctx context.Context, pr, comment string) (*reviewThread, error) {
	after := any(nil)
	for range maxPages {
		var res struct {
			Node struct {
				Threads struct {
					Page struct {
						More bool   `json:"hasNextPage"`
						End  string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []reviewThread `json:"nodes"`
				} `json:"reviewThreads"`
			} `json:"node"`
		}
		if err := c.graphql(ctx, threadsQuery, map[string]any{"id": pr, "after": after}, &res); err != nil {
			return nil, err
		}

		for _, t := range res.Node.Threads.Nodes {
			for _, in := range t.Comments.Nodes {
				if in.Node == comment {
					return &t, nil
				}
			}
		}
		if !res.Node.Threads.Page.More {
			break
		}
		after = res.Node.Threads.Page.End
	}
	return nil, nil
}

// involved finds an issue or PR that someone else wrote and that changed
// since then, where the bot is assigned, mentioned or commented, or "". The
// change may be a new label, long after someone asked the bot.
func (c *client) involved(ctx context.Context, since time.Time) (link string, err error) {
	var res struct {
		Search struct {
			Nodes []struct {
				URL string `json:"url"`
			} `json:"nodes"`
		} `json:"search"`
	}
	query := "involves:" + c.login + " -author:" + c.login + " updated:>=" + since.UTC().Format("2006-01-02")
	if err := c.graphql(ctx, `query($q: String!) {
  search(type: ISSUE, query: $q, first: 1) { nodes { ... on Issue { url } ... on PullRequest { url } } }
}`, map[string]any{"q": query}, &res); err != nil {
		return "", err
	}

	if len(res.Search.Nodes) == 0 {
		return "", nil
	}
	return res.Search.Nodes[0].URL, nil
}

// The reactions the bot answers with.
const (
	eyes     = "EYES"     // taken
	rocket   = "ROCKET"   // it has a PR
	confused = "CONFUSED" // it can't
)

// react puts a reaction on an issue or a comment. GitHub keeps one of each
// per user, so twice is fine.
func (c *client) react(ctx context.Context, node, content string) error {
	return c.graphql(ctx, `mutation($id: ID!, $content: ReactionContent!) {
  addReaction(input: {subjectId: $id, content: $content}) { clientMutationId }
}`, map[string]any{"id": node, "content": content}, nil)
}

// comment writes on an issue, with the mark that tells it from a person's.
func (c *client) comment(ctx context.Context, issueNode, text string) error {
	return c.graphql(ctx, `mutation($id: ID!, $body: String!) {
  addComment(input: {subjectId: $id, body: $body}) { clientMutationId }
}`, map[string]any{"id": issueNode, "body": text + "\n\n" + ourapp.ReplyMark}, nil)
}

// reach is what the bot may do in a repo.
type reach struct {
	Assignable bool // issues there can be assigned to it
}

// reaches asks what the bot may do in the repos (owner/name), 50 per call.
// A repo it cannot see is left out.
func (c *client) reaches(ctx context.Context, repos []string) (map[string]reach, error) {
	out := map[string]reach{}
	for chunk := range slices.Chunk(repos, 50) {
		params, fields := []string{"$login: String!"}, []string{}
		vars := map[string]any{"login": c.login}
		for i, r := range chunk {
			owner, name, _ := strings.Cut(r, "/")
			params = append(params, fmt.Sprintf("$o%d: String!, $n%d: String!", i, i))
			fields = append(fields, fmt.Sprintf("r%d: repository(owner: $o%d, name: $n%d) { assignableUsers(query: $login, first: 10) { nodes { login } } }", i, i, i))
			vars[fmt.Sprintf("o%d", i)], vars[fmt.Sprintf("n%d", i)] = owner, name
		}

		var res map[string]*struct {
			Users struct {
				Nodes []actor `json:"nodes"`
			} `json:"assignableUsers"`
		}
		err := c.graphql(ctx, fmt.Sprintf("query(%s) { %s }", strings.Join(params, ", "), strings.Join(fields, " ")), vars, &res)
		if e, ok := errors.AsType[*apiError](err); err != nil && (!ok || e.Kind != "NOT_FOUND") {
			return nil, err
		}
		for i, r := range chunk {
			if got := res[fmt.Sprintf("r%d", i)]; got != nil {
				out[r] = reach{Assignable: slices.ContainsFunc(got.Users.Nodes, func(a actor) bool { return strings.EqualFold(a.Login, c.login) })}
			}
		}
	}
	return out, nil
}
