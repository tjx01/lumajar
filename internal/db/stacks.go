package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

var (
	ErrStackTooFewAssets     = errors.New("stack requires at least 2 active timeline assets")
	ErrStackPrimaryNotMember = errors.New("primary asset does not belong to stack")
)

type StackSummary struct {
	ID             string
	PrimaryAssetID string
	AssetCount     int
}

type Stack struct {
	ID             string
	OwnerID        string
	PrimaryAssetID string
	DeletedAt      string
	SyncSeq        int64
	CreatedAt      string
	UpdatedAt      string
	Assets         []SearchAssetRow
}

type DeletedStackRef struct {
	ID      string
	SyncSeq int64
}

// reconcileStacksConn updates primary_asset_id or dissolves stacks after members leave the active timeline pool.
// Callers must update/clear assets.stack_id for departing assets before calling this inside the same write tx.
func reconcileStacksConn(ctx context.Context, conn *sql.Conn, stackIDs []string, now string) error {
	seen := make(map[string]struct{}, len(stackIDs))
	for _, stackID := range stackIDs {
		stackID = strings.TrimSpace(stackID)
		if stackID == "" {
			continue
		}
		if _, dup := seen[stackID]; dup {
			continue
		}
		seen[stackID] = struct{}{}

		var primaryID string
		err := conn.QueryRowContext(ctx, `
			SELECT primary_asset_id
			FROM stacks
			WHERE id = ? AND deleted_at IS NULL
		`, stackID).Scan(&primaryID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("query stack %s for reconcile: %w", stackID, err)
		}

		rows, err := conn.QueryContext(ctx, `
			SELECT id
			FROM assets
			WHERE stack_id = ?
			  AND `+sqlNotTrashed+`
			  AND visibility = 'timeline'
			ORDER BY local_date_time ASC, id ASC
		`, stackID)
		if err != nil {
			return fmt.Errorf("list remaining members for stack %s: %w", stackID, err)
		}
		var remaining []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan remaining member for stack %s: %w", stackID, err)
			}
			remaining = append(remaining, id)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("iterate remaining members for stack %s: %w", stackID, err)
		}
		_ = rows.Close()

		if len(remaining) < 2 {
			if err := dissolveStackConn(ctx, conn, stackID, now); err != nil {
				return err
			}
			continue
		}

		if !slices.Contains(remaining, primaryID) {
			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				UPDATE stacks
				SET primary_asset_id = ?, sync_seq = ?, updated_at = ?
				WHERE id = ? AND deleted_at IS NULL
			`, remaining[0], seq, now, stackID); err != nil {
				return fmt.Errorf("promote primary asset for stack %s: %w", stackID, err)
			}
		}
	}
	return nil
}

func dissolveStackConn(ctx context.Context, conn *sql.Conn, stackID, now string) error {
	rows, err := conn.QueryContext(ctx, `
		SELECT id
		FROM assets
		WHERE stack_id = ? AND `+sqlNotTombstone+`
		ORDER BY id ASC
	`, stackID)
	if err != nil {
		return fmt.Errorf("list members to dissolve stack %s: %w", stackID, err)
	}
	var memberIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan member to dissolve stack %s: %w", stackID, err)
		}
		memberIDs = append(memberIDs, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate members to dissolve stack %s: %w", stackID, err)
	}
	_ = rows.Close()

	for _, id := range memberIDs {
		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE assets
			SET stack_id = NULL, sync_seq = ?, updated_at = ?
			WHERE id = ? AND stack_id = ?
		`, seq, now, id, stackID); err != nil {
			return fmt.Errorf("clear stack_id on asset %s: %w", id, err)
		}
	}

	// Ensure any tombstoned rows pointing at the dissolved stack are cleared without extra sync_seq churn.
	if _, err := conn.ExecContext(ctx, `UPDATE assets SET stack_id = NULL WHERE stack_id = ?`, stackID); err != nil {
		return fmt.Errorf("clear leftover stack_id for stack %s: %w", stackID, err)
	}

	seq, err := nextSyncSeqConn(ctx, conn)
	if err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `
		UPDATE stacks
		SET deleted_at = ?, sync_seq = ?, updated_at = ?
		WHERE id = ? AND deleted_at IS NULL
	`, now, seq, now, stackID); err != nil {
		return fmt.Errorf("dissolve stack %s: %w", stackID, err)
	}
	return nil
}

