//go:build e2e

package e2e

import (
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"image/color"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestWebE2ELockedFolderClosure(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("web-locked@example.com", "Web Locked", "WebPass123!", true)

	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "WebPass123!"); err != nil {
		t.Fatalf("iOS login: %v", err)
	}

	upload := func(name, ts string, r uint8) string {
		img := MakeEXIFJPEG(t, 400, 300, color.RGBA{R: r, G: 110, B: 180, A: 255}, "Apple", "iPhone 15", "2026:12:12 10:00:00")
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

	a1 := upload("secret1.jpg", "2026-12-12T10:00:00Z", 50)
	a2 := upload("secret2.jpg", "2026-12-12T10:00:05Z", 190)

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

	// Wait for 2 tiles on /photos.
	if err := WaitUntil(browser.Ctx, 15*time.Second, "2 tiles visible on /photos", func() (bool, error) {
		n, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-photos-root .asset-tile').length`))
		return n == 2, err
	}); err != nil {
		t.Fatalf("wait for 2 tiles: %v", err)
	}

	selectTileAndClickAction := func(tileCheckSel, actionBtnSel string) {
		t.Helper()
		if err := chromedp.Do(browser.Ctx,
			chromedp.WaitVisible(chromedp.CSS(`#select-mode-btn`)),
			chromedp.Click(chromedp.CSS(`#select-mode-btn`)),
			chromedp.WaitVisible(chromedp.CSS(`#topbar-selection`)),
		); err != nil {
			t.Fatalf("enter select mode: %v", err)
		}
		// Ensure content-visibility: auto has finished laying out and painting the checkbox before clicking.
		if err := WaitUntil(browser.Ctx, 5*time.Second, tileCheckSel+" hit-testable", func() (bool, error) {
			return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
				const el = document.querySelector(%q);
				if (!el) return false;
				el.scrollIntoView({ block: 'nearest', inline: 'center' });
				const r = el.getBoundingClientRect();
				if (r.width <= 0 || r.height <= 0) return false;
				const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
				return Boolean(hit && (hit === el || el.contains(hit)));
			})()`, tileCheckSel)))
		}); err != nil {
			t.Fatalf("wait %s hit-testable: %v", tileCheckSel, err)
		}
		if err := chromedp.Do(browser.Ctx, chromedp.Click(chromedp.CSS(tileCheckSel))); err != nil {
			t.Fatalf("click %s: %v", tileCheckSel, err)
		}
		if err := WaitUntil(browser.Ctx, 5*time.Second, actionBtnSel+" enabled", func() (bool, error) {
			return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
				const btn = document.querySelector(%q);
				if (!btn || btn.hidden || btn.disabled) return false;
				btn.scrollIntoView({ block: 'nearest', inline: 'center' });
				return true;
			})()`, actionBtnSel)))
		}); err != nil {
			diag, _ := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](fmt.Sprintf(`JSON.stringify({
				loc: location.pathname,
				selCount: document.getElementById('selection-count')?.textContent || '',
				tilePressed: document.querySelector(%q)?.getAttribute('aria-pressed') ?? null,
				actionDisabled: document.querySelector(%q)?.disabled ?? null,
				actionHidden: document.querySelector(%q)?.hidden ?? null
			})`, tileCheckSel, actionBtnSel, actionBtnSel)))
			t.Fatalf("wait %s enabled (%s): %v", actionBtnSel, diag, err)
		}
		if err := chromedp.Do(browser.Ctx, chromedp.Click(chromedp.CSS(actionBtnSel))); err != nil {
			t.Fatalf("click %s: %v", actionBtnSel, err)
		}
	}

	// 1. Attempt to move a1 to locked folder without PIN -> prompts redirect to /locked.
	selectTileAndClickAction(fmt.Sprintf(`#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-check-btn`, a1), `#selection-lock-btn`)
	if err := chromedp.Do(browser.Ctx,
		chromedp.WaitVisible(chromedp.CSS(`#confirm-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`#confirm-ok-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#locked-setup-form`)),
	); err != nil {
		t.Fatalf("prompt setup PIN from /photos failed: %v", err)
	}

	// 2. Configure 6-digit PIN on /locked -> transitions to unlock card.
	if err := chromedp.Do(browser.Ctx,
		chromedp.SendKeys(chromedp.CSS(`#locked-setup-pin`), "123456"),
		chromedp.SendKeys(chromedp.CSS(`#locked-setup-pin-confirm`), "123456"),
		chromedp.Click(chromedp.CSS(`#locked-setup-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#locked-unlock-form`)),
	); err != nil {
		t.Fatalf("setup PIN on /locked failed: %v", err)
	}

	// 3. Return to /photos, lock a1 via multi-select and a2 via lightbox.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.sidebar-nav a[data-nav="/photos"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#timeline-photos-root`)),
	); err != nil {
		t.Fatalf("return to /photos failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "2 tiles visible after return", func() (bool, error) {
		n, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-photos-root .asset-tile').length`))
		return n == 2, err
	}); err != nil {
		t.Fatalf("wait tiles after return: %v", err)
	}

	selectTileAndClickAction(fmt.Sprintf(`#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-check-btn`, a1), `#selection-lock-btn`)
	if err := WaitUntil(browser.Ctx, 10*time.Second, "a1 removed from /photos", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const tiles = Array.from(document.querySelectorAll('#timeline-photos-root .asset-tile'));
			return tiles.length === 1 && tiles[0].dataset.assetId === %q;
		})()`, a2)))
	}); err != nil {
		diag, _ := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`JSON.stringify({
			loc: location.pathname,
			tiles: Array.from(document.querySelectorAll('#timeline-photos-root .asset-tile')).map(e => e.dataset.assetId),
			selCount: document.getElementById('selection-count')?.textContent || '',
			lockDisabled: document.getElementById('selection-lock-btn')?.disabled,
			confirmOpen: Boolean(document.getElementById('confirm-dialog')?.open),
			toasts: document.getElementById('toast-region')?.textContent || ''
		})`))
		t.Fatalf("a1 did not disappear from /photos (%s): %v", diag, err)
	}

	// Lock a2 via lightbox.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`#timeline-photos-root .asset-tile[data-asset-id="%s"] .tile-open-btn`, a2))),
		chromedp.WaitVisible(chromedp.CSS(`dialog.viewer-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`.viewer-topbar-right button[aria-label="移入锁定文件夹"]`)),
	); err != nil {
		t.Fatalf("lock a2 via lightbox failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "viewer closed and /photos empty", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`!document.querySelector('dialog.viewer-dialog')?.open && document.querySelectorAll('#timeline-photos-root .asset-tile').length === 0`))
	}); err != nil {
		t.Fatalf("expected /photos empty after locking a2: %v", err)
	}

	// 4. Open /locked: wrong PIN shows error and does NOT log out.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.sidebar-nav a[data-nav="/locked"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#locked-unlock-form`)),
		chromedp.SendKeys(chromedp.CSS(`#locked-unlock-pin`), "000000"),
		chromedp.Click(chromedp.CSS(`#locked-unlock-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#locked-unlock-error`)),
	); err != nil {
		t.Fatalf("wrong PIN check failed: %v", err)
	}
	curURL, err := chromedp.Run(browser.Ctx, chromedp.Location())
	if err != nil {
		t.Fatalf("get URL after wrong PIN: %v", err)
	}
	if !strings.HasSuffix(curURL, "/locked") {
		t.Fatalf("wrong PIN must not log out, got URL %q", curURL)
	}
	hiddenGrid, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`document.getElementById('timeline-locked-root').hidden && document.querySelectorAll('#timeline-locked-root .asset-tile').length === 0`))
	if err != nil || !hiddenGrid {
		t.Fatalf("locked grid must remain empty/hidden before unlock (hidden=%v err=%v)", hiddenGrid, err)
	}

	// Unlock with correct PIN -> 2 locked tiles visible.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Clear(chromedp.CSS(`#locked-unlock-pin`)),
		chromedp.SendKeys(chromedp.CSS(`#locked-unlock-pin`), "123456"),
		chromedp.Click(chromedp.CSS(`#locked-unlock-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#locked-now-btn`)),
	); err != nil {
		t.Fatalf("unlock with correct PIN failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "2 locked tiles visible", func() (bool, error) {
		n, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[int](`document.querySelectorAll('#timeline-locked-root .asset-tile').length`))
		return n == 2, err
	}); err != nil {
		t.Fatalf("wait 2 locked tiles: %v", err)
	}

	// Remove a1 from locked folder -> 1 locked tile remains (a2).
	selectTileAndClickAction(fmt.Sprintf(`#timeline-locked-root .asset-tile[data-asset-id="%s"] .tile-check-btn`, a1), `#selection-unlock-btn`)
	if err := WaitUntil(browser.Ctx, 10*time.Second, "only a2 remains in locked folder", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const tiles = Array.from(document.querySelectorAll('#timeline-locked-root .asset-tile'));
			return tiles.length === 1 && tiles[0].dataset.assetId === %q;
		})()`, a2)))
	}); err != nil {
		t.Fatalf("expected only a2 in locked folder: %v", err)
	}

	// Click "立即锁定" -> immediately locked again and grid cleared.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#locked-now-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#locked-unlock-form`)),
	); err != nil {
		t.Fatalf("lock now failed: %v", err)
	}
	cleared, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`document.getElementById('timeline-locked-root').hidden && document.querySelectorAll('#timeline-locked-root .asset-tile').length === 0`))
	if err != nil || !cleared {
		t.Fatalf("locked grid must clear after lock now (cleared=%v err=%v)", cleared, err)
	}

	// Verify /photos shows only a1.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.sidebar-nav a[data-nav="/photos"]`)),
	); err != nil {
		t.Fatalf("nav to /photos failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "only a1 visible on /photos", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const tiles = Array.from(document.querySelectorAll('#timeline-photos-root .asset-tile'));
			return tiles.length === 1 && tiles[0].dataset.assetId === %q;
		})()`, a1)))
	}); err != nil {
		t.Fatalf("expected only a1 on /photos: %v", err)
	}

	// 5. /admin: change PIN with old PIN, then remove PIN with account password.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.sidebar-nav a[data-nav="/admin"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#admin-pin-change-form`)),
	); err != nil {
		t.Fatalf("open /admin PIN panel failed: %v", err)
	}

	if err := chromedp.Do(browser.Ctx,
		chromedp.SendKeys(chromedp.CSS(`#admin-pin-change-current`), "123456"),
		chromedp.SendKeys(chromedp.CSS(`#admin-pin-change-new`), "654321"),
		chromedp.SendKeys(chromedp.CSS(`#admin-pin-change-confirm`), "654321"),
		chromedp.Click(chromedp.CSS(`#admin-pin-change-submit`)),
	); err != nil {
		t.Fatalf("change PIN on /admin failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "PIN change success message", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`(() => {
			const el = document.querySelector('#admin-pin-change-form .admin-form-success');
			return Boolean(el && !el.hidden && el.textContent.includes('已更新'));
		})()`))
	}); err != nil {
		t.Fatalf("PIN change success message not shown: %v", err)
	}

	// Verify warning text mentions keeping locked photos locked.
	warnText, err := chromedp.Run(browser.Ctx, chromedp.Text(chromedp.CSS(`#admin-pin-reset-form .admin-pin-warning`)))
	if err != nil || !strings.Contains(warnText, "保持锁定") {
		t.Fatalf("expected PIN reset warning to mention 保持锁定, got %q (err=%v)", warnText, err)
	}

	// Remove PIN using account password.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`input[name="admin-pin-reset-method"][value="password"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#admin-pin-reset-password`)),
		chromedp.SendKeys(chromedp.CSS(`#admin-pin-reset-password`), "WebPass123!"),
		chromedp.Click(chromedp.CSS(`#admin-pin-reset-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#confirm-dialog[open]`)),
		chromedp.Click(chromedp.CSS(`#confirm-ok-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#admin-pin-setup-form`)),
	); err != nil {
		t.Fatalf("remove PIN on /admin failed: %v", err)
	}

	// Return to /locked -> setup form shown; /photos still only shows a1 (a2 stays locked).
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`.sidebar-nav a[data-nav="/locked"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#locked-setup-form`)),
		chromedp.Click(chromedp.CSS(`.sidebar-nav a[data-nav="/photos"]`)),
	); err != nil {
		t.Fatalf("final verification navigation failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "a2 stays locked after PIN removal", func() (bool, error) {
		return chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](fmt.Sprintf(`(() => {
			const tiles = Array.from(document.querySelectorAll('#timeline-photos-root .asset-tile'));
			return tiles.length === 1 && tiles[0].dataset.assetId === %q;
		})()`, a1)))
	}); err != nil {
		t.Fatalf("expected only a1 on /photos after PIN removal: %v", err)
	}
}
