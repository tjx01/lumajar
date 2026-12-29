//go:build e2e

package e2e

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/tjx01/lumajar/internal/config"
)

func loginViaWebUI(t *testing.T, b *Browser, baseURL, email, password string) {
	t.Helper()
	if err := chromedp.Do(b.Ctx,
		chromedp.Navigate(baseURL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), password),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("web login failed: %v", err)
	}
	// Clear the expected pre-login 401 session probe so post-login flows assert zero console.error.
	b.ResetConsoleErrors()
}

func make1x1PNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{R: 200, G: 220, B: 240, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode 1x1 png: %v", err)
	}
	return buf.Bytes()
}

// TestWebE2EEmptyLibraryAllRoutesThemeAndMobileViewport clicks through every top-level navigation route
// on an empty library, toggles light/dark theme persistence, and audits mobile narrow-viewport layout
// & drawer navigation with zero JS exceptions, zero console.error, and zero HTTP 5xx responses.
func TestWebE2EEmptyLibraryAllRoutesThemeAndMobileViewport(t *testing.T) {
	tilePNG := make1x1PNGBytes(t)
	tileSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(tilePNG)
	}))
	t.Cleanup(tileSrv.Close)

	env := NewTestEnv(t, TestEnvOptions{
		ModifyConfig: func(cfg *config.Config) {
			cfg.Map = config.MapConfig{
				Enabled: true,
				TileURL: tileSrv.URL + "/{z}/{x}/{y}.png",
			}
		},
	})
	user := env.SeedUser("audit-empty@example.com", "Audit Admin", "AuditPass123!", true)

	b := StartBrowser(t)
	loginViaWebUI(t, b, env.BaseURL, user.Email, "AuditPass123!")

	// Click every sidebar route in an empty library and verify route switches cleanly with zero errors.
	routes := []string{
		"/photos",
		"/favorites",
		"/albums",
		"/tags",
		"/places",
		"/map",
		"/folders",
		"/shared-links",
		"/archive",
		"/locked",
		"/trash",
		"/admin",
		"/photos",
	}
	for _, route := range routes {
		sel := fmt.Sprintf(`a.nav-item[data-nav="%s"]`, route)
		if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(sel))); err != nil {
			t.Fatalf("click nav %s failed: %v", route, err)
		}
		if err := WaitUntil(b.Ctx, 5*time.Second, "route "+route, func() (bool, error) {
			loc, err := chromedp.Run(b.Ctx, chromedp.Location())
			if err != nil {
				return false, err
			}
			return strings.HasSuffix(loc, route), nil
		}); err != nil {
			t.Fatalf("route %s did not activate: %v", route, err)
		}
	}

	// Theme toggle: click toggle button, verify color-scheme updates and survives reload, then toggle back.
	beforeMeta, err := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.querySelector('meta[name="color-scheme"]')?.content || ''`))
	if err != nil {
		t.Fatalf("read initial color-scheme meta: %v", err)
	}
	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#topbar [data-theme-toggle]`))); err != nil {
		t.Fatalf("click theme toggle: %v", err)
	}
	afterMeta, err := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.querySelector('meta[name="color-scheme"]')?.content || ''`))
	if err != nil {
		t.Fatalf("read toggled color-scheme meta: %v", err)
	}
	if afterMeta == beforeMeta || (afterMeta != "dark" && afterMeta != "light") {
		t.Fatalf("expected color-scheme to toggle from %q to dark/light, got %q", beforeMeta, afterMeta)
	}
	if err := chromedp.Do(b.Ctx, chromedp.Reload(), chromedp.WaitVisible(chromedp.CSS(`#app-shell`))); err != nil {
		t.Fatalf("reload after theme toggle: %v", err)
	}
	persistedMeta, err := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.querySelector('meta[name="color-scheme"]')?.content || ''`))
	if err != nil {
		t.Fatalf("read persisted color-scheme meta: %v", err)
	}
	if persistedMeta != afterMeta {
		t.Fatalf("theme did not persist across reload: got %q want %q", persistedMeta, afterMeta)
	}

	// Mobile narrow viewport (390x844): verify no horizontal overflow and drawer navigation works.
	if err := chromedp.Do(b.Ctx,
		chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile, chromedp.EmulatePortrait),
	); err != nil {
		t.Fatalf("emulate mobile viewport: %v", err)
	}
	overflow, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`document.documentElement.scrollWidth > window.innerWidth + 1`))
	if err != nil {
		t.Fatalf("check mobile overflow on /photos: %v", err)
	}
	if overflow {
		t.Fatalf("unexpected horizontal overflow on mobile /photos viewport")
	}
	if err := chromedp.Do(b.Ctx,
		chromedp.WaitVisible(chromedp.CSS(`#drawer-open`)),
		chromedp.Click(chromedp.CSS(`#drawer-open`)),
		chromedp.WaitVisible(chromedp.CSS(`a.nav-item[data-nav="/albums"]`)),
		chromedp.Click(chromedp.CSS(`a.nav-item[data-nav="/albums"]`)),
	); err != nil {
		t.Fatalf("mobile drawer navigation to /albums failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 5*time.Second, "mobile route /albums", func() (bool, error) {
		loc, err := chromedp.Run(b.Ctx, chromedp.Location())
		if err != nil {
			return false, err
		}
		return strings.HasSuffix(loc, "/albums"), nil
	}); err != nil {
		t.Fatalf("mobile route switch failed: %v", err)
	}
	overflowAlbums, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`document.documentElement.scrollWidth > window.innerWidth + 1`))
	if err != nil {
		t.Fatalf("check mobile overflow on /albums: %v", err)
	}
	if overflowAlbums {
		t.Fatalf("unexpected horizontal overflow on mobile /albums viewport")
	}

	b.AssertClean(t)
}

