package phone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/harness"
	"github.com/haplydev/hagos/internal/loop"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/sent"
	"github.com/haplydev/hagos/internal/usage"
	"github.com/haplydev/hagos/internal/voice"
)

// The phone app: a small web app and API in the watch service. It lists the
// agents, shows what one is doing, sends it a reply or a key press, starts
// new work and cleans up finished worktrees. It listens on 127.0.0.1 only; `hagos phone` puts it on
// your tailnet with tailscale serve, which also tells us who is calling, and
// adds the path key that shows the request came through it (pathkey.go).
// Only the tailnet user that owns this Mac gets in, and it can only do
// these fixed things, never run a shell.

const (
	LocalPort = 8399 // the watch service listens here, on 127.0.0.1
	TailPort  = 8400 // HTTPS port on the tailnet name
)

// PRSummary is the cached pull-request summary shown for an agent in GET /api/state.
type PRSummary struct {
	Number int
	URL    string
	Status string
	Head   string
	Wait   *MergeWait
}

// MergeWait is a stalled auto-merge observed by the worktree's watch.
type MergeWait struct {
	Reason string    `json:"reason"`
	Next   string    `json:"next"`
	Since  time.Time `json:"since"`
}

// GCItem is one worktree shown in the phone's GC view.
type GCItem struct {
	Name string `json:"name"`
	Repo string `json:"repo"`
	Path string `json:"path"`
	Why  string `json:"why"`
}

// Deps holds all explicit dependencies required by Server.
type Deps struct {
	StaticFS        fs.FS // phone/ static files (embedded by package main)
	Cfg             config.Config
	Session         string
	Mux             mux.Mux
	Subcommands     map[string]bool
	IsNonPromptTask func(word string) bool
	RepoChoices     func(text string) (RepoChoices, error)
	ReviewTabIDs    func(wss []mux.Workspace, agents []mux.Agent) map[string]bool
	ReviewState     func(r *git.Repo, cfg config.Config, reviewing bool) string
	CfgFor          func(r *git.Repo) config.Config
	DescribeWork    func(kind, title, path string) string
	ReadTaskJSON    func(worktree string) *fleet.EventTask
	FindPR          func(path, branch string) *PRSummary
	WaitingPR       func(path, branch, pane string) *PRSummary
	// MergeLook tells whether the PR of ag's branch can merge now, and
	// Merge merges it when it can and its last commit is still head
	// (merge.go). nil: no Merge button.
	MergeLook func(ag mux.Agent, r *git.Repo) (*MergeState, error)
	Merge     func(ag mux.Agent, r *git.Repo, head string) (MergeResult, error)
	// AppLook tells what Open app and Stop would do to the dev server of
	// the worktree ag works in (app.go). nil: no Open app button.
	AppLook func(ag mux.Agent, r *git.Repo) AppLook
	// Diff is what the branch ag works on changed, and Comment sends what
	// you wrote on its lines to ag (diff.go). nil: no Diff page.
	Diff         func(ag mux.Agent, r *git.Repo) (*Diff, error)
	Comment      func(ag mux.Agent, r *git.Repo, comments []DiffComment) (string, error)
	LostWork     func(r *git.Repo, cfg config.Config) []string
	StartDestroy func(self, repo string, args []string, delay string) error
	ShowPhotos   func(h mux.Mux, ag mux.Agent, rels []string)
	EmitFailed   func(repo, text, errMsg string)
	TryLockGC    func() bool
	UnlockGC     func()
	GCPlan       func() (remove, keep []GCItem)
	GCRemove     func(path string) error
	// Messages reads what you and ag said to each other, from its newest
	// session log, for the Chat tab: oldest first, at most a few hundred,
	// and more is how many older ones were left out. The slice is the
	// caller's. readable is false when Hagos can not read the logs of ag's
	// harness. nil: no chat.
	Messages func(ag mux.Agent) (msgs []Message, more int, readable bool)
	// SawReply notes that the phone showed ag's last finished reply
	// (ag.Reply), so auto gc counts it as seen. live are all the agents
	// there are now. nil: not kept.
	SawReply func(ag mux.Agent, live []mux.Agent) error
	// Plugins lists the hub's plugins for the config editor without running them.
	Plugins func(tables map[string]map[string]any) []Plugin
	// Pages are the plugins' pages the app links to (a plugin's describe
	// gives "page"), and HandlePage serves their files at
	// api/plugins/{plugin}/{file...}.
	Pages      func() []Page
	HandlePage http.HandlerFunc
	// HandleAction runs a plugin's action for its page:
	// POST api/plugins/{plugin}/actions/{action}.
	HandleAction http.HandlerFunc
	LoopTemplate loop.TemplateDeps
	// LoopRepeat is the prompt you started again whose start (an event
	// id) the notification "Make it a loop?" names. nil: none.
	LoopRepeat func(id string) (LoopRepeat, error)
	// Remotes are the other machines the watch service reaches now; the
	// app shows their agents too (remote.go). nil: only this machine's.
	Remotes func() []fleet.Machine
	// Machines are all machines and how they are, as hagos machine list
	// shows them, for GET /api/machines. nil: none.
	Machines func() []MachineRow
	// Queue is the queue in start order (hagos queue), for GET /api/state.
	// nil: no queue.
	Queue func() ([]QueueItem, error)
	// ChangeQueue applies a change to one item on the hub.
	ChangeQueue func(id int, action, version, text string) (string, error)
	// StreamOf is the workstream (hagos workstream) that work with task is
	// in, and whether it is the lead. "": none.
	StreamOf func(task *fleet.EventTask) (name string, lead bool)
	// Workstreams are the ones that have not ended, oldest first, for GET
	// /api/state. nil: none.
	Workstreams func() ([]Workstream, error)
	// WorkstreamPlan reads what the lead of a workstream wrote, and
	// WorkstreamGo is your yes to its plan, as you saw it: the one written
	// at plan (workstreams.go). Both give ErrNoWorkstream for a name
	// nobody has.
	WorkstreamPlan func(name string) (WorkstreamPlan, error)
	WorkstreamGo   func(name string, plan time.Time) (string, error)
	// WorkstreamRepos are the repos a new workstream for goal can have, the
	// likely ones first. WorkstreamStart checks a new one: it gives the
	// arguments that start it, without the goal, and what to call with its
	// name once it runs. repos and left (likely, but not taken) are paths
	// of WorkstreamRepos. nil: the app starts none.
	WorkstreamRepos func(goal string) ([]WorkRepo, error)
	WorkstreamStart func(goal string, repos, left []string) (args []string, started func(name string), err error)
	// WorkstreamList are the repos a workstream has (ticked) and can have.
	// WorkstreamChange puts some on its list and takes others off, by the
	// paths of WorkstreamList. nil: the app changes none.
	WorkstreamList   func(name string) ([]WorkRepo, error)
	WorkstreamChange func(name string, add, remove []string) (string, error)
	// Usage reads this machine's plan limits, as hagos usage shows them,
	// for GET /api/usage. nil: none.
	Usage func() []usage.PlanLimits
	// Hooks serves /hooks/... for other programs, like a deploy tool. It
	// has its own check (a token), not the tailnet login: HookGuard only
	// does the Host and JSON checks. nil: no hooks.
	Hooks http.Handler
	// Name is this hub's name for GET /api/hub (nil: use the host).
	// Version is its build, shown in the web app and returned by /api/hub.
	Name    func() string
	Version string
}

// Server serves the phone web app and HTTP API.
type Server struct {
	deps Deps
	// One start from the phone at a time, so several do not run their
	// prepare commands at once. Branch, worktree and port slot need no lock
	// here: Hagos takes start.lock for those, which holds across
	// processes (the CLI, the queue, other phone starts).
	startMu sync.Mutex

	mu      sync.Mutex
	jobs    []*Job
	owner   string // Tailscale login allowed in
	ownerAt time.Time
	// ownerTried is when the login was last looked up, also when that
	// failed. ownerMu lets one lookup run at a time, outside mu.
	ownerTried time.Time
	ownerMu    sync.Mutex
	repos      []string
	repoAt     map[string]string // owner/name → the repo's main checkout
	paths      []string          // every repo's main checkout
	newDirs    []string          // where a new repo can go (NewRepoDirs)
	reposAt    time.Time
	prs        map[string]prCache // by worktree path
	apps       map[string]appRun  // the last Open app or Stop, by worktree path
	merged     mergedCache        // the first page of your merged PRs

	defaults  atomic.Pointer[startDefaults]
	models    map[string]*looks[harness.AgentChoices] // by harness; the map does not change after New
	agentList looks[agentsReply]                      // the agents of this machine in GET /api/state
	loopList  looks[loopsReply]                       // the loops in GET /api/state
	loopsMu   sync.Mutex                              // finder is for one at a time
	finder    loop.Finder

	screens *Scrollback
	muxLook *mux.Snapshotter

	remote map[string]*remoteState // the agents of other machines, by machine

	machines kept[[]MachineRow] // GET /api/machines
	usage    kept[UsageReply]   // GET /api/usage
	streams  kept[streamsReply] // the workstreams in GET /api/state

	// guessMu lets one look for the repos of a workstream run at a time:
	// it asks git about each repo, and the app asks as you type.
	guessMu sync.Mutex

	line voice.PhoneLine // calls with Hagos (call.go)

	// The open issues of each repo, for the overview (issues.go).
	countsMu   sync.Mutex
	counts     map[string]IssueCount // by owner/name
	countsAt   time.Time             // when the last count was done
	counting   bool
	issueCount func(dir string) (open int, off bool, err error) // FetchIssueCount; tests replace it
	hagosCmd   func(args []string) *exec.Cmd                    // how a job runs Hagos: config.HagosInShell; tests replace it
	askModels  func(kind string) (harness.AgentChoices, bool)   // harness.ChoicesFor; tests replace it
}

// prCache is a worktree's PR as gh last saw it.
type prCache struct {
	pr      *PRSummary // nil: none
	checked time.Time
	busy    bool
}

// Page is a plugin's page the app links to, like the digest's morning
// summary.
type Page struct {
	Plugin string `json:"plugin"`
	Title  string `json:"title"` // the link's text: short, like "Summary"
	Href   string `json:"href"`  // relative to the app: api/plugins/<plugin>/
}

