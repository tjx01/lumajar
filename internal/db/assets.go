package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Shared SQL predicates encoding ADR-0002 (Trash vs Tombstone), ADR-0003 (hidden Live Photo companions),
// and ADR-0006 (Locked Asset isolation).
const (
	sqlNotTombstone    = "original_path <> ''"
	sqlNotTrashed      = "deleted_at IS NULL AND original_path <> ''"
	sqlTrashedOnly     = "deleted_at IS NOT NULL AND original_path <> ''"
	sqlActiveVisible   = "deleted_at IS NULL AND original_path <> '' AND visibility <> 'hidden'"
	sqlActiveNonLocked = "deleted_at IS NULL AND original_path <> '' AND visibility NOT IN ('hidden', 'locked')"

	sqlANotTombstone    = "a.original_path <> ''"
	sqlANotTrashed      = "a.deleted_at IS NULL AND a.original_path <> ''"
	sqlAActiveVisible   = "a.deleted_at IS NULL AND a.original_path <> '' AND a.visibility <> 'hidden'"
	sqlAActiveNonLocked = "a.deleted_at IS NULL AND a.original_path <> '' AND a.visibility NOT IN ('hidden', 'locked')"
)

// ErrInvalidVisibility indicates an attempt to set or clear a hidden Live Photo companion's visibility via PATCH.
var ErrInvalidVisibility = errors.New("cannot change visibility to or from hidden")

// ErrExternalAssetReadOnly rejects deleting read-only External Assets per ADR-0004.
var ErrExternalAssetReadOnly = errors.New("external library assets are read-only and cannot be deleted")

// ErrAssetLocked rejects un-elevated access or mutation of Locked Assets per ADR-0006.
var ErrAssetLocked = errors.New("asset is locked")

// ErrPinCodeNotSet rejects moving assets into Locked Folder before a PIN code is configured.
var ErrPinCodeNotSet = errors.New("pin code is not set")

type Asset struct {
	ID               string
	OwnerID          string
	Type             string
	ExternalLibrary  string
	OriginalPath     string
	OriginalFileName string
	Checksum         []byte
	ThumbPath         string
	PreviewPath       string
	EditedThumbPath   string
	EditedPreviewPath string
	EditedWidth       *int
	EditedHeight      *int
	Thumbhash         string
	LivePhotoVideoID string
	StackID          string
	FileCreatedAt    string
	FileModifiedAt   string
	LocalDateTime    string
	Width            *int
	Height           *int
	Duration         *string
	IsFavorite       bool
	Visibility       string
	DeletedAt        string
	SyncSeq          int64
	CreatedAt        string
	UpdatedAt        string
}

func (a Asset) IsEdited() bool {
	return a.EditedWidth != nil && a.EditedHeight != nil
}

type AssetExif struct {
	AssetID          string
	FileSizeInByte   *int64
	Make             string
	Model            string
	LensModel        string
	DateTimeOriginal string
	TimeZone         string
	Latitude         *float64
	Longitude        *float64
	Orientation      string
	FPS              *float64
	ISO              *int
	FNumber          *float64
	ExposureTime     string
	FocalLength      *float64
	Description      string
	City             string
	State            string
	Country          string
}

type AssetPatch struct {
	IsFavorite       *bool
	Visibility       *string
	FileCreatedAt    *string
	LocalDateTime    *string
	DateTimeOriginal *string
	Description      *string
	AllowLocked      bool
}

type AssetSummary struct {
	ID        string
	OwnerID   string
	DeletedAt string
}

func nextSyncSeqConn(ctx context.Context, conn *sql.Conn) (int64, error) {
	var seq int64
	if err := conn.QueryRowContext(ctx, `
		UPDATE sync_sequence SET value = value + 1 WHERE id = 1 RETURNING value
	`).Scan(&seq); err != nil {
		return 0, fmt.Errorf("allocate sync_seq: %w", err)
	}
	return seq, nil
}

// withWriteTx acquires a write lock up front with BEGIN IMMEDIATE so SQLite waits via busy_timeout
// instead of failing immediately with SQLITE_BUSY on a deferred read-to-write upgrade.
func (s *Store) withWriteTx(ctx context.Context, fn func(conn *sql.Conn) error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire sqlite conn: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("begin immediate: %w", err)
	}
	if err := fn(conn); err != nil {
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

func isUniqueConstraintErr(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "unique constraint")
}

func (s *Store) CheckAssetChecksums(ctx context.Context, checksums [][]byte) (map[string]AssetSummary, error) {
	out := make(map[string]AssetSummary, len(checksums))
	if len(checksums) == 0 {
		return out, nil
	}
	// Chunk queries so large bulk checks stay well under SQLite's bind parameter limit.
	const chunkSize = 200
	for start := 0; start < len(checksums); start += chunkSize {
		end := start + chunkSize
		if end > len(checksums) {
			end = len(checksums)
		}
		chunk := checksums[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, sum := range chunk {
			placeholders[i] = "?"
			args[i] = sum
		}
		query := fmt.Sprintf(
			`SELECT id, owner_id, checksum, COALESCE(deleted_at, '') FROM assets WHERE checksum IN (%s)`,
			strings.Join(placeholders, ","),
		)
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("query asset checksums: %w", err)
		}
		for rows.Next() {
			var sum []byte
			var a AssetSummary
			if err := rows.Scan(&a.ID, &a.OwnerID, &sum, &a.DeletedAt); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("scan asset checksum: %w", err)
			}
			out[string(sum)] = a
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("iterate asset checksums: %w", err)
		}
		_ = rows.Close()
	}
	return out, nil
}

func (s *Store) GetAssetByChecksum(ctx context.Context, checksum []byte) (Asset, error) {
	var a Asset
	err := s.scanAssetRow(s.db.QueryRowContext(ctx, `
		SELECT id, owner_id, type, external_library, original_path, original_file_name, checksum,
		       COALESCE(thumb_path, ''), COALESCE(preview_path, ''),
		       COALESCE(edited_thumb_path, ''), COALESCE(edited_preview_path, ''), edited_width, edited_height,
		       COALESCE(thumbhash, ''),
		       COALESCE(live_photo_video_id, ''), COALESCE(stack_id, ''), file_created_at, file_modified_at, local_date_time,
		       width, height, duration, is_favorite, visibility, COALESCE(deleted_at, ''),
		       sync_seq, created_at, updated_at
		FROM assets WHERE checksum = ?
	`, checksum), &a)
	return a, err
}

