package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
)

func TestLegacyUsersOnboardedMigrationBackfill(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open legacy sqlite: %v", err)
	}
	legacySchema := `
CREATE TABLE users (
	id TEXT PRIMARY KEY,
	email TEXT NOT NULL UNIQUE COLLATE NOCASE,
	name TEXT NOT NULL DEFAULT '',
	password_hash TEXT NOT NULL,
	is_admin INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE sessions (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	token_hash TEXT NOT NULL UNIQUE,
	device_name TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	last_used_at TEXT NOT NULL
);
INSERT INTO users (id, email, name, password_hash, is_admin, created_at, updated_at)
VALUES ('legacy-user-1', 'old@example.com', 'Old', 'hash', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
`
	if _, err := rawDB.Exec(legacySchema); err != nil {
		_ = rawDB.Close()
		t.Fatalf("seed legacy schema: %v", err)
	}
	_ = rawDB.Close()

	store, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("db.Open migrate legacy: %v", err)
	}
	defer store.Close()

	// Historical user row must be backfilled to is_onboarded = true.
	u, err := store.GetUserByID(context.Background(), "legacy-user-1")
	if err != nil {
		t.Fatalf("get legacy user: %v", err)
	}
	if !u.IsOnboarded {
		t.Fatalf("expected legacy user backfilled to is_onboarded=true")
	}

	// Newly created user after migration must default to is_onboarded = false.
	u2, err := store.CreateUser(context.Background(), "new@example.com", "New", "hash", false)
	if err != nil {
		t.Fatalf("create new user: %v", err)
	}
	if u2.IsOnboarded {
		t.Fatalf("expected new user to default to is_onboarded=false")
	}

	// Explicitly clearing legacy user to false and re-running Migrate must NOT backfill again.
	if err := store.SetUserOnboarded(context.Background(), u.ID, false); err != nil {
		t.Fatalf("clear legacy user onboarded: %v", err)
	}
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("re-migrate: %v", err)
	}
	uReloaded, err := store.GetUserByID(context.Background(), u.ID)
	if err != nil {
		t.Fatalf("reload legacy user: %v", err)
	}
	if uReloaded.IsOnboarded {
		t.Fatalf("re-migration must not overwrite is_onboarded=false back to true")
	}
}