// Job is one start of new work from the phone.
type Job struct {
	ID       string    `json:"id"`
	Text     string    `json:"text"`
	Repo     string    `json:"repo"`
	Harness  string    `json:"harness"`
	Status   string    `json:"status"` // waiting, running, done, queued (no room: hagos queue), failed
	Log      string    `json:"log"`
	Name     string    `json:"name,omitempty"`     // the worktree, once known
	Warn     []string  `json:"warnings,omitempty"` // "!!" lines from prepare and the like
	Started  time.Time `json:"started"`
	RepoOnly bool      `json:"repoOnly,omitempty"` // a new repo with no agent to start
	Queue    int       `json:"queue,omitempty"`    // its number in the queue, when queued

	// A new loop template that Claude writes: its name, the draft once
	// done, and whether it is saved.
	Loop  string `json:"loop,omitempty"`
	Draft string `json:"draft,omitempty"`
	Saved bool   `json:"saved,omitempty"`
}

// New creates a phone Server with explicit dependencies.
func New(deps Deps) *Server {
	models := map[string]*looks[harness.AgentChoices]{}
	for _, h := range harness.All() {
		models[h.Name] = &looks[harness.AgentChoices]{}
	}
	rm := &Server{
		deps:       deps,
		models:     models,
		finder:     loop.Finder{Cfg: deps.Cfg},
		screens:    NewScrollback(deps.Mux),
		muxLook:    &mux.Snapshotter{},
		issueCount: FetchIssueCount,
		hagosCmd:   config.HagosInShell,
		askModels:  harness.ChoicesFor,
	}
	rm.defaults.Store(&startDefaults{deps.Cfg.Harness, deps.Cfg.DefaultRepo})
	rm.line.Config = voiceConfig
	rm.line.Commands = rm.callCommands
	return rm
}

// Screens returns the per-pane scrollback buffer used by the watch loop.
func (rm *Server) Screens() *Scrollback { return rm.screens }

// Serve starts listening on 127.0.0.1:LocalPort in the background.
func (rm *Server) Serve() {
	go rm.warm()
	srv := &http.Server{
		Addr:              fmt.Sprintf("127.0.0.1:%d", LocalPort),
		Handler:           rm.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if err := srv.ListenAndServe(); err != nil {
			fmt.Fprintf(os.Stderr, "phone app: %v\n", err)
		}
	}()
}

// warm looks at what the first visit after a start would else wait for: the
// login, the harnesses' models, the loops, the plugins' pages and the
// workstreams.
func (rm *Server) warm() {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "phone app: the first look failed: %v\n", r)
		}
	}()
	rm.OwnerLogin()
	rm.harnessChoices(context.Background(), rm.defaults.Load().harness)
	rm.startLoops()
	if rm.deps.Pages != nil {
		rm.deps.Pages()
	}
	rm.workstreams()
}

// Handler is all the watch service serves on LocalPort: the phone app
// behind Guard, under the path key (pathkey.go), and the hooks behind
// HookGuard.
func (rm *Server) Handler() http.Handler {
	// app is Mux with the routes only the phone gets (hub.go). The Mac key
	// gets Mux alone: the Mac app has no use for /api/hub.
	app := http.NewServeMux()
	rm.hubRoutes(app)
	m := rm.Mux()
	app.Handle("/", m)
	// Compress API and text responses for remote phone clients over Tailscale.
	// Mac loopback requests (macGuard) and the node API (Mux) stay uncompressed.
	var handler http.Handler = rm.Guard(gzipHandler(app))
	var hooks http.Handler
	if rm.deps.Hooks != nil {
		hooks = HookGuard(rm.deps.Hooks)
		top := http.NewServeMux()
		top.Handle("/hooks/", hooks)
		top.Handle("/", handler)
		handler = top
	}
	return keyed(handler, hooks, macGuard(m))
}

// Mux returns the HTTP handler mux for all phone API routes and static files.
func (rm *Server) Mux() *http.ServeMux {
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
	m := http.NewServeMux()
	if rm.deps.StaticFS != nil {
		m.Handle("GET /", staticFiles(rm.deps.StaticFS, rm.deps.Version))
	}
	m.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		rm.handleState(w, r, false)
	})
	// An agent on another machine (pane@machine) is that machine's to answer.
	fixed := func(rest string) func(*http.Request) string { return func(*http.Request) string { return rest } }
	// After h the next poll looks at the agents again, also when a look from
	// before the change still runs.
	changes := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			defer rm.agentList.changed()
			h(w, r)
		}
	}
	m.HandleFunc("GET /api/agents/{pane}/screen", rm.onMachine(rm.handleScreen, fixed("screen")))
	m.HandleFunc("GET /api/agents/{pane}/messages", rm.onMachine(rm.handleMessages, fixed("messages")))
	m.HandleFunc("GET /api/agents/{pane}/pr", rm.onMachine(rm.handlePR, fixed("pr")))
	m.HandleFunc("GET /api/agents/{pane}/pr/file", rm.onMachine(rm.handlePRFile, fixed("pr/file")))
	m.HandleFunc("GET /api/agents/{pane}/media", rm.onMachine(rm.handleMedia, fixed("media")))
	if rm.deps.MergeLook != nil && rm.deps.Merge != nil {
		m.HandleFunc("GET /api/agents/{pane}/merge", rm.onMachine(rm.handleMergeState, fixed("merge")))
		m.HandleFunc("POST /api/agents/{pane}/merge", changes(rm.onMachine(rm.handleMerge, fixed("merge"))))
	}
	if rm.deps.AppLook != nil {
		// Only for agents on this machine: canOpen is false for the others.
		m.HandleFunc("GET /api/agents/{pane}/app", rm.handleApp)
		m.HandleFunc("POST /api/agents/{pane}/app", rm.handleAppOpen)
		m.HandleFunc("POST /api/agents/{pane}/app/stop", rm.handleAppStop)
	}
	if rm.deps.Diff != nil && rm.deps.Comment != nil {
		m.HandleFunc("GET /api/agents/{pane}/diff", rm.onMachine(rm.handleDiff, fixed("diff")))
		m.HandleFunc("POST /api/agents/{pane}/comments", changes(rm.onMachine(rm.handleComments, fixed("comments"))))
	}
	m.HandleFunc("GET /api/agents/{pane}/upload/{name}", rm.onMachine(rm.handleUpload, func(r *http.Request) string {
		return "upload/" + url.PathEscape(r.PathValue("name"))
	}))
	m.HandleFunc("GET /api/agents/{pane}/commands", rm.onMachine(rm.handleCommands, fixed("commands")))
	m.HandleFunc("POST /api/agents/{pane}/prompt", changes(rm.onMachine(rm.handlePrompt, fixed("prompt"))))
	m.HandleFunc("POST /api/agents/{pane}/keys", changes(rm.onMachine(rm.handleKeys, fixed("keys"))))
	m.HandleFunc("POST /api/agents/{pane}/seen", rm.onMachine(rm.handleSeen, fixed("seen")))
	m.HandleFunc("POST /api/agents/{pane}/destroy", changes(rm.onMachine(rm.handleDestroy, fixed("destroy"))))
	m.HandleFunc("POST /api/start", rm.handleStart)
	rm.draftRoutes(m)
	m.HandleFunc("POST /api/todos/{id}/done", rm.handleTodoDone)
	m.HandleFunc("POST /api/repos", rm.handleNewRepo)
	m.HandleFunc("GET /api/jobs/{id}", rm.handleJob)
	m.HandleFunc("POST /api/loops/{repo}/{name}/{action}", rm.handleLoop)
	m.HandleFunc("GET /api/loops/{repo}/{name}/prompt", rm.handleLoopPrompt)
	m.HandleFunc("GET /api/loops/{repo}/{name}/settings", rm.handleLoopSettings)
	m.HandleFunc("POST /api/loops/{repo}/{name}/settings", rm.handleLoopEdit)
	m.HandleFunc("GET /api/loop-templates/{name}", rm.handleTemplateSettings)
	m.HandleFunc("POST /api/loop-templates/{name}", rm.handleTemplateEdit)
	m.HandleFunc("POST /api/loop-templates/{name}/remove", rm.handleTemplateRemove)
	m.HandleFunc("GET /api/loops/templates/{name}", rm.handleLoopPrompt)
	m.HandleFunc("GET /api/loops/choices", rm.handleLoopChoices)
	m.HandleFunc("POST /api/loops", rm.handleLoopTurn)
	m.HandleFunc("POST /api/loops/once", rm.handleLoopOnce)
	m.HandleFunc("POST /api/loops/new", rm.handleLoopNew)
	m.HandleFunc("POST /api/loops/new/{id}", rm.handleLoopSave)
	m.HandleFunc("GET /api/loops/repeat/{id}", rm.handleLoopRepeat)
	m.HandleFunc("GET /api/gc", rm.handleGCPlan)
	m.HandleFunc("POST /api/gc", rm.handleGC)
	if rm.deps.HandlePage != nil {
		m.HandleFunc("GET /api/plugins/{plugin}/{file...}", rm.deps.HandlePage)
	}
	if rm.deps.HandleAction != nil {
		m.HandleFunc("POST /api/plugins/{plugin}/actions/{action}", rm.deps.HandleAction)
	}
	m.HandleFunc("GET /api/machines", rm.handleMachines)
	m.HandleFunc("GET /api/usage", rm.handleUsage)
	if rm.deps.WorkstreamPlan != nil && rm.deps.WorkstreamGo != nil {
		m.HandleFunc("GET /api/workstreams/{name}", rm.handleWorkstream)
		m.HandleFunc("POST /api/workstreams/{name}/go", rm.handleWorkstreamGo)
	}
	if rm.startsWorkstreams() {
		m.HandleFunc("POST /api/workstreams", rm.handleWorkstreamNew)
		m.HandleFunc("POST /api/workstreams/repos", rm.handleWorkstreamRepos)
	}
	if rm.changesWorkstreams() {
		m.HandleFunc("GET /api/workstreams/{name}/repos", rm.handleWorkstreamList)
		m.HandleFunc("POST /api/workstreams/{name}/repos", rm.handleWorkstreamChange)
	}
	m.HandleFunc("GET /api/merged", rm.handleMerged)
	m.HandleFunc("GET /api/issues", rm.handleIssues)
	m.HandleFunc("GET /api/issues/counts", rm.handleIssueCounts)
	m.HandleFunc("GET /api/push", rm.handlePushKey)
	m.HandleFunc("POST /api/push", rm.handlePushSubscribe)
	m.HandleFunc("POST /api/push/pause", rm.handlePushPause)
	return m
}

