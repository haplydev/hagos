package phone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/git"
)

// Pictures, video and sound in the Chat tab: what a message or a PR
// comment links to and the phone can not get itself. A file in the
// agent's worktree, a GitHub attachment (in a private repo it only loads
// for a browser logged in to GitHub), or a file in the agent's repo on
// GitHub.

// maxMedia fits in one answer from another machine (fleet's tunnel holds it
// whole, as base64).
const maxMedia = 50 << 20

var attachmentLink = regexp.MustCompile(`^https://github\.com/user-attachments/assets/[0-9a-fA-F-]+$`)

var errNoMedia = errors.New("not a picture, video or sound the app can show")

// mediaType says what data is by its bytes, or "" for anything the app does
// not show. Not SVG or HTML: those can have scripts
// (handleMedia lets an SVG from the repo through).
func mediaType(data []byte) string {
	switch typ := http.DetectContentType(data); typ {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "video/mp4", "video/webm", "audio/mpeg", "audio/wave":
		return typ
	}
	// Go knows few of the brands of MP4, and not QuickTime (an iPhone's
	// screen recording). Pictures (HEIC, AVIF) have the same box.
	if len(data) < 12 || string(data[4:8]) != "ftyp" {
		return ""
	}
	switch brand := string(data[8:12]); brand {
	case "qt  ":
		return "video/quicktime"
	case "isom", "iso2", "iso4", "iso5", "iso6", "avc1", "M4V ":
		return "video/mp4"
	}
	return ""
}

// handleMedia sends what ?src= names: a path in the agent's folder, or a
// link to a GitHub attachment or a file in the agent's repo.
func (rm *Server) handleMedia(w http.ResponseWriter, r *http.Request) {
	ag, ok := rm.agentFor(r.PathValue("pane"))
	if !ok {
		http.Error(w, errNotFound.Error(), http.StatusNotFound)
		return
	}

	src := r.URL.Query().Get("src")
	var data []byte
	var err error
	switch {
	case src == "":
		http.Error(w, "send ?src=", http.StatusBadRequest)
		return
	case attachmentLink.MatchString(src):
		data, err = ghMedia(r.Context(), src)
	case strings.HasPrefix(src, "https://"):
		data, err = rm.fetchLinkedFile(r, src)
	default:
		data, err = readMedia(ag.Cwd, src)
	}
	if err != nil {
		status := http.StatusNotFound
		if attachmentLink.MatchString(src) {
			status = http.StatusBadGateway
		}
		http.Error(w, err.Error(), status)
		return
	}

	typ := mediaType(data)
	if typ == "" && repoFileURL.MatchString(src) && strings.HasSuffix(strings.TrimSuffix(src, "?raw=true"), ".svg") {
		typ = "image/svg+xml" // as handlePRFile: fileCSP stops its scripts
	}
	if typ == "" {
		http.Error(w, errNoMedia.Error(), http.StatusUnsupportedMediaType)
		return
	}
	w.Header().Set("Content-Type", typ)
	w.Header().Set("Content-Security-Policy", fileCSP)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// An attachment never changes, nor does a file at a commit.
	link := repoFileURL.FindStringSubmatch(src)
	if attachmentLink.MatchString(src) || (link != nil && commitRef.MatchString(link[3])) {
		w.Header().Set("Cache-Control", "private, max-age=604800, immutable")
	}
	_, _ = w.Write(data)
}

// fetchLinkedFile gets the file in the agent's repo that link names. Files
// in other repos do not go through the Mac.
func (rm *Server) fetchLinkedFile(r *http.Request, link string) ([]byte, error) {
	g := repoFileURL.FindStringSubmatch(link)
	if g == nil {
		return nil, errors.New("not a link the Mac fetches")
	}
	path, err := url.PathUnescape(g[4])
	if err != nil || strings.Contains("/"+path+"/", "/../") {
		return nil, errors.New("a bad link")
	}

	_, slug, err := rm.agentRepo(r.PathValue("pane"))
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(g[1]+g[2], slug) {
		return nil, errors.New("a file in another repo")
	}
	return ghMedia(r.Context(), repoFileArgs(slug, g[3], path)...)
}

// readMedia reads path in dir, or a full path to a file in dir. It never
// leaves dir, also not through a link (os.Root).
func readMedia(dir, path string) ([]byte, error) {
	if dir == "" {
		return nil, os.ErrNotExist
	}
	if filepath.IsAbs(path) {
		rel, err := filepath.Rel(dir, path)
		if err != nil || !filepath.IsLocal(rel) {
			return nil, os.ErrNotExist
		}
		path = rel
	}

	var data []byte
	err := git.InRoot(dir, func(root *os.Root) error {
		info, err := root.Stat(path)
		if err != nil {
			return err
		}
		// Opening a pipe would hang.
		if !info.Mode().IsRegular() {
			return errNoMedia
		}
		if info.Size() > maxMedia {
			return tooBig()
		}
		data, err = root.ReadFile(path)
		return err
	})
	return data, err
}

func tooBig() error { return fmt.Errorf("over %d MB: too big to show here", maxMedia>>20) }

// ghMedia gets a file from GitHub with gh api, which may read those of your
// private repos.
func ghMedia(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", append([]string{"api"}, args...)...)
	// A process gh started can keep the pipe open after the timeout.
	cmd.WaitDelay = time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}

	data, readErr := io.ReadAll(io.LimitReader(out, maxMedia+1))
	if len(data) > maxMedia {
		cancel() // gh still writes
		_ = cmd.Wait()
		return nil, tooBig()
	}
	if err := cmd.Wait(); err != nil {
		line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		if line == "" {
			line = err.Error()
		}
		return nil, errors.New("could not get the file from GitHub: " + line)
	}
	return data, readErr
}