func TestSessionPatchRemoteSyncReset(t *testing.T) {
	srv, store, _, now := newTestEnv(t, nil)
	admin := seedAdmin(t, store, "admin@example.com", "Pass1234!")
	other := seedRegularUser(t, store, "other@example.com", "Pass1234!")

	tok := loginWithHeaders(t, srv, admin.Email, "Pass1234!", nil)
	otherTok := loginWithHeaders(t, srv, other.Email, "Pass1234!", nil)
	hdr := map[string]string{"Authorization": "Bearer " + tok}
	otherHdr := map[string]string{"Authorization": "Bearer " + otherTok}

	// Grab session IDs.
	listRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/sessions", "", nil, hdr)
	var sessions []map[string]any
	if err := json.Unmarshal(listRR.Body.Bytes(), &sessions); err != nil || len(sessions) != 1 {
		t.Fatalf("list sessions: %d %s", listRR.Code, listRR.Body.String())
	}
	sessID := sessions[0]["id"].(string)
	if sessions[0]["isPendingSyncReset"] != false {
		t.Fatalf("expected initial isPendingSyncReset=false, got %v", sessions[0]["isPendingSyncReset"])
	}

	otherListRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/sessions", "", nil, otherHdr)
	var otherSessions []map[string]any
	if err := json.Unmarshal(otherListRR.Body.Bytes(), &otherSessions); err != nil || len(otherSessions) != 1 {
		t.Fatalf("list other sessions: %d %s", otherListRR.Code, otherListRR.Body.String())
	}
	otherSessID := otherSessions[0]["id"].(string)

	// API key with "all" must be rejected with 403.
	keyRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "", map[string]any{
		"name": "all", "permissions": []string{"all"},
	}, hdr)
	allKey := decodeMap(t, keyRR)["secret"].(string)
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/sessions/"+sessID, "", map[string]any{
		"isPendingSyncReset": true,
	}, map[string]string{"x-api-key": allKey}); rr.Code != http.StatusForbidden {
		t.Fatalf("API key PATCH /api/sessions/{id} expected 403, got %d", rr.Code)
	}

	// Ownership check and 404.
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/sessions/"+otherSessID, "", map[string]any{
		"isPendingSyncReset": true,
	}, hdr); rr.Code != http.StatusNotFound {
		t.Fatalf("other user session PATCH expected 404, got %d", rr.Code)
	}

	// Seed an asset so sync stream has real data.
	asset := seedStackAsset(t, store, admin.ID, "a.jpg", "2026-12-01T00:00:00Z", "timeline", "")

	// Initial sync + ack.
	if ackRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{
		"acks": []string{"AssetV2:" + strconv.FormatInt(asset.SyncSeq, 10)},
	}, hdr); ackRR.Code != http.StatusNoContent {
		t.Fatalf("ack failed: %d %s", ackRR.Code, ackRR.Body.String())
	}

	// Incremental stream without pending reset yields no SyncResetV1 and no AssetV2.
	incRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"reset": false,
		"types": []string{"AssetsV2"},
	}, hdr)
	if incRR.Code != http.StatusOK || strings.Contains(incRR.Body.String(), "SyncResetV1") || strings.Contains(incRR.Body.String(), "AssetV2") {
		t.Fatalf("expected empty incremental sync, got %d %s", incRR.Code, incRR.Body.String())
	}

	// PATCH session to mark isPendingSyncReset=true and confirm updatedAt refreshes.
	*now = now.Add(time.Minute)
	prevUpdatedT, _ := time.Parse(time.RFC3339Nano, sessions[0]["updatedAt"].(string))
	patchRR := doJSON(t, srv.Handler(), http.MethodPatch, "/api/sessions/"+sessID, "", map[string]any{
		"isPendingSyncReset": true,
	}, hdr)
	if patchRR.Code != http.StatusOK {
		t.Fatalf("PATCH /api/sessions/{id} expected 200, got %d %s", patchRR.Code, patchRR.Body.String())
	}
	patched := decodeMap(t, patchRR)
	assertKeys(t, "SessionResponseDto", patched, "id", "createdAt", "updatedAt", "current", "deviceType", "deviceOS", "appVersion", "isPendingSyncReset")
	newUpdatedT, err := time.Parse(time.RFC3339Nano, patched["updatedAt"].(string))
	if patched["isPendingSyncReset"] != true || err != nil || !newUpdatedT.After(prevUpdatedT) {
		t.Fatalf("unexpected patched session: %+v (prevUpdated=%s err=%v)", patched, prevUpdatedT, err)
	}

	// GET /api/sessions exposes real isPendingSyncReset=true.
	listRR2 := doJSON(t, srv.Handler(), http.MethodGet, "/api/sessions", "", nil, hdr)
	var sessions2 []map[string]any
	_ = json.Unmarshal(listRR2.Body.Bytes(), &sessions2)
	if len(sessions2) != 1 || sessions2[0]["isPendingSyncReset"] != true {
		t.Fatalf("expected GET /api/sessions to show isPendingSyncReset=true, got %+v", sessions2)
	}

	// Next POST /api/sync/stream with reset=false clears sync_acks, resets flag, emits SyncResetV1 + AssetV2.
	resetRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"reset": false,
		"types": []string{"AssetsV2"},
	}, hdr)
	body := resetRR.Body.String()
	if resetRR.Code != http.StatusOK || !strings.Contains(body, `"type":"SyncResetV1"`) || !strings.Contains(body, `"type":"AssetV2"`) {
		t.Fatalf("expected SyncResetV1 and AssetV2 on remote reset stream, got %d %s", resetRR.Code, body)
	}
	if strings.Index(body, `"type":"SyncResetV1"`) > strings.Index(body, `"type":"AssetV2"`) {
		t.Fatalf("SyncResetV1 must precede AssetV2: %s", body)
	}

	// Flag is automatically cleared to false and sync_acks emptied.
	listRR3 := doJSON(t, srv.Handler(), http.MethodGet, "/api/sessions", "", nil, hdr)
	var sessions3 []map[string]any
	_ = json.Unmarshal(listRR3.Body.Bytes(), &sessions3)
	if len(sessions3) != 1 || sessions3[0]["isPendingSyncReset"] != false {
		t.Fatalf("expected isPendingSyncReset auto-reset to false, got %+v", sessions3)
	}
	acks, err := store.GetSyncAcks(context.Background(), sessID)
	if err != nil || len(acks) != 0 {
		t.Fatalf("expected sync_acks cleared after remote reset, got %+v err=%v", acks, err)
	}
}