// Guard lets a request in only when it is from the tailnet user that owns
// this Mac. tailscale serve removes any identity headers the caller sent
// and sets its own. Handler lets only requests with the path key get here,
// so the header is one tailscale serve set, not one a program on this Mac
// made up. The denial does not name the owner. The Host check stops DNS
// rebinding, and POSTs must be JSON, which a page on another site cannot
// send here without a CORS preflight we never answer.
func (rm *Server) Guard(next http.Handler) http.Handler {
	return guard(next, func(r *http.Request) bool {
		login := r.Header.Get("Tailscale-User-Login")
		owner := rm.OwnerLogin()
		return login != "" && owner != "" && login == owner
	})
}

// macGuard lets a request with the Mac key in (keyed checked the key):
// the checks of Guard, but no tailnet login, as it does not come through
// tailscale serve. The Mac app calls 127.0.0.1 or localhost, never the
// tailnet name, so only those are let in.
func macGuard(next http.Handler) http.Handler {
	g := guard(next, nil)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Host
		if hh, _, err := net.SplitHostPort(h); err == nil {
			h = hh
		}
		if h != "127.0.0.1" && h != "localhost" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		g.ServeHTTP(w, r)
	})
}

// guard does the checks of Guard. owner, when not nil, tells whether the
// tailnet user that owns this Mac calls.
func guard(next http.Handler, owner func(*http.Request) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !localRequest(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if owner != nil && !owner(r) {
			http.Error(w, "forbidden: only this Mac's Tailscale user can use this", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(w, "send JSON", http.StatusUnsupportedMediaType)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

// HookGuard lets a request to a hook in when it came to this machine
// itself (straight, or through tailscale serve or funnel) and is JSON. The
// hook checks who sent it. As in Guard, the Host check stops DNS rebinding,
// and JSON stops a form posted from a page on another site.
func HookGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !localRequest(r) {
			http.Error(w, "forbidden: send it to localhost or 127.0.0.1 (a proxy must send Host: localhost)", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(w, "send JSON (Content-Type: application/json)", http.StatusUnsupportedMediaType)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// localRequest tells whether r came from this machine, to a name of it:
// localhost, 127.0.0.1, or its tailnet name.
func localRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return false
	}
	h := r.Host
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	return strings.HasSuffix(h, ".ts.net") || h == "127.0.0.1" || h == "localhost"
}

// OwnerLogin is the Tailscale login of this Mac's user (you@github). It
// runs on many requests (the phone API, shared pages), so it does not hold
// mu while tailscale answers. A known login is used at once and looked up
// again beside it every ownerFresh; a failed lookup is tried again only
// after ownerRetry.
func (rm *Server) OwnerLogin() string {
	rm.mu.Lock()
	owner := rm.owner
	fresh := (owner != "" && time.Since(rm.ownerAt) < ownerFresh) || time.Since(rm.ownerTried) < ownerRetry
	rm.mu.Unlock()
	if fresh {
		return owner
	}
	if owner != "" {
		if rm.ownerMu.TryLock() {
			go func() {
				defer rm.ownerMu.Unlock()
				rm.lookUpOwner()
			}()
		}
		return owner
	}
	// Not known yet: wait for the one lookup.
	rm.ownerMu.Lock()
	defer rm.ownerMu.Unlock()
	rm.mu.Lock()
	if rm.owner != "" || time.Since(rm.ownerTried) < ownerRetry {
		owner = rm.owner
		rm.mu.Unlock()
		return owner
	}
	rm.mu.Unlock()
	return rm.lookUpOwner()
}

const (
	ownerFresh = 5 * time.Minute
	ownerRetry = 30 * time.Second
)

// ownerLookup asks tailscale for this Mac's login; tests replace it.
var ownerLookup = func() (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tailscale", "status", "--json").Output()
	if err != nil {
		return "", false
	}
	var st struct {
		Self struct {
			UserID json.Number `json:"UserID"`
		} `json:"Self"`
		User map[string]struct {
			LoginName string `json:"LoginName"`
		} `json:"User"`
	}
	if json.Unmarshal(out, &st) != nil {
		return "", false
	}
	u, ok := st.User[st.Self.UserID.String()]
	return u.LoginName, ok && u.LoginName != ""
}

// lookUpOwner runs ownerLookup and keeps what it found. Hold ownerMu.
func (rm *Server) lookUpOwner() string {
	login, ok := ownerLookup()
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.ownerTried = time.Now()
	if ok {
		rm.owner, rm.ownerAt = login, rm.ownerTried
	}
	return rm.owner
}

// Agent is one active agent row returned in GET /api/state.
type Agent struct {
	Pane        string     `json:"pane"`
	Name        string     `json:"name"`
	Repo        string     `json:"repo"`
	Branch      string     `json:"branch"`
	Kind        string     `json:"kind"`
	Status      string     `json:"status"`
	Description string     `json:"description"`
	Review      string     `json:"review"`
	URL         string     `json:"url,omitempty"`     // when shared on the tailnet
	CanOpen     bool       `json:"canOpen,omitempty"` // Open app works here (app.go)
	PR          string     `json:"pr,omitempty"`      // the branch's pull request
	PRNumber    int        `json:"prNumber,omitempty"`
	PRStatus    string     `json:"prStatus,omitempty"` // see PRStatus
	MergeWait   *MergeWait `json:"mergeWait,omitempty"`
	Main        bool       `json:"main,omitempty"`       // runs in the repo's main checkout, so no destroy
	Started     string     `json:"started,omitempty"`    // when the agent started, RFC 3339
	Issue       string     `json:"issue,omitempty"`      // the GitHub issue it was started on: #30 or owner/name#30
	Machine     string     `json:"machine,omitempty"`    // another machine it runs on; Pane is then pane@machine
	Workstream  string     `json:"workstream,omitempty"` // the workstream it works in, also one that ended
	Lead        bool       `json:"lead,omitempty"`       // it leads Workstream
}

// agentsReply is one look at the agents of this machine.
type agentsReply struct {
	agents []Agent
	err    error
}

// loopsReply is one look at the configured loops and the names of the shared
// templates.
type loopsReply struct {
	rows      []loop.Row
	templates []string
}

// loopsTTL is how long the loops are kept: they need every repo's config and
// the logs of the last runs.
const loopsTTL = 15 * time.Second

// handleState answers all the dashboard shows. The slow parts are looked at
// side by side, and shared by all who ask (looks). When the machine is too
// busy to have them in lookWait, the last ones go out with "old", and the app
// asks again soon.
func (rm *Server) handleState(w http.ResponseWriter, r *http.Request, hub bool) {
	waitAgents := rm.agentList.start(0, func() agentsReply {
		agents, err := rm.agents()
		return agentsReply{agents, err}
	})
	waitLoops := rm.startLoops()
	defaults := rm.defaults.Load()
	kinds, choices, noModels := rm.harnessChoices(r.Context(), defaults.harness)
	pages := []Page{}
	if rm.deps.Pages != nil {
		pages = append(pages, rm.deps.Pages()...)
	}
	streams := rm.workstreams()

	mine, oldAgents, err := waitAgents(r.Context())
	if err == nil {
		err = mine.err
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	loops, oldLoops, err := waitLoops(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}

	// The rest is quick, so read it last: it is then as new as can be.
	queue, queueErr := rm.queueState()
	steps, stepsErr := todos()
	rm.mu.Lock()
	// The last 5 jobs, and drafts of new loops that are not saved, so a
	// draft stays on the phone until it is saved or thrown away.
	jobs := make([]Job, 0, len(rm.jobs))
	for _, v := range slices.Backward(rm.jobs) {
		j := *v
		if len(jobs) >= 5 && (j.Loop == "" || j.Saved || j.Status == "failed") {
			continue
		}
		j.Log = tail(j.Log, 4000)
		jobs = append(jobs, j)
	}
	rm.mu.Unlock()

	writeJSON(w, map[string]any{
		"old":           oldAgents || oldLoops || noModels,                      // something is from the last look, or not there yet
		"agents":        append(slices.Clip(mine.agents), rm.remoteAgents()...), // Clip: others read mine too, so append must copy
		"repos":         rm.repoNames(),
		"repoDirs":      tildes(rm.repoDirs()),
		"gh":            ghInstalled(),
		"defaultRepo":   defaults.repo,
		"editConfig":    hub,
		"call":          hub && rm.line.On(), // you can call Hagos: the app links to call.html
		"editPlugins":   hub && rm.deps.Plugins != nil,
		"kinds":         kinds,   // the harnesses that are installed
		"choices":       choices, // models and efforts of each harness
		"harness":       defaults.harness,
		"jobs":          jobs,
		"drafts":        drafts(), // ideas kept for later, newest first
		"todos":         steps,    // steps only you can do, not done yet
		"todosError":    stepsErr, // why they could not be read; "" when they could
		"loops":         loops.rows,
		"loopTemplates": loops.templates,
		"loopRunAgent":  true, // Run now accepts a harness, model and effort
		"queue":         queue,
		"manageQueue":   hub && rm.deps.ChangeQueue != nil,
		"queueError":    queueErr,      // why the queue could not be read; "" when it could
		"workstreams":   streams.items, // goals in more repos that have not ended, oldest first
		"streamsError":  streams.err,   // why they could not be read; "" when they could
		"newWorkstream": rm.startsWorkstreams(),
		"changeRepos":   rm.changesWorkstreams(), // of a workstream
		"pages":         pages,                   // the phone shows a link to each
		"machines":      rm.machineNames(),       // where new work can go; none: only here
	})
}

// choicesTTL is how long the models of a harness are kept here. Package
// harness keeps answers that require starting a CLI for longer.
const choicesTTL = time.Minute

// harnessChoices are the installed harnesses, with the models and efforts of
// each. Some are asked with a command that takes seconds or hangs (agy
// models), so only the first answer after a start is waited for, and not
// long: until it comes a harness has just its efforts, and missing is true.
func (rm *Server) harnessChoices(ctx context.Context, preferred string) (kinds []string, choices map[string]harness.AgentChoices, missing bool) {
	ctx, cancel := context.WithTimeout(ctx, lookWait)
	defer cancel()

	choices = map[string]harness.AgentChoices{}
	for _, h := range harness.All() {
		if !h.Installed() && h.Name != preferred {
			continue
		}
		kinds = append(kinds, h.Name)
		if !h.Model && h.Efforts == nil {
			continue
		}
		c, ok := rm.models[h.Name].soon(ctx, choicesTTL, func() harness.AgentChoices {
			c, _ := rm.askModels(h.Kind)
			return c
		})
		if !ok {
			c.Efforts, _ = harness.EffortsFor(h.Kind)
			missing = true
		}
		choices[h.Name] = c
	}
	return kinds, choices, missing
}

// startLoops looks at the loops when the last look is older than loopsTTL, or
// something in them changed (loopList.changed).
func (rm *Server) startLoops() func(context.Context) (loopsReply, bool, error) {
	return rm.loopList.start(loopsTTL, func() loopsReply {
		rm.loopsMu.Lock()
		defer rm.loopsMu.Unlock()

		defs, _ := rm.finder.Defs(nil)
		costs := usage.LoadCostCache()
		defer costs.Save()
		return loopsReply{loop.Rows(defs, costs), loop.TemplateNames()}
	})
}

func (rm *Server) configuredLoop(w http.ResponseWriter, r *http.Request) (loop.Def, bool) {
	rm.loopsMu.Lock()
	d, err := rm.finder.Find(r.PathValue("repo"), r.PathValue("name"))
	rm.loopsMu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return loop.Def{}, false
	}
	return d, true
}

// handleLoopPrompt reads just the selected prompt, keeping it out of the
// dashboard's regular state polls.
func (rm *Server) handleLoopPrompt(w http.ResponseWriter, r *http.Request) {
	var l config.LoopConfig
	if r.PathValue("repo") != "" {
		d, ok := rm.configuredLoop(w, r)
		if !ok {
			return
		}
		l = d.Loop
	} else {
		name := r.PathValue("name")
		if err := loop.CheckName(name); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		l.PromptFile = loop.TemplatePath(name)
	}
	prompt, err := l.PromptText()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		http.Error(w, err.Error(), http.StatusNotFound)
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
	case prompt == "":
		http.Error(w, "This loop has an empty prompt.", http.StatusBadRequest)
	default:
		writeJSON(w, map[string]string{"prompt": prompt})
	}
}

// handleLoop runs a loop now, pauses or resumes it, or marks its reports
// read.
func (rm *Server) handleLoop(w http.ResponseWriter, r *http.Request) {
	var agent loop.Agent
	if r.PathValue("action") == "run" && r.ContentLength != 0 {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		var body *loop.Agent
		if dec.Decode(&body) != nil || body == nil || dec.Decode(&struct{}{}) != io.EOF {
			http.Error(w, "send an object with optional harness, model and effort", http.StatusBadRequest)
			return
		}
		h, known := harness.For(body.Harness)
		if body.Harness != "" && !known {
			http.Error(w, "choose a known harness", http.StatusBadRequest)
			return
		}
		agent = *body
		agent.Harness = h.Name

		// A concurrent loop remove must either see this request or
		// finish before we look up the loop.
		unlock, err := config.LockHome()
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		defer unlock()
	}

	d, ok := rm.configuredLoop(w, r)
	if !ok {
		return
	}
	defer rm.loopList.changed() // show it on the next poll
	msg := ""
	var err error
	switch r.PathValue("action") {
	case "run":
		msg, err = loop.RunNowWithAgent(d, agent)
	case "pause", "resume":
		err = loop.Pause(d, r.PathValue("action") == "pause")
		msg = d.Name + " " + r.PathValue("action") + "d"
	case "read": // you opened its newest result
		loop.MarkRead(func(k string, _ *loop.Run) bool { return k == d.Key() })
	default:
		http.Error(w, "run, pause, resume or read", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]string{"message": msg})
}

// handleLoopSettings is what the loop editor shows for a repo's loop:
// the keys of your table, and what the loop has without them.
func (rm *Server) handleLoopSettings(w http.ResponseWriter, r *http.Request) {
	d, ok := rm.configuredLoop(w, r)
	if !ok {
		return
	}
	s, err := loop.SettingsOf(d)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, s)
}

// handleLoopEdit changes a repo's loop in your home config (loop.Edit).
// The body has the keys to change: {"every": "2h", "model": null}.
func (rm *Server) handleLoopEdit(w http.ResponseWriter, r *http.Request) {
	var values loop.Values
	if json.NewDecoder(r.Body).Decode(&values) != nil {
		http.Error(w, `send the keys to change, like {"every": "2h"}`, http.StatusBadRequest)
		return
	}
	d, ok := rm.configuredLoop(w, r)
	if !ok {
		return
	}
	msg, err := loop.Edit(d.Repo, d.Name, values)
	rm.loopList.changed() // show it on the next poll
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	fmt.Printf("phone loop: %s\n", strings.ReplaceAll(msg, "\n", "; "))
	writeJSON(w, map[string]string{"message": msg})
}

// loopDefs are the configured loops, for which ones use a template.
func (rm *Server) loopDefs() ([]loop.Def, []error) {
	rm.loopsMu.Lock()
	defer rm.loopsMu.Unlock()
	return rm.finder.Defs(nil)
}

// handleTemplateSettings is what the loop editor shows for a template:
// its settings, its prompt and the loops that use it.
func (rm *Server) handleTemplateSettings(w http.ResponseWriter, r *http.Request) {
	defs, _ := rm.loopDefs()
	s, err := loop.TemplateSettings(r.PathValue("name"), defs)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		http.Error(w, "there is no template "+r.PathValue("name"), http.StatusNotFound)
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		writeJSON(w, s)
	}
}

// handleTemplateEdit changes a template's settings and prompt
// (loop.EditTemplate), for every repo that uses it.
func (rm *Server) handleTemplateEdit(w http.ResponseWriter, r *http.Request) {
	var values loop.Values
	if json.NewDecoder(r.Body).Decode(&values) != nil {
		http.Error(w, `send the keys to change, like {"every": "2h"}`, http.StatusBadRequest)
		return
	}
	msg, err := loop.EditTemplate(r.PathValue("name"), values, rm.loopDefs)
	// The next poll shows it: its name, and the schedules of the loops that
	// use it.
	rm.loopList.changed()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		http.Error(w, "there is no template "+r.PathValue("name"), http.StatusNotFound)
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		fmt.Printf("phone loop: %s\n", msg)
		writeJSON(w, map[string]string{"message": msg})
	}
}