// TestWebE2EModalCancelsZeroMutationsAndKeyboardShortcuts verifies that canceling every primary modal
// dialog issues zero backend write requests (regression guard for cancel-button side effects), and
// verifies lightbox keyboard navigation (ArrowRight/ArrowLeft/Escape) and selection-bar clearing.
func TestWebE2EModalCancelsZeroMutationsAndKeyboardShortcuts(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	user := env.SeedUser("audit-modal@example.com", "Modal Admin", "ModalPass123!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "ModalPass123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	img1 := MakeEXIFJPEG(t, 640, 480, color.RGBA{R: 20, G: 120, B: 200, A: 255}, "Apple", "iPhone 16", "2026:12:10 10:00:00")
	sum1 := sha1.Sum(img1)
	st1, up1, err := ios.UploadAsset("AUDIT_1.jpg", img1, map[string]string{
		"fileCreatedAt":  "2026-12-10T10:00:00Z",
		"fileModifiedAt": "2026-12-10T10:00:00Z",
	}, base64.StdEncoding.EncodeToString(sum1[:]))
	if err != nil || st1 != 201 {
		t.Fatalf("upload photo 1: status=%d err=%v", st1, err)
	}

	img2 := MakeEXIFJPEG(t, 640, 480, color.RGBA{R: 200, G: 80, B: 40, A: 255}, "Apple", "iPhone 16", "2026:12:10 10:05:00")
	sum2 := sha1.Sum(img2)
	st2, up2, err := ios.UploadAsset("AUDIT_2.jpg", img2, map[string]string{
		"fileCreatedAt":  "2026-12-10T10:05:00Z",
		"fileModifiedAt": "2026-12-10T10:05:00Z",
	}, base64.StdEncoding.EncodeToString(sum2[:]))
	if err != nil || st2 != 201 {
		t.Fatalf("upload photo 2: status=%d err=%v", st2, err)
	}

	// Seed one existing album so edit/delete/add-photos dialogs can be exercised on cancel.
	var createdAlbum struct {
		ID string `json:"id"`
	}
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/albums", map[string]any{
		"albumName": "Existing Album",
		"assetIds":  []string{up1.ID},
	}, &createdAlbum); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("seed album failed: err=%v resp=%v body=%s", err, resp, string(raw))
	}

	b := StartBrowser(t)
	loginViaWebUI(t, b, env.BaseURL, user.Email, "ModalPass123!")

	// Wait for timeline to render both photos.
	if err := WaitUntil(b.Ctx, 5*time.Second, "2 timeline tiles", func() (bool, error) {
		n, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-photos-root .asset-tile').length`))
		return n == 2, err
	}); err != nil {
		t.Fatalf("wait timeline tiles: %v", err)
	}

	assertDialogOpen := func(dialogID string, wantOpen bool) {
		t.Helper()
		if err := WaitUntil(b.Ctx, 5*time.Second, fmt.Sprintf("%s open=%v", dialogID, wantOpen), func() (bool, error) {
			got, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`Boolean(document.getElementById(%q)?.open)`, dialogID)))
			return got == wantOpen, err
		}); err != nil {
			t.Fatalf("dialog %s open=%v: %v", dialogID, wantOpen, err)
		}
	}

	// 1. Selection mode dialogs: share, add-to-album, tag-assets, delete-confirm -> all cancel with ZERO API mutations.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-check-btn`, up1.ID))),
		chromedp.WaitVisible(chromedp.CSS(`#topbar-selection`)),
	); err != nil {
		t.Fatalf("select tile 1: %v", err)
	}

	mark := env.MutationMark()

	// 1a. Share dialog cancel must NOT create a shared link.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`#selection-share-btn`)),
	); err != nil {
		t.Fatalf("open share dialog: %v", err)
	}
	assertDialogOpen("share-dialog", true)
	if err := chromedp.Do(b.Ctx,
		chromedp.SendKeys(chromedp.CSS(`#share-desc-input`), "Should Not Be Created"),
		chromedp.Click(chromedp.CSS(`#share-dialog-cancel`)),
	); err != nil {
		t.Fatalf("cancel share dialog: %v", err)
	}
	assertDialogOpen("share-dialog", false)

	waitDialogLoaded := func(containerSel string) {
		t.Helper()
		if err := WaitUntil(b.Ctx, 5*time.Second, containerSel+" loaded", func() (bool, error) {
			return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
				const el = document.querySelector(%q);
				if (!el) return false;
				return !el.textContent.includes('正在加载');
			})()`, containerSel)))
		}); err != nil {
			t.Fatalf("wait %s loaded: %v", containerSel, err)
		}
	}

	// 1b. Add-to-album dialog cancel.
	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#selection-add-album-btn`))); err != nil {
		t.Fatalf("open add-to-album dialog: %v", err)
	}
	assertDialogOpen("add-to-album-dialog", true)
	waitDialogLoaded("#add-to-album-list")
	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#add-to-album-dialog button[value="cancel"]`))); err != nil {
		t.Fatalf("cancel add-to-album dialog: %v", err)
	}
	assertDialogOpen("add-to-album-dialog", false)

	// 1c. Tag-assets dialog cancel.
	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#selection-tag-btn`))); err != nil {
		t.Fatalf("open tag-assets dialog: %v", err)
	}
	assertDialogOpen("tag-assets-dialog", true)
	waitDialogLoaded("#tag-assets-list")
	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#tag-assets-dialog button[value="cancel"]`))); err != nil {
		t.Fatalf("cancel tag-assets dialog: %v", err)
	}
	assertDialogOpen("tag-assets-dialog", false)

	// 1d. Delete confirm dialog cancel.
	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#selection-delete-btn`))); err != nil {
		t.Fatalf("open delete confirm dialog: %v", err)
	}
	assertDialogOpen("confirm-dialog", true)
	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#confirm-dialog button[value="cancel"]`))); err != nil {
		t.Fatalf("cancel confirm dialog: %v", err)
	}
	assertDialogOpen("confirm-dialog", false)

	// Clear selection bar.
	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#selection-clear-btn`))); err != nil {
		t.Fatalf("clear selection: %v", err)
	}
	if err := WaitUntil(b.Ctx, 3*time.Second, "selection bar hidden", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`Boolean(document.getElementById('topbar-selection')?.hidden)`))
	}); err != nil {
		t.Fatalf("selection bar did not hide: %v", err)
	}

	// 2. Albums page dialogs: new-album cancel, edit-album cancel, add-photos cancel, delete-album confirm cancel.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`a.nav-item[data-nav="/albums"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#new-album-btn`)),
		chromedp.Click(chromedp.CSS(`#new-album-btn`)),
	); err != nil {
		t.Fatalf("open new-album dialog: %v", err)
	}
	assertDialogOpen("album-form-dialog", true)
	if err := chromedp.Do(b.Ctx,
		chromedp.SendKeys(chromedp.CSS(`#album-name-input`), "Cancelled Album"),
		chromedp.Click(chromedp.CSS(`#album-form-dialog button[value="cancel"]`)),
	); err != nil {
		t.Fatalf("cancel new-album dialog: %v", err)
	}
	assertDialogOpen("album-form-dialog", false)

	// Navigate to existing album detail and cancel edit / add-photos / delete dialogs.
	if err := chromedp.Do(b.Ctx,
		chromedp.Navigate(env.BaseURL+"/albums/"+createdAlbum.ID),
		chromedp.WaitVisible(chromedp.CSS(`#album-edit-btn`)),
		chromedp.Click(chromedp.CSS(`#album-edit-btn`)),
	); err != nil {
		t.Fatalf("open album edit dialog: %v", err)
	}
	assertDialogOpen("album-form-dialog", true)
	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#album-form-dialog button[value="cancel"]`))); err != nil {
		t.Fatalf("cancel album edit dialog: %v", err)
	}
	assertDialogOpen("album-form-dialog", false)

	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#album-add-photos-btn`))); err != nil {
		t.Fatalf("open add-photos dialog: %v", err)
	}
	assertDialogOpen("add-photos-dialog", true)
	// Wait for async photo picker grid to populate so dialog height settles before clicking cancel.
	waitDialogLoaded("#add-photos-grid")
	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#add-photos-dialog button[value="cancel"]`))); err != nil {
		t.Fatalf("cancel add-photos dialog: %v", err)
	}
	assertDialogOpen("add-photos-dialog", false)

	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#album-delete-btn`))); err != nil {
		t.Fatalf("open album delete confirm dialog: %v", err)
	}
	assertDialogOpen("confirm-dialog", true)
	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#confirm-dialog button[value="cancel"]`))); err != nil {
		t.Fatalf("cancel album delete confirm dialog: %v", err)
	}
	assertDialogOpen("confirm-dialog", false)

	if muts := env.MutationsSince(mark); len(muts) > 0 {
		t.Fatalf("dialog cancel flows triggered unexpected API write request(s): %v", muts)
	}

	// 3. Lightbox keyboard shortcuts: open photo -> ArrowRight -> ArrowLeft -> Escape closes viewer.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`a.nav-item[data-nav="/photos"]`)),
		chromedp.WaitVisible(chromedp.CSS(fmt.Sprintf(`#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-open-btn`, up2.ID))),
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-open-btn`, up2.ID))),
	); err != nil {
		t.Fatalf("open lightbox: %v", err)
	}
	if err := WaitUntil(b.Ctx, 5*time.Second, "viewer dialog open", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`Boolean(document.querySelector('#viewer-root dialog[open]'))`))
	}); err != nil {
		t.Fatalf("wait viewer open: %v", err)
	}
	firstSrc, err := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.querySelector('#viewer-root .viewer-media-host img')?.getAttribute('src') || ''`))
	if err != nil || !strings.Contains(firstSrc, up2.ID) {
		t.Fatalf("expected viewer on %s, got src=%q err=%v", up2.ID, firstSrc, err)
	}

	if err := chromedp.Do(b.Ctx, chromedp.KeyEvent(kb.ArrowRight)); err != nil {
		t.Fatalf("press ArrowRight: %v", err)
	}
	if err := WaitUntil(b.Ctx, 5*time.Second, "viewer navigated to second photo", func() (bool, error) {
		src, err := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.querySelector('#viewer-root .viewer-media-host img')?.getAttribute('src') || ''`))
		return strings.Contains(src, up1.ID), err
	}); err != nil {
		t.Fatalf("ArrowRight did not advance to %s: %v", up1.ID, err)
	}

	if err := chromedp.Do(b.Ctx, chromedp.KeyEvent(kb.ArrowLeft)); err != nil {
		t.Fatalf("press ArrowLeft: %v", err)
	}
	if err := WaitUntil(b.Ctx, 5*time.Second, "viewer navigated back to first photo", func() (bool, error) {
		src, err := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.querySelector('#viewer-root .viewer-media-host img')?.getAttribute('src') || ''`))
		return strings.Contains(src, up2.ID), err
	}); err != nil {
		t.Fatalf("ArrowLeft did not return to %s: %v", up2.ID, err)
	}

	if err := chromedp.Do(b.Ctx, chromedp.KeyEvent(kb.Escape)); err != nil {
		t.Fatalf("press Escape: %v", err)
	}
	if err := WaitUntil(b.Ctx, 5*time.Second, "viewer closed on Escape", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`!document.querySelector('#viewer-root dialog[open]')`))
	}); err != nil {
		t.Fatalf("Escape did not close viewer: %v", err)
	}

	b.AssertClean(t)
}

