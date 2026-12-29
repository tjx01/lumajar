package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

type AssetEdit struct {
	ID             string
	AssetID        string
	Action         string
	ParametersJSON string
	Sequence       int
	CreatedAt      string
	DeletedAt      string
	SyncSeq        int64
}

type AssetEditInput struct {
	Action         string
	ParametersJSON string
}

// GetActiveAssetEdits returns the non-deleted edit sequence for assetID ordered by sequence ASC.
func (s *Store) GetActiveAssetEdits(ctx context.Context, assetID string) ([]AssetEdit, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, asset_id, action, parameters_json, sequence, created_at, COALESCE(deleted_at, ''), sync_seq
		FROM asset_edits
		WHERE asset_id = ? AND deleted_at IS NULL
		ORDER BY sequence ASC
	`, assetID)
	if err != nil {
		return nil, fmt.Errorf("query active asset edits: %w", err)
	}
	defer rows.Close()

	out := make([]AssetEdit, 0)
	for rows.Next() {
		var ed AssetEdit
		if err := rows.Scan(
			&ed.ID, &ed.AssetID, &ed.Action, &ed.ParametersJSON,
			&ed.Sequence, &ed.CreatedAt, &ed.DeletedAt, &ed.SyncSeq,
		); err != nil {
			return nil, fmt.Errorf("scan asset edit: %w", err)
		}
		out = append(out, ed)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate asset edits: %w", err)
	}
	return out, nil
}

// GetActiveAssetEditFingerprint returns MAX(sync_seq) across active edits for assetID (0 when unedited).
func (s *Store) GetActiveAssetEditFingerprint(ctx context.Context, assetID string) (int64, error) {
	var seq int64
	if err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(MAX(sync_seq), 0)
		FROM asset_edits
		WHERE asset_id = ? AND deleted_at IS NULL
	`, assetID).Scan(&seq); err != nil {
		return 0, fmt.Errorf("query asset edit fingerprint: %w", err)
	}
	return seq, nil
}

// ReplaceAssetEdits atomically soft-deletes previous edits (emitting AssetEditDeleteV1 via sync_seq),
// inserts the new edit sequence (emitting AssetEditV1), updates assets.edited_* and bumps assets.sync_seq.
// Original assets.width/height are preserved unless currently NULL (in which case backFillW/backFillH populate them).
func (s *Store) ReplaceAssetEdits(
	ctx context.Context,
	assetID, ownerID string,
	inputs []AssetEditInput,
	editedThumb, editedPreview string,
	editedW, editedH int,
	backFillW, backFillH *int,
) (created []AssetEdit, prevThumb, prevPreview string, err error) {
	err = s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var origPath string
		err := conn.QueryRowContext(ctx, `
			SELECT original_path, COALESCE(edited_thumb_path, ''), COALESCE(edited_preview_path, '')
			FROM assets
			WHERE id = ? AND owner_id = ? AND `+sqlNotTombstone, assetID, ownerID).Scan(&origPath, &prevThumb, &prevPreview)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lookup asset %s before edit replace: %w", assetID, err)
		}

		now := s.nowTime().Format(time.RFC3339Nano)
		if err := tombstoneAssetEditsForAssetConn(ctx, conn, assetID, now); err != nil {
			return err
		}

		created = make([]AssetEdit, 0, len(inputs))
		for i, in := range inputs {
			id, err := NewUUIDv4()
			if err != nil {
				return fmt.Errorf("generate edit id: %w", err)
			}
			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				INSERT INTO asset_edits (id, asset_id, action, parameters_json, sequence, created_at, deleted_at, sync_seq)
				VALUES (?, ?, ?, ?, ?, ?, NULL, ?)
			`, id, assetID, in.Action, in.ParametersJSON, i, now, seq); err != nil {
				return fmt.Errorf("insert asset edit: %w", err)
			}
			created = append(created, AssetEdit{
				ID:             id,
				AssetID:        assetID,
				Action:         in.Action,
				ParametersJSON: in.ParametersJSON,
				Sequence:       i,
				CreatedAt:      now,
				SyncSeq:        seq,
			})
		}

		assetSeq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE assets
			SET edited_thumb_path = ?,
			    edited_preview_path = ?,
			    edited_width = ?,
			    edited_height = ?,
			    width = COALESCE(width, ?),
			    height = COALESCE(height, ?),
			    sync_seq = ?,
			    updated_at = ?
			WHERE id = ? AND owner_id = ? AND `+sqlNotTombstone, editedThumb, editedPreview, editedW, editedH, backFillW, backFillH, assetSeq, now, assetID, ownerID); err != nil {
			return fmt.Errorf("update edited cache metadata for asset %s: %w", assetID, err)
		}
		return nil
	})
	if err != nil {
		return nil, "", "", err
	}
	return created, prevThumb, prevPreview, nil
}

