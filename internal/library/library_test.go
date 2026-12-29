package library

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/media"
)

type testFixture struct {
	store      *db.Store
	storageDir string
	thumbsDir  string
	now        time.Time
	alice      db.User
	bob        db.User
}

func newFixture(t *testing.T) *testFixture {
	t.Helper()
	tmp := t.TempDir()
	store, err := db.Open(filepath.Join(tmp, "lumajar.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	store.SetNowFunc(func() time.Time { return now })

	alice, err := store.CreateUser(context.Background(), "alice@example.com", "Alice", "hash", true)
	if err != nil {
		t.Fatalf("create alice: %v", err)
	}
	bob, err := store.CreateUser(context.Background(), "bob@example.com", "Bob", "hash", false)
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}
	storageDir := filepath.Join(tmp, "storage")
	thumbsDir := filepath.Join(tmp, "thumbs")
	if err := os.MkdirAll(storageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(thumbsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return &testFixture{
		store:      store,
		storageDir: storageDir,
		thumbsDir:  thumbsDir,
		now:        now,
		alice:      alice,
		bob:        bob,
	}
}

func makeJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestIngestUploadDedupAndScan(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	lib := New(fx.store, Options{
		StorageDir: fx.storageDir,
		ThumbsDir:  fx.thumbsDir,
		TrashDays:  30,
		Now:        func() time.Time { return fx.now },
	})
	defer lib.Close()

	jpg := makeJPEG(t, 120, 80)
	tmpPath, sum, size, err := lib.StreamToTemp(bytes.NewReader(jpg))
	if err != nil {
		t.Fatalf("StreamToTemp: %v", err)
	}
	res, err := lib.IngestUpload(ctx, UploadInput{
		OwnerID:        fx.alice.ID,
		TmpPath:        tmpPath,
		SafeName:       "photo.jpg",
		AssetType:      "IMAGE",
		Checksum:       sum,
		FileSize:       size,
		FileCreatedAt:  fx.now,
		FileModifiedAt: fx.now,
		Visibility:     "timeline",
	})
	if err != nil || res.Status != IngestCreated {
		t.Fatalf("expected IngestCreated, got %+v (err=%v)", res, err)
	}

	origAbs := filepath.Join(fx.storageDir, filepath.FromSlash(res.Asset.OriginalPath))
	if _, err := os.Stat(origAbs); err != nil {
		t.Fatalf("expected uploaded file at %s: %v", origAbs, err)
	}

	// Same user duplicate.
	tmpDup, sumDup, sizeDup, err := lib.StreamToTemp(bytes.NewReader(jpg))
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpDup)
	dupRes, err := lib.IngestUpload(ctx, UploadInput{
		OwnerID:        fx.alice.ID,
		TmpPath:        tmpDup,
		SafeName:       "photo-dup.jpg",
		AssetType:      "IMAGE",
		Checksum:       sumDup,
		FileSize:       sizeDup,
		FileCreatedAt:  fx.now,
		FileModifiedAt: fx.now,
	})
	if err != nil || dupRes.Status != IngestDuplicate || dupRes.Asset.ID != res.Asset.ID {
		t.Fatalf("expected IngestDuplicate for same owner, got %+v (err=%v)", dupRes, err)
	}

	// Different user conflict.
	conflictRes, err := lib.IngestUpload(ctx, UploadInput{
		OwnerID:        fx.bob.ID,
		TmpPath:        tmpDup,
		SafeName:       "photo-bob.jpg",
		AssetType:      "IMAGE",
		Checksum:       sumDup,
		FileSize:       sizeDup,
		FileCreatedAt:  fx.now,
		FileModifiedAt: fx.now,
	})
	if err != nil || conflictRes.Status != IngestConflict {
		t.Fatalf("expected IngestConflict for other owner, got %+v (err=%v)", conflictRes, err)
	}

	// Scan ignores unsupported files, skips duplicates, and indexes new files without moving them.
	txtPath := filepath.Join(fx.storageDir, "notes.txt")
	if err := os.WriteFile(txtPath, []byte("ignore me"), 0o644); err != nil {
		t.Fatal(err)
	}
	skipTxt, err := lib.IngestScannedFile(ctx, ScanFileInput{
		OwnerID: fx.alice.ID,
		RelPath: "notes.txt",
		AbsPath: txtPath,
		Name:    "notes.txt",
		ModTime: fx.now,
	})
	if err != nil || skipTxt.Status != IngestSkipped {
		t.Fatalf("expected IngestSkipped for txt, got %+v (err=%v)", skipTxt, err)
	}

	dupScanPath := filepath.Join(fx.storageDir, "dup-on-disk.jpg")
	if err := os.WriteFile(dupScanPath, jpg, 0o644); err != nil {
		t.Fatal(err)
	}
	skipDup, err := lib.IngestScannedFile(ctx, ScanFileInput{
		OwnerID: fx.alice.ID,
		RelPath: "dup-on-disk.jpg",
		AbsPath: dupScanPath,
		Name:    "dup-on-disk.jpg",
		ModTime: fx.now,
	})
	if err != nil || skipDup.Status != IngestSkipped {
		t.Fatalf("expected IngestSkipped for duplicate scan, got %+v (err=%v)", skipDup, err)
	}
	if _, err := os.Stat(dupScanPath); err != nil {
		t.Fatalf("scan must not delete skipped file: %v", err)
	}

	newJPG := makeJPEG(t, 140, 100)
	scanPath := filepath.Join(fx.storageDir, "2026", "05", "scanned.jpg")
	if err := os.MkdirAll(filepath.Dir(scanPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scanPath, newJPG, 0o644); err != nil {
		t.Fatal(err)
	}
	scanRes, err := lib.IngestScannedFile(ctx, ScanFileInput{
		OwnerID: fx.alice.ID,
		RelPath: "2026/05/scanned.jpg",
		AbsPath: scanPath,
		Name:    "scanned.jpg",
		ModTime: fx.now,
	})
	if err != nil || scanRes.Status != IngestCreated {
		t.Fatalf("expected IngestCreated for scanned file, got %+v (err=%v)", scanRes, err)
	}

	// Soft-deleted asset must not be resurrected by scan.
	if _, err := lib.DeleteAssets(ctx, fx.alice.ID, []string{scanRes.Asset.ID}, false); err != nil {
		t.Fatal(err)
	}
	resurrectRes, err := lib.IngestScannedFile(ctx, ScanFileInput{
		OwnerID: fx.alice.ID,
		RelPath: "2026/05/scanned-copy.jpg",
		AbsPath: scanPath,
		Name:    "scanned-copy.jpg",
		ModTime: fx.now,
	})
	if err != nil || resurrectRes.Status != IngestSkipped {
		t.Fatalf("expected scan to skip soft-deleted asset checksum, got %+v (err=%v)", resurrectRes, err)
	}
}

func TestLifecycleGetAssetADR0002AndDiskCleanup(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	lib := New(fx.store, Options{
		StorageDir: fx.storageDir,
		ThumbsDir:  fx.thumbsDir,
		TrashDays:  30,
		Now:        func() time.Time { return fx.now },
	})
	defer lib.Close()

	createWithFiles := func(name string, payload []byte) (db.Asset, string, string, string) {
		t.Helper()
		tmp, sum, size, err := lib.StreamToTemp(bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		res, err := lib.IngestUpload(ctx, UploadInput{
			OwnerID:        fx.alice.ID,
			TmpPath:        tmp,
			SafeName:       name,
			AssetType:      "IMAGE",
			Checksum:       sum,
			FileSize:       size,
			FileCreatedAt:  fx.now,
			FileModifiedAt: fx.now,
		})
		if err != nil || res.Status != IngestCreated {
			t.Fatalf("ingest %s: %+v err=%v", name, res, err)
		}
		thumbRel := res.Asset.ID[:2] + "/" + res.Asset.ID + "_thumb.jpg"
		prevRel := res.Asset.ID[:2] + "/" + res.Asset.ID + "_preview.jpg"
		thumbAbs := filepath.Join(fx.thumbsDir, filepath.FromSlash(thumbRel))
		prevAbs := filepath.Join(fx.thumbsDir, filepath.FromSlash(prevRel))
		if err := os.MkdirAll(filepath.Dir(thumbAbs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(thumbAbs, []byte("t"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(prevAbs, []byte("p"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := fx.store.UpdateAssetMedia(ctx, res.Asset.ID, nil, nil, thumbRel, prevRel, db.AssetExif{}); err != nil {
			t.Fatal(err)
		}
		origAbs := filepath.Join(fx.storageDir, filepath.FromSlash(res.Asset.OriginalPath))
		return res.Asset, origAbs, thumbAbs, prevAbs
	}

	// 1. Force delete converts to Tombstone, removes all 3 disk files, and GetAsset returns ErrNotFound.
	aForce, fOrig, fThumb, fPrev := createWithFiles("force.jpg", makeJPEG(t, 100, 100))
	if _, err := lib.DeleteAssets(ctx, fx.alice.ID, []string{aForce.ID}, true); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{fOrig, fThumb, fPrev} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("force delete must remove %s, got err=%v", p, err)
		}
	}
	if _, _, _, err := fx.store.GetAsset(ctx, aForce.ID, fx.alice.ID); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("GetAsset on Tombstone expected ErrNotFound, got %v", err)
	}

	// 2. Soft delete keeps files and GetAsset still returns the Trashed Asset; Restore restores it.
	aSoft, sOrig, sThumb, sPrev := createWithFiles("soft.jpg", makeJPEG(t, 110, 100))
	if _, err := lib.DeleteAssets(ctx, fx.alice.ID, []string{aSoft.ID}, false); err != nil {
		t.Fatal(err)
	}
	trashed, _, _, err := fx.store.GetAsset(ctx, aSoft.ID, fx.alice.ID)
	if err != nil || trashed.DeletedAt == "" {
		t.Fatalf("GetAsset on Trashed Asset expected success with DeletedAt set, got %+v err=%v", trashed, err)
	}
	for _, p := range []string{sOrig, sThumb, sPrev} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("soft delete must preserve %s: %v", p, err)
		}
	}
	if n, err := lib.RestoreTrash(ctx, fx.alice.ID, false, []string{aSoft.ID}); err != nil || n != 1 {
		t.Fatalf("expected restore count=1, got %d err=%v", n, err)
	}
	restored, _, _, err := fx.store.GetAsset(ctx, aSoft.ID, fx.alice.ID)
	if err != nil || restored.DeletedAt != "" {
		t.Fatalf("expected restored active asset, got %+v err=%v", restored, err)
	}

	// 3. EmptyTrash purges files and turns rows into Tombstones.
	if _, err := lib.DeleteAssets(ctx, fx.alice.ID, []string{aSoft.ID}, false); err != nil {
		t.Fatal(err)
	}
	if n, err := lib.EmptyTrash(ctx, fx.alice.ID); err != nil || n != 1 {
		t.Fatalf("expected EmptyTrash count=1, got %d err=%v", n, err)
	}
	for _, p := range []string{sOrig, sThumb, sPrev} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("EmptyTrash must remove %s, got err=%v", p, err)
		}
	}
	if _, _, _, err := fx.store.GetAsset(ctx, aSoft.ID, fx.alice.ID); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("GetAsset after EmptyTrash expected ErrNotFound, got %v", err)
	}

	// 4. PurgeExpiredTrash respects trashDays cutoff.
	aExp, eOrig, eThumb, ePrev := createWithFiles("exp.jpg", makeJPEG(t, 120, 100))
	if _, err := lib.DeleteAssets(ctx, fx.alice.ID, []string{aExp.ID}, false); err != nil {
		t.Fatal(err)
	}
	fx.now = fx.now.Add(29 * 24 * time.Hour)
	if n, err := lib.PurgeExpiredTrash(ctx); err != nil || n != 0 {
		t.Fatalf("at 29d expected 0 purged, got %d err=%v", n, err)
	}
	fx.now = fx.now.Add(24*time.Hour + time.Second)
	if n, err := lib.PurgeExpiredTrash(ctx); err != nil || n != 1 {
		t.Fatalf("at 30d+1s expected 1 purged, got %d err=%v", n, err)
	}
	for _, p := range []string{eOrig, eThumb, ePrev} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("PurgeExpiredTrash must remove %s, got err=%v", p, err)
		}
	}
}

