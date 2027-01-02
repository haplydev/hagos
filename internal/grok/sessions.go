// Package grok locates Grok Build sessions for Chat, usage and plain runs.
package grok

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/haplydev/hagos/internal/config"
)

// Summary identifies sessions that share their parent's messages and usage.
// A hidden session is not necessarily a subagent.
type Summary struct {
	Kind   string `json:"session_kind"`
	Hidden bool   `json:"hidden"`
}

func (s Summary) Subagent() bool { return strings.HasPrefix(s.Kind, "subagent") }

// ReadSummary reads the summary beside a session's updates or usage log.
// A session without a summary has no visibility or kind information yet.
func ReadSummary(log string) (Summary, error) {
	data, err := os.ReadFile(filepath.Join(filepath.Dir(log), "summary.json"))
	if os.IsNotExist(err) {
		return Summary{}, nil
	}
	if err != nil {
		return Summary{}, err
	}
	var s Summary
	err = json.Unmarshal(data, &s)
	return s, err
}

// Sessions returns the sessions root, including any environment overrides
// passed to the process in a plain pane.
func Sessions(env map[string]string) string {
	get := func(key string) string {
		if value, ok := env[key]; ok {
			return value
		}
		return os.Getenv(key)
	}
	home := get("GROK_HOME")
	if home == "" {
		home = filepath.Join(get("HOME"), ".grok")
	}
	return filepath.Join(home, "sessions")
}

// Grok uses the percent-encoded absolute working directory as a folder name.
// Above the filesystem's 255-byte limit it uses a short name with a .cwd file.
func folder(root, dir string) string {
	name := strings.ReplaceAll(url.QueryEscape(dir), "+", "%20")
	if len(name) <= 255 {
		return filepath.Join(root, name)
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), "%") {
			continue
		}
		folder := filepath.Join(root, e.Name())
		if data, err := os.ReadFile(filepath.Join(folder, ".cwd")); err == nil && strings.TrimSpace(string(data)) == dir {
			return folder
		}
	}
	return ""
}

func folders(dir string, env map[string]string) []string {
	if !filepath.IsAbs(dir) {
		return nil
	}
	root := Sessions(env)
	var paths []string
	for _, cwd := range slices.Compact([]string{dir, config.RealPath(dir)}) {
		if path := folder(root, cwd); path != "" {
			paths = append(paths, path)
		}
	}
	return paths
}

// Exists matches Grok's resume check. A directory containing only images
// can be left behind before a session has been created.
func Exists(dir, id string, env map[string]string) bool {
	for _, root := range folders(dir, env) {
		if info, err := os.Stat(filepath.Join(root, id, "summary.json")); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// Files returns a candidate path for each session in this checkout.
func Files(dir, name string) []string {
	var paths []string
	for _, root := range folders(dir, nil) {
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			if e.IsDir() {
				paths = append(paths, filepath.Join(root, e.Name(), name))
			}
		}
	}
	return paths
}