func (s *Store) CreateStack(ctx context.Context, ownerID string, assetIDs []string) (Stack, error) {
	unique := dedupeTrimmedIDs(assetIDs)
	if len(unique) < 2 {
		return Stack{}, ErrStackTooFewAssets
	}

	var stackID string
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		oldStackIDs := make([]string, 0)
		for _, assetID := range unique {
			var stackRef string
			err := conn.QueryRowContext(ctx, `
				SELECT COALESCE(stack_id, '')
				FROM assets
				WHERE id = ? AND owner_id = ?
				  AND `+sqlNotTrashed+`
				  AND visibility = 'timeline'
			`, assetID, ownerID).Scan(&stackRef)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrStackTooFewAssets
			}
			if err != nil {
				return fmt.Errorf("validate asset %s for stack: %w", assetID, err)
			}
			if stackRef != "" {
				oldStackIDs = append(oldStackIDs, stackRef)
			}
		}

		id, err := NewUUIDv4()
		if err != nil {
			return fmt.Errorf("generate stack id: %w", err)
		}
		stackID = id
		now := s.nowTime().Format(time.RFC3339Nano)

		// Update member assets first so Sync v2 and reconcile see them bound to the new stack.
		for _, assetID := range unique {
			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				UPDATE assets
				SET stack_id = ?, sync_seq = ?, updated_at = ?
				WHERE id = ? AND owner_id = ?
			`, stackID, seq, now, assetID, ownerID); err != nil {
				return fmt.Errorf("bind asset %s to stack %s: %w", assetID, stackID, err)
			}
		}

		if err := reconcileStacksConn(ctx, conn, oldStackIDs, now); err != nil {
			return err
		}

		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `
			INSERT INTO stacks (id, owner_id, primary_asset_id, deleted_at, sync_seq, created_at, updated_at)
			VALUES (?, ?, ?, NULL, ?, ?, ?)
		`, stackID, ownerID, unique[0], seq, now, now); err != nil {
			return fmt.Errorf("insert stack: %w", err)
		}
		return nil
	})
	if err != nil {
		return Stack{}, err
	}
	return s.GetStack(ctx, stackID, ownerID)
}

func (s *Store) ListStacks(ctx context.Context, ownerID, primaryAssetID string) ([]Stack, error) {
	query := `
		SELECT id, owner_id, primary_asset_id, COALESCE(deleted_at, ''), sync_seq, created_at, updated_at
		FROM stacks
		WHERE owner_id = ? AND deleted_at IS NULL
	`
	args := []any{ownerID}
	if primaryAssetID != "" {
		query += ` AND primary_asset_id = ?`
		args = append(args, primaryAssetID)
	}
	query += ` ORDER BY created_at DESC, id DESC`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list stacks: %w", err)
	}
	stacks := make([]Stack, 0)
	for rows.Next() {
		var st Stack
		if err := rows.Scan(&st.ID, &st.OwnerID, &st.PrimaryAssetID, &st.DeletedAt, &st.SyncSeq, &st.CreatedAt, &st.UpdatedAt); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan stack: %w", err)
		}
		stacks = append(stacks, st)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate stacks: %w", err)
	}
	_ = rows.Close()

	if err := s.hydrateStackAssets(ctx, ownerID, stacks); err != nil {
		return nil, err
	}
	return stacks, nil
}

func (s *Store) GetStack(ctx context.Context, id, ownerID string) (Stack, error) {
	var st Stack
	err := s.db.QueryRowContext(ctx, `
		SELECT id, owner_id, primary_asset_id, COALESCE(deleted_at, ''), sync_seq, created_at, updated_at
		FROM stacks
		WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
	`, id, ownerID).Scan(&st.ID, &st.OwnerID, &st.PrimaryAssetID, &st.DeletedAt, &st.SyncSeq, &st.CreatedAt, &st.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Stack{}, ErrNotFound
	}
	if err != nil {
		return Stack{}, fmt.Errorf("get stack: %w", err)
	}
	stacks := []Stack{st}
	if err := s.hydrateStackAssets(ctx, ownerID, stacks); err != nil {
		return Stack{}, err
	}
	return stacks[0], nil
}

func (s *Store) hydrateStackAssets(ctx context.Context, ownerID string, stacks []Stack) error {
	if len(stacks) == 0 {
		return nil
	}
	idxByID := make(map[string]int, len(stacks))
	placeholders := make([]string, len(stacks))
	args := make([]any, 0, len(stacks)+1)
	args = append(args, ownerID)
	for i := range stacks {
		stacks[i].Assets = make([]SearchAssetRow, 0)
		idxByID[stacks[i].ID] = i
		placeholders[i] = "?"
		args = append(args, stacks[i].ID)
	}

	query := searchAssetJoinSelectCols + fmt.Sprintf(`
		FROM assets a
		LEFT JOIN asset_exif e ON e.asset_id = a.id
		JOIN users u ON u.id = a.owner_id
		WHERE a.owner_id = ?
		  AND a.stack_id IN (%s)
		  AND %s
		ORDER BY julianday(a.local_date_time) DESC, a.id DESC
	`, strings.Join(placeholders, ","), sqlAActiveNonLocked)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("load stack assets: %w", err)
	}
	defer rows.Close()

	assetRows, err := scanSearchAssetRows(rows)
	if err != nil {
		return err
	}
	for _, row := range assetRows {
		if idx, ok := idxByID[row.Asset.StackID]; ok {
			stacks[idx].Assets = append(stacks[idx].Assets, row)
		}
	}
	return nil
}

func (s *Store) UpdateStack(ctx context.Context, id, ownerID, primaryAssetID string) (Stack, error) {
	primaryAssetID = strings.TrimSpace(primaryAssetID)
	if primaryAssetID == "" {
		return Stack{}, ErrStackPrimaryNotMember
	}

	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var exists int
		err := conn.QueryRowContext(ctx, `
			SELECT 1 FROM stacks WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
		`, id, ownerID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("check stack %s: %w", id, err)
		}

		var memberExists int
		err = conn.QueryRowContext(ctx, `
			SELECT 1 FROM assets
			WHERE id = ? AND owner_id = ? AND stack_id = ?
			  AND `+sqlActiveNonLocked, primaryAssetID, ownerID, id).Scan(&memberExists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrStackPrimaryNotMember
		}
		if err != nil {
			return fmt.Errorf("check stack member %s: %w", primaryAssetID, err)
		}

		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		now := s.nowTime().Format(time.RFC3339Nano)
		if _, err := conn.ExecContext(ctx, `
			UPDATE stacks
			SET primary_asset_id = ?, sync_seq = ?, updated_at = ?
			WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
		`, primaryAssetID, seq, now, id, ownerID); err != nil {
			return fmt.Errorf("update stack %s: %w", id, err)
		}
		return nil
	})
	if err != nil {
		return Stack{}, err
	}
	return s.GetStack(ctx, id, ownerID)
}

func (s *Store) DeleteStacks(ctx context.Context, ownerID string, ids []string) (int, error) {
	unique := dedupeTrimmedIDs(ids)
	if len(unique) == 0 {
		return 0, nil
	}
	var deleted int
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		now := s.nowTime().Format(time.RFC3339Nano)
		for _, id := range unique {
			var exists int
			err := conn.QueryRowContext(ctx, `
				SELECT 1 FROM stacks WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
			`, id, ownerID).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("check stack %s before delete: %w", id, err)
			}
			if err := dissolveStackConn(ctx, conn, id, now); err != nil {
				return err
			}
			deleted++
		}
		return nil
	})
	return deleted, err
}

func (s *Store) RemoveAssetFromStack(ctx context.Context, stackID, ownerID, assetID string) error {
	return s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var exists int
		err := conn.QueryRowContext(ctx, `
			SELECT 1 FROM stacks WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
		`, stackID, ownerID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("check stack %s: %w", stackID, err)
		}

		var memberExists int
		err = conn.QueryRowContext(ctx, `
			SELECT 1 FROM assets
			WHERE id = ? AND owner_id = ? AND stack_id = ? AND `+sqlNotTombstone, assetID, ownerID, stackID).Scan(&memberExists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("check stack asset %s: %w", assetID, err)
		}

		now := s.nowTime().Format(time.RFC3339Nano)
		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE assets
			SET stack_id = NULL, sync_seq = ?, updated_at = ?
			WHERE id = ? AND owner_id = ? AND stack_id = ?
		`, seq, now, assetID, ownerID, stackID); err != nil {
			return fmt.Errorf("remove asset %s from stack %s: %w", assetID, stackID, err)
		}
		return reconcileStacksConn(ctx, conn, []string{stackID}, now)
	})
}