// handleTemplateRemove deletes a template that no loop uses.
func (rm *Server) handleTemplateRemove(w http.ResponseWriter, r *http.Request) {
	msg, err := loop.RemoveTemplate(r.PathValue("name"), rm.loopDefs)
	rm.loopList.changed()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	fmt.Printf("phone loop: %s\n", msg)
	writeJSON(w, map[string]string{"message": msg})
}

// loopRepo finds the repo for the phone's loop calls: a loop's repo, or
// one of repoNames.
func (rm *Server) loopRepo(name string, defs []loop.Def) (*git.Repo, error) {
	for _, d := range defs {
		if d.Repo.Name == name {
			return d.Repo, nil
		}
	}
	return config.FindRepoByName(rm.deps.Cfg, name)
}

// handleLoopChoices lists the loops ?repo= can turn on.
func (rm *Server) handleLoopChoices(w http.ResponseWriter, r *http.Request) {
	rm.loopsMu.Lock()
	defs, _ := rm.finder.Defs(nil)
	rm.loopsMu.Unlock()
	repo, err := rm.loopRepo(r.URL.Query().Get("repo"), defs)
	if err == nil {
		var choices []loop.Choice
		if choices, err = loop.Choices(repo); err == nil {
			writeJSON(w, map[string]any{"loops": choices})
			return
		}
	}
	http.Error(w, err.Error(), http.StatusBadRequest)
}

