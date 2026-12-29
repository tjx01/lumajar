//go:build e2e

package e2e

import (
	"archive/zip"
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/browser"
	"github.com/chromedp/chromedp"
	"github.com/tjx01/lumajar/internal/config"
)

func TestWebE2EPrimaryFlow(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("web@example.com", "Web Admin", "WebPass123!", true)

	// Pre-populate one EXIF JPEG and one real H.264 MP4 via the iOS Protocol Harness.
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "WebPass123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	photo := MakeEXIFJPEG(t, 800, 600, color.RGBA{R: 30, G: 140, B: 90, A: 255}, "Apple", "iPhone 16 Pro", "2026:12:05 14:30:00")
	photoSum := sha1.Sum(photo)
	stP, upP, err := ios.UploadAsset("WEB_IMG.jpg", photo, map[string]string{
		"fileCreatedAt":  "2026-12-05T14:30:00Z",
		"fileModifiedAt": "2026-12-05T14:30:00Z",
	}, base64.StdEncoding.EncodeToString(photoSum[:]))
	if err != nil || stP != 201 {
		t.Fatalf("upload photo failed: status=%d err=%v", stP, err)
	}

	video := MinimalH264MP4(t)
	videoSum := sha1.Sum(video)
	stV, upV, err := ios.UploadAsset("WEB_CLIP.mp4", video, map[string]string{
		"fileCreatedAt":  "2026-12-05T14:35:00Z",
		"fileModifiedAt": "2026-12-05T14:35:00Z",
		"duration":       "1000",
	}, base64.StdEncoding.EncodeToString(videoSum[:]))
	if err != nil || stV != 201 {
		t.Fatalf("upload video failed: status=%d err=%v", stV, err)
	}

	// Ack initial iOS Sync v2 cursor so subsequent checks only observe changes triggered in the Web UI.
	initEvents, err := ios.SyncStream(false, []string{"AuthUsersV2", "UsersV1", "AssetsV2", "AssetExifsV1"})
	if err != nil {
		t.Fatalf("initial iOS sync: %v", err)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(initEvents)); err != nil {
		t.Fatalf("ack initial iOS sync: %v", err)
	}

	browser := StartBrowser(t)

	// 1. Open app -> redirected to /auth/login -> login via UI.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Navigate(env.BaseURL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "WebPass123!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("login flow failed: %v", err)
	}
	curPath, err := chromedp.Run(browser.Ctx, chromedp.Location())
	if err != nil {
		t.Fatalf("get location after login: %v", err)
	}
	if !strings.HasSuffix(curPath, "/photos") {
		t.Fatalf("expected redirect to /photos after login, got %q", curPath)
	}

	// 2. Refresh page and verify session persists without bouncing back to login.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Reload(),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("reload session check failed: %v", err)
	}
	curPath, err = chromedp.Run(browser.Ctx, chromedp.Location())
	if err != nil {
		t.Fatalf("get location after reload: %v", err)
	}
	if !strings.HasSuffix(curPath, "/photos") {
		t.Fatalf("expected /photos after reload, got %q", curPath)
	}

	// 3. Poll until asynchronous thumbnails finish generating and both timeline tiles render loaded images.
	if err := WaitUntil(browser.Ctx, 15*time.Second, "timeline thumbnails loaded", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const imgs = document.querySelectorAll('#timeline-photos-root .asset-tile img.tile-img');
			if (imgs.length < 2) return false;
			return Array.from(imgs).every(img => img.complete && img.naturalWidth > 0);
		})()`))
	}); err != nil {
		t.Fatalf("timeline thumbnails check failed: %v", err)
	}

	// 4. Click photo tile -> verify lightbox preview image, EXIF drawer, and Web favorite action.
	photoTileSel := chromedp.CSS(fmt.Sprintf(`.asset-tile[data-asset-id="%s"] .tile-open-btn`, upP.ID))
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(photoTileSel),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open]`)),
	); err != nil {
		t.Fatalf("open photo lightbox failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "lightbox preview image loaded", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const img = document.querySelector('dialog.viewer-dialog img.viewer-img');
			return Boolean(img && img.complete && img.naturalWidth > 0);
		})()`))
	}); err != nil {
		t.Fatalf("lightbox image failed to load: %v", err)
	}

	// Open EXIF info drawer and verify camera model & filename appear.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog button[aria-label="切换详情面板"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#viewer-info-panel`)),
	); err != nil {
		t.Fatalf("open EXIF drawer failed: %v", err)
	}
	var infoText string
	if err := WaitUntil(browser.Ctx, 10*time.Second, "EXIF details populated", func() (bool, error) {
		var evalErr error
		infoText, evalErr = chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('viewer-info-panel')?.textContent || ''`))
		return strings.Contains(infoText, "WEB_IMG.jpg") && strings.Contains(infoText, "iPhone 16 Pro"), evalErr
	}); err != nil {
		t.Fatalf("EXIF drawer missing expected metadata (got %q): %v", infoText, err)
	}

	// Favorite photo via lightbox UI.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog button[aria-label="收藏"]`)),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog button.viewer-icon-btn.is-favorite`)),
	); err != nil {
		t.Fatalf("favorite in lightbox failed: %v", err)
	}

	// 5. Cross-client consistency: iOS Sync v2 stream immediately receives AssetV2 with isFavorite=true.
	syncAfterFav, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("iOS sync after Web favorite failed: %v", err)
	}
	foundFav := false
	for _, ev := range syncAfterFav {
		if ev.Type == "AssetV2" && ev.Data["id"] == upP.ID && ev.Data["isFavorite"] == true {
			foundFav = true
		}
	}
	if !foundFav {
		t.Fatalf("expected iOS Sync v2 to emit AssetV2 isFavorite=true for %s, got %+v", upP.ID, syncAfterFav)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(syncAfterFav)); err != nil {
		t.Fatalf("ack iOS sync after favorite: %v", err)
	}

	// 6. Close lightbox, open video tile, and verify real H.264 MP4 playback metadata loads.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog button[aria-label="关闭查看器"]`)),
	); err != nil {
		t.Fatalf("click close viewer failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "viewer dialog closed", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`!document.querySelector('dialog.viewer-dialog')?.open`))
	}); err != nil {
		t.Fatalf("wait viewer closed failed: %v", err)
	}
	// Use live DOM lookup because favoriting in the lightbox re-renders the underlying timeline bucket.
	if err := WaitUntil(browser.Ctx, 10*time.Second, "video tile visible and clicked", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const el = document.querySelector('.asset-tile[data-asset-id="%s"] .tile-open-btn');
			if (!el) return false;
			el.click();
			return true;
		})()`, upV.ID)))
	}); err != nil {
		t.Fatalf("click video tile failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "video element present in lightbox", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`Boolean(document.querySelector('dialog.viewer-dialog[open] video.viewer-video'))`))
	}); err != nil {
		t.Fatalf("open video lightbox failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 15*time.Second, "video metadata loaded", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const v = document.querySelector('dialog.viewer-dialog video.viewer-video');
			return Boolean(v && v.readyState >= 1 && v.videoWidth > 0 && v.duration > 0);
		})()`))
	}); err != nil {
		t.Fatalf("video failed to decode in headless Chrome: %v", err)
	}
	// Trigger muted play and verify it does not error.
	playErr, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`(async () => {
		const v = document.querySelector('dialog.viewer-dialog video.viewer-video');
		v.muted = true;
		try {
			await v.play();
			v.pause();
			return '';
		} catch (e) {
			return String(e);
		}
	})()`, chromedp.EvalAwaitPromise))
	if err != nil {
		t.Fatalf("video play evaluation failed: %v", err)
	}
	if playErr != "" {
		t.Fatalf("video play() failed: %s", playErr)
	}

	// Close lightbox before navigating to Admin page.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog button[aria-label="关闭查看器"]`)),
	); err != nil {
		t.Fatalf("close video lightbox failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "video viewer dialog closed", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`!document.querySelector('dialog.viewer-dialog')?.open`))
	}); err != nil {
		t.Fatalf("wait video viewer closed failed: %v", err)
	}

	// 7. Place a new image directly on disk, open Admin page, verify status, and trigger local scan.
	scanDir := filepath.Join(env.Config.StorageDir, "2026", "11")
	if err := os.MkdirAll(scanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	diskImg := MakeJPEG(t, 400, 300, color.RGBA{R: 200, G: 80, B: 40, A: 255})
	if err := os.WriteFile(filepath.Join(scanDir, "SCANNED_IMG.jpg"), diskImg, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#nav-admin`)),
		chromedp.WaitVisible(chromedp.CSS(`.admin-container`)),
	); err != nil {
		t.Fatalf("navigate to admin page failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "admin status loaded", func() (bool, error) {
		text, evalErr := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('admin-root')?.textContent || ''`))
		return strings.Contains(text, "v4.0.1"), evalErr
	}); err != nil {
		t.Fatalf("admin status failed to load: %v", err)
	}

	// Click "扫描本地库" button and wait until scan reports completion with 1 added asset.
	if _, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[any](`(() => {
		const btn = Array.from(document.querySelectorAll('#admin-root button')).find(b => b.textContent.trim() === '扫描本地库');
		if (!btn) throw new Error('scan button not found');
		btn.click();
		return true;
	})()`)); err != nil {
		t.Fatalf("click scan button failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 15*time.Second, "admin scan completed with added asset", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const rows = Array.from(document.querySelectorAll('.admin-scan-stats .admin-kv-row'));
			const map = Object.fromEntries(rows.map(r => [r.querySelector('dt')?.textContent?.trim(), r.querySelector('dd')?.textContent?.trim()]));
			return (map['状态'] || '').startsWith('已完成') && Number(map['新增资产']) >= 1;
		})()`))
	}); err != nil {
		t.Fatalf("admin scan did not complete as expected: %v", err)
	}

	// Navigate back to /photos and confirm the newly scanned asset appears in the timeline.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/photos"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#timeline-photos-root`)),
	); err != nil {
		t.Fatalf("navigate back to /photos failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 15*time.Second, "scanned photo visible in timeline", func() (bool, error) {
		count, evalErr := chromedp.Run(browser.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-photos-root .asset-tile').length`))
		return count >= 3, evalErr
	}); err != nil {
		t.Fatalf("timeline did not show newly scanned asset: %v", err)
	}

	// 7.5. Albums Web UI flow with cross-client iOS Sync v2 verification.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/albums"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#albums-root`)),
		chromedp.WaitVisible(chromedp.CSS(`#new-album-btn`)),
		chromedp.Click(chromedp.CSS(`#new-album-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#album-form-dialog[open]`)),
		chromedp.SendKeys(chromedp.CSS(`#album-name-input`), "E2E Travel Album"),
		chromedp.SendKeys(chromedp.CSS(`#album-desc-input`), "Created via headless Chrome"),
		chromedp.Click(chromedp.CSS(`#album-form-submit`)),
	); err != nil {
		t.Fatalf("create album in Web UI failed: %v", err)
	}
	var createdAlbumID string
	if err := WaitUntil(browser.Ctx, 10*time.Second, "new album card visible in /albums", func() (bool, error) {
		var evalErr error
		createdAlbumID, evalErr = chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`(() => {
			const link = Array.from(document.querySelectorAll('#albums-root a.album-card-link'))
				.find(a => a.textContent.includes('E2E Travel Album'));
			return link ? (link.dataset.albumId || '') : '';
		})()`))
		return createdAlbumID != "", evalErr
	}); err != nil {
		t.Fatalf("created album card not found in /albums: %v", err)
	}

	// Open the newly created album, add the uploaded photo via picker dialog, and verify timeline renders it.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#albums-root a.album-card-link[data-album-id="%s"]`, createdAlbumID))),
		chromedp.WaitVisible(chromedp.CSS(`#timeline-album-root`)),
		chromedp.WaitVisible(chromedp.CSS(`#album-add-photos-btn`)),
		chromedp.Click(chromedp.CSS(`#album-add-photos-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#add-photos-dialog[open]`)),
	); err != nil {
		t.Fatalf("open album detail and add-photos dialog failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "target photo selectable in add-photos dialog", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const cb = document.querySelector('#add-photos-grid input.photo-picker-check[value="%s"]');
			if (!cb) return false;
			cb.click();
			return true;
		})()`, upP.ID)))
	}); err != nil {
		t.Fatalf("select photo in add-photos dialog failed: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#add-photos-confirm-btn`)),
	); err != nil {
		t.Fatalf("confirm add photo to album failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "photo visible in album timeline", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`Boolean(document.querySelector('#timeline-album-root .asset-tile[data-asset-id="%s"] .tile-open-btn'))`, upP.ID)))
	}); err != nil {
		t.Fatalf("photo did not appear in album detail timeline: %v", err)
	}

	// Cross-client: iOS Sync v2 must receive AlbumV3, AlbumUserV1, and AlbumToAssetV1.
	albumSyncTypes := []string{"AlbumsV3", "AlbumUsersV1", "AlbumToAssetsV1"}
	syncAfterAlbumAdd, err := ios.SyncStream(false, albumSyncTypes)
	if err != nil {
		t.Fatalf("iOS sync after Web album create/add failed: %v", err)
	}
	sawAlV3, sawAlUser, sawAlAsset := false, false, false
	for _, ev := range syncAfterAlbumAdd {
		switch ev.Type {
		case "AlbumV3":
			if ev.Data["id"] == createdAlbumID && ev.Data["name"] == "E2E Travel Album" {
				sawAlV3 = true
			}
		case "AlbumUserV1":
			if ev.Data["albumId"] == createdAlbumID && ev.Data["role"] == "owner" {
				sawAlUser = true
			}
		case "AlbumToAssetV1":
			if ev.Data["albumId"] == createdAlbumID && ev.Data["assetId"] == upP.ID {
				sawAlAsset = true
			}
		}
	}
	if !sawAlV3 || !sawAlUser || !sawAlAsset {
		t.Fatalf("expected iOS Sync v2 album events after Web create/add: v3=%v user=%v asset=%v events=%+v", sawAlV3, sawAlUser, sawAlAsset, syncAfterAlbumAdd)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(syncAfterAlbumAdd)); err != nil {
		t.Fatalf("ack iOS sync after album create/add: %v", err)
	}

	// Open photo inside album lightbox and verify info drawer displays the album membership chip.
	if _, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
		document.querySelector('#timeline-album-root .asset-tile[data-asset-id="%s"] .tile-open-btn').click();
		return true;
	})()`, upP.ID))); err != nil {
		t.Fatalf("open photo in album lightbox failed: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog button[aria-label="切换详情面板"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#viewer-info-panel`)),
	); err != nil {
		t.Fatalf("open info drawer in album lightbox failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "album chip shown in viewer info drawer", func() (bool, error) {
		text, evalErr := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('viewer-info-panel')?.textContent || ''`))
		return strings.Contains(text, "E2E Travel Album"), evalErr
	}); err != nil {
		t.Fatalf("viewer info drawer missing album membership chip: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog button[aria-label="关闭查看器"]`)),
	); err != nil {
		t.Fatalf("close album lightbox failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 5*time.Second, "album lightbox closed", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`!document.querySelector('dialog.viewer-dialog')?.open`))
	}); err != nil {
		t.Fatalf("album lightbox did not close: %v", err)
	}

	// Delete album via UI (must NOT delete underlying photo) and verify iOS Sync v2 receives delete events.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#album-delete-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#confirm-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`#confirm-ok-btn`)),
	); err != nil {
		t.Fatalf("delete album in Web UI failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "redirected to /albums after delete", func() (bool, error) {
		loc, evalErr := chromedp.Run(browser.Ctx, chromedp.Location())
		return strings.HasSuffix(loc, "/albums"), evalErr
	}); err != nil {
		t.Fatalf("did not navigate back to /albums after delete: %v", err)
	}
	syncAfterAlbumDel, err := ios.SyncStream(false, albumSyncTypes)
	if err != nil {
		t.Fatalf("iOS sync after Web album delete failed: %v", err)
	}
	sawAlDel, sawAlUserDel := false, false
	for _, ev := range syncAfterAlbumDel {
		if ev.Type == "AlbumDeleteV1" && ev.Data["albumId"] == createdAlbumID {
			sawAlDel = true
		}
		if ev.Type == "AlbumUserDeleteV1" && ev.Data["albumId"] == createdAlbumID {
			sawAlUserDel = true
		}
	}
	if !sawAlDel || !sawAlUserDel {
		t.Fatalf("expected AlbumDeleteV1 & AlbumUserDeleteV1 after Web album delete: del=%v userDel=%v events=%+v", sawAlDel, sawAlUserDel, syncAfterAlbumDel)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(syncAfterAlbumDel)); err != nil {
		t.Fatalf("ack iOS sync after album delete: %v", err)
	}

	// Navigate back to /photos so step 8 starts cleanly on the timeline and verifies photo upP survived album deletion.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/photos"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#timeline-photos-root`)),
	); err != nil {
		t.Fatalf("navigate back to /photos after album test failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "photo upP still exists in /photos after album delete", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`Boolean(document.querySelector('#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-open-btn'))`, upP.ID)))
	}); err != nil {
		t.Fatalf("photo upP missing after album delete: %v", err)
	}

	// 8. Trash lifecycle via Web UI with cross-client iOS Sync v2 verification.
	// Open photo in lightbox and move to Trash.
	if err := WaitUntil(browser.Ctx, 10*time.Second, "photo tile clicked for trash", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const el = document.querySelector('#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-open-btn');
			if (!el) return false;
			el.click();
			return true;
		})()`, upP.ID)))
	}); err != nil {
		t.Fatalf("open photo tile for trash failed: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="移入回收站"]`)),
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="移入回收站"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#confirm-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`#confirm-ok-btn`)),
	); err != nil {
		t.Fatalf("move photo to trash failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "photo removed from timeline after trash", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`!document.querySelector('#timeline-photos-root .asset-tile[data-asset-id="%s"]')`, upP.ID)))
	}); err != nil {
		t.Fatalf("photo still visible in timeline after trash: %v", err)
	}
	// Close viewer if still open on next photo.
	_, _ = chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
		const d = document.querySelector('dialog.viewer-dialog');
		if (d && d.open) d.close();
		return true;
	})()`))
	if err := WaitUntil(browser.Ctx, 5*time.Second, "viewer closed before opening trash", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`!document.querySelector('dialog.viewer-dialog')?.open`))
	}); err != nil {
		t.Fatalf("viewer did not close: %v", err)
	}

	// Cross-client: iOS Sync v2 must receive AssetV2 with non-null deletedAt (NOT AssetDeleteV1).
	syncAfterTrash, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("iOS sync after Web trash failed: %v", err)
	}
	foundTrashed := false
	for _, ev := range syncAfterTrash {
		if ev.Type == "AssetDeleteV1" && ev.Data["assetId"] == upP.ID {
			t.Fatalf("Web trash must NOT emit AssetDeleteV1 for %s", upP.ID)
		}
		if ev.Type == "AssetV2" && ev.Data["id"] == upP.ID && ev.Data["deletedAt"] != nil && ev.Data["deletedAt"] != "" {
			foundTrashed = true
		}
	}
	if !foundTrashed {
		t.Fatalf("expected iOS Sync v2 AssetV2 with deletedAt for %s, got %+v", upP.ID, syncAfterTrash)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(syncAfterTrash)); err != nil {
		t.Fatalf("ack iOS sync after trash: %v", err)
	}

	// Navigate to /trash, verify photo is listed, and restore it via lightbox.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/trash"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#timeline-trash-root`)),
	); err != nil {
		t.Fatalf("navigate to /trash failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "trashed photo visible in /trash", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`Boolean(document.querySelector('#timeline-trash-root .asset-tile[data-asset-id="%s"] .tile-open-btn'))`, upP.ID)))
	}); err != nil {
		t.Fatalf("trashed photo missing in /trash: %v", err)
	}
	if _, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
		document.querySelector('#timeline-trash-root .asset-tile[data-asset-id="%s"] .tile-open-btn').click();
		return true;
	})()`, upP.ID))); err != nil {
		t.Fatalf("click trashed photo failed: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="还原"]`)),
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="还原"]`)),
	); err != nil {
		t.Fatalf("restore photo from trash lightbox failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "trash empty after restore", func() (bool, error) {
		text, evalErr := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('timeline-trash-root')?.textContent || ''`))
		return strings.Contains(text, "回收站为空"), evalErr
	}); err != nil {
		t.Fatalf("trash did not become empty after restore: %v", err)
	}

	// Cross-client: iOS Sync v2 must receive AssetV2 with deletedAt=null.
	syncAfterRestore, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("iOS sync after Web restore failed: %v", err)
	}
	foundRestored := false
	for _, ev := range syncAfterRestore {
		if ev.Type == "AssetV2" && ev.Data["id"] == upP.ID && ev.Data["deletedAt"] == nil {
			foundRestored = true
		}
	}
	if !foundRestored {
		t.Fatalf("expected iOS Sync v2 AssetV2 with deletedAt=null for %s, got %+v", upP.ID, syncAfterRestore)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(syncAfterRestore)); err != nil {
		t.Fatalf("ack iOS sync after restore: %v", err)
	}

	// Move photo to trash again via selection bar, then empty Trash via Web UI -> verify AssetDeleteV1.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/photos"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#timeline-photos-root`)),
	); err != nil {
		t.Fatalf("navigate back to /photos for bulk trash failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "restored photo back in /photos", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`Boolean(document.querySelector('#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-check-btn'))`, upP.ID)))
	}); err != nil {
		t.Fatalf("restored photo missing in /photos: %v", err)
	}
	if _, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
		document.querySelector('#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-check-btn').click();
		return true;
	})()`, upP.ID))); err != nil {
		t.Fatalf("select restored photo failed: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.WaitVisible(chromedp.CSS(`#selection-delete-btn`)),
		chromedp.Click(chromedp.CSS(`#selection-delete-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#confirm-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`#confirm-ok-btn`)),
	); err != nil {
		t.Fatalf("bulk move to trash failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "photo removed from /photos after bulk trash", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`!document.querySelector('#timeline-photos-root .asset-tile[data-asset-id="%s"]')`, upP.ID)))
	}); err != nil {
		t.Fatalf("photo still in /photos after bulk trash: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/trash"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#empty-trash-btn`)),
		chromedp.Click(chromedp.CSS(`#empty-trash-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#confirm-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`#confirm-ok-btn`)),
	); err != nil {
		t.Fatalf("empty trash in Web UI failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "trash empty after empty-trash", func() (bool, error) {
		text, evalErr := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('timeline-trash-root')?.textContent || ''`))
		return strings.Contains(text, "回收站为空"), evalErr
	}); err != nil {
		t.Fatalf("trash did not show empty state after emptying: %v", err)
	}

	syncAfterEmpty, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("iOS sync after Web empty trash failed: %v", err)
	}
	foundPurged := false
	for _, ev := range syncAfterEmpty {
		if ev.Type == "AssetDeleteV1" && ev.Data["assetId"] == upP.ID {
			foundPurged = true
		}
	}
	if !foundPurged {
		t.Fatalf("expected iOS Sync v2 AssetDeleteV1 after Web empty trash for %s, got %+v", upP.ID, syncAfterEmpty)
	}
}

func waitForCompletedZip(t *testing.T, dir string, timeout time.Duration, seen map[string]bool) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read download dir %s: %v", dir, err)
		}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			if seen[name] {
				continue
			}
			lower := strings.ToLower(name)
			if strings.HasSuffix(lower, ".crdownload") || strings.HasSuffix(lower, ".tmp") {
				continue
			}
			if strings.HasSuffix(lower, ".zip") {
				full := filepath.Join(dir, name)
				if fi, err := os.Stat(full); err == nil && fi.Size() > 0 {
					seen[name] = true
					return full
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for completed .zip download in %s", dir)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func readZipEntries(t *testing.T, zipPath string) map[string][]byte {
	t.Helper()
	data, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatalf("read zip %s: %v", zipPath, err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("parse zip %s: %v", zipPath, err)
	}
	out := make(map[string][]byte, len(zr.File))
	for _, zf := range zr.File {
		if zf.Method != zip.Store {
			t.Errorf("zip entry %s expected Store method (%d), got %d", zf.Name, zip.Store, zf.Method)
		}
		rc, err := zf.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", zf.Name, err)
		}
		b, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read zip entry %s: %v", zf.Name, err)
		}
		out[zf.Name] = b
	}
	return out
}

func TestWebE2EDownloadArchive(t *testing.T) {
	img1 := MakeJPEG(t, 640, 480, color.RGBA{R: 210, G: 60, B: 60, A: 255})
	img2 := MakeJPEG(t, 660, 480, color.RGBA{R: 60, G: 190, B: 90, A: 255})
	capBytes := int64(len(img1) + len(img2) - 1)
	if int64(len(img1)) > capBytes {
		capBytes = int64(len(img1))
	}

	env := NewTestEnv(t, TestEnvOptions{
		ModifyConfig: func(cfg *config.Config) {
			// Force multi-part split for the two images while allowing single-image downloads.
			cfg.DownloadArchiveMaxBytes = capBytes
		},
	})
	user := env.SeedUser("webdl@example.com", "Web DL", "WebDLPass1!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "WebDLPass1!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}
	upload := func(name string, data []byte) string {
		t.Helper()
		sum := sha1.Sum(data)
		st, res, err := ios.UploadAsset(name, data, map[string]string{
			"fileCreatedAt":  "2026-12-12T10:00:00Z",
			"fileModifiedAt": "2026-12-12T10:00:00Z",
		}, base64.StdEncoding.EncodeToString(sum[:]))
		if err != nil || st != http.StatusCreated {
			t.Fatalf("upload %s failed: status=%d err=%v", name, st, err)
		}
		return res.ID
	}
	id1 := upload("export.jpg", img1)
	id2 := upload("export.jpg", img2)

	var albumResp struct {
		ID string `json:"id"`
	}
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/albums", map[string]any{
		"albumName": "Export Album",
		"assetIds":  []string{id1, id2},
	}, &albumResp); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create album failed: status=%d err=%v body=%s", resp.StatusCode, err, string(raw))
	}

	downloadDir := t.TempDir()
	b := StartBrowser(t)

	// Direct browser downloads into isolated t.TempDir() via CDP.
	if _, err := chromedp.Call(b.Ctx, browser.SetDownloadBehavior, browser.SetDownloadBehaviorParams{
		Behavior:     browser.SetDownloadBehaviorBehaviorAllow,
		DownloadPath: downloadDir,
	}); err != nil {
		t.Fatalf("set CDP download behavior: %v", err)
	}

	// Login.
	if err := chromedp.Do(b.Ctx,
		chromedp.Navigate(env.BaseURL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "WebDLPass1!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	seenZips := map[string]bool{}

	// 1. Single-asset direct download from timeline selection bar (1 archive -> direct download without dialog).
	if err := WaitUntil(b.Ctx, 10*time.Second, "photo tile selectable", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const cb = document.querySelector('#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-check-btn');
			if (!cb) return false;
			cb.click();
			return true;
		})()`, id1)))
	}); err != nil {
		t.Fatalf("select single photo failed: %v", err)
	}
	if err := chromedp.Do(b.Ctx,
		chromedp.WaitVisible(chromedp.CSS(`#selection-download-btn`)),
		chromedp.Click(chromedp.CSS(`#selection-download-btn`)),
	); err != nil {
		t.Fatalf("click selection download failed: %v", err)
	}
	singleZip := waitForCompletedZip(t, downloadDir, 15*time.Second, seenZips)
	singleEntries := readZipEntries(t, singleZip)
	if len(singleEntries) != 1 || !bytes.Equal(singleEntries["export.jpg"], img1) {
		t.Fatalf("single zip content mismatch: keys=%d match=%v", len(singleEntries), bytes.Equal(singleEntries["export.jpg"], img1))
	}

	// 2. Album detail "打包下载" with totalSize > download_archive_max_bytes opens multi-part dialog.
	if err := chromedp.Do(b.Ctx,
		chromedp.Navigate(env.BaseURL+"/albums/"+albumResp.ID),
		chromedp.WaitVisible(chromedp.CSS(`#album-download-btn`)),
		chromedp.Click(chromedp.CSS(`#album-download-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#download-archives-dialog[open]`)),
	); err != nil {
		t.Fatalf("open multi-part download dialog failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "2 archive rows shown", func() (bool, error) {
		n, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#download-archives-list .archive-item button').length`))
		return n == 2, err
	}); err != nil {
		t.Fatalf("expected 2 archive rows in dialog: %v", err)
	}

	// Trigger both part downloads and verify exact original bytes across the two archives.
	collected := map[string]bool{}
	for idx := 0; idx < 2; idx++ {
		if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			document.querySelectorAll('#download-archives-list .archive-item button')[%d].click();
			return true;
		})()`, idx))); err != nil {
			t.Fatalf("click part %d download failed: %v", idx+1, err)
		}
		zp := waitForCompletedZip(t, downloadDir, 15*time.Second, seenZips)
		entries := readZipEntries(t, zp)
		for _, data := range entries {
			if bytes.Equal(data, img1) {
				collected["img1"] = true
			} else if bytes.Equal(data, img2) {
				collected["img2"] = true
			}
		}
	}
	if !collected["img1"] || !collected["img2"] {
		t.Fatalf("expected multi-part archives to contain both img1 and img2, got %+v", collected)
	}
}

func TestWebE2ESearch(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("web-search@example.com", "Search User", "WebSearch1!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "WebSearch1!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	appleImg := MakeEXIFJPEG(t, 480, 360, color.RGBA{R: 40, G: 110, B: 200, A: 255}, "Apple", "iPhone 16 Pro", "2026:07:10 10:00:00")
	sumA := sha1.Sum(appleImg)
	stA, upA, err := ios.UploadAsset("KYOTO_01.jpg", appleImg, map[string]string{
		"fileCreatedAt":  "2026-07-10T10:00:00Z",
		"fileModifiedAt": "2026-07-10T10:00:00Z",
		"isFavorite":     "true",
	}, base64.StdEncoding.EncodeToString(sumA[:]))
	if err != nil || stA != 201 {
		t.Fatalf("upload apple photo: status=%d err=%v", stA, err)
	}

	sonyImg := MakeEXIFJPEG(t, 480, 360, color.RGBA{R: 210, G: 90, B: 70, A: 255}, "Sony", "A7C II", "2026:08:12 15:00:00")
	sumS := sha1.Sum(sonyImg)
	stS, upS, err := ios.UploadAsset("OSAKA_02.jpg", sonyImg, map[string]string{
		"fileCreatedAt":  "2026-08-12T15:00:00Z",
		"fileModifiedAt": "2026-08-12T15:00:00Z",
	}, base64.StdEncoding.EncodeToString(sumS[:]))
	if err != nil || stS != 201 {
		t.Fatalf("upload sony photo: status=%d err=%v", stS, err)
	}

	b := StartBrowser(t)

	// 1. Login.
	if err := chromedp.Do(b.Ctx,
		chromedp.Navigate(env.BaseURL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "WebSearch1!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	// 2. Submit global search bar for "KYOTO" -> routes to /search and shows only KYOTO_01.jpg.
	if err := chromedp.Do(b.Ctx,
		chromedp.WaitVisible(chromedp.CSS(`#global-search-input`)),
		chromedp.SendKeys(chromedp.CSS(`#global-search-input`), "KYOTO"),
		chromedp.Click(chromedp.CSS(`#global-search-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#search-root`)),
	); err != nil {
		t.Fatalf("global search submit failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "KYOTO search result rendered", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const tiles = Array.from(document.querySelectorAll('#search-results-grid .asset-tile'));
			return tiles.length === 1 && tiles[0].dataset.assetId === %q;
		})()`, upA.ID)))
	}); err != nil {
		t.Fatalf("expected only KYOTO tile: %v", err)
	}

	// 3. Expand collapsible 5-dimension filter panel and verify cascading camera-make -> camera-model suggestions.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`#global-search-filter-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#search-filter-panel`)),
	); err != nil {
		t.Fatalf("expand search filter panel failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "camera make dropdown populated", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			const opts = Array.from(document.querySelectorAll('#search-filter-make option')).map(o => o.value);
			return opts.includes('Apple') && opts.includes('Sony');
		})()`))
	}); err != nil {
		t.Fatalf("camera make suggestions missing: %v", err)
	}

	// Clear filename, select make=Sony, wait for cascading model option, then submit.
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
		document.getElementById('search-filter-filename').value = '';
		const makeSel = document.getElementById('search-filter-make');
		makeSel.value = 'Sony';
		makeSel.dispatchEvent(new Event('change', { bubbles: true }));
		return true;
	})()`)); err != nil {
		t.Fatalf("select Sony make failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "cascading Sony model dropdown populated", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			const opts = Array.from(document.querySelectorAll('#search-filter-model option')).map(o => o.value);
			return opts.includes('A7C II') && !opts.includes('iPhone 16 Pro');
		})()`))
	}); err != nil {
		t.Fatalf("cascading camera model failed: %v", err)
	}
	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#search-filter-submit-btn`))); err != nil {
		t.Fatalf("submit filter form failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "Sony filtered result rendered", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const tiles = Array.from(document.querySelectorAll('#search-results-grid .asset-tile'));
			return tiles.length === 1 && tiles[0].dataset.assetId === %q;
		})()`, upS.ID)))
	}); err != nil {
		t.Fatalf("expected only Sony tile: %v", err)
	}

	// 4. Open Sony result in lightbox and favorite it from search results.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#search-results-grid .asset-tile[data-asset-id="%s"] .tile-open-btn`, upS.ID))),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog button[aria-label="收藏"]`)),
	); err != nil {
		t.Fatalf("open lightbox and favorite from search failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "favorite updated on search tile", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`Boolean(document.querySelector('#search-results-grid .asset-tile[data-asset-id="%s"] .tile-fav-badge'))`, upS.ID)))
	}); err != nil {
		t.Fatalf("expected favorite badge on search tile: %v", err)
	}

	// 5. Close lightbox, reset filters, verify favorite-only filter returns both assets.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog button[aria-label="关闭查看器"]`)),
		chromedp.Click(chromedp.CSS(`#search-filter-reset-btn`)),
	); err != nil {
		t.Fatalf("close lightbox and reset filters failed: %v", err)
	}
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
		document.getElementById('search-filter-fav').checked = true;
		document.getElementById('search-filter-submit-btn').click();
		return true;
	})()`)); err != nil {
		t.Fatalf("apply favorite-only filter failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "favorite-only filter returns 2 assets", func() (bool, error) {
		n, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#search-results-grid .asset-tile').length`))
		return n == 2, err
	}); err != nil {
		t.Fatalf("expected 2 favorite assets: %v", err)
	}
}