func (s *Store) CreateAsset(ctx context.Context, a Asset, exif AssetExif) (Asset, bool, error) {
	if a.ID == "" {
		id, err := NewUUIDv4()
		if err != nil {
			return Asset{}, false, fmt.Errorf("generate asset id: %w", err)
		}
		a.ID = id
	}
	if a.Visibility == "" {
		a.Visibility = "timeline"
	}
	now := s.nowTime().Format(time.RFC3339Nano)
	if a.CreatedAt == "" {
		a.CreatedAt = now
	}
	if a.UpdatedAt == "" {
		a.UpdatedAt = now
	}
	exif.AssetID = a.ID

	var result Asset
	var isDup bool
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		// Check inside BEGIN IMMEDIATE so duplicate uploads return the existing row without bumping sync_seq.
		var existing Asset
		err := s.scanAssetRow(conn.QueryRowContext(ctx, `
			SELECT id, owner_id, type, external_library, original_path, original_file_name, checksum,
			       COALESCE(thumb_path, ''), COALESCE(preview_path, ''),
			       COALESCE(edited_thumb_path, ''), COALESCE(edited_preview_path, ''), edited_width, edited_height,
			       COALESCE(thumbhash, ''),
			       COALESCE(live_photo_video_id, ''), COALESCE(stack_id, ''), file_created_at, file_modified_at, local_date_time,
			       width, height, duration, is_favorite, visibility, COALESCE(deleted_at, ''),
			       sync_seq, created_at, updated_at
			FROM assets WHERE checksum = ?
		`, a.Checksum), &existing)
		if err == nil {
			result = existing
			isDup = true
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}

		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		a.SyncSeq = seq

		favInt := 0
		if a.IsFavorite {
			favInt = 1
		}
		_, err = conn.ExecContext(ctx, `
			INSERT INTO assets (
				id, owner_id, type, external_library, original_path, original_file_name, checksum,
				thumb_path, preview_path, thumbhash, live_photo_video_id,
				file_created_at, file_modified_at, local_date_time, local_date_epoch_ms,
				width, height, duration, is_favorite, visibility, deleted_at,
				sync_seq, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, ?)
		`,
			a.ID, a.OwnerID, a.Type, a.ExternalLibrary, a.OriginalPath, a.OriginalFileName, a.Checksum,
			nullIfEmpty(a.ThumbPath), nullIfEmpty(a.PreviewPath), nullIfEmpty(a.Thumbhash), nullIfEmpty(a.LivePhotoVideoID),
			a.FileCreatedAt, a.FileModifiedAt, a.LocalDateTime, localDateEpochMS(a.LocalDateTime),
			a.Width, a.Height, a.Duration, favInt, a.Visibility,
			a.SyncSeq, a.CreatedAt, a.UpdatedAt,
		)
		if err != nil {
			if isUniqueConstraintErr(err) {
				return ErrAlreadyExists
			}
			return fmt.Errorf("insert asset: %w", err)
		}

		if err := upsertExifConn(ctx, conn, exif); err != nil {
			return err
		}
		result = a
		return nil
	})
	if err != nil {
		return Asset{}, false, err
	}
	return result, isDup, nil
}

func (s *Store) GetAsset(ctx context.Context, id, ownerID string) (Asset, AssetExif, User, error) {
	row, err := scanSearchAssetRow(s.db.QueryRowContext(ctx, searchAssetSelectCols+`
		WHERE a.id = ? AND a.owner_id = ? AND `+sqlANotTombstone, id, ownerID))
	if errors.Is(err, sql.ErrNoRows) {
		return Asset{}, AssetExif{}, User{}, ErrNotFound
	}
	if err != nil {
		return Asset{}, AssetExif{}, User{}, fmt.Errorf("get asset: %w", err)
	}
	return row.Asset, row.Exif, row.Owner, nil
}