// handleLoopTurn is loop add or loop remove, {"repo", "name", "on",
// "force"}. When remove would take out more of your settings, it answers
// {"confirm": what}, and force removes it all.
func (rm *Server) handleLoopTurn(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Repo  string `json:"repo"`
		Name  string `json:"name"`
		On    bool   `json:"on"`
		Force bool   `json:"force"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Repo == "" || body.Name == "" {
		http.Error(w, `send {"repo", "name", "on"}`, http.StatusBadRequest)
		return
	}
	rm.loopsMu.Lock()
	defs, _ := rm.finder.Defs(nil)
	rm.loopsMu.Unlock()
	repo, err := rm.loopRepo(body.Repo, defs)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	msg, err := loop.Turn(repo, body.Name, body.On, body.Force)
	rm.loopList.changed() // show it on the next poll
	if ke := (*loop.KeysError)(nil); errors.As(err, &ke) {
		writeJSON(w, map[string]string{"confirm": ke.Error()})
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	fmt.Printf("phone loop: %s\n", strings.ReplaceAll(msg, "\n", "; "))
	writeJSON(w, map[string]string{"message": msg})
}

// handleLoopOnce starts one independent run. A tap in Templates sends
// template=true. Older pages and repo rows select the repo's loop first.
// harness, model and effort, when sent, replace the loop's for this run
// (loop.Def.WithAgent).
func (rm *Server) handleLoopOnce(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Repo     string `json:"repo"`
		Name     string `json:"name"`
		Template bool   `json:"template"`
		loop.Agent
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Repo == "" || body.Name == "" {
		http.Error(w, `send {"repo", "name"}`, http.StatusBadRequest)
		return
	}
	d, err := rm.onceLoop(body.Repo, body.Name, body.Template)
	if err == nil {
		d = d.WithAgent(body.Agent)
		err = d.CheckAgent()
	}
	var args []string
	if err == nil {
		args, err = loop.OnceArgs(d, time.Now())
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	j := rm.StartJob("loop "+d.Name, d.Repo.Name, d.Loop.HarnessName(), args)
	fmt.Printf("phone loop: one run of %s\n", d.Key())
	writeJSON(w, map[string]string{"id": j.ID, "message": fmt.Sprintf("Starting one run of %s in %s.", d.Name, d.Repo.Name)})
}

func (rm *Server) onceLoop(repo, name string, template bool) (loop.Def, error) {
	if template {
		// The picker uses the same owner/name list as new work. Resolve
		// just that checkout, without loading loops from every repo.
		path, ok := rm.repoPath(repo)
		if !ok {
			return loop.Def{}, fmt.Errorf("no repo called %q", repo)
		}
		r, err := git.Find(path)
		if err != nil {
			return loop.Def{}, err
		}
		return loop.OnceTemplate(r, name)
	}
	rm.loopsMu.Lock()
	defs, _ := rm.finder.Defs(nil)
	rm.loopsMu.Unlock()
	r, err := rm.loopRepo(repo, defs)
	if err != nil {
		return loop.Def{}, err
	}
	return loop.OnceLoop(r, name)
}

// handleLoopNew has Claude or Antigravity write a new loop template from what you want
// it to do, {"repo", "name", "want", "every", "at"}, like loop add does for
// a loop that is not there. every (day, week, merge; "" lets the helper
// pick) is how often it runs, at a time (RFC 3339) whose hour and weekday
// it runs at (default: now). It takes a while, so it is a job: the phone
// shows the draft when it is done, and POST /api/loops/new/{id} saves it.
func (rm *Server) handleLoopNew(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Repo  string    `json:"repo"`
		Name  string    `json:"name"`
		Want  string    `json:"want"`
		Every string    `json:"every"`
		At    time.Time `json:"at"`
		loop.Agent
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Repo == "" || strings.TrimSpace(body.Want) == "" {
		http.Error(w, `send {"repo", "name", "want"}`, http.StatusBadRequest)
		return
	}
	if body.At.IsZero() {
		body.At = time.Now()
	}
	rm.loopsMu.Lock()
	defs, _ := rm.finder.Defs(nil)
	rm.loopsMu.Unlock()
	repo, err := rm.loopRepo(body.Repo, defs)
	if err == nil {
		err = loop.CheckNew(repo, body.Name, rm.deps.LoopTemplate.HelperHarness)
	}
	var often loop.Often
	if err == nil {
		often, err = loop.NewOften(repo, body.Name, body.Every, body.At.Local())
	}
	agent := body.Agent
	if err == nil && !agent.IsZero() {
		cfg, _ := config.Load(repo)
		err = loop.Def{Cfg: cfg}.WithAgent(agent).CheckAgent()
	}
	var j *Job
	helper := ""
	if err == nil {
		cfg, _ := config.Load(repo)
		if rm.deps.LoopTemplate.HelperHarness != nil {
			helper = rm.deps.LoopTemplate.HelperHarness(cfg)
		}
		j = &Job{ID: strconv.FormatInt(time.Now().UnixNano(), 36), Text: "New loop " + body.Name,
			Repo: repo.Name, Harness: harness.Name(config.FirstNonEmpty(helper, "claude")), Status: "running", Started: time.Now(), Loop: body.Name}
		err = rm.AddDraft(j)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	fmt.Printf("phone loop: writing a template for %s\n", body.Name)
	go func() {
		// A hung helper must not keep the job running for good.
		ctx, cancel := context.WithTimeout(context.Background(), loopDraftTimeout)
		defer cancel()
		text, err := loop.DraftTemplate(ctx, repo, body.Name, strings.TrimSpace(body.Want), often, agent, jobWriter{rm, j}, rm.deps.LoopTemplate)
		rm.update(func() {
			if err != nil {
				j.Status = "failed"
				j.Log += err.Error()
				return
			}
			j.Status, j.Draft = "done", text
		})
	}()
	display := helper
	if rm.deps.LoopTemplate.HelperDisplayName != nil {
		display = rm.deps.LoopTemplate.HelperDisplayName(helper)
	}
	writeJSON(w, map[string]string{"id": j.ID, "message": fmt.Sprintf("%s is writing %s. The draft shows up here.", display, body.Name)})
}

// LoopRepeat is a prompt you started again, for the New loop sheet: GET
// /api/loops/repeat/{id}.
type LoopRepeat struct {
	Repo   string    `json:"repo"`   // the repo here, as the loop calls take it
	Name   string    `json:"name"`   // a name for the loop
	Prompt string    `json:"prompt"` // what the loop should do
	At     time.Time `json:"at"`     // its last start: a loop at that hour
}

// handleLoopRepeat is the prompt you started again that a "Make it a
// loop?" notification names.
func (rm *Server) handleLoopRepeat(w http.ResponseWriter, r *http.Request) {
	if rm.deps.LoopRepeat == nil {
		http.NotFound(w, r)
		return
	}
	rep, err := rm.deps.LoopRepeat(r.PathValue("id"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	writeJSON(w, rep)
}

// loopDraftTimeout is how long the helper gets to write a template from the
// phone, a retry included.
const loopDraftTimeout = 10 * time.Minute

// AddDraft adds the job of a new template, unless one with the same name
// is still being written. It takes out older drafts of the name that are
// not saved: a new try replaces them, also one the phone threw away or
// can no longer see.
func (rm *Server) AddDraft(j *Job) error {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if slices.ContainsFunc(rm.jobs, func(x *Job) bool { return x.Loop == j.Loop && x.Status == "running" }) {
		return fmt.Errorf("a template called %s is being written already", j.Loop)
	}
	rm.jobs = slices.DeleteFunc(rm.jobs, func(x *Job) bool { return x.Loop == j.Loop && !x.Saved })
	rm.jobs = append(rm.jobs, j)
	if len(rm.jobs) > 20 {
		rm.jobs = rm.jobs[len(rm.jobs)-20:]
	}
	return nil
}

// handleLoopSave writes the draft of a new loop job to
// ~/.config/hagos/loops. Turning it on or running it once are the
// usual loop calls after.
func (rm *Server) handleLoopSave(w http.ResponseWriter, r *http.Request) {
	var j *Job
	rm.mu.Lock()
	for _, x := range rm.jobs {
		if x.ID == r.PathValue("id") && x.Loop != "" {
			j = x
		}
	}
	var name, text string
	saved := false
	if j != nil {
		name, text, saved = j.Loop, j.Draft, j.Saved
	}
	rm.mu.Unlock()
	switch {
	case j == nil:
		http.Error(w, "no such draft", http.StatusNotFound)
		return
	case saved:
		writeJSON(w, map[string]string{"message": name + " is saved"})
		return
	case text == "":
		http.Error(w, "the draft is not done", http.StatusConflict)
		return
	}
	path, err := loop.SaveTemplate(name, text)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	rm.update(func() { j.Saved = true })
	rm.loopList.changed()
	fmt.Printf("phone loop: wrote %s\n", path)
	writeJSON(w, map[string]string{"message": "Saved " + config.Tilde(path)})
}

func sortGCItems(items []GCItem) []GCItem {
	out := make([]GCItem, len(items))
	copy(out, items)
	slices.SortFunc(out, func(a, b GCItem) int {
		if c := strings.Compare(a.Repo, b.Repo); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

// handleGCPlan is what hagos gc --all -n shows: the worktrees it would
// remove, and the ones it keeps.
func (rm *Server) handleGCPlan(w http.ResponseWriter, r *http.Request) {
	if rm.deps.TryLockGC != nil && !rm.deps.TryLockGC() {
		http.Error(w, "already cleaning up", http.StatusConflict)
		return
	}
	if rm.deps.UnlockGC != nil {
		defer rm.deps.UnlockGC()
	}
	var remove, keep []GCItem
	if rm.deps.GCPlan != nil {
		remove, keep = rm.deps.GCPlan()
	}
	writeJSON(w, map[string]any{"remove": sortGCItems(remove), "keep": sortGCItems(keep)})
}

// handleGC removes the worktrees the phone showed, {"paths": [...]}. It
// looks again first and only removes what gc still would, so nothing goes
// that got busy or changed since. The removing goes on after the answer.
func (rm *Server) handleGC(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paths []string `json:"paths"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Paths) == 0 {
		http.Error(w, "send {\"paths\": [...]} from GET /api/gc", http.StatusBadRequest)
		return
	}
	if rm.deps.TryLockGC != nil && !rm.deps.TryLockGC() {
		http.Error(w, "already cleaning up", http.StatusConflict)
		return
	}
	var remove []GCItem
	if rm.deps.GCPlan != nil {
		remove, _ = rm.deps.GCPlan()
	}
	var todo []GCItem
	for _, it := range remove {
		if slices.Contains(body.Paths, it.Path) {
			todo = append(todo, it)
		}
	}
	if len(todo) == 0 {
		if rm.deps.UnlockGC != nil {
			rm.deps.UnlockGC()
		}
		http.Error(w, "nothing to remove any more", http.StatusConflict)
		return
	}
	go func() {
		if rm.deps.UnlockGC != nil {
			defer rm.deps.UnlockGC()
		}
		for _, it := range todo {
			fmt.Printf("phone gc: removing %s\n", it.Path)
			if rm.deps.GCRemove != nil {
				if err := rm.deps.GCRemove(it.Path); err != nil {
					fmt.Fprintf(os.Stderr, "phone gc: could not remove %s: %v\n", it.Path, err)
				}
			}
		}
	}()
	msg := fmt.Sprintf("Removing %d worktree(s).", len(todo))
	if n := len(body.Paths) - len(todo); n > 0 {
		msg += fmt.Sprintf(" %d changed since, so they stay.", n)
	}
	writeJSON(w, map[string]string{"message": msg})
}

