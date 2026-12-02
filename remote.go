package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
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
	"time"
)

// The phone app: a small web app and API in the watch service. It lists the
// agents, shows what one is doing, sends it a reply or a key press, starts
// new work and cleans up finished worktrees. It listens on 127.0.0.1 only; `agentctl phone` puts it on
// your tailnet with tailscale serve, which also tells us who is calling. Only
// the tailnet user that owns this Mac gets in, and it can only do these
// fixed things, never run a shell.

const (
	remoteLocalPort = 8399 // the watch service listens here, on 127.0.0.1
	remoteTailPort  = 8400 // HTTPS port on the tailnet name
)

//go:embed phone
var phoneFS embed.FS

type remote struct {
	a       *app
	startMu sync.Mutex // one start at a time: free port slots are found by looking

	mu      sync.Mutex
	jobs    []*job
	owner   string // Tailscale login allowed in
	ownerAt time.Time
	repos   []string
	repoAt  map[string]string // owner/name → the repo's main checkout
	newDirs []string          // where a new repo can go (newRepoDirs)
	reposAt time.Time
	prs     map[string]prCache // by worktree path
	merged  mergedCache        // the first page of your merged PRs

	loopsMu sync.Mutex // loops are slow to work out (configs, logs), so kept a while
	loops   []loopRow
	loopsAt time.Time
	finder  loopFinder

	screens *scrollback
}

// prCache is a worktree's PR as gh last saw it.
type prCache struct {
	pr      *pullRequest // nil: none
	checked time.Time
	busy    bool
}

// job is one start of new work from the phone.
type job struct {
	ID       string    `json:"id"`
	Text     string    `json:"text"`
	Repo     string    `json:"repo"`
	Harness  string    `json:"harness"`
	Status   string    `json:"status"` // waiting, running, done, queued (no room: agentctl queue), failed
	Log      string    `json:"log"`
	Name     string    `json:"name,omitempty"`     // the worktree, once known
	Warn     []string  `json:"warnings,omitempty"` // "!!" lines from prepare and the like
	Started  time.Time `json:"started"`
	RepoOnly bool      `json:"repoOnly,omitempty"` // a new repo with no agent to start

	// A new loop template that Claude writes: its name, the draft once
	// done, and whether it is saved.
	Loop  string `json:"loop,omitempty"`
	Draft string `json:"draft,omitempty"`
	Saved bool   `json:"saved,omitempty"`
}

func newRemote(a *app) *remote {
	// Its own app value: handlers run next to the watch loop.
	return &remote{a: &app{o: a.o, cfg: a.cfg, h: a.h}, finder: loopFinder{cfg: a.cfg}, screens: newScrollback(a.h)}
}

func (rm *remote) serve() {
	srv := &http.Server{
		Addr:              fmt.Sprintf("127.0.0.1:%d", remoteLocalPort),
		Handler:           rm.guard(rm.mux()),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if err := srv.ListenAndServe(); err != nil {
			fmt.Fprintf(os.Stderr, "phone app: %v\n", err)
		}
	}()
}

func (rm *remote) mux() *http.ServeMux {
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
	mux := http.NewServeMux()
	static, _ := fs.Sub(phoneFS, "phone")
	mux.Handle("GET /", http.FileServerFS(static))
	mux.HandleFunc("GET /api/state", rm.handleState)
	mux.HandleFunc("GET /api/agents/{pane}/screen", rm.handleScreen)
	mux.HandleFunc("GET /api/agents/{pane}/pr", rm.handlePR)
	mux.HandleFunc("GET /api/agents/{pane}/pr/file", rm.handlePRFile)
	mux.HandleFunc("GET /api/agents/{pane}/upload/{name}", rm.handleUpload)
	mux.HandleFunc("POST /api/agents/{pane}/prompt", rm.handlePrompt)
	mux.HandleFunc("POST /api/agents/{pane}/keys", rm.handleKeys)
	mux.HandleFunc("POST /api/agents/{pane}/destroy", rm.handleDestroy)
	mux.HandleFunc("POST /api/start", rm.handleStart)
	mux.HandleFunc("POST /api/repos", rm.handleNewRepo)
	mux.HandleFunc("GET /api/jobs/{id}", rm.handleJob)
	mux.HandleFunc("POST /api/loops/{repo}/{name}/{action}", rm.handleLoop)
	mux.HandleFunc("GET /api/loops/choices", rm.handleLoopChoices)
	mux.HandleFunc("POST /api/loops", rm.handleLoopTurn)
	mux.HandleFunc("POST /api/loops/once", rm.handleLoopOnce)
	mux.HandleFunc("POST /api/loops/new", rm.handleLoopNew)
	mux.HandleFunc("POST /api/loops/new/{id}", rm.handleLoopSave)
	mux.HandleFunc("GET /api/gc", rm.handleGCPlan)
	mux.HandleFunc("POST /api/gc", rm.handleGC)
	mux.HandleFunc("GET /api/digest/", handleDigestLatest)
	mux.HandleFunc("GET /api/digests/{stamp}/{file...}", handleDigestFile)
	mux.HandleFunc("GET /api/merged", rm.handleMerged)
	mux.HandleFunc("GET /api/issues", rm.handleIssues)
	mux.HandleFunc("GET /api/push", rm.handlePushKey)
	mux.HandleFunc("POST /api/push", rm.handlePushSubscribe)
	mux.HandleFunc("POST /api/push/pause", rm.handlePushPause)
	return mux
}

