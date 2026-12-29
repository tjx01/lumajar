package server

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/tjx01/lumajar/internal/web"
)

type staticEntry struct {
	data        []byte
	gzipData    []byte
	etag        string
	gzipETag    string
	contentType string
}

var spaAllowedPaths = map[string]struct{}{
	"/":             {},
	"/auth/login":   {},
	"/auth/setup":   {},
	"/photos":       {},
	"/favorites":    {},
	"/albums":       {},
	"/tags":         {},
	"/places":       {},
	"/map":          {},
	"/folders":      {},
	"/shared-links": {},
	"/archive":      {},
	"/locked":       {},
	"/search":       {},
	"/trash":        {},
	"/admin":        {},
}

func isValidSingleSegment(seg string) bool {
	return seg != "" && !strings.Contains(seg, "/") && !strings.Contains(seg, `\`) && !strings.HasPrefix(seg, ".")
}

func matchPublicShareRoute(reqPath string) (key, slug string, ok bool) {
	if strings.HasPrefix(reqPath, "/share/") {
		seg := strings.TrimPrefix(reqPath, "/share/")
		if isValidSingleSegment(seg) {
			return seg, "", true
		}
		return "", "", false
	}
	if strings.HasPrefix(reqPath, "/s/") {
		seg := strings.TrimPrefix(reqPath, "/s/")
		if isValidSingleSegment(seg) {
			return "", seg, true
		}
		return "", "", false
	}
	return "", "", false
}

func isAllowedSPAPath(reqPath string) bool {
	if _, ok := spaAllowedPaths[reqPath]; ok {
		return true
	}
	if strings.HasPrefix(reqPath, "/albums/") {
		id := strings.TrimPrefix(reqPath, "/albums/")
		// Allow only a single non-empty segment for /albums/:id.
		if isValidSingleSegment(id) {
			return true
		}
	}
	if strings.HasPrefix(reqPath, "/tags/") {
		id := strings.TrimPrefix(reqPath, "/tags/")
		// Allow only a single non-empty segment for /tags/:id.
		if isValidSingleSegment(id) {
			return true
		}
	}
	return false
}

func loadStaticAssets(version string) map[string]staticEntry {
	entries := make(map[string]staticEntry)
	ver := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if ver == "" {
		ver = "0"
	}
	_ = fs.WalkDir(web.StaticFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(web.StaticFS, p)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(data)
		etag := fmt.Sprintf(`"%s-%x"`, ver, sum[:6])
		entry := staticEntry{
			data:        data,
			etag:        etag,
			contentType: staticContentType(p),
		}
		if isCompressibleStatic(p) {
			var buf bytes.Buffer
			if gz, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression); err == nil {
				_, wErr := gz.Write(data)
				cErr := gz.Close()
				if wErr == nil && cErr == nil && buf.Len() < len(data) {
					entry.gzipData = buf.Bytes()
					entry.gzipETag = strings.TrimSuffix(etag, `"`) + `-gz"`
				}
			}
		}
		entries[p] = entry
		return nil
	})
	return entries
}

func isCompressibleStatic(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".html", ".css", ".js", ".svg", ".json":
		return true
	default:
		return false
	}
}

func staticContentType(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".json":
		return "application/json; charset=utf-8"
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	case ".ico":
		return "image/x-icon"
	default:
		if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
			return ct
		}
		return "application/octet-stream"
	}
}

func (s *Server) handleWeb(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	reqPath := r.URL.Path

	// Never fall back unknown /.well-known/* routes to SPA HTML.
	if reqPath == "/.well-known" || strings.HasPrefix(reqPath, "/.well-known/") {
		http.NotFound(w, r)
		return
	}

	if strings.HasPrefix(reqPath, "/web-assets/") {
		assetName := strings.TrimPrefix(reqPath, "/web-assets/")
		if !isSafeStaticName(assetName) || assetName == "index.html" || assetName == "share.html" {
			http.NotFound(w, r)
			return
		}
		entry, ok := s.webAssets[assetName]
		if !ok {
			http.NotFound(w, r)
			return
		}
		serveStaticEntry(w, r, assetName, entry)
		return
	}

	// Gate public share routes against SQLite so missing/expired links return 404 (ADR-0004).
	if key, slug, matched := matchPublicShareRoute(reqPath); matched {
		active, err := s.store.SharedLinkActiveByKeyOrSlug(r.Context(), key, slug)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to verify shared link")
			return
		}
		if !active {
			http.NotFound(w, r)
			return
		}
		sharePage, ok := s.webAssets["share.html"]
		if !ok {
			http.NotFound(w, r)
			return
		}
		serveStaticEntry(w, r, "share.html", sharePage)
		return
	}

	if !isAllowedSPAPath(reqPath) {
		http.NotFound(w, r)
		return
	}

	index, ok := s.webAssets["index.html"]
	if !ok {
		http.NotFound(w, r)
		return
	}
	serveStaticEntry(w, r, "index.html", index)
}

func isSafeStaticName(name string) bool {
	if name == "" || strings.Contains(name, `\`) || strings.HasPrefix(name, "/") {
		return false
	}
	if !fs.ValidPath(name) {
		return false
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return false
		}
	}
	return true
}

func serveStaticEntry(w http.ResponseWriter, r *http.Request, name string, entry staticEntry) {
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", entry.contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if len(entry.gzipData) > 0 {
		w.Header().Add("Vary", "Accept-Encoding")
		if acceptsGzip(r) && r.Header.Get("Range") == "" {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("ETag", entry.gzipETag)
			http.ServeContent(w, r, path.Base(name), time.Time{}, bytes.NewReader(entry.gzipData))
			return
		}
	}
	w.Header().Set("ETag", entry.etag)
	http.ServeContent(w, r, path.Base(name), time.Time{}, bytes.NewReader(entry.data))
}