// agents is what hagos list shows, without the slow columns.
func (rm *Server) agents() ([]Agent, error) {
	if rm.deps.Mux == nil {
		return []Agent{}, nil
	}

	var wss []mux.Workspace
	var agents []mux.Agent
	var reviewTabs map[string]bool
	if look, failedLook := rm.muxLook.Try(rm.deps.Mux); look != nil {
		wss, agents = look.Workspaces, look.Agents
		if rm.deps.ReviewTabIDs != nil {
			reviewTabs = mux.WorktreeReviewTabs(wss, agents, look.Tabs)
		}
	} else {
		var err error
		wss, err = rm.deps.Mux.Workspaces()
		if err != nil {
			return nil, err
		}
		agents, err = rm.deps.Mux.Agents()
		if err != nil {
			return nil, err
		}
		rm.muxLook.NoteFallback(rm.deps.Mux, failedLook)
		if rm.deps.ReviewTabIDs != nil {
			reviewTabs = rm.deps.ReviewTabIDs(wss, agents)
		}
	}
	reviewing := map[string]bool{}
	for _, ag := range agents {
		if reviewTabs[ag.TabID] && (ag.AgentStatus == "working" || ag.AgentStatus == "blocked") {
			reviewing[ag.WorkspaceID] = true
		}
	}
	byID := map[string]mux.Workspace{}
	for _, w := range wss {
		byID[w.WorkspaceID] = w
	}
	agents = slices.DeleteFunc(slices.Clone(agents), func(ag mux.Agent) bool { return reviewTabs[ag.TabID] })

	// Each row starts about ten git processes, which is slow on a busy
	// machine when the rows wait for each other.
	out := make([]Agent, len(agents))
	InParallel(len(agents), agentRowsAtOnce, func(i int) {
		ag := agents[i]
		path := ag.Cwd
		if w := byID[ag.WorkspaceID]; w.Worktree != nil {
			path = w.Worktree.CheckoutPath
		}
		out[i] = rm.agentRow(ag, path, reviewing[ag.WorkspaceID])
	})
	return out, nil
}

// agentRowsAtOnce is how many agents agents looks at side by side.
const agentRowsAtOnce = 4

// agentRow is what the phone shows of ag, which works in path. reviewing
// tells whether a reviewer works there now.
func (rm *Server) agentRow(ag mux.Agent, path string, reviewing bool) Agent {
	p := Agent{Pane: ag.PaneID, Name: filepath.Base(path), Kind: ag.Kind, Status: ag.AgentStatus, Review: "-"}
	if rm.deps.DescribeWork != nil {
		p.Description = rm.deps.DescribeWork(ag.Kind, ag.Title, path)
	}
	r, err := git.Find(path)
	if err != nil {
		return p
	}

	p.Repo, p.Branch = git.OwnerName(r.Primary), r.Branch
	if st, ok := config.LoadShare(r.Checkout); ok {
		p.URL = st.URL
	}
	if r.Checkout == r.Primary {
		p.Name, p.Main = "main", true
		return p
	}

	if t, ok := git.AgentStarted(r.Checkout); ok {
		p.Started = t.Format(time.RFC3339)
	}
	if rm.deps.ReadTaskJSON != nil {
		t := rm.deps.ReadTaskJSON(r.Checkout)
		if t != nil && t.Kind == "github" {
			p.Issue = t.ID
		}
		if t != nil && rm.deps.StreamOf != nil {
			p.Workstream, p.Lead = rm.deps.StreamOf(t)
		}
	}
	cfg := rm.deps.Cfg
	if rm.deps.CfgFor != nil {
		cfg = rm.deps.CfgFor(r)
	}
	p.CanOpen = rm.canOpen(cfg)
	if rm.deps.ReviewState != nil {
		p.Review = rm.deps.ReviewState(r, cfg, reviewing)
	}
	if pr := rm.agentPR(r.Checkout, r.Branch, ag, reviewing); pr != nil {
		p.PR, p.PRNumber, p.PRStatus, p.MergeWait = pr.URL, pr.Number, pr.Status, pr.Wait
	}
	return p
}

// agentPR joins the watch's observation with the phone's cached PR. The
// watch may know the PR first, but never reuse a wait across a push or PR.
func (rm *Server) agentPR(path, branch string, ag mux.Agent, reviewing bool) *PRSummary {
	pr := rm.branchPR(path, branch)
	if rm.deps.WaitingPR == nil || reviewing || (ag.AgentStatus != "idle" && ag.AgentStatus != "done") {
		return pr
	}
	wait := rm.deps.WaitingPR(path, branch, ag.PaneID)
	if pr == nil {
		return wait
	}
	if wait == nil || pr.URL != wait.URL || pr.Head != wait.Head || pr.Status == "closed" || pr.Status == "merged" {
		return pr
	}
	summary := *pr
	summary.Wait = wait.Wait
	return &summary
}

// branchPR is the branch's newest PR, or nil. gh is slow, so it answers
// from a cache and asks gh again in the background.
func (rm *Server) branchPR(path, branch string) *PRSummary {
	if rm.deps.FindPR == nil {
		return nil
	}
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if rm.prs == nil {
		rm.prs = map[string]prCache{}
	}
	c := rm.prs[path]
	if !c.busy && time.Since(c.checked) > time.Minute {
		c.busy = true
		go func() {
			pr := rm.deps.FindPR(path, branch)
			rm.mu.Lock()
			rm.prs[path] = prCache{pr: pr, checked: time.Now()}
			rm.mu.Unlock()
		}()
		rm.prs[path] = c
	}
	return c.pr
}

// repoNames are the repos you can start work in as owner/name, default_repo
// first. --repo takes them as they are.
func (rm *Server) repoNames() []string {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.findRepos()
	return rm.repos
}

// repoPath is the main checkout of the repo named owner/name, as
// repoNames has it.
func (rm *Server) repoPath(name string) (string, bool) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.findRepos()
	p, ok := rm.repoAt[name]
	return p, ok
}

// repoDirs are the folders a new repo can go in, new_repos_dir first.
func (rm *Server) repoDirs() []string {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.findRepos()
	return rm.newDirs
}

// findRepos looks for repos at most once a minute. rm.mu is held.
func (rm *Server) findRepos() {
	if rm.repos != nil && time.Since(rm.reposAt) < time.Minute {
		return
	}
	known := config.WorkRepos(rm.deps.Cfg)
	rm.repos = []string{}
	rm.repoAt = map[string]string{}
	rm.paths = []string{}
	for _, kr := range known {
		name := git.OwnerName(kr.Path)
		rm.repos = append(rm.repos, name)
		rm.paths = append(rm.paths, kr.Path)
		if _, ok := rm.repoAt[name]; !ok {
			rm.repoAt[name] = kr.Path
		}
	}
	slices.Sort(rm.repos) // by owner, then name
	rm.repos = slices.Compact(rm.repos)
	rm.newDirs = NewRepoDirs(rm.deps.Cfg, known)
	rm.reposAt = time.Now()
}

func tildes(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = config.Tilde(p)
	}
	return out
}

func ghInstalled() bool {
	_, err := exec.LookPath("gh")
	return err == nil
}

