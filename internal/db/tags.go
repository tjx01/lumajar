package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var (
	ErrTagInvalidName    = errors.New("invalid tag name")
	ErrTagInvalidColor   = errors.New("invalid tag color")
	ErrTagParentNotFound = errors.New("parent tag not found")
	ErrTagConflict       = errors.New("tag already exists")

	tagColorRe = regexp.MustCompile(`^#?([0-9A-Fa-f]{3}|[0-9A-Fa-f]{4}|[0-9A-Fa-f]{6}|[0-9A-Fa-f]{8})$`)
)

type Tag struct {
	ID        string
	UserID    string
	Name      string
	Value     string
	ParentID  string
	Color     string
	CreatedAt string
	UpdatedAt string
}

type TagAssetResult struct {
	ID      string
	Success bool
	Error   string
}

type TagsForAssetsItem struct {
	TagID    string
	AssetIDs []string
}

func ValidateTagName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || strings.Contains(name, "/") {
		return "", ErrTagInvalidName
	}
	return name, nil
}

func ValidateTagColor(raw string) (string, error) {
	color := strings.TrimSpace(raw)
	if color == "" {
		return "", nil
	}
	if !tagColorRe.MatchString(color) {
		return "", ErrTagInvalidColor
	}
	return color, nil
}

func (s *Store) ListTags(ctx context.Context, userID string) ([]Tag, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, user_id, name, value, COALESCE(parent_id, ''), color, created_at, updated_at
		FROM tags
		WHERE user_id = ?
		ORDER BY value ASC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("list tags: %w", err)
	}
	defer rows.Close()

	out := make([]Tag, 0)
	for rows.Next() {
		var t Tag
		if err := rows.Scan(&t.ID, &t.UserID, &t.Name, &t.Value, &t.ParentID, &t.Color, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan tag: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tags: %w", err)
	}
	return out, nil
}

func (s *Store) GetTag(ctx context.Context, id, userID string) (Tag, error) {
	var t Tag
	err := s.db.QueryRowContext(ctx, `
		SELECT id, user_id, name, value, COALESCE(parent_id, ''), color, created_at, updated_at
		FROM tags
		WHERE id = ? AND user_id = ?
	`, strings.TrimSpace(id), userID).Scan(
		&t.ID, &t.UserID, &t.Name, &t.Value, &t.ParentID, &t.Color, &t.CreatedAt, &t.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Tag{}, ErrNotFound
	}
	if err != nil {
		return Tag{}, fmt.Errorf("get tag: %w", err)
	}
	return t, nil
}

func (s *Store) TagExistsForOwner(ctx context.Context, id, userID string) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, `
		SELECT 1 FROM tags WHERE id = ? AND user_id = ?
	`, strings.TrimSpace(id), userID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check tag existence: %w", err)
	}
	return true, nil
}

func (s *Store) CreateTag(ctx context.Context, userID, rawName, rawColor, rawParentID string) (Tag, error) {
	name, err := ValidateTagName(rawName)
	if err != nil {
		return Tag{}, err
	}
	color, err := ValidateTagColor(rawColor)
	if err != nil {
		return Tag{}, err
	}
	parentID := strings.TrimSpace(rawParentID)

	var created Tag
	err = s.withWriteTx(ctx, func(conn *sql.Conn) error {
		value := name
		if parentID != "" {
			var parentValue string
			err := conn.QueryRowContext(ctx, `
				SELECT value FROM tags WHERE id = ? AND user_id = ?
			`, parentID, userID).Scan(&parentValue)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrTagParentNotFound
			}
			if err != nil {
				return fmt.Errorf("lookup parent tag: %w", err)
			}
			value = parentValue + "/" + name
		}

		id, err := NewUUIDv4()
		if err != nil {
			return fmt.Errorf("generate tag id: %w", err)
		}
		now := s.nowTime().Format(time.RFC3339Nano)
		if _, err := conn.ExecContext(ctx, `
			INSERT INTO tags (id, user_id, name, value, parent_id, color, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`, id, userID, name, value, nullIfEmpty(parentID), color, now, now); err != nil {
			if isUniqueConstraintErr(err) {
				return ErrTagConflict
			}
			return fmt.Errorf("insert tag: %w", err)
		}
		created = Tag{
			ID:        id,
			UserID:    userID,
			Name:      name,
			Value:     value,
			ParentID:  parentID,
			Color:     color,
			CreatedAt: now,
			UpdatedAt: now,
		}
		return nil
	})
	if err != nil {
		return Tag{}, err
	}
	return created, nil
}

