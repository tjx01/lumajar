package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrInvalidAlbumOrder = errors.New("invalid album order")
	ErrInvalidThumbnail  = errors.New("invalid album thumbnail")
)

type Album struct {
	ID                         string
	OwnerID                    string
	Name                       string
	Description                string
	ThumbnailAssetID           string
	ResolvedThumbnailAssetID   string
	Order                      string
	IsPinned                   bool
	IsActivityEnabled          bool
	CreatedAt                  string
	UpdatedAt                  string
	DeletedAt                  string
	SyncSeq                    int64
	AssetCount                 int
	HasSharedLink              bool
	StartDate                  string
	EndDate                    string
	LastModifiedAssetTimestamp string
}

type AlbumFilter struct {
	OwnerID string
	AssetID string
	Name    string
}

type AlbumUpdate struct {
	Name              *string
	Description       *string
	ThumbnailAssetID  *string
	Order             *string
	IsPinned          *bool
	IsActivityEnabled *bool
}

type AlbumAssetResult struct {
	ID      string
	Success bool
	Error   string
}

type DeletedAlbumRef struct {
	ID      string
	OwnerID string
	SyncSeq int64
}

type AlbumAssetSyncRef struct {
	AlbumID   string
	AssetID   string
	DeletedAt string
	SyncSeq   int64
}

func isValidAlbumOrder(order string) bool {
	return order == "asc" || order == "desc"
}

func tombstoneAlbumRefsForAssetConn(ctx context.Context, conn *sql.Conn, assetID, now string) error {
	rows, err := conn.QueryContext(ctx, `
		SELECT album_id FROM album_assets
		WHERE asset_id = ? AND deleted_at IS NULL
	`, assetID)
	if err != nil {
		return fmt.Errorf("list album_assets for purged asset %s: %w", assetID, err)
	}
	var memberAlbumIDs []string
	for rows.Next() {
		var albumID string
		if err := rows.Scan(&albumID); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan album_id for purged asset %s: %w", assetID, err)
		}
		memberAlbumIDs = append(memberAlbumIDs, albumID)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate album_assets for purged asset %s: %w", assetID, err)
	}
	_ = rows.Close()

	for _, albumID := range memberAlbumIDs {
		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE album_assets
			SET deleted_at = ?, sync_seq = ?
			WHERE album_id = ? AND asset_id = ? AND deleted_at IS NULL
		`, now, seq, albumID, assetID); err != nil {
			return fmt.Errorf("tombstone album_asset (%s, %s): %w", albumID, assetID, err)
		}
	}

	// Clear explicit album cover pointers even if the asset was already removed from album_assets.
	thumbRows, err := conn.QueryContext(ctx, `
		SELECT id FROM albums
		WHERE thumbnail_asset_id = ? AND deleted_at IS NULL
	`, assetID)
	if err != nil {
		return fmt.Errorf("list albums referencing purged thumbnail %s: %w", assetID, err)
	}
	var thumbAlbumIDs []string
	for thumbRows.Next() {
		var albumID string
		if err := thumbRows.Scan(&albumID); err != nil {
			_ = thumbRows.Close()
			return fmt.Errorf("scan album id for purged thumbnail %s: %w", assetID, err)
		}
		thumbAlbumIDs = append(thumbAlbumIDs, albumID)
	}
	if err := thumbRows.Err(); err != nil {
		_ = thumbRows.Close()
		return fmt.Errorf("iterate albums referencing purged thumbnail %s: %w", assetID, err)
	}
	_ = thumbRows.Close()

	for _, albumID := range thumbAlbumIDs {
		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE albums
			SET thumbnail_asset_id = NULL, sync_seq = ?, updated_at = ?
			WHERE id = ?
		`, seq, now, albumID); err != nil {
			return fmt.Errorf("clear purged thumbnail on album %s: %w", albumID, err)
		}
	}
	return nil
}

