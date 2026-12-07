package main

import (
	"errors"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/git"
	"github.com/hanse/agentctl/internal/sent"
)

// Under plan_gate (config.PlanGateOn) the task prompt asks the agent to
// write its plan to planFile and wait for a go-ahead. info -o json gives
// the plan, so a plugin (autopilot) can judge it, and the watch says "has
// a plan ready" instead of "is done" when the agent waits on it.

// planFile is where the agent writes its plan, relative to the worktree.
const planFile = ".agentctl/plan.md"

const (
	planTextMax = 64 << 10 // bytes of the plan info -o json gives
	planTailMax = 512      // bytes read from the end of a longer plan, for its last line
)

// infoPlan is the plan in `agentctl info -o json`.
type infoPlan struct {
	Text      string    `json:"text"`
	Truncated bool      `json:"truncated,omitempty"` // Text is only the first planTextMax bytes
	At        time.Time `json:"at"`                  // when the agent last wrote it
	// Confidence is N of the last line "confidence: N/5", 1 to 5; 0 when
	// the last line is not that.
	Confidence int `json:"confidence"`
	// Ready is true while the agent waits for an answer to the plan: it
	// is newer than the last commit, and no prompt came after it.
	Ready bool `json:"ready"`
}

// confidenceLine is the last line of a plan: "confidence: 4/5", also with
// markdown around it ("**Confidence:** 4/5", "- confidence: 4 / 5").
var confidenceLine = regexp.MustCompile(`(?i)^[\s*_>#-]*confidence[\s*_]*:[\s*_]*([1-5])\s*/\s*5\b`)

// planConfidence is N of the last line that is not empty, or 0.
func planConfidence(text string) int {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	m := confidenceLine.FindStringSubmatch(strings.TrimSpace(lines[len(lines)-1]))
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// planConfidenceText is the confidence for people: "4/5", or "not given".
func planConfidenceText(n int) string {
	if n == 0 {
		return "not given"
	}
	return strconv.Itoa(n) + "/5"
}

// readPlan reads worktree's plan, or nil when there is none. The worktree
// is the agent's, so the plan must be a file of its own: not a link (to
// .env, say) whose text info would hand on.
func readPlan(worktree string) *infoPlan {
	var p *infoPlan
	_ = git.InRoot(worktree, func(root *os.Root) error {
		info, err := root.Lstat(planFile)
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		f, err := root.Open(planFile)
		if err != nil {
			return err
		}
		defer f.Close()
		if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
			return errors.New("the plan changed")
		}
		head, err := io.ReadAll(io.LimitReader(f, planTextMax))
		if err != nil {
			return err
		}
		p = &infoPlan{At: info.ModTime(), Truncated: info.Size() > planTextMax}
		text := strings.ToValidUTF8(string(head), "") // also a character the cut split
		if p.Truncated {
			tail := make([]byte, planTailMax)
			n, _ := f.ReadAt(tail, max(info.Size()-planTailMax, planTextMax))
			p.Confidence = planConfidence(string(tail[:n]))
		} else {
			p.Confidence = planConfidence(text)
		}
		p.Text = strings.TrimSpace(text)
		return nil
	})
	return p
}

// planWaits tells whether the agent of worktree waits for an answer to
// the plan it wrote at `at`: no commit since, and no prompt since, neither
// one agentctl sent (sent.jsonl) nor one in the agent's session logs. A
// harness whose logs agentctl does not read (Codex) only has sent.jsonl,
// so what you type there is not seen. review is reviewMark: a reviewer's
// session in the same folder does not count.
func planWaits(kind, worktree, review string, at time.Time) bool {
	if out, err := git.Run(worktree, "log", "-1", "--format=%ct", "HEAD"); err == nil {
		if sec, err := strconv.ParseInt(out, 10, 64); err == nil && sec >= at.Unix() {
			return false
		}
	}
	// sent.jsonl has seconds: a prompt in the same second counts as after.
	if last := sent.Last(worktree); !last.IsZero() && !last.Before(at.Truncate(time.Second)) {
		return false
	}
	hooks := hooksFor(kind)
	if hooks.logs == nil || hooks.prompts == nil {
		return true
	}
	for _, path := range newestLogs(hooks.logs(worktree, false), at) {
		ps := hooks.prompts(path)
		if len(ps) == 0 || isReviewerSession(ps[0].text, review, worktree) {
			continue
		}
		for _, p := range ps {
			if p.at.After(at) && typedText(p.text) != "" {
				return false
			}
		}
	}
	return true
}

// planReady tells whether the agent of worktree stopped on a plan that
// waits for an answer (see planWaits). It only stats a file when there is
// no plan, so it is cheap for work without plan_gate. With a plan it reads
// the repo's config, for its review prompt (as info does): the watch's
// own config does not have the repo's [prompts].
func planReady(kind, worktree string) bool {
	var at time.Time
	_ = git.InRoot(worktree, func(root *os.Root) error {
		if info, err := root.Lstat(planFile); err == nil && info.Mode().IsRegular() {
			at = info.ModTime()
		}
		return nil
	})
	if at.IsZero() {
		return false
	}
	cfg := config.Default()
	if r, err := git.Find(worktree); err == nil {
		if c, err := config.Load(r); err == nil {
			cfg = c
		}
	}
	return planWaits(kind, worktree, reviewMark(cfg), at)
}