func (s *Store) UpsertTags(ctx context.Context, userID string, rawPaths []string) ([]Tag, error) {
	out := make([]Tag, 0, len(rawPaths))
	seen := make(map[string]struct{})

	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		now := s.nowTime().Format(time.RFC3339Nano)
		for _, raw := range rawPaths {
			parts := strings.Split(raw, "/")
			segments := make([]string, 0, len(parts))
			for _, p := range parts {
				if seg := strings.TrimSpace(p); seg != "" {
					segments = append(segments, seg)
				}
			}
			if len(segments) == 0 {
				continue
			}

			parentID := ""
			cumValue := ""
			for _, seg := range segments {
				if cumValue == "" {
					cumValue = seg
				} else {
					cumValue = cumValue + "/" + seg
				}

				var existing Tag
				err := conn.QueryRowContext(ctx, `
					SELECT id, user_id, name, value, COALESCE(parent_id, ''), color, created_at, updated_at
					FROM tags
					WHERE user_id = ? AND value = ? COLLATE NOCASE
				`, userID, cumValue).Scan(
					&existing.ID, &existing.UserID, &existing.Name, &existing.Value,
					&existing.ParentID, &existing.Color, &existing.CreatedAt, &existing.UpdatedAt,
				)
				switch {
				case err == nil:
					parentID = existing.ID
					cumValue = existing.Value
					if _, ok := seen[existing.ID]; !ok {
						seen[existing.ID] = struct{}{}
						out = append(out, existing)
					}
				case errors.Is(err, sql.ErrNoRows):
					id, err := NewUUIDv4()
					if err != nil {
						return fmt.Errorf("generate tag id: %w", err)
					}
					if _, err := conn.ExecContext(ctx, `
						INSERT INTO tags (id, user_id, name, value, parent_id, color, created_at, updated_at)
						VALUES (?, ?, ?, ?, ?, '', ?, ?)
					`, id, userID, seg, cumValue, nullIfEmpty(parentID), now, now); err != nil {
						return fmt.Errorf("insert upsert tag %q: %w", cumValue, err)
					}
					created := Tag{
						ID:        id,
						UserID:    userID,
						Name:      seg,
						Value:     cumValue,
						ParentID:  parentID,
						Color:     "",
						CreatedAt: now,
						UpdatedAt: now,
					}
					parentID = id
					seen[id] = struct{}{}
					out = append(out, created)
				default:
					return fmt.Errorf("lookup upsert tag %q: %w", cumValue, err)
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) UpdateTag(ctx context.Context, id, userID string, nameSet bool, rawName string, colorSet bool, rawColor string) (Tag, error) {
	var newName, newColor string
	var err error
	if nameSet {
		newName, err = ValidateTagName(rawName)
		if err != nil {
			return Tag{}, err
		}
	}
	if colorSet {
		newColor, err = ValidateTagColor(rawColor)
		if err != nil {
			return Tag{}, err
		}
	}

	var updated Tag
	err = s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var cur Tag
		err := conn.QueryRowContext(ctx, `
			SELECT id, user_id, name, value, COALESCE(parent_id, ''), color, created_at, updated_at
			FROM tags
			WHERE id = ? AND user_id = ?
		`, strings.TrimSpace(id), userID).Scan(
			&cur.ID, &cur.UserID, &cur.Name, &cur.Value, &cur.ParentID, &cur.Color, &cur.CreatedAt, &cur.UpdatedAt,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("load tag for update: %w", err)
		}

		finalName := cur.Name
		finalValue := cur.Value
		finalColor := cur.Color
		if nameSet {
			finalName = newName
			if idx := strings.LastIndex(cur.Value, "/"); idx >= 0 {
				finalValue = cur.Value[:idx+1] + newName
			} else {
				finalValue = newName
			}
		}
		if colorSet {
			finalColor = newColor
		}

		now := s.nowTime().Format(time.RFC3339Nano)
		if nameSet && finalValue != cur.Value {
			rows, err := conn.QueryContext(ctx, `
				WITH RECURSIVE subtree(id, value) AS (
					SELECT id, value FROM tags WHERE id = ? AND user_id = ?
					UNION ALL
					SELECT t.id, t.value FROM tags t JOIN subtree s ON t.parent_id = s.id WHERE t.user_id = ?
				)
				SELECT id, value FROM subtree
			`, cur.ID, userID, userID)
			if err != nil {
				return fmt.Errorf("query tag subtree: %w", err)
			}
			type node struct{ id, oldVal, newVal string }
			subtree := make([]node, 0)
			subtreeIDs := make(map[string]struct{})
			for rows.Next() {
				var nid, oldVal string
				if err := rows.Scan(&nid, &oldVal); err != nil {
					_ = rows.Close()
					return fmt.Errorf("scan tag subtree node: %w", err)
				}
				var nextVal string
				if nid == cur.ID {
					nextVal = finalValue
				} else if strings.HasPrefix(oldVal, cur.Value+"/") {
					nextVal = finalValue + oldVal[len(cur.Value):]
				} else {
					nextVal = oldVal
				}
				subtree = append(subtree, node{id: nid, oldVal: oldVal, newVal: nextVal})
				subtreeIDs[nid] = struct{}{}
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return fmt.Errorf("iterate tag subtree: %w", err)
			}
			_ = rows.Close()

			// Pre-check conflicts outside the renamed subtree before mutating rows.
			for _, n := range subtree {
				var conflictID string
				err := conn.QueryRowContext(ctx, `
					SELECT id FROM tags WHERE user_id = ? AND value = ? COLLATE NOCASE
				`, userID, n.newVal).Scan(&conflictID)
				if err == nil {
					if _, inside := subtreeIDs[conflictID]; !inside {
						return ErrTagConflict
					}
				} else if !errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("check tag rename conflict: %w", err)
				}
			}

			for _, n := range subtree {
				if n.id == cur.ID {
					if _, err := conn.ExecContext(ctx, `
						UPDATE tags SET name = ?, value = ?, color = ?, updated_at = ?
						WHERE id = ? AND user_id = ?
					`, finalName, finalValue, finalColor, now, cur.ID, userID); err != nil {
						if isUniqueConstraintErr(err) {
							return ErrTagConflict
						}
						return fmt.Errorf("update tag %s: %w", cur.ID, err)
					}
				} else if n.newVal != n.oldVal {
					if _, err := conn.ExecContext(ctx, `
						UPDATE tags SET value = ?, updated_at = ?
						WHERE id = ? AND user_id = ?
					`, n.newVal, now, n.id, userID); err != nil {
						if isUniqueConstraintErr(err) {
							return ErrTagConflict
						}
						return fmt.Errorf("cascade update child tag %s: %w", n.id, err)
					}
				}
			}
		} else {
			if _, err := conn.ExecContext(ctx, `
				UPDATE tags SET name = ?, color = ?, updated_at = ?
				WHERE id = ? AND user_id = ?
			`, finalName, finalColor, now, cur.ID, userID); err != nil {
				return fmt.Errorf("update tag color/name %s: %w", cur.ID, err)
			}
		}

		updated = Tag{
			ID:        cur.ID,
			UserID:    cur.UserID,
			Name:      finalName,
			Value:     finalValue,
			ParentID:  cur.ParentID,
			Color:     finalColor,
			CreatedAt: cur.CreatedAt,
			UpdatedAt: now,
		}
		return nil
	})
	if err != nil {
		return Tag{}, err
	}
	return updated, nil
}

