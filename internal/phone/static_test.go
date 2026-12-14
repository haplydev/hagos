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
	"testing"
)

func TestPhoneBuildCurrent(t *testing.T) {
	// Even CI and Go-only checkouts can catch an edit to src/ that
	// would otherwise test (and ship) the previous build.
	dir := "../../phone"
	files := []string{"build.mjs", "package.json", "pnpm-lock.yaml", "pnpm-workspace.yaml", "tsconfig.json"}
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
