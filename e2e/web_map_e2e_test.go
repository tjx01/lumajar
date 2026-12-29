//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/tjx01/lumajar/internal/config"
)

func makeTinyTilePNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.RGBA{R: 215, G: 226, B: 238, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode tile png: %v", err)
	}
	return buf.Bytes()
}

func TestWebE2EMapOptInDisabledRedirects(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("map-disabled-e2e@example.com", "Map Off", "WebPass123!", true)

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

	// Sidebar map entry must stay hidden when map.enabled == false.
	navHidden, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`document.getElementById('nav-map').hidden`))
	if err != nil || !navHidden {
		t.Fatalf("expected #nav-map to be hidden when disabled, got hidden=%v err=%v", navHidden, err)
	}

	// Directly opening /map must redirect to /photos.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Navigate(env.BaseURL+"/map"),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("navigate to /map failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "redirected from /map to /photos", func() (bool, error) {
		p, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`window.location.pathname`))
		return p == "/photos", err
	}); err != nil {
		t.Fatalf("expected redirect to /photos: %v", err)
	}
}

func TestWebE2EMapTilesClustersAndLightbox(t *testing.T) {
	tileBytes := makeTinyTilePNG(t)
	var tileHits atomic.Int64
	tileSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tileHits.Add(1)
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
	user := env.SeedUser("map-enabled-e2e@example.com", "Map On", "WebPass123!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "WebPass123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	uploadGPS := func(name, ts string, r uint8, lat, lon float64, fav bool) string {
		img := MakeEXIFJPEG(t, 400, 300, color.RGBA{R: r, G: 130, B: 190, A: 255}, "Apple", "iPhone 15", "2026:12:10 10:00:00")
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
		if fav {
			if _, err := env.Store.DB().ExecContext(context.Background(), `UPDATE assets SET is_favorite = 1 WHERE id = ?`, up.ID); err != nil {
				t.Fatalf("set favorite for %s: %v", name, err)
			}
		}
		return up.ID
	}

	// Two close points in Tokyo -> cluster of 2 at fitted world zoom; one far point in Paris -> single marker.
	_ = uploadGPS("tokyo1.jpg", "2026-12-10T10:00:00Z", 40, 35.6762, 139.6503, true)
	_ = uploadGPS("tokyo2.jpg", "2026-12-10T10:01:00Z", 90, 35.6895, 139.6917, false)
	parisID := uploadGPS("paris.jpg", "2026-12-10T10:02:00Z", 180, 48.8566, 2.3522, false)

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

	// Nav link must be visible and open /map.
	if err := WaitUntil(browser.Ctx, 10*time.Second, "nav-map visible", func() (bool, error) {
		hidden, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`document.getElementById('nav-map').hidden`))
		return !hidden, err
	}); err != nil {
		t.Fatalf("expected #nav-map visible when enabled: %v", err)
	}

	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#nav-map`)),
		chromedp.WaitVisible(chromedp.CSS(`#map-root`)),
	); err != nil {
		t.Fatalf("click #nav-map failed: %v", err)
	}

	// Wait for local tiles, cluster of 2, and Paris single marker.
	if err := WaitUntil(browser.Ctx, 15*time.Second, "tiles, cluster(2), and single marker rendered", func() (bool, error) {
		ok, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const c = document.querySelector('#map-viewport .map-cluster[data-cluster-count="2"]');
			const m = document.querySelector('#map-viewport .map-marker[data-asset-id="%s"]');
			return Boolean(c && m);
		})()`, parisID)))
		return ok && tileHits.Load() > 0, err
	}); err != nil {
		t.Fatalf("map render check failed (tileHits=%d): %v", tileHits.Load(), err)
	}

	// Click single marker -> opens lightbox.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#map-viewport .map-marker[data-asset-id="%s"]`, parisID))),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open]`)),
	); err != nil {
		t.Fatalf("click single marker did not open lightbox: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.viewer-topbar-left button[aria-label="关闭查看器"]`)),
	); err != nil {
		t.Fatalf("close viewer failed: %v", err)
	}

	// Click cluster bubble -> zooms in by 2 levels.
	zoomBefore, _ := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.querySelector('.map-zoom-label')?.textContent || ''`))
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#map-viewport .map-cluster[data-cluster-count="2"]`)),
	); err != nil {
		t.Fatalf("click cluster failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "zoom increased after cluster click", func() (bool, error) {
		z, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.querySelector('.map-zoom-label')?.textContent || ''`))
		return z != "" && z != zoomBefore, err
	}); err != nil {
		t.Fatalf("cluster zoom check failed (before=%q): %v", zoomBefore, err)
	}

	// Toggle favorite filter -> only 1 favorite marker remains.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#map-filter-favorite`)),
	); err != nil {
		t.Fatalf("toggle favorite filter failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "page count updated to 1 location", func() (bool, error) {
		txt, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('page-count')?.textContent || ''`))
		return txt == "1 个位置", err
	}); err != nil {
		t.Fatalf("favorite filter count check failed: %v", err)
	}

	// Assert zero external network requests were made from the page.
	urls, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[[]string](`performance.getEntriesByType('resource').map(e => e.name)`))
	if err != nil {
		t.Fatalf("read performance resource entries: %v", err)
	}
	for _, u := range urls {
		if !strings.HasPrefix(u, env.BaseURL) && !strings.HasPrefix(u, tileSrv.URL) && !strings.HasPrefix(u, "data:") && !strings.HasPrefix(u, "blob:") {
			t.Errorf("unexpected external request in E2E map test: %s", u)
		}
	}
}

func TestWebE2EMapLightboxHydratesFavoriteAndVideo(t *testing.T) {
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
	user := env.SeedUser("map-hydrate-e2e@example.com", "Map Hydrate", "WebPass123!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "WebPass123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	setGPS := func(assetID string, lat, lon float64) {
		if _, err := env.Store.DB().ExecContext(context.Background(), `
			INSERT INTO asset_exif (asset_id, latitude, longitude)
			VALUES (?, ?, ?)
			ON CONFLICT(asset_id) DO UPDATE SET latitude = excluded.latitude, longitude = excluded.longitude
		`, assetID, lat, lon); err != nil {
			t.Fatalf("set gps for %s: %v", assetID, err)
		}
	}
	setFav := func(assetID string) {
		if _, err := env.Store.DB().ExecContext(context.Background(), `UPDATE assets SET is_favorite = 1 WHERE id = ?`, assetID); err != nil {
			t.Fatalf("set favorite for %s: %v", assetID, err)
		}
	}
	uploadPhoto := func(name, ts string, r uint8, lat, lon float64, fav bool) string {
		img := MakeEXIFJPEG(t, 400, 300, color.RGBA{R: r, G: 130, B: 190, A: 255}, "Apple", "iPhone 15", "2026:12:11 10:00:00")
		sum := sha1.Sum(img)
		st, up, err := ios.UploadAsset(name, img, map[string]string{
			"fileCreatedAt":  ts,
			"fileModifiedAt": ts,
		}, base64.StdEncoding.EncodeToString(sum[:]))
		if err != nil || st != http.StatusCreated {
			t.Fatalf("upload %s failed: st=%d err=%v", name, st, err)
		}
		setGPS(up.ID, lat, lon)
		if fav {
			setFav(up.ID)
		}
		return up.ID
	}
	uploadVideo := func(name, ts string, lat, lon float64) string {
		vid := MinimalH264MP4(t)
		// Append a valid MP4 `free` atom keyed by filename so multiple videos have distinct SHA-1 checksums.
		payload := append([]byte(name), 0)
		size := uint32(8 + len(payload))
		vid = append(vid, byte(size>>24), byte(size>>16), byte(size>>8), byte(size), 'f', 'r', 'e', 'e')
		vid = append(vid, payload...)
		sum := sha1.Sum(vid)
		st, up, err := ios.UploadAsset(name, vid, map[string]string{
			"fileCreatedAt":  ts,
			"fileModifiedAt": ts,
			"duration":       "1000",
		}, base64.StdEncoding.EncodeToString(sum[:]))
		if err != nil || st != http.StatusCreated {
			t.Fatalf("upload %s failed: st=%d err=%v", name, st, err)
		}
		setGPS(up.ID, lat, lon)
		return up.ID
	}

	favPhotoID := uploadPhoto("london-fav.jpg", "2026-12-11T10:00:00Z", 210, 51.5074, -0.1278, true)
	videoID := uploadVideo("sydney-clip.mp4", "2026-12-11T10:01:00Z", -33.8688, 151.2093)

	// Co-located photo + video at Tokyo to exercise MAX_ZOOM cluster open + ArrowRight navigation.
	_ = uploadPhoto("tokyo-fav.jpg", "2026-12-11T10:02:00Z", 60, 35.6762, 139.6503, true)
	_ = uploadVideo("tokyo-clip.mp4", "2026-12-11T10:03:00Z", 35.6762, 139.6503)

	browser := StartBrowser(t)
	if err := chromedp.Do(browser.Ctx,
		chromedp.Navigate(env.BaseURL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "WebPass123!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
		chromedp.Click(chromedp.CSS(`#nav-map`)),
		chromedp.WaitVisible(chromedp.CSS(`#map-root`)),
	); err != nil {
		t.Fatalf("open /map failed: %v", err)
	}

	// Wait for the two single markers and Tokyo cluster(2).
	if err := WaitUntil(browser.Ctx, 15*time.Second, "map markers and cluster rendered", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`Boolean(
			document.querySelector('#map-viewport .map-marker[data-asset-id="%s"]') &&
			document.querySelector('#map-viewport .map-marker[data-asset-id="%s"]') &&
			document.querySelector('#map-viewport .map-cluster[data-cluster-count="2"]')
		)`, favPhotoID, videoID)))
	}); err != nil {
		t.Fatalf("map markers wait failed: %v", err)
	}

	// 1. Single favorite photo marker -> lightbox hydrates favorite state and toggles off cleanly.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#map-viewport .map-marker[data-asset-id="%s"]`, favPhotoID))),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open]`)),
	); err != nil {
		t.Fatalf("open favorite photo lightbox: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "favorite button hydrated to pressed", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const btn = document.querySelector('.viewer-topbar-right button[aria-label="取消收藏"]');
			const img = document.querySelector('.viewer-media-host img.viewer-media.viewer-img');
			return Boolean(btn && !btn.disabled && btn.getAttribute('aria-pressed') === 'true' && btn.classList.contains('is-favorite') && img);
		})()`))
	}); err != nil {
		t.Fatalf("favorite photo did not hydrate correctly: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.viewer-topbar-right button[aria-label="取消收藏"]`)),
	); err != nil {
		t.Fatalf("click unfavorite button: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "favorite toggled off", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const btn = document.querySelector('.viewer-topbar-right button[aria-label="收藏"]');
			return Boolean(btn && !btn.disabled && btn.getAttribute('aria-pressed') === 'false' && !btn.classList.contains('is-favorite'));
		})()`))
	}); err != nil {
		t.Fatalf("favorite toggle off failed: %v", err)
	}
	var dbFav int
	if err := env.Store.DB().QueryRowContext(context.Background(), `SELECT is_favorite FROM assets WHERE id = ?`, favPhotoID).Scan(&dbFav); err != nil {
		t.Fatalf("query db favorite state: %v", err)
	}
	if dbFav != 0 {
		t.Fatalf("expected db is_favorite=0 after toggle off, got %d", dbFav)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.viewer-topbar-left button[aria-label="关闭查看器"]`)),
	); err != nil {
		t.Fatalf("close favorite lightbox: %v", err)
	}

	// 2. Single video marker -> lightbox renders <video class="viewer-media viewer-video">, not <img>.
	if err := WaitUntil(browser.Ctx, 10*time.Second, "video marker rendered after map reload", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`Boolean(document.querySelector('#map-viewport .map-marker[data-asset-id="%s"]'))`, videoID)))
	}); err != nil {
		t.Fatalf("video marker missing after reload: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#map-viewport .map-marker[data-asset-id="%s"]`, videoID))),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open]`)),
	); err != nil {
		t.Fatalf("open video lightbox: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "video element rendered in lightbox", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const vid = document.querySelector('.viewer-media-host video.viewer-media.viewer-video');
			const img = document.querySelector('.viewer-media-host img.viewer-media.viewer-img');
			return Boolean(vid && !img);
		})()`))
	}); err != nil {
		t.Fatalf("video marker did not render <video> element: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.viewer-topbar-left button[aria-label="关闭查看器"]`)),
	); err != nil {
		t.Fatalf("close video lightbox: %v", err)
	}

	// 3. MAX_ZOOM cluster -> click opens 2-item lightbox; both favorite photo and video hydrate accurately.
	for i := 0; i < 12; i++ {
		z, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.querySelector('.map-zoom-label')?.textContent || ''`))
		if err != nil {
			t.Fatalf("read zoom label: %v", err)
		}
		if z == "Z18" {
			break
		}
		// Wait for queued rAF renders to swap cluster DOM nodes before clicking, avoiding clicks on detaching buttons.
		if _, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => r(true))))`, chromedp.EvalAwaitPromise)); err != nil {
			t.Fatalf("wait animation frames before cluster click: %v", err)
		}
		if err := chromedp.Do(browser.Ctx, chromedp.Click(chromedp.CSS(`#map-viewport .map-cluster[data-cluster-count="2"]`))); err != nil {
			t.Fatalf("zoom via cluster click (step %d, zoom=%s): %v", i, z, err)
		}
		if err := WaitUntil(browser.Ctx, 10*time.Second, "zoom advanced", func() (bool, error) {
			nz, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.querySelector('.map-zoom-label')?.textContent || ''`))
			return nz != "" && nz != z, err
		}); err != nil {
			t.Fatalf("zoom did not advance from %s: %v", z, err)
		}
	}
	if _, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`new Promise(r => requestAnimationFrame(() => requestAnimationFrame(() => r(true))))`, chromedp.EvalAwaitPromise)); err != nil {
		t.Fatalf("wait animation frames before MAX_ZOOM cluster click: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#map-viewport .map-cluster[data-cluster-count="2"]`)),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open]`)),
	); err != nil {
		t.Fatalf("open MAX_ZOOM cluster lightbox: %v", err)
	}

	checkSlide := func() (string, error) {
		var kind string
		err := WaitUntil(browser.Ctx, 10*time.Second, "cluster slide hydrated", func() (bool, error) {
			res, e := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`(() => {
				if (document.querySelector('.viewer-media-host video.viewer-media.viewer-video')) return 'video';
				const img = document.querySelector('.viewer-media-host img.viewer-media.viewer-img');
				const fav = document.querySelector('.viewer-topbar-right button[aria-label="取消收藏"][aria-pressed="true"]');
				if (img && fav && !fav.disabled) return 'fav-photo';
				return '';
			})()`))
			if e != nil {
				return false, e
			}
			kind = res
			return res != "", nil
		})
		return kind, err
	}

	firstKind, err := checkSlide()
	if err != nil {
		t.Fatalf("first cluster slide did not hydrate: %v", err)
	}
	if err := chromedp.Do(browser.Ctx, chromedp.Click(chromedp.CSS(`button.viewer-nav-next`))); err != nil {
		t.Fatalf("click next in cluster lightbox: %v", err)
	}
	secondKind, err := checkSlide()
	if err != nil {
		t.Fatalf("second cluster slide did not hydrate: %v", err)
	}
	if firstKind == secondKind {
		t.Fatalf("expected one fav-photo and one video in MAX_ZOOM cluster, got %q and %q", firstKind, secondKind)
	}

	// Assert zero external network requests.
	urls, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[[]string](`performance.getEntriesByType('resource').map(e => e.name)`))
	if err != nil {
		t.Fatalf("read performance resource entries: %v", err)
	}
	for _, u := range urls {
		if !strings.HasPrefix(u, env.BaseURL) && !strings.HasPrefix(u, tileSrv.URL) && !strings.HasPrefix(u, "data:") && !strings.HasPrefix(u, "blob:") {
			t.Errorf("unexpected external request in E2E map hydrate test: %s", u)
		}
	}
}
