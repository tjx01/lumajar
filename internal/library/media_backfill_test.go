package library

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/media"
)

func TestPairLivePhotosBackpressureNoDrops(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)

	block := make(chan struct{})
	firstEntered := make(chan struct{})
	var enteredOnce sync.Once
	var generated sync.Map

	runner := func(_ context.Context, _ string, args ...string) error {
		enteredOnce.Do(func() {
			close(firstEntered)
			<-block
		})
		if len(args) == 0 {
			return errors.New("missing output arg")
		}
		out := args[len(args)-1]
		if err := os.WriteFile(out, []byte("fake"), 0o644); err != nil {
			return err
		}
		generated.Store(filepath.Base(out), true)
		return nil
	}

	proc := media.NewProcessor(fx.store, media.ProcessorOptions{
		Workers:      1,
		QueueSize:    1,
		FFmpegPath:   "mock-ffmpeg",
		ThumbsDir:    fx.thumbsDir,
		FFmpegRunner: runner,
	})
	lib := New(fx.store, Options{
		StorageDir: fx.storageDir,
		ThumbsDir:  fx.thumbsDir,
		TrashDays:  30,
		Now:        func() time.Time { return fx.now },
		Media:      proc,
	})
	defer lib.Close()

	// Seed 4 image+MOV pairs directly so PairLivePhotos has 4 jobs to enqueue into a size-1 queue.
	const pairs = 4
	dir := filepath.Join(fx.storageDir, "2026", "06", "livepair")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	movIDs := make([]string, 0, pairs)
	for i := 0; i < pairs; i++ {
		stem := fmt.Sprintf("IMG_%04d", i+1)
		jpgRel := fmt.Sprintf("2026/06/livepair/%s.jpg", stem)
		movRel := fmt.Sprintf("2026/06/livepair/%s.MOV", stem)
		jpgAbs := filepath.Join(dir, stem+".jpg")
		movAbs := filepath.Join(dir, stem+".MOV")
		if err := os.WriteFile(jpgAbs, makeJPEG(t, 64+i, 64), 0o644); err != nil {
			t.Fatal(err)
		}
		movBytes := makeTestMOV(1000, uint32(1000+i*100))
		if err := os.WriteFile(movAbs, movBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		jpgSum, jpgSize, err := HashFileSHA1(jpgAbs)
		if err != nil {
			t.Fatal(err)
		}
		movSum, movSize, err := HashFileSHA1(movAbs)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := fx.store.CreateAsset(ctx, db.Asset{
			OwnerID:          fx.alice.ID,
			Type:             "IMAGE",
			OriginalPath:     jpgRel,
			OriginalFileName: stem + ".jpg",
			Checksum:         jpgSum,
			FileCreatedAt:    fx.now.Format(time.RFC3339Nano),
			FileModifiedAt:   fx.now.Format(time.RFC3339Nano),
			LocalDateTime:    fx.now.Format(time.RFC3339Nano),
			Visibility:       "timeline",
		}, db.AssetExif{FileSizeInByte: &jpgSize}); err != nil {
			t.Fatal(err)
		}
		movAsset, _, err := fx.store.CreateAsset(ctx, db.Asset{
			OwnerID:          fx.alice.ID,
			Type:             "VIDEO",
			OriginalPath:     movRel,
			OriginalFileName: stem + ".MOV",
			Checksum:         movSum,
			FileCreatedAt:    fx.now.Format(time.RFC3339Nano),
			FileModifiedAt:   fx.now.Format(time.RFC3339Nano),
			LocalDateTime:    fx.now.Format(time.RFC3339Nano),
			Visibility:       "timeline",
		}, db.AssetExif{FileSizeInByte: &movSize})
		if err != nil {
			t.Fatal(err)
		}
		movIDs = append(movIDs, movAsset.ID)
	}

	// Hold the single worker busy so PairLivePhotos hits a full queue and must block via backpressure.
	done := make(chan struct{})
	var paired int
	var pairErr error
	go func() {
		defer close(done)
		paired, pairErr = lib.PairLivePhotos(ctx, fx.alice.ID)
	}()

	select {
	case <-firstEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for worker to start first job")
	}

	// Give PairLivePhotos a moment to block on the full queue before releasing the worker.
	time.Sleep(40 * time.Millisecond)
	close(block)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for PairLivePhotos to complete")
	}
	if pairErr != nil {
		t.Fatalf("PairLivePhotos error: %v", pairErr)
	}
	if paired != pairs {
		t.Fatalf("expected %d pairs, got %d", pairs, paired)
	}

	lib.Close()

	for _, id := range movIDs {
		livePath := filepath.Join(fx.thumbsDir, media.LivePlaybackFileName(id))
		if _, err := os.Stat(livePath); err != nil {
			t.Fatalf("expected live mp4 %s to be generated without drop: %v", livePath, err)
		}
	}
}

