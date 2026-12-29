package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	MaxAssetMetadataKeys       = 32
	MaxAssetMetadataValueBytes = 64 * 1024
)

var ErrMetadataKeyLimitExceeded = errors.New("asset metadata key limit exceeded")

type AssetMetadata struct {
	AssetID   string
	Key       string
	ValueJSON string
	UpdatedAt string
	DeletedAt string
	SyncSeq   int64
}

type AssetMetadataUpsertItem struct {
	AssetID   string
	Key       string
	ValueJSON string
}

type AssetMetadataRef struct {
	AssetID string
	Key     string
}

type AssetMetadataSyncCursor struct {
	Seq     int64
	AssetID string
	Key     string
}

func syncAssetMetadataCursorClause(cursor AssetMetadataSyncCursor, limit int) (string, []any) {
	var clause string
	var args []any
	if cursor.AssetID != "" || cursor.Key != "" {
		clause = "AND (m.sync_seq, m.asset_id, m.key) > (?, ?, ?) ORDER BY m.sync_seq ASC, m.asset_id ASC, m.key ASC"
		args = []any{cursor.Seq, cursor.AssetID, cursor.Key}
	} else {
		clause = "AND m.sync_seq > ? ORDER BY m.sync_seq ASC, m.asset_id ASC, m.key ASC"
		args = []any{cursor.Seq}
	}
	if limit > 0 {
		clause += " LIMIT ?"
		args = append(args, limit)
	}
	return clause, args
}

func checkAssetAccessibleConn(ctx context.Context, conn *sql.Conn, ownerID, assetID string, allowLocked bool) (bool, error) {
	var vis string
	err := conn.QueryRowContext(ctx, `
		SELECT visibility FROM assets
		WHERE id = ? AND owner_id = ? AND `+sqlNotTombstone, assetID, ownerID).Scan(&vis)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("check asset %s: %w", assetID, err)
	}
	locked, err := isAssetOrParentLockedConn(ctx, conn, assetID, ownerID, vis)
	if err != nil {
		return false, err
	}
	if locked && !allowLocked {
		return false, ErrAssetLocked
	}
	return locked, nil
}

// CheckAssetAccess verifies assetID belongs to ownerID, is not a Tombstone, and enforces locked isolation.
// It returns true when the target (or its Live Photo parent) is locked and access was permitted.
func (s *Store) CheckAssetAccess(ctx context.Context, ownerID, assetID string, allowLocked bool) (bool, error) {
	var vis string
	err := s.db.QueryRowContext(ctx, `
		SELECT visibility FROM assets
		WHERE id = ? AND owner_id = ? AND `+sqlNotTombstone, assetID, ownerID).Scan(&vis)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, fmt.Errorf("check asset %s: %w", assetID, err)
	}
	locked := vis == "locked"
	if vis == "hidden" {
		locked, err = s.IsAssetOrParentLocked(ctx, ownerID, assetID)
		if err != nil {
			return false, err
		}
	}
	if locked && !allowLocked {
		return false, ErrAssetLocked
	}
	return locked, nil
}

