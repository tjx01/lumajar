//go:build e2e

package e2e

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"image/color"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestWebE2EGeoBackfillPlacesAndSearchFilter(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("geo-e2e@example.com", "Geo User", "WebPass123!", true)

	// Upload a photo and attach GPS coordinates directly in DB so /admin shows pendingCount=1.
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "WebPass123!"); err != nil {
		t.Fatalf("ios login failed: %v", err)
	}
	img := MakeEXIFJPEG(t, 200, 150, color.RGBA{R: 60, G: 140, B: 210, A: 255}, "Apple", "iPhone 15", "2026:12:12 10:00:00")
	sum := sha1.Sum(img)
	code, up, err := ios.UploadAsset("shanghai-gps.jpg", img, map[string]string{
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

	browser := StartBrowser(t)
	if err := chromedp.Do(browser.Ctx,
		chromedp.Navigate(env.BaseURL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "WebPass123!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("web login failed: %v", err)
	}

	// Open /admin, confirm offline geo panel shows pendingCount=1, and click backfill.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/admin"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#admin-geo-panel`)),
	); err != nil {
		t.Fatalf("open /admin failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "pendingCount=1 visible", func() (bool, error) {
		txt, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('admin-geo-panel').innerText`))
		return strings.Contains(txt, "已启用") && strings.Contains(txt, "1"), err
	}); err != nil {
		t.Fatalf("geo status not visible in /admin: %v", err)
	}
	if err := chromedp.Do(browser.Ctx, chromedp.Click(chromedp.CSS(`#admin-geo-backfill-btn`))); err != nil {
		t.Fatalf("click backfill failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "backfill completed", func() (bool, error) {
		var st map[string]any
		if _, _, err := ios.DoJSON(http.MethodGet, "/api/admin/status", nil, &st); err != nil {
			return false, nil
		}
		rg, ok := st["reverseGeocoding"].(map[string]any)
		return ok && rg["running"] == false && rg["pendingCount"].(float64) == 0, nil
	}); err != nil {
		t.Fatalf("backfill did not finish: %v", err)
	}

	// Navigate to /places, verify city card renders, and click into /search?city=...
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/places"]`)),
		chromedp.WaitVisible(chromedp.CSS(`.place-card-link`)),
	); err != nil {
		t.Fatalf("open /places failed: %v", err)
	}
	cityTitle, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.querySelector('.place-card-title')?.textContent || ''`))
	if err != nil || cityTitle == "" {
		t.Fatalf("expected non-empty place card title, got %q (err=%v)", cityTitle, err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.place-card-link`)),
		chromedp.WaitVisible(chromedp.CSS(`#search-results-grid`)),
	); err != nil {
		t.Fatalf("click place card failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "filtered search route and result visible", func() (bool, error) {
		href, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`window.location.pathname + window.location.search`))
		if err != nil {
			return false, err
		}
		count, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#search-results-grid .asset-tile').length`))
		return strings.HasPrefix(href, "/search?city=") && count == 1, err
	}); err != nil {
		t.Fatalf("place click did not filter search results: %v", err)
	}

	// Open search filter panel and confirm geo dropdowns exist.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#global-search-filter-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#search-filter-country`)),
		chromedp.WaitVisible(chromedp.CSS(`#search-filter-state`)),
		chromedp.WaitVisible(chromedp.CSS(`#search-filter-city`)),
	); err != nil {
		t.Fatalf("geo filter dropdowns missing in /search: %v", err)
	}
}
