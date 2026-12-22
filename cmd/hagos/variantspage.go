package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/proxy"
)

// The page of a repo's hagos variants, on variants.<repo>.local: the apps
// of a set side by side (one at a time on a phone), each with a form to
// pick it. The proxy serves it on this Mac only.

var (
	variantsTokenOnce sync.Once
	variantsTokenVal  string
	// variantsPicking has a lock per set: a second pick of the same set
	// waits for none, it is refused, until the first has removed the others.
	variantsPicking sync.Map
)

// variantsToken is in the page's forms, and a pick must bring it back. A
// variant's app in a frame is of another origin, so it cannot read it.
func variantsToken() string {
	variantsTokenOnce.Do(func() {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		variantsTokenVal = hex.EncodeToString(b)
	})
	return variantsTokenVal
}

// variantsPage serves the variants route rt. look gives what the watch saw
// last (nil before its first look).
type variantsPage struct {
	a    *app
	look func() *watchLook
	// notify tells you how the removal after a pick went.
	notify func(title, body string)
}

func (p *variantsPage) ServeRoute(w http.ResponseWriter, req *http.Request, rt proxy.Route) {
	// No page may frame this one: a variant's app could hide it in a frame
	// and get a click on Pick there, where origin and token pass.
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
	w.Header().Set("X-Frame-Options", "DENY")
	path := strings.Trim(req.URL.Path, "/")
	name, action, _ := strings.Cut(path, "/")
	sets := loadVariantSets(config.Slugify(rt.Repo, 30))
	if name == "" {
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			http.Error(w, "use GET", http.StatusMethodNotAllowed)
			return
		}
		switch len(sets) {
		case 0:
			variantsHTML(w, http.StatusNotFound, "No variants of "+rt.Repo, `<p>Start some with <code>hagos variants 3 "task"</code>.</p>`)
		case 1:
			p.serveSet(w, req, rt, sets[0])
		default:
			var b strings.Builder
			b.WriteString("<ul>")
			for _, s := range sets {
				fmt.Fprintf(&b, `<li><a href="/%s">%s</a>: %s</li>`, html.EscapeString(s.Name), html.EscapeString(s.Name), html.EscapeString(config.Truncate(s.Task, 120)))
			}
			b.WriteString("</ul>")
			variantsHTML(w, http.StatusOK, "Variants of "+rt.Repo, b.String())
		}
		return
	}
	var set *variantSet
	for _, s := range sets {
		if s.Name == name {
			set = s
		}
	}
	if set == nil {
		variantsHTML(w, http.StatusNotFound, "No variants called "+name, `<p><a href="/">All variants of this repo</a></p>`)
		return
	}
	switch {
	case action == "" && (req.Method == http.MethodGet || req.Method == http.MethodHead):
		p.serveSet(w, req, rt, set)
	case action == "pick" && req.Method == http.MethodPost:
		p.servePick(w, req, set)
	default:
		http.NotFound(w, req)
	}
}

// pageOrigin is the origin the page has: the scheme and the host it was
// asked by.
func pageOrigin(req *http.Request) string {
	scheme := "http"
	if req.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + req.Host
}

// appURL is the app of the worktree at path, through the same proxy as
// the page: same scheme, same port.
func appURL(req *http.Request, repo, path string) string {
	scheme, port := "http", ""
	if req.TLS != nil {
		scheme = "https"
	}
	if _, p, err := net.SplitHostPort(req.Host); err == nil {
		port = ":" + p
	}
	return scheme + "://" + config.HostName(repo, path) + port
}

func (p *variantsPage) variantLook() variantLook {
	l := variantLook{}
	if w := p.look(); w != nil {
		l.wss, l.agents, l.reviewTabs = w.wss, w.agents, w.reviewTabs
	}
	l.queue, _ = loadQueue()
	return l
}

