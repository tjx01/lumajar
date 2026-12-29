package server

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
)

func newSharedLinksTestEnv(t *testing.T, modifyCfg func(*config.Config)) (*Server, *db.Store, db.User, string, *time.Time) {
	t.Helper()
	srv, store, _, now := newTestEnv(t, modifyCfg)
	owner := seedAdmin(t, store, "sl-owner@example.com", "StrongPass123!")
	rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "127.0.0.1:1234", map[string]string{
		"email":    owner.Email,
		"password": "StrongPass123!",
	}, nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("login failed: %d %s", rr.Code, rr.Body.String())
	}
	tok, _ := decodeMap(t, rr)["accessToken"].(string)
	return srv, store, owner, tok, now
}

func doSharedReq(t *testing.T, h http.Handler, method, target string, body any, headers map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, target, reader)
	req.RemoteAddr = "198.51.100.10:12345"
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func seedTestAsset(t *testing.T, srv *Server, store *db.Store, ownerID, relName string, data []byte, extLib, visibility, liveVideoID string) db.Asset {
	t.Helper()
	var absPath string
	if extLib == "" {
		absPath = filepath.Join(srv.cfg.StorageDir, relName)
	} else {
		for _, lib := range srv.cfg.ExternalLibraries {
			if lib.Name == extLib {
				absPath = filepath.Join(lib.Path, relName)
				break
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(absPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	id, err := db.NewUUIDv4()
	if err != nil {
		t.Fatal(err)
	}
	assetType := "IMAGE"
	if strings.HasSuffix(strings.ToLower(relName), ".mov") || strings.HasSuffix(strings.ToLower(relName), ".mp4") {
		assetType = "VIDEO"
	}
	sum := sha1.Sum(data)
	now := srv.now().UTC().Format(time.RFC3339)
	a := db.Asset{
		ID:               id,
		OwnerID:          ownerID,
		Type:             assetType,
		ExternalLibrary:  extLib,
		OriginalPath:     filepath.ToSlash(relName),
		OriginalFileName: filepath.Base(relName),
		Checksum:         sum[:],
		LivePhotoVideoID: liveVideoID,
		FileCreatedAt:    now,
		FileModifiedAt:   now,
		LocalDateTime:    now,
		IsFavorite:       false,
		Visibility:       visibility,
	}
	sz := int64(len(data))
	exif := db.AssetExif{
		AssetID:          id,
		FileSizeInByte:   &sz,
		Make:             "Apple",
		Model:            "iPhone 15",
		DateTimeOriginal: now,
	}
	created, _, err := store.CreateAsset(context.Background(), a, exif)
	if err != nil {
		t.Fatalf("create asset %s: %v", relName, err)
	}
	return created
}

func TestSharedLinksConfigAndPreferences(t *testing.T) {
	srv, _, _, token, _ := newSharedLinksTestEnv(t, func(cfg *config.Config) {
		cfg.ExternalDomain = "https://photo.example.com"
	})
	auth := map[string]string{"Authorization": "Bearer " + token}

	// GET /api/config -> server.externalDomain
	rr := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/config", nil, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/config: %d %s", rr.Code, rr.Body.String())
	}
	var cfgResp struct {
		Server struct {
			ExternalDomain string `json:"externalDomain"`
		} `json:"server"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &cfgResp); err != nil {
		t.Fatal(err)
	}
	if cfgResp.Server.ExternalDomain != "https://photo.example.com" {
		t.Fatalf("server.externalDomain = %q", cfgResp.Server.ExternalDomain)
	}

	// GET /api/server/config -> externalDomain
	rr = doSharedReq(t, srv.Handler(), http.MethodGet, "/api/server/config", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/server/config: %d %s", rr.Code, rr.Body.String())
	}
	var pubCfg struct {
		ExternalDomain string `json:"externalDomain"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &pubCfg); err != nil {
		t.Fatal(err)
	}
	if pubCfg.ExternalDomain != "https://photo.example.com" {
		t.Fatalf("externalDomain = %q", pubCfg.ExternalDomain)
	}

	// GET /api/users/me/preferences -> sharedLinks enabled + sidebarWeb
	rr = doSharedReq(t, srv.Handler(), http.MethodGet, "/api/users/me/preferences", nil, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/users/me/preferences: %d %s", rr.Code, rr.Body.String())
	}
	var prefs struct {
		SharedLinks struct {
			Enabled    bool `json:"enabled"`
			SidebarWeb bool `json:"sidebarWeb"`
		} `json:"sharedLinks"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &prefs); err != nil {
		t.Fatal(err)
	}
	if !prefs.SharedLinks.Enabled || !prefs.SharedLinks.SidebarWeb {
		t.Fatalf("expected sharedLinks enabled & sidebarWeb true, got %+v", prefs.SharedLinks)
	}
}

func TestSharedLinksCRUDAndPolicies(t *testing.T) {
	extDir := t.TempDir()
	srv, store, owner, token, _ := newSharedLinksTestEnv(t, func(cfg *config.Config) {
		cfg.ExternalLibraries = []config.ExternalLibrary{{Name: "ext", Path: extDir}}
	})
	auth := map[string]string{"Authorization": "Bearer " + token}

	// Seed assets (managed, external, Live Photo + companion, out-of-scope, trashed).
	imgA := seedTestAsset(t, srv, store, owner.ID, "a.jpg", makeTestJPEG(t, 1), "", "timeline", "")
	extBytes := makeTestJPEG(t, 2)
	extImg := seedTestAsset(t, srv, store, owner.ID, "sub/ext.jpg", extBytes, "ext", "timeline", "")
	compVid := seedTestAsset(t, srv, store, owner.ID, "live.mov", []byte("fake-mov-data"), "", "hidden", "")
	liveImg := seedTestAsset(t, srv, store, owner.ID, "live.jpg", makeTestJPEG(t, 3), "", "timeline", compVid.ID)
	outside := seedTestAsset(t, srv, store, owner.ID, "outside.jpg", makeTestJPEG(t, 4), "", "timeline", "")
	trashed := seedTestAsset(t, srv, store, owner.ID, "trashed.jpg", makeTestJPEG(t, 5), "", "timeline", "")
	if _, err := store.DeleteAssets(context.Background(), owner.ID, []string{trashed.ID}, false); err != nil {
		t.Fatal(err)
	}

	album, err := store.CreateAlbum(context.Background(), owner.ID, "Family", "Trip", []string{imgA.ID, liveImg.ID, extImg.ID, trashed.ID})
	if err != nil {
		t.Fatal(err)
	}

	// allowUpload: true must be rejected on create.
	rr := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/shared-links", map[string]any{
		"type":        "ALBUM",
		"albumId":     album.ID,
		"allowUpload": true,
	}, auth)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for allowUpload=true, got %d %s", rr.Code, rr.Body.String())
	}

	// Defaults: allowDownload=true, showMetadata=true, allowUpload=false when omitted.
	rr = doSharedReq(t, srv.Handler(), http.MethodPost, "/api/shared-links", map[string]any{
		"type":    "ALBUM",
		"albumId": album.ID,
		"slug":    "family-trip",
	}, auth)
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST /api/shared-links ALBUM: %d %s", rr.Code, rr.Body.String())
	}
	var albumLink map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &albumLink); err != nil {
		t.Fatal(err)
	}
	if albumLink["allowDownload"] != true || albumLink["showMetadata"] != true || albumLink["allowUpload"] != false {
		t.Fatalf("unexpected defaults: %v", albumLink)
	}
	if _, hasAlbum := albumLink["album"]; !hasAlbum {
		t.Fatalf("expected album key on ALBUM shared link")
	}
	albumLinkID := albumLink["id"].(string)
	albumKey := albumLink["key"].(string)

	// Album response now reports hasSharedLink: true.
	rr = doSharedReq(t, srv.Handler(), http.MethodGet, "/api/albums/"+album.ID, nil, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/albums/%s: %d", album.ID, rr.Code)
	}
	var albumDTO map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &albumDTO)
	if albumDTO["hasSharedLink"] != true {
		t.Fatalf("expected hasSharedLink=true, got %v", albumDTO["hasSharedLink"])
	}

	// List shared links with albumId filter.
	rr = doSharedReq(t, srv.Handler(), http.MethodGet, "/api/shared-links?albumId="+album.ID, nil, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/shared-links?albumId=: %d %s", rr.Code, rr.Body.String())
	}
	var listed []map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &listed)
	if len(listed) != 1 || listed[0]["id"] != albumLinkID {
		t.Fatalf("unexpected filtered shared links: %+v", listed)
	}

	// allowUpload: true must be rejected on PATCH.
	rr = doSharedReq(t, srv.Handler(), http.MethodPatch, "/api/shared-links/"+albumLinkID, map[string]any{
		"allowUpload": true,
	}, auth)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for PATCH allowUpload=true, got %d %s", rr.Code, rr.Body.String())
	}

	// INDIVIDUAL link omits album key; test PUT/DELETE assets DTO.
	rr = doSharedReq(t, srv.Handler(), http.MethodPost, "/api/shared-links", map[string]any{
		"type":          "INDIVIDUAL",
		"assetIds":      []string{imgA.ID, extImg.ID},
		"allowDownload": false,
		"showMetadata":  false,
	}, auth)
	if rr.Code != http.StatusCreated {
		t.Fatalf("POST /api/shared-links INDIVIDUAL: %d %s", rr.Code, rr.Body.String())
	}
	var indLink map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &indLink)
	if _, hasAlbum := indLink["album"]; hasAlbum {
		t.Fatalf("INDIVIDUAL shared link must omit album key, got %v", indLink["album"])
	}
	indLinkID := indLink["id"].(string)
	indKey := indLink["key"].(string)

	// PUT /api/shared-links/{id}/assets (duplicate + new + not_found/hidden)
	rr = doSharedReq(t, srv.Handler(), http.MethodPut, "/api/shared-links/"+indLinkID+"/assets", map[string]any{
		"assetIds": []string{imgA.ID, liveImg.ID, compVid.ID, "missing-id"},
	}, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT assets: %d %s", rr.Code, rr.Body.String())
	}
	var putRes []struct {
		AssetID string `json:"assetId"`
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &putRes)
	if len(putRes) != 4 || putRes[0].Error != "duplicate" || !putRes[1].Success || putRes[2].Error != "not_found" || putRes[3].Error != "not_found" {
		t.Fatalf("unexpected PUT assets results: %+v", putRes)
	}

	// Anonymous scope checks on INDIVIDUAL (allowDownload=false, showMetadata=false).
	rr = doSharedReq(t, srv.Handler(), http.MethodGet, "/api/shared-links/me?key="+indKey, nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /me ind: %d %s", rr.Code, rr.Body.String())
	}
	var indMe map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &indMe)
	if indMe["password"] != nil {
		t.Fatalf("anonymous /me password must be null, got %v", indMe["password"])
	}
	indAssets := indMe["assets"].([]any)
	for _, raw := range indAssets {
		m := raw.(map[string]any)
		if _, hasExif := m["exifInfo"]; hasExif {
			t.Fatalf("expected exifInfo omitted when showMetadata=false on /me")
		}
	}

	// GET /api/assets/{id} omits exifInfo when showMetadata=false, works for external asset too.
	for _, aid := range []string{imgA.ID, extImg.ID} {
		rr = doSharedReq(t, srv.Handler(), http.MethodGet, "/api/assets/"+aid+"?key="+indKey, nil, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET asset %s via indKey: %d %s", aid, rr.Code, rr.Body.String())
		}
		var aDTO map[string]any
		_ = json.Unmarshal(rr.Body.Bytes(), &aDTO)
		if _, hasExif := aDTO["exifInfo"]; hasExif {
			t.Fatalf("expected exifInfo omitted for asset %s when showMetadata=false", aid)
		}
	}

	// External asset thumbnail/original works on albumKey (allowDownload=true).
	rr = doSharedReq(t, srv.Handler(), http.MethodGet, "/api/assets/"+extImg.ID+"/original?key="+albumKey, nil, nil)
	if rr.Code != http.StatusOK || !bytes.Equal(rr.Body.Bytes(), extBytes) {
		t.Fatalf("GET external original via albumKey: %d len=%d", rr.Code, rr.Body.Len())
	}
	rr = doSharedReq(t, srv.Handler(), http.MethodGet, "/api/assets/"+extImg.ID+"/thumbnail?size=thumbnail&key="+albumKey, nil, nil)
	if rr.Code != http.StatusOK || rr.Body.Len() == 0 {
		t.Fatalf("GET external thumbnail via albumKey: %d len=%d", rr.Code, rr.Body.Len())
	}

	// GET /api/albums/{id} allowed only for matching ALBUM link.
	if rr := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/albums/"+album.ID+"?key="+albumKey, nil, nil); rr.Code != http.StatusOK {
		t.Fatalf("GET album via albumKey expected 200, got %d %s", rr.Code, rr.Body.String())
	}
	if rr := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/albums/"+album.ID+"?key="+indKey, nil, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("GET album via indKey expected 403, got %d", rr.Code)
	}

	// allowDownload=false blocks /original, /download/info, /download/archive.
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/assets/" + imgA.ID + "/original?key=" + indKey, nil},
		{http.MethodPost, "/api/download/info?key=" + indKey, map[string]any{"assetIds": []string{imgA.ID}}},
		{http.MethodPost, "/api/download/archive?key=" + indKey, map[string]any{"assetIds": []string{imgA.ID}}},
	} {
		rr = doSharedReq(t, srv.Handler(), tc.method, tc.path, tc.body, nil)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for %s %s with allowDownload=false, got %d %s", tc.method, tc.path, rr.Code, rr.Body.String())
		}
	}

	// Hidden Live Photo companion: video/playback allowed, GET asset / original / download rejected.
	rr = doSharedReq(t, srv.Handler(), http.MethodGet, "/api/assets/"+compVid.ID+"/video/playback?key="+albumKey, nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("companion video/playback should succeed: %d %s", rr.Code, rr.Body.String())
	}
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/assets/" + compVid.ID + "?key=" + albumKey, nil},
		{http.MethodGet, "/api/assets/" + compVid.ID + "/original?key=" + albumKey, nil},
		{http.MethodPost, "/api/download/info?key=" + albumKey, map[string]any{"assetIds": []string{compVid.ID}}},
		{http.MethodPost, "/api/download/archive?key=" + albumKey, map[string]any{"assetIds": []string{compVid.ID}}},
	} {
		rr = doSharedReq(t, srv.Handler(), tc.method, tc.path, tc.body, nil)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for hidden companion %s %s, got %d", tc.method, tc.path, rr.Code)
		}
	}

	// Out-of-scope asset, trashed asset, and unrelated private routes blocked.
	for _, path := range []string{
		"/api/assets/" + outside.ID + "?key=" + albumKey,
		"/api/assets/" + trashed.ID + "?key=" + albumKey,
		"/api/users/me?key=" + albumKey,
		"/api/albums?key=" + albumKey,
		"/api/timeline/buckets?key=" + albumKey,
		"/api/admin/status?key=" + albumKey,
	} {
		rr = doSharedReq(t, srv.Handler(), http.MethodGet, path, nil, nil)
		if rr.Code != http.StatusForbidden && rr.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401/403 for %s, got %d", path, rr.Code)
		}
	}

	// Download archive succeeds for scoped managed + external assets (ZIP readable).
	rr = doSharedReq(t, srv.Handler(), http.MethodPost, "/api/download/archive?key="+albumKey, map[string]any{
		"assetIds": []string{imgA.ID, extImg.ID},
	}, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /api/download/archive via albumKey: %d %s", rr.Code, rr.Body.String())
	}
	zr, err := zip.NewReader(bytes.NewReader(rr.Body.Bytes()), int64(rr.Body.Len()))
	if err != nil || len(zr.File) != 2 {
		t.Fatalf("expected 2-file valid ZIP, err=%v count=%d", err, len(zr.File))
	}

	// Download info rejects wrong albumId and out-of-scope assetIds.
	rr = doSharedReq(t, srv.Handler(), http.MethodPost, "/api/download/info?key="+albumKey, map[string]any{
		"albumId": "00000000-0000-4000-8000-000000000000",
	}, nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for mismatched albumId in download/info, got %d", rr.Code)
	}
	rr = doSharedReq(t, srv.Handler(), http.MethodPost, "/api/download/archive?key="+albumKey, map[string]any{
		"assetIds": []string{imgA.ID, outside.ID},
	}, nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when archive contains out-of-scope asset, got %d", rr.Code)
	}

	// Purging asset cleans up shared_link_assets in same transaction.
	if _, err := srv.library.DeleteAssets(context.Background(), owner.ID, []string{imgA.ID}, true); err != nil {
		t.Fatal(err)
	}
	var cnt int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM shared_link_assets WHERE shared_link_id = ? AND asset_id = ?`, indLinkID, imgA.ID).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatalf("expected shared_link_assets cleaned up on purge, got %d", cnt)
	}

	// DELETE /api/shared-links/{id}/assets removes remaining asset.
	rr = doSharedReq(t, srv.Handler(), http.MethodDelete, "/api/shared-links/"+indLinkID+"/assets", map[string]any{
		"assetIds": []string{liveImg.ID},
	}, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("DELETE assets: %d %s", rr.Code, rr.Body.String())
	}

	// handleWeb gates /share/{key} and /s/{slug} against SQLite.
	for _, p := range []string{"/share/" + albumKey, "/s/family-trip"} {
		rr = doSharedReq(t, srv.Handler(), http.MethodGet, p, nil, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d", p, rr.Code)
		}
		if strings.Contains(rr.Body.String(), "/web-assets/app.js") {
			t.Fatalf("public share page %s must not load main app.js", p)
		}
	}
	for _, p := range []string{"/share/missing-key", "/s/missing-slug"} {
		rr = doSharedReq(t, srv.Handler(), http.MethodGet, p, nil, nil)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("GET %s expected 404, got %d", p, rr.Code)
		}
	}

	// Soft-deleting album removes associated shared_links in same transaction.
	if err := store.DeleteAlbum(context.Background(), album.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	rr = doSharedReq(t, srv.Handler(), http.MethodGet, "/api/shared-links/me?slug=family-trip", nil, nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after album soft-delete, got %d", rr.Code)
	}
	rr = doSharedReq(t, srv.Handler(), http.MethodGet, "/s/family-trip", nil, nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected web 404 after album soft-delete, got %d", rr.Code)
	}
}

func TestSharedLinksPasswordCookiesRestartAndRateLimit(t *testing.T) {
	srv, store, owner, token, now := newSharedLinksTestEnv(t, nil)
	auth := map[string]string{"Authorization": "Bearer " + token}

	img := seedTestAsset(t, srv, store, owner.ID, "p.jpg", makeTestJPEG(t, 9), "", "timeline", "")

	createPwLink := func(pw, slug string) (id, key string) {
		t.Helper()
		rr := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/shared-links", map[string]any{
			"type":     "INDIVIDUAL",
			"assetIds": []string{img.ID},
			"password": pw,
			"slug":     slug,
		}, auth)
		if rr.Code != http.StatusCreated {
			t.Fatalf("create pw link %s: %d %s", slug, rr.Code, rr.Body.String())
		}
		raw := rr.Body.String()
		if strings.Contains(raw, pw) || strings.Contains(raw, "$2a$") || strings.Contains(raw, "$2b$") {
			t.Fatalf("shared link response leaked password or bcrypt hash: %s", raw)
		}
		var resp map[string]any
		_ = json.Unmarshal([]byte(raw), &resp)
		return resp["id"].(string), resp["key"].(string)
	}

	id1, key1 := createPwLink("secret-one", "pw-one")
	id2, key2 := createPwLink("secret-two", "pw-two")

	// Unauthenticated /me returns 401 Password required.
	rr := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/shared-links/me?key="+key1, nil, nil)
	if rr.Code != http.StatusUnauthorized || !strings.Contains(rr.Body.String(), "Password required") {
		t.Fatalf("expected 401 Password required, got %d %s", rr.Code, rr.Body.String())
	}

	// Login both links and confirm per-link cookies coexist.
	rr1 := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/shared-links/login?key="+key1, map[string]string{"password": "secret-one"}, nil)
	if rr1.Code != http.StatusCreated {
		t.Fatalf("login link1: %d %s", rr1.Code, rr1.Body.String())
	}
	rr2 := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/shared-links/login?slug=pw-two", map[string]string{"password": "secret-two"}, nil)
	if rr2.Code != http.StatusCreated {
		t.Fatalf("login link2: %d %s", rr2.Code, rr2.Body.String())
	}
	c1 := rr1.Result().Cookies()[0]
	c2 := rr2.Result().Cookies()[0]
	if c1.Name != sharedLinkCookieName(id1) || c2.Name != sharedLinkCookieName(id2) || !c1.HttpOnly || c1.SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected cookies: %+v / %+v", c1, c2)
	}

	// Both cookies work together.
	if rr := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/shared-links/me?key="+key1, nil, nil, c1, c2); rr.Code != http.StatusOK {
		t.Fatalf("expected link1 OK with both cookies, got %d", rr.Code)
	}
	if rr := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/shared-links/me?key="+key2, nil, nil, c1, c2); rr.Code != http.StatusOK {
		t.Fatalf("expected link2 OK with both cookies, got %d", rr.Code)
	}

	// Cookie survives server restart (new Server over same DB).
	srv2, err := New(srv.cfg, store, Options{LogsDir: srv.logsDir, Now: func() time.Time { return *now }})
	if err != nil {
		t.Fatal(err)
	}
	defer srv2.Close()
	if rr := doSharedReq(t, srv2.Handler(), http.MethodGet, "/api/shared-links/me?key="+key1, nil, nil, c1); rr.Code != http.StatusOK {
		t.Fatalf("expected cookie to survive restart, got %d %s", rr.Code, rr.Body.String())
	}

	// Changing password invalidates old cookie immediately.
	if rr := doSharedReq(t, srv2.Handler(), http.MethodPatch, "/api/shared-links/"+id1, map[string]any{"password": "new-secret-one"}, auth); rr.Code != http.StatusOK {
		t.Fatalf("PATCH password: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doSharedReq(t, srv2.Handler(), http.MethodGet, "/api/shared-links/me?key="+key1, nil, nil, c1); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected old cookie invalidated after password change, got %d", rr.Code)
	}

	// Independent limiter: 10 bad attempts lock shared-link login with 429, without blocking /api/auth/login.
	for i := 0; i < 10; i++ {
		rr = doSharedReq(t, srv2.Handler(), http.MethodPost, "/api/shared-links/login?key="+key2, map[string]string{"password": "wrong"}, nil)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d expected 401, got %d", i+1, rr.Code)
		}
	}
	if rr := doSharedReq(t, srv2.Handler(), http.MethodPost, "/api/shared-links/login?key="+key2, map[string]string{"password": "secret-two"}, nil); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after 10 failures on shared link login, got %d", rr.Code)
	}
	// Main login endpoint is unaffected (returns 401 for wrong pw, not 429).
	if rr := doSharedReq(t, srv2.Handler(), http.MethodPost, "/api/auth/login", map[string]string{"email": owner.Email, "password": "wrong"}, nil); rr.Code == http.StatusTooManyRequests {
		t.Fatalf("shared link rate limit must not lock out main /api/auth/login")
	}

	// Expiration invalidates API and web route, and updates album hasSharedLink.
	album, err := store.CreateAlbum(context.Background(), owner.ID, "Exp", "", []string{img.ID})
	if err != nil {
		t.Fatal(err)
	}
	futureExp := now.UTC().Add(1 * time.Hour).Format(time.RFC3339)
	rr = doSharedReq(t, srv2.Handler(), http.MethodPost, "/api/shared-links", map[string]any{
		"type":      "ALBUM",
		"albumId":   album.ID,
		"expiresAt": futureExp,
	}, auth)
	if rr.Code != http.StatusCreated {
		t.Fatal(rr.Body.String())
	}
	var expLink map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &expLink)
	expKey := expLink["key"].(string)

	// Advance clock past expiry.
	*now = now.Add(2 * time.Hour)
	if rr := doSharedReq(t, srv2.Handler(), http.MethodGet, "/api/shared-links/me?key="+expKey, nil, nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired link, got %d", rr.Code)
	}
	if rr := doSharedReq(t, srv2.Handler(), http.MethodGet, "/share/"+expKey, nil, nil); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 web for expired link, got %d", rr.Code)
	}
	rr = doSharedReq(t, srv2.Handler(), http.MethodGet, "/api/albums/"+album.ID, nil, auth)
	var expAlbum map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &expAlbum)
	if expAlbum["hasSharedLink"] != false {
		t.Fatalf("expected hasSharedLink=false after expiry, got %v", expAlbum["hasSharedLink"])
	}
}

