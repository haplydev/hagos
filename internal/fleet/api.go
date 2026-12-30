package fleet

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// The node API: what a hub asks a machine over HTTP instead of ssh. The
// watch service of a machine serves it on the machine's tailnet address,
// once a hub has set the machine up (machine add/sync over ssh), and only
// to those hubs: tailscale whois says which tailnet node calls, and that
// node must be one of the hubs in hubs.json. ssh stays the way in for
// everything else, and for machines with an older Hagos: a hub uses the
// API when the machine has one and it answers, and ssh when not.
//
// GET  /v1/info     what `hagos node info` prints
// GET  /v1/list     what `hagos list -o json --all` prints
// GET  /v1/events   the lines of `hagos node events`, as server-sent events
// POST /v1/attach   files for work that starts there (--attach, phone photos)
// POST /v1/claim    room for one start (claims.go)
// GET  /v1/transcripts/...  the agents' session logs (internal/transcripts)
// /v1/phone/...     the phone app's API, for a hub's phone app

const (
	// APIPort is where the node API listens, on the tailnet address only.
	APIPort = 8401
	// ProtocolHeader carries the hub's ProtocolVersion.
	ProtocolHeader = "X-Hagos-Protocol"
	// refusedHeader marks an answer of the API itself (not of a handler):
	// this hub may not use it, or speaks another protocol.
	refusedHeader = "X-Hagos-Refused"
	// MaxAttachBody is the largest POST /v1/attach: base64 makes files a
	// third bigger.
	MaxAttachBody = 64 << 20
)

// --- tailscale ---

// TailscaleProgram is the tailscale CLI (HAGOS_TAILSCALE in tests).
func TailscaleProgram() string {
	return config.FirstNonEmpty(config.Getenv("HAGOS_TAILSCALE"), "tailscale")
}

func tailscale(ctx context.Context, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, TailscaleProgram(), args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("tailscale %s: %s", args[0], config.LastLine(msg))
		}
		return nil, fmt.Errorf("tailscale %s: %w", args[0], err)
	}
	return out, nil
}

