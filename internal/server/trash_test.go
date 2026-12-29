package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/config"
)

func TestTrashDaysConfigParsing(t *testing.T) {
	tmp := t.TempDir()

	// Omitted trash_days defaults to 30.
	omitted := filepath.Join(tmp, "omitted.json")
	if err := os.WriteFile(omitted, []byte(`{"listen":":2283"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(omitted, false)
	if err != nil || cfg.TrashDays != 30 {
		t.Fatalf("omitted trash_days expected 30, got %d (err=%v)", cfg.TrashDays, err)
	}

	// Explicit 0 disables auto-cleanup.
	zero := filepath.Join(tmp, "zero.json")
	if err := os.WriteFile(zero, []byte(`{"trash_days":0}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load(zero, false)
	if err != nil || cfg.TrashDays != 0 {
		t.Fatalf("explicit trash_days=0 expected 0, got %d (err=%v)", cfg.TrashDays, err)
	}

	// Custom positive value.
	custom := filepath.Join(tmp, "custom.json")
	if err := os.WriteFile(custom, []byte(`{"trash_days":14}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load(custom, false)
	if err != nil || cfg.TrashDays != 14 {
		t.Fatalf("explicit trash_days=14 expected 14, got %d (err=%v)", cfg.TrashDays, err)
	}

	// Negative value fails validation.
	neg := filepath.Join(tmp, "neg.json")
	if err := os.WriteFile(neg, []byte(`{"trash_days":-1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(neg, false); err == nil {
		t.Fatalf("expected error for negative trash_days")
	}
}

func TestTrashLifecycleIsolationAndRestore(t *testing.T) {
	srv, store, cfg, now := newTestEnv(t, func(c *config.Config) {
		c.TrashDays = 30
	})
	alice := seedAdmin(t, store, "trash-a@example.com", "Pass1234!")
	bob := seedAdmin(t, store, "trash-b@example.com", "Pass1234!")
	aliceTok := loginUser(t, srv, alice.Email, "Pass1234!")
	bobTok := loginUser(t, srv, bob.Email, "Pass1234!")
	aliceAuth := map[string]string{"Authorization": "Bearer " + aliceTok}
	bobAuth := map[string]string{"Authorization": "Bearer " + bobTok}

	// Config endpoints reflect trash_days=30 and trash=true.
	uc := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/config", "", nil, aliceAuth))
	trashCfg := uc["trash"].(map[string]any)
	if trashCfg["enabled"] != true || trashCfg["days"] != float64(30) {
		t.Fatalf("unexpected /api/config trash: %v", trashCfg)
	}
	sc := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/server/config", "", nil, nil))
	if sc["trashDays"] != float64(30) {
		t.Fatalf("unexpected /api/server/config trashDays: %v", sc["trashDays"])
	}
	sf := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/server/features", "", nil, nil))
	if sf["trash"] != true {
		t.Fatalf("unexpected /api/server/features trash: %v", sf["trash"])
	}

	// Upload 3 assets for Alice (one archived) and 1 for Bob.
	upTimeline := uploadMultipart(t, srv.Handler(), aliceTok, "tl.jpg", makeJPEGBytes(t, 200, 150), map[string]string{
		"fileCreatedAt":  "2026-06-01T10:00:00Z",
		"fileModifiedAt": "2026-06-01T10:00:00Z",
	}, nil)
	upArchive := uploadMultipart(t, srv.Handler(), aliceTok, "ar.jpg", makeJPEGBytes(t, 210, 150), map[string]string{
		"fileCreatedAt":  "2026-06-02T10:00:00Z",
		"fileModifiedAt": "2026-06-02T10:00:00Z",
		"visibility":     "archive",
	}, nil)
	hardBytes := makeJPEGBytes(t, 220, 150)
	upTomb := uploadMultipart(t, srv.Handler(), aliceTok, "tomb.jpg", hardBytes, map[string]string{
		"fileCreatedAt":  "2026-06-03T10:00:00Z",
		"fileModifiedAt": "2026-06-03T10:00:00Z",
	}, nil)
	upBob := uploadMultipart(t, srv.Handler(), bobTok, "bob.jpg", makeJPEGBytes(t, 230, 150), map[string]string{
		"fileCreatedAt":  "2026-06-04T10:00:00Z",
		"fileModifiedAt": "2026-06-04T10:00:00Z",
	}, nil)
	idTL := decodeMap(t, upTimeline)["id"].(string)
	idAr := decodeMap(t, upArchive)["id"].(string)
	idTomb := decodeMap(t, upTomb)["id"].(string)
	idBob := decodeMap(t, upBob)["id"].(string)
	srv.Close()

	// Soft delete Alice's timeline+archive & Bob's asset; force delete Alice's tomb asset.
	doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{idTL, idAr}, "force": false}, aliceAuth)
	doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{idTomb}, "force": true}, aliceAuth)
	doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{idBob}, "force": false}, bobAuth)

	// Record tombstone sync_seq so we can verify soft/force delete on a tombstone is a safe no-op.
	var tombSeqBefore int64
	if err := store.DB().QueryRow(`SELECT sync_seq FROM assets WHERE id = ?`, idTomb).Scan(&tombSeqBefore); err != nil {
		t.Fatal(err)
	}
	doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{idTomb}, "force": false}, aliceAuth)
	var tombSeqAfter int64
	if err := store.DB().QueryRow(`SELECT sync_seq FROM assets WHERE id = ?`, idTomb).Scan(&tombSeqAfter); err != nil {
		t.Fatal(err)
	}
	if tombSeqAfter != tombSeqBefore {
		t.Fatalf("soft-deleting a tombstone must be a no-op: seq %d -> %d", tombSeqBefore, tombSeqAfter)
	}

	// Admin counts and /api/assets/statistics?isTrashed=true must exclude Tombstone (Alice has 2 trashed, Bob has 1 = 3 total).
	adminStatus := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/admin/status", "", nil, aliceAuth))
	counts := adminStatus["assets"].(map[string]any)
	if counts["trashed"] != float64(3) || counts["total"] != float64(0) {
		t.Fatalf("expected trashed=3 total=0 (excluding tombstone), got %v", counts)
	}
	stats := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/statistics?isTrashed=true", "", nil, aliceAuth))
	if stats["total"] != float64(2) || stats["images"] != float64(2) {
		t.Fatalf("expected Alice trashed stats total=2, got %v", stats)
	}

	// Timeline trash buckets include both timeline AND archive trashed assets, and exclude Tombstone.
	bucketsRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/buckets?isTrashed=true", "", nil, aliceAuth)
	if bucketsRR.Code != http.StatusOK {
		t.Fatalf("trash buckets status %d: %s", bucketsRR.Code, bucketsRR.Body.String())
	}
	var buckets []map[string]any
	if err := json.Unmarshal(bucketsRR.Body.Bytes(), &buckets); err != nil {
		t.Fatal(err)
	}
	if len(buckets) != 1 || buckets[0]["count"] != float64(2) {
		t.Fatalf("expected 1 trash bucket with count=2 (including archive), got %v", buckets)
	}
	tb := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/bucket?isTrashed=true&timeBucket="+buckets[0]["timeBucket"].(string), "", nil, aliceAuth))
	ids := tb["id"].([]any)
	if len(ids) != 2 || tb["isTrashed"].([]any)[0] != true || tb["isTrashed"].([]any)[1] != true {
		t.Fatalf("unexpected trash bucket items: %v", tb)
	}

	// Selective restore ignores Tombstone and Bob's asset, restores only idTL.
	badRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/trash/restore/assets", "", map[string]any{}, aliceAuth)
	if badRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when ids omitted, got %d", badRR.Code)
	}
	resSel := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/trash/restore/assets", "", map[string]any{
		"ids": []string{idTL, idTomb, idBob},
	}, aliceAuth))
	if resSel["count"] != float64(1) {
		t.Fatalf("expected selective restore count=1, got %v", resSel)
	}

	// Restore all remaining trashed assets for Alice (only idAr).
	resAll := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/trash/restore", "", nil, aliceAuth))
	if resAll["count"] != float64(1) {
		t.Fatalf("expected restore-all count=1, got %v", resAll)
	}

	// Bob's trashed asset is untouched.
	bobStats := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/statistics?isTrashed=true", "", nil, bobAuth))
	if bobStats["total"] != float64(1) {
		t.Fatalf("expected Bob trashed asset untouched, got %v", bobStats)
	}

	// Soft delete idTL again, empty Alice's trash -> removes file, releases SHA-1 for re-upload.
	var tlPath string
	if err := store.DB().QueryRow(`SELECT original_path FROM assets WHERE id = ?`, idTL).Scan(&tlPath); err != nil {
		t.Fatal(err)
	}
	doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{idTL}, "force": false}, aliceAuth)
	emptyRes := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/trash/empty", "", nil, aliceAuth))
	if emptyRes["count"] != float64(1) {
		t.Fatalf("expected empty trash count=1, got %v", emptyRes)
	}
	if _, err := os.Stat(filepath.Join(cfg.StorageDir, filepath.FromSlash(tlPath))); !os.IsNotExist(err) {
		t.Fatalf("empty trash must delete original file: %v", err)
	}
	// Verify Bob's trashed asset is still present.
	bobStatsAfter := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/statistics?isTrashed=true", "", nil, bobAuth))
	if bobStatsAfter["total"] != float64(1) {
		t.Fatalf("empty trash must not touch Bob's trash: %v", bobStatsAfter)
	}
	_ = now
}