// ListAssetMetadata returns active metadata entries for one accessible asset ordered by key ASC.
func (s *Store) ListAssetMetadata(ctx context.Context, ownerID, assetID string, allowLocked bool) ([]AssetMetadata, bool, error) {
	locked, err := s.CheckAssetAccess(ctx, ownerID, assetID, allowLocked)
	if err != nil {
		return nil, false, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT asset_id, key, value_json, updated_at, COALESCE(deleted_at, ''), sync_seq
		FROM asset_metadata
		WHERE asset_id = ? AND deleted_at IS NULL
		ORDER BY key ASC
	`, assetID)
	if err != nil {
		return nil, false, fmt.Errorf("list asset_metadata: %w", err)
	}
	defer rows.Close()

	out := make([]AssetMetadata, 0)
	for rows.Next() {
		var m AssetMetadata
		if err := rows.Scan(&m.AssetID, &m.Key, &m.ValueJSON, &m.UpdatedAt, &m.DeletedAt, &m.SyncSeq); err != nil {
			return nil, false, fmt.Errorf("scan asset_metadata: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("iterate asset_metadata: %w", err)
	}
	return out, locked, nil
}

// GetAssetMetadataKey returns a single active metadata entry for an accessible asset.
func (s *Store) GetAssetMetadataKey(ctx context.Context, ownerID, assetID, key string, allowLocked bool) (AssetMetadata, bool, error) {
	locked, err := s.CheckAssetAccess(ctx, ownerID, assetID, allowLocked)
	if err != nil {
		return AssetMetadata{}, false, err
	}
	var m AssetMetadata
	err = s.db.QueryRowContext(ctx, `
		SELECT asset_id, key, value_json, updated_at, COALESCE(deleted_at, ''), sync_seq
		FROM asset_metadata
		WHERE asset_id = ? AND key = ? AND deleted_at IS NULL
	`, assetID, key).Scan(&m.AssetID, &m.Key, &m.ValueJSON, &m.UpdatedAt, &m.DeletedAt, &m.SyncSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return AssetMetadata{}, locked, ErrNotFound
	}
	if err != nil {
		return AssetMetadata{}, false, fmt.Errorf("get asset_metadata key: %w", err)
	}
	return m, locked, nil
}

// UpsertAssetMetadataBulk atomically validates ownership, lock state, and the per-asset 32-key cap,
// then upserts all items and advances sync_seq for each written row.
func (s *Store) UpsertAssetMetadataBulk(ctx context.Context, ownerID string, items []AssetMetadataUpsertItem, allowLocked bool) ([]AssetMetadata, bool, error) {
	if len(items) == 0 {
		return []AssetMetadata{}, false, nil
	}
	var out []AssetMetadata
	var touchedLocked bool
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		// Validate every target asset before mutating anything.
		checkedAssets := make(map[string]bool)
		pendingNewKeys := make(map[string]map[string]struct{})
		for _, item := range items {
			if _, seen := checkedAssets[item.AssetID]; !seen {
				locked, err := checkAssetAccessibleConn(ctx, conn, ownerID, item.AssetID, allowLocked)
				if err != nil {
					return err
				}
				checkedAssets[item.AssetID] = locked
				if locked {
					touchedLocked = true
				}
			}
			if pendingNewKeys[item.AssetID] == nil {
				pendingNewKeys[item.AssetID] = make(map[string]struct{})
			}
			pendingNewKeys[item.AssetID][item.Key] = struct{}{}
		}

		// Enforce the 32 active-key limit per asset across existing rows plus newly added keys.
		for assetID, keys := range pendingNewKeys {
			rows, err := conn.QueryContext(ctx, `
				SELECT key FROM asset_metadata
				WHERE asset_id = ? AND deleted_at IS NULL
			`, assetID)
			if err != nil {
				return fmt.Errorf("count active asset_metadata keys for %s: %w", assetID, err)
			}
			active := make(map[string]struct{})
			for rows.Next() {
				var k string
				if err := rows.Scan(&k); err != nil {
					_ = rows.Close()
					return fmt.Errorf("scan active asset_metadata key: %w", err)
				}
				active[k] = struct{}{}
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return fmt.Errorf("iterate active asset_metadata keys: %w", err)
			}
			_ = rows.Close()

			for k := range keys {
				active[k] = struct{}{}
			}
			if len(active) > MaxAssetMetadataKeys {
				return ErrMetadataKeyLimitExceeded
			}
		}

		now := s.nowTime().UTC().Format("2006-01-02T15:04:05.000Z")
		out = make([]AssetMetadata, 0, len(items))
		for _, item := range items {
			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				INSERT INTO asset_metadata (asset_id, key, value_json, updated_at, deleted_at, sync_seq)
				VALUES (?, ?, ?, ?, NULL, ?)
				ON CONFLICT(asset_id, key) DO UPDATE SET
					value_json = excluded.value_json,
					updated_at = excluded.updated_at,
					deleted_at = NULL,
					sync_seq = excluded.sync_seq
			`, item.AssetID, item.Key, item.ValueJSON, now, seq); err != nil {
				return fmt.Errorf("upsert asset_metadata (%s, %s): %w", item.AssetID, item.Key, err)
			}
			out = append(out, AssetMetadata{
				AssetID:   item.AssetID,
				Key:       item.Key,
				ValueJSON: item.ValueJSON,
				UpdatedAt: now,
				SyncSeq:   seq,
			})
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return out, touchedLocked, nil
}

