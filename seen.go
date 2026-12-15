package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/mux"
)

// The agents' last replies you have read in the phone app. Herdr turns
// done into idle only when you look at the agent at the desk, and reading
// the screen for the phone leaves it done. So the phone tells the watch
// service which reply it showed (POST /api/agents/{pane}/seen), and gc
// counts that reply as seen too. It is kept by terminal, and only that
// one reply counts: once the agent finishes a newer one, it is unseen
// again.

// seenFile has the replies, {"<terminal id>": "<mux.Agent.Reply>"}.
func seenFile() string { return filepath.Join(config.StateDir(), "seen-replies.json") }

// seenMu: one write at a time in this process. Only the watch service
// writes (its phone app); gc by hand only reads.
var seenMu sync.Mutex

func loadSeen() map[string]string {
	data, err := os.ReadFile(seenFile())
	m := map[string]string{}
	if err != nil || json.Unmarshal(data, &m) != nil {
		return map[string]string{} // none: every done agent stays unseen
	}
	return m
}

// markSeen notes that you read ag's reply. live are the agents there are
// now: the replies of the others are dropped, so the file does not grow.
// With live nil (it could not be asked) none is dropped.
func markSeen(ag mux.Agent, live []mux.Agent) error {
	reply := ag.Reply()
	if reply == "" {
		return nil
	}
	seenMu.Lock()
	defer seenMu.Unlock()
	m := loadSeen()
	if live != nil {
		there := map[string]bool{}
		for _, a := range live {
			there[a.TerminalID] = true
		}
		for term := range m {
			if !there[term] {
				delete(m, term)
			}
		}
	}
	if m[ag.TerminalID] == reply {
		return nil
	}
	m[ag.TerminalID] = reply
	if err := os.MkdirAll(config.StateDir(), 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(m)
	return config.WriteFileAtomic(seenFile(), data, 0o600)
}

// seenOnPhone says if you read ag's current reply in the phone app.
// seen is loadSeen's answer.
func seenOnPhone(ag mux.Agent, seen map[string]string) bool {
	reply := ag.Reply()
	return reply != "" && seen[ag.TerminalID] == reply
}
