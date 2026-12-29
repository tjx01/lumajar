package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type SyncAck struct {
	EntityType string
	AckSeq     int64
}

// SyncCursor paginates entities ordered by (sync_seq, id). When ID is empty,
// queries select rows strictly greater than Seq (used for initial client acks).
type SyncCursor struct {
	Seq int64
	ID  string
}

// AlbumAssetSyncCursor paginates album_assets ordered by (sync_seq, album_id, asset_id).
// When both IDs are empty, queries select rows strictly greater than Seq.
type AlbumAssetSyncCursor struct {
	Seq     int64
	AlbumID string
	AssetID string
}

type AssetExifSyncRow struct {
	AssetID        string
	Width          *int
	Height         *int
	FileModifiedAt string
	SyncSeq        int64
	Exif           AssetExif
}

func syncIDCursorClause(seqCol, idCol string, cursor SyncCursor, limit int) (string, []any) {
	var clause string
	var args []any
	if cursor.ID != "" {
		clause = fmt.Sprintf("AND (%s, %s) > (?, ?) ORDER BY %s ASC, %s ASC", seqCol, idCol, seqCol, idCol)
		args = []any{cursor.Seq, cursor.ID}
	} else {
		clause = fmt.Sprintf("AND %s > ? ORDER BY %s ASC, %s ASC", seqCol, seqCol, idCol)
		args = []any{cursor.Seq}
	}
	if limit > 0 {
		clause += " LIMIT ?"
		args = append(args, limit)
	}
	return clause, args
}

func syncAlbumAssetCursorClause(cursor AlbumAssetSyncCursor, limit int) (string, []any) {
	var clause string
	var args []any
	if cursor.AlbumID != "" || cursor.AssetID != "" {
		clause = "AND (aa.sync_seq, aa.album_id, aa.asset_id) > (?, ?, ?) ORDER BY aa.sync_seq ASC, aa.album_id ASC, aa.asset_id ASC"
		args = []any{cursor.Seq, cursor.AlbumID, cursor.AssetID}
	} else {
		clause = "AND aa.sync_seq > ? ORDER BY aa.sync_seq ASC, aa.album_id ASC, aa.asset_id ASC"
		args = []any{cursor.Seq}
	}
	if limit > 0 {
		clause += " LIMIT ?"
		args = append(args, limit)
	}
	return clause, args
}