func TestSharedLinksAPIKeyPermissions(t *testing.T) {
	srv, store, owner, token, _ := newSharedLinksTestEnv(t, nil)
	auth := map[string]string{"Authorization": "Bearer " + token}
	img := seedTestAsset(t, srv, store, owner.ID, "k.jpg", makeTestJPEG(t, 12), "", "timeline", "")

	// Create restricted API key with only sharedLink.read.
	rr := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/api-keys", map[string]any{
		"name":        "sl-read",
		"permissions": []string{"sharedLink.read"},
	}, auth)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create read api key: %d %s", rr.Code, rr.Body.String())
	}
	var readKey struct {
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &readKey)

	// Create restricted API key with only asset.read (no sharedLink.read).
	rr = doSharedReq(t, srv.Handler(), http.MethodPost, "/api/api-keys", map[string]any{
		"name":        "asset-read",
		"permissions": []string{"asset.read"},
	}, auth)
	if rr.Code != http.StatusCreated {
		t.Fatal(rr.Body.String())
	}
	var noPermKey struct {
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(rr.Body.Bytes(), &noPermKey)

	// sharedLink.read can GET, cannot POST.
	if rr := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/shared-links", nil, map[string]string{"x-api-key": readKey.Secret}); rr.Code != http.StatusOK {
		t.Fatalf("sharedLink.read GET expected 200, got %d", rr.Code)
	}
	if rr := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/shared-links", map[string]any{"type": "INDIVIDUAL", "assetIds": []string{img.ID}}, map[string]string{"x-api-key": readKey.Secret}); rr.Code != http.StatusForbidden {
		t.Fatalf("sharedLink.read POST expected 403, got %d", rr.Code)
	}
	// asset.read cannot GET /api/shared-links.
	if rr := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/shared-links", nil, map[string]string{"x-api-key": noPermKey.Secret}); rr.Code != http.StatusForbidden {
		t.Fatalf("asset.read GET /api/shared-links expected 403, got %d", rr.Code)
	}
}

