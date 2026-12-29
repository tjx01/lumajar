package db

import (
	"context"
	"crypto/sha1"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func insertTestAssetAt(t *testing.T, store *Store, ownerID, id, extLib, origPath, localDT, vis string, exif AssetExif) {
	t.Helper()
	sum := sha1.Sum([]byte(id + "|" + extLib + "|" + origPath))
	exif.AssetID = id
	_, _, err := store.CreateAsset(context.Background(), Asset{
		ID:               id,
		OwnerID:          ownerID,
		Type:             "IMAGE",
		ExternalLibrary:  extLib,
		OriginalPath:     origPath,
		OriginalFileName: filepath.Base(origPath),
		Checksum:         sum[:],
		FileCreatedAt:    localDT,
		FileModifiedAt:   localDT,
		LocalDateTime:    localDT,
		Visibility:       vis,
	}, exif)
	if err != nil {
		t.Fatalf("insert asset %s: %v", id, err)
	}
}

func TestOpenPragmasApplied(t *testing.T) {
	ctx := context.Background()
	store, _ := openTestStore(t)

	var syncMode, tempStore, cacheSize int
	var journalMode string
	if err := store.DB().QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&syncMode); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `PRAGMA temp_store`).Scan(&tempStore); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `PRAGMA cache_size`).Scan(&cacheSize); err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("expected WAL journal_mode, got %q", journalMode)
	}
	if syncMode != 1 {
		t.Fatalf("expected synchronous=1 (NORMAL), got %d", syncMode)
	}
	if tempStore != 2 {
		t.Fatalf("expected temp_store=2 (MEMORY), got %d", tempStore)
	}
	if cacheSize != -16000 {
		t.Fatalf("expected cache_size=-16000, got %d", cacheSize)
	}
}

func TestLocalDateEpochMSMigrationAndCrossTZSearch(t *testing.T) {
	ctx := context.Background()
	store, ownerID := openTestStore(t)

	// Legacy row inserted with NULL local_date_epoch_ms.
	sum := sha1.Sum([]byte("legacy-epoch"))
	if _, err := store.DB().ExecContext(ctx, `
		INSERT INTO assets (
			id, owner_id, type, original_path, original_file_name, checksum,
			file_created_at, file_modified_at, local_date_time, local_date_epoch_ms,
			is_favorite, visibility, sync_seq, created_at, updated_at
		) VALUES ('legacy-1', ?, 'IMAGE', '2026/01/legacy.jpg', 'legacy.jpg', ?,
		          '2026-01-01T08:00:00+08:00', '2026-01-01T08:00:00+08:00', '2026-01-01T08:00:00+08:00', NULL,
		          0, 'timeline', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')
	`, ownerID, sum[:]); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate backfill: %v", err)
	}
	wantLegacyMS := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	var gotLegacyMS int64
	if err := store.DB().QueryRowContext(ctx, `SELECT local_date_epoch_ms FROM assets WHERE id = 'legacy-1'`).Scan(&gotLegacyMS); err != nil {
		t.Fatalf("query backfilled local_date_epoch_ms: %v", err)
	}
	if gotLegacyMS != wantLegacyMS {
		t.Fatalf("expected backfilled ms %d, got %d", wantLegacyMS, gotLegacyMS)
	}
	// Second Migrate must remain idempotent.
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}

	// Insert photos with different timezone offsets around the same instant.
	insertTestAssetAt(t, store, ownerID, "tz-early", "", "2026/01/a.jpg", "2026-01-01T08:00:00.100+08:00", "timeline", AssetExif{}) // 00:00:00.100Z
	insertTestAssetAt(t, store, ownerID, "tz-mid", "", "2026/01/b.jpg", "2026-01-01T00:00:00.200Z", "timeline", AssetExif{})       // 00:00:00.200Z
	insertTestAssetAt(t, store, ownerID, "tz-late", "", "2026/01/c.jpg", "2025-12-31T19:00:00.300-05:00", "timeline", AssetExif{}) // 00:00:00.300Z

	rows, _, err := store.SearchAssets(ctx, SearchParams{
		OwnerID:    ownerID,
		OrderField: "localDateTime",
		OrderDir:   "asc",
		Size:       10,
	})
	if err != nil {
		t.Fatalf("search asc: %v", err)
	}
	wantOrder := []string{"legacy-1", "tz-early", "tz-mid", "tz-late"}
	if len(rows) != len(wantOrder) {
		t.Fatalf("expected %d rows, got %d", len(wantOrder), len(rows))
	}
	for i, w := range wantOrder {
		if rows[i].Asset.ID != w {
			t.Fatalf("pos %d: expected %s, got %s", i, w, rows[i].Asset.ID)
		}
	}

	// TakenAt filter with +08:00 offset matches exact UTC epoch boundary.
	gte := "2026-01-01T08:00:00.200+08:00"
	lt := "2026-01-01T00:00:00.300Z"
	filtered, _, err := store.SearchAssets(ctx, SearchParams{
		OwnerID: ownerID,
		TakenAt: &SearchDateFilter{Gte: &gte, Lt: &lt},
		Size:    10,
	})
	if err != nil {
		t.Fatalf("search takenAt filter: %v", err)
	}
	if len(filtered) != 1 || filtered[0].Asset.ID != "tz-mid" {
		t.Fatalf("expected only tz-mid, got %+v", filtered)
	}

	// UpdateAssets must keep local_date_epoch_ms synchronized.
	newDT := "2026-02-01T10:30:00.500+02:00"
	if n, _, err := store.UpdateAssets(ctx, ownerID, []string{"tz-early"}, AssetPatch{LocalDateTime: &newDT}); err != nil || n != 1 {
		t.Fatalf("update localDateTime: n=%d err=%v", n, err)
	}
	wantUpdatedMS, _ := parseFlexTime(newDT)
	var gotUpdatedMS int64
	if err := store.DB().QueryRowContext(ctx, `SELECT local_date_epoch_ms FROM assets WHERE id = 'tz-early'`).Scan(&gotUpdatedMS); err != nil {
		t.Fatal(err)
	}
	if gotUpdatedMS != wantUpdatedMS.UTC().UnixMilli() {
		t.Fatalf("expected synced ms %d, got %d", wantUpdatedMS.UTC().UnixMilli(), gotUpdatedMS)
	}
}

