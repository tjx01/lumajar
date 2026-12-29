package server

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
)

func seedRegularUser(t *testing.T, store *db.Store, email, password string) db.User {
	t.Helper()
	hash, err := HashPassword(password)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	u, err := store.CreateUser(context.Background(), email, "Member", hash, false)
	if err != nil {
		t.Fatalf("create member user: %v", err)
	}
	return u
}

func waitForScanFinish(t *testing.T, srv *Server, token string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/admin/status", "", nil, map[string]string{
			"Authorization": "Bearer " + token,
		})
		if rr.Code != http.StatusOK {
			t.Fatalf("GET /api/admin/status failed: %d %s", rr.Code, rr.Body.String())
		}
		status := decodeMap(t, rr)
		scan := status["scan"].(map[string]any)
		if running, _ := scan["running"].(bool); !running {
			return scan
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("timed out waiting for library scan to finish")
	return nil
}

func waitForThumbReady(t *testing.T, store *db.Store, thumbsDir, assetID, ownerID string) db.Asset {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a, _, _, err := store.GetAsset(context.Background(), assetID, ownerID)
		if err == nil && a.ThumbPath != "" && a.PreviewPath != "" &&
			fileExists(thumbsDir, a.ThumbPath) && fileExists(thumbsDir, a.PreviewPath) {
			return a
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for thumbnails on disk for asset %s", assetID)
	return db.Asset{}
}

func fileExists(baseDir, relPath string) bool {
	if relPath == "" {
		return false
	}
	fi, err := os.Stat(filepath.Join(baseDir, filepath.FromSlash(relPath)))
	return err == nil && !fi.IsDir()
}

func TestAdminAuthGuards(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "admin@example.com", "Pass1234!")
	seedRegularUser(t, store, "user@example.com", "Pass1234!")

	userTok := loginUser(t, srv, "user@example.com", "Pass1234!")
	adminTok := loginUser(t, srv, "admin@example.com", "Pass1234!")

	endpoints := [][2]string{
		{http.MethodGet, "/api/admin/status"},
		{http.MethodGet, "/api/admin/unknown-api"},
		{http.MethodPost, "/api/admin/scan"},
	}

	for _, ep := range endpoints {
		rrNoAuth := doJSON(t, srv.Handler(), ep[0], ep[1], "", nil, nil)
		if rrNoAuth.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without auth: got %d, want 401", ep[0], ep[1], rrNoAuth.Code)
		}
		rrUser := doJSON(t, srv.Handler(), ep[0], ep[1], "", nil, map[string]string{
			"Authorization": "Bearer " + userTok,
		})
		if rrUser.Code != http.StatusForbidden {
			t.Errorf("%s %s as non-admin: got %d, want 403", ep[0], ep[1], rrUser.Code)
		}
		rrAdmin := doJSON(t, srv.Handler(), ep[0], ep[1], "", nil, map[string]string{
			"Authorization": "Bearer " + adminTok,
		})
		if rrAdmin.Code != http.StatusOK && rrAdmin.Code != http.StatusAccepted {
			t.Errorf("%s %s as admin: got %d %s, want 200/202", ep[0], ep[1], rrAdmin.Code, rrAdmin.Body.String())
		}
	}
}