// GetAssetMediaInfo fetches only the 15 single-table columns needed to authorize and serve
// media routes (/thumbnail, /original, /video/playback), avoiding the 3-table asset/exif/user JOIN.
func (s *Store) GetAssetMediaInfo(ctx context.Context, assetID, ownerID string) (Asset, error) {
	var a Asset
	var editedW, editedH sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT id, owner_id, type, visibility, original_path, original_file_name,
		       external_library, COALESCE(thumb_path, ''), COALESCE(preview_path, ''),
		       COALESCE(deleted_at, ''), edited_width, edited_height,
		       COALESCE(edited_thumb_path, ''), COALESCE(edited_preview_path, ''),
		       sync_seq
		FROM assets
		WHERE id = ? AND owner_id = ? AND `+sqlNotTombstone, assetID, ownerID).Scan(
		&a.ID, &a.OwnerID, &a.Type, &a.Visibility, &a.OriginalPath, &a.OriginalFileName,
		&a.ExternalLibrary, &a.ThumbPath, &a.PreviewPath,
		&a.DeletedAt, &editedW, &editedH,
		&a.EditedThumbPath, &a.EditedPreviewPath,
		&a.SyncSeq,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Asset{}, ErrNotFound
	}
	if err != nil {
		return Asset{}, fmt.Errorf("get asset media info: %w", err)
	}
	if editedW.Valid {
		v := int(editedW.Int64)
		a.EditedWidth = &v
	}
	if editedH.Valid {
		v := int(editedH.Int64)
		a.EditedHeight = &v
	}
	return a, nil
}

func (s *Store) UpdateAssetMedia(ctx context.Context, id string, width, height *int, thumbPath, previewPath string, exif AssetExif) error {
	return s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var originalPath string
		if err := conn.QueryRowContext(ctx, `SELECT original_path FROM assets WHERE id = ?`, id).Scan(&originalPath); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("check asset before media update: %w", err)
		}
		// Only tombstones (original_path = '') drop media writes; Trashed Assets keep thumbnails for restore.
		if originalPath == "" {
			return ErrTombstone
		}

		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		now := s.nowTime().Format(time.RFC3339Nano)
		_, err = conn.ExecContext(ctx, `
			UPDATE assets
			SET width = COALESCE(?, width),
			    height = COALESCE(?, height),
			    thumb_path = CASE WHEN ? <> '' THEN ? ELSE thumb_path END,
			    preview_path = CASE WHEN ? <> '' THEN ? ELSE preview_path END,
			    sync_seq = ?,
			    updated_at = ?
			WHERE id = ? AND `+sqlNotTombstone, width, height, thumbPath, thumbPath, previewPath, previewPath, seq, now, id)
		if err != nil {
			return fmt.Errorf("update asset media: %w", err)
		}
		exif.AssetID = id
		return upsertExifConn(ctx, conn, exif)
	})
}

// UpdateAssets updates favorite, visibility, capture timestamp, and/or description for owned, non-deleted assets
// inside a single write transaction and advances sync_seq so Sync v2 delivers the changes without touching disk files.
// It also reports whether any locked asset (or hidden companion of one, or a transition to locked) was touched.
func (s *Store) UpdateAssets(ctx context.Context, ownerID string, ids []string, patch AssetPatch) (int, bool, error) {
	if len(ids) == 0 {
		return 0, false, nil
	}
	hasChanges := patch.IsFavorite != nil || patch.Visibility != nil ||
		patch.FileCreatedAt != nil || patch.LocalDateTime != nil ||
		patch.DateTimeOriginal != nil || patch.Description != nil

	var updated int
	touchedLocked := false
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		if patch.Visibility != nil && *patch.Visibility == "locked" {
			var pinHash string
			err := conn.QueryRowContext(ctx, `SELECT pin_code_hash FROM users WHERE id = ?`, ownerID).Scan(&pinHash)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return fmt.Errorf("check user pin code before locking: %w", err)
			}
			if pinHash == "" {
				return ErrPinCodeNotSet
			}
		}

		now := s.nowTime().Format(time.RFC3339Nano)
		seen := make(map[string]struct{}, len(ids))
		var touchedStacks []string
		for _, id := range ids {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}

			var currentVis, currentStackID string
			err := conn.QueryRowContext(ctx, `
				SELECT visibility, COALESCE(stack_id, '') FROM assets WHERE id = ? AND owner_id = ? AND `+sqlNotTrashed, id, ownerID).Scan(&currentVis, &currentStackID)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("check asset %s before update: %w", id, err)
			}
			locked, err := isAssetOrParentLockedConn(ctx, conn, id, ownerID, currentVis)
			if err != nil {
				return err
			}
			if locked {
				if !patch.AllowLocked {
					return ErrAssetLocked
				}
				touchedLocked = true
			}
			if patch.Visibility != nil && *patch.Visibility == "locked" {
				touchedLocked = true
			}
			if patch.Visibility != nil {
				targetVis := *patch.Visibility
				if (targetVis == "hidden" && currentVis != "hidden") || (currentVis == "hidden" && targetVis != "hidden") {
					return ErrInvalidVisibility
				}
			}

			if !hasChanges {
				updated++
				continue
			}

			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}

			var favArg any
			if patch.IsFavorite != nil {
				if *patch.IsFavorite {
					favArg = 1
				} else {
					favArg = 0
				}
			}
			var visArg, fcArg, ldtArg any
			var ldtEpochArg sql.NullInt64
			ldtSet := 0
			if patch.Visibility != nil {
				visArg = *patch.Visibility
			}
			if patch.FileCreatedAt != nil {
				fcArg = *patch.FileCreatedAt
			}
			if patch.LocalDateTime != nil {
				ldtArg = *patch.LocalDateTime
				ldtEpochArg = localDateEpochMS(*patch.LocalDateTime)
				ldtSet = 1
			}

			detachStack := patch.Visibility != nil && *patch.Visibility != "timeline" && currentStackID != ""
			if detachStack {
				touchedStacks = append(touchedStacks, currentStackID)
			}

			if _, err := conn.ExecContext(ctx, `
				UPDATE assets
				SET is_favorite = COALESCE(?, is_favorite),
				    visibility = COALESCE(?, visibility),
				    stack_id = CASE WHEN ? = 1 THEN NULL ELSE stack_id END,
				    file_created_at = COALESCE(?, file_created_at),
				    local_date_time = COALESCE(?, local_date_time),
				    local_date_epoch_ms = CASE WHEN ? = 1 THEN ? ELSE local_date_epoch_ms END,
				    sync_seq = ?,
				    updated_at = ?
				WHERE id = ? AND owner_id = ? AND `+sqlNotTrashed, favArg, visArg, boolToInt(detachStack), fcArg, ldtArg, ldtSet, ldtEpochArg, seq, now, id, ownerID); err != nil {
				return fmt.Errorf("update asset %s: %w", id, err)
			}

			// Transitioning into locked detaches public relations atomically while keeping private tag_assets.
			if patch.Visibility != nil && *patch.Visibility == "locked" && currentVis != "locked" {
				if _, err := conn.ExecContext(ctx, `DELETE FROM shared_link_assets WHERE asset_id = ?`, id); err != nil {
					return fmt.Errorf("delete shared_link_assets for locked asset %s: %w", id, err)
				}
				if err := tombstoneMemoryRefsForAssetConn(ctx, conn, id, now); err != nil {
					return err
				}
				if err := tombstoneAlbumRefsForAssetConn(ctx, conn, id, now); err != nil {
					return err
				}
			}

			if patch.DateTimeOriginal != nil || patch.Description != nil {
				var dtoArg any
				dtoSet := 0
				if patch.DateTimeOriginal != nil {
					dtoArg = nullIfEmpty(*patch.DateTimeOriginal)
					dtoSet = 1
				}
				descArg := ""
				descSet := 0
				if patch.Description != nil {
					descArg = *patch.Description
					descSet = 1
				}
				if _, err := conn.ExecContext(ctx, `
					INSERT INTO asset_exif (asset_id, date_time_original, description)
					VALUES (?, ?, ?)
					ON CONFLICT(asset_id) DO UPDATE SET
						date_time_original = CASE WHEN ? = 1 THEN excluded.date_time_original ELSE asset_exif.date_time_original END,
						description = CASE WHEN ? = 1 THEN excluded.description ELSE asset_exif.description END
				`, id, dtoArg, descArg, dtoSet, descSet); err != nil {
					return fmt.Errorf("upsert asset_exif patch for %s: %w", id, err)
				}
			}
			updated++
		}
		if len(touchedStacks) > 0 {
			if err := reconcileStacksConn(ctx, conn, touchedStacks, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	return updated, touchedLocked, nil
}

// DeleteAssets soft-deletes owned assets (or turns them into tombstones for force-delete) and bumps sync_seq.
// Soft-delete leaves hidden Live Photo companions active (matching Immich); force-delete cascades
// to owned hidden companions in the same transaction with parent synced before companion.
func (s *Store) DeleteAssets(ctx context.Context, ownerID string, ids []string, force bool) ([]Asset, error) {
	return s.DeleteAssetsScoped(ctx, ownerID, ids, force, true)
}

func (s *Store) DeleteAssetsScoped(ctx context.Context, ownerID string, ids []string, force, allowLocked bool) ([]Asset, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var deleted []Asset
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		now := s.nowTime().Format(time.RFC3339Nano)
		seen := make(map[string]struct{}, len(ids))
		var parents []Asset
		var companions []Asset
		addTarget := newCompanionCollector(seen, &parents, &companions)

		for _, id := range ids {
			id = strings.TrimSpace(id)
			if id == "" {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}

			a, err := s.getAssetForLifecycleConn(ctx, conn, id, ownerID)
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if !allowLocked {
				locked, err := isAssetOrParentLockedConn(ctx, conn, a.ID, ownerID, a.Visibility)
				if err != nil {
					return err
				}
				if locked {
					return ErrAssetLocked
				}
			}
			addTarget(a)

			if force && a.Visibility != "hidden" && a.LivePhotoVideoID != "" {
				comp, err := s.getAssetForLifecycleConn(ctx, conn, a.LivePhotoVideoID, ownerID)
				if err != nil && !errors.Is(err, ErrNotFound) {
					return err
				}
				if err == nil && comp.Visibility == "hidden" {
					addTarget(comp)
				}
			}
		}

		// Sync v2 requires parent tombstone/soft-delete before companion hidden video.
		ordered := append(parents, companions...)

		// Reject the entire batch if any target belongs to a read-only external library (ADR-0004).
		for _, a := range ordered {
			if a.ExternalLibrary != "" {
				return ErrExternalAssetReadOnly
			}
		}

		var touchedStacks []string
		for _, a := range ordered {
			if force {
				et, ep, err := purgeAssetConn(ctx, conn, a.ID, a.OwnerID, now)
				if err != nil {
					return err
				}
				a.EditedThumbPath = et
				a.EditedPreviewPath = ep
			} else {
				if a.StackID != "" {
					touchedStacks = append(touchedStacks, a.StackID)
				}
				seq, err := nextSyncSeqConn(ctx, conn)
				if err != nil {
					return err
				}
				_, err = conn.ExecContext(ctx, `
					UPDATE assets
					SET deleted_at = COALESCE(deleted_at, ?),
					    stack_id = NULL,
					    sync_seq = ?,
					    updated_at = ?
					WHERE id = ? AND owner_id = ? AND `+sqlNotTombstone, now, seq, now, a.ID, a.OwnerID)
				if err != nil {
					return fmt.Errorf("delete asset %s: %w", a.ID, err)
				}
			}
			deleted = append(deleted, a)
		}
		if len(touchedStacks) > 0 {
			if err := reconcileStacksConn(ctx, conn, touchedStacks, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return deleted, nil
}

func (s *Store) getAssetForLifecycleConn(ctx context.Context, conn *sql.Conn, id, ownerID string) (Asset, error) {
	var a Asset
	err := s.scanAssetRow(conn.QueryRowContext(ctx, `
		SELECT id, owner_id, type, external_library, original_path, original_file_name, checksum,
		       COALESCE(thumb_path, ''), COALESCE(preview_path, ''),
		       COALESCE(edited_thumb_path, ''), COALESCE(edited_preview_path, ''), edited_width, edited_height,
		       COALESCE(thumbhash, ''),
		       COALESCE(live_photo_video_id, ''), COALESCE(stack_id, ''), file_created_at, file_modified_at, local_date_time,
		       width, height, duration, is_favorite, visibility, COALESCE(deleted_at, ''),
		       sync_seq, created_at, updated_at
		FROM assets WHERE id = ? AND owner_id = ? AND `+sqlNotTombstone, id, ownerID), &a)
	return a, err
}

// purgeAssetConn converts an asset into a Tombstone, releasing its 20-byte SHA-1 slot while keeping the row for Sync v2.
// It also soft-deletes active asset_edits and returns any cleared edited cache paths so the library layer deletes them.
func purgeAssetConn(ctx context.Context, conn *sql.Conn, id, ownerID, now string) (editedThumbPath, editedPreviewPath string, err error) {
	var stackID string
	if err := conn.QueryRowContext(ctx, `
		SELECT COALESCE(stack_id, ''), COALESCE(edited_thumb_path, ''), COALESCE(edited_preview_path, '')
		FROM assets WHERE id = ? AND owner_id = ? AND `+sqlNotTombstone, id, ownerID).Scan(&stackID, &editedThumbPath, &editedPreviewPath); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", fmt.Errorf("read metadata for purged asset %s: %w", id, err)
	}
	seq, err := nextSyncSeqConn(ctx, conn)
	if err != nil {
		return "", "", err
	}
	tombstoneSum := []byte("deleted:" + id)
	_, err = conn.ExecContext(ctx, `
		UPDATE assets
		SET original_path = '',
		    checksum = ?,
		    thumb_path = NULL,
		    preview_path = NULL,
		    edited_thumb_path = NULL,
		    edited_preview_path = NULL,
		    edited_width = NULL,
		    edited_height = NULL,
		    stack_id = NULL,
		    deleted_at = COALESCE(deleted_at, ?),
		    sync_seq = ?,
		    updated_at = ?
		WHERE id = ? AND owner_id = ? AND `+sqlNotTombstone, tombstoneSum, now, seq, now, id, ownerID)
	if err != nil {
		return "", "", fmt.Errorf("purge asset %s: %w", id, err)
	}
	if stackID != "" {
		if err := reconcileStacksConn(ctx, conn, []string{stackID}, now); err != nil {
			return "", "", err
		}
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM shared_link_assets WHERE asset_id = ?`, id); err != nil {
		return "", "", fmt.Errorf("delete shared_link_assets for purged asset %s: %w", id, err)
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM tag_assets WHERE asset_id = ?`, id); err != nil {
		return "", "", fmt.Errorf("delete tag_assets for purged asset %s: %w", id, err)
	}
	if err := tombstoneAssetEditsForAssetConn(ctx, conn, id, now); err != nil {
		return "", "", err
	}
	if err := tombstoneAssetMetadataForAssetConn(ctx, conn, id, now); err != nil {
		return "", "", err
	}
	if err := tombstoneMemoryRefsForAssetConn(ctx, conn, id, now); err != nil {
		return "", "", err
	}
	if err := tombstoneAlbumRefsForAssetConn(ctx, conn, id, now); err != nil {
		return "", "", err
	}
	return editedThumbPath, editedPreviewPath, nil
}

// RestoreTrashedAssets restores owned Trashed Assets (all when restoreAll is true, or selected ids) and bumps sync_seq.
// Hidden Live Photo companions are restored before their parent image; the returned count excludes hidden rows,
// while restoredIDs contains every restored asset ID (for post-commit event fan-out).
func (s *Store) RestoreTrashedAssets(ctx context.Context, ownerID string, restoreAll bool, ids []string) (int, []string, error) {
	restored, restoredIDs, _, err := s.RestoreTrashedAssetsScoped(ctx, ownerID, restoreAll, ids, true)
	return restored, restoredIDs, err
}

func (s *Store) RestoreTrashedAssetsScoped(ctx context.Context, ownerID string, restoreAll bool, ids []string, allowLocked bool) (int, []string, bool, error) {
	if !restoreAll && len(ids) == 0 {
		return 0, nil, false, nil
	}
	var restored int
	var restoredIDs []string
	touchedLocked := false
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		now := s.nowTime().Format(time.RFC3339Nano)
		type targetRef struct {
			id         string
			visibility string
		}
		seen := make(map[string]struct{})
		var companions []targetRef
		var parents []targetRef

		addTarget := func(id, vis string) {
			if _, ok := seen[id]; ok {
				return
			}
			seen[id] = struct{}{}
			if vis == "hidden" {
				companions = append(companions, targetRef{id: id, visibility: vis})
			} else {
				parents = append(parents, targetRef{id: id, visibility: vis})
			}
		}

		if restoreAll {
			query := `
				SELECT id, visibility FROM assets
				WHERE owner_id = ? AND ` + sqlTrashedOnly
			if !allowLocked {
				query += ` AND visibility <> 'locked'`
			}
			rows, err := conn.QueryContext(ctx, query, ownerID)
			if err != nil {
				return fmt.Errorf("list trashed assets for restore: %w", err)
			}
			for rows.Next() {
				var id, vis string
				if err := rows.Scan(&id, &vis); err != nil {
					_ = rows.Close()
					return fmt.Errorf("scan trashed asset id: %w", err)
				}
				if vis == "locked" {
					touchedLocked = true
				} else if !allowLocked && vis == "hidden" {
					locked, err := isAssetOrParentLockedConn(ctx, conn, id, ownerID, vis)
					if err != nil {
						_ = rows.Close()
						return err
					}
					if locked {
						continue
					}
				}
				addTarget(id, vis)
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return fmt.Errorf("iterate trashed asset ids: %w", err)
			}
			_ = rows.Close()
		} else {
			for _, id := range ids {
				id = strings.TrimSpace(id)
				if id == "" {
					continue
				}
				if _, ok := seen[id]; ok {
					continue
				}
				var vis, liveID string
				err := conn.QueryRowContext(ctx, `
					SELECT visibility, COALESCE(live_photo_video_id, '') FROM assets
					WHERE id = ? AND owner_id = ? AND `+sqlTrashedOnly, id, ownerID).Scan(&vis, &liveID)
				if errors.Is(err, ErrNotFound) || errors.Is(err, sql.ErrNoRows) {
					continue
				}
				if err != nil {
					return fmt.Errorf("check trashed asset %s: %w", id, err)
				}
				locked, err := isAssetOrParentLockedConn(ctx, conn, id, ownerID, vis)
				if err != nil {
					return err
				}
				if locked {
					if !allowLocked {
						return ErrAssetLocked
					}
					touchedLocked = true
				}
				addTarget(id, vis)

				if vis != "hidden" && liveID != "" {
					var compVis string
					err := conn.QueryRowContext(ctx, `
						SELECT visibility FROM assets
						WHERE id = ? AND owner_id = ? AND visibility = 'hidden'
						  AND `+sqlTrashedOnly, liveID, ownerID).Scan(&compVis)
					if err == nil {
						addTarget(liveID, compVis)
					} else if !errors.Is(err, sql.ErrNoRows) {
						return fmt.Errorf("check trashed companion %s: %w", liveID, err)
					}
				}
			}
		}

		// Sync v2 requires companion hidden video restored before parent image references it.
		ordered := make([]targetRef, 0, len(companions)+len(parents))
		ordered = append(ordered, companions...)
		ordered = append(ordered, parents...)

		for _, t := range ordered {
			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			res, err := conn.ExecContext(ctx, `
				UPDATE assets
				SET deleted_at = NULL,
				    sync_seq = ?,
				    updated_at = ?
				WHERE id = ? AND owner_id = ? AND `+sqlTrashedOnly, seq, now, t.id, ownerID)
			if err != nil {
				return fmt.Errorf("restore asset %s: %w", t.id, err)
			}
			if n, _ := res.RowsAffected(); n > 0 {
				restoredIDs = append(restoredIDs, t.id)
				if t.visibility != "hidden" {
					restored++
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, nil, false, err
	}
	return restored, restoredIDs, touchedLocked, nil
}

// EmptyTrash converts all owned Trashed Assets (and their hidden Live Photo companions) into Tombstones
// and returns their prior rows for file removal.
func (s *Store) EmptyTrash(ctx context.Context, ownerID string) ([]Asset, error) {
	return s.EmptyTrashScoped(ctx, ownerID, true)
}

func (s *Store) EmptyTrashScoped(ctx context.Context, ownerID string, allowLocked bool) ([]Asset, error) {
	return s.purgeTrashed(ctx, ownerID, time.Time{}, false, allowLocked)
}

// PurgeExpiredTrashed converts Trashed Assets older than cutoff (and their hidden Live Photo companions)
// across all users into Tombstones.
func (s *Store) PurgeExpiredTrashed(ctx context.Context, cutoff time.Time) ([]Asset, error) {
	return s.purgeTrashed(ctx, "", cutoff.UTC(), true, true)
}

func (s *Store) purgeTrashed(ctx context.Context, ownerID string, cutoff time.Time, byCutoff, allowLocked bool) ([]Asset, error) {
	var purged []Asset
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		query := `
			SELECT id, owner_id, external_library, original_path, COALESCE(thumb_path, ''), COALESCE(preview_path, ''),
			       visibility, COALESCE(live_photo_video_id, ''), deleted_at
			FROM assets
			WHERE ` + sqlTrashedOnly
		var args []any
		if ownerID != "" {
			query += ` AND owner_id = ?`
			args = append(args, ownerID)
		}
		if !allowLocked {
			query += ` AND visibility <> 'locked'`
		}
		rows, err := conn.QueryContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("list trashed assets for purge: %w", err)
		}
		var initial []Asset
		for rows.Next() {
			var a Asset
			if err := rows.Scan(&a.ID, &a.OwnerID, &a.ExternalLibrary, &a.OriginalPath, &a.ThumbPath, &a.PreviewPath, &a.Visibility, &a.LivePhotoVideoID, &a.DeletedAt); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan trashed asset for purge: %w", err)
			}
			if !allowLocked && a.Visibility == "hidden" {
				locked, err := isAssetOrParentLockedConn(ctx, conn, a.ID, a.OwnerID, a.Visibility)
				if err != nil {
					_ = rows.Close()
					return err
				}
				if locked {
					continue
				}
			}
			if byCutoff {
				// Parse timestamps in Go because RFC3339Nano omits trailing zeros and mis-orders lexicographically.
				deletedTime, err := parseFlexTime(a.DeletedAt)
				if err != nil || !deletedTime.Before(cutoff) {
					continue
				}
			}
			initial = append(initial, a)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("iterate trashed assets for purge: %w", err)
		}
		_ = rows.Close()

		seen := make(map[string]struct{}, len(initial))
		var parents []Asset
		var companions []Asset
		addCandidate := newCompanionCollector(seen, &parents, &companions)

		for _, a := range initial {
			addCandidate(a)
		}
		// Cascade owned hidden Live Photo companions, which stay un-trashed until permanent purge.
		for _, p := range parents {
			if p.LivePhotoVideoID == "" {
				continue
			}
			comp, err := s.getAssetForLifecycleConn(ctx, conn, p.LivePhotoVideoID, p.OwnerID)
			if err == nil && comp.Visibility == "hidden" {
				addCandidate(comp)
			} else if err != nil && !errors.Is(err, ErrNotFound) {
				return fmt.Errorf("lookup hidden companion %s for purge: %w", p.LivePhotoVideoID, err)
			}
		}

		ordered := append(parents, companions...)

		now := s.nowTime().Format(time.RFC3339Nano)
		for _, a := range ordered {
			et, ep, err := purgeAssetConn(ctx, conn, a.ID, a.OwnerID, now)
			if err != nil {
				return err
			}
			a.EditedThumbPath = et
			a.EditedPreviewPath = ep
			purged = append(purged, a)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return purged, nil
}

func newCompanionCollector(seen map[string]struct{}, parents, companions *[]Asset) func(Asset) {
	return func(a Asset) {
		if _, ok := seen[a.ID]; ok {
			return
		}
		seen[a.ID] = struct{}{}
		if a.Visibility == "hidden" {
			*companions = append(*companions, a)
		} else {
			*parents = append(*parents, a)
		}
	}
}

func (s *Store) scanAssetRow(row *sql.Row, a *Asset) error {
	var favInt int
	var width, height, editedWidth, editedHeight sql.NullInt64
	var duration sql.NullString
	err := row.Scan(
		&a.ID, &a.OwnerID, &a.Type, &a.ExternalLibrary, &a.OriginalPath, &a.OriginalFileName, &a.Checksum,
		&a.ThumbPath, &a.PreviewPath,
		&a.EditedThumbPath, &a.EditedPreviewPath, &editedWidth, &editedHeight,
		&a.Thumbhash,
		&a.LivePhotoVideoID, &a.StackID, &a.FileCreatedAt, &a.FileModifiedAt, &a.LocalDateTime,
		&width, &height, &duration, &favInt, &a.Visibility, &a.DeletedAt,
		&a.SyncSeq, &a.CreatedAt, &a.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("scan asset: %w", err)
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
	return nil
}

func upsertExifConn(ctx context.Context, conn *sql.Conn, e AssetExif) error {
	_, err := conn.ExecContext(ctx, `
		INSERT INTO asset_exif (
			asset_id, file_size_in_byte, make, model, lens_model,
			date_time_original, time_zone, latitude, longitude, orientation,
			fps, iso, f_number, exposure_time, focal_length, description,
			city, state, country
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(asset_id) DO UPDATE SET
			file_size_in_byte = COALESCE(excluded.file_size_in_byte, asset_exif.file_size_in_byte),
			make = COALESCE(excluded.make, asset_exif.make),
			model = COALESCE(excluded.model, asset_exif.model),
			lens_model = COALESCE(excluded.lens_model, asset_exif.lens_model),
			date_time_original = COALESCE(excluded.date_time_original, asset_exif.date_time_original),
			time_zone = COALESCE(excluded.time_zone, asset_exif.time_zone),
			latitude = COALESCE(excluded.latitude, asset_exif.latitude),
			longitude = COALESCE(excluded.longitude, asset_exif.longitude),
			orientation = COALESCE(excluded.orientation, asset_exif.orientation),
			fps = COALESCE(excluded.fps, asset_exif.fps),
			iso = COALESCE(excluded.iso, asset_exif.iso),
			f_number = COALESCE(excluded.f_number, asset_exif.f_number),
			exposure_time = COALESCE(excluded.exposure_time, asset_exif.exposure_time),
			focal_length = COALESCE(excluded.focal_length, asset_exif.focal_length),
			description = CASE WHEN excluded.description <> '' THEN excluded.description ELSE asset_exif.description END,
			city = CASE WHEN excluded.city <> '' THEN excluded.city ELSE asset_exif.city END,
			state = CASE WHEN excluded.state <> '' THEN excluded.state ELSE asset_exif.state END,
			country = CASE WHEN excluded.country <> '' THEN excluded.country ELSE asset_exif.country END
	`,
		e.AssetID, e.FileSizeInByte, nullIfEmpty(e.Make), nullIfEmpty(e.Model), nullIfEmpty(e.LensModel),
		nullIfEmpty(e.DateTimeOriginal), nullIfEmpty(e.TimeZone), e.Latitude, e.Longitude, nullIfEmpty(e.Orientation),
		e.FPS, e.ISO, e.FNumber, nullIfEmpty(e.ExposureTime), e.FocalLength, e.Description,
		e.City, e.State, e.Country,
	)
	if err != nil {
		return fmt.Errorf("upsert asset_exif: %w", err)
	}
	return nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func isAssetOrParentLockedConn(ctx context.Context, conn *sql.Conn, id, ownerID, visibility string) (bool, error) {
	if visibility == "locked" {
		return true, nil
	}
	if visibility != "hidden" {
		return false, nil
	}
	var found int
	err := conn.QueryRowContext(ctx, `
		SELECT 1 FROM assets
		WHERE owner_id = ? AND live_photo_video_id = ? AND `+sqlNotTombstone+` AND visibility = 'locked'
		LIMIT 1
	`, ownerID, id).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check parent lock state for %s: %w", id, err)
	}
	return true, nil
}

// IsAssetOrParentLocked reports whether assetID is locked or is the hidden Live Photo companion of a locked asset.
func (s *Store) IsAssetOrParentLocked(ctx context.Context, ownerID, assetID string) (bool, error) {
	var found int
	err := s.db.QueryRowContext(ctx, `
		SELECT 1 FROM assets a
		WHERE a.id = ? AND a.owner_id = ? AND `+sqlANotTombstone+`
		  AND (
		      a.visibility = 'locked'
		      OR (
		          a.visibility = 'hidden'
		          AND EXISTS (
		              SELECT 1 FROM assets p
		              WHERE p.owner_id = a.owner_id
		                AND p.live_photo_video_id = a.id
		                AND p.original_path <> ''
		                AND p.visibility = 'locked'
		          )
		      )
		  )
		LIMIT 1
	`, assetID, ownerID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check locked state for %s: %w", assetID, err)
	}
	return true, nil
}

// HasLockedAssets reports whether any ID in ids belongs to a locked asset (or hidden companion of a locked asset).
func (s *Store) HasLockedAssets(ctx context.Context, ownerID string, ids []string) (bool, error) {
	unique := dedupeTrimmedIDs(ids)
	if len(unique) == 0 {
		return false, nil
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
			SELECT 1 FROM assets a
			WHERE a.owner_id = ? AND `+sqlANotTombstone+`
			  AND a.id IN (%s)
			  AND (
			      a.visibility = 'locked'
			      OR (
			          a.visibility = 'hidden'
			          AND EXISTS (
			              SELECT 1 FROM assets p
			              WHERE p.owner_id = a.owner_id
			                AND p.live_photo_video_id = a.id
			                AND p.original_path <> ''
			                AND p.visibility = 'locked'
			          )
			      )
			  )
			LIMIT 1
		`, strings.Join(ph, ","))
		var found int
		err := s.db.QueryRowContext(ctx, query, args...).Scan(&found)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, fmt.Errorf("check locked assets batch: %w", err)
		}
	}
	return false, nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

