package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStripAttribution(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"claude trailer",
			"Fix the list\n\nWhy it changed.\n\nCo-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>\n",
			"Fix the list\n\nWhy it changed.\n"},
		{"generated with and trailer",
			"Fix\n\nBody.\n\n🤖 Generated with [Claude Code](https://claude.com/claude-code)\n\nCo-authored-by: Claude <noreply@anthropic.com>\n",
			"Fix\n\nBody.\n"},
		{"committed by",
			"Fix\n\nCommitted by Claude\n", "Fix\n"},
		{"grok build",
			"Fix\n\nBody.\n\nGenerated with Grok Build\nCo-authored-by: Grok <noreply@x.ai>\n",
			"Fix\n\nBody.\n"},
		{"other tools",
			"Fix\n\nBody.\n\nCo-authored-by: Codex <codex@openai.com>\nGenerated-by: Gemini\nAssisted-by: GPT-5.1\nCo-authored-by: Cursor Agent <cursoragent@cursor.com>\nCo-authored-by: Copilot <1+Copilot@users.noreply.github.com>\nCo-Authored-By: Claude Code (claude-opus-5-5)\nAssisted-by: Claude:claude-opus-5-5\nCo-authored-by: claude[bot] <2+claude[bot]@users.noreply.github.com>\n\nGenerated with Claude Code (https://claude.ai/code)\n",
			"Fix\n\nBody.\n"},
		{"session link",
			"Fix\n\nBody.\n\nhttps://claude.ai/code/session_01ABC\n", "Fix\n\nBody.\n"},
		{"people stay",
			"Fix\n\nBody.\n\nCo-authored-by: Kari Nordmann <kari@example.com>\nCo-Authored-By: Claude <noreply@anthropic.com>\nCo-authored-by: Devin Smith <devin@example.com>\nCo-authored-by: devin-ai-integration[bot] <1+devin-ai-integration[bot]@users.noreply.github.com>\nCo-authored-by: Jules Verne <jules@example.com>\nSigned-off-by: Ola <ola@example.com>\n",
			"Fix\n\nBody.\n\nCo-authored-by: Kari Nordmann <kari@example.com>\nCo-authored-by: Devin Smith <devin@example.com>\nCo-authored-by: Jules Verne <jules@example.com>\nSigned-off-by: Ola <ola@example.com>\n"},
		{"text about the tools stays",
			"Claude Code: generated with care\n\nThe Codex harness now reads its config.\nGenerated files are skipped by Claude reviews.\n- Built with the OpenAI Responses API\nWritten in Codex's config format\nGenerated with Claude, the tests now pass.\n",
			"Claude Code: generated with care\n\nThe Codex harness now reads its config.\nGenerated files are skipped by Claude reviews.\n- Built with the OpenAI Responses API\nWritten in Codex's config format\nGenerated with Claude, the tests now pass.\n"},
		{"people named like a tool or at its company stay",
			"Fix\n\nSigned-off-by: Claude Martin <claude.martin@example.org>\nSigned-off-by: Claude <claude@example.org>\nCo-authored-by: Jane Doe <jane@anthropic.com>\nReviewed-by: Sam <sam@openai.com>\nCo-authored-by: Devin <12345+devin@users.noreply.github.com>\nCo-authored-by: Claude <678+claude@users.noreply.github.com>\n",
			"Fix\n\nSigned-off-by: Claude Martin <claude.martin@example.org>\nSigned-off-by: Claude <claude@example.org>\nCo-authored-by: Jane Doe <jane@anthropic.com>\nReviewed-by: Sam <sam@openai.com>\nCo-authored-by: Devin <12345+devin@users.noreply.github.com>\nCo-authored-by: Claude <678+claude@users.noreply.github.com>\n"},
		{"nothing to remove keeps blank lines", "Fix\n\n\nBody.", "Fix\n\n\nBody."},
		{"empty", "", ""},
	} {
		if got := StripAttribution(c.in, true); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
	// A PR body has no subject line: the first line goes too.
	if got := StripAttribution("🤖 Generated with Claude Code\n\nBody.", false); got != "Body." {
		t.Errorf("PR body: %q", got)
	}
	if got := StripAttribution("Body.\n\n🤖 Generated with [Claude Code](https://claude.com/claude-code)", false); got != "Body." {
		t.Errorf("PR body: %q", got)
	}
}