func TestWebE2ERouteCaching(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("cache@example.com", "Cache Admin", "CachePass1!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "CachePass1!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}
	img := MakeEXIFJPEG(t, 480, 360, color.RGBA{R: 60, G: 150, B: 100, A: 255}, "Apple", "iPhone 16 Pro", "2026:12:08 10:00:00")
	sum := sha1.Sum(img)
	st, up, err := ios.UploadAsset("CACHE_01.jpg", img, map[string]string{
		"fileCreatedAt":  "2026-12-08T10:00:00Z",
		"fileModifiedAt": "2026-12-08T10:00:00Z",
	}, base64.StdEncoding.EncodeToString(sum[:]))
	if err != nil || st != 201 {
		t.Fatalf("upload photo: status=%d err=%v", st, err)
	}
	var albumResp struct {
		ID string `json:"id"`
	}
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/albums", map[string]any{
		"albumName": "Cached Album",
		"assetIds":  []string{up.ID},
	}, &albumResp); err != nil || resp.StatusCode != 201 {
		t.Fatalf("create album: status=%d err=%v body=%s", resp.StatusCode, err, string(raw))
	}

	b := StartBrowser(t)

	// Login.
	if err := chromedp.Do(b.Ctx,
		chromedp.Navigate(env.BaseURL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "CachePass1!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	// Count API fetches since last clearResourceTimings().
	countPath := func(path string) int {
		t.Helper()
		n, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](fmt.Sprintf(`performance.getEntriesByType('resource').filter(e => {
			try { return new URL(e.name).pathname === %q; } catch { return false; }
		}).length`, path)))
		if err != nil {
			t.Fatalf("count resource %s: %v", path, err)
		}
		return n
	}
	clearTimings := func() {
		t.Helper()
		if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => { performance.clearResourceTimings(); return true; })()`)); err != nil {
			t.Fatalf("clear resource timings: %v", err)
		}
	}

	// 1. /albums -> /photos -> /albums must reuse cache without refetching GET /api/albums.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/albums"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#albums-root a.album-card-link`)),
	); err != nil {
		t.Fatalf("open /albums failed: %v", err)
	}
	clearTimings()
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/photos"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#timeline-photos-root`)),
		chromedp.Click(chromedp.CSS(`a[data-nav="/albums"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#albums-root a.album-card-link`)),
	); err != nil {
		t.Fatalf("switch albums->photos->albums failed: %v", err)
	}
	if n := countPath("/api/albums"); n != 0 {
		t.Fatalf("expected 0 GET /api/albums requests on cached tab switch, got %d", n)
	}

	// Creating a new album refreshes /albums once.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`#new-album-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#album-form-dialog[open]`)),
		chromedp.SendKeys(chromedp.CSS(`#album-name-input`), "Second Album"),
		chromedp.Click(chromedp.CSS(`#album-form-submit`)),
	); err != nil {
		t.Fatalf("create second album failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "second album rendered after refresh", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`document.getElementById('albums-root')?.textContent?.includes('Second Album') || false`))
	}); err != nil {
		t.Fatalf("second album missing after create: %v", err)
	}
	if n := countPath("/api/albums"); n < 1 {
		t.Fatalf("expected GET /api/albums refresh after creating album, got %d", n)
	}

	// 2. /albums/:id -> /photos -> /albums/:id keeps cached title and skips refetching album detail.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#albums-root a.album-card-link[data-album-id="%s"]`, albumResp.ID))),
		chromedp.WaitVisible(chromedp.CSS(`#timeline-album-root`)),
	); err != nil {
		t.Fatalf("open album detail failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "album title loaded", func() (bool, error) {
		title, evalErr := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.getElementById('page-title')?.textContent || ''`))
		return title == "Cached Album", evalErr
	}); err != nil {
		t.Fatalf("album detail title did not load: %v", err)
	}
	clearTimings()
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/photos"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#timeline-photos-root`)),
	); err != nil {
		t.Fatalf("switch album detail->photos failed: %v", err)
	}
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
		window.LumaJar.navigate('/albums/%s');
		return true;
	})()`, albumResp.ID))); err != nil {
		t.Fatalf("navigate back to cached album detail failed: %v", err)
	}
	titleNow, err := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.getElementById('page-title')?.textContent || ''`))
	if err != nil || titleNow != "Cached Album" {
		t.Fatalf("expected cached title immediately without placeholder flash, got %q (err=%v)", titleNow, err)
	}
	if n := countPath("/api/albums/" + albumResp.ID); n != 0 {
		t.Fatalf("expected 0 GET /api/albums/%s requests on cached return, got %d", albumResp.ID, n)
	}

	// 3. /search with same URL filters skips duplicate POST /api/search/metadata
	// and does not load filter panel suggestions while collapsed.
	clearTimings()
	if err := chromedp.Do(b.Ctx,
		chromedp.SendKeys(chromedp.CSS(`#global-search-input`), "CACHE"),
		chromedp.Click(chromedp.CSS(`#global-search-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#search-root`)),
	); err != nil {
		t.Fatalf("search CACHE failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "search result rendered", func() (bool, error) {
		n, evalErr := chromedp.Run(b.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#search-results-grid .asset-tile').length`))
		return n == 1, evalErr
	}); err != nil {
		t.Fatalf("search result missing: %v", err)
	}
	if n := countPath("/api/search/suggestions"); n != 0 {
		t.Fatalf("expected 0 GET /api/search/suggestions while filter panel is collapsed, got %d", n)
	}
	if n := countPath("/api/tags"); n != 0 {
		t.Fatalf("expected 0 GET /api/tags while filter panel is collapsed, got %d", n)
	}
	clearTimings()
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/photos"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#timeline-photos-root`)),
	); err != nil {
		t.Fatalf("switch search->photos failed: %v", err)
	}
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => { window.LumaJar.navigate('/search?q=CACHE'); return true; })()`)); err != nil {
		t.Fatalf("navigate back to /search?q=CACHE failed: %v", err)
	}
	if n := countPath("/api/search/metadata"); n != 0 {
		t.Fatalf("expected 0 POST /api/search/metadata requests on same-filter return, got %d", n)
	}

	// 4. /admin reuses DOM node across tab switches while silently refreshing.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`#nav-admin`)),
		chromedp.WaitVisible(chromedp.CSS(`.admin-container`)),
	); err != nil {
		t.Fatalf("open /admin failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "admin status loaded", func() (bool, error) {
		text, evalErr := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.getElementById('admin-root')?.textContent || ''`))
		return strings.Contains(text, "v4.0.1"), evalErr
	}); err != nil {
		t.Fatalf("admin status did not load: %v", err)
	}
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
		window.__cachedAdminEl = document.querySelector('#admin-root .admin-container');
		return Boolean(window.__cachedAdminEl);
	})()`)); err != nil {
		t.Fatalf("capture admin container node failed: %v", err)
	}
	clearTimings()
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/photos"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#timeline-photos-root`)),
		chromedp.Click(chromedp.CSS(`#nav-admin`)),
		chromedp.WaitVisible(chromedp.CSS(`.admin-container`)),
	); err != nil {
		t.Fatalf("switch admin->photos->admin failed: %v", err)
	}
	sameNode, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`document.querySelector('#admin-root .admin-container') === window.__cachedAdminEl`))
	if err != nil || !sameNode {
		t.Fatalf("expected /admin DOM container to be reused without flash-rebuild (sameNode=%v err=%v)", sameNode, err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "admin silent refresh triggered", func() (bool, error) {
		return countPath("/api/admin/status") >= 1, nil
	}); err != nil {
		t.Fatalf("expected silent background GET /api/admin/status on returning to /admin: %v", err)
	}

	// 5. /shared-links caches across tab switches and invalidates via library.js sharedLinks:changed.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/shared-links"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#shared-links-root .state-empty`)),
	); err != nil {
		t.Fatalf("open /shared-links failed: %v", err)
	}
	clearTimings()
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/photos"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#timeline-photos-root`)),
		chromedp.Click(chromedp.CSS(`a[data-nav="/shared-links"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#shared-links-root .state-empty`)),
	); err != nil {
		t.Fatalf("switch shared-links->photos->shared-links failed: %v", err)
	}
	if n := countPath("/api/shared-links"); n != 0 {
		t.Fatalf("expected 0 GET /api/shared-links on cached tab switch, got %d", n)
	}
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => { window.LumaJar.navigate('/albums/%s'); return true; })()`, albumResp.ID))); err != nil {
		t.Fatalf("navigate to album detail for share failed: %v", err)
	}
	if err := chromedp.Do(b.Ctx,
		chromedp.WaitVisible(chromedp.CSS(`#album-share-btn`)),
		chromedp.Click(chromedp.CSS(`#album-share-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#share-dialog[open] #share-dialog-submit`)),
		chromedp.Click(chromedp.CSS(`#share-dialog-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#share-dialog-result:not([hidden])`)),
		chromedp.Click(chromedp.CSS(`#share-dialog .share-dialog-close-row button`)),
		chromedp.Click(chromedp.CSS(`a[data-nav="/shared-links"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#shared-links-root .shared-link-card`)),
	); err != nil {
		t.Fatalf("sharedLinks:changed refresh check failed: %v", err)
	}

	// 6. SearchView loads suggestions on panel open, ignores tags:changed while inactive/collapsed,
	// and sends only a single GET /api/tags when re-expanding the panel.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`#global-search-filter-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#search-filter-panel`)),
	); err != nil {
		t.Fatalf("open search filter panel failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "camera make suggestions loaded", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`Array.from(document.querySelectorAll('#search-filter-make option')).some(o => o.value === 'Apple')`))
	}); err != nil {
		t.Fatalf("camera make suggestions did not load: %v", err)
	}
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`#global-search-filter-btn`)),
		chromedp.Click(chromedp.CSS(`a[data-nav="/tags"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#tag-quick-create-input`)),
	); err != nil {
		t.Fatalf("collapse panel and open /tags failed: %v", err)
	}
	clearTimings()
	if err := chromedp.Do(b.Ctx,
		chromedp.SendKeys(chromedp.CSS(`#tag-quick-create-input`), "旅行"),
		chromedp.Click(chromedp.CSS(`#tag-quick-create-submit`)),
	); err != nil {
		t.Fatalf("create tag on /tags failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "new tag rendered on /tags", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`Boolean(document.querySelector('.tag-node-link[data-tag-value="旅行"]'))`))
	}); err != nil {
		t.Fatalf("new tag did not appear on /tags: %v", err)
	}
	if n := countPath("/api/search/suggestions"); n != 0 {
		t.Fatalf("expected 0 GET /api/search/suggestions on tags:changed while search inactive, got %d", n)
	}
	clearTimings()
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`#global-search-filter-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#search-filter-panel`)),
	); err != nil {
		t.Fatalf("re-expand search filter panel failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "new tag chip visible in search panel", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`Array.from(document.querySelectorAll('.search-tag-chip')).some(el => el.textContent.trim() === '旅行')`))
	}); err != nil {
		t.Fatalf("new tag chip did not appear in search filter panel: %v", err)
	}
	if n := countPath("/api/tags"); n != 1 {
		t.Fatalf("expected exactly 1 GET /api/tags when re-expanding dirty search panel, got %d", n)
	}
	if n := countPath("/api/search/suggestions"); n != 0 {
		t.Fatalf("expected 0 GET /api/search/suggestions when only tags were dirty, got %d", n)
	}
}