type AdminAssetCounts struct {
	Images        int `json:"images"`
	Videos        int `json:"videos"`
	MissingThumbs int `json:"missingThumbs"`
	Trashed       int `json:"trashed"`
	Total         int `json:"total"`
}

func (s *Store) GetAdminAssetCounts(ctx context.Context) (AdminAssetCounts, error) {
	var c AdminAssetCounts
	err := s.db.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(CASE WHEN `+sqlActiveVisible+` AND type = 'IMAGE' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN `+sqlActiveVisible+` AND type = 'VIDEO' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN `+sqlActiveVisible+` AND (thumb_path IS NULL OR thumb_path = '' OR preview_path IS NULL OR preview_path = '') THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN `+sqlTrashedOnly+` AND visibility <> 'hidden' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN `+sqlActiveVisible+` THEN 1 ELSE 0 END), 0)
		FROM assets
	`).Scan(&c.Images, &c.Videos, &c.MissingThumbs, &c.Trashed, &c.Total)
	if err != nil {
		return AdminAssetCounts{}, fmt.Errorf("query admin asset counts: %w", err)
	}
	return c, nil
}

type ScanAssetKey struct {
	ExternalLibrary string
	OriginalPath    string
}

type ScanAssetEntry struct {
	ID               string
	OwnerID          string
	Type             string
	Visibility       string
	ExternalLibrary  string
	OriginalPath     string
	ThumbPath        string
	PreviewPath      string
	LivePhotoVideoID string
	DeletedAt        string
}

func (s *Store) ListAssetsForScan(ctx context.Context) (map[ScanAssetKey]ScanAssetEntry, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, owner_id, type, visibility, external_library, original_path,
		       COALESCE(thumb_path, ''), COALESCE(preview_path, ''),
		       COALESCE(live_photo_video_id, ''), COALESCE(deleted_at, '')
		FROM assets
		WHERE ` + sqlNotTombstone)
	if err != nil {
		return nil, fmt.Errorf("list assets for scan: %w", err)
	}
	defer rows.Close()

	out := make(map[ScanAssetKey]ScanAssetEntry)
	for rows.Next() {
		var e ScanAssetEntry
		if err := rows.Scan(&e.ID, &e.OwnerID, &e.Type, &e.Visibility, &e.ExternalLibrary, &e.OriginalPath, &e.ThumbPath, &e.PreviewPath, &e.LivePhotoVideoID, &e.DeletedAt); err != nil {
			return nil, fmt.Errorf("scan asset entry: %w", err)
		}
		out[ScanAssetKey{ExternalLibrary: e.ExternalLibrary, OriginalPath: e.OriginalPath}] = e
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scan assets: %w", err)
	}
	return out, nil
}

