//go:build e2e

package e2e

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cdpwebauthn "github.com/chromedp/cdproto/webauthn"
	"github.com/chromedp/chromedp"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/server"
)

func TestWebE2EPasskeyFullFlow(t *testing.T) {
	// Pre-bind a loopback port so passkey.domain can match http://localhost:<port> cleanly
	// (WebAuthn rejects 127.0.0.1 IP literals as RPID).
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		_ = ln.Close()
		t.Fatalf("split addr: %v", err)
	}
	localhostOrigin := "http://localhost:" + port

	tmp := t.TempDir()
	cfg := config.Config{
		Listen:             ln.Addr().String(),
		DataDir:            filepath.Join(tmp, "data"),
		StorageDir:         filepath.Join(tmp, "library"),
		ServerVersion:      "4.0.1",
		ServerFeatureLevel: 1,
		CaptureUnknownAPI:  true,
		TrashDays:          30,
		TrustedProxies:     []string{"127.0.0.1", "::1"},
		Passkey: config.PasskeyConfig{
			Enabled: true,
			Domain:  localhostOrigin,
		},
	}
	if err := os.MkdirAll(cfg.StorageDir, 0o755); err != nil {
		_ = ln.Close()
		t.Fatal(err)
	}
	store, err := db.Open(cfg.DBPath())
	if err != nil {
		_ = ln.Close()
		t.Fatalf("open db: %v", err)
	}
	hash, err := server.HashPassword("Pass1234!")
	if err != nil {
		_ = ln.Close()
		_ = store.Close()
		t.Fatal(err)
	}
	if _, err := store.CreateUser(context.Background(), "admin@example.com", "Admin", hash, true); err != nil {
		_ = ln.Close()
		_ = store.Close()
		t.Fatal(err)
	}
	srv, err := server.New(cfg, store, server.Options{LogsDir: filepath.Join(tmp, "logs")})
	if err != nil {
		_ = ln.Close()
		_ = store.Close()
		t.Fatalf("new server: %v", err)
	}
	httpSrv := srv.NewHTTPServer()
	go func() { _ = httpSrv.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
		srv.Close()
		_ = store.Close()
	})

	browser := StartBrowser(t)

	// Navigate to login page first so the CDP target session is initialized, then enable virtual CTAP2 authenticator.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Navigate(localhostOrigin+"/auth/login"),
		chromedp.WaitVisible(chromedp.CSS(`#login-form`)),
		chromedp.WaitVisible(chromedp.CSS(`#login-passkey-btn`)),
	); err != nil {
		t.Fatalf("open login page with passkey button: %v", err)
	}
	if _, err := chromedp.Call(browser.Ctx, cdpwebauthn.Enable, cdpwebauthn.EnableParams{}); err != nil {
		t.Fatalf("enable CDP webauthn: %v", err)
	}
	if _, err := chromedp.Call(browser.Ctx, cdpwebauthn.AddVirtualAuthenticator, cdpwebauthn.AddVirtualAuthenticatorParams{
		Options: &cdpwebauthn.VirtualAuthenticatorOptions{
			Protocol:                    cdpwebauthn.AuthenticatorProtocolCtap2,
			Transport:                   cdpwebauthn.AuthenticatorTransportInternal,
			HasResidentKey:              true,
			HasUserVerification:         true,
			IsUserVerified:              true,
			AutomaticPresenceSimulation: true,
		},
	}); err != nil {
		t.Fatalf("add virtual authenticator: %v", err)
	}

	// 2. Log in with password, navigate to /admin, register a passkey.
	loginCtx, cancelLogin := context.WithTimeout(browser.Ctx, 15*time.Second)
	defer cancelLogin()
	if err := chromedp.Do(loginCtx,
		chromedp.SendKeys(chromedp.CSS(`#login-email`), "admin@example.com"),
		chromedp.SendKeys(chromedp.CSS(`#login-password`), "Pass1234!"),
		chromedp.Click(chromedp.CSS(`#login-submit`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		urlNow, _ := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`location.href`))
		errTxt, _ := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('login-error')?.innerText || ''`))
		emailVal, _ := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('login-email')?.value || ''`))
		shellHidden, _ := chromedp.Run(browser.Ctx, chromedp.Evaluate[bool](`document.getElementById('app-shell')?.hidden ?? true`))
		t.Fatalf("password login failed (url=%s err=%q email=%q shellHidden=%v): %v", urlNow, errTxt, emailVal, shellHidden, err)
	}
	adminCtx, cancelAdmin := context.WithTimeout(browser.Ctx, 15*time.Second)
	defer cancelAdmin()
	if err := chromedp.Do(adminCtx,
		chromedp.Click(chromedp.CSS(`#nav-admin`)),
		chromedp.WaitVisible(chromedp.CSS(`#admin-passkeys-panel`)),
	); err != nil {
		urlNow, _ := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`location.href`))
		errNow, _ := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.body.innerText.slice(0,500)`))
		t.Fatalf("open /admin passkeys panel failed (url=%s): %v\nbody=%s", urlNow, err, errNow)
	}
	regCtx, cancelReg := context.WithTimeout(browser.Ctx, 15*time.Second)
	defer cancelReg()
	if err := chromedp.Do(regCtx,
		chromedp.WaitEnabled(chromedp.CSS(`#admin-passkey-add-btn`)),
		chromedp.SendKeys(chromedp.CSS(`#admin-passkey-name`), "E2E Virtual Key"),
		chromedp.Click(chromedp.CSS(`#admin-passkey-add-btn`)),
	); err != nil {
		hint, _ := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('admin-passkey-hint')?.innerText || ''`))
		errTxt, _ := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('admin-passkey-error')?.innerText || ''`))
		t.Fatalf("register passkey click failed (hint=%q err=%q): %v", hint, errTxt, err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "registered passkey visible in table", func() (bool, error) {
		txt, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('admin-passkeys-table')?.innerText || ''`))
		return strings.Contains(txt, "E2E Virtual Key"), err
	}); err != nil {
		t.Fatalf("passkey did not appear after registration: %v", err)
	}

	// 3. Rename passkey inline.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#admin-passkeys-table button[data-action="rename"]`)),
		chromedp.WaitVisible(chromedp.CSS(`.admin-passkey-rename-form input`)),
		chromedp.Clear(chromedp.CSS(`.admin-passkey-rename-form input`)),
		chromedp.SendKeys(chromedp.CSS(`.admin-passkey-rename-form input`), "Renamed Virtual Key"),
		chromedp.Click(chromedp.CSS(`.admin-passkey-rename-form button[type="submit"]`)),
	); err != nil {
		t.Fatalf("rename passkey: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "renamed passkey visible", func() (bool, error) {
		txt, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('admin-passkeys-table')?.innerText || ''`))
		return strings.Contains(txt, "Renamed Virtual Key"), err
	}); err != nil {
		t.Fatalf("passkey rename did not persist: %v", err)
	}

	// 4. Logout, then sign back in using Passkey button.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#logout-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#login-passkey-btn`)),
		chromedp.Click(chromedp.CSS(`#login-passkey-btn`)),
		chromedp.WaitVisible(chromedp.CSS(`#app-shell`)),
	); err != nil {
		t.Fatalf("passkey login failed: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "navigated to /photos after passkey login", func() (bool, error) {
		p, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`window.location.pathname`))
		return p == "/photos", err
	}); err != nil {
		t.Fatalf("expected /photos after passkey login: %v", err)
	}

	// 5. Return to /admin, verify usedAt is no longer "未使用", and delete the passkey.
	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#nav-admin`)),
		chromedp.WaitVisible(chromedp.CSS(`#admin-passkeys-table`)),
	); err != nil {
		t.Fatalf("return to /admin: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "passkey usedAt updated", func() (bool, error) {
		txt, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('admin-passkeys-table')?.innerText || ''`))
		return strings.Contains(txt, "Renamed Virtual Key") && !strings.Contains(txt, "未使用"), err
	}); err != nil {
		t.Fatalf("expected passkey usedAt populated: %v", err)
	}

	if err := chromedp.Do(browser.Ctx,
		chromedp.Click(chromedp.CSS(`#admin-passkeys-table button[data-action="delete"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#confirm-ok-btn`)),
		chromedp.Click(chromedp.CSS(`#confirm-ok-btn`)),
	); err != nil {
		t.Fatalf("delete passkey: %v", err)
	}
	if err := WaitUntil(browser.Ctx, 10*time.Second, "passkey list empty after delete", func() (bool, error) {
		txt, err := chromedp.Run(browser.Ctx, chromedp.Evaluate[string](`document.getElementById('admin-passkeys-message')?.innerText || ''`))
		return strings.Contains(txt, "尚未注册通行密钥"), err
	}); err != nil {
		t.Fatalf("passkey did not clear after delete: %v", err)
	}
}
