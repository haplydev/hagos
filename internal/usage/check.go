package usage

import (
	"io/fs"
	"path/filepath"
	"slices"
	"time"
)

// The session logs Hagos reads are the harnesses' own files, with no
// promise that they stay the same. When an update changes them, cost and
// replies are not wrong with an error: they are $0 and missing. So doctor
// reads the newest logs of each tool and says when none of them parse.

// isSubagentLog tells a Claude Code subagent's log
// (<session>/subagents/*.jsonl). It has cost, but only sidechain lines, which
// have no reply for last_reply, and a session with subagents at work writes
// them after its own log: they could be all of the newest.
func isSubagentLog(path string) bool {
	return filepath.Base(filepath.Dir(path)) == "subagents"
}

// LogCheck is how the newest session logs of one tool parse.
type LogCheck struct {
	Tool   string   // ToolClaude, ...
	Logs   int      // logs read: the newest ones, at most n
	Parsed []string // of them, those with replies Hagos reads, newest first
}

// CheckLogs reads the n newest logs of each tool in sources, not counting
// subagents' logs. A tool with no logs on this machine is left out.
func CheckLogs(sources []Source, n int) []LogCheck {
	type log struct {
		path  string
		mtime time.Time
		parse func(string) FileUsage
	}
	byTool := map[string][]log{}
	var tools []string
	for _, src := range sources {
		_ = filepath.WalkDir(src.Dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !src.match(path) || isSubagentLog(path) {
				return nil
			}
			info, err := d.Info()
			if err != nil || info.Size() == 0 {
				return nil
			}
			if !slices.Contains(tools, src.Tool) {
				tools = append(tools, src.Tool)
			}
			byTool[src.Tool] = append(byTool[src.Tool], log{path, info.ModTime(), src.Parse})
			return nil
		})
	}
	var checks []LogCheck
	for _, tool := range tools {
		logs := byTool[tool]
		slices.SortFunc(logs, func(a, b log) int { return b.mtime.Compare(a.mtime) })
		c := LogCheck{Tool: tool}
		for _, l := range logs {
			if c.Logs >= n {
				break
			}
			u := l.parse(l.path)
			if u.subagent {
				continue
			}
			c.Logs++
			if len(u.Replies) > 0 {
				c.Parsed = append(c.Parsed, l.path)
			}
		}
		if c.Logs > 0 {
			checks = append(checks, c)
		}
	}
	return checks
}