// TailnetIP is this machine's IPv4 address on the tailnet.
func TailnetIP(ctx context.Context) (string, error) {
	out, err := tailscale(ctx, "ip", "-4")
	if err != nil {
		return "", err
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	ip := net.ParseIP(strings.TrimSpace(first))
	if ip == nil {
		return "", fmt.Errorf("tailscale ip -4: no address (%q)", first)
	}
	return ip.String(), nil
}

// TailscaleID is this machine's stable node ID on the tailnet: what
// tailscale whois says of it on the other machines.
func TailscaleID(ctx context.Context) (string, error) {
	out, err := tailscale(ctx, "status", "--json")
	if err != nil {
		return "", err
	}
	var st struct {
		BackendState string
		Self         struct{ ID string }
	}
	if err := json.Unmarshal(out, &st); err != nil {
		return "", fmt.Errorf("tailscale status: %w", err)
	}
	if st.Self.ID == "" {
		return "", fmt.Errorf("tailscale is %s", config.FirstNonEmpty(strings.ToLower(st.BackendState), "not logged in"))
	}
	return st.Self.ID, nil
}

// Caller is the tailnet node a request came from, as tailscale whois says.
type Caller struct {
	NodeID string // stable node ID
	Node   string // its name on the tailnet
	Login  string // its user; for a tagged node, tailscale's own name for those
}

// WhoIs asks tailscale which node has addr (ip:port).
func WhoIs(ctx context.Context, addr string) (Caller, error) {
	out, err := tailscale(ctx, "whois", "--json", addr)
	if err != nil {
		return Caller{}, err
	}
	var w struct {
		Node struct {
			StableID string
			Name     string
		}
		UserProfile struct{ LoginName string }
	}
	if err := json.Unmarshal(out, &w); err != nil {
		return Caller{}, fmt.Errorf("tailscale whois: %w", err)
	}
	if w.Node.StableID == "" {
		return Caller{}, errors.New("tailscale whois: not a node on the tailnet")
	}
	return Caller{NodeID: w.Node.StableID, Node: strings.TrimSuffix(w.Node.Name, "."), Login: w.UserProfile.LoginName}, nil
}

// --- the hubs that may use this machine's API ---

// Hub is a hub that set this machine up, by its tailnet node.
type Hub struct {
	ID    string    `json:"id"`   // tailscale's stable node ID
	Name  string    `json:"name"` // the hub's own name
	Added time.Time `json:"added"`
	Addr  string    `json:"addr,omitempty"` // where this machine joined it (node join); "" for a hub that added it
	// Forget is how long the hub keeps this machine once it is away (from
	// the invite): a machine that may be forgotten pushes its work to origin.
	Forget int `json:"forget_seconds,omitempty"`
	// Tunnel is true when this machine connects outbound to the hub
	// (/v1/tunnel) because the hub cannot reach it inbound.
	Tunnel bool `json:"tunnel,omitempty"`
	// Token is the member bearer token minted by the hub at join time for
	// tunnel and non-tailnet authentication.
	Token string `json:"token,omitempty"`
}

// HubsPath is the list of hubs that may use the node API here.
func HubsPath() string { return filepath.Join(config.ConfigHome(), "hubs.json") }

// LoadHubs reads hubs.json; nil when there is none.
func LoadHubs() []Hub {
	var hubs []Hub
	if data, err := os.ReadFile(HubsPath()); err == nil {
		_ = json.Unmarshal(data, &hubs)
	}
	return hubs
}

// AddHub lets h use the node API here. It replaces an entry with the same
// node, or with the same name (that hub on a new tailnet node). Two hubs
// syncing at once both end up in the file.
func AddHub(h Hub) error {
	if h.ID == "" {
		return errors.New("a hub needs its tailnet node ID")
	}
	if err := os.MkdirAll(config.ConfigHome(), 0o700); err != nil {
		return err
	}
	unlock, err := lockFile(HubsPath() + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	hubs := LoadHubs()
	for _, o := range hubs {
		if o.ID == h.ID && h.Addr == "" {
			h.Addr, h.Forget, h.Tunnel, h.Token = o.Addr, o.Forget, o.Tunnel, o.Token // a hub this machine joined, synced by that hub later: still joined
		}
	}
	hubs = slices.DeleteFunc(hubs, func(o Hub) bool { return o.ID == h.ID || (h.Name != "" && o.Name == h.Name) })
	hubs = append(hubs, h)
	data, err := json.MarshalIndent(hubs, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(HubsPath(), append(data, '\n'), 0o600)
}

// RemoveHub takes the hub with tailnet node id off the list (node leave).
func RemoveHub(id string) error {
	unlock, err := lockFile(HubsPath() + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	hubs := LoadHubs()
	keep := slices.DeleteFunc(slices.Clone(hubs), func(o Hub) bool { return o.ID == id })
	if len(keep) == len(hubs) {
		return nil
	}
	if len(keep) == 0 {
		// No hub left: the same as no file (ServesAPI).
		if err := os.Remove(HubsPath()); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, err := json.MarshalIndent(keep, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(HubsPath(), append(data, '\n'), 0o600)
}

// RemoveHubs ends the node API here (machine remove).
func RemoveHubs() error {
	if err := os.Remove(HubsPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = os.Remove(HubsPath() + ".lock")
	return nil
}

func lockFile(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// ServesAPI tells whether the watch service here has anyone to listen for:
// a hub that set this machine up, or machines that join this one.
func ServesAPI() bool { return len(LoadHubs()) > 0 || IsJoinHub() }

// APIAddr is where this machine's watch service serves the node API: ""
// while it has nobody to serve, or Tailscale has no address.
func APIAddr(ctx context.Context) string {
	if !ServesAPI() {
		return ""
	}
	ip, err := TailnetIP(ctx)
	if err != nil {
		return ""
	}
	return net.JoinHostPort(ip, strconv.Itoa(APIPort))
}

// --- the server, in a node's watch service ---

// AttachFile is one file sent with new work.
type AttachFile struct {
	Name string `json:"name"`
	Data []byte `json:"data"` // base64 in the JSON
}

// AttachName is a file name from a hub made safe to keep: no folders, and
// never empty.
func AttachName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if r < ' ' || r == '*' || r == 0x7f {
			return -1
		}
		return r
	}, name)
	if name == "" || name == "." || name == ".." || name == "/" {
		return "file"
	}
	return config.Truncate(name, 100)
}

// APIDeps is what the node API serves; the watch service fills it in.
type APIDeps struct {
	Info func() NodeInfo
	Rows func() ([]ListRow, error)
	// Events calls emit with each line `hagos node events` would print,
	// until ctx ends or emit fails.
	Events func(ctx context.Context, emit func(line []byte) error) error
	// Keep stores files for work that has not started yet, and returns
	// their paths here.
	Keep  func(files []AttachFile) ([]string, error)
	Phone http.Handler // the phone app's API (without its Guard)
	// Transcripts serves this machine's copies of its agents' session logs
	// (internal/transcripts), under /v1/transcripts.
	Transcripts http.Handler
	// Taken are the names a machine that joins cannot have: this
	// machine's own, the machines and groups in its config.
	Taken func() []string
	// Claim gives room for one start, or says it is full (AnswerClaim).
	Claim func(ClaimRequest) (ClaimAnswer, error)
	// Setup is what a hub serves the machines that join it.
	Setup SetupDeps
	// Tunnels handles outbound tunnel connections from machines the hub
	// cannot reach inbound (GET /v1/tunnel).
	Tunnels *TunnelHub
	// Listen overrides the default tailnet listen address (e.g. "0.0.0.0:8401")
	// so machines without a tailnet can reach this hub.
	Listen string
}

// APIServer is the node API of this machine.
type APIServer struct {
	deps  APIDeps
	setup SetupDeps
	whois func(ctx context.Context, addr string) (Caller, error)
	hubs  func() []Hub

	mu      sync.Mutex
	callers map[string]callerCache // by remote IP
}

type callerCache struct {
	c   Caller
	err error
	at  time.Time
}

// NewAPIServer makes the node API with deps.
func NewAPIServer(deps APIDeps) *APIServer {
	return &APIServer{deps: deps, setup: deps.Setup, whois: WhoIs, hubs: LoadHubs, callers: map[string]callerCache{}}
}

// LocalHandler is the node API without join routes or the tailnet guard.
// A tunneled machine dispatches incoming http_req frames to this handler.
func (s *APIServer) LocalHandler() http.Handler {
	m := http.NewServeMux()
	s.nodeRoutes(m)
	return m
}

func (s *APIServer) nodeRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /v1/info", func(w http.ResponseWriter, r *http.Request) {
		info := s.deps.Info()
		// The API is where this request came in, also when the watch runs
		// outside its service (then node info does not name it).
		if a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && info.API == "" {
			info.API = a.String()
		}
		writeAPIJSON(w, info)
	})
	m.HandleFunc("GET /v1/list", func(w http.ResponseWriter, r *http.Request) {
		rows, err := s.deps.Rows()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		if rows == nil {
			rows = []ListRow{}
		}
		writeAPIJSON(w, rows)
	})
	m.HandleFunc("GET /v1/events", s.handleEvents)
	m.HandleFunc("POST /v1/attach", s.handleAttach)
	m.HandleFunc("POST /v1/claim", s.handleClaim)
	if s.deps.Phone != nil {
		m.Handle("/v1/phone/", http.StripPrefix("/v1/phone", s.deps.Phone))
	}
	if s.deps.Transcripts != nil {
		m.Handle("/v1/transcripts/", http.StripPrefix("/v1/transcripts", s.deps.Transcripts))
	}
}

// Handler is the API with its guard.
func (s *APIServer) Handler() http.Handler {
	m := http.NewServeMux()
	s.nodeRoutes(m)
	m.HandleFunc("POST /v1/join", s.handleJoin)
	m.HandleFunc("POST /v1/leave", s.handleLeave)
	m.HandleFunc("GET "+tunnelPath, s.handleTunnel)
	s.setupRoutes(m)
	return s.guard(m)
}

func (s *APIServer) handleTunnel(w http.ResponseWriter, r *http.Request) {
	if s.deps.Tunnels == nil {
		http.Error(w, "tunnels are not enabled on this hub", http.StatusNotImplemented)
		return
	}
	m, ok := s.memberCalling(r)
	if !ok {
		refuse(w, "not a member of this hub: join it first (hagos node join --tunnel)", http.StatusForbidden)
		return
	}
	s.deps.Tunnels.Handle(w, r, m)
}

func refuse(w http.ResponseWriter, msg string, code int) {
	w.Header().Set(refusedHeader, "1")
	http.Error(w, msg, code)
}

func isTailnetHost(hostPort string) bool {
	host := hostPort
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return net.ParseIP(strings.Trim(host, "[]")) != nil || strings.HasSuffix(host, ".ts.net")
}

func hasBearerToken(r *http.Request) bool {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && strings.TrimSpace(tok) != ""
}

// guard lets in the hubs in hubs.json, and only them; join, leave and tunnel
// are for any node on the tailnet, or (for machines without a tailnet) a
// caller with an invite or member bearer token. The Host check stops DNS
// rebinding on every route that trusts tailscale whois: after rebinding, a
// page in a browser can send any Authorization header (just not a valid
// token), so handlers behind this bypass (memberCalling, handleJoin) must
// never trust whois unless isTailnetHost(r.Host) is true.
func (s *APIServer) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		joinOrTunnel := isJoinPath(r.URL.Path) || r.URL.Path == tunnelPath
		tokenAuthed := joinOrTunnel && (r.URL.Path == installPath || r.URL.Path == "/v1/join" || hasBearerToken(r))
		if !tokenAuthed && !isTailnetHost(r.Host) {
			refuse(w, "forbidden", http.StatusForbidden)
			return
		}
		caller, err := s.caller(r.Context(), r.RemoteAddr)
		if !joinOrTunnel {
			if err != nil {
				refuse(w, "who is calling? "+err.Error(), http.StatusForbidden)
				return
			}
			if !slices.ContainsFunc(s.hubs(), func(h Hub) bool { return h.ID == caller.NodeID }) {
				refuse(w, fmt.Sprintf("%s is not a hub of %s: run hagos machine sync %s there", config.FirstNonEmpty(caller.Node, caller.NodeID), LocalName(), LocalName()),
					http.StatusForbidden)
				return
			}
		}
		if p := r.Header.Get(ProtocolHeader); p != strconv.Itoa(ProtocolVersion) && joinOrTunnel && !bootstrapPath(r.URL.Path) {
			// Here the caller is the machine and this is the hub.
			refuse(w, fmt.Sprintf("this hub (%s) speaks protocol %d and the machine %s: it needs the Hagos build the hub has", LocalName(), ProtocolVersion, config.FirstNonEmpty(p, "none")),
				http.StatusPreconditionFailed)
			return
		}
		if p := r.Header.Get(ProtocolHeader); p != strconv.Itoa(ProtocolVersion) && !bootstrapPath(r.URL.Path) {
			refuse(w, fmt.Sprintf("%s speaks protocol %d and the hub %s: run hagos machine sync %s on the hub", LocalName(), ProtocolVersion, config.FirstNonEmpty(p, "none"), LocalName()),
				http.StatusPreconditionFailed)
			return
		}
		if r.Method == http.MethodPost && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(w, "send JSON", http.StatusUnsupportedMediaType)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// caller is whois for addr, kept for a minute per IP: a hub's phone app
// asks several times a second while you look at an agent.
func (s *APIServer) caller(ctx context.Context, addr string) (Caller, error) {
	ip, _, err := net.SplitHostPort(addr)
	if err != nil {
		return Caller{}, err
	}
	s.mu.Lock()
	c, ok := s.callers[ip]
	s.mu.Unlock()
	if ok && time.Since(c.at) < time.Minute {
		return c.c, c.err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	who, err := s.whois(ctx, addr)
	if ctx.Err() != nil && err != nil {
		return Caller{}, err // not kept: the next call may get an answer
	}
	s.mu.Lock()
	if len(s.callers) > 256 {
		clear(s.callers)
	}
	s.callers[ip] = callerCache{c: who, err: err, at: time.Now()}
	s.mu.Unlock()
	return who, err
}

func (s *APIServer) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no streaming here", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	_ = s.deps.Events(r.Context(), func(line []byte) error {
		if _, err := fmt.Fprintf(w, "data: %s\n\n", bytes.TrimSpace(line)); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	})
}

