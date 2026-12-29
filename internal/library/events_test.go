package library

import (
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/db"
)

func TestLibraryDomainEventObserver(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t)

	var (
		mu     sync.Mutex
		events []Event
	)
	lib := New(fx.store, Options{
		StorageDir: fx.storageDir,
		ThumbsDir:  fx.thumbsDir,
		TrashDays:  1,
		Now:        func() time.Time { return fx.now },
		OnEvent: func(ev Event) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		},
	})
	defer lib.Close()

	upload := func(ownerID, name string, w int) string {
		t.Helper()
		jpg := makeJPEG(t, w, 60)
		tmpPath, sum, size, err := lib.StreamToTemp(bytes.NewReader(jpg))
		if err != nil {
			t.Fatal(err)
		}
		res, err := lib.IngestUpload(ctx, UploadInput{
			OwnerID:        ownerID,
			TmpPath:        tmpPath,
			SafeName:       name,
			AssetType:      "IMAGE",
			Checksum:       sum,
			FileSize:       size,
			FileCreatedAt:  fx.now,
			FileModifiedAt: fx.now,
			Visibility:     "timeline",
		})
		if err != nil || res.Status != IngestCreated {
			t.Fatalf("upload %s failed: %+v err=%v", name, res, err)
		}
		return res.Asset.ID
	}

	aID := upload(fx.alice.ID, "a.jpg", 100)
	bID := upload(fx.bob.ID, "b.jpg", 101)

	fav := true
	if _, _, err := lib.UpdateAssets(ctx, fx.alice.ID, []string{aID}, db.AssetPatch{IsFavorite: &fav}); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.DeleteAssets(ctx, fx.alice.ID, []string{aID}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.RestoreTrash(ctx, fx.alice.ID, false, []string{aID}); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.DeleteAssets(ctx, fx.alice.ID, []string{aID}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.DeleteAssets(ctx, fx.bob.ID, []string{bID}, false); err != nil {
		t.Fatal(err)
	}

	// Advance clock past TrashDays=1 so PurgeExpiredTrash purges both owners' assets.
	fx.now = fx.now.Add(48 * time.Hour)
	if n, err := lib.PurgeExpiredTrash(ctx); err != nil || n != 2 {
		t.Fatalf("expected 2 expired purged, got %d (err=%v)", n, err)
	}

	mu.Lock()
	got := append([]Event(nil), events...)
	mu.Unlock()

	if len(got) != 9 {
		t.Fatalf("expected 9 events, got %d: %+v", len(got), got)
	}
	if got[0].Kind != EventUploadSuccess || got[0].OwnerID != fx.alice.ID || got[0].AssetIDs[0] != aID {
		t.Fatalf("unexpected event[0]: %+v", got[0])
	}
	if got[1].Kind != EventUploadSuccess || got[1].OwnerID != fx.bob.ID || got[1].AssetIDs[0] != bID {
		t.Fatalf("unexpected event[1]: %+v", got[1])
	}
	if got[2].Kind != EventAssetUpdate || got[2].OwnerID != fx.alice.ID {
		t.Fatalf("unexpected event[2]: %+v", got[2])
	}
	if got[3].Kind != EventAssetTrash || got[3].OwnerID != fx.alice.ID {
		t.Fatalf("unexpected event[3]: %+v", got[3])
	}
	if got[4].Kind != EventAssetRestore || got[4].OwnerID != fx.alice.ID {
		t.Fatalf("unexpected event[4]: %+v", got[4])
	}
	// Last two events must be EventAssetDelete split per owner.
	deleteOwners := map[string]string{}
	for _, ev := range got[7:] {
		if ev.Kind != EventAssetDelete || len(ev.AssetIDs) != 1 {
			t.Fatalf("expected single-owner EventAssetDelete, got %+v", ev)
		}
		deleteOwners[ev.OwnerID] = ev.AssetIDs[0]
	}
	if deleteOwners[fx.alice.ID] != aID || deleteOwners[fx.bob.ID] != bID {
		t.Fatalf("expected owner-scoped purge deletes, got %+v", deleteOwners)
	}
}
