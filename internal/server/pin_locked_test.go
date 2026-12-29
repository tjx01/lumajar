package server

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/syncv2"
)

func doAuthJSON(t *testing.T, h http.Handler, method, target string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, h, method, target, "203.0.113.42:1234", body, headers)
}

func authBearer(tok string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + tok}
}

func uploadTestAssetWithVisibility(t *testing.T, srv *Server, headers map[string]string, name string, data []byte, takenAt, visibility, livePhotoVideoID string) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("fileCreatedAt", takenAt)
	_ = mw.WriteField("fileModifiedAt", takenAt)
	_ = mw.WriteField("filename", name)
	if visibility != "" {
		_ = mw.WriteField("visibility", visibility)
	}
	if livePhotoVideoID != "" {
		_ = mw.WriteField("livePhotoVideoId", livePhotoVideoID)
	}
	part, err := mw.CreateFormFile("assetData", name)
	if err != nil {
		t.Fatalf("create assetData part: %v", err)
	}
	_, _ = part.Write(data)
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/assets", &buf)
	req.RemoteAddr = "203.0.113.42:1234"
	req.Header.Set("Content-Type", mw.FormDataContentType())
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	var out map[string]any
	if rr.Body.Len() > 0 {
		_ = json.Unmarshal(rr.Body.Bytes(), &out)
	}
	return rr.Code, out
}

