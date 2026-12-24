package git

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Work in progress on origin (step 4 of docs/fleet-scale-plan.md): a
// machine that may be deleted any time pushes each worktree to
// refs/hagos/wip/<machine>/<branch> now and then, so the work can start
// again on another machine (hagos resume).

// WipPrefix is where the wip refs are on origin.
const WipPrefix = "refs/hagos/wip/"

// OldWipPrefix is where they were before the rename (agentctl). They are
// still listed, resumed and deleted: the machine that pushed one may be gone,
// and the ref is the only copy of its work.
const OldWipPrefix = "refs/agentctl/wip/"

// WipRef is the ref for branch's work on machine.
func WipRef(machine, branch string) string { return WipPrefix + machine + "/" + branch }

// SplitWipRef gives the machine and branch of a wip ref, new or old.
func SplitWipRef(ref string) (machine, branch string, ok bool) {
	rest, ok := strings.CutPrefix(ref, WipPrefix)
	if !ok {
		rest, ok = strings.CutPrefix(ref, OldWipPrefix)
	}
	if !ok {
		return "", "", false
	}
	machine, branch, ok = strings.Cut(rest, "/")
	return machine, branch, ok && machine != "" && branch != ""
}

// Wip is a commit of all the work in a worktree.
type Wip struct {
	Commit string // HEAD, then the work that is not committed, as one commit on top
	Tree   string // its tree: the same tree on the same HEAD is the same work
	Head   string
}

// WipCommit makes a commit of the worktree at dir: HEAD, and on top of it
// what is not committed, new files too (not ignored ones), and the extra
// files even when they are ignored, but never the files in never. It
// changes nothing in the worktree, its index or its branch.
func WipCommit(dir, message string, extra, never []string) (Wip, error) {
	head, err := Run(dir, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return Wip{}, err
	}
	tmp, err := os.CreateTemp("", "hagos-wip-index-*")
	if err != nil {
		return Wip{}, err
	}
	index := tmp.Name()
	tmp.Close()
	os.Remove(index) // git makes it; an empty file is no index
	defer os.Remove(index)
	withIndex := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+index)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}
	// Start from a copy of the worktree's own index: it has the stat data,
	// so add -A only reads the files that changed. add -A then makes it
	// match the worktree, as from HEAD. The real index is not touched.
	if CopyIndex(dir, index) != nil {
		if _, err := withIndex("read-tree", "HEAD"); err != nil {
			return Wip{}, err
		}
	}
	if _, err := withIndex("add", "-A", "--", "."); err != nil {
		return Wip{}, err
	}
	for _, f := range extra {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			if _, err := withIndex("add", "-f", "--", f); err != nil {
				return Wip{}, err
			}
		}
	}
	if len(never) > 0 {
		if _, err := withIndex(append([]string{"rm", "-r", "-q", "--cached", "--ignore-unmatch", "--"}, never...)...); err != nil {
			return Wip{}, err
		}
	}
	tree, err := withIndex("write-tree")
	if err != nil {
		return Wip{}, err
	}
	commit, err := Run(dir, "commit-tree", tree, "-p", head, "-m", message)
	if err != nil {
		return Wip{}, err
	}
	return Wip{Commit: commit, Tree: tree, Head: head}, nil
}

// PushURLs are all the URLs that git push sends to when it pushes to
// remote from dir: its pushurls, or its urls when it has none, with
// insteadOf and pushInsteadOf applied. That may be another place than
// the one fetch reads from.
func PushURLs(dir, remote string) ([]string, error) {
	out, err := Run(dir, "remote", "get-url", "--push", "--all", remote)
	if err != nil {
		return nil, err
	}
	var urls []string
	for line := range strings.Lines(out) {
		if u := strings.TrimSpace(line); u != "" {
			urls = append(urls, u)
		}
	}
	if len(urls) == 0 {
		return nil, fmt.Errorf("remote %s has no URL to push to", remote)
	}
	return urls, nil
}

// PushWip puts commit at ref on origin, over what was there.
func PushWip(dir, commit, ref string) error {
	_, err := RunCtx(dir, "push", "--quiet", "--force", "--no-verify", "origin", commit+":"+ref)
	return err
}

// DeleteWip removes ref from origin, and here. A ref that is not there is
// no error.
func DeleteWip(dir, ref string) error {
	_, _ = Run(dir, "update-ref", "-d", ref) // what FetchWip fetched
	out, err := RunCtx(dir, "push", "--quiet", "--no-verify", "origin", ":"+ref)
	if err != nil && strings.Contains(out, "unable to delete") {
		return nil // not there
	}
	return err
}

// WipOnOrigin is one wip ref on origin.
type WipOnOrigin struct {
	Ref, Commit, Machine, Branch string
	When                         time.Time // when it was pushed; zero until fetched
}

// ListWip lists the wip refs on origin.
func ListWip(dir string) ([]WipOnOrigin, error) {
	out, err := RunCtx(dir, "ls-remote", "origin", WipPrefix+"*", OldWipPrefix+"*")
	if err != nil {
		return nil, err
	}
	var list []WipOnOrigin
	for line := range strings.Lines(out) {
		sha, ref, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok {
			continue
		}
		if m, b, ok := SplitWipRef(ref); ok {
			list = append(list, WipOnOrigin{Ref: ref, Commit: sha, Machine: m, Branch: b})
		}
	}
	return list, nil
}

// FetchWip fetches ref from origin and gives its commit and when it was
// made.
func FetchWip(dir, ref string) (string, time.Time, error) {
	if _, err := RunCtx(dir, "fetch", "--quiet", "--no-tags", "origin", "+"+ref+":"+ref); err != nil {
		return "", time.Time{}, err
	}
	out, err := Run(dir, "log", "-1", "--format=%H %ct", ref)
	if err != nil {
		return "", time.Time{}, err
	}
	sha, ct, _ := strings.Cut(out, " ")
	var sec int64
	fmt.Sscan(ct, &sec)
	return sha, time.Unix(sec, 0), nil
}

// ApplyWip puts the work of wip commit on top of its parent into the
// worktree at dir, which has that parent checked out: changed, new and
// removed files, not staged.
func ApplyWip(dir, commit string) error {
	diff := exec.Command("git", "-C", dir, "diff", "--binary", "--no-color", commit+"^", commit)
	patch, err := diff.Output()
	if err != nil {
		return fmt.Errorf("git diff %s^ %s: %w", commit, commit, err)
	}
	if len(patch) == 0 {
		return nil
	}
	apply := exec.Command("git", "-C", dir, "apply", "--whitespace=nowarn")
	apply.Stdin = strings.NewReader(string(patch))
	if out, err := apply.CombinedOutput(); err != nil {
		return fmt.Errorf("git apply: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// CopyIndex copies the index of the worktree at dir to dst, with its time.
// git compares that with the times of the files, to know which edits may be
// from the same second as the index. With a newer time it would not see such
// an edit when the file has the same size.
func CopyIndex(dir, dst string) error {
	path, err := Run(dir, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return err
	}
	src, err := os.Open(path)
	if err != nil {
		return err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	data, err := io.ReadAll(src)
	if err != nil {
		return err
	}

	if err := os.WriteFile(dst, data, 0o600); err != nil {
		return err
	}
	return os.Chtimes(dst, info.ModTime(), info.ModTime())
}
