package main

// What plugins can show you: notifications (hagos notify, or a notify
// line from their watch hook) and pages, which the phone app links to and
// serves from the plugin's pages folder. The digest plugin uses both for
// its morning summary. See docs/plugins-plan.md.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/phone"
)

// pluginNotice is a notification from a plugin.
type pluginNotice struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	// Page is a file or folder in the plugin's pages folder. A tap on the
	// notification opens it: on the Mac the file, on the phone through the
	// app.
	Page  string `json:"page"`
	Sound string `json:"sound"` // a macOS sound; default Glass
}

// Limits, so a plugin cannot make a notification no phone takes.
const (
	noticeTitleMax = 200
	noticeBodyMax  = 3000
)

// pagesDir is the folder the phone app serves a plugin's pages from.
func pagesDir(name string) string { return filepath.Join(config.StateDir(), "plugins", name, "pages") }

// cleanNotice checks n and cuts what is too long.
func cleanNotice(n pluginNotice) (pluginNotice, error) {
	n.Title = strings.TrimSpace(n.Title)
	if n.Title == "" {
		return n, errors.New("a notification needs a title")
	}
	n.Title = cutBytes(n.Title, noticeTitleMax)
	n.Body = cutBytes(strings.TrimSpace(n.Body), noticeBodyMax)
	n.Sound = config.FirstNonEmpty(n.Sound, "Glass")
	if !pluginNameRe.MatchString(strings.ToLower(n.Sound)) {
		return n, fmt.Errorf("sound %q is no macOS sound name (like Glass)", n.Sound)
	}
	if n.Page != "" && !filepath.IsLocal(strings.TrimSuffix(n.Page, "/")) {
		return n, fmt.Errorf("page %q is not a path inside the plugin's pages folder", n.Page)
	}
	return n, nil
}

// cutBytes cuts s to at most n bytes, at a rune.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n-len("…")]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "…"
}

// pluginNotify shows the plugin's notification here and on the phone, and
// gives the notify event to the plugins that want it.
func pluginNotify(name string, n pluginNotice) error {
	n, err := cleanNotice(n)
	if err != nil {
		return err
	}
	if n.Page == "" {
		notify(n.Title, n.Body, n.Sound, "")
		return nil
	}
	if name == "" || !pluginNameRe.MatchString(name) {
		return errors.New("a notification with a page comes from a plugin: run it as hagos plugin <name> ...")
	}
	file := filepath.Join(pagesDir(name), filepath.FromSlash(strings.TrimSuffix(n.Page, "/")))
	if info, err := os.Stat(file); err != nil {
		return fmt.Errorf("page %q: %w", n.Page, err)
	} else if info.IsDir() {
		file = filepath.Join(file, "index.html")
	}
	mac := (&url.URL{Scheme: "file", Path: file}).String()
	app := "api/plugins/" + name + "/" + (&url.URL{Path: n.Page}).EscapedPath()
	printNotice(n.Title, n.Body)
	notifyLink(n.Title, n.Body, n.Sound, mac, app)
	return nil
}

// notifyCmd is `hagos notify`: a plugin's notification, as JSON on
// stdin. A plugin's watch hook prints a notify line instead, so the watch
// service sends it, with the notify event the other plugins hear.
func (a *app) notifyCmd(args []string) error {
	if len(args) > 0 {
		return errors.New(`hagos notify takes the notification as JSON on stdin: {"title": "...", "body": "...", "page": "..."}`)
	}
	if info, err := os.Stdin.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
		return errors.New(`hagos notify reads JSON on stdin: echo '{"title": "Hi"}' | hagos notify`)
	}
	var n pluginNotice
	dec := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&n); err != nil {
		return fmt.Errorf("hagos notify: the JSON on stdin: %w", err)
	}
	if err := pluginNotify(config.Getenv("HAGOS_PLUGIN"), n); err != nil {
		return err
	}
	return nil
}

// pluginPages are the pages the phone app links to: of each plugin that is
// on, says "page" in describe, and has a pages/index.html. The app asks on
// every look, and describe can take seconds (a broken plugin: 10), so it
// gets the last list, and a list older than 30 seconds is made again in the
// background. Only the first look waits for one.
var pluginPages = struct {
	sync.Mutex
	at         time.Time
	pages      []phone.Page
	broken     map[string]bool // describe failed on the last look
	refreshing bool
}{}

func listPluginPages() []phone.Page {
	pluginPages.Lock()
	if pluginPages.at.IsZero() {
		pluginPages.Unlock()
		return findPluginPages()
	}
	if time.Since(pluginPages.at) >= 30*time.Second && !pluginPages.refreshing {
		pluginPages.refreshing = true
		goSafe("plugin pages", func() { findPluginPages() })
	}
	defer pluginPages.Unlock()
	return slices.Clone(pluginPages.pages)
}

// findPluginPages makes the list of pages, and keeps it.
func findPluginPages() []phone.Page {
	done := false
	defer func() {
		if !done { // a panic: try again on the next look
			pluginPages.Lock()
			pluginPages.refreshing = false
			pluginPages.Unlock()
		}
	}()
	var pages []phone.Page
	broken := map[string]bool{}
	if cfg, err := config.Load(&git.Repo{}); err == nil {
		plugins, _ := pluginsOf(cfg)
		for _, p := range plugins {
			info, err := p.describe()
			if err != nil {
				broken[p.Name] = true
				continue
			}
			if info.Page == "" || !fileExists(filepath.Join(pagesDir(p.Name), "index.html")) {
				continue
			}
			pages = append(pages, phone.Page{Plugin: p.Name, Title: info.Page, Href: "api/plugins/" + p.Name + "/"})
		}
	}
	pluginPages.Lock()
	pluginPages.broken = broken
	pluginPages.at, pluginPages.pages, pluginPages.refreshing = time.Now(), pages, false
	pluginPages.Unlock()
	done = true
	return slices.Clone(pages)
}

