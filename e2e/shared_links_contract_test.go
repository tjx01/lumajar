package e2e

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"image/color"
	"io"
	"net/http"
	"net/http/cookiejar"
	"testing"

	"github.com/tjx01/lumajar/internal/config"
)

func TestSharedLinksOpenAPIContract(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{
		ModifyConfig: func(c *config.Config) {
			c.ExternalDomain = "https://photo.example.com"
		},
	})
	user := env.SeedUser("sl@example.com", "Share User", "SharePass123!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "SharePass123!"); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	// Upload one photo.
	imgBytes := MakeEXIFJPEG(t, 320, 240, color.RGBA{R: 40, G: 130, B: 200, A: 255}, "Apple", "iPhone 15", "2026:12:01 12:00:00")
	sum := sha1.Sum(imgBytes)
	upCode, upRes, err := ios.UploadAsset("shared.jpg", imgBytes, map[string]string{
		"fileCreatedAt":  "2026-12-01T12:00:00Z",
		"fileModifiedAt": "2026-12-01T12:00:00Z",
	}, base64.StdEncoding.EncodeToString(sum[:]))
	if err != nil || upCode != http.StatusCreated {
		t.Fatalf("upload failed: code=%d err=%v", upCode, err)
	}
	assetID := upRes.ID

	// Create album.
	var album struct {
		ID string `json:"id"`
	}
	resp, raw, err := ios.DoJSON(http.MethodPost, "/api/albums", map[string]any{
		"albumName": "Holiday",
		"assetIds":  []string{assetID},
	}, &album)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create album failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// Config endpoints validate cleanly against OpenAPI.
	for _, p := range []string{"/api/config", "/api/server/config", "/api/users/me/preferences"} {
		resp, raw, err := ios.DoJSON(http.MethodGet, p, nil, nil)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s failed: resp=%v err=%v body=%s", p, resp, err, string(raw))
		}
	}

	// POST /api/shared-links (ALBUM, password-protected, slug).
	var albumLink map[string]any
	resp, raw, err = ios.DoJSON(http.MethodPost, "/api/shared-links", map[string]any{
		"type":     "ALBUM",
		"albumId":  album.ID,
		"slug":     "holiday-2026",
		"password": "OpenPass123",
	}, &albumLink)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST ALBUM shared-link failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	albumLinkID := albumLink["id"].(string)
	albumKey := albumLink["key"].(string)

	// GET /api/shared-links
	var list []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/shared-links", nil, &list); err != nil || resp.StatusCode != http.StatusOK || len(list) != 1 {
		t.Fatalf("GET /api/shared-links failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// GET /api/shared-links/{id}
	var got map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/shared-links/"+albumLinkID, nil, &got); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/shared-links/{id} failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// PATCH /api/shared-links/{id}
	var updated map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPatch, "/api/shared-links/"+albumLinkID, map[string]any{
		"description":  "Winter trip",
		"showMetadata": false,
	}, &updated); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/shared-links/{id} failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// GET /api/albums/{id} includes hasSharedLink=true and passes OpenAPI.
	var albumDTO map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/albums/"+album.ID, nil, &albumDTO); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/albums/{id} failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if albumDTO["hasSharedLink"] != true {
		t.Fatalf("expected hasSharedLink=true, got %v", albumDTO["hasSharedLink"])
	}

	// POST /api/shared-links (INDIVIDUAL).
	var indLink map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/shared-links", map[string]any{
		"type":     "INDIVIDUAL",
		"assetIds": []string{assetID},
	}, &indLink); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST INDIVIDUAL shared-link failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	indLinkID := indLink["id"].(string)

	// PUT & DELETE /api/shared-links/{id}/assets validate AssetIdsResponseDto[].
	var putRes []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPut, "/api/shared-links/"+indLinkID+"/assets", map[string]any{
		"assetIds": []string{assetID},
	}, &putRes); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT assets failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	var delRes []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/shared-links/"+indLinkID+"/assets", map[string]any{
		"assetIds": []string{assetID},
	}, &delRes); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE assets failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// Anonymous client validates /shared-links/login, /shared-links/me, /assets/{id}, /albums/{id}, /download/info against OpenAPI.
	jar, _ := cookiejar.New(nil)
	anon := &http.Client{Jar: jar}
	doAnon := func(method, path string, body any) (*http.Response, []byte) {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, env.BaseURL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := anon.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err := env.Validator.ValidateResponse(method, path, resp.StatusCode, resp.Header.Get("Content-Type"), data); err != nil {
			t.Fatalf("OpenAPI validation failed for %s %s (%d): %v\nbody=%s", method, path, resp.StatusCode, err, string(data))
		}
		return resp, data
	}

	resp, _ = doAnon(http.MethodPost, "/api/shared-links/login?slug=holiday-2026", map[string]string{"password": "OpenPass123"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("anon login expected 201, got %d", resp.StatusCode)
	}
	resp, meRaw := doAnon(http.MethodGet, "/api/shared-links/me?key="+albumKey, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("anon /me expected 200, got %d %s", resp.StatusCode, string(meRaw))
	}
	resp, assetRaw := doAnon(http.MethodGet, "/api/assets/"+assetID+"?key="+albumKey, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("anon GET asset expected 200, got %d", resp.StatusCode)
	}
	var assetDTO map[string]any
	_ = json.Unmarshal(assetRaw, &assetDTO)
	if _, hasExif := assetDTO["exifInfo"]; hasExif {
		t.Fatalf("expected exifInfo omitted when showMetadata=false")
	}
	resp, _ = doAnon(http.MethodGet, "/api/albums/"+album.ID+"?key="+albumKey, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("anon GET album expected 200, got %d", resp.StatusCode)
	}
	resp, _ = doAnon(http.MethodPost, "/api/download/info?key="+albumKey, map[string]any{"albumId": album.ID})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("anon download/info expected 201, got %d", resp.StatusCode)
	}

	// DELETE /api/shared-links/{id}
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/shared-links/"+albumLinkID, nil, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE album shared link failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/shared-links/"+indLinkID, nil, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE individual shared link failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
}
