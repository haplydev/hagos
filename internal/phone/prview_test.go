package phone

import (
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/mux"
)

func TestAgentPRWait(t *testing.T) {
	wait := &PRSummary{Number: 7, URL: "pr/7", Head: "abc", Wait: &MergeWait{Reason: "Unpushed commits."}}
	rm := New(Deps{
		FindPR:    func(string, string) *PRSummary { t.Error("made another PR lookup"); return nil },
		WaitingPR: func(string, string, string) *PRSummary { return wait },
	})
	for _, pr := range []PRSummary{
		{URL: "pr/7", Head: "abc", Status: "approved"},
		{URL: "pr/7", Head: "abc", Status: "closed"},
		{URL: "pr/7", Head: "abc", Status: "merged"},
		{URL: "pr/7", Head: "def", Status: "open"},
		{URL: "pr/8", Head: "abc", Status: "open"},
	} {
		rm.prs = map[string]prCache{"work": {pr: &pr, checked: time.Now()}}
		got := rm.agentPR("work", "feat", mux.Agent{AgentStatus: "done"}, false)
		if got.Status != pr.Status || (got.Wait != nil) != (pr.Status == "approved") || pr.Wait != nil {
			t.Errorf("watch and cached PR disagreed: got %+v, cache %+v", got, pr)
		}
	}
}

func TestProxyRepoFiles(t *testing.T) {
	const base = "api/agents/p1/pr/file"
	for _, c := range []struct{ in, want string }{
		{ // hagos upload's link, as GitHub renders it
			`<a href="https://github.com/haplydev/hagos/blob/a0a5/feat/after%20one.png?raw=true"><img src="https://github.com/haplydev/hagos/blob/a0a5/feat/after%20one.png?raw=true" alt="after"></a>`,
			`<a href="api/agents/p1/pr/file?path=feat%2Fafter+one.png&amp;ref=a0a5"><img src="api/agents/p1/pr/file?path=feat%2Fafter+one.png&amp;ref=a0a5" alt="after"></a>`,
		},
		{
			`<img src="https://raw.githubusercontent.com/Haplydev/Hagos/main/x.jpg">`,
			`<img src="api/agents/p1/pr/file?path=x.jpg&amp;ref=main">`,
		},
		{`<img src="https://github.com/haplydev/hagos/raw/abc/a.gif">`, `<img src="api/agents/p1/pr/file?path=a.gif&amp;ref=abc">`},
		// Not an image, another repo, or not a file: left alone.
		{`<a href="https://github.com/haplydev/hagos/blob/main/go.mod">`, `<a href="https://github.com/haplydev/hagos/blob/main/go.mod">`},
		{`<img src="https://github.com/other/repo/blob/abc/a.png?raw=true">`, `<img src="https://github.com/other/repo/blob/abc/a.png?raw=true">`},
		{`<a href="https://github.com/haplydev/hagos/pull/26">`, `<a href="https://github.com/haplydev/hagos/pull/26">`},
		{`<img src="https://private-user-images.githubusercontent.com/1/2.png?jwt=x">`, `<img src="https://private-user-images.githubusercontent.com/1/2.png?jwt=x">`},
	} {
		if got := ProxyRepoFiles(c.in, "haplydev/hagos", base); got != c.want {
			t.Errorf("ProxyRepoFiles(%s)\n got %s\nwant %s", c.in, got, c.want)
		}
	}
}
