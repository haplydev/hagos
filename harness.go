package main

import (
	"github.com/hanse/agentctl/internal/harness"
	"github.com/hanse/agentctl/internal/usage"
)

// harnessHooks holds runtime callbacks owned by package main (session log
// reply parsing, folder trust, conversation titles) keyed by harness kind.
type harnessHooks struct {
	logs  func(dir string, subagents bool) []string
	reply func(path, sent string) (logTurn, bool)
	trust func(primary, worktree string, on bool)
	title func(dir string) string
}

var mainHarnessHooks = map[string]harnessHooks{
	"claude": {
		logs:  usage.JSONLLogs(usage.ClaudeLogDir),
		reply: logReply,
	},
	"pi": {
		logs:  usage.JSONLLogs(usage.PiLogDir),
		reply: logReply,
	},
	"agy": {
		logs:  usage.AgyLogFiles,
		reply: agyLogReply,
		trust: agyTrust,
		title: usage.AgyTitle,
	},
}

func hooksFor(s string) harnessHooks {
	return mainHarnessHooks[harness.Kind(s)]
}

// trustOff takes a worktree out of every harness's trusted folders.
func trustOff(primary, worktree string) {
	for _, hooks := range mainHarnessHooks {
		if hooks.trust != nil {
			hooks.trust(primary, worktree, false)
		}
	}
}
