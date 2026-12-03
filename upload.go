package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/hanse/agentctl/internal/git"
	"github.com/hanse/agentctl/internal/phone"
)

// Upload puts files (screenshots, videos) where a PR's text can show them:
// in GitHub's own store for attachments, the one a file dropped in a comment
// box goes to, and the one gh's --attach uses. Each file gets a link of its
// own (github.com/user-attachments/assets/<id>) that belongs to the repo: it
// shows to those who can see the repo, in a browser and in the GitHub app.
// Nothing is added to the repo itself, and a file that is up cannot be
// taken down again.

// uploadTypes are the files GitHub takes, as gh's --attach has them.
var uploadTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".svg": "image/svg+xml",
	".mp4": "video/mp4", ".mov": "video/quicktime", ".webm": "video/webm",
}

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
		if uploadTypes[strings.ToLower(filepath.Ext(f))] == "" {
			return fmt.Errorf("%s: GitHub only takes images and videos (png, jpg, gif, webp, svg, mp4, mov, webm)", f)
		}
	}
	origin, err := git.Run(a.r.Checkout, "remote", "get-url", "origin")
	if err != nil {
		return errors.New("the repo has no origin")
	}
	slug := git.GitHubSlug(origin)
	if slug == "" {
		return fmt.Errorf("origin is not on GitHub: %s", origin)
	}
	out, err := exec.Command("gh", "api", "repos/"+slug, "-q", ".id").Output()
	if err != nil {
		return fmt.Errorf("could not ask GitHub about %s: %s", slug, git.GHError(err))
	}
	repoID := strings.TrimSpace(string(out))
	for _, f := range args {
		link, err := uploadAttachment(repoID, f)
		if err != nil {
			return err
		}
		fmt.Println(attachmentMarkdown(f, link))
	}
	return nil
}

// uploadAttachment sends one file to GitHub as an attachment of the repo
// with that ID, and returns its link. gh sends it, so it is gh's login.
func uploadAttachment(repoID, file string) (string, error) {
	q := url.Values{"name": {filepath.Base(file)}, "repository_id": {repoID},
		"content_type": {uploadTypes[strings.ToLower(filepath.Ext(file))]}}
	out, err := exec.Command("gh", "api", "--method", "POST", "https://uploads.github.com/user-attachments/assets?"+q.Encode(),
		"-H", "Content-Type: application/octet-stream", "--input", file, "-q", ".url").Output()
	if err != nil {
		// GitHub says 404 to a login that may not write to the repo.
		return "", fmt.Errorf("could not upload %s: %s (it takes write access to the repo)", file, git.GHError(err))
	}
	link := strings.TrimSpace(string(out))
	if !strings.HasPrefix(link, "https://") {
		return "", fmt.Errorf("could not upload %s: GitHub sent no link", file)
	}
	return link, nil
}

// attachmentMarkdown is the line that shows an uploaded file in a PR: an
// image, or for a video the bare link, which GitHub draws as a player when
// it stands alone on a line.
func attachmentMarkdown(file, link string) string {
	name := filepath.Base(file)
	if !phone.IsImage(name) {
		return link
	}
	return fmt.Sprintf("![%s](%s)", strings.TrimSuffix(name, filepath.Ext(name)), link)
}
