package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func doRaw(t *testing.T, h http.Handler, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestWebStaticAssets200_304_404(t *testing.T) {
	srv, _, _, _ := newTestEnv(t, nil)

	// Valid embedded assets return 200 with no-cache, ETag, and proper Content-Type.
	cases := []struct {
		path string
		ct   string
	}{
		{"/web-assets/app.css", "text/css"},
		{"/web-assets/app.js", "text/javascript"},
		{"/web-assets/selection-bar.js", "text/javascript"},
		{"/web-assets/api.js", "text/javascript"},
		{"/web-assets/utils.js", "text/javascript"},
		{"/web-assets/library.js", "text/javascript"},
		{"/web-assets/grid.js", "text/javascript"},
		{"/web-assets/timeline.js", "text/javascript"},
		{"/web-assets/search.js", "text/javascript"},
		{"/web-assets/albums.js", "text/javascript"},
		{"/web-assets/viewer.js", "text/javascript"},
		{"/web-assets/viewer-info.js", "text/javascript"},
		{"/web-assets/viewer-stack.js", "text/javascript"},
		{"/web-assets/admin.js", "text/javascript"},
		{"/web-assets/admin-security.js", "text/javascript"},
		{"/web-assets/admin-external.js", "text/javascript"},
		{"/web-assets/map.js", "text/javascript"},
		{"/web-assets/folders.js", "text/javascript"},
		{"/web-assets/locked.js", "text/javascript"},
		{"/web-assets/admin-pin.js", "text/javascript"},
		{"/web-assets/shared-links.js", "text/javascript"},
		{"/web-assets/share.js", "text/javascript"},
		{"/web-assets/qr.js", "text/javascript"},
		{"/web-assets/theme.js", "text/javascript"},
		{"/web-assets/icons.js", "text/javascript"},
		{"/web-assets/favicon.svg", "image/svg+xml"},
	}

	var appJSETag string
	for _, tc := range cases {
		rr := doRaw(t, srv.Handler(), http.MethodGet, tc.path, nil)
		if rr.Code != http.StatusOK {
			t.Errorf("GET %s: expected 200, got %d", tc.path, rr.Code)
			continue
		}
		if cc := rr.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Errorf("GET %s: expected Cache-Control=no-cache, got %q", tc.path, cc)
		}
		if etag := rr.Header().Get("ETag"); etag == "" {
			t.Errorf("GET %s: expected non-empty ETag", tc.path)
		} else if tc.path == "/web-assets/app.js" {
			appJSETag = etag
		}
		if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, tc.ct) {
			t.Errorf("GET %s: expected Content-Type prefix %q, got %q", tc.path, tc.ct, ct)
		}
		if rr.Body.Len() == 0 {
			t.Errorf("GET %s: expected non-empty body", tc.path)
		}
	}

	// HEAD succeeds with empty body and matching ETag.
	headRR := doRaw(t, srv.Handler(), http.MethodHead, "/web-assets/app.js", nil)
	if headRR.Code != http.StatusOK {
		t.Fatalf("HEAD /web-assets/app.js: expected 200, got %d", headRR.Code)
	}
	if headRR.Body.Len() != 0 {
		t.Fatalf("HEAD /web-assets/app.js: expected empty body, got %d bytes", headRR.Body.Len())
	}
	if headRR.Header().Get("ETag") != appJSETag {
		t.Fatalf("HEAD ETag mismatch: got %q want %q", headRR.Header().Get("ETag"), appJSETag)
	}

	// Conditional GET with matching ETag returns 304 Not Modified.
	notMod := doRaw(t, srv.Handler(), http.MethodGet, "/web-assets/app.js", map[string]string{
		"If-None-Match": appJSETag,
	})
	if notMod.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match %s: expected 304, got %d", appJSETag, notMod.Code)
	}
	if notMod.Body.Len() != 0 {
		t.Fatalf("304 response must have empty body, got %d bytes", notMod.Body.Len())
	}

	// Missing, hidden, or blocked static paths return 404.
	for _, missing := range []string{
		"/web-assets/missing.js",
		"/web-assets/index.html",
		"/web-assets/share.html",
		"/web-assets/",
		"/web-assets/.hidden",
		"/web-assets/sub/file.js",
	} {
		rr := doRaw(t, srv.Handler(), http.MethodGet, missing, nil)
		if rr.Code != http.StatusNotFound {
			t.Errorf("GET %s: expected 404, got %d", missing, rr.Code)
		}
	}

	// Direct traversal name safety unit check (ServeMux cleans literal .. before handler).
	for _, unsafe := range []string{"", "../secret", `a\b.js`, "/app.js", ".env", "a/.git"} {
		if isSafeStaticName(unsafe) {
			t.Errorf("isSafeStaticName(%q) unexpectedly returned true", unsafe)
		}
	}
}

