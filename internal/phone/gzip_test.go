package phone

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/loop"
	"github.com/haplydev/hagos/internal/mux"
)

type benchMux struct {
	mux.Plain
	agents []mux.Agent
	screen []byte
}

func (m benchMux) Agents() ([]mux.Agent, error)                  { return m.agents, nil }
func (m benchMux) Look() (mux.Look, error)                       { return mux.Look{Agents: m.agents}, nil }
func (m benchMux) ReadScreen(string, bool, bool) ([]byte, error) { return m.screen, nil }

func benchmarkDiffPayload() *Diff {
	verbs := []string{"fetch", "parse", "validate", "encode", "stream", "cache", "resolve", "dispatch", "verify", "flush", "prune", "sync", "collect", "render", "merge"}
	nouns := []string{"Session", "Worktree", "Header", "Review", "Archive", "Tunnel", "Queue", "Branch", "Commit", "Payload", "Metric", "Snapshot", "Filter", "Cursor", "Token"}
	files := make([]DiffFile, 12)
	for i := range files {
		name := fmt.Sprintf("internal/%s/%s_%s.go", strings.ToLower(nouns[i%len(nouns)]), verbs[i%len(verbs)], strings.ToLower(nouns[(i+3)%len(nouns)]))
		var patch strings.Builder
		fmt.Fprintf(&patch, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1,120 +1,125 @@\n", name, name, name, name)
		for line := range 120 {
			v := verbs[(i*7+line)%len(verbs)]
			n := nouns[(i*5+line*3)%len(nouns)]
			switch line % 7 {
			case 0:
				fmt.Fprintf(&patch, "-func %s%s%d(ctx context.Context, cfg *Config, id string) (%s, error) {\n", v, n, line+i*100, n)
				fmt.Fprintf(&patch, "+func %s%s%d(ctx context.Context, cfg *Config, id string, opts Options) (%s, error) {\n", v, n, line+i*100, n)
			case 1:
				fmt.Fprintf(&patch, " \tif id == \"\" || cfg == nil { return %s{}, fmt.Errorf(\"%s %s: missing id %%d\", %d) }\n", n, v, strings.ToLower(n), line+i*13)
			case 2:
				fmt.Fprintf(&patch, "-\tval, err := store.Read%s(ctx, id)\n", n)
				fmt.Fprintf(&patch, "+\tval, err := store.Read%sWithTimeout(ctx, id, opts.Timeout)\n", n)
			case 3:
				fmt.Fprintf(&patch, " \tif err != nil { return %s{}, fmt.Errorf(\"read %s %%q (step %d): %%w\", id, err) }\n", n, strings.ToLower(n), line*17+i)
			case 4:
				fmt.Fprintf(&patch, " \t// Keep %s %s ordered by updated timestamp (bucket %04x).\n", v, strings.ToLower(n), (i*97+line*31)&0xffff)
			case 5:
				fmt.Fprintf(&patch, " \tval.Revision = %d\n", 1000+i*131+line*7)
			default:
				fmt.Fprintf(&patch, " \treturn val, nil // ok for %s/%s #%d\n", v, strings.ToLower(n), i*1000+line)
			}
		}
		files[i] = DiffFile{
			Path:    name,
			Added:   35,
			Deleted: 35,
			Patch:   patch.String(),
		}
	}
	return &Diff{
		Name:  "feat-gzip",
		Base:  "main",
		Files: files,
		Review: &ReviewOnDiff{
			Findings: []DiffFinding{
				{Title: "Drop Content-Length when compressing", Severity: "medium", Where: files[0].Path + ":12", Text: "Ensure Content-Length is removed and strong ETags are weakened when Content-Encoding: gzip is applied."},
			},
		},
	}
}

func benchmarkMessagesPayload() []Message {
	topics := []string{
		"diff parser header matching", "Tailscale serve proxy buffering", "worktree archive loading",
		"SQLite event log indexing", "transcript sync directory walking", "fleet tunnel frame limits",
		"Safari ETag revalidation", "iOS WebView bridge navigation", "loop schedule timezone drift",
		"review finding line placement", "PR feedback bot filtering", "merge button readiness check",
	}
	files := []string{
		"internal/phone/server.go", "internal/phone/static.go", "internal/phone/diff.go",
		"internal/phone/prview.go", "cmd/hagos/diff.go", "cmd/hagos/events.go",
		"internal/fleet/tunnel.go", "internal/loop/loop.go", "phone/src/diff.tsx",
		"phone/src/main.tsx", "phone/src/api.ts", "cmd/hagos/mergebutton.go",
	}
	msgs := make([]Message, 80)
	at := time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC)
	for i := range msgs {
		t1 := topics[i%len(topics)]
		t2 := topics[(i*5+3)%len(topics)]
		f1 := files[i%len(files)]
		f2 := files[(i*3+1)%len(files)]
		from := "agent"
		text := fmt.Sprintf("Investigated %s in `%s` (pass %d).\n\n1. Measured %d ms median across %d samples before changing `%s`.\n2. Checked interaction with %s and confirmed no regressions on edge cases (empty body, 204, 304, range requests, and binary media).\n3. Added unit test `TestCase%03d` covering both compressed and identity callers.", t1, f1, i+1, 40+(i*19)%180, 5+i%10, f2, t2, i+1)
		if i%3 == 0 {
			from = "you"
			text = fmt.Sprintf("Can you check %s in %s? Also verify how %s behaves when the hub answers from %s (case #%d).", t1, f1, t2, f2, i+1)
		}
		msgs[i] = Message{
			From: from,
			Text: text,
			At:   at.Add(time.Duration(i) * time.Minute),
		}
	}
	return msgs
}

