//go:build e2e

package e2e

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/tjx01/lumajar/internal/config"
)

func TestWebE2ET5AdminStatsHeatmapMultiAlbumAndAlbumMap(t *testing.T) {
	tileBytes := makeTinyTilePNG(t)
	tileSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(tileBytes)
	}))
	defer tileSrv.Close()

	env := NewTestEnv(t, TestEnvOptions{
		FFmpegPath: FindFFmpeg(),
		ModifyConfig: func(cfg *config.Config) {
			cfg.Map = config.MapConfig{
				Enabled:    true,
				LightStyle: tileSrv.URL + "/style-light.json",
				DarkStyle:  tileSrv.URL + "/style-dark.json",
				TileURL:    tileSrv.URL + "/tiles/{z}/{x}/{y}.png",
			}
		},
	})
	env.SetNow(time.Now().UTC())
	user := env.SeedUser("t5-e2e@example.com", "T5 Web", "WebPass123!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "WebPass123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	uploadGPS := func(name, ts, exifDT string, r uint8, lat, lon float64) string {
		img := MakeEXIFJPEG(t, 320, 240, color.RGBA{R: r, G: 130, B: 190, A: 255}, "Apple", "iPhone 15", exifDT)
		sum := sha1.Sum(img)
		st, up, err := ios.UploadAsset(name, img, map[string]string{
			"fileCreatedAt":  ts,
			"fileModifiedAt": ts,
		}, base64.StdEncoding.EncodeToString(sum[:]))
		if err != nil || st != http.StatusCreated {
			t.Fatalf("upload %s failed: st=%d err=%v", name, st, err)
		}
		if _, err := env.Store.DB().ExecContext(context.Background(), `
			INSERT INTO asset_exif (asset_id, latitude, longitude)
			VALUES (?, ?, ?)
			ON CONFLICT(asset_id) DO UPDATE SET latitude = excluded.latitude, longitude = excluded.longitude
		`, up.ID, lat, lon); err != nil {
			t.Fatalf("set gps for %s: %v", name, err)
		}
		return up.ID
	}

	a1 := uploadGPS("trip1.jpg", "2026-12-10T10:00:00Z", "2026:12:10 10:00:00", 50, 35.6762, 139.6503)
	a2 := uploadGPS("trip2.jpg", "2026-12-11T10:00:00Z", "2026:12:11 10:00:00", 150, 31.2304, 121.4737)

	var albA, albB map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/albums", map[string]any{"albumName": "Album One"}, &albA); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create albA failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/albums", map[string]any{"albumName": "Album Two"}, &albB); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create albB failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	albAID := albA["id"].(string)
	albBID := albB["id"].(string)

	browser := StartBrowser(t)
	if err := chromedp.Do(browser.Ctx,
		chromedp.Navigate(env.BaseURL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "WebPass123!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	// 1. Multi-select both photos and add them to two albums in one PUT /api/albums/assets call.
	if err := WaitUntil(browser.Ctx, 15*time.Second, "2 tiles visible on /photos", func() (bool, error) {
		n, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-photos-root .asset-tile').length`))
		return n == 2, err
	}); err != nil {
		t.Fatalf("wait for 2 tiles: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#select-mode-btn`)),
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-check-btn`, a1))),
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-check-btn`, a2))),
		chromedp.Click(chromedp.CSS(`#selection-add-album-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#add-to-album-dialog[open]`)),
		chromedp.WaitVisible(chromedp.CSS(fmt.Sprintf(`#album-pick-%s`, albAID))),
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#album-pick-%s`, albAID))),
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#album-pick-%s`, albBID))),
		chromedp.Click(chromedp.CSS(`#add-to-album-confirm-btn`)),
	); err != nil {
		t.Fatalf("multi-album add dialog failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "both albums contain 2 assets", func() (bool, error) {
		var count int
		err := env.Store.DB().QueryRow(`SELECT COUNT(*) FROM album_assets WHERE deleted_at IS NULL AND album_id IN (?, ?)`, albAID, albBID).Scan(&count)
		return count == 4, err
	}); err != nil {
		t.Fatalf("expected 4 album_assets rows: %v", err)
	}

	// 2. Open /albums/:id and click 「相册足迹」 -> renders /map?albumId=... with album banner and markers.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Navigate(env.BaseURL+"/albums/"+albAID),
		chromedp.WaitVisible(chromedp.CSS(`#album-map-btn`)),
		chromedp.Click(chromedp.CSS(`#album-map-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#map-root`)),
		chromedp.WaitVisible(chromedp.CSS(`#map-album-banner`)),
	); err != nil {
		t.Fatalf("open album map failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "map URL includes albumId and markers render", func() (bool, error) {
		ok, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			return window.location.pathname === '/map'
				&& new URLSearchParams(window.location.search).get('albumId') === %q
				&& document.querySelectorAll('#map-root .map-marker').length > 0;
		})()`, albAID)))
		return ok, err
	}); err != nil {
		t.Fatalf("album map markers failed to render: %v", err)
	}

	// 3. Open /admin and verify media usage stats and pure SVG calendar heatmap + toggle.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#nav-admin`)),
		chromedp.WaitVisible(chromedp.CSS(`#admin-heatmap-panel`)),
		chromedp.WaitVisible(chromedp.CSS(`#admin-heatmap-svg-host svg rect.admin-heatmap-cell`)),
	); err != nil {
		t.Fatalf("open /admin heatmap failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "admin heatmap summary and stats populated", func() (bool, error) {
		ok, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const summary = document.getElementById('admin-heatmap-summary')?.textContent || '';
			const cells = document.querySelectorAll('#admin-heatmap-svg-host svg rect.admin-heatmap-cell').length;
			const active = document.querySelectorAll('#admin-heatmap-svg-host svg rect.admin-heatmap-cell:not(.level-0)').length;
			const body = document.getElementById('admin-root')?.textContent || '';
			return summary.includes('拍摄') && summary.includes('共 2 项') && cells === 365 && active === 2 && body.includes('媒体总计');
		})()`))
		return ok, err
	}); err != nil {
		t.Fatalf("admin Taken heatmap verification failed: %v", err)
	}

	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#admin-heatmap-upload-btn`)),
	); err != nil {
		t.Fatalf("switch heatmap to Upload failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "Upload heatmap updated", func() (bool, error) {
		summary, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('admin-heatmap-summary')?.textContent || ''`))
		return strings.Contains(summary, "上传") && strings.Contains(summary, "共 2 项"), err
	}); err != nil {
		t.Fatalf("admin Upload heatmap verification failed: %v", err)
	}
}
