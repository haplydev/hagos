package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/phone"
)

// What a branch changed, as the phone app's Diff page shows it: the files
// with git's patches, and the review's findings with the lines they are
// about. hagos fanout gives the same change to agents as an example.

const (
	diffTimeout  = 30 * time.Second
	diffFileMax  = 512 << 10 // bytes of one file's patch the app gets
	diffTotalMax = 4 << 20   // bytes of all patches together
	diffReadMax  = 64 << 20  // bytes to read from git before it is stopped
)

// worktreeDiff is the change in dir since base, with what is not committed
// yet: new files too, but not skip (Hagos' own files).
func worktreeDiff(dir, base string, skip []string) (string, error) {
	out, _, err := diffSince(dir, base, skip, 0)
	return out, err
}

// diffSince runs git diff with flags on the change in dir since base, as
// worktreeDiff. With limit, it stops git after that many bytes, and cut is
// true.
//
// It adds the new files to a copy of the worktree's index, so the index
// stays as it is, and git hashes only the files that changed. What git
// hashes goes to the temp folder too, not to the repo.
func diffSince(dir, base string, skip []string, limit int64, flags ...string) (out string, cut bool, err error) {
	tmp, err := os.MkdirTemp("", "hagos-diff-")
	if err != nil {
		return "", false, err
	}
	defer os.RemoveAll(tmp)
	index, objects := filepath.Join(tmp, "index"), filepath.Join(tmp, "objects")
	if err := os.Mkdir(objects, 0o700); err != nil {
		return "", false, err
	}
	repoObjects, err := git.Run(dir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return "", false, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), diffTimeout)
	defer cancel()
	gitOut := func(limit int64, args ...string) (string, bool, error) {
		// Your own git config may change how a diff looks. A program reads
		// this one, so it is always the same.
		fixed := []string{"-C", dir, "-c", "core.quotePath=false", "-c", "diff.suppressBlankEmpty=false"}
		cmd := exec.CommandContext(ctx, "git", append(fixed, args...)...)
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+index,
			"GIT_OBJECT_DIRECTORY="+objects, "GIT_ALTERNATE_OBJECT_DIRECTORIES="+alternatePath(repoObjects))
		out, cut, err := outputUpTo(cmd, limit)
		if ctx.Err() != nil {
			return "", false, fmt.Errorf("git took more than %s to read the change in %s; is there a big folder that git does not ignore?", diffTimeout, config.Tilde(dir))
		}
		if err != nil {
			return "", false, fmt.Errorf("git %s in %s: %w", args[0], config.Tilde(dir), err)
		}
		return out, cut, nil
	}

	if err := git.CopyIndex(dir, index); err != nil { // no index yet: start from HEAD
		if _, _, err := gitOut(0, "read-tree", "HEAD"); err != nil {
			return "", false, err
		}
	}
	if _, _, err := gitOut(0, "add", "-A"); err != nil {
		return "", false, err
	}

	args := []string{"diff", "--cached", "--no-color", "--no-ext-diff", "--no-textconv",
		"--src-prefix=a/", "--dst-prefix=b/", "--submodule=short", "--no-relative"}
	args = append(append(args, flags...), base, "--", ".")
	for _, f := range skip {
		args = append(args, ":(exclude,literal)"+f)
	}
	return gitOut(limit, args...)
}

// outputUpTo runs cmd and gives its stdout. With limit, it stops cmd once it
// has written more than that.
func outputUpTo(cmd *exec.Cmd, limit int64) (out string, cut bool, err error) {
	stdout := &cappedBuffer{limit: limit}
	var stderr strings.Builder
	cmd.Stdout, cmd.Stderr = stdout, &stderr
	cmd.WaitDelay = time.Second // a filter that git started may hold them open

	err = cmd.Run()
	if stdout.full {
		return stdout.data.String(), true, nil
	}
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		return "", false, errors.New(cmp.Or(line, err.Error()))
	}
	return stdout.data.String(), false, nil
}

// cappedBuffer takes up to limit bytes (0: all). Then it gives an error, which
// closes the pipe of the command that writes to it. The buffer is not
// embedded: io.Copy would use its ReadFrom, which knows no limit.
type cappedBuffer struct {
	data  bytes.Buffer
	limit int64
	full  bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if left := b.limit - int64(b.data.Len()); b.limit > 0 && int64(len(p)) > left {
		b.full = true
		n, _ := b.data.Write(p[:left])
		return n, io.ErrShortWrite
	}
	return b.data.Write(p)
}

