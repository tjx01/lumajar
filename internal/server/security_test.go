package server

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/db"
)

func loginWithHeaders(t *testing.T, srv *Server, email, password string, headers map[string]string) string {
	t.Helper()
	rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "203.0.113.10:1234", map[string]string{
		"email":    email,
		"password": password,
	}, headers)
	if rr.Code != http.StatusCreated {
		t.Fatalf("login failed: %d %s", rr.Code, rr.Body.String())
	}
	return decodeMap(t, rr)["accessToken"].(string)
}

func TestSecurityMigrationNoExpiresAtAndOpenAPIPermissions(t *testing.T) {
	_, store, _, _ := newTestEnv(t, nil)

	// Verify sessions columns include device metadata and intentionally omit expires_at.
	rows, err := store.DB().Query(`PRAGMA table_info(sessions)`)
	if err != nil {
		t.Fatalf("pragma sessions: %v", err)
	}
	defer rows.Close()
	cols := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt any
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		cols[name] = true
	}
	for _, want := range []string{"device_type", "device_os", "app_version"} {
		if !cols[want] {
			t.Errorf("sessions missing column %q", want)
		}
	}
	if cols["expires_at"] {
		t.Errorf("sessions must not have unused expires_at column")
	}

	// Verify api_keys table and index exist.
	var idxName string
	if err := store.DB().QueryRow(`SELECT name FROM sqlite_master WHERE type='index' AND name='idx_api_keys_user_id'`).Scan(&idxName); err != nil {
		t.Fatalf("expected idx_api_keys_user_id index: %v", err)
	}

	// Verify idempotent re-migration.
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("re-migrate failed: %v", err)
	}

	// Cross-check validAPIKeyPermissions against docs/upstream/immich-openapi-specs.json when present.
	explicitSpec := strings.TrimSpace(os.Getenv("LUMAJAR_OPENAPI_SPEC"))
	specPath := explicitSpec
	if specPath == "" {
		specPath = filepath.Join("..", "..", "docs", "upstream", "immich-openapi-specs.json")
	}
	raw, err := os.ReadFile(specPath)
	if err != nil {
		if explicitSpec == "" && os.IsNotExist(err) {
			t.Logf("skipping OpenAPI permission cross-check (optional upstream spec not present): %v", err)
			return
		}
		t.Fatalf("read OpenAPI spec: %v", err)
	}
	var spec struct {
		Components struct {
			Schemas struct {
				Permission struct {
					Enum []string `json:"enum"`
				} `json:"Permission"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("parse OpenAPI spec: %v", err)
	}
	if len(validAPIKeyPermissions) != len(spec.Components.Schemas.Permission.Enum) {
		t.Fatalf("permission count mismatch: code=%d spec=%d", len(validAPIKeyPermissions), len(spec.Components.Schemas.Permission.Enum))
	}
	for _, p := range spec.Components.Schemas.Permission.Enum {
		if _, ok := validAPIKeyPermissions[p]; !ok {
			t.Errorf("permission %q from OpenAPI spec missing in validAPIKeyPermissions", p)
		}
	}
}

func TestSessionsCRUDAndDeviceParsing(t *testing.T) {
	srv, store, _, now := newTestEnv(t, nil)
	seedAdmin(t, store, "admin@example.com", "Pass1234!")
	seedRegularUser(t, store, "other@example.com", "Pass1234!")

	tok1 := loginWithHeaders(t, srv, "admin@example.com", "Pass1234!", map[string]string{
		"User-Agent":          "Immich/4.0.1 (iPhone; iOS 18.2)",
		"x-immich-device-type": "iPhone 16 Pro",
		"x-immich-device-os":   "iOS",
	})
	*now = now.Add(2 * time.Minute)
	tok2 := loginWithHeaders(t, srv, "admin@example.com", "Pass1234!", map[string]string{
		"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/134.0.0.0 Safari/537.36",
	})
	otherTok := loginWithHeaders(t, srv, "other@example.com", "Pass1234!", nil)

	// List other user's sessions to grab an unowned session ID.
	otherRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/sessions", "", nil, map[string]string{
		"Authorization": "Bearer " + otherTok,
	})
	var otherSessions []map[string]any
	if err := json.Unmarshal(otherRR.Body.Bytes(), &otherSessions); err != nil || len(otherSessions) != 1 {
		t.Fatalf("unexpected other sessions: %d %s", otherRR.Code, otherRR.Body.String())
	}
	otherSessID := otherSessions[0]["id"].(string)

	// Admin lists sessions with tok2 current.
	rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/sessions", "", nil, map[string]string{
		"Authorization": "Bearer " + tok2,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/sessions: %d %s", rr.Code, rr.Body.String())
	}
	var sessions []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &sessions); err != nil {
		t.Fatalf("decode sessions: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("expected 2 sessions, got %d", len(sessions))
	}
	for _, s := range sessions {
		assertKeys(t, "SessionResponseDto", s, "id", "createdAt", "updatedAt", "current", "deviceType", "deviceOS", "appVersion", "isPendingSyncReset")
		if _, hasExp := s["expiresAt"]; hasExp {
			t.Errorf("expiresAt should be omitted when sessions have no TTL")
		}
	}
	if sessions[0]["current"] != true || sessions[0]["deviceType"] != "Chrome" || sessions[0]["deviceOS"] != "Windows" {
		t.Errorf("unexpected current session: %+v", sessions[0])
	}
	if sessions[1]["current"] != false || sessions[1]["deviceType"] != "iPhone 16 Pro" || sessions[1]["deviceOS"] != "iOS" || sessions[1]["appVersion"] != "4.0.1" {
		t.Errorf("unexpected iPhone session: %+v", sessions[1])
	}

	// Cannot delete another user's session.
	delOther := doJSON(t, srv.Handler(), http.MethodDelete, "/api/sessions/"+otherSessID, "", nil, map[string]string{
		"Authorization": "Bearer " + tok2,
	})
	if delOther.Code != http.StatusNotFound {
		t.Fatalf("expected 404 deleting other user's session, got %d", delOther.Code)
	}

	// Delete other sessions keeps tok2 and revokes tok1.
	delAll := doJSON(t, srv.Handler(), http.MethodDelete, "/api/sessions", "", nil, map[string]string{
		"Authorization": "Bearer " + tok2,
	})
	if delAll.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/sessions: expected 204, got %d %s", delAll.Code, delAll.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/validateToken", "", nil, map[string]string{
		"Authorization": "Bearer " + tok1,
	}); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected revoked tok1 to return 401, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/validateToken", "", nil, map[string]string{
		"Authorization": "Bearer " + tok2,
	}); rr.Code != http.StatusOK {
		t.Fatalf("expected kept tok2 to return 200, got %d", rr.Code)
	}

	// Delete single session by ID revokes tok2.
	tok2ID := sessions[0]["id"].(string)
	delOne := doJSON(t, srv.Handler(), http.MethodDelete, "/api/sessions/"+tok2ID, "", nil, map[string]string{
		"Authorization": "Bearer " + tok2,
	})
	if delOne.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/sessions/{id}: expected 204, got %d", delOne.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/validateToken", "", nil, map[string]string{
		"Authorization": "Bearer " + tok2,
	}); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected deleted tok2 to return 401, got %d", rr.Code)
	}
}

func TestAPIKeysCRUDAndPermissionIsolation(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "admin@example.com", "Pass1234!")
	sessTok := loginWithHeaders(t, srv, "admin@example.com", "Pass1234!", nil)
	sessHdr := map[string]string{"Authorization": "Bearer " + sessTok}

	// Reject empty or unknown permissions.
	for _, body := range []map[string]any{
		{"name": "empty", "permissions": []string{}},
		{"name": "bad", "permissions": []string{"asset.read", "not.a.real.perm"}},
	} {
		rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "", body, sessHdr)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %v, got %d %s", body, rr.Code, rr.Body.String())
		}
	}

	// Session calling /api/api-keys/me must get 400.
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/api-keys/me", "", nil, sessHdr); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for session calling /api/api-keys/me, got %d %s", rr.Code, rr.Body.String())
	}

	createKey := func(name string, perms []string) (id, secret string) {
		rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "", map[string]any{
			"name":        name,
			"permissions": perms,
		}, sessHdr)
		if rr.Code != http.StatusCreated {
			t.Fatalf("create key %q failed: %d %s", name, rr.Code, rr.Body.String())
		}
		m := decodeMap(t, rr)
		assertKeys(t, "ApiKeyCreateResponseDto", m, "apiKey", "createdAt", "id", "name", "permissions", "secret", "updatedAt")
		return m["id"].(string), m["secret"].(string)
	}

	allID, allSecret := createKey("all-key", []string{"all"})
	roID, roSecret := createKey("ro-key", []string{"user.read", "asset.read", "asset.view", "asset.download", "album.read"})
	_, upSecret := createKey("upload-key", []string{"asset.read", "asset.upload"})

	// Hash only in DB, never plaintext secret.
	var storedHash string
	if err := store.DB().QueryRow(`SELECT key_hash FROM api_keys WHERE id = ?`, allID).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	if storedHash == allSecret || storedHash != db.HashToken(allSecret) {
		t.Fatalf("expected SHA-256 hash in api_keys.key_hash")
	}

	// GET /api/api-keys and GET /api/api-keys/{id} must never leak secret or key_hash.
	listRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/api-keys", "", nil, sessHdr)
	if listRR.Code != http.StatusOK || strings.Contains(listRR.Body.String(), allSecret) || strings.Contains(listRR.Body.String(), storedHash) {
		t.Fatalf("list api keys invalid or leaked secret: %d %s", listRR.Code, listRR.Body.String())
	}
	getRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/api-keys/"+roID, "", nil, sessHdr)
	if getRR.Code != http.StatusOK || strings.Contains(getRR.Body.String(), roSecret) || strings.Contains(getRR.Body.String(), "key_hash") {
		t.Fatalf("get api key invalid or leaked secret: %d %s", getRR.Code, getRR.Body.String())
	}

	// Invalid Session Cookie + valid x-api-key MUST return 401 (no silent downgrade).
	mixRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me", "", nil, map[string]string{
		"Cookie":    "immich_access_token=bogus-invalid-session",
		"x-api-key": allSecret,
	})
	if mixRR.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when invalid session cookie accompanies valid x-api-key, got %d", mixRR.Code)
	}

	// GET /api/api-keys/me succeeds with API key.
	meRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/api-keys/me", "", nil, map[string]string{
		"x-api-key": roSecret,
	})
	if meRR.Code != http.StatusOK {
		t.Fatalf("GET /api/api-keys/me with api key: got %d %s", meRR.Code, meRR.Body.String())
	}
	meBody := decodeMap(t, meRR)
	if meBody["id"] != roID {
		t.Fatalf("expected key id %q, got %v", roID, meBody["id"])
	}

	// All session-only routes reject even "all" API key with 403.
	allHdr := map[string]string{"x-api-key": allSecret}
	for _, ep := range [][2]string{
		{http.MethodGet, "/api/admin/status"},
		{http.MethodGet, "/api/admin/unknown-api"},
		{http.MethodPost, "/api/admin/scan"},
		{http.MethodPost, "/api/auth/change-password"},
		{http.MethodPost, "/api/auth/logout"},
		{http.MethodGet, "/api/sessions"},
		{http.MethodDelete, "/api/sessions"},
		{http.MethodDelete, "/api/sessions/" + allID},
		{http.MethodPost, "/api/sync/stream"},
		{http.MethodGet, "/api/sync/ack"},
		{http.MethodPost, "/api/sync/ack"},
		{http.MethodDelete, "/api/sync/ack"},
		{http.MethodGet, "/api/api-keys"},
		{http.MethodPost, "/api/api-keys"},
		{http.MethodGet, "/api/api-keys/" + allID},
		{http.MethodPatch, "/api/api-keys/" + allID},
		{http.MethodDelete, "/api/api-keys/" + allID},
	} {
		rr := doJSON(t, srv.Handler(), ep[0], ep[1], "", nil, allHdr)
		if rr.Code != http.StatusForbidden {
			t.Errorf("all API key %s %s: expected 403, got %d %s", ep[0], ep[1], rr.Code, rr.Body.String())
		}
	}

	// "all" API key CAN call normal business mutations (e.g. create album).
	albumRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{"albumName": "Key Album"}, allHdr)
	if albumRR.Code != http.StatusCreated {
		t.Fatalf("all API key POST /api/albums: expected 201, got %d %s", albumRR.Code, albumRR.Body.String())
	}

	// Read-only key allows GET, HEAD, and read-only POSTs; rejects write mutations.
	roHdr := map[string]string{"x-api-key": roSecret}
	for _, ep := range [][2]string{
		{http.MethodGet, "/api/users/me"},
		{http.MethodGet, "/api/albums"},
		{http.MethodHead, "/api/albums"},
		{http.MethodPost, "/api/search/metadata"},
		{http.MethodPost, "/api/download/info"},
		{http.MethodPost, "/api/download/archive"},
	} {
		rr := doJSON(t, srv.Handler(), ep[0], ep[1], "", map[string]any{}, roHdr)
		if rr.Code == http.StatusForbidden || rr.Code == http.StatusUnauthorized {
			t.Errorf("ro API key %s %s should not be blocked by auth, got %d %s", ep[0], ep[1], rr.Code, rr.Body.String())
		}
	}
	for _, ep := range [][2]string{
		{http.MethodPost, "/api/assets/bulk-upload-check"},
		{http.MethodPost, "/api/assets"},
		{http.MethodPost, "/api/albums"},
		{http.MethodPatch, "/api/assets"},
		{http.MethodDelete, "/api/assets"},
	} {
		rr := doJSON(t, srv.Handler(), ep[0], ep[1], "", map[string]any{}, roHdr)
		if rr.Code != http.StatusForbidden {
			t.Errorf("ro API key %s %s: expected 403, got %d %s", ep[0], ep[1], rr.Code, rr.Body.String())
		}
	}

	// Upload key additionally allows bulk-upload-check and POST /api/assets, still blocks other writes.
	upHdr := map[string]string{"x-api-key": upSecret}
	checkRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/bulk-upload-check", "", map[string]any{
		"assets": []any{},
	}, upHdr)
	if checkRR.Code != http.StatusOK {
		t.Fatalf("upload API key bulk-upload-check: expected 200, got %d %s", checkRR.Code, checkRR.Body.String())
	}
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.Close()
	upReq := httptest.NewRequest(http.MethodPost, "/api/assets", &mpBuf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upReq.Header.Set("x-api-key", upSecret)
	upRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(upRec, upReq)
	if upRec.Code == http.StatusForbidden || upRec.Code == http.StatusUnauthorized {
		t.Fatalf("upload API key POST /api/assets should pass permission gate, got %d %s", upRec.Code, upRec.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{"albumName": "No"}, upHdr); rr.Code != http.StatusForbidden {
		t.Fatalf("upload API key POST /api/albums: expected 403, got %d", rr.Code)
	}

	// PATCH & DELETE API key.
	patchRR := doJSON(t, srv.Handler(), http.MethodPatch, "/api/api-keys/"+roID, "", map[string]any{
		"name":        "ro-renamed",
		"permissions": []string{"asset.read"},
	}, sessHdr)
	if patchRR.Code != http.StatusOK || decodeMap(t, patchRR)["name"] != "ro-renamed" {
		t.Fatalf("PATCH /api/api-keys/{id}: %d %s", patchRR.Code, patchRR.Body.String())
	}
	delRR := doJSON(t, srv.Handler(), http.MethodDelete, "/api/api-keys/"+roID, "", nil, sessHdr)
	if delRR.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/api-keys/{id}: expected 204, got %d", delRR.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me", "", nil, roHdr); rr.Code != http.StatusUnauthorized {
		t.Fatalf("revoked API key should return 401, got %d", rr.Code)
	}
}

func TestChangePasswordAndInvalidateSessions(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "admin@example.com", "OldPass123!")

	tok1 := loginWithHeaders(t, srv, "admin@example.com", "OldPass123!", nil)
	tok2 := loginWithHeaders(t, srv, "admin@example.com", "OldPass123!", nil)
	hdr1 := map[string]string{"Authorization": "Bearer " + tok1}

	// Wrong current password -> 400.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/change-password", "", map[string]any{
		"password":    "WrongPass!",
		"newPassword": "NewPass1234!",
	}, hdr1); rr.Code != http.StatusBadRequest {
		t.Fatalf("wrong password expected 400, got %d", rr.Code)
	}

	// Short new password -> 400.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/change-password", "", map[string]any{
		"password":    "OldPass123!",
		"newPassword": "short",
	}, hdr1); rr.Code != http.StatusBadRequest {
		t.Fatalf("short new password expected 400, got %d", rr.Code)
	}

	// Valid change with invalidateSessions=true.
	rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/change-password", "", map[string]any{
		"password":           "OldPass123!",
		"newPassword":        "NewPass1234!",
		"invalidateSessions": true,
	}, hdr1)
	if rr.Code != http.StatusOK {
		t.Fatalf("change-password failed: %d %s", rr.Code, rr.Body.String())
	}
	assertKeys(t, "UserAdminResponseDto", decodeMap(t, rr),
		"avatarColor", "clusterGroupId", "createdAt", "deletedAt", "email", "id",
		"isAdmin", "license", "name", "oauthId", "profileChangedAt", "profileImagePath",
		"quotaSizeInBytes", "quotaUsageInBytes", "shouldChangePassword", "status", "storageLabel", "updatedAt",
	)

	// tok1 kept, tok2 revoked.
	if r := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/validateToken", "", nil, hdr1); r.Code != http.StatusOK {
		t.Fatalf("expected current session tok1 kept, got %d", r.Code)
	}
	if r := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/validateToken", "", nil, map[string]string{
		"Authorization": "Bearer " + tok2,
	}); r.Code != http.StatusUnauthorized {
		t.Fatalf("expected other session tok2 invalidated, got %d", r.Code)
	}

	// Old password rejected, new password accepted.
	if r := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "203.0.113.20:1234", map[string]string{
		"email": "admin@example.com", "password": "OldPass123!",
	}, nil); r.Code != http.StatusUnauthorized {
		t.Fatalf("expected old password rejected, got %d", r.Code)
	}
	loginWithHeaders(t, srv, "admin@example.com", "NewPass1234!", nil)
}

func TestFineGrainedP0P3APIKeyPermissions(t *testing.T) {
	srv, _, _, _ := newTestEnv(t, nil)
	h := srv.Handler()
	signUp := doJSON(t, h, http.MethodPost, "/api/auth/admin-sign-up", "127.0.0.1:1", map[string]string{
		"email":    "admin@example.com",
		"name":     "Admin",
		"password": "StrongPassword1!",
	}, nil)
	if signUp.Code != http.StatusCreated {
		t.Fatalf("sign up: %d %s", signUp.Code, signUp.Body.String())
	}
	sessTok := loginWithHeaders(t, srv, "admin@example.com", "StrongPassword1!", nil)
	sessHdr := map[string]string{"Authorization": "Bearer " + sessTok}

	makeKey := func(perms ...string) map[string]string {
		rr := doJSON(t, h, http.MethodPost, "/api/api-keys", "127.0.0.1:1", map[string]any{
			"name":        strings.Join(perms, ","),
			"permissions": perms,
		}, sessHdr)
		if rr.Code != http.StatusCreated {
			t.Fatalf("create key %v: %d %s", perms, rr.Code, rr.Body.String())
		}
		return map[string]string{"x-api-key": decodeMap(t, rr)["secret"].(string)}
	}

	// Any valid API key passes auth inspection routes regardless of permissions.
	folderKey := makeKey("folder.read")
	for _, ep := range []struct {
		method, path string
	}{
		{http.MethodPost, "/api/auth/validateToken"},
		{http.MethodGet, "/api/auth/status"},
		{http.MethodGet, "/api/api-keys/me"},
		{http.MethodGet, "/api/view/folder/unique-paths"},
		{http.MethodGet, "/api/view/folder?path=/"},
	} {
		rr := doJSON(t, h, ep.method, ep.path, "127.0.0.1:1", nil, folderKey)
		if rr.Code != http.StatusOK {
			t.Errorf("folder.read %s %s expected 200, got %d %s", ep.method, ep.path, rr.Code, rr.Body.String())
		}
	}

	// asset.read must NOT access folder.read routes or unrelated P0-P3 routes.
	cases := []struct {
		method string
		path   string
		body   any
		perm   string
		wrong  string
	}{
		{http.MethodGet, "/api/server/about", nil, "server.about", "asset.read"},
		{http.MethodGet, "/api/server/storage", nil, "server.storage", "asset.read"},
		{http.MethodGet, "/api/server/version-check", nil, "server.versionCheck", "asset.read"},
		{http.MethodGet, "/api/server/license", nil, "serverLicense.read", "asset.read"},
		{http.MethodGet, "/api/config", nil, "userConfig.read", "asset.read"},
		{http.MethodGet, "/api/users/me", nil, "user.read", "asset.read"},
		{http.MethodGet, "/api/users/me/preferences", nil, "userPreference.read", "asset.read"},
		{http.MethodGet, "/api/users/me/license", nil, "userLicense.read", "asset.read"},
		{http.MethodGet, "/api/users/missing/profile-image", nil, "userProfileImage.read", "asset.read"},
		{http.MethodGet, "/api/timeline/buckets", nil, "asset.read", "folder.read"},
		{http.MethodGet, "/api/timeline/bucket?timeBucket=2026-01-01", nil, "asset.read", "folder.read"},
		{http.MethodGet, "/api/assets/statistics", nil, "asset.statistics", "asset.read"},
		{http.MethodGet, "/api/assets/missing", nil, "asset.read", "folder.read"},
		{http.MethodGet, "/api/assets/missing/thumbnail", nil, "asset.view", "asset.read"},
		{http.MethodGet, "/api/assets/missing/video/playback", nil, "asset.view", "asset.read"},
		{http.MethodGet, "/api/assets/missing/original", nil, "asset.download", "asset.read"},
		{http.MethodPatch, "/api/assets", map[string]any{"ids": []string{}}, "asset.update", "asset.read"},
		{http.MethodPatch, "/api/assets/missing", map[string]any{}, "asset.update", "asset.read"},
		{http.MethodDelete, "/api/assets", map[string]any{"ids": []string{}}, "asset.delete", "asset.read"},
		{http.MethodPost, "/api/trash/restore", nil, "asset.delete", "asset.read"},
		{http.MethodPost, "/api/trash/restore/assets", map[string]any{"ids": []string{}}, "asset.delete", "asset.read"},
		{http.MethodPost, "/api/trash/empty", nil, "asset.delete", "asset.read"},
		{http.MethodGet, "/api/albums", nil, "album.read", "asset.read"},
		{http.MethodPost, "/api/albums", map[string]any{"albumName": "PermTest"}, "album.create", "album.read"},
		{http.MethodGet, "/api/albums/missing", nil, "album.read", "asset.read"},
		{http.MethodPatch, "/api/albums/missing", map[string]any{"albumName": "X"}, "album.update", "album.read"},
		{http.MethodDelete, "/api/albums/missing", nil, "album.delete", "album.read"},
		{http.MethodPut, "/api/albums/missing/assets", map[string]any{"ids": []string{}}, "albumAsset.create", "album.read"},
		{http.MethodDelete, "/api/albums/missing/assets", map[string]any{"ids": []string{}}, "albumAsset.delete", "album.read"},
		{http.MethodGet, "/api/tags", nil, "tag.read", "asset.read"},
		{http.MethodGet, "/api/tags/missing", nil, "tag.read", "asset.read"},
		{http.MethodPost, "/api/tags/assets/search", map[string]any{"assetIds": []string{"x"}}, "tag.read", "asset.read"},
		{http.MethodPost, "/api/download/info", map[string]any{"assetIds": []string{"x"}}, "asset.download", "asset.read"},
		{http.MethodPost, "/api/download/archive", map[string]any{"assetIds": []string{"x"}}, "asset.download", "asset.read"},
		{http.MethodPost, "/api/search/metadata", map[string]any{}, "asset.read", "folder.read"},
		{http.MethodGet, "/api/search/suggestions?type=city", nil, "asset.read", "folder.read"},
		{http.MethodGet, "/api/view/folder/unique-paths", nil, "folder.read", "asset.read"},
		{http.MethodGet, "/api/view/folder?path=/", nil, "folder.read", "asset.read"},
		{http.MethodGet, "/api/memories", nil, "memory.read", "asset.read"},
		{http.MethodGet, "/api/memories/statistics", nil, "memory.statistics", "memory.read"},
		{http.MethodGet, "/api/memories/missing", nil, "memory.read", "asset.read"},
		{http.MethodGet, "/api/partners", nil, "partner.read", "asset.read"},
		{http.MethodGet, "/api/notifications", nil, "notification.read", "asset.read"},
	}

	keys := map[string]map[string]string{
		"folder.read": folderKey,
	}
	getKey := func(p string) map[string]string {
		if k, ok := keys[p]; ok {
			return k
		}
		k := makeKey(p)
		keys[p] = k
		return k
	}

	for _, tc := range cases {
		wrongRR := doJSON(t, h, tc.method, tc.path, "127.0.0.1:1", tc.body, getKey(tc.wrong))
		if wrongRR.Code != http.StatusForbidden {
			t.Errorf("wrong perm %q on %s %s: expected 403, got %d %s", tc.wrong, tc.method, tc.path, wrongRR.Code, wrongRR.Body.String())
		}
		okRR := doJSON(t, h, tc.method, tc.path, "127.0.0.1:1", tc.body, getKey(tc.perm))
		if okRR.Code == http.StatusUnauthorized || okRR.Code == http.StatusForbidden {
			t.Errorf("minimal perm %q on %s %s: rejected with %d %s", tc.perm, tc.method, tc.path, okRR.Code, okRR.Body.String())
		}
	}
}
