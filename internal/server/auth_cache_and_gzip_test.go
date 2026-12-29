package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/db"
)

func gunzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer gr.Close()
	out, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("read gzip body: %v", err)
	}
	return out
}

func TestAuthCacheHitTTLAndPinExpiry(t *testing.T) {
	srv, store, _, now := newTestEnv(t, nil)
	user := seedAdmin(t, store, "cache@example.com", "Pass1234!")
	loginRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "127.0.0.1:1234", map[string]string{
		"email": "cache@example.com", "password": "Pass1234!",
	}, nil)
	if loginRR.Code != http.StatusCreated {
		t.Fatalf("login: %d %s", loginRR.Code, loginRR.Body.String())
	}
	tok := decodeMap(t, loginRR)["accessToken"].(string)
	auth := map[string]string{"Authorization": "Bearer " + tok}

	// Prime cache with GET /api/users/me.
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me", "", nil, auth); rr.Code != http.StatusOK {
		t.Fatalf("me1: %d", rr.Code)
	}

	// Mutate DB directly behind cache's back; within 30s TTL the cached name is still returned.
	if _, err := store.DB().Exec(`UPDATE users SET name = 'DirectDB' WHERE id = ?`, user.ID); err != nil {
		t.Fatal(err)
	}
	meCached := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me", "", nil, auth))
	if meCached["name"] != "Admin" {
		t.Fatalf("expected cached name 'Admin' within TTL, got %v", meCached["name"])
	}

	// Set a short pin expiry (10s from now) directly in cache and verify expiry is evaluated against s.now(), never cached.
	sessHash := db.HashToken(tok)
	sess, u, gen, ok := srv.authCache.getSession(sessHash)
	if !ok {
		t.Fatalf("expected session in cache")
	}
	sess.PinExpiresAt = now.Add(10 * time.Second).Format(time.RFC3339Nano)
	srv.authCache.putSession(sessHash, sess, u, gen)

	st1 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth))
	if st1["isElevated"] != true {
		t.Fatalf("expected elevated before pin expiry, got %v", st1)
	}

	// Advance 15s: still inside 30s cache TTL, but past 10s PinExpiresAt.
	*now = now.Add(15 * time.Second)
	st2 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth))
	if st2["isElevated"] != false {
		t.Fatalf("expected non-elevated immediately after pin expiry even with cache hit, got %v", st2)
	}

	// Advance past 30s TTL total: cache refreshes from DB and sees 'DirectDB'.
	*now = now.Add(20 * time.Second)
	meFresh := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me", "", nil, auth))
	if meFresh["name"] != "DirectDB" {
		t.Fatalf("expected refreshed name 'DirectDB' after TTL, got %v", meFresh["name"])
	}
}

