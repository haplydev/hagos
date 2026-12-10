package fleet

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// Join brings the setup (step 2 of docs/fleet-scale-plan.md). A machine
// with nothing but Tailscale and an invite runs one line: it fetches the
// install script from the hub, which installs what is missing, fetches the
// hub's Hagos and joins. Join then fetches the setup: the hub's config,
// your git identity and agent instructions, and, when the invite says so,
// the tokens of its account. A member's watch asks again every few minutes
// and takes a new build of the hub by itself, so machine sync is not needed
// for members.
//
// The machine fetches; the hub never pushes. All of it is on the join port,
// so a machine needs no more of the hub than the join already does: the
// install script is for anyone on the tailnet who may reach the port, a
// build for a valid invite or a member, the setup for a member only.

// Setup is what a member gets from its hub.
type Setup struct {
	Version string `json:"version"` // the hub's Hagos build
	// SHA256 of the hub's build for the member's OS and architecture, as
	// it asked; "" when the hub has none for it.
	SHA256   string          `json:"sha256,omitempty"`
	Config   string          `json:"config,omitempty"`   // hub.toml
	Identity json.RawMessage `json:"identity,omitempty"` // git identity and agent instructions
	// Tokens are only there when its invite carried them, and are all the
	// tokens the hub gives: the member removes the ones it gave before and
	// gives no more.
	Tokens map[string]string `json:"tokens,omitempty"`
	// TokensUnknown: the hub could not read its tokens this time (a locked
	// keychain). The member keeps the ones it has, and does not take an
	// empty Tokens as "none".
	TokensUnknown bool `json:"tokens_unknown,omitempty"`
}

// SetupDeps is what the hub serves members, filled in by the watch.
type SetupDeps struct {
	// Setup is the setup of member m, without Version and SHA256.
	Setup func(m Member) (Setup, error)
	// Binary is the path of this hub's Hagos for goos/goarch, and its
	// build.
	Binary func(goos, goarch string) (path, version string, err error)
}

// VersionHeader and SHA256Header come with a build from the hub.
const (
	VersionHeader = "X-Hagos-Version"
	SHA256Header  = "X-Hagos-Sha256"
)

// installPath and binaryPath need no protocol header: curl fetches them,
// and they are how a machine gets the Hagos that speaks it. Nor does
// setupPath: it is how a member learns of a new build, also one with
// another protocol, so its answer (Setup) only ever gets new fields.
const (
	installPath = "/v1/join/install"
	binaryPath  = "/v1/join/hagos"
	setupPath   = "/v1/join/setup"
)

func bootstrapPath(path string) bool {
	return path == installPath || path == binaryPath || path == setupPath
}

func (s *APIServer) setupRoutes(m *http.ServeMux) {
	m.HandleFunc("GET "+installPath, s.handleInstall)
	m.HandleFunc("GET "+binaryPath, s.handleBinary)
	m.HandleFunc("GET "+setupPath, s.handleSetup)
}

// memberCalling is the member the caller of r is, if it is one: either by
// tailscale whois (only when Host is an IP or *.ts.net, preventing DNS
// rebinding) or by its member bearer token (for tunneled machines without a
// tailnet).
func (s *APIServer) memberCalling(r *http.Request) (Member, bool) {
	members := Members()
	if isTailnetHost(r.Host) {
		if caller, err := s.caller(r.Context(), r.RemoteAddr); err == nil && caller.NodeID != "" {
			if i := slices.IndexFunc(members, func(m Member) bool { return m.ID == caller.NodeID }); i >= 0 {
				return members[i], true
			}
		}
	}
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		tok = strings.TrimSpace(tok)
		if tok != "" {
			h := hashToken(tok)
			if i := slices.IndexFunc(members, func(m Member) bool { return m.TokenHash != "" && m.TokenHash == h }); i >= 0 {
				return members[i], true
			}
		}
	}
	return Member{}, false
}

