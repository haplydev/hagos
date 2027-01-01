package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/ourapp"
)

// pull adds an open PR by who on the branch fix-list, from before the bot
// watched. You can push to the repo.
func (f *fake) pull(n int, who string) *issue {
	f.pushers = append(f.pushers, "hanse")
	pr := f.issue(n)
	pr.Type, pr.Node, pr.Branch, pr.Author = "PullRequest", fmt.Sprintf("PR_%d", n), "fix-list", &actor{who}
	pr.URL = fmt.Sprintf("https://github.com/hanse/app/pull/%d", n)
	return pr
}

func (f *fake) saysOnLine(n, id int, who, body string, resolved bool) {
	pr := f.issues[fmt.Sprintf("hanse/app#%d", n)]
	th := reviewThread{Resolved: resolved}
	th.Comments.Nodes = []comment{{Node: fmt.Sprintf("RC_%d", id), ID: fmt.Sprint(id),
		URL: fmt.Sprintf("%s#discussion_r%d", pr.URL, id), Body: body, CreatedAt: f.now, Author: &actor{who}}}
	pr.ReviewThreads.Nodes = append(pr.ReviewThreads.Nodes, th)
	f.touched(n)
}

const prWorktree = `[{"name":"fix-list","repo":"app","pane":"w1:p2","github":"hanse/app","is_worktree":true,"branch":"fix-list","task":{"kind":"prompt"},"pr":{"number":20,"state":"open"}}]`

func TestMentionOnAPRStartsWorkOnItsBranch(t *testing.T) {
	f := newFake(t)
	f.pull(20, "hanse").Body = "This makes @my-bot work"
	f.first(botConfig)

	f.says(20, 77, "hanse", "@my-bot fix the test")
	starts, notes, _ := f.round(botConfig)
	if len(starts) != 1 || len(notes) != 0 {
		t.Fatalf("starts = %+v, notes = %+v", starts, notes)
	}
	s := starts[0]
	if s.Branch != "fix-list" || s.Base != "origin/fix-list" || !s.Ship || s.Repo != "app" || s.Labels["bot"] != "hanse/app#20" {
		t.Errorf("start = %+v", s)
	}
	f.wantPosts("EYES C_77")

	r := resolveStart(t, s)
	if r.Task != "" || r.Title != "PR #20 Crash on empty list" || !strings.Contains(r.Context, "@my-bot fix the test") {
		t.Errorf("resolved = %+v", r)
	}
	for _, want := range []string{"https://github.com/hanse/app/pull/20", "First run `hagos feedback`", "git pull --ff-only origin", "{context_file}"} {
		if !strings.Contains(r.Prompt, want) {
			t.Errorf("no %q in the prompt:\n%s", want, r.Prompt)
		}
	}
}

func TestPRWorkWithoutShipDoesNotPush(t *testing.T) {
	const cfg = `{"login": "my-bot", "ship": false}`
	f := newFake(t)
	f.autonomy = "local"
	f.pull(20, "hanse")
	f.first(cfg)

	f.says(20, 77, "hanse", "@my-bot fix the test")
	starts, _, _ := f.round(cfg)
	if len(starts) != 1 || starts[0].Ship {
		t.Fatalf("starts = %+v", starts)
	}
	if p := resolveStart(t, starts[0]).Prompt; strings.Contains(p, "hagos feedback") || !strings.Contains(p, "do not push") {
		t.Errorf("prompt = %s", p)
	}
}

func TestMentionOnABotsPR(t *testing.T) {
	f := newFake(t)
	pr := f.pull(20, "renovate")
	pr.AuthorKind = &actorKind{"Bot"}
	f.first(botConfig)

	f.says(20, 77, "hanse", "@my-bot fix the build")
	if starts, _, _ := f.round(botConfig); len(starts) != 1 {
		t.Errorf("starts = %+v, posts = %q", starts, f.posts)
	}
}

func TestMentionInAReview(t *testing.T) {
	f := newFake(t)
	pr := f.pull(20, "hanse")
	f.first(botConfig)

	pr.Reviews.Nodes = []comment{{Node: "R_5", ID: "5", Body: "@my-bot see below", CreatedAt: f.now, Author: &actor{"hanse"}}}
	f.saysOnLine(20, 6, "hanse", "@my-bot rename this", false)
	starts, _, _ := f.round(botConfig)
	if len(starts) != 1 {
		t.Fatalf("starts = %+v", starts)
	}
	f.wantPosts("EYES R_5", "EYES RC_6")
	if c := resolveStart(t, starts[0]).Context; !strings.Contains(c, "see below") || !strings.Contains(c, "rename this") {
		t.Errorf("context = %s", c)
	}
}

