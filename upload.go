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

// Upload puts files (screenshots) where a PR's text can show them. Two
// ways, by the upload setting:
//
//   - branch (default): on the repo's agentctl-assets branch, which shares no
//     history with the code. Each upload adds a commit to it, and the links
//     name that commit, so they keep working. GitHub shows the images to
//     everyone who can see the repo, also when it is private, but only in a
//     browser: the GitHub app cannot load them from a private repo.
//   - gist: in a new secret gist. The images show everywhere, the GitHub app
//     too, but anyone who has a link can open them.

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
	var links []string
	switch a.cfg.Upload {
	case "", "branch":
		commit, paths, err := uploadAssets(a.r.Checkout, folder, args)
		if err != nil {
			return err
		}
		for _, p := range paths {
			links = append(links, fmt.Sprintf("https://github.com/%s/blob/%s/%s?raw=true", slug, commit, escapePath(p)))
		}
	case "gist":
		owner, id, commit, err := uploadGist(fmt.Sprintf("Files for %s, branch %s (agentctl upload)", slug, firstNonEmpty(a.r.Branch, "detached")), args)
		if err != nil {
			return err
		}
		for _, f := range args {
			links = append(links, fmt.Sprintf("https://gist.githubusercontent.com/%s/%s/raw/%s/%s", owner, id, commit, escapePath(filepath.Base(f))))
		}
	default:
		return fmt.Errorf("upload = %q: use \"branch\" or \"gist\"", a.cfg.Upload)
	}
	for i, link := range links {
		name := filepath.Base(args[i])
		if isImage(name) {
			fmt.Printf("![%s](%s)\n", strings.TrimSuffix(name, filepath.Ext(name)), link)
		} else {
			fmt.Printf("[%s](%s)\n", name, link)
		}
	}
	return nil
}

func escapePath(p string) string { return (&url.URL{Path: p}).EscapedPath() }

// uploadGist puts files in a new secret gist and returns its owner, ID and
// commit. The gist API only takes text, so the files go in with git.
func uploadGist(desc string, files []string) (owner, id, commit string, err error) {
	tmp, err := os.MkdirTemp("", "agentctl-gist-")
	if err != nil {
		return "", "", "", err
	}
	defer os.RemoveAll(tmp)
	readme := filepath.Join(tmp, "README.md")
	if err := os.WriteFile(readme, []byte(desc+"\n"), 0o644); err != nil {
		return "", "", "", err
	}
	out, err := exec.Command("gh", "gist", "create", "--desc", desc, readme).CombinedOutput()
	if err != nil {
		return "", "", "", fmt.Errorf("gh gist create: %s", strings.TrimSpace(string(out)))
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return "", "", "", errors.New("gh gist create printed no URL")
	}
	gistURL := fields[len(fields)-1]
	id = gistURL[strings.LastIndex(gistURL, "/")+1:]
	if out, err = exec.Command("gh", "api", "gists/"+id, "-q", ".owner.login").Output(); err != nil {
		return "", "", "", fmt.Errorf("gh api gists/%s: %w", id, err)
	}
	owner = strings.TrimSpace(string(out))

	clone := filepath.Join(tmp, "gist")
	// gh's login, whatever git is set up with.
	auth := []string{"-c", "credential.https://gist.github.com.helper=", "-c", "credential.https://gist.github.com.helper=!gh auth git-credential"}
	run := func(dir string, args ...string) (string, error) {
		cmd := exec.Command("git", append(append(auth, "-C", dir), args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=agentctl", "GIT_AUTHOR_EMAIL=agentctl@localhost",
			"GIT_COMMITTER_NAME=agentctl", "GIT_COMMITTER_EMAIL=agentctl@localhost")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := run(tmp, "clone", "--quiet", "https://gist.github.com/"+id+".git", clone); err != nil {
		return "", "", "", err
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return "", "", "", err
		}
		if err := os.WriteFile(filepath.Join(clone, filepath.Base(f)), data, 0o644); err != nil {
			return "", "", "", err
		}
	}
	if _, err := run(clone, "add", "--all"); err != nil {
		return "", "", "", err
	}
	if _, err := run(clone, "commit", "--quiet", "-m", "Add files"); err != nil {
		return "", "", "", err
	}
	if _, err := run(clone, "push", "--quiet", "origin", "HEAD"); err != nil {
		return "", "", "", err
	}
	commit, err = run(clone, "rev-parse", "HEAD")
	return owner, id, commit, err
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
