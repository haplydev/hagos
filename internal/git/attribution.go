package git

import (
	"bytes"
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// Model attribution: the lines agents put in commit messages and PR text to
// say a model or tool wrote them ("Co-Authored-By: Claude <noreply@
// anthropic.com>", "🤖 Generated with Claude Code", a session link). Hagos
// keeps them out of what it ships.

// It removes only the tools' own forms, never a person: "Signed-off-by:
// Claude Martin <claude.martin@example.org>" and "Co-authored-by: Jane
// <jane@anthropic.com>" stay, and so does a body line that talks about a
// tool ("Built with the OpenAI SDK").

// toolName is the whole name of a coding model or agent, as tools sign with
// it: "Claude", "Claude Opus 5.5", "Codex", "GPT-5.1", "Cursor Agent".
const toolName = `(claude( code)?|claude (opus|sonnet|haiku|fable)( [\w.-]+)?|(openai )?codex( cli)?|chatgpt|gpt-\d[\w.-]*|gemini( cli| code assist)?|(github )?copilot|cursor( agent)?|aider|devin|jules|antigravity|grok( build)?|opencode|windsurf)`

// toolOnly is a trailer name that is only a tool's name, maybe with the
// model after it ("Claude Code (claude-opus-5-5)", "Claude:claude-opus").
var toolOnly = regexp.MustCompile(`(?i)^` + toolName + `(\s*[:(].*)?$`)

// botEmail is an address only a tool commits with.
var botEmail = regexp.MustCompile(`(?i)^(noreply@anthropic\.com|claude@anthropic\.com|noreply@openai\.com|codex@openai\.com|cursoragent@cursor\.com|aider@aider\.chat|(\d+\+)?(copilot|claude\[bot\]|devin-ai-integration\[bot\]|google-labs-jules\[bot\]|gemini-code-assist\[bot\]|chatgpt-codex-connector\[bot\]|copilot-swe-agent\[bot\]|cursor\[bot\])@users\.noreply\.github\.com)$`)

// byTrailer is a git trailer such as Co-Authored-By:, Signed-off-by:,
// Generated-by: or Assisted-by:, split in name and email.
var byTrailer = regexp.MustCompile(`(?i)^\s*[a-z][a-z0-9-]*-by\s*:\s*([^<]*?)\s*(<([^>]*)>)?\s*$`)

// madeWith is a line that is only "Generated with Claude Code", "Committed
// by Claude" and the like, maybe after an emoji or a bullet, with the tool
// as a Markdown link or with a note in brackets after it.
var madeWith = regexp.MustCompile(`(?i)^[\W_]*(co-?authored|authored|generated|created|made|written|built|committed|produced|assisted|coded)\s+(with|by|using|via)\s+\[?` + toolName + `\]?(\(\S*\))?(\s*\(.*\))?[.!]?\s*$`)

// sessionLink is a line with only a link to the agent's session, maybe
// after a short label.
var sessionLink = regexp.MustCompile(`(?i)^[\w \t-]{0,40}:?\s*<?https?://(claude\.ai/code|chatgpt\.com/codex)\S*\s*$`)

// personal tells whether a trailer's email is a person's: a private GitHub
// address that is not a bot's, or one that is not empty, not another noreply
// address and not at a tool's own domain.
func personal(email string) bool {
	e := strings.ToLower(email)
	// The tools' own GitHub addresses are in botEmail, checked first.
	if strings.HasSuffix(e, "@users.noreply.github.com") && !strings.Contains(e, "[bot]") {
		return true
	}
	if e == "" || strings.Contains(e, "noreply") {
		return false
	}
	for _, d := range []string{"@anthropic.com", "@openai.com", "@cursor.com", "@aider.chat"} {
		if strings.HasSuffix(e, d) {
			return false
		}
	}
	return true
}

// attribution tells whether line is a model attribution line.
func attribution(line string) bool {
	if sessionLink.MatchString(line) || madeWith.MatchString(line) {
		return true
	}
	m := byTrailer.FindStringSubmatch(line)
	if m == nil {
		return false
	}
	name, email := m[1], m[3]
	return botEmail.MatchString(email) || (toolOnly.MatchString(name) && !personal(email))
}

// StripAttribution removes model attribution lines from text. With subject,
// text is a commit message and its first line stays whatever it says. Text
// with nothing to remove comes back as it is; else blank lines left in a row
// become one, and trailing ones go.
func StripAttribution(text string, subject bool) string {
	lines := strings.Split(text, "\n")
	kept := make([]string, 0, len(lines))
	removed := false
	for i, l := range lines {
		if (i > 0 || !subject) && attribution(l) {
			removed = true
			continue
		}
		kept = append(kept, l)
	}
	if !removed {
		return text
	}
	out := kept[:0]
	for _, l := range kept {
		if strings.TrimSpace(l) == "" && (len(out) == 0 || strings.TrimSpace(out[len(out)-1]) == "") {
			continue
		}
		out = append(out, l)
	}
	s := strings.TrimRight(strings.Join(out, "\n"), " \t\n")
	if subject || strings.HasSuffix(text, "\n") {
		s += "\n"
	}
	return s
}

// rawCommit is a commit as git cat-file gives it.
type rawCommit struct {
	tree, author, committer, encoding string
	signed                            bool
	message                           string
}

func parseCommit(data []byte) (rawCommit, error) {
	var c rawCommit
	head, msg, ok := bytes.Cut(data, []byte("\n\n"))
	if !ok {
		head = bytes.TrimSuffix(data, []byte("\n"))
	}
	c.message = string(msg)
	for l := range strings.SplitSeq(string(head), "\n") {
		key, val, _ := strings.Cut(l, " ")
		switch key {
		case "tree":
			c.tree = val
		case "author":
			c.author = val
		case "committer":
			c.committer = val
		case "encoding":
			c.encoding = val
		case "gpgsig", "gpgsig-sha256":
			c.signed = true
		}
	}
	if c.tree == "" || c.author == "" || c.committer == "" {
		return c, fmt.Errorf("could not read the commit: %q", head)
	}
	return c, nil
}

// identEnv turns "Name <email> 1700000000 +0100" into GIT_<who>_NAME,
// _EMAIL and _DATE, so a commit made again keeps who made it and when.
func identEnv(who, ident string) ([]string, error) {
	lt := strings.LastIndex(ident, " <")
	gt := strings.LastIndex(ident, "> ")
	if lt < 0 || gt < lt {
		return nil, fmt.Errorf("could not read %q", ident)
	}
	return []string{
		"GIT_" + who + "_NAME=" + ident[:lt],
		"GIT_" + who + "_EMAIL=" + ident[lt+2:gt],
		"GIT_" + who + "_DATE=" + ident[gt+2:],
	}, nil
}

// CleanAttribution takes model attribution lines (see StripAttribution) out
// of the messages of the commits on branch that are past base and not on a
// remote yet, so the push needs no force. Commits after one it changes are
// made again on top of it, with the same tree, author, committer and dates
// (and signed again when they were signed); the files do not change. The
// branch moves only when nobody moved it meanwhile. It returns the new hash
// of each commit made again, by old hash, and how many messages changed
// (fewer: a commit after a changed one is made again with its own message).
// With dry, it changes nothing and the new hashes are "".
func CleanAttribution(dir, branch, base string, dry bool) (moved map[string]string, cleaned int, err error) {
	ref := "refs/heads/" + branch
	old, err := Run(dir, "rev-parse", "--verify", ref)
	if err != nil {
		return nil, 0, err
	}
	list, err := Run(dir, "rev-list", "--reverse", "--topo-order", "--parents", old, "--not", base, "--remotes")
	if err != nil || list == "" {
		return nil, 0, err
	}
	moved = map[string]string{}
	for l := range strings.SplitSeq(list, "\n") {
		f := strings.Fields(l)
		sha, parents := f[0], f[1:]
		reparent := false
		for i, p := range parents {
			if n, ok := moved[p]; ok {
				parents[i], reparent = n, true
			}
		}
		data, err := exec.Command("git", "-C", dir, "cat-file", "commit", sha).Output()
		if err != nil {
			return nil, 0, fmt.Errorf("git cat-file commit %s: %w", sha, err)
		}
		c, err := parseCommit(data)
		if err != nil {
			return nil, 0, fmt.Errorf("%s: %w", sha, err)
		}
		msg := StripAttribution(c.message, true)
		if msg == c.message && !reparent {
			continue
		}
		if msg != c.message {
			cleaned++
		}
		if dry {
			moved[sha] = ""
			continue
		}
		n, err := commitAgain(dir, c, msg, parents)
		if err != nil {
			return nil, 0, fmt.Errorf("could not take the model lines out of commit %.7s: %w", sha, err)
		}
		moved[sha] = n
	}
	if dry || len(moved) == 0 {
		return moved, cleaned, nil
	}
	if _, err := Run(dir, "update-ref", "-m", "hagos: no model attribution in commit messages", ref, moved[old], old); err != nil {
		return nil, 0, fmt.Errorf("%s changed while hagos cleaned its commit messages; run it again: %w", branch, err)
	}
	return moved, cleaned, nil
}

// commitAgain makes c again with msg and parents.
func commitAgain(dir string, c rawCommit, msg string, parents []string) (string, error) {
	args := []string{"-C", dir}
	if c.encoding != "" {
		args = append(args, "-c", "i18n.commitEncoding="+c.encoding)
	}
	args = append(args, "commit-tree", c.tree)
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	if c.signed {
		args = append(args, "-S")
	} else {
		args = append(args, "--no-gpg-sign")
	}
	env := os.Environ()
	for _, who := range []struct{ name, ident string }{{"AUTHOR", c.author}, {"COMMITTER", c.committer}} {
		e, err := identEnv(who.name, who.ident)
		if err != nil {
			return "", err
		}
		env = append(env, e...)
	}
	cmd := exec.Command("git", args...)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(msg)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git commit-tree: %s", cmp.Or(strings.TrimSpace(stderr.String()), err.Error()))
	}
	return strings.TrimSpace(string(out)), nil
}