func (s *APIServer) handleAttach(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxAttachBody)
	var body struct {
		Files []AttachFile `json:"files"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Files) == 0 {
		http.Error(w, `send {"files": [{"name", "data"}]}`, http.StatusBadRequest)
		return
	}
	for i := range body.Files {
		body.Files[i].Name = AttachName(body.Files[i].Name)
	}
	paths, err := s.deps.Keep(body.Files)
	if err != nil {
		http.Error(w, "could not keep the files: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeAPIJSON(w, map[string][]string{"paths": paths})
}

func writeAPIJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// Serve keeps the API listening on this machine's tailnet address while it
// has someone to serve (a hub that set it up, machines that join it), until
// ctx ends. It looks again every minute: Tailscale may come up after the
// watch service and its address may change. Whether there is someone to
// serve is two files to look at, so that is checked every few seconds: the
// first invite or the first hub does not wait a minute.
// wantListenAddrs returns the TCP addresses APIServer.Serve should bind.
// When s.deps.Listen is set (e.g. "127.0.0.1:8401" behind a reverse proxy),
// the tailnet address is also kept so tailnet members are not cut off,
// unless s.deps.Listen is already a wildcard binding the same port.
func (s *APIServer) wantListenAddrs(ctx context.Context) []string {
	if !ServesAPI() {
		return nil
	}
	var addrs []string
	tailAddr := APIAddr(ctx)
	if s.deps.Listen != "" {
		addrs = append(addrs, s.deps.Listen)
		if tailAddr != "" && tailAddr != s.deps.Listen {
			lh, lp, lerr := net.SplitHostPort(s.deps.Listen)
			_, tp, terr := net.SplitHostPort(tailAddr)
			wildcardSamePort := lerr == nil && terr == nil && lp == tp && (lh == "" || lh == "0.0.0.0" || lh == "::")
			if !wildcardSamePort {
				addrs = append(addrs, tailAddr)
			}
		}
	} else if tailAddr != "" {
		addrs = append(addrs, tailAddr)
	}
	return addrs
}

func (s *APIServer) Serve(ctx context.Context) {
	srvs := map[string]*http.Server{}
	lastErr := map[string]string{}
	closeAll := func() {
		for a, srv := range srvs {
			_ = srv.Close()
			delete(srvs, a)
		}
	}
	check := func() {
		want := s.wantListenAddrs(ctx)
		wantSet := map[string]bool{}
		for _, a := range want {
			wantSet[a] = true
		}
		for a, srv := range srvs {
			if !wantSet[a] {
				_ = srv.Close()
				delete(srvs, a)
				delete(lastErr, a)
			}
		}
		for _, a := range want {
			if _, ok := srvs[a]; ok {
				continue
			}
			ln, err := net.Listen("tcp", a)
			if err != nil {
				if err.Error() != lastErr[a] {
					fmt.Printf("%s  node API (%s): %v (hubs use ssh)\n", time.Now().Format("15:04:05"), a, err)
					lastErr[a] = err.Error()
				}
				continue
			}
			srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
			go func(srv *http.Server) { _ = srv.Serve(ln) }(srv)
			srvs[a] = srv
			delete(lastErr, a)
			fmt.Printf("%s  node API on %s\n", time.Now().Format("15:04:05"), a)
		}
	}
	check()
	wanted, checked, tries := ServesAPI(), time.Now(), 0
	if !(wanted && len(srvs) == 0) {
		tries = -1
	}
	t := time.NewTicker(serveLook)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			closeAll()
			return
		case <-t.C:
			if w := ServesAPI(); w != wanted || time.Since(checked) >= serveRetry(tries) {
				check()
				wanted, checked = w, time.Now()
				if wanted && len(srvs) == 0 {
					tries++
				} else {
					tries = -1
				}
			}
		}
	}
}

// serveRetry is how long Serve waits before it looks again, after tries
// looks that found no address to listen on (-1: it listens, or has nobody
// to serve). At boot the watch service often starts before Tailscale has
// an address, so soon: 5 s, then twice as long each time, up to a minute.
func serveRetry(tries int) time.Duration {
	if tries < 0 {
		return time.Minute
	}
	return min(serveLook<<min(tries, 4), time.Minute)
}

// serveLook is how often Serve looks for a first hub or invite.
var serveLook = 5 * time.Second

// --- the client, on a hub ---

// ErrNoAPI says a machine has no node API this hub can use now: ssh then.
var ErrNoAPI = errors.New("no node API")

// How long a hub uses ssh after the API of a machine failed. Nothing
// listening there is most often its watch service starting again (machine
// sync): try again soon. Anything else (a timeout, as when the Tailscale ACL
// does not let the hub in; this hub not let in) waits longer, so commands
// do not wait for it each time.
const (
	apiRetry        = 10 * time.Minute
	apiRetryRefused = 30 * time.Second
)

// apiState is what a hub knows of a machine's API, kept in the state dir
// so every Hagos command on the hub knows it.
type apiState struct {
	Addr     string    `json:"addr"`
	FailedAt time.Time `json:"failed_at,omitzero"`
	RetryAt  time.Time `json:"retry_at,omitzero"` // ssh until then
	Why      string    `json:"why,omitempty"`
}

func apiStatePath(machine string) string {
	return filepath.Join(config.StateDir(), "fleet", config.Slugify(machine, 60)+".api.json")
}

func loadAPIState(machine string) apiState {
	var st apiState
	if data, err := os.ReadFile(apiStatePath(machine)); err == nil {
		_ = json.Unmarshal(data, &st)
	}
	return st
}

func saveAPIState(machine string, st apiState) {
	path := apiStatePath(machine)
	if st.Addr == "" {
		_ = os.Remove(path)
		return
	}
	data, _ := json.Marshal(st)
	if os.MkdirAll(filepath.Dir(path), 0o755) == nil {
		_ = config.WriteFileAtomic(path, data, 0o644)
	}
}

// SaveAPIAddr keeps where m's API is, as m said (node info, node events).
// "" forgets it: m has none (an older Hagos, or no hub set it up).
func SaveAPIAddr(machine, addr string) {
	st := loadAPIState(machine)
	if st.Addr == addr {
		return
	}
	saveAPIState(machine, apiState{Addr: addr}) // a new address gets a fresh try
}

func markAPIFailed(machine, why string, after time.Duration) {
	st := loadAPIState(machine)
	if st.Addr == "" {
		return
	}
	st.FailedAt, st.RetryAt, st.Why = time.Now(), time.Now().Add(after), why
	saveAPIState(machine, st)
}

// APIStatus says how a hub reaches m: "tunnel", "api", or "ssh" with why not the API.
func (m Machine) APIStatus() (via, why string) {
	if m.Tunnel {
		return "tunnel", ""
	}
	st := loadAPIState(m.Name)
	switch {
	case m.Local:
		return "", ""
	case st.Addr == "":
		return "ssh", "no node API (an older Hagos, or not synced since)"
	case time.Now().Before(st.RetryAt):
		return "ssh", st.Why
	}
	return "api", ""
}

// NoAPI tells whether m has no node API at all (an older Hagos, not
// synced since, or this machine), as opposed to one that failed a moment
// ago: API gives ErrNoAPI for both.
func (m Machine) NoAPI() bool {
	return !m.Tunnel && (m.Local || loadAPIState(m.Name).Addr == "")
}

// hasAPI tells whether m has an API worth trying now.
func (m Machine) hasAPI() bool {
	via, _ := m.APIStatus()
	return via == "api" || via == "tunnel"
}

// A redirect could send a join token or attachment to another host, or
// reach another route on watch.sock when the machine uses a tunnel.
func stopRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

var apiClient = &http.Client{
	CheckRedirect: stopRedirect,
	Transport: &http.Transport{
		Proxy: nil, // the tailnet, never an HTTP proxy (only HAGOS_TAILNET_PROXY)
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return dialTailnet(ctx, &net.Dialer{Timeout: 3 * time.Second}, addr)
		},
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     time.Minute,
	},
}

// API sends a request to m's node API. ErrNoAPI when m has none, or it
// failed a moment ago. A failure of the API itself (not reachable, this
// hub not let in, another protocol) is remembered for a while, so the
// next calls go straight to ssh. The caller closes the body.
func (m Machine) API(ctx context.Context, method, path string, body io.Reader, header http.Header) (*http.Response, error) {
	if !m.hasAPI() {
		return nil, ErrNoAPI
	}
	return m.api(ctx, method, path, body, header)
}

// JSONHeader is the header of a request with a JSON body.
func JSONHeader() http.Header { return http.Header{"Content-Type": {"application/json"}} }

func (m Machine) api(ctx context.Context, method, path string, body io.Reader, header http.Header) (*http.Response, error) {
	if m.Tunnel {
		return m.tunnelAPI(ctx, method, path, body, header)
	}
	st := loadAPIState(m.Name)
	if st.Addr == "" || m.Local {
		return nil, ErrNoAPI
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+st.Addr+path, body)
	if err != nil {
		return nil, err
	}
	maps.Copy(req.Header, header)
	req.Header.Set(ProtocolHeader, strconv.Itoa(ProtocolVersion))
	resp, err := apiClient.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			after := apiRetry
			if errors.Is(err, syscall.ECONNREFUSED) {
				after = apiRetryRefused
			}
			markAPIFailed(m.Name, err.Error(), after)
		}
		return nil, fmt.Errorf("%s: node API: %w", m.Name, err)
	}
	if resp.Header.Get(refusedHeader) != "" {
		msg := apiError(resp)
		markAPIFailed(m.Name, msg, apiRetry)
		return nil, &RefusedError{fmt.Sprintf("%s: node API: %s", m.Name, msg)}
	}
	return resp, nil
}

// RefusedError is the node API saying no to this hub: it is not one of the
// machine's hubs, or speaks another protocol. Trying again does not help;
// machine sync does.
type RefusedError struct{ Msg string }

func (e *RefusedError) Error() string { return e.Msg }

// apiError reads an error answer, and closes it.
func apiError(resp *http.Response) string {
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return config.FirstNonEmpty(strings.TrimSpace(string(data)), resp.Status)
}

// apiJSON GETs path from m's API into v.
func (m Machine) apiJSON(ctx context.Context, path string, v any) error {
	resp, err := m.API(ctx, http.MethodGet, path, nil, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", m.Name, apiError(resp))
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		markAPIFailed(m.Name, "unexpected answer: "+err.Error(), apiRetry)
		return fmt.Errorf("%s: node API: unexpected answer: %w", m.Name, err)
	}
	return nil
}

// ProbeAPI checks m's API now, also when it failed a moment ago (machine
// sync just set it up), and says where it is.
func ProbeAPI(ctx context.Context, m Machine) (string, error) {
	resp, err := m.api(ctx, http.MethodGet, "/v1/info", nil, nil)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: node API: %s", m.Name, apiError(resp))
	}
	resp.Body.Close()
	st := loadAPIState(m.Name)
	st.FailedAt, st.RetryAt, st.Why = time.Time{}, time.Time{}, ""
	saveAPIState(m.Name, st)
	return st.Addr, nil
}

// SendAttachments hands files for new work to m, which keeps them until
// the work starts there, and returns their paths on m. Over the API, or
// ssh (`hagos node put-attach`).
func SendAttachments(ctx context.Context, m Machine, files []AttachFile) ([]string, error) {
	body, err := json.Marshal(map[string]any{"files": files})
	if err != nil {
		return nil, err
	}
	var out struct {
		Paths []string `json:"paths"`
	}
	resp, err := m.API(ctx, http.MethodPost, "/v1/attach", bytes.NewReader(body), JSONHeader())
	if err == nil {
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s: %s", m.Name, apiError(resp))
		}
		defer resp.Body.Close()
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			return nil, fmt.Errorf("%s: unexpected answer: %w", m.Name, err)
		}
	} else {
		data, err := m.Output(ctx, bytes.NewReader(body), "node", "put-attach")
		if err != nil {
			if strings.Contains(err.Error(), "unknown node command") {
				return nil, fmt.Errorf("%s runs an older Hagos, which cannot take attached files: hagos machine sync %s", m.Name, m.Name)
			}
			return nil, err
		}
		if err := json.Unmarshal(data, &out); err != nil {
			return nil, fmt.Errorf("%s: unexpected answer from hagos node put-attach: %w", m.Name, err)
		}
	}
	if len(out.Paths) != len(files) {
		return nil, fmt.Errorf("%s kept %d of %d files", m.Name, len(out.Paths), len(files))
	}
	return out.Paths, nil
}

// readSSE calls line with the data of each event of a server-sent event
// stream, until it ends.
func readSSE(r io.Reader, line func([]byte)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
	for sc.Scan() {
		if data, ok := bytes.CutPrefix(sc.Bytes(), []byte("data:")); ok {
			line(bytes.TrimSpace(data))
		}
	}
	return sc.Err()
}
