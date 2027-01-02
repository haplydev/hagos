package phone

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// diffMux has one agent, in dir.
type diffMux struct {
	mux.Plain
	dir string
}

func (m diffMux) Agents() ([]mux.Agent, error) {
	return []mux.Agent{{PaneID: "p1", Cwd: m.dir}}, nil
}

func (m diffMux) Look() (mux.Look, error) {
	return mux.Look{Agents: []mux.Agent{{PaneID: "p1", Cwd: m.dir}}}, nil
}

func TestDiffRoutes(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %s", out)
	}
	var got []DiffComment
	var fail error
	deps := Deps{
		Mux: diffMux{dir: dir},
		Diff: func(mux.Agent, *git.Repo) (*Diff, error) {
			return &Diff{Name: "work", Base: "main", Files: []DiffFile{{Path: "a", Patch: "p"}}}, fail
		},
		Comment: func(_ mux.Agent, _ *git.Repo, c []DiffComment) (string, error) { got = c; return "Sent.", fail },
	}
	ask := func(deps Deps, method, path, body string) (int, string) {
		rec := httptest.NewRecorder()
		New(deps).Mux().ServeHTTP(rec, httptest.NewRequest(method, "/api/agents/"+path, strings.NewReader(body)))
		return rec.Code, strings.TrimSpace(rec.Body.String())
	}

	if code, body := ask(deps, "GET", "p1/diff", ""); code != 200 || body != `{"name":"work","base":"main","files":[{"path":"a","added":0,"deleted":0,"patch":"p"}]}` {
		t.Errorf("diff: %d %s", code, body)
	}
	if code, _ := ask(deps, "GET", "gone/diff", ""); code != 404 {
		t.Errorf("an agent that is gone: %d", code)
	}
	noRepo := deps
	noRepo.Mux = diffMux{dir: t.TempDir()}
	if code, body := ask(noRepo, "GET", "p1/diff", ""); code != 400 || !strings.Contains(body, "not in a git repository") {
		t.Errorf("no repo: %d %s", code, body)
	}

	const one = `{"comments":[{"path":"a","line":2,"code":"x","text":" Why? "}]}`
	if code, body := ask(deps, "POST", "p1/comments", one); code != 200 || body != `{"message":"Sent."}` || len(got) != 1 || got[0].Text != "Why?" {
		t.Errorf("comments: %d %s, got %+v", code, body, got)
	}
	fail = CommentRefusal("it works")
	if code, body := ask(deps, "POST", "p1/comments", one); code != 409 || body != "it works" {
		t.Errorf("refused: %d %s", code, body)
	}
	fail = errors.New("git is gone")
	for _, r := range [][2]string{{"GET", "p1/diff"}, {"POST", "p1/comments"}} {
		if code, body := ask(deps, r[0], r[1], one); code != 502 || body != "git is gone" {
			t.Errorf("%s fails: %d %s", r[1], code, body)
		}
	}
}

// Bad comments never get to the agent.
func TestCleanComments(t *testing.T) {
	ok := DiffComment{Path: "a", Line: 1, Text: "x"}
	with := func(f func(*DiffComment)) []DiffComment { c := ok; f(&c); return []DiffComment{ok, c} }
	many := make([]DiffComment, maxComments+1)

	for want, comments := range map[string][]DiffComment{
		"no comments":        nil,
		"too many":           many,
		"comment 2 is empty": with(func(c *DiffComment) { c.Text = " \n" }),
		"comment 2 is too":   with(func(c *DiffComment) { c.Text = strings.Repeat("å", maxCommentText+1) }),
		"comment 2 is on no": with(func(c *DiffComment) { c.Line = 0 }),
		"is on no line":      with(func(c *DiffComment) { c.Line, c.End = 5, 4 }),
		"2 is on no line":    with(func(c *DiffComment) { c.Path = "" }),
	} {
		if err := cleanComments(comments); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}

	long := with(func(c *DiffComment) { c.Code = strings.Repeat("ø", maxCommentCode+1) })
	if err := cleanComments(long); err != nil || long[1].Code != strings.Repeat("ø", maxCommentCode)+" …" {
		t.Errorf("long code: %v, %s", err, fmt.Sprint(len(long[1].Code)))
	}
}