func benchmarkStateLoops() []loop.Row {
	areas := []string{
		"gc worktree scanning", "workstream event log replay", "Claude session log parsing",
		"fleet transcript chunk pulls", "usage log discovery", "phone diff patch generation",
		"archive markdown search", "FTS5 transcript query ordering", "PR GraphQL batching",
		"merge readiness checks", "plugin watch reconciliation", "loop schedule evaluation",
		"herdr pane scrollback decoding", "web push notification fanout", "config file reloading",
		"deploy hook verification", "worktree port allocation", "review finding line mapping",
	}
	rows := make([]loop.Row, 18)
	for i := range rows {
		var report strings.Builder
		fmt.Fprintf(&report, "Result: pr\n\n")
		for k := range 16 {
			area := areas[(i+k*3)%len(areas)]
			other := areas[(i*2+k*5+1)%len(areas)]
			before := 120 + ((i*37 + k*53) % 900)
			after := before/4 + ((i + k) % 25)
			fmt.Fprintf(&report, "- Run #%d (%s): benchmarked `%s` across %d items; median dropped from %d ms to %d ms (%d kB -> %d kB). Checked `%s` and left untouched because gain was under 15%%. Commit %07x, PR #%d.\n",
				i*20+k+1, area, strings.ReplaceAll(area, " ", "_"), 20+(i*11+k*7)%400, before, after, 180+k*23+i*9, 32+k*5+i*2, other, (i*9973+k*7919+0x1a2b3c)&0xfffffff, 400+i*10+k)
		}
		name := fmt.Sprintf("loop-%02d-%s", i, strings.Split(areas[i], " ")[0])
		rows[i] = loop.Row{
			Key:      "hagos/" + name,
			Name:     name,
			Repo:     "hagos",
			Owner:    "haplydev/hagos",
			Schedule: fmt.Sprintf("every %dh", 6+i%18),
			Next:     fmt.Sprintf("in %dh%02dm", 1+i%11, (i*17)%60),
			On:       true,
			CanRun:   true,
			Today:    fmt.Sprintf("$%d.%02d", i%3, (i*29)%100),
			Week:     fmt.Sprintf("$%d.%02d", 2+i%9, (i*43)%100),
			LastKind: "PR",
			Last: &loop.Result{
				Started: time.Date(2027, 1, 2, 4, i, 0, 0, time.UTC),
				Text:    report.String(),
				PR:      fmt.Sprintf("https://github.com/haplydev/hagos/pull/%d", 450+i),
			},
		}
	}
	return rows
}

