package proxy

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

// The element picker: on a worktree's app, the proxy adds a small script
// to each page (pick.js). With it you click an element, write a note, and
// send the notes to the worktree's agent. The app needs no change.
//
// The script and its endpoint live under PickPrefix on the app's own name,
// so the page reaches them without CORS, and the app's CSP allows them when
// it allows 'self'.

// PickPrefix is the path the picker's script and endpoint are under.
const PickPrefix = "/__hagos/"

//go:embed pick.js
var pickJS []byte

// Limits on what a page may send: the notes become a file the agent reads.
const (
	pickBodyMax     = 1 << 20
	pickNotesMax    = 30
	pickNoteMax     = 4000
	pickURLMax      = 2000
	pickSelectorMax = 1000
	pickHTMLMax     = 4000
	pickSourceMax   = 500
	pickStylesMax   = 30
	pickStyleMax    = 200
)

// Note is one element a person picked, as the page sends it. All of it
// but Note is text from the page.
type Note struct {
	Note     string            `json:"note"`
	URL      string            `json:"url"`
	Selector string            `json:"selector"`
	HTML     string            `json:"html"`
	Styles   map[string]string `json:"styles"`
	Source   string            `json:"source"` // file:line, when the app's dev build puts it on the element
}

// Picks are the notes of one send.
type Picks struct {
	Notes []Note
	// Origin is scheme://host of the page, from the request's Origin header.
	Origin string
	// The page's window, so a screenshot lays the page out the same way.
	Width, Height int
	Scale         float64
	// Cookies came with the request: a screenshot of a page behind a login
	// needs them.
	Cookies []*http.Cookie
}

// PickFunc takes the notes for rt's agent. It returns what the page shows,
// such as "Sent to claude in eng-123", or an error the page shows.
type PickFunc func(rt Route, p Picks) (string, error)

// picks tells whether rt's pages get the picker for req. On a share
// (tailscale serve), only for this Mac's own Tailscale user: anyone who may
// open a share could otherwise prompt the agent. tailscale serve removes
// identity headers a tailnet peer sends and sets its own.
func (r *Router) picks(rt Route, req *http.Request) bool {
	if r.Pick == nil || !rt.Pick || rt.Machine != "" || rt.Index {
		return false
	}
	if !rt.Shared {
		return true
	}
	login := req.Header.Get("Tailscale-User-Login")
	return r.Owner != nil && login != "" && login == r.Owner()
}

// pickTokenHeader carries the token of the script tag back with a send.
const pickTokenHeader = "X-Hagos-Pick"

// pickToken is a secret of this proxy run. The script tag carries it and a
// send must too, so a program that never loaded a page through the proxy
// cannot send notes.
func (r *Router) pickToken() string {
	r.pickTokenOnce.Do(func() {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		r.pickTokenVal = hex.EncodeToString(b)
	})
	return r.pickTokenVal
}

// injects tells whether the answer to req gets the picker's script: only a
// page the browser loads as a whole (not a fetch of a piece of HTML, as
// htmx and Turbo do, and not a frame).
func injects(req *http.Request) bool {
	return req.Method == http.MethodGet && req.Header.Get("Sec-Fetch-Dest") == "document" &&
		req.Header.Get("Sec-Fetch-Mode") == "navigate"
}

// addPickScript puts the script tag at the end of resp's HTML. Browsers
// take a script after </html> as the last one in <body>, so the page can
// stream through: nothing waits for the whole page. A compressed page is
// left as it is (the request asked for none, see ServeHTTP).
func addPickScript(resp *http.Response, token string) {
	// Not on redirects, empty answers or downloads.
	if resp.StatusCode < 200 || resp.StatusCode == http.StatusNoContent || (resp.StatusCode >= 300 && resp.StatusCode < 400) {
		return
	}
	if d, _, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil && d == "attachment" {
		return
	}
	if typ, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type")); err != nil || typ != "text/html" {
		return
	}
	if enc := resp.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
		return
	}
	tag := pickTag(resp.Header.Values("Content-Security-Policy"), token)
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(resp.Body, strings.NewReader(tag)), resp.Body}
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
}

var nonceRe = regexp.MustCompile(`'nonce-([A-Za-z0-9+/=_-]+)'`)

// pickTag is the script tag. When the app's CSP lets in scripts by nonce,
// the tag gets the page's nonce: such a CSP may not allow 'self'.
func pickTag(csps []string, token string) string {
	nonce := ""
	for _, csp := range csps {
		dirs := map[string]string{}
		for d := range strings.SplitSeq(csp, ";") {
			name, value, _ := strings.Cut(strings.TrimSpace(d), " ")
			dirs[strings.ToLower(name)] = value
		}
		for _, name := range []string{"script-src-elem", "script-src", "default-src"} {
			if value, ok := dirs[name]; ok {
				if m := nonceRe.FindStringSubmatch(value); m != nil {
					nonce = m[1]
				}
				break
			}
		}
		if nonce != "" {
			break
		}
	}
	attr := ""
	if nonce != "" {
		attr = ` nonce="` + html.EscapeString(nonce) + `"`
	}
	return `<script src="` + PickPrefix + `pick.js" data-hagos-pick="` + html.EscapeString(token) + `"` + attr + `></script>`
}