func TestWebE2ECacheInvalidationRegressions(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("cache-reg@example.com", "Cache Reg", "CacheReg1!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "CacheReg1!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	upload := func(name string, ts string, c color.RGBA, fav bool) string {
		t.Helper()
		img := MakeEXIFJPEG(t, 480, 360, c, "Apple", "iPhone 16 Pro", "2026:12:09 10:00:00")
		sum := sha1.Sum(img)
		extra := map[string]string{
			"fileCreatedAt":  ts,
			"fileModifiedAt": ts,
		}
		if fav {
			extra["isFavorite"] = "true"
		}
		st, up, err := ios.UploadAsset(name, img, extra, base64.StdEncoding.EncodeToString(sum[:]))
		if err != nil || st != http.StatusCreated {
			t.Fatalf("upload %s failed: status=%d err=%v", name, st, err)
		}
		return up.ID
	}

	idFav := upload("FAV_INIT.jpg", "2026-12-09T10:00:00Z", color.RGBA{R: 50, G: 130, B: 220, A: 255}, true)
	idNew := upload("FAV_LATER.jpg", "2026-12-09T10:05:00Z", color.RGBA{R: 220, G: 120, B: 50, A: 255}, false)

	var albumResp struct {
		ID string `json:"id"`
	}
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/albums", map[string]any{
		"albumName": "NoReload Album",
		"assetIds":  []string{idFav, idNew},
	}, &albumResp); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create album failed: status=%d err=%v body=%s", resp.StatusCode, err, string(raw))
	}

	b := StartBrowser(t)

	if err := chromedp.Do(b.Ctx,
		chromedp.Navigate(env.BaseURL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "CacheReg1!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	countPath := func(path string) int {
		t.Helper()
		n, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](fmt.Sprintf(`performance.getEntriesByType('resource').filter(e => {
			try { return new URL(e.name).pathname === %q; } catch { return false; }
		}).length`, path)))
		if err != nil {
			t.Fatalf("count resource %s: %v", path, err)
		}
		return n
	}
	clearTimings := func() {
		t.Helper()
		if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => { performance.clearResourceTimings(); return true; })()`)); err != nil {
			t.Fatalf("clear resource timings: %v", err)
		}
	}

	// Regression 1: SearchView cached with fav=true must invalidate when a new asset is favorited elsewhere.
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => { window.LumaJar.navigate('/search?fav=true'); return true; })()`)); err != nil {
		t.Fatalf("navigate to /search?fav=true failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "initial fav search shows 1 asset", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const tiles = Array.from(document.querySelectorAll('#search-results-grid .asset-tile'));
			return tiles.length === 1 && tiles[0].dataset.assetId === %q;
		})()`, idFav)))
	}); err != nil {
		t.Fatalf("initial /search?fav=true mismatch: %v", err)
	}

	// Go to /photos and favorite idNew via lightbox.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/photos"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#timeline-photos-root`)),
	); err != nil {
		t.Fatalf("navigate to /photos failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "idNew visible in /photos", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`Boolean(document.querySelector('#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-open-btn'))`, idNew)))
	}); err != nil {
		t.Fatalf("idNew missing in /photos: %v", err)
	}
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-open-btn`, idNew))),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="收藏"]`)),
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="收藏"]`)),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog button.viewer-icon-btn.is-favorite`)),
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog button[aria-label="关闭查看器"]`)),
	); err != nil {
		t.Fatalf("favorite idNew in lightbox failed: %v", err)
	}

	// Return to /search?fav=true and verify it re-queries and displays BOTH favorites.
	clearTimings()
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => { window.LumaJar.navigate('/search?fav=true'); return true; })()`)); err != nil {
		t.Fatalf("return to /search?fav=true failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "fav search refreshed to show 2 assets", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const ids = Array.from(document.querySelectorAll('#search-results-grid .asset-tile')).map(el => el.dataset.assetId);
			return ids.length === 2 && ids.includes(%q) && ids.includes(%q);
		})()`, idFav, idNew)))
	}); err != nil {
		t.Fatalf("expected /search?fav=true to show newly favorited asset: %v", err)
	}
	if n := countPath("/api/search/metadata"); n < 1 {
		t.Fatalf("expected POST /api/search/metadata reload after favoriting elsewhere, got %d", n)
	}

	// Regression 2: Setting album cover and removing a single asset from album lightbox must NOT reload album timeline buckets.
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => { window.LumaJar.navigate('/albums/%s'); return true; })()`, albumResp.ID))); err != nil {
		t.Fatalf("navigate to album detail failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "album timeline shows 2 assets", func() (bool, error) {
		n, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-album-root .asset-tile').length`))
		return n == 2, err
	}); err != nil {
		t.Fatalf("album timeline did not load 2 assets: %v", err)
	}
	// Wait until album metadata title finishes loading so initial GET /api/albums/:id settles.
	if err := WaitUntil(b.Ctx, 10*time.Second, "album title loaded", func() (bool, error) {
		title, err := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.getElementById('page-title')?.textContent || ''`))
		return title == "NoReload Album", err
	}); err != nil {
		t.Fatalf("album title did not load: %v", err)
	}

	// Open idNew in album lightbox.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#timeline-album-root .asset-tile[data-asset-id="%s"] .tile-open-btn`, idNew))),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="设为相册封面"]`)),
	); err != nil {
		t.Fatalf("open album lightbox failed: %v", err)
	}

	// Clear resource timings and set album cover.
	clearTimings()
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="设为相册封面"]`)),
	); err != nil {
		t.Fatalf("click set album cover failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "set cover toast shown", func() (bool, error) {
		text, err := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.getElementById('toast-region')?.textContent || ''`))
		return strings.Contains(text, "已设为相册封面"), err
	}); err != nil {
		t.Fatalf("set cover toast did not appear: %v", err)
	}
	if n := countPath("/api/timeline/buckets"); n != 0 {
		t.Fatalf("expected 0 /api/timeline/buckets requests after setting album cover, got %d", n)
	}

	// Clear resource timings and remove idNew from album via lightbox.
	clearTimings()
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="移出相册"]`)),
	); err != nil {
		t.Fatalf("click remove from album failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "removed asset disappears from album timeline", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const ids = Array.from(document.querySelectorAll('#timeline-album-root .asset-tile')).map(el => el.dataset.assetId);
			return ids.length === 1 && ids[0] === %q;
		})()`, idFav)))
	}); err != nil {
		t.Fatalf("album timeline did not update locally after removing single asset: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "album metadata refresh settled", func() (bool, error) {
		return countPath("/api/albums/"+albumResp.ID) >= 1, nil
	}); err != nil {
		t.Fatalf("expected album metadata GET refresh after removing asset: %v", err)
	}
	if n := countPath("/api/timeline/buckets"); n != 0 {
		t.Fatalf("expected 0 /api/timeline/buckets requests after removing single asset from album, got %d", n)
	}
}

func TestWebE2ELivePhotoPlaybackAndLifecycle(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("liveweb@example.com", "Live Web", "LiveWeb123!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "LiveWeb123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	// Upload hidden H.264 .mov companion and parent Live Photo image.
	// Remux to real QuickTime container (ftyp qt) when ffmpeg is available.
	movData := MinimalH264MP4(t)
	if ff := FindFFmpeg(); ff != "" {
		inPath := filepath.Join(t.TempDir(), "src.mp4")
		outPath := filepath.Join(t.TempDir(), "src.mov")
		if err := os.WriteFile(inPath, movData, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := remuxToMOV(ff, inPath, outPath); err != nil {
			t.Fatalf("ffmpeg remux to mov failed: %v", err)
		}
		bMov, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatal(err)
		}
		movData = bMov
	}
	movSum := sha1.Sum(movData)
	stM, upM, err := ios.UploadAsset("IMG_WEB_LIVE.MOV", movData, map[string]string{
		"fileCreatedAt":  "2026-12-08T10:00:00Z",
		"fileModifiedAt": "2026-12-08T10:00:00Z",
		"visibility":     "hidden",
		"duration":       "1000",
	}, base64.StdEncoding.EncodeToString(movSum[:]))
	if err != nil || stM != 201 {
		t.Fatalf("upload live mov failed: %d %v", stM, err)
	}

	stillData := MakeJPEG(t, 600, 400, color.RGBA{R: 70, G: 130, B: 210, A: 255})
	stillSum := sha1.Sum(stillData)
	stP, upP, err := ios.UploadAsset("IMG_WEB_LIVE.JPG", stillData, map[string]string{
		"fileCreatedAt":    "2026-12-08T10:00:00Z",
		"fileModifiedAt":   "2026-12-08T10:00:00Z",
		"livePhotoVideoId": upM.ID,
	}, base64.StdEncoding.EncodeToString(stillSum[:]))
	if err != nil || stP != 201 {
		t.Fatalf("upload live jpg failed: %d %v", stP, err)
	}

	initEvs, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(initEvs)); err != nil {
		t.Fatalf("ack initial sync: %v", err)
	}

	b := StartBrowser(t)
	if err := chromedp.Do(b.Ctx,
		chromedp.Navigate(env.BaseURL+"/auth/login"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "LiveWeb123!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	// Timeline must display only 1 tile (the parent image) with a LIVE badge; hidden .mov must not appear.
	if err := WaitUntil(b.Ctx, 15*time.Second, "live photo tile with LIVE badge", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const tiles = document.querySelectorAll('#timeline-photos-root .asset-tile');
			if (tiles.length !== 1) return false;
			const tile = tiles[0];
			return tile.dataset.assetId === %q && tile.querySelector('.tile-live-badge')?.textContent?.includes('LIVE');
		})()`, upP.ID)))
	}); err != nil {
		t.Fatalf("live photo badge check failed: %v", err)
	}

	// Open lightbox and verify background preload fetches the companion video before clicking play.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`.asset-tile[data-asset-id="%s"] .tile-open-btn`, upP.ID))),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open] .viewer-live-btn`)),
	); err != nil {
		t.Fatalf("open live photo lightbox failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 15*time.Second, "live photo video preloaded while hidden", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			const v = document.querySelector('dialog.viewer-dialog video.viewer-live-video');
			if (!v || v.readyState < 2 || !v.paused || v.classList.contains('is-playing')) return false;
			window.__preloadedLiveVideo = v;
			return true;
		})()`))
	}); err != nil {
		t.Fatalf("live photo preload check failed: %v", err)
	}

	// Verify /video/playback serves transcoded video/mp4 when ffmpeg is available.
	if FindFFmpeg() != "" {
		if err := WaitUntil(b.Ctx, 15*time.Second, "cached live mp4 served as video/mp4", func() (bool, error) {
			ct, err := chromedp.Run(b.Ctx, chromedp.Evaluate[string](fmt.Sprintf(`(async () => {
				const resp = await fetch('/api/assets/%s/video/playback', { credentials: 'same-origin' });
				return resp.ok ? (resp.headers.get('content-type') || '') : ('HTTP_' + resp.status);
			})()`, upM.ID), chromedp.EvalAwaitPromise))
			return strings.HasPrefix(ct, "video/mp4"), err
		}); err != nil {
			t.Fatalf("expected /video/playback to return video/mp4 when ffmpeg present: %v", err)
		}
	}

	// Click play and verify the exact preloaded <video> element is reused and plays without error.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog[open] .viewer-live-btn`)),
	); err != nil {
		t.Fatalf("click live play button failed: %v", err)
	}

	// Capture detailed playback diagnostics if Chrome rejects video/quicktime or fails decoding.
	var playDiag string
	if err := WaitUntil(b.Ctx, 10*time.Second, "live photo companion video ready/playing", func() (bool, error) {
		res, err := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`(() => {
			const v = document.querySelector('dialog.viewer-dialog video.viewer-live-video');
			if (!v) return 'NO_VIDEO';
			const errCode = v.error ? v.error.code + ':' + v.error.message : 'none';
			if (v.error) return 'ERROR:' + errCode;
			const reused = v === window.__preloadedLiveVideo;
			const info = 'reused=' + reused + ',rs=' + v.readyState + ',vw=' + v.videoWidth + ',vh=' + v.videoHeight + ',ct=' + v.currentTime;
			if (reused && v.readyState >= 2 && v.videoWidth > 0 && (v.classList.contains('is-playing') || !v.paused || v.currentTime > 0)) return 'OK:' + info;
			return 'WAITING:' + info + ',paused=' + v.paused + ',src=' + v.src;
		})()`))
		playDiag = res
		return strings.HasPrefix(res, "OK:"), err
	}); err != nil {
		t.Fatalf("live photo video playback failed (%s): %v", playDiag, err)
	}
	t.Logf("Live Photo playback verified: %s", playDiag)

	// Toggle mute button and verify muted state updates.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="取消静音"]`)),
	); err != nil {
		t.Fatalf("toggle unmute failed: %v", err)
	}
	mutedAfter, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`document.querySelector('dialog.viewer-dialog video.viewer-live-video')?.muted ?? true`))
	if err != nil || mutedAfter {
		t.Fatalf("expected live video unmuted after click, muted=%v err=%v", mutedAfter, err)
	}

	// Wait until playback ends (or stops), and confirm the buffered <video> element stays mounted for replay.
	if err := WaitUntil(b.Ctx, 10*time.Second, "live video retains buffered element after playback ends", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			const v = document.querySelector('dialog.viewer-dialog video.viewer-live-video');
			return Boolean(v && v === window.__preloadedLiveVideo && v.paused && !v.classList.contains('is-playing') && v.getAttribute('src'));
		})()`))
	}); err != nil {
		t.Fatalf("expected buffered live video retained after playback ended: %v", err)
	}

	// Close viewer and verify dialog closes and <video> is cleanly released.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="关闭查看器"]`)),
	); err != nil {
		t.Fatalf("close viewer failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 5*time.Second, "viewer closed and live video released", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`!document.querySelector('dialog.viewer-dialog')?.open && document.querySelectorAll('dialog.viewer-dialog video').length === 0`))
	}); err != nil {
		t.Fatalf("expected viewer closed and live video released: %v", err)
	}

	// Trash from Web lightbox, then verify iOS Sync v2 reflects only parent soft-deleted (companion stays active and hidden).
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`.asset-tile[data-asset-id="%s"] .tile-open-btn`, upP.ID))),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="移入回收站"]`)),
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="移入回收站"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#confirm-dialog[open] #confirm-ok-btn`)),
		chromedp.Click(chromedp.CSS(`#confirm-dialog[open] #confirm-ok-btn`)),
	); err != nil {
		t.Fatalf("trash live photo from Web UI failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "live photo removed from Web timeline", func() (bool, error) {
		n, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-photos-root .asset-tile').length`))
		return n == 0, err
	}); err != nil {
		t.Fatalf("expected empty timeline after trashing live photo: %v", err)
	}

	delEvs, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("sync after Web trash: %v", err)
	}
	var trashedIDs []string
	for _, ev := range delEvs {
		if ev.Type == "AssetV2" && ev.Data["deletedAt"] != nil {
			if id, ok := ev.Data["id"].(string); ok {
				trashedIDs = append(trashedIDs, id)
			}
		}
	}
	if len(trashedIDs) != 1 || trashedIDs[0] != upP.ID {
		t.Fatalf("expected iOS Sync after Web trash only parent %s, got %v", upP.ID, trashedIDs)
	}
	var compAfterTrash map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/assets/"+upM.ID, nil, &compAfterTrash); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET companion after Web trash failed: %d %v %s", resp.StatusCode, err, string(raw))
	}
	if compAfterTrash["deletedAt"] != nil || compAfterTrash["visibility"] != "hidden" {
		t.Fatalf("expected companion active and hidden after Web trash, got deletedAt=%v visibility=%v", compAfterTrash["deletedAt"], compAfterTrash["visibility"])
	}
}