func BenchmarkPhoneAPIGzip(b *testing.B) {
	b.Setenv("XDG_STATE_HOME", b.TempDir())
	b.Setenv("XDG_CONFIG_HOME", b.TempDir())

	key, err := MakePathKey()
	if err != nil {
		b.Fatal(err)
	}

	repoDir := b.TempDir()
	diffResp := benchmarkDiffPayload()
	msgResp := benchmarkMessagesPayload()

	var screenLines strings.Builder
	pkgs := []string{"internal/phone", "internal/fleet", "internal/loop", "internal/git", "cmd/hagos", "internal/usage"}
	for i := range 160 {
		fmt.Fprintf(&screenLines, "\x1b[32mPASS\x1b[0m github.com/haplydev/hagos/%s TestScenario%03d_%04x (0.%02ds) — verified %d bytes in %d ms\n",
			pkgs[i%len(pkgs)], i, (i*48271)&0xffff, (i*7)%99, 1024+i*317, 3+(i*13)%90)
	}

	fm := benchMux{
		agents: []mux.Agent{{
			PaneID:      "p1",
			WorkspaceID: "w1",
			TabID:       "t1",
			Kind:        "claude",
			AgentStatus: "done",
			Cwd:         repoDir,
		}},
		screen: []byte(screenLines.String()),
	}

	rm := New(Deps{
		Mux: fm,
		Diff: func(mux.Agent, *git.Repo) (*Diff, error) {
			return diffResp, nil
		},
		Comment: func(mux.Agent, *git.Repo, []DiffComment) (string, error) {
			return "Sent.", nil
		},
		Messages: func(mux.Agent) ([]Message, int, bool) {
			return msgResp, 0, true
		},
	})
	rm.owner, rm.ownerAt = "me@github", time.Now()
	rm.reposAt = time.Now()
	rm.repos = []string{"haplydev/hagos"}
	rm.repoAt = map[string]string{"haplydev/hagos": repoDir}
	rm.loopList.last = &look[loopsReply]{
		began: time.Now(),
		ended: time.Now().Add(time.Hour),
		val:   loopsReply{rows: benchmarkStateLoops(), templates: []string{"perf", "security", "docs"}},
	}

	h := rm.Handler()

	if out, err := exec.Command("git", "-C", repoDir, "init", "-q").CombinedOutput(); err != nil {
		b.Fatalf("git init: %s", out)
	}

	cases := []struct {
		name string
		path string
	}{
		{"state", "/" + key + "/api/state"},
		{"messages", "/" + key + "/api/agents/p1/messages"},
		{"screen", "/" + key + "/api/agents/p1/screen"},
		{"diff", "/" + key + "/api/agents/p1/diff"},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Host, req.RemoteAddr = "mac.tail1.ts.net:8400", "127.0.0.1:5000"
			req.Header.Set("Tailscale-User-Login", "me@github")
			req.Header.Set("Accept-Encoding", "br, gzip, deflate")

			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				b.Fatalf("GET %s: %d %s", tc.path, rec.Code, rec.Body.String())
			}
			wire := rec.Body.Len()

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
			}
			b.ReportMetric(float64(wire), "wire-B/op")
		})
	}
}

func gunzip(t *testing.T, data []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer zr.Close()
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("gunzip read: %v", err)
	}
	return out
}

