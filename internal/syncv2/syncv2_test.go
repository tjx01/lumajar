package syncv2

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/db"
)

type parsedEvent struct {
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
	Ack  string         `json:"ack"`
}

func openTestDB(t *testing.T) (*db.Store, db.User, db.Session) {
	t.Helper()
	store, err := db.Open(filepath.Join(t.TempDir(), "sync.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	user, err := store.CreateUser(context.Background(), "sync@example.com", "Sync User", "hash", true)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	sess, err := store.CreateSession(context.Background(), user.ID, db.HashToken("tok-1"), "test-device")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return store, user, sess
}

func parseEvents(t *testing.T, data []byte) []parsedEvent {
	t.Helper()
	var out []parsedEvent
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev parsedEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("decode JSONL %q: %v", line, err)
		}
		out = append(out, ev)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan JSONL: %v", err)
	}
	return out
}

func insertAsset(t *testing.T, store *db.Store, id, ownerID string, seq byte, origPath, deletedAt string) {
	t.Helper()
	sum := make([]byte, 20)
	copy(sum, id)
	sum[19] = seq
	if deletedAt != "" && origPath == "" {
		sum = []byte("deleted:" + id)
	}
	ts := "2026-08-01T12:00:00Z"
	var delPtr *string
	if deletedAt != "" {
		delPtr = &deletedAt
	}
	_, err := store.DB().ExecContext(context.Background(), `
		INSERT INTO assets (
			id, owner_id, type, original_path, original_file_name, checksum,
			file_created_at, file_modified_at, local_date_time, width, height,
			is_favorite, visibility, deleted_at, sync_seq, created_at, updated_at
		) VALUES (?, ?, 'IMAGE', ?, ?, ?, ?, ?, ?, 100, 80, 0, 'timeline', ?, ?, ?, ?)
	`, id, ownerID, origPath, id+".jpg", sum, ts, ts, ts, delPtr, int64(seq), ts, ts)
	if err != nil {
		t.Fatalf("insert asset %s: %v", id, err)
	}
}

func insertAlbum(t *testing.T, store *db.Store, id, ownerID, name string, seq int64, deletedAt string, pinned bool) {
	t.Helper()
	ts := "2026-08-01T12:00:00Z"
	var delPtr *string
	if deletedAt != "" {
		delPtr = &deletedAt
	}
	pinInt := 0
	if pinned {
		pinInt = 1
	}
	_, err := store.DB().ExecContext(context.Background(), `
		INSERT INTO albums (
			id, owner_id, name, description, "order", is_pinned, is_activity_enabled,
			created_at, updated_at, deleted_at, sync_seq
		) VALUES (?, ?, ?, '', 'desc', ?, 0, ?, ?, ?, ?)
	`, id, ownerID, name, pinInt, ts, ts, delPtr, seq)
	if err != nil {
		t.Fatalf("insert album %s: %v", id, err)
	}
}

func insertAlbumAsset(t *testing.T, store *db.Store, albumID, assetID string, seq int64, deletedAt string) {
	t.Helper()
	ts := "2026-08-01T12:00:00Z"
	var delPtr *string
	if deletedAt != "" {
		delPtr = &deletedAt
	}
	_, err := store.DB().ExecContext(context.Background(), `
		INSERT INTO album_assets (album_id, asset_id, created_at, deleted_at, sync_seq)
		VALUES (?, ?, ?, ?, ?)
	`, albumID, assetID, ts, delPtr, seq)
	if err != nil {
		t.Fatalf("insert album_asset (%s,%s): %v", albumID, assetID, err)
	}
}

