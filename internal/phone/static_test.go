package phone

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestPhoneBuildCurrent(t *testing.T) {
	// Catch stale builds in Go-only checkouts. CI also rebuilds the
	// page and checks the actual bytes against the committed file.
	dir := "../../phone"
	inputs, err := os.ReadFile(filepath.Join(dir, "build-inputs.txt"))
	if err != nil {
		t.Fatal(err)
	}
	files := strings.Fields(string(inputs))
	src, err := os.ReadDir(filepath.Join(dir, "src"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range src {
		if f.Name()[0] != '.' {
			files = append(files, "src/"+f.Name())
		}
	}
	hash := sha256.New()
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(hash, "%s\x00%s\x00", file, data)
	}
	want := fmt.Appendf(nil, "Sources %x", hash.Sum(nil))
	for _, name := range []string{"index.html", "diff.js"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(data[:min(len(data), 400)], want) {
			t.Errorf("phone/%s is stale. From the repo root run: cd phone && pnpm install --frozen-lockfile && pnpm build", name)
		}
	}
}

func TestPhonePageRevalidation(t *testing.T) {
	handler := func(page, version string) http.Handler {
		files := fstest.MapFS{"index.html": {Data: []byte(page)}, "sw.js": {Data: []byte("worker")}}
		return macGuard(New(Deps{StaticFS: files, Version: version}).Mux())
	}
	get := func(h http.Handler, path, encoding, tag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "http://localhost"+path, nil)
		r.RemoteAddr = "127.0.0.1:5000"
		r.Header.Set("Accept-Encoding", encoding)
		r.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	const page = `<html lang="en" data-version="dev">`
	h := handler(page, "v1.0.0")
	var previous string
	for _, encoding := range []string{"gzip", "identity"} {
		first := get(h, "/", encoding, previous)
		tag := first.Header().Get("ETag")
		if first.Code != http.StatusOK || tag == "" || tag == previous || first.Header().Get("Cache-Control") != "private, no-cache" {
			t.Fatalf("initial %s: %d %v", encoding, first.Code, first.Header())
		}
		again := get(h, "/", encoding, tag)
		if again.Code != http.StatusNotModified || again.Body.Len() != 0 || again.Header().Get("ETag") != tag {
			t.Errorf("reload %s: %d %v", encoding, again.Code, again.Header())
		}
		updated := get(handler("second", "v1.0.0"), "/", encoding, tag)
		if updated.Code != http.StatusOK || updated.Header().Get("ETag") == tag || updated.Body.Len() == 0 {
			t.Errorf("updated %s: %d %v", encoding, updated.Code, updated.Header())
		}
		release := get(handler(page, "v1.0.1"), "/", encoding, tag)
		if release.Code != http.StatusOK || release.Header().Get("ETag") == tag {
			t.Errorf("new version of unchanged page %s: %d %v", encoding, release.Code, release.Header())
		}
		previous = tag
	}
	worker := get(h, "/sw.js", "gzip", previous)
	if worker.Code != http.StatusOK || worker.Header().Get("Cache-Control") != "no-store" || worker.Header().Get("ETag") != "" {
		t.Errorf("worker: %d %v", worker.Code, worker.Header())
	}
}

func TestPhoneVersionIsText(t *testing.T) {
	for version, want := range map[string]string{
		"":                     "dev",
		`v1"><b>work</b>&more`: `v1&#34;&gt;&lt;b&gt;work&lt;/b&gt;&amp;more`,
	} {
		web := New(Deps{StaticFS: os.DirFS("../../phone"), Version: version}).Mux()
		w := httptest.NewRecorder()
		web.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		if !strings.Contains(w.Body.String(), `data-version="`+want+`"`) {
			t.Errorf("wrong version attribute for %q", version)
		}
	}
}

func TestPhoneCompression(t *testing.T) {
	for path, f := range bigFiles {
		data, err := os.ReadFile(filepath.Join("../../phone", f.name))
		if err != nil {
			t.Fatal(err)
		}
		mux := New(Deps{StaticFS: os.DirFS("../../phone")}).Mux()
		for _, encoding := range []string{"br, gzip, deflate", "gzip;q=0", ""} {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			r.Header.Set("Accept-Encoding", encoding)
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			h := w.Header()
			if w.Code != http.StatusOK || h.Get("Vary") != "Accept-Encoding" || h.Get("Content-Type") != f.kind {
				t.Fatalf("GET %s: %d %v", path, w.Code, h)
			}
			got := w.Body.Bytes()
			zipped := h.Get("Content-Encoding") == "gzip"
			if zipped != (encoding == "br, gzip, deflate") {
				t.Fatalf("GET %s, encoding %q: gzip = %v", path, encoding, zipped)
			}
			if zipped {
				t.Logf("%s: %d bytes compressed, %d raw", f.name, len(got), len(data))
				z, err := gzip.NewReader(bytes.NewReader(got))
				if err != nil {
					t.Fatal(err)
				}
				got, err = io.ReadAll(z)
				z.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			if !bytes.Equal(got, data) {
				t.Fatalf("GET %s: wrong bytes", path)
			}
		}
	}
}