// DeleteAssetEdits atomically soft-deletes all active edits for assetID (pushing AssetEditDeleteV1),
// clears assets.edited_* and bumps assets.sync_seq when edits or cached derivatives existed.
func (s *Store) DeleteAssetEdits(ctx context.Context, assetID, ownerID string) (deletedCount int, prevThumb, prevPreview string, err error) {
	err = s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var hasEditedDims int
		err := conn.QueryRowContext(ctx, `
			SELECT COALESCE(edited_thumb_path, ''), COALESCE(edited_preview_path, ''),
			       CASE WHEN edited_width IS NOT NULL OR edited_height IS NOT NULL THEN 1 ELSE 0 END
			FROM assets
			WHERE id = ? AND owner_id = ? AND `+sqlNotTombstone, assetID, ownerID).Scan(&prevThumb, &prevPreview, &hasEditedDims)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lookup asset %s before edit delete: %w", assetID, err)
		}

		now := s.nowTime().Format(time.RFC3339Nano)
		n, err := tombstoneAssetEditsCountConn(ctx, conn, assetID, now)
		if err != nil {
			return err
		}
		deletedCount = n
		if n > 0 || prevThumb != "" || prevPreview != "" || hasEditedDims != 0 {
			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				UPDATE assets
				SET edited_thumb_path = NULL,
				    edited_preview_path = NULL,
				    edited_width = NULL,
				    edited_height = NULL,
				    sync_seq = ?,
				    updated_at = ?
				WHERE id = ? AND owner_id = ? AND `+sqlNotTombstone, seq, now, assetID, ownerID); err != nil {
				return fmt.Errorf("clear edited metadata for asset %s: %w", assetID, err)
			}
		}
		return nil
	})
	if err != nil {
		return 0, "", "", err
	}
	return deletedCount, prevThumb, prevPreview, nil
}

// UpdateAssetEditedCache updates cached edited derivative paths only if the asset still has active edits
// and matches expectedFingerprint so a stale lazy rebuild never overwrites a newer edit or revert.
func (s *Store) UpdateAssetEditedCache(
	ctx context.Context,
	assetID string,
	expectedFingerprint int64,
	editedThumb, editedPreview string,
	editedW, editedH int,
) (updated bool, prevThumb, prevPreview string, err error) {
	err = s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var curFP int64
		if err := conn.QueryRowContext(ctx, `
			SELECT COALESCE(MAX(sync_seq), 0)
			FROM asset_edits
			WHERE asset_id = ? AND deleted_at IS NULL
		`, assetID).Scan(&curFP); err != nil {
			return fmt.Errorf("check edit fingerprint for %s: %w", assetID, err)
		}
		if curFP == 0 || curFP != expectedFingerprint {
			return nil
		}
		if err := conn.QueryRowContext(ctx, `
			SELECT COALESCE(edited_thumb_path, ''), COALESCE(edited_preview_path, '')
			FROM assets WHERE id = ? AND `+sqlNotTombstone, assetID).Scan(&prevThumb, &prevPreview); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return fmt.Errorf("read prior edited paths for %s: %w", assetID, err)
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE assets
			SET edited_thumb_path = ?,
			    edited_preview_path = ?,
			    edited_width = ?,
			    edited_height = ?
			WHERE id = ? AND `+sqlNotTombstone, editedThumb, editedPreview, editedW, editedH, assetID); err != nil {
			return fmt.Errorf("update edited cache paths for %s: %w", assetID, err)
		}
		updated = true
		return nil
	})
	if err != nil {
		return false, "", "", err
	}
	return updated, prevThumb, prevPreview, nil
}

