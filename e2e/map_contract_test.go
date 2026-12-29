package e2e

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"image/color"
	"net/http"
	"testing"

	"github.com/tjx01/lumajar/internal/config"
)

func TestMapOpenAPIContract(t *testing.T) {
	t.Run("disabled_config", func(t *testing.T) {
		env := NewTestEnv(t, TestEnvOptions{})
		user := env.SeedUser("map-off@example.com", "Map Off", "MapPass123!", true)
		ios := env.NewIOSClient()
		if _, err := ios.Login(user.Email, "MapPass123!"); err != nil {
			t.Fatalf("login failed: %v", err)
		}
		for _, ep := range []string{"/api/public/config", "/api/config", "/api/server/config", "/api/server/features"} {
			if resp, raw, err := ios.DoJSON(http.MethodGet, ep, nil, nil); err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s failed: resp=%v err=%v body=%s", ep, resp, err, string(raw))
			}
		}
	})

	t.Run("enabled_markers_and_reverse_geocode", func(t *testing.T) {
		env := NewTestEnv(t, TestEnvOptions{
			ModifyConfig: func(cfg *config.Config) {
				cfg.Map = config.MapConfig{
					Enabled:    true,
					LightStyle: "https://tiles.openfreemap.org/styles/liberty",
					DarkStyle:  "https://tiles.openfreemap.org/styles/dark",
					TileURL:    "http://127.0.0.1:0/tiles/{z}/{x}/{y}.png",
				}
			},
		})
		user := env.SeedUser("map-on@example.com", "Map On", "MapPass123!", true)
		ios := env.NewIOSClient()
		if _, err := ios.Login(user.Email, "MapPass123!"); err != nil {
			t.Fatalf("login failed: %v", err)
		}

		for _, ep := range []string{"/api/public/config", "/api/config", "/api/server/config", "/api/server/features"} {
			if resp, raw, err := ios.DoJSON(http.MethodGet, ep, nil, nil); err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s failed: resp=%v err=%v body=%s", ep, resp, err, string(raw))
			}
		}

		img := MakeEXIFJPEG(t, 200, 150, color.RGBA{R: 50, G: 130, B: 200, A: 255}, "Apple", "iPhone 15", "2026:12:12 10:00:00")
		sum := sha1.Sum(img)
		code, up, err := ios.UploadAsset("gps.jpg", img, map[string]string{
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
		`, up.ID, 35.6762, 139.6503); err != nil {
			t.Fatalf("set GPS exif: %v", err)
		}

		var markers []map[string]any
		if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/map/markers?isArchived=false&isFavorite=false&fileCreatedAfter=2026-12-01T00:00:00Z&fileCreatedBefore=2026-12-31T23:59:59Z", nil, &markers); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/map/markers failed: resp=%v err=%v body=%s", resp, err, string(raw))
		}
		if len(markers) != 1 || markers[0]["id"] != up.ID {
			t.Fatalf("unexpected markers: %+v", markers)
		}

		var geo []map[string]any
		if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/map/reverse-geocode?lat=35.6762&lon=139.6503", nil, &geo); err != nil || resp.StatusCode != http.StatusOK || len(geo) != 1 || geo[0]["country"] != "Japan" {
			t.Fatalf("GET /api/map/reverse-geocode failed: resp=%v err=%v body=%s", resp, err, string(raw))
		}
	})
}