func TestPhoneHandlerGzip(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	key, err := MakePathKey()
	if err != nil {
		t.Fatal(err)
	}
	macKey, err := MakeMacKey()
	if err != nil {
		t.Fatal(err)
	}

	repoDir := t.TempDir()
	if out, err := exec.Command("git", "-C", repoDir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %s", out)
	}

	msgResp := benchmarkMessagesPayload()
	diffResp := benchmarkDiffPayload()
	fm := benchMux{
		agents: []mux.Agent{{
			PaneID:      "p1",
			WorkspaceID: "w1",
			TabID:       "t1",
			Kind:        "claude",
			AgentStatus: "done",
			Cwd:         repoDir,
		}},
	}
	hooks := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":"` + strings.Repeat("x", 2048) + `"}`))
	})
	staticFS := fstest.MapFS{
		"index.html": {Data: []byte(`<html data-version="dev">` + strings.Repeat("a", 4096) + `</html>`)},
		"diff.js":    {Data: []byte(strings.Repeat("var x=1;\n", 500))},
		"call.html":  {Data: []byte(`<html>` + strings.Repeat("b", 2048) + `</html>`)},
	}

	rm := New(Deps{
		StaticFS: staticFS,
		Hooks:    hooks,
		Mux:      fm,
		Diff:     func(mux.Agent, *git.Repo) (*Diff, error) { return diffResp, nil },
		Comment:  func(mux.Agent, *git.Repo, []DiffComment) (string, error) { return "Sent.", nil },
		Messages: func(mux.Agent) ([]Message, int, bool) { return msgResp, 0, true },
	})
	rm.owner, rm.ownerAt = "me@github", time.Now()
	h := rm.Handler()

	phoneGet := func(path, encoding string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/"+key+path, nil)
		req.Host, req.RemoteAddr = "mac.tail1.ts.net:8400", "127.0.0.1:5000"
		req.Header.Set("Tailscale-User-Login", "me@github")
		if encoding != "" {
			req.Header.Set("Accept-Encoding", encoding)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// API endpoints are gzipped for phone clients and match raw JSON byte-for-byte.
	for _, path := range []string{"/api/agents/p1/messages", "/api/agents/p1/diff"} {
		plain := phoneGet(path, "")
		zipped := phoneGet(path, "br, gzip, deflate")
		if plain.Code != http.StatusOK || zipped.Code != http.StatusOK {
			t.Fatalf("%s: plain=%d zipped=%d", path, plain.Code, zipped.Code)
		}
		if plain.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s plain had Content-Encoding %q", path, plain.Header().Get("Content-Encoding"))
		}
		if zipped.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("%s zipped missing Content-Encoding: gzip", path)
		}
		if zipped.Header().Get("Vary") != "Accept-Encoding" {
			t.Errorf("%s Vary = %v", path, zipped.Header().Values("Vary"))
		}
		if zipped.Header().Get("Content-Length") != "" {
			t.Errorf("%s kept Content-Length %q", path, zipped.Header().Get("Content-Length"))
		}
		if zipped.Body.Len() >= plain.Body.Len()/2 {
			t.Errorf("%s did not shrink enough: %d -> %d", path, plain.Body.Len(), zipped.Body.Len())
		}
		if got := gunzip(t, zipped.Body.Bytes()); !bytes.Equal(got, plain.Body.Bytes()) {
			t.Errorf("%s decompressed body mismatch", path)
		}
	}

	// Pre-compressed static files are not double-compressed and keep their ETag and single Vary.
	for _, path := range []string{"/", "/diff.js"} {
		rec := phoneGet(path, "gzip")
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("%s: %d %v", path, rec.Code, rec.Header())
		}
		if tag := rec.Header().Get("ETag"); !strings.HasPrefix(tag, `"`) {
			t.Errorf("%s strong ETag altered: %q", path, tag)
		}
		if vary := rec.Header().Values("Vary"); len(vary) != 1 || vary[0] != "Accept-Encoding" {
			t.Errorf("%s Vary = %v", path, vary)
		}
		got := gunzip(t, rec.Body.Bytes())
		if !bytes.Contains(got, []byte("aaaa")) && !bytes.Contains(got, []byte("var x=1;")) {
			t.Errorf("%s double-compressed or corrupted: %q", path, got[:min(len(got), 40)])
		}
	}

	// Other text static assets (call.html) are compressed too.
	callRec := phoneGet("/call.html", "gzip")
	if callRec.Code != http.StatusOK || callRec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("/call.html: %d %v", callRec.Code, callRec.Header())
	}
	if !bytes.Equal(gunzip(t, callRec.Body.Bytes()), staticFS["call.html"].Data) {
		t.Errorf("/call.html body mismatch")
	}

	// Mac app loopback (macGuard) does not compress.
	macReq := httptest.NewRequest(http.MethodGet, "/api/agents/p1/messages", nil)
	macReq.Host, macReq.RemoteAddr = "127.0.0.1:8399", "127.0.0.1:5000"
	macReq.Header.Set("Authorization", "Bearer "+macKey)
	macReq.Header.Set("Accept-Encoding", "gzip")
	macRec := httptest.NewRecorder()
	h.ServeHTTP(macRec, macReq)
	if macRec.Code != http.StatusOK || macRec.Header().Get("Content-Encoding") != "" {
		t.Errorf("Mac loopback should not compress: %d %q", macRec.Code, macRec.Header().Get("Content-Encoding"))
	}

	// Node API (Mux) does not compress.
	muxReq := httptest.NewRequest(http.MethodGet, "/api/agents/p1/messages", nil)
	muxReq.Header.Set("Accept-Encoding", "gzip")
	muxRec := httptest.NewRecorder()
	rm.Mux().ServeHTTP(muxRec, muxReq)
	if muxRec.Code != http.StatusOK || muxRec.Header().Get("Content-Encoding") != "" {
		t.Errorf("Mux should not compress: %d %q", muxRec.Code, muxRec.Header().Get("Content-Encoding"))
	}

	// Hooks do not compress.
	hookReq := httptest.NewRequest(http.MethodPost, "/hooks/deploy", strings.NewReader("{}"))
	hookReq.Host, hookReq.RemoteAddr = "localhost:8399", "127.0.0.1:5000"
	hookReq.Header.Set("Content-Type", "application/json")
	hookReq.Header.Set("Accept-Encoding", "gzip")
	hookRec := httptest.NewRecorder()
	h.ServeHTTP(hookRec, hookReq)
	if hookRec.Code != http.StatusOK || hookRec.Header().Get("Content-Encoding") != "" {
		t.Errorf("Hooks should not compress: %d %q", hookRec.Code, hookRec.Header().Get("Content-Encoding"))
	}
}