func TestAuthCacheWriteThroughInvalidation(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	_ = seedAdmin(t, store, "wt@example.com", "Pass1234!")

	login := func() (string, string) {
		rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "127.0.0.1:1234", map[string]string{
			"email": "wt@example.com", "password": "Pass1234!",
		}, nil)
		if rr.Code != http.StatusCreated {
			t.Fatalf("login: %d %s", rr.Code, rr.Body.String())
		}
		tok := decodeMap(t, rr)["accessToken"].(string)
		sess, _, err := store.LookupSession(context.Background(), db.HashToken(tok))
		if err != nil {
			t.Fatal(err)
		}
		return tok, sess.ID
	}

	tok1, _ := login()
	tok2, sid2 := login()
	tok3, _ := login()
	auth1 := map[string]string{"Authorization": "Bearer " + tok1}
	auth2 := map[string]string{"Authorization": "Bearer " + tok2}
	auth3 := map[string]string{"Authorization": "Bearer " + tok3}

	// Warm all three sessions into authCache.
	for _, a := range []map[string]string{auth1, auth2, auth3} {
		if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, a); rr.Code != http.StatusOK {
			t.Fatalf("warm status: %d", rr.Code)
		}
	}

	// Setup PIN invalidates cached user so auth/status reflects pinCode=true immediately.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/pin-code", "", map[string]string{"pinCode": "123456"}, auth1); rr.Code != http.StatusNoContent {
		t.Fatalf("setup pin: %d %s", rr.Code, rr.Body.String())
	}
	if st := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth2)); st["pinCode"] != true {
		t.Fatalf("expected pinCode=true immediately after setup, got %v", st)
	}

	// Unlock tok1 and tok2 -> immediately elevated.
	for _, a := range []map[string]string{auth1, auth2} {
		if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", "", map[string]string{"pinCode": "123456"}, a); rr.Code != http.StatusNoContent {
			t.Fatalf("unlock: %d %s", rr.Code, rr.Body.String())
		}
		if st := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, a)); st["isElevated"] != true {
			t.Fatalf("expected elevated after unlock, got %v", st)
		}
	}

	// Lock session2 via /api/sessions/{id}/lock -> immediately non-elevated.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sessions/"+sid2+"/lock", "", nil, auth1); rr.Code != http.StatusNoContent {
		t.Fatalf("lock sid2: %d %s", rr.Code, rr.Body.String())
	}
	if st := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth2)); st["isElevated"] != false {
		t.Fatalf("expected sid2 locked immediately, got %v", st)
	}

	// Lock own session via /api/auth/session/lock -> immediately non-elevated.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/lock", "", nil, auth1); rr.Code != http.StatusNoContent {
		t.Fatalf("lock self: %d %s", rr.Code, rr.Body.String())
	}
	if st := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth1)); st["isElevated"] != false {
		t.Fatalf("expected self locked immediately, got %v", st)
	}

	// Re-unlock tok2, then change PIN from tok1 -> tok2 loses elevation immediately.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", "", map[string]string{"pinCode": "123456"}, auth2); rr.Code != http.StatusNoContent {
		t.Fatalf("re-unlock tok2: %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/auth/pin-code", "", map[string]string{"pinCode": "123456", "newPinCode": "654321"}, auth1); rr.Code != http.StatusNoContent {
		t.Fatalf("change pin: %d %s", rr.Code, rr.Body.String())
	}
	if st := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth2)); st["isElevated"] != false {
		t.Fatalf("expected tok2 de-elevated immediately after PIN change, got %v", st)
	}

	// Reset PIN -> pinCode=false immediately.
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/auth/pin-code", "", map[string]string{"pinCode": "654321"}, auth1); rr.Code != http.StatusNoContent {
		t.Fatalf("reset pin: %d %s", rr.Code, rr.Body.String())
	}
	if st := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth2)); st["pinCode"] != false {
		t.Fatalf("expected pinCode=false immediately after reset, got %v", st)
	}

	// Profile updates (PATCH /api/users/me, onboarding, preferences) invalidate cache immediately.
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/users/me", "", map[string]string{"name": "Renamed"}, auth1); rr.Code != http.StatusOK {
		t.Fatalf("patch me: %d %s", rr.Code, rr.Body.String())
	}
	if me := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me", "", nil, auth2)); me["name"] != "Renamed" {
		t.Fatalf("expected updated name 'Renamed' immediately, got %v", me["name"])
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/users/me/onboarding", "", map[string]bool{"isOnboarded": true}, auth1); rr.Code != http.StatusOK {
		t.Fatalf("put onboarding: %d", rr.Code)
	}
	if ob := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me/onboarding", "", nil, auth2)); ob["isOnboarded"] != true {
		t.Fatalf("expected isOnboarded=true immediately, got %v", ob)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/users/me/onboarding", "", nil, auth1); rr.Code != http.StatusNoContent {
		t.Fatalf("delete onboarding: %d", rr.Code)
	}
	if ob := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me/onboarding", "", nil, auth2)); ob["isOnboarded"] != false {
		t.Fatalf("expected isOnboarded=false immediately, got %v", ob)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/users/me/preferences", "", map[string]any{
		"memories": map[string]any{"enabled": false},
	}, auth1); rr.Code != http.StatusOK {
		t.Fatalf("patch prefs: %d %s", rr.Code, rr.Body.String())
	}
	prefs := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me/preferences", "", nil, auth2))
	if mem, _ := prefs["memories"].(map[string]any); mem["enabled"] != false {
		t.Fatalf("expected updated preferences immediately, got %v", prefs)
	}
	// Upload and delete profile image invalidate cached user profileImagePath immediately.
	upProfRR := doMultipartProfileImage(t, srv.Handler(), "file", "avatar.png", makeTinyPNG(t), auth1)
	if upProfRR.Code != http.StatusCreated {
		t.Fatalf("upload profile image: %d %s", upProfRR.Code, upProfRR.Body.String())
	}
	if me := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me", "", nil, auth2)); me["profileImagePath"] == "" || me["profileImagePath"] == nil {
		t.Fatalf("expected profileImagePath populated immediately after upload, got %v", me["profileImagePath"])
	}
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/users/profile-image", "", nil, auth1); rr.Code != http.StatusNoContent {
		t.Fatalf("delete profile image: %d %s", rr.Code, rr.Body.String())
	}
	if me := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me", "", nil, auth2)); me["profileImagePath"] != "" && me["profileImagePath"] != nil {
		t.Fatalf("expected profileImagePath cleared immediately after delete, got %v", me["profileImagePath"])
	}

	// API Key create, update, rotate, delete invalidate cache immediately.
	createKeyRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "", map[string]any{
		"name":        "k1",
		"permissions": []string{"asset.read"},
	}, auth1)
	if createKeyRR.Code != http.StatusCreated {
		t.Fatalf("create key: %d %s", createKeyRR.Code, createKeyRR.Body.String())
	}
	createdKey := decodeMap(t, createKeyRR)
	keyID := createdKey["id"].(string)
	secret1 := createdKey["secret"].(string)
	// Warm API key cache.
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/api-keys/me", "", nil, map[string]string{"x-api-key": secret1}); rr.Code != http.StatusOK {
		t.Fatalf("warm api key: %d", rr.Code)
	}
	// Update permissions to deny tag.create (or grant stack.read -> verify changed).
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/api-keys/"+keyID, "", map[string]any{
		"permissions": []string{"stack.read"},
	}, auth1); rr.Code != http.StatusOK {
		t.Fatalf("update key: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/stacks", "", nil, map[string]string{"x-api-key": secret1}); rr.Code != http.StatusOK {
		t.Fatalf("expected updated permission stack.read to apply immediately, got %d", rr.Code)
	}
	// Remove stack.read -> immediately 403.
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/api-keys/"+keyID, "", map[string]any{
		"permissions": []string{"asset.read"},
	}, auth1); rr.Code != http.StatusOK {
		t.Fatalf("downgrade key: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/stacks", "", nil, map[string]string{"x-api-key": secret1}); rr.Code != http.StatusForbidden {
		t.Fatalf("expected downgraded key rejected with 403 immediately, got %d", rr.Code)
	}
	// Rotate -> old secret immediately 401, new secret 200.
	rotRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys/"+keyID+"/rotate", "", nil, auth1)
	if rotRR.Code != http.StatusCreated {
		t.Fatalf("rotate key: %d %s", rotRR.Code, rotRR.Body.String())
	}
	secret2 := decodeMap(t, rotRR)["secret"].(string)
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/api-keys/me", "", nil, map[string]string{"x-api-key": secret1}); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected old secret 401 immediately after rotate, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/api-keys/me", "", nil, map[string]string{"x-api-key": secret2}); rr.Code != http.StatusOK {
		t.Fatalf("expected rotated secret 200, got %d", rr.Code)
	}
	// Delete -> immediately 401.
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/api-keys/"+keyID, "", nil, auth1); rr.Code != http.StatusNoContent {
		t.Fatalf("delete key: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/api-keys/me", "", nil, map[string]string{"x-api-key": secret2}); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected deleted key 401 immediately, got %d", rr.Code)
	}

	// Session revocation paths: logout, delete session, change-password invalidateSessions, delete other sessions.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/logout", "", nil, auth3); rr.Code != http.StatusOK {
		t.Fatalf("logout tok3: %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth3); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected logged-out tok3 401 immediately, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/sessions/"+sid2, "", nil, auth1); rr.Code != http.StatusNoContent {
		t.Fatalf("delete sid2: %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth2); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected deleted sid2 401 immediately, got %d", rr.Code)
	}

	// Delete other sessions (DELETE /api/sessions) invalidates them immediately.
	tok5, _ := login()
	auth5 := map[string]string{"Authorization": "Bearer " + tok5}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth5); rr.Code != http.StatusOK {
		t.Fatalf("warm tok5: %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/sessions", "", nil, auth1); rr.Code != http.StatusNoContent {
		t.Fatalf("delete other sessions: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth5); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected tok5 invalidated immediately after DELETE /api/sessions, got %d", rr.Code)
	}

	tok4, _ := login()
	auth4 := map[string]string{"Authorization": "Bearer " + tok4}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth4); rr.Code != http.StatusOK {
		t.Fatalf("warm tok4: %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/change-password", "", map[string]any{
		"password":           "Pass1234!",
		"newPassword":        "NewPass5678!",
		"invalidateSessions": true,
	}, auth1); rr.Code != http.StatusOK {
		t.Fatalf("change password: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth4); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected tok4 invalidated immediately after change-password, got %d", rr.Code)
	}

	// Stale generation fill is dropped.
	staleHash := "stale-hash"
	_, _, staleGen, _ := srv.authCache.getSession(staleHash)
	srv.authCache.invalidateSession("other")
	srv.authCache.putSession(staleHash, db.Session{ID: "s-stale"}, db.User{ID: "u1"}, staleGen)
	if _, _, _, ok := srv.authCache.getSession(staleHash); ok {
		t.Fatalf("expected stale cache fill to be dropped after invalidation")
	}
}

