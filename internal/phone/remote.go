package phone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"time"

	"github.com/hanse/agentctl/internal/fleet"
)

// The agents of the other machines. The watch service follows the machines
// (fleet.Watch); the phone app asks the node API of each one that is online
// for its agents, and shows them with the machine in the pane ID:
// "w1:p2@vm-1". What the phone does with such an agent (its screen, a
// reply, keys, destroy) goes to that machine's node API, which runs its
// own phone app's handlers. A machine with an older agentctl has no node
// API: its agents are not shown here.

// remoteTTL is how old the agents of another machine may be when the
// phone asks. They are fetched in the background, so a slow machine never
// holds up the list.
const remoteTTL = 4 * time.Second

type remoteState struct {
	agents []Agent
	at     time.Time
	busy   bool
}

// remoteAgents are the agents of the other machines, as last fetched; it
// fetches again in the background when that is old.
func (rm *Server) remoteAgents() []Agent {
	if rm.deps.Remotes == nil {
		return nil
	}
	ms := rm.deps.Remotes()
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if rm.remote == nil {
		rm.remote = map[string]*remoteState{}
	}
	var out []Agent
	live := map[string]bool{}
	for _, m := range ms {
		live[m.Name] = true
		st := rm.remote[m.Name]
		if st == nil {
			st = &remoteState{}
			rm.remote[m.Name] = st
		}
		if !st.busy && time.Since(st.at) > remoteTTL {
			st.busy = true
			go rm.fetchRemote(m, st)
		}
		out = append(out, st.agents...)
	}
	for name := range rm.remote {
		if !live[name] {
			delete(rm.remote, name) // offline: its agents are not shown
		}
	}
	return out
}

// fetchRemote gets the agents of m from its node API into st.
func (rm *Server) fetchRemote(m fleet.Machine, st *remoteState) {
	agents, err := remoteAgentsOf(m)
	rm.mu.Lock()
	defer rm.mu.Unlock()
	st.busy, st.at = false, time.Now()
	if err != nil {
		if !errors.Is(err, fleet.ErrNoAPI) {
			fmt.Printf("phone: the agents of %s: %v\n", m.Name, err)
		}
		st.agents = nil
		return
	}
	st.agents = agents
}

func remoteAgentsOf(m fleet.Machine) ([]Agent, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	resp, err := m.API(ctx, http.MethodGet, "/v1/phone/api/state", nil, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("%s: %s", resp.Status, data)
	}
	var state struct {
		Agents []Agent `json:"agents"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&state); err != nil {
		return nil, err
	}
	out := []Agent{}
	for _, a := range state.Agents {
		if a.Machine != "" {
			continue // m is a hub too, and this is one of its other machines
		}
		a.Pane, a.Machine = a.Pane+"@"+m.Name, m.Name
		out = append(out, a)
	}
	return out, nil
}

// remoteMachine is the other machine called name, while the watch reaches
// it.
func (rm *Server) remoteMachine(name string) (fleet.Machine, bool) {
	if rm.deps.Remotes == nil {
		return fleet.Machine{}, false
	}
	ms := rm.deps.Remotes()
	i := slices.IndexFunc(ms, func(m fleet.Machine) bool { return m.Name == name })
	if i < 0 {
		return fleet.Machine{}, false
	}
	return ms[i], true
}

// machineNames are the machines new work can be started on: this one and
// the others the watch reaches.
func (rm *Server) machineNames() []string {
	if rm.deps.Remotes == nil {
		return []string{}
	}
	names := []string{}
	for _, m := range rm.deps.Remotes() {
		names = append(names, m.Name)
	}
	if len(names) == 0 {
		return names // only this machine: nothing to pick
	}
	return append([]string{fleet.LocalName()}, names...)
}

// onArgs puts the work on machine ("" for where agentctl places it), when
// the phone was shown that machine: agentctl starts it there (--on) and
// sends it the photos.
func (rm *Server) onArgs(machine string, args []string) ([]string, error) {
	if machine == "" {
		return args, nil
	}
	if !slices.Contains(rm.machineNames(), machine) {
		return nil, fmt.Errorf("%s is not a machine the Mac reaches now", machine)
	}
	return append([]string{"--on", machine}, args...), nil
}

// onMachine sends a request about an agent on another machine (pane
// "w1:p2@vm-1") to that machine, and else lets h answer it. rest is the
// path after the pane.
func (rm *Server) onMachine(h http.HandlerFunc, rest func(r *http.Request) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pane, machine := fleet.SplitAt(r.PathValue("pane"))
		if machine == "" {
			h(w, r)
			return
		}
		m, ok := rm.remoteMachine(machine)
		if !ok {
			http.Error(w, machine+" is offline", http.StatusNotFound)
			return
		}
		path := "/v1/phone/api/agents/" + url.PathEscape(pane) + "/" + rest(r)
		if r.URL.RawQuery != "" {
			path += "?" + r.URL.RawQuery
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		var body io.Reader
		if r.Method == http.MethodPost {
			body = http.MaxBytesReader(w, r.Body, MaxPhotoBody)
		}
		hdr := http.Header{fleet.PaneSuffixHeader: {"@" + machine}}
		if ct := r.Header.Get("Content-Type"); ct != "" {
			hdr.Set("Content-Type", ct)
		}
		resp, err := m.API(ctx, r.Method, path, body, hdr)
		if err != nil {
			msg := err.Error()
			if errors.Is(err, fleet.ErrNoAPI) {
				msg = machine + " has no node API: run agentctl machine sync " + machine + " on the Mac"
			}
			http.Error(w, msg, http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for _, k := range []string{"Content-Type", "Cache-Control"} {
			if v := resp.Header.Get(k); v != "" {
				w.Header().Set(k, v)
			}
		}
		// The answer is shown under this app's address, and a page there can
		// talk to your agents. So it never runs scripts here, whatever the
		// other machine says it is (an SVG from a PR, HTML named as a
		// picture): the headers are ours, not the ones it sent or left out.
		w.Header().Set("Content-Security-Policy", remoteCSP)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}
}

// remoteCSP goes on all that comes from another machine. sandbox gives a
// file opened on its own an origin of its own, with no scripts; img-src
// and media-src 'self' let a picture opened on its own still show.
const remoteCSP = "default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'; sandbox"

var paneSuffix = regexp.MustCompile(`^@[A-Za-z0-9._-]{1,64}$`)

// paneSuffixOf is what a hub's phone app adds to this machine's pane IDs,
// so the links in a screen lead back here.
func paneSuffixOf(r *http.Request) string {
	if s := r.Header.Get(fleet.PaneSuffixHeader); paneSuffix.MatchString(s) {
		return s
	}
	return ""
}