func TestApplyAcksAtomicResetAndMonotonicity(t *testing.T) {
	store, _, sess := openTestDB(t)
	ctx := context.Background()
	eng := New(store, Options{})

	// Seed initial cursors.
	if err := eng.ApplyAcks(ctx, sess.ID, []string{"UserV1:10", "AssetV2:20"}); err != nil {
		t.Fatalf("seed acks: %v", err)
	}

	// Invalid batch with SyncResetV1 must not clear existing cursors.
	if err := eng.ApplyAcks(ctx, sess.ID, []string{"SyncResetV1:1", "AssetV2:bad"}); !errors.Is(err, ErrInvalidAck) {
		t.Fatalf("expected ErrInvalidAck, got %v", err)
	}
	got, err := eng.GetAcks(ctx, sess.ID)
	if err != nil {
		t.Fatalf("get acks: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("invalid batch must not modify acks, got %+v", got)
	}

	// Oversized batch -> ErrTooManyAcks.
	tooMany := make([]string, MaxAckBatch+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("AssetV2:%d", i+1)
	}
	if err := eng.ApplyAcks(ctx, sess.ID, tooMany); !errors.Is(err, ErrTooManyAcks) {
		t.Fatalf("expected ErrTooManyAcks, got %v", err)
	}

	// Mixed reset batch clears prior entries and keeps max of subsequent entries atomically.
	if err := eng.ApplyAcks(ctx, sess.ID, []string{"UserV1:99", "SyncResetV1:1", "AssetV2:5", "AssetV2:2"}); err != nil {
		t.Fatalf("mixed reset acks: %v", err)
	}
	got, err = eng.GetAcks(ctx, sess.ID)
	if err != nil {
		t.Fatalf("get acks after reset: %v", err)
	}
	if len(got) != 1 || got[0].Type != EntityAssetV2 || got[0].Ack != "AssetV2:5" {
		t.Fatalf("expected only AssetV2:5, got %+v", got)
	}

	// Lower ack never regresses cursor; higher ack advances it.
	if err := eng.ApplyAcks(ctx, sess.ID, []string{"AssetV2:3"}); err != nil {
		t.Fatalf("lower ack: %v", err)
	}
	got, _ = eng.GetAcks(ctx, sess.ID)
	if len(got) != 1 || got[0].Ack != "AssetV2:5" {
		t.Fatalf("cursor regressed: %+v", got)
	}
	if err := eng.ApplyAcks(ctx, sess.ID, []string{"AssetV2:9"}); err != nil {
		t.Fatalf("higher ack: %v", err)
	}
	got, _ = eng.GetAcks(ctx, sess.ID)
	if len(got) != 1 || got[0].Ack != "AssetV2:9" {
		t.Fatalf("cursor failed to advance: %+v", got)
	}

	// Concurrent readers must never see an empty sync_acks table during atomic reset+upsert.
	stop := make(chan struct{})
	var emptySeen atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				acks, err := store.GetSyncAcks(ctx, sess.ID)
				if err != nil {
					t.Errorf("concurrent GetSyncAcks error: %v", err)
					return
				}
				if len(acks) == 0 {
					emptySeen.Store(true)
					return
				}
			}
		}
	}()
	for i := 1; i <= 50; i++ {
		if err := store.ApplySyncAcks(ctx, sess.ID, true, map[string]int64{EntityAssetV2: int64(i)}); err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("atomic reset+upsert %d failed: %v", i, err)
		}
	}
	close(stop)
	wg.Wait()
	if emptySeen.Load() {
		t.Fatalf("concurrent reader observed empty sync_acks between reset and upsert")
	}

	// Standalone SyncResetV1 clears all cursors without persisting SyncResetV1.
	if err := eng.ApplyAcks(ctx, sess.ID, []string{"SyncResetV1:1"}); err != nil {
		t.Fatalf("standalone reset: %v", err)
	}
	got, _ = eng.GetAcks(ctx, sess.ID)
	if len(got) != 0 {
		t.Fatalf("expected empty acks after standalone reset, got %+v", got)
	}
}