func (s *Store) GetStackSummaries(ctx context.Context, ownerID string, stackIDs []string) (map[string]StackSummary, error) {
	unique := dedupeTrimmedIDs(stackIDs)
	out := make(map[string]StackSummary, len(unique))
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
		placeholders := make([]string, len(chunk))
		args := make([]any, 0, len(chunk)+1)
		args = append(args, ownerID)
		for i, id := range chunk {
			placeholders[i] = "?"
			args = append(args, id)
		}
		rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`
			SELECT st.id, st.primary_asset_id, COUNT(a.id)
			FROM stacks st
			LEFT JOIN assets a
			  ON a.stack_id = st.id
			 AND %s
			WHERE st.owner_id = ?
			  AND st.deleted_at IS NULL
			  AND st.id IN (%s)
			GROUP BY st.id, st.primary_asset_id
		`, sqlAActiveNonLocked, strings.Join(placeholders, ",")), args...)
		if err != nil {
			return nil, fmt.Errorf("query stack summaries: %w", err)
		}
		for rows.Next() {
			var sum StackSummary
			if err := rows.Scan(&sum.ID, &sum.PrimaryAssetID, &sum.AssetCount); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("scan stack summary: %w", err)
			}
			out[sum.ID] = sum
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("iterate stack summaries: %w", err)
		}
		_ = rows.Close()
	}
	return out, nil
}

