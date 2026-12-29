package e2e

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"testing"
)

func TestProfileOpenAPIContract(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	user := env.SeedUser("profile-openapi@example.com", "Profile OpenAPI", "ProfilePass1!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "ProfilePass1!"); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	// Upload one asset so GET /api/assets/{id} validates owner UserResponseDto.
	img := MakeEXIFJPEG(t, 200, 150, color.RGBA{R: 50, G: 100, B: 180, A: 255}, "Apple", "iPhone 15", "2026:12:12 10:00:00")
	sum := sha1.Sum(img)
	code, uploaded, err := ios.UploadAsset("owner.jpg", img, map[string]string{
		"fileCreatedAt":  "2026-12-12T10:00:00Z",
		"fileModifiedAt": "2026-12-12T10:00:00Z",
	}, base64.StdEncoding.EncodeToString(sum[:]))
	if err != nil || code != http.StatusCreated {
		t.Fatalf("upload failed: code=%d err=%v", code, err)
	}

	// 1. PATCH /api/users/me
	var me map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPatch, "/api/users/me", map[string]any{
		"name":        "New Name",
		"avatarColor": "orange",
	}, &me); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/users/me failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 2. GET /api/users/me/preferences
	var prefs map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/users/me/preferences", nil, &prefs); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/users/me/preferences failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 3. PATCH /api/users/me/preferences (with avatar.color extraction)
	if resp, raw, err := ios.DoJSON(http.MethodPatch, "/api/users/me/preferences", map[string]any{
		"avatar":   map[string]any{"color": "green"},
		"memories": map[string]any{"duration": 8},
		"tags":     map[string]any{"enabled": true, "sidebarWeb": true},
	}, &prefs); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/users/me/preferences failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if _, hasAvatar := prefs["avatar"]; hasAvatar {
		t.Fatalf("preferences response must not contain avatar key: %v", prefs)
	}

	// 4. POST /api/users/profile-image
	p := image.NewRGBA(image.Rect(0, 0, 8, 8))
	p.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, p); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "avatar.png")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	_, _ = fw.Write(pngBuf.Bytes())
	_ = mw.Close()

	resp, raw, err := ios.Do(http.MethodPost, "/api/users/profile-image", &body, map[string]string{
		"Content-Type": mw.FormDataContentType(),
	})
	if err != nil {
		t.Fatalf("POST /api/users/profile-image: %v", err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/users/profile-image expected 201, got %d: %s", resp.StatusCode, string(raw))
	}

	// 5. GET /api/users/{id}/profile-image
	if resp, _, err := ios.Do(http.MethodGet, "/api/users/"+user.ID+"/profile-image", nil, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET profile-image failed: resp=%v err=%v", resp, err)
	}

	// 6. Verify asset owner & login DTO match OpenAPI
	var asset map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/assets/"+uploaded.ID, nil, &asset); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET asset failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if asset["owner"].(map[string]any)["avatarColor"] != "green" {
		t.Fatalf("expected asset owner avatarColor=green, got %v", asset["owner"])
	}

	// 7. Sync v2 AuthUsersV2 / UsersV1 carry real avatarColor + hasProfileImage=true
	events, err := ios.SyncStream(true, []string{"AuthUsersV2", "UsersV1"})
	if err != nil {
		t.Fatalf("SyncStream failed: %v", err)
	}
	seenAuth, seenUser := false, false
	var acks []string
	for _, ev := range events {
		if ev.Type == "SyncCompleteV1" || ev.Type == "SyncResetV1" {
			continue
		}
		if ev.Type == "AuthUserV2" {
			seenAuth = true
		}
		if ev.Type == "UserV1" {
			seenUser = true
		}
		if ev.Data["avatarColor"] != "green" || ev.Data["hasProfileImage"] != true {
			t.Fatalf("unexpected %s sync payload: %v", ev.Type, ev.Data)
		}
		acks = append(acks, ev.Ack)
	}
	if !seenAuth || !seenUser {
		t.Fatalf("expected both AuthUserV2 and UserV1 events, got %+v", events)
	}
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/sync/ack", map[string]any{"acks": acks}, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("ack sync failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 8. DELETE /api/users/profile-image -> incremental non-reset Sync v2 picks up hasProfileImage=false
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/users/profile-image", nil, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE profile-image failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	incEvents, err := ios.SyncStream(false, []string{"AuthUsersV2", "UsersV1"})
	if err != nil {
		t.Fatalf("incremental SyncStream failed: %v", err)
	}
	incCount := 0
	for _, ev := range incEvents {
		if ev.Type != "AuthUserV2" && ev.Type != "UserV1" {
			continue
		}
		incCount++
		if ev.Data["hasProfileImage"] != false {
			t.Fatalf("expected hasProfileImage=false after delete on %s, got %v", ev.Type, ev.Data)
		}
	}
	if incCount != 2 {
		t.Fatalf("expected 2 incremental user sync events after delete, got %d: %+v", incCount, incEvents)
	}
}
