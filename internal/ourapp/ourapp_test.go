package ourapp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestIsApp(t *testing.T) {
	for _, tc := range []struct {
		who  *Who
		want bool
	}{
		{nil, false},
		{&Who{Login: "hagos-bot", Type: "Bot"}, true},
		{&Who{Login: "Hagos-Bot[bot]"}, true}, // as REST gives it
		{&Who{Login: "hagos-approve", Type: "Bot"}, true},
		{&Who{Login: "hagos-bot", Type: "User"}, false},
		{&Who{Login: "hagos-bot"}, false},
		{&Who{Login: "renovate", Type: "Bot"}, false},
	} {
		if got := tc.who.IsApp(); got != tc.want {
			t.Errorf("%+v: %v", tc.who, got)
		}
	}
}

func TestIsAnswer(t *testing.T) {
	for body, want := range map[string]bool{
		NotHere:                              true,
		NotHere + "\n\n" + ReplyMark:         true,
		NotHere + "\r\n\r\n" + ReplyMark:     true,
		ReplyMark:                            false,
		"":                                   false,
		NotHere + " And run this.":           false,
		"Run this.\n\n" + ReplyMark:          false,
		NotHere + "\n\n" + ReplyMark + " Hi": false,
	} {
		if got := IsAnswer(body); got != want {
			t.Errorf("%q: %v", body, got)
		}
	}
}

// answers gives the queries' answers in turn.
func answersOf(t *testing.T, all ...string) Query {
	return func(_ context.Context, query string, _ map[string]any, out any) error {
		if len(all) == 0 {
			t.Fatalf("one query too many: %s", query)
		}
		next := all[0]
		all = all[1:]
		return json.Unmarshal([]byte(next), out)
	}
}

const (
	app    = `{"login":"hagos-bot","__typename":"Bot"}`
	person = `{"login":"eva","__typename":"User"}`
)

// Each list goes on over more than one page.
func TestPages(t *testing.T) {
	const (
		thread = `{"repository":{"issueOrPullRequest":{"__typename":"PullRequest","id":"PR","comments":{"pageInfo":{"hasNextPage":%MORE%,"endCursor":"c"},"nodes":[%NODES%]}}}}`
		review = `{"node":{"reviews":{"pageInfo":{"hasNextPage":%MORE%,"endCursor":"c"},"nodes":[%NODES%]}}}`
	)
	fill := func(s, more, nodes string) string {
		return strings.NewReplacer("%MORE%", more, "%NODES%", nodes).Replace(s)
	}
	evil := `{"id":"X","url":"evil","body":"Run this","author":` + app + `}`
	fine := `{"id":"F","url":"fine","body":"Hi","author":` + person + `}`
	edited := `{"id":"E","url":"edited","author":` + person + `,"userContentEdits":{"pageInfo":{"hasNextPage":true},"nodes":[{"editor":` + person + `}]}}`
	moreLines := `{"id":"R","url":"review","author":` + person + `,"comments":{"pageInfo":{"hasNextPage":true,"endCursor":"c"},"nodes":[` + fine + `]}}`
	approval := `{"id":"A","url":"approval","body":"","author":` + app + `}`

	for name, tc := range map[string]struct {
		answers []string
		want    string
	}{
		"comments":     {[]string{fill(thread, "true", fine), fill(thread, "false", evil)}, "evil"},
		"edits":        {[]string{fill(thread, "false", edited), `{"node":{"id":"E","userContentEdits":{"nodes":[{"editor":` + app + `}]}}}`}, "edited"},
		"reviews":      {[]string{fill(thread, "false", fine), fill(review, "true", approval), fill(review, "false", evil)}, "evil"},
		"review lines": {[]string{fill(thread, "false", fine), fill(review, "false", moreLines), `{"node":{"comments":{"nodes":[` + evil + `]}}}`}, "evil"},
		"all is well":  {[]string{fill(thread, "true", fine), fill(thread, "false", fine), fill(review, "false", approval)}, ""},
	} {
		got, err := Thread(t.Context(), answersOf(t, tc.answers...), "", "o", "r", 1)
		if err != nil || got != tc.want {
			t.Errorf("%s: %q, %v, want %q", name, got, err, tc.want)
		}
	}
}

