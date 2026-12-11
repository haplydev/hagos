package config

import (
	"os"
	"path/filepath"
	"strings"
)

// SelfPath is the path of this hagos to write into what outlives this run:
// LaunchAgents, systemd units, hooks in other tools' settings. It follows
// links, so the old agentctl name leads to hagos, but it stops at the link
// Homebrew keeps up to date: the folder behind it has the version in its
// name, and brew upgrade removes it.
func SelfPath() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	return StablePath(self), nil
}

// StablePath is path with its links followed, or Homebrew's link to it when
// it is in a Homebrew version folder.
func StablePath(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path
	}
	if link := homebrewLink(resolved); link != "" {
		return link
	}
	return resolved
}

// homebrewLink is the link Homebrew points at path, when path is in the
// version folder of a formula (<prefix>/Cellar/<name>/<version>/...) or a
// cask (<prefix>/Caskroom/<name>/<version>/...). For a formula that is
// <prefix>/opt/<name>/..., for a cask's binary <prefix>/bin/<binary>. It is
// "" when path is not there, or no such link points at it.
func homebrewLink(path string) string {
	for _, kind := range []string{"Cellar", "Caskroom"} {
		i := strings.LastIndex(path, "/"+kind+"/")
		if i < 0 {
			continue
		}
		prefix := path[:i]
		// name, version, the rest
		parts := strings.SplitN(path[i+len(kind)+2:], "/", 3)
		if len(parts) < 3 || parts[0] == "" || parts[1] == "" {
			return ""
		}
		var links []string
		if kind == "Cellar" {
			links = append(links, filepath.Join(prefix, "opt", parts[0], parts[2]))
		}
		links = append(links, filepath.Join(prefix, "bin", filepath.Base(path)))
		for _, link := range links {
			if r, err := filepath.EvalSymlinks(link); err == nil && r == path {
				return link
			}
		}
		return ""
	}
	return ""
}