func (s *Store) DeleteTag(ctx context.Context, id, userID string) error {
	return s.withWriteTx(ctx, func(conn *sql.Conn) error {
		// ON DELETE CASCADE removes descendant tags and tag_assets without touching assets.
		res, err := conn.ExecContext(ctx, `
			DELETE FROM tags WHERE id = ? AND user_id = ?
		`, strings.TrimSpace(id), userID)
		if err != nil {
			return fmt.Errorf("delete tag %s: %w", id, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("delete tag rows affected: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func lookupTaggableAssetConn(ctx context.Context, conn *sql.Conn, assetID, userID string, allowLocked bool) (ok bool, locked bool, errReason string, err error) {
	if assetID == "" {
		return false, false, "not_found", nil
	}
	var aOwner, deletedAt, origPath, visibility string
	err = conn.QueryRowContext(ctx, `
		SELECT owner_id, COALESCE(deleted_at, ''), original_path, visibility
		FROM assets WHERE id = ?
	`, assetID).Scan(&aOwner, &deletedAt, &origPath, &visibility)
	if errors.Is(err, sql.ErrNoRows) || deletedAt != "" || origPath == "" || visibility == "hidden" {
		return false, false, "not_found", nil
	}
	if err != nil {
		return false, false, "", fmt.Errorf("lookup asset %s for tag op: %w", assetID, err)
	}
	if aOwner != userID {
		return false, false, "no_permission", nil
	}
	isLocked := visibility == "locked"
	if isLocked && !allowLocked {
		return false, true, "no_permission", nil
	}
	return true, isLocked, "", nil
}

func (s *Store) TagAssets(ctx context.Context, tagID, userID string, assetIDs []string) ([]TagAssetResult, error) {
	res, _, err := s.TagAssetsScoped(ctx, tagID, userID, assetIDs, true)
	return res, err
}

func (s *Store) TagAssetsScoped(ctx context.Context, tagID, userID string, assetIDs []string, allowLocked bool) ([]TagAssetResult, bool, error) {
	results := make([]TagAssetResult, 0, len(assetIDs))
	touchedLocked := false
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var exists int
		err := conn.QueryRowContext(ctx, `SELECT 1 FROM tags WHERE id = ? AND user_id = ?`, tagID, userID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("check tag before add assets: %w", err)
		}

		for _, rawID := range assetIDs {
			assetID := strings.TrimSpace(rawID)
			ok, locked, reason, err := lookupTaggableAssetConn(ctx, conn, assetID, userID, allowLocked)
			if err != nil {
				return err
			}
			if !ok {
				results = append(results, TagAssetResult{ID: rawID, Success: false, Error: reason})
				continue
			}
			if locked {
				touchedLocked = true
			}

			res, err := conn.ExecContext(ctx, `
				INSERT OR IGNORE INTO tag_assets (tag_id, asset_id) VALUES (?, ?)
			`, tagID, assetID)
			if err != nil {
				return fmt.Errorf("insert tag_asset (%s, %s): %w", tagID, assetID, err)
			}
			affected, _ := res.RowsAffected()
			if affected == 0 {
				results = append(results, TagAssetResult{ID: assetID, Success: false, Error: "duplicate"})
				continue
			}
			results = append(results, TagAssetResult{ID: assetID, Success: true})
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return results, touchedLocked, nil
}

func (s *Store) UntagAssets(ctx context.Context, tagID, userID string, assetIDs []string) ([]TagAssetResult, error) {
	res, _, err := s.UntagAssetsScoped(ctx, tagID, userID, assetIDs, true)
	return res, err
}

func (s *Store) UntagAssetsScoped(ctx context.Context, tagID, userID string, assetIDs []string, allowLocked bool) ([]TagAssetResult, bool, error) {
	results := make([]TagAssetResult, 0, len(assetIDs))
	touchedLocked := false
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var exists int
		err := conn.QueryRowContext(ctx, `SELECT 1 FROM tags WHERE id = ? AND user_id = ?`, tagID, userID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("check tag before remove assets: %w", err)
		}

		for _, rawID := range assetIDs {
			assetID := strings.TrimSpace(rawID)
			ok, locked, reason, err := lookupTaggableAssetConn(ctx, conn, assetID, userID, allowLocked)
			if err != nil {
				return err
			}
			if !ok {
				results = append(results, TagAssetResult{ID: rawID, Success: false, Error: reason})
				continue
			}
			if locked {
				touchedLocked = true
			}

			res, err := conn.ExecContext(ctx, `
				DELETE FROM tag_assets WHERE tag_id = ? AND asset_id = ?
			`, tagID, assetID)
			if err != nil {
				return fmt.Errorf("delete tag_asset (%s, %s): %w", tagID, assetID, err)
			}
			affected, _ := res.RowsAffected()
			if affected == 0 {
				results = append(results, TagAssetResult{ID: assetID, Success: false, Error: "not_found"})
				continue
			}
			results = append(results, TagAssetResult{ID: assetID, Success: true})
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return results, touchedLocked, nil
}

func (s *Store) BulkTagAssets(ctx context.Context, userID string, tagIDs, assetIDs []string) (int, error) {
	n, _, err := s.BulkTagAssetsScoped(ctx, userID, tagIDs, assetIDs, true)
	return n, err
}

func (s *Store) BulkTagAssetsScoped(ctx context.Context, userID string, tagIDs, assetIDs []string, allowLocked bool) (int, bool, error) {
	tags := dedupeTrimmedIDs(tagIDs)
	assets := dedupeTrimmedIDs(assetIDs)
	if len(tags) == 0 || len(assets) == 0 {
		return 0, false, nil
	}

	var count int
	touchedLocked := false
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		validTags := make([]string, 0, len(tags))
		for _, tid := range tags {
			var exists int
			err := conn.QueryRowContext(ctx, `SELECT 1 FROM tags WHERE id = ? AND user_id = ?`, tid, userID).Scan(&exists)
			if err == nil {
				validTags = append(validTags, tid)
			} else if !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("verify tag %s: %w", tid, err)
			}
		}
		if len(validTags) == 0 {
			return nil
		}

		validAssets := make([]string, 0, len(assets))
		for _, aid := range assets {
			ok, locked, _, err := lookupTaggableAssetConn(ctx, conn, aid, userID, allowLocked)
			if err != nil {
				return err
			}
			if locked {
				if !allowLocked {
					return ErrAssetLocked
				}
				touchedLocked = true
			}
			if ok {
				validAssets = append(validAssets, aid)
			}
		}
		if len(validAssets) == 0 {
			return nil
		}

		for _, tid := range validTags {
			for _, aid := range validAssets {
				res, err := conn.ExecContext(ctx, `
					INSERT OR IGNORE INTO tag_assets (tag_id, asset_id) VALUES (?, ?)
				`, tid, aid)
				if err != nil {
					return fmt.Errorf("bulk insert tag_asset (%s, %s): %w", tid, aid, err)
				}
				n, _ := res.RowsAffected()
				count += int(n)
			}
		}
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	return count, touchedLocked, nil
}

func (s *Store) BulkUntagAssets(ctx context.Context, userID string, tagIDs, assetIDs []string) (int, error) {
	n, _, err := s.BulkUntagAssetsScoped(ctx, userID, tagIDs, assetIDs, true)
	return n, err
}

func (s *Store) BulkUntagAssetsScoped(ctx context.Context, userID string, tagIDs, assetIDs []string, allowLocked bool) (int, bool, error) {
	tags := dedupeTrimmedIDs(tagIDs)
	assets := dedupeTrimmedIDs(assetIDs)
	if len(tags) == 0 || len(assets) == 0 {
		return 0, false, nil
	}

	var count int
	touchedLocked := false
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		validTags := make([]string, 0, len(tags))
		for _, tid := range tags {
			var exists int
			err := conn.QueryRowContext(ctx, `SELECT 1 FROM tags WHERE id = ? AND user_id = ?`, tid, userID).Scan(&exists)
			if err == nil {
				validTags = append(validTags, tid)
			} else if !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("verify tag %s: %w", tid, err)
			}
		}
		if len(validTags) == 0 {
			return nil
		}

		validAssets := make([]string, 0, len(assets))
		for _, aid := range assets {
			ok, locked, _, err := lookupTaggableAssetConn(ctx, conn, aid, userID, allowLocked)
			if err != nil {
				return err
			}
			if locked {
				if !allowLocked {
					return ErrAssetLocked
				}
				touchedLocked = true
			}
			if ok {
				validAssets = append(validAssets, aid)
			}
		}
		if len(validAssets) == 0 {
			return nil
		}

		for _, tid := range validTags {
			for _, aid := range validAssets {
				res, err := conn.ExecContext(ctx, `
					DELETE FROM tag_assets WHERE tag_id = ? AND asset_id = ?
				`, tid, aid)
				if err != nil {
					return fmt.Errorf("bulk delete tag_asset (%s, %s): %w", tid, aid, err)
				}
				n, _ := res.RowsAffected()
				count += int(n)
			}
		}
		return nil
	})
	if err != nil {
		return 0, false, err
	}
	return count, touchedLocked, nil
}

func (s *Store) QueryTagsForAssets(ctx context.Context, userID string, assetIDs []string) ([]TagsForAssetsItem, error) {
	items, _, err := s.QueryTagsForAssetsScoped(ctx, userID, assetIDs, true)
	return items, err
}

func (s *Store) QueryTagsForAssetsScoped(ctx context.Context, userID string, assetIDs []string, includeLocked bool) ([]TagsForAssetsItem, bool, error) {
	assets := dedupeTrimmedIDs(assetIDs)
	if len(assets) == 0 {
		return []TagsForAssetsItem{}, false, nil
	}

	// Preserve tag queries for trashed (non-tombstone) assets while isolating hidden/locked items.
	visClause := sqlANotTombstone + " AND a.visibility NOT IN ('hidden', 'locked')"
	if includeLocked {
		visClause = sqlANotTombstone + " AND a.visibility <> 'hidden'"
	}

	// Chunk IN clauses below SQLite's bind parameter limit when querying up to 10,000 IDs.
	const chunkSize = 500
	byTag := make(map[string][]string)
	order := make([]string, 0)
	touchedLocked := false
	for start := 0; start < len(assets); start += chunkSize {
		end := start + chunkSize
		if end > len(assets) {
			end = len(assets)
		}
		chunk := assets[start:end]
		ph := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)+1)
		args = append(args, userID)
		for i, id := range chunk {
			ph[i] = "?"
			args = append(args, id)
		}
		query := fmt.Sprintf(`
			SELECT ta.tag_id, ta.asset_id, CASE WHEN a.visibility = 'locked' THEN 1 ELSE 0 END
			FROM tag_assets ta
			JOIN tags t ON t.id = ta.tag_id
			JOIN assets a ON a.id = ta.asset_id
			WHERE t.user_id = ? AND a.owner_id = t.user_id
			  AND %s
			  AND ta.asset_id IN (%s)
			ORDER BY t.value ASC, ta.asset_id ASC
		`, visClause, strings.Join(ph, ","))

		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, false, fmt.Errorf("query tags for assets: %w", err)
		}
		for rows.Next() {
			var tid, aid string
			var isLocked int
			if err := rows.Scan(&tid, &aid, &isLocked); err != nil {
				_ = rows.Close()
				return nil, false, fmt.Errorf("scan tag for asset: %w", err)
			}
			if isLocked != 0 {
				touchedLocked = true
			}
			if _, exists := byTag[tid]; !exists {
				order = append(order, tid)
			}
			byTag[tid] = append(byTag[tid], aid)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, false, fmt.Errorf("iterate tags for assets: %w", err)
		}
		_ = rows.Close()
	}

	out := make([]TagsForAssetsItem, 0, len(order))
	for _, tid := range order {
		out = append(out, TagsForAssetsItem{TagID: tid, AssetIDs: byTag[tid]})
	}
	return out, touchedLocked, nil
}

