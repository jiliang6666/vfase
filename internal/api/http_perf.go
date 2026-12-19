package api

import (
	"compress/gzip"
	"crypto/sha1"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"vfast/internal/index"
)

const gzipMinBytes = 512

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

// withGzipCompression 对可压缩文本/JSON 响应启用池化 gzip 压缩（BestSpeed）。
// SSE、媒体流、Range 请求与图片路由直接透传，不包装 ResponseWriter。
func withGzipCompression(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !shouldTryGzip(r) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{ResponseWriter: w, status: http.StatusOK}
		defer gw.finish()
		next.ServeHTTP(gw, r)
	})
}

func shouldTryGzip(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		return false
	}
	if r.Header.Get("Range") != "" || r.Header.Get("Upgrade") != "" {
		return false
	}
	if !acceptsGzip(r.Header.Get("Accept-Encoding")) {
		return false
	}
	path := r.URL.Path
	if path == "/api/v1/events" ||
		strings.Contains(path, "/stream") ||
		strings.Contains(path, "/hls/") ||
		strings.Contains(path, "/images/") ||
		strings.Contains(path, "/Images/") ||
		strings.HasPrefix(path, "/Videos/") ||
		path == "/api/v1/fs/file" ||
		strings.HasPrefix(path, "/api/v1/backups/") {
		return false
	}
	return true
}

func acceptsGzip(header string) bool {
	if header == "" {
		return false
	}
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		encoding := part
		q := 1.0
		if semi := strings.IndexByte(part, ';'); semi >= 0 {
			encoding = strings.TrimSpace(part[:semi])
			params := part[semi+1:]
			for _, param := range strings.Split(params, ";") {
				param = strings.TrimSpace(param)
				if strings.HasPrefix(strings.ToLower(param), "q=") {
					if parsed, err := strconv.ParseFloat(strings.TrimSpace(param[2:]), 64); err == nil {
						q = parsed
					}
				}
			}
		}
		if strings.EqualFold(encoding, "gzip") && q > 0 {
			return true
		}
	}
	return false
}

func isCompressibleContentType(ct string) bool {
	if ct == "" {
		return false
	}
	if semi := strings.IndexByte(ct, ';'); semi >= 0 {
		ct = ct[:semi]
	}
	ct = strings.ToLower(strings.TrimSpace(ct))
	switch ct {
	case "application/json", "text/html", "text/vtt", "text/css",
		"application/javascript", "text/javascript", "text/plain", "application/xml":
		return true
	default:
		return strings.HasSuffix(ct, "+json") || strings.HasSuffix(ct, "+xml")
	}
}

type gzipResponseWriter struct {
	http.ResponseWriter
	status    int
	wroteHead bool
	decided   bool
	compress  bool
	buf       []byte
	gz        *gzip.Writer
}