func TestWebE2EArchiveAndMetadataEditing(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("archiveweb@example.com", "Archive Web", "Archive123!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "Archive123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	img1 := MakeJPEG(t, 600, 400, color.RGBA{R: 180, G: 90, B: 60, A: 255})
	img2 := MakeJPEG(t, 600, 400, color.RGBA{R: 50, G: 130, B: 200, A: 255})
	s1, s2 := sha1.Sum(img1), sha1.Sum(img2)
	st1, up1, err := ios.UploadAsset("ARC_ONE.jpg", img1, map[string]string{
		"fileCreatedAt":  "2026-12-03T10:00:00Z",
		"fileModifiedAt": "2026-12-03T10:00:00Z",
	}, base64.StdEncoding.EncodeToString(s1[:]))
	if err != nil || st1 != 201 {
		t.Fatalf("upload img1: %d %v", st1, err)
	}
	st2, up2, err := ios.UploadAsset("ARC_TWO.jpg", img2, map[string]string{
		"fileCreatedAt":  "2026-12-04T10:00:00Z",
		"fileModifiedAt": "2026-12-04T10:00:00Z",
	}, base64.StdEncoding.EncodeToString(s2[:]))
	if err != nil || st2 != 201 {
		t.Fatalf("upload img2: %d %v", st2, err)
	}

	initEvs, err := ios.SyncStream(false, []string{"AssetsV2", "AssetExifsV1"})
	if err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(initEvs)); err != nil {
		t.Fatalf("ack initial sync: %v", err)
	}

	b := StartBrowser(t)
	if err := chromedp.Do(b.Ctx,
		chromedp.Navigate(env.BaseURL+"/auth/login"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "Archive123!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	// Both photos appear in /photos initially.
	if err := WaitUntil(b.Ctx, 15*time.Second, "2 tiles visible in /photos", func() (bool, error) {
		n, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-photos-root .asset-tile').length`))
		return n == 2, err
	}); err != nil {
		t.Fatalf("initial timeline tiles: %v", err)
	}

	// Open photo 1 in lightbox and archive it.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-open-btn`, up1.ID))),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="归档"]`)),
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="归档"]`)),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="取消归档"]`)),
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="关闭查看器"]`)),
	); err != nil {
		t.Fatalf("archive in lightbox failed: %v", err)
	}

	// /photos now only contains photo 2.
	if err := WaitUntil(b.Ctx, 10*time.Second, "only photo 2 remains in /photos", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const tiles = document.querySelectorAll('#timeline-photos-root .asset-tile');
			return tiles.length === 1 && tiles[0].dataset.assetId === %q;
		})()`, up2.ID)))
	}); err != nil {
		t.Fatalf("photos view after archive: %v", err)
	}

	// Navigate to /archive via sidebar and verify photo 1 appears.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`a.nav-item[data-nav="/archive"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#timeline-archive-root`)),
	); err != nil {
		t.Fatalf("navigate to /archive: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "photo 1 visible in /archive", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const tiles = document.querySelectorAll('#timeline-archive-root .asset-tile');
			return tiles.length === 1 && tiles[0].dataset.assetId === %q;
		})()`, up1.ID)))
	}); err != nil {
		t.Fatalf("archive view content check: %v", err)
	}

	// Unarchive photo 1 via multi-select bar in /archive.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`#select-mode-btn`)),
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#timeline-archive-root .asset-tile[data-asset-id="%s"] .tile-check-btn`, up1.ID))),
		chromedp.WaitVisible(chromedp.CSS(`#selection-unarchive-btn`)),
		chromedp.Click(chromedp.CSS(`#selection-unarchive-btn`)),
	); err != nil {
		t.Fatalf("unarchive via selection bar failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "archive view empty after unarchive", func() (bool, error) {
		n, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-archive-root .asset-tile').length`))
		return n == 0, err
	}); err != nil {
		t.Fatalf("archive view should be empty after unarchive: %v", err)
	}

	// Return to /photos and confirm both photos are back.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`a.nav-item[data-nav="/photos"]`)),
	); err != nil {
		t.Fatalf("navigate back to /photos: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "2 tiles restored to /photos", func() (bool, error) {
		n, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-photos-root .asset-tile').length`))
		return n == 2, err
	}); err != nil {
		t.Fatalf("photos view after unarchive: %v", err)
	}

	// Open photo 2, edit dateTimeOriginal to 2026-08-15T14:30:00 and description.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-open-btn`, up2.ID))),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog button[aria-label="切换详情面板"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#viewer-edit-datetime`)),
	); err != nil {
		t.Fatalf("open metadata edit drawer: %v", err)
	}
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
		const dt = document.getElementById('viewer-edit-datetime');
		const desc = document.getElementById('viewer-edit-description');
		if (!dt || !desc) return false;
		dt.value = '2026-08-15T14:30:00';
		dt.dispatchEvent(new Event('input', { bubbles: true }));
		desc.value = '夏季海边落日 Sunset';
		desc.dispatchEvent(new Event('input', { bubbles: true }));
		document.getElementById('viewer-edit-save-btn').click();
		return true;
	})()`)); err != nil {
		t.Fatalf("submit metadata edit form: %v", err)
	}

	// Info drawer refreshes immediately with updated year/month and description.
	if err := WaitUntil(b.Ctx, 10*time.Second, "info drawer shows updated date and description", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			const panel = document.getElementById('viewer-info-panel');
			const desc = document.getElementById('viewer-edit-description');
			return Boolean(panel && panel.textContent.includes('2026/08/15') && desc && desc.value === '夏季海边落日 Sunset');
		})()`))
	}); err != nil {
		t.Fatalf("info drawer did not refresh after save: %v", err)
	}

	// Close lightbox and verify photo 2 re-bucketed into 2026-08-01 while photo 1 stays in 2026-12-01.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog button[aria-label="关闭查看器"]`)),
	); err != nil {
		t.Fatalf("close viewer: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "photo 2 re-bucketed to 2026-08", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const aug = document.querySelector('#timeline-photos-root section.month-section[data-bucket="2026-08-01"] .asset-tile[data-asset-id="%s"]');
			const dec = document.querySelector('#timeline-photos-root section.month-section[data-bucket="2026-12-01"] .asset-tile[data-asset-id="%s"]');
			return Boolean(aug && dec);
		})()`, up2.ID, up1.ID)))
	}); err != nil {
		t.Fatalf("expected timeline cross-month re-bucketing: %v", err)
	}

	// Search by description -> matches only photo 2; search by filename -> 0 matches.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`#global-search-filter-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#search-filter-description`)),
		chromedp.SendKeys(chromedp.CSS(`#search-filter-description`), "海边落日"),
		chromedp.Click(chromedp.CSS(`#search-filter-submit-btn`)),
	); err != nil {
		t.Fatalf("search by description failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "description search returns only photo 2", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const tiles = document.querySelectorAll('#search-results-grid .asset-tile');
			return tiles.length === 1 && tiles[0].dataset.assetId === %q;
		})()`, up2.ID)))
	}); err != nil {
		t.Fatalf("description search results mismatch: %v", err)
	}

	// Verify iOS Sync Stream reflects updated dateTimeOriginal and description.
	syncEvs, err := ios.SyncStream(false, []string{"AssetsV2", "AssetExifsV1"})
	if err != nil {
		t.Fatalf("sync after web edits: %v", err)
	}
	var gotAsset2, gotExif2 map[string]any
	for _, ev := range syncEvs {
		if ev.Type == "AssetV2" && ev.Data["id"] == up2.ID {
			gotAsset2 = ev.Data
		}
		if ev.Type == "AssetExifV1" && ev.Data["assetId"] == up2.ID {
			gotExif2 = ev.Data
		}
	}
	if gotAsset2 == nil || !strings.HasPrefix(fmt.Sprint(gotAsset2["localDateTime"]), "2026-08-15T14:30:00") {
		t.Fatalf("expected iOS AssetV2 localDateTime updated to 2026-08-15T14:30:00, got %v", gotAsset2)
	}
	if gotExif2 == nil || gotExif2["description"] != "夏季海边落日 Sunset" {
		t.Fatalf("expected iOS AssetExifV1 description synced, got %v", gotExif2)
	}
}

func TestWebE2EBatchUpload(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("upload@example.com", "Upload User", "UploadPass123!", false)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "UploadPass123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	tmpDir := t.TempDir()
	img1 := MakeEXIFJPEG(t, 480, 360, color.RGBA{R: 50, G: 130, B: 220, A: 255}, "Apple", "iPhone 16 Pro", "2026:12:20 10:00:00")
	img2 := MakeEXIFJPEG(t, 480, 360, color.RGBA{R: 220, G: 120, B: 60, A: 255}, "Sony", "A7C II", "2026:12:20 11:00:00")
	imgHTTP := MakeEXIFJPEG(t, 480, 360, color.RGBA{R: 70, G: 180, B: 110, A: 255}, "Nikon", "Z6 III", "2026:12:20 12:00:00")
	livePhoto := MakeEXIFJPEG(t, 480, 360, color.RGBA{R: 160, G: 90, B: 210, A: 255}, "Apple", "iPhone 16 Pro", "2026:12:20 13:00:00")
	liveMov := MinimalH264MP4(t)

	writeTmp := func(name string, data []byte) string {
		p := filepath.Join(tmpDir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatalf("write temp file %s: %v", name, err)
		}
		return p
	}
	path1 := writeTmp("batch_one.jpg", img1)
	path2 := writeTmp("batch_two.jpg", img2)
	pathHTTP := writeTmp("lan_http.jpg", imgHTTP)
	pathLiveJPG := writeTmp("IMG_LIVE.JPG", livePhoto)
	pathLiveMOV := writeTmp("img_live.mov", liveMov)

	b := StartBrowser(t)

	// 1. Login via Web UI and verify drag overlay is NOT intercepted before login.
	if err := chromedp.Do(b.Ctx,
		chromedp.Navigate(env.BaseURL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
	); err != nil {
		t.Fatalf("navigate to login: %v", err)
	}
	dropShownBeforeLogin, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
		const dt = new DataTransfer();
		dt.items.add(new File(['x'], 'prelogin.jpg', { type: 'image/jpeg' }));
		window.dispatchEvent(new DragEvent('dragenter', { bubbles: true, cancelable: true, dataTransfer: dt }));
		const visible = !document.getElementById('upload-dropzone').hidden;
		window.dispatchEvent(new DragEvent('drop', { bubbles: true, cancelable: true, dataTransfer: dt }));
		return visible;
	})()`))
	if err != nil {
		t.Fatalf("check dropzone before login: %v", err)
	}
	if dropShownBeforeLogin {
		t.Fatalf("expected drag dropzone to stay hidden before login")
	}

	if err := chromedp.Do(b.Ctx,
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "UploadPass123!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
		chromedp.WaitVisible(chromedp.CSS(`#upload-btn`)),
	); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	// 2. Verify exported pure-JS sha1() matches Go crypto/sha1 byte-for-byte across edge lengths and JPEG bytes.
	vectors := []struct {
		name string
		data []byte
	}{
		{"empty", []byte{}},
		{"abc", []byte("abc")},
		{"len55", bytes.Repeat([]byte("a"), 55)},
		{"len56", bytes.Repeat([]byte("b"), 56)},
		{"len64", bytes.Repeat([]byte("c"), 64)},
		{"len128", bytes.Repeat([]byte{0x00, 0x7f, 0x80, 0xff}, 32)},
		{"real_jpeg", img1},
	}
	for _, vec := range vectors {
		sum := sha1.Sum(vec.data)
		want := hex.EncodeToString(sum[:])
		b64 := base64.StdEncoding.EncodeToString(vec.data)
		got, err := chromedp.Run(b.Ctx, chromedp.Evaluate[string](fmt.Sprintf(`(async () => {
			const { sha1 } = await import('/web-assets/upload.js');
			const bin = atob(%q);
			const bytes = new Uint8Array(bin.length);
			for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
			return sha1(bytes);
		})()`, b64), chromedp.EvalAwaitPromise))
		if err != nil {
			t.Fatalf("eval js sha1 for %s: %v", vec.name, err)
		}
		if got != want {
			t.Fatalf("js sha1 mismatch for %s: got %s want %s", vec.name, got, want)
		}
	}

	// 3. Install lightweight network spy to verify bulk-upload-check and POST /api/assets counts.
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
		window.__ljUploadSpy = { checkCalls: 0, checkRejects: 0, postCalls: 0 };
		const origFetch = window.fetch.bind(window);
		window.fetch = async (input, init) => {
			const url = typeof input === 'string' ? input : input?.url || '';
			const res = await origFetch(input, init);
			if (url.includes('/api/assets/bulk-upload-check')) {
				window.__ljUploadSpy.checkCalls++;
				try {
					const clone = res.clone();
					const body = await clone.json();
					if (Array.isArray(body?.results)) {
						window.__ljUploadSpy.checkRejects += body.results.filter(r => r.action === 'reject').length;
					}
				} catch {}
			}
			return res;
		};
		const origOpen = XMLHttpRequest.prototype.open;
		XMLHttpRequest.prototype.open = function(method, url, ...rest) {
			if (String(method).toUpperCase() === 'POST' && String(url).includes('/api/assets')) {
				window.__ljUploadSpy.postCalls++;
			}
			return origOpen.call(this, method, url, ...rest);
		};
		return true;
	})()`)); err != nil {
		t.Fatalf("install upload spy: %v", err)
	}

	// 4. Batch upload 2 ordinary photos via #upload-file-input.
	if err := chromedp.Do(b.Ctx,
		chromedp.SetUploadFiles(chromedp.CSS(`#upload-file-input`), []string{path1, path2}),
	); err != nil {
		t.Fatalf("set upload files for batch 1: %v", err)
	}
	if err := WaitUntil(b.Ctx, 15*time.Second, "2 uploaded tiles visible in timeline", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			const rows = document.querySelectorAll('#upload-panel .upload-item[data-status="success"]').length;
			const tiles = document.querySelectorAll('#timeline-photos-root .asset-tile').length;
			return rows === 2 && tiles === 2;
		})()`))
	}); err != nil {
		t.Fatalf("batch upload 1 did not complete: %v", err)
	}

	// 5. Re-upload the same 2 files -> precheck rejects both as duplicate with ZERO new POST /api/assets.
	postsBeforeDup, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](`window.__ljUploadSpy.postCalls`))
	if err != nil {
		t.Fatalf("read postCalls: %v", err)
	}
	if err := chromedp.Do(b.Ctx,
		chromedp.SetUploadFiles(chromedp.CSS(`#upload-file-input`), []string{path1, path2}),
	); err != nil {
		t.Fatalf("set duplicate upload files: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "duplicate uploads skipped by precheck", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			return document.querySelectorAll('#upload-panel .upload-item[data-status="duplicate"]').length === 2;
		})()`))
	}); err != nil {
		t.Fatalf("duplicate precheck failed: %v", err)
	}
	postsAfterDup, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](`window.__ljUploadSpy.postCalls`))
	if err != nil {
		t.Fatalf("read postCalls after dup: %v", err)
	}
	if postsAfterDup != postsBeforeDup {
		t.Fatalf("expected 0 POST /api/assets for duplicates, got %d new posts", postsAfterDup-postsBeforeDup)
	}

	// 6. Disable crypto.subtle (simulate LAN HTTP non-secure context) -> verify pure-JS SHA-1 upload & dedup.
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
		Object.defineProperty(globalThis.crypto, 'subtle', { value: undefined, configurable: true });
		return globalThis.crypto.subtle === undefined;
	})()`)); err != nil {
		t.Fatalf("disable crypto.subtle: %v", err)
	}
	if err := chromedp.Do(b.Ctx,
		chromedp.SetUploadFiles(chromedp.CSS(`#upload-file-input`), []string{pathHTTP}),
	); err != nil {
		t.Fatalf("upload with subtle disabled: %v", err)
	}
	if err := WaitUntil(b.Ctx, 15*time.Second, "LAN HTTP fallback upload succeeded", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			const tiles = document.querySelectorAll('#timeline-photos-root .asset-tile').length;
			const ok = document.querySelectorAll('#upload-panel .upload-item[data-status="success"]').length;
			return tiles === 3 && ok === 3;
		})()`))
	}); err != nil {
		t.Fatalf("LAN HTTP fallback upload failed: %v", err)
	}
	postsBeforeHTTPDup, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](`window.__ljUploadSpy.postCalls`))
	if err != nil {
		t.Fatalf("read postCalls before HTTP dup: %v", err)
	}
	if err := chromedp.Do(b.Ctx,
		chromedp.SetUploadFiles(chromedp.CSS(`#upload-file-input`), []string{pathHTTP}),
	); err != nil {
		t.Fatalf("re-upload with subtle disabled: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "LAN HTTP fallback duplicate skipped", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			return document.querySelectorAll('#upload-panel .upload-item[data-status="duplicate"]').length === 3;
		})()`))
	}); err != nil {
		t.Fatalf("LAN HTTP fallback duplicate skip failed: %v", err)
	}
	postsAfterHTTPDup, err := chromedp.Run(b.Ctx, chromedp.Evaluate[int](`window.__ljUploadSpy.postCalls`))
	if err != nil {
		t.Fatalf("read postCalls after HTTP dup: %v", err)
	}
	if postsAfterHTTPDup != postsBeforeHTTPDup {
		t.Fatalf("expected 0 POST /api/assets for LAN HTTP duplicate, got %d new posts", postsAfterHTTPDup-postsBeforeHTTPDup)
	}

	// 7. Clear completed items, then upload same-batch Live Photo pair (IMG_LIVE.JPG + img_live.mov).
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`#upload-panel .upload-panel-toolbar button:last-child`)),
		chromedp.SetUploadFiles(chromedp.CSS(`#upload-file-input`), []string{pathLiveJPG, pathLiveMOV}),
	); err != nil {
		t.Fatalf("upload live photo pair: %v", err)
	}
	if err := WaitUntil(b.Ctx, 15*time.Second, "Live Photo pair uploaded and rendered with LIVE badge", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			const ok = document.querySelectorAll('#upload-panel .upload-item[data-status="success"]').length;
			const tiles = document.querySelectorAll('#timeline-photos-root .asset-tile');
			const liveBadges = document.querySelectorAll('#timeline-photos-root .asset-tile .tile-live-badge');
			return ok === 2 && tiles.length === 4 && liveBadges.length === 1;
		})()`))
	}); err != nil {
		t.Fatalf("Live Photo pair upload check failed: %v", err)
	}

	// Verify via iOS Sync Stream that the paired .mov is hidden and the photo links to it.
	syncEvs, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("sync stream after batch upload: %v", err)
	}
	var movAsset, imgAsset map[string]any
	for _, ev := range syncEvs {
		if ev.Type != "AssetV2" {
			continue
		}
		fn := fmt.Sprint(ev.Data["originalFileName"])
		if strings.EqualFold(fn, "img_live.mov") {
			movAsset = ev.Data
		}
		if strings.EqualFold(fn, "IMG_LIVE.JPG") {
			imgAsset = ev.Data
		}
	}
	if movAsset == nil || movAsset["visibility"] != "hidden" {
		t.Fatalf("expected img_live.mov synced with visibility=hidden, got %v", movAsset)
	}
	if imgAsset == nil || imgAsset["livePhotoVideoId"] != movAsset["id"] {
		t.Fatalf("expected IMG_LIVE.JPG livePhotoVideoId=%v, got %v", movAsset["id"], imgAsset)
	}
}

func TestWebE2EAdminAccountSecurity(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("secweb@example.com", "Sec Admin", "OldWebPass1!", true)

	// Seed a second session simulating an iOS device.
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "OldWebPass1!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	b := StartBrowser(t)
	if err := chromedp.Do(b.Ctx,
		chromedp.Navigate(env.BaseURL+"/auth/login"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "OldWebPass1!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
		chromedp.Click(chromedp.CSS(`#nav-admin`)),
		chromedp.WaitVisible(chromedp.CSS(`#admin-sessions-heading`)),
	); err != nil {
		t.Fatalf("login & open /admin: %v", err)
	}

	// 1. Verify both sessions appear and revoke the other (iOS) session.
	if err := WaitUntil(b.Ctx, 10*time.Second, "2 sessions listed", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			const rows = document.querySelectorAll('[data-session-id]');
			return rows.length === 2 && document.querySelectorAll('.admin-current-badge').length === 1;
		})()`))
	}); err != nil {
		t.Fatalf("sessions list failed: %v", err)
	}
	if ok, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
		const rows = Array.from(document.querySelectorAll('.admin-sessions-table tbody tr'));
		return rows.length === 2 && rows.every((tr) => {
			const th = tr.querySelector('th');
			const tds = Array.from(tr.querySelectorAll('td'));
			if (!th || tds.length === 0) return false;
			if (getComputedStyle(th).display !== 'table-cell') return false;
			const thBottom = th.getBoundingClientRect().bottom;
			return tds.every((td) => Math.abs(thBottom - td.getBoundingClientRect().bottom) < 0.5);
		});
	})()`)); err != nil || !ok {
		t.Fatalf("sessions table first column alignment check failed: ok=%v err=%v", ok, err)
	}

	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`[data-session-id] button.btn-danger`)),
		chromedp.WaitVisible(chromedp.CSS(`#confirm-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`#confirm-ok-btn`)),
	); err != nil {
		t.Fatalf("revoke other session via UI: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "only current session remains", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`document.querySelectorAll('[data-session-id]').length === 1`))
	}); err != nil {
		t.Fatalf("session revoke UI update failed: %v", err)
	}
	if resp, _, err := ios.DoJSON(http.MethodGet, "/api/users/me", nil, nil); err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected revoked iOS session to return 401, got %d %v", resp.StatusCode, err)
	}

	// 2. Create a read-only API Key, copy from one-time modal, test real API calls, then close & verify secret cleared.
	if err := chromedp.Do(b.Ctx,
		chromedp.SendKeys(chromedp.CSS(`#admin-api-key-name`), "BackupReader"),
		chromedp.Click(chromedp.CSS(`input[name="api-key-preset"][value="readonly"]`)),
		chromedp.Click(chromedp.CSS(`#admin-api-keys-heading`)),
	); err != nil {
		t.Fatalf("fill api key form: %v", err)
	}
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
		const btn = document.querySelector('#admin-api-key-name').closest('form').querySelector('button[type="submit"]');
		btn.click();
		return true;
	})()`)); err != nil {
		t.Fatalf("submit api key form: %v", err)
	}
	if err := chromedp.Do(b.Ctx, chromedp.WaitVisible(chromedp.CSS(`#api-key-secret-dialog[open]`))); err != nil {
		t.Fatalf("secret dialog did not open: %v", err)
	}
	secret, err := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.getElementById('api-key-secret-value').value`))
	if err != nil || len(secret) < 20 {
		t.Fatalf("expected non-empty secret in dialog, got %q err=%v", secret, err)
	}

	// Click copy button and verify feedback appears.
	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#api-key-secret-copy-btn`))); err != nil {
		t.Fatalf("click copy button: %v", err)
	}
	// Close dialog and verify input value is cleared once the async close event fires.
	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#api-key-secret-dialog form button[type="submit"]`))); err != nil {
		t.Fatalf("close secret dialog: %v", err)
	}
	if err := WaitUntil(b.Ctx, 5*time.Second, "secret dialog closed and input cleared", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`!document.getElementById('api-key-secret-dialog').open && document.getElementById('api-key-secret-value').value === ''`))
	}); err != nil {
		t.Fatalf("expected secret input cleared after dialog close: %v", err)
	}

	// Test the newly created key against real HTTP endpoints using a cookieless client.
	apiClient := &http.Client{Timeout: 10 * time.Second}
	callWithKey := func(key, method, path, body string) int {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, env.BaseURL+path, rd)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("x-api-key", key)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := apiClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := callWithKey(secret, http.MethodGet, "/api/api-keys/me", ""); code != http.StatusOK {
		t.Fatalf("GET /api/api-keys/me with created key: expected 200, got %d", code)
	}
	if code := callWithKey(secret, http.MethodGet, "/api/albums", ""); code != http.StatusOK {
		t.Fatalf("GET /api/albums with readonly key: expected 200, got %d", code)
	}
	if code := callWithKey(secret, http.MethodPost, "/api/albums", `{"albumName":"Forbidden"}`); code != http.StatusForbidden {
		t.Fatalf("POST /api/albums with readonly key: expected 403, got %d", code)
	}

	// 2b. Rotate API key from /admin: old key immediately returns 401, new key keeps readonly permissions.
	if err := WaitUntil(b.Ctx, 10*time.Second, "api key row visible", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`document.querySelectorAll('[data-api-key-id]').length === 1`))
	}); err != nil {
		t.Fatalf("api key list did not render: %v", err)
	}
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`[data-api-key-id] button[data-action="rotate"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#confirm-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`#confirm-ok-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#api-key-secret-dialog[open]`)),
	); err != nil {
		t.Fatalf("rotate api key via UI: %v", err)
	}
	rotTitle, _ := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.getElementById('api-key-secret-title').textContent`))
	rotDesc, _ := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.getElementById('api-key-secret-desc').textContent`))
	if !strings.Contains(rotTitle, "轮换") || !strings.Contains(rotDesc, "失效") {
		t.Fatalf("unexpected rotate dialog copy: title=%q desc=%q", rotTitle, rotDesc)
	}
	rotatedSecret, err := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.getElementById('api-key-secret-value').value`))
	if err != nil || len(rotatedSecret) < 20 || rotatedSecret == secret {
		t.Fatalf("expected distinct rotated secret, got %q (old=%q) err=%v", rotatedSecret, secret, err)
	}
	if err := chromedp.Do(b.Ctx, chromedp.Click(chromedp.CSS(`#api-key-secret-dialog form button[type="submit"]`))); err != nil {
		t.Fatalf("close rotated secret dialog: %v", err)
	}
	if err := WaitUntil(b.Ctx, 5*time.Second, "rotated secret dialog closed and input cleared", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`!document.getElementById('api-key-secret-dialog').open && document.getElementById('api-key-secret-value').value === ''`))
	}); err != nil {
		t.Fatalf("expected rotated secret input cleared after close: %v", err)
	}
	if code := callWithKey(secret, http.MethodGet, "/api/albums", ""); code != http.StatusUnauthorized {
		t.Fatalf("old rotated api key expected 401, got %d", code)
	}
	if code := callWithKey(rotatedSecret, http.MethodGet, "/api/albums", ""); code != http.StatusOK {
		t.Fatalf("new rotated api key GET /api/albums expected 200, got %d", code)
	}
	if code := callWithKey(rotatedSecret, http.MethodPost, "/api/albums", `{"albumName":"Forbidden"}`); code != http.StatusForbidden {
		t.Fatalf("new rotated api key POST /api/albums expected 403, got %d", code)
	}

	// 3. Revoke API key from /admin and verify it returns 401.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`[data-api-key-id] button.btn-danger`)),
		chromedp.WaitVisible(chromedp.CSS(`#confirm-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`#confirm-ok-btn`)),
	); err != nil {
		t.Fatalf("revoke api key via UI: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "api key row removed", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`document.querySelectorAll('[data-api-key-id]').length === 0`))
	}); err != nil {
		t.Fatalf("api key revoke UI update failed: %v", err)
	}
	if code := callWithKey(rotatedSecret, http.MethodGet, "/api/albums", ""); code != http.StatusUnauthorized {
		t.Fatalf("revoked api key expected 401, got %d", code)
	}

	// 4. Change password via /admin, logout, and re-login with the new password.
	if err := chromedp.Do(b.Ctx,
		chromedp.SendKeys(chromedp.CSS(`#admin-pw-current`), "OldWebPass1!"),
		chromedp.SendKeys(chromedp.CSS(`#admin-pw-new`), "NewWebPass2!"),
		chromedp.SendKeys(chromedp.CSS(`#admin-pw-confirm`), "NewWebPass2!"),
		chromedp.Click(chromedp.CSS(`#admin-pw-invalidate`)),
	); err != nil {
		t.Fatalf("fill password form: %v", err)
	}
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
		document.querySelector('.admin-password-form button[type="submit"]').click();
		return true;
	})()`)); err != nil {
		t.Fatalf("submit password form: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "password change success message visible", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			const el = document.querySelector('.admin-form-success');
			return Boolean(el && !el.hidden && el.textContent.includes('密码已更新'));
		})()`))
	}); err != nil {
		t.Fatalf("password change did not succeed in UI: %v", err)
	}

	// Logout and log back in using the new password (clearing email input first).
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`#logout-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SetValue(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SetValue(chromedp.CSS(`#login-password`), "NewWebPass2!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("re-login with new password failed: %v", err)
	}
}

