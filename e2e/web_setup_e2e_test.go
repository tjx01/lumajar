//go:build e2e

package e2e

import (
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestWebE2EFirstRunSetupFlow(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	browser := StartBrowser(t)

	// Opening / on an empty database must redirect to /auth/setup.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Navigate(env.BaseURL+"/"),
		chromedp.WaitVisible(chromedp.CSS(`#setup-form`)),
	); err != nil {
		t.Fatalf("open / on empty DB failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "redirected to /auth/setup from /", func() (bool, error) {
		p, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`window.location.pathname`))
		return p == "/auth/setup", err
	}); err != nil {
		t.Fatalf("expected redirect to /auth/setup: %v", err)
	}

	// Opening /auth/login on an empty database must also redirect to /auth/setup.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Navigate(env.BaseURL+"/auth/login"),
		chromedp.WaitVisible(chromedp.CSS(`#setup-form`)),
	); err != nil {
		t.Fatalf("open /auth/login on empty DB failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "redirected to /auth/setup from /auth/login", func() (bool, error) {
		p, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`window.location.pathname`))
		return p == "/auth/setup", err
	}); err != nil {
		t.Fatalf("expected redirect from /auth/login to /auth/setup: %v", err)
	}

	// Complete initial admin registration -> auto-login into /photos.
	if err := chromedp.Do(browser.Ctx,
		chromedp.SendKeys(chromedp.CSS(`#setup-email`), "owner@example.com"),
		chromedp.SendKeys(chromedp.CSS(`#setup-name`), "Owner"),
		chromedp.SendKeys(chromedp.CSS(`#setup-password`), "SetupPass123!"),
		chromedp.Click(chromedp.CSS(`#setup-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("first-run setup form submit failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "entered /photos after setup", func() (bool, error) {
		p, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`window.location.pathname`))
		return p == "/photos", err
	}); err != nil {
		t.Fatalf("expected /photos after setup: %v", err)
	}

	// Revisiting /auth/setup after initialization must redirect away to /photos.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Navigate(env.BaseURL+"/auth/setup"),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("revisit /auth/setup failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "redirected away from /auth/setup", func() (bool, error) {
		p, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`window.location.pathname`))
		return p == "/photos", err
	}); err != nil {
		t.Fatalf("expected redirect from /auth/setup to /photos: %v", err)
	}

	// After logout, visiting /auth/setup must redirect to /auth/login.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#logout-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.Navigate(env.BaseURL+"/auth/setup"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
	); err != nil {
		t.Fatalf("revisit /auth/setup after logout failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "redirected to /auth/login after logout", func() (bool, error) {
		p, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`window.location.pathname`))
		return p == "/auth/login", err
	}); err != nil {
		t.Fatalf("expected redirect from /auth/setup to /auth/login after logout: %v", err)
	}
}