func (s *Store) CreateAlbum(ctx context.Context, ownerID, name, description string, assetIDs []string) (Album, error) {
	name = strings.TrimSpace(name)
	id, err := NewUUIDv4()
	if err != nil {
		return Album{}, fmt.Errorf("generate album id: %w", err)
	}
	now := s.nowTime().Format(time.RFC3339Nano)

	var out Album
	err = s.withWriteTx(ctx, func(conn *sql.Conn) error {
		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, `
			INSERT INTO albums (
				id, owner_id, name, description, thumbnail_asset_id,
				"order", is_pinned, is_activity_enabled,
				created_at, updated_at, deleted_at, sync_seq
			) VALUES (?, ?, ?, ?, NULL, 'desc', 0, 0, ?, ?, NULL, ?)
		`, id, ownerID, name, description, now, now, seq)
		if err != nil {
			return fmt.Errorf("insert album: %w", err)
		}

		seen := make(map[string]struct{}, len(assetIDs))
		for _, rawID := range assetIDs {
			assetID := strings.TrimSpace(rawID)
			if assetID == "" {
				continue
			}
			if _, dup := seen[assetID]; dup {
				continue
			}
			seen[assetID] = struct{}{}

			var exists int
			err := conn.QueryRowContext(ctx, `
				SELECT 1 FROM assets
				WHERE id = ? AND owner_id = ? AND `+sqlActiveNonLocked, assetID, ownerID).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("verify asset %s for new album: %w", assetID, err)
			}

			mSeq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				INSERT INTO album_assets (album_id, asset_id, created_at, deleted_at, sync_seq)
				VALUES (?, ?, ?, NULL, ?)
			`, id, assetID, now, mSeq); err != nil {
				return fmt.Errorf("insert album_asset (%s, %s): %w", id, assetID, err)
			}
		}

		out, err = getAlbumConn(ctx, conn, id, ownerID, now)
		return err
	})
	if err != nil {
		return Album{}, err
	}
	return out, nil
}

func (s *Store) ListAlbums(ctx context.Context, f AlbumFilter) ([]Album, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire sqlite conn: %w", err)
	}
	defer func() { _ = conn.Close() }()
	return listAlbumsConn(ctx, conn, f, "", s.nowTime().Format(time.RFC3339Nano))
}

func (s *Store) GetAlbum(ctx context.Context, id, ownerID string) (Album, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return Album{}, fmt.Errorf("acquire sqlite conn: %w", err)
	}
	defer func() { _ = conn.Close() }()
	return getAlbumConn(ctx, conn, id, ownerID, s.nowTime().Format(time.RFC3339Nano))
}

func (s *Store) AlbumExistsForOwner(ctx context.Context, id, ownerID string) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, `
		SELECT 1 FROM albums WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
	`, id, ownerID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check album existence: %w", err)
	}
	return true, nil
}

func getAlbumConn(ctx context.Context, conn *sql.Conn, id, ownerID, now string) (Album, error) {
	albums, err := listAlbumsConn(ctx, conn, AlbumFilter{OwnerID: ownerID}, id, now)
	if err != nil {
		return Album{}, err
	}
	if len(albums) == 0 {
		return Album{}, ErrNotFound
	}
	return albums[0], nil
}

func listAlbumsConn(ctx context.Context, conn *sql.Conn, f AlbumFilter, albumID, now string) ([]Album, error) {
	conds := []string{"al.owner_id = ?", "al.deleted_at IS NULL"}
	args := []any{f.OwnerID, now, f.OwnerID}

	if albumID != "" {
		conds = append(conds, "al.id = ?")
		args = append(args, albumID)
	}
	if assetID := strings.TrimSpace(f.AssetID); assetID != "" {
		conds = append(conds, `EXISTS (
			SELECT 1 FROM album_assets aa
			JOIN assets a ON a.id = aa.asset_id
			WHERE aa.album_id = al.id AND aa.asset_id = ?
			  AND aa.deleted_at IS NULL AND `+sqlAActiveNonLocked+`
		)`)
		args = append(args, assetID)
	}
	if name := strings.TrimSpace(f.Name); name != "" {
		conds = append(conds, `instr(LOWER(al.name), LOWER(?)) > 0`)
		args = append(args, name)
	}

	query := fmt.Sprintf(`
		WITH active_members AS (
			SELECT aa.album_id, a.id AS asset_id, a.local_date_time, a.updated_at,
			       ROW_NUMBER() OVER (PARTITION BY aa.album_id ORDER BY a.local_date_time DESC, a.id DESC) AS rn
			FROM album_assets aa
			JOIN assets a ON a.id = aa.asset_id
			JOIN albums al ON al.id = aa.album_id
			WHERE al.owner_id = ? AND al.deleted_at IS NULL
			  AND aa.deleted_at IS NULL AND %s
		),
		album_stats AS (
			SELECT album_id,
			       COUNT(*) AS asset_count,
			       MIN(local_date_time) AS start_date,
			       MAX(local_date_time) AS end_date,
			       MAX(updated_at) AS last_mod,
			       MAX(CASE WHEN rn = 1 THEN asset_id END) AS latest_asset_id
			FROM active_members
			GROUP BY album_id
		),
		album_shared AS (
			SELECT DISTINCT album_id
			FROM shared_links
			WHERE album_id IS NOT NULL
			  AND (expires_at IS NULL OR julianday(expires_at) > julianday(?))
		)
		SELECT al.id, al.owner_id, al.name, al.description, COALESCE(al.thumbnail_asset_id, ''),
		       al."order", al.is_pinned, al.is_activity_enabled,
		       al.created_at, al.updated_at, COALESCE(al.deleted_at, ''), al.sync_seq,
		       COALESCE(st.asset_count, 0),
		       COALESCE(st.start_date, ''),
		       COALESCE(st.end_date, ''),
		       COALESCE(st.last_mod, ''),
		       CASE WHEN sh.album_id IS NOT NULL THEN 1 ELSE 0 END,
		       CASE WHEN thumb_a.id IS NOT NULL THEN thumb_a.id ELSE COALESCE(st.latest_asset_id, '') END
		FROM albums al
		LEFT JOIN album_stats st ON st.album_id = al.id
		LEFT JOIN album_shared sh ON sh.album_id = al.id
		LEFT JOIN album_assets thumb_aa
			ON thumb_aa.album_id = al.id AND thumb_aa.asset_id = al.thumbnail_asset_id AND thumb_aa.deleted_at IS NULL
		LEFT JOIN assets thumb_a
			ON thumb_a.id = thumb_aa.asset_id AND thumb_a.deleted_at IS NULL AND thumb_a.original_path <> '' AND thumb_a.visibility NOT IN ('hidden', 'locked')
		WHERE %s
		ORDER BY al.is_pinned DESC, al.created_at DESC, al.id ASC
	`, sqlAActiveNonLocked, strings.Join(conds, " AND "))

	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list albums: %w", err)
	}
	defer rows.Close()

	out := make([]Album, 0)
	for rows.Next() {
		var a Album
		var pinned, activity, hasShared int
		if err := rows.Scan(
			&a.ID, &a.OwnerID, &a.Name, &a.Description, &a.ThumbnailAssetID,
			&a.Order, &pinned, &activity,
			&a.CreatedAt, &a.UpdatedAt, &a.DeletedAt, &a.SyncSeq,
			&a.AssetCount, &a.StartDate, &a.EndDate, &a.LastModifiedAssetTimestamp,
			&hasShared, &a.ResolvedThumbnailAssetID,
		); err != nil {
			return nil, fmt.Errorf("scan album: %w", err)
		}
		a.IsPinned = pinned != 0
		a.IsActivityEnabled = activity != 0
		a.HasSharedLink = hasShared != 0
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate albums: %w", err)
	}
	return out, nil
}

func (s *Store) UpdateAlbum(ctx context.Context, id, ownerID string, upd AlbumUpdate) (Album, error) {
	if upd.Order != nil && !isValidAlbumOrder(*upd.Order) {
		return Album{}, ErrInvalidAlbumOrder
	}

	var out Album
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		now := s.nowTime().Format(time.RFC3339Nano)
		cur, err := getAlbumConn(ctx, conn, id, ownerID, now)
		if err != nil {
			return err
		}

		name := cur.Name
		if upd.Name != nil {
			name = strings.TrimSpace(*upd.Name)
		}
		desc := cur.Description
		if upd.Description != nil {
			desc = *upd.Description
		}
		order := cur.Order
		if upd.Order != nil {
			order = *upd.Order
		}
		pinned := cur.IsPinned
		if upd.IsPinned != nil {
			pinned = *upd.IsPinned
		}
		activity := cur.IsActivityEnabled
		if upd.IsActivityEnabled != nil {
			activity = *upd.IsActivityEnabled
		}
		thumbID := cur.ThumbnailAssetID
		if upd.ThumbnailAssetID != nil {
			candidate := strings.TrimSpace(*upd.ThumbnailAssetID)
			if candidate != "" {
				var valid int
				err := conn.QueryRowContext(ctx, `
					SELECT 1 FROM album_assets aa
					JOIN assets a ON a.id = aa.asset_id
					WHERE aa.album_id = ? AND aa.asset_id = ?
					  AND a.owner_id = ? AND aa.deleted_at IS NULL
					  AND `+sqlAActiveNonLocked, id, candidate, ownerID).Scan(&valid)
				if errors.Is(err, sql.ErrNoRows) {
					return ErrInvalidThumbnail
				}
				if err != nil {
					return fmt.Errorf("validate album thumbnail %s: %w", candidate, err)
				}
			}
			thumbID = candidate
		}

		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		now = s.nowTime().Format(time.RFC3339Nano)
		pinnedInt, activityInt := 0, 0
		if pinned {
			pinnedInt = 1
		}
		if activity {
			activityInt = 1
		}

		if _, err := conn.ExecContext(ctx, `
			UPDATE albums
			SET name = ?, description = ?, thumbnail_asset_id = ?,
			    "order" = ?, is_pinned = ?, is_activity_enabled = ?,
			    sync_seq = ?, updated_at = ?
			WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
		`, name, desc, nullIfEmpty(thumbID), order, pinnedInt, activityInt, seq, now, id, ownerID); err != nil {
			return fmt.Errorf("update album %s: %w", id, err)
		}

		out, err = getAlbumConn(ctx, conn, id, ownerID, now)
		return err
	})
	if err != nil {
		return Album{}, err
	}
	return out, nil
}

// DeleteAlbum soft-deletes the album and its active membership rows without touching underlying assets.
func (s *Store) DeleteAlbum(ctx context.Context, id, ownerID string) error {
	return s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var exists int
		err := conn.QueryRowContext(ctx, `
			SELECT 1 FROM albums WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
		`, id, ownerID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("check album before delete: %w", err)
		}

		now := s.nowTime().Format(time.RFC3339Nano)
		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE albums
			SET deleted_at = ?, sync_seq = ?, updated_at = ?
			WHERE id = ? AND owner_id = ?
		`, now, seq, now, id, ownerID); err != nil {
			return fmt.Errorf("delete album %s: %w", id, err)
		}

		rows, err := conn.QueryContext(ctx, `
			SELECT asset_id FROM album_assets WHERE album_id = ? AND deleted_at IS NULL
		`, id)
		if err != nil {
			return fmt.Errorf("list album_assets for album delete: %w", err)
		}
		var assetIDs []string
		for rows.Next() {
			var aid string
			if err := rows.Scan(&aid); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan album_asset for delete: %w", err)
			}
			assetIDs = append(assetIDs, aid)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("iterate album_assets for delete: %w", err)
		}
		_ = rows.Close()

		for _, aid := range assetIDs {
			mSeq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				UPDATE album_assets
				SET deleted_at = ?, sync_seq = ?
				WHERE album_id = ? AND asset_id = ? AND deleted_at IS NULL
			`, now, mSeq, id, aid); err != nil {
				return fmt.Errorf("tombstone album_asset on album delete: %w", err)
			}
		}
		// Soft-deleting an album does not fire ON DELETE CASCADE, so delete its shared links explicitly.
		if _, err := conn.ExecContext(ctx, `DELETE FROM shared_links WHERE album_id = ?`, id); err != nil {
			return fmt.Errorf("delete shared_links for album %s: %w", id, err)
		}

		return nil
	})
}

func (s *Store) AddAssetsToAlbum(ctx context.Context, albumID, ownerID string, assetIDs []string) ([]AlbumAssetResult, error) {
	results := make([]AlbumAssetResult, 0, len(assetIDs))
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var exists int
		err := conn.QueryRowContext(ctx, `
			SELECT 1 FROM albums WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
		`, albumID, ownerID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("check album before add assets: %w", err)
		}

		now := s.nowTime().Format(time.RFC3339Nano)
		for _, rawID := range assetIDs {
			assetID := strings.TrimSpace(rawID)
			if assetID == "" {
				results = append(results, AlbumAssetResult{ID: rawID, Success: false, Error: "not_found"})
				continue
			}

			var aOwner, deletedAt, origPath, visibility string
			err := conn.QueryRowContext(ctx, `
				SELECT owner_id, COALESCE(deleted_at, ''), original_path, visibility
				FROM assets WHERE id = ?
			`, assetID).Scan(&aOwner, &deletedAt, &origPath, &visibility)
			if errors.Is(err, sql.ErrNoRows) || deletedAt != "" || origPath == "" || visibility == "hidden" {
				results = append(results, AlbumAssetResult{ID: assetID, Success: false, Error: "not_found"})
				continue
			}
			if err != nil {
				return fmt.Errorf("lookup asset %s for album add: %w", assetID, err)
			}
			if aOwner != ownerID || visibility == "locked" {
				results = append(results, AlbumAssetResult{ID: assetID, Success: false, Error: "no_permission"})
				continue
			}

			var mDeleted sql.NullString
			err = conn.QueryRowContext(ctx, `
				SELECT deleted_at FROM album_assets WHERE album_id = ? AND asset_id = ?
			`, albumID, assetID).Scan(&mDeleted)
			switch {
			case err == nil && !mDeleted.Valid:
				results = append(results, AlbumAssetResult{ID: assetID, Success: false, Error: "duplicate"})
			case err == nil && mDeleted.Valid:
				seq, err := nextSyncSeqConn(ctx, conn)
				if err != nil {
					return err
				}
				if _, err := conn.ExecContext(ctx, `
					UPDATE album_assets
					SET deleted_at = NULL, created_at = ?, sync_seq = ?
					WHERE album_id = ? AND asset_id = ?
				`, now, seq, albumID, assetID); err != nil {
					return fmt.Errorf("restore album_asset (%s, %s): %w", albumID, assetID, err)
				}
				results = append(results, AlbumAssetResult{ID: assetID, Success: true})
			case errors.Is(err, sql.ErrNoRows):
				seq, err := nextSyncSeqConn(ctx, conn)
				if err != nil {
					return err
				}
				if _, err := conn.ExecContext(ctx, `
					INSERT INTO album_assets (album_id, asset_id, created_at, deleted_at, sync_seq)
					VALUES (?, ?, ?, NULL, ?)
				`, albumID, assetID, now, seq); err != nil {
					return fmt.Errorf("insert album_asset (%s, %s): %w", albumID, assetID, err)
				}
				results = append(results, AlbumAssetResult{ID: assetID, Success: true})
			default:
				return fmt.Errorf("check album_asset (%s, %s): %w", albumID, assetID, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

func (s *Store) RemoveAssetsFromAlbum(ctx context.Context, albumID, ownerID string, assetIDs []string) ([]AlbumAssetResult, error) {
	results := make([]AlbumAssetResult, 0, len(assetIDs))
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var curThumb sql.NullString
		err := conn.QueryRowContext(ctx, `
			SELECT thumbnail_asset_id FROM albums WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
		`, albumID, ownerID).Scan(&curThumb)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("check album before remove assets: %w", err)
		}

		now := s.nowTime().Format(time.RFC3339Nano)
		clearThumb := false
		for _, rawID := range assetIDs {
			assetID := strings.TrimSpace(rawID)
			if assetID == "" {
				results = append(results, AlbumAssetResult{ID: rawID, Success: false, Error: "not_found"})
				continue
			}

			var exists int
			err := conn.QueryRowContext(ctx, `
				SELECT 1 FROM album_assets
				WHERE album_id = ? AND asset_id = ? AND deleted_at IS NULL
			`, albumID, assetID).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				results = append(results, AlbumAssetResult{ID: assetID, Success: false, Error: "not_found"})
				continue
			}
			if err != nil {
				return fmt.Errorf("check album_asset (%s, %s) before remove: %w", albumID, assetID, err)
			}

			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				UPDATE album_assets
				SET deleted_at = ?, sync_seq = ?
				WHERE album_id = ? AND asset_id = ? AND deleted_at IS NULL
			`, now, seq, albumID, assetID); err != nil {
				return fmt.Errorf("remove album_asset (%s, %s): %w", albumID, assetID, err)
			}
			if curThumb.Valid && curThumb.String == assetID {
				clearThumb = true
			}
			results = append(results, AlbumAssetResult{ID: assetID, Success: true})
		}

		if clearThumb {
			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				UPDATE albums
				SET thumbnail_asset_id = NULL, sync_seq = ?, updated_at = ?
				WHERE id = ? AND owner_id = ?
			`, seq, now, albumID, ownerID); err != nil {
				return fmt.Errorf("clear removed thumbnail on album %s: %w", albumID, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

func (s *Store) GetAlbumStatistics(ctx context.Context, ownerID string) (int, error) {
	var owned int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM albums WHERE owner_id = ? AND deleted_at IS NULL
	`, ownerID).Scan(&owned)
	if err != nil {
		return 0, fmt.Errorf("query album statistics: %w", err)
	}
	return owned, nil
}

