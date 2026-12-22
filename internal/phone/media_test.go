package phone

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/haplydev/hagos/internal/mux"
)

// mediaMux has no workspaces: the agent's folder is its repo.
type mediaMux struct{ screenMux }

func (mediaMux) Workspaces() ([]mux.Workspace, error) { return nil, nil }

const testPNG = "\x89PNG\r\n\x1a\n0000"

func TestMediaType(t *testing.T) {
	for data, want := range map[string]string{
		testPNG: "image/png",
		"\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  ":                       "video/quicktime",
		"\x00\x00\x00\x14ftypisom\x00\x00\x00\x00isom":                       "video/mp4",
		"\x00\x00\x00\x14ftypheic\x00\x00\x00\x00heic":                       "",
		"\x1a\x45\xdf\xa3....":                                               "video/webm",
		"ID3 a song":                                                         "audio/mpeg",
		"<svg xmlns=\"http://www.w3.org/2000/svg\"><script>1</script></svg>": "",
		"<html><script>1</script></html>":                                    "",
		"SECRET=1":                                                           "",
		"":                                                                   "",
	} {
		if got := mediaType([]byte(data)); got != want {
			t.Errorf("%q = %q, want %q", data, got, want)
		}
	}
}

// GET media sends files in the worktree, GitHub attachments and images in
// the agent's repo, and nothing else.
func TestMedia(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "wt")
	write := func(path, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "shots/a b.png"), testPNG)
	write(filepath.Join(dir, "secret.png"), "SECRET=1")
	write(filepath.Join(home, "out.png"), testPNG)
	if err := os.Symlink("../out.png", filepath.Join(dir, "link.png")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe.png"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@github.com:you/myapp.git"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}

	bin, log := filepath.Join(home, "bin"), filepath.Join(home, "gh.log")
	write(filepath.Join(bin, "gh"), `#!/bin/sh
echo "$*" >> "`+log+`"
case "$*" in
*assets/0a1b*|*contents/docs/x.png*) printf '\211PNG\r\n\032\n0000' ;;
*contents/docs/v.mp4*) printf '\000\000\000\024ftypisom' ;;
*contents/docs/x.svg*) printf '<svg/>' ;;
*assets/dead*) echo "gh: Not Found (HTTP 404)" >&2; exit 1 ;;
*) printf '<html>' ;;
esac
`)
	if err := os.Chmod(filepath.Join(bin, "gh"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	agents := []mux.Agent{{PaneID: "w1:p1", Kind: "claude", Cwd: dir}}
	h := New(Deps{Mux: mediaMux{screenMux{agents: &agents}}}).Mux()
	const assets = "https://github.com/user-attachments/assets/"
	for _, c := range []struct {
		src  string
		code int
	}{
		{"shots/a b.png", 200},
		{filepath.Join(dir, "shots/a b.png"), 200},
		{assets + "0a1b", 200},
		{"https://github.com/you/myapp/blob/main/docs/x.png?raw=true", 200},
		{"", 400},
		{"gone.png", 404},
		{"secret.png", 415},
		{"pipe.png", 404},
		{"link.png", 404},
		{"../out.png", 404},
		{filepath.Join(home, "out.png"), 404},
		{assets + "dead", 502},
		{assets + "beef", 415},
		{"https://github.com/other/private/blob/main/docs/x.png", 404},
		{"https://github.com/you/myapp/raw/main/..%2F..%2F..%2Fuser", 404},
		{"https://evil.dev/x.png", 404},
		{"http://169.254.169.254/x.png", 404},
		{"--hostname=evil.dev", 404},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/agents/w1:p1/media?src="+url.QueryEscape(c.src), nil))
		if w.Code != c.code {
			t.Errorf("%q: %d %s, want %d", c.src, w.Code, w.Body, c.code)
		}
		if w.Code == 200 && (w.Body.String() != testPNG || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("Content-Security-Policy") != fileCSP || w.Header().Get("X-Content-Type-Options") != "nosniff") {
			t.Errorf("%q: %q %v", c.src, w.Body, w.Header())
		}
	}

	// A video and an SVG in the repo.
	for file, typ := range map[string]string{"v.mp4": "video/mp4", "x.svg": "image/svg+xml", "y.svg.txt": ""} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/agents/w1:p1/media?src="+url.QueryEscape("https://github.com/you/myapp/raw/main/docs/"+file), nil))
		if got := w.Header().Get("Content-Type"); (typ != "" && got != typ) || (typ == "") != (w.Code == http.StatusUnsupportedMediaType) || (typ != "" && w.Header().Get("Content-Security-Policy") != fileCSP) {
			t.Errorf("%s: %d %q, want %q", file, w.Code, got, typ)
		}
	}

	// Kept on the phone when it can not change: else each look asks gh.
	commit := strings.Repeat("0a", 20)
	for src, kept := range map[string]bool{
		assets + "0a1b": true, "https://github.com/you/myapp/blob/" + commit + "/docs/x.png": true,
		"https://github.com/you/myapp/blob/main/docs/x.png": false, "shots/a b.png": false,
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/agents/w1:p1/media?src="+url.QueryEscape(src), nil))
		if got := strings.Contains(w.Header().Get("Cache-Control"), "immutable"); w.Code != 200 || got != kept {
			t.Errorf("%s: %d, kept %v, want %v", src, w.Code, got, kept)
		}
	}

	asked, _ := os.ReadFile(log)
	if n := strings.Count(string(asked), "\n"); n != 10 || strings.Contains(string(asked), "evil") || strings.Contains(string(asked), "other/private") {
		t.Errorf("gh was asked %d times:\n%s", n, asked)
	}

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/agents/w9:p1/media?src=a.png", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("a pane with no agent: %d, want 404", w.Code)
	}
}