// servePick answers the picker's own paths. ok is false for a path that is
// the app's. allowed is false for someone else on a share.
func (r *Router) servePick(w http.ResponseWriter, req *http.Request, rt Route, allowed bool) bool {
	switch req.URL.Path {
	case PickPrefix + "pick.js", PickPrefix + "pick":
		if !allowed {
			http.Error(w, "only this Mac's Tailscale user can send notes to the agent", http.StatusForbidden)
			return true
		}
	default:
		return false
	}
	switch req.URL.Path {
	case PickPrefix + "pick.js":
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(pickJS)
	case PickPrefix + "pick":
		if req.Method != http.MethodPost {
			http.Error(w, "send notes with POST", http.StatusMethodNotAllowed)
			return true
		}
		if subtle.ConstantTimeCompare([]byte(req.Header.Get(pickTokenHeader)), []byte(r.pickToken())) != 1 {
			// The page is older than this run of the watch service.
			http.Error(w, "the page is older than the Hagos watch service: reload it, then send again (the notes stay)", http.StatusForbidden)
			return true
		}
		p, err := readPicks(w, req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return true
		}
		msg, err := r.Pick(rt, p)
		if err != nil {
			// The page shows the text and keeps the notes.
			http.Error(w, err.Error(), http.StatusConflict)
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
	}
	return true
}

// readPicks reads and checks a send. Only a page on the app's own name may
// send: a browser always sets Origin on a POST, and another site's page
// cannot set it to this name.
func readPicks(w http.ResponseWriter, req *http.Request) (Picks, error) {
	origin, err := url.Parse(req.Header.Get("Origin"))
	if err != nil || origin.Host == "" || !strings.EqualFold(origin.Host, req.Host) || (origin.Scheme != "http" && origin.Scheme != "https") {
		return Picks{}, errors.New("notes come only from the app's own pages")
	}
	if typ, _, _ := mime.ParseMediaType(req.Header.Get("Content-Type")); typ != "application/json" {
		return Picks{}, errors.New("notes come as JSON")
	}
	var body struct {
		Notes  []Note  `json:"notes"`
		Width  int     `json:"width"`
		Height int     `json:"height"`
		Scale  float64 `json:"scale"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, pickBodyMax)).Decode(&body); err != nil {
		return Picks{}, fmt.Errorf("the notes are not readable: %v", err)
	}
	if len(body.Notes) == 0 {
		return Picks{}, errors.New("no notes to send")
	}
	if len(body.Notes) > pickNotesMax {
		return Picks{}, fmt.Errorf("%d notes are too many; send at most %d at a time", len(body.Notes), pickNotesMax)
	}
	p := Picks{
		Origin:  origin.Scheme + "://" + origin.Host,
		Width:   clamp(body.Width, 200, 4000, 1280),
		Height:  clamp(body.Height, 200, 4000, 800),
		Scale:   body.Scale,
		Cookies: req.Cookies(),
	}
	if p.Scale < 1 || p.Scale > 3 {
		p.Scale = 1
	}
	for i, n := range body.Notes {
		if strings.TrimSpace(n.Note) == "" {
			return Picks{}, fmt.Errorf("note %d is empty", i+1)
		}
		u, err := url.Parse(n.URL)
		if err != nil || !strings.EqualFold(u.Host, origin.Host) || (u.Scheme != "http" && u.Scheme != "https") {
			return Picks{}, fmt.Errorf("note %d is about a page on another name", i+1)
		}
		n.Note = cutText(n.Note, pickNoteMax)
		n.URL = cutText(n.URL, pickURLMax)
		n.Selector = cutText(n.Selector, pickSelectorMax)
		n.HTML = cutText(n.HTML, pickHTMLMax)
		n.Source = cutText(n.Source, pickSourceMax)
		styles := map[string]string{}
		for k, v := range n.Styles {
			if len(styles) == pickStylesMax {
				break
			}
			styles[cutText(k, 60)] = cutText(v, pickStyleMax)
		}
		n.Styles = styles
		p.Notes = append(p.Notes, n)
	}
	return p, nil
}

func clamp(n, lo, hi, def int) int {
	if n < lo || n > hi {
		return def
	}
	return n
}

// cutText is s as valid UTF-8, cut to at most n bytes on a rune, with "…"
// when cut.
func cutText(s string, n int) string {
	s = strings.ToValidUTF8(s, "?")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}
