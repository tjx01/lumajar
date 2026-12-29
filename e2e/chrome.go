//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// Browser wraps an isolated headless, muted Chrome/Edge instance scoped to one test.
type Browser struct {
	Ctx      context.Context
	ExecPath string
	UserDir  string

	mu              sync.Mutex
	logs            []string
	exceptions      []string
	consoleErrors   []string
	allowExceptions bool
}

// FindBrowserExecutable locates Chrome or Edge on the host machine.
func FindBrowserExecutable() (string, error) {
	if envBin := strings.TrimSpace(os.Getenv("CHROME_PATH")); envBin != "" {
		if _, err := os.Stat(envBin); err == nil {
			return envBin, nil
		}
	}
	candidates := []string{
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
		`/usr/bin/google-chrome`,
		`/usr/bin/chromium`,
		`/usr/bin/chromium-browser`,
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	for _, bin := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "msedge"} {
		if p, err := exec.LookPath(bin); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("no Chrome or Edge executable found")
}

// StartBrowser launches an isolated headless, muted browser instance using a per-test temp profile.
func StartBrowser(t *testing.T) *Browser {
	t.Helper()

	execPath, err := FindBrowserExecutable()
	if err != nil {
		t.Fatalf("find browser: %v", err)
	}
	userDataDir := t.TempDir()

	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(execPath),
		chromedp.UserDataDir(userDataDir),
		chromedp.Flag("headless", "new"),
		chromedp.Flag("mute-audio", true),
		chromedp.Flag("no-first-run", true),
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("no-sandbox", true),
		chromedp.Flag("disable-extensions", true),
		chromedp.Flag("disable-background-networking", true),
		chromedp.Flag("disable-default-apps", true),
		chromedp.Flag("disable-sync", true),
		chromedp.Flag("disable-dev-shm-usage", true),
		chromedp.WindowSize(1280, 900),
	)

	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	ctx, cancelCtx := chromedp.NewContext(allocCtx)
	timeoutCtx, cancelTimeout := context.WithTimeout(ctx, 2*time.Minute)

	b := &Browser{
		Ctx:      timeoutCtx,
		ExecPath: execPath,
		UserDir:  userDataDir,
	}

	messages := chromedp.Console(timeoutCtx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for m, err := range messages {
			if err != nil {
				return
			}
			switch m.Type {
			case chromedp.ConsoleException:
				b.appendException(fmt.Sprintf("[console.exception] %s", m.Text))
			case chromedp.ConsoleError:
				b.appendConsoleError(fmt.Sprintf("[console.error] %s", m.Text))
			case chromedp.ConsoleWarning:
				b.appendLog(fmt.Sprintf("[console.warning] %s", m.Text))
			}
		}
	}()

	t.Cleanup(func() {
		cancelTimeout()
		<-done
		cancelCtx()
		cancelAlloc()

		if ex := b.Exceptions(); len(ex) > 0 && !b.isExceptionsAllowed() {
			t.Errorf("unexpected uncaught browser JS exception(s) (%d):\n%s", len(ex), strings.Join(ex, "\n"))
		}
		if t.Failed() {
			logs := b.Logs()
			if len(logs) > 0 {
				t.Logf("browser console/exception logs (%d):\n%s", len(logs), strings.Join(logs, "\n"))
			}
		}
	})
	return b
}

func (b *Browser) appendLog(entry string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logs = append(b.logs, entry)
}

func (b *Browser) appendException(entry string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logs = append(b.logs, entry)
	b.exceptions = append(b.exceptions, entry)
}

func (b *Browser) appendConsoleError(entry string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logs = append(b.logs, entry)
	b.consoleErrors = append(b.consoleErrors, entry)
}

func (b *Browser) isExceptionsAllowed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.allowExceptions
}

func (b *Browser) Logs() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.logs))
	copy(out, b.logs)
	return out
}

func (b *Browser) Exceptions() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.exceptions))
	copy(out, b.exceptions)
	return out
}

func (b *Browser) ConsoleErrors() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.consoleErrors))
	copy(out, b.consoleErrors)
	return out
}

// ResetConsoleErrors clears accumulated console.error entries (e.g. expected pre-login 401 probe).
func (b *Browser) ResetConsoleErrors() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.consoleErrors = nil
}

// AssertClean verifies that no uncaught JS exceptions or console.error entries occurred so far.
func (b *Browser) AssertClean(t *testing.T) {
	t.Helper()
	if ex := b.Exceptions(); len(ex) > 0 {
		t.Fatalf("unexpected browser JS exceptions (%d):\n%s", len(ex), strings.Join(ex, "\n"))
	}
	if errs := b.ConsoleErrors(); len(errs) > 0 {
		t.Fatalf("unexpected browser console.error (%d):\n%s", len(errs), strings.Join(errs, "\n"))
	}
}

// WaitUntil polls fn until it returns true or timeout expires.
func WaitUntil(ctx context.Context, timeout time.Duration, desc string, fn func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		ok, err := fn()
		if err == nil && ok {
			return nil
		}
		if err != nil {
			lastErr = err
		}
		if time.Now().After(deadline) {
			if lastErr != nil {
				return fmt.Errorf("timed out waiting for %s: %w", desc, lastErr)
			}
			return fmt.Errorf("timed out waiting for %s", desc)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("context canceled waiting for %s: %w", desc, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}
