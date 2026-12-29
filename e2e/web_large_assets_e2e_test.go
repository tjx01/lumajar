//go:build e2e

package e2e

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"image/color"
	"net/http"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestWebE2EAdminLargeAssetsPanel(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("large-e2e@example.com", "Large User", "WebPass123!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "WebPass123!"); err != nil {
		t.Fatalf("ios login failed: %v", err)
	}
	upload := func(name string, clr color.RGBA, bytes int64) string {
		t.Helper()
		img := MakeEXIFJPEG(t, 200, 150, clr, "Apple", "iPhone 15", "2026:12:12 10:00:00")
		sum := sha1.Sum(img)
		code, up, err := ios.UploadAsset(name, img, map[string]string{
			"fileCreatedAt":  "2026-12-12T10:00:00Z",
			"fileModifiedAt": "2026-12-12T10:00:00Z",
		}, base64.StdEncoding.EncodeToString(sum[:]))
		if err != nil || code != http.StatusCreated {
			t.Fatalf("upload %s failed: code=%d err=%v", name, code, err)
		}
		if _, err := env.Store.DB().ExecContext(context.Background(), `
			INSERT INTO asset_exif (asset_id, file_size_in_byte)
			VALUES (?, ?)
			ON CONFLICT(asset_id) DO UPDATE SET file_size_in_byte = excluded.file_size_in_byte
		`, up.ID, bytes); err != nil {
			t.Fatalf("set size for %s: %v", name, err)
		}
		return up.ID
	}

	idSmall := upload("small-photo.jpg", color.RGBA{R: 30, G: 100, B: 200, A: 255}, 1024*500)
	idBig := upload("huge-file.jpg", color.RGBA{R: 200, G: 60, B: 50, A: 255}, 1024*1024*12)

	browser := StartBrowser(t)
	if err := chromedp.Do(browser.Ctx,
		chromedp.Navigate(env.BaseURL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.SendKeys(chromedp.CSS(`#login-email`), user.Email),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "WebPass123!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
		chromedp.Click(chromedp.CSS(`a[data-nav="/admin"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#admin-large-assets-table`)),
	); err != nil {
		t.Fatalf("open /admin large assets panel failed: %v", err)
	}

	// Verify descending size order: idBig before idSmall.
	if err := WaitUntil(browser.Ctx, 10*time.Second, "two large asset rows rendered in size order", func() (bool, error) {
		ids, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[[]string](`Array.from(document.querySelectorAll('#admin-large-assets-table tbody tr')).map(r => r.dataset.assetId)`))
		if err != nil {
			return false, err
		}
		return len(ids) == 2 && ids[0] == idBig && ids[1] == idSmall, nil
	}); err != nil {
		t.Fatalf("large assets table order mismatch: %v", err)
	}

	// Click first row thumbnail/name button to open lightbox preview.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#admin-large-assets-table tbody tr:first-child .admin-large-open-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`.viewer-dialog[open]`)),
	); err != nil {
		t.Fatalf("open lightbox from large assets panel failed: %v", err)
	}
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.viewer-dialog[open] button[aria-label="关闭查看器"]`)),
	); err != nil {
		t.Fatalf("close lightbox failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 5*time.Second, "lightbox closed", func() (bool, error) {
		open, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`Boolean(document.querySelector('.viewer-dialog[open]'))`))
		return !open, err
	}); err != nil {
		t.Fatalf("lightbox did not close: %v", err)
	}

	// Move largest item to trash directly from the panel and confirm list refreshes.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#admin-large-assets-table tbody tr:first-child .admin-large-trash-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#confirm-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`#confirm-ok-btn`)),
	); err != nil {
		t.Fatalf("trash action from large assets panel failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "trashed item removed after refresh", func() (bool, error) {
		ids, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[[]string](`Array.from(document.querySelectorAll('#admin-large-assets-table tbody tr')).map(r => r.dataset.assetId)`))
		if err != nil {
			return false, err
		}
		return len(ids) == 1 && ids[0] == idSmall, nil
	}); err != nil {
		t.Fatalf("large assets panel did not refresh after trash: %v", err)
	}
}
