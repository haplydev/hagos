package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// The browser is Chrome or Chromium, driven with the DevTools protocol
// over a pipe (--remote-debugging-pipe): Chrome reads JSON messages on fd 3
// and writes its own on fd 4, each ended by a NUL byte. No port is opened,
// and no Go module is needed for a WebSocket.

// browser is one running Chrome.
type browser struct {
	cmd  *exec.Cmd
	in   io.WriteCloser // Chrome's fd 3
	dir  string         // its profile, removed on close
	done chan struct{}  // closed when the reader stops

	mu      sync.Mutex
	nextID  int64
	waiting map[int64]chan cdpMessage
	// sessions get the events of their page.
	sessions map[string]chan cdpMessage
	readErr  error
	stderr   *limitedWriter
}

type cdpMessage struct {
	ID        int64           `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// launch starts Chrome without a window, with a new empty profile.
func launch(ctx context.Context, bin string) (*browser, error) {
	dir, err := os.MkdirTemp("", "agentctl-smoke-")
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
	b := &browser{in: inW, dir: dir, done: make(chan struct{}), waiting: map[int64]chan cdpMessage{}, sessions: map[string]chan cdpMessage{}}
	b.cmd = exec.Command(bin,
		"--headless=new",
		"--remote-debugging-pipe",
		"--user-data-dir="+dir,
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
		"about:blank",
	)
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
	if _, err := b.call(vctx, "", "Browser.getVersion", nil); err != nil {
		b.close()
		return nil, fmt.Errorf("%s does not answer on --remote-debugging-pipe: %w%s", bin, err, b.lastStderr())
	}
	return b, nil
}

// lastStderr is the last line Chrome wrote on stderr, for an error.
func (b *browser) lastStderr() string {
	b.stderr.mu.Lock()
	defer b.stderr.mu.Unlock()
	lines := strings.Split(strings.TrimSpace(b.stderr.w.String()), "\n")
	if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
		return " (" + oneLine(last, 300) + ")"
	}
	return ""
}

// read takes Chrome's messages until the pipe closes.
func (b *browser) read(r io.ReadCloser) {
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
		var m cdpMessage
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
			case ch <- m:
			default: // a page that logs without end; the rest are dropped
			}
		}
		b.mu.Unlock()
	}
}

// call sends one command and waits for its answer. session is "" for the
// browser itself.
func (b *browser) call(ctx context.Context, session, method string, params any) (json.RawMessage, error) {
	b.mu.Lock()
	if b.readErr != nil {
		b.mu.Unlock()
		return nil, b.readErr
	}
	b.nextID++
	id := b.nextID
	ch := make(chan cdpMessage, 1)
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

// close stops Chrome and removes its profile.
func (b *browser) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	_, _ = b.call(ctx, "", "Browser.close", nil)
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

// pageResult is what one page showed.
type pageResult struct {
	Path   string   `json:"path"`
	URL    string   `json:"url"`
	Status int      `json:"status,omitempty"` // of the page itself, after redirects
	Errors []string `json:"errors,omitempty"` // console errors, uncaught exceptions, failed loads
	// Problem is why the page failed, "" when it is fine.
	Problem    string `json:"problem,omitempty"`
	Screenshot string `json:"screenshot,omitempty"` // a file name next to the check's page
	Took       string `json:"took,omitempty"`
}

const (
	pageTimeout = 45 * time.Second
	// quiet is how long the network must be still after the load event
	// before the page counts as done: a single page app loads its data
	// after the load event.
	quiet    = time.Second
	quietMax = 10 * time.Second
	errsMax  = 20
	// errMax is the most bytes of one error kept: the app's own text.
	errMax = 500
)

// visit loads url in a new tab of its own (no cookies from another page),
// and says what it saw. shot, when not "", is where the screenshot goes.
func (b *browser) visit(ctx context.Context, url, shot string, ignore []*regexp.Regexp) (res pageResult) {
	start := time.Now()
	res.URL = url
	defer func() { res.Took = time.Since(start).Round(100 * time.Millisecond).String() }()
	ctx, cancel := context.WithTimeout(ctx, pageTimeout)
	defer cancel()

	raw, err := b.call(ctx, "", "Target.createBrowserContext", map[string]any{"disposeOnDetach": true})
	if err != nil {
		res.Problem = err.Error()
		return res
	}
	var bc struct {
		BrowserContextID string `json:"browserContextId"`
	}
	_ = json.Unmarshal(raw, &bc)
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = b.call(cctx, "", "Target.disposeBrowserContext", map[string]any{"browserContextId": bc.BrowserContextID})
	}()
	raw, err = b.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank", "browserContextId": bc.BrowserContextID})
	if err != nil {
		res.Problem = err.Error()
		return res
	}
	var tg struct {
		TargetID string `json:"targetId"`
	}
	_ = json.Unmarshal(raw, &tg)
	raw, err = b.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": tg.TargetID, "flatten": true})
	if err != nil {
		res.Problem = err.Error()
		return res
	}
	var at struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(raw, &at)
	s := at.SessionID
	events := make(chan cdpMessage, 4096)
	b.mu.Lock()
	b.sessions[s] = events
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.sessions, s)
		b.mu.Unlock()
	}()

	for _, m := range []struct {
		method string
		params any
	}{
		{"Page.enable", nil},
		{"Runtime.enable", nil},
		{"Log.enable", nil},
		{"Network.enable", nil},
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": 1280, "height": 800, "deviceScaleFactor": 1, "mobile": false}},
	} {
		if _, err := b.call(ctx, s, m.method, m.params); err != nil {
			res.Problem = err.Error()
			return res
		}
	}
	raw, err = b.call(ctx, s, "Page.navigate", map[string]any{"url": url})
	if err != nil {
		res.Problem = err.Error()
		return res
	}
	var nav struct {
		LoaderID  string `json:"loaderId"`
		ErrorText string `json:"errorText"`
	}
	_ = json.Unmarshal(raw, &nav)
	if nav.ErrorText != "" {
		res.Problem = "did not load: " + nav.ErrorText
		return res
	}

	w := pageWatch{loader: nav.LoaderID, inflight: map[string]bool{}, ignore: ignore}
	// Done when the load event came and the network was still for quiet
	// since, or quietMax after the load event (a page that polls).
	var lastNet time.Time
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
wait:
	for {
		select {
		case m := <-events:
			if m.Method == "Page.javascriptDialogOpening" {
				// An alert() would hold the page until the timeout.
				go func() { _, _ = b.call(ctx, s, "Page.handleJavaScriptDialog", map[string]any{"accept": true}) }()
			}
			if w.take(m) || strings.HasPrefix(m.Method, "Network.") {
				lastNet = time.Now()
			}
		case <-tick.C:
			if w.loadedAt.IsZero() {
				continue
			}
			if len(w.inflight) == 0 && time.Since(lastNet) >= quiet || time.Since(w.loadedAt) >= quietMax {
				break wait
			}
		case <-ctx.Done():
			if w.loadedAt.IsZero() {
				res.Problem = fmt.Sprintf("did not load in %s", pageTimeout)
				res.Status, res.Errors = w.status, w.errs
				return res
			}
			break wait
		}
	}
	// The events that came before it stopped waiting.
drain:
	for {
		select {
		case m := <-events:
			w.take(m)
		default:
			break drain
		}
	}
	res.Status, res.Errors = w.status, w.errs
	if w.dropped > 0 {
		res.Errors = append(res.Errors, fmt.Sprintf("(%d more errors)", w.dropped))
	}
	if shot != "" {
		sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if raw, err := b.call(sctx, s, "Page.captureScreenshot", map[string]any{"format": "jpeg", "quality": 70}); err == nil {
			var sc struct {
				Data string `json:"data"`
			}
			if json.Unmarshal(raw, &sc) == nil {
				if data, err := base64.StdEncoding.DecodeString(sc.Data); err == nil && os.WriteFile(shot, data, 0o600) == nil {
					res.Screenshot = filepath.Base(shot)
				}
			}
		}
	}
	return res
}

// pageWatch follows the events of one page.
type pageWatch struct {
	loader   string
	status   int
	inflight map[string]bool
	loadedAt time.Time
	errs     []string
	dropped  int
	ignore   []*regexp.Regexp
}

// take reads one event, and says if it was the load event.
func (w *pageWatch) take(m cdpMessage) bool {
	switch m.Method {
	case "Page.loadEventFired":
		w.loadedAt = time.Now()
		return true
	case "Network.requestWillBeSent":
		var p struct {
			RequestID string `json:"requestId"`
			Request   struct {
				URL string `json:"url"`
			} `json:"request"`
		}
		if json.Unmarshal(m.Params, &p) == nil && !strings.HasPrefix(p.Request.URL, "data:") {
			w.inflight[p.RequestID] = true
		}
	case "Network.loadingFinished", "Network.loadingFailed":
		var p struct {
			RequestID string `json:"requestId"`
		}
		if json.Unmarshal(m.Params, &p) == nil {
			delete(w.inflight, p.RequestID)
		}
	case "Network.responseReceived":
		var p struct {
			RequestID string `json:"requestId"`
			Response  struct {
				Status int `json:"status"`
			} `json:"response"`
		}
		if json.Unmarshal(m.Params, &p) == nil && p.RequestID == w.loader {
			w.status = p.Response.Status
		}
	case "Runtime.consoleAPICalled":
		var p struct {
			Type string `json:"type"`
			Args []struct {
				Type        string          `json:"type"`
				Value       json.RawMessage `json:"value"`
				Description string          `json:"description"`
			} `json:"args"`
		}
		if json.Unmarshal(m.Params, &p) != nil || (p.Type != "error" && p.Type != "assert") {
			return false
		}
		var parts []string
		for _, a := range p.Args {
			var s string
			switch {
			case a.Type == "string" && json.Unmarshal(a.Value, &s) == nil:
			case a.Description != "":
				s = a.Description
			default:
				s = string(a.Value)
			}
			parts = append(parts, s)
		}
		w.add("console.error: " + strings.Join(parts, " "))
	case "Runtime.exceptionThrown":
		var p struct {
			ExceptionDetails struct {
				Text      string `json:"text"`
				URL       string `json:"url"`
				Exception *struct {
					Description string `json:"description"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if json.Unmarshal(m.Params, &p) != nil {
			return false
		}
		d := p.ExceptionDetails
		text := d.Text
		if d.Exception != nil && d.Exception.Description != "" {
			text = d.Exception.Description
		}
		w.add("uncaught: " + text)
	case "Log.entryAdded":
		var p struct {
			Entry struct {
				Level  string `json:"level"`
				Source string `json:"source"`
				Text   string `json:"text"`
				URL    string `json:"url"`
			} `json:"entry"`
		}
		if json.Unmarshal(m.Params, &p) != nil || p.Entry.Level != "error" {
			return false
		}
		// Most browsers ask for /favicon.ico by themselves; the app did not.
		if strings.HasSuffix(p.Entry.URL, "/favicon.ico") {
			return false
		}
		text := p.Entry.Text
		if p.Entry.URL != "" && !strings.Contains(text, p.Entry.URL) {
			text += " " + p.Entry.URL
		}
		w.add(p.Entry.Source + ": " + text)
	}
	return false
}

// add keeps an error, unless the config ignores it. The ignored ones do
// not count toward errsMax, so "(n more errors)" is never one of them.
func (w *pageWatch) add(s string) {
	if slices.ContainsFunc(w.ignore, func(re *regexp.Regexp) bool { return re.MatchString(s) }) {
		return
	}
	if len(w.errs) >= errsMax {
		w.dropped++
		return
	}
	w.errs = append(w.errs, cut(strings.ToValidUTF8(s, "?"), errMax))
}
