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

	mu   sync.Mutex
	logs []string
}

// FindBrowserExecutable locates Chrome or Edge on the host machine.
func FindBrowserExecutable() (string, error) {
	candidates := []string{
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	for _, bin := range []string{"google-chrome", "chromium", "msedge"} {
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
			if m.Type == chromedp.ConsoleError || m.Type == chromedp.ConsoleWarning || m.Type == chromedp.ConsoleException {
				b.appendLog(fmt.Sprintf("[console.%s] %s", m.Type, m.Text))
			}
		}
	}()

	t.Cleanup(func() {
		if t.Failed() {
			logs := b.Logs()
			if len(logs) > 0 {
				t.Logf("browser console/exception logs (%d):\n%s", len(logs), strings.Join(logs, "\n"))
			}
		}
		cancelTimeout()
		<-done
		cancelCtx()
		cancelAlloc()
	})
	return b
}

func (b *Browser) appendLog(entry string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logs = append(b.logs, entry)
}

func (b *Browser) Logs() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.logs))
	copy(out, b.logs)
	return out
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
