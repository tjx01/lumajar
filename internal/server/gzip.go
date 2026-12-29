package server

import (
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

const gzipMinSize = 1024

var gzipWriterPool = sync.Pool{
	New: func() any {
		gz, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		return gz
	},
}

func acceptsGzip(r *http.Request) bool {
	for _, val := range r.Header.Values("Accept-Encoding") {
		for _, part := range strings.Split(val, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			enc, params, hasParams := strings.Cut(part, ";")
			if !strings.EqualFold(strings.TrimSpace(enc), "gzip") {
				continue
			}
			if !hasParams {
				return true
			}
			qVal := 1.0
			for _, param := range strings.Split(params, ";") {
				k, v, ok := strings.Cut(param, "=")
				if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
					if parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
						qVal = parsed
					}
				}
			}
			if qVal > 0 {
				return true
			}
		}
	}
	return false
}

func addVaryAcceptEncoding(h http.Header) {
	for _, v := range h.Values("Vary") {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "Accept-Encoding") {
				return
			}
		}
	}
	h.Add("Vary", "Accept-Encoding")
}

func shouldSkipGzipRequest(r *http.Request) bool {
	if r.Method == http.MethodHead || !acceptsGzip(r) {
		return true
	}
	if r.Header.Get("Range") != "" || r.Header.Get("Upgrade") != "" {
		return true
	}
	p := r.URL.Path
	if p == "/api/download/archive" || strings.HasPrefix(p, "/api/socket.io") {
		return true
	}
	if strings.HasPrefix(p, "/api/assets/") && (strings.HasSuffix(p, "/thumbnail") || strings.HasSuffix(p, "/original") || strings.HasSuffix(p, "/video/playback")) {
		return true
	}
	if strings.HasPrefix(p, "/api/users/") && strings.HasSuffix(p, "/profile-image") {
		return true
	}
	return false
}

type gzipResponseWriter struct {
	w          http.ResponseWriter
	buf        []byte
	gz         *gzip.Writer
	statusCode int
	wroteHdr   bool
	decided    bool
	compress   bool
}

func (gw *gzipResponseWriter) Header() http.Header {
	return gw.w.Header()
}

func (gw *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return gw.w
}

func (gw *gzipResponseWriter) shouldBypassResponse() bool {
	if gw.w.Header().Get("Content-Encoding") != "" {
		return true
	}
	if gw.wroteHdr && (gw.statusCode == http.StatusNoContent || gw.statusCode == http.StatusNotModified || (gw.statusCode >= 100 && gw.statusCode < 200)) {
		return true
	}
	ct := strings.ToLower(gw.w.Header().Get("Content-Type"))
	if strings.HasPrefix(ct, "image/") && !strings.HasPrefix(ct, "image/svg+xml") {
		return true
	}
	return strings.HasPrefix(ct, "video/") ||
		strings.HasPrefix(ct, "audio/") ||
		strings.HasPrefix(ct, "application/zip") ||
		strings.HasPrefix(ct, "application/gzip")
}

func (gw *gzipResponseWriter) decide(compress bool) error {
	if gw.decided {
		return nil
	}
	gw.decided = true
	gw.compress = compress
	h := gw.w.Header()
	if compress {
		if h.Get("Content-Type") == "" && len(gw.buf) > 0 {
			h.Set("Content-Type", http.DetectContentType(gw.buf))
		}
		h.Del("Content-Length")
		h.Set("Content-Encoding", "gzip")
		addVaryAcceptEncoding(h)
		gz := gzipWriterPool.Get().(*gzip.Writer)
		gz.Reset(gw.w)
		gw.gz = gz
	} else if !gw.shouldBypassResponse() {
		addVaryAcceptEncoding(h)
	}
	if gw.wroteHdr {
		gw.w.WriteHeader(gw.statusCode)
	}
	if len(gw.buf) > 0 {
		buf := gw.buf
		gw.buf = nil
		if compress {
			_, err := gw.gz.Write(buf)
			return err
		}
		_, err := gw.w.Write(buf)
		return err
	}
	return nil
}

func (gw *gzipResponseWriter) WriteHeader(code int) {
	if gw.decided {
		return
	}
	gw.statusCode = code
	gw.wroteHdr = true
	if gw.shouldBypassResponse() {
		_ = gw.decide(false)
	}
}

func (gw *gzipResponseWriter) Write(p []byte) (int, error) {
	if !gw.wroteHdr {
		gw.statusCode = http.StatusOK
		gw.wroteHdr = true
	}
	if gw.decided {
		if gw.compress {
			return gw.gz.Write(p)
		}
		return gw.w.Write(p)
	}
	if gw.shouldBypassResponse() {
		if err := gw.decide(false); err != nil {
			return 0, err
		}
		return gw.w.Write(p)
	}
	if len(gw.buf)+len(p) < gzipMinSize {
		gw.buf = append(gw.buf, p...)
		return len(p), nil
	}
	if err := gw.decide(true); err != nil {
		return 0, err
	}
	_, err := gw.gz.Write(p)
	return len(p), err
}

func (gw *gzipResponseWriter) Flush() {
	if !gw.decided {
		if !gw.wroteHdr && len(gw.buf) == 0 {
			if f, ok := gw.w.(http.Flusher); ok {
				f.Flush()
			}
			return
		}
		_ = gw.decide(!gw.shouldBypassResponse())
	}
	if gw.compress && gw.gz != nil {
		_ = gw.gz.Flush()
	}
	if f, ok := gw.w.(http.Flusher); ok {
		f.Flush()
	}
}

func (gw *gzipResponseWriter) close() {
	if !gw.decided {
		_ = gw.decide(false)
	}
	if gw.gz != nil {
		_ = gw.gz.Close()
		gw.gz.Reset(io.Discard)
		gzipWriterPool.Put(gw.gz)
		gw.gz = nil
	}
}

func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if shouldSkipGzipRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{w: w}
		defer gw.close()
		next.ServeHTTP(gw, r)
	})
}
