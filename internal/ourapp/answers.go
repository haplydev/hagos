package ourapp

import "strings"

// ReplyMark ends every comment Hagos posts. Anyone can write it, so it does
// not prove who did.
const ReplyMark = "<!-- hagos:reply -->"

// What the bot answers when it can't do what someone asks. They are fixed,
// so nobody can make the bot say something else, and an agent may read them.
// A Hagos that does not know a text takes it for one that should not be
// there (Thread), so change none of them: add a new one.
const (
	NotHere        = "I can't work in this repo: it is not set up on the machine that runs me."
	ClosedIssue    = "This issue is closed. Open it again, then ask me in a new comment."
	ClosedPR       = "This PR is merged or closed. Ask me on an issue, or in a new comment when the PR is open again."
	SplitNeedsPR   = "A split opens issues here, and the `autonomy` of this repo does not allow that. It needs `pr`."
	TooLate        = "I could not get to this in a day. Ask me again in a new comment."
	OtherMachine   = "The work on this is on another machine, and no agent runs there. Start one in that worktree, or remove the worktree, and ask me again in a new comment."
	PushNeedsPR    = "The `autonomy` of this repo does not let agents push to this PR. It needs `pr`."
	PushNeedsDraft = "The `autonomy` of this repo does not let agents push to this PR. It needs `draft`."
	Fork           = "This PR comes from a fork, and agents can't push to its branch."
	OthersPR       = "Someone else opened this PR, and agents don't push to other people's PRs."
	OnlyPushers    = "On a PR, I only take requests from people who can push to this repo."
	SplitOnPR      = "I can only split issues. On a PR, tell me what to change."
	NoReviews      = "I don't review PRs. Tell me what to change."
	ResolvedText   = "This thread is resolved, and agents don't read those. Ask me in a new comment on the PR."
	CouldNotStart  = "I could not start on this. The machine that runs me has a notification with the reason. To try again, ask me in a new comment."
)

// The answers of hagos-connect itself, when no hub answers.
const (
	SetUp = "I start agents on your own machine, but I don't know one of yours. Install Hagos from https://hagos.dev, run `hagos connect`, and ask me again in a new comment."
	NoHub = "None of your machines with Hagos took this in 7 days. Look if one is on, run `hagos connect` there, and ask me again in a new comment."
)

// answers are all of them, by the code a hub sends to hagos-connect.
var answers = map[string]string{
	"not-here":         NotHere,
	"closed-issue":     ClosedIssue,
	"closed-pr":        ClosedPR,
	"split-needs-pr":   SplitNeedsPR,
	"too-late":         TooLate,
	"other-machine":    OtherMachine,
	"push-needs-pr":    PushNeedsPR,
	"push-needs-draft": PushNeedsDraft,
	"fork":             Fork,
	"others-pr":        OthersPR,
	"only-pushers":     OnlyPushers,
	"split-on-pr":      SplitOnPR,
	"no-reviews":       NoReviews,
	"resolved":         ResolvedText,
	"could-not-start":  CouldNotStart,
	"set-up":           SetUp,
	"no-hub":           NoHub,
}

// Answer is the text of a code, or "".
func Answer(code string) string { return answers[code] }

// Code is the code of one of the answers, or "" for another text.
func Code(text string) string {
	for code, t := range answers {
		if t == text {
			return code
		}
	}
	return ""
}

// IsAnswer tells whether body is one of the bot's fixed answers, and
// nothing more.
func IsAnswer(body string) bool {
	body = strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	return Code(strings.TrimSpace(strings.TrimSuffix(body, ReplyMark))) != ""
}