func (s *Store) GetSyncAcks(ctx context.Context, sessionID string) ([]SyncAck, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT entity_type, ack_seq
		FROM sync_acks
		WHERE session_id = ?
		ORDER BY entity_type ASC
	`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("query sync_acks: %w", err)
	}
	defer rows.Close()

	acks := make([]SyncAck, 0)
	for rows.Next() {
		var a SyncAck
		if err := rows.Scan(&a.EntityType, &a.AckSeq); err != nil {
			return nil, fmt.Errorf("scan sync_ack: %w", err)
		}
		acks = append(acks, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sync_acks: %w", err)
	}
	return acks, nil
}

// UpsertSyncAcks advances cursors monotonically inside one write transaction so out-of-order
// or replayed acks never move a session cursor backward.
func (s *Store) UpsertSyncAcks(ctx context.Context, sessionID string, updates map[string]int64) error {
	return s.ApplySyncAcks(ctx, sessionID, false, updates)
}

// ApplySyncAcks optionally clears all cursors for a session and applies monotonic updates
// inside one write transaction so concurrent readers never observe an empty reset gap.
func (s *Store) ApplySyncAcks(ctx context.Context, sessionID string, reset bool, updates map[string]int64) error {
	if !reset && len(updates) == 0 {
		return nil
	}
	return s.withWriteTx(ctx, func(conn *sql.Conn) error {
		if reset {
			if _, err := conn.ExecContext(ctx, `DELETE FROM sync_acks WHERE session_id = ?`, sessionID); err != nil {
				return fmt.Errorf("clear sync_acks: %w", err)
			}
		}
		if len(updates) == 0 {
			return nil
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		for entityType, seq := range updates {
			_, err := conn.ExecContext(ctx, `
				INSERT INTO sync_acks (session_id, entity_type, ack_seq, updated_at)
				VALUES (?, ?, ?, ?)
				ON CONFLICT(session_id, entity_type) DO UPDATE SET
					ack_seq = MAX(sync_acks.ack_seq, excluded.ack_seq),
					updated_at = excluded.updated_at
			`, sessionID, entityType, seq, now)
			if err != nil {
				return fmt.Errorf("upsert sync_ack %s: %w", entityType, err)
			}
		}
		return nil
	})
}

// ResetSyncAcksAndClearPending atomically checks is_pending_sync_reset and, when force or pending
// is true, clears the session's sync_acks and resets is_pending_sync_reset back to 0 in one tx.
func (s *Store) ResetSyncAcksAndClearPending(ctx context.Context, sessionID string, force bool) (bool, error) {
	var didReset bool
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var pending int
		err := conn.QueryRowContext(ctx, `SELECT is_pending_sync_reset FROM sessions WHERE id = ?`, sessionID).Scan(&pending)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("query session pending sync reset: %w", err)
		}
		if !force && pending == 0 {
			return nil
		}
		if _, err := conn.ExecContext(ctx, `DELETE FROM sync_acks WHERE session_id = ?`, sessionID); err != nil {
			return fmt.Errorf("clear sync_acks: %w", err)
		}
		if pending != 0 {
			if _, err := conn.ExecContext(ctx, `UPDATE sessions SET is_pending_sync_reset = 0 WHERE id = ?`, sessionID); err != nil {
				return fmt.Errorf("clear session pending sync reset: %w", err)
			}
		}
		didReset = true
		return nil
	})
	return didReset, err
}

func (s *Store) DeleteSyncAcks(ctx context.Context, sessionID string, entityTypes []string) error {
	return s.withWriteTx(ctx, func(conn *sql.Conn) error {
		if len(entityTypes) == 0 {
			if _, err := conn.ExecContext(ctx, `DELETE FROM sync_acks WHERE session_id = ?`, sessionID); err != nil {
				return fmt.Errorf("clear sync_acks: %w", err)
			}
			return nil
		}
		placeholders := make([]string, len(entityTypes))
		args := make([]any, 0, len(entityTypes)+1)
		args = append(args, sessionID)
		for i, t := range entityTypes {
			placeholders[i] = "?"
			args = append(args, t)
		}
		query := fmt.Sprintf(
			`DELETE FROM sync_acks WHERE session_id = ? AND entity_type IN (%s)`,
			strings.Join(placeholders, ","),
		)
		if _, err := conn.ExecContext(ctx, query, args...); err != nil {
			return fmt.Errorf("delete sync_acks: %w", err)
		}
		return nil
	})
}

func (s *Store) ListAssetsForSync(ctx context.Context, ownerID string, cursor SyncCursor, limit int) ([]Asset, error) {
	clause, cursorArgs := syncIDCursorClause("a.sync_seq", "a.id", cursor, limit)
	args := append([]any{ownerID}, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.owner_id, a.type, a.external_library, a.original_path, a.original_file_name, a.checksum,
		       COALESCE(a.thumb_path, ''), COALESCE(a.preview_path, ''),
		       COALESCE(a.edited_thumb_path, ''), COALESCE(a.edited_preview_path, ''), a.edited_width, a.edited_height,
		       COALESCE(a.thumbhash, ''),
		       COALESCE(a.live_photo_video_id, ''), COALESCE(a.stack_id, ''), a.file_created_at, a.file_modified_at, a.local_date_time,
		       a.width, a.height, a.duration, a.is_favorite, a.visibility, COALESCE(a.deleted_at, ''),
		       a.sync_seq, a.created_at, a.updated_at
		FROM assets a
		WHERE a.owner_id = ? AND `+sqlANotTombstone+` `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query active assets for sync: %w", err)
	}
	defer rows.Close()

	out := make([]Asset, 0)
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
			return nil, fmt.Errorf("scan sync asset: %w", err)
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
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sync assets: %w", err)
	}
	return out, nil
}