func TestAdminStatus(t *testing.T) {
	srv, store, cfg, now := newTestEnv(t, nil)
	admin := seedAdmin(t, store, "admin@example.com", "Pass1234!")
	tok := loginUser(t, srv, "admin@example.com", "Pass1234!")

	// Seed 1 image with thumbs, 1 image missing thumbs, 1 video missing thumbs, 1 soft-deleted image.
	mk := func(rel, typ, thumb, preview string, byteSeed byte, deleted bool) string {
		sum := sha1.Sum([]byte{byteSeed})
		a, _, err := store.CreateAsset(context.Background(), db.Asset{
			OwnerID:          admin.ID,
			Type:             typ,
			OriginalPath:     rel,
			OriginalFileName: filepath.Base(rel),
			Checksum:         sum[:],
			ThumbPath:        thumb,
			PreviewPath:      preview,
			FileCreatedAt:    "2026-12-01T10:00:00Z",
			FileModifiedAt:   "2026-12-01T10:00:00Z",
			LocalDateTime:    "2026-12-01T10:00:00Z",
			Visibility:       "timeline",
		}, db.AssetExif{})
		if err != nil {
			t.Fatalf("seed asset %s: %v", rel, err)
		}
		if deleted {
			if _, err := store.DeleteAssets(context.Background(), admin.ID, []string{a.ID}, false); err != nil {
				t.Fatalf("soft delete %s: %v", rel, err)
			}
		}
		return a.ID
	}
	mk("2026/12/ok.jpg", "IMAGE", "ok/ok_thumb.jpg", "ok/ok_preview.jpg", 1, false)
	mk("2026/12/no-thumb.jpg", "IMAGE", "", "", 2, false)
	mk("2026/12/clip.mp4", "VIDEO", "", "", 3, false)
	mk("2026/12/trashed.jpg", "IMAGE", "", "", 4, true)

	*now = now.Add(45 * time.Second)
	rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/admin/status", "", nil, map[string]string{
		"Authorization": "Bearer " + tok,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("status: got %d %s", rr.Code, rr.Body.String())
	}
	resp := decodeMap(t, rr)
	assertKeys(t, "adminStatus", resp, "version", "startedAt", "uptimeSeconds", "memory", "storageDir", "storage", "assets", "scan")

	if got := resp["version"].(string); got != "v4.0.1" {
		t.Errorf("version got %q, want v4.0.1", got)
	}
	if got := int(resp["uptimeSeconds"].(float64)); got != 45 {
		t.Errorf("uptimeSeconds got %d, want 45", got)
	}
	if got := resp["storageDir"].(string); got != cfg.StorageDir {
		t.Errorf("storageDir got %q, want %q", got, cfg.StorageDir)
	}

	mem := resp["memory"].(map[string]any)
	assertKeys(t, "memory", mem, "allocBytes", "sysBytes")

	assets := resp["assets"].(map[string]any)
	if got := int(assets["images"].(float64)); got != 2 {
		t.Errorf("images got %d, want 2", got)
	}
	if got := int(assets["videos"].(float64)); got != 1 {
		t.Errorf("videos got %d, want 1", got)
	}
	if got := int(assets["missingThumbs"].(float64)); got != 2 {
		t.Errorf("missingThumbs got %d, want 2", got)
	}
	if got := int(assets["trashed"].(float64)); got != 1 {
		t.Errorf("trashed got %d, want 1", got)
	}
	if got := int(assets["total"].(float64)); got != 3 {
		t.Errorf("total got %d, want 3", got)
	}

	scan := resp["scan"].(map[string]any)
	assertKeys(t, "scan", scan, "running", "startedAt", "finishedAt", "scannedFiles", "addedAssets", "queuedThumbs", "lastError")
}