func (s *Store) GetTagsForAsset(ctx context.Context, userID, assetID string) ([]Tag, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id, t.user_id, t.name, t.value, COALESCE(t.parent_id, ''), t.color, t.created_at, t.updated_at
		FROM tag_assets ta
		JOIN tags t ON t.id = ta.tag_id
		WHERE t.user_id = ? AND ta.asset_id = ?
		ORDER BY t.value ASC
	`, userID, assetID)
	if err != nil {
		return nil, fmt.Errorf("get tags for asset %s: %w", assetID, err)
	}
	defer rows.Close()

	out := make([]Tag, 0)
	for rows.Next() {
		var t Tag
		if err := rows.Scan(&t.ID, &t.UserID, &t.Name, &t.Value, &t.ParentID, &t.Color, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan asset tag: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate asset tags: %w", err)
	}
	return out, nil
}

func (s *Store) GetTagsForAssetsMap(ctx context.Context, userID string, assetIDs []string) (map[string][]Tag, error) {
	assets := dedupeTrimmedIDs(assetIDs)
	out := make(map[string][]Tag, len(assets))
	if len(assets) == 0 {
		return out, nil
	}

	const chunkSize = 500
	for start := 0; start < len(assets); start += chunkSize {
		end := start + chunkSize
		if end > len(assets) {
			end = len(assets)
		}
		chunk := assets[start:end]
		ph := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)+1)
		args = append(args, userID)
		for i, id := range chunk {
			ph[i] = "?"
			args = append(args, id)
		}
		query := fmt.Sprintf(`
			SELECT ta.asset_id, t.id, t.user_id, t.name, t.value, COALESCE(t.parent_id, ''), t.color, t.created_at, t.updated_at
			FROM tag_assets ta
			JOIN tags t ON t.id = ta.tag_id
			WHERE t.user_id = ? AND ta.asset_id IN (%s)
			ORDER BY t.value ASC
		`, strings.Join(ph, ","))

		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("get tags for assets map: %w", err)
		}
		for rows.Next() {
			var aid string
			var t Tag
			if err := rows.Scan(&aid, &t.ID, &t.UserID, &t.Name, &t.Value, &t.ParentID, &t.Color, &t.CreatedAt, &t.UpdatedAt); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("scan tag map row: %w", err)
			}
			out[aid] = append(out[aid], t)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("iterate tag map rows: %w", err)
		}
		_ = rows.Close()
	}
	return out, nil
}
