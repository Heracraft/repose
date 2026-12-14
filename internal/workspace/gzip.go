package workspace

import (
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"sync"
)

const gzipMinBytes = 1024

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

// acceptsGzip reports whether the client advertises gzip support (excluding q=0).
func acceptsGzip(r *http.Request) bool {
	ae := r.Header.Get("Accept-Encoding")
	if ae == "" {
		return false
	}
	for _, part := range strings.Split(ae, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		enc := part
		params := ""
		if idx := strings.IndexByte(part, ';'); idx >= 0 {
			enc = strings.TrimSpace(part[:idx])
			params = strings.TrimSpace(part[idx+1:])
		}
		if !strings.EqualFold(enc, "gzip") {
			continue
		}
		if params != "" && isQualityZero(params) {
			return false
		}
		return true
	}
	return false
}

func isQualityZero(params string) bool {
	for _, p := range strings.Split(params, ";") {
		p = strings.TrimSpace(p)
		if len(p) >= 2 && (p[0] == 'q' || p[0] == 'Q') && p[1] == '=' {
			v := strings.TrimSpace(p[2:])
			if v == "0" || v == "0.0" || v == "0.00" || v == "0.000" {
				return true
			}
		}
	}
	return false
}

// shouldSkipGzipPath skips SSE, WebSocket upgrades, and binary/media downloads
// that either stream indefinitely, require http.Hijacker, or are already compressed.
func shouldSkipGzipPath(path string) bool {
	if strings.HasPrefix(path, "/ws/") {
		return true
	}
	if path == "/api/v1/events/stream" {
		return true
	}
	if strings.Contains(path, "/attachments/") || strings.HasSuffix(path, "/fs/raw") {
		return true
	}
	return false
}

type gzipResponseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	decided     bool
	useGzip     bool
	buf         []byte
	gz          *gzip.Writer
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.wroteHeader {
		return
	}
	g.status = code
	g.wroteHeader = true
	if code == http.StatusNoContent || code == http.StatusNotModified || code < 200 {
		g.decided = true
		g.useGzip = false
		g.ResponseWriter.WriteHeader(code)
	}
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHeader {
		g.status = http.StatusOK
		g.wroteHeader = true
	}
	if g.decided {
		if g.useGzip {
			return g.gz.Write(p)
		}
		return g.ResponseWriter.Write(p)
	}

	// Never double-compress or compress event streams.
	hdr := g.Header()
	if hdr.Get("Content-Encoding") != "" || strings.HasPrefix(strings.ToLower(hdr.Get("Content-Type")), "text/event-stream") {
		g.decided = true
		g.useGzip = false
		g.ResponseWriter.WriteHeader(g.status)
		if len(g.buf) > 0 {
			_, _ = g.ResponseWriter.Write(g.buf)
			g.buf = nil
		}
		return g.ResponseWriter.Write(p)
	}

	g.buf = append(g.buf, p...)
	if len(g.buf) >= gzipMinBytes {
		if err := g.startGzip(); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func (g *gzipResponseWriter) startGzip() error {
	g.decided = true
	g.useGzip = true
	hdr := g.Header()
	hdr.Del("Content-Length")
	hdr.Set("Content-Encoding", "gzip")
	addVaryHeader(hdr, "Accept-Encoding")
	g.ResponseWriter.WriteHeader(g.status)

	gz := gzipWriterPool.Get().(*gzip.Writer)
	gz.Reset(g.ResponseWriter)
	g.gz = gz
	if len(g.buf) > 0 {
		_, err := g.gz.Write(g.buf)
		g.buf = nil
		return err
	}
	return nil
}

func (g *gzipResponseWriter) finish() {
	if g.gz != nil {
		_ = g.gz.Close()
		g.gz.Reset(io.Discard)
		gzipWriterPool.Put(g.gz)
		g.gz = nil
		return
	}
	if !g.decided && (g.wroteHeader || len(g.buf) > 0) {
		g.decided = true
		if g.status == 0 {
			g.status = http.StatusOK
		}
		g.ResponseWriter.WriteHeader(g.status)
		if len(g.buf) > 0 {
			_, _ = g.ResponseWriter.Write(g.buf)
			g.buf = nil
		}
	}
}

func (g *gzipResponseWriter) Flush() {
	if g.gz != nil {
		_ = g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func addVaryHeader(h http.Header, val string) {
	for _, existing := range h.Values("Vary") {
		for _, part := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(part), val) {
				return
			}
		}
	}
	h.Add("Vary", val)
}

func (s *Server) gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead ||
			strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
			shouldSkipGzipPath(r.URL.Path) ||
			!acceptsGzip(r) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{ResponseWriter: w}
		defer gw.finish()
		next.ServeHTTP(gw, r)
	})
}
