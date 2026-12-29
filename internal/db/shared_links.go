package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrSharedLinkNotIndividual = errors.New("assets can only be modified on INDIVIDUAL shared links")

type SharedLink struct {
	ID            string
	UserID        string
	Key           string
	Slug          string
	Type          string // "ALBUM" or "INDIVIDUAL"
	AlbumID       string
	Description   string
	PasswordHash  string
	ExpiresAt     string
	AllowDownload bool
	ShowMetadata  bool
	CreatedAt     string
	UpdatedAt     string
}

type SharedLinkWithDetails struct {
	Link   SharedLink
	Owner  User
	Album  *Album
	Assets []SearchAssetRow
}

type SharedLinkFilter struct {
	UserID  string
	AlbumID string
	ID      string
}

type SharedLinkCreateInput struct {
	UserID        string
	Key           string
	Slug          string
	Type          string
	AlbumID       string
	Description   string
	PasswordHash  string
	ExpiresAt     string
	AllowDownload bool
	ShowMetadata  bool
}

type SharedLinkUpdateInput struct {
	Slug          *string
	Description   *string
	PasswordHash  *string
	ExpiresAt     *string
	AllowDownload *bool
	ShowMetadata  *bool
}

type SharedLinkAssetResult struct {
	AssetID string
	Success bool
	Error   string
}

// IsExpired reports whether expiresAt is non-empty and at or before now.
func (l SharedLink) IsExpired(now time.Time) bool {
	if l.ExpiresAt == "" {
		return false
	}
	t, err := parseFlexTime(l.ExpiresAt)
	if err != nil {
		return true
	}
	return !t.After(now)
}

func scanSharedLinkRow(scanner interface{ Scan(...any) error }) (SharedLink, error) {
	var l SharedLink
	var slug, albumID, desc, pwHash, expAt sql.NullString
	var allowDL, showMeta int
	err := scanner.Scan(
		&l.ID, &l.UserID, &l.Key, &slug, &l.Type, &albumID,
		&desc, &pwHash, &expAt, &allowDL, &showMeta,
		&l.CreatedAt, &l.UpdatedAt,
	)
	if err != nil {
		return SharedLink{}, err
	}
	l.Slug = slug.String
	l.AlbumID = albumID.String
	l.Description = desc.String
	l.PasswordHash = pwHash.String
	l.ExpiresAt = expAt.String
	l.AllowDownload = allowDL != 0
	l.ShowMetadata = showMeta != 0
	return l, nil
}