func tombstoneAssetEditsForAssetConn(ctx context.Context, conn *sql.Conn, assetID, now string) error {
	_, err := tombstoneAssetEditsCountConn(ctx, conn, assetID, now)
	return err
}

func tombstoneAssetEditsCountConn(ctx context.Context, conn *sql.Conn, assetID, now string) (int, error) {
	rows, err := conn.QueryContext(ctx, `
		SELECT id FROM asset_edits
		WHERE asset_id = ? AND deleted_at IS NULL
		ORDER BY sequence ASC, id ASC
	`, assetID)
	if err != nil {
		return 0, fmt.Errorf("list active asset edits for tombstone %s: %w", assetID, err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan asset edit id for tombstone: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("iterate asset edit ids for tombstone: %w", err)
	}
	_ = rows.Close()

	for _, id := range ids {
		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return 0, err
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE asset_edits
			SET deleted_at = ?, sync_seq = ?
			WHERE id = ?
		`, now, seq, id); err != nil {
			return 0, fmt.Errorf("tombstone asset edit %s: %w", id, err)
		}
	}
	return len(ids), nil
}

func (s *Store) ListAssetEditsForSync(ctx context.Context, ownerID string, cursor SyncCursor, limit int) ([]AssetEdit, error) {
	clause, cursorArgs := syncIDCursorClause("ae.sync_seq", "ae.id", cursor, limit)
	args := append([]any{ownerID}, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT ae.id, ae.asset_id, ae.action, ae.parameters_json, ae.sequence,
		       ae.created_at, COALESCE(ae.deleted_at, ''), ae.sync_seq
		FROM asset_edits ae
		JOIN assets a ON a.id = ae.asset_id
		WHERE a.owner_id = ? AND `+sqlANotTombstone+` AND ae.deleted_at IS NULL `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query asset_edits for sync: %w", err)
	}
	defer rows.Close()

	out := make([]AssetEdit, 0)
	for rows.Next() {
		var ed AssetEdit
		if err := rows.Scan(
			&ed.ID, &ed.AssetID, &ed.Action, &ed.ParametersJSON,
			&ed.Sequence, &ed.CreatedAt, &ed.DeletedAt, &ed.SyncSeq,
		); err != nil {
			return nil, fmt.Errorf("scan sync asset edit: %w", err)
		}
		out = append(out, ed)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sync asset edits: %w", err)
	}
	return out, nil
}

func (s *Store) ListDeletedAssetEditsForSync(ctx context.Context, ownerID string, cursor SyncCursor, limit int) ([]AssetEdit, error) {
	clause, cursorArgs := syncIDCursorClause("ae.sync_seq", "ae.id", cursor, limit)
	args := append([]any{ownerID}, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT ae.id, ae.asset_id, ae.action, ae.parameters_json, ae.sequence,
		       ae.created_at, COALESCE(ae.deleted_at, ''), ae.sync_seq
		FROM asset_edits ae
		JOIN assets a ON a.id = ae.asset_id
		WHERE a.owner_id = ? AND ae.deleted_at IS NOT NULL `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query deleted asset_edits for sync: %w", err)
	}
	defer rows.Close()

	out := make([]AssetEdit, 0)
	for rows.Next() {
		var ed AssetEdit
		if err := rows.Scan(
			&ed.ID, &ed.AssetID, &ed.Action, &ed.ParametersJSON,
			&ed.Sequence, &ed.CreatedAt, &ed.DeletedAt, &ed.SyncSeq,
		); err != nil {
			return nil, fmt.Errorf("scan deleted sync asset edit: %w", err)
		}
		out = append(out, ed)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deleted sync asset edits: %w", err)
	}
	return out, nil
}