func TestListAssetsByFolderPrefixIsolation(t *testing.T) {
	ctx := context.Background()
	store, ownerID := openTestStore(t)
	ts := "2025-12-01T12:00:00Z"

	insertTestAssetAt(t, store, ownerID, "m-root", "", "root.jpg", ts, "timeline", AssetExif{})
	insertTestAssetAt(t, store, ownerID, "m-2025", "", "2025/a.jpg", ts, "timeline", AssetExif{})
	insertTestAssetAt(t, store, ownerID, "m-2025-12", "", "2025/12/b.jpg", ts, "timeline", AssetExif{})
	insertTestAssetAt(t, store, ownerID, "m-20250", "", "20250/c.jpg", ts, "timeline", AssetExif{})
	insertTestAssetAt(t, store, ownerID, "m-like-u", "", "trip_1/d.jpg", ts, "timeline", AssetExif{})
	insertTestAssetAt(t, store, ownerID, "m-like-x", "", "tripX1/e.jpg", ts, "timeline", AssetExif{})
	insertTestAssetAt(t, store, ownerID, "m-win", "", `win\sub\f.jpg`, ts, "timeline", AssetExif{})
	insertTestAssetAt(t, store, ownerID, "m-hidden", "", "2025/h.mov", ts, "hidden", AssetExif{})
	insertTestAssetAt(t, store, ownerID, "e-root", "nas", "cover.jpg", ts, "timeline", AssetExif{})
	insertTestAssetAt(t, store, ownerID, "e-sub", "nas", "2025/sub.jpg", ts, "timeline", AssetExif{})
	insertTestAssetAt(t, store, ownerID, "e-deep", "nas", "2025/01/deep.jpg", ts, "timeline", AssetExif{})

	cases := []struct {
		folder string
		want   []string
	}{
		{".", []string{"m-root"}},
		{"2025", []string{"m-2025"}},
		{"2025/12", []string{"m-2025-12"}},
		{"20250", []string{"m-20250"}},
		{"trip_1", []string{"m-like-u"}},
		{"win/sub", []string{"m-win"}},
		{"external/nas", []string{"e-root"}},
		{"external/nas/2025", []string{"e-sub"}},
		{"external/nas/2025/01", []string{"e-deep"}},
		{"nonexistent", []string{}},
	}
	for _, tc := range cases {
		rows, err := store.ListAssetsByFolder(ctx, ownerID, tc.folder)
		if err != nil {
			t.Fatalf("folder %q: %v", tc.folder, err)
		}
		if len(rows) != len(tc.want) {
			t.Fatalf("folder %q: want %v, got %d rows", tc.folder, tc.want, len(rows))
		}
		for i, w := range tc.want {
			if rows[i].Asset.ID != w {
				t.Fatalf("folder %q: want %v, got %q", tc.folder, tc.want, rows[i].Asset.ID)
			}
		}
	}
}

