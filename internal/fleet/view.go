package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// The view: what the watch service on a hub knows of every machine it
// follows, from their streams: online or not, their list rows and their
// room. list, name lookups and placement read it over a local socket, so a
// command waits for no machine. A machine the view does not know yet (just
// added, no first line yet, a Hagos that does not send rows) is asked as
// before, and so is every machine when the watch does not run.
//
// GET /v1/machines   []MachineView

// MachineView is what the watch knows of one machine.
type MachineView struct {
	Name      string     `json:"name"`
	Online    bool       `json:"online"`
	Err       string     `json:"err,omitempty"` // why it is offline, or what herdr there says
	HerdrDown bool       `json:"herdr_down,omitempty"`
	At        time.Time  `json:"at,omitzero"`    // when its last state came
	Rows      *[]ListRow `json:"rows,omitempty"` // nil: not known (yet)
	Info      *NodeInfo  `json:"info,omitempty"` // its room; nil: not known (yet)
}

// View is what the watch knows of every machine it follows, by name.
func (fw *Watch) View() []MachineView {
	var out []MachineView
	for _, st := range fw.Snapshot() {
		v := MachineView{Name: st.Machine.Name, Online: st.Online, Err: st.Err, HerdrDown: st.HerdrDown, At: st.At, Info: st.Event.Info}
		if st.Event.Rows != nil {
			rows := make([]ListRow, len(*st.Event.Rows))
			for i, r := range *st.Event.Rows {
				r.Machine = st.Machine.Name
				rows[i] = r
			}
			v.Rows = &rows
		}
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b MachineView) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// ViewSocket is where the watch service serves its view.
func ViewSocket() string { return filepath.Join(config.StateDir(), "fleet", "watch.sock") }

// ServeView serves the view on ViewSocket until ctx ends. Only this user
// can open the socket. The watch service holds its lock, so a socket file
// that is there is one a watch left behind.
func (fw *Watch) ServeView(ctx context.Context) error {
	path := ViewSocket()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return fmt.Errorf("the fleet view: %w (commands ask the machines themselves)", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/machines", func(w http.ResponseWriter, r *http.Request) {
		view := fw.View()
		if view == nil {
			view = []MachineView{}
		}
		writeAPIJSON(w, view)
	})
	mux.HandleFunc("POST /v1/tunnel/{name}/exec", fw.handleViewTunnelExec)
	mux.HandleFunc("/v1/tunnel/{name}/api/{path...}", fw.handleViewTunnelAPI)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
		_ = os.Remove(path)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (fw *Watch) handleViewTunnelExec(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if fw.tunnels == nil {
		http.Error(w, "tunnels are not enabled", http.StatusNotImplemented)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxAttachBody)
	var req viewExecRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid exec request: "+err.Error(), http.StatusBadRequest)
		return
	}
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	if flusher != nil {
		flusher.Flush()
	}

	var wmu sync.Mutex
	writeChunk := func(c viewExecChunk) {
		data, err := json.Marshal(c)
		if err != nil {
			return
		}
		data = append(data, '\n')
		wmu.Lock()
		_, _ = w.Write(data)
		if flusher != nil {
			flusher.Flush()
		}
		wmu.Unlock()
	}
	stdout := viewChunkWriter{fn: func(p []byte) { writeChunk(viewExecChunk{Stdout: p}) }}
	stderr := viewChunkWriter{fn: func(p []byte) { writeChunk(viewExecChunk{Stderr: p}) }}
	code, err := fw.tunnels.Exec(r.Context(), name, req.Args, req.Env, req.Stdin, stdout, stderr)
	done := viewExecChunk{Done: true, ExitCode: code}
	if err != nil {
		done.Err = err.Error()
	}
	writeChunk(done)
}

type viewChunkWriter struct{ fn func([]byte) }

func (w viewChunkWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		cp := make([]byte, len(p))
		copy(cp, p)
		w.fn(cp)
	}
	return len(p), nil
}

func (fw *Watch) handleViewTunnelAPI(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if fw.tunnels == nil {
		http.Error(w, "tunnels are not enabled", http.StatusNotImplemented)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxAttachBody)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	targetPath := "/" + r.PathValue("path")
	if r.URL.RawQuery != "" {
		targetPath += "?" + r.URL.RawQuery
	}
	status, hdr, respBody, err := fw.tunnels.RoundTrip(r.Context(), name, r.Method, targetPath, r.Header, body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	maps.Copy(w.Header(), hdr)
	w.WriteHeader(status)
	_, _ = w.Write(respBody)
}

// LoadView asks the watch service here what it knows, by machine name. nil
// when it does not answer (not running, or an older Hagos).
func LoadView() map[string]MachineView {
	path := ViewSocket()
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	client := &http.Client{
		Timeout: 2 * time.Second,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}},
	}
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://watch/v1/machines")
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var list []MachineView
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&list) != nil {
		return nil
	}
	out := make(map[string]MachineView, len(list))
	for _, v := range list {
		out[v.Name] = v
	}
	return out
}

// RowsOf gives the list rows of every machine in ms, in that order: what the
// watch knows, and for the rest an answer from the machine itself (at most
// timeout). A machine the watch knows is down is not asked.
func RowsOf(ms []Machine, timeout time.Duration) []MachineResult[[]ListRow] {
	out := make([]MachineResult[[]ListRow], len(ms))
	view := LoadView()
	var ask []Machine
	var at []int
	for i, m := range ms {
		out[i].Machine = m
		v, known := view[m.Name]
		switch {
		case known && !v.Online:
			out[i].Err = errors.New(config.FirstNonEmpty(v.Err, "offline") + " (the watch service cannot reach it)")
		case known && v.Rows != nil && v.HerdrDown:
			out[i].Err = errors.New("herdr does not answer there: " + v.Err)
		case known && v.Rows != nil:
			out[i].Val = *v.Rows
		default:
			ask, at = append(ask, m), append(at, i)
		}
	}
	for j, res := range EachMachine(ask, timeout, FetchRows) {
		out[at[j]] = res
	}
	return out
}