func TestAuthTouchAndPinElevationThrottling(t *testing.T) {
	srv, store, _, now := newTestEnv(t, nil)
	user := seedAdmin(t, store, "throttle@example.com", "Pass1234!")
	sess, err := store.CreateSession(context.Background(), user.ID, db.HashToken("tok-th"), "test")
	if err != nil {
		t.Fatal(err)
	}
	stale := now.Add(-5 * time.Minute).Format(time.RFC3339Nano)
	expSoon := now.Add(10 * time.Minute).Format(time.RFC3339Nano)
	if _, err := store.DB().Exec(`UPDATE sessions SET last_used_at = ?, pin_expires_at = ? WHERE id = ?`, stale, expSoon, sess.ID); err != nil {
		t.Fatal(err)
	}

	// Concurrently fire 16 requests; touchSession gate should allow exactly one write within the minute.
	var wg sync.WaitGroup
	errs := make(chan int, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/validateToken", "", nil, map[string]string{
				"Authorization": "Bearer tok-th",
			})
			if rr.Code != http.StatusOK {
				errs <- rr.Code
			}
		}()
	}
	wg.Wait()
	close(errs)
	for code := range errs {
		t.Fatalf("unexpected concurrent validateToken status %d", code)
	}

	var countTouch int
	for i := 0; i < 10; i++ {
		ok, _ := srv.authCache.shouldTouchSession(sess.ID, stale, *now)
		if ok {
			countTouch++
		}
	}
	if countTouch != 0 {
		t.Fatalf("expected zero additional touch permits within 1m, got %d", countTouch)
	}

	// Concurrent touchPinElevation permits only 1 write per minute.
	var pinPermits int
	var mu sync.Mutex
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _ := srv.authCache.shouldTouchPinElevation(sess.ID, *now); ok {
				mu.Lock()
				pinPermits++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if pinPermits != 1 {
		t.Fatalf("expected exactly 1 pin elevation touch permit per minute, got %d", pinPermits)
	}

	// After 1 minute, another permit is allowed.
	*now = now.Add(time.Minute)
	if ok, _ := srv.authCache.shouldTouchPinElevation(sess.ID, *now); !ok {
		t.Fatalf("expected pin elevation touch allowed after 1 minute")
	}
}

