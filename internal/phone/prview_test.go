package phone

import "testing"

func TestProxyRepoFiles(t *testing.T) {
	const base = "api/agents/p1/pr/file"
	for _, c := range []struct{ in, want string }{
		{ // agentctl upload's link, as GitHub renders it
			`<a href="https://github.com/hanse/agentctl/blob/a0a5/feat/after%20one.png?raw=true"><img src="https://github.com/hanse/agentctl/blob/a0a5/feat/after%20one.png?raw=true" alt="after"></a>`,
			`<a href="api/agents/p1/pr/file?path=feat%2Fafter+one.png&amp;ref=a0a5"><img src="api/agents/p1/pr/file?path=feat%2Fafter+one.png&amp;ref=a0a5" alt="after"></a>`,
		},
		{
			`<img src="https://raw.githubusercontent.com/Hanse/AgentCtl/main/x.jpg">`,
			`<img src="api/agents/p1/pr/file?path=x.jpg&amp;ref=main">`,
		},
		{`<img src="https://github.com/hanse/agentctl/raw/abc/a.gif">`, `<img src="api/agents/p1/pr/file?path=a.gif&amp;ref=abc">`},
		// Not an image, another repo, or not a file: left alone.
		{`<a href="https://github.com/hanse/agentctl/blob/main/go.mod">`, `<a href="https://github.com/hanse/agentctl/blob/main/go.mod">`},
		{`<img src="https://github.com/other/repo/blob/abc/a.png?raw=true">`, `<img src="https://github.com/other/repo/blob/abc/a.png?raw=true">`},
		{`<a href="https://github.com/hanse/agentctl/pull/26">`, `<a href="https://github.com/hanse/agentctl/pull/26">`},
		{`<img src="https://private-user-images.githubusercontent.com/1/2.png?jwt=x">`, `<img src="https://private-user-images.githubusercontent.com/1/2.png?jwt=x">`},
	} {
		if got := ProxyRepoFiles(c.in, "hanse/agentctl", base); got != c.want {
			t.Errorf("ProxyRepoFiles(%s)\n got %s\nwant %s", c.in, got, c.want)
		}
	}
}
