package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// StreamDev is what hagos workstream dev did in one piece, so the pieces of
// a workstream run together. It lives in the state folder, as ShareState
// does: an agent can edit its worktree, and this says where its app goes.
type StreamDev struct {
	Path   string `json:"path"` // the worktree
	Stream string `json:"stream"`
	Repo   string `json:"repo"` // the repo's folder name

	// URLs are the addresses of the other pieces, by repo: what {ws.api.url}
	// becomes here.
	URLs map[string]string `json:"urls,omitempty"`
	// Packs are the packages of other pieces that are installed here.
	Packs []Pack `json:"packs,omitempty"`
	// Roots are the folders in the worktree where they were installed.
	Roots []string `json:"roots,omitempty"`
	// Links are the packages in node_modules (a path in the worktree), and
	// the folder each pointed at after the install. Another folder means that
	// someone ran an install since, which puts the published package back.
	Links map[string]string `json:"links,omitempty"`

	// Stale: its addresses or packages changed, and its app has not started
	// again since.
	Stale bool `json:"stale,omitempty"`
	// Old are the processes that ran the app at the last change, when only
	// you can start it again, as Hagos has no tab for it. When others run, you
	// did.
	Old []int `json:"old,omitempty"`

	// Started: hagos workstream dev started the dev server, so --stop stops
	// it. The rest is as in ShareState. Without Servers it is not known which
	// processes those are.
	Started   bool   `json:"started,omitempty"`
	Workspace string `json:"workspace,omitempty"` // the one it opened for it
	Servers   []int  `json:"servers,omitempty"`
}

// Pack is a package of a piece, packed as it would be published.
type Pack struct {
	Name   string `json:"name"`
	File   string `json:"file"`
	Path   string `json:"path"`  // the worktree it was packed in
	Piece  string `json:"piece"` // and its name
	Repo   string `json:"repo"`
	Commit string `json:"commit"`
	Dirty  bool   `json:"dirty,omitempty"`  // with changes that were not committed
	Locked string `json:"locked,omitempty"` // the versions of it in the app's own lockfile, when its piece was last there
	Direct bool   `json:"direct,omitempty"` // the app uses it itself, not only through another package
}

// Changed notes that what the app runs with is not what it started with.
func (st *StreamDev) Changed() { st.Stale, st.Old = true, nil }

// StreamDevDir has a file per piece that runs together with others, and a
// folder per workstream with the packed files.
func StreamDevDir() string { return filepath.Join(StateDir(), "workstream-dev") }

func streamDevFile(worktree string) string {
	sum := sha256.Sum256([]byte(CanonicalPath(worktree)))
	return filepath.Join(StreamDevDir(), hex.EncodeToString(sum[:8])+".json")
}

// LoadStreamDev reads the record of worktree, if it has one.
func LoadStreamDev(worktree string) (StreamDev, bool) {
	var st StreamDev
	data, err := os.ReadFile(streamDevFile(worktree))
	if err != nil || json.Unmarshal(data, &st) != nil || st.Stream == "" ||
		CanonicalPath(st.Path) != CanonicalPath(worktree) {
		return StreamDev{}, false
	}
	return st, true
}

// SaveStreamDev stores the record of st.Path.
func SaveStreamDev(st StreamDev) error {
	path := streamDevFile(st.Path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, append(data, '\n'), 0o600)
}

// ForgetStreamDev removes the record of worktree.
func ForgetStreamDev(worktree string) error {
	if err := os.Remove(streamDevFile(worktree)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// StreamDevs are the pieces of the workstream that run together, by path.
func StreamDevs(stream string) []StreamDev {
	paths, _ := filepath.Glob(filepath.Join(StreamDevDir(), "*.json"))
	var out []StreamDev
	for _, p := range paths {
		var st StreamDev
		if data, err := os.ReadFile(p); err == nil && json.Unmarshal(data, &st) == nil && st.Stream == stream {
			out = append(out, st)
		}
	}
	slices.SortFunc(out, func(a, b StreamDev) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// pieceURL is {ws.api.url:https://api.local}: the address of the piece in the
// repo api of the same workstream, while hagos workstream dev runs them
// together, and else what comes after the colon. That may have a placeholder
// of its own.
var pieceURL = regexp.MustCompile(`\{ws\.([^{}:]+)\.url(?::((?:[^{}]|\{[^{}]*\})*))?\}`)

// PieceURLs are the repos whose address s uses.
func PieceURLs(s string) []string {
	var repos []string
	for _, m := range pieceURL.FindAllStringSubmatch(s, -1) {
		repos = append(repos, m[1])
	}
	return repos
}

func pieceURLVar(repo string) string { return "ws." + repo + ".url" }

func expandPieceURLs(s string, vars map[string]string) string {
	if !strings.Contains(s, "{ws.") {
		return s
	}
	return pieceURL.ReplaceAllStringFunc(s, func(ref string) string {
		m := pieceURL.FindStringSubmatch(ref)
		if url := vars[pieceURLVar(m[1])]; url != "" {
			return url
		}
		if !strings.Contains(ref, ".url:") {
			return ref // checkPieceURLs refuses it in a config
		}
		return m[2]
	})
}

// checkPieceURLs refuses {ws.api.url} without an address for when there is no
// such piece: the app would get the placeholder itself.
func (c *Config) checkPieceURLs() error {
	check := func(key, s string) error {
		for _, m := range pieceURL.FindAllString(s, -1) {
			if !strings.Contains(m, ".url:") {
				return fmt.Errorf("%s: %s needs the address for when no such piece runs, like %s:https://api.local}", key, m, strings.TrimSuffix(m, "}"))
			}
		}
		return nil
	}

	for _, table := range []struct {
		name string
		vals map[string]string
	}{{"env", c.Env}, {"files", c.Files}, {"prompts", c.Prompts}} {
		for _, k := range SortedKeys(table.vals) {
			if err := check(table.name+"."+k, table.vals[k]); err != nil {
				return err
			}
		}
	}
	for _, list := range []struct {
		name string
		vals []string
	}{{"dev", []string{c.Dev}}, {"build", []string{c.Build}}, {"prepare", c.Prepare}, {"setup", c.Setup}, {"teardown", c.Teardown}} {
		for _, s := range list.vals {
			if err := check(list.name, s); err != nil {
				return err
			}
		}
	}
	return nil
}