func collectSyncEvents(t *testing.T, srv *Server, tok string, types []string, reset bool) []struct {
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
	Ack  string         `json:"ack"`
} {
	t.Helper()
	rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", map[string]any{
		"reset": reset,
		"types": types,
	}, authBearer(tok))
	if rr.Code != http.StatusOK {
		t.Fatalf("sync stream failed: %d %s", rr.Code, rr.Body.String())
	}
	var events []struct {
		Type string         `json:"type"`
		Data map[string]any `json:"data"`
		Ack  string         `json:"ack"`
	}
	for _, line := range strings.Split(strings.TrimSpace(rr.Body.String()), "\n") {
		if line == "" {
			continue
		}
		var ev struct {
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
			Ack  string         `json:"ack"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("decode sync line %q: %v", line, err)
		}
		events = append(events, ev)
	}
	return events
}

func TestPinMigrationAndLifecycle(t *testing.T) {
	srv, store, _, now := newTestEnv(t, nil)
	admin := seedAdmin(t, store, "pin@example.com", "AdminPass1!")

	// Verify idempotent migration added users.pin_code_hash and sessions.pin_expires_at.
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("re-migrate failed: %v", err)
	}
	hasCol := func(table, col string) bool {
		rows, err := store.DB().Query("PRAGMA table_info(" + table + ")")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var cid, nn, pk int
			var name, typ string
			var dflt any
			if err := rows.Scan(&cid, &name, &typ, &nn, &dflt, &pk); err != nil {
				t.Fatal(err)
			}
			if name == col {
				return true
			}
		}
		return false
	}
	if !hasCol("users", "pin_code_hash") {
		t.Fatalf("missing users.pin_code_hash column")
	}
	if !hasCol("sessions", "pin_expires_at") {
		t.Fatalf("missing sessions.pin_expires_at column")
	}

	tok1 := loginWithHeaders(t, srv, admin.Email, "AdminPass1!", nil)
	*now = now.Add(time.Second)
	tok2 := loginWithHeaders(t, srv, admin.Email, "AdminPass1!", nil)

	// Create an "all" API key and confirm all 6 PIN/session-lock routes reject it with 403.
	keyRR := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", map[string]any{
		"name":        "all-key",
		"permissions": []string{"all"},
	}, authBearer(tok1))
	if keyRR.Code != http.StatusCreated {
		t.Fatalf("create api key: %d %s", keyRR.Code, keyRR.Body.String())
	}
	apiKey := decodeMap(t, keyRR)["secret"].(string)
	apiHdr := map[string]string{"x-api-key": apiKey}

	sessListRR := doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/sessions", nil, authBearer(tok1))
	if sessListRR.Code != http.StatusOK {
		t.Fatalf("list sessions: %d %s", sessListRR.Code, sessListRR.Body.String())
	}
	var sessions []map[string]any
	if err := json.Unmarshal(sessListRR.Body.Bytes(), &sessions); err != nil {
		t.Fatal(err)
	}
	var otherSessID string
	for _, s := range sessions {
		if s["current"] == false {
			otherSessID = s["id"].(string)
		}
	}
	if otherSessID == "" {
		t.Fatalf("expected second session id")
	}

	for _, ep := range [][2]string{
		{http.MethodPost, "/api/auth/pin-code"},
		{http.MethodPut, "/api/auth/pin-code"},
		{http.MethodDelete, "/api/auth/pin-code"},
		{http.MethodPost, "/api/auth/session/lock"},
		{http.MethodPost, "/api/auth/session/unlock"},
		{http.MethodPost, "/api/sessions/" + otherSessID + "/lock"},
	} {
		rr := doAuthJSON(t, srv.Handler(), ep[0], ep[1], map[string]string{"pinCode": "123456", "newPinCode": "654321"}, apiHdr)
		if rr.Code != http.StatusForbidden {
			t.Errorf("API key %s %s expected 403, got %d %s", ep[0], ep[1], rr.Code, rr.Body.String())
		}
	}

	// Initial auth/status & SyncAuthUserV2/V1 before PIN setup.
	stRR := doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", nil, authBearer(tok1))
	st := decodeMap(t, stRR)
	if st["isElevated"] != false || st["password"] != true || st["pinCode"] != false {
		t.Fatalf("unexpected initial auth/status: %v", st)
	}
	if _, hasExp := st["pinExpiresAt"]; hasExp {
		t.Fatalf("un-elevated auth/status must omit pinExpiresAt: %v", st)
	}
	evs := collectSyncEvents(t, srv, tok1, []string{"AuthUsersV2", "AuthUsersV1"}, true)
	for _, ev := range evs {
		if (ev.Type == "AuthUserV2" || ev.Type == "AuthUserV1") && ev.Data["pinCode"] != nil {
			t.Fatalf("%s.pinCode expected nil before setup, got %v", ev.Type, ev.Data["pinCode"])
		}
	}

	// Invalid PIN format rejected with 400.
	for _, bad := range []string{"", "12345", "1234567", "12ab56"} {
		rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/pin-code", map[string]string{"pinCode": bad}, authBearer(tok1))
		if rr.Code != http.StatusBadRequest {
			t.Errorf("setup bad PIN %q expected 400, got %d", bad, rr.Code)
		}
	}
	// Reset before PIN is set returns 400.
	if rr := doAuthJSON(t, srv.Handler(), http.MethodDelete, "/api/auth/pin-code", map[string]string{"password": "AdminPass1!"}, authBearer(tok1)); rr.Code != http.StatusBadRequest {
		t.Fatalf("reset unset PIN expected 400, got %d", rr.Code)
	}

	// Setup PIN succeeds and uses bcrypt cost 12.
	beforeUser, _ := store.GetUserByID(context.Background(), admin.ID)
	*now = now.Add(time.Second)
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/pin-code", map[string]string{"pinCode": "123456"}, authBearer(tok1)); rr.Code != http.StatusNoContent {
		t.Fatalf("setup PIN expected 204, got %d %s", rr.Code, rr.Body.String())
	}
	afterUser, _ := store.GetUserByID(context.Background(), admin.ID)
	if afterUser.PinCodeHash == "" || afterUser.PinCodeHash == "123456" {
		t.Fatalf("PIN must be hashed in DB")
	}
	if cost, err := bcrypt.Cost([]byte(afterUser.PinCodeHash)); err != nil || cost != bcryptCost {
		t.Fatalf("expected bcrypt cost %d, got %d err=%v", bcryptCost, cost, err)
	}
	if afterUser.UpdatedAt <= beforeUser.UpdatedAt {
		t.Fatalf("expected users.updated_at to advance on PIN setup")
	}

	// Duplicate setup returns 400.
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/pin-code", map[string]string{"pinCode": "654321"}, authBearer(tok1)); rr.Code != http.StatusBadRequest {
		t.Fatalf("duplicate setup PIN expected 400, got %d", rr.Code)
	}

	// SyncAuthUserV2/V1 emit "configured" (never hash).
	evs = collectSyncEvents(t, srv, tok1, []string{"AuthUsersV2", "AuthUsersV1"}, true)
	sawV2, sawV1 := false, false
	for _, ev := range evs {
		if ev.Type == "AuthUserV2" {
			sawV2 = true
			if ev.Data["pinCode"] != "configured" {
				t.Fatalf("AuthUserV2.pinCode expected 'configured', got %v", ev.Data["pinCode"])
			}
		}
		if ev.Type == "AuthUserV1" {
			sawV1 = true
			if ev.Data["pinCode"] != "configured" {
				t.Fatalf("AuthUserV1.pinCode expected 'configured', got %v", ev.Data["pinCode"])
			}
		}
	}
	if !sawV2 || !sawV1 {
		t.Fatalf("expected AuthUserV2 and AuthUserV1 events")
	}

	// API key auth/status reports pinCode=true, isElevated=false, omits pinExpiresAt.
	apiSt := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", nil, apiHdr))
	if apiSt["pinCode"] != true || apiSt["isElevated"] != false {
		t.Fatalf("unexpected api key auth/status: %v", apiSt)
	}
	if _, hasExp := apiSt["pinExpiresAt"]; hasExp {
		t.Fatalf("api key auth/status must omit pinExpiresAt")
	}

	// Rate limit: 5 wrong attempts return 400 (never 401), 6th returns 429.
	for i := 0; i < 5; i++ {
		rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", map[string]string{"pinCode": "000000"}, authBearer(tok1))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("wrong PIN attempt %d expected 400, got %d %s", i+1, rr.Code, rr.Body.String())
		}
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", map[string]string{"pinCode": "123456"}, authBearer(tok1)); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("6th attempt expected 429, got %d %s", rr.Code, rr.Body.String())
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPut, "/api/auth/pin-code", map[string]string{"pinCode": "123456", "newPinCode": "654321"}, authBearer(tok1)); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("change PIN during lockout expected 429, got %d", rr.Code)
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodDelete, "/api/auth/pin-code", map[string]string{"password": "AdminPass1!"}, authBearer(tok1)); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("reset PIN during lockout expected 429, got %d", rr.Code)
	}

	// After 1 minute window, unlock succeeds and resets limiter.
	*now = now.Add(61 * time.Second)
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", map[string]string{"pinCode": "123456"}, authBearer(tok1)); rr.Code != http.StatusNoContent {
		t.Fatalf("unlock with PIN expected 204, got %d %s", rr.Code, rr.Body.String())
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", map[string]string{"pinCode": "123456"}, authBearer(tok2)); rr.Code != http.StatusNoContent {
		t.Fatalf("unlock tok2 expected 204, got %d %s", rr.Code, rr.Body.String())
	}

	// auth/status shows elevated + RFC3339 pinExpiresAt.
	elSt := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", nil, authBearer(tok1)))
	if elSt["isElevated"] != true || elSt["pinCode"] != true {
		t.Fatalf("expected elevated auth/status, got %v", elSt)
	}
	exp1Str, ok := elSt["pinExpiresAt"].(string)
	if !ok || exp1Str == "" {
		t.Fatalf("expected pinExpiresAt string, got %v", elSt["pinExpiresAt"])
	}
	exp1, err := time.Parse(time.RFC3339, exp1Str)
	if err != nil {
		t.Fatalf("invalid pinExpiresAt RFC3339 %q: %v", exp1Str, err)
	}

	// Advance 2 minutes (13m left < 14m threshold) and access locked buckets -> sliding renewal.
	*now = now.Add(2 * time.Minute)
	if rr := doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/buckets?visibility=locked", nil, authBearer(tok1)); rr.Code != http.StatusOK {
		t.Fatalf("elevated locked buckets expected 200, got %d %s", rr.Code, rr.Body.String())
	}
	elSt2 := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", nil, authBearer(tok1)))
	exp2, err := time.Parse(time.RFC3339, elSt2["pinExpiresAt"].(string))
	if err != nil {
		t.Fatalf("parse renewed pinExpiresAt: %v", err)
	}
	if !exp2.After(exp1) {
		t.Fatalf("expected sliding renewal to advance pinExpiresAt (%s -> %s)", exp1, exp2)
	}

	// Lock another session by ID (and 404 on unknown).
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/sessions/non-existent/lock", nil, authBearer(tok1)); rr.Code != http.StatusNotFound {
		t.Fatalf("lock missing session expected 404, got %d", rr.Code)
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/sessions/"+otherSessID+"/lock", nil, authBearer(tok1)); rr.Code != http.StatusNoContent {
		t.Fatalf("lock other session expected 204, got %d", rr.Code)
	}
	if st2 := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", nil, authBearer(tok2))); st2["isElevated"] != false {
		t.Fatalf("expected tok2 locked after remote lock, got %v", st2)
	}

	// Unlock tok2, then change PIN from tok1 -> clears tok2's pin_expires_at while keeping tok1.
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", map[string]string{"password": "AdminPass1!"}, authBearer(tok2)); rr.Code != http.StatusNoContent {
		t.Fatalf("unlock tok2 by password expected 204, got %d", rr.Code)
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPut, "/api/auth/pin-code", map[string]string{"pinCode": "123456", "newPinCode": "654321"}, authBearer(tok1)); rr.Code != http.StatusNoContent {
		t.Fatalf("change PIN expected 204, got %d %s", rr.Code, rr.Body.String())
	}
	if st2 := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", nil, authBearer(tok2))); st2["isElevated"] != false {
		t.Fatalf("expected tok2 locked after PIN change, got %v", st2)
	}

	// Manual lock current session.
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/lock", nil, authBearer(tok1)); rr.Code != http.StatusNoContent {
		t.Fatalf("lock current session expected 204, got %d", rr.Code)
	}
	if st1 := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", nil, authBearer(tok1))); st1["isElevated"] != false {
		t.Fatalf("expected tok1 locked after self lock, got %v", st1)
	}

	// Expiration check: unlock, advance 16 minutes -> isElevated false.
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", map[string]string{"pinCode": "654321"}, authBearer(tok1)); rr.Code != http.StatusNoContent {
		t.Fatalf("unlock with new PIN expected 204, got %d", rr.Code)
	}
	*now = now.Add(16 * time.Minute)
	if st1 := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", nil, authBearer(tok1))); st1["isElevated"] != false {
		t.Fatalf("expected elevation expired after 16m, got %v", st1)
	}

	// Reset PIN clears pin_code_hash and all sessions' pin_expires_at, leaving locked assets untouched.
	if rr := doAuthJSON(t, srv.Handler(), http.MethodDelete, "/api/auth/pin-code", map[string]string{"pinCode": "654321"}, authBearer(tok1)); rr.Code != http.StatusNoContent {
		t.Fatalf("reset PIN expected 204, got %d %s", rr.Code, rr.Body.String())
	}
	resetUser, _ := store.GetUserByID(context.Background(), admin.ID)
	if resetUser.PinCodeHash != "" {
		t.Fatalf("expected pin_code_hash cleared after reset")
	}
	if st1 := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", nil, authBearer(tok1))); st1["pinCode"] != false || st1["isElevated"] != false {
		t.Fatalf("unexpected auth/status after reset: %v", st1)
	}
}

func TestLockedAssetFullChainIsolationAndAutoDetach(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	admin := seedAdmin(t, store, "iso@example.com", "AdminPass1!")
	tok := loginWithHeaders(t, srv, admin.Email, "AdminPass1!", nil)

	keyRR := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", map[string]any{
		"name":        "full-key",
		"permissions": []string{"all"},
	}, authBearer(tok))
	apiHdr := map[string]string{"x-api-key": decodeMap(t, keyRR)["secret"].(string)}

	// Upload two normal photos (with GPS + EXIF) and one Live Photo companion video.
	img1 := makeTestJPEG(t, 11)
	img2 := makeTestJPEG(t, 22)
	movBytes := []byte("fake-mov-companion-bytes")

	code, m1 := uploadTestAssetWithVisibility(t, srv, authBearer(tok), "lock_target.jpg", img1, "2026-06-01T10:00:00Z", "", "")
	if code != http.StatusCreated {
		t.Fatalf("upload img1 failed: %d %v", code, m1)
	}
	id1 := m1["id"].(string)
	if _, err := store.DB().Exec(`INSERT INTO asset_exif (asset_id, make, model, latitude, longitude) VALUES (?, 'Canon', 'EOS R5', 35.6762, 139.6503) ON CONFLICT(asset_id) DO UPDATE SET make='Canon', model='EOS R5', latitude=35.6762, longitude=139.6503`, id1); err != nil {
		t.Fatal(err)
	}

	code, m2 := uploadTestAssetWithVisibility(t, srv, authBearer(tok), "keep_normal.jpg", img2, "2026-06-02T10:00:00Z", "", "")
	if code != http.StatusCreated {
		t.Fatalf("upload img2 failed: %d %v", code, m2)
	}
	id2 := m2["id"].(string)
	if _, err := store.DB().Exec(`INSERT INTO asset_exif (asset_id, make, model, latitude, longitude) VALUES (?, 'Sony', 'A7IV', 48.8566, 2.3522) ON CONFLICT(asset_id) DO UPDATE SET make='Sony', model='A7IV', latitude=48.8566, longitude=2.3522`, id2); err != nil {
		t.Fatal(err)
	}

	code, mComp := uploadTestAssetWithVisibility(t, srv, authBearer(tok), "live_comp.mov", movBytes, "2026-06-03T10:00:00Z", "hidden", "")
	if code != http.StatusCreated {
		t.Fatalf("upload companion failed: %d %v", code, mComp)
	}
	compID := mComp["id"].(string)
	// Bind companion to id1 via DB so Live Photo parent lock inheritance is exercised directly.
	if _, err := store.DB().Exec(`UPDATE assets SET live_photo_video_id = ? WHERE id = ?`, compID, id1); err != nil {
		t.Fatal(err)
	}

	// Upload visibility="locked" before PIN setup -> 400; with API key -> 403.
	lockedBytes := makeTestJPEG(t, 33)
	if code, _ := uploadTestAssetWithVisibility(t, srv, authBearer(tok), "direct_lock_nopin.jpg", lockedBytes, "2026-06-04T10:00:00Z", "locked", ""); code != http.StatusBadRequest {
		t.Fatalf("direct locked upload without PIN expected 400, got %d", code)
	}
	if code, _ := uploadTestAssetWithVisibility(t, srv, apiHdr, "direct_lock_key.jpg", lockedBytes, "2026-06-04T10:00:00Z", "locked", ""); code != http.StatusForbidden {
		t.Fatalf("direct locked upload with API key expected 403, got %d", code)
	}

	// Moving into locked before PIN setup returns 400.
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+id1, map[string]any{"visibility": "locked"}, authBearer(tok)); rr.Code != http.StatusBadRequest {
		t.Fatalf("PATCH lock without PIN expected 400, got %d %s", rr.Code, rr.Body.String())
	}

	// Setup PIN.
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/pin-code", map[string]string{"pinCode": "246810"}, authBearer(tok)); rr.Code != http.StatusNoContent {
		t.Fatalf("setup PIN failed: %d", rr.Code)
	}

	// Un-elevated direct locked upload with PIN set -> 403.
	if code, _ := uploadTestAssetWithVisibility(t, srv, authBearer(tok), "direct_lock_unelev.jpg", lockedBytes, "2026-06-04T10:00:00Z", "locked", ""); code != http.StatusForbidden {
		t.Fatalf("direct locked upload un-elevated expected 403, got %d", code)
	}

	// Resumable POST /api/uploads with visibility="locked" un-elevated -> 403.
	sum := sha1.Sum(lockedBytes)
	uReq := httptest.NewRequest(http.MethodPost, "/api/uploads", bytes.NewReader(lockedBytes))
	uReq.RemoteAddr = "203.0.113.42:1234"
	uReq.Header.Set("Authorization", "Bearer "+tok)
	uReq.Header.Set("Repr-Digest", "sha=:"+base64.StdEncoding.EncodeToString(sum[:])+":")
	uReq.Header.Set("X-Immich-Asset-Data", `original-file-name="resumable_lock.jpg", file-created-at="2026-06-04T10:00:00Z", file-modified-at="2026-06-04T10:00:00Z", visibility="locked"`)
	uRR := httptest.NewRecorder()
	srv.Handler().ServeHTTP(uRR, uReq)
	if uRR.Code != http.StatusForbidden {
		t.Fatalf("resumable locked upload un-elevated expected 403, got %d %s", uRR.Code, uRR.Body.String())
	}

	// Attach id1 to an album, a shared link, a stack (2 items -> dissolves), a memory, and a tag.
	albumRR := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/albums", map[string]any{
		"albumName": "Public Trip",
		"assetIds":  []string{id1, id2},
	}, authBearer(tok))
	if albumRR.Code != http.StatusCreated {
		t.Fatalf("create album: %d %s", albumRR.Code, albumRR.Body.String())
	}
	albumID := decodeMap(t, albumRR)["id"].(string)
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPatch, "/api/albums/"+albumID, map[string]any{"albumThumbnailAssetId": id1}, authBearer(tok)); rr.Code != http.StatusOK {
		t.Fatalf("set album thumb: %d %s", rr.Code, rr.Body.String())
	}

	slRR := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/shared-links", map[string]any{
		"type":     "INDIVIDUAL",
		"assetIds": []string{id1, id2},
	}, authBearer(tok))
	if slRR.Code != http.StatusCreated {
		t.Fatalf("create shared link: %d %s", slRR.Code, slRR.Body.String())
	}
	sl := decodeMap(t, slRR)
	slID := sl["id"].(string)
	slKey := sl["key"].(string)

	stackRR := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/stacks", map[string]any{
		"assetIds": []string{id1, id2},
	}, authBearer(tok))
	if stackRR.Code != http.StatusCreated {
		t.Fatalf("create stack: %d %s", stackRR.Code, stackRR.Body.String())
	}
	stackID := decodeMap(t, stackRR)["id"].(string)

	memRR := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/memories", map[string]any{
		"type":     "on_this_day",
		"memoryAt": "2026-06-01T00:00:00Z",
		"data":     map[string]any{"year": 2026},
		"assetIds": []string{id1, id2},
	}, authBearer(tok))
	if memRR.Code != http.StatusCreated {
		t.Fatalf("create memory: %d %s", memRR.Code, memRR.Body.String())
	}
	memID := decodeMap(t, memRR)["id"].(string)

	tagRR := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/tags", map[string]any{"name": "private"}, authBearer(tok))
	if tagRR.Code != http.StatusCreated {
		t.Fatalf("create tag: %d %s", tagRR.Code, tagRR.Body.String())
	}
	tagID := decodeMap(t, tagRR)["id"].(string)
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPut, "/api/tags/"+tagID+"/assets", map[string]any{"ids": []string{id1, id2}}, authBearer(tok)); rr.Code != http.StatusOK {
		t.Fatalf("tag assets: %d %s", rr.Code, rr.Body.String())
	}

	// Move id1 to locked via PATCH /api/assets/{id} from un-elevated session (PIN is set -> succeeds and returns 200!).
	patchRR := doAuthJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+id1, map[string]any{"visibility": "locked"}, authBearer(tok))
	if patchRR.Code != http.StatusOK {
		t.Fatalf("PATCH move into locked expected 200, got %d %s", patchRR.Code, patchRR.Body.String())
	}
	if decodeMap(t, patchRR)["visibility"] != "locked" {
		t.Fatalf("expected updated visibility=locked")
	}

	// Verify auto-detachment: album cover cleared & count=1, shared link count=1, stack dissolved, memory count=1, tag_assets retained.
	gotAlbum := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/albums/"+albumID, nil, authBearer(tok)))
	if int(gotAlbum["assetCount"].(float64)) != 1 || gotAlbum["albumThumbnailAssetId"] != id2 {
		t.Fatalf("expected album detached to 1 asset with fallback thumb %s, got %v", id2, gotAlbum)
	}
	gotSL := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/shared-links/"+slID, nil, authBearer(tok)))
	if len(gotSL["assets"].([]any)) != 1 {
		t.Fatalf("expected shared link detached to 1 asset, got %d", len(gotSL["assets"].([]any)))
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/stacks/"+stackID, nil, authBearer(tok)); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 2-item stack dissolved (404), got %d", rr.Code)
	}
	gotMem := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/memories/"+memID, nil, authBearer(tok)))
	if len(gotMem["assets"].([]any)) != 1 {
		t.Fatalf("expected memory detached to 1 asset, got %d", len(gotMem["assets"].([]any)))
	}
	var tagCount int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM tag_assets WHERE tag_id = ? AND asset_id = ?`, tagID, id1).Scan(&tagCount); err != nil || tagCount != 1 {
		t.Fatalf("expected tag_assets retained for locked asset, got count=%d err=%v", tagCount, err)
	}

	// Verify Sync v2 stream emits AssetV2(locked), AlbumToAssetDeleteV1, StackDeleteV1, MemoryToAssetDeleteV1.
	evs := collectSyncEvents(t, srv, tok, []string{"AssetsV2", "StacksV1", "AlbumToAssetsV1", "MemoryToAssetsV1"}, true)
	var sawLockedAsset, sawAlbumDel, sawStackDel, sawMemDel bool
	for _, ev := range evs {
		switch ev.Type {
		case syncv2.EntityAssetV2:
			if ev.Data["id"] == id1 && ev.Data["visibility"] == "locked" {
				sawLockedAsset = true
			}
		case syncv2.EntityAlbumToAssetDelete:
			if ev.Data["albumId"] == albumID && ev.Data["assetId"] == id1 {
				sawAlbumDel = true
			}
		case syncv2.EntityStackDeleteV1:
			if ev.Data["stackId"] == stackID {
				sawStackDel = true
			}
		case syncv2.EntityMemoryToAssetDelV1:
			if ev.Data["memoryId"] == memID && ev.Data["assetId"] == id1 {
				sawMemDel = true
			}
		}
	}
	if !sawLockedAsset || !sawAlbumDel || !sawStackDel || !sawMemDel {
		t.Fatalf("missing sync delete/lock events: locked=%v albumDel=%v stackDel=%v memDel=%v", sawLockedAsset, sawAlbumDel, sawStackDel, sawMemDel)
	}

	// Public container write endpoints reject re-adding locked asset.
	addAlbRR := doAuthJSON(t, srv.Handler(), http.MethodPut, "/api/albums/"+albumID+"/assets", map[string]any{"ids": []string{id1}}, authBearer(tok))
	var albRes []map[string]any
	_ = json.Unmarshal(addAlbRR.Body.Bytes(), &albRes)
	if len(albRes) != 1 || albRes[0]["success"] != false || albRes[0]["error"] != "no_permission" {
		t.Fatalf("expected album add locked no_permission, got %d %s", addAlbRR.Code, addAlbRR.Body.String())
	}
	addSLRR := doAuthJSON(t, srv.Handler(), http.MethodPut, "/api/shared-links/"+slID+"/assets", map[string]any{"assetIds": []string{id1}}, authBearer(tok))
	var slRes []map[string]any
	_ = json.Unmarshal(addSLRR.Body.Bytes(), &slRes)
	if len(slRes) != 1 || slRes[0]["success"] != false || slRes[0]["error"] != "no_permission" {
		t.Fatalf("expected shared link add locked no_permission, got %d %s", addSLRR.Code, addSLRR.Body.String())
	}
	addMemRR := doAuthJSON(t, srv.Handler(), http.MethodPut, "/api/memories/"+memID+"/assets", map[string]any{"ids": []string{id1}}, authBearer(tok))
	var memRes []map[string]any
	_ = json.Unmarshal(addMemRR.Body.Bytes(), &memRes)
	if len(memRes) != 1 || memRes[0]["success"] != false || memRes[0]["error"] != "no_permission" {
		t.Fatalf("expected memory add locked no_permission, got %d %s", addMemRR.Code, addMemRR.Body.String())
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/stacks", map[string]any{"assetIds": []string{id1, id2}}, authBearer(tok)); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected stack create with locked asset 400, got %d", rr.Code)
	}

	// Un-elevated session & API key blocked (403) on locked asset detail, media, download, companion, mutations.
	for _, hdr := range []map[string]string{authBearer(tok), apiHdr} {
		for _, path := range []string{
			"/api/assets/" + id1,
			"/api/assets/" + id1 + "/thumbnail",
			"/api/assets/" + id1 + "/original",
			"/api/assets/" + compID,
			"/api/assets/" + compID + "/original",
			"/api/assets/" + compID + "/video/playback",
		} {
			if rr := doAuthJSON(t, srv.Handler(), http.MethodGet, path, nil, hdr); rr.Code != http.StatusForbidden {
				t.Errorf("GET %s un-elevated expected 403, got %d", path, rr.Code)
			}
		}
		if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/download/info", map[string]any{"assetIds": []string{id1}}, hdr); rr.Code != http.StatusForbidden {
			t.Errorf("download/info locked expected 403, got %d", rr.Code)
		}
		if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/download/archive", map[string]any{"assetIds": []string{id1}}, hdr); rr.Code != http.StatusForbidden {
			t.Errorf("download/archive locked expected 403, got %d", rr.Code)
		}
		if rr := doAuthJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+id1, map[string]any{"isFavorite": true}, hdr); rr.Code != http.StatusForbidden {
			t.Errorf("PATCH locked expected 403, got %d", rr.Code)
		}
		// Mixed batch PATCH must roll back atomically (id2 stays unfavorited).
		if rr := doAuthJSON(t, srv.Handler(), http.MethodPatch, "/api/assets", map[string]any{"ids": []string{id2, id1}, "isFavorite": true}, hdr); rr.Code != http.StatusForbidden {
			t.Errorf("bulk PATCH mixed locked expected 403, got %d", rr.Code)
		}
		if rr := doAuthJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", map[string]any{"ids": []string{id1}}, hdr); rr.Code != http.StatusForbidden {
			t.Errorf("DELETE locked expected 403, got %d", rr.Code)
		}
		if rr := doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/buckets?visibility=locked", nil, hdr); rr.Code != http.StatusForbidden {
			t.Errorf("timeline buckets visibility=locked expected 403, got %d", rr.Code)
		}
		if rr := doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/assets/statistics?visibility=locked", nil, hdr); rr.Code != http.StatusForbidden {
			t.Errorf("assets/statistics visibility=locked expected 403, got %d", rr.Code)
		}
	}
	if a2, _, _, err := store.GetAsset(context.Background(), id2, admin.ID); err != nil || a2.IsFavorite {
		t.Fatalf("mixed PATCH must not have mutated id2: isFavorite=%v err=%v", a2.IsFavorite, err)
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id1+"?key="+slKey, nil, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("anonymous shared link locked asset expected 403, got %d", rr.Code)
	}

	// Search isolation: top-level visibility & filter.visibility (eq, ne, in, notIn).
	for _, body := range []map[string]any{
		{"visibility": "locked"},
		{"filter": map[string]any{"visibility": map[string]any{"eq": "locked"}}},
		{"filter": map[string]any{"visibility": map[string]any{"in": []string{"timeline", "locked"}}}},
	} {
		if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/search/metadata", body, authBearer(tok)); rr.Code != http.StatusForbidden {
			t.Fatalf("un-elevated search %v expected 403, got %d %s", body, rr.Code, rr.Body.String())
		}
	}
	for _, body := range []map[string]any{
		{},
		{"filter": map[string]any{"visibility": map[string]any{"ne": "archive"}}},
		{"filter": map[string]any{"visibility": map[string]any{"notIn": []string{"archive"}}}},
	} {
		rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/search/metadata", body, authBearer(tok))
		if rr.Code != http.StatusOK {
			t.Fatalf("search %v expected 200, got %d %s", body, rr.Code, rr.Body.String())
		}
		items := decodeMap(t, rr)["assets"].(map[string]any)["items"].([]any)
		for _, it := range items {
			if it.(map[string]any)["id"] == id1 {
				t.Fatalf("search %v leaked locked asset %s", body, id1)
			}
		}
	}

	// Suggestions, map markers, folders, and statistics exclude locked asset.
	sugRR := doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/search/suggestions?type=camera-make", nil, authBearer(tok))
	var makes []string
	_ = json.Unmarshal(sugRR.Body.Bytes(), &makes)
	for _, mk := range makes {
		if mk == "Canon" {
			t.Fatalf("suggestions leaked locked asset camera make Canon: %v", makes)
		}
	}
	mapRR := doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/map/markers", nil, authBearer(tok))
	if strings.Contains(mapRR.Body.String(), id1) {
		t.Fatalf("map markers leaked locked asset: %s", mapRR.Body.String())
	}
	statsRR := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/assets/statistics", nil, authBearer(tok)))
	if int(statsRR["total"].(float64)) != 1 {
		t.Fatalf("expected non-explicit stats total=1 (excluding locked), got %v", statsRR)
	}
	foldersRR := doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/view/folder/unique-paths", nil, authBearer(tok))
	var folderPaths []string
	_ = json.Unmarshal(foldersRR.Body.Bytes(), &folderPaths)
	for _, p := range folderPaths {
		aRR := doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/view/folder?path="+p, nil, authBearer(tok))
		if strings.Contains(aRR.Body.String(), id1) {
			t.Fatalf("folder %s leaked locked asset", p)
		}
	}

	// Tag association endpoints isolation.
	tsRR := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/tags/assets/search", map[string]any{"assetIds": []string{id1, id2}}, authBearer(tok))
	if tsRR.Code != http.StatusOK || strings.Contains(tsRR.Body.String(), id1) || !strings.Contains(tsRR.Body.String(), id2) {
		t.Fatalf("tags/assets/search expected only %s, got %d %s", id2, tsRR.Code, tsRR.Body.String())
	}
	tagAddRR := doAuthJSON(t, srv.Handler(), http.MethodPut, "/api/tags/"+tagID+"/assets", map[string]any{"ids": []string{id1}}, authBearer(tok))
	var tagAddRes []map[string]any
	_ = json.Unmarshal(tagAddRR.Body.Bytes(), &tagAddRes)
	if len(tagAddRes) != 1 || tagAddRes[0]["error"] != "no_permission" {
		t.Fatalf("PUT /tags/{id}/assets locked expected no_permission, got %s", tagAddRR.Body.String())
	}
	tagDelRR := doAuthJSON(t, srv.Handler(), http.MethodDelete, "/api/tags/"+tagID+"/assets", map[string]any{"ids": []string{id1}}, authBearer(tok))
	var tagDelRes []map[string]any
	_ = json.Unmarshal(tagDelRR.Body.Bytes(), &tagDelRes)
	if len(tagDelRes) != 1 || tagDelRes[0]["error"] != "no_permission" {
		t.Fatalf("DELETE /tags/{id}/assets locked expected no_permission, got %s", tagDelRR.Body.String())
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPut, "/api/tags/assets", map[string]any{"tagIds": []string{tagID}, "assetIds": []string{id1}}, authBearer(tok)); rr.Code != http.StatusForbidden {
		t.Fatalf("bulk PUT /tags/assets locked expected 403, got %d", rr.Code)
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodDelete, "/api/tags/assets", map[string]any{"tagIds": []string{tagID}, "assetIds": []string{id1}}, authBearer(tok)); rr.Code != http.StatusForbidden {
		t.Fatalf("bulk DELETE /tags/assets locked expected 403, got %d", rr.Code)
	}

	// Unlock session -> full access to locked asset, companion, search, stats, direct locked upload.
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", map[string]string{"pinCode": "246810"}, authBearer(tok)); rr.Code != http.StatusNoContent {
		t.Fatalf("unlock failed: %d", rr.Code)
	}
	if code, _ := uploadTestAssetWithVisibility(t, srv, authBearer(tok), "direct_lock_ok.jpg", lockedBytes, "2026-06-04T10:00:00Z", "locked", ""); code != http.StatusCreated {
		t.Fatalf("elevated direct locked upload expected 201, got %d", code)
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id1, nil, authBearer(tok)); rr.Code != http.StatusOK {
		t.Fatalf("elevated GET locked asset expected 200, got %d", rr.Code)
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+compID+"/video/playback", nil, authBearer(tok)); rr.Code != http.StatusOK {
		t.Fatalf("elevated GET locked companion playback expected 200, got %d", rr.Code)
	}
	elSearchRR := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/search/metadata", map[string]any{
		"filter": map[string]any{"visibility": map[string]any{"eq": "locked"}},
	}, authBearer(tok))
	if elSearchRR.Code != http.StatusOK || !strings.Contains(elSearchRR.Body.String(), id1) {
		t.Fatalf("elevated search locked expected %s, got %d %s", id1, elSearchRR.Code, elSearchRR.Body.String())
	}
	elStats := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/assets/statistics?visibility=locked", nil, authBearer(tok)))
	if int(elStats["total"].(float64)) != 2 {
		t.Fatalf("elevated locked stats expected 2, got %v", elStats)
	}

	// Trash isolation: soft-delete id1 (locked) and id2 (normal) while elevated, then lock session.
	if rr := doAuthJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", map[string]any{"ids": []string{id1, id2}}, authBearer(tok)); rr.Code != http.StatusNoContent {
		t.Fatalf("soft-delete failed: %d", rr.Code)
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/lock", nil, authBearer(tok)); rr.Code != http.StatusNoContent {
		t.Fatalf("lock failed: %d", rr.Code)
	}
	tbRR := doAuthJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/bucket?isTrashed=true&timeBucket=2026-06-01", nil, authBearer(tok))
	if strings.Contains(tbRR.Body.String(), id1) || !strings.Contains(tbRR.Body.String(), id2) {
		t.Fatalf("un-elevated trash bucket expected only %s, got %s", id2, tbRR.Body.String())
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/trash/restore/assets", map[string]any{"ids": []string{id1}}, authBearer(tok)); rr.Code != http.StatusForbidden {
		t.Fatalf("un-elevated restore locked asset expected 403, got %d", rr.Code)
	}
	// Restore all while un-elevated restores only id2, leaving id1 trashed & locked.
	resAll := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/trash/restore", nil, authBearer(tok)))
	if int(resAll["count"].(float64)) != 1 {
		t.Fatalf("expected un-elevated restore all count=1, got %v", resAll)
	}
	// Empty trash while un-elevated skips locked trashed id1.
	emptyRes := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/trash/empty", nil, authBearer(tok)))
	if int(emptyRes["count"].(float64)) != 0 {
		t.Fatalf("expected un-elevated empty trash count=0, got %v", emptyRes)
	}
	// Verify id1 is still trashed & locked in DB.
	a1, _, _, err := store.GetAsset(context.Background(), id1, admin.ID)
	if err != nil || a1.DeletedAt == "" || a1.Visibility != "locked" {
		t.Fatalf("expected id1 still trashed+locked, got %+v err=%v", a1, err)
	}

	// Reset PIN keeps locked asset locked; user can still unlock via password to restore & move out.
	if rr := doAuthJSON(t, srv.Handler(), http.MethodDelete, "/api/auth/pin-code", map[string]string{"password": "AdminPass1!"}, authBearer(tok)); rr.Code != http.StatusNoContent {
		t.Fatalf("reset PIN failed: %d", rr.Code)
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", map[string]string{"password": "AdminPass1!"}, authBearer(tok)); rr.Code != http.StatusNoContent {
		t.Fatalf("unlock by password after PIN reset failed: %d %s", rr.Code, rr.Body.String())
	}
	if res := decodeMap(t, doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/trash/restore/assets", map[string]any{"ids": []string{id1}}, authBearer(tok))); int(res["count"].(float64)) != 1 {
		t.Fatalf("expected elevated restore locked count=1, got %v", res)
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+id1, map[string]any{"visibility": "timeline"}, authBearer(tok)); rr.Code != http.StatusOK {
		t.Fatalf("expected elevated move out of locked 200, got %d %s", rr.Code, rr.Body.String())
	}
	_ = db.ErrNotFound
}