// guard lets a request in only when it came through tailscale serve from the
// tailnet user that owns this Mac. tailscale serve removes any identity
// headers the caller sent and sets its own. The Host check stops DNS
// rebinding, and POSTs must be JSON, which a page on another site cannot send
// here without a CORS preflight we never answer.
func (rm *remote) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		h := r.Host
		if hh, _, err := net.SplitHostPort(h); err == nil {
			h = hh
		}
		if !strings.HasSuffix(h, ".ts.net") && h != "127.0.0.1" && h != "localhost" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		login := r.Header.Get("Tailscale-User-Login")
		if owner := rm.ownerLogin(); login == "" || owner == "" || login != owner {
			http.Error(w, "only "+firstNonEmpty(owner, "this Mac's Tailscale user")+" can use this", http.StatusForbidden)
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

// ownerLogin is the Tailscale login of this Mac's user (you@github).
func (rm *remote) ownerLogin() string {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if rm.owner != "" && time.Since(rm.ownerAt) < 5*time.Minute {
		return rm.owner
	}
	out, err := exec.Command("tailscale", "status", "--json").Output()
	if err != nil {
		return rm.owner
	}
	var st struct {
		Self struct {
			UserID json.Number `json:"UserID"`
		} `json:"Self"`
		User map[string]struct {
			LoginName string `json:"LoginName"`
		} `json:"User"`
	}
	if json.Unmarshal(out, &st) == nil {
		if u, ok := st.User[st.Self.UserID.String()]; ok && u.LoginName != "" {
			rm.owner, rm.ownerAt = u.LoginName, time.Now()
		}
	}
	return rm.owner
}

type phoneAgent struct {
	Pane        string `json:"pane"`
	Name        string `json:"name"`
	Repo        string `json:"repo"`
	Branch      string `json:"branch"`
	Kind        string `json:"kind"`
	Status      string `json:"status"`
	Description string `json:"description"`
	Review      string `json:"review"`
	URL         string `json:"url,omitempty"` // when shared on the tailnet
	PR          string `json:"pr,omitempty"`  // the branch's pull request
	PRNumber    int    `json:"prNumber,omitempty"`
	PRStatus    string `json:"prStatus,omitempty"` // see pullRequest.status
	Main        bool   `json:"main,omitempty"`     // runs in the repo's main checkout, so no destroy
	Started     string `json:"started,omitempty"`  // when the agent started, RFC 3339
	Issue       string `json:"issue,omitempty"`    // the GitHub issue it was started on: #30 or owner/name#30
}

func (rm *remote) handleState(w http.ResponseWriter, r *http.Request) {
	agents, err := rm.agents()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	var kinds []string
	choices := map[string]agentChoices{}
	for _, h := range harnesses {
		if h.installed() || h.name == rm.a.cfg.Harness {
			kinds = append(kinds, h.name)
			if c, ok := choicesFor(h.kind); ok {
				choices[h.name] = c
			}
		}
	}
	rm.mu.Lock()
	// The last 5 jobs, and drafts of new loops that are not saved, so a
	// draft stays on the phone until it is saved or thrown away.
	jobs := make([]job, 0, len(rm.jobs))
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
		"agents":      agents,
		"repos":       rm.repoNames(),
		"repoDirs":    tildes(rm.repoDirs()),
		"gh":          ghInstalled(),
		"defaultRepo": rm.a.cfg.DefaultRepo,
		"kinds":       kinds,   // the harnesses that are installed
		"choices":     choices, // models and efforts of each harness
		"harness":     rm.a.cfg.Harness,
		"jobs":        jobs,
		"loops":       rm.loopRows(),
		"digest":      latestDigestPage() != "", // the phone shows a link to it
	})
}

// loopRows is what loop list shows, worked out at most every 15 seconds.
func (rm *remote) loopRows() []loopRow {
	rm.loopsMu.Lock()
	defer rm.loopsMu.Unlock()
	if rm.loops != nil && time.Since(rm.loopsAt) < 15*time.Second {
		return rm.loops
	}
	defs, _ := rm.finder.defs(nil)
	costs := loadCostCache()
	rm.loops, rm.loopsAt = loopRows(defs, costs), time.Now()
	costs.save()
	return rm.loops
}