func TestAdminUnknownAPI(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "admin@example.com", "Pass1234!")
	tok := loginUser(t, srv, "admin@example.com", "Pass1234!")

	// Missing log file returns 200 [].
	rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/admin/unknown-api", "", nil, map[string]string{
		"Authorization": "Bearer " + tok,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("missing log: got %d %s", rr.Code, rr.Body.String())
	}
	if got := strings.TrimSpace(rr.Body.String()); got != "[]" {
		t.Fatalf("missing log body: got %q, want []", got)
	}

	if err := os.MkdirAll(srv.logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := []string{
		`{"time":"2026-12-22T01:00:00Z","method":"GET","path":"/api/first"}`,
		`not-valid-json`,
		`{"time":"2026-12-22T01:01:00Z","method":"GET","path":"/api/socket.io/"}`,
		`{"time":"2026-12-22T01:02:00Z","method":"POST","path":"/api/second"}`,
		`{"time":"2026-12-22T01:03:00Z","method":"GET","path":"/api/socket.io/?EIO=4"}`,
		`{"time":"2026-12-22T01:04:00Z","method":"GET","path":"/api/third"}`,
	}
	if err := os.WriteFile(filepath.Join(srv.logsDir, "unknown-api.log"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Verify reverse chronological order and limit=2.
	rr = doJSON(t, srv.Handler(), http.MethodGet, "/api/admin/unknown-api?limit=2", "", nil, map[string]string{
		"Authorization": "Bearer " + tok,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("unknown-api limit=2: got %d %s", rr.Code, rr.Body.String())
	}
	var got []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0]["path"] != "/api/third" || got[1]["path"] != "/api/socket.io/?EIO=4" {
		t.Fatalf("unexpected limit=2 result: %v", got)
	}

	// Verify excludeSocketIO=true filters socket.io probes.
	rr = doJSON(t, srv.Handler(), http.MethodGet, "/api/admin/unknown-api?excludeSocketIO=true", "", nil, map[string]string{
		"Authorization": "Bearer " + tok,
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("unknown-api excludeSocketIO: got %d %s", rr.Code, rr.Body.String())
	}
	got = nil
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0]["path"] != "/api/third" || got[1]["path"] != "/api/second" || got[2]["path"] != "/api/first" {
		t.Fatalf("unexpected excludeSocketIO result: %v", got)
	}

	// Verify limit is capped at 500.
	var big strings.Builder
	for i := 0; i < 520; i++ {
		fmt.Fprintf(&big, `{"time":"2026-12-22T02:00:00Z","method":"GET","path":"/api/p/%d"}`+"\n", i)
	}
	if err := os.WriteFile(filepath.Join(srv.logsDir, "unknown-api.log"), []byte(big.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	rr = doJSON(t, srv.Handler(), http.MethodGet, "/api/admin/unknown-api?limit=999", "", nil, map[string]string{
		"Authorization": "Bearer " + tok,
	})
	got = nil
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 500 || got[0]["path"] != "/api/p/519" {
		t.Fatalf("expected 500 capped entries starting at 519, got len=%d first=%v", len(got), got[0])
	}
}

func TestAdminScan(t *testing.T) {
	srv, store, cfg, _ := newTestEnv(t, nil)
	admin := seedAdmin(t, store, "admin@example.com", "Pass1234!")
	tok := loginUser(t, srv, "admin@example.com", "Pass1234!")

	writeFile := func(rel string, data []byte) string {
		abs := filepath.Join(cfg.StorageDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return abs
	}

	// Ignored files: .tmp, hidden dir, dotfile, non-media text.
	writeFile(".tmp/upload-123.jpg", makeJPEGBytes(t, 40, 30))
	writeFile(".hidden/secret.jpg", makeJPEGBytes(t, 41, 30))
	writeFile("2026/05/.dotfile.jpg", makeJPEGBytes(t, 42, 30))
	writeFile("2026/05/notes.txt", []byte("not an image"))

	// Unindexed valid JPEG -> must be imported in place with forward-slash relative path.
	newJPEG := makeJPEGBytes(t, 80, 60)
	newAbs := writeFile("2026/05/new.jpg", newJPEG)

	// Existing asset with intact thumb & preview -> must NOT be re-queued.
	okJPEG := makeJPEGBytes(t, 64, 48)
	writeFile("2026/06/existing_ok.jpg", okJPEG)
	okSum := sha1.Sum(okJPEG)
	thumbRel := "ok/existing_ok_thumb.jpg"
	previewRel := "ok/existing_ok_preview.jpg"
	for _, rel := range []string{thumbRel, previewRel} {
		p := filepath.Join(cfg.ThumbsDir(), filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("thumb"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := store.CreateAsset(context.Background(), db.Asset{
		OwnerID:          admin.ID,
		Type:             "IMAGE",
		OriginalPath:     "2026/06/existing_ok.jpg",
		OriginalFileName: "existing_ok.jpg",
		Checksum:         okSum[:],
		ThumbPath:        thumbRel,
		PreviewPath:      previewRel,
		FileCreatedAt:    "2026-06-01T00:00:00Z",
		FileModifiedAt:   "2026-06-01T00:00:00Z",
		LocalDateTime:    "2026-06-01T00:00:00Z",
		Visibility:       "timeline",
	}, db.AssetExif{}); err != nil {
		t.Fatal(err)
	}

	// Existing asset whose thumb/preview files are missing on disk -> must be re-queued and regenerated.
	missingJPEG := makeJPEGBytes(t, 70, 50)
	writeFile("2026/06/existing_missing.jpg", missingJPEG)
	missingSum := sha1.Sum(missingJPEG)
	missingAsset, _, err := store.CreateAsset(context.Background(), db.Asset{
		OwnerID:          admin.ID,
		Type:             "IMAGE",
		OriginalPath:     "2026/06/existing_missing.jpg",
		OriginalFileName: "existing_missing.jpg",
		Checksum:         missingSum[:],
		ThumbPath:        "ms/missing_thumb.jpg",
		PreviewPath:      "ms/missing_preview.jpg",
		FileCreatedAt:    "2026-06-02T00:00:00Z",
		FileModifiedAt:   "2026-06-02T00:00:00Z",
		LocalDateTime:    "2026-06-02T00:00:00Z",
		Visibility:       "timeline",
	}, db.AssetExif{})
	if err != nil {
		t.Fatal(err)
	}

	// Copy of a soft-deleted asset at a NEW path -> full-table checksum lookup must skip without resurrecting.
	delJPEG := makeJPEGBytes(t, 55, 45)
	delSum := sha1.Sum(delJPEG)
	delAsset, _, err := store.CreateAsset(context.Background(), db.Asset{
		OwnerID:          admin.ID,
		Type:             "IMAGE",
		OriginalPath:     "2026/07/old_deleted.jpg",
		OriginalFileName: "old_deleted.jpg",
		Checksum:         delSum[:],
		FileCreatedAt:    "2026-07-01T00:00:00Z",
		FileModifiedAt:   "2026-07-01T00:00:00Z",
		LocalDateTime:    "2026-07-01T00:00:00Z",
		Visibility:       "timeline",
	}, db.AssetExif{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeleteAssets(context.Background(), admin.ID, []string{delAsset.ID}, false); err != nil {
		t.Fatal(err)
	}
	writeFile("2026/07/soft_deleted_copy.jpg", delJPEG)

	// Optional symlink check (skipped if Windows account lacks symlink privilege).
	outside := filepath.Join(t.TempDir(), "outside.jpg")
	if err := os.WriteFile(outside, makeJPEGBytes(t, 90, 70), 0o644); err == nil {
		_ = os.Symlink(outside, filepath.Join(cfg.StorageDir, "link.jpg"))
	}

	rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/admin/scan", "", nil, map[string]string{
		"Authorization": "Bearer " + tok,
	})
	if rr.Code != http.StatusAccepted {
		t.Fatalf("POST /api/admin/scan: got %d %s, want 202", rr.Code, rr.Body.String())
	}

	scan := waitForScanFinish(t, srv, tok)
	if lastErr, _ := scan["lastError"].(string); lastErr != "" {
		t.Fatalf("scan reported error: %s", lastErr)
	}
	if got := int(scan["addedAssets"].(float64)); got != 1 {
		t.Fatalf("addedAssets got %d, want 1 (scan=%v)", got, scan)
	}
	if got := int(scan["queuedThumbs"].(float64)); got != 2 {
		t.Fatalf("queuedThumbs got %d, want 2 (1 new + 1 missing thumb) (scan=%v)", got, scan)
	}

	// Verify the new asset was inserted in place with forward-slash relative path and positive sync_seq.
	newSum := sha1.Sum(newJPEG)
	imported, err := store.GetAssetByChecksum(context.Background(), newSum[:])
	if err != nil {
		t.Fatalf("expected imported asset in DB: %v", err)
	}
	if imported.OriginalPath != "2026/05/new.jpg" {
		t.Fatalf("original_path got %q, want 2026/05/new.jpg", imported.OriginalPath)
	}
	if imported.SyncSeq <= delAsset.SyncSeq {
		t.Fatalf("expected sync_seq to advance past %d, got %d", delAsset.SyncSeq, imported.SyncSeq)
	}
	if _, err := os.Stat(newAbs); err != nil {
		t.Fatalf("original file should remain in place: %v", err)
	}

	// Verify both the new asset and the previously-missing asset got thumbnails written to disk.
	waitForThumbReady(t, store, cfg.ThumbsDir(), imported.ID, admin.ID)
	waitForThumbReady(t, store, cfg.ThumbsDir(), missingAsset.ID, admin.ID)

	// Verify the soft-deleted asset remains soft-deleted.
	stillDel, _, _, err := store.GetAsset(context.Background(), delAsset.ID, admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stillDel.DeletedAt == "" {
		t.Fatal("soft-deleted asset must not be resurrected by scan")
	}
}

func TestAdminScanConflict(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Config{
		Listen:             ":0",
		DataDir:            filepath.Join(tmp, "data"),
		StorageDir:         filepath.Join(tmp, "library"),
		FFmpegPath:         "mock-ffmpeg",
		ServerVersion:      "4.0.1",
		ServerFeatureLevel: 1,
		TrustedProxies:     []string{"127.0.0.1", "::1"},
	}
	if err := os.MkdirAll(cfg.StorageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	blockerStarted := make(chan struct{})
	blockerRelease := make(chan struct{})
	srv, err := New(cfg, store, Options{
		LogsDir:      filepath.Join(tmp, "logs"),
		MediaWorkers: 1,
		FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
			select {
			case <-blockerStarted:
			default:
				close(blockerStarted)
			}
			<-blockerRelease
			return os.ErrInvalid
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)

	seedAdmin(t, store, "admin@example.com", "Pass1234!")
	tok := loginUser(t, srv, "admin@example.com", "Pass1234!")

	// Seed 260 dummy videos so queue capacity (256) fills and scan blocks in EnqueueBlocking.
	for i := 0; i < 260; i++ {
		name := fmt.Sprintf("v_%03d.mp4", i)
		p := filepath.Join(cfg.StorageDir, name)
		if err := os.WriteFile(p, []byte(fmt.Sprintf("video-%d", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	rr1 := doJSON(t, srv.Handler(), http.MethodPost, "/api/admin/scan", "", nil, map[string]string{
		"Authorization": "Bearer " + tok,
	})
	if rr1.Code != http.StatusAccepted {
		t.Fatalf("first scan: got %d %s, want 202", rr1.Code, rr1.Body.String())
	}

	<-blockerStarted
	// Second scan while first is still running must return 409 Conflict.
	rr2 := doJSON(t, srv.Handler(), http.MethodPost, "/api/admin/scan", "", nil, map[string]string{
		"Authorization": "Bearer " + tok,
	})
	if rr2.Code != http.StatusConflict {
		t.Fatalf("concurrent scan: got %d %s, want 409", rr2.Code, rr2.Body.String())
	}

	close(blockerRelease)
	scan := waitForScanFinish(t, srv, tok)
	if got := int(scan["addedAssets"].(float64)); got != 260 {
		t.Fatalf("addedAssets got %d, want 260", got)
	}
	if got := int(scan["queuedThumbs"].(float64)); got != 260 {
		t.Fatalf("queuedThumbs got %d, want 260 (no dropped jobs)", got)
	}
}