// DeleteAssetMetadataBulk validates ownership and lock state for all referenced assets, then
// soft-deletes any active matching keys and bumps sync_seq. Missing keys are idempotent no-ops.
func (s *Store) DeleteAssetMetadataBulk(ctx context.Context, ownerID string, items []AssetMetadataRef, allowLocked bool) (bool, error) {
	if len(items) == 0 {
		return false, nil
	}
	var touchedLocked bool
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		checkedAssets := make(map[string]struct{})
		for _, item := range items {
			if _, seen := checkedAssets[item.AssetID]; seen {
				continue
			}
			locked, err := checkAssetAccessibleConn(ctx, conn, ownerID, item.AssetID, allowLocked)
			if err != nil {
				return err
			}
			checkedAssets[item.AssetID] = struct{}{}
			if locked {
				touchedLocked = true
			}
		}

		now := s.nowTime().UTC().Format("2006-01-02T15:04:05.000Z")
		for _, item := range items {
			var exists int
			err := conn.QueryRowContext(ctx, `
				SELECT 1 FROM asset_metadata
				WHERE asset_id = ? AND key = ? AND deleted_at IS NULL
			`, item.AssetID, item.Key).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("check asset_metadata (%s, %s): %w", item.AssetID, item.Key, err)
			}
			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				UPDATE asset_metadata
				SET deleted_at = ?, updated_at = ?, sync_seq = ?
				WHERE asset_id = ? AND key = ? AND deleted_at IS NULL
			`, now, now, seq, item.AssetID, item.Key); err != nil {
				return fmt.Errorf("soft-delete asset_metadata (%s, %s): %w", item.AssetID, item.Key, err)
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return touchedLocked, nil
}

// GetAssetsHasMetadataMap returns the subset of assetIDs owned by ownerID that have at least one active metadata entry.
func (s *Store) GetAssetsHasMetadataMap(ctx context.Context, ownerID string, assetIDs []string) (map[string]bool, error) {
	unique := dedupeTrimmedIDs(assetIDs)
	out := make(map[string]bool, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	const chunkSize = 200
	for start := 0; start < len(unique); start += chunkSize {
		end := start + chunkSize
		if end > len(unique) {
			end = len(unique)
		}
		chunk := unique[start:end]
		ph := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)+1)
		args = append(args, ownerID)
		for i, id := range chunk {
			ph[i] = "?"
			args = append(args, id)
		}
		query := fmt.Sprintf(`
			SELECT DISTINCT m.asset_id
			FROM asset_metadata m
			JOIN assets a ON a.id = m.asset_id
			WHERE a.owner_id = ? AND m.deleted_at IS NULL AND m.asset_id IN (%s)
		`, strings.Join(ph, ","))
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("query assets hasMetadata: %w", err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("scan hasMetadata asset_id: %w", err)
			}
			out[id] = true
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("iterate hasMetadata asset_ids: %w", err)
		}
		_ = rows.Close()
	}
	return out, nil
}

// tombstoneAssetMetadataForAssetConn soft-deletes all active metadata keys for a purged Tombstone asset
// and advances sync_seq for each so Sync v2 emits AssetMetadataDeleteV1.
func tombstoneAssetMetadataForAssetConn(ctx context.Context, conn *sql.Conn, assetID, now string) error {
	rows, err := conn.QueryContext(ctx, `
		SELECT key FROM asset_metadata
		WHERE asset_id = ? AND deleted_at IS NULL
		ORDER BY key ASC
	`, assetID)
	if err != nil {
		return fmt.Errorf("list asset_metadata for purged asset %s: %w", assetID, err)
	}
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan asset_metadata key for purged asset %s: %w", assetID, err)
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate asset_metadata keys for purged asset %s: %w", assetID, err)
	}
	_ = rows.Close()

	for _, k := range keys {
		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE asset_metadata
			SET deleted_at = ?, updated_at = ?, sync_seq = ?
			WHERE asset_id = ? AND key = ? AND deleted_at IS NULL
		`, now, now, seq, assetID, k); err != nil {
			return fmt.Errorf("tombstone asset_metadata (%s, %s): %w", assetID, k, err)
		}
	}
	return nil
}