func TestCleanAttribution(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "c")
	t.Setenv("GIT_COMMITTER_EMAIL", "c@c")
	root := t.TempDir()
	origin, a := filepath.Join(root, "origin.git"), filepath.Join(root, "a")
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := Run(dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	n := 0
	commit := func(msg string) {
		t.Helper()
		n++
		if err := os.WriteFile(filepath.Join(a, "f.txt"), []byte(strings.Repeat("x", n)), 0o644); err != nil {
			t.Fatal(err)
		}
		run(a, "add", ".")
		run(a, "commit", "--quiet", "--author", "Ann <ann@example.com>", "--date", "2026-01-02T03:04:05+01:00", "-m", msg)
	}
	const dirty = "\n\nCo-Authored-By: Claude <noreply@anthropic.com>"
	run(root, "init", "--quiet", "--bare", "-b", "main", origin)
	run(root, "clone", "--quiet", origin, a)
	commit("base")
	run(a, "push", "--quiet", "origin", "main")
	run(a, "switch", "--quiet", "-c", "you/x")
	commit("pushed" + dirty)
	run(a, "push", "--quiet", "origin", "you/x")
	pushed := run(a, "rev-parse", "HEAD")
	commit("clean before")
	cleanBefore := run(a, "rev-parse", "HEAD")
	commit("first" + dirty)
	commit("after")
	commit("second\n\nBody.\n\n🤖 Generated with [Claude Code](https://claude.com/claude-code)" + dirty)
	base := run(a, "merge-base", "HEAD", "origin/main")
	head := run(a, "rev-parse", "HEAD")
	tree := run(a, "rev-parse", "HEAD^{tree}")
	before := run(a, "log", "-4", "--format=%an <%ae> %ad|%cn %cd")

	moved, cleaned, err := CleanAttribution(a, "you/x", base, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(moved) != 3 || cleaned != 2 || run(a, "rev-parse", "HEAD") != head {
		t.Fatalf("dry run: %v, HEAD %s", moved, run(a, "rev-parse", "HEAD"))
	}

	moved, cleaned, err = CleanAttribution(a, "you/x", base, false)
	if err != nil {
		t.Fatal(err)
	}
	// "after" is made again on top of "first", but its message is the same.
	if len(moved) != 3 || cleaned != 2 || moved[head] != run(a, "rev-parse", "HEAD") {
		t.Fatalf("moved %v", moved)
	}
	if got := run(a, "log", "--format=%B", base+".."+pushed); !strings.Contains(got, "Co-Authored-By") {
		t.Errorf("a pushed commit changed: %q", got)
	}
	if got := run(a, "log", "--format=%B", pushed+"..HEAD"); strings.Contains(got, "Claude") {
		t.Errorf("model lines left: %q", got)
	}
	if got := run(a, "log", "-1", "--format=%B"); got != "second\n\nBody." {
		t.Errorf("message %q", got)
	}
	if run(a, "rev-parse", "HEAD~3") != cleanBefore {
		t.Error("a clean commit before the first dirty one was made again")
	}
	if run(a, "rev-parse", "HEAD^{tree}") != tree || run(a, "status", "--porcelain") != "" {
		t.Error("the files changed")
	}
	if after := run(a, "log", "-4", "--format=%an <%ae> %ad|%cn %cd"); after != before {
		t.Errorf("who and when changed:\n%s\n%s", before, after)
	}
	// The push needs no force.
	run(a, "push", "--quiet", "origin", "you/x")

	// Twice: nothing left to do.
	if moved, _, err := CleanAttribution(a, "you/x", base, false); err != nil || len(moved) != 0 {
		t.Errorf("second run: %v %v", moved, err)
	}
}

// A merge on the branch (main merged in to fix a conflict) keeps both
// parents.
func TestCleanAttributionMerge(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	a := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		out, err := Run(a, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(a, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		run("add", ".")
	}
	run("init", "--quiet", "-b", "main")
	write("base")
	run("commit", "--quiet", "-m", "base")
	base := run("rev-parse", "HEAD")
	run("switch", "--quiet", "-c", "you/x")
	write("x")
	run("commit", "--quiet", "-m", "x\n\nCo-authored-by: Claude <noreply@anthropic.com>")
	run("switch", "--quiet", "main")
	write("y")
	run("commit", "--quiet", "-m", "y")
	mainTip := run("rev-parse", "HEAD")
	run("switch", "--quiet", "you/x")
	run("merge", "--quiet", "--no-edit", "main")

	moved, _, err := CleanAttribution(a, "you/x", base, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(moved) != 2 {
		t.Fatalf("moved %v", moved)
	}
	parents := strings.Fields(run("log", "-1", "--format=%P"))
	if len(parents) != 2 || parents[1] != mainTip {
		t.Errorf("merge parents %v", parents)
	}
	if got := run("log", "-1", "--format=%B", parents[0]); got != "x" {
		t.Errorf("message %q", got)
	}
}

// When the branch cannot move (another git holds it), it stays as it was
// and the error says to run again.
func TestCleanAttributionBranchLocked(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	a := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		out, err := Run(a, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	run("init", "--quiet", "-b", "main")
	run("commit", "--quiet", "--allow-empty", "-m", "base")
	base := run("rev-parse", "HEAD")
	run("switch", "--quiet", "-c", "x")
	run("commit", "--quiet", "--allow-empty", "-m", "x\n\nCo-authored-by: Claude <noreply@anthropic.com>")
	head := run("rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(a, ".git", "refs", "heads", "x.lock"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := CleanAttribution(a, "x", base, false)
	if err == nil || !strings.Contains(err.Error(), "run it again") {
		t.Errorf("err = %v", err)
	}
	if run("rev-parse", "HEAD") != head {
		t.Error("the branch moved")
	}
}

// A signed commit is signed again.
func TestCleanAttributionSigned(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("no ssh-keygen")
	}
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	cfg := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(cfg, []byte("[gpg]\n\tformat = ssh\n[user]\n\tsigningkey = "+key+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	a := filepath.Join(dir, "a")
	run := func(args ...string) string {
		t.Helper()
		out, err := Run(a, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if err := os.Mkdir(a, 0o755); err != nil {
		t.Fatal(err)
	}
	run("init", "--quiet", "-b", "main")
	run("commit", "--quiet", "--allow-empty", "-m", "base")
	base := run("rev-parse", "HEAD")
	run("commit", "--quiet", "--allow-empty", "-S", "-m", "x\n\nCo-authored-by: Claude <noreply@anthropic.com>")
	run("commit", "--quiet", "--allow-empty", "-m", "unsigned")
	if _, _, err := CleanAttribution(a, "main", base, false); err != nil {
		t.Fatal(err)
	}
	if got := run("cat-file", "commit", "HEAD~1"); !strings.Contains(got, "gpgsig") || strings.Contains(got, "Claude") {
		t.Errorf("not signed again, or still says Claude:\n%s", got)
	}
	if got := run("cat-file", "commit", "HEAD"); strings.Contains(got, "gpgsig") {
		t.Errorf("an unsigned commit got signed:\n%s", got)
	}
}