// handleNewRepo makes a new repo, {"name", "dir", "github", "text",
// "harness", "model", "effort"}: a folder in dir (one of repoDirs; "" for
// the first) with git init, a README.md and a first commit. github also
// makes a private GitHub repo and pushes to it. With text, an agent starts
// on it: in a worktree when the repo is on GitHub, so it can open PRs,
// else in the main checkout, as there is nowhere to push.
func (rm *Server) handleNewRepo(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name   string `json:"name"`
		Dir    string `json:"dir"`
		GitHub bool   `json:"github"`
		Text   string `json:"text"`
		harnessBody
		Model  string `json:"model"`
		Effort string `json:"effort"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || strings.TrimSpace(body.Name) == "" {
		http.Error(w, `send {"name", "dir", "github", "text"}`, http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(body.Name)
	if err := CheckRepoName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Only the folders the phone is shown: it must not write just anywhere.
	dirs := rm.repoDirs()
	dir := ""
	for _, d := range dirs {
		if body.Dir == "" || config.SamePath(config.ExpandHome(body.Dir), d) {
			dir = d
			break
		}
	}
	if dir == "" {
		http.Error(w, "pick one of the folders the phone shows", http.StatusBadRequest)
		return
	}
	path := filepath.Join(dir, name)
	// A repo made here before whose GitHub step failed: try that again.
	retry := body.GitHub && UnpushedNewRepo(path)
	if _, err := os.Lstat(path); err == nil && !retry {
		http.Error(w, config.Tilde(path)+" is there already", http.StatusConflict)
		return
	}
	var args []string
	if text := strings.TrimSpace(body.Text); text != "" {
		if _, err := harness.ModelArgs(harness.Kind(config.FirstNonEmpty(body.harness(), rm.defaults.Load().harness)), body.Model, body.Effort); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var err error
		if args, err = StartArgs(text, path, body.harness(), body.Model, body.Effort, false, rm.deps.IsNonPromptTask, rm.deps.Subcommands); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !body.GitHub {
			args = append([]string{"--here"}, args...)
		}
	}
	if body.GitHub && !ghInstalled() {
		http.Error(w, "gh is not installed on the Mac", http.StatusBadRequest)
		return
	}
	j := &Job{ID: strconv.FormatInt(time.Now().UnixNano(), 36), Text: "New repo " + name,
		Repo: git.OwnerName(path), Harness: body.harness(), Status: "running", Started: time.Now(), RepoOnly: args == nil}
	rm.addJob(j)
	go func() {
		err := rm.makeRepo(j, dir, name, body.GitHub, retry)
		if err != nil || args == nil {
			rm.update(func() {
				if j.Status = "done"; err != nil {
					j.Status = "failed"
					j.Log += err.Error() + "\n"
				}
			})
			return
		}
		rm.run(j, args)
	}()
	msg := "Making " + config.Tilde(path) + "."
	if args != nil {
		msg = "Making " + config.Tilde(path) + " and starting an agent in it."
	}
	writeJSON(w, map[string]string{"id": j.ID, "message": msg})
}

// makeRepo is the job of handleNewRepo before the agent starts. With
// made, the repo is there from an earlier try, and only GitHub is left.
func (rm *Server) makeRepo(j *Job, dir, name string, github, made bool) error {
	out := jobWriter{rm, j}
	path := filepath.Join(dir, name)
	if !made {
		var err error
		if path, err = CreateRepo(dir, name); err != nil {
			return err
		}
		fmt.Printf("phone: made the repo %s\n", path)
		fmt.Fprintf(out, "Made %s\n", config.Tilde(path))
		rm.update(func() { rm.reposAt = time.Time{} }) // the phone lists it now
	}
	if !github {
		return nil
	}
	ghName := GitHubName(dir, name)
	fmt.Fprintf(out, "Making the private GitHub repo %s\n", ghName)
	if err := PushToGitHub(path, ghName); err != nil {
		return fmt.Errorf("%w\nThe repo is on the Mac, but not on GitHub. Make it again with GitHub on to try again, or run on the Mac: %s",
			err, PushByHand(path, ghName))
	}
	fmt.Fprintf(out, "Pushed to GitHub\n")
	return nil
}

// agentFor checks that pane runs an agent, so the API only ever talks to
// agents, not to any pane.
func (rm *Server) agentFor(pane string) (mux.Agent, bool) {
	ag, _, ok := rm.agentAmong(pane)
	return ag, ok
}

// agentAmong is agentFor, with all the agents it looked through.
func (rm *Server) agentAmong(pane string) (mux.Agent, []mux.Agent, bool) {
	if rm.deps.Mux == nil {
		return mux.Agent{}, nil, false
	}
	agents, _ := rm.deps.Mux.Agents()
	for _, ag := range agents {
		if ag.PaneID == pane {
			return ag, agents, true
		}
	}
	return mux.Agent{}, nil, false
}

var ruleLine = regexp.MustCompile(`^[\s─━═╌┄\-_]+$`)

func (rm *Server) handleScreen(w http.ResponseWriter, r *http.Request) {
	ag, ok := rm.agentFor(r.PathValue("pane"))
	if !ok {
		http.Error(w, "that agent is gone", http.StatusNotFound)
		return
	}
	out, err := rm.screens.Read(ag.PaneID, ag.AgentStatus == "working")
	if err != nil {
		http.Error(w, "could not read the agent's screen", http.StatusBadGateway)
		return
	}
	ans := map[string]any{"status": ag.AgentStatus, "lines": ScreenLines(ForPhone(out), func(name string) bool {
		return HasUpload(ag.Cwd, name)
	})}
	// The finished reply on the screen, for POST seen once the app has
	// shown it.
	if reply := ag.Reply(); ag.AgentStatus == "done" && reply != "" {
		ans["reply"] = reply
	}
	writeJSON(w, ans)
}

// handleSeen notes that the app showed the agent's finished reply,
// {"reply": "..."} as GET screen gave it, so auto gc counts it as seen, as
// Herdr does when you look at the agent at the desk. It does not focus the
// agent at the desk. Only the reply the agent has now counts: when it has
// finished another one since (or works again), the answer is 409 and
// nothing is kept.
func (rm *Server) handleSeen(w http.ResponseWriter, r *http.Request) {
	ag, live, ok := rm.agentAmong(r.PathValue("pane"))
	if !ok {
		http.Error(w, "that agent is gone", http.StatusNotFound)
		return
	}
	var body struct {
		Reply string `json:"reply"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Reply == "" {
		http.Error(w, `send {"reply": "..."} from GET screen`, http.StatusBadRequest)
		return
	}
	if ag.AgentStatus != "done" || ag.Reply() != body.Reply {
		http.Error(w, "the agent has another reply now", http.StatusConflict)
		return
	}
	if rm.deps.SawReply == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := rm.deps.SawReply(ag, live); err != nil {
		http.Error(w, "could not note the reply as seen: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleUpload gives a picture of the agent's uploads folder, for the
// screen to show.
func (rm *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	ag, ok := rm.agentFor(r.PathValue("pane"))
	if !ok {
		http.Error(w, "that agent is gone", http.StatusNotFound)
		return
	}
	data, typ, err := ReadUpload(ag.Cwd, r.PathValue("name"))
	if err != nil {
		http.Error(w, "no such picture", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", typ)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// An upload keeps its name and is never written again.
	w.Header().Set("Cache-Control", "private, max-age=604800, immutable")
	_, _ = w.Write(data)
}

var listStart = regexp.MustCompile(`^\s*([-*•●⏺❯>›]|\d+[.)])\s`)

// ForPhone makes terminal output readable on a narrow screen. Agents break
// lines at the width of the Mac's terminal; a line that was only broken
// because it was full is joined to the next, so the phone can wrap it at its
// own width. Rules as wide as the terminal get short.
func ForPhone(text string) []TermLine {
	lines := ParseANSI(text)
	width := 0
	for i := range lines {
		l := &lines[i]
		l.trimRight()
		s := l.String()
		if trimmed := strings.TrimLeft(s, " "); len(s)-len(trimmed) > 40 {
			l.trimLeft(-1) // right-aligned text, like an update notice
			l.alone = true
			s = trimmed
		}
		if strings.TrimSpace(s) != "" && ruleLine.MatchString(s) && len([]rune(s)) > 30 {
			l.runs = []Piece{{strings.Repeat("─", 30), l.runs[len(l.runs)-1].st}}
			s = l.String()
		}
		width = max(width, len([]rune(s)))
	}
	var out []TermLine
	full := false // the line before filled the terminal
	for _, l := range lines {
		s := l.String()
		if n := len(out); full && strings.TrimSpace(s) != "" && !listStart.MatchString(s) && n > 0 && l.bar == "" && !l.alone && out[n-1].bar == "" {
			l.trimLeft(-1)
			out[n-1].runs = append(append(out[n-1].runs, Piece{" ", SGR{}}), l.runs...)
		} else {
			out = append(out, l)
		}
		full = width > 60 && len([]rune(s)) >= width-20 && !ruleLine.MatchString(s)
	}
	for len(out) > 0 && len(out[len(out)-1].runs) == 0 && out[len(out)-1].bar == "" {
		out = out[:len(out)-1]
	}
	return out
}

func (rm *Server) handlePrompt(w http.ResponseWriter, r *http.Request) {
	ag, ok := rm.agentFor(r.PathValue("pane"))
	if !ok {
		http.Error(w, "that agent is gone", http.StatusNotFound)
		return
	}
	var body struct {
		Text   string  `json:"text"`
		Photos []Photo `json:"photos"`
		// Action: the app wrote the text (Actions, Ship it), not you.
		Action bool `json:"action"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxPhotoBody)
	if json.NewDecoder(r.Body).Decode(&body) != nil || (strings.TrimSpace(body.Text) == "" && len(body.Photos) == 0) {
		http.Error(w, "nothing to send", http.StatusBadRequest)
		return
	}
	photos, err := DecodePhotos(body.Photos, time.Now())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// The photos go into the agent's worktree, where it can read them.
	var rels []string
	for _, p := range photos {
		if ag.Cwd == "" {
			http.Error(w, "cannot find the agent's folder to put the photos in", http.StatusBadGateway)
			return
		}
		rel, err := WriteUpload(ag.Cwd, p.Name, p.Data)
		if err != nil {
			http.Error(w, "could not save the photo: "+err.Error(), http.StatusInternalServerError)
			return
		}
		rels = append(rels, rel)
	}
	// herdr takes a prompt as one line.
	text := PhotoPrompt(strings.Join(strings.Fields(body.Text), " "), rels)
	if body.Action {
		recordAction(ag.Cwd, text)
	}
	if err := rm.deps.Mux.AgentPrompt(ag.PaneID, text); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	// At the desk the agent's screen only names the photos. A tab shows them.
	if rm.deps.ShowPhotos != nil {
		go rm.deps.ShowPhotos(rm.deps.Mux, ag, rels)
	}
	writeJSON(w, map[string]string{"ok": "sent"})
}

// recordAction writes a prompt the app wrote (an action, not your own text)
// in the worktree's sent.jsonl, so the archive does not count it as yours.
// Not in the main checkout: nothing archives it.
func recordAction(cwd, text string) {
	if cwd == "" {
		return
	}
	if r, err := git.Find(cwd); err == nil && r.Checkout != r.Primary {
		_ = sent.Record(r.Checkout, sent.FromPhone, text)
	}
}

// phoneKeys are the keys the app can press: enough to answer an agent's
// questions and permission prompts. Codex opens its async questions with
// shift+left ("⇧← to answer") and goes back to its prompt with shift+right.
var phoneKeys = map[string]bool{"enter": true, "esc": true, "up": true, "down": true, "tab": true,
	"shift+left": true, "shift+right": true,
	"1": true, "2": true, "3": true, "4": true, "y": true, "n": true}

func (rm *Server) handleKeys(w http.ResponseWriter, r *http.Request) {
	ag, ok := rm.agentFor(r.PathValue("pane"))
	if !ok {
		http.Error(w, "that agent is gone", http.StatusNotFound)
		return
	}
	var body struct {
		Keys []string `json:"keys"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Keys) == 0 || len(body.Keys) > 10 {
		http.Error(w, "no keys", http.StatusBadRequest)
		return
	}
	for _, k := range body.Keys {
		if !phoneKeys[k] {
			http.Error(w, "key not allowed: "+k, http.StatusBadRequest)
			return
		}
	}
	if err := rm.deps.Mux.SendKeys(ag.PaneID, body.Keys...); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]string{"ok": "sent"})
}

// handleDestroy runs hagos destroy for an agent's worktree. Work that
// would be lost comes back as 409 with the list, so the phone can ask first;
// {"force": true} destroys anyway.
func (rm *Server) handleDestroy(w http.ResponseWriter, r *http.Request) {
	ag, ok := rm.agentFor(r.PathValue("pane"))
	if !ok {
		http.Error(w, "that agent is gone", http.StatusNotFound)
		return
	}
	var body struct {
		Force bool `json:"force"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		http.Error(w, "send {} or {\"force\": true}", http.StatusBadRequest)
		return
	}
	path := ag.Cwd
	wss, _ := rm.deps.Mux.Workspaces()
	for _, ws := range wss {
		if ws.WorkspaceID == ag.WorkspaceID && ws.Worktree != nil {
			path = ws.Worktree.CheckoutPath
		}
	}
	repo, err := git.Find(path)
	if err != nil {
		http.Error(w, "this agent is not in a worktree Hagos knows", http.StatusBadRequest)
		return
	}
	if repo.Checkout == repo.Primary {
		http.Error(w, "this agent runs in the repo's main checkout, which is never destroyed", http.StatusBadRequest)
		return
	}
	name := filepath.Base(repo.Checkout)
	if !body.Force && rm.deps.LostWork != nil {
		cfg := rm.deps.Cfg
		if rm.deps.CfgFor != nil {
			cfg = rm.deps.CfgFor(repo)
		}
		if lost := rm.deps.LostWork(repo, cfg); len(lost) > 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"lost": lost})
			return
		}
	}
	self, err := os.Executable()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Like a destroy asked from inside a worktree: detached, so it finishes
	// on its own, and the Mac says when it is done.
	args := []string{"destroy", repo.Checkout}
	if body.Force {
		args = append(args, "--force")
	}
	if rm.deps.Session != "" {
		args = append(args, "--session", rm.deps.Session)
	}
	if rm.deps.StartDestroy != nil {
		if err := rm.deps.StartDestroy(self, repo.Primary, args, "0s"); err != nil {
			http.Error(w, "could not start the destroy: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	writeJSON(w, map[string]string{"message": "Destroying " + name + "."})
}

func (rm *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text string `json:"text"`
		Repo string `json:"repo"`
		harnessBody
		Model   string  `json:"model"`   // provider/model; "" for the harness's default
		Effort  string  `json:"effort"`  // "" for the harness's default
		Ship    bool    `json:"ship"`    // the agent runs hagos ship when done
		DryRun  bool    `json:"dry_run"` // only show what would happen
		Photos  []Photo `json:"photos"`
		Machine string  `json:"machine"` // "" for where placement puts it
		Draft   int     `json:"draft"`   // the draft this starts (drafts.go); 0 for none

		FollowUp string `json:"follow_up"` // the link of the finished PR this goes on from; "" for none
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxPhotoBody)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "send {\"text\": \"ENG-123 or what to do\"}", http.StatusBadRequest)
		return
	}
	if body.FollowUp != "" && !prLinkRe.MatchString(body.FollowUp) {
		http.Error(w, "follow_up must be the link of a PR: https://github.com/owner/repo/pull/399", http.StatusBadRequest)
		return
	}
	if _, err := harness.ModelArgs(harness.Kind(config.FirstNonEmpty(body.harness(), rm.defaults.Load().harness)), body.Model, body.Effort); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	args, err := StartArgs(body.Text, body.Repo, body.harness(), body.Model, body.Effort, body.Ship, rm.deps.IsNonPromptTask, rm.deps.Subcommands)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if args, err = rm.onArgs(body.Machine, args); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if body.FollowUp != "" {
		args = append([]string{"--follow-up", body.FollowUp}, args...)
	}
	if body.DryRun {
		args = append([]string{"-n"}, args...)
	} else if len(body.Photos) > 0 {
		photos, err := DecodePhotos(body.Photos, time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		paths, err := KeepPhotos(photos)
		if err != nil {
			http.Error(w, "could not save the photos: "+err.Error(), http.StatusInternalServerError)
			return
		}
		// Options come before the "--" that StartArgs ends them with.
		var attach []string
		for _, p := range paths {
			attach = append(attach, "--attach", p)
		}
		args = append(attach, args...)
	}
	var then func(*Job)
	if body.Draft > 0 && !body.DryRun {
		d, ok := takeDraft(w, body.Draft, body.Text, body.Repo)
		if !ok {
			return
		}
		then = func(j *Job) {
			if j.Status == "failed" {
				restoreDraft(d)
			}
		}
	}
	j := rm.StartJobThen(strings.TrimSpace(body.Text), body.Repo, body.harness(), args, then)
	where := config.FirstNonEmpty(body.Repo, "the repo it belongs to")
	if body.Machine != "" {
		where += " on " + body.Machine
	}
	writeJSON(w, map[string]string{"id": j.ID, "message": fmt.Sprintf("Starting %s in %s.", config.Truncate(j.Text, 60), where)})
}

func (rm *Server) handleJob(w http.ResponseWriter, r *http.Request) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	for _, j := range rm.jobs {
		if j.ID == r.PathValue("id") {
			writeJSON(w, j)
			return
		}
	}
	http.Error(w, "no such job", http.StatusNotFound)
}

// harnessBody is the harness in what the phone sends. A phone page from
// before the rename sends it as "agent".
type harnessBody struct {
	Harness string `json:"harness"`
	Agent   string `json:"agent"`
}

func (b harnessBody) harness() string { return harness.Name(config.FirstNonEmpty(b.Harness, b.Agent)) }

// StartJob runs Hagos with args, as a job the phone can follow.
func (rm *Server) StartJob(text, repo, harnessArg string, args []string) *Job {
	return rm.StartJobThen(text, repo, harnessArg, args, nil)
}

// StartJobThen is StartJob, and calls then with the job when it ended.
func (rm *Server) StartJobThen(text, repo, harnessArg string, args []string, then func(*Job)) *Job {
	j := &Job{ID: strconv.FormatInt(time.Now().UnixNano(), 36), Text: text,
		Repo: repo, Harness: harnessArg, Status: "waiting", Started: time.Now()}
	rm.addJob(j)
	go func() {
		rm.run(j, args)
		rm.mu.Lock()
		done := *j
		rm.mu.Unlock()
		if done.Status == "failed" && rm.deps.EmitFailed != nil {
			rm.deps.EmitFailed(done.Repo, done.Text, JobError(done.Log))
		}
		if then != nil {
			then(&done)
		}
	}()
	return j
}

// JobError is why a start failed: Hagos' error line, not the
// "exit status 1" run adds after it.
func JobError(log string) string {
	why, _ := config.StartError(log)
	return why
}

// addJob keeps j in the last 20 jobs, which the phone shows.
func (rm *Server) addJob(j *Job) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.jobs = append(rm.jobs, j)
	if len(rm.jobs) > 20 {
		rm.jobs = rm.jobs[len(rm.jobs)-20:]
	}
}

// StartArgs turns what you typed on the phone into Hagos' arguments: an
// issue ID or URL first, with anything after it as notes, or else the whole
// text as one prompt. The text comes after "--".
func StartArgs(text, repo, harnessArg, model, effort string, ship bool, isNonPrompt func(string) bool, subcommands map[string]bool) ([]string, error) {
	first, notes := config.CutWord(text)
	if first == "" {
		return nil, errors.New("say what to work on: an issue ID, a URL, or what to do")
	}
	var args []string
	if repo != "" {
		args = append(args, "--repo", repo)
	}
	if harnessArg != "" {
		args = append(args, "--harness", harnessArg)
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	if effort != "" {
		args = append(args, "--effort", effort)
	}
	if ship {
		args = append(args, "--ship")
	}
	// --work: a few words can look like a mistyped command to Hagos, but what
	// comes here is always a task.
	args = append(args, "--work", "--")
	nonPrompt := strings.HasPrefix(first, "http") || (isNonPrompt != nil && isNonPrompt(first))
	if nonPrompt {
		args = append(args, first)
		if notes != "" {
			args = append(args, notes)
		}
		return args, nil
	}
	if notes == "" && subcommands[strings.ToLower(first)] {
		return nil, fmt.Errorf("%q is a Hagos command; say a bit more about the task", first)
	}
	return append(args, strings.TrimSpace(text)), nil
}

var worktreeLine = regexp.MustCompile(`(?m)^\s*worktree\s+(\S+)`)

var queuedLine = regexp.MustCompile(`(?m)^Queued as #([0-9]+)`)

// run starts the work like `hagos ...` in a terminal tab would: through
// an interactive login shell, so prepare commands get what your shell setup
// gives a terminal (mise activate and the like usually live in .zshrc, which
// a login shell alone does not read).
func (rm *Server) run(j *Job, args []string) {
	rm.startMu.Lock()
	defer rm.startMu.Unlock()
	rm.update(func() { j.Status = "running" })

	cmd := rm.hagosCmd(args)
	cmd.Stdout = jobWriter{rm, j}
	cmd.Stderr = cmd.Stdout
	err := cmd.Run()
	rm.agentList.changed() // before the job is done, so who sees that finds its agent

	rm.update(func() {
		if m := worktreeLine.FindStringSubmatch(j.Log); m != nil {
			j.Name = filepath.Base(m[1])
		}
		// prepare commands mark trouble that does not stop the start with
		// "!!" (a database that could not be copied); in a terminal you see
		// it, on the phone it must not drown in the log.
		for line := range strings.SplitSeq(j.Log, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "!!") || strings.HasPrefix(strings.TrimSpace(line), "! ") {
				j.Warn = append(j.Warn, strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "!")))
			}
		}
		if err != nil {
			j.Status = "failed"
			j.Log += "\n" + err.Error()
		} else if m := queuedLine.FindStringSubmatch(j.Log); m != nil {
			j.Status = "queued" // waits for room; not started yet
			j.Queue, _ = strconv.Atoi(m[1])
		} else {
			j.Status = "done"
		}
	})
}

func (rm *Server) update(f func()) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	f()
}

type jobWriter struct {
	rm *Server
	j  *Job
}

func (w jobWriter) Write(p []byte) (int, error) {
	// Interactive shells print this when they run without a terminal; harmless.
	text := config.ShellNoise.ReplaceAllString(string(p), "")
	w.rm.update(func() { w.j.Log = tail(w.j.Log+text, 64000) })
	return len(p), nil
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// handlePushKey gives the key the phone subscribes to Web Push with.
func (rm *Server) handlePushKey(w http.ResponseWriter, r *http.Request) {
	k, err := VAPIDKey()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"key": VAPIDPublic(k)})
}

