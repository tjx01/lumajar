package e2e

import (
	"image/color"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/config"
)

func TestFolderViewOpenAPIContract(t *testing.T) {
	extDir := filepath.Join(t.TempDir(), "legacy-photos")
	if err := os.MkdirAll(filepath.Join(extDir, "2024", "summer"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := NewTestEnv(t, TestEnvOptions{
		ModifyConfig: func(c *config.Config) {
			c.ExternalLibraries = []config.ExternalLibrary{{Name: "legacy", Path: extDir}}
		},
	})
	user := env.SeedUser("folder@example.com", "Folder User", "FolderPass123!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "FolderPass123!"); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	if err := os.WriteFile(filepath.Join(extDir, "2024", "summer", "sea.jpg"), MakeEXIFJPEG(t, 320, 240, color.RGBA{R: 20, G: 120, B: 220, A: 255}, "Canon", "R6", "2024:07:10 09:00:00"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.Config.StorageDir, "root.jpg"), MakeEXIFJPEG(t, 320, 240, color.RGBA{R: 220, G: 80, B: 40, A: 255}, "Sony", "A7", "2025:01:02 10:00:00"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Trigger scan via admin endpoint.
	resp, raw, err := ios.DoJSON(http.MethodPost, "/api/admin/scan", nil, nil)
	if err != nil || resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start scan failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	done := false
	for i := 0; i < 200; i++ {
		var s struct {
			Scan struct {
				Running bool `json:"running"`
			} `json:"scan"`
		}
		stResp, _, err := ios.DoJSON(http.MethodGet, "/api/admin/status", nil, &s)
		if err != nil || stResp.StatusCode != http.StatusOK {
			t.Fatalf("admin status failed: resp=%v err=%v", stResp, err)
		}
		if !s.Scan.Running {
			done = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !done {
		t.Fatal("scan did not finish in time")
	}

	// Validate unique-paths against OpenAPI spec (ios.DoJSON validates automatically).
	var paths []string
	upResp, upRaw, err := ios.DoJSON(http.MethodGet, "/api/view/folder/unique-paths", nil, &paths)
	if err != nil || upResp.StatusCode != http.StatusOK {
		t.Fatalf("unique-paths failed: resp=%v err=%v body=%s", upResp, err, string(upRaw))
	}
	if len(paths) != 2 || paths[0] != "." || paths[1] != "external/legacy/2024/summer" {
		t.Fatalf("unexpected unique paths: %v", paths)
	}

	// Validate GET /api/view/folder?path=... against OpenAPI AssetResponseDto[].
	for _, p := range paths {
		var items []map[string]any
		fResp, fRaw, err := ios.DoJSON(http.MethodGet, "/api/view/folder?path="+url.QueryEscape(p), nil, &items)
		if err != nil || fResp.StatusCode != http.StatusOK {
			t.Fatalf("folder %q failed: resp=%v err=%v body=%s", p, fResp, err, string(fRaw))
		}
		if len(items) != 1 {
			t.Fatalf("folder %q expected 1 item, got %d", p, len(items))
		}
	}
}
