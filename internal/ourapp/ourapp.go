// Package ourapp knows the GitHub Apps of Hagos itself, and keeps what they
// write away from agents. One key works for each App in every repo that has
// it, so a stolen key must not be a way to tell people's agents what to do.
package ourapp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

var logins = []string{"hagos-bot", "hagos-approve"}

// Who is an account as GitHub's GraphQL gives it.
type Who struct {
	Login string `json:"login"`
	Type  string `json:"__typename"` // User, Bot, ...
}

// IsApp tells one of our Apps from a user with the same login: hagos-bot is
// both. nil is a deleted account.
func (w *Who) IsApp() bool {
	if w == nil {
		return false
	}
	login, isApp := strings.CutSuffix(strings.ToLower(w.Login), "[bot]")
	return (isApp || w.Type == "Bot") && slices.Contains(logins, login)
}

// Query runs a GraphQL query on GitHub, and reads its data into out.
type Query func(ctx context.Context, query string, vars map[string]any, out any) error

// ErrGone: a text is not on GitHub any more.
var ErrGone = errors.New("the text is gone from GitHub")

// Missing is an ErrGone for some texts only: their node IDs.
type Missing []string

func (m Missing) Error() string { return ErrGone.Error() + ": " + strings.Join(m, ", ") }

func (m Missing) Is(target error) bool { return target == ErrGone }

// maxPages is the most pages it reads of one list.
const maxPages = 50

type cursor struct {
	More bool   `json:"hasNextPage"`
	End  string `json:"endCursor"`
}

type edits struct {
	Page  cursor `json:"pageInfo"`
	Nodes []struct {
		Editor *Who `json:"editor"`
	} `json:"nodes"`
}

// text is an issue, a PR, a review or a comment.
type text struct {
	ID     string `json:"id"`
	URL    string `json:"url"`
	Body   string `json:"body"`
	Author *Who   `json:"author"`
	Edits  *edits `json:"userContentEdits"` // nil or empty: never edited
}

// where is what Thread gives for the text: never "", which is that all is
// well.
func (t text) where() string { return cmp.Or(t.URL, t.ID, "a text with no link") }

type texts struct {
	Page  cursor `json:"pageInfo"`
	Nodes []text `json:"nodes"`
}

// textFields has all edits, not only the last: words an App put in stay when
// a person edits something else after it.
const textFields = `id url body author { login __typename }
  userContentEdits(first: 20) { pageInfo { hasNextPage endCursor } nodes { editor { login __typename } } }`

const renameFields = `timelineItems(last: 100, itemTypes: [RENAMED_TITLE_EVENT]) {
  nodes { ... on RenamedTitleEvent { actor { login __typename } } } }`

const threadQuery = `query($owner: String!, $name: String!, $number: Int!, $after: String) {
  repository(owner: $owner, name: $name) { issueOrPullRequest(number: $number) {
    __typename
    ... on Issue { ` + textFields + ` ` + renameFields + `
      comments(first: 100, after: $after) { pageInfo { hasNextPage endCursor } nodes { ` + textFields + ` } } }
    ... on PullRequest { ` + textFields + ` ` + renameFields + `
      comments(first: 100, after: $after) { pageInfo { hasNextPage endCursor } nodes { ` + textFields + ` } } }
  } }
}`

const reviewsQuery = `query($id: ID!, $after: String) {
  node(id: $id) { ... on PullRequest {
    reviews(first: 50, after: $after) { pageInfo { hasNextPage endCursor } nodes { ` + textFields + `
      comments(first: 50) { pageInfo { hasNextPage endCursor } nodes { ` + textFields + ` } } } }
  } }
}`

const reviewCommentsQuery = `query($id: ID!, $after: String) {
  node(id: $id) { ... on PullRequestReview {
    comments(first: 100, after: $after) { pageInfo { hasNextPage endCursor } nodes { ` + textFields + ` } }
  } }
}`

// Comment is an interface, and has no url.
const textQuery = `query($id: ID!, $after: String) {
  node(id: $id) { ... on Comment { id author { login __typename }
    userContentEdits(first: 100, after: $after) { pageInfo { hasNextPage endCursor } nodes { editor { login __typename } } }
  } }
}`

