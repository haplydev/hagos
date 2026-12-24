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

// bigFiles are the files worth compressing, by URL path: the page, and the
// library it loads to draw a diff.
var bigFiles = map[string]struct{ name, kind string }{
	"/":        {"index.html", "text/html; charset=utf-8"},
	"/diff.js": {"diff.js", "text/javascript; charset=utf-8"},
}

// asset is one representation of a file.
type asset struct {
	data []byte
	etag string
}

func newAsset(data []byte) asset {
	return asset{data, fmt.Sprintf(`"%x"`, sha256.Sum256(data))}
}

// staticFiles serves the app's files. They are immutable for the life of the
// binary. Hash the actual bytes of each representation of a big one once, so
// reloads only need to revalidate it.
func staticFiles(files fs.FS, version string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServerFS(files))
	for path, f := range bigFiles {
		if path == "/" {
			path = "/{$}"
		}
		mux.Handle(path, bigFile(files, f.name, f.kind, version))
	}
	return mux
}

func bigFile(files fs.FS, name, kind, version string) http.HandlerFunc {
	plain := sync.OnceValue(func() asset {
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return asset{}
		}
		// Keep the version with the page, even if the hub is upgraded
		// while it is open. Stamp it before hashing and compressing.
		if version != "" && name == "index.html" {
			data = bytes.Replace(data, []byte(`data-version="dev"`), []byte(`data-version="`+html.EscapeString(version)+`"`), 1)
		}
		return newAsset(data)
	})
	compressed := sync.OnceValue(func() asset {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		_, _ = w.Write(plain().data)
		_ = w.Close()
		return newAsset(buf.Bytes())
	})
	return func(w http.ResponseWriter, r *http.Request) {
		p := plain()
		if p.data == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Add("Vary", "Accept-Encoding")
		// Browsers advertise gzip as a bare token. Fall back to identity
		// for qualified tokens (in particular gzip;q=0) and range reads.
		if r.Header.Get("Range") == "" && slices.ContainsFunc(strings.Split(r.Header.Get("Accept-Encoding"), ","), func(token string) bool {
			return strings.EqualFold(strings.TrimSpace(token), "gzip")
		}) {
			p = compressed()
			w.Header().Set("Content-Encoding", "gzip")
		}
		w.Header().Set("Content-Type", kind)
		w.Header().Set("Cache-Control", "private, no-cache")
		w.Header().Set("ETag", p.etag)
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(p.data))
	}
}