func TestWebE2EExternalLibraryAndFolders(t *testing.T) {
	extDir := filepath.Join(t.TempDir(), "old-photos")
	if err := os.MkdirAll(filepath.Join(extDir, "2023", "travel"), 0o755); err != nil {
		t.Fatal(err)
	}

	env := NewTestEnv(t, TestEnvOptions{
		FFmpegPath: FindFFmpeg(),
		ModifyConfig: func(c *config.Config) {
			c.ExternalLibraries = []config.ExternalLibrary{{Name: "old-photos", Path: extDir}}
		},
	})
	user := env.SeedUser("extweb@example.com", "Ext Admin", "ExtPass123!", true)

	// Place one photo in managed root and one in external subdir.
	if err := os.WriteFile(filepath.Join(env.Config.StorageDir, "managed_root.jpg"), MakeEXIFJPEG(t, 640, 480, color.RGBA{R: 20, G: 120, B: 80, A: 255}, "Apple", "iPhone 15", "2026:12:01 10:00:00"), 0o644); err != nil {
		t.Fatal(err)
	}
	extFile := filepath.Join(extDir, "2023", "travel", "mount.jpg")
	if err := os.WriteFile(extFile, MakeEXIFJPEG(t, 640, 480, color.RGBA{R: 180, G: 90, B: 40, A: 255}, "Sony", "A7M4", "2023:05:20 15:30:00"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Scan via API so assets and external library counts are ready before opening Chrome.
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "ExtPass123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}
	if resp, _, err := ios.DoJSON(http.MethodPost, "/api/admin/scan", nil, nil); err != nil || resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start scan failed: resp=%v err=%v", resp, err)
	}
	done := false
	for i := 0; i < 200; i++ {
		var s struct {
			Scan struct {
				Running bool `json:"running"`
			} `json:"scan"`
		}
		if _, _, err := ios.DoJSON(http.MethodGet, "/api/admin/status", nil, &s); err == nil && !s.Scan.Running {
			done = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !done {
		t.Fatal("scan did not finish in time")
	}

	b := StartBrowser(t)

	// Login via UI.
	if err := chromedp.Do(b.Ctx,
		chromedp.Navigate(env.BaseURL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "ExtPass123!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	// 1. Check /admin external read-only libraries table.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/admin"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#admin-external-heading`)),
	); err != nil {
		t.Fatalf("navigate to /admin failed: %v", err)
	}
	var adminRowText string
	if err := WaitUntil(b.Ctx, 10*time.Second, "external library status rendered in /admin", func() (bool, error) {
		var evalErr error
		adminRowText, evalErr = chromedp.Run(b.Ctx, chromedp.Evaluate[string](`(() => {
			const row = document.querySelector('tr[data-external-library="old-photos"]');
			return row ? row.textContent : '';
		})()`))
		return strings.Contains(adminRowText, "old-photos") && strings.Contains(adminRowText, "在线") && strings.Contains(adminRowText, "1"), evalErr
	}); err != nil {
		t.Fatalf("/admin external library row missing (got %q): %v", adminRowText, err)
	}
	if ok, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
		const row = document.querySelector('tr[data-external-library="old-photos"]');
		if (!row) return false;
		const th = row.querySelector('th');
		const tds = Array.from(row.querySelectorAll('td'));
		if (!th || tds.length === 0) return false;
		if (getComputedStyle(th).display !== 'table-cell') return false;
		const thBottom = th.getBoundingClientRect().bottom;
		return tds.every((td) => Math.abs(thBottom - td.getBoundingClientRect().bottom) < 0.5);
	})()`)); err != nil || !ok {
		t.Fatalf("external library table first column alignment check failed: ok=%v err=%v", ok, err)
	}

	// 2. Navigate to /folders and switch between managed root and external subdir.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`a[data-nav="/folders"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#folders-root`)),
	); err != nil {
		t.Fatalf("navigate to /folders failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "folder tree rendered", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`Boolean(document.querySelector('button[data-folder-path="external/old-photos/2023/travel"]'))`))
	}); err != nil {
		t.Fatalf("external folder missing in /folders sidebar: %v", err)
	}

	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`button[data-folder-path="external/old-photos/2023/travel"]`)),
	); err != nil {
		t.Fatalf("click external folder failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "external folder readonly badge and tile loaded", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			const badge = document.querySelector('#folders-root .folder-readonly-badge');
			const img = document.querySelector('#folders-root .asset-tile img.tile-img');
			const crumb = document.querySelector('#folders-root .breadcrumb a[aria-current="page"]');
			return Boolean(badge && !badge.hidden && crumb && crumb.textContent === 'travel' && img && img.complete && img.naturalWidth > 0);
		})()`))
	}); err != nil {
		t.Fatalf("external folder view did not render expected readonly badge/breadcrumb/image: %v", err)
	}

	// 3. Open external photo in lightbox and verify delete button is disabled with readonly marker.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`#folders-root .asset-tile .tile-open-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open]`)),
	); err != nil {
		t.Fatalf("open external photo lightbox failed: %v", err)
	}
	readonlyDisabled, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
		const btn = document.querySelector('dialog.viewer-dialog button[data-readonly="true"]');
		return Boolean(btn && btn.disabled && btn.title.includes('归档'));
	})()`))
	if err != nil || !readonlyDisabled {
		t.Fatalf("expected disabled readonly delete button in lightbox: disabled=%v err=%v", readonlyDisabled, err)
	}

	// Open EXIF info drawer and verify external library source appears.
	if err := chromedp.Do(b.Ctx,
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog button[aria-label="切换详情面板"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#viewer-info-panel`)),
	); err != nil {
		t.Fatalf("open lightbox info panel failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "external source visible in info drawer", func() (bool, error) {
		txt, e := chromedp.Run(b.Ctx, chromedp.Evaluate[string](`document.getElementById('viewer-info-panel')?.textContent || ''`))
		return strings.Contains(txt, "外部只读图库（old-photos）") && strings.Contains(txt, "mount.jpg"), e
	}); err != nil {
		t.Fatalf("info drawer missing external source: %v", err)
	}

	// Original external file must remain intact on disk.
	if _, err := os.Stat(extFile); err != nil {
		t.Fatalf("external file missing on disk: %v", err)
	}
}