// AddAssetsToAlbums atomically adds all assets to all albums in a single transaction.
// Returns "" on success, "not_found" if any album or non-locked asset is missing/deleted/hidden,
// or "no_permission" if any asset belongs to another user or is locked.
func (s *Store) AddAssetsToAlbums(ctx context.Context, ownerID string, albumIDs, assetIDs []string) (string, []string, error) {
	uniqueAlbums := dedupeTrimmedIDs(albumIDs)
	uniqueAssets := dedupeTrimmedIDs(assetIDs)
	if len(uniqueAlbums) == 0 || len(uniqueAssets) == 0 {
		return "not_found", nil, nil
	}

	var updatedAlbums []string
	var errReason string
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		for _, albumID := range uniqueAlbums {
			var exists int
			err := conn.QueryRowContext(ctx, `
				SELECT 1 FROM albums WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
			`, albumID, ownerID).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				errReason = "not_found"
				return nil
			}
			if err != nil {
				return fmt.Errorf("check album %s for bulk add: %w", albumID, err)
			}
		}

		for _, assetID := range uniqueAssets {
			var aOwner, deletedAt, origPath, visibility string
			err := conn.QueryRowContext(ctx, `
				SELECT owner_id, COALESCE(deleted_at, ''), original_path, visibility
				FROM assets WHERE id = ?
			`, assetID).Scan(&aOwner, &deletedAt, &origPath, &visibility)
			if errors.Is(err, sql.ErrNoRows) || deletedAt != "" || origPath == "" || visibility == "hidden" {
				errReason = "not_found"
				return nil
			}
			if err != nil {
				return fmt.Errorf("lookup asset %s for bulk album add: %w", assetID, err)
			}
			if aOwner != ownerID || visibility == "locked" {
				errReason = "no_permission"
				return nil
			}
		}

		now := s.nowTime().Format(time.RFC3339Nano)
		for _, albumID := range uniqueAlbums {
			changed := false
			for _, assetID := range uniqueAssets {
				var mDeleted sql.NullString
				err := conn.QueryRowContext(ctx, `
					SELECT deleted_at FROM album_assets WHERE album_id = ? AND asset_id = ?
				`, albumID, assetID).Scan(&mDeleted)
				switch {
				case err == nil && !mDeleted.Valid:
					continue
				case err == nil && mDeleted.Valid:
					seq, err := nextSyncSeqConn(ctx, conn)
					if err != nil {
						return err
					}
					if _, err := conn.ExecContext(ctx, `
						UPDATE album_assets
						SET deleted_at = NULL, created_at = ?, sync_seq = ?
						WHERE album_id = ? AND asset_id = ?
					`, now, seq, albumID, assetID); err != nil {
						return fmt.Errorf("restore album_asset (%s, %s): %w", albumID, assetID, err)
					}
					changed = true
				case errors.Is(err, sql.ErrNoRows):
					seq, err := nextSyncSeqConn(ctx, conn)
					if err != nil {
						return err
					}
					if _, err := conn.ExecContext(ctx, `
						INSERT INTO album_assets (album_id, asset_id, created_at, deleted_at, sync_seq)
						VALUES (?, ?, ?, NULL, ?)
					`, albumID, assetID, now, seq); err != nil {
						return fmt.Errorf("insert album_asset (%s, %s): %w", albumID, assetID, err)
					}
					changed = true
				default:
					return fmt.Errorf("check album_asset (%s, %s): %w", albumID, assetID, err)
				}
			}
			if changed {
				updatedAlbums = append(updatedAlbums, albumID)
			}
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	return errReason, updatedAlbums, nil
}

func scanAlbum(rows *sql.Rows) (Album, error) {
	var a Album
	var pinned, activity int
	if err := rows.Scan(
		&a.ID, &a.OwnerID, &a.Name, &a.Description, &a.ThumbnailAssetID,
		&a.Order, &pinned, &activity,
		&a.CreatedAt, &a.UpdatedAt, &a.DeletedAt, &a.SyncSeq,
	); err != nil {
		return Album{}, fmt.Errorf("scan album: %w", err)
	}
	a.IsPinned = pinned != 0
	a.IsActivityEnabled = activity != 0
	return a, nil
}