func (s *Store) ListAssetExifsForSync(ctx context.Context, ownerID string, cursor SyncCursor, limit int) ([]AssetExifSyncRow, error) {
	clause, cursorArgs := syncIDCursorClause("a.sync_seq", "a.id", cursor, limit)
	args := append([]any{ownerID}, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.width, a.height, a.file_modified_at, a.sync_seq,
		       e.file_size_in_byte, e.make, e.model, e.lens_model, e.date_time_original, e.time_zone,
		       e.latitude, e.longitude, e.orientation, e.fps, e.iso, e.f_number, e.exposure_time, e.focal_length,
		       e.description, e.city, e.state, e.country
		FROM assets a
		LEFT JOIN asset_exif e ON e.asset_id = a.id
		WHERE a.owner_id = ? AND `+sqlANotTombstone+` `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query asset exifs for sync: %w", err)
	}
	defer rows.Close()

	out := make([]AssetExifSyncRow, 0)
	for rows.Next() {
		var r AssetExifSyncRow
		var e AssetExif
		var fileSize, iso, width, height sql.NullInt64
		var makeS, modelS, lensS, dtoS, tzS, orientS, expS, descS, cityS, stateS, countryS sql.NullString
		var lat, lon, fps, fNum, focal sql.NullFloat64

		if err := rows.Scan(
			&r.AssetID, &width, &height, &r.FileModifiedAt, &r.SyncSeq,
			&fileSize, &makeS, &modelS, &lensS, &dtoS, &tzS,
			&lat, &lon, &orientS, &fps, &iso, &fNum, &expS, &focal,
			&descS, &cityS, &stateS, &countryS,
		); err != nil {
			return nil, fmt.Errorf("scan sync asset exif: %w", err)
		}
		if width.Valid {
			v := int(width.Int64)
			r.Width = &v
		}
		if height.Valid {
			v := int(height.Int64)
			r.Height = &v
		}
		e.AssetID = r.AssetID
		if fileSize.Valid {
			v := fileSize.Int64
			e.FileSizeInByte = &v
		}
		e.Make = makeS.String
		e.Model = modelS.String
		e.LensModel = lensS.String
		e.DateTimeOriginal = dtoS.String
		e.TimeZone = tzS.String
		if lat.Valid {
			v := lat.Float64
			e.Latitude = &v
		}
		if lon.Valid {
			v := lon.Float64
			e.Longitude = &v
		}
		e.Orientation = orientS.String
		if fps.Valid {
			v := fps.Float64
			e.FPS = &v
		}
		if iso.Valid {
			v := int(iso.Int64)
			e.ISO = &v
		}
		if fNum.Valid {
			v := fNum.Float64
			e.FNumber = &v
		}
		e.ExposureTime = expS.String
		if focal.Valid {
			v := focal.Float64
			e.FocalLength = &v
		}
		e.Description = descS.String
		e.City = cityS.String
		e.State = stateS.String
		e.Country = countryS.String
		r.Exif = e
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sync asset exifs: %w", err)
	}
	return out, nil
}

type DeletedAssetRef struct {
	ID      string
	SyncSeq int64
}

func (s *Store) ListDeletedAssetsForSync(ctx context.Context, ownerID string, cursor SyncCursor, limit int) ([]DeletedAssetRef, error) {
	clause, cursorArgs := syncIDCursorClause("sync_seq", "id", cursor, limit)
	args := append([]any{ownerID}, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, sync_seq
		FROM assets
		WHERE owner_id = ? AND deleted_at IS NOT NULL AND original_path = '' `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query deleted assets for sync: %w", err)
	}
	defer rows.Close()

	out := make([]DeletedAssetRef, 0)
	for rows.Next() {
		var ref DeletedAssetRef
		if err := rows.Scan(&ref.ID, &ref.SyncSeq); err != nil {
			return nil, fmt.Errorf("scan deleted sync asset: %w", err)
		}
		out = append(out, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deleted sync assets: %w", err)
	}
	return out, nil
}

func (s *Store) ListAlbumsForSync(ctx context.Context, ownerID string, cursor SyncCursor, limit int) ([]Album, error) {
	clause, cursorArgs := syncIDCursorClause("sync_seq", "id", cursor, limit)
	args := append([]any{ownerID}, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, owner_id, name, description, COALESCE(thumbnail_asset_id, ''),
		       "order", is_pinned, is_activity_enabled,
		       created_at, updated_at, COALESCE(deleted_at, ''), sync_seq
		FROM albums
		WHERE owner_id = ? AND deleted_at IS NULL `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query albums for sync: %w", err)
	}
	defer rows.Close()

	out := make([]Album, 0)
	for rows.Next() {
		a, err := scanAlbum(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sync albums: %w", err)
	}
	return out, nil
}

func (s *Store) ListDeletedAlbumsForSync(ctx context.Context, ownerID string, cursor SyncCursor, limit int) ([]DeletedAlbumRef, error) {
	clause, cursorArgs := syncIDCursorClause("sync_seq", "id", cursor, limit)
	args := append([]any{ownerID}, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, owner_id, sync_seq
		FROM albums
		WHERE owner_id = ? AND deleted_at IS NOT NULL `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query deleted albums for sync: %w", err)
	}
	defer rows.Close()

	out := make([]DeletedAlbumRef, 0)
	for rows.Next() {
		var ref DeletedAlbumRef
		if err := rows.Scan(&ref.ID, &ref.OwnerID, &ref.SyncSeq); err != nil {
			return nil, fmt.Errorf("scan deleted sync album: %w", err)
		}
		out = append(out, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deleted sync albums: %w", err)
	}
	return out, nil
}

func (s *Store) ListAlbumAssetsForSync(ctx context.Context, ownerID string, cursor AlbumAssetSyncCursor, limit int) ([]AlbumAssetSyncRef, error) {
	clause, cursorArgs := syncAlbumAssetCursorClause(cursor, limit)
	args := append([]any{ownerID}, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT aa.album_id, aa.asset_id, COALESCE(aa.deleted_at, ''), aa.sync_seq
		FROM album_assets aa
		JOIN albums al ON al.id = aa.album_id
		JOIN assets a ON a.id = aa.asset_id
		WHERE al.owner_id = ? AND al.deleted_at IS NULL
		  AND aa.deleted_at IS NULL AND `+sqlANotTombstone+` `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query album_assets for sync: %w", err)
	}
	defer rows.Close()

	out := make([]AlbumAssetSyncRef, 0)
	for rows.Next() {
		var ref AlbumAssetSyncRef
		if err := rows.Scan(&ref.AlbumID, &ref.AssetID, &ref.DeletedAt, &ref.SyncSeq); err != nil {
			return nil, fmt.Errorf("scan sync album_asset: %w", err)
		}
		out = append(out, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sync album_assets: %w", err)
	}
	return out, nil
}

func (s *Store) ListDeletedAlbumAssetsForSync(ctx context.Context, ownerID string, cursor AlbumAssetSyncCursor, limit int) ([]AlbumAssetSyncRef, error) {
	clause, cursorArgs := syncAlbumAssetCursorClause(cursor, limit)
	args := append([]any{ownerID}, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT aa.album_id, aa.asset_id, COALESCE(aa.deleted_at, ''), aa.sync_seq
		FROM album_assets aa
		JOIN albums al ON al.id = aa.album_id
		WHERE al.owner_id = ? AND aa.deleted_at IS NOT NULL `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query deleted album_assets for sync: %w", err)
	}
	defer rows.Close()

	out := make([]AlbumAssetSyncRef, 0)
	for rows.Next() {
		var ref AlbumAssetSyncRef
		if err := rows.Scan(&ref.AlbumID, &ref.AssetID, &ref.DeletedAt, &ref.SyncSeq); err != nil {
			return nil, fmt.Errorf("scan deleted sync album_asset: %w", err)
		}
		out = append(out, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deleted sync album_assets: %w", err)
	}
	return out, nil
}