func (p *variantsPage) serveSet(w http.ResponseWriter, req *http.Request, rt proxy.Route, s *variantSet) {
	states := variantStates(s, p.variantLook())
	var b strings.Builder
	fmt.Fprintf(&b, `<header class="top"><h1>%s</h1><p class="task">%s</p>`, html.EscapeString(s.Name), html.EscapeString(s.Task))
	switch {
	case s.Picked != 0:
		fmt.Fprintf(&b, `<p class="note">You picked variant %d. The others are being removed.</p>`, s.Picked)
	case s.DoneAt == nil:
		b.WriteString(`<p class="note">Not all of them are done yet. Reload to see how far they are.</p>`)
	}
	b.WriteString(`<nav class="tabs">`)
	for _, v := range states {
		fmt.Fprintf(&b, `<button type="button" data-v="%d">%d</button>`, v.N, v.N)
	}
	b.WriteString(`</nav></header><main class="grid">`)
	for _, v := range states {
		url := appURL(req, rt.Repo, v.Path)
		title := v.Plan
		if title == "" {
			title = v.Name
		}
		fmt.Fprintf(&b, `<section class="v" id="v%d"><div class="head"><div class="t"><b>%d</b> %s</div><div class="m">%s · <a href="%s" target="_blank" rel="noopener">open in a tab</a></div>`,
			v.N, v.N, html.EscapeString(title), html.EscapeString(v.Status), html.EscapeString(url))
		if s.Picked == 0 && config.DirExists(v.Path) {
			fmt.Fprintf(&b, `<form method="post" action="/%s/pick"><input type="hidden" name="token" value="%s"><input type="hidden" name="n" value="%d">`+
				`<input name="note" maxlength="2000" placeholder="Note for it (optional): header from 1, colours from 3"><button>Pick %d</button></form>`,
				html.EscapeString(s.Name), variantsToken(), v.N, v.N)
		}
		b.WriteString(`</div>`)
		if config.DirExists(v.Path) {
			fmt.Fprintf(&b, `<iframe src="%s" title="variant %d"></iframe>`, html.EscapeString(url), v.N)
		} else {
			fmt.Fprintf(&b, `<p class="empty">Variant %d is %s.</p>`, v.N, html.EscapeString(v.Status))
		}
		b.WriteString(`</section>`)
	}
	b.WriteString(`</main>`)
	variantsFullHTML(w, http.StatusOK, "Variants: "+s.Name, b.String(), len(states))
}

func (p *variantsPage) servePick(w http.ResponseWriter, req *http.Request, s *variantSet) {
	// A form on another origin (a variant's app) is sent with that origin.
	if req.Header.Get("Origin") != pageOrigin(req) {
		http.Error(w, "a pick comes from the variants page only", http.StatusForbidden)
		return
	}
	req.Body = http.MaxBytesReader(w, req.Body, 64<<10)
	if err := req.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.PostFormValue("token")), []byte(variantsToken())) != 1 {
		variantsHTML(w, http.StatusForbidden, "The page is old", `<p>The watch service started again since this page loaded. <a href="/`+html.EscapeString(s.Name)+`">Load it again</a> and pick once more.</p>`)
		return
	}
	n, err := strconv.Atoi(req.PostFormValue("n"))
	if err != nil {
		http.Error(w, "no variant number", http.StatusBadRequest)
		return
	}
	mu, _ := variantsPicking.LoadOrStore(s.file(), &sync.Mutex{})
	if !mu.(*sync.Mutex).TryLock() {
		variantsHTML(w, http.StatusConflict, "Picking already", `<p>A pick of these variants runs now. You get a notification when it is done.</p>`)
		return
	}
	msg, err := p.a.beginPick(s, n, req.PostFormValue("note"))
	if err != nil {
		mu.(*sync.Mutex).Unlock()
		variantsHTML(w, http.StatusConflict, "Not picked", "<p>"+html.EscapeString(err.Error())+`</p><p><a href="/`+html.EscapeString(s.Name)+`">Back to the variants</a></p>`)
		return
	}
	kept := filepath.Base(s.Worktrees[n-1])
	goSafe("variants pick", func() {
		defer mu.(*sync.Mutex).Unlock()
		var removed []string
		err := p.a.finishPick(s, func(name string) { removed = append(removed, name) })
		switch {
		case err != nil:
			p.notify("Not all variants of "+s.Name+" are removed", err.Error())
		case len(removed) > 0:
			p.notify("Kept "+kept, "Removed "+strings.Join(removed, ", ")+". Their work is saved, and they are in the archive.")
		}
	})
	appLink := appURL(req, filepath.Base(s.Primary), s.Worktrees[n-1])
	variantsHTML(w, http.StatusOK, "Kept variant "+strconv.Itoa(n), "<p>"+html.EscapeString(msg)+"</p>"+
		`<p>The others are being removed; you get a notification when that is done. Their work is saved in a ref, and their records and transcripts are in the archive (<code>hagos archive</code>).</p>`+
		`<p><a href="`+html.EscapeString(appLink)+`">Open `+html.EscapeString(kept)+`</a></p>`)
}

