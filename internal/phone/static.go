package phone

import (
	"bytes"
	"compress/gzip"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// The embedded page includes React, the component library and the app. A
// reload over the tailnet should cost about the same as the old small page.
// Compress the immutable page once. Keep API responses out of compression.
func staticFiles(files fs.FS) http.Handler {
	plain := http.FileServerFS(files)
	compressed := sync.OnceValue(func() []byte {
		page, err := fs.ReadFile(files, "index.html")
		if err != nil {
			return nil
		}
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		_, _ = w.Write(page)
		_ = w.Close()
		return buf.Bytes()
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Add("Vary", "Accept-Encoding")
			// Browsers advertise gzip as a bare token. Fall back to identity
			// for qualified tokens (in particular gzip;q=0) and range reads.
			if r.Header.Get("Range") == "" && slices.ContainsFunc(strings.Split(r.Header.Get("Accept-Encoding"), ","), func(token string) bool {
				return strings.EqualFold(strings.TrimSpace(token), "gzip")
			}) {
				if page := compressed(); page != nil {
					w.Header().Set("Content-Type", "text/html; charset=utf-8")
					w.Header().Set("Content-Encoding", "gzip")
					http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(page))
					return
				}
			}
		}
		plain.ServeHTTP(w, r)
	})
}