func TestStreamPaginationSameSyncSeqNoMissNoDup(t *testing.T) {
	store, user, sess := openTestDB(t)
	ctx := context.Background()
	eng := New(store, Options{
		BatchSize: 2,
		Now:       func() time.Time { return time.Unix(0, 123456789) },
	})

	// 5 active assets sharing sync_seq=100, 5 tombstones sharing sync_seq=200.
	assetIDs := []string{"asset-a", "asset-b", "asset-c", "asset-d", "asset-e"}
	for _, id := range assetIDs {
		insertAsset(t, store, id, user.ID, 100, "2026/"+id+".jpg", "")
	}
	delAssetIDs := []string{"del-a", "del-b", "del-c", "del-d", "del-e"}
	for _, id := range delAssetIDs {
		insertAsset(t, store, id, user.ID, 200, "", "2026-08-02T00:00:00Z")
	}

	// 5 albums sharing sync_seq=300, 5 deleted albums sharing sync_seq=400.
	albumIDs := []string{"alb-1", "alb-2", "alb-3", "alb-4", "alb-5"}
	for i, id := range albumIDs {
		insertAlbum(t, store, id, user.ID, fmt.Sprintf("Album %d", i), 300, "", i%2 == 0)
	}
	delAlbumIDs := []string{"dalb-1", "dalb-2", "dalb-3", "dalb-4", "dalb-5"}
	for i, id := range delAlbumIDs {
		insertAlbum(t, store, id, user.ID, fmt.Sprintf("Deleted %d", i), 400, "2026-08-03T00:00:00Z", false)
	}

	// 5 active album_assets across 2 albums sharing sync_seq=500.
	wantActiveAA := []string{
		"alb-1:asset-a", "alb-1:asset-b", "alb-1:asset-c",
		"alb-2:asset-a", "alb-2:asset-b",
	}
	for _, pair := range wantActiveAA {
		al, as, _ := strings.Cut(pair, ":")
		insertAlbumAsset(t, store, al, as, 500, "")
	}
	// 5 deleted album_assets across 2 albums sharing sync_seq=600.
	wantDelAA := []string{
		"alb-3:asset-a", "alb-3:asset-b", "alb-4:asset-a",
		"alb-4:asset-b", "alb-4:asset-c",
	}
	for _, pair := range wantDelAA {
		al, as, _ := strings.Cut(pair, ":")
		insertAlbumAsset(t, store, al, as, 600, "2026-08-04T00:00:00Z")
	}

	var buf bytes.Buffer
	flushes := 0
	err := eng.Stream(ctx, StreamRequest{
		SessionID: sess.ID,
		User:      user,
		Types:     []string{"AssetsV2", "AssetExifsV1", "AlbumsV2", "AlbumsV3", "AlbumUsersV1", "AlbumToAssetsV1"},
	}, &buf, func() { flushes++ })
	if err != nil {
		t.Fatalf("stream failed: %v", err)
	}
	if flushes < 10 {
		t.Fatalf("expected multiple incremental batch flushes with BatchSize=2, got %d", flushes)
	}

	events := parseEvents(t, buf.Bytes())
	var gotAssets, gotDelAssets, gotExifs, gotAlbV2, gotAlbV3, gotDelAlb, gotAA, gotDelAA []string
	var typeRuns []string
	for _, ev := range events {
		if len(typeRuns) == 0 || typeRuns[len(typeRuns)-1] != ev.Type {
			typeRuns = append(typeRuns, ev.Type)
		}
		switch ev.Type {
		case EntityAssetV2:
			gotAssets = append(gotAssets, ev.Data["id"].(string))
		case EntityAssetDeleteV1:
			gotDelAssets = append(gotDelAssets, ev.Data["assetId"].(string))
		case EntityAssetExifV1:
			gotExifs = append(gotExifs, ev.Data["assetId"].(string))
		case EntityAlbumV2:
			gotAlbV2 = append(gotAlbV2, ev.Data["id"].(string))
		case EntityAlbumV3:
			gotAlbV3 = append(gotAlbV3, ev.Data["id"].(string))
		case EntityAlbumDeleteV1:
			gotDelAlb = append(gotDelAlb, ev.Data["albumId"].(string))
		case EntityAlbumToAssetV1:
			gotAA = append(gotAA, ev.Data["albumId"].(string)+":"+ev.Data["assetId"].(string))
		case EntityAlbumToAssetDelete:
			gotDelAA = append(gotDelAA, ev.Data["albumId"].(string)+":"+ev.Data["assetId"].(string))
		}
	}

	// Verify each entity type is emitted in one contiguous block and AlbumDeleteV1 appears once.
	wantRuns := []string{
		EntityAssetV2,
		EntityAssetDeleteV1,
		EntityAssetExifV1,
		EntityAlbumV2,
		EntityAlbumV3,
		EntityAlbumDeleteV1,
		EntityAlbumUserV1,
		EntityAlbumUserDeleteV1,
		EntityAlbumToAssetV1,
		EntityAlbumToAssetDelete,
		EntityCompleteV1,
	}
	if !slices.Equal(typeRuns, wantRuns) {
		t.Fatalf("contiguous event runs mismatch:\n got: %v\nwant: %v", typeRuns, wantRuns)
	}

	if !slices.Equal(gotAssets, assetIDs) {
		t.Fatalf("AssetV2 mismatch: got=%v want=%v", gotAssets, assetIDs)
	}
	if !slices.Equal(gotDelAssets, delAssetIDs) {
		t.Fatalf("AssetDeleteV1 mismatch: got=%v want=%v", gotDelAssets, delAssetIDs)
	}
	if !slices.Equal(gotExifs, assetIDs) {
		t.Fatalf("AssetExifV1 mismatch: got=%v want=%v", gotExifs, assetIDs)
	}
	if !slices.Equal(gotAlbV2, albumIDs) || !slices.Equal(gotAlbV3, albumIDs) {
		t.Fatalf("AlbumV2/V3 mismatch: v2=%v v3=%v want=%v", gotAlbV2, gotAlbV3, albumIDs)
	}
	if !slices.Equal(gotDelAlb, delAlbumIDs) {
		t.Fatalf("AlbumDeleteV1 mismatch: got=%v want=%v", gotDelAlb, delAlbumIDs)
	}
	if !slices.Equal(gotAA, wantActiveAA) {
		t.Fatalf("AlbumToAssetV1 mismatch: got=%v want=%v", gotAA, wantActiveAA)
	}
	if !slices.Equal(gotDelAA, wantDelAA) {
		t.Fatalf("AlbumToAssetDeleteV1 mismatch: got=%v want=%v", gotDelAA, wantDelAA)
	}

	// Acking the equal-seq watermarks must suppress all already-synced rows on the next stream.
	if err := eng.ApplyAcks(ctx, sess.ID, []string{
		"AssetV2:100", "AssetDeleteV1:200", "AssetExifV1:100",
		"AlbumV2:300", "AlbumV3:300", "AlbumDeleteV1:400",
		"AlbumUserV1:300", "AlbumUserDeleteV1:400",
		"AlbumToAssetV1:500", "AlbumToAssetDeleteV1:600",
	}); err != nil {
		t.Fatalf("apply acks: %v", err)
	}
	var resync bytes.Buffer
	if err := eng.Stream(ctx, StreamRequest{
		SessionID: sess.ID,
		User:      user,
		Types:     []string{"AssetsV2", "AssetExifsV1", "AlbumsV2", "AlbumsV3", "AlbumUsersV1", "AlbumToAssetsV1"},
	}, &resync, nil); err != nil {
		t.Fatalf("resync failed: %v", err)
	}
	resyncEvents := parseEvents(t, resync.Bytes())
	if len(resyncEvents) != 1 || resyncEvents[0].Type != EntityCompleteV1 {
		t.Fatalf("expected only SyncCompleteV1 after acking equal-seq watermarks, got %+v", resyncEvents)
	}
}