// ListAssetsMissingMedia returns active assets missing thumbnail/preview DB paths, plus hidden
// Live Photo companion videos so periodic backfill can restore deleted _live.mp4 caches without
// stat'ing healthy assets on disk.
func (s *Store) ListAssetsMissingMedia(ctx context.Context) ([]ScanAssetEntry, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, owner_id, type, visibility, external_library, original_path,
		       COALESCE(thumb_path, ''), COALESCE(preview_path, ''),
		       COALESCE(live_photo_video_id, ''), COALESCE(deleted_at, '')
		FROM assets
		WHERE `+sqlNotTrashed+`
		  AND (COALESCE(thumb_path, '') = '' OR COALESCE(preview_path, '') = '' OR (type = 'VIDEO' AND visibility = 'hidden'))
	`)
	if err != nil {
		return nil, fmt.Errorf("list assets missing media: %w", err)
	}
	defer rows.Close()

	out := make([]ScanAssetEntry, 0)
	for rows.Next() {
		var e ScanAssetEntry
		if err := rows.Scan(&e.ID, &e.OwnerID, &e.Type, &e.Visibility, &e.ExternalLibrary, &e.OriginalPath, &e.ThumbPath, &e.PreviewPath, &e.LivePhotoVideoID, &e.DeletedAt); err != nil {
			return nil, fmt.Errorf("scan asset missing media: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate assets missing media: %w", err)
	}
	return out, nil
}

// GetExternalLibraryAssetCounts returns active visible asset counts keyed by external_library name.
func (s *Store) GetExternalLibraryAssetCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT external_library, COUNT(*)
		FROM assets
		WHERE external_library <> '' AND `+sqlActiveVisible+`
		GROUP BY external_library
	`)
	if err != nil {
		return nil, fmt.Errorf("query external library asset counts: %w", err)
	}
	defer rows.Close()

	out := make(map[string]int)
	for rows.Next() {
		var name string
		var count int
		if err := rows.Scan(&name, &count); err != nil {
			return nil, fmt.Errorf("scan external library count: %w", err)
		}
		out[name] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate external library counts: %w", err)
	}
	return out, nil
}

