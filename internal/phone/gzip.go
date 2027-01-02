package phone

import (
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// gzipMinBytes is the smallest body gzipHandler compresses. Below this,
// header and framing overhead outweigh the savings.
const gzipMinBytes = 1024

var gzipPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

// acceptsGzip reports whether the client advertises gzip as a bare token
// and is not making a range request. Qualified tokens (in particular
// gzip;q=0) fall back to identity.
func acceptsGzip(r *http.Request) bool {
	if r.Header.Get("Range") != "" {
		return false
	}
	for token := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		if strings.EqualFold(strings.TrimSpace(token), "gzip") {
			return true
		}
	}
	return false
}

// gzipHandler compresses compressible responses of at least gzipMinBytes
// with gzip when the client accepts it. Responses that already set
// Content-Encoding (such as static.go's pre-compressed files), range
// responses, HEAD requests, and non-text/binary types pass through
// untouched.
func gzipHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead || !acceptsGzip(r) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{w: w}
		finished := false
		defer func() {
			if finished {
				gw.close()
			}
		}()
		next.ServeHTTP(gw, r)
		finished = true
	})
}

type gzipResponseWriter struct {
	w           http.ResponseWriter
	status      int
	wroteHeader bool
	decided     bool
	pass        bool
	gz          *gzip.Writer
	buf         []byte
}

func (gw *gzipResponseWriter) Header() http.Header         { return gw.w.Header() }
func (gw *gzipResponseWriter) Unwrap() http.ResponseWriter { return gw.w }

func (gw *gzipResponseWriter) WriteHeader(code int) {
	if code >= 100 && code <= 199 && code != http.StatusSwitchingProtocols {
		gw.w.WriteHeader(code)
		return
	}
	if gw.wroteHeader {
		return
	}
	gw.status = code
	gw.wroteHeader = true

	h := gw.w.Header()
	if !statusHasBody(code) || h.Get("Content-Encoding") != "" || h.Get("Content-Range") != "" {
		gw.startPass()
		return
	}
	if ct := h.Get("Content-Type"); ct != "" && !isCompressible(ct) {
		gw.startPass()
		return
	}
	if cl := h.Get("Content-Length"); cl != "" {
		if n, err := strconv.ParseInt(cl, 10, 64); err == nil && n >= 0 && n < gzipMinBytes {
			gw.startPass()
			return
		}
	}
}

func (gw *gzipResponseWriter) Write(p []byte) (int, error) {
	if !gw.wroteHeader {
		gw.WriteHeader(http.StatusOK)
	}
	if gw.decided {
		if gw.pass {
			return gw.w.Write(p)
		}
		return gw.gz.Write(p)
	}

	if len(gw.buf)+len(p) < gzipMinBytes {
		gw.buf = append(gw.buf, p...)
		return len(p), nil
	}

	h := gw.w.Header()
	ct := h.Get("Content-Type")
	if ct == "" {
		sample := p
		if len(gw.buf) > 0 {
			if len(gw.buf) < 512 {
				need := min(len(p), 512-len(gw.buf))
				sample = make([]byte, len(gw.buf)+need)
				copy(sample, gw.buf)
				copy(sample[len(gw.buf):], p[:need])
			} else {
				sample = gw.buf
			}
		}
		ct = http.DetectContentType(sample)
		h.Set("Content-Type", ct)
	}

	if !isCompressible(ct) {
		gw.startPass()
		if len(gw.buf) > 0 {
			if _, err := gw.w.Write(gw.buf); err != nil {
				gw.buf = nil
				return 0, err
			}
			gw.buf = nil
		}
		return gw.w.Write(p)
	}

	gw.startGzip()
	if len(gw.buf) > 0 {
		if _, err := gw.gz.Write(gw.buf); err != nil {
			gw.buf = nil
			return 0, err
		}
		gw.buf = nil
	}
	return gw.gz.Write(p)
}

func (gw *gzipResponseWriter) startPass() {
	gw.decided = true
	gw.pass = true
	gw.w.WriteHeader(gw.status)
}

func (gw *gzipResponseWriter) startGzip() {
	gw.decided = true
	h := gw.w.Header()
	h.Del("Content-Length")
	weakenETag(h)
	h.Set("Content-Encoding", "gzip")
	addVary(h, "Accept-Encoding")
	gw.w.WriteHeader(gw.status)
	gz := gzipPool.Get().(*gzip.Writer)
	gz.Reset(gw.w)
	gw.gz = gz
}

func (gw *gzipResponseWriter) close() {
	if gw.gz != nil {
		if err := gw.gz.Close(); err == nil {
			gw.gz.Reset(io.Discard)
			gzipPool.Put(gw.gz)
		}
		gw.gz = nil
		return
	}
	if !gw.decided && gw.wroteHeader {
		if len(gw.buf) > 0 && gw.w.Header().Get("Content-Type") == "" {
			gw.w.Header().Set("Content-Type", http.DetectContentType(gw.buf))
		}
		gw.startPass()
		if len(gw.buf) > 0 {
			_, _ = gw.w.Write(gw.buf)
			gw.buf = nil
		}
	}
}

func statusHasBody(code int) bool {
	return code >= 200 && code != http.StatusNoContent && code != http.StatusNotModified
}

func isCompressible(contentType string) bool {
	mediaType, _, _ := strings.Cut(contentType, ";")
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	switch mediaType {
	case "application/json", "application/javascript", "application/xml", "application/x-ndjson":
		return true
	}
	return strings.HasSuffix(mediaType, "+json") || strings.HasSuffix(mediaType, "+xml")
}

func addVary(h http.Header, token string) {
	for _, v := range h.Values("Vary") {
		for part := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return
			}
		}
	}
	h.Add("Vary", token)
}

func weakenETag(h http.Header) {
	if tag := h.Get("ETag"); strings.HasPrefix(tag, `"`) {
		h.Set("ETag", "W/"+tag)
	}
}
