package phone

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"html"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// The page is immutable for the life of the binary. Hash the actual bytes
// of each representation once so reloads only need to revalidate the page.
func staticFiles(files fs.FS, version string) http.Handler {
	other := http.FileServerFS(files)
	type page struct {
		data []byte
		etag string
	}
	makePage := func(data []byte) page {
		return page{data, fmt.Sprintf(`"%x"`, sha256.Sum256(data))}
	}
	plain := sync.OnceValue(func() page {
		data, err := fs.ReadFile(files, "index.html")
		if err != nil {
			return page{}
		}
		// Keep the version with the page, even if the hub is upgraded
		// while it is open. Stamp it before hashing and compressing.
		if version != "" {
			data = bytes.Replace(data, []byte(`data-version="dev"`), []byte(`data-version="`+html.EscapeString(version)+`"`), 1)
		}
		return makePage(data)
	})
	compressed := sync.OnceValue(func() page {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		_, _ = w.Write(plain().data)
		_ = w.Close()
		return makePage(buf.Bytes())
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" || plain().data == nil {
			other.ServeHTTP(w, r)
			return
		}
		p := plain()
		w.Header().Add("Vary", "Accept-Encoding")
		// Browsers advertise gzip as a bare token. Fall back to identity
		// for qualified tokens (in particular gzip;q=0) and range reads.
		if r.Header.Get("Range") == "" && slices.ContainsFunc(strings.Split(r.Header.Get("Accept-Encoding"), ","), func(token string) bool {
			return strings.EqualFold(strings.TrimSpace(token), "gzip")
		}) {
			p = compressed()
			w.Header().Set("Content-Encoding", "gzip")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "private, no-cache")
		w.Header().Set("ETag", p.etag)
		http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(p.data))
	})
}
