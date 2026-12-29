package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	"github.com/tjx01/lumajar/internal/library"
)

func makeValidJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	img.Set(0, 0, color.RGBA{R: 120, G: 180, B: 220, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestUploadOverflowTriggersDedupBackfill(t *testing.T) {
	prevQueue := mediaQueueSize
	mediaQueueSize = 1
	defer func() { mediaQueueSize = prevQueue }()

	tmp := t.TempDir()
	cfg := config.Config{
		Listen:             ":0",
		DataDir:            filepath.Join(tmp, "data"),
		StorageDir:         filepath.Join(tmp, "library"),
		ServerVersion:      "4.0.1",
		ServerFeatureLevel: 1,
		FFmpegPath:         "mock-ffmpeg",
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

	block := make(chan struct{})
	firstEntered := make(chan struct{})
	var enteredOnce sync.Once

	jpegBytes := makeValidJPEG(t)
	runner := func(_ context.Context, _ string, args ...string) error {
		enteredOnce.Do(func() {
			close(firstEntered)
			<-block
		})
		if len(args) == 0 {
			return errors.New("missing output path")
		}
		return os.WriteFile(args[len(args)-1], jpegBytes, 0o644)
	}

	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	srv, err := New(cfg, store, Options{
		LogsDir:      filepath.Join(tmp, "logs"),
		Now:          func() time.Time { return now },
		MediaWorkers: 1,
		FFmpegRunner: runner,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)

	admin := seedAdmin(t, store, "admin@example.com", "secret")
	ctx := context.Background()

	const total = 6
	assetIDs := make([]string, 0, total)
	overflowed := 0
	for i := 0; i < total; i++ {
		payload := []byte(fmt.Sprintf("fake-heic-%02d", i))
		tmpPath, sum, size, err := srv.library.StreamToTemp(bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		res, err := srv.library.IngestUpload(ctx, library.UploadInput{
			OwnerID:        admin.ID,
			TmpPath:        tmpPath,
			SafeName:       fmt.Sprintf("IMG_%02d.heic", i),
			AssetType:      "IMAGE",
			Checksum:       sum,
			FileSize:       size,
			FileCreatedAt:  now,
			FileModifiedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !res.ThumbQueued {
			overflowed++
		}
		assetIDs = append(assetIDs, res.Asset.ID)
		if i == 0 {
			select {
			case <-firstEntered:
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for first worker job")
			}
		}
	}
	if overflowed == 0 {
		t.Fatal("expected at least one IngestUpload to return ThumbQueued=false when queue is full")
	}

	// Unblock worker; the deduplicated background backfill triggered on overflow must complete all assets.
	close(block)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		allDone := true
		for _, id := range assetIDs {
			a, _, _, err := store.GetAsset(ctx, id, admin.ID)
			if err != nil || a.ThumbPath == "" || a.PreviewPath == "" {
				allDone = false
				break
			}
		}
		if allDone {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("timed out waiting for overflowed uploads to be backfilled")
}

func TestBackfillCloseNoDeadlock(t *testing.T) {
	prevQueue := mediaQueueSize
	mediaQueueSize = 1
	defer func() { mediaQueueSize = prevQueue }()

	tmp := t.TempDir()
	cfg := config.Config{
		Listen:             ":0",
		DataDir:            filepath.Join(tmp, "data"),
		StorageDir:         filepath.Join(tmp, "library"),
		ServerVersion:      "4.0.1",
		ServerFeatureLevel: 1,
		FFmpegPath:         "mock-ffmpeg",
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

	block := make(chan struct{})
	firstEntered := make(chan struct{})
	var enteredOnce sync.Once
	jpegBytes := makeValidJPEG(t)
	runner := func(_ context.Context, _ string, args ...string) error {
		enteredOnce.Do(func() {
			close(firstEntered)
			<-block
		})
		return os.WriteFile(args[len(args)-1], jpegBytes, 0o644)
	}

	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	srv, err := New(cfg, store, Options{
		LogsDir:      filepath.Join(tmp, "logs"),
		Now:          func() time.Time { return now },
		MediaWorkers: 1,
		FFmpegRunner: runner,
	})
	if err != nil {
		t.Fatal(err)
	}

	admin := seedAdmin(t, store, "admin@example.com", "secret")
	ctx := context.Background()

	// Seed 4 unrendered assets directly in DB so backfill blocks trying to enqueue them into a size-1 queue.
	for i := 0; i < 4; i++ {
		rel := fmt.Sprintf("2026/12/close_%02d.heic", i)
		abs := filepath.Join(cfg.StorageDir, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(abs), 0o755)
		_ = os.WriteFile(abs, []byte(fmt.Sprintf("heic-%02d", i)), 0o644)
		sum, size, err := library.HashFileSHA1(abs)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.CreateAsset(ctx, db.Asset{
			OwnerID: admin.ID, Type: "IMAGE", OriginalPath: rel, OriginalFileName: filepath.Base(rel),
			Checksum: sum, FileCreatedAt: now.Format(time.RFC3339Nano), FileModifiedAt: now.Format(time.RFC3339Nano),
			LocalDateTime: now.Format(time.RFC3339Nano), Visibility: "timeline",
		}, db.AssetExif{FileSizeInByte: &size}); err != nil {
			t.Fatal(err)
		}
	}

	srv.triggerMediaBackfill()
	select {
	case <-firstEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for backfill job to start")
	}

	// Verify Close cancels backfill cleanly instead of deadlocking on the full queue.
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		srv.Close()
	}()

	// Wait until scanCtx is canceled, then release the blocked worker so library.Close() can finish.
	deadline := time.Now().Add(2 * time.Second)
	for srv.tasks.context().Err() == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if srv.tasks.context().Err() == nil {
		close(block)
		t.Fatal("expected Close() to cancel scanCtx")
	}
	// Release after confirming backfill exits promptly on scanCtx cancellation.
	time.Sleep(30 * time.Millisecond)
	close(block)

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Server.Close() timed out or deadlocked during active backfill")
	}
}