func (s *Store) ListAssetMetadataForSync(ctx context.Context, ownerID string, cursor AssetMetadataSyncCursor, limit int) ([]AssetMetadata, error) {
	clause, cursorArgs := syncAssetMetadataCursorClause(cursor, limit)
	args := append([]any{ownerID}, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.asset_id, m.key, m.value_json, m.updated_at, COALESCE(m.deleted_at, ''), m.sync_seq
		FROM asset_metadata m
		JOIN assets a ON a.id = m.asset_id
		WHERE a.owner_id = ? AND `+sqlANotTombstone+` AND m.deleted_at IS NULL `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query asset_metadata for sync: %w", err)
	}
	defer rows.Close()

	out := make([]AssetMetadata, 0)
	for rows.Next() {
		var m AssetMetadata
		if err := rows.Scan(&m.AssetID, &m.Key, &m.ValueJSON, &m.UpdatedAt, &m.DeletedAt, &m.SyncSeq); err != nil {
			return nil, fmt.Errorf("scan sync asset_metadata: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sync asset_metadata: %w", err)
	}
	return out, nil
}

func (s *Store) ListDeletedAssetMetadataForSync(ctx context.Context, ownerID string, cursor AssetMetadataSyncCursor, limit int) ([]AssetMetadata, error) {
	clause, cursorArgs := syncAssetMetadataCursorClause(cursor, limit)
	args := append([]any{ownerID}, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.asset_id, m.key, m.value_json, m.updated_at, COALESCE(m.deleted_at, ''), m.sync_seq
		FROM asset_metadata m
		JOIN assets a ON a.id = m.asset_id
		WHERE a.owner_id = ? AND m.deleted_at IS NOT NULL `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query deleted asset_metadata for sync: %w", err)
	}
	defer rows.Close()

	out := make([]AssetMetadata, 0)
	for rows.Next() {
		var m AssetMetadata
		if err := rows.Scan(&m.AssetID, &m.Key, &m.ValueJSON, &m.UpdatedAt, &m.DeletedAt, &m.SyncSeq); err != nil {
			return nil, fmt.Errorf("scan deleted sync asset_metadata: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deleted sync asset_metadata: %w", err)
	}
	return out, nil
}

// GetAssetsForJobs loads all requested unique non-tombstone assets owned by ownerID, preserving request order.
// Returns ErrNotFound if any ID is missing, unowned, or a Tombstone, and ErrAssetLocked if allowLocked is false and any is locked.
func (s *Store) GetAssetsForJobs(ctx context.Context, ownerID string, ids []string, allowLocked bool) ([]Asset, bool, error) {
	if len(ids) == 0 {
		return nil, false, nil
	}
	byID := make(map[string]Asset, len(ids))
	const chunkSize = 200
	for start := 0; start < len(ids); start += chunkSize {
		end := start + chunkSize
		if end > len(ids) {
			end = len(ids)
		}
		chunk := ids[start:end]
		ph := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)+1)
		args = append(args, ownerID)
		for i, id := range chunk {
			ph[i] = "?"
			args = append(args, id)
		}
		query := fmt.Sprintf(`
			SELECT id, owner_id, type, external_library, original_path, original_file_name, checksum,
			       COALESCE(thumb_path, ''), COALESCE(preview_path, ''),
			       COALESCE(edited_thumb_path, ''), COALESCE(edited_preview_path, ''), edited_width, edited_height,
			       COALESCE(thumbhash, ''),
			       COALESCE(live_photo_video_id, ''), COALESCE(stack_id, ''), file_created_at, file_modified_at, local_date_time,
			       width, height, duration, is_favorite, visibility, COALESCE(deleted_at, ''),
			       sync_seq, created_at, updated_at
			FROM assets
			WHERE owner_id = ? AND %s AND id IN (%s)
		`, sqlNotTombstone, strings.Join(ph, ","))
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, false, fmt.Errorf("query assets for jobs: %w", err)
		}
		for rows.Next() {
			var a Asset
			var favInt int
			var width, height, editedWidth, editedHeight sql.NullInt64
			var duration sql.NullString
			if err := rows.Scan(
				&a.ID, &a.OwnerID, &a.Type, &a.ExternalLibrary, &a.OriginalPath, &a.OriginalFileName, &a.Checksum,
				&a.ThumbPath, &a.PreviewPath,
				&a.EditedThumbPath, &a.EditedPreviewPath, &editedWidth, &editedHeight,
				&a.Thumbhash,
				&a.LivePhotoVideoID, &a.StackID, &a.FileCreatedAt, &a.FileModifiedAt, &a.LocalDateTime,
				&width, &height, &duration, &favInt, &a.Visibility, &a.DeletedAt,
				&a.SyncSeq, &a.CreatedAt, &a.UpdatedAt,
			); err != nil {
				_ = rows.Close()
				return nil, false, fmt.Errorf("scan asset for job: %w", err)
			}
			a.IsFavorite = favInt != 0
			if width.Valid {
				v := int(width.Int64)
				a.Width = &v
			}
			if height.Valid {
				v := int(height.Int64)
				a.Height = &v
			}
			if editedWidth.Valid {
				v := int(editedWidth.Int64)
				a.EditedWidth = &v
			}
			if editedHeight.Valid {
				v := int(editedHeight.Int64)
				a.EditedHeight = &v
			}
			if duration.Valid {
				v := duration.String
				a.Duration = &v
			}
			byID[a.ID] = a
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, false, fmt.Errorf("iterate assets for jobs: %w", err)
		}
		_ = rows.Close()
	}

	out := make([]Asset, 0, len(ids))
	for _, id := range ids {
		a, ok := byID[id]
		if !ok {
			return nil, false, ErrNotFound
		}
		out = append(out, a)
	}
	hasLocked, err := s.HasLockedAssets(ctx, ownerID, ids)
	if err != nil {
		return nil, false, err
	}
	if hasLocked && !allowLocked {
		return nil, false, ErrAssetLocked
	}
	return out, hasLocked, nil
}

