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

func TestWebE2ETagsHierarchyAndSearch(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("web-tags@example.com", "Web Tags", "WebPass123!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "WebPass123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	upload := func(name, ts string, r uint8) string {
		img := MakeEXIFJPEG(t, 400, 300, color.RGBA{R: r, G: 130, B: 190, A: 255}, "Apple", "iPhone 15", "2026:12:09 10:00:00")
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

	a1 := upload("kyoto1.jpg", "2026-12-09T10:00:00Z", 40)
	_ = upload("other.jpg", "2026-12-09T10:00:05Z", 180)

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

	// Wait for 2 tiles on /photos, select a1, tag it with 旅游/日本/京都.
	if err := WaitUntil(browser.Ctx, 15*time.Second, "2 tiles visible", func() (bool, error) {
		n, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-photos-root .asset-tile').length`))
		return n == 2, err
	}); err != nil {
		t.Fatalf("wait for 2 tiles: %v", err)
	}

	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#select-mode-btn`)),
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`.asset-tile[data-asset-id="%s"] .tile-check-btn`, a1))),
		chromedp.Click(chromedp.CSS(`#selection-tag-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#tag-assets-dialog[open]`)),
		chromedp.SendKeys(chromedp.CSS(`#quick-tag-name`), "旅游/日本/京都"),
		chromedp.Click(chromedp.CSS(`#quick-tag-create-btn`)),
	); err != nil {
		t.Fatalf("tag photo via selection bar failed: %v", err)
	}

	// Wait for dialog to close.
	if err := WaitUntil(browser.Ctx, 10*time.Second, "tag dialog closed", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`!document.getElementById('tag-assets-dialog').open`))
	}); err != nil {
		t.Fatalf("tag dialog did not close: %v", err)
	}

	// Navigate to /tags and verify hierarchical tree renders.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.sidebar-nav a[data-nav="/tags"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#tags-root`)),
	); err != nil {
		t.Fatalf("navigate to /tags failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "hierarchical tag tree rendered", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`Boolean(document.querySelector('.tag-node-link[data-tag-value="旅游/日本/京都"]'))`))
	}); err != nil {
		t.Fatalf("expected hierarchical tag node 旅游/日本/京都: %v", err)
	}

	// Click leaf tag -> opens /tags/{id} showing only a1.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.tag-node-link[data-tag-value="旅游/日本/京都"]`)),
	); err != nil {
		t.Fatalf("click tag link failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "tag detail shows 1 photo", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const tiles = document.querySelectorAll('#timeline-tag-root .asset-tile');
			return tiles.length === 1 && tiles[0].dataset.assetId === %q;
		})()`, a1)))
	}); err != nil {
		t.Fatalf("tag detail tile check failed: %v", err)
	}

	// Open a1 in lightbox info drawer and verify tag chip.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#timeline-tag-root .asset-tile .tile-open-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`.viewer-topbar-right button[aria-label="切换详情面板"]`)),
	); err != nil {
		t.Fatalf("open viewer info drawer failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "viewer tag chip visible", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`Boolean(document.querySelector('.viewer-tag-chip'))`))
	}); err != nil {
		t.Fatalf("expected viewer tag chip: %v", err)
	}
	// Close lightbox.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.viewer-topbar-left button[aria-label="关闭查看器"]`)),
	); err != nil {
		t.Fatalf("close viewer failed: %v", err)
	}

	// Search by tag filter on /search -> returns only a1.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#global-search-filter-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#search-filter-panel`)),
	); err != nil {
		t.Fatalf("open search filter panel failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "tag filter chip visible in search", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const chips = Array.from(document.querySelectorAll('.search-tag-chip'));
			const c = chips.find(el => el.textContent.trim() === '旅游/日本/京都');
			if (!c) return false;
			c.querySelector('input[type="checkbox"]').click();
			return true;
		})()`))
	}); err != nil {
		t.Fatalf("select search tag filter failed: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#search-filter-submit-btn`)),
	); err != nil {
		t.Fatalf("submit search failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "search returns 1 tagged photo", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const tiles = document.querySelectorAll('#search-results-grid .asset-tile');
			return tiles.length === 1 && tiles[0].dataset.assetId === %q;
		})()`, a1)))
	}); err != nil {
		t.Fatalf("search tag filter result check failed: %v", err)
	}
}
