package server

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeTinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 100, G: 150, B: 200, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeTinyWebP() []byte {
	// Minimal valid RIFF/WEBP header for magic-byte sniffing tests.
	return []byte{'R', 'I', 'F', 'F', 0x10, 0x00, 0x00, 0x00, 'W', 'E', 'B', 'P', 'V', 'P', '8', ' ', 0x04, 0x00, 0x00, 0x00, 0, 0, 0, 0}
}

func doMultipartProfileImage(t *testing.T, h http.Handler, fieldName, filename string, data []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if fieldName != "" {
		fw, err := mw.CreateFormFile(fieldName, filename)
		if err != nil {
			t.Fatalf("create form file: %v", err)
		}
		if _, err := fw.Write(data); err != nil {
			t.Fatalf("write form file: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/users/profile-image", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func createAPIKeyForTest(t *testing.T, h http.Handler, auth map[string]string, perms []string) map[string]string {
	t.Helper()
	rr := doJSON(t, h, http.MethodPost, "/api/api-keys", "127.0.0.1:1", map[string]any{
		"name":        "test-key",
		"permissions": perms,
	}, auth)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create api key perms=%v: %d %s", perms, rr.Code, rr.Body.String())
	}
	body := decodeMap(t, rr)
	return map[string]string{"x-api-key": body["secret"].(string)}
}

func TestUserMeUpdateAndValidation(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	h := srv.Handler()
	admin := seedAdmin(t, store, "me@example.com", "MePass1234!")
	other := seedAdmin(t, store, "other@example.com", "OtherPass1!")
	auth := loginCookieHeader(t, h, admin.Email, "MePass1234!")

	// Invalid payloads rejected with 400.
	for _, body := range []map[string]any{
		{"email": ""},
		{"email": nil},
		{"email": "not-an-email"},
		{"email": "Alice <alice@example.com>"},
		{"email": strings.ToUpper(other.Email)}, // case-insensitive conflict
		{"avatarColor": "neon"},
		{"avatarColor": ""},
		{"name": 123},
	} {
		rr := doJSON(t, h, http.MethodPatch, "/api/users/me", "127.0.0.1:1", body, auth)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("PATCH /api/users/me body=%v expected 400, got %d: %s", body, rr.Code, rr.Body.String())
		}
	}

	// Update name, email, avatarColor.
	rr := doJSON(t, h, http.MethodPatch, "/api/users/me", "127.0.0.1:1", map[string]any{
		"name":        "Alice",
		"email":       "alice@example.com",
		"avatarColor": "purple",
	}, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("PATCH /api/users/me failed: %d %s", rr.Code, rr.Body.String())
	}
	updated := decodeMap(t, rr)
	if _, has := updated["hasProfileImage"]; has {
		t.Fatalf("UserAdminResponseDto must not contain hasProfileImage: %v", updated)
	}
	if updated["name"] != "Alice" || updated["email"] != "alice@example.com" || updated["avatarColor"] != "purple" {
		t.Fatalf("unexpected updated user: %v", updated)
	}
	if updated["updatedAt"] == admin.UpdatedAt {
		t.Fatalf("expected updatedAt to advance from %s", admin.UpdatedAt)
	}
	if updated["profileChangedAt"] != updated["updatedAt"] {
		t.Fatalf("expected profileChangedAt fallback to updatedAt: %v", updated)
	}

	// Null clears name and resets avatarColor to primary without touching email.
	rr = doJSON(t, h, http.MethodPatch, "/api/users/me", "127.0.0.1:1", map[string]any{
		"name":        nil,
		"avatarColor": nil,
	}, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("PATCH /api/users/me nulls failed: %d %s", rr.Code, rr.Body.String())
	}
	cleared := decodeMap(t, rr)
	if cleared["name"] != nil || cleared["avatarColor"] != "primary" || cleared["email"] != "alice@example.com" {
		t.Fatalf("unexpected cleared user: %v", cleared)
	}
}

func TestUserPreferencesPersistenceAndAvatarExtraction(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	h := srv.Handler()
	admin := seedAdmin(t, store, "prefs@example.com", "PrefsPass1!")
	auth := loginCookieHeader(t, h, admin.Email, "PrefsPass1!")

	// Default GET returns exact 13 blocks with folders/memories/sharedLinks/tags enabled.
	rr := doJSON(t, h, http.MethodGet, "/api/users/me/preferences", "127.0.0.1:1", nil, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET preferences failed: %d %s", rr.Code, rr.Body.String())
	}
	def := decodeMap(t, rr)
	assertKeys(t, "UserPreferencesResponseDto", def,
		"albums", "appriseNotifications", "cast", "download", "emailNotifications",
		"folders", "memories", "people", "purchase", "ratings", "recentlyAdded",
		"sharedLinks", "tags")
	if _, hasAvatar := def["avatar"]; hasAvatar {
		t.Fatalf("response must never contain avatar key: %v", def)
	}
	for _, k := range []string{"folders", "memories", "sharedLinks", "tags"} {
		blk := def[k].(map[string]any)
		if blk["enabled"] != true || blk["sidebarWeb"] != true {
			t.Fatalf("expected %s enabled=true & sidebarWeb=true, got %v", k, blk)
		}
	}

	// Boundary and enum validation errors.
	for _, bad := range []map[string]any{
		{"download": map[string]any{"archiveSize": 0}},
		{"memories": map[string]any{"duration": 0}},
		{"people": map[string]any{"minimumFaces": 0}},
		{"albums": map[string]any{"defaultAssetOrder": "random"}},
		{"people": map[string]any{"updateStrategy": "all"}},
		{"avatar": map[string]any{"color": "neon"}},
		{"avatar": map[string]any{"color": nil}},
		{"appriseNotifications": map[string]any{"tag": "bad tag!"}},
		{"appriseNotifications": map[string]any{"urls": []string{""}}},
	} {
		rr = doJSON(t, h, http.MethodPatch, "/api/users/me/preferences", "127.0.0.1:1", bad, auth)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("PATCH preferences bad=%v expected 400, got %d: %s", bad, rr.Code, rr.Body.String())
		}
	}

	// Partial PATCH updates prefs and extracts avatar.color onto users.avatar_color.
	rr = doJSON(t, h, http.MethodPatch, "/api/users/me/preferences", "127.0.0.1:1", map[string]any{
		"avatar":   map[string]any{"color": "blue"},
		"download": map[string]any{"archiveSize": 1024, "includeEmbeddedVideos": true},
		"memories": map[string]any{"duration": 10},
		"albums":   map[string]any{"defaultAssetOrder": "asc"},
		"tags":     map[string]any{"sidebarWeb": false},
		"ratings":  map[string]any{"enabled": true},
	}, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("PATCH preferences failed: %d %s", rr.Code, rr.Body.String())
	}
	res := decodeMap(t, rr)
	if _, hasAvatar := res["avatar"]; hasAvatar {
		t.Fatalf("PATCH response must not contain avatar key: %v", res)
	}
	if res["download"].(map[string]any)["archiveSize"].(float64) != 1024 {
		t.Fatalf("unexpected download prefs: %v", res["download"])
	}
	if res["memories"].(map[string]any)["duration"].(float64) != 10 || res["memories"].(map[string]any)["enabled"] != true {
		t.Fatalf("expected memories partial merge preserving enabled=true, got %v", res["memories"])
	}
	if res["tags"].(map[string]any)["enabled"] != true || res["tags"].(map[string]any)["sidebarWeb"] != false {
		t.Fatalf("unexpected tags prefs: %v", res["tags"])
	}

	// Verify DB column preferences_json does not contain "avatar" and avatar_color/updated_at updated.
	u, err := store.GetUserByID(context.Background(), admin.ID)
	if err != nil {
		t.Fatalf("reload user: %v", err)
	}
	if u.AvatarColor != "blue" {
		t.Fatalf("expected users.avatar_color=blue, got %q", u.AvatarColor)
	}
	if u.UpdatedAt == admin.UpdatedAt {
		t.Fatalf("expected users.updated_at to advance")
	}
	if strings.Contains(u.PreferencesJSON, `"avatar"`) {
		t.Fatalf("preferences_json must not store avatar key: %s", u.PreferencesJSON)
	}

	// Second GET returns persisted preferences.
	rr = doJSON(t, h, http.MethodGet, "/api/users/me/preferences", "127.0.0.1:1", nil, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("re-GET preferences failed: %d", rr.Code)
	}
	persisted := decodeMap(t, rr)
	if persisted["albums"].(map[string]any)["defaultAssetOrder"] != "asc" ||
		persisted["ratings"].(map[string]any)["enabled"] != true {
		t.Fatalf("preferences not persisted: %v", persisted)
	}
}

func TestProfileImageOutputPointsAndIncrementalSync(t *testing.T) {
	srv, store, cfg, _ := newTestEnv(t, nil)
	h := srv.Handler()
	admin := seedAdmin(t, store, "avatar@example.com", "AvatarPass1!")
	auth := loginCookieHeader(t, h, admin.Email, "AvatarPass1!")
	asset := seedStackAsset(t, store, admin.ID, "p.jpg", "2026-12-12T10:00:00Z", "timeline", "")

	// Seed an album so we can also confirm albumUsers[0].user mirrors owner DTO.
	albRR := doJSON(t, h, http.MethodPost, "/api/albums", "127.0.0.1:1", map[string]any{"albumName": "ProfileTest"}, auth)
	if albRR.Code != http.StatusCreated {
		t.Fatalf("create album: %d %s", albRR.Code, albRR.Body.String())
	}
	albumID := decodeMap(t, albRR)["id"].(string)

	// Missing avatar returns 404.
	if rr := doJSON(t, h, http.MethodGet, "/api/users/"+admin.ID+"/profile-image", "127.0.0.1:1", nil, auth); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 before upload, got %d", rr.Code)
	}

	// Reject bad field, empty file, invalid magic bytes, and >10 MiB payload.
	if rr := doMultipartProfileImage(t, h, "wrong", "a.png", makeTinyPNG(t), auth); rr.Code != http.StatusBadRequest {
		t.Fatalf("wrong field expected 400, got %d", rr.Code)
	}
	if rr := doMultipartProfileImage(t, h, "file", "empty.png", nil, auth); rr.Code != http.StatusBadRequest {
		t.Fatalf("empty file expected 400, got %d", rr.Code)
	}
	if rr := doMultipartProfileImage(t, h, "file", "evil.gif", []byte("GIF89a..."), auth); rr.Code != http.StatusBadRequest {
		t.Fatalf("gif expected 400, got %d", rr.Code)
	}
	if rr := doMultipartProfileImage(t, h, "file", "evil.svg", []byte("<svg></svg>"), auth); rr.Code != http.StatusBadRequest {
		t.Fatalf("svg expected 400, got %d", rr.Code)
	}
	oversized := append([]byte{0xFF, 0xD8, 0xFF}, bytes.Repeat([]byte{0x00}, (10<<20))...)
	if rr := doMultipartProfileImage(t, h, "file", "big.jpg", oversized, auth); rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized expected 413, got %d", rr.Code)
	}

	// Initial Sync v2 + ack before avatar upload.
	initRR := doJSON(t, h, http.MethodPost, "/api/sync/stream", "127.0.0.1:1", map[string]any{
		"types": []string{"AuthUsersV2", "UsersV1"},
		"reset": true,
	}, auth)
	if initRR.Code != http.StatusOK {
		t.Fatalf("init sync failed: %d %s", initRR.Code, initRR.Body.String())
	}
	initEvents := parseJSONLStream(t, initRR.Body.Bytes())
	var acks []string
	for _, ev := range initEvents {
		if ev.Type == "AuthUserV2" && ev.Data["hasProfileImage"] != false {
			t.Fatalf("expected hasProfileImage=false initially, got %v", ev.Data)
		}
		if ev.Type != "SyncCompleteV1" {
			acks = append(acks, ev.Ack)
		}
	}
	ackRR := doJSON(t, h, http.MethodPost, "/api/sync/ack", "127.0.0.1:1", map[string]any{"acks": acks}, auth)
	if ackRR.Code != http.StatusNoContent {
		t.Fatalf("ack init sync: %d %s", ackRR.Code, ackRR.Body.String())
	}

	// Upload PNG avatar.
	pngBytes := makeTinyPNG(t)
	upRR := doMultipartProfileImage(t, h, "file", "avatar.png", pngBytes, auth)
	if upRR.Code != http.StatusCreated {
		t.Fatalf("upload png failed: %d %s", upRR.Code, upRR.Body.String())
	}
	upBody := decodeMap(t, upRR)
	assertKeys(t, "CreateProfileImageResponseDto", upBody, "profileChangedAt", "profileImagePath", "userId")
	pngPath := upBody["profileImagePath"].(string)
	pngChangedAt := upBody["profileChangedAt"].(string)
	if upBody["userId"] != admin.ID || !strings.HasSuffix(pngPath, ".png") {
		t.Fatalf("unexpected upload response: %v", upBody)
	}

	// Serve PNG with ETag/304.
	getRR := doJSON(t, h, http.MethodGet, "/api/users/"+admin.ID+"/profile-image", "127.0.0.1:1", nil, auth)
	if getRR.Code != http.StatusOK || getRR.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("get png failed: code=%d ct=%q", getRR.Code, getRR.Header().Get("Content-Type"))
	}
	if !bytes.Equal(getRR.Body.Bytes(), pngBytes) {
		t.Fatalf("served png body mismatch")
	}
	etag1 := getRR.Header().Get("ETag")
	if etag1 == "" {
		t.Fatal("missing ETag")
	}
	condHeaders := make(map[string]string, len(auth)+1)
	for k, v := range auth {
		condHeaders[k] = v
	}
	condHeaders["If-None-Match"] = etag1
	notMod := doJSON(t, h, http.MethodGet, "/api/users/"+admin.ID+"/profile-image", "127.0.0.1:1", nil, condHeaders)
	if notMod.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for matching ETag, got %d", notMod.Code)
	}

	// Replace with JPEG -> old .png removed, ETag changes.
	jpgBytes := makeTestJPEG(t, 42)
	upRR = doMultipartProfileImage(t, h, "file", "avatar.jpg", jpgBytes, auth)
	if upRR.Code != http.StatusCreated {
		t.Fatalf("upload jpg failed: %d %s", upRR.Code, upRR.Body.String())
	}
	if _, err := os.Stat(filepath.Join(cfg.ProfilesDir(), admin.ID+".png")); !os.IsNotExist(err) {
		t.Fatalf("expected old .png removed, err=%v", err)
	}
	jpgPath := decodeMap(t, upRR)["profileImagePath"].(string)
	if !strings.HasSuffix(jpgPath, ".jpg") {
		t.Fatalf("expected .jpg path, got %q", jpgPath)
	}
	getJPG := doJSON(t, h, http.MethodGet, "/api/users/"+admin.ID+"/profile-image", "127.0.0.1:1", nil, auth)
	if getJPG.Code != http.StatusOK || getJPG.Header().Get("Content-Type") != "image/jpeg" || getJPG.Header().Get("ETag") == etag1 {
		t.Fatalf("unexpected jpg serve: code=%d ct=%q etag=%q", getJPG.Code, getJPG.Header().Get("Content-Type"), getJPG.Header().Get("ETag"))
	}

	// Replace with WebP -> old .jpg removed.
	webpBytes := makeTinyWebP()
	upRR = doMultipartProfileImage(t, h, "file", "avatar.webp", webpBytes, auth)
	if upRR.Code != http.StatusCreated {
		t.Fatalf("upload webp failed: %d %s", upRR.Code, upRR.Body.String())
	}
	webpBody := decodeMap(t, upRR)
	webpPath := webpBody["profileImagePath"].(string)
	webpChangedAt := webpBody["profileChangedAt"].(string)
	if webpChangedAt == pngChangedAt {
		t.Fatalf("expected profileChangedAt to advance")
	}
	if _, err := os.Stat(filepath.Join(cfg.ProfilesDir(), admin.ID+".jpg")); !os.IsNotExist(err) {
		t.Fatalf("expected old .jpg removed, err=%v", err)
	}
	getWebP := doJSON(t, h, http.MethodGet, "/api/users/"+admin.ID+"/profile-image", "127.0.0.1:1", nil, auth)
	if getWebP.Code != http.StatusOK || getWebP.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("unexpected webp serve: code=%d ct=%q", getWebP.Code, getWebP.Header().Get("Content-Type"))
	}

	// Update avatar color via preferences so all 4 DTO outputs reflect both avatarColor and profileImagePath.
	if rr := doJSON(t, h, http.MethodPatch, "/api/users/me/preferences", "127.0.0.1:1", map[string]any{
		"avatar": map[string]any{"color": "green"},
	}, auth); rr.Code != http.StatusOK {
		t.Fatalf("patch avatar color via preferences: %d %s", rr.Code, rr.Body.String())
	}

	// 1. UserAdminResponseDto
	me := decodeMap(t, doJSON(t, h, http.MethodGet, "/api/users/me", "127.0.0.1:1", nil, auth))
	if me["avatarColor"] != "green" || me["profileImagePath"] != webpPath || me["profileChangedAt"] != webpChangedAt {
		t.Fatalf("unexpected GET /api/users/me: %v", me)
	}
	if _, has := me["hasProfileImage"]; has {
		t.Fatalf("UserAdminResponseDto must not contain hasProfileImage")
	}

	// 2. LoginResponseDto
	loginRR := doJSON(t, h, http.MethodPost, "/api/auth/login", "127.0.0.1:1", map[string]string{
		"email": admin.Email, "password": "AvatarPass1!",
	}, nil)
	if loginRR.Code != http.StatusCreated {
		t.Fatalf("login failed: %d", loginRR.Code)
	}
	loginBody := decodeMap(t, loginRR)
	assertKeys(t, "LoginResponseDto", loginBody,
		"accessToken", "isAdmin", "isOnboarded", "name", "profileImagePath",
		"shouldChangePassword", "userEmail", "userId")
	if loginBody["profileImagePath"] != webpPath {
		t.Fatalf("expected LoginResponseDto.profileImagePath=%q, got %v", webpPath, loginBody["profileImagePath"])
	}

	// 3. Asset owner (GetAsset & SearchMetadata) and Album owner
	checkOwner := func(label string, owner map[string]any) {
		t.Helper()
		if owner["avatarColor"] != "green" || owner["profileImagePath"] != webpPath || owner["profileChangedAt"] != webpChangedAt {
			t.Fatalf("%s owner mismatch: %v", label, owner)
		}
		if _, has := owner["hasProfileImage"]; has {
			t.Fatalf("%s owner must not contain hasProfileImage", label)
		}
	}
	assetResp := decodeMap(t, doJSON(t, h, http.MethodGet, "/api/assets/"+asset.ID, "127.0.0.1:1", nil, auth))
	checkOwner("GetAsset", assetResp["owner"].(map[string]any))

	searchRR := doJSON(t, h, http.MethodPost, "/api/search/metadata", "127.0.0.1:1", map[string]any{}, auth)
	if searchRR.Code != http.StatusOK {
		t.Fatalf("search failed: %d %s", searchRR.Code, searchRR.Body.String())
	}
	searchItems := decodeMap(t, searchRR)["assets"].(map[string]any)["items"].([]any)
	checkOwner("SearchMetadata", searchItems[0].(map[string]any)["owner"].(map[string]any))

	albumResp := decodeMap(t, doJSON(t, h, http.MethodGet, "/api/albums/"+albumID, "127.0.0.1:1", nil, auth))
	albumUser := albumResp["albumUsers"].([]any)[0].(map[string]any)["user"].(map[string]any)
	checkOwner("GetAlbum", albumUser)

	// 4. Non-reset incremental Sync v2 delivers updated avatarColor, hasProfileImage=true, profileChangedAt (no profileImagePath).
	incRR := doJSON(t, h, http.MethodPost, "/api/sync/stream", "127.0.0.1:1", map[string]any{
		"types": []string{"AuthUsersV2", "UsersV1"},
		"reset": false,
	}, auth)
	if incRR.Code != http.StatusOK {
		t.Fatalf("incremental sync failed: %d %s", incRR.Code, incRR.Body.String())
	}
	incEvents := parseJSONLStream(t, incRR.Body.Bytes())
	var userEvents []parsedSyncEvent
	for _, ev := range incEvents {
		if ev.Type == "AuthUserV2" || ev.Type == "UserV1" {
			userEvents = append(userEvents, ev)
		}
	}
	if len(userEvents) != 2 {
		t.Fatalf("expected 2 incremental user sync events, got %d: %+v", len(userEvents), incEvents)
	}
	acks = nil
	for _, ev := range userEvents {
		if ev.Data["avatarColor"] != "green" || ev.Data["hasProfileImage"] != true || ev.Data["profileChangedAt"] != webpChangedAt {
			t.Fatalf("unexpected incremental %s event: %v", ev.Type, ev.Data)
		}
		if _, has := ev.Data["profileImagePath"]; has {
			t.Fatalf("%s must not contain profileImagePath", ev.Type)
		}
		acks = append(acks, ev.Ack)
	}
	if rr := doJSON(t, h, http.MethodPost, "/api/sync/ack", "127.0.0.1:1", map[string]any{"acks": acks}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("ack incremental sync: %d", rr.Code)
	}

	// DELETE /api/users/profile-image removes file, returns 204, GET returns 404, incremental sync pushes hasProfileImage=false.
	delRR := doJSON(t, h, http.MethodDelete, "/api/users/profile-image", "127.0.0.1:1", nil, auth)
	if delRR.Code != http.StatusNoContent {
		t.Fatalf("delete profile image expected 204, got %d: %s", delRR.Code, delRR.Body.String())
	}
	if _, err := os.Stat(filepath.Join(cfg.ProfilesDir(), admin.ID+".webp")); !os.IsNotExist(err) {
		t.Fatalf("expected .webp removed from disk, err=%v", err)
	}
	if rr := doJSON(t, h, http.MethodGet, "/api/users/"+admin.ID+"/profile-image", "127.0.0.1:1", nil, auth); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after delete, got %d", rr.Code)
	}
	afterDelRR := doJSON(t, h, http.MethodPost, "/api/sync/stream", "127.0.0.1:1", map[string]any{
		"types": []string{"AuthUsersV2", "UsersV1"},
		"reset": false,
	}, auth)
	if afterDelRR.Code != http.StatusOK {
		t.Fatalf("post-delete sync failed: %d %s", afterDelRR.Code, afterDelRR.Body.String())
	}
	afterDelEvents := parseJSONLStream(t, afterDelRR.Body.Bytes())
	var afterDelUserEvents []parsedSyncEvent
	for _, ev := range afterDelEvents {
		if ev.Type == "AuthUserV2" || ev.Type == "UserV1" {
			afterDelUserEvents = append(afterDelUserEvents, ev)
		}
	}
	if len(afterDelUserEvents) != 2 {
		t.Fatalf("expected 2 sync events after delete, got %d: %+v", len(afterDelUserEvents), afterDelEvents)
	}
	for _, ev := range afterDelUserEvents {
		if ev.Data["hasProfileImage"] != false || ev.Data["profileChangedAt"] == webpChangedAt {
			t.Fatalf("expected hasProfileImage=false and refreshed profileChangedAt on %s, got %v", ev.Type, ev.Data)
		}
	}
}