// inviteCounts tells whether token is an invite that still lets a machine
// join.
func inviteCounts(token string) bool {
	if token == "" {
		return false
	}
	h := hashToken(token)
	return slices.ContainsFunc(loadInvites(time.Now()), func(in Invite) bool { return in.Hash == h })
}

func (s *APIServer) handleInstall(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	hubAddr := r.Host
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		hubAddr = "https://" + hubAddr
	}
	_, _ = io.WriteString(w, InstallScript(hubAddr))
}

func (s *APIServer) handleBinary(w http.ResponseWriter, r *http.Request) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if _, member := s.memberCalling(r); !member && !inviteCounts(strings.TrimSpace(token)) {
		refuse(w, "no invite that counts, and not a member: make an invite on the hub with hagos machine invite", http.StatusForbidden)
		return
	}
	if s.setup.Binary == nil {
		http.Error(w, "this hub serves no builds", http.StatusNotFound)
		return
	}
	goos, goarch := r.URL.Query().Get("os"), r.URL.Query().Get("arch")
	if !validPlatform(goos, goarch) {
		http.Error(w, "ask for ?os=linux&arch=amd64 (or arm64)", http.StatusBadRequest)
		return
	}
	path, ver, err := s.setup.Binary(goos, goarch)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	sum, err := buildSums.of(path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set(VersionHeader, ver)
	w.Header().Set(SHA256Header, sum)
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, path)
}