func TestBackfillMissingMedia(t *testing.T) {
	t.Run("fills missing thumb and live mp4, skips failed until cleared, skips offline external", func(t *testing.T) {
		ctx := context.Background()
		fx := newFixture(t)
		extRoot := filepath.Join(t.TempDir(), "ext")
		if err := os.MkdirAll(extRoot, 0o755); err != nil {
			t.Fatal(err)
		}

		var failVideo atomic.Bool
		failVideo.Store(true)
		var lib *Library

		validJPEG := makeJPEG(t, 40, 40)
		runner := func(_ context.Context, _ string, args ...string) error {
			out := args[len(args)-1]
			if failVideo.Load() {
				return errors.New("moov atom not found")
			}
			// Produce valid JPEG for preview/thumb calls and dummy bytes for _live.mp4.
			if filepath.Ext(out) == ".jpg" {
				return os.WriteFile(out, validJPEG, 0o644)
			}
			return os.WriteFile(out, []byte("ok-mp4"), 0o644)
		}

		proc := media.NewProcessor(fx.store, media.ProcessorOptions{
			Workers:      1,
			QueueSize:    16,
			FFmpegPath:   "mock-ffmpeg",
			ThumbsDir:    fx.thumbsDir,
			FFmpegRunner: runner,
			OnFailure: func(job media.Job, _ error) {
				if lib != nil {
					lib.RecordMediaFailure(job.AssetID)
				}
			},
		})
		lib = New(fx.store, Options{
			StorageDir: fx.storageDir,
			ThumbsDir:  fx.thumbsDir,
			TrashDays:  30,
			Now:        func() time.Time { return fx.now },
			Media:      proc,
			ExternalLibraries: []config.ExternalLibrary{
				{Name: "usb", Path: extRoot},
			},
		})

		waitIdle := func() {
			t.Helper()
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				entries, err := fx.store.ListAssetsForScan(ctx)
				if err != nil {
					t.Fatal(err)
				}
				anyPending := false
				for _, e := range entries {
					if proc.IsPending(e.ID) {
						anyPending = true
						break
					}
				}
				if !anyPending {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Fatal("timed out waiting for media processor to drain")
		}

		// 1. Active native image with missing thumbs.
		imgAbs := filepath.Join(fx.storageDir, "2026", "06", "missing.jpg")
		_ = os.MkdirAll(filepath.Dir(imgAbs), 0o755)
		_ = os.WriteFile(imgAbs, makeJPEG(t, 120, 90), 0o644)
		imgSum, imgSize, _ := HashFileSHA1(imgAbs)
		imgAsset, _, err := fx.store.CreateAsset(ctx, db.Asset{
			OwnerID: fx.alice.ID, Type: "IMAGE", OriginalPath: "2026/06/missing.jpg", OriginalFileName: "missing.jpg",
			Checksum: imgSum, FileCreatedAt: fx.now.Format(time.RFC3339Nano), FileModifiedAt: fx.now.Format(time.RFC3339Nano),
			LocalDateTime: fx.now.Format(time.RFC3339Nano), Visibility: "timeline",
		}, db.AssetExif{FileSizeInByte: &imgSize})
		if err != nil {
			t.Fatal(err)
		}

		// 2. Corrupt hidden Live Photo video (initially fails ffmpeg).
		movAbs := filepath.Join(fx.storageDir, "2026", "06", "bad_live.MOV")
		_ = os.WriteFile(movAbs, makeTestMOV(1000, 1000), 0o644)
		movSum, movSize, _ := HashFileSHA1(movAbs)
		movAsset, _, err := fx.store.CreateAsset(ctx, db.Asset{
			OwnerID: fx.alice.ID, Type: "VIDEO", OriginalPath: "2026/06/bad_live.MOV", OriginalFileName: "bad_live.MOV",
			Checksum: movSum, FileCreatedAt: fx.now.Format(time.RFC3339Nano), FileModifiedAt: fx.now.Format(time.RFC3339Nano),
			LocalDateTime: fx.now.Format(time.RFC3339Nano), Visibility: "hidden",
		}, db.AssetExif{FileSizeInByte: &movSize})
		if err != nil {
			t.Fatal(err)
		}

		// 3. Offline external library asset (file absent initially).
		extAbs := filepath.Join(extRoot, "offline.jpg")
		extSum := []byte("01234567890123456789")
		extSize := int64(100)
		extAsset, _, err := fx.store.CreateAsset(ctx, db.Asset{
			OwnerID: fx.alice.ID, ExternalLibrary: "usb", Type: "IMAGE", OriginalPath: "offline.jpg", OriginalFileName: "offline.jpg",
			Checksum: extSum, FileCreatedAt: fx.now.Format(time.RFC3339Nano), FileModifiedAt: fx.now.Format(time.RFC3339Nano),
			LocalDateTime: fx.now.Format(time.RFC3339Nano), Visibility: "timeline",
		}, db.AssetExif{FileSizeInByte: &extSize})
		if err != nil {
			t.Fatal(err)
		}

		// First backfill queues image + corrupt video; offline external is skipped.
		n, err := lib.BackfillMissingMedia(ctx)
		if err != nil || n != 2 {
			t.Fatalf("expected 2 queued on first backfill, got %d err=%v", n, err)
		}
		waitIdle()

		// Image thumbnail should now exist.
		gotImg, _, _, err := fx.store.GetAsset(ctx, imgAsset.ID, fx.alice.ID)
		if err != nil || gotImg.ThumbPath == "" || gotImg.PreviewPath == "" {
			t.Fatalf("expected image thumbnails populated, got %+v err=%v", gotImg, err)
		}

		// Second backfill must skip the failed video and still-offline external asset (no infinite retry loop).
		n, err = lib.BackfillMissingMedia(ctx)
		if err != nil || n != 0 {
			t.Fatalf("expected 0 queued on second backfill, got %d err=%v", n, err)
		}

		// Bringing external drive back online lets backfill pick it up without manual clear.
		_ = os.WriteFile(extAbs, makeJPEG(t, 80, 60), 0o644)
		n, err = lib.BackfillMissingMedia(ctx)
		if err != nil || n != 1 {
			t.Fatalf("expected 1 queued after external file returns, got %d err=%v", n, err)
		}
		waitIdle()
		gotExt, _, _, err := fx.store.GetAsset(ctx, extAsset.ID, fx.alice.ID)
		if err != nil || gotExt.ThumbPath == "" {
			t.Fatalf("expected external thumbnail populated, got %+v err=%v", gotExt, err)
		}

		// Clearing failure set (e.g. via manual Scan or regenerate-thumbnail) allows retry and builds _live.mp4.
		failVideo.Store(false)
		lib.ClearMediaFailures(movAsset.ID)
		n, err = lib.BackfillMissingMedia(ctx)
		if err != nil || n != 1 {
			t.Fatalf("expected 1 queued after clearing failure, got %d err=%v", n, err)
		}
		waitIdle()
		if _, err := os.Stat(filepath.Join(fx.thumbsDir, media.LivePlaybackFileName(movAsset.ID))); err != nil {
			t.Fatalf("expected _live.mp4 after retry: %v", err)
		}

		// Deleting _live.mp4 causes BackfillMissingMedia to detect and rebuild it automatically.
		_ = os.Remove(filepath.Join(fx.thumbsDir, media.LivePlaybackFileName(movAsset.ID)))
		n, err = lib.BackfillMissingMedia(ctx)
		if err != nil || n != 1 {
			t.Fatalf("expected 1 queued for missing _live.mp4, got %d err=%v", n, err)
		}
		lib.Close()
		if _, err := os.Stat(filepath.Join(fx.thumbsDir, media.LivePlaybackFileName(movAsset.ID))); err != nil {
			t.Fatalf("expected _live.mp4 rebuilt: %v", err)
		}
	})

	t.Run("skips video and non-native images when ffmpeg is unavailable", func(t *testing.T) {
		ctx := context.Background()
		fx := newFixture(t)
		var failures atomic.Int32
		proc := media.NewProcessor(fx.store, media.ProcessorOptions{
			Workers:    1,
			QueueSize:  8,
			FFmpegPath: "",
			ThumbsDir:  fx.thumbsDir,
			OnFailure: func(_ media.Job, _ error) {
				failures.Add(1)
			},
		})
		lib := New(fx.store, Options{
			StorageDir: fx.storageDir,
			ThumbsDir:  fx.thumbsDir,
			TrashDays:  30,
			Now:        func() time.Time { return fx.now },
			Media:      proc,
		})
		defer lib.Close()

		tmp1, sum1, size1, _ := lib.StreamToTemp(bytes.NewReader(makeTestMOV(1000, 1000)))
		if _, err := lib.IngestUpload(ctx, UploadInput{
			OwnerID: fx.alice.ID, TmpPath: tmp1, SafeName: "clip.mov", AssetType: "VIDEO",
			Checksum: sum1, FileSize: size1, FileCreatedAt: fx.now, FileModifiedAt: fx.now,
		}); err != nil {
			t.Fatal(err)
		}
		tmp2, sum2, size2, _ := lib.StreamToTemp(bytes.NewReader([]byte("heic-bytes")))
		if _, err := lib.IngestUpload(ctx, UploadInput{
			OwnerID: fx.alice.ID, TmpPath: tmp2, SafeName: "photo.heic", AssetType: "IMAGE",
			Checksum: sum2, FileSize: size2, FileCreatedAt: fx.now, FileModifiedAt: fx.now,
		}); err != nil {
			t.Fatal(err)
		}

		n, err := lib.BackfillMissingMedia(ctx)
		if err != nil || n != 0 {
			t.Fatalf("expected 0 queued without ffmpeg, got %d err=%v", n, err)
		}
		if failures.Load() != 0 {
			t.Fatalf("expected 0 failures without ffmpeg, got %d", failures.Load())
		}
	})
}

func TestEditedRenderSingleflightSemaphoreAndCancel(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)

	validJPG := makeJPEG(t, 40, 30)
	var decodeCalls atomic.Int32
	var curActive atomic.Int32
	var maxActive atomic.Int32
	gate := make(chan struct{})
	entered := make(chan string, 10)

	proc := media.NewProcessor(fx.store, media.ProcessorOptions{
		Workers:    1,
		FFmpegPath: "mock-ffmpeg",
		ThumbsDir:  fx.thumbsDir,
		FFmpegRunner: func(_ context.Context, _ string, args ...string) error {
			in := ""
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "-i" {
					in = filepath.Base(args[i+1])
					break
				}
			}
			decodeCalls.Add(1)
			c := curActive.Add(1)
			for {
				prev := maxActive.Load()
				if c <= prev || maxActive.CompareAndSwap(prev, c) {
					break
				}
			}
			entered <- in
			<-gate
			curActive.Add(-1)
			return os.WriteFile(args[len(args)-1], validJPG, 0o644)
		},
	})
	lib := New(fx.store, Options{
		StorageDir: fx.storageDir,
		ThumbsDir:  fx.thumbsDir,
		Media:      proc,
	})
	defer lib.Close()

	makeHeic := func(name string) db.Asset {
		t.Helper()
		rel := "2026/06/" + name
		abs := filepath.Join(fx.storageDir, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(abs), 0o755)
		_ = os.WriteFile(abs, []byte(name), 0o644)
		sum, size, _ := HashFileSHA1(abs)
		a, _, err := fx.store.CreateAsset(ctx, db.Asset{
			OwnerID: fx.alice.ID, Type: "IMAGE", OriginalPath: rel, OriginalFileName: name,
			Checksum: sum, FileCreatedAt: fx.now.Format(time.RFC3339Nano), FileModifiedAt: fx.now.Format(time.RFC3339Nano),
			LocalDateTime: fx.now.Format(time.RFC3339Nano), Visibility: "timeline",
		}, db.AssetExif{FileSizeInByte: &size})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}

	a1 := makeHeic("one.heic")
	a2 := makeHeic("two.heic")
	a3 := makeHeic("three.heic")
	actions := []media.EditAction{{Action: "rotate", Rotate: &media.RotateParams{Angle: 90}}}

	// 1. Seed edit row for a1 so EnsureEditedCache can update DB fingerprint.
	if _, _, _, err := fx.store.ReplaceAssetEdits(ctx, a1.ID, fx.alice.ID, []db.AssetEditInput{{Action: "rotate", ParametersJSON: `{"angle":90}`}}, "", "", 30, 40, nil, nil); err != nil {
		t.Fatal(err)
	}
	edits, err := fx.store.GetActiveAssetEdits(ctx, a1.ID)
	if err != nil || len(edits) != 1 {
		t.Fatalf("get edits: %+v err=%v", edits, err)
	}
	fp := edits[0].SyncSeq

	// 5 concurrent EnsureEditedCache + 5 concurrent RenderEditedOriginal for the same assetID:fp
	// must trigger exactly 2 decodes (1 for cache variant, 1 for orig variant).
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, ok, err := lib.EnsureEditedCache(ctx, a1, fp, actions)
			if err != nil || !ok {
				errs <- fmt.Errorf("EnsureEditedCache ok=%v err=%v", ok, err)
			}
		}()
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, err := lib.RenderEditedOriginal(ctx, a1, fp, actions)
			if err != nil || len(b) == 0 {
				errs <- fmt.Errorf("RenderEditedOriginal len=%d err=%v", len(b), err)
			}
		}()
	}
	<-entered
	<-entered
	// Give duplicate callers a moment to attach to the in-flight entries.
	time.Sleep(30 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := decodeCalls.Load(); got != 2 {
		t.Fatalf("expected 2 deduplicated decodes (cache + orig), got %d", got)
	}

	// 2. Semaphore cap (2) and ctx cancellation on wait.
	gate = make(chan struct{})
	var semWG sync.WaitGroup
	semErrs := make(chan error, 4)
	for _, a := range []db.Asset{a1, a2} {
		semWG.Add(1)
		go func(asset db.Asset) {
			defer semWG.Done()
			_, err := lib.RenderEditedOriginal(ctx, asset, fp+1, actions)
			if err != nil {
				semErrs <- err
			}
		}(a)
	}
	<-entered
	<-entered

	// Third distinct asset with short timeout must fail with DeadlineExceeded while both slots are held.
	shortCtx, cancel := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancel()
	if _, err := lib.RenderEditedOriginal(shortCtx, a3, fp+1, actions); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded waiting for semaphore, got %v", err)
	}

	// Shared key where waiter 1 cancels must still succeed for waiter 2.
	w1Ctx, w1Cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer w1Cancel()
	w1Done := make(chan error, 1)
	w2Done := make(chan error, 1)
	go func() {
		_, err := lib.RenderEditedOriginal(w1Ctx, a3, fp+2, actions)
		w1Done <- err
	}()
	time.Sleep(5 * time.Millisecond)
	go func() {
		_, err := lib.RenderEditedOriginal(ctx, a3, fp+2, actions)
		w2Done <- err
	}()
	if err := <-w1Done; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter 1 expected DeadlineExceeded, got %v", err)
	}

	close(gate)
	semWG.Wait()
	if err := <-w2Done; err != nil {
		t.Fatalf("waiter 2 should succeed after waiter 1 canceled: %v", err)
	}
	close(semErrs)
	for err := range semErrs {
		t.Fatal(err)
	}
	if maxActive.Load() > maxConcurrentEditRenders {
		t.Fatalf("exceeded concurrency cap %d: maxActive=%d", maxConcurrentEditRenders, maxActive.Load())
	}
}
