package usage

import (
	"io/fs"
	"path/filepath"
	"slices"
	"time"
)

// The session logs agentctl reads are the harnesses' own files, with no
// promise that they stay the same. When an update changes them, cost and
// replies are not wrong with an error: they are $0 and missing. So doctor
// reads the newest logs of each tool and says when none of them parse.

// LogCheck is how the newest session logs of one tool parse.
type LogCheck struct {
	Tool   string   // ToolClaude, ...
	Logs   int      // logs read: the newest ones, at most n
	Parsed []string // of them, those with replies agentctl reads, newest first
}

// CheckLogs reads the n newest logs of each tool in sources. A tool with no
// logs on this machine is left out.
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
			if err != nil || d.IsDir() || !src.match(path) {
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
		c := LogCheck{Tool: tool, Logs: min(n, len(logs))}
		for _, l := range logs[:c.Logs] {
			if len(l.parse(l.path).Replies) > 0 {
				c.Parsed = append(c.Parsed, l.path)
			}
		}
		checks = append(checks, c)
	}
	return checks
}
