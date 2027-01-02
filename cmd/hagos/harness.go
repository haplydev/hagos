package main

import (
	"github.com/haplydev/hagos/internal/harness"
	"github.com/haplydev/hagos/internal/usage"
)

// harnessHooks holds runtime callbacks owned by package main (session log
// reply parsing, folder trust, conversation titles) keyed by harness kind.
type harnessHooks struct {
	logs  func(dir string, subagents bool) []string
	reply func(path, sent string) (logTurn, bool)
	// prompts are the prompts in a session log, for your_messages.
	prompts func(path string) []logPrompt
	// chatLogs finds sessions for a harness with Chat but no reply hook.
	// Other harnesses use logs(dir, false).
	chatLogs func(dir string) []string
	// chat reads the messages in a session log from c.end on, for the
	// phone's Chat tab (chat.go), and returns where it stopped.
	chat  func(path string, c *chatLog) int64
	trust func(primary, worktree string, on bool)
	title func(dir string) string
}

var mainHarnessHooks = map[string]harnessHooks{
	"claude": {
		logs:    usage.JSONLLogs(usage.ClaudeLogDir),
		reply:   logReply,
		prompts: claudeLogPrompts,
		chat:    chatReader(claudeReadLogFrom),
	},
	"codex": {
		chatLogs: codexChatLogs,
		chat:     chatReader(codexReadLogFrom),
	},
	"grok": {
		chatLogs: grokChatLogs,
		chat:     grokReadChat,
	},
	"pi": {
		logs:    usage.JSONLLogs(usage.PiLogDir),
		reply:   logReply,
		prompts: logPrompts,
		chat:    chatReader(readLogFrom),
	},
	"agy": {
		logs:    usage.AgyLogFiles,
		reply:   agyLogReply,
		prompts: agyLogPrompts,
		chat:    chatReader(agyReadLogFrom),
		trust:   agyTrust,
		title:   usage.AgyTitle,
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