func TestProfileAPIKeyPermissions(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	h := srv.Handler()
	admin := seedAdmin(t, store, "perm-profile@example.com", "PermPass123!")
	auth := loginCookieHeader(t, h, admin.Email, "PermPass123!")

	roKey := createAPIKeyForTest(t, h, auth, []string{"user.read", "userPreference.read", "userProfileImage.read"})
	updUserKey := createAPIKeyForTest(t, h, auth, []string{"user.update"})
	updPrefKey := createAPIKeyForTest(t, h, auth, []string{"userPreference.update"})
	updImgKey := createAPIKeyForTest(t, h, auth, []string{"userProfileImage.update"})
	delImgKey := createAPIKeyForTest(t, h, auth, []string{"userProfileImage.delete"})

	pngBytes := makeTinyPNG(t)

	// Read-only key is forbidden on all 4 mutating routes.
	if rr := doJSON(t, h, http.MethodPatch, "/api/users/me", "127.0.0.1:1", map[string]any{"name": "Nope"}, roKey); rr.Code != http.StatusForbidden {
		t.Fatalf("roKey PATCH /api/users/me expected 403, got %d", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodPatch, "/api/users/me/preferences", "127.0.0.1:1", map[string]any{"ratings": map[string]any{"enabled": true}}, roKey); rr.Code != http.StatusForbidden {
		t.Fatalf("roKey PATCH /api/users/me/preferences expected 403, got %d", rr.Code)
	}
	if rr := doMultipartProfileImage(t, h, "file", "a.png", pngBytes, roKey); rr.Code != http.StatusForbidden {
		t.Fatalf("roKey POST /api/users/profile-image expected 403, got %d", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodDelete, "/api/users/profile-image", "127.0.0.1:1", nil, roKey); rr.Code != http.StatusForbidden {
		t.Fatalf("roKey DELETE /api/users/profile-image expected 403, got %d", rr.Code)
	}

	// Each scoped key succeeds only on its mapped route.
	if rr := doJSON(t, h, http.MethodPatch, "/api/users/me", "127.0.0.1:1", map[string]any{"name": "OK"}, updUserKey); rr.Code != http.StatusOK {
		t.Fatalf("updUserKey PATCH /api/users/me expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, h, http.MethodPatch, "/api/users/me/preferences", "127.0.0.1:1", map[string]any{"ratings": map[string]any{"enabled": true}}, updUserKey); rr.Code != http.StatusForbidden {
		t.Fatalf("updUserKey must not patch preferences, got %d", rr.Code)
	}

	if rr := doJSON(t, h, http.MethodPatch, "/api/users/me/preferences", "127.0.0.1:1", map[string]any{"ratings": map[string]any{"enabled": true}}, updPrefKey); rr.Code != http.StatusOK {
		t.Fatalf("updPrefKey PATCH preferences expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if rr := doMultipartProfileImage(t, h, "file", "a.png", pngBytes, updPrefKey); rr.Code != http.StatusForbidden {
		t.Fatalf("updPrefKey must not upload profile image, got %d", rr.Code)
	}

	if rr := doMultipartProfileImage(t, h, "file", "a.png", pngBytes, updImgKey); rr.Code != http.StatusCreated {
		t.Fatalf("updImgKey POST profile-image expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, h, http.MethodDelete, "/api/users/profile-image", "127.0.0.1:1", nil, updImgKey); rr.Code != http.StatusForbidden {
		t.Fatalf("updImgKey must not delete profile image, got %d", rr.Code)
	}

	if rr := doJSON(t, h, http.MethodDelete, "/api/users/profile-image", "127.0.0.1:1", nil, delImgKey); rr.Code != http.StatusNoContent {
		t.Fatalf("delImgKey DELETE profile-image expected 204, got %d: %s", rr.Code, rr.Body.String())
	}

	// Verify GET /api/users/{id}/profile-image works with read-only key too (after re-uploading).
	if rr := doMultipartProfileImage(t, h, "file", "a.png", pngBytes, updImgKey); rr.Code != http.StatusCreated {
		t.Fatalf("re-upload failed: %d", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodGet, "/api/users/"+admin.ID+"/profile-image", "127.0.0.1:1", nil, roKey); rr.Code != http.StatusOK {
		t.Fatalf("roKey GET profile-image expected 200, got %d", rr.Code)
	}
	_ = json.Unmarshal
}