// handlePushSubscribe keeps the phone's push subscription, so notifications
// reach it too.
func (rm *Server) handlePushSubscribe(w http.ResponseWriter, r *http.Request) {
	var sub Sub
	if err := json.NewDecoder(r.Body).Decode(&sub); err != nil || sub.Endpoint == "" || sub.Keys.P256dh == "" || sub.Keys.Auth == "" {
		http.Error(w, "send a push subscription", http.StatusBadRequest)
		return
	}
	if u, err := url.Parse(sub.Endpoint); err != nil || u.Scheme != "https" {
		http.Error(w, "the endpoint must be https", http.StatusBadRequest)
		return
	}
	sub, err := AddSub(sub)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, pushState{sub.Paused})
}

// handlePushPause pauses pushes to one phone, {"endpoint", "until"}, or
// turns them on again when until is "".
func (rm *Server) handlePushPause(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Endpoint string `json:"endpoint"`
		Until    string `json:"until"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Endpoint == "" {
		http.Error(w, `send {"endpoint", "until"}`, http.StatusBadRequest)
		return
	}
	var until time.Time
	if body.Until != "" {
		var err error
		if until, err = time.Parse(time.RFC3339, body.Until); err != nil {
			http.Error(w, "until is not an RFC 3339 time", http.StatusBadRequest)
			return
		}
	}
	if err := PauseSub(body.Endpoint, until); err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	writeJSON(w, pushState{until})
}

// pushState is what the phone shows on its bell.
type pushState struct {
	Paused time.Time `json:"paused,omitzero"`
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