func (w *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *gzipResponseWriter) WriteHeader(code int) {
	if w.wroteHead {
		return
	}
	w.status = code
	w.wroteHead = true
	if code < 200 || code == http.StatusNoContent || code == http.StatusNotModified {
		w.decided = true
		w.compress = false
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *gzipResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHead {
		w.wroteHead = true
		w.status = http.StatusOK
	}
	if w.decided {
		if w.compress {
			return w.gz.Write(p)
		}
		return w.ResponseWriter.Write(p)
	}
	// If headers already indicate non-compressible or pre-encoded content, pass through immediately.
	if w.Header().Get("Content-Encoding") != "" || !isCompressibleContentType(w.Header().Get("Content-Type")) {
		w.decided = true
		w.compress = false
		w.ResponseWriter.WriteHeader(w.status)
		if len(w.buf) > 0 {
			if _, err := w.ResponseWriter.Write(w.buf); err != nil {
				return 0, err
			}
			w.buf = nil
		}
		return w.ResponseWriter.Write(p)
	}
	if len(w.buf)+len(p) < gzipMinBytes {
		w.buf = append(w.buf, p...)
		return len(p), nil
	}
	w.startGzip()
	if len(w.buf) > 0 {
		if _, err := w.gz.Write(w.buf); err != nil {
			return 0, err
		}
		w.buf = nil
	}
	return w.gz.Write(p)
}

func (w *gzipResponseWriter) startGzip() {
	w.decided = true
	w.compress = true
	h := w.Header()
	h.Del("Content-Length")
	h.Set("Content-Encoding", "gzip")
	addVaryHeader(h, "Accept-Encoding")
	w.ResponseWriter.WriteHeader(w.status)
	gz := gzipWriterPool.Get().(*gzip.Writer)
	gz.Reset(w.ResponseWriter)
	w.gz = gz
}

func (w *gzipResponseWriter) Flush() {
	if !w.decided && len(w.buf) > 0 {
		w.decided = true
		w.compress = false
		w.ResponseWriter.WriteHeader(w.status)
		_, _ = w.ResponseWriter.Write(w.buf)
		w.buf = nil
	}
	if w.gz != nil {
		_ = w.gz.Flush()
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *gzipResponseWriter) finish() {
	if w.gz != nil {
		_ = w.gz.Close()
		w.gz.Reset(io.Discard)
		gzipWriterPool.Put(w.gz)
		w.gz = nil
		return
	}
	if !w.decided {
		if len(w.buf) > 0 {
			if isCompressibleContentType(w.Header().Get("Content-Type")) {
				addVaryHeader(w.Header(), "Accept-Encoding")
			}
			w.ResponseWriter.WriteHeader(w.status)
			_, _ = w.ResponseWriter.Write(w.buf)
			w.buf = nil
		} else if w.wroteHead {
			w.ResponseWriter.WriteHeader(w.status)
		}
	}
}

func addVaryHeader(h http.Header, value string) {
	for _, existing := range h.Values("Vary") {
		for _, part := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(part), value) {
				return
			}
		}
	}
	h.Add("Vary", value)
}

// checkReadETag computes a state-versioned ETag for deterministic read endpoints,
// writes ETag/Cache-Control headers, and handles 304 Not Modified short-circuiting.
func (s *Server) checkReadETag(w http.ResponseWriter, r *http.Request, ix *index.Index, includeUserData bool, extra ...string) bool {
	if ix == nil || r == nil {
		return false
	}
	var buf [256]byte
	b := buf[:0]
	b = append(b, "vfast-v1|"...)
	b = strconv.AppendUint(b, ix.Version(), 10)
	b = append(b, '|')
	b = strconv.AppendUint(b, s.librarySettingsRev.Load(), 10)
	b = append(b, '|')
	if includeUserData && s.users != nil {
		b = strconv.AppendUint(b, s.users.DataRevision(), 10)
	} else {
		b = append(b, '0')
	}
	level, _ := s.credentialLevel(r)
	b = append(b, '|')
	b = strconv.AppendInt(b, int64(level), 10)
	b = append(b, '|')
	b = append(b, r.URL.Path...)
	b = append(b, '|')
	// Strip api_key from query so Bearer and ?api_key= clients share identical ETag semantics.
	if rawQuery := r.URL.RawQuery; rawQuery != "" {
		if strings.Contains(rawQuery, "api_key=") {
			q := r.URL.Query()
			q.Del("api_key")
			b = append(b, q.Encode()...)
		} else {
			b = append(b, rawQuery...)
		}
	}
	for _, part := range extra {
		b = append(b, '|')
		b = append(b, part...)
	}
	sum := sha1.Sum(b)
	tag := "vfast-" + hex.EncodeToString(sum[:12])
	w.Header().Set("ETag", `"`+tag+`"`)
	w.Header().Set("Cache-Control", "private, no-cache")
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && imageETagMatches(r, tag) {
		w.WriteHeader(http.StatusNotModified)
		return true
	}
	return false
}