func TestWebSPAWhitelistAndRoutingIsolation(t *testing.T) {
	srv, _, _, _ := newTestEnv(t, nil)

	// Whitelisted SPA paths serve index.html with no-cache and ETag.
	var indexETag string
	for _, route := range []string{"/", "/auth/login", "/auth/setup", "/photos", "/favorites", "/albums", "/albums/11111111-1111-4111-8111-111111111111", "/tags", "/map", "/folders", "/archive", "/locked", "/search", "/trash", "/admin"} {
		rr := doRaw(t, srv.Handler(), http.MethodGet, route, nil)
		if rr.Code != http.StatusOK {
			t.Errorf("GET %s: expected 200, got %d", route, rr.Code)
			continue
		}
		if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("GET %s: expected text/html, got %q", route, ct)
		}
		if cc := rr.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Errorf("GET %s: expected Cache-Control=no-cache, got %q", route, cc)
		}
		if etag := rr.Header().Get("ETag"); etag == "" {
			t.Errorf("GET %s: expected ETag", route)
		} else {
			indexETag = etag
		}
		if !strings.Contains(rr.Body.String(), "LumaJar") {
			t.Errorf("GET %s: expected HTML shell containing LumaJar", route)
		}
	}

	// Conditional GET on SPA route returns 304.
	notMod := doRaw(t, srv.Handler(), http.MethodGet, "/photos", map[string]string{
		"If-None-Match": indexETag,
	})
	if notMod.Code != http.StatusNotModified {
		t.Fatalf("GET /photos with If-None-Match: expected 304, got %d", notMod.Code)
	}

	// Unknown non-whitelisted routes return 404 (never HTML fallback).
	for _, path := range []string{
		"/unknown",
		"/photos/extra",
		"/albums/",
		"/albums/a/b",
		"/albums/.hidden",
		"/login",
		"/settings",
		"/.well-known",
		"/.well-known/other",
		"/.well-known/apple-app-site-association",
	} {
		rr := doRaw(t, srv.Handler(), http.MethodGet, path, nil)
		if rr.Code != http.StatusNotFound {
			t.Errorf("GET %s: expected 404, got %d (ct=%q)", path, rr.Code, rr.Header().Get("Content-Type"))
		}
		if strings.Contains(rr.Header().Get("Content-Type"), "text/html") {
			t.Errorf("GET %s: must not return HTML fallback", path)
		}
	}

	// Non-GET/HEAD methods on web routes return 405.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		for _, path := range []string{"/", "/photos", "/web-assets/app.js", "/unknown"} {
			rr := doRaw(t, srv.Handler(), method, path, nil)
			if rr.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s: expected 405, got %d", method, path, rr.Code)
			}
			if allow := rr.Header().Get("Allow"); allow != "GET, HEAD" {
				t.Errorf("%s %s: expected Allow=GET, HEAD, got %q", method, path, allow)
			}
		}
	}

	// Existing /.well-known/immich and /api/* routes remain unaffected.
	wk := doRaw(t, srv.Handler(), http.MethodGet, "/.well-known/immich", nil)
	if wk.Code != http.StatusOK || !strings.HasPrefix(wk.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("GET /.well-known/immich broken: %d %q", wk.Code, wk.Header().Get("Content-Type"))
	}

	ping := doRaw(t, srv.Handler(), http.MethodGet, "/api/server/ping", nil)
	if ping.Code != http.StatusOK || strings.TrimSpace(ping.Body.String()) != `{"res":"pong"}` {
		t.Fatalf("GET /api/server/ping broken: %d %s", ping.Code, ping.Body.String())
	}

	unkAPI := doRaw(t, srv.Handler(), http.MethodGet, "/api/does-not-exist", nil)
	if unkAPI.Code != http.StatusNotFound || !strings.HasPrefix(unkAPI.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("GET /api/does-not-exist must stay JSON 404: %d %q", unkAPI.Code, unkAPI.Header().Get("Content-Type"))
	}
}