func TestTrashAutoCleanupRespectsClockAndZero(t *testing.T) {
	// 1. trash_days=30 purges only assets older than 30 days.
	srv, store, cfg, now := newTestEnv(t, func(c *config.Config) {
		c.TrashDays = 30
	})
	user := seedAdmin(t, store, "expire@example.com", "Pass1234!")
	tok := loginUser(t, srv, user.Email, "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	up := uploadMultipart(t, srv.Handler(), tok, "old.jpg", makeJPEGBytes(t, 180, 180), map[string]string{
		"fileCreatedAt":  "2026-01-01T10:00:00Z",
		"fileModifiedAt": "2026-01-01T10:00:00Z",
	}, nil)
	id := decodeMap(t, up)["id"].(string)
	// Stop background thumbnail worker before testing file deletion on Windows.
	srv.Close()
	var origPath string
	if err := store.DB().QueryRow(`SELECT original_path FROM assets WHERE id = ?`, id).Scan(&origPath); err != nil {
		t.Fatal(err)
	}

	// Soft-delete at t=0.
	doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{id}, "force": false}, auth)

	// At t=29 days: must remain in Trash.
	*now = now.Add(29 * 24 * time.Hour)
	if n, err := srv.library.PurgeExpiredTrash(context.Background()); err != nil || n != 0 {
		t.Fatalf("at 29d expected 0 purged, got %d (err=%v)", n, err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StorageDir, filepath.FromSlash(origPath))); err != nil {
		t.Fatalf("file should still exist at 29d: %v", err)
	}

	// At t=30d + 1s: purged into Tombstone and file removed.
	*now = now.Add(24*time.Hour + time.Second)
	if n, err := srv.library.PurgeExpiredTrash(context.Background()); err != nil || n != 1 {
		t.Fatalf("at 30d+1s expected 1 purged, got %d (err=%v)", n, err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StorageDir, filepath.FromSlash(origPath))); !os.IsNotExist(err) {
		t.Fatalf("file should be removed after expiration: %v", err)
	}
	var dbPath string
	if err := store.DB().QueryRow(`SELECT original_path FROM assets WHERE id = ?`, id).Scan(&dbPath); err != nil {
		t.Fatal(err)
	}
	if dbPath != "" {
		t.Fatalf("expected original_path cleared for tombstone, got %q", dbPath)
	}
	srv.Close()

	// 2. trash_days=0 disables automatic cleanup even after 365 days.
	srv0, store0, _, now0 := newTestEnv(t, func(c *config.Config) {
		c.TrashDays = 0
	})
	defer srv0.Close()
	user0 := seedAdmin(t, store0, "keep@example.com", "Pass1234!")
	tok0 := loginUser(t, srv0, user0.Email, "Pass1234!")
	auth0 := map[string]string{"Authorization": "Bearer " + tok0}

	up0 := uploadMultipart(t, srv0.Handler(), tok0, "keep.jpg", makeJPEGBytes(t, 180, 180), map[string]string{
		"fileCreatedAt":  "2026-01-01T10:00:00Z",
		"fileModifiedAt": "2026-01-01T10:00:00Z",
	}, nil)
	id0 := decodeMap(t, up0)["id"].(string)
	doJSON(t, srv0.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{id0}, "force": false}, auth0)

	*now0 = now0.Add(365 * 24 * time.Hour)
	if n, err := srv0.library.PurgeExpiredTrash(context.Background()); err != nil || n != 0 {
		t.Fatalf("trash_days=0 must purge nothing, got %d (err=%v)", n, err)
	}
	stats0 := decodeMap(t, doJSON(t, srv0.Handler(), http.MethodGet, "/api/assets/statistics?isTrashed=true", "", nil, auth0))
	if stats0["total"] != float64(1) {
		t.Fatalf("expected trashed asset kept when trash_days=0, got %v", stats0)
	}
}

