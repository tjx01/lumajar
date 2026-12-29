package db

import (
	"context"
	"crypto/sha1"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func openTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "lumajar.db"))
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	user, err := store.CreateUser(context.Background(), "u@example.com", "hash", "Owner", true)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return store, user.ID
}

func insertTestAsset(t *testing.T, store *Store, ownerID, id, vis, liveVideoID string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	sum := sha1.Sum([]byte(id))
	assetType := "IMAGE"
	if vis == "hidden" {
		assetType = "VIDEO"
	}
	_, _, err := store.CreateAsset(context.Background(), Asset{
		ID:               id,
		OwnerID:          ownerID,
		Type:             assetType,
		OriginalPath:     "2026/12/" + id + ".bin",
		OriginalFileName: id + ".bin",
		Checksum:         sum[:],
		LivePhotoVideoID: liveVideoID,
		FileCreatedAt:    now,
		FileModifiedAt:   now,
		LocalDateTime:    now,
		Visibility:       vis,
	}, AssetExif{AssetID: id})
	if err != nil {
		t.Fatalf("insert asset %s: %v", id, err)
	}
}

func TestUpdateAssetsRejectsHiddenVisibilityTransitions(t *testing.T) {
	ctx := context.Background()
	store, ownerID := openTestStore(t)

	insertTestAsset(t, store, ownerID, "comp-1", "hidden", "")
	insertTestAsset(t, store, ownerID, "img-1", "timeline", "comp-1")

	hidden := "hidden"
	if _, _, err := store.UpdateAssets(ctx, ownerID, []string{"img-1"}, AssetPatch{Visibility: &hidden}); !errors.Is(err, ErrInvalidVisibility) {
		t.Fatalf("expected ErrInvalidVisibility setting timeline->hidden, got %v", err)
	}

	timeline := "timeline"
	if _, _, err := store.UpdateAssets(ctx, ownerID, []string{"comp-1"}, AssetPatch{Visibility: &timeline}); !errors.Is(err, ErrInvalidVisibility) {
		t.Fatalf("expected ErrInvalidVisibility setting hidden->timeline, got %v", err)
	}

	archive := "archive"
	if n, _, err := store.UpdateAssets(ctx, ownerID, []string{"img-1"}, AssetPatch{Visibility: &archive}); err != nil || n != 1 {
		t.Fatalf("expected timeline->archive to succeed, n=%d err=%v", n, err)
	}
}

func TestLivePhotoCompanionCascadeOrdering(t *testing.T) {
	ctx := context.Background()
	store, ownerID := openTestStore(t)

	insertTestAsset(t, store, ownerID, "comp-2", "hidden", "")
	insertTestAsset(t, store, ownerID, "img-2", "timeline", "comp-2")

	// Soft-delete parent: hidden companion must stay un-trashed (matching Immich).
	deleted, err := store.DeleteAssets(ctx, ownerID, []string{"img-2"}, false)
	if err != nil {
		t.Fatalf("soft delete: %v", err)
	}
	if len(deleted) != 1 || deleted[0].ID != "img-2" {
		t.Fatalf("expected only parent soft-deleted, got %+v", deleted)
	}
	parentAfterSoft, _, _, err := store.GetAsset(ctx, "img-2", ownerID)
	if err != nil {
		t.Fatalf("get parent after soft delete: %v", err)
	}
	compAfterSoft, _, _, err := store.GetAsset(ctx, "comp-2", ownerID)
	if err != nil {
		t.Fatalf("get companion after soft delete: %v", err)
	}
	if parentAfterSoft.DeletedAt == "" {
		t.Fatalf("expected parent deleted_at set after soft delete")
	}
	if compAfterSoft.DeletedAt != "" || compAfterSoft.Visibility != "hidden" {
		t.Fatalf("expected companion active and hidden after soft delete, got deletedAt=%q vis=%q", compAfterSoft.DeletedAt, compAfterSoft.Visibility)
	}

	// Restore parent: count=1.
	restored, _, err := store.RestoreTrashedAssets(ctx, ownerID, false, []string{"img-2"})
	if err != nil || restored != 1 {
		t.Fatalf("restore: count=%d err=%v", restored, err)
	}

	// Historical fallback: if companion was previously soft-deleted alongside parent, restore brings companion back first.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `UPDATE assets SET deleted_at = ? WHERE id IN ('img-2', 'comp-2')`, now); err != nil {
		t.Fatalf("seed historical trashed pair: %v", err)
	}
	restored, _, err = store.RestoreTrashedAssets(ctx, ownerID, false, []string{"img-2"})
	if err != nil || restored != 1 {
		t.Fatalf("historical restore: count=%d err=%v", restored, err)
	}
	parent, _, _, err := store.GetAsset(ctx, "img-2", ownerID)
	if err != nil {
		t.Fatalf("get parent: %v", err)
	}
	comp, _, _, err := store.GetAsset(ctx, "comp-2", ownerID)
	if err != nil {
		t.Fatalf("get companion: %v", err)
	}
	if parent.DeletedAt != "" || comp.DeletedAt != "" {
		t.Fatalf("expected both restored, parent.DeletedAt=%q comp.DeletedAt=%q", parent.DeletedAt, comp.DeletedAt)
	}
	if comp.SyncSeq >= parent.SyncSeq {
		t.Fatalf("expected companion sync_seq (%d) < parent sync_seq (%d)", comp.SyncSeq, parent.SyncSeq)
	}

	// Force-delete parent: both become Tombstones, parent before companion.
	purged, err := store.DeleteAssets(ctx, ownerID, []string{"img-2"}, true)
	if err != nil {
		t.Fatalf("force delete: %v", err)
	}
	if len(purged) != 2 || purged[0].ID != "img-2" || purged[1].ID != "comp-2" {
		t.Fatalf("unexpected purge order: %+v", purged)
	}
	if _, _, _, err := store.GetAsset(ctx, "img-2", ownerID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected tombstone img-2 to return ErrNotFound, got %v", err)
	}
	if _, _, _, err := store.GetAsset(ctx, "comp-2", ownerID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected tombstone comp-2 to return ErrNotFound, got %v", err)
	}
}

