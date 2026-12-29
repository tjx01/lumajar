package syncv2

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"

	"github.com/tjx01/lumajar/internal/db"
)

func TestAssetMetadataSyncV2OrderCompositeCursorAndTombstone(t *testing.T) {
	store, user, sess := openTestDB(t)
	ctx := context.Background()

	other, err := store.CreateUser(ctx, "other@example.com", "Other", "hash", false)
	if err != nil {
		t.Fatalf("create other user: %v", err)
	}

	insertAsset(t, store, "asset-a", user.ID, 1, "2026/08/a.jpg", "")
	insertAsset(t, store, "asset-b", user.ID, 2, "2026/08/b.jpg", "")
	insertAsset(t, store, "asset-other", other.ID, 3, "2026/08/other.jpg", "")

	// Insert rows sharing the same sync_seq to exercise the (sync_seq, asset_id, key) composite cursor.
	ts := "2026-08-01T12:00:00.000Z"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("exec %s: %v", q, err)
		}
	}
	exec(`INSERT INTO asset_metadata (asset_id, key, value_json, updated_at, deleted_at, sync_seq) VALUES (?, ?, ?, ?, NULL, ?)`, "asset-a", "k1", `{"v":1}`, ts, 10)
	exec(`INSERT INTO asset_metadata (asset_id, key, value_json, updated_at, deleted_at, sync_seq) VALUES (?, ?, ?, ?, NULL, ?)`, "asset-a", "k2", `{"v":2}`, ts, 10)
	exec(`INSERT INTO asset_metadata (asset_id, key, value_json, updated_at, deleted_at, sync_seq) VALUES (?, ?, ?, ?, NULL, ?)`, "asset-b", "k1", `{"v":3}`, ts, 10)
	exec(`INSERT INTO asset_metadata (asset_id, key, value_json, updated_at, deleted_at, sync_seq) VALUES (?, ?, ?, ?, ?, ?)`, "asset-a", "k3", `{"v":4}`, ts, ts, 11)
	exec(`INSERT INTO asset_metadata (asset_id, key, value_json, updated_at, deleted_at, sync_seq) VALUES (?, ?, ?, ?, NULL, ?)`, "asset-other", "secret", `{"v":99}`, ts, 12)
	exec(`UPDATE sync_sequence SET value = 12 WHERE id = 1`)

	// Re-run migration / reopen to confirm sync_sequence picks up MAX(sync_seq) from asset_metadata.
	dbPath := filepath.Join(t.TempDir(), "reopen.db")
	st2, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("open reopen db: %v", err)
	}
	u2, err := st2.CreateUser(ctx, "u2@example.com", "U2", "hash", true)
	if err != nil {
		t.Fatal(err)
	}
	insertAsset(t, st2, "asset-r", u2.ID, 1, "2026/08/r.jpg", "")
	if _, err := st2.DB().ExecContext(ctx, `INSERT INTO asset_metadata (asset_id, key, value_json, updated_at, deleted_at, sync_seq) VALUES (?, ?, ?, ?, NULL, ?)`, "asset-r", "high", `{"n":1}`, ts, 500); err != nil {
		t.Fatal(err)
	}
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err = db.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer func() { _ = st2.Close() }()
	var seqVal int64
	if err := st2.DB().QueryRowContext(ctx, `SELECT value FROM sync_sequence WHERE id = 1`).Scan(&seqVal); err != nil {
		t.Fatal(err)
	}
	if seqVal < 500 {
		t.Fatalf("expected sync_sequence >= 500 after reopen, got %d", seqVal)
	}

	eng := New(store, Options{BatchSize: 2})
	var buf bytes.Buffer
	if err := eng.Stream(ctx, StreamRequest{
		SessionID: sess.ID,
		User:      user,
		Reset:     true,
		Types:     []string{"AssetExifsV1", "AssetMetadataV1", "StacksV1"},
	}, &buf, nil); err != nil {
		t.Fatalf("stream failed: %v", err)
	}

	events := parseEvents(t, buf.Bytes())
	var types []string
	var activeKeys []string
	var deletedKeys []string
	for _, ev := range events {
		types = append(types, ev.Type)
		switch ev.Type {
		case EntityAssetMetadataV1:
			activeKeys = append(activeKeys, ev.Data["assetId"].(string)+":"+ev.Data["key"].(string))
		case EntityAssetMetadataDeleteV1:
			deletedKeys = append(deletedKeys, ev.Data["assetId"].(string)+":"+ev.Data["key"].(string))
		}
	}

	if len(activeKeys) != 3 || activeKeys[0] != "asset-a:k1" || activeKeys[1] != "asset-a:k2" || activeKeys[2] != "asset-b:k1" {
		t.Fatalf("unexpected active metadata order/filtering: %v", activeKeys)
	}
	if len(deletedKeys) != 1 || deletedKeys[0] != "asset-a:k3" {
		t.Fatalf("unexpected deleted metadata items: %v", deletedKeys)
	}

	// Verify AssetExifV1 appears before AssetMetadataV1, and AssetMetadataV1 block precedes AssetMetadataDeleteV1.
	lastExif, firstMeta, lastMeta, firstDel := -1, -1, -1, -1
	for i, typ := range types {
		switch typ {
		case EntityAssetExifV1:
			lastExif = i
		case EntityAssetMetadataV1:
			if firstMeta == -1 {
				firstMeta = i
			}
			lastMeta = i
		case EntityAssetMetadataDeleteV1:
			if firstDel == -1 {
				firstDel = i
			}
		}
	}
	if !(lastExif < firstMeta && lastMeta < firstDel) {
		t.Fatalf("unexpected block ordering: %v", types)
	}

	// Ack current cursors and verify permanent asset purge tombstones its active metadata rows.
	if err := eng.ApplyAcks(ctx, sess.ID, []string{
		FormatAck(EntityAssetMetadataV1, 10),
		FormatAck(EntityAssetMetadataDeleteV1, 11),
	}); err != nil {
		t.Fatalf("apply acks failed: %v", err)
	}
	if _, err := store.DeleteAssets(ctx, user.ID, []string{"asset-a"}, true); err != nil {
		t.Fatalf("force delete asset-a failed: %v", err)
	}

	buf.Reset()
	if err := eng.Stream(ctx, StreamRequest{
		SessionID: sess.ID,
		User:      user,
		Reset:     false,
		Types:     []string{"AssetMetadataV1"},
	}, &buf, nil); err != nil {
		t.Fatalf("incremental stream failed: %v", err)
	}
	incEvents := parseEvents(t, buf.Bytes())
	var incDeleted []string
	for _, ev := range incEvents {
		if ev.Type == EntityAssetMetadataV1 {
			t.Fatalf("did not expect active AssetMetadataV1 after purge: %v", ev)
		}
		if ev.Type == EntityAssetMetadataDeleteV1 {
			incDeleted = append(incDeleted, ev.Data["assetId"].(string)+":"+ev.Data["key"].(string))
		}
	}
	if len(incDeleted) != 2 || incDeleted[0] != "asset-a:k1" || incDeleted[1] != "asset-a:k2" {
		t.Fatalf("expected tombstone deletes for asset-a k1/k2, got %v", incDeleted)
	}
}