func TestAPIKeyRotateInPlace(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	admin := seedAdmin(t, store, "admin@example.com", "Pass1234!")
	other := seedRegularUser(t, store, "other@example.com", "Pass1234!")

	hdr := map[string]string{"Authorization": "Bearer " + loginWithHeaders(t, srv, admin.Email, "Pass1234!", nil)}
	otherHdr := map[string]string{"Authorization": "Bearer " + loginWithHeaders(t, srv, other.Email, "Pass1234!", nil)}

	// Create key.
	createRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "", map[string]any{
		"name":        "automation",
		"permissions": []string{"asset.read", "album.read"},
	}, hdr)
	if createRR.Code != http.StatusCreated {
		t.Fatalf("create key: %d %s", createRR.Code, createRR.Body.String())
	}
	created := decodeMap(t, createRR)
	keyID := created["id"].(string)
	oldSecret := created["secret"].(string)
	createdAt := created["createdAt"].(string)
	oldUpdatedAt := created["updatedAt"].(string)

	// API key calling rotate (even "all") -> 403.
	allRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "", map[string]any{
		"name": "all", "permissions": []string{"all"},
	}, hdr)
	allSecret := decodeMap(t, allRR)["secret"].(string)
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys/"+keyID+"/rotate", "", nil, map[string]string{"x-api-key": allSecret}); rr.Code != http.StatusForbidden {
		t.Fatalf("api key rotate expected 403, got %d", rr.Code)
	}

	// Other user or unknown key -> 404.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys/"+keyID+"/rotate", "", nil, otherHdr); rr.Code != http.StatusNotFound {
		t.Fatalf("other user rotate expected 404, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys/00000000-0000-4000-8000-000000000000/rotate", "", nil, hdr); rr.Code != http.StatusNotFound {
		t.Fatalf("missing key rotate expected 404, got %d", rr.Code)
	}

	// Rotate key in place.
	rotRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys/"+keyID+"/rotate", "", nil, hdr)
	if rotRR.Code != http.StatusCreated {
		t.Fatalf("rotate expected 201, got %d %s", rotRR.Code, rotRR.Body.String())
	}
	rotated := decodeMap(t, rotRR)
	assertKeys(t, "ApiKeyCreateResponseDto", rotated, "apiKey", "createdAt", "id", "name", "permissions", "secret", "updatedAt")
	newSecret := rotated["secret"].(string)
	if rotated["id"] != keyID || rotated["name"] != "automation" || rotated["createdAt"] != createdAt {
		t.Fatalf("rotate did not preserve metadata: %+v", rotated)
	}
	oldUpdatedT, _ := time.Parse(time.RFC3339Nano, oldUpdatedAt)
	newUpdatedT, err := time.Parse(time.RFC3339Nano, rotated["updatedAt"].(string))
	if err != nil || !newUpdatedT.After(oldUpdatedT) {
		t.Fatalf("expected updatedAt to advance: old=%s new=%s err=%v", oldUpdatedAt, rotated["updatedAt"], err)
	}
	if newSecret == "" || newSecret == oldSecret {
		t.Fatalf("expected distinct new secret")
	}

	// Old secret immediately invalid (401); new secret works with original permissions.
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/albums", "", nil, map[string]string{"x-api-key": oldSecret}); rr.Code != http.StatusUnauthorized {
		t.Fatalf("old secret expected 401, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/albums", "", nil, map[string]string{"x-api-key": newSecret}); rr.Code != http.StatusOK {
		t.Fatalf("new secret GET /api/albums expected 200, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{"albumName": "No"}, map[string]string{"x-api-key": newSecret}); rr.Code != http.StatusForbidden {
		t.Fatalf("new secret POST /api/albums expected 403, got %d", rr.Code)
	}

	// List/get endpoints never leak secret.
	getRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/api-keys/"+keyID, "", nil, hdr)
	if strings.Contains(getRR.Body.String(), newSecret) {
		t.Fatalf("GET /api/api-keys/{id} leaked rotated secret")
	}
}

