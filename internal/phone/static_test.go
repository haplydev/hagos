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
	page, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(page, fmt.Appendf(nil, "Sources %x", hash.Sum(nil))) {
		t.Fatal("phone/index.html is stale. From the repo root run: cd phone && pnpm install --frozen-lockfile && pnpm build")
	}
}

func TestPhonePageRevalidation(t *testing.T) {
	handler := func(page string) http.Handler {
		files := fstest.MapFS{"index.html": {Data: []byte(page)}, "sw.js": {Data: []byte("worker")}}
		return macGuard(New(Deps{StaticFS: files}).Mux())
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
	h := handler("first")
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
		updated := get(handler("second"), "/", encoding, tag)
		if updated.Code != http.StatusOK || updated.Header().Get("ETag") == tag || updated.Body.Len() == 0 {
			t.Errorf("updated %s: %d %v", encoding, updated.Code, updated.Header())
		}
		previous = tag
	}
	worker := get(h, "/sw.js", "gzip", previous)
	if worker.Code != http.StatusOK || worker.Header().Get("Cache-Control") != "no-store" || worker.Header().Get("ETag") != "" {
		t.Errorf("worker: %d %v", worker.Code, worker.Header())
	}
}

func TestPhonePageCompression(t *testing.T) {
	files := os.DirFS("../../phone")
	page, err := os.ReadFile("../../phone/index.html")
	if err != nil {
		t.Fatal(err)
	}
	mux := New(Deps{StaticFS: files}).Mux()
	for _, encoding := range []string{"br, gzip, deflate", "gzip;q=0", ""} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Accept-Encoding", encoding)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK || w.Header().Get("Vary") != "Accept-Encoding" {
			t.Fatalf("GET /: %d %v", w.Code, w.Header())
		}
		got := w.Body.Bytes()
		zipped := w.Header().Get("Content-Encoding") == "gzip"
		if zipped != (encoding == "br, gzip, deflate") {
			t.Fatalf("encoding %q: gzip = %v", encoding, zipped)
		}
		if zipped {
			t.Logf("phone page %d bytes compressed, %d raw", len(got), len(page))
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
		if !bytes.Equal(got, page) {
			t.Fatal("wrong phone page")
		}
	}
}