func TestStreamADR0002AndAlbumsSemantics(t *testing.T) {
	store, user, sess := openTestDB(t)
	ctx := context.Background()
	eng := New(store, Options{BatchSize: 10})

	insertAsset(t, store, "active-1", user.ID, 1, "2026/active.jpg", "")
	insertAsset(t, store, "trashed-1", user.ID, 2, "2026/trashed.jpg", "2026-08-02T00:00:00Z")
	insertAsset(t, store, "tomb-1", user.ID, 3, "", "2026-08-03T00:00:00Z")
	insertAlbum(t, store, "alb-1", user.ID, "Trips", 10, "", true)
	insertAlbum(t, store, "alb-del", user.ID, "Old", 11, "2026-08-04T00:00:00Z", false)

	var buf bytes.Buffer
	if err := eng.Stream(ctx, StreamRequest{
		SessionID: sess.ID,
		User:      user,
		Types:     []string{"AssetsV2", "AssetExifsV1", "AlbumsV2", "AlbumsV3"},
	}, &buf, nil); err != nil {
		t.Fatalf("stream failed: %v", err)
	}

	events := parseEvents(t, buf.Bytes())
	assetDeletedAt := make(map[string]any)
	var tombDeletes, exifIDs []string
	var albV2HasPinned, albV3HasPinned bool
	var albDelCount int
	for _, ev := range events {
		switch ev.Type {
		case EntityAssetV2:
			assetDeletedAt[ev.Data["id"].(string)] = ev.Data["deletedAt"]
		case EntityAssetDeleteV1:
			tombDeletes = append(tombDeletes, ev.Data["assetId"].(string))
		case EntityAssetExifV1:
			exifIDs = append(exifIDs, ev.Data["assetId"].(string))
		case EntityAlbumV2:
			_, albV2HasPinned = ev.Data["isPinned"]
		case EntityAlbumV3:
			if v, ok := ev.Data["isPinned"].(bool); ok && v {
				albV3HasPinned = true
			}
		case EntityAlbumDeleteV1:
			albDelCount++
		}
	}
	if len(assetDeletedAt) != 2 || assetDeletedAt["active-1"] != nil || assetDeletedAt["trashed-1"] == nil {
		t.Fatalf("ADR-0002 AssetV2 mismatch: %+v", assetDeletedAt)
	}
	if !slices.Equal(tombDeletes, []string{"tomb-1"}) {
		t.Fatalf("expected only tomb-1 in AssetDeleteV1, got %v", tombDeletes)
	}
	if !slices.Equal(exifIDs, []string{"active-1", "trashed-1"}) {
		t.Fatalf("expected EXIF for active and trashed only, got %v", exifIDs)
	}
	if albV2HasPinned || !albV3HasPinned {
		t.Fatalf("expected isPinned absent in AlbumV2 (%v) and true in AlbumV3 (%v)", albV2HasPinned, albV3HasPinned)
	}
	if albDelCount != 1 {
		t.Fatalf("expected AlbumDeleteV1 emitted once for AlbumsV2+AlbumsV3, got %d", albDelCount)
	}
}

