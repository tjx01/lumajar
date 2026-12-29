package e2e

import (
	"crypto/sha1"
	"encoding/base64"
	"image/color"
	"net/http"
	"strings"
	"testing"

	"github.com/tjx01/lumajar/internal/config"
)

func TestSessionResetKeyRotateOnboardingAndConfigDefaultsOpenAPIContract(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{
		ModifyConfig: func(cfg *config.Config) {
			cfg.ExternalDomain = "https://runtime.example.com"
			cfg.TrashDays = 9
			cfg.Map = config.MapConfig{
				Enabled:    true,
				LightStyle: "https://tiles.example.com/light",
				DarkStyle:  "https://tiles.example.com/dark",
			}
		},
	})
	ios := env.NewIOSClient()

	// 1. Fresh admin sign-up leaves isOnboarded=false.
	var created map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/auth/admin-sign-up", map[string]any{
		"email":    "t4-openapi@example.com",
		"name":     "T4 OpenAPI",
		"password": "StrongPassword1!",
	}, &created); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("admin-sign-up failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	loginRes, err := ios.Login("t4-openapi@example.com", "StrongPassword1!")
	if err != nil {
		t.Fatalf("login failed: %v", err)
	}
	if loginRes["isOnboarded"] != false {
		t.Fatalf("expected initial login isOnboarded=false, got %v", loginRes["isOnboarded"])
	}

	// 2. Onboarding GET/PUT/DELETE OpenAPI contract and sync with login/server config.
	var ob map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/users/me/onboarding", nil, &ob); err != nil || resp.StatusCode != http.StatusOK || ob["isOnboarded"] != false {
		t.Fatalf("GET onboarding failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodPut, "/api/users/me/onboarding", map[string]any{"isOnboarded": true}, &ob); err != nil || resp.StatusCode != http.StatusOK || ob["isOnboarded"] != true {
		t.Fatalf("PUT onboarding failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	var srvCfg map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/server/config", nil, &srvCfg); err != nil || resp.StatusCode != http.StatusOK || srvCfg["isOnboarded"] != true {
		t.Fatalf("server/config after onboarding failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/users/me/onboarding", nil, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE onboarding failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 3. Static /public/config/defaults and /config/defaults pass OpenAPI validation and exclude runtime config.
	anon := env.NewIOSClient()
	var pubDef map[string]any
	if resp, raw, err := anon.DoJSON(http.MethodGet, "/api/public/config/defaults", nil, &pubDef); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/public/config/defaults failed: resp=%v err=%v body=%s", resp, err, string(raw))
	} else if strings.Contains(string(raw), "tiles.example.com") {
		t.Fatalf("public config defaults leaked runtime map style: %s", string(raw))
	}
	var usrDef map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/config/defaults", nil, &usrDef); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/config/defaults failed: resp=%v err=%v body=%s", resp, err, string(raw))
	} else if strings.Contains(string(raw), "runtime.example.com") ||
		usrDef["trash"].(map[string]any)["days"] != float64(30) ||
		usrDef["reverseGeocoding"].(map[string]any)["enabled"] != true {
		t.Fatalf("user config defaults leaked runtime config or wrong defaults: %s", string(raw))
	}

	// 4. PATCH /api/sessions/{id} triggers SyncResetV1 on next sync stream and resets flag.
	img := MakeEXIFJPEG(t, 120, 90, color.RGBA{R: 120, G: 80, B: 200, A: 255}, "Canon", "R6", "2026:12:20 12:00:00")
	sum := sha1.Sum(img)
	if code, _, err := ios.UploadAsset("reset.jpg", img, map[string]string{
		"fileCreatedAt":  "2026-12-20T12:00:00Z",
		"fileModifiedAt": "2026-12-20T12:00:00Z",
	}, base64.StdEncoding.EncodeToString(sum[:])); err != nil || code != http.StatusCreated {
		t.Fatalf("upload failed: code=%d err=%v", code, err)
	}
	events, err := ios.SyncStream(true, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("initial sync failed: %v", err)
	}
	var acks []string
	for _, ev := range events {
		if ev.Type == "AssetV2" {
			acks = append(acks, ev.Ack)
		}
	}
	if len(acks) != 1 {
		t.Fatalf("expected 1 AssetV2 ack, got %d", len(acks))
	}
	if err := ios.PostSyncAck(acks); err != nil {
		t.Fatalf("ack failed: %v", err)
	}

	var sessions []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/sessions", nil, &sessions); err != nil || resp.StatusCode != http.StatusOK || len(sessions) != 1 {
		t.Fatalf("GET /api/sessions failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	sessID := sessions[0]["id"].(string)

	var patched map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPatch, "/api/sessions/"+sessID, map[string]any{"isPendingSyncReset": true}, &patched); err != nil || resp.StatusCode != http.StatusOK || patched["isPendingSyncReset"] != true {
		t.Fatalf("PATCH /api/sessions/{id} failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	resetEvents, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("remote reset sync stream failed: %v", err)
	}
	if len(resetEvents) < 2 || resetEvents[0].Type != "SyncResetV1" {
		t.Fatalf("expected SyncResetV1 first on remote reset, got %+v", resetEvents)
	}

	// 5. POST /api/api-keys/{id}/rotate OpenAPI contract and old key invalidation.
	var keyCreated map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/api-keys", map[string]any{
		"name": "rotate-test", "permissions": []string{"asset.read", "album.read"},
	}, &keyCreated); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/api-keys failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	keyID := keyCreated["id"].(string)
	oldSecret := keyCreated["secret"].(string)

	var rotated map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/api-keys/"+keyID+"/rotate", nil, &rotated); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/api-keys/{id}/rotate failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	newSecret := rotated["secret"].(string)
	if rotated["id"] != keyID || newSecret == oldSecret {
		t.Fatalf("unexpected rotated response: %+v", rotated)
	}

	reqOld, _ := http.NewRequest(http.MethodGet, env.BaseURL+"/api/albums", nil)
	reqOld.Header.Set("x-api-key", oldSecret)
	respOld, err := http.DefaultClient.Do(reqOld)
	if err != nil {
		t.Fatalf("old key request failed: %v", err)
	}
	_ = respOld.Body.Close()
	if respOld.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old key expected 401, got %d", respOld.StatusCode)
	}

	reqNew, _ := http.NewRequest(http.MethodGet, env.BaseURL+"/api/albums", nil)
	reqNew.Header.Set("x-api-key", newSecret)
	respNew, err := http.DefaultClient.Do(reqNew)
	if err != nil {
		t.Fatalf("new key request failed: %v", err)
	}
	_ = respNew.Body.Close()
	if respNew.StatusCode != http.StatusOK {
		t.Fatalf("new key expected 200, got %d", respNew.StatusCode)
	}
}