// Thread looks at all an agent reads of an issue or a PR: its title and
// text, the comments, and a PR's reviews. It gives the link of the first
// text there that one of our Apps wrote or changed, or "". The Apps' own
// answers (IsAnswer) are fine, and so are the agents' answers in said. must are the node IDs of the texts that must be
// there; else it is Missing, with those that are not.
func Thread(ctx context.Context, ask Query, said Said, owner, name string, number int, must ...string) (string, error) {
	c := checker{ask: ask, said: said, seen: map[string]bool{}}
	pr, after := "", any(nil)
	for page := 0; ; page++ {
		var res struct {
			Repository *struct {
				Thread *struct {
					text
					Type    string `json:"__typename"`
					Renames struct {
						Nodes []struct {
							Actor *Who `json:"actor"`
						} `json:"nodes"`
					} `json:"timelineItems"`
					Comments texts `json:"comments"`
				} `json:"issueOrPullRequest"`
			} `json:"repository"`
		}
		if err := ask(ctx, threadQuery, map[string]any{"owner": owner, "name": name, "number": number, "after": after}, &res); err != nil {
			return "", err
		}
		if res.Repository == nil || res.Repository.Thread == nil {
			return "", ErrGone
		}
		th := res.Repository.Thread

		if page == 0 {
			for _, r := range th.Renames.Nodes {
				if r.Actor.IsApp() {
					return th.where(), nil
				}
			}
			if url, err := c.check(ctx, th.text); url != "" || err != nil {
				return url, err
			}
			if th.Type == "PullRequest" {
				pr = th.ID
			}
		}
		if url, err := c.check(ctx, th.Comments.Nodes...); url != "" || err != nil {
			return url, err
		}
		if !th.Comments.Page.More {
			break
		}
		if page == maxPages {
			return "", errors.New("too many comments to look at")
		}
		after = th.Comments.Page.End
	}

	if pr != "" {
		if url, err := c.reviews(ctx, pr); url != "" || err != nil {
			return url, err
		}
	}
	if gone := slices.DeleteFunc(slices.Clone(must), func(id string) bool { return c.seen[id] }); len(gone) > 0 {
		return "", Missing(gone)
	}
	return "", nil
}

// Text tells whether one of our Apps wrote or edited the issue, PR, review
// or comment with the node ID id, their own answers too.
func Text(ctx context.Context, ask Query, id string) (bool, error) {
	after := any(nil)
	for range maxPages {
		var res struct {
			Node *text `json:"node"`
		}
		if err := ask(ctx, textQuery, map[string]any{"id": id, "after": after}, &res); err != nil {
			return false, err
		}
		if res.Node == nil || res.Node.ID == "" {
			return false, ErrGone
		}
		if res.Node.Author.IsApp() || res.Node.Edits.byApp() {
			return true, nil
		}
		if res.Node.Edits == nil || !res.Node.Edits.Page.More {
			return false, nil
		}
		after = res.Node.Edits.Page.End
	}
	return false, errors.New("too many edits to look at")
}

func (e *edits) byApp() bool {
	if e == nil {
		return false
	}
	for _, n := range e.Nodes {
		if n.Editor.IsApp() {
			return true
		}
	}
	return false
}

type checker struct {
	ask  Query
	said Said
	seen map[string]bool // node IDs
}

// check gives the link of the first text that one of our Apps wrote or
// changed, or "".
func (c *checker) check(ctx context.Context, all ...text) (string, error) {
	for _, t := range all {
		c.seen[t.ID] = true
		switch {
		case t.Author.IsApp() && !IsAnswer(t.Body) && !c.said.Has(t.Body), !t.Author.IsApp() && t.Edits.byApp():
			return t.where(), nil
		case t.Author.IsApp() || t.Edits == nil || !t.Edits.Page.More:
			continue
		}

		changed, err := Text(ctx, c.ask, t.ID)
		if err != nil {
			return "", fmt.Errorf("%s: %w", t.URL, err)
		}
		if changed {
			return t.where(), nil
		}
	}
	return "", nil
}

// reviews checks a PR's reviews, and their comments on lines.
func (c *checker) reviews(ctx context.Context, pr string) (string, error) {
	after := any(nil)
	for range maxPages {
		var res struct {
			Node *struct {
				Reviews struct {
					Page  cursor `json:"pageInfo"`
					Nodes []struct {
						text
						Comments texts `json:"comments"`
					} `json:"nodes"`
				} `json:"reviews"`
			} `json:"node"`
		}
		if err := c.ask(ctx, reviewsQuery, map[string]any{"id": pr, "after": after}, &res); err != nil {
			return "", err
		}
		if res.Node == nil {
			return "", ErrGone
		}

		for _, r := range res.Node.Reviews.Nodes {
			// An approval by our App has no text.
			if r.Author.IsApp() && strings.TrimSpace(r.Body) == "" {
				c.seen[r.ID] = true
			} else if url, err := c.check(ctx, r.text); url != "" || err != nil {
				return url, err
			}
			if url, err := c.check(ctx, r.Comments.Nodes...); url != "" || err != nil {
				return url, err
			}
			if r.Comments.Page.More {
				if url, err := c.reviewComments(ctx, r.ID, r.Comments.Page.End); url != "" || err != nil {
					return url, err
				}
			}
		}
		if !res.Node.Reviews.Page.More {
			return "", nil
		}
		after = res.Node.Reviews.Page.End
	}
	return "", errors.New("too many reviews to look at")
}

// reviewComments checks the comments of one review from after on.
func (c *checker) reviewComments(ctx context.Context, review, after string) (string, error) {
	for range maxPages {
		var res struct {
			Node *struct {
				Comments texts `json:"comments"`
			} `json:"node"`
		}
		if err := c.ask(ctx, reviewCommentsQuery, map[string]any{"id": review, "after": after}, &res); err != nil {
			return "", err
		}
		if res.Node == nil {
			return "", ErrGone
		}
		if url, err := c.check(ctx, res.Node.Comments.Nodes...); url != "" || err != nil {
			return url, err
		}
		if !res.Node.Comments.Page.More {
			return "", nil
		}
		after = res.Node.Comments.Page.End
	}
	return "", errors.New("too many review comments to look at")
}