func TestGetAssetMediaInfoAndThumbVerCacheControl(t *testing.T) {
	srv, store, cfg, _ := newTestEnv(t, nil)
	user := seedAdmin(t, store, "media@example.com", "Pass1234!")
	loginRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "127.0.0.1:1234", map[string]string{
		"email": "media@example.com", "password": "Pass1234!",
	}, nil)
	tok := decodeMap(t, loginRR)["accessToken"].(string)
	auth := map[string]string{"Authorization": "Bearer " + tok}

	imgBytes := makeJPEGBytes(t, 400, 200)
	upRR := uploadMultipart(t, srv.Handler(), tok, "scene.jpg", imgBytes, map[string]string{
		"fileCreatedAt":  "2026-12-20T10:00:00Z",
		"fileModifiedAt": "2026-12-20T10:00:00Z",
	}, nil)
	if upRR.Code != http.StatusCreated {
		t.Fatalf("upload scene.jpg: %d %s", upRR.Code, upRR.Body.String())
	}
	imgID := decodeMap(t, upRR)["id"].(string)

	// Unedited GetAssetMediaInfo returns core media fields with zero JOIN.
	info, err := store.GetAssetMediaInfo(context.Background(), imgID, user.ID)
	if err != nil {
		t.Fatalf("GetAssetMediaInfo unedited: %v", err)
	}
	if info.ID != imgID || info.OwnerID != user.ID || info.Type != "IMAGE" || info.OriginalPath == "" || info.IsEdited() || info.SyncSeq == 0 {
		t.Fatalf("unexpected unedited media info: %+v", info)
	}

	// TimeBucket thumbVer is "0" for unedited.
	bucketRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/bucket?timeBucket=2026-12-01", "", nil, auth)
	if bucketRR.Code != http.StatusOK {
		t.Fatalf("bucket: %d %s", bucketRR.Code, bucketRR.Body.String())
	}
	bucket := decodeMap(t, bucketRR)
	tvs, ok := bucket["thumbVer"].([]any)
	if !ok || len(tvs) != 1 || tvs[0] != "0" {
		t.Fatalf("expected thumbVer=[\"0\"] for unedited, got %v", bucket["thumbVer"])
	}

	// Cache-Control matrix for unedited asset.
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"?size=thumbnail", "private, max-age=86400"},
		{"?size=thumbnail&edited=true", "private, no-cache"},
		{"?size=thumbnail&edited=true&c=0", "private, max-age=86400"},
		{"?size=thumbnail&edited=true&c=999", "private, no-cache"},
	} {
		rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail"+tc.query, "", nil, auth)
		if rr.Code != http.StatusOK {
			t.Fatalf("unedited thumbnail %s: %d", tc.query, rr.Code)
		}
		if got := rr.Header().Get("Cache-Control"); got != tc.want {
			t.Errorf("unedited thumbnail %s: got Cache-Control=%q want %q", tc.query, got, tc.want)
		}
	}

	// Apply an edit -> GetAssetMediaInfo reflects edited fields, thumbVer switches to sync_seq.
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+imgID+"/edits", "",
		json.RawMessage(`{"edits":[{"action":"rotate","parameters":{"angle":90}}]}`), auth); rr.Code != http.StatusOK {
		t.Fatalf("put edits: %d %s", rr.Code, rr.Body.String())
	}
	editedInfo, err := store.GetAssetMediaInfo(context.Background(), imgID, user.ID)
	if err != nil {
		t.Fatalf("GetAssetMediaInfo edited: %v", err)
	}
	if !editedInfo.IsEdited() || editedInfo.EditedThumbPath == "" || editedInfo.EditedPreviewPath == "" {
		t.Fatalf("expected edited fields populated, got %+v", editedInfo)
	}
	wantVer := strconv.FormatInt(editedInfo.SyncSeq, 10)
	bucketEdited := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/bucket?timeBucket=2026-12-01", "", nil, auth))
	tvsEd := bucketEdited["thumbVer"].([]any)
	if len(tvsEd) != 1 || tvsEd[0] != wantVer {
		t.Fatalf("expected thumbVer=[%q] for edited, got %v", wantVer, tvsEd)
	}

	// Cache-Control matrix for edited asset.
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"?size=thumbnail", "private, max-age=86400"},
		{"?size=thumbnail&edited=true", "private, no-cache"},
		{"?size=thumbnail&edited=true&c=0", "private, no-cache"},
		{"?size=thumbnail&edited=true&c=" + wantVer, "private, max-age=86400"},
	} {
		rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail"+tc.query, "", nil, auth)
		if rr.Code != http.StatusOK {
			t.Fatalf("edited thumbnail %s: %d", tc.query, rr.Code)
		}
		if got := rr.Header().Get("Cache-Control"); got != tc.want {
			t.Errorf("edited thumbnail %s: got Cache-Control=%q want %q", tc.query, got, tc.want)
		}
	}

	// Force-delete converts asset to tombstone -> GetAssetMediaInfo returns ErrNotFound.
	if _, err := store.DeleteAssets(context.Background(), user.ID, []string{imgID}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetAssetMediaInfo(context.Background(), imgID, user.ID); err != db.ErrNotFound {
		t.Fatalf("expected ErrNotFound for tombstone, got %v", err)
	}
	_ = cfg
}

