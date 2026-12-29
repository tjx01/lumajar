package e2e

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"image/color"
	"net/http"
	"testing"
)

func TestAlbumsDiscoveryStatsAndHeatmapOpenAPIContract(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	user := env.SeedUser("t5-openapi@example.com", "T5 OpenAPI", "StrongPassword1!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "StrongPassword1!"); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/auth/pin-code", map[string]any{"pinCode": "654321"}, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("pin setup failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/auth/session/unlock", map[string]any{"pinCode": "654321"}, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("unlock failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	upload := func(name, ts string, c color.RGBA, vis string) string {
		img := MakeEXIFJPEG(t, 160, 120, c, "Sony", "A7M4", "2026:12:15 10:00:00")
		sum := sha1.Sum(img)
		fields := map[string]string{
			"fileCreatedAt":  ts,
			"fileModifiedAt": ts,
		}
		if vis != "" {
			fields["visibility"] = vis
		}
		code, up, err := ios.UploadAsset(name, img, fields, base64.StdEncoding.EncodeToString(sum[:]))
		if err != nil || code != http.StatusCreated {
			t.Fatalf("upload %s failed: code=%d err=%v", name, code, err)
		}
		return up.ID
	}

	pubID := upload("pub.jpg", "2026-12-15T10:00:00Z", color.RGBA{R: 100, G: 140, B: 200, A: 255}, "timeline")
	lockedID := upload("secret.jpg", "2026-12-16T10:00:00Z", color.RGBA{R: 200, G: 80, B: 80, A: 255}, "locked")

	for _, pt := range []struct {
		id       string
		lat, lon float64
	}{
		{pubID, 31.2304, 121.4737},
		{lockedID, 39.9042, 116.4074},
	} {
		if _, err := env.Store.DB().ExecContext(context.Background(), `
			INSERT INTO asset_exif (asset_id, latitude, longitude)
			VALUES (?, ?, ?)
			ON CONFLICT(asset_id) DO UPDATE SET latitude = excluded.latitude, longitude = excluded.longitude
		`, pt.id, pt.lat, pt.lon); err != nil {
			t.Fatalf("set GPS for %s: %v", pt.id, err)
		}
	}

	// Lock session so every query below proves zero Locked Asset leakage.
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/auth/session/lock", nil, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("lock session failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	var alb1, alb2 map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/albums", map[string]any{"albumName": "Album A"}, &alb1); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create alb1 failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/albums", map[string]any{"albumName": "Album B"}, &alb2); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create alb2 failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	alb1ID := alb1["id"].(string)
	alb2ID := alb2["id"].(string)

	// 1. PUT /api/albums/assets (success + locked rejection).
	var bulkRes map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPut, "/api/albums/assets", map[string]any{
		"albumIds": []string{alb1ID, alb2ID},
		"assetIds": []string{pubID},
	}, &bulkRes); err != nil || resp.StatusCode != http.StatusOK || bulkRes["success"] != true {
		t.Fatalf("PUT /api/albums/assets failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodPut, "/api/albums/assets", map[string]any{
		"albumIds": []string{alb1ID},
		"assetIds": []string{lockedID},
	}, &bulkRes); err != nil || resp.StatusCode != http.StatusOK || bulkRes["success"] != false || bulkRes["error"] != "no_permission" {
		t.Fatalf("PUT /api/albums/assets locked expected no_permission: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 2. GET /api/albums/statistics.
	var albStats map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/albums/statistics", nil, &albStats); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/albums/statistics failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if albStats["owned"] != float64(2) || albStats["shared"] != float64(0) || albStats["notShared"] != float64(2) {
		t.Fatalf("unexpected album stats: %+v", albStats)
	}

	// 3. GET /api/albums/{id}/map-markers (session + shared link).
	var markers []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/albums/"+alb1ID+"/map-markers", nil, &markers); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET album map-markers failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if len(markers) != 1 || markers[0]["id"] != pubID {
		t.Fatalf("unexpected markers: %+v", markers)
	}
	var sl map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/shared-links", map[string]any{"type": "ALBUM", "albumId": alb1ID}, &sl); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create shared link failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	anon := env.NewIOSClient()
	if resp, raw, err := anon.DoJSON(http.MethodGet, "/api/albums/"+alb1ID+"/map-markers?key="+sl["key"].(string), nil, &markers); err != nil || resp.StatusCode != http.StatusOK || len(markers) != 1 {
		t.Fatalf("shared link album map-markers failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 4. POST /api/search/random.
	var rndItems []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/search/random", map[string]any{"size": 10}, &rndItems); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/search/random failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if len(rndItems) != 1 || rndItems[0]["id"] != pubID {
		t.Fatalf("expected only pubID in search/random, got %+v", rndItems)
	}

	// 5. POST /api/search/statistics.
	var searchStats map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/search/statistics", map[string]any{}, &searchStats); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/search/statistics failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if searchStats["total"] != float64(1) {
		t.Fatalf("expected search/statistics total=1 (excluding locked), got %+v", searchStats)
	}

	// 6. GET /api/server/statistics.
	var srvStats map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/server/statistics", nil, &srvStats); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/server/statistics failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if srvStats["photos"] != float64(1) || srvStats["videos"] != float64(0) {
		t.Fatalf("expected server stats photos=1 videos=0 (excluding locked), got %+v", srvStats)
	}

	// 7. GET /api/users/me/calendar-heatmap.
	var hm map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/users/me/calendar-heatmap?type=Taken", nil, &hm); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/users/me/calendar-heatmap failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if hm["totalCount"] != float64(1) {
		t.Fatalf("expected calendar heatmap totalCount=1 (excluding locked), got %+v", hm)
	}
}