// ClearAssetThumbnails clears thumb_path, preview_path, and thumbhash for the given owned non-tombstone assets
// and advances sync_seq inside one write transaction. Returns prior rows so callers can remove old derivative files.
func (s *Store) ClearAssetThumbnails(ctx context.Context, ownerID string, ids []string) ([]Asset, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var prior []Asset
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		now := s.nowTime().Format(time.RFC3339Nano)
		for _, id := range ids {
			var a Asset
			err := conn.QueryRowContext(ctx, `
				SELECT id, owner_id, type, external_library, original_path,
				       COALESCE(thumb_path, ''), COALESCE(preview_path, ''), visibility
				FROM assets
				WHERE id = ? AND owner_id = ? AND `+sqlNotTombstone, id, ownerID).Scan(&a.ID, &a.OwnerID, &a.Type, &a.ExternalLibrary, &a.OriginalPath, &a.ThumbPath, &a.PreviewPath, &a.Visibility)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("read asset %s before clearing thumbnails: %w", id, err)
			}
			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				UPDATE assets
				SET thumb_path = NULL,
				    preview_path = NULL,
				    thumbhash = NULL,
				    sync_seq = ?,
				    updated_at = ?
				WHERE id = ? AND owner_id = ? AND `+sqlNotTombstone, seq, now, id, ownerID); err != nil {
				return fmt.Errorf("clear thumbnails for asset %s: %w", id, err)
			}
			prior = append(prior, a)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return prior, nil
}

// UpdateAssetRefreshedMetadata merges freshly extracted EXIF, dimensions, file size, and video duration
// into an existing non-tombstone asset while preserving any non-empty user description and advancing sync_seq.
func (s *Store) UpdateAssetRefreshedMetadata(ctx context.Context, id string, width, height *int, duration *string, exif AssetExif) error {
	return s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var originalPath string
		if err := conn.QueryRowContext(ctx, `SELECT original_path FROM assets WHERE id = ?`, id).Scan(&originalPath); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("check asset before metadata refresh: %w", err)
		}
		if originalPath == "" {
			return ErrTombstone
		}
		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		now := s.nowTime().Format(time.RFC3339Nano)
		if _, err := conn.ExecContext(ctx, `
			UPDATE assets
			SET width = COALESCE(?, width),
			    height = COALESCE(?, height),
			    duration = COALESCE(?, duration),
			    sync_seq = ?,
			    updated_at = ?
			WHERE id = ? AND `+sqlNotTombstone, width, height, duration, seq, now, id); err != nil {
			return fmt.Errorf("update refreshed metadata for asset %s: %w", id, err)
		}
		exif.AssetID = id
		return upsertExifConn(ctx, conn, exif)
	})
}
