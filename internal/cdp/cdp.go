// Package cdp drives a headless Chrome or Chromium with the DevTools
// protocol over a pipe (--remote-debugging-pipe): Chrome reads JSON
// messages on fd 3 and writes its own on fd 4, each ended by a NUL byte. No
// port is opened, and no Go module is needed for a WebSocket.
//
// The smoke plugin has its own copy (plugins/smoke/cdp.go): plugins do
// not import core.
package cdp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// Browser is one running Chrome.
type Browser struct {
	cmd  *exec.Cmd
	in   io.WriteCloser // Chrome's fd 3
	dir  string         // its profile, removed on Close
	done chan struct{}  // closed when the reader stops

	mu       sync.Mutex
	nextID   int64
	waiting  map[int64]chan message
	sessions map[string]chan Event // the events of a page
	readErr  error
	stderr   *limitedWriter
}

// Event is something a page tells, such as Page.loadEventFired.
type Event struct {
	Method string
	Params json.RawMessage
}

type message struct {
	ID        int64           `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// Find is the Chrome to use: Google Chrome, Chromium, Playwright's newest,
// or one on the PATH.
func Find(home string) (string, error) {
	cands := []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		filepath.Join(home, "Applications/Google Chrome.app/Contents/MacOS/Google Chrome"),
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
	}
	for _, pattern := range []string{
		"Library/Caches/ms-playwright/chromium_headless_shell-*/chrome-headless-shell-*/chrome-headless-shell",
		"Library/Caches/ms-playwright/chromium-*/chrome-mac*/Chromium.app/Contents/MacOS/Chromium",
		".cache/ms-playwright/chromium_headless_shell-*/chrome-headless-shell-*/chrome-headless-shell",
		".cache/ms-playwright/chromium-*/chrome-linux*/chrome",
	} {
		found, _ := filepath.Glob(filepath.Join(home, pattern))
		slices.SortFunc(found, func(a, b string) int { return playwrightBuild(b) - playwrightBuild(a) })
		cands = append(cands, found...)
	}
	for _, c := range cands {
		if info, err := os.Stat(c); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return c, nil
		}
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome-headless-shell"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	return "", errors.New("found no Chrome or Chromium (install Google Chrome, or run: npx playwright install chromium-headless-shell)")
}

var buildRe = regexp.MustCompile(`ms-playwright/[a-z_]+-([0-9]+)/`)

// playwrightBuild is the number in chromium-1255, for the newest first.
func playwrightBuild(path string) int {
	m := buildRe.FindStringSubmatch(filepath.ToSlash(path))
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// Launch starts Chrome without a window, with a new empty profile and the
// flags it always gets, then your own. Close stops it and removes the profile.
func Launch(ctx context.Context, bin string, flags ...string) (*Browser, error) {
	dir, err := os.MkdirTemp("", "hagos-cdp-")
	if err != nil {
		return nil, err
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		os.RemoveAll(dir)
		return nil, err
	}
	b := &Browser{in: inW, dir: dir, done: make(chan struct{}), waiting: map[int64]chan message{}, sessions: map[string]chan Event{}}
	args := []string{
		"--headless=new",
		"--remote-debugging-pipe",
		"--user-data-dir=" + dir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--disable-background-networking",
		"--disable-sync",
		"--disable-component-update",
		"--metrics-recording-only",
		"--mute-audio",
		"--hide-scrollbars",
		"--password-store=basic",
		"--use-mock-keychain",
	}
	args = append(args, flags...)
	b.cmd = exec.Command(bin, append(args, "about:blank")...)
	b.cmd.ExtraFiles = []*os.File{inR, outW}
	b.stderr = &limitedWriter{n: 8 << 10}
	b.cmd.Stderr = b.stderr
	// Chrome's helpers may keep stderr open after it ends.
	b.cmd.WaitDelay = 2 * time.Second
	if err := b.cmd.Start(); err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		os.RemoveAll(dir)
		return nil, fmt.Errorf("starting %s: %w", bin, err)
	}
	inR.Close()
	outW.Close()
	go b.read(outR)
	// A Chrome that cannot run (a wrong binary, no pipe support) ends at
	// once; ask it something to know it works.
	vctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := b.Call(vctx, "", "Browser.getVersion", nil); err != nil {
		b.Close()
		return nil, fmt.Errorf("%s does not answer on --remote-debugging-pipe: %w%s", bin, err, b.lastStderr())
	}
	return b, nil
}

// lastStderr is the last line Chrome wrote on stderr, for an error.
func (b *Browser) lastStderr() string {
	b.stderr.mu.Lock()
	defer b.stderr.mu.Unlock()
	lines := strings.Split(strings.TrimSpace(b.stderr.w.String()), "\n")
	if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
		if len(last) > 300 {
			last = last[:300]
		}
		return " (" + last + ")"
	}
	return ""
}

// read takes Chrome's messages until the pipe closes.
func (b *Browser) read(r io.ReadCloser) {
	defer close(b.done)
	defer r.Close()
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		raw, err := br.ReadBytes(0)
		if err != nil {
			b.mu.Lock()
			b.readErr = errors.New("the browser stopped")
			for id, ch := range b.waiting {
				close(ch)
				delete(b.waiting, id)
			}
			b.mu.Unlock()
			return
		}
		var m message
		if json.Unmarshal(raw[:len(raw)-1], &m) != nil {
			continue
		}
		b.mu.Lock()
		if m.ID != 0 {
			if ch, ok := b.waiting[m.ID]; ok {
				ch <- m
				delete(b.waiting, m.ID)
			}
		} else if ch, ok := b.sessions[m.SessionID]; ok && m.SessionID != "" {
			select {
			case ch <- Event{Method: m.Method, Params: m.Params}:
			default: // a page that logs without end; the rest are dropped
			}
		}
		b.mu.Unlock()
	}
}

// Call sends one command and waits for its answer. session is "" for the
// browser itself.
func (b *Browser) Call(ctx context.Context, session, method string, params any) (json.RawMessage, error) {
	b.mu.Lock()
	if b.readErr != nil {
		b.mu.Unlock()
		return nil, b.readErr
	}
	b.nextID++
	id := b.nextID
	ch := make(chan message, 1)
	b.waiting[id] = ch
	b.mu.Unlock()
	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if session != "" {
		msg["sessionId"] = session
	}
	data, _ := json.Marshal(msg)
	if _, err := b.in.Write(append(data, 0)); err != nil {
		b.mu.Lock()
		delete(b.waiting, id)
		b.mu.Unlock()
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	select {
	case m, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("%s: the browser stopped", method)
		}
		if m.Error != nil {
			return nil, fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		return m.Result, nil
	case <-ctx.Done():
		b.mu.Lock()
		delete(b.waiting, id)
		b.mu.Unlock()
		return nil, fmt.Errorf("%s: %w", method, ctx.Err())
	}
}

// Page is one tab in a browser context of its own: no cookies or storage
// from another page.
type Page struct {
	b       *Browser
	Session string
	Events  chan Event
	context string
}

// NewPage opens a tab in a new browser context. Close it when done.
func (b *Browser) NewPage(ctx context.Context) (*Page, error) {
	raw, err := b.Call(ctx, "", "Target.createBrowserContext", map[string]any{"disposeOnDetach": true})
	if err != nil {
		return nil, err
	}
	var bc struct {
		BrowserContextID string `json:"browserContextId"`
	}
	_ = json.Unmarshal(raw, &bc)
	p := &Page{b: b, context: bc.BrowserContextID, Events: make(chan Event, 4096)}
	raw, err = b.Call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank", "browserContextId": bc.BrowserContextID})
	if err != nil {
		p.Close()
		return nil, err
	}
	var tg struct {
		TargetID string `json:"targetId"`
	}
	_ = json.Unmarshal(raw, &tg)
	raw, err = b.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": tg.TargetID, "flatten": true})
	if err != nil {
		p.Close()
		return nil, err
	}
	var at struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(raw, &at)
	p.Session = at.SessionID
	b.mu.Lock()
	b.sessions[p.Session] = p.Events
	b.mu.Unlock()
	return p, nil
}

// Call sends a command to the page.
func (p *Page) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	return p.b.Call(ctx, p.Session, method, params)
}

// Close closes the tab and its browser context.
func (p *Page) Close() {
	if p.Session != "" {
		p.b.mu.Lock()
		delete(p.b.sessions, p.Session)
		p.b.mu.Unlock()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = p.b.Call(ctx, "", "Target.disposeBrowserContext", map[string]any{"browserContextId": p.context})
}

// Close stops Chrome and removes its profile.
func (b *Browser) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	_, _ = b.Call(ctx, "", "Browser.close", nil)
	cancel()
	b.in.Close()
	exited := make(chan struct{})
	go func() {
		_ = b.cmd.Wait()
		close(exited)
	}()
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		_ = b.cmd.Process.Kill()
		<-exited
	}
	os.RemoveAll(b.dir)
}

// limitedWriter keeps the first n bytes and drops the rest.
type limitedWriter struct {
	mu sync.Mutex
	w  bytes.Buffer
	n  int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if room := l.n - l.w.Len(); room > 0 {
		l.w.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}
