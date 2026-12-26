package phone

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// The Open app button on an agent's page: POST /api/agents/{pane}/app runs
// hagos share --stop-idle in the worktree, which starts the repo's own dev
// command when it does not run. POST .../app/stop runs hagos unshare, and GET
// .../app tells how far it is. The phone gives no command of its own.

// AppLook is what opening or stopping the app of a worktree would do now.
type AppLook struct {
	OpenRestarts bool // it restarts a dev server that runs, for its new address
	StopRestarts bool // the same, when the share is turned off
}

// AppState is the answer of GET /api/agents/{pane}/app.
type AppState struct {
	State string `json:"state"`           // off, starting, on or stopping
	URL   string `json:"url,omitempty"`   // where it is shared, also when off because its dev server stopped
	Error string `json:"error,omitempty"` // why the last start or stop failed
}

// ServerSaid is the line hagos share prints before the last lines of a dev
// server that did not start.
const ServerSaid = "The dev server said:"

// appRun is a hagos share or unshare the phone started.
type appRun struct {
	state string // starting or stopping; "" when it ended
	err   string
	at    time.Time // when it ended
}

const (
	// appRunTimeout ends a share that hangs. It waits up to 2 minutes for
	// the dev server, and up to 4 for another share.
	appRunTimeout = 8 * time.Minute
	// appErrorShown is how long the phone shows why the last one failed.
	appErrorShown = 10 * time.Minute
)

// canOpen tells whether Open app works in a worktree with cfg.
func (rm *Server) canOpen(cfg config.Config) bool {
	return rm.deps.AppLook != nil && cfg.Dev != "" && cfg.WebPort != ""
}

func (rm *Server) handleApp(w http.ResponseWriter, r *http.Request) {
	if _, repo, ok := rm.appRepo(w, r); ok {
		writeJSON(w, rm.appState(repo.Checkout))
	}
}

func (rm *Server) handleAppOpen(w http.ResponseWriter, r *http.Request) { rm.changeApp(w, r, true) }
func (rm *Server) handleAppStop(w http.ResponseWriter, r *http.Request) { rm.changeApp(w, r, false) }

// changeApp opens or stops the app. When that restarts a dev server the agent
// may be using, it answers 409 {"restart": true}, and the phone asks you and
// sends {"restart": true}.
func (rm *Server) changeApp(w http.ResponseWriter, r *http.Request, open bool) {
	var body struct {
		Restart bool `json:"restart"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		http.Error(w, `send {} or {"restart": true}`, http.StatusBadRequest)
		return
	}
	ag, repo, ok := rm.appRepo(w, r)
	if !ok {
		return
	}

	if ag.AgentStatus == "working" && !body.Restart {
		look := rm.deps.AppLook(ag, repo)
		if open && look.OpenRestarts || !open && look.StopRestarts {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]bool{"restart": true})
			return
		}
	}
	if open {
		rm.runApp(repo.Checkout, "starting", "share", repo.Checkout, "--stop-idle")
	} else {
		rm.runApp(repo.Checkout, "stopping", "unshare", repo.Checkout)
	}
	writeJSON(w, rm.appState(repo.Checkout))
}

// appRepo finds the agent and the worktree it is in, or answers why the app
// there cannot be opened.
func (rm *Server) appRepo(w http.ResponseWriter, r *http.Request) (mux.Agent, *git.Repo, bool) {
	ag, found := rm.agentFor(r.PathValue("pane"))
	if !found {
		http.Error(w, errNotFound.Error(), http.StatusNotFound)
		return mux.Agent{}, nil, false
	}
	repo, err := rm.checkoutOf(ag)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return mux.Agent{}, nil, false
	}
	cfg := rm.deps.Cfg
	if rm.deps.CfgFor != nil {
		cfg = rm.deps.CfgFor(repo)
	}

	switch {
	case repo.Checkout == repo.Primary:
		err = errors.New("this agent runs in the repo's main checkout; share it there with: hagos share")
	case cfg.WebPort == "":
		err = errors.New("the repo has no web_port in its config, so there is no app to open")
	case cfg.Dev == "":
		err = errors.New("the repo has no dev command in its config, so there is nothing to start")
	default:
		return ag, repo, true
	}
	http.Error(w, err.Error(), http.StatusBadRequest)
	return mux.Agent{}, nil, false
}

// appState is how the app of the worktree at path is now.
func (rm *Server) appState(path string) AppState {
	rm.mu.Lock()
	run := rm.apps[path]
	rm.mu.Unlock()

	if run.state != "" {
		return AppState{State: run.state}
	}
	st := AppState{State: "off"}
	if share, ok := config.LoadShare(path); ok {
		st.URL = share.URL
		if devenv.PortAnswers(share.Backend) {
			st.State = "on"
		}
	}
	if time.Since(run.at) < appErrorShown {
		st.Error = run.err
	}
	return st
}

// runApp runs Hagos with args for the worktree at path, in the background,
// unless a start or stop runs there already. It does not wait for a start of
// new work (startMu), nor hold one back.
func (rm *Server) runApp(path, state string, args ...string) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if rm.apps[path].state != "" {
		return
	}
	if rm.apps == nil {
		rm.apps = map[string]appRun{}
	}
	for p, run := range rm.apps {
		if run.state == "" && time.Since(run.at) > appErrorShown {
			delete(rm.apps, p)
		}
	}
	rm.apps[path] = appRun{state: state}

	if rm.deps.Session != "" {
		args = append(args, "--session", rm.deps.Session)
	}
	go func() {
		why := rm.appCommand(args)
		rm.mu.Lock()
		rm.apps[path] = appRun{err: why, at: time.Now()}
		rm.mu.Unlock()
		rm.agentList.changed()
	}()
}

// appCommand runs Hagos with args, and gives why it failed; "" when it did
// not.
func (rm *Server) appCommand(args []string) string {
	var out bytes.Buffer
	cmd := rm.hagosCmd(args)
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return err.Error()
	}

	// First the signal that lets it undo what it did.
	end := time.AfterFunc(appRunTimeout, func() { _ = cmd.Process.Signal(syscall.SIGTERM) })
	defer end.Stop()
	kill := time.AfterFunc(appRunTimeout+time.Minute, func() { _ = cmd.Process.Kill() })
	defer kill.Stop()
	err := cmd.Wait()
	if err == nil {
		return ""
	}

	log := config.ShellNoise.ReplaceAllString(out.String(), "")
	why := config.FirstNonEmpty(JobError(log), err.Error())
	if _, said, ok := strings.Cut(log, ServerSaid+"\n"); ok {
		said, _, _ = strings.Cut(said, "\nhagos: ")
		why += "\n" + ServerSaid + "\n" + strings.TrimRight(said, "\n")
	}
	return why
}