// Reuse the page scan's describe results. A broken plugin can take ten
// seconds and its error can contain credentials.
func phonePlugins(tables map[string]map[string]any) []phone.Plugin {
	pluginPages.Lock()
	broken := pluginPages.broken
	pluginPages.Unlock()

	var plugins []phone.Plugin
	for _, row := range pluginInventory(tables) {
		if row.State == "on" && broken[row.Name] {
			row.State = "broken"
		}
		plugins = append(plugins, phone.Plugin{
			Name: row.Name, About: row.About, State: row.State,
			Installed: row.Program != "", Invalid: !pluginNameRe.MatchString(row.Name),
		})
	}
	return plugins
}

// handlePluginPage serves a file from a plugin's pages folder, for the
// phone app: api/plugins/<name>/<file...>. A folder serves its index.html.
// Only plugins that are on, and nothing outside the folder (os.Root also
// keeps links from leading out).
func handlePluginPage(w http.ResponseWriter, r *http.Request) {
	name, file := r.PathValue("plugin"), r.PathValue("file")
	if !slices.ContainsFunc(listPluginPages(), func(p phone.Page) bool { return p.Plugin == name }) {
		http.Error(w, "no such page", http.StatusNotFound)
		return
	}
	servePage(w, r, pagesDir(name), file)
}

// actionTimeout is how long a plugin's action may take: the page waits for
// it. An action that takes longer starts its work in the background, as
// the ask plugin does.
const actionTimeout = 30 * time.Second

// actionBodyMax is the most a page may post to an action.
const actionBodyMax = 64 << 10

// notActions are core's hooks: a page never runs them, whatever describe
// says.
var notActions = []string{"describe", "resolve", "watch", "event", "doctor"}

// handlePluginAction runs one of a plugin's commands for its page in the
// phone app: POST api/plugins/<name>/actions/<action>, with the posted
// JSON on stdin, and answers with the JSON the plugin prints. Only plugins
// that are on, and only the actions their describe names. The app's guard
// has let the request in, as for a start from the phone.
func handlePluginAction(w http.ResponseWriter, r *http.Request) {
	name, action := r.PathValue("plugin"), r.PathValue("action")
	cfg, err := config.Load(&git.Repo{})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	plugins, _ := pluginsOf(cfg)
	i := slices.IndexFunc(plugins, func(p plugin) bool { return p.Name == name })
	if i < 0 {
		http.Error(w, "no plugin called "+name+" is on", http.StatusNotFound)
		return
	}
	p := plugins[i]
	info, err := p.describe()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if !pluginNameRe.MatchString(action) || slices.Contains(notActions, action) || !slices.Contains(info.Actions, action) {
		http.Error(w, "the "+name+" plugin has no action "+action, http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, actionBodyMax+1))
	switch {
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case len(body) > actionBodyMax:
		http.Error(w, "too much to send", http.StatusRequestEntityTooLarge)
		return
	case !json.Valid(body):
		http.Error(w, "send JSON", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), actionTimeout)
	defer cancel()
	cmd := p.command(ctx, action)
	cmd.Stdin = bytes.NewReader(body)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if ctx.Err() != nil {
			msg = "the " + name + " plugin took too long"
		} else if msg == "" {
			msg = err.Error()
		}
		http.Error(w, cutBytes(msg, 2000), http.StatusBadGateway)
		return
	}
	if !json.Valid(out) {
		http.Error(w, "the "+name+" plugin did not answer with JSON", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out)
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func servePage(w http.ResponseWriter, r *http.Request, dir, file string) {
	notFound := func() { http.Error(w, "no such page", http.StatusNotFound) }
	name := config.FirstNonEmpty(strings.TrimSuffix(file, "/"), ".")
	if !filepath.IsLocal(name) {
		notFound()
		return
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		notFound()
		return
	}
	defer root.Close()
	info, err := root.Stat(name)
	if err != nil {
		notFound()
		return
	}
	if info.IsDir() {
		if file != "" && !strings.HasSuffix(file, "/") {
			// The page's own links are relative to the folder. Relative, so
			// it works wherever the app is served (http.Redirect makes it
			// absolute).
			w.Header().Set("Location", url.PathEscape(filepath.Base(name))+"/")
			w.WriteHeader(http.StatusFound)
			return
		}
		name = filepath.Join(name, "index.html")
	}
	f, err := root.Open(name)
	if err != nil {
		notFound()
		return
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || info.IsDir() {
		notFound()
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if filepath.Ext(name) == ".html" {
		// The plugin's own page, like the app's: a plugin is a program you
		// chose to run.
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		// It shares the app's origin, so a yes to the microphone for a call
		// (phone/call.html) would count here too. This does not stop one
		// that opens the call page in a window and runs it: a plugin is a
		// program you chose to run.
		w.Header().Set("Permissions-Policy", "microphone=()")
	} else {
		// Other files may be other people's (the pictures in a PR). Even one
		// that is not what it says must not run scripts as the app. img-src
		// and media-src 'self' let a picture or video opened on its own show.
		w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'; sandbox")
	}
	// ServeContent answers range requests, which phones need for video.
	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}