func (s *Store) CreateSharedLink(ctx context.Context, in SharedLinkCreateInput, assetIDs []string) (SharedLinkWithDetails, error) {
	id, err := NewUUIDv4()
	if err != nil {
		return SharedLinkWithDetails{}, fmt.Errorf("generate shared link id: %w", err)
	}
	now := s.nowTime().Format(time.RFC3339Nano)
	allowDL, showMeta := 0, 0
	if in.AllowDownload {
		allowDL = 1
	}
	if in.ShowMetadata {
		showMeta = 1
	}

	var out SharedLinkWithDetails
	err = s.withWriteTx(ctx, func(conn *sql.Conn) error {
		if in.Type == "ALBUM" {
			var exists int
			err := conn.QueryRowContext(ctx, `
				SELECT 1 FROM albums WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
			`, in.AlbumID, in.UserID).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return fmt.Errorf("verify album for shared link: %w", err)
			}
		}

		_, err := conn.ExecContext(ctx, `
			INSERT INTO shared_links (
				id, user_id, key, slug, type, album_id, description,
				password_hash, expires_at, allow_download, show_metadata,
				created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, id, in.UserID, in.Key, nullIfEmpty(in.Slug), in.Type, nullIfEmpty(in.AlbumID),
			nullIfEmpty(in.Description), nullIfEmpty(in.PasswordHash), nullIfEmpty(in.ExpiresAt),
			allowDL, showMeta, now, now)
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
				return ErrAlreadyExists
			}
			return fmt.Errorf("insert shared link: %w", err)
		}

		if in.Type == "INDIVIDUAL" {
			seen := make(map[string]struct{}, len(assetIDs))
			for _, rawID := range assetIDs {
				aid := strings.TrimSpace(rawID)
				if aid == "" {
					continue
				}
				if _, dup := seen[aid]; dup {
					continue
				}
				seen[aid] = struct{}{}

				var exists int
				err := conn.QueryRowContext(ctx, `
					SELECT 1 FROM assets
					WHERE id = ? AND owner_id = ? AND `+sqlActiveNonLocked, aid, in.UserID).Scan(&exists)
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				if err != nil {
					return fmt.Errorf("verify asset %s for shared link: %w", aid, err)
				}
				if _, err := conn.ExecContext(ctx, `
					INSERT INTO shared_link_assets (shared_link_id, asset_id) VALUES (?, ?)
					ON CONFLICT DO NOTHING
				`, id, aid); err != nil {
					return fmt.Errorf("insert shared_link_asset (%s, %s): %w", id, aid, err)
				}
			}
		}

		out, err = getSharedLinkDetailsConn(ctx, conn, id, now)
		return err
	})
	if err != nil {
		return SharedLinkWithDetails{}, err
	}
	return out, nil
}

func (s *Store) ListSharedLinks(ctx context.Context, f SharedLinkFilter) ([]SharedLinkWithDetails, error) {
	conds := []string{"user_id = ?"}
	args := []any{f.UserID}
	if albumID := strings.TrimSpace(f.AlbumID); albumID != "" {
		conds = append(conds, "album_id = ?")
		args = append(args, albumID)
	}
	if id := strings.TrimSpace(f.ID); id != "" {
		conds = append(conds, "id = ?")
		args = append(args, id)
	}

	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire sqlite conn: %w", err)
	}
	defer func() { _ = conn.Close() }()

	query := fmt.Sprintf(`
		SELECT id, user_id, key, slug, type, album_id, description,
		       password_hash, expires_at, allow_download, show_metadata,
		       created_at, updated_at
		FROM shared_links
		WHERE %s
		ORDER BY created_at DESC, id ASC
	`, strings.Join(conds, " AND "))

	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list shared links: %w", err)
	}
	var links []SharedLink
	for rows.Next() {
		l, err := scanSharedLinkRow(rows)
		if err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan shared link: %w", err)
		}
		links = append(links, l)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate shared links: %w", err)
	}
	_ = rows.Close()

	now := s.nowTime().Format(time.RFC3339Nano)
	out := make([]SharedLinkWithDetails, 0, len(links))
	for _, l := range links {
		d, err := populateSharedLinkDetailsConn(ctx, conn, l, now)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

func (s *Store) GetSharedLinkByID(ctx context.Context, id, userID string) (SharedLinkWithDetails, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return SharedLinkWithDetails{}, fmt.Errorf("acquire sqlite conn: %w", err)
	}
	defer func() { _ = conn.Close() }()

	d, err := getSharedLinkDetailsConn(ctx, conn, id, s.nowTime().Format(time.RFC3339Nano))
	if err != nil {
		return SharedLinkWithDetails{}, err
	}
	if d.Link.UserID != userID {
		return SharedLinkWithDetails{}, ErrNotFound
	}
	return d, nil
}

func (s *Store) GetSharedLinkByKeyOrSlug(ctx context.Context, key, slug string) (SharedLink, error) {
	var (
		query string
		arg   string
	)
	if key != "" {
		query = `
			SELECT id, user_id, key, slug, type, album_id, description,
			       password_hash, expires_at, allow_download, show_metadata,
			       created_at, updated_at
			FROM shared_links WHERE key = ?
		`
		arg = key
	} else if slug != "" {
		query = `
			SELECT id, user_id, key, slug, type, album_id, description,
			       password_hash, expires_at, allow_download, show_metadata,
			       created_at, updated_at
			FROM shared_links WHERE slug = ?
		`
		arg = slug
	} else {
		return SharedLink{}, ErrNotFound
	}

	l, err := scanSharedLinkRow(s.db.QueryRowContext(ctx, query, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return SharedLink{}, ErrNotFound
	}
	if err != nil {
		return SharedLink{}, fmt.Errorf("query shared link: %w", err)
	}
	// Defense in depth: treat ALBUM links whose album was soft-deleted as non-existent.
	if l.Type == "ALBUM" {
		if l.AlbumID == "" {
			return SharedLink{}, ErrNotFound
		}
		var exists int
		err := s.db.QueryRowContext(ctx, `SELECT 1 FROM albums WHERE id = ? AND deleted_at IS NULL`, l.AlbumID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return SharedLink{}, ErrNotFound
		}
		if err != nil {
			return SharedLink{}, fmt.Errorf("verify shared link album: %w", err)
		}
	}
	return l, nil
}

func (s *Store) GetSharedLinkDetails(ctx context.Context, id string) (SharedLinkWithDetails, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return SharedLinkWithDetails{}, fmt.Errorf("acquire sqlite conn: %w", err)
	}
	defer func() { _ = conn.Close() }()
	return getSharedLinkDetailsConn(ctx, conn, id, s.nowTime().Format(time.RFC3339Nano))
}

func (s *Store) SharedLinkActiveByKeyOrSlug(ctx context.Context, key, slug string) (bool, error) {
	l, err := s.GetSharedLinkByKeyOrSlug(ctx, key, slug)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !l.IsExpired(s.nowTime()), nil
}

func (s *Store) UpdateSharedLink(ctx context.Context, id, userID string, in SharedLinkUpdateInput) (SharedLinkWithDetails, error) {
	var out SharedLinkWithDetails
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		cur, err := scanSharedLinkRow(conn.QueryRowContext(ctx, `
			SELECT id, user_id, key, slug, type, album_id, description,
			       password_hash, expires_at, allow_download, show_metadata,
			       created_at, updated_at
			FROM shared_links WHERE id = ? AND user_id = ?
		`, id, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("select shared link for update: %w", err)
		}

		if in.Slug != nil {
			cur.Slug = *in.Slug
		}
		if in.Description != nil {
			cur.Description = *in.Description
		}
		if in.PasswordHash != nil {
			cur.PasswordHash = *in.PasswordHash
		}
		if in.ExpiresAt != nil {
			cur.ExpiresAt = *in.ExpiresAt
		}
		if in.AllowDownload != nil {
			cur.AllowDownload = *in.AllowDownload
		}
		if in.ShowMetadata != nil {
			cur.ShowMetadata = *in.ShowMetadata
		}
		allowDL, showMeta := 0, 0
		if cur.AllowDownload {
			allowDL = 1
		}
		if cur.ShowMetadata {
			showMeta = 1
		}
		now := s.nowTime().Format(time.RFC3339Nano)
		if _, err := conn.ExecContext(ctx, `
			UPDATE shared_links
			SET slug = ?, description = ?, password_hash = ?, expires_at = ?,
			    allow_download = ?, show_metadata = ?, updated_at = ?
			WHERE id = ? AND user_id = ?
		`, nullIfEmpty(cur.Slug), nullIfEmpty(cur.Description), nullIfEmpty(cur.PasswordHash),
			nullIfEmpty(cur.ExpiresAt), allowDL, showMeta, now, id, userID); err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
				return ErrAlreadyExists
			}
			return fmt.Errorf("update shared link %s: %w", id, err)
		}

		out, err = getSharedLinkDetailsConn(ctx, conn, id, now)
		return err
	})
	if err != nil {
		return SharedLinkWithDetails{}, err
	}
	return out, nil
}

func (s *Store) DeleteSharedLink(ctx context.Context, id, userID string) error {
	res, err := s.execWrite(ctx, `DELETE FROM shared_links WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return fmt.Errorf("delete shared link: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete shared link rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) AddSharedLinkAssets(ctx context.Context, linkID, userID string, assetIDs []string) ([]SharedLinkAssetResult, error) {
	results := make([]SharedLinkAssetResult, 0, len(assetIDs))
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var linkType string
		err := conn.QueryRowContext(ctx, `
			SELECT type FROM shared_links WHERE id = ? AND user_id = ?
		`, linkID, userID).Scan(&linkType)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("verify shared link for add assets: %w", err)
		}
		if linkType != "INDIVIDUAL" {
			return ErrSharedLinkNotIndividual
		}

		for _, rawID := range assetIDs {
			aid := strings.TrimSpace(rawID)
			if aid == "" {
				results = append(results, SharedLinkAssetResult{AssetID: rawID, Success: false, Error: "not_found"})
				continue
			}

			var aOwner, deletedAt, origPath, visibility string
			err := conn.QueryRowContext(ctx, `
				SELECT owner_id, COALESCE(deleted_at, ''), original_path, visibility
				FROM assets WHERE id = ?
			`, aid).Scan(&aOwner, &deletedAt, &origPath, &visibility)
			if errors.Is(err, sql.ErrNoRows) || deletedAt != "" || origPath == "" || visibility == "hidden" {
				results = append(results, SharedLinkAssetResult{AssetID: aid, Success: false, Error: "not_found"})
				continue
			}
			if err != nil {
				return fmt.Errorf("lookup asset %s for shared link add: %w", aid, err)
			}
			if aOwner != userID || visibility == "locked" {
				results = append(results, SharedLinkAssetResult{AssetID: aid, Success: false, Error: "no_permission"})
				continue
			}

			res, err := conn.ExecContext(ctx, `
				INSERT INTO shared_link_assets (shared_link_id, asset_id) VALUES (?, ?)
				ON CONFLICT DO NOTHING
			`, linkID, aid)
			if err != nil {
				return fmt.Errorf("insert shared_link_asset (%s, %s): %w", linkID, aid, err)
			}
			if n, _ := res.RowsAffected(); n == 0 {
				results = append(results, SharedLinkAssetResult{AssetID: aid, Success: false, Error: "duplicate"})
				continue
			}
			results = append(results, SharedLinkAssetResult{AssetID: aid, Success: true})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

func (s *Store) RemoveSharedLinkAssets(ctx context.Context, linkID, userID string, assetIDs []string) ([]SharedLinkAssetResult, error) {
	results := make([]SharedLinkAssetResult, 0, len(assetIDs))
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var linkType string
		err := conn.QueryRowContext(ctx, `
			SELECT type FROM shared_links WHERE id = ? AND user_id = ?
		`, linkID, userID).Scan(&linkType)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("verify shared link for remove assets: %w", err)
		}
		if linkType != "INDIVIDUAL" {
			return ErrSharedLinkNotIndividual
		}

		for _, rawID := range assetIDs {
			aid := strings.TrimSpace(rawID)
			if aid == "" {
				results = append(results, SharedLinkAssetResult{AssetID: rawID, Success: false, Error: "not_found"})
				continue
			}
			res, err := conn.ExecContext(ctx, `
				DELETE FROM shared_link_assets WHERE shared_link_id = ? AND asset_id = ?
			`, linkID, aid)
			if err != nil {
				return fmt.Errorf("delete shared_link_asset (%s, %s): %w", linkID, aid, err)
			}
			if n, _ := res.RowsAffected(); n == 0 {
				results = append(results, SharedLinkAssetResult{AssetID: aid, Success: false, Error: "not_found"})
				continue
			}
			results = append(results, SharedLinkAssetResult{AssetID: aid, Success: true})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

// CheckSharedLinkAssetScope checks whether assetID is accessible under link.
// Trashed assets, tombstones, and out-of-scope assets return ok=false.
// Hidden Live Photo companion videos return (isCompanion=true, ok=true) only when their parent image is in scope.
func (s *Store) CheckSharedLinkAssetScope(ctx context.Context, link SharedLink, assetID string) (exists bool, isCompanion bool, ok bool, err error) {
	var ownerID, deletedAt, origPath, visibility string
	qerr := s.db.QueryRowContext(ctx, `
		SELECT owner_id, COALESCE(deleted_at, ''), original_path, visibility
		FROM assets WHERE id = ?
	`, assetID).Scan(&ownerID, &deletedAt, &origPath, &visibility)
	if errors.Is(qerr, sql.ErrNoRows) {
		return false, false, false, nil
	}
	if qerr != nil {
		return false, false, false, fmt.Errorf("query asset for shared link scope: %w", qerr)
	}
	if ownerID != link.UserID || deletedAt != "" || origPath == "" || visibility == "locked" {
		return true, false, false, nil
	}

	if visibility == "hidden" {
		var found int
		if link.Type == "ALBUM" {
			qerr = s.db.QueryRowContext(ctx, `
				SELECT 1 FROM assets p
				JOIN album_assets aa ON aa.asset_id = p.id AND aa.deleted_at IS NULL
				JOIN albums al ON al.id = aa.album_id AND al.deleted_at IS NULL
				WHERE aa.album_id = ? AND p.owner_id = ? AND p.live_photo_video_id = ?
				  AND p.deleted_at IS NULL AND p.original_path <> '' AND p.visibility NOT IN ('hidden', 'locked')
				LIMIT 1
			`, link.AlbumID, link.UserID, assetID).Scan(&found)
		} else {
			qerr = s.db.QueryRowContext(ctx, `
				SELECT 1 FROM assets p
				JOIN shared_link_assets sla ON sla.asset_id = p.id
				WHERE sla.shared_link_id = ? AND p.owner_id = ? AND p.live_photo_video_id = ?
				  AND p.deleted_at IS NULL AND p.original_path <> '' AND p.visibility NOT IN ('hidden', 'locked')
				LIMIT 1
			`, link.ID, link.UserID, assetID).Scan(&found)
		}
		if errors.Is(qerr, sql.ErrNoRows) {
			return true, true, false, nil
		}
		if qerr != nil {
			return false, false, false, fmt.Errorf("check companion asset scope: %w", qerr)
		}
		return true, true, true, nil
	}

	var found int
	if link.Type == "ALBUM" {
		qerr = s.db.QueryRowContext(ctx, `
			SELECT 1 FROM album_assets aa
			JOIN albums al ON al.id = aa.album_id AND al.deleted_at IS NULL
			WHERE aa.album_id = ? AND aa.asset_id = ? AND aa.deleted_at IS NULL
		`, link.AlbumID, assetID).Scan(&found)
	} else {
		qerr = s.db.QueryRowContext(ctx, `
			SELECT 1 FROM shared_link_assets
			WHERE shared_link_id = ? AND asset_id = ?
		`, link.ID, assetID).Scan(&found)
	}
	if errors.Is(qerr, sql.ErrNoRows) {
		return true, false, false, nil
	}
	if qerr != nil {
		return false, false, false, fmt.Errorf("check asset scope: %w", qerr)
	}
	return true, false, true, nil
}

// CheckAllAssetsInSharedLinkScope verifies in batched IN (...) queries that every non-empty
// ID in assetIDs is an active, non-locked, non-hidden asset owned by link.UserID and inside link.
func (s *Store) CheckAllAssetsInSharedLinkScope(ctx context.Context, link SharedLink, assetIDs []string) (bool, error) {
	unique := dedupeTrimmedIDs(assetIDs)
	if len(unique) == 0 {
		return true, nil
	}
	var scopeClause string
	var scopeID string
	if link.Type == "ALBUM" {
		scopeID = link.AlbumID
		scopeClause = `EXISTS (
			SELECT 1 FROM album_assets aa
			JOIN albums al ON al.id = aa.album_id AND al.deleted_at IS NULL
			WHERE aa.album_id = ? AND aa.asset_id = a.id AND aa.deleted_at IS NULL
		)`
	} else {
		scopeID = link.ID
		scopeClause = `EXISTS (
			SELECT 1 FROM shared_link_assets sla
			WHERE sla.shared_link_id = ? AND sla.asset_id = a.id
		)`
	}
	const chunkSize = 500
	for start := 0; start < len(unique); start += chunkSize {
		end := start + chunkSize
		if end > len(unique) {
			end = len(unique)
		}
		chunk := unique[start:end]
		ph := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)+2)
		args = append(args, link.UserID, scopeID)
		for i, id := range chunk {
			ph[i] = "?"
			args = append(args, id)
		}
		query := fmt.Sprintf(`
			SELECT COUNT(*) FROM assets a
			WHERE a.owner_id = ? AND %s
			  AND %s
			  AND a.id IN (%s)
		`, sqlAActiveNonLocked, scopeClause, strings.Join(ph, ","))
		var count int
		if err := s.db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
			return false, fmt.Errorf("batch check shared link scope: %w", err)
		}
		if count != len(chunk) {
			return false, nil
		}
	}
	return true, nil
}

func getSharedLinkDetailsConn(ctx context.Context, conn *sql.Conn, id, now string) (SharedLinkWithDetails, error) {
	l, err := scanSharedLinkRow(conn.QueryRowContext(ctx, `
		SELECT id, user_id, key, slug, type, album_id, description,
		       password_hash, expires_at, allow_download, show_metadata,
		       created_at, updated_at
		FROM shared_links WHERE id = ?
	`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return SharedLinkWithDetails{}, ErrNotFound
	}
	if err != nil {
		return SharedLinkWithDetails{}, fmt.Errorf("get shared link: %w", err)
	}
	return populateSharedLinkDetailsConn(ctx, conn, l, now)
}

func populateSharedLinkDetailsConn(ctx context.Context, conn *sql.Conn, l SharedLink, now string) (SharedLinkWithDetails, error) {
	var owner User
	var isAdmin int
	err := conn.QueryRowContext(ctx, `
		SELECT id, email, name, password_hash, is_admin, avatar_color, profile_image_path, profile_changed_at, preferences_json, created_at, updated_at
		FROM users WHERE id = ?
	`, l.UserID).Scan(&owner.ID, &owner.Email, &owner.Name, &owner.PasswordHash, &isAdmin, &owner.AvatarColor, &owner.ProfileImagePath, &owner.ProfileChangedAt, &owner.PreferencesJSON, &owner.CreatedAt, &owner.UpdatedAt)
	if err != nil {
		return SharedLinkWithDetails{}, fmt.Errorf("query shared link owner: %w", err)
	}
	owner.IsAdmin = isAdmin != 0

	d := SharedLinkWithDetails{
		Link:   l,
		Owner:  owner,
		Assets: []SearchAssetRow{},
	}

	if l.Type == "ALBUM" {
		album, err := getAlbumConn(ctx, conn, l.AlbumID, l.UserID, now)
		if err != nil {
			return SharedLinkWithDetails{}, err
		}
		d.Album = &album
		assets, err := listSharedLinkAlbumAssetsConn(ctx, conn, l.AlbumID, l.UserID, album.Order)
		if err != nil {
			return SharedLinkWithDetails{}, err
		}
		d.Assets = assets
	} else {
		assets, err := listSharedLinkIndividualAssetsConn(ctx, conn, l.ID, l.UserID)
		if err != nil {
			return SharedLinkWithDetails{}, err
		}
		d.Assets = assets
	}
	return d, nil
}

func listSharedLinkAlbumAssetsConn(ctx context.Context, conn *sql.Conn, albumID, ownerID, order string) ([]SearchAssetRow, error) {
	dir := "DESC"
	if order == "asc" {
		dir = "ASC"
	}
	query := searchAssetJoinSelectCols + fmt.Sprintf(`
		FROM album_assets aa
		JOIN assets a ON a.id = aa.asset_id
		LEFT JOIN asset_exif e ON e.asset_id = a.id
		JOIN users u ON u.id = a.owner_id
		WHERE aa.album_id = ? AND aa.deleted_at IS NULL
		  AND a.owner_id = ? AND %s
		ORDER BY julianday(a.local_date_time) %s, a.id %s
	`, sqlAActiveNonLocked, dir, dir)
	rows, err := conn.QueryContext(ctx, query, albumID, ownerID)
	if err != nil {
		return nil, fmt.Errorf("list shared album assets: %w", err)
	}
	defer rows.Close()
	return scanSearchAssetRows(rows)
}

func listSharedLinkIndividualAssetsConn(ctx context.Context, conn *sql.Conn, linkID, ownerID string) ([]SearchAssetRow, error) {
	query := searchAssetJoinSelectCols + `
		FROM shared_link_assets sla
		JOIN assets a ON a.id = sla.asset_id
		LEFT JOIN asset_exif e ON e.asset_id = a.id
		JOIN users u ON u.id = a.owner_id
		WHERE sla.shared_link_id = ?
		  AND a.owner_id = ? AND ` + sqlAActiveNonLocked + `
		ORDER BY julianday(a.local_date_time) DESC, a.id DESC
	`
	rows, err := conn.QueryContext(ctx, query, linkID, ownerID)
	if err != nil {
		return nil, fmt.Errorf("list shared individual assets: %w", err)
	}
	defer rows.Close()
	return scanSearchAssetRows(rows)
}
