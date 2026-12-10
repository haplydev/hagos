package main

import (
	"slices"
	"strings"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// On a machine a pool made, nobody sits at the agent: one that was told to
// ship and stops before its work is pushed waits for nobody, and the machine stays up for it. The
// node marks such an agent stuck, with its last words, and the hub's
// notification says "is stuck: why" instead of "is done", so you see at
// once that it needs you and why.

// askedToShip tells whether the task prompt of the worktree at path told
// its agent to ship (auto_ship, with its -c and --ship, under autonomy).
// One that was not ends with commits that are not pushed, and that is the
// normal end, not a stop.
func (a *app) askedToShip(path string) bool {
	r, err := git.Find(path)
	if err != nil {
		return false
	}
	return a.cfgFor(r).ShipCommand() != ""
}

// stuckWhyMax is how much of the agent's last reply the notification gets.
const stuckWhyMax = 200

// stuckReason is why the done agent of kind in the worktree at path is
// stuck, or "" when its work is pushed: the branch is on origin, with all
// its commits, and nothing is left uncommitted. review is the mark of
// reviewer sessions (reviewMark), whose replies are not the agent's.
func stuckReason(kind, path, review string) string {
	branch, err := git.Run(path, "branch", "--show-current")
	if err != nil || branch == "" {
		return "" // not a branch Hagos made
	}
	if _, err := git.Run(path, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch); err == nil &&
		unpushed(path, branch) == 0 {
		if status, err := git.Run(path, "status", "--porcelain", "--untracked-files=no"); err == nil && status == "" {
			return ""
		}
	}
	why := "it stopped before its work was pushed"
	if r := latestReply(kind, path, review); r != nil {
		why = config.FirstNonEmpty(lastParagraph(r.Text), why)
	}
	return config.Truncate(oneLine(why), stuckWhyMax)
}

// lastParagraph is the last paragraph of text that is not empty: an agent
// ends with what it needs or asks.
func lastParagraph(text string) string {
	parts := strings.Split(strings.TrimSpace(text), "\n\n")
	for _, part := range slices.Backward(parts) {
		if p := strings.TrimSpace(part); p != "" {
			return p
		}
	}
	return ""
}

// oneLine is s on one line.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
