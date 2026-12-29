package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

type DownloadAsset struct {
	ID               string
	ExternalLibrary  string
	OriginalPath     string
	OriginalFileName string
}

// ListActiveAssetsForDownloadByIDs returns owned Active Assets matching ids in request order (deduplicated).
func (s *Store) ListActiveAssetsForDownloadByIDs(ctx context.Context, ownerID string, ids []string) ([]DownloadAsset, error) {
	assets, _, err := s.ListActiveAssetsForDownloadByIDsScoped(ctx, ownerID, ids, true)
	return assets, err
}

func (s *Store) ListActiveAssetsForDownloadByIDsScoped(ctx context.Context, ownerID string, ids []string, allowLocked bool) ([]DownloadAsset, bool, error) {
	ordered := dedupeTrimmedIDs(ids)
	if len(ordered) == 0 {
		return nil, false, nil
	}

	found := make(map[string]DownloadAsset, len(ordered))
	touchedLocked := false
	// Chunk queries so large archive selections stay under SQLite's bind parameter limit.
	const chunkSize = 200
	for start := 0; start < len(ordered); start += chunkSize {
		end := start + chunkSize
		if end > len(ordered) {
			end = len(ordered)
		}
		chunk := ordered[start:end]
		placeholders := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)+1)
		args = append(args, ownerID)
		for i, id := range chunk {
			placeholders[i] = "?"
			args = append(args, id)
		}
		query := fmt.Sprintf(`
			SELECT a.id, a.external_library, a.original_path, a.original_file_name,
			       a.visibility,
			       CASE WHEN a.deleted_at IS NULL THEN 1 ELSE 0 END AS is_active,
			       CASE WHEN a.visibility = 'locked' OR (
			           a.visibility = 'hidden'
			           AND EXISTS (
			               SELECT 1 FROM assets p
			               WHERE p.owner_id = a.owner_id
			                 AND p.live_photo_video_id = a.id
			                 AND p.original_path <> ''
			                 AND p.visibility = 'locked'
			           )
			       ) THEN 1 ELSE 0 END AS is_locked
			FROM assets a
			WHERE a.owner_id = ? AND %s
			  AND a.id IN (%s)
		`, sqlANotTombstone, strings.Join(placeholders, ","))
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, false, fmt.Errorf("list assets for download: %w", err)
		}
		for rows.Next() {
			var a DownloadAsset
			var vis string
			var isActive, isLocked int
			if err := rows.Scan(&a.ID, &a.ExternalLibrary, &a.OriginalPath, &a.OriginalFileName, &vis, &isActive, &isLocked); err != nil {
				_ = rows.Close()
				return nil, false, fmt.Errorf("scan download asset: %w", err)
			}
			if isLocked != 0 {
				if !allowLocked {
					_ = rows.Close()
					return nil, false, ErrAssetLocked
				}
				touchedLocked = true
			}
			if isActive != 0 && vis != "hidden" {
				found[a.ID] = a
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, false, fmt.Errorf("iterate download assets: %w", err)
		}
		_ = rows.Close()
	}

	out := make([]DownloadAsset, 0, len(found))
	for _, id := range ordered {
		if a, ok := found[id]; ok {
			out = append(out, a)
		}
	}
	return out, touchedLocked, nil
}

// ListActiveAssetsForDownloadByAlbum returns Active Assets inside an owned non-deleted album.
func (s *Store) ListActiveAssetsForDownloadByAlbum(ctx context.Context, ownerID, albumID string) ([]DownloadAsset, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, `
		SELECT 1 FROM albums WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
	`, albumID, ownerID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("verify album for download: %w", err)
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.external_library, a.original_path, a.original_file_name
		FROM album_assets aa
		JOIN assets a ON a.id = aa.asset_id
		WHERE aa.album_id = ? AND aa.deleted_at IS NULL
		  AND a.owner_id = ? AND `+sqlAActiveNonLocked+`
		ORDER BY a.local_date_time ASC, a.id ASC
	`, albumID, ownerID)
	if err != nil {
		return nil, fmt.Errorf("list album assets for download: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]DownloadAsset, 0)
	for rows.Next() {
		var a DownloadAsset
		if err := rows.Scan(&a.ID, &a.ExternalLibrary, &a.OriginalPath, &a.OriginalFileName); err != nil {
			return nil, fmt.Errorf("scan album download asset: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate album download assets: %w", err)
	}
	return out, nil
}