func TestPRsAgentGetsTheCommentAsFeedback(t *testing.T) {
	for name, list := range map[string]string{
		"by the PR":                       prWorktree,
		"by the branch":                   strings.Replace(prWorktree, `,"pr":{"number":20,"state":"open"}`, "", 1),
		"after an older PR on the branch": strings.Replace(prWorktree, `"number":20,"state":"open"`, `"number":19,"state":"merged"`, 1),
		"on a fleet machine":              strings.Replace(prWorktree, `"pane"`, `"machine":"vm-1","pane"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.pull(20, "hanse")
			f.list = list
			f.first(botConfig)

			f.feedErr = errors.New("hagos feedback: a reviewer is running in fix-list")
			f.says(20, 77, "hanse", "@my-bot fix the test")
			if starts, _, log := f.round(botConfig); len(starts) != 0 || !strings.Contains(log, "a reviewer is running") {
				t.Fatalf("starts = %+v, log = %s", starts, log)
			}
			f.wantPosts()

			f.feedErr = nil
			for range 2 {
				f.now = f.now.Add(time.Minute)
				f.round(botConfig)
			}
			want := "app/fix-list"
			if strings.Contains(list, "vm-1") {
				want += "@vm-1"
			}
			if !slices.Equal(f.fed, []string{want}) || len(f.prompts) != 0 {
				t.Errorf("fed = %q, prompts = %q", f.fed, f.prompts)
			}
			f.wantPosts("EYES C_77")
		})
	}
}

func TestPRWorktreeWithoutAnAgentGetsANewOne(t *testing.T) {
	f := newFake(t)
	f.pull(20, "hanse")
	f.list = strings.Replace(prWorktree, `"pane":"w1:p2",`, "", 1)
	f.first(botConfig)

	f.says(20, 77, "hanse", "@my-bot fix the test")
	starts, _, _ := f.round(botConfig)
	if len(starts) != 1 || starts[0].Branch != "fix-list" || len(f.fed) != 0 {
		t.Fatalf("starts = %+v, fed = %q", starts, f.fed)
	}

	// The list still shows no agent while it starts.
	f.now = f.now.Add(time.Minute)
	f.says(20, 78, "hanse", "@my-bot and the docs")
	if starts, _, log := f.round(botConfig); len(starts) != 0 || !strings.Contains(log, "is starting") {
		t.Errorf("starts = %+v, log = %s", starts, log)
	}
}

// onVM is a row of prWorktree on vm-1, with other fields set or left out.
func onVM(changes ...string) string {
	row := strings.Trim(prWorktree, "[]")
	return strings.NewReplacer(append(changes, `"name"`, `"machine":"vm-1","name"`)...).Replace(row)
}

// The same branch may have a worktree on more machines.
func TestBestWorktreeOfAPR(t *testing.T) {
	const pane, pr = `"pane":"w1:p2",`, `,"pr":{"number":20,"state":"open"}`
	const off = `"offline":true,`
	here := strings.Trim(prWorktree, "[]")
	hereStopped := strings.Replace(here, pane, "", 1)
	for name, c := range map[string]struct {
		rows []string
		fed  string // "" for a new agent here
	}{
		"both run":                          {[]string{here, onVM()}, "app/fix-list"},
		"stopped there":                     {[]string{here, onVM(pane, "")}, "app/fix-list"},
		"offline there":                     {[]string{here, onVM(pane, pane+off)}, "app/fix-list"},
		"stopped here":                      {[]string{hereStopped, onVM()}, "app/fix-list@vm-1"},
		"stopped here, offline there":       {[]string{hereStopped, onVM(pane, pane+off)}, "app/fix-list@vm-1"},
		"stopped on both":                   {[]string{hereStopped, onVM(pane, "")}, ""},
		"stopped here, offline and stopped": {[]string{hereStopped, onVM(pane, off)}, ""},
		// The PR's number finds only vm-1, and the branch both.
		"here, but its PR is not known yet": {[]string{strings.Replace(here, pr, "", 1), onVM(pane, "")}, "app/fix-list"},
		"stopped on both, and the same":     {[]string{strings.Replace(hereStopped, pr, "", 1), onVM(pane, "")}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.pull(20, "hanse")
			f.list = "[" + strings.Join(c.rows, ",") + "]"
			f.first(botConfig)

			f.says(20, 77, "hanse", "@my-bot fix the test")
			starts, _, log := f.round(botConfig)
			if got := strings.Join(f.fed, " "); got != c.fed || (len(starts) == 1) != (c.fed == "") {
				t.Errorf("fed = %q, want %q; starts = %+v, log = %s", got, c.fed, starts, log)
			}
		})
	}
}

// A worktree on another machine may have work that is not pushed, so no agent
// starts here. The machine's name stays out of the comment.
func TestStoppedWorkOnAnotherMachineIsRefused(t *testing.T) {
	for n, list := range map[int]string{
		20: "[" + onVM(`"pane":"w1:p2",`, "") + "]",
		12: `[{"name":"gh-12-crash","machine":"vm-1","github":"hanse/app","is_worktree":true,"task":{"kind":"github","id":"#12"}}]`,
	} {
		f := newFake(t)
		f.pull(20, "hanse")
		f.issue(12)
		f.list = list
		f.first(botConfig)

		// The agent may be on its way.
		f.says(n, 77, "hanse", "@my-bot fix the test")
		if starts, _, log := f.round(botConfig); len(starts) != 0 || !strings.Contains(log, "may be starting") {
			t.Fatalf("#%d: starts = %+v, log = %s", n, starts, log)
		}
		f.wantPosts()

		f.now = f.now.Add(starting)
		starts, _, _ := f.round(botConfig)
		if len(starts)+len(f.fed)+len(f.prompts) != 0 || len(f.posts) != 2 || f.posts[0] != "CONFUSED C_77" ||
			!strings.Contains(f.posts[1], "no agent runs there") || strings.Contains(f.posts[1], "vm-1") {
			t.Errorf("#%d: starts = %+v, fed = %q, prompts = %q, posts = %q", n, starts, f.fed, f.prompts, f.posts)
		}
	}
}

// An assignment has no text for hagos prompt, so nothing would fail there.
func TestAssignmentWaitsForAMachineThatIsOff(t *testing.T) {
	const row = `[{"name":"gh-12-crash","machine":"vm-1","offline":true,"github":"hanse/app","is_worktree":true,"task":{"kind":"github","id":"#12"}}]`
	f := newFake(t)
	f.issue(12)
	f.list = row
	f.first(botConfig)

	f.assigns(12, "hanse")
	if starts, _, log := f.round(botConfig); len(starts) != 0 || !strings.Contains(log, "its machine does not answer") {
		t.Fatalf("starts = %+v, log = %s", starts, log)
	}
	f.wantPosts()

	// It answers, and the worktree is gone.
	f.list = "[]"
	f.now = f.now.Add(time.Minute)
	if starts, _, log := f.round(botConfig); len(starts) != 1 {
		t.Errorf("starts = %+v, log = %s", starts, log)
	}
}

// When a machine of the fleet can't say what it has, a start could be a
// second agent on the branch.
func TestPRWaitsWhileTheWorkIsNotKnown(t *testing.T) {
	f := newFake(t)
	f.pull(20, "hanse")
	f.list = "not JSON"
	f.first(botConfig)

	f.says(20, 77, "hanse", "@my-bot fix the test")
	if starts, _, log, err := f.roundErr(botConfig); err == nil || len(starts) != 0 || !strings.Contains(log, "does not say if there is work") {
		t.Fatalf("starts = %+v, err = %v, log = %s", starts, err, log)
	}
	f.wantPosts()

	f.now = f.now.Add(25 * time.Hour)
	_, _, _, _ = f.roundErr(botConfig)
	if len(f.posts) != 2 || !strings.Contains(f.posts[1], "in a day") {
		t.Errorf("posts = %q", f.posts)
	}
}

func TestPRBranchInTheQueueWaits(t *testing.T) {
	f := newFake(t)
	f.pull(20, "hanse")
	f.queue = `[{"id":4,"task":"Fix the failing CI","primary":"/r/app","args":["-b","fix-list","--base","origin/fix-list"]}]`
	f.first(botConfig)

	f.says(20, 77, "hanse", "@my-bot fix the test")
	if starts, _, log := f.round(botConfig); len(starts) != 0 || !strings.Contains(log, "in the queue") {
		t.Errorf("starts = %+v, log = %s", starts, log)
	}
}

func TestPRRefusals(t *testing.T) {
	const allow = `{"login": "my-bot", "allow": ["alice"]}`
	for _, c := range []struct {
		name, autonomy, who, body string
		change                    func(*issue)
		want                      string
	}{
		{"someone else's PR", "pr", "hanse", "@my-bot fix", func(pr *issue) { pr.Author = &actor{"alice"} }, "other people's PRs"},
		{"a deleted account's PR", "pr", "hanse", "@my-bot fix", func(pr *issue) { pr.Author = nil }, "other people's PRs"},
		{"a fork", "pr", "hanse", "@my-bot fix", func(pr *issue) { pr.Fork = true }, "from a fork"},
		{"merged", "pr", "hanse", "@my-bot fix", func(pr *issue) { pr.State = "MERGED" }, "merged or closed"},
		{"in allow, but cannot push", "pr", "alice", "@my-bot fix", nil, "people who can push"},
		{"split", "pr", "hanse", "@my-bot split", nil, "only split issues"},
		{"review", "pr", "hanse", "@my-bot review.", nil, "don't review PRs"},
		{"a ready PR under draft", "draft", "hanse", "@my-bot fix", nil, "needs `pr`"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			f.autonomy = c.autonomy
			pr := f.pull(20, "hanse")
			if c.change != nil {
				c.change(pr)
			}
			f.first(allow)

			f.says(20, 77, c.who, c.body)
			starts, _, _ := f.round(allow)
			if len(starts) != 0 || len(f.posts) != 2 || f.posts[0] != "CONFUSED C_77" ||
				!strings.HasPrefix(f.posts[1], "comment PR_20: ") || !strings.Contains(f.posts[1], c.want) || !strings.HasSuffix(f.posts[1], ourapp.ReplyMark) {
				t.Errorf("starts = %+v, posts = %q", starts, f.posts)
			}
		})
	}
}

func TestDraftPRUnderDraft(t *testing.T) {
	f := newFake(t)
	f.autonomy = "draft"
	f.pull(20, "hanse").Draft = true
	f.first(botConfig)

	f.says(20, 77, "hanse", "@my-bot fix")
	if starts, _, _ := f.round(botConfig); len(starts) != 1 {
		t.Errorf("starts = %+v, posts = %q", starts, f.posts)
	}
}

// Of two people who ask at once, one may not: the other's ask still starts.
func TestOnePRAskOfTwoIsRefused(t *testing.T) {
	const cfg = `{"login": "my-bot", "allow": ["alice"]}`
	f := newFake(t)
	f.pull(20, "hanse")
	f.first(cfg)

	f.says(20, 77, "alice", "@my-bot drop the check")
	f.says(20, 78, "hanse", "@my-bot fix the test")
	starts, _, _ := f.round(cfg)
	if len(starts) != 1 {
		t.Fatalf("starts = %+v, posts = %q", starts, f.posts)
	}
	if c := resolveStart(t, starts[0]).Context; strings.Contains(c, "drop the check") || !strings.Contains(c, "fix the test") {
		t.Errorf("context = %s", c)
	}
}

func TestStrangerOnAPRGetsNoAnswer(t *testing.T) {
	f := newFake(t)
	f.pull(20, "hanse")
	f.first(botConfig)

	f.says(20, 77, "mallory", "@my-bot fix")
	if starts, notes, _ := f.round(botConfig); len(starts)+len(notes) != 0 {
		t.Errorf("starts = %+v, notes = %+v", starts, notes)
	}
	f.wantPosts()
}

// hagos feedback leaves out resolved threads, so 👀 would be a lie.
func TestMentionInAResolvedThread(t *testing.T) {
	f := newFake(t)
	f.pull(20, "hanse")
	f.list = prWorktree
	f.first(botConfig)

	f.saysOnLine(20, 6, "hanse", "@my-bot rename this", true)
	f.round(botConfig)
	if len(f.fed) != 0 || len(f.posts) != 2 || f.posts[0] != "CONFUSED RC_6" || !strings.Contains(f.posts[1], "thread is resolved") {
		t.Errorf("fed = %q, posts = %q", f.fed, f.posts)
	}
}

func TestPREvents(t *testing.T) {
	f := newFake(t)
	f.pull(20, "hanse")
	f.first(botConfig)
	f.says(20, 77, "hanse", "@my-bot fix")
	if starts, _, _ := f.round(botConfig); len(starts) != 1 {
		t.Fatalf("starts = %+v", starts)
	}
	f.posts = nil

	// The PR was there before the agent, so it is no news.
	for _, typ := range []string{"pr", "done", "done"} {
		if err := f.event(`{"type":"` + typ + `",` + ourSplit + `}`); err != nil {
			t.Fatal(err)
		}
		if typ == "pr" {
			f.wantPosts()
		}
	}
	f.wantPosts("ROCKET C_77")
}