func TestPinElevationRenewalOnTrashAndTagSearch(t *testing.T) {
	srv, store, _, now := newTestEnv(t, nil)
	h := srv.Handler()
	_ = seedAdmin(t, store, "admin@example.com", "AdminPass1!")
	tok := loginWithHeaders(t, srv, "admin@example.com", "AdminPass1!", nil)

	if rr := doAuthJSON(t, h, http.MethodPost, "/api/auth/pin-code", map[string]string{"pinCode": "123456"}, authBearer(tok)); rr.Code != http.StatusNoContent {
		t.Fatalf("setup PIN: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doAuthJSON(t, h, http.MethodPost, "/api/auth/session/unlock", map[string]string{"pinCode": "123456"}, authBearer(tok)); rr.Code != http.StatusNoContent {
		t.Fatalf("unlock: %d %s", rr.Code, rr.Body.String())
	}

	code, up := uploadTestAssetWithVisibility(t, srv, authBearer(tok), "locked-renew.jpg", makeTestJPEG(t, 12), now.UTC().Format(time.RFC3339), "locked", "")
	if code != http.StatusCreated {
		t.Fatalf("upload locked asset: %d %v", code, up)
	}
	lockedID := up["id"].(string)
	tagRR := doAuthJSON(t, h, http.MethodPost, "/api/tags", map[string]any{"name": "secret"}, authBearer(tok))
	if tagRR.Code != http.StatusCreated {
		t.Fatalf("create tag: %d %s", tagRR.Code, tagRR.Body.String())
	}
	tagID := decodeMap(t, tagRR)["id"].(string)
	if rr := doAuthJSON(t, h, http.MethodPut, "/api/tags/"+tagID+"/assets", map[string]any{"ids": []string{lockedID}}, authBearer(tok)); rr.Code != http.StatusOK {
		t.Fatalf("tag locked asset: %d %s", rr.Code, rr.Body.String())
	}

	getExpiry := func() time.Time {
		t.Helper()
		st := decodeMap(t, doAuthJSON(t, h, http.MethodGet, "/api/auth/status", nil, authBearer(tok)))
		exp, err := time.Parse(time.RFC3339, st["pinExpiresAt"].(string))
		if err != nil {
			t.Fatalf("parse pinExpiresAt: %v", err)
		}
		return exp
	}

	// 1. POST /api/tags/assets/search touching a tagged locked asset slides pinExpiresAt forward.
	exp0 := getExpiry()
	*now = now.Add(2 * time.Minute)
	if rr := doAuthJSON(t, h, http.MethodPost, "/api/tags/assets/search", map[string]any{"assetIds": []string{lockedID}}, authBearer(tok)); rr.Code != http.StatusOK {
		t.Fatalf("tags/assets/search: %d %s", rr.Code, rr.Body.String())
	}
	exp1 := getExpiry()
	if !exp1.After(exp0) {
		t.Fatalf("expected tags/assets/search to renew pinExpiresAt (%s -> %s)", exp0, exp1)
	}

	// 2. GET /api/timeline/buckets?isTrashed=true slides pinExpiresAt forward.
	*now = now.Add(2 * time.Minute)
	if rr := doAuthJSON(t, h, http.MethodGet, "/api/timeline/buckets?isTrashed=true", nil, authBearer(tok)); rr.Code != http.StatusOK {
		t.Fatalf("trash buckets: %d %s", rr.Code, rr.Body.String())
	}
	exp2 := getExpiry()
	if !exp2.After(exp1) {
		t.Fatalf("expected timeline/buckets?isTrashed=true to renew pinExpiresAt (%s -> %s)", exp1, exp2)
	}

	// 3. GET /api/timeline/bucket?isTrashed=true slides pinExpiresAt forward.
	*now = now.Add(2 * time.Minute)
	if rr := doAuthJSON(t, h, http.MethodGet, "/api/timeline/bucket?isTrashed=true&timeBucket=2026-06-01", nil, authBearer(tok)); rr.Code != http.StatusOK {
		t.Fatalf("trash bucket: %d %s", rr.Code, rr.Body.String())
	}
	exp3 := getExpiry()
	if !exp3.After(exp2) {
		t.Fatalf("expected timeline/bucket?isTrashed=true to renew pinExpiresAt (%s -> %s)", exp2, exp3)
	}
}
