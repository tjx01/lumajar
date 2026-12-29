//go:build e2e

package e2e

import (
	"crypto/sha1"
	"encoding/base64"
	"image/color"
	"net/http"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestWebE2EAssetEditsPreviewAndRevert(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("edit-e2e@example.com", "Edit User", "WebPass123!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "WebPass123!"); err != nil {
		t.Fatalf("ios login failed: %v", err)
	}
	// Upload a landscape 400x200 image, then rotate 90 CW so edited image is portrait (200x400).
	img := MakeEXIFJPEG(t, 400, 200, color.RGBA{R: 30, G: 130, B: 230, A: 255}, "Apple", "iPhone 15", "2026:12:12 10:00:00")
	sum := sha1.Sum(img)
	code, up, err := ios.UploadAsset("rotate-me.jpg", img, map[string]string{
		"fileCreatedAt":  "2026-12-12T10:00:00Z",
		"fileModifiedAt": "2026-12-12T10:00:00Z",
	}, base64.StdEncoding.EncodeToString(sum[:]))
	if err != nil || code != http.StatusCreated {
		t.Fatalf("upload failed: code=%d err=%v", code, err)
	}
	env.WaitForThumbs(user.ID, 10*time.Second, up.ID)

	if resp, raw, err := ios.DoJSON(http.MethodPut, "/api/assets/"+up.ID+"/edits", map[string]any{
		"edits": []map[string]any{
			{"action": "rotate", "parameters": map[string]any{"angle": 90}},
		},
	}, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("apply rotate edit failed: resp=%v err=%v body=%s", resp, err, string(raw))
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
		t.Fatalf("login failed: %v", err)
	}

	// Timeline tile requests ?edited=true and renders rotated portrait dimensions.
	if err := WaitUntil(browser.Ctx, 10*time.Second, "timeline tile renders edited portrait image", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const img = document.querySelector('.asset-tile[data-asset-id="`+up.ID+`"] img');
			return Boolean(img && img.complete && img.src.includes('edited=true') && img.naturalWidth > 0 && img.naturalWidth < img.naturalHeight);
		})()`))
	}); err != nil {
		t.Fatalf("edited timeline thumbnail check failed: %v", err)
	}

	// Open lightbox and info drawer.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.asset-tile[data-asset-id="`+up.ID+`"]`)),
		chromedp.WaitVisible(chromedp.CSS(`.viewer-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`.viewer-dialog[open] button[aria-label="切换详情面板"]`)),
		chromedp.WaitVisible(chromedp.CSS(`.viewer-edited-badge`)),
		chromedp.WaitVisible(chromedp.CSS(`.viewer-revert-edit-btn`)),
	); err != nil {
		t.Fatalf("open lightbox and edited badge failed: %v", err)
	}

	// Viewer preview image is portrait (rotated).
	if err := WaitUntil(browser.Ctx, 10*time.Second, "viewer renders edited portrait preview", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const img = document.querySelector('.viewer-dialog[open] img.viewer-img');
			return Boolean(img && img.complete && img.src.includes('edited=true') && img.naturalWidth > 0 && img.naturalWidth < img.naturalHeight);
		})()`))
	}); err != nil {
		t.Fatalf("viewer edited preview check failed: %v", err)
	}

	// Click "还原为原图" and verify badge disappears and preview restores to landscape (400x200).
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.viewer-revert-edit-btn`)),
	); err != nil {
		t.Fatalf("click revert button failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "viewer restores landscape image and hides edited badge", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const badge = document.querySelector('.viewer-edited-badge');
			const img = document.querySelector('.viewer-dialog[open] img.viewer-img');
			return !badge && Boolean(img && img.complete && img.naturalWidth > img.naturalHeight);
		})()`))
	}); err != nil {
		t.Fatalf("viewer revert check failed: %v", err)
	}

	// Close viewer and trigger a grid relayout; tile must use c=0 and stay landscape (never revert to stale cached edit).
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.viewer-dialog[open] button[aria-label="关闭查看器"]`)),
		chromedp.EmulateViewport(900, 720),
	); err != nil {
		t.Fatalf("close viewer and resize viewport failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "re-laid-out timeline tile stays unedited landscape with c=0", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const img = document.querySelector('.asset-tile[data-asset-id="`+up.ID+`"] img');
			if (!img || !img.complete || img.naturalWidth <= img.naturalHeight) return false;
			const u = new URL(img.src, window.location.origin);
			return u.searchParams.get('edited') === 'true' && u.searchParams.get('c') === '0';
		})()`))
	}); err != nil {
		t.Fatalf("post-revert relayout thumbnail check failed: %v", err)
	}
}
