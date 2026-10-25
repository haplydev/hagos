package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Upload puts files (screenshots) where a PR's text can show them: on the
// repo's agentctl-assets branch on GitHub. The branch shares no history with
// the code. Each upload adds a commit to it, and the links name that commit,
// so they keep working. GitHub shows the images to everyone who can see the
// repo, also when it is private.

const assetsBranch = "agentctl-assets"

func (a *app) upload(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: agentctl upload <file>...")
	}
	if a.r == nil {
		return errors.New("run agentctl upload inside the repo the files are for")
	}
	for _, f := range args {
		if info, err := os.Stat(f); err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a file", f)
		}
	}
	origin, err := git(a.r.Checkout, "remote", "get-url", "origin")
	if err != nil {
		return errors.New("the repo has no origin")
	}
	slug := githubSlug(origin)
	if slug == "" {
		return fmt.Errorf("origin is not on GitHub: %s", origin)
	}
	folder := slugify(firstNonEmpty(a.r.Branch, "detached"), 80)
	commit, paths, err := uploadAssets(a.r.Checkout, folder, args)
	if err != nil {
		return err
	}
	for i, p := range paths {
		name := strings.TrimSuffix(filepath.Base(args[i]), filepath.Ext(args[i]))
		link := fmt.Sprintf("https://github.com/%s/blob/%s/%s?raw=true", slug, commit, (&url.URL{Path: p}).EscapedPath())
		if isImage(p) {
			fmt.Printf("![%s](%s)\n", name, link)
		} else {
			fmt.Printf("[%s](%s)\n", filepath.Base(p), link)
		}
	}
	return nil
}

// uploadAssets adds files to folder/ on origin's assets branch, without
// touching the checkout or its index, and returns the commit and the paths.
// When someone else pushed in between, it tries again on top of theirs.
func uploadAssets(dir, folder string, files []string) (string, []string, error) {
	tmp, err := os.MkdirTemp("", "agentctl-upload-")
	if err != nil {
		return "", nil, err
	}
	defer os.RemoveAll(tmp)
	run := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+filepath.Join(tmp, "index"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}
	const local = "refs/agentctl/assets"
	for attempt := 1; ; attempt++ {
		// A missing branch is fine: the first upload makes it.
		_, _ = run("fetch", "--quiet", "origin", "+refs/heads/"+assetsBranch+":"+local)
		parent, _ := run("rev-parse", "-q", "--verify", local+"^{commit}")
		_ = os.Remove(filepath.Join(tmp, "index"))
		if parent != "" {
			if _, err := run("read-tree", parent); err != nil {
				return "", nil, err
			}
		}
		var paths []string
		for _, f := range files {
			hash, err := run("hash-object", "-w", "--", f)
			if err != nil {
				return "", nil, err
			}
			p := folder + "/" + filepath.Base(f)
			if _, err := run("update-index", "--add", "--cacheinfo", "100644,"+hash+","+p); err != nil {
				return "", nil, err
			}
			paths = append(paths, p)
		}
		tree, err := run("write-tree")
		if err != nil {
			return "", nil, err
		}
		args := []string{"commit-tree", tree, "-m", fmt.Sprintf("Add %s for %s", plural(len(files), "file"), folder)}
		if parent != "" {
			args = append(args, "-p", parent)
		}
		commit, err := run(args...)
		if err != nil {
			return "", nil, err
		}
		_, err = run("push", "--quiet", "origin", commit+":refs/heads/"+assetsBranch)
		if err == nil {
			_, _ = run("update-ref", local, commit)
			return commit, paths, nil
		}
		if attempt == 3 {
			return "", nil, err
		}
	}
}

// githubSlug is owner/repo of a GitHub remote URL, or "".
func githubSlug(remote string) string {
	rest, ok := strings.CutPrefix(githubHTTPS(remote), "https://github.com/")
	if !ok {
		return ""
	}
	rest = strings.TrimSuffix(strings.TrimSuffix(rest, "/"), ".git")
	if strings.Count(rest, "/") != 1 {
		return ""
	}
	return rest
}

func isImage(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg":
		return true
	}
	return false
}