// handleLoop runs a loop now, pauses or resumes it, or marks its reports
// read.
func (rm *remote) handleLoop(w http.ResponseWriter, r *http.Request) {
	rm.loopsMu.Lock()
	defs, _ := rm.finder.defs(nil)
	rm.loopsAt = time.Time{} // show the change on the next poll
	rm.loopsMu.Unlock()
	key := r.PathValue("repo") + "/" + r.PathValue("name")
	i := slices.IndexFunc(defs, func(d loopDef) bool { return d.key() == key })
	if i < 0 {
		http.Error(w, "no loop "+key, http.StatusNotFound)
		return
	}
	d := defs[i]
	msg := ""
	var err error
	switch r.PathValue("action") {
	case "run":
		msg, err = runLoopNow(d, 0)
	case "pause", "resume":
		err = pauseLoop(d, r.PathValue("action") == "pause")
		msg = d.name + " " + r.PathValue("action") + "d"
	case "read": // you opened its newest result
		markLoopRead(func(k string, _ *loopRun) bool { return k == key })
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

// loopRepo finds the repo for the phone's loop calls: a loop's repo, or
// one of repoNames.
func (rm *remote) loopRepo(name string, defs []loopDef) (*Repo, error) {
	for _, d := range defs {
		if d.repo.Name == name {
			return d.repo, nil
		}
	}
	return pickRepo(rm.a.cfg, name, Task{})
}

// handleLoopChoices lists the loops ?repo= can turn on.
func (rm *remote) handleLoopChoices(w http.ResponseWriter, r *http.Request) {
	rm.loopsMu.Lock()
	defs, _ := rm.finder.defs(nil)
	rm.loopsMu.Unlock()
	repo, err := rm.loopRepo(r.URL.Query().Get("repo"), defs)
	if err == nil {
		var choices []loopChoice
		if choices, err = loopChoices(repo); err == nil {
			writeJSON(w, map[string]any{"loops": choices})
			return
		}
	}
	http.Error(w, err.Error(), http.StatusBadRequest)
}

// handleLoopTurn is loop add or loop remove, {"repo", "name", "on",
// "force"}. When remove would take out more of your settings, it answers
// {"confirm": what}, and force removes it all.
func (rm *remote) handleLoopTurn(w http.ResponseWriter, r *http.Request) {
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
	defs, _ := rm.finder.defs(nil)
	rm.loopsAt = time.Time{} // show the change on the next poll
	rm.loopsMu.Unlock()
	repo, err := rm.loopRepo(body.Repo, defs)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	msg, err := turnLoop(repo, body.Name, body.On, body.Force)
	if ke := (*loopKeysError)(nil); errors.As(err, &ke) {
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

// handleLoopOnce starts one run of a loop that is not on, or of a
// template, in a repo: {"repo", "name"}. The config stays as it is.
func (rm *remote) handleLoopOnce(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Repo string `json:"repo"`
		Name string `json:"name"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Repo == "" || body.Name == "" {
		http.Error(w, `send {"repo", "name"}`, http.StatusBadRequest)
		return
	}
	rm.loopsMu.Lock()
	defs, _ := rm.finder.defs(nil)
	rm.loopsMu.Unlock()
	repo, err := rm.loopRepo(body.Repo, defs)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	d, err := onceLoop(repo, body.Name)
	var args []string
	if err == nil {
		args, err = onceArgs(d, time.Now())
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	j := rm.startJob("loop "+d.name, repo.Name, d.l.harness(), args)
	fmt.Printf("phone loop: one run of %s\n", d.key())
	writeJSON(w, map[string]string{"id": j.ID, "message": fmt.Sprintf("Starting one run of %s in %s.", d.name, repo.Name)})
}

// handleLoopNew has Claude write a new loop template from what you want
// it to do, {"repo", "name", "want"}, like loop add does for a loop that
// is not there. It takes a while, so it is a job: the phone shows the
// draft when it is done, and POST /api/loops/new/{id} saves it.
func (rm *remote) handleLoopNew(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Repo string `json:"repo"`
		Name string `json:"name"`
		Want string `json:"want"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Repo == "" || strings.TrimSpace(body.Want) == "" {
		http.Error(w, `send {"repo", "name", "want"}`, http.StatusBadRequest)
		return
	}
	rm.loopsMu.Lock()
	defs, _ := rm.finder.defs(nil)
	rm.loopsMu.Unlock()
	repo, err := rm.loopRepo(body.Repo, defs)
	if err == nil {
		err = checkNewLoop(repo, body.Name)
	}
	var j *job
	helper := ""
	if err == nil {
		cfg, _ := loadConfig(repo)
		helper = helperHarness(cfg)
		j = &job{ID: strconv.FormatInt(time.Now().UnixNano(), 36), Text: "New loop " + body.Name,
			Repo: repo.Name, Harness: harnessName(firstNonEmpty(helper, "claude")), Status: "running", Started: time.Now(), Loop: body.Name}
		err = rm.addDraft(j)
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
		text, err := draftLoopTemplate(ctx, repo, body.Name, strings.TrimSpace(body.Want), jobWriter{rm, j})
		rm.update(func() {
			if err != nil {
				j.Status = "failed"
				j.Log += err.Error()
				return
			}
			j.Status, j.Draft = "done", text
		})
	}()
	writeJSON(w, map[string]string{"id": j.ID, "message": fmt.Sprintf("%s is writing %s. The draft shows up here.", helperDisplayName(helper), body.Name)})
}

// loopDraftTimeout is how long Claude gets to write a template from the
// phone, a retry included.
const loopDraftTimeout = 10 * time.Minute

// addDraft adds the job of a new template, unless one with the same name
// is still being written. It takes out older drafts of the name that are
// not saved: a new try replaces them, also one the phone threw away or
// can no longer see.
func (rm *remote) addDraft(j *job) error {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if slices.ContainsFunc(rm.jobs, func(x *job) bool { return x.Loop == j.Loop && x.Status == "running" }) {
		return fmt.Errorf("a template called %s is being written already", j.Loop)
	}
	rm.jobs = slices.DeleteFunc(rm.jobs, func(x *job) bool { return x.Loop == j.Loop && !x.Saved })
	rm.jobs = append(rm.jobs, j)
	if len(rm.jobs) > 20 {
		rm.jobs = rm.jobs[len(rm.jobs)-20:]
	}
	return nil
}

// handleLoopSave writes the draft of a new loop job to
// ~/.config/agentctl/loops. Turning it on or running it once are the
// usual loop calls after.
func (rm *remote) handleLoopSave(w http.ResponseWriter, r *http.Request) {
	var j *job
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
	path, err := saveLoopTemplate(name, text)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	rm.update(func() { j.Saved = true })
	rm.loopsMu.Lock()
	rm.loopsAt = time.Time{}
	rm.loopsMu.Unlock()
	fmt.Printf("phone loop: wrote %s\n", path)
	writeJSON(w, map[string]string{"message": "Saved " + tilde(path)})
}

type phoneGCItem struct {
	Name string `json:"name"`
	Repo string `json:"repo"`
	Path string `json:"path"`
	Why  string `json:"why"`
}

func phoneGCItems(items []gcItem) []phoneGCItem {
	out := []phoneGCItem{}
	for _, it := range items {
		out = append(out, phoneGCItem{Name: filepath.Base(it.t.path), Repo: ownerName(it.t.repo.Primary), Path: it.t.path, Why: it.reason})
	}
	slices.SortFunc(out, func(a, b phoneGCItem) int {
		if c := strings.Compare(a.Repo, b.Repo); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

// handleGCPlan is what agentctl gc --all -n shows: the worktrees it would
// remove, and the ones it keeps.
func (rm *remote) handleGCPlan(w http.ResponseWriter, r *http.Request) {
	if !gcRunning.TryLock() {
		http.Error(w, "already cleaning up", http.StatusConflict)
		return
	}
	defer gcRunning.Unlock()
	remove, keep := rm.a.gcPlan(nil)
	writeJSON(w, map[string]any{"remove": phoneGCItems(remove), "keep": phoneGCItems(keep)})
}

// handleGC removes the worktrees the phone showed, {"paths": [...]}. It
// looks again first and only removes what gc still would, so nothing goes
// that got busy or changed since. The removing goes on after the answer.
func (rm *remote) handleGC(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paths []string `json:"paths"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Paths) == 0 {
		http.Error(w, "send {\"paths\": [...]} from GET /api/gc", http.StatusBadRequest)
		return
	}
	if !gcRunning.TryLock() {
		http.Error(w, "already cleaning up", http.StatusConflict)
		return
	}
	remove, _ := rm.a.gcPlan(nil)
	var todo []gcItem
	for _, it := range remove {
		if slices.Contains(body.Paths, it.t.path) {
			todo = append(todo, it)
		}
	}
	if len(todo) == 0 {
		gcRunning.Unlock()
		http.Error(w, "nothing to remove any more", http.StatusConflict)
		return
	}
	go func() {
		defer gcRunning.Unlock()
		for _, it := range todo {
			fmt.Printf("phone gc: removing %s\n", it.t.path)
			if err := rm.a.removeWorktree(it.t, false); err != nil {
				fmt.Fprintf(os.Stderr, "phone gc: could not remove %s: %v\n", it.t.path, err)
			}
		}
	}()
	msg := fmt.Sprintf("Removing %d worktree(s).", len(todo))
	if n := len(body.Paths) - len(todo); n > 0 {
		msg += fmt.Sprintf(" %d changed since, so they stay.", n)
	}
	writeJSON(w, map[string]string{"message": msg})
}

// agents is what agentctl list shows, without the slow columns.
func (rm *remote) agents() ([]phoneAgent, error) {
	a := rm.a
	wss, err := a.h.Workspaces()
	if err != nil {
		return nil, err
	}
	agents, err := a.h.Agents()
	if err != nil {
		return nil, err
	}
	reviewTabs := a.reviewTabIDs(wss, agents)
	reviewing := map[string]bool{}
	for _, ag := range agents {
		if reviewTabs[ag.TabID] && (ag.AgentStatus == "working" || ag.AgentStatus == "blocked") {
			reviewing[ag.WorkspaceID] = true
		}
	}
	byID := map[string]Workspace{}
	for _, w := range wss {
		byID[w.WorkspaceID] = w
	}
	out := []phoneAgent{}
	for _, ag := range agents {
		if reviewTabs[ag.TabID] {
			continue
		}
		path := ag.Cwd
		if w := byID[ag.WorkspaceID]; w.Worktree != nil {
			path = w.Worktree.CheckoutPath
		}
		p := phoneAgent{Pane: ag.PaneID, Name: filepath.Base(path), Kind: ag.Kind, Status: ag.AgentStatus,
			Description: describeWork(ag.Kind, ag.Title, path), Review: "-"}
		if r, err := findRepo(path); err == nil {
			p.Repo, p.Branch = ownerName(r.Primary), r.Branch
			if st, ok := loadShare(r.Checkout); ok {
				p.URL = st.URL
			}
			if r.Checkout == r.Primary {
				p.Name, p.Main = "main", true
			} else {
				if t, ok := agentStarted(r.Checkout); ok {
					p.Started = t.Format(time.RFC3339)
				}
				if t := readTaskJSON(r.Checkout); t != nil && t.Kind == "github" {
					p.Issue = t.ID
				}
				cfg := a.cfgFor(r)
				p.Review = reviewState(&target{repo: r, cfg: cfg, path: r.Checkout, branch: r.Branch}, reviewing[ag.WorkspaceID])
				if pr := rm.branchPR(r.Checkout, r.Branch); pr != nil {
					p.PR, p.PRNumber, p.PRStatus = pr.URL, pr.Number, pr.status()
				}
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// agentStarted is when the agent in the worktree dir started. agentctl
// writes .agentctl/task each time it starts an agent, also in a worktree
// it opens again. Without it (an empty task), it is when git made the
// worktree: git worktree add writes the .git file once. ok is false when
// it has neither, as in a main checkout, where .git is a folder.
func agentStarted(dir string) (t time.Time, ok bool) {
	// The worktree's files are the agent's, so do not follow links out of it.
	_ = inRoot(dir, func(root *os.Root) error {
		for _, name := range []string{taskFile, ".git"} {
			if info, err := root.Lstat(name); err == nil && info.Mode().IsRegular() {
				t, ok = info.ModTime(), true
				return nil
			}
		}
		return nil
	})
	return t, ok
}

// branchPR is the branch's newest PR, or nil. gh is slow, so it answers
// from a cache and asks gh again in the background.
func (rm *remote) branchPR(path, branch string) *pullRequest {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if rm.prs == nil {
		rm.prs = map[string]prCache{}
	}
	c := rm.prs[path]
	if !c.busy && time.Since(c.checked) > time.Minute {
		c.busy = true
		go func() {
			pr := findPR(path, branch)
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
func (rm *remote) repoNames() []string {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.findRepos()
	return rm.repos
}

// repoPath is the main checkout of the repo named owner/name, as
// repoNames has it.
func (rm *remote) repoPath(name string) (string, bool) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.findRepos()
	p, ok := rm.repoAt[name]
	return p, ok
}

// repoDirs are the folders a new repo can go in, new_repos_dir first.
func (rm *remote) repoDirs() []string {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.findRepos()
	return rm.newDirs
}

// findRepos looks for repos at most once a minute. rm.mu is held.
func (rm *remote) findRepos() {
	if rm.repos != nil && time.Since(rm.reposAt) < time.Minute {
		return
	}
	known := knownRepos(rm.a.cfg)
	rm.repos = []string{}
	rm.repoAt = map[string]string{}
	for _, kr := range known {
		name := ownerName(kr.Path)
		rm.repos = append(rm.repos, name)
		if _, ok := rm.repoAt[name]; !ok {
			rm.repoAt[name] = kr.Path
		}
	}
	slices.Sort(rm.repos) // by owner, then name
	rm.repos = slices.Compact(rm.repos)
	rm.newDirs = newRepoDirs(rm.a.cfg, known)
	rm.reposAt = time.Now()
}

func tildes(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = tilde(p)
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
func (rm *remote) handleNewRepo(w http.ResponseWriter, r *http.Request) {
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
	if err := checkRepoName(name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Only the folders the phone is shown: it must not write just anywhere.
	dirs := rm.repoDirs()
	dir := ""
	for _, d := range dirs {
		if body.Dir == "" || samePath(expandHome(body.Dir), d) {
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
	retry := body.GitHub && unpushedNewRepo(path)
	if _, err := os.Lstat(path); err == nil && !retry {
		http.Error(w, tilde(path)+" is there already", http.StatusConflict)
		return
	}
	var args []string
	if text := strings.TrimSpace(body.Text); text != "" {
		if _, err := modelArgs(harnessKind(firstNonEmpty(body.harness(), rm.a.cfg.Harness)), body.Model, body.Effort); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var err error
		if args, err = startArgs(text, path, body.harness(), body.Model, body.Effort, false); err != nil {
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
	j := &job{ID: strconv.FormatInt(time.Now().UnixNano(), 36), Text: "New repo " + name,
		Repo: ownerName(path), Harness: body.harness(), Status: "running", Started: time.Now(), RepoOnly: args == nil}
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
	msg := "Making " + tilde(path) + "."
	if args != nil {
		msg = "Making " + tilde(path) + " and starting an agent in it."
	}
	writeJSON(w, map[string]string{"id": j.ID, "message": msg})
}

// makeRepo is the job of handleNewRepo before the agent starts. With
// made, the repo is there from an earlier try, and only GitHub is left.
func (rm *remote) makeRepo(j *job, dir, name string, github, made bool) error {
	out := jobWriter{rm, j}
	path := filepath.Join(dir, name)
	if !made {
		var err error
		if path, err = createRepo(dir, name); err != nil {
			return err
		}
		fmt.Printf("phone: made the repo %s\n", path)
		fmt.Fprintf(out, "Made %s\n", tilde(path))
		rm.update(func() { rm.reposAt = time.Time{} }) // the phone lists it now
	}
	if !github {
		return nil
	}
	ghName := githubName(dir, name)
	fmt.Fprintf(out, "Making the private GitHub repo %s\n", ghName)
	if err := pushToGitHub(path, ghName); err != nil {
		return fmt.Errorf("%w\nThe repo is on the Mac, but not on GitHub. Make it again with GitHub on to try again, or run on the Mac: %s",
			err, pushByHand(path, ghName))
	}
	fmt.Fprintf(out, "Pushed to GitHub\n")
	return nil
}

// ownerName is a repo as owner/name, the owner being the folder it sits in.
func ownerName(primary string) string {
	return filepath.Base(filepath.Dir(primary)) + "/" + filepath.Base(primary)
}

// agentFor checks that pane runs an agent, so the API only ever talks to
// agents, not to any pane.
func (rm *remote) agentFor(pane string) (Agent, bool) {
	agents, _ := rm.a.h.Agents()
	for _, ag := range agents {
		if ag.PaneID == pane {
			return ag, true
		}
	}
	return Agent{}, false
}

var ruleLine = regexp.MustCompile(`^[\s─━═╌┄\-_]+$`)

func (rm *remote) handleScreen(w http.ResponseWriter, r *http.Request) {
	ag, ok := rm.agentFor(r.PathValue("pane"))
	if !ok {
		http.Error(w, "that agent is gone", http.StatusNotFound)
		return
	}
	out, err := rm.screens.read(ag.PaneID, ag.AgentStatus == "working")
	if err != nil {
		http.Error(w, "could not read the agent's screen", http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]any{"status": ag.AgentStatus, "html": screenHTML(forPhone(out), func(name string) string {
		if !hasUpload(ag.Cwd, name) {
			return ""
		}
		return "api/agents/" + url.PathEscape(ag.PaneID) + "/upload/" + url.PathEscape(name)
	})})
}

// handleUpload gives a picture of the agent's uploads folder, for the
// screen to show.
func (rm *remote) handleUpload(w http.ResponseWriter, r *http.Request) {
	ag, ok := rm.agentFor(r.PathValue("pane"))
	if !ok {
		http.Error(w, "that agent is gone", http.StatusNotFound)
		return
	}
	data, typ, err := readUpload(ag.Cwd, r.PathValue("name"))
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

// forPhone makes terminal output readable on a narrow screen. Agents break
// lines at the width of the Mac's terminal; a line that was only broken
// because it was full is joined to the next, so the phone can wrap it at its
// own width. Rules as wide as the terminal get short.
func forPhone(text string) []termLine {
	lines := parseANSI(text)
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
			l.runs = []piece{{strings.Repeat("─", 30), l.runs[len(l.runs)-1].st}}
			s = l.String()
		}
		width = max(width, len([]rune(s)))
	}
	var out []termLine
	full := false // the line before filled the terminal
	for _, l := range lines {
		s := l.String()
		if n := len(out); full && strings.TrimSpace(s) != "" && !listStart.MatchString(s) && n > 0 && l.bar == "" && !l.alone && out[n-1].bar == "" {
			l.trimLeft(-1)
			out[n-1].runs = append(append(out[n-1].runs, piece{" ", sgr{}}), l.runs...)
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

func (rm *remote) handlePrompt(w http.ResponseWriter, r *http.Request) {
	ag, ok := rm.agentFor(r.PathValue("pane"))
	if !ok {
		http.Error(w, "that agent is gone", http.StatusNotFound)
		return
	}
	var body struct {
		Text   string       `json:"text"`
		Photos []phonePhoto `json:"photos"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPhotoBody)
	if json.NewDecoder(r.Body).Decode(&body) != nil || (strings.TrimSpace(body.Text) == "" && len(body.Photos) == 0) {
		http.Error(w, "nothing to send", http.StatusBadRequest)
		return
	}
	photos, err := decodePhotos(body.Photos, time.Now())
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
		rel, err := writeUpload(ag.Cwd, p.name, p.data)
		if err != nil {
			http.Error(w, "could not save the photo: "+err.Error(), http.StatusInternalServerError)
			return
		}
		rels = append(rels, rel)
	}
	// herdr takes a prompt as one line.
	text := photoPrompt(strings.Join(strings.Fields(body.Text), " "), rels)
	if err := rm.a.h.AgentPrompt(ag.PaneID, text); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	// At the desk the agent's screen only names the photos. A tab shows them.
	go showPhotos(rm.a.h, ag, rels)
	writeJSON(w, map[string]string{"ok": "sent"})
}

// phoneKeys are the keys the app can press: enough to answer an agent's
// questions and permission prompts.
var phoneKeys = map[string]bool{"enter": true, "esc": true, "up": true, "down": true, "tab": true,
	"1": true, "2": true, "3": true, "4": true, "y": true, "n": true}

func (rm *remote) handleKeys(w http.ResponseWriter, r *http.Request) {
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
	if err := rm.a.h.SendKeys(ag.PaneID, body.Keys...); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]string{"ok": "sent"})
}

// handleDestroy runs agentctl destroy for an agent's worktree. Work that
// would be lost comes back as 409 with the list, so the phone can ask first;
// {"force": true} destroys anyway.
func (rm *remote) handleDestroy(w http.ResponseWriter, r *http.Request) {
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
	wss, _ := rm.a.h.Workspaces()
	for _, ws := range wss {
		if ws.WorkspaceID == ag.WorkspaceID && ws.Worktree != nil {
			path = ws.Worktree.CheckoutPath
		}
	}
	repo, err := findRepo(path)
	if err != nil {
		http.Error(w, "this agent is not in a worktree agentctl knows", http.StatusBadRequest)
		return
	}
	if repo.Checkout == repo.Primary {
		http.Error(w, "this agent runs in the repo's main checkout, which is never destroyed", http.StatusBadRequest)
		return
	}
	name := filepath.Base(repo.Checkout)
	if !body.Force {
		t := &target{repo: repo, cfg: rm.a.cfgFor(repo), path: repo.Checkout, branch: repo.Branch}
		if lost := lostWork(t, false); len(lost) > 0 {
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
	if rm.a.o.session != "" {
		args = append(args, "--session", rm.a.o.session)
	}
	if err := startDestroy(self, repo.Primary, args, "0s"); err != nil {
		http.Error(w, "could not start the destroy: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"message": "Destroying " + name + "."})
}

func (rm *remote) handleStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text string `json:"text"`
		Repo string `json:"repo"`
		harnessBody
		Model  string       `json:"model"`   // provider/model; "" for the harness's default
		Effort string       `json:"effort"`  // "" for the harness's default
		Ship   bool         `json:"ship"`    // the agent runs agentctl ship when done
		DryRun bool         `json:"dry_run"` // only show what would happen
		Photos []phonePhoto `json:"photos"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPhotoBody)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "send {\"text\": \"ENG-123 or what to do\"}", http.StatusBadRequest)
		return
	}
	if _, err := modelArgs(harnessKind(firstNonEmpty(body.harness(), rm.a.cfg.Harness)), body.Model, body.Effort); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	args, err := startArgs(body.Text, body.Repo, body.harness(), body.Model, body.Effort, body.Ship)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if body.DryRun {
		args = append([]string{"-n"}, args...)
	} else if len(body.Photos) > 0 {
		photos, err := decodePhotos(body.Photos, time.Now())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		paths, err := keepPhotos(photos)
		if err != nil {
			http.Error(w, "could not save the photos: "+err.Error(), http.StatusInternalServerError)
			return
		}
		// Options come before the "--" that startArgs ends them with.
		var attach []string
		for _, p := range paths {
			attach = append(attach, "--attach", p)
		}
		args = append(attach, args...)
	}
	j := rm.startJob(strings.TrimSpace(body.Text), body.Repo, body.harness(), args)
	where := firstNonEmpty(body.Repo, "the repo it belongs to")
	writeJSON(w, map[string]string{"id": j.ID, "message": fmt.Sprintf("Starting %s in %s.", truncate(j.Text, 60), where)})
}

func (rm *remote) handleJob(w http.ResponseWriter, r *http.Request) {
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

// subcommands are words the CLI would take as a command, not a task.
var subcommands = map[string]bool{"list": true, "ls": true, "go": true, "open": true, "destroy": true, "rm": true,
	"remove": true, "watch": true, "dev": true, "review": true, "config": true, "board": true, "ship": true,
	"share": true, "unshare": true, "next": true, "gc": true, "phone": true, "doctor": true, "completion": true, "help": true,
	"machine": true, "machines": true, "node": true, "feedback": true, "loop": true, "loops": true, "repos": true, "upload": true, "queue": true, "digest": true, "plugin": true, "plugins": true, "prompt": true, "info": true, "show": true, "events": true, "usage": true}

// harnessBody is the harness in what the phone sends. A phone page from
// before the rename sends it as "agent".
type harnessBody struct {
	Harness string `json:"harness"`
	Agent   string `json:"agent"`
}

func (b harnessBody) harness() string { return harnessName(firstNonEmpty(b.Harness, b.Agent)) }

// startJob runs agentctl with args, as a job the phone can follow.
func (rm *remote) startJob(text, repo, harness string, args []string) *job {
	return rm.startJobThen(text, repo, harness, args, nil)
}

// startJobThen is startJob, and calls then with the job when it ended.
func (rm *remote) startJobThen(text, repo, harness string, args []string, then func(*job)) *job {
	j := &job{ID: strconv.FormatInt(time.Now().UnixNano(), 36), Text: text,
		Repo: repo, Harness: harness, Status: "waiting", Started: time.Now()}
	rm.addJob(j)
	go func() {
		rm.run(j, args)
		rm.mu.Lock()
		done := *j
		rm.mu.Unlock()
		if done.Status == "failed" {
			emitEvent(pluginEvent{Type: "failed", Machine: localName(), Repo: done.Repo, Start: done.Text,
				Task: startTask(done.Text, rm.a.cfg), Error: jobError(done.Log)})
		}
		if then != nil {
			then(&done)
		}
	}()
	return j
}

// jobError is why a start failed: agentctl's error line, not the
// "exit status 1" run adds after it.
func jobError(log string) string {
	why, _ := startError(log)
	return why
}

// addJob keeps j in the last 20 jobs, which the phone shows.
func (rm *remote) addJob(j *job) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.jobs = append(rm.jobs, j)
	if len(rm.jobs) > 20 {
		rm.jobs = rm.jobs[len(rm.jobs)-20:]
	}
}

// startArgs turns what you typed on the phone into agentctl's arguments: an
// issue ID or URL first, with anything after it as notes, or else the whole
// text as one prompt.
func startArgs(text, repo, harness, model, effort string, ship bool) ([]string, error) {
	words := strings.Fields(text)
	if len(words) == 0 {
		return nil, errors.New("say what to work on: an issue ID, a URL, or what to do")
	}
	var args []string
	if repo != "" {
		args = append(args, "--repo", repo)
	}
	if harness != "" {
		args = append(args, "--harness", harness)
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
	args = append(args, "--")
	if t := parseTask(words[:1], "", Config{}); t.Kind != "prompt" || strings.HasPrefix(words[0], "http") {
		args = append(args, words[0])
		if len(words) > 1 {
			args = append(args, strings.Join(words[1:], " "))
		}
		return args, nil
	}
	if len(words) == 1 && subcommands[strings.ToLower(words[0])] {
		return nil, fmt.Errorf("%q is an agentctl command; say a bit more about the task", words[0])
	}
	return append(args, strings.Join(words, " ")), nil
}

var zleNoise = regexp.MustCompile(`(?m)^.*can't change option: zle\n`)

var worktreeLine = regexp.MustCompile(`(?m)^\s*worktree\s+(\S+)`)

var queuedLine = regexp.MustCompile(`(?m)^Queued as #[0-9]+`)

// run starts the work like `agentctl ...` in a terminal tab would: through
// an interactive login shell, so prepare commands get what your shell setup
// gives a terminal (mise activate and the like usually live in .zshrc, which
// a login shell alone does not read).
func (rm *remote) run(j *job, args []string) {
	rm.startMu.Lock()
	defer rm.startMu.Unlock()
	rm.update(func() { j.Status = "running" })

	cmd := agentctlInShell(args)
	cmd.Stdout = jobWriter{rm, j}
	cmd.Stderr = cmd.Stdout
	err := cmd.Run()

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
		} else if queuedLine.MatchString(j.Log) {
			j.Status = "queued" // waits for room; not started yet
		} else {
			j.Status = "done"
		}
	})
}

// agentctlInShell is `agentctl <args>` through an interactive login shell,
// as a terminal tab would run it (see remote.run).
func agentctlInShell(args []string) *exec.Cmd {
	self, err := os.Executable()
	if err != nil {
		self = "agentctl"
	}
	shell := firstNonEmpty(os.Getenv("SHELL"), "/bin/zsh")
	cmd := exec.Command(shell, append([]string{"-i", "-l", "-c", `exec "$0" "$@"`, self}, args...)...)
	cmd.Dir, _ = os.UserHomeDir()
	cmd.Env = os.Environ()
	if os.Getenv("TERM") == "" {
		cmd.Env = append(cmd.Env, "TERM=xterm-256color")
	}
	return cmd
}

func (rm *remote) update(f func()) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	f()
}

type jobWriter struct {
	rm *remote
	j  *job
}

func (w jobWriter) Write(p []byte) (int, error) {
	// zsh says this when it runs interactive without a terminal; harmless.
	text := zleNoise.ReplaceAllString(string(p), "")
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
func (rm *remote) handlePushKey(w http.ResponseWriter, r *http.Request) {
	k, err := vapidKey()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"key": vapidPublic(k)})
}

// handlePushSubscribe keeps the phone's push subscription, so notifications
// reach it too.
func (rm *remote) handlePushSubscribe(w http.ResponseWriter, r *http.Request) {
	var sub webSub
	if err := json.NewDecoder(r.Body).Decode(&sub); err != nil || sub.Endpoint == "" || sub.Keys.P256dh == "" || sub.Keys.Auth == "" {
		http.Error(w, "send a push subscription", http.StatusBadRequest)
		return
	}
	if u, err := url.Parse(sub.Endpoint); err != nil || u.Scheme != "https" {
		http.Error(w, "the endpoint must be https", http.StatusBadRequest)
		return
	}
	sub, err := addWebSub(sub)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, pushState{sub.Paused})
}

// handlePushPause pauses pushes to one phone, {"endpoint", "until"}, or
// turns them on again when until is "".
func (rm *remote) handlePushPause(w http.ResponseWriter, r *http.Request) {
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
	if err := pauseWebSub(body.Endpoint, until); err != nil {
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

// agentctl phone puts the phone app on your tailnet; agentctl phone off
// takes it off.
func (a *app) phone(args []string) error {
	if len(args) == 1 && args[0] == "off" {
		unserve(remoteTailPort)
		fmt.Println("The phone app is off your tailnet.")
		return nil
	}
	if len(args) > 0 {
		return errors.New("usage: agentctl phone [off]")
	}
	host, err := tailnetName()
	if err != nil {
		return err
	}
	out, err := exec.Command("tailscale", "serve", "--bg", "--yes", fmt.Sprintf("--https=%d", remoteTailPort),
		fmt.Sprintf("http://127.0.0.1:%d", remoteLocalPort)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("tailscale serve failed: %v: %s", err, strings.TrimSpace(string(out)))
	}
	url := fmt.Sprintf("https://%s:%d", host, remoteTailPort)
	fmt.Printf("The phone app is on your tailnet at\n\n  %s\n\n%s\n", url, terminalQR(url))
	fmt.Println("Open it on your phone (with Tailscale on), then Share → Add to Home Screen.")
	fmt.Println("Only your own Tailscale user gets in. Turn it off with: agentctl phone off")
	if !watchServiceRunning() {
		fmt.Println("\n! The watch service runs the app, and it is not running. Start it with: agentctl watch --install")
	}
	fmt.Printf(`
To start work from the share sheet (Linear, Sentry, Safari) or Siri, make a
Shortcut: "Receive text and URLs from Share Sheet", then "Get Contents of URL"
with %s/api/start, method POST, request body JSON with
text = Shortcut Input (add repo = <name> to pick the repo), then
"Show Result". The Mac answers with what it starts.
`, url)
	return nil
}
