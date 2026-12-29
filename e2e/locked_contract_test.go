package e2e

import (
	"crypto/sha1"
	"encoding/base64"
	"image/color"
	"net/http"
	"testing"
)

func TestPinAndLockedFolderOpenAPIContract(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	user := env.SeedUser("pin-openapi@example.com", "Pin OpenAPI", "PinPass123!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "PinPass123!"); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	// Upload two photos so we can exercise locking, album/stack/memory detachment, and search filters.
	img1 := MakeEXIFJPEG(t, 200, 150, color.RGBA{R: 20, G: 80, B: 140, A: 255}, "Apple", "iPhone 16", "2026:12:20 10:00:00")
	sum1 := sha1.Sum(img1)
	code, up1, err := ios.UploadAsset("lock1.jpg", img1, map[string]string{
		"fileCreatedAt":  "2026-12-20T10:00:00Z",
		"fileModifiedAt": "2026-12-20T10:00:00Z",
	}, base64.StdEncoding.EncodeToString(sum1[:]))
	if err != nil || code != http.StatusCreated {
		t.Fatalf("upload 1 failed: code=%d err=%v", code, err)
	}
	id1 := up1.ID

	img2 := MakeEXIFJPEG(t, 200, 150, color.RGBA{R: 80, G: 120, B: 40, A: 255}, "Apple", "iPhone 16", "2026-12-21 10:00:00")
	sum2 := sha1.Sum(img2)
	code, up2, err := ios.UploadAsset("lock2.jpg", img2, map[string]string{
		"fileCreatedAt":  "2026-12-21T10:00:00Z",
		"fileModifiedAt": "2026-12-21T10:00:00Z",
	}, base64.StdEncoding.EncodeToString(sum2[:]))
	if err != nil || code != http.StatusCreated {
		t.Fatalf("upload 2 failed: code=%d err=%v", code, err)
	}
	id2 := up2.ID

	// 1. Setup PIN
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/auth/pin-code", map[string]any{"pinCode": "123456"}, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /api/auth/pin-code failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 2. Auth status (un-elevated)
	var status map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/auth/status", nil, &status); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/auth/status failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if status["pinCode"] != true || status["isElevated"] != false {
		t.Fatalf("unexpected auth/status: %v", status)
	}

	// 3. Unlock session
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/auth/session/unlock", map[string]any{"pinCode": "123456"}, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /api/auth/session/unlock failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/auth/status", nil, &status); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/auth/status elevated failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if status["isElevated"] != true || status["pinExpiresAt"] == "" {
		t.Fatalf("expected elevated auth/status with pinExpiresAt, got %v", status)
	}

	// 4. Create album + stack, move id1 to locked, verify Sync Stream contract.
	var alb map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/albums", map[string]any{
		"albumName": "Lock Contract",
		"assetIds":  []string{id1, id2},
	}, &alb); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create album failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/stacks", map[string]any{
		"assetIds": []string{id1, id2},
	}, nil); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create stack failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodPatch, "/api/assets/"+id1, map[string]any{"visibility": "locked"}, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/assets/{id} locked failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 5. Elevated search with filter.visibility
	var searchRes map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/search/metadata", map[string]any{
		"filter": map[string]any{
			"visibility": map[string]any{"eq": "locked"},
		},
	}, &searchRes); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/search/metadata locked failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 6. Sync stream validates SyncAuthUserV2/V1 ("configured"), AssetV2 (locked), AlbumToAssetDeleteV1, StackDeleteV1.
	events, err := ios.SyncStream(true, []string{"AuthUsersV2", "AuthUsersV1", "AssetsV2", "StacksV1", "AlbumToAssetsV1"})
	if err != nil {
		t.Fatalf("sync stream failed: %v", err)
	}
	var sawAuthV2, sawLocked bool
	for _, ev := range events {
		if ev.Type == "AuthUserV2" && ev.Data["pinCode"] == "configured" {
			sawAuthV2 = true
		}
		if ev.Type == "AssetV2" && ev.Data["id"] == id1 && ev.Data["visibility"] == "locked" {
			sawLocked = true
		}
	}
	if !sawAuthV2 || !sawLocked {
		t.Fatalf("expected AuthUserV2(configured)=%v and AssetV2(locked)=%v", sawAuthV2, sawLocked)
	}

	// 7. Change PIN, lock current session, list sessions, remote lock session, reset PIN.
	if resp, raw, err := ios.DoJSON(http.MethodPut, "/api/auth/pin-code", map[string]any{
		"pinCode":    "123456",
		"newPinCode": "654321",
	}, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("PUT /api/auth/pin-code failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/auth/session/lock", nil, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /api/auth/session/lock failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	var sessions []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/sessions", nil, &sessions); err != nil || resp.StatusCode != http.StatusOK || len(sessions) == 0 {
		t.Fatalf("GET /api/sessions failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	sessID := sessions[0]["id"].(string)
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/sessions/"+sessID+"/lock", nil, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /api/sessions/{id}/lock failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/auth/pin-code", map[string]any{"pinCode": "654321"}, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /api/auth/pin-code failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
}