func TestStreamMidStreamErrorOmitsComplete(t *testing.T) {
	store, user, sess := openTestDB(t)
	eng := New(store, Options{BatchSize: 2})

	for i := 1; i <= 5; i++ {
		insertAsset(t, store, fmt.Sprintf("a-%d", i), user.ID, byte(i), fmt.Sprintf("2026/%d.jpg", i), "")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var buf bytes.Buffer
	flushCount := 0
	err := eng.Stream(ctx, StreamRequest{
		SessionID: sess.ID,
		User:      user,
		Types:     []string{"AssetsV2"},
	}, &buf, func() {
		flushCount++
		if flushCount == 1 {
			cancel()
		}
	})
	if err == nil {
		t.Fatalf("expected error after mid-stream context cancellation")
	}

	events := parseEvents(t, buf.Bytes())
	if len(events) != 2 {
		t.Fatalf("expected first batch (2 AssetV2 events) written before abort, got %+v", events)
	}
	for _, ev := range events {
		if ev.Type == EntityCompleteV1 {
			t.Fatalf("must not emit SyncCompleteV1 after mid-stream error")
		}
	}
}

type failingAfterNWriter struct {
	limit   int
	written int
	buf     bytes.Buffer
}

func (w *failingAfterNWriter) Write(p []byte) (int, error) {
	if w.written+len(p) > w.limit {
		return 0, errors.New("broken pipe")
	}
	w.written += len(p)
	return w.buf.Write(p)
}

func TestStreamBufferedFlushPropagatesErrorAndOmitsComplete(t *testing.T) {
	store, user, sess := openTestDB(t)
	eng := New(store, Options{BatchSize: 50})

	// Seed 120 assets so total JSONL exceeds the 32 KiB bufio.Writer buffer.
	for i := 1; i <= 120; i++ {
		id := fmt.Sprintf("bulk-%03d", i)
		sum := make([]byte, 20)
		copy(sum, id)
		ts := "2026-08-01T12:00:00Z"
		if _, err := store.DB().ExecContext(context.Background(), `
			INSERT INTO assets (
				id, owner_id, type, original_path, original_file_name, checksum,
				file_created_at, file_modified_at, local_date_time, width, height,
				is_favorite, visibility, sync_seq, created_at, updated_at
			) VALUES (?, ?, 'IMAGE', ?, ?, ?, ?, ?, ?, 100, 80, 0, 'timeline', ?, ?, ?)
		`, id, user.ID, "2026/"+id+".jpg", id+".jpg", sum, ts, ts, ts, int64(i), ts, ts); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}

	// Happy path: full output > 32 KiB streams completely with exact asset + exif counts.
	var full bytes.Buffer
	flushes := 0
	if err := eng.Stream(context.Background(), StreamRequest{
		SessionID: sess.ID,
		User:      user,
		Types:     []string{"AssetsV2", "AssetExifsV1"},
	}, &full, func() { flushes++ }); err != nil {
		t.Fatalf("full buffered stream failed: %v", err)
	}
	if full.Len() <= streamBufSize {
		t.Fatalf("expected payload > %d bytes, got %d", streamBufSize, full.Len())
	}
	events := parseEvents(t, full.Bytes())
	var nAssets, nExifs, nComplete int
	for _, ev := range events {
		switch ev.Type {
		case EntityAssetV2:
			nAssets++
		case EntityAssetExifV1:
			nExifs++
		case EntityCompleteV1:
			nComplete++
		}
	}
	if nAssets != 120 || nExifs != 120 || nComplete != 1 {
		t.Fatalf("unexpected counts: assets=%d exifs=%d complete=%d", nAssets, nExifs, nComplete)
	}

	// Failure path: flush error midway propagates and never emits SyncCompleteV1.
	fw := &failingAfterNWriter{limit: 1024}
	err := eng.Stream(context.Background(), StreamRequest{
		SessionID: sess.ID,
		User:      user,
		Types:     []string{"AssetsV2"},
	}, fw, nil)
	if err == nil {
		t.Fatalf("expected flush write error to propagate")
	}
	if strings.Contains(fw.buf.String(), EntityCompleteV1) {
		t.Fatalf("must not emit SyncCompleteV1 when writer flush fails")
	}
}