func TestWebE2ESharedLinks(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("sharee2e@example.com", "Share E2E", "ShareE2E123!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "ShareE2E123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	// Upload a Live Photo pair so we verify Live Photo playback on the public share page.
	movBytes := MinimalH264MP4(t)
	movSum := sha1.Sum(movBytes)
	stM, upM, err := ios.UploadAsset("IMG_SL.MOV", movBytes, map[string]string{
		"fileCreatedAt":  "2026-12-05T10:00:00Z",
		"fileModifiedAt": "2026-12-05T10:00:00Z",
		"visibility":     "hidden",
	}, base64.StdEncoding.EncodeToString(movSum[:]))
	if err != nil || stM != 201 {
		t.Fatalf("upload live mov failed: %d %v", stM, err)
	}

	stillBytes := MakeEXIFJPEG(t, 480, 360, color.RGBA{R: 50, G: 140, B: 200, A: 255}, "Apple", "iPhone 15", "2026:12:05 10:00:00")
	stillSum := sha1.Sum(stillBytes)
	stP, upP, err := ios.UploadAsset("IMG_SL.JPG", stillBytes, map[string]string{
		"fileCreatedAt":    "2026-12-05T10:00:00Z",
		"fileModifiedAt":   "2026-12-05T10:00:00Z",
		"livePhotoVideoId": upM.ID,
	}, base64.StdEncoding.EncodeToString(stillSum[:]))
	if err != nil || stP != 201 {
		t.Fatalf("upload live jpg failed: %d %v", stP, err)
	}

	var album struct {
		ID string `json:"id"`
	}
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/albums", map[string]any{
		"albumName": "ShareTrip",
		"assetIds":  []string{upP.ID},
	}, &album); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create album failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 1. Owner browser creates a password-protected album shared link via the share dialog.
	ownerBrowser := StartBrowser(t)
	if err := chromedp.Do(ownerBrowser.Ctx,
		chromedp.Navigate(env.BaseURL+"/auth/login"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "ShareE2E123!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("owner login failed: %v", err)
	}

	// Clicking "取消" on the create share dialog must close it without creating any shared link.
	if err := chromedp.Do(ownerBrowser.Ctx,
		chromedp.Navigate(env.BaseURL+"/albums/"+album.ID),
		chromedp.WaitVisible(chromedp.CSS(`#album-share-btn`)),
		chromedp.Click(chromedp.CSS(`#album-share-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#share-dialog[open] #share-dialog-form`)),
		chromedp.SendKeys(chromedp.CSS(`#share-desc-input`), "不应被创建"),
		chromedp.SendKeys(chromedp.CSS(`#share-slug-input`), "should-not-exist"),
		chromedp.Click(chromedp.CSS(`#share-dialog-cancel`)),
	); err != nil {
		t.Fatalf("cancel create shared link dialog failed: %v", err)
	}
	if err := WaitUntil(ownerBrowser.Ctx, 5*time.Second, "share dialog closed on cancel", func() (bool, error) {
		return chromedp.Run(ownerBrowser.Ctx, chromedp.Evaluate[bool](`!document.getElementById('share-dialog')?.open`))
	}); err != nil {
		t.Fatalf("share dialog did not close on cancel: %v", err)
	}
	var linksAfterCancel []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/shared-links", nil, &linksAfterCancel); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/shared-links after cancel failed: %v %s", err, string(raw))
	}
	if len(linksAfterCancel) != 0 {
		t.Fatalf("expected 0 shared links after clicking cancel, got %d: %+v", len(linksAfterCancel), linksAfterCancel)
	}

	if err := chromedp.Do(ownerBrowser.Ctx,
		chromedp.Click(chromedp.CSS(`#album-share-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#share-dialog[open] #share-dialog-form`)),
		chromedp.SendKeys(chromedp.CSS(`#share-desc-input`), "家庭精选"),
		chromedp.SendKeys(chromedp.CSS(`#share-slug-input`), "family-e2e"),
		chromedp.SendKeys(chromedp.CSS(`#share-password-input`), "Unlock123!"),
		chromedp.Click(chromedp.CSS(`#share-allow-download-check`)),
		chromedp.Click(chromedp.CSS(`#share-show-metadata-check`)),
		chromedp.Click(chromedp.CSS(`#share-dialog-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#share-dialog-result:not([hidden]) #share-qr-box svg.qr-svg`)),
	); err != nil {
		t.Fatalf("create shared link via dialog failed: %v", err)
	}

	// Verify generated URL, LAN hint (external_domain is empty on 127.0.0.1), and local SVG QR code.
	shareURL, err := chromedp.Run(ownerBrowser.Ctx, chromedp.Evaluate[string](`document.getElementById('share-result-url')?.value || ''`))
	if err != nil || !strings.HasSuffix(shareURL, "/s/family-e2e") {
		t.Fatalf("unexpected share URL %q: %v", shareURL, err)
	}
	hasHintAndQR, err := chromedp.Run(ownerBrowser.Ctx, chromedp.Evaluate[bool](`(() => {
		const hint = document.getElementById('share-lan-hint');
		const qr = document.querySelector('#share-qr-box svg.qr-svg');
		const pathD = qr?.querySelector('path')?.getAttribute('d') || '';
		return Boolean(hint && hint.textContent.includes('external_domain') && qr && pathD.length > 50);
	})()`))
	if err != nil || !hasHintAndQR {
		t.Fatalf("expected LAN hint and rendered local QR SVG: ok=%v err=%v", hasHintAndQR, err)
	}

	// Navigate to /shared-links and verify card appears.
	if err := chromedp.Do(ownerBrowser.Ctx,
		chromedp.Click(chromedp.CSS(`#share-dialog .share-dialog-close-row button`)),
		chromedp.Click(chromedp.CSS(`a[data-nav="/shared-links"]`)),
		chromedp.WaitVisible(chromedp.CSS(`.shared-link-card`)),
	); err != nil {
		t.Fatalf("navigate to /shared-links failed: %v", err)
	}
	cardText, err := chromedp.Run(ownerBrowser.Ctx, chromedp.Evaluate[string](`document.querySelector('.shared-link-card')?.textContent || ''`))
	if err != nil || !strings.Contains(cardText, "家庭精选") || !strings.Contains(cardText, "已设密码") {
		t.Fatalf("unexpected shared link card text: %q (%v)", cardText, err)
	}

	// Clicking "取消" in edit mode must close the dialog without sending PATCH.
	clickedEdit, err := chromedp.Run(ownerBrowser.Ctx, chromedp.Evaluate[bool](`(() => {
		const btn = Array.from(document.querySelectorAll('.shared-link-card button')).find(b => b.textContent.includes('编辑'));
		if (!btn) return false;
		btn.click();
		return true;
	})()`))
	if err != nil || !clickedEdit {
		t.Fatalf("open edit shared link dialog failed: ok=%v err=%v", clickedEdit, err)
	}
	if err := chromedp.Do(ownerBrowser.Ctx,
		chromedp.WaitVisible(chromedp.CSS(`#share-dialog[open] #share-dialog-form`)),
	); err != nil {
		t.Fatalf("wait edit share dialog visible failed: %v", err)
	}
	if _, err := chromedp.Run(ownerBrowser.Ctx, chromedp.Evaluate[bool](`(() => { document.getElementById('share-desc-input').value = '不应保存'; return true; })()`)); err != nil {
		t.Fatalf("modify edit share description failed: %v", err)
	}
	if err := chromedp.Do(ownerBrowser.Ctx,
		chromedp.Click(chromedp.CSS(`#share-dialog-cancel`)),
	); err != nil {
		t.Fatalf("cancel edit shared link dialog failed: %v", err)
	}
	if err := WaitUntil(ownerBrowser.Ctx, 5*time.Second, "edit share dialog closed on cancel", func() (bool, error) {
		return chromedp.Run(ownerBrowser.Ctx, chromedp.Evaluate[bool](`!document.getElementById('share-dialog')?.open`))
	}); err != nil {
		t.Fatalf("edit share dialog did not close on cancel: %v", err)
	}
	var linksAfterEditCancel []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/shared-links", nil, &linksAfterEditCancel); err != nil || resp.StatusCode != http.StatusOK || len(linksAfterEditCancel) != 1 {
		t.Fatalf("GET /api/shared-links after edit cancel failed: %v %s len=%d", err, string(raw), len(linksAfterEditCancel))
	}
	if linksAfterEditCancel[0]["description"] != "家庭精选" {
		t.Fatalf("expected description unchanged after edit cancel, got %v", linksAfterEditCancel[0]["description"])
	}

	// 2. Separate cookie-less browser opens /s/family-e2e, unlocks, browses, plays Live Photo.
	anonBrowser := StartBrowser(t)
	if err := chromedp.Do(anonBrowser.Ctx,
		chromedp.Navigate(shareURL),
		chromedp.WaitVisible(chromedp.CSS(`#share-password-view #share-password-form`)),
	); err != nil {
		t.Fatalf("anon open password prompt failed: %v", err)
	}
	// Ensure zero private sidebar nav exists on public share page.
	hasSidebar, err := chromedp.Run(anonBrowser.Ctx, chromedp.Evaluate[bool](`Boolean(document.getElementById('nav-drawer') || document.getElementById('app-shell'))`))
	if err != nil || hasSidebar {
		t.Fatalf("public share page must not render private sidebar/app-shell")
	}

	if err := chromedp.Do(anonBrowser.Ctx,
		chromedp.SendKeys(chromedp.CSS(`#share-unlock-input`), "Unlock123!"),
		chromedp.Click(chromedp.CSS(`#share-unlock-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#share-content-view .asset-tile`)),
	); err != nil {
		t.Fatalf("anon unlock failed: %v", err)
	}

	// Download button hidden because allowDownload was unchecked.
	dlHidden, err := chromedp.Run(anonBrowser.Ctx, chromedp.Evaluate[bool](`document.getElementById('share-download-all-btn')?.hidden === true`))
	if err != nil || !dlHidden {
		t.Fatalf("expected download button hidden when allowDownload=false")
	}

	// Open lightbox: edit/delete/download/info buttons all hidden; Live Photo button visible & plays.
	if err := chromedp.Do(anonBrowser.Ctx,
		chromedp.Click(chromedp.CSS(`#share-content-view .asset-tile .tile-open-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open] .viewer-live-btn`)),
	); err != nil {
		t.Fatalf("anon open lightbox failed: %v", err)
	}
	gatesOK, err := chromedp.Run(anonBrowser.Ctx, chromedp.Evaluate[bool](`(() => {
		const dlg = document.querySelector('dialog.viewer-dialog[open]');
		const del = dlg.querySelector('button[aria-label="移入回收站"]');
		const dl = dlg.querySelector('a[aria-label="下载原图"]');
		const info = dlg.querySelector('button[aria-label="切换详情面板"]');
		return Boolean(del?.hidden && dl?.hidden && info?.hidden);
	})()`))
	if err != nil || !gatesOK {
		t.Fatalf("expected edit/download/info hidden in viewer when disabled: ok=%v err=%v", gatesOK, err)
	}

	// Trigger Live Photo playback on the public share page.
	if err := chromedp.Do(anonBrowser.Ctx,
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog[open] .viewer-live-btn`)),
	); err != nil {
		t.Fatalf("click live play on share page failed: %v", err)
	}
	if err := WaitUntil(anonBrowser.Ctx, 10*time.Second, "live photo plays on public share page", func() (bool, error) {
		return chromedp.Run(anonBrowser.Ctx, chromedp.Evaluate[bool](`(() => {
			const v = document.querySelector('dialog.viewer-dialog video.viewer-live-video');
			return Boolean(v && !v.error && v.readyState >= 2 && v.videoWidth > 0);
		})()`))
	}); err != nil {
		t.Fatalf("live photo playback on public share page failed: %v", err)
	}

	// 3. Owner revokes shared link; anon revisit returns 404.
	if err := chromedp.Do(ownerBrowser.Ctx,
		chromedp.Click(chromedp.CSS(`.shared-link-card button.btn-danger`)),
		chromedp.WaitVisible(chromedp.CSS(`#confirm-dialog[open] #confirm-ok-btn`)),
		chromedp.Click(chromedp.CSS(`#confirm-dialog[open] #confirm-ok-btn`)),
	); err != nil {
		t.Fatalf("owner revoke shared link failed: %v", err)
	}
	if err := WaitUntil(ownerBrowser.Ctx, 10*time.Second, "shared link removed from management page", func() (bool, error) {
		n, e := chromedp.Run(ownerBrowser.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('.shared-link-card').length`))
		return n == 0, e
	}); err != nil {
		t.Fatalf("shared link card still visible after revoke: %v", err)
	}

	resp, err := http.Get(shareURL)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 after revoking shared link, got %d", resp.StatusCode)
	}
}

func TestWebE2EMemories(t *testing.T) {
	now := time.Now()
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	env.SetNow(now)
	user := env.SeedUser("mem-web@example.com", "Memory Web", "MemWebPass123!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "MemWebPass123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	browser := StartBrowser(t)

	// 1. No prior-year photos -> login to /photos -> memories strip must stay completely hidden (zero placeholder).
	if err := chromedp.Do(browser.Ctx,
		chromedp.Navigate(env.BaseURL+"/auth/login"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "MemWebPass123!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("login failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 8*time.Second, "empty state hidden memories strip", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const strip = document.getElementById('memories-strip-root');
			return Boolean(strip && strip.hidden && strip.getBoundingClientRect().height === 0 && strip.children.length === 0);
		})()`))
	}); err != nil {
		t.Fatalf("expected memories strip hidden with zero placeholder when empty: %v", err)
	}

	// 2. Upload a prior-year photo matching today's local month/day and materialize on_this_day memory.
	priorYear := now.Year() - 2
	priorDate := time.Date(priorYear, now.Month(), now.Day(), 11, 15, 0, 0, time.Local)
	jpeg := MakeEXIFJPEG(t, 640, 480, color.RGBA{R: 70, G: 130, B: 200, A: 255}, "Sony", "A7IV", priorDate.Format("2006:01:02 15:04:05"))
	sum := sha1.Sum(jpeg)
	st, _, err := ios.UploadAsset("ON_THIS_DAY.jpg", jpeg, map[string]string{
		"fileCreatedAt":  priorDate.UTC().Format(time.RFC3339),
		"fileModifiedAt": priorDate.UTC().Format(time.RFC3339),
	}, base64.StdEncoding.EncodeToString(sum[:]))
	if err != nil || st != http.StatusCreated {
		t.Fatalf("upload prior-year photo failed: status=%d err=%v", st, err)
	}
	if err := env.Server.RefreshMemories(t.Context()); err != nil {
		t.Fatalf("RefreshMemories: %v", err)
	}

	// Reload /photos and verify the memory strip renders the card for priorYear.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Reload(),
		chromedp.WaitVisible(chromedp.CSS(`#memories-strip-root .memory-card`)),
	); err != nil {
		t.Fatalf("memory strip did not appear after reload: %v", err)
	}
	cardText, err := chromedp.Run(browser.Ctx, chromedp.Text(chromedp.CSS(`#memories-strip-root .memory-card-year`)))
	if err != nil {
		t.Fatalf("read memory card year: %v", err)
	}
	wantYearLabel := fmt.Sprintf("%d 年", priorYear)
	if strings.TrimSpace(cardText) != wantYearLabel {
		t.Fatalf("expected memory card label %q, got %q", wantYearLabel, cardText)
	}

	// Click card to open lightbox and mark seenAt.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#memories-strip-root .memory-card-open`)),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open]`)),
	); err != nil {
		t.Fatalf("open memory in lightbox failed: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`dialog.viewer-dialog[open] button[aria-label="关闭查看器"]`)),
	); err != nil {
		t.Fatalf("close lightbox failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 8*time.Second, "memory card marked seen", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const c = document.querySelector('#memories-strip-root .memory-card');
			return Boolean(c && c.dataset.seen === 'true');
		})()`))
	}); err != nil {
		t.Fatalf("memory card did not mark seen: %v", err)
	}

	// Toggle save button and confirm isSaved persists on the server.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#memories-strip-root .memory-card-save`)),
	); err != nil {
		t.Fatalf("click memory save button failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 8*time.Second, "memory card saved pressed", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const b = document.querySelector('#memories-strip-root .memory-card-save');
			return Boolean(b && b.getAttribute('aria-pressed') === 'true');
		})()`))
	}); err != nil {
		t.Fatalf("memory save button did not become pressed: %v", err)
	}

	var list []map[string]any
	resp, raw, err := ios.DoJSON(http.MethodGet, "/api/memories?for="+now.Format("2006-01-02"), nil, &list)
	if err != nil || resp.StatusCode != http.StatusOK || len(list) != 1 {
		t.Fatalf("verify memory API state failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if list[0]["isSaved"] != true || list[0]["seenAt"] == nil || list[0]["seenAt"] == "" {
		t.Fatalf("expected persisted isSaved=true and seenAt set, got %+v", list[0])
	}
}

func TestWebE2EAdminProfileAndAvatar(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	user := env.SeedUser("profile-web@example.com", "Original Name", "ProfileWeb1!", true)

	// Prepare a valid PNG file on disk for file-input upload.
	avatarFile := filepath.Join(t.TempDir(), "avatar.png")
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.Set(0, 0, color.RGBA{R: 30, G: 160, B: 90, A: 255})
	f, err := os.Create(avatarFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	b := StartBrowser(t)
	if err := chromedp.Do(b.Ctx,
		chromedp.Navigate(env.BaseURL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "ProfileWeb1!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
		chromedp.Click(chromedp.CSS(`a[data-nav="/admin"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#admin-profile-heading`)),
	); err != nil {
		t.Fatalf("open /admin profile panel failed: %v", err)
	}

	// Update nickname and avatar color, submit, verify live sidebar refresh.
	if err := chromedp.Do(b.Ctx,
		chromedp.SetValue(chromedp.CSS(`#admin-profile-name-input`), "Luma Tester"),
	); err != nil {
		t.Fatalf("set profile name: %v", err)
	}
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
		const r = document.querySelector('#admin-avatar-color-green');
		r.checked = true;
		r.dispatchEvent(new Event('change', { bubbles: true }));
		document.querySelector('.admin-profile-form button[type="submit"]').click();
		return true;
	})()`)); err != nil {
		t.Fatalf("submit profile form: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "sidebar name and avatar color updated", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			return document.querySelector('#user-name')?.textContent === 'Luma Tester'
				&& document.querySelector('#user-avatar')?.classList.contains('avatar-color-green');
		})()`))
	}); err != nil {
		t.Fatalf("sidebar did not reflect updated profile: %v", err)
	}

	// Upload PNG avatar and verify both preview and sidebar render the loaded image.
	if err := chromedp.Do(b.Ctx,
		chromedp.SetUploadFiles(chromedp.CSS(`#admin-profile-avatar-input`), []string{avatarFile}),
	); err != nil {
		t.Fatalf("select avatar file: %v", err)
	}
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
		const btns = [...document.querySelectorAll('.admin-profile-btn-row button')];
		btns.find(b => b.textContent.includes('上传头像')).click();
		return true;
	})()`)); err != nil {
		t.Fatalf("click upload avatar: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "avatar image rendered in preview and sidebar", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			const sideImg = document.querySelector('#user-avatar img');
			const prevImg = document.querySelector('#admin-profile-avatar-preview img');
			return Boolean(sideImg && sideImg.complete && sideImg.naturalWidth > 0 && prevImg && prevImg.complete && prevImg.naturalWidth > 0);
		})()`))
	}); err != nil {
		t.Fatalf("avatar image did not render: %v", err)
	}

	// Reload /admin and confirm nickname, color, and avatar image all persisted.
	if err := chromedp.Do(b.Ctx,
		chromedp.Navigate(env.BaseURL+"/admin"),
		chromedp.WaitVisible(chromedp.CSS(`#admin-profile-heading`)),
	); err != nil {
		t.Fatalf("reload /admin failed: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "persisted profile restored after reload", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			const sideImg = document.querySelector('#user-avatar img');
			return document.querySelector('#user-name')?.textContent === 'Luma Tester'
				&& document.querySelector('#user-avatar')?.classList.contains('avatar-color-green')
				&& Boolean(sideImg && sideImg.complete && sideImg.naturalWidth > 0);
		})()`))
	}); err != nil {
		t.Fatalf("persisted profile not restored after reload: %v", err)
	}

	// Delete avatar and verify fallback colored initial returns.
	if _, err := chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
		const btns = [...document.querySelectorAll('.admin-profile-btn-row button')];
		btns.find(b => b.textContent.includes('删除头像')).click();
		return true;
	})()`)); err != nil {
		t.Fatalf("click delete avatar: %v", err)
	}
	if err := WaitUntil(b.Ctx, 10*time.Second, "avatar image removed and fallback initial shown", func() (bool, error) {
		return chromedp.Run(b.Ctx, chromedp.Evaluate[bool](`(() => {
			const av = document.querySelector('#user-avatar');
			return Boolean(av && !av.querySelector('img') && av.textContent.trim() === 'L' && av.classList.contains('avatar-color-green'));
		})()`))
	}); err != nil {
		t.Fatalf("avatar fallback did not appear after delete: %v", err)
	}
}