func TestStaticAssetsPreGzipAndRange(t *testing.T) {
	srv, _, _, _ := newTestEnv(t, nil)

	// Plain request gets uncompressed bytes and base ETag.
	plain := doRaw(t, srv.Handler(), http.MethodGet, "/web-assets/app.js", nil)
	if plain.Code != http.StatusOK {
		t.Fatalf("plain app.js: %d", plain.Code)
	}
	plainETag := plain.Header().Get("ETag")
	if plain.Header().Get("Content-Encoding") != "" {
		t.Fatalf("expected no Content-Encoding without Accept-Encoding, got %q", plain.Header().Get("Content-Encoding"))
	}
	if !strings.Contains(plain.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("expected Vary: Accept-Encoding on compressible asset, got %q", plain.Header().Get("Vary"))
	}

	// Accept-Encoding: gzip returns pre-compressed representation with distinct -gz ETag.
	gzRR := doRaw(t, srv.Handler(), http.MethodGet, "/web-assets/app.js", map[string]string{
		"Accept-Encoding": "br, gzip",
	})
	if gzRR.Code != http.StatusOK {
		t.Fatalf("gzip app.js: %d", gzRR.Code)
	}
	if gzRR.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected Content-Encoding=gzip, got %q", gzRR.Header().Get("Content-Encoding"))
	}
	gzETag := gzRR.Header().Get("ETag")
	if !strings.HasSuffix(gzETag, `-gz"`) || gzETag == plainETag {
		t.Fatalf("expected distinct -gz ETag, plain=%q gz=%q", plainETag, gzETag)
	}
	if !bytes.Equal(gunzipBytes(t, gzRR.Body.Bytes()), plain.Body.Bytes()) {
		t.Fatalf("decompressed app.js bytes differ from uncompressed")
	}

	// Accept-Encoding: gzip;q=0 opts out of compression.
	optOut := doRaw(t, srv.Handler(), http.MethodGet, "/web-assets/app.js", map[string]string{
		"Accept-Encoding": "gzip;q=0",
	})
	if optOut.Header().Get("Content-Encoding") != "" || optOut.Header().Get("ETag") != plainETag {
		t.Fatalf("gzip;q=0 should return plain representation, ce=%q etag=%q", optOut.Header().Get("Content-Encoding"), optOut.Header().Get("ETag"))
	}

	// Conditional GET with matching -gz ETag returns 304; mismatched plain ETag returns 200.
	notMod := doRaw(t, srv.Handler(), http.MethodGet, "/web-assets/app.js", map[string]string{
		"Accept-Encoding": "gzip",
		"If-None-Match":   gzETag,
	})
	if notMod.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for matching gz ETag, got %d", notMod.Code)
	}
	mismatch := doRaw(t, srv.Handler(), http.MethodGet, "/web-assets/app.js", map[string]string{
		"Accept-Encoding": "gzip",
		"If-None-Match":   plainETag,
	})
	if mismatch.Code != http.StatusOK || mismatch.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected 200 gzip when plain ETag sent with gzip, got %d ce=%q", mismatch.Code, mismatch.Header().Get("Content-Encoding"))
	}

	// Range request bypasses pre-compression and returns 206 Partial Content.
	rangeRR := doRaw(t, srv.Handler(), http.MethodGet, "/web-assets/app.js", map[string]string{
		"Accept-Encoding": "gzip",
		"Range":           "bytes=0-15",
	})
	if rangeRR.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 for Range request, got %d", rangeRR.Code)
	}
	if rangeRR.Header().Get("Content-Encoding") != "" {
		t.Fatalf("expected no Content-Encoding on 206 Range response, got %q", rangeRR.Header().Get("Content-Encoding"))
	}
	if !bytes.Equal(rangeRR.Body.Bytes(), plain.Body.Bytes()[:16]) {
		t.Fatalf("unexpected Range slice")
	}

	// Also confirm HTML/CSS/SVG pre-compression.
	for _, p := range []string{"/", "/web-assets/app.css", "/web-assets/favicon.svg"} {
		rr := doRaw(t, srv.Handler(), http.MethodGet, p, map[string]string{"Accept-Encoding": "gzip"})
		if rr.Code != http.StatusOK || rr.Header().Get("Content-Encoding") != "gzip" {
			t.Errorf("%s: expected 200 gzip, got %d ce=%q", p, rr.Code, rr.Header().Get("Content-Encoding"))
		}
	}
}