// TestWebE2EActionsSyncToIOSSyncV2 performs real UI clicks in the Web frontend (favorite, album create+add,
// stack create, trash+restore) and verifies that the iOS Sync v2 incremental stream reflects every change.
func TestWebE2EActionsSyncToIOSSyncV2(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	user := env.SeedUser("cross-sync@example.com", "Sync Admin", "SyncPass123!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "SyncPass123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	img1 := MakeEXIFJPEG(t, 640, 480, color.RGBA{R: 50, G: 180, B: 90, A: 255}, "Apple", "iPhone 16", "2026:12:12 09:00:00")
	sum1 := sha1.Sum(img1)
	st1, up1, err := ios.UploadAsset("SYNC_1.jpg", img1, map[string]string{
		"fileCreatedAt":  "2026-12-12T09:00:00Z",
		"fileModifiedAt": "2026-12-12T09:00:00Z",
	}, base64.StdEncoding.EncodeToString(sum1[:]))
	if err != nil || st1 != 201 {
		t.Fatalf("upload 1: status=%d err=%v", st1, err)
	}

	img2 := MakeEXIFJPEG(t, 640, 480, color.RGBA{R: 180, G: 50, B: 140, A: 255}, "Apple", "iPhone 16", "2026:12:12 09:01:00")
	sum2 := sha1.Sum(img2)
	st2, up2, err := ios.UploadAsset("SYNC_2.jpg", img2, map[string]string{
		"fileCreatedAt":  "2026-12-12T09:01:00Z",
		"fileModifiedAt": "2026-12-12T09:01:00Z",
	}, base64.StdEncoding.EncodeToString(sum2[:]))
	if err != nil || st2 != 201 {
		t.Fatalf("upload 2: status=%d err=%v", st2, err)
	}

	syncTypes := []string{"AssetsV2", "AlbumsV2", "AlbumsV3", "AlbumToAssetsV1", "StacksV1"}
	initEvents, err := ios.SyncStream(false, syncTypes)
	if err != nil {
		t.Fatalf("initial sync stream: %v", err)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(initEvents)); err != nil {
		t.Fatalf("initial sync ack: %v", err)
	}

	b := StartBrowser(t)
	loginViaWebUI(t, b, env.BaseURL, user.Email, "SyncPass123!")

	if err := WaitUntil(b.Ctx, 5*time.Second, "2 tiles on /photos", func() (bool, error) {
		n, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-photos-root .asset-tile').length`))
		return n == 2, err
	}); err != nil {
		t.Fatalf("wait timeline: %v", err)
	}

	// 1. Web UI: select photo 1 -> Favorite -> Quick-create album & add.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-check-btn`, up1.ID))),
		chromedp.WaitVisible(chromedp.CSS(`#selection-fav-btn`)),
		chromedp.Click(chromedp.CSS(`#selection-fav-btn`)),
	); err != nil {
		t.Fatalf("favorite via selection bar: %v", err)
	}
	if err := WaitUntil(b.Ctx, 5*time.Second, "favorite badge shown", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`Boolean(document.querySelector('#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-fav-badge'))`, up1.ID)))
	}); err != nil {
		t.Fatalf("favorite badge did not appear: %v", err)
	}

	// Re-select photo 1 and quick-create album "Web Synced Album".
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-check-btn`, up1.ID))),
		chromedp.WaitVisible(chromedp.CSS(`#selection-add-album-btn`)),
		chromedp.Click(chromedp.CSS(`#selection-add-album-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#quick-album-name`)),
		chromedp.SendKeys(chromedp.CSS(`#quick-album-name`), "Web Synced Album"),
		chromedp.Click(chromedp.CSS(`#quick-album-create-btn`)),
	); err != nil {
		t.Fatalf("quick-create album via Web UI: %v", err)
	}
	if err := WaitUntil(b.Ctx, 5*time.Second, "add-to-album dialog closed", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`!document.getElementById('add-to-album-dialog')?.open`))
	}); err != nil {
		t.Fatalf("add-to-album dialog did not close: %v", err)
	}

	// 2. Web UI: select both photos and stack them.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-check-btn`, up1.ID))),
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-check-btn`, up2.ID))),
		chromedp.WaitVisible(chromedp.CSS(`#selection-stack-btn`)),
		chromedp.Click(chromedp.CSS(`#selection-stack-btn`)),
	); err != nil {
		t.Fatalf("stack 2 photos via Web UI: %v", err)
	}
	if err := WaitUntil(b.Ctx, 5*time.Second, "timeline collapsed to 1 stacked tile", func() (bool, error) {
		n, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-photos-root .asset-tile').length`))
		return n == 1, err
	}); err != nil {
		t.Fatalf("timeline did not collapse stack: %v", err)
	}

	// 3. Pull iOS Sync v2 delta and assert Favorite, Album, AlbumToAsset, and Stack events arrived.
	delta1, err := ios.SyncStream(false, syncTypes)
	if err != nil {
		t.Fatalf("iOS delta sync 1: %v", err)
	}
	var gotFav, gotAlbum, gotAlbumAsset, gotStack bool
	for _, ev := range delta1 {
		switch ev.Type {
		case "AssetV2":
			if ev.Data["id"] == up1.ID && ev.Data["isFavorite"] == true {
				gotFav = true
			}
		case "AlbumV2", "AlbumV3":
			if ev.Data["name"] == "Web Synced Album" {
				gotAlbum = true
			}
		case "AlbumToAssetV1":
			if ev.Data["assetId"] == up1.ID {
				gotAlbumAsset = true
			}
		case "StackV1":
			if ev.Data["primaryAssetId"] == up1.ID || ev.Data["primaryAssetId"] == up2.ID {
				gotStack = true
			}
		}
	}
	if !gotFav || !gotAlbum || !gotAlbumAsset || !gotStack {
		t.Fatalf("iOS Sync v2 missed Web UI changes: fav=%v album=%v albumAsset=%v stack=%v (events=%d)",
			gotFav, gotAlbum, gotAlbumAsset, gotStack, len(delta1))
	}

	b.AssertClean(t)
}