func TestCheckAllAssetsInSharedLinkScopeBatchAndDownload(t *testing.T) {
	srv, store, owner, token, _ := newSharedLinksTestEnv(t, nil)
	ctx := context.Background()
	auth := map[string]string{"Authorization": "Bearer " + token}

	comp := seedTestAsset(t, srv, store, owner.ID, "live.mov", []byte("ftypisom"), "", "hidden", "")
	imgIn := seedTestAsset(t, srv, store, owner.ID, "in.jpg", makeTestJPEG(t, 14), "", "timeline", comp.ID)
	imgIn2 := seedTestAsset(t, srv, store, owner.ID, "in2.jpg", makeTestJPEG(t, 16), "", "timeline", "")
	imgOut := seedTestAsset(t, srv, store, owner.ID, "out.jpg", makeTestJPEG(t, 18), "", "timeline", "")

	// Album shared link with allowDownload=true.
	albRR := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/albums", map[string]any{
		"albumName": "Batch Scope",
		"assetIds":  []string{imgIn.ID, imgIn2.ID},
	}, auth)
	if albRR.Code != http.StatusCreated {
		t.Fatalf("create album: %d %s", albRR.Code, albRR.Body.String())
	}
	var alb struct{ ID string }
	_ = json.Unmarshal(albRR.Body.Bytes(), &alb)

	slAlbRR := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/shared-links", map[string]any{
		"type":          "ALBUM",
		"albumId":       alb.ID,
		"allowDownload": true,
	}, auth)
	if slAlbRR.Code != http.StatusCreated {
		t.Fatalf("create album link: %d %s", slAlbRR.Code, slAlbRR.Body.String())
	}
	var slAlb struct{ ID, Key string }
	_ = json.Unmarshal(slAlbRR.Body.Bytes(), &slAlb)
	albLink, err := store.GetSharedLinkByKeyOrSlug(ctx, slAlb.Key, "")
	if err != nil {
		t.Fatal(err)
	}

	// Individual shared link with allowDownload=true.
	slIndRR := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/shared-links", map[string]any{
		"type":          "INDIVIDUAL",
		"assetIds":      []string{imgIn.ID, imgIn2.ID},
		"allowDownload": true,
	}, auth)
	if slIndRR.Code != http.StatusCreated {
		t.Fatalf("create individual link: %d %s", slIndRR.Code, slIndRR.Body.String())
	}
	var slInd struct{ ID, Key string }
	_ = json.Unmarshal(slIndRR.Body.Bytes(), &slInd)
	indLink, err := store.GetSharedLinkByKeyOrSlug(ctx, slInd.Key, "")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		link db.SharedLink
		ids  []string
		want bool
	}{
		{"album valid with dupes and blanks", albLink, []string{imgIn.ID, " ", imgIn2.ID, imgIn.ID}, true},
		{"album rejects partial out of scope", albLink, []string{imgIn.ID, imgOut.ID}, false},
		{"album rejects hidden live companion", albLink, []string{imgIn.ID, comp.ID}, false},
		{"album rejects missing asset", albLink, []string{imgIn.ID, "missing"}, false},
		{"individual valid", indLink, []string{imgIn.ID, imgIn2.ID}, true},
		{"individual rejects partial out of scope", indLink, []string{imgIn.ID, imgOut.ID}, false},
		{"individual rejects hidden live companion", indLink, []string{comp.ID}, false},
	} {
		got, err := store.CheckAllAssetsInSharedLinkScope(ctx, tc.link, tc.ids)
		if err != nil {
			t.Fatalf("%s: unexpected err: %v", tc.name, err)
		}
		if got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}

	// HTTP download/info & download/archive reject partial out-of-scope and companion IDs.
	for _, path := range []string{"/api/download/info", "/api/download/archive"} {
		if rr := doSharedReq(t, srv.Handler(), http.MethodPost, path+"?key="+slAlb.Key, map[string]any{
			"assetIds": []string{imgIn.ID, imgOut.ID},
		}, nil); rr.Code != http.StatusForbidden {
			t.Errorf("album %s partial out-of-scope expected 403, got %d %s", path, rr.Code, rr.Body.String())
		}
		if rr := doSharedReq(t, srv.Handler(), http.MethodPost, path+"?key="+slInd.Key, map[string]any{
			"assetIds": []string{imgIn.ID, comp.ID},
		}, nil); rr.Code != http.StatusForbidden {
			t.Errorf("individual %s hidden companion expected 403, got %d %s", path, rr.Code, rr.Body.String())
		}
	}
	if rr := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/download/info?key="+slInd.Key, map[string]any{
		"assetIds": []string{imgIn.ID, imgIn2.ID},
	}, nil); rr.Code != http.StatusCreated {
		t.Fatalf("individual valid download/info expected 201, got %d %s", rr.Code, rr.Body.String())
	}

	// Soft-deleting the album invalidates CheckAllAssetsInSharedLinkScope for album link.
	if err := store.DeleteAlbum(ctx, alb.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.CheckAllAssetsInSharedLinkScope(ctx, albLink, []string{imgIn.ID}); err != nil || ok {
		t.Fatalf("expected deleted album scope to return false, got ok=%v err=%v", ok, err)
	}
}
