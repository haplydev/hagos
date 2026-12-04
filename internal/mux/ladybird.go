package mux

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Ladybird (ladybird.org) has a terminal mode: --headless=terminal draws the
// page in the terminal it runs in, with the Kitty graphics protocol. Rex
// draws those images, so with browser = "ladybird" agentctl dev opens the app
// in a Ladybird pane in Rex instead of in the Mac's browser.
//
// Terminal mode is in the app from ladybird.org/download (2026.47.8 has it).
// See docs/ladybird.md.

// LadybirdLabel is the label of the Ladybird pane in Rex.
const LadybirdLabel = "ladybird"

// ladybirdBuilds are where a source build usually is, below the home folder.
var ladybirdBuilds = []string{
	"ladybird", "src/ladybird", "projects/ladybird", "dev/ladybird",
	"dev/github.com/LadybirdBrowser/ladybird",
}

// ladybirdApps are where the downloaded app usually is.
var ladybirdApps = []string{"/Applications/Ladybird.app", "~/Applications/Ladybird.app"}

// BrowserNone is the browser setting that makes agentctl dev open nothing,
// as if --no-open was given every time.
const BrowserNone = "none"

// BrowserName checks the browser setting, so a typo stops agentctl dev
// before it starts anything. Case does not matter.
func BrowserName(browser string) (string, error) {
	switch b := strings.ToLower(browser); b {
	case "", LadybirdLabel, BrowserNone:
		return b, nil
	}
	return "", fmt.Errorf("browser = %q: use \"ladybird\", \"none\" (open nothing), or leave it out for the Mac's browser", browser)
}

// ladybirdBinary finds a Ladybird to run: LADYBIRD_BINARY, a source build in
// one of the usual folders, the downloaded app, then ladybird on PATH.
func ladybirdBinary() (string, error) {
	if p := os.Getenv("LADYBIRD_BINARY"); p != "" {
		return p, nil
	}
	home, _ := os.UserHomeDir()
	for _, dir := range ladybirdBuilds {
		p := filepath.Join(home, dir, "Build/release/bin/Ladybird.app/Contents/MacOS/Ladybird")
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	for _, app := range ladybirdApps {
		p := filepath.Join(strings.Replace(app, "~", home, 1), "Contents/MacOS/Ladybird")
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	for _, name := range []string{"ladybird", "Ladybird"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	return "", errors.New("found no Ladybird: download it from https://ladybird.org/download/ or set LADYBIRD_BINARY")
}

// ladybirdProfile is where Ladybird keeps cookies and history between runs.
func ladybirdProfile() string {
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "ladybird-terminal-profile")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "ladybird-terminal-profile")
}

// ladybirdCommand is the command line of a Ladybird pane that opens url.
func ladybirdCommand(bin, url, certificate string) []string {
	cmd := []string{bin, "--headless=terminal", "--device-pixel-ratio=2", "--profile-path=" + ladybirdProfile()}
	if certificate != "" {
		cmd = append(cmd, "--certificate="+certificate)
	}
	return append(cmd, url)
}

// ladybirdOpen is what makes a running Ladybird open url via APC escape sequence.
func ladybirdOpen(url string) (string, error) {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") ||
		strings.ContainsFunc(url, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "", fmt.Errorf("not a URL for Ladybird: %q", url)
	}
	return "\x1b_ladybird;open;" + url + "\x1b\\", nil
}

// isLadybird tells if a pane's foreground program is Ladybird.
func isLadybird(fg string) bool {
	name := strings.ToLower(strings.TrimPrefix(filepath.Base(fg), "-"))
	return name == "ladybird" || name == "hub"
}

// LadybirdURL gives the URL and certificate file to open the app with. An
// https name needs agentctl's CA, which Ladybird does not read from the
// keychain. ensureBundle creates/updates the CA bundle and returns its path.
// Without a bundle it falls back to local.
func LadybirdURL(url, local string, ensureBundle func() (string, error)) (string, string) {
	if !strings.HasPrefix(url, "https://") {
		return url, ""
	}
	if ensureBundle == nil {
		return local, ""
	}
	bundle, err := ensureBundle()
	if err != nil {
		fmt.Printf("Opening %s in Ladybird: %v\n", local, err)
		return local, ""
	}
	return url, bundle
}

// OpenLadybird shows url in the Ladybird pane of a Rex window. The first
// time, the pane opens right of anchor, or right of the window's first
// terminal (the agent) when anchor is "". Later calls load url in the pane
// that is there.
func (x Rex) OpenLadybird(windowID, anchor, url, certificate string) error {
	open, err := ladybirdOpen(url)
	if err != nil {
		return err
	}
	wins, err := x.windows()
	if err != nil {
		return err
	}
	var terms []rexBlock
	for _, w := range wins {
		if w.ID == windowID {
			terms = w.Terms
		}
	}
	for _, b := range terms {
		if b.Label != LadybirdLabel {
			if anchor == "" {
				anchor = b.ID
			}
			continue
		}
		if isLadybird(b.Fg) {
			_, err := x.run("", "send", "-b", b.ID, open)
			return err
		}
		_ = x.TabClose(b.ID) // Rex keeps a pane whose program failed at once open
	}
	if anchor == "" {
		return &HerdrError{Code: "workspace_not_found", Message: "no terminal in Rex window " + windowID + " to open Ladybird next to"}
	}
	bin, err := ladybirdBinary()
	if err != nil {
		return err
	}
	args := []string{
		"split", "-b", anchor, "--split=right", "--ratio", "40", "--label", LadybirdLabel,
		"--focus=false", "--shell=none", "--json", "--",
	}
	_, err = x.run("", append(args, ladybirdCommand(bin, url, certificate)...)...)
	return err
}