func TestMigrateHealsTrashedLivePhotoCompanions(t *testing.T) {
	ctx := context.Background()
	store, ownerID := openTestStore(t)

	// Pair 1: trashed parent + historically soft-deleted hidden companion -> companion healed, parent stays trashed.
	insertTestAsset(t, store, ownerID, "comp-trashed-p", "hidden", "")
	insertTestAsset(t, store, ownerID, "img-trashed-p", "timeline", "comp-trashed-p")

	// Pair 2: active parent + historically soft-deleted hidden companion -> companion healed.
	insertTestAsset(t, store, ownerID, "comp-active-p", "hidden", "")
	insertTestAsset(t, store, ownerID, "img-active-p", "timeline", "comp-active-p")

	// Pair 3: tombstone parent + soft-deleted hidden companion -> untouched.
	insertTestAsset(t, store, ownerID, "comp-tomb-p", "hidden", "")
	insertTestAsset(t, store, ownerID, "img-tomb-p", "timeline", "comp-tomb-p")

	// Orphan hidden video (unreferenced) -> untouched.
	insertTestAsset(t, store, ownerID, "comp-orphan", "hidden", "")

	// Cross-user reference: owner B's soft-deleted hidden companion referenced by owner A's active asset -> untouched.
	otherUser, err := store.CreateUser(ctx, "other@example.com", "Other", "hash", false)
	if err != nil {
		t.Fatalf("create other user: %v", err)
	}
	insertTestAsset(t, store, otherUser.ID, "comp-cross-owner", "hidden", "")
	insertTestAsset(t, store, ownerID, "img-cross-owner", "timeline", "comp-cross-owner")

	oldDel := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
		UPDATE assets SET deleted_at = ?
		WHERE id IN ('comp-trashed-p', 'img-trashed-p', 'comp-active-p', 'comp-tomb-p', 'comp-orphan', 'comp-cross-owner')
	`, oldDel); err != nil {
		t.Fatalf("seed historical deleted_at: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `
		UPDATE assets SET original_path = '', deleted_at = ?, checksum = ?
		WHERE id = 'img-tomb-p'
	`, oldDel, []byte("deleted:img-tomb-p")); err != nil {
		t.Fatalf("seed tombstone parent: %v", err)
	}

	var beforeSeq1, beforeSeq2, beforeCrossSeq int64
	if err := store.DB().QueryRowContext(ctx, `SELECT sync_seq FROM assets WHERE id = 'comp-trashed-p'`).Scan(&beforeSeq1); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT sync_seq FROM assets WHERE id = 'comp-active-p'`).Scan(&beforeSeq2); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT sync_seq FROM assets WHERE id = 'comp-cross-owner'`).Scan(&beforeCrossSeq); err != nil {
		t.Fatal(err)
	}

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("first migrate heal failed: %v", err)
	}

	c1, _, _, err := store.GetAsset(ctx, "comp-trashed-p", ownerID)
	if err != nil {
		t.Fatal(err)
	}
	if c1.DeletedAt != "" || c1.SyncSeq <= beforeSeq1 {
		t.Fatalf("expected comp-trashed-p healed with bumped seq: got del=%q seq=%d (before=%d)", c1.DeletedAt, c1.SyncSeq, beforeSeq1)
	}
	p1, _, _, err := store.GetAsset(ctx, "img-trashed-p", ownerID)
	if err != nil || p1.DeletedAt == "" {
		t.Fatalf("expected parent img-trashed-p to stay trashed, got %+v err=%v", p1, err)
	}

	c2, _, _, err := store.GetAsset(ctx, "comp-active-p", ownerID)
	if err != nil {
		t.Fatal(err)
	}
	if c2.DeletedAt != "" || c2.SyncSeq <= beforeSeq2 {
		t.Fatalf("expected comp-active-p healed with bumped seq: got del=%q seq=%d (before=%d)", c2.DeletedAt, c2.SyncSeq, beforeSeq2)
	}

	c3, _, _, err := store.GetAsset(ctx, "comp-tomb-p", ownerID)
	if err != nil || c3.DeletedAt == "" {
		t.Fatalf("expected comp-tomb-p (tombstone parent) untouched, got del=%q err=%v", c3.DeletedAt, err)
	}
	c4, _, _, err := store.GetAsset(ctx, "comp-orphan", ownerID)
	if err != nil || c4.DeletedAt == "" {
		t.Fatalf("expected comp-orphan untouched, got del=%q err=%v", c4.DeletedAt, err)
	}
	cCross, _, _, err := store.GetAsset(ctx, "comp-cross-owner", otherUser.ID)
	if err != nil || cCross.DeletedAt == "" || cCross.SyncSeq != beforeCrossSeq {
		t.Fatalf("expected cross-owner companion untouched: del=%q seq=%d (before=%d) err=%v", cCross.DeletedAt, cCross.SyncSeq, beforeCrossSeq, err)
	}

	// Second Migrate must be a no-op (idempotent).
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("second migrate failed: %v", err)
	}
	c1Again, _, _, err := store.GetAsset(ctx, "comp-trashed-p", ownerID)
	if err != nil || c1Again.SyncSeq != c1.SyncSeq {
		t.Fatalf("expected idempotent heal without bumping seq: before=%d after=%d err=%v", c1.SyncSeq, c1Again.SyncSeq, err)
	}
}
