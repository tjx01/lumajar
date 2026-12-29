package e2e

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"image/color"
	"net/http"
	"testing"
	"time"
)

func TestGeoDiscoveryOpenAPIContract(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	user := env.SeedUser("geo-contract@example.com", "Geo User", "GeoPass123!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "GeoPass123!"); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	img := MakeEXIFJPEG(t, 200, 150, color.RGBA{R: 30, G: 120, B: 220, A: 255}, "Apple", "iPhone 15", "2026:12:12 10:00:00")
	sum := sha1.Sum(img)
	code, up, err := ios.UploadAsset("shanghai.jpg", img, map[string]string{
		"fileCreatedAt":  "2026-12-12T10:00:00Z",
		"fileModifiedAt": "2026-12-12T10:00:00Z",
	}, base64.StdEncoding.EncodeToString(sum[:]))
	if err != nil || code != http.StatusCreated {
		t.Fatalf("upload failed: code=%d err=%v", code, err)
	}
	if _, err := env.Store.DB().ExecContext(context.Background(), `
		INSERT INTO asset_exif (asset_id, latitude, longitude)
		VALUES (?, ?, ?)
		ON CONFLICT(asset_id) DO UPDATE SET latitude = excluded.latitude, longitude = excluded.longitude
	`, up.ID, 31.2304, 121.4737); err != nil {
		t.Fatalf("set GPS exif: %v", err)
	}

	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/admin/geocode/backfill", nil, nil); err != nil || (resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK) {
		t.Fatalf("POST /api/admin/geocode/backfill failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var st map[string]any
		if _, _, err := ios.DoJSON(http.MethodGet, "/api/admin/status", nil, &st); err == nil {
			if rg, ok := st["reverseGeocoding"].(map[string]any); ok && rg["running"] == false && rg["pendingCount"].(float64) == 0 {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}

	// OpenAPI contract checks (automatically validated by ios.DoJSON when LUMAJAR_OPENAPI_SPEC is set).
	var rev []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/map/reverse-geocode?lat=31.2304&lon=121.4737", nil, &rev); err != nil || resp.StatusCode != http.StatusOK || len(rev) != 1 || rev[0]["country"] != "China" {
		t.Fatalf("reverse-geocode contract failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	var cities []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/search/cities", nil, &cities); err != nil || resp.StatusCode != http.StatusOK || len(cities) != 1 {
		t.Fatalf("GET /api/search/cities failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	var places []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/search/places?name=shanghai", nil, &places); err != nil || resp.StatusCode != http.StatusOK || len(places) == 0 {
		t.Fatalf("GET /api/search/places failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	var explore []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/search/explore", nil, &explore); err != nil || resp.StatusCode != http.StatusOK || len(explore) != 1 {
		t.Fatalf("GET /api/search/explore failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	for _, stype := range []string{"country", "state", "city"} {
		var sugs []string
		if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/search/suggestions?type="+stype, nil, &sugs); err != nil || resp.StatusCode != http.StatusOK || len(sugs) == 0 {
			t.Fatalf("GET /api/search/suggestions?type=%s failed: resp=%v err=%v body=%s", stype, resp, err, string(raw))
		}
	}
	var meta map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/search/metadata", map[string]any{
		"filter": map[string]any{"country": map[string]any{"eq": "China"}},
	}, &meta); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/search/metadata geo filter failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// Sync v2 AssetExifV1 delivers resolved place names.
	events, err := ios.SyncStream(true, []string{"AssetsV2", "AssetExifsV1"})
	if err != nil {
		t.Fatalf("sync stream failed: %v", err)
	}
	found := false
	for _, ev := range events {
		if ev.Type == "AssetExifV1" && ev.Data["assetId"] == up.ID && ev.Data["country"] == "China" && ev.Data["city"] != nil {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected geocoded AssetExifV1 in Sync v2 stream")
	}
}