func TestGetAssetADR0002Tombstone404(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	alice := seedAdmin(t, store, "adr2@example.com", "Pass1234!")
	tok := loginUser(t, srv, alice.Email, "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	up := uploadMultipart(t, srv.Handler(), tok, "adr2.jpg", makeJPEGBytes(t, 120, 90), map[string]string{
		"fileCreatedAt":  "2026-06-10T10:00:00Z",
		"fileModifiedAt": "2026-06-10T10:00:00Z",
	}, nil)
	if up.Code != http.StatusCreated {
		t.Fatalf("upload status %d: %s", up.Code, up.Body.String())
	}
	id := decodeMap(t, up)["id"].(string)
	srv.Close()

	// Active Asset -> 200 OK.
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id, "", nil, auth); rr.Code != http.StatusOK {
		t.Fatalf("GET active asset expected 200, got %d: %s", rr.Code, rr.Body.String())
	}

	// Soft-deleted Trashed Asset -> 200 OK with isTrashed=true.
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{id}, "force": false}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("soft delete expected 204, got %d", rr.Code)
	}
	trashedRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id, "", nil, auth)
	if trashedRR.Code != http.StatusOK || decodeMap(t, trashedRR)["isTrashed"] != true {
		t.Fatalf("GET trashed asset expected 200 with isTrashed=true, got %d: %s", trashedRR.Code, trashedRR.Body.String())
	}

	// Permanently purged Tombstone -> 404 Not Found on metadata, thumbnail, and original.
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{id}, "force": true}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("force delete expected 204, got %d", rr.Code)
	}
	for _, path := range []string{
		"/api/assets/" + id,
		"/api/assets/" + id + "/thumbnail",
		"/api/assets/" + id + "/original",
	} {
		rr := doJSON(t, srv.Handler(), http.MethodGet, path, "", nil, auth)
		if rr.Code != http.StatusNotFound {
			t.Errorf("GET %s on Tombstone expected 404, got %d: %s", path, rr.Code, rr.Body.String())
		}
	}
}
