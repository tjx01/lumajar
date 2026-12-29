package library

import (
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
)

func makeUniqueJPEG(t *testing.T, w, h int, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: r + uint8(x%20), G: g + uint8(y%20), B: b, A: 255})
		}
	}
	tmp := filepath.Join(t.TempDir(), "u.jpg")
	out, err := os.Create(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(out, img, &jpeg.Options{Quality: 85}); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	_ = out.Close()
	data, err := os.ReadFile(tmp)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestExternalLibraryScanReadOnlyAndReconcile(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	extDir := filepath.Join(t.TempDir(), "ext-photos")
	if err := os.MkdirAll(filepath.Join(extDir, "2026", "06"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fx.storageDir, "2026", "06"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Same relative path in managed and external libraries must not collide.
	managedSame := filepath.Join(fx.storageDir, "2026", "06", "same.jpg")
	extSame := filepath.Join(extDir, "2026", "06", "same.jpg")
	if err := os.WriteFile(managedSame, makeUniqueJPEG(t, 120, 80, 10, 100, 200), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extSame, makeUniqueJPEG(t, 120, 80, 200, 50, 20), 0o644); err != nil {
		t.Fatal(err)
	}

	// Cross-library Live Photo pairing guard: image in managed, .MOV with same rel path & stem in external.
	managedLiveImg := filepath.Join(fx.storageDir, "2026", "06", "CROSS.jpg")
	extCrossMov := filepath.Join(extDir, "2026", "06", "CROSS.MOV")
	if err := os.WriteFile(managedLiveImg, makeUniqueJPEG(t, 100, 100, 50, 60, 70), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extCrossMov, makeTestMOV(1000, 1200), 0o644); err != nil {
		t.Fatal(err)
	}

	// Valid in-library Live Photo pairs inside external library (for one-sided deletion tests).
	extPairAImg := filepath.Join(extDir, "2026", "06", "PAIR_A.jpg")
	extPairAMov := filepath.Join(extDir, "2026", "06", "PAIR_A.MOV")
	extPairBImg := filepath.Join(extDir, "2026", "06", "PAIR_B.jpg")
	extPairBMov := filepath.Join(extDir, "2026", "06", "PAIR_B.MOV")
	if err := os.WriteFile(extPairAImg, makeUniqueJPEG(t, 100, 100, 80, 90, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	movA := makeTestMOV(1000, 1300)
	if err := os.WriteFile(extPairAMov, movA, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extPairBImg, makeUniqueJPEG(t, 100, 100, 110, 120, 130), 0o644); err != nil {
		t.Fatal(err)
	}
	movB := makeTestMOV(1000, 1400)
	if err := os.WriteFile(extPairBMov, movB, 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var events []Event
	lib := New(fx.store, Options{
		StorageDir:        fx.storageDir,
		ExternalLibraries: []config.ExternalLibrary{{Name: "old-photos", Path: extDir}},
		ThumbsDir:         fx.thumbsDir,
		TrashDays:         30,
		Now:               func() time.Time { return fx.now },
		OnEvent: func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	defer lib.Close()

	if err := lib.Scan(ctx, fx.alice.ID, nil); err != nil {
		t.Fatalf("initial scan failed: %v", err)
	}

	entries, err := fx.store.ListAssetsForScan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	managedEntry, ok1 := entries[db.ScanAssetKey{ExternalLibrary: "", OriginalPath: "2026/06/same.jpg"}]
	extEntry, ok2 := entries[db.ScanAssetKey{ExternalLibrary: "old-photos", OriginalPath: "2026/06/same.jpg"}]
	if !ok1 || !ok2 || managedEntry.ID == extEntry.ID {
		t.Fatalf("expected distinct entries for same rel path: managed=%v ext=%v", ok1, ok2)
	}

	// Cross-library Live Photo must NOT pair.
	crossImg := entries[db.ScanAssetKey{ExternalLibrary: "", OriginalPath: "2026/06/CROSS.jpg"}]
	crossMov := entries[db.ScanAssetKey{ExternalLibrary: "old-photos", OriginalPath: "2026/06/CROSS.MOV"}]
	if crossImg.LivePhotoVideoID != "" || crossMov.Visibility != "timeline" {
		t.Fatalf("cross-library live photo must not pair: img.live=%q mov.vis=%q", crossImg.LivePhotoVideoID, crossMov.Visibility)
	}

	// In-library Live Photo pairs must succeed.
	pairAImg := entries[db.ScanAssetKey{ExternalLibrary: "old-photos", OriginalPath: "2026/06/PAIR_A.jpg"}]
	pairAMov := entries[db.ScanAssetKey{ExternalLibrary: "old-photos", OriginalPath: "2026/06/PAIR_A.MOV"}]
	pairBImg := entries[db.ScanAssetKey{ExternalLibrary: "old-photos", OriginalPath: "2026/06/PAIR_B.jpg"}]
	pairBMov := entries[db.ScanAssetKey{ExternalLibrary: "old-photos", OriginalPath: "2026/06/PAIR_B.MOV"}]
	if pairAImg.LivePhotoVideoID != pairAMov.ID || pairAMov.Visibility != "hidden" {
		t.Fatalf("expected PAIR_A paired: img.live=%q mov.id=%q mov.vis=%q", pairAImg.LivePhotoVideoID, pairAMov.ID, pairAMov.Visibility)
	}
	if pairBImg.LivePhotoVideoID != pairBMov.ID || pairBMov.Visibility != "hidden" {
		t.Fatalf("expected PAIR_B paired: img.live=%q mov.id=%q mov.vis=%q", pairBImg.LivePhotoVideoID, pairBMov.ID, pairBMov.Visibility)
	}

	// Strict read-only delete guard: mixed batch (managed + external) must reject atomically.
	if _, err := lib.DeleteAssets(ctx, fx.alice.ID, []string{managedEntry.ID, extEntry.ID}, false); err == nil {
		t.Fatal("expected error deleting external asset")
	}
	if _, _, _, err := fx.store.GetAsset(ctx, managedEntry.ID, fx.alice.ID); err != nil {
		t.Fatalf("managed asset should not be deleted when batch rejected: %v", err)
	}
	if _, err := os.Stat(extSame); err != nil {
		t.Fatalf("external file must remain intact: %v", err)
	}

	// RemoveAssetFiles must only remove thumbnails for external assets, never the original file.
	thumbRel := "ext-thumb.jpg"
	thumbAbs := filepath.Join(fx.thumbsDir, thumbRel)
	if err := os.WriteFile(thumbAbs, []byte("thumb"), 0o644); err != nil {
		t.Fatal(err)
	}
	lib.RemoveAssetFiles(db.Asset{ID: extEntry.ID, ExternalLibrary: "old-photos", OriginalPath: "2026/06/same.jpg", ThumbPath: thumbRel})
	if _, err := os.Stat(extSame); err != nil {
		t.Fatalf("RemoveAssetFiles deleted external original: %v", err)
	}
	if _, err := os.Stat(thumbAbs); !os.IsNotExist(err) {
		t.Fatalf("RemoveAssetFiles should delete thumbnail cache")
	}

	// Remove external files:
	// - same.jpg removed -> Tombstone + releases checksum
	// - PAIR_A.jpg removed (keep PAIR_A.MOV) -> PAIR_A.MOV restored to timeline
	// - PAIR_B.MOV removed (keep PAIR_B.jpg) -> PAIR_B.jpg live_photo_video_id cleared
	extSameBytes, _ := os.ReadFile(extSame)
	extSameSum, _, _ := HashFileSHA1(extSame)
	_ = os.Remove(extSame)
	_ = os.Remove(extPairAImg)
	_ = os.Remove(extPairBMov)

	mu.Lock()
	events = nil
	mu.Unlock()

	if err := lib.Scan(ctx, fx.alice.ID, nil); err != nil {
		t.Fatalf("reconcile scan failed: %v", err)
	}

	// same.jpg checksum released & converted to tombstone.
	if _, err := fx.store.GetAssetByChecksum(ctx, extSameSum); err != db.ErrNotFound {
		t.Fatalf("expected checksum slot released after tombstone, got err=%v", err)
	}
	if _, _, _, err := fx.store.GetAsset(ctx, extEntry.ID, fx.alice.ID); err != db.ErrNotFound {
		t.Fatalf("expected tombstoned external asset not found, got err=%v", err)
	}
	_ = extSameBytes

	// PAIR_A.MOV restored to timeline.
	movAAfter, _, _, err := fx.store.GetAsset(ctx, pairAMov.ID, fx.alice.ID)
	if err != nil {
		t.Fatalf("expected PAIR_A.MOV still active: %v", err)
	}
	if movAAfter.Visibility != "timeline" {
		t.Fatalf("expected orphaned companion restored to timeline, got %q", movAAfter.Visibility)
	}

	// PAIR_B.jpg unlinked.
	imgBAfter, _, _, err := fx.store.GetAsset(ctx, pairBImg.ID, fx.alice.ID)
	if err != nil {
		t.Fatalf("expected PAIR_B.jpg still active: %v", err)
	}
	if imgBAfter.LivePhotoVideoID != "" {
		t.Fatalf("expected PAIR_B.jpg live_photo_video_id cleared, got %q", imgBAfter.LivePhotoVideoID)
	}

	mu.Lock()
	var sawDelete, sawUpdate bool
	for _, ev := range events {
		if ev.Kind == EventAssetDelete {
			sawDelete = true
		}
		if ev.Kind == EventAssetUpdate {
			sawUpdate = true
		}
	}
	mu.Unlock()
	if !sawDelete || !sawUpdate {
		t.Fatalf("expected both delete and update events from reconcile, sawDelete=%v sawUpdate=%v", sawDelete, sawUpdate)
	}

	// Offline external root (renamed away) must skip cleanup and keep existing external records intact.
	offlineDir := extDir + ".offline"
	if err := os.Rename(extDir, offlineDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Rename(offlineDir, extDir) })

	if err := lib.Scan(ctx, fx.alice.ID, nil); err == nil {
		t.Fatal("expected error when external library root is offline")
	}
	if _, _, _, err := fx.store.GetAsset(ctx, crossMov.ID, fx.alice.ID); err != nil {
		t.Fatalf("offline scan must NOT tombstone existing external asset: %v", err)
	}
}
