//go:build e2e

package e2e

import (
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"image/color"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestWebE2EStacksLifecycle(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("web-stack@example.com", "Web Stack", "WebPass123!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "WebPass123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	upload := func(name, ts string, r uint8) string {
		img := MakeEXIFJPEG(t, 400, 300, color.RGBA{R: r, G: 110, B: 170, A: 255}, "Apple", "iPhone 15", "2026:12:08 10:00:00")
		sum := sha1.Sum(img)
		st, up, err := ios.UploadAsset(name, img, map[string]string{
			"fileCreatedAt":  ts,
			"fileModifiedAt": ts,
		}, base64.StdEncoding.EncodeToString(sum[:]))
		if err != nil || st != 201 {
			t.Fatalf("upload %s failed: st=%d err=%v", name, st, err)
		}
		return up.ID
	}

	a1 := upload("s1.jpg", "2026-12-08T10:00:00Z", 30)
	a2 := upload("s2.jpg", "2026-12-08T10:00:02Z", 120)
	a3 := upload("s3.jpg", "2026-12-08T10:00:04Z", 210)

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

	if err := WaitUntil(browser.Ctx, 15*time.Second, "3 tiles visible", func() (bool, error) {
		n, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-photos-root .asset-tile').length`))
		return n == 3, err
	}); err != nil {
		t.Fatalf("wait for 3 tiles: %v", err)
	}

	// Select all 3 tiles and click 合并堆叠.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#select-mode-btn`)),
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`.asset-tile[data-asset-id="%s"] .tile-check-btn`, a1))),
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`.asset-tile[data-asset-id="%s"] .tile-check-btn`, a2))),
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`.asset-tile[data-asset-id="%s"] .tile-check-btn`, a3))),
		chromedp.Click(chromedp.CSS(`#selection-stack-btn`)),
	); err != nil {
		t.Fatalf("merge stack via UI failed: %v", err)
	}

	// Wait for timeline to fold to 1 tile with stack badge showing "3".
	if err := WaitUntil(browser.Ctx, 10*time.Second, "timeline folded to 1 stack tile", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const tiles = document.querySelectorAll('#timeline-photos-root .asset-tile');
			if (tiles.length !== 1) return false;
			const badge = tiles[0].querySelector('.tile-stack-badge');
			return Boolean(badge && badge.textContent.trim() === '3');
		})()`))
	}); err != nil {
		t.Fatalf("folded stack badge check failed: %v", err)
	}

	// Open the stacked cover in the lightbox and verify sibling thumbnail strip.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#timeline-photos-root .asset-tile .tile-open-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open]`)),
	); err != nil {
		t.Fatalf("open lightbox failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "stack bar with 3 thumbs visible", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const bar = document.querySelector('.viewer-stack-bar');
			if (!bar || bar.hidden) return false;
			return bar.querySelectorAll('.viewer-stack-thumb').length === 3;
		})()`))
	}); err != nil {
		t.Fatalf("wait for viewer stack bar: %v", err)
	}

	// Switch to sibling a2, promote it as cover, then remove it from stack.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`.viewer-stack-thumb[data-stack-asset-id="%s"]`, a2))),
	); err != nil {
		t.Fatalf("switch sibling failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 5*time.Second, "set cover enabled", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const btns = Array.from(document.querySelectorAll('.viewer-stack-btn'));
			const b = btns.find(el => el.textContent.trim() === '设为封面');
			return Boolean(b && !b.disabled);
		})()`))
	}); err != nil {
		t.Fatalf("set cover button not enabled: %v", err)
	}
	if ok, err := chromedp.Run(browser.Ctx,
		chromedp.Evaluate[bool](`(() => {
			const b = Array.from(document.querySelectorAll('.viewer-stack-btn')).find(el => el.textContent.trim() === '设为封面');
			if (!b) return false;
			b.click();
			return true;
		})()`),
	); err != nil || !ok {
		t.Fatalf("click set cover failed: ok=%v err=%v", ok, err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "a2 becomes cover", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const btn = document.querySelector('.viewer-stack-thumb[data-stack-asset-id="%s"]');
			return Boolean(btn && btn.querySelector('.viewer-stack-cover-tag'));
		})()`, a2)))
	}); err != nil {
		t.Fatalf("cover tag did not move to a2: %v", err)
	}

	// Remove current sibling from stack -> 2 remain in strip.
	if _, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
		const b = Array.from(document.querySelectorAll('.viewer-stack-btn')).find(el => el.textContent.trim() === '移出堆叠');
		if (!b) return false;
		b.click();
		return true;
	})()`)); err != nil {
		t.Fatalf("click remove from stack failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "2 thumbs left in stack bar", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`document.querySelectorAll('.viewer-stack-thumb').length === 2`))
	}); err != nil {
		t.Fatalf("expected 2 thumbs after removing one: %v", err)
	}

	// Dissolve stack via button + confirm dialog.
	if _, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
		const b = Array.from(document.querySelectorAll('.viewer-stack-btn')).find(el => el.textContent.trim() === '解散堆叠');
		if (!b) return false;
		b.click();
		return true;
	})()`)); err != nil {
		t.Fatalf("click dissolve stack failed: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.WaitVisible(chromedp.CSS(`#confirm-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`#confirm-ok-btn`)),
	); err != nil {
		t.Fatalf("confirm dissolve failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "stack bar hidden after dissolve", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`document.querySelector('.viewer-stack-bar')?.hidden === true`))
	}); err != nil {
		t.Fatalf("stack bar should be hidden after dissolve: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`button[aria-label="关闭查看器"]`)),
	); err != nil {
		t.Fatalf("close viewer failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "3 tiles restored on timeline", func() (bool, error) {
		n, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-photos-root .asset-tile').length`))
		return n == 3, err
	}); err != nil {
		t.Fatalf("expected 3 tiles after dissolve: %v", err)
	}
}