func (s *Store) ListStacksForSync(ctx context.Context, ownerID string, cursor SyncCursor, limit int) ([]Stack, error) {
	clause, cursorArgs := syncIDCursorClause("sync_seq", "id", cursor, limit)
	args := append([]any{ownerID}, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, owner_id, primary_asset_id, COALESCE(deleted_at, ''), sync_seq, created_at, updated_at
		FROM stacks
		WHERE owner_id = ? AND deleted_at IS NULL `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query stacks for sync: %w", err)
	}
	defer rows.Close()

	out := make([]Stack, 0)
	for rows.Next() {
		var st Stack
		if err := rows.Scan(&st.ID, &st.OwnerID, &st.PrimaryAssetID, &st.DeletedAt, &st.SyncSeq, &st.CreatedAt, &st.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan sync stack: %w", err)
		}
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sync stacks: %w", err)
	}
	return out, nil
}

func (s *Store) ListDeletedStacksForSync(ctx context.Context, ownerID string, cursor SyncCursor, limit int) ([]DeletedStackRef, error) {
	clause, cursorArgs := syncIDCursorClause("sync_seq", "id", cursor, limit)
	args := append([]any{ownerID}, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, sync_seq
		FROM stacks
		WHERE owner_id = ? AND deleted_at IS NOT NULL `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query deleted stacks for sync: %w", err)
	}
	defer rows.Close()

	out := make([]DeletedStackRef, 0)
	for rows.Next() {
		var ref DeletedStackRef
		if err := rows.Scan(&ref.ID, &ref.SyncSeq); err != nil {
			return nil, fmt.Errorf("scan deleted sync stack: %w", err)
		}
		out = append(out, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deleted sync stacks: %w", err)
	}
	return out, nil
}