// alternatePath is path for GIT_ALTERNATE_OBJECT_DIRECTORIES, a list with
// ":" between the paths. git takes one with a ":" in quotes.
func alternatePath(path string) string {
	if !strings.ContainsAny(path, `:"`) {
		return path
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(path) + `"`
}

// agentDiff is the change on t's branch for the Diff page.
func agentDiff(t *target) (*phone.Diff, error) {
	base := reviewBase(t)
	if base == "HEAD" {
		if _, err := git.Run(t.path, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err != nil {
			return nil, errors.New("the repo has no commits yet, so there is nothing to compare with")
		}
	}

	skip := append(ownFiles(t.cfg), ".hagos", ".agentctl")
	out, cut, err := diffSince(t.path, base, skip, diffReadMax, "--numstat", "-p", "-z")
	if err != nil {
		return nil, err
	}
	files, err := parseDiff(out, cut)
	if err != nil {
		return nil, err
	}
	leaveOutBig(files)
	return &phone.Diff{Name: filepath.Base(t.path), Base: baseBranch(t), Files: files, Review: reviewOnDiff(t)}, nil
}

// parseDiff reads what git diff --numstat -p -z writes: a record for each
// file, with its counts and names, an empty one, and then the patches of the
// files in the same order. cut is true when the end is missing.
func parseDiff(out string, cut bool) ([]phone.DiffFile, error) {
	files := []phone.DiffFile{}
	if out == "" {
		return files, nil
	}
	unreadable := errors.New("git gave a diff that Hagos cannot read")

	rest := out
	next := func() (string, bool) {
		record, after, ok := strings.Cut(rest, "\x00")
		rest = after
		return record, ok
	}
	for {
		record, ok := next()
		if !ok {
			return nil, unreadable
		}
		if record == "" {
			break
		}
		f := strings.SplitN(record, "\t", 3)
		if len(f) != 3 {
			return nil, unreadable
		}
		file := phone.DiffFile{Path: f[2], Binary: f[0] == "-"}
		file.Added, _ = strconv.Atoi(f[0])
		file.Deleted, _ = strconv.Atoi(f[1])
		if file.Path == "" { // moved: the old and the new name come after
			var ok1, ok2 bool
			file.Old, ok1 = next()
			file.Path, ok2 = next()
			if !ok1 || !ok2 {
				return nil, unreadable
			}
		}
		files = append(files, file)
	}

	patches := splitPatches(rest)
	if cut && len(patches) > 0 {
		patches = patches[:len(patches)-1] // it may be half a patch
	}
	if len(patches) > len(files) || (len(patches) < len(files) && !cut) {
		return nil, unreadable
	}
	for i := range files {
		if i < len(patches) {
			files[i].Patch = patches[i]
		} else {
			files[i].TooBig = true
		}
	}
	return files, nil
}

// splitPatches splits a patch by file. No line of a file starts like this:
// each has a sign or a space first. git writes a file that became a link as
// two patches with the same first line; they stay together.
func splitPatches(patch string) []string {
	const start = "diff --git "
	var out []string
	last := ""

	for patch != "" {
		end := len(patch)
		if i := strings.Index(patch, "\n"+start); i >= 0 {
			end = i + 1
		}
		one := patch[:end]
		patch = patch[end:]

		head, _, _ := strings.Cut(one, "\n")
		if len(out) > 0 && head == last {
			out[len(out)-1] += one
		} else {
			out = append(out, one)
		}
		last = head
	}
	return out
}

// leaveOutBig takes out the patches that are too big to look at on a phone,
// and the biggest ones when they are too much together.
func leaveOutBig(files []phone.DiffFile) {
	bySize := make([]*phone.DiffFile, len(files))
	total := 0
	for i := range files {
		bySize[i] = &files[i]
		total += len(files[i].Patch)
	}
	slices.SortStableFunc(bySize, func(a, b *phone.DiffFile) int { return cmp.Compare(len(b.Patch), len(a.Patch)) })

	for _, f := range bySize {
		if len(f.Patch) <= diffFileMax && total <= diffTotalMax {
			return
		}
		total -= len(f.Patch)
		f.Patch, f.TooBig = "", true
	}
}

// reviewOnDiff is t's review with the lines its findings are about, or nil
// when there are none.
func reviewOnDiff(t *target) *phone.ReviewOnDiff {
	rv := parseReview(readCardFile(t.path, reviewFile))
	if len(rv.Findings) == 0 {
		return nil
	}

	card := &phone.Card{Items: reviewItems(rv)}
	limitItems(card)
	out := &phone.ReviewOnDiff{Outdated: reviewState(t, false) == "outdated", More: card.More}
	for _, item := range card.Items {
		f := phone.DiffFinding{CardItem: item}
		f.Path, f.Line, f.End = placeOf(item.Where)
		out.Findings = append(out.Findings, f)
	}
	return out
}

// placeRe is a file and maybe its lines, as the review prompt asks for
// (path/to/file.py:120-140). Reviewers write "file.go:12, 30" and
// "a.go:3; b.go:9" too: the first place counts.
var placeRe = regexp.MustCompile(`^(?:\./)?([^,;]+?)(?::(\d+)(?:\s*[-–]\s*(\d+))?.*)?(?:[,;].*)?$`)

func placeOf(where string) (path string, line, end int) {
	m := placeRe.FindStringSubmatch(strings.TrimSpace(where))
	if m == nil {
		return "", 0, 0
	}
	line, _ = strconv.Atoi(m[2])
	end, _ = strconv.Atoi(m[3])
	return m[1], line, max(line, end)
}

// baseBranch is the branch t's branch is compared with: origin's default
// branch, else the one the primary checkout is on.
func baseBranch(t *target) string {
	if ref, err := git.Run(t.path, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		return strings.TrimPrefix(ref, "origin/")
	}
	return primaryBranch(t.repo)
}