func TestWebE2EMixedStackCoverSwitchSyncsOuterItem(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("web-mixed-stack@example.com", "Web Mixed Stack", "WebPass123!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "WebPass123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	uploadImg := func(name, ts string, r uint8) string {
		img := MakeEXIFJPEG(t, 400, 300, color.RGBA{R: r, G: 110, B: 170, A: 255}, "Apple", "iPhone 15", "2026:12:08 10:00:00")
		sum := sha1.Sum(img)
		st, up, err := ios.UploadAsset(name, img, map[string]string{
			"fileCreatedAt":  ts,
			"fileModifiedAt": ts,
		}, base64.StdEncoding.EncodeToString(sum[:]))
		if err != nil || st != 201 {
			t.Fatalf("upload %s failed: st=%d err=%v", name, st, err)
		}
		return up.ID
	}

	imgCover := uploadImg("cover.jpg", "2026-12-08T10:00:00Z", 50)
	video := MinimalH264MP4(t)
	vSum := sha1.Sum(video)
	stV, upV, err := ios.UploadAsset("clip.mp4", video, map[string]string{
		"fileCreatedAt":  "2026-12-08T10:00:02Z",
		"fileModifiedAt": "2026-12-08T10:00:02Z",
		"duration":       "1000",
	}, base64.StdEncoding.EncodeToString(vSum[:]))
	if err != nil || stV != 201 {
		t.Fatalf("upload video failed: st=%d err=%v", stV, err)
	}
	_ = uploadImg("solo.jpg", "2026-12-08T09:00:00Z", 180)

	// Create mixed stack with image as initial primary cover and video as sibling.
	if resp, raw, err := ios.DoJSON("POST", "/api/stacks", map[string]any{
		"assetIds": []string{imgCover, upV.ID},
	}, nil); err != nil || resp.StatusCode != 201 {
		t.Fatalf("create mixed stack failed: resp=%v err=%v body=%s", resp, err, string(raw))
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

	if err := WaitUntil(browser.Ctx, 15*time.Second, "2 tiles visible (stack + solo)", func() (bool, error) {
		n, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-photos-root .asset-tile').length`))
		return n == 2, err
	}); err != nil {
		t.Fatalf("wait for 2 tiles: %v", err)
	}

	// Open the stack tile (image cover).
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`.asset-tile[data-asset-id="%s"] .tile-open-btn`, imgCover))),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open]`)),
	); err != nil {
		t.Fatalf("open mixed stack failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "mixed stack bar visible", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`document.querySelectorAll('.viewer-stack-thumb').length === 2`))
	}); err != nil {
		t.Fatalf("wait for mixed stack bar: %v", err)
	}

	// Switch to video sibling and promote it as cover.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`.viewer-stack-thumb[data-stack-asset-id="%s"]`, upV.ID))),
	); err != nil {
		t.Fatalf("switch to video sibling failed: %v", err)
	}
	if ok, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
		const b = Array.from(document.querySelectorAll('.viewer-stack-btn')).find(el => el.textContent.trim() === '设为封面');
		if (!b || b.disabled) return false;
		b.click();
		return true;
	})()`)); err != nil || !ok {
		t.Fatalf("click set cover on video failed: ok=%v err=%v", ok, err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "video becomes cover", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`Boolean(document.querySelector('.viewer-stack-thumb[data-stack-asset-id="%s"] .viewer-stack-cover-tag'))`, upV.ID)))
	}); err != nil {
		t.Fatalf("video cover tag missing: %v", err)
	}

	// Navigate to next outer item (solo image) and back to the stack within the same lightbox session.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.viewer-nav-next`)),
		chromedp.Click(chromedp.CSS(`.viewer-nav-prev`)),
	); err != nil {
		t.Fatalf("navigate away and back failed: %v", err)
	}

	// Outer item must now render as <video>, not stale <img> from the previous cover.
	if err := WaitUntil(browser.Ctx, 10*time.Second, "promoted video cover renders as video element", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`Boolean(document.querySelector('.viewer-media-host video.viewer-video'))`))
	}); err != nil {
		t.Fatalf("expected <video> element after returning to promoted video cover: %v", err)
	}
}