type ExternalReconcileResult struct {
	Purged            []Asset
	TombstonedByOwner map[string][]string
	UpdatedByOwner    map[string][]string
}

// ReconcileMissingExternalAssets converts missing files in an online external library into Tombstones
// and repairs one-sided Live Photo deletions (restoring orphaned hidden .mov companions to timeline,
// or clearing live_photo_video_id on parents whose companion .mov disappeared).
func (s *Store) ReconcileMissingExternalAssets(ctx context.Context, libraryName string, missingIDs []string) (ExternalReconcileResult, error) {
	res := ExternalReconcileResult{
		TombstonedByOwner: make(map[string][]string),
		UpdatedByOwner:    make(map[string][]string),
	}
	if libraryName == "" || len(missingIDs) == 0 {
		return res, nil
	}

	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		now := s.nowTime().Format(time.RFC3339Nano)
		missingSet := make(map[string]struct{}, len(missingIDs))
		for _, id := range missingIDs {
			missingSet[id] = struct{}{}
		}

		var targets []Asset
		for _, id := range missingIDs {
			var a Asset
			err := conn.QueryRowContext(ctx, `
				SELECT id, owner_id, type, external_library, original_path,
				       COALESCE(thumb_path, ''), COALESCE(preview_path, ''),
				       visibility, COALESCE(live_photo_video_id, '')
				FROM assets
				WHERE id = ? AND external_library = ? AND `+sqlNotTombstone, id, libraryName).Scan(
				&a.ID, &a.OwnerID, &a.Type, &a.ExternalLibrary, &a.OriginalPath,
				&a.ThumbPath, &a.PreviewPath, &a.Visibility, &a.LivePhotoVideoID,
			)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("inspect missing external asset %s: %w", id, err)
			}
			targets = append(targets, a)
		}
		if len(targets) == 0 {
			return nil
		}

		// Collect surviving references before tombstoning so Sync v2 sees clean updates.
		// Track per-owner updated IDs without duplicates.
		updatedSeen := make(map[string]struct{})
		recordUpdated := func(ownerID, assetID string) {
			if _, ok := updatedSeen[assetID]; ok {
				return
			}
			updatedSeen[assetID] = struct{}{}
			res.UpdatedByOwner[ownerID] = append(res.UpdatedByOwner[ownerID], assetID)
		}

		// 1. Tombstone missing parents before companions, matching DeleteAssets ordering.
		var parents, companions []Asset
		for _, a := range targets {
			if a.Visibility == "hidden" {
				companions = append(companions, a)
			} else {
				parents = append(parents, a)
			}
		}
		ordered := append(parents, companions...)

		for _, a := range ordered {
			et, ep, err := purgeAssetConn(ctx, conn, a.ID, a.OwnerID, now)
			if err != nil {
				return err
			}
			a.EditedThumbPath = et
			a.EditedPreviewPath = ep
			res.Purged = append(res.Purged, a)
			res.TombstonedByOwner[a.OwnerID] = append(res.TombstonedByOwner[a.OwnerID], a.ID)
		}

		// 2. If a parent image disappeared while its hidden companion .mov still exists on disk, restore it to timeline.
		for _, a := range parents {
			if a.LivePhotoVideoID == "" {
				continue
			}
			if _, alsoMissing := missingSet[a.LivePhotoVideoID]; alsoMissing {
				continue
			}
			var compOwner, compVis string
			err := conn.QueryRowContext(ctx, `
				SELECT owner_id, visibility FROM assets
				WHERE id = ? AND external_library = ? AND `+sqlNotTrashed, a.LivePhotoVideoID, libraryName).Scan(&compOwner, &compVis)
			if errors.Is(err, sql.ErrNoRows) || compVis != "hidden" {
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("check surviving companion %s: %w", a.LivePhotoVideoID, err)
				}
				continue
			}
			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				UPDATE assets
				SET visibility = 'timeline', sync_seq = ?, updated_at = ?
				WHERE id = ? AND external_library = ? AND `+sqlNotTombstone, seq, now, a.LivePhotoVideoID, libraryName); err != nil {
				return fmt.Errorf("restore orphaned companion %s: %w", a.LivePhotoVideoID, err)
			}
			recordUpdated(compOwner, a.LivePhotoVideoID)
		}

		// 3. If a companion .mov disappeared while its parent image still exists on disk, clear live_photo_video_id.
		for _, a := range ordered {
			if a.Type != "VIDEO" {
				continue
			}
			rows, err := conn.QueryContext(ctx, `
				SELECT id, owner_id FROM assets
				WHERE live_photo_video_id = ? AND external_library = ? AND `+sqlNotTombstone, a.ID, libraryName)
			if err != nil {
				return fmt.Errorf("find parents referencing missing video %s: %w", a.ID, err)
			}
			var refs []struct{ id, ownerID string }
			for rows.Next() {
				var r struct{ id, ownerID string }
				if err := rows.Scan(&r.id, &r.ownerID); err != nil {
					_ = rows.Close()
					return fmt.Errorf("scan parent ref for %s: %w", a.ID, err)
				}
				refs = append(refs, r)
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return fmt.Errorf("iterate parent refs for %s: %w", a.ID, err)
			}
			_ = rows.Close()

			for _, ref := range refs {
				seq, err := nextSyncSeqConn(ctx, conn)
				if err != nil {
					return err
				}
				if _, err := conn.ExecContext(ctx, `
					UPDATE assets
					SET live_photo_video_id = NULL, sync_seq = ?, updated_at = ?
					WHERE id = ? AND external_library = ? AND `+sqlNotTombstone, seq, now, ref.id, libraryName); err != nil {
					return fmt.Errorf("unlink missing live photo %s from parent %s: %w", a.ID, ref.id, err)
				}
				recordUpdated(ref.ownerID, ref.id)
			}
		}

		return nil
	})
	if err != nil {
		return ExternalReconcileResult{}, err
	}
	return res, nil
}

type LivePhotoCandidate struct {
	ID              string
	ExternalLibrary string
	OriginalPath    string
	Visibility      string
	Duration        *string
}

// ListLivePhotoPairingCandidates returns unpaired active images and unreferenced active .mov videos for ownerID.
func (s *Store) ListLivePhotoPairingCandidates(ctx context.Context, ownerID string) (images []LivePhotoCandidate, movVideos []LivePhotoCandidate, err error) {
	imgRows, err := s.db.QueryContext(ctx, `
		SELECT id, external_library, original_path, visibility, duration
		FROM assets
		WHERE owner_id = ? AND `+sqlActiveVisible+`
		  AND type = 'IMAGE'
		  AND (live_photo_video_id IS NULL OR live_photo_video_id = '')
		ORDER BY external_library ASC, original_path ASC, id ASC
	`, ownerID)
	if err != nil {
		return nil, nil, fmt.Errorf("list unpaired images: %w", err)
	}
	for imgRows.Next() {
		var c LivePhotoCandidate
		var dur sql.NullString
		if err := imgRows.Scan(&c.ID, &c.ExternalLibrary, &c.OriginalPath, &c.Visibility, &dur); err != nil {
			_ = imgRows.Close()
			return nil, nil, fmt.Errorf("scan unpaired image: %w", err)
		}
		if dur.Valid {
			v := dur.String
			c.Duration = &v
		}
		images = append(images, c)
	}
	if err := imgRows.Err(); err != nil {
		_ = imgRows.Close()
		return nil, nil, fmt.Errorf("iterate unpaired images: %w", err)
	}
	_ = imgRows.Close()

	vidRows, err := s.db.QueryContext(ctx, `
		SELECT id, external_library, original_path, visibility, duration
		FROM assets a
		WHERE a.owner_id = ? AND `+sqlANotTrashed+`
		  AND a.type = 'VIDEO' AND LOWER(a.original_path) LIKE '%.mov'
		  AND NOT EXISTS (
		      SELECT 1 FROM assets ref
		      WHERE ref.live_photo_video_id = a.id AND ref.original_path <> ''
		  )
		ORDER BY a.external_library ASC, a.original_path ASC, a.id ASC
	`, ownerID)
	if err != nil {
		return nil, nil, fmt.Errorf("list unreferenced mov videos: %w", err)
	}
	defer vidRows.Close()
	for vidRows.Next() {
		var c LivePhotoCandidate
		var dur sql.NullString
		if err := vidRows.Scan(&c.ID, &c.ExternalLibrary, &c.OriginalPath, &c.Visibility, &dur); err != nil {
			return nil, nil, fmt.Errorf("scan unreferenced mov video: %w", err)
		}
		if dur.Valid {
			v := dur.String
			c.Duration = &v
		}
		movVideos = append(movVideos, c)
	}
	if err := vidRows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterate unreferenced mov videos: %w", err)
	}
	return images, movVideos, nil
}

// PairLivePhoto atomically marks videoID hidden and binds it to imageID.
// Sync v2 sequence numbers are allocated companion-first, then parent.
func (s *Store) PairLivePhoto(ctx context.Context, ownerID, imageID, videoID string, durationMS *string) (bool, error) {
	var paired bool
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var imgValid int
		err := conn.QueryRowContext(ctx, `
			SELECT 1 FROM assets
			WHERE id = ? AND owner_id = ? AND `+sqlActiveVisible+`
			  AND type = 'IMAGE'
			  AND (live_photo_video_id IS NULL OR live_photo_video_id = '')
		`, imageID, ownerID).Scan(&imgValid)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("check image %s for live photo pairing: %w", imageID, err)
		}

		var vidStackID string
		err = conn.QueryRowContext(ctx, `
			SELECT COALESCE(a.stack_id, '') FROM assets a
			WHERE a.id = ? AND a.owner_id = ? AND `+sqlANotTrashed+`
			  AND a.type = 'VIDEO'
			  AND NOT EXISTS (
			      SELECT 1 FROM assets ref
			      WHERE ref.live_photo_video_id = a.id AND ref.original_path <> ''
			  )
		`, videoID, ownerID).Scan(&vidStackID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("check video %s for live photo pairing: %w", videoID, err)
		}

		now := s.nowTime().Format(time.RFC3339Nano)
		var durArg any
		if durationMS != nil && *durationMS != "" {
			durArg = *durationMS
		}

		vidSeq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE assets
			SET visibility = 'hidden',
			    stack_id = NULL,
			    duration = COALESCE(NULLIF(duration, ''), ?),
			    sync_seq = ?,
			    updated_at = ?
			WHERE id = ? AND owner_id = ?
		`, durArg, vidSeq, now, videoID, ownerID); err != nil {
			return fmt.Errorf("hide companion video %s: %w", videoID, err)
		}

		if vidStackID != "" {
			if err := reconcileStacksConn(ctx, conn, []string{vidStackID}, now); err != nil {
				return err
			}
		}

		imgSeq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE assets
			SET live_photo_video_id = ?,
			    sync_seq = ?,
			    updated_at = ?
			WHERE id = ? AND owner_id = ?
		`, videoID, imgSeq, now, imageID, ownerID); err != nil {
			return fmt.Errorf("bind live photo video %s to image %s: %w", videoID, imageID, err)
		}
		paired = true
		return nil
	})
	return paired, err
}
