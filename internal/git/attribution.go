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

// aiTool matches the name or address of a coding model or agent. Names that
// people have too (Devin, Jules) count only in the bots' own form.
var aiTool = regexp.MustCompile(`(?i)\b(claude|anthropic|codex|openai|chatgpt|gpt-?\d[\w.-]*|gemini|copilot|cursor ?agent|cursor\.com|aider|devin-ai\S*|devin\.ai|google-labs-jules\S*|antigravity|opencode|windsurf)\b`)

// byTrailer is a git trailer such as Co-Authored-By:, Signed-off-by:,
// Generated-by: or Assisted-by:.
var byTrailer = regexp.MustCompile(`(?i)^\s*[a-z][a-z0-9-]*-by\s*:`)

// madeWith is a line that starts (after an emoji or a bullet) with
// "Generated with", "Committed by", "Co-authored with" and the like.
var madeWith = regexp.MustCompile(`(?i)^[\W_]*(co-?authored|authored|generated|created|made|written|built|committed|produced|assisted|coded)\s+(with|by|using|via|in)\b`)

// sessionLink is a line with only a link to the agent's session, maybe
// after a short label.
var sessionLink = regexp.MustCompile(`(?i)^[\w \t-]{0,40}:?\s*<?https?://(claude\.ai/code|chatgpt\.com/codex)\S*\s*$`)

// attribution tells whether line is a model attribution line.
func attribution(line string) bool {
	switch {
	case sessionLink.MatchString(line):
		return true
	case byTrailer.MatchString(line), madeWith.MatchString(line):
		return aiTool.MatchString(line)
	}
	return false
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
// of each commit made again, by old hash. With dry, it changes nothing and
// the new hashes are "".
func CleanAttribution(dir, branch, base string, dry bool) (map[string]string, error) {
	ref := "refs/heads/" + branch
	old, err := Run(dir, "rev-parse", "--verify", ref)
	if err != nil {
		return nil, err
	}
	list, err := Run(dir, "rev-list", "--reverse", "--topo-order", "--parents", old, "--not", base, "--remotes")
	if err != nil || list == "" {
		return nil, err
	}
	moved := map[string]string{}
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
			return nil, fmt.Errorf("git cat-file commit %s: %w", sha, err)
		}
		c, err := parseCommit(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", sha, err)
		}
		msg := StripAttribution(c.message, true)
		if msg == c.message && !reparent {
			continue
		}
		if dry {
			moved[sha] = ""
			continue
		}
		n, err := commitAgain(dir, c, msg, parents)
		if err != nil {
			return nil, fmt.Errorf("could not take the model lines out of commit %.7s: %w", sha, err)
		}
		moved[sha] = n
	}
	if dry || len(moved) == 0 {
		return moved, nil
	}
	if _, err := Run(dir, "update-ref", "-m", "hagos: no model attribution in commit messages", ref, moved[old], old); err != nil {
		return nil, fmt.Errorf("%s changed while hagos cleaned its commit messages; run it again: %w", branch, err)
	}
	return moved, nil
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