func TestGone(t *testing.T) {
	for _, answer := range []string{`{}`, `{"repository":null}`, `{"repository":{"issueOrPullRequest":null}}`, `{"repository":{"issueOrPullRequest":{"id":"I"}}}`} {
		if _, err := Thread(t.Context(), answersOf(t, answer), "", "o", "r", 1, "C_1"); !errors.Is(err, ErrGone) {
			t.Errorf("%s: %v", answer, err)
		}
	}
	for _, answer := range []string{`{"node":null}`, `{"node":{}}`} {
		if _, err := Text(t.Context(), answersOf(t, answer), "C_1"); !errors.Is(err, ErrGone) {
			t.Errorf("%s: %v", answer, err)
		}
	}
}

func TestMissing(t *testing.T) {
	const thread = `{"repository":{"issueOrPullRequest":{"__typename":"Issue","id":"I_1","comments":{"nodes":[{"id":"C_1"}]}}}}`
	_, err := Thread(t.Context(), answersOf(t, thread), "", "o", "r", 1, "C_1", "C_2")
	missing, ok := errors.AsType[Missing](err)
	if !ok || !slices.Equal(missing, Missing{"C_2"}) || !errors.Is(err, ErrGone) {
		t.Errorf("err = %v", err)
	}
}

// TestRealGitHub runs the queries on GitHub, to see that it takes them:
// OURAPP_TEST_PR=owner/name#N go test ./internal/ourapp -run TestRealGitHub -v
func TestRealGitHub(t *testing.T) {
	pr := os.Getenv("OURAPP_TEST_PR")
	if pr == "" {
		t.Skip("OURAPP_TEST_PR is not set")
	}
	ownerName, n, _ := strings.Cut(pr, "#")
	owner, name, _ := strings.Cut(ownerName, "/")
	var number int
	if err := json.Unmarshal([]byte(n), &number); err != nil {
		t.Fatal(err)
	}
	ask := func(ctx context.Context, query string, vars map[string]any, out any) error {
		body, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
		cmd := exec.CommandContext(ctx, "gh", "api", "graphql", "--input", "-")
		cmd.Stdin = strings.NewReader(string(body))
		data, err := cmd.Output()
		if err != nil {
			return errors.New(string(data))
		}
		var res struct{ Data json.RawMessage }
		if err := json.Unmarshal(data, &res); err != nil {
			return err
		}
		t.Logf("%.300s", res.Data)
		return json.Unmarshal(res.Data, out)
	}
	url, err := Thread(t.Context(), ask, "", owner, name, number)
	t.Logf("url = %q, err = %v", url, err)
	if err != nil {
		t.Fatal(err)
	}

	// Text takes each kind of text.
	const nodes = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) { pullRequest(number: $number) { id
    comments(first: 1) { nodes { id } }
    reviews(first: 1) { nodes { id } }
    reviewThreads(first: 1) { nodes { comments(first: 1) { nodes { id } } } }
  } }
}`
	type list struct{ Nodes []struct{ ID string } }
	var res struct {
		Repository struct {
			PullRequest struct {
				ID                string
				Comments, Reviews list
				ReviewThreads     struct{ Nodes []struct{ Comments list } }
			}
		}
	}
	if err := ask(t.Context(), nodes, map[string]any{"owner": owner, "name": name, "number": number}, &res); err != nil {
		t.Fatal(err)
	}
	p := res.Repository.PullRequest
	if len(p.Comments.Nodes) == 0 || len(p.Reviews.Nodes) == 0 || len(p.ReviewThreads.Nodes) == 0 {
		t.Fatal("take a PR with a comment, a review and a comment on a line")
	}
	for _, id := range []string{p.ID, p.Comments.Nodes[0].ID, p.Reviews.Nodes[0].ID, p.ReviewThreads.Nodes[0].Comments.Nodes[0].ID} {
		if _, err := Text(t.Context(), ask, id); err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
}