func TestGzipMiddlewareSkipsAndStreaming(t *testing.T) {
	srv, store, cfg, _ := newTestEnv(t, nil)
	user := seedAdmin(t, store, "gz@example.com", "Pass1234!")
	loginRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "127.0.0.1:1234", map[string]string{
		"email": "gz@example.com", "password": "Pass1234!",
	}, nil)
	tok := decodeMap(t, loginRR)["accessToken"].(string)
	gzAuth := map[string]string{
		"Authorization":   "Bearer " + tok,
		"Accept-Encoding": "gzip",
	}

	// Small response (< 1024 B) is not compressed.
	small := doJSON(t, srv.Handler(), http.MethodGet, "/api/server/ping", "", nil, map[string]string{"Accept-Encoding": "gzip"})
	if small.Header().Get("Content-Encoding") != "" {
		t.Fatalf("expected small response uncompressed, got %q", small.Header().Get("Content-Encoding"))
	}

	// Large JSON response (>= 1024 B) is compressed and strips Content-Length.
	largeHandler := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload := strings.Repeat("lumajar-compress-", 120)
		writeJSON(w, http.StatusOK, map[string]string{"data": payload})
	}))
	largeReq := httptest.NewRequest(http.MethodGet, "/api/large", nil)
	largeReq.Header.Set("Accept-Encoding", "gzip")
	largeRR := httptest.NewRecorder()
	largeHandler.ServeHTTP(largeRR, largeReq)
	if largeRR.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected large JSON gzip-compressed, got %q", largeRR.Header().Get("Content-Encoding"))
	}
	if largeRR.Header().Get("Content-Length") != "" {
		t.Fatalf("expected Content-Length deleted on gzip response, got %q", largeRR.Header().Get("Content-Length"))
	}
	if !strings.Contains(string(gunzipBytes(t, largeRR.Body.Bytes())), "lumajar-compress-") {
		t.Fatalf("unexpected decompressed payload")
	}

	// HEAD, 204, 304, Range, media routes, profile-image, download/archive are skipped.
	upRR := uploadMultipart(t, srv.Handler(), tok, "gz.jpg", makeJPEGBytes(t, 200, 150), map[string]string{
		"fileCreatedAt":  "2026-12-20T10:00:00Z",
		"fileModifiedAt": "2026-12-20T10:00:00Z",
	}, nil)
	if upRR.Code != http.StatusCreated {
		t.Fatalf("upload gz.jpg: %d %s", upRR.Code, upRR.Body.String())
	}
	imgID := decodeMap(t, upRR)["id"].(string)
	if err := os.MkdirAll(cfg.ProfilesDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.ProfilesDir(), user.ID+".jpg"), makeJPEGBytes(t, 64, 64), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateUserProfileImage(context.Background(), user.ID, "profiles/"+user.ID+".jpg"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method string
		path   string
		body   any
		extra  map[string]string
	}{
		{http.MethodHead, "/api/server/about", nil, nil},
		{http.MethodGet, "/api/assets/" + imgID + "/thumbnail", nil, nil},
		{http.MethodGet, "/api/assets/" + imgID + "/original", nil, nil},
		{http.MethodGet, "/api/assets/" + imgID + "/video/playback", nil, nil},
		{http.MethodGet, "/api/users/" + user.ID + "/profile-image", nil, nil},
		{http.MethodPost, "/api/download/archive", map[string]any{"assetIds": []string{imgID}}, nil},
		{http.MethodGet, "/api/server/about", nil, map[string]string{"Range": "bytes=0-10"}},
	} {
		hdr := map[string]string{"Authorization": "Bearer " + tok, "Accept-Encoding": "gzip"}
		for k, v := range tc.extra {
			hdr[k] = v
		}
		rr := doJSON(t, srv.Handler(), tc.method, tc.path, "", tc.body, hdr)
		if ce := rr.Header().Get("Content-Encoding"); ce != "" {
			t.Errorf("%s %s expected skipped gzip, got Content-Encoding=%q", tc.method, tc.path, ce)
		}
	}

	// Verify Unwrap and Flush on gzipResponseWriter.
	rec := httptest.NewRecorder()
	gw := &gzipResponseWriter{w: rec}
	if gw.Unwrap() != rec {
		t.Fatalf("Unwrap did not return underlying ResponseWriter")
	}
	gw.Header().Set("Content-Type", "application/jsonl")
	gw.Header().Set("Content-Length", "999")
	if _, err := gw.Write([]byte(`{"line":1}` + "\n")); err != nil {
		t.Fatal(err)
	}
	gw.Flush()
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected Flush() to commit gzip encoding immediately")
	}
	if rec.Header().Get("Content-Length") != "" {
		t.Fatalf("expected Flush() to delete stale Content-Length")
	}
	gw.close()
	if got := string(gunzipBytes(t, rec.Body.Bytes())); got != "{\"line\":1}\n" {
		t.Fatalf("unexpected flushed gzip body: %q", got)
	}

	// 204 and 304 responses bypass gzip.
	for _, code := range []int{http.StatusNoContent, http.StatusNotModified} {
		h := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
		}))
		req := httptest.NewRequest(http.MethodGet, "/api/empty", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		if rr.Code != code || rr.Header().Get("Content-Encoding") != "" {
			t.Errorf("status %d expected uncompressed, got code=%d ce=%q", code, rr.Code, rr.Header().Get("Content-Encoding"))
		}
	}

	// Real HTTP server test: Sync Stream over gzip compresses and flushes cleanly.
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()
	bodyBytes, _ := json.Marshal(map[string]any{"reset": true, "types": []string{"AssetsV2"}})
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/api/sync/stream", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", gzAuth["Authorization"])
	req.Header.Set("Accept-Encoding", "gzip")
	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("sync stream request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sync stream status: %d", resp.StatusCode)
	}
	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip on sync stream, got %q", resp.Header.Get("Content-Encoding"))
	}
	if resp.Header.Get("Content-Length") != "" {
		t.Fatalf("expected no Content-Length on gzip sync stream, got %q", resp.Header.Get("Content-Length"))
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	decompressed := string(gunzipBytes(t, raw))
	if !strings.Contains(decompressed, imgID) || !strings.Contains(decompressed, "AssetV2") {
		t.Fatalf("sync stream decompressed payload missing expected asset %s: %s", imgID, decompressed)
	}

	// Real WebSocket upgrade passes cleanly through gzipMiddleware.
	_ = connectSocketIO(t, hs.URL, "/api/socket.io/?EIO=4&transport=websocket",
		http.Header{"Authorization": {"Bearer " + tok}, "Accept-Encoding": {"gzip"}}, "40")
}