func TestMediaWorkerRaceTombstoneVsTrashedAndFFmpegFailure(t *testing.T) {
	ctx := context.Background()
	tinyJPG := makeJPEG(t, 64, 48)

	runRaceCase := func(t *testing.T, name string, forceDelete bool) {
		t.Helper()
		fx := newFixture(t)
		enteredThumb := make(chan struct{})
		releaseThumb := make(chan struct{})
		var once sync.Once
		var calls int
		var mu sync.Mutex

		proc := media.NewProcessor(fx.store, media.ProcessorOptions{
			Workers:    1,
			FFmpegPath: "mock-ffmpeg",
			ThumbsDir:  fx.thumbsDir,
			FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
				outPath := args[len(args)-1]
				if err := os.WriteFile(outPath, tinyJPG, 0o644); err != nil {
					return err
				}
				mu.Lock()
				calls++
				c := calls
				mu.Unlock()
				if c == 2 {
					// Pause right after both preview and thumb exist on disk, before UpdateAssetMedia runs.
					once.Do(func() { close(enteredThumb) })
					<-releaseThumb
				}
				return nil
			},
		})
		lib := New(fx.store, Options{
			StorageDir: fx.storageDir,
			ThumbsDir:  fx.thumbsDir,
			TrashDays:  30,
			Now:        func() time.Time { return fx.now },
			Media:      proc,
		})

		videoBytes := []byte("fake-video-" + name)
		sum := sha1.Sum(videoBytes)
		tmp, _, size, err := lib.StreamToTemp(bytes.NewReader(videoBytes))
		if err != nil {
			t.Fatal(err)
		}
		res, err := lib.IngestUpload(ctx, UploadInput{
			OwnerID:        fx.alice.ID,
			TmpPath:        tmp,
			SafeName:       "clip.mp4",
			AssetType:      "VIDEO",
			Checksum:       sum[:],
			FileSize:       size,
			FileCreatedAt:  fx.now,
			FileModifiedAt: fx.now,
		})
		if err != nil || res.Status != IngestCreated {
			t.Fatalf("ingest video: %+v err=%v", res, err)
		}

		// Wait deterministically until worker has written both derivatives on disk.
		<-enteredThumb

		thumbRel, prevRel := proc.ThumbPaths(res.Asset.ID)
		thumbAbs := filepath.Join(fx.thumbsDir, filepath.FromSlash(thumbRel))
		prevAbs := filepath.Join(fx.thumbsDir, filepath.FromSlash(prevRel))

		// Mutate lifecycle state while UpdateAssetMedia has not run yet.
		if _, err := lib.DeleteAssets(ctx, fx.alice.ID, []string{res.Asset.ID}, forceDelete); err != nil {
			t.Fatal(err)
		}

		close(releaseThumb)
		lib.Close()

		var origPath, thumbPath, prevPath, deletedAt string
		var width, height *int
		if err := fx.store.DB().QueryRow(`
			SELECT original_path, COALESCE(thumb_path, ''), COALESCE(preview_path, ''), COALESCE(deleted_at, ''), width, height
			FROM assets WHERE id = ?
		`, res.Asset.ID).Scan(&origPath, &thumbPath, &prevPath, &deletedAt, &width, &height); err != nil {
			t.Fatal(err)
		}

		if forceDelete {
			if origPath != "" || thumbPath != "" || prevPath != "" {
				t.Fatalf("tombstone row must stay clean, got orig=%q thumb=%q prev=%q", origPath, thumbPath, prevPath)
			}
			for _, p := range []string{thumbAbs, prevAbs} {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Fatalf("orphan derivative %s must be removed on tombstone race, got err=%v", p, err)
				}
			}
			return
		}

		// Trashed Asset case: thumbnail metadata and files must be preserved for restore.
		if origPath == "" || deletedAt == "" || thumbPath == "" || prevPath == "" || width == nil || height == nil {
			t.Fatalf("trashed asset must persist media metadata: orig=%q del=%q thumb=%q prev=%q w=%v h=%v",
				origPath, deletedAt, thumbPath, prevPath, width, height)
		}
		for _, p := range []string{thumbAbs, prevAbs} {
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("trashed asset derivative %s must exist: %v", p, err)
			}
		}
		if n, err := lib.RestoreTrash(ctx, fx.alice.ID, false, []string{res.Asset.ID}); err != nil || n != 1 {
			t.Fatalf("restore trashed asset: n=%d err=%v", n, err)
		}
		restored, _, _, err := fx.store.GetAsset(ctx, res.Asset.ID, fx.alice.ID)
		if err != nil || restored.ThumbPath != thumbRel || restored.PreviewPath != prevRel {
			t.Fatalf("restored asset missing thumbs: %+v err=%v", restored, err)
		}
	}

	t.Run("TombstoneRemovesOrphanDerivatives", func(t *testing.T) {
		runRaceCase(t, "tomb", true)
	})
	t.Run("TrashedAssetKeepsDerivativesForRestore", func(t *testing.T) {
		runRaceCase(t, "trash", false)
	})

	t.Run("FFmpegMidwayFailureCleansPartialFiles", func(t *testing.T) {
		fx := newFixture(t)
		var calls int
		proc := media.NewProcessor(fx.store, media.ProcessorOptions{
			Workers:    1,
			FFmpegPath: "mock-ffmpeg",
			ThumbsDir:  fx.thumbsDir,
			FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
				calls++
				outPath := args[len(args)-1]
				if err := os.WriteFile(outPath, tinyJPG, 0o644); err != nil {
					return err
				}
				if calls == 2 {
					return errors.New("thumb encode failed")
				}
				return nil
			},
		})
		lib := New(fx.store, Options{
			StorageDir: fx.storageDir,
			ThumbsDir:  fx.thumbsDir,
			TrashDays:  30,
			Now:        func() time.Time { return fx.now },
			Media:      proc,
		})

		videoBytes := []byte("fake-video-partial-fail")
		sum := sha1.Sum(videoBytes)
		tmp, _, size, err := lib.StreamToTemp(bytes.NewReader(videoBytes))
		if err != nil {
			t.Fatal(err)
		}
		res, err := lib.IngestUpload(ctx, UploadInput{
			OwnerID:        fx.alice.ID,
			TmpPath:        tmp,
			SafeName:       "broken.mp4",
			AssetType:      "VIDEO",
			Checksum:       sum[:],
			FileSize:       size,
			FileCreatedAt:  fx.now,
			FileModifiedAt: fx.now,
		})
		if err != nil || res.Status != IngestCreated {
			t.Fatalf("ingest video: %+v err=%v", res, err)
		}
		lib.Close()

		thumbRel, prevRel := proc.ThumbPaths(res.Asset.ID)
		for _, rel := range []string{thumbRel, prevRel} {
			abs := filepath.Join(fx.thumbsDir, filepath.FromSlash(rel))
			if _, err := os.Stat(abs); !os.IsNotExist(err) {
				t.Fatalf("partial ffmpeg file %s must be removed on failure, got err=%v", abs, err)
			}
		}
		a, _, _, err := fx.store.GetAsset(ctx, res.Asset.ID, fx.alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		if a.ThumbPath != "" || a.PreviewPath != "" {
			t.Fatalf("expected empty thumb/preview paths on ffmpeg failure, got thumb=%q prev=%q", a.ThumbPath, a.PreviewPath)
		}
	})
}