func TestListAlbumsAggregateAndCoverFallback(t *testing.T) {
	ctx := context.Background()
	store, ownerID := openTestStore(t)

	insertTestAssetAt(t, store, ownerID, "a1", "", "2026/01/a1.jpg", "2026-01-01T10:00:00Z", "timeline", AssetExif{})
	insertTestAssetAt(t, store, ownerID, "a2", "", "2026/01/a2.jpg", "2026-01-02T10:00:00Z", "timeline", AssetExif{})
	insertTestAssetAt(t, store, ownerID, "a3", "", "2026/01/a3.jpg", "2026-01-03T10:00:00Z", "timeline", AssetExif{})

	albWithCover, err := store.CreateAlbum(ctx, ownerID, "WithCover", "", []string{"a1", "a2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateAlbum(ctx, albWithCover.ID, ownerID, AlbumUpdate{ThumbnailAssetID: &[]string{"a1"}[0]}); err != nil {
		t.Fatal(err)
	}
	albFallback, err := store.CreateAlbum(ctx, ownerID, "Fallback", "", []string{"a2", "a3"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdateAlbum(ctx, albFallback.ID, ownerID, AlbumUpdate{ThumbnailAssetID: &[]string{"a2"}[0]}); err != nil {
		t.Fatal(err)
	}
	// Soft-delete explicit cover a2 so albFallback must fall back to latest active asset a3.
	if _, err := store.DeleteAssets(ctx, ownerID, []string{"a2"}, false); err != nil {
		t.Fatal(err)
	}

	albEmpty, err := store.CreateAlbum(ctx, ownerID, "Empty", "", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Active shared link on albWithCover, expired shared link on albEmpty.
	future := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339Nano)
	past := time.Now().UTC().Add(-24 * time.Hour).Format(time.RFC3339Nano)
	if _, err := store.CreateSharedLink(ctx, SharedLinkCreateInput{
		UserID: ownerID, Key: "active-key", Type: "ALBUM", AlbumID: albWithCover.ID, ExpiresAt: future, AllowDownload: true,
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateSharedLink(ctx, SharedLinkCreateInput{
		UserID: ownerID, Key: "expired-key", Type: "ALBUM", AlbumID: albEmpty.ID, ExpiresAt: past, AllowDownload: true,
	}, nil); err != nil {
		t.Fatal(err)
	}

	albums, err := store.ListAlbums(ctx, AlbumFilter{OwnerID: ownerID})
	if err != nil {
		t.Fatalf("ListAlbums: %v", err)
	}
	byID := make(map[string]Album, len(albums))
	for _, al := range albums {
		byID[al.ID] = al
	}

	got1 := byID[albWithCover.ID]
	if got1.AssetCount != 1 || got1.ResolvedThumbnailAssetID != "a1" || !got1.HasSharedLink {
		t.Fatalf("unexpected albWithCover: %+v", got1)
	}
	got2 := byID[albFallback.ID]
	if got2.AssetCount != 1 || got2.ResolvedThumbnailAssetID != "a3" || got2.HasSharedLink {
		t.Fatalf("unexpected albFallback: %+v", got2)
	}
	got3 := byID[albEmpty.ID]
	if got3.AssetCount != 0 || got3.ResolvedThumbnailAssetID != "" || got3.HasSharedLink {
		t.Fatalf("unexpected albEmpty: %+v", got3)
	}
}

func TestListAssetsMissingMediaAndSplitSync(t *testing.T) {
	ctx := context.Background()
	store, ownerID := openTestStore(t)

	// Verify ListAssetsMissingMedia excludes healthy/trashed assets and keeps hidden videos for _live.mp4 backfill.
	insertTestAssetAt(t, store, ownerID, "healthy-img", "", "2026/01/h.jpg", "2026-01-04T10:00:00Z", "timeline", AssetExif{Make: "Canon"})
	insertTestAssetAt(t, store, ownerID, "missing-thumb", "", "2026/01/mt.jpg", "2026-01-05T10:00:00Z", "timeline", AssetExif{})
	insertTestAssetAt(t, store, ownerID, "missing-prev", "", "2026/01/mp.jpg", "2026-01-06T10:00:00Z", "timeline", AssetExif{})
	insertTestAssetAt(t, store, ownerID, "hidden-live", "", "2026/01/live.mov", "2026-01-07T10:00:00Z", "hidden", AssetExif{})
	insertTestAssetAt(t, store, ownerID, "trashed-missing", "", "2026/01/tr.jpg", "2026-01-08T10:00:00Z", "timeline", AssetExif{})
	if _, err := store.DB().ExecContext(ctx, `UPDATE assets SET type = 'VIDEO', thumb_path = 't/l.jpg', preview_path = 'p/l.jpg' WHERE id = 'hidden-live'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE assets SET thumb_path = 't/h.jpg', preview_path = 'p/h.jpg' WHERE id = 'healthy-img'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE assets SET preview_path = 'p/mt.jpg' WHERE id = 'missing-thumb'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE assets SET thumb_path = 't/mp.jpg' WHERE id = 'missing-prev'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeleteAssets(ctx, ownerID, []string{"trashed-missing"}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE assets SET width = 1600, height = 1200 WHERE id = 'healthy-img'`); err != nil {
		t.Fatal(err)
	}

	missing, err := store.ListAssetsMissingMedia(ctx)
	if err != nil {
		t.Fatalf("ListAssetsMissingMedia: %v", err)
	}
	gotMissing := make(map[string]bool, len(missing))
	for _, e := range missing {
		gotMissing[e.ID] = true
	}
	if gotMissing["healthy-img"] || gotMissing["trashed-missing"] {
		t.Fatalf("healthy/trashed asset must not be returned by ListAssetsMissingMedia: %+v", gotMissing)
	}
	for _, want := range []string{"missing-thumb", "missing-prev", "hidden-live"} {
		if !gotMissing[want] {
			t.Fatalf("expected %s in ListAssetsMissingMedia, got %+v", want, gotMissing)
		}
	}

	syncAssets, err := store.ListAssetsForSync(ctx, ownerID, SyncCursor{}, 100)
	if err != nil {
		t.Fatalf("ListAssetsForSync: %v", err)
	}
	syncExifs, err := store.ListAssetExifsForSync(ctx, ownerID, SyncCursor{}, 100)
	if err != nil {
		t.Fatalf("ListAssetExifsForSync: %v", err)
	}
	if len(syncAssets) != len(syncExifs) {
		t.Fatalf("split sync count mismatch: assets=%d exifs=%d", len(syncAssets), len(syncExifs))
	}
	var foundHealthy bool
	for i := range syncAssets {
		if syncAssets[i].ID != syncExifs[i].AssetID || syncAssets[i].SyncSeq != syncExifs[i].SyncSeq {
			t.Fatalf("split sync row %d order mismatch: %s/%d vs %s/%d",
				i, syncAssets[i].ID, syncAssets[i].SyncSeq, syncExifs[i].AssetID, syncExifs[i].SyncSeq)
		}
		if syncExifs[i].AssetID == "healthy-img" {
			foundHealthy = true
			if syncExifs[i].Exif.Make != "Canon" || syncExifs[i].Width == nil || *syncExifs[i].Width != 1600 || syncExifs[i].Height == nil || *syncExifs[i].Height != 1200 {
				t.Fatalf("unexpected healthy-img exif sync row: %+v", syncExifs[i])
			}
		}
	}
	if !foundHealthy {
		t.Fatalf("healthy-img missing from ListAssetExifsForSync")
	}
}

func TestListExploreCitiesAndHeatmapAndMemories(t *testing.T) {
	ctx := context.Background()
	store, ownerID := openTestStore(t)

	insertTestAssetAt(t, store, ownerID, "c-sh-1", "", "2024/03/1.jpg", "2024-03-14T22:00:00Z", "timeline", AssetExif{City: "Shanghai", Country: "China"})
	insertTestAssetAt(t, store, ownerID, "c-sh-2", "", "2025/03/2.jpg", "2025-03-15T10:00:00Z", "timeline", AssetExif{City: "shanghai", Country: "China"})
	insertTestAssetAt(t, store, ownerID, "c-bj-1", "", "2026/03/3.jpg", "2026-03-16T00:00:00Z", "timeline", AssetExif{City: "Beijing", Country: "China"})

	cities, err := store.ListExploreCities(ctx, ownerID, false, 10)
	if err != nil {
		t.Fatalf("ListExploreCities: %v", err)
	}
	if len(cities) != 2 || cities[0].Count != 2 || cities[0].Cover.Asset.ID != "c-sh-2" || cities[1].Count != 1 {
		t.Fatalf("unexpected cities: %+v", cities)
	}

	// Half-open heatmap range: 2025-03-15..2026-03-15 includes c-sh-2 and excludes c-bj-1.
	series, total, err := store.GetCalendarHeatmap(ctx, ownerID, "2025-03-15", "2026-03-15", "Taken")
	if err != nil {
		t.Fatalf("GetCalendarHeatmap: %v", err)
	}
	if total != 1 || len(series) != 1 || series[0].Date != "2025-03-15" {
		t.Fatalf("unexpected heatmap: total=%d series=%+v", total, series)
	}

	// RefreshOnThisDayMemories pushes month/day filter in SQL while matching ±1 day UTC for local TZ.
	ref := time.Date(2026, 3, 15, 12, 0, 0, 0, time.Local)
	created, err := store.RefreshOnThisDayMemories(ctx, ref)
	if err != nil {
		t.Fatalf("RefreshOnThisDayMemories: %v", err)
	}
	if created == 0 {
		t.Fatalf("expected at least 1 on_this_day memory for 2025-03-15")
	}
}

func TestExplainQueryPlanUsesNewIndexes(t *testing.T) {
	ctx := context.Background()
	store, _ := openTestStore(t)

	checks := []struct {
		name  string
		query string
		want  string
	}{
		{
			name:  "search epoch order",
			query: `SELECT id FROM assets WHERE owner_id = 'u' AND deleted_at IS NULL AND visibility = 'timeline' AND local_date_epoch_ms >= 1000 ORDER BY local_date_epoch_ms DESC, id DESC LIMIT 50`,
			want:  "idx_assets_owner_timeline_epoch",
		},
		{
			name:  "live photo companion lookup",
			query: `SELECT id FROM assets WHERE live_photo_video_id = 'v1'`,
			want:  "idx_assets_live_photo_video_id",
		},
		{
			name:  "case-insensitive city lookup",
			query: `SELECT asset_id FROM asset_exif WHERE LOWER(city) = 'shanghai'`,
			want:  "idx_asset_exif_city_geo",
		},
		{
			name:  "file size sort",
			query: `SELECT asset_id FROM asset_exif ORDER BY file_size_in_byte DESC LIMIT 50`,
			want:  "idx_asset_exif_file_size",
		},
		{
			name:  "gps partial index",
			query: `SELECT asset_id FROM asset_exif WHERE latitude IS NOT NULL AND longitude IS NOT NULL AND latitude BETWEEN 30 AND 32`,
			want:  "idx_asset_exif_gps",
		},
		{
			name:  "sync cursor row-value seek",
			query: `SELECT id FROM assets WHERE owner_id = 'u' AND (sync_seq, id) > (10, 'a') ORDER BY sync_seq ASC, id ASC LIMIT 50`,
			want:  "idx_assets_owner_sync_id",
		},
	}

	for _, tc := range checks {
		rows, err := store.DB().QueryContext(ctx, "EXPLAIN QUERY PLAN "+tc.query)
		if err != nil {
			t.Fatalf("%s: explain failed: %v", tc.name, err)
		}
		var details []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				_ = rows.Close()
				t.Fatal(err)
			}
			details = append(details, detail)
		}
		_ = rows.Close()
		plan := strings.Join(details, " | ")
		if !strings.Contains(plan, tc.want) {
			t.Fatalf("%s: expected index %q in plan, got: %s", tc.name, tc.want, plan)
		}
	}
}

func TestConcurrentWritesSerializedWithoutBusy(t *testing.T) {
	ctx := context.Background()
	store, ownerID := openTestStore(t)

	sess, err := store.CreateSession(ctx, ownerID, "tok-1", "dev")
	if err != nil {
		t.Fatal(err)
	}
	key, err := store.CreateAPIKey(ctx, ownerID, "k1", "kh1", []string{"asset.read"})
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	run := func(fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(); err != nil {
				errCh <- err
			}
		}()
	}

	for i := 0; i < 8; i++ {
		i := i
		run(func() error {
			for j := 0; j < 10; j++ {
				store.TouchSession(ctx, sess.ID)
				name := fmt.Sprintf("k-%d-%d", i, j)
				if _, err := store.UpdateAPIKey(ctx, ownerID, key.ID, &name, nil); err != nil {
					return err
				}
			}
			return nil
		})
		run(func() error {
			for j := 0; j < 5; j++ {
				us, err := store.CreateUploadSession(ctx, UploadSession{
					UserID:        ownerID,
					TempPath:      fmt.Sprintf("/tmp/u-%d-%d", i, j),
					Checksum:      []byte(fmt.Sprintf("sum-%d-%d", i, j)),
					AssetMetaJSON: "{}",
					ExpiresAt:     time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano),
				})
				if err != nil {
					return err
				}
				if err := store.UpdateUploadSessionProgress(ctx, us.ID, ownerID, 128, nil); err != nil {
					return err
				}
				if _, err := store.DeleteUploadSession(ctx, us.ID, ownerID); err != nil {
					return err
				}
			}
			return nil
		})
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent write error: %v", err)
	}
}
