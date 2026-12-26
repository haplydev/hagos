package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// ShareFile is where hagos share kept a worktree's tailnet address before
// the record moved out of the worktree. Only unshare and destroy read it, to
// turn such an old share off.
const ShareFile = ".hagos/share.json"

// ShareState describes a worktree's active tailscale serve share. It lives
// in the state folder, not in the worktree: an agent in the worktree can edit
// the worktree's files, and must not be able to point a share somewhere else.
type ShareState struct {
	Path    string `json:"path"` // the worktree
	URL     string `json:"url"`
	Port    int    `json:"port"`    // the HTTPS port on the tailnet name
	Backend int    `json:"backend"` // the app's port when it was shared
	Proxy   bool   `json:"proxy"`   // tailscale serve sends it through the watch proxy
	// KeepHost: the watch proxy passes the tailnet name on to the app. Without
	// it, the app gets Host: localhost (proxy_localhost); a share recorded
	// before this field was added is one of those.
	KeepHost bool `json:"keep_host,omitempty"`
	// Key: tailscale serve sends the share to the watch proxy's path
	// /__hagos/share/<key>/, and the proxy finds the share by it, not by the
	// Host header, which a caller on the tailnet chooses. A share without it
	// (from an older Hagos) is found by Host.
	Key string `json:"key,omitempty"`
	// Started: hagos share started the dev server, so unshare stops it too.
	Started bool `json:"started,omitempty"`
	// Workspace and Pane are where the dev tab of a Started server is, and
	// Servers the processes that listened once it was up. unshare stops no
	// others: someone may have started a server by hand since.
	Workspace string `json:"workspace,omitempty"`
	Pane      string `json:"pane,omitempty"`
	Servers   []int  `json:"servers,omitempty"`
	// StopIdle: the watch turns the share and the dev server off when nobody
	// has had the app open for a while (hagos share --stop-idle). Only with
	// Started, and with Proxy: only there does Hagos see who uses the app.
	StopIdle bool `json:"stop_idle,omitempty"`
	// Since is when it was shared, or its dev server last started by share.
	Since time.Time `json:"since,omitzero"`
}

// shareRecord is the file of worktree's share. The path is made canonical,
// so /tmp and /private/tmp, or a symlinked home, find the same record, also
// once the worktree is gone.
func shareRecord(worktree string) string {
	sum := sha256.Sum256([]byte(CanonicalPath(worktree)))
	return filepath.Join(StateDir(), "shares", hex.EncodeToString(sum[:8])+".json")
}

// LoadShare reads the share record of worktree, if it has a valid one.
func LoadShare(worktree string) (ShareState, bool) {
	var st ShareState
	data, err := os.ReadFile(shareRecord(worktree))
	if err != nil || json.Unmarshal(data, &st) != nil || st.URL == "" || st.Port == 0 ||
		CanonicalPath(st.Path) != CanonicalPath(worktree) {
		return ShareState{}, false
	}
	return st, true
}

// SaveShare stores the share record of st.Path.
func SaveShare(st ShareState) error {
	path := shareRecord(st.Path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, append(data, '\n'), 0o600)
}

// Shares lists every share record.
func Shares() []ShareState {
	paths, _ := filepath.Glob(filepath.Join(StateDir(), "shares", "*.json"))
	var out []ShareState
	for _, p := range paths {
		var st ShareState
		if data, err := os.ReadFile(p); err == nil && json.Unmarshal(data, &st) == nil && st.Port != 0 {
			out = append(out, st)
		}
	}
	return out
}

// ForgetShare removes the share record of worktree.
func ForgetShare(worktree string) error {
	if err := os.Remove(shareRecord(worktree)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// LegacyShare reads ShareFile from a worktree shared by an older Hagos.
// The worktree can write that file, so its port is only good for turning
// that share off, never for serving.
func LegacyShare(worktree string) (ShareState, bool) {
	var st ShareState
	data, err := os.ReadFile(filepath.Join(worktree, ShareFile))
	if err != nil || json.Unmarshal(data, &st) != nil || st.URL == "" || st.Port == 0 {
		return ShareState{}, false
	}
	st.Path = worktree
	return st, true
}