func TestOnboardingAndConfigDefaults(t *testing.T) {
	srv, _, _, _ := newTestEnv(t, func(cfg *config.Config) {
		cfg.ExternalDomain = "https://photos.example.com"
		cfg.TrashDays = 7
		cfg.Map = config.MapConfig{
			Enabled:    true,
			LightStyle: "https://tiles.example.com/light",
			DarkStyle:  "https://tiles.example.com/dark",
		}
	})

	// Sign up fresh admin -> isInitialized=true, isOnboarded=false everywhere.
	suRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/admin-sign-up", "203.0.113.10:1234", map[string]any{
		"email": "onboard@example.com", "name": "Onboard", "password": "StrongPassword1!",
	}, nil)
	if suRR.Code != http.StatusCreated {
		t.Fatalf("admin-sign-up: %d %s", suRR.Code, suRR.Body.String())
	}

	cfg0 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/server/config", "", nil, nil))
	if cfg0["isInitialized"] != true || cfg0["isOnboarded"] != false {
		t.Fatalf("expected initialized=true onboarded=false, got %+v", cfg0)
	}

	loginRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "203.0.113.10:1234", map[string]string{
		"email": "onboard@example.com", "password": "StrongPassword1!",
	}, nil)
	loginBody := decodeMap(t, loginRR)
	if loginBody["isOnboarded"] != false {
		t.Fatalf("expected login isOnboarded=false, got %v", loginBody["isOnboarded"])
	}
	hdr := map[string]string{"Authorization": "Bearer " + loginBody["accessToken"].(string)}

	// Validation: missing isOnboarded returns 400.
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/users/me/onboarding", "", map[string]any{}, hdr); rr.Code != http.StatusBadRequest {
		t.Fatalf("missing isOnboarded expected 400, got %d", rr.Code)
	}

	// GET -> false, PUT true -> true, login & server/config follow.
	if m := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me/onboarding", "", nil, hdr)); m["isOnboarded"] != false {
		t.Fatalf("GET onboarding expected false, got %+v", m)
	}
	putRR := doJSON(t, srv.Handler(), http.MethodPut, "/api/users/me/onboarding", "", map[string]any{"isOnboarded": true}, hdr)
	if putRR.Code != http.StatusOK || decodeMap(t, putRR)["isOnboarded"] != true {
		t.Fatalf("PUT onboarding expected 200 true, got %d %s", putRR.Code, putRR.Body.String())
	}
	if cfg1 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/server/config", "", nil, nil)); cfg1["isOnboarded"] != true {
		t.Fatalf("expected server/config isOnboarded=true, got %+v", cfg1)
	}
	login2 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "203.0.113.10:1234", map[string]string{
		"email": "onboard@example.com", "password": "StrongPassword1!",
	}, nil))
	if login2["isOnboarded"] != true {
		t.Fatalf("expected login2 isOnboarded=true, got %v", login2["isOnboarded"])
	}

	// DELETE resets isOnboarded back to false while isInitialized stays true.
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/users/me/onboarding", "", nil, hdr); rr.Code != http.StatusNoContent {
		t.Fatalf("DELETE onboarding expected 204, got %d", rr.Code)
	}
	if cfg2 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/server/config", "", nil, nil)); cfg2["isInitialized"] != true || cfg2["isOnboarded"] != false {
		t.Fatalf("expected server/config initialized=true onboarded=false after DELETE, got %+v", cfg2)
	}

	// Permission binding checks for onboarding and /api/config/defaults.
	makeKey := func(perms ...string) map[string]string {
		rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "", map[string]any{
			"name": strings.Join(perms, ","), "permissions": perms,
		}, hdr)
		return map[string]string{"x-api-key": decodeMap(t, rr)["secret"].(string)}
	}
	readKey := makeKey("userOnboarding.read")
	updKey := makeKey("userOnboarding.update")
	delKey := makeKey("userOnboarding.delete")
	cfgReadKey := makeKey("userConfig.read")

	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me/onboarding", "", nil, readKey); rr.Code != http.StatusOK {
		t.Fatalf("read key GET onboarding expected 200, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/users/me/onboarding", "", map[string]any{"isOnboarded": true}, readKey); rr.Code != http.StatusForbidden {
		t.Fatalf("read key PUT onboarding expected 403, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/users/me/onboarding", "", nil, updKey); rr.Code != http.StatusForbidden {
		t.Fatalf("update key DELETE onboarding expected 403, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/users/me/onboarding", "", map[string]any{"isOnboarded": true}, updKey); rr.Code != http.StatusOK {
		t.Fatalf("update key PUT onboarding expected 200, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/users/me/onboarding", "", nil, delKey); rr.Code != http.StatusNoContent {
		t.Fatalf("delete key DELETE onboarding expected 204, got %d", rr.Code)
	}

	// /api/public/config/defaults is public and strictly static (no runtime map config leaked).
	pubDefRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/public/config/defaults", "", nil, nil)
	if pubDefRR.Code != http.StatusOK {
		t.Fatalf("public config defaults expected 200, got %d", pubDefRR.Code)
	}
	if strings.Contains(pubDefRR.Body.String(), "tiles.example.com") {
		t.Fatalf("public config defaults leaked runtime map style: %s", pubDefRR.Body.String())
	}
	pubDef := decodeMap(t, pubDefRR)
	if pubDef["map"].(map[string]any)["enabled"] != false || pubDef["passwordLogin"].(map[string]any)["enabled"] != true {
		t.Fatalf("unexpected public config defaults: %+v", pubDef)
	}

	// /api/config/defaults requires userConfig.read and is strictly static.
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/config/defaults", "", nil, nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauth config defaults expected 401, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/config/defaults", "", nil, readKey); rr.Code != http.StatusForbidden {
		t.Fatalf("wrong-perm config defaults expected 403, got %d", rr.Code)
	}
	usrDefRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/config/defaults", "", nil, cfgReadKey)
	if usrDefRR.Code != http.StatusOK {
		t.Fatalf("config defaults expected 200, got %d", usrDefRR.Code)
	}
	if strings.Contains(usrDefRR.Body.String(), "photos.example.com") || strings.Contains(usrDefRR.Body.String(), "tiles.example.com") {
		t.Fatalf("user config defaults leaked runtime config: %s", usrDefRR.Body.String())
	}
	usrDef := decodeMap(t, usrDefRR)
	if usrDef["server"].(map[string]any)["externalDomain"] != "" ||
		usrDef["trash"].(map[string]any)["days"] != float64(30) ||
		usrDef["map"].(map[string]any)["enabled"] != false ||
		usrDef["reverseGeocoding"].(map[string]any)["enabled"] != true {
		t.Fatalf("unexpected user config defaults: %+v", usrDef)
	}
}