func TestGzipHandlerEdgeCases(t *testing.T) {
	bigText := strings.Repeat("hello world from hagos phone api\n", 80)

	t.Run("threshold boundary", func(t *testing.T) {
		for _, n := range []int{gzipMinBytes - 1, gzipMinBytes} {
			payload := strings.Repeat("a", n)
			h := gzipHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(payload))
			}))
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			wantGzip := n >= gzipMinBytes
			gotGzip := rec.Header().Get("Content-Encoding") == "gzip"
			if gotGzip != wantGzip {
				t.Errorf("n=%d: gzip=%v, want %v", n, gotGzip, wantGzip)
			}
			body := rec.Body.Bytes()
			if gotGzip {
				body = gunzip(t, body)
			}
			if string(body) != payload {
				t.Errorf("n=%d: body length=%d, want %d", n, len(body), n)
			}
		}
	})

	t.Run("multi-chunk crossing threshold", func(t *testing.T) {
		chunks := []string{strings.Repeat("x", 400), strings.Repeat("y", 400), strings.Repeat("z", 400)}
		h := gzipHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			for _, c := range chunks {
				_, _ = w.Write([]byte(c))
			}
		}))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("expected gzip")
		}
		if got := string(gunzip(t, rec.Body.Bytes())); got != strings.Join(chunks, "") {
			t.Errorf("body mismatch: len=%d", len(got))
		}
	})

	t.Run("content types", func(t *testing.T) {
		for ct, want := range map[string]bool{
			"application/json":                true,
			"application/json; charset=utf-8": true,
			"text/plain; charset=utf-8":       true,
			"text/html":                       true,
			"image/svg+xml":                   true,
			"application/manifest+json":       true,
			"image/png":                       false,
			"video/mp4":                       false,
			"application/octet-stream":        false,
		} {
			h := gzipHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", ct)
				_, _ = w.Write([]byte(bigText))
			}))
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if got := rec.Header().Get("Content-Encoding") == "gzip"; got != want {
				t.Errorf("Content-Type %q: gzip=%v, want %v", ct, got, want)
			}
		}
	})

	t.Run("sniffed content type when unset", func(t *testing.T) {
		pngMagic := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, bytes.Repeat([]byte{0}, 2048)...)
		for name, data := range map[string]struct {
			body []byte
			want bool
		}{
			"plain text": {[]byte(bigText), true},
			"png bytes":  {pngMagic, false},
		} {
			h := gzipHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// Write in chunks below threshold first to exercise sample assembly.
				_, _ = w.Write(data.body[:256])
				_, _ = w.Write(data.body[256:])
			}))
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if got := rec.Header().Get("Content-Encoding") == "gzip"; got != data.want {
				t.Errorf("%s: gzip=%v, want %v (ct=%q)", name, got, data.want, rec.Header().Get("Content-Type"))
			}
		}
	})

	t.Run("small response preserves sniffed Content-Type", func(t *testing.T) {
		h := gzipHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("<html>hi</html>"))
		}))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Header().Get("Content-Encoding") != "" {
			t.Errorf("small response should not be gzipped")
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("Content-Type = %q, want text/html...", ct)
		}
		if rec.Body.String() != "<html>hi</html>" {
			t.Errorf("body = %q", rec.Body.String())
		}
	})

	t.Run("HEAD, range, gzip;q=0, 204, 304, existing encoding", func(t *testing.T) {
		checkSkip := func(name string, req *http.Request, handler http.HandlerFunc) *httptest.ResponseRecorder {
			t.Helper()
			rec := httptest.NewRecorder()
			gzipHandler(handler).ServeHTTP(rec, req)
			if rec.Header().Get("Content-Encoding") == "gzip" {
				t.Errorf("%s: should not gzip", name)
			}
			return rec
		}

		mkReq := func(method, enc, rng string) *http.Request {
			r := httptest.NewRequest(method, "/", nil)
			if enc != "" {
				r.Header.Set("Accept-Encoding", enc)
			}
			if rng != "" {
				r.Header.Set("Range", rng)
			}
			return r
		}
		writeBig := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(bigText))
		}

		checkSkip("HEAD", mkReq(http.MethodHead, "gzip", ""), func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
		})
		checkSkip("range", mkReq(http.MethodGet, "gzip", "bytes=0-100"), writeBig)
		checkSkip("gzip;q=0", mkReq(http.MethodGet, "gzip;q=0", ""), writeBig)
		checkSkip("204", mkReq(http.MethodGet, "gzip", ""), func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
		checkSkip("304", mkReq(http.MethodGet, "gzip", ""), func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotModified)
		})
		brRec := checkSkip("already br", mkReq(http.MethodGet, "gzip", ""), func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "br")
			_, _ = w.Write([]byte(bigText))
		})
		if brRec.Header().Get("Content-Encoding") != "br" {
			t.Errorf("already br: Content-Encoding = %q", brRec.Header().Get("Content-Encoding"))
		}
	})

	t.Run("multiple Accept-Encoding headers", func(t *testing.T) {
		h := gzipHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(bigText))
		}))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Add("Accept-Encoding", "br")
		req.Header.Add("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()

		h.ServeHTTP(rec, req)

		if rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("expected gzip when second Accept-Encoding header advertises gzip")
		}
		if string(gunzip(t, rec.Body.Bytes())) != bigText {
			t.Errorf("body mismatch")
		}
	})

	t.Run("strong ETag weakened and Vary deduplicated", func(t *testing.T) {
		h := gzipHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("ETag", `"v1"`)
			w.Header().Add("Vary", "Origin, Accept-Encoding")
			_, _ = w.Write([]byte(bigText))
		}))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if tag := rec.Header().Get("ETag"); tag != `W/"v1"` {
			t.Errorf("ETag = %q, want W/\"v1\"", tag)
		}
		if vary := rec.Header().Values("Vary"); len(vary) != 1 {
			t.Errorf("Vary duplicated: %v", vary)
		}
	})

	t.Run("panic propagates cleanly", func(t *testing.T) {
		h := gzipHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("short"))
			panic("boom")
		}))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()

		var caught any
		func() {
			defer func() { caught = recover() }()
			h.ServeHTTP(rec, req)
		}()
		if caught != "boom" {
			t.Errorf("panic = %v, want boom", caught)
		}
		if rec.Body.Len() != 0 {
			t.Errorf("panic flushed buffered bytes: %q", rec.Body.String())
		}
	})

	t.Run("concurrent requests", func(t *testing.T) {
		h := gzipHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(bigText))
		}))
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				for range 10 {
					req := httptest.NewRequest(http.MethodGet, "/", nil)
					req.Header.Set("Accept-Encoding", "gzip")
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)
					if rec.Header().Get("Content-Encoding") != "gzip" {
						t.Errorf("missing gzip")
						return
					}
					if string(gunzip(t, rec.Body.Bytes())) != bigText {
						t.Errorf("corrupted body")
						return
					}
				}
			})
		}
		wg.Wait()
	})
}