const variantsStyle = `*{box-sizing:border-box}
body{font-family:system-ui,sans-serif;color:#222;margin:0;height:100vh;display:flex;flex-direction:column}
code{background:#f3f3f3;padding:.1rem .3rem}
.top{padding:.6rem 1rem;border-bottom:1px solid #e5e5e5}
.top h1{font-size:1.1rem;margin:0}
.task{margin:.2rem 0;color:#444;white-space:pre-wrap;max-height:4.5em;overflow:auto}
.note{margin:.2rem 0;color:#8a5a00}
.grid{display:grid;grid-template-columns:repeat(var(--n),1fr);flex:1;min-height:0}
.v{display:flex;flex-direction:column;min-width:0;border-right:1px solid #e5e5e5}
.head{padding:.5rem .6rem;border-bottom:1px solid #e5e5e5}
.t{font-weight:600;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
.t b{display:inline-block;min-width:1.4em;text-align:center;background:#222;color:#fff;border-radius:.3em;margin-right:.3em}
.m{color:#666;font-size:.85rem;margin:.2rem 0}
form{display:flex;flex-wrap:wrap;gap:.4rem}
form input[name=note]{flex:1 1 12rem;min-width:0;padding:.35rem}
button{padding:.35rem .8rem;cursor:pointer}
iframe{flex:1;border:0;width:100%}
.empty{padding:1rem;color:#888}
.tabs{display:none;gap:.4rem;margin-top:.4rem}
.tabs button[aria-pressed=true]{background:#222;color:#fff}
@media (max-width:900px){.grid{display:flex}.v{display:none;flex:1}.v.on{display:flex}.tabs{display:flex}}`

const variantsScript = `(function(){var bs=document.querySelectorAll('.tabs button');function show(n){document.querySelectorAll('.v').forEach(function(s){s.classList.toggle('on',s.id==='v'+n)});bs.forEach(function(b){b.setAttribute('aria-pressed',b.dataset.v===String(n))})}bs.forEach(function(b){b.addEventListener('click',function(){show(b.dataset.v)})});if(bs.length)show(bs[0].dataset.v)})();`

// variantsFullHTML is the page with the apps: the whole window.
func variantsFullHTML(w http.ResponseWriter, status int, title, body string, n int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>%s</title><style>%s</style></head><body style="--n:%d">%s<script>%s</script></body></html>`,
		html.EscapeString(title), variantsStyle, n, body, variantsScript)
}

// variantsHTML is a short page: a message.
func variantsHTML(w http.ResponseWriter, status int, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>`+html.EscapeString(title)+
		`</title><style>body{font-family:system-ui,sans-serif;max-width:48rem;margin:3rem auto;padding:0 1rem;color:#222}code{background:#f3f3f3;padding:.1rem .3rem}</style></head><body><h1>`+
		html.EscapeString(title)+`</h1>`+body+`</body></html>`)
}