func makeTestMOV(timescale, duration uint32) []byte {
	box := func(typ string, payload []byte) []byte {
		var b bytes.Buffer
		_ = binary.Write(&b, binary.BigEndian, uint32(len(payload)+8))
		b.WriteString(typ)
		b.Write(payload)
		return b.Bytes()
	}
	var mvhd bytes.Buffer
	mvhd.Write([]byte{0, 0, 0, 0})
	_ = binary.Write(&mvhd, binary.BigEndian, uint32(0))
	_ = binary.Write(&mvhd, binary.BigEndian, uint32(0))
	_ = binary.Write(&mvhd, binary.BigEndian, timescale)
	_ = binary.Write(&mvhd, binary.BigEndian, duration)
	mvhd.Write(make([]byte, 4))

	var out bytes.Buffer
	out.Write(box("ftyp", []byte("qt  \x00\x00\x00\x00qt  ")))
	out.Write(box("moov", box("mvhd", mvhd.Bytes())))
	out.Write(box("mdat", []byte{1, 2, 3, 4}))
	return out.Bytes()
}

func TestLivePhotoHiddenIsolationCascadeAndPairing(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)
	var (
		evMu   sync.Mutex
		events []Event
	)
	lib := New(fx.store, Options{
		StorageDir: fx.storageDir,
		ThumbsDir:  fx.thumbsDir,
		TrashDays:  30,
		Now:        func() time.Time { return fx.now },
		OnEvent: func(ev Event) {
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
		},
	})
	defer lib.Close()

	ingest := func(name, assetType, visibility, liveID string, data []byte) db.Asset {
		t.Helper()
		tmp, sum, size, err := lib.StreamToTemp(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		res, err := lib.IngestUpload(ctx, UploadInput{
			OwnerID:          fx.alice.ID,
			TmpPath:          tmp,
			SafeName:         name,
			AssetType:        assetType,
			Checksum:         sum,
			FileSize:         size,
			FileCreatedAt:    fx.now,
			FileModifiedAt:   fx.now,
			Visibility:       visibility,
			LivePhotoVideoID: liveID,
		})
		if err != nil || res.Status != IngestCreated {
			t.Fatalf("ingest %s: %+v err=%v", name, res, err)
		}
		return res.Asset
	}

	movShort := makeTestMOV(1000, 1500)
	comp := ingest("IMG_1001.MOV", "VIDEO", "hidden", "", movShort)
	parent := ingest("IMG_1001.JPG", "IMAGE", "timeline", comp.ID, makeJPEG(t, 100, 100))

	// Hidden companion must be excluded from timeline, album, search, download, and admin counts,
	// while GetUserStorageUsage still counts its disk bytes and GetAsset still returns it.
	stats, err := fx.store.GetAssetStatistics(ctx, db.TimelineFilter{OwnerID: fx.alice.ID})
	if err != nil || stats.Total != 1 || stats.Images != 1 || stats.Videos != 0 {
		t.Fatalf("expected stats 1 image / 0 videos, got %+v err=%v", stats, err)
	}
	adminCounts, err := fx.store.GetAdminAssetCounts(ctx)
	if err != nil || adminCounts.Total != 1 || adminCounts.Videos != 0 {
		t.Fatalf("expected adminCounts total=1 videos=0, got %+v err=%v", adminCounts, err)
	}
	album, err := fx.store.CreateAlbum(ctx, fx.alice.ID, "LiveAlbum", "", []string{parent.ID, comp.ID})
	if err != nil || album.AssetCount != 1 {
		t.Fatalf("expected album count=1 (hidden excluded), got %+v err=%v", album, err)
	}
	addRes, err := fx.store.AddAssetsToAlbum(ctx, album.ID, fx.alice.ID, []string{comp.ID})
	if err != nil || len(addRes) != 1 || addRes[0].Success {
		t.Fatalf("expected hidden companion rejected from album add, got %+v err=%v", addRes, err)
	}
	searchRows, _, err := fx.store.SearchAssets(ctx, db.SearchParams{OwnerID: fx.alice.ID, WithDeleted: true})
	if err != nil || len(searchRows) != 1 || searchRows[0].Asset.ID != parent.ID {
		t.Fatalf("expected search to exclude hidden companion, got %d rows err=%v", len(searchRows), err)
	}
	dlAssets, err := fx.store.ListActiveAssetsForDownloadByIDs(ctx, fx.alice.ID, []string{parent.ID, comp.ID})
	if err != nil || len(dlAssets) != 1 || dlAssets[0].ID != parent.ID {
		t.Fatalf("expected download list to exclude hidden companion, got %+v err=%v", dlAssets, err)
	}
	usage, err := fx.store.GetUserStorageUsage(ctx, fx.alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if usage < int64(len(movShort)) {
		t.Fatalf("expected storage usage to include hidden companion bytes (%d), got %d", len(movShort), usage)
	}
	if _, _, _, err := fx.store.GetAsset(ctx, comp.ID, fx.alice.ID); err != nil {
		t.Fatalf("GetAsset must still read hidden companion: %v", err)
	}

	// Soft-delete parent -> companion stays un-trashed and hidden (matching Immich); on_asset_trash contains only parent.
	evMu.Lock()
	events = nil
	evMu.Unlock()
	if _, err := lib.DeleteAssets(ctx, fx.alice.ID, []string{parent.ID}, false); err != nil {
		t.Fatal(err)
	}
	pAfterDel, _, _, _ := fx.store.GetAsset(ctx, parent.ID, fx.alice.ID)
	cAfterDel, _, _, _ := fx.store.GetAsset(ctx, comp.ID, fx.alice.ID)
	if pAfterDel.DeletedAt == "" {
		t.Fatalf("expected parent soft-deleted, got %q", pAfterDel.DeletedAt)
	}
	if cAfterDel.DeletedAt != "" || cAfterDel.Visibility != "hidden" {
		t.Fatalf("expected companion active and hidden after soft-delete, got del=%q vis=%q", cAfterDel.DeletedAt, cAfterDel.Visibility)
	}
	evMu.Lock()
	trashEvents := append([]Event(nil), events...)
	evMu.Unlock()
	if len(trashEvents) != 1 || trashEvents[0].Kind != EventAssetTrash || len(trashEvents[0].AssetIDs) != 1 || trashEvents[0].AssetIDs[0] != parent.ID {
		t.Fatalf("expected single EventAssetTrash with only parent %s, got %+v", parent.ID, trashEvents)
	}
	trashed := true
	trashBuckets, err := fx.store.GetTimeBuckets(ctx, db.TimelineFilter{OwnerID: fx.alice.ID, IsTrashed: &trashed})
	if err != nil || len(trashBuckets) != 1 || trashBuckets[0].Count != 1 {
		t.Fatalf("expected trash bucket count=1 (hidden excluded), got %+v err=%v", trashBuckets, err)
	}

	// Restore parent -> count=1 and both parent and companion remain active.
	restoredCount, err := lib.RestoreTrash(ctx, fx.alice.ID, false, []string{parent.ID})
	if err != nil || restoredCount != 1 {
		t.Fatalf("expected RestoreTrash count=1, got %d err=%v", restoredCount, err)
	}
	pAfterRes, _, _, _ := fx.store.GetAsset(ctx, parent.ID, fx.alice.ID)
	cAfterRes, _, _, _ := fx.store.GetAsset(ctx, comp.ID, fx.alice.ID)
	if pAfterRes.DeletedAt != "" || cAfterRes.DeletedAt != "" {
		t.Fatalf("expected both active after restore, got p=%q c=%q", pAfterRes.DeletedAt, cAfterRes.DeletedAt)
	}

	// Soft-delete again + EmptyTrash -> parent and hidden companion both turned into Tombstones and deleted from disk.
	if _, err := lib.DeleteAssets(ctx, fx.alice.ID, []string{parent.ID}, false); err != nil {
		t.Fatal(err)
	}
	compAbs := filepath.Join(fx.storageDir, filepath.FromSlash(comp.OriginalPath))
	parentAbs := filepath.Join(fx.storageDir, filepath.FromSlash(parent.OriginalPath))
	emptiedCount, err := lib.EmptyTrash(ctx, fx.alice.ID)
	if err != nil || emptiedCount != 1 {
		t.Fatalf("expected EmptyTrash count=1, got %d err=%v", emptiedCount, err)
	}
	for _, p := range []string{parentAbs, compAbs} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected EmptyTrash to remove %s, got err=%v", p, err)
		}
	}
	var pSeq, cSeq int64
	if err := fx.store.DB().QueryRow(`SELECT sync_seq FROM assets WHERE id = ?`, parent.ID).Scan(&pSeq); err != nil {
		t.Fatal(err)
	}
	if err := fx.store.DB().QueryRow(`SELECT sync_seq FROM assets WHERE id = ?`, comp.ID).Scan(&cSeq); err != nil {
		t.Fatal(err)
	}
	if !(pSeq < cSeq) {
		t.Fatalf("expected parent tombstone sync_seq < companion tombstone sync_seq, got p=%d c=%d", pSeq, cSeq)
	}

	// Force-delete parent directly -> both parent and hidden companion tombstoned and deleted from disk.
	compForce := ingest("IMG_1500.MOV", "VIDEO", "hidden", "", makeTestMOV(1000, 1100))
	parentForce := ingest("IMG_1500.JPG", "IMAGE", "timeline", compForce.ID, makeJPEG(t, 112, 112))
	if _, err := lib.DeleteAssets(ctx, fx.alice.ID, []string{parentForce.ID}, true); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(fx.storageDir, filepath.FromSlash(parentForce.OriginalPath)),
		filepath.Join(fx.storageDir, filepath.FromSlash(compForce.OriginalPath)),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected force delete to remove %s, got err=%v", p, err)
		}
	}

	// PurgeExpiredTrash with expired parent and un-trashed hidden companion.
	compExp := ingest("IMG_2002.MOV", "VIDEO", "hidden", "", makeTestMOV(1000, 1200))
	parentExp := ingest("IMG_2002.JPG", "IMAGE", "timeline", compExp.ID, makeJPEG(t, 120, 120))
	oldDel := fx.now.Add(-40 * 24 * time.Hour).Format(time.RFC3339Nano)
	if _, err := fx.store.DB().Exec(`UPDATE assets SET deleted_at = ? WHERE id = ?`, oldDel, parentExp.ID); err != nil {
		t.Fatal(err)
	}
	purgedN, err := lib.PurgeExpiredTrash(ctx)
	if err != nil || purgedN != 1 {
		t.Fatalf("expected PurgeExpiredTrash count=1, got %d err=%v", purgedN, err)
	}
	for _, p := range []string{
		filepath.Join(fx.storageDir, filepath.FromSlash(parentExp.OriginalPath)),
		filepath.Join(fx.storageDir, filepath.FromSlash(compExp.OriginalPath)),
	} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected PurgeExpiredTrash to remove %s, got err=%v", p, err)
		}
	}

	// Scan pairing: short (1s) same-stem .mov pairs and turns hidden (companion seq < parent seq);
	// long (30s) same-stem .mov stays visible and unpaired.
	scanDir := filepath.Join(fx.storageDir, "2026", "06", "scanpair")
	if err := os.MkdirAll(scanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeScan := func(name string, data []byte) db.Asset {
		p := filepath.Join(scanDir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := lib.IngestScannedFile(ctx, ScanFileInput{
			OwnerID: fx.alice.ID,
			RelPath: "2026/06/scanpair/" + name,
			AbsPath: p,
			Name:    name,
			ModTime: fx.now,
		})
		if err != nil || res.Status != IngestCreated {
			t.Fatalf("scan %s: %+v err=%v", name, res, err)
		}
		return res.Asset
	}
	shortImg := writeScan("IMG_3001.jpg", makeJPEG(t, 130, 130))
	shortMov := writeScan("img_3001.MOV", makeTestMOV(1000, 1000))
	longImg := writeScan("IMG_3002.jpg", makeJPEG(t, 132, 132))
	longMov := writeScan("IMG_3002.mov", makeTestMOV(600, 18000)) // 30s

	paired, err := lib.PairLivePhotos(ctx, fx.alice.ID)
	if err != nil || paired != 1 {
		t.Fatalf("expected 1 pair, got %d err=%v", paired, err)
	}
	// Idempotent on second run.
	if paired2, err := lib.PairLivePhotos(ctx, fx.alice.ID); err != nil || paired2 != 0 {
		t.Fatalf("expected 0 pairs on re-run, got %d err=%v", paired2, err)
	}

	gotShortImg, _, _, _ := fx.store.GetAsset(ctx, shortImg.ID, fx.alice.ID)
	gotShortMov, _, _, _ := fx.store.GetAsset(ctx, shortMov.ID, fx.alice.ID)
	if gotShortImg.LivePhotoVideoID != shortMov.ID || gotShortMov.Visibility != "hidden" {
		t.Fatalf("short live photo not paired properly: img=%+v mov=%+v", gotShortImg, gotShortMov)
	}
	if !(gotShortMov.SyncSeq < gotShortImg.SyncSeq) {
		t.Fatalf("expected companion sync_seq < parent sync_seq on pairing, got mov=%d img=%d", gotShortMov.SyncSeq, gotShortImg.SyncSeq)
	}
	gotLongImg, _, _, _ := fx.store.GetAsset(ctx, longImg.ID, fx.alice.ID)
	gotLongMov, _, _, _ := fx.store.GetAsset(ctx, longMov.ID, fx.alice.ID)
	if gotLongImg.LivePhotoVideoID != "" || gotLongMov.Visibility == "hidden" {
		t.Fatalf("long video must not be paired or hidden: img=%+v mov=%+v", gotLongImg, gotLongMov)
	}
}

func TestLiveMP4CacheRaceBackfillAndCleanup(t *testing.T) {
	ctx := context.Background()
	tinyJPG := makeJPEG(t, 64, 48)

	runRace := func(t *testing.T, name string, forceDelete bool) {
		t.Helper()
		fx := newFixture(t)
		enteredLive := make(chan struct{})
		releaseLive := make(chan struct{})
		var once sync.Once

		proc := media.NewProcessor(fx.store, media.ProcessorOptions{
			Workers:    1,
			FFmpegPath: "mock-ffmpeg",
			ThumbsDir:  fx.thumbsDir,
			FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
				outPath := args[len(args)-1]
				if filepath.Ext(outPath) == ".tmp" {
					if err := os.WriteFile(outPath, []byte("live-mp4"), 0o644); err != nil {
						return err
					}
					once.Do(func() { close(enteredLive) })
					<-releaseLive
					return nil
				}
				return os.WriteFile(outPath, tinyJPG, 0o644)
			},
		})
		lib := New(fx.store, Options{
			StorageDir: fx.storageDir,
			ThumbsDir:  fx.thumbsDir,
			TrashDays:  30,
			Now:        func() time.Time { return fx.now },
			Media:      proc,
		})

		mov := makeTestMOV(1000, 1200)
		mov = append(mov, []byte(name)...)
		tmp, sum, size, err := lib.StreamToTemp(bytes.NewReader(mov))
		if err != nil {
			t.Fatal(err)
		}
		res, err := lib.IngestUpload(ctx, UploadInput{
			OwnerID:        fx.alice.ID,
			TmpPath:        tmp,
			SafeName:       "IMG_LIVE.MOV",
			AssetType:      "VIDEO",
			Checksum:       sum,
			FileSize:       size,
			FileCreatedAt:  fx.now,
			FileModifiedAt: fx.now,
			Visibility:     "hidden",
		})
		if err != nil || res.Status != IngestCreated {
			t.Fatalf("ingest hidden mov: %+v err=%v", res, err)
		}

		<-enteredLive
		if _, err := lib.DeleteAssets(ctx, fx.alice.ID, []string{res.Asset.ID}, forceDelete); err != nil {
			t.Fatal(err)
		}
		close(releaseLive)
		lib.Close()

		liveAbs := filepath.Join(fx.thumbsDir, media.LivePlaybackFileName(res.Asset.ID))
		if forceDelete {
			if _, err := os.Stat(liveAbs); !os.IsNotExist(err) {
				t.Fatalf("tombstone race must remove %s, err=%v", liveAbs, err)
			}
			return
		}
		if _, err := os.Stat(liveAbs); err != nil {
			t.Fatalf("trashed asset must keep %s: %v", liveAbs, err)
		}
		// Force-deleting the trashed asset removes _live.mp4 via RemoveAssetFiles.
		if _, err := lib.DeleteAssets(ctx, fx.alice.ID, []string{res.Asset.ID}, true); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(liveAbs); !os.IsNotExist(err) {
			t.Fatalf("RemoveAssetFiles must delete %s, err=%v", liveAbs, err)
		}
	}

	t.Run("TombstoneRemovesOrphanLiveMP4", func(t *testing.T) { runRace(t, "tomb", true) })
	t.Run("TrashedKeepsAndPurgeRemovesLiveMP4", func(t *testing.T) { runRace(t, "trash", false) })

	t.Run("ScanAndPairBackfillLiveMP4", func(t *testing.T) {
		fx := newFixture(t)
		var mu sync.Mutex
		var liveTargets []string
		proc := media.NewProcessor(fx.store, media.ProcessorOptions{
			Workers:    1,
			FFmpegPath: "mock-ffmpeg",
			ThumbsDir:  fx.thumbsDir,
			FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
				outPath := args[len(args)-1]
				if filepath.Ext(outPath) == ".tmp" {
					mu.Lock()
					liveTargets = append(liveTargets, filepath.Base(outPath))
					mu.Unlock()
					return os.WriteFile(outPath, []byte("live-mp4"), 0o644)
				}
				return os.WriteFile(outPath, tinyJPG, 0o644)
			},
		})
		lib := New(fx.store, Options{
			StorageDir: fx.storageDir,
			ThumbsDir:  fx.thumbsDir,
			TrashDays:  30,
			Now:        func() time.Time { return fx.now },
			Media:      proc,
		})

		// 1. Existing hidden video with thumbs already on disk but missing _live.mp4 -> QueueMissingThumbs queues it.
		mov1 := makeTestMOV(1000, 1000)
		tmp1, sum1, size1, _ := lib.StreamToTemp(bytes.NewReader(mov1))
		r1, err := lib.IngestUpload(ctx, UploadInput{
			OwnerID:        fx.alice.ID,
			TmpPath:        tmp1,
			SafeName:       "exist_hidden.MOV",
			AssetType:      "VIDEO",
			Checksum:       sum1,
			FileSize:       size1,
			FileCreatedAt:  fx.now,
			FileModifiedAt: fx.now,
			Visibility:     "hidden",
		})
		if err != nil {
			t.Fatal(err)
		}
		// Wait briefly for initial job, then remove _live.mp4 to simulate legacy stock.
		live1 := filepath.Join(fx.thumbsDir, media.LivePlaybackFileName(r1.Asset.ID))
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(live1); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := os.Remove(live1); err != nil {
			t.Fatalf("expected initial live mp4 generated: %v", err)
		}
		entries, err := fx.store.ListAssetsForScan(ctx)
		if err != nil {
			t.Fatal(err)
		}
		entry := entries[db.ScanAssetKey{ExternalLibrary: r1.Asset.ExternalLibrary, OriginalPath: r1.Asset.OriginalPath}]
		abs1 := filepath.Join(fx.storageDir, filepath.FromSlash(r1.Asset.OriginalPath))
		if entry.Visibility != "hidden" {
			t.Fatalf("expected ScanAssetEntry.Visibility=hidden, got %q", entry.Visibility)
		}
		if !lib.QueueMissingThumbs(ctx, entry, abs1) {
			t.Fatal("expected QueueMissingThumbs to return true when _live.mp4 is missing")
		}

		// 2. Newly paired same-stem .MOV -> PairLivePhotos enqueues GenerateLiveMP4.
		scanDir := filepath.Join(fx.storageDir, "2026", "06", "pairmp4")
		if err := os.MkdirAll(scanDir, 0o755); err != nil {
			t.Fatal(err)
		}
		imgPath := filepath.Join(scanDir, "IMG_9001.jpg")
		movPath := filepath.Join(scanDir, "IMG_9001.MOV")
		_ = os.WriteFile(imgPath, makeJPEG(t, 120, 120), 0o644)
		_ = os.WriteFile(movPath, makeTestMOV(1000, 1100), 0o644)
		if _, err := lib.IngestScannedFile(ctx, ScanFileInput{OwnerID: fx.alice.ID, RelPath: "2026/06/pairmp4/IMG_9001.jpg", AbsPath: imgPath, Name: "IMG_9001.jpg", ModTime: fx.now}); err != nil {
			t.Fatal(err)
		}
		movRes, err := lib.IngestScannedFile(ctx, ScanFileInput{OwnerID: fx.alice.ID, RelPath: "2026/06/pairmp4/IMG_9001.MOV", AbsPath: movPath, Name: "IMG_9001.MOV", ModTime: fx.now})
		if err != nil {
			t.Fatal(err)
		}
		if n, err := lib.PairLivePhotos(ctx, fx.alice.ID); err != nil || n != 1 {
			t.Fatalf("expected 1 paired live photo, got %d err=%v", n, err)
		}

		lib.Close()

		if _, err := os.Stat(live1); err != nil {
			t.Fatalf("expected QueueMissingThumbs to regenerate %s: %v", live1, err)
		}
		live2 := filepath.Join(fx.thumbsDir, media.LivePlaybackFileName(movRes.Asset.ID))
		if _, err := os.Stat(live2); err != nil {
			t.Fatalf("expected PairLivePhotos to generate %s: %v", live2, err)
		}
	})
}