func (s *APIServer) handleSetup(w http.ResponseWriter, r *http.Request) {
	m, ok := s.memberCalling(r)
	if !ok {
		refuse(w, "not a member of this hub: join it first (hagos node join)", http.StatusForbidden)
		return
	}
	if s.setup.Setup == nil || s.setup.Binary == nil {
		http.Error(w, "this hub serves no setup", http.StatusNotFound)
		return
	}
	setup, err := s.setup.Setup(m)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !m.Tokens {
		setup.Tokens = nil // only an invite that says so brings them
		setup.TokensUnknown = false
	}
	goos, goarch := r.URL.Query().Get("os"), r.URL.Query().Get("arch")
	if validPlatform(goos, goarch) {
		if path, ver, err := s.setup.Binary(goos, goarch); err == nil {
			setup.Version = ver
			setup.SHA256, _ = buildSums.of(path)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(setup)
}

func validPlatform(goos, goarch string) bool {
	return (goos == "linux" || goos == "darwin") && (goarch == "amd64" || goarch == "arm64")
}

// buildSums keeps the sha256 of each build file while it does not change:
// every member asks every few minutes, and a build is tens of MB.
var buildSums = &sumCache{byPath: map[string]cachedSum{}}

type sumCache struct {
	mu     sync.Mutex
	byPath map[string]cachedSum
}

type cachedSum struct {
	size    int64
	modTime time.Time
	sum     string
}

func (c *sumCache) of(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	cached, ok := c.byPath[path]
	c.mu.Unlock()
	if ok && cached.size == info.Size() && cached.modTime.Equal(info.ModTime()) {
		return cached.sum, nil
	}
	sum, err := FileSHA256(path)
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	c.byPath[path] = cachedSum{info.Size(), info.ModTime(), sum}
	c.mu.Unlock()
	return sum, nil
}

// FileSHA256 is the sha256 of the file at path, in hex.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// InstallLine is what a machine runs to install Hagos from the hub at
// addr (tailnet ip:port) and join it with the invite token.
func InstallLine(addr, token string) string {
	return fmt.Sprintf("curl -fsS http://%s%s | HAGOS_JOIN_TOKEN=%s sh", addr, installPath, token)
}

// InstallScript is the script InstallLine runs. It installs Herdr and
// Claude Code with their own installers when they are missing, puts the
// hub's Hagos in ~/.local/bin, and joins. Arguments after `sh -s --` go
// to node join (--name, --no-watch).
func InstallScript(hubAddr string) string {
	return `#!/bin/sh
# Hagos: install Hagos from its hub and join it. Run it as the user
# agents run as, with the invite token in HAGOS_JOIN_TOKEN.
set -eu
# All of it in a function: sh reads it whole before it runs, so nothing in
# it can read the rest of this script from the pipe.
main() {
hub=` + config.ShellQuote(hubAddr) + `
if [ -z "${HAGOS_JOIN_TOKEN:-}" ]; then
	echo "hagos: put the invite token in HAGOS_JOIN_TOKEN (hagos machine invite on the hub)" >&2
	exit 1
fi
case "$(uname -s)" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) echo "hagos: no build for $(uname -s)" >&2; exit 1 ;;
esac
case "$(uname -m)" in
	x86_64|amd64) arch=amd64 ;;
	aarch64|arm64) arch=arm64 ;;
	*) echo "hagos: no build for $(uname -m)" >&2; exit 1 ;;
esac
bin="$HOME/.local/bin"
mkdir -p "$bin"
PATH="$bin:$PATH"
export PATH
if [ "${HAGOS_BACKEND:-}" != "plain" ]; then
	command -v herdr >/dev/null 2>&1 || curl -fsSL https://herdr.dev/install.sh | sh
fi
command -v claude >/dev/null 2>&1 || curl -fsSL https://claude.ai/install.sh | bash
t=$(mktemp "$bin/.hagos.XXXXXX")
trap 'rm -f "$t"' EXIT
case "$hub" in
	http://*|https://*) hub_url="$hub" ;;
	*) hub_url="http://$hub" ;;
esac
curl -fsS -H "Authorization: Bearer $HAGOS_JOIN_TOKEN" "$hub_url` + binaryPath + `?os=$os&arch=$arch" -o "$t"
chmod 755 "$t"
"$t" node version >/dev/null
mv -f "$t" "$bin/hagos"
trap - EXIT
"$bin/hagos" node join "$hub" "$@" </dev/null
}
main "$@"
`
}

// FetchSetup asks the hub at addr for this member's setup, with the
// build for goos/goarch.
func FetchSetup(ctx context.Context, addr, goos, goarch string) (Setup, error) {
	return FetchSetupWithToken(ctx, addr, "", goos, goarch)
}

// FetchSetupWithToken asks the hub at addr for this member's setup,
// authenticating with token when the machine is not on the hub's tailnet.
func FetchSetupWithToken(ctx context.Context, addr, token, goos, goarch string) (Setup, error) {
	var setup Setup
	_, _, base, err := HubBaseURL(addr)
	if err != nil {
		return setup, err
	}
	url := fmt.Sprintf("%s%s?os=%s&arch=%s", base, setupPath, goos, goarch)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return setup, err
	}
	req.Header.Set(ProtocolHeader, strconv.Itoa(ProtocolVersion))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := apiClient.Do(req)
	if err != nil {
		return setup, fmt.Errorf("the hub does not answer: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return setup, fmt.Errorf("the hub said no: %s", config.FirstNonEmpty(strings.TrimSpace(string(data)), resp.Status))
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&setup); err != nil {
		return setup, fmt.Errorf("unexpected setup from the hub: %w", err)
	}
	return setup, nil
}

// FetchBinary puts the hub's build for goos/goarch at dst, checks that it
// has sum, and makes it runnable. A cut download leaves no dst.
func FetchBinary(ctx context.Context, addr, goos, goarch, sum, dst string) error {
	return FetchBinaryWithToken(ctx, addr, "", goos, goarch, sum, dst)
}

// FetchBinaryWithToken fetches the hub's build, authenticating with token
// when the machine is not on the hub's tailnet.
func FetchBinaryWithToken(ctx context.Context, addr, token, goos, goarch, sum, dst string) error {
	_, _, base, err := HubBaseURL(addr)
	if err != nil {
		return err
	}
	url := fmt.Sprintf("%s%s?os=%s&arch=%s", base, binaryPath, goos, goarch)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := apiClient.Do(req)
	if err != nil {
		return fmt.Errorf("the hub does not answer: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("the hub said no: %s", config.FirstNonEmpty(strings.TrimSpace(string(data)), resp.Status))
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".hagos.*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, 512<<20))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return errors.New("the build from the hub did not arrive whole (another sha256)")
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}
