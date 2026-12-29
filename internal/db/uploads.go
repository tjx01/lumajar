package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

type UploadSession struct {
	ID               string
	UserID           string
	TempPath         string
	Checksum         []byte
	TotalSize        *int64
	ReceivedSize     int64
	AssetMetaJSON    string
	CompletedAssetID string
	ExpiresAt        string
	CreatedAt        string
	UpdatedAt        string
}

func (s *Store) CreateUploadSession(ctx context.Context, sess UploadSession) (UploadSession, error) {
	if sess.ID == "" {
		id, err := NewUUIDv4()
		if err != nil {
			return UploadSession{}, fmt.Errorf("generate upload session id: %w", err)
		}
		sess.ID = id
	}
	now := s.nowTime().Format(time.RFC3339Nano)
	sess.CreatedAt = now
	sess.UpdatedAt = now

	var totalSize sql.NullInt64
	if sess.TotalSize != nil {
		totalSize = sql.NullInt64{Int64: *sess.TotalSize, Valid: true}
	}

	_, err := s.execWrite(ctx, `
		INSERT INTO upload_sessions (
			id, user_id, temp_path, checksum, total_size, received_size,
			asset_meta_json, completed_asset_id, expires_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, sess.ID, sess.UserID, sess.TempPath, sess.Checksum, totalSize, sess.ReceivedSize,
		sess.AssetMetaJSON, sess.CompletedAssetID, sess.ExpiresAt, sess.CreatedAt, sess.UpdatedAt)
	if err != nil {
		return UploadSession{}, fmt.Errorf("insert upload session: %w", err)
	}
	return sess, nil
}

func scanUploadSession(scanner interface{ Scan(dest ...any) error }) (UploadSession, error) {
	var sess UploadSession
	var totalSize sql.NullInt64
	err := scanner.Scan(
		&sess.ID, &sess.UserID, &sess.TempPath, &sess.Checksum, &totalSize, &sess.ReceivedSize,
		&sess.AssetMetaJSON, &sess.CompletedAssetID, &sess.ExpiresAt, &sess.CreatedAt, &sess.UpdatedAt,
	)
	if err != nil {
		return UploadSession{}, err
	}
	if totalSize.Valid {
		v := totalSize.Int64
		sess.TotalSize = &v
	}
	return sess, nil
}

const selectUploadSessionCols = `
	id, user_id, temp_path, checksum, total_size, received_size,
	asset_meta_json, completed_asset_id, expires_at, created_at, updated_at
`

func (s *Store) GetUploadSession(ctx context.Context, id, userID string) (UploadSession, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT `+selectUploadSessionCols+`
		FROM upload_sessions
		WHERE id = ? AND user_id = ?
	`, id, userID)
	sess, err := scanUploadSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return UploadSession{}, ErrNotFound
	}
	if err != nil {
		return UploadSession{}, fmt.Errorf("get upload session: %w", err)
	}
	return sess, nil
}

func (s *Store) UpdateUploadSessionProgress(ctx context.Context, id, userID string, receivedSize int64, totalSize *int64) error {
	now := s.nowTime().Format(time.RFC3339Nano)
	var total sql.NullInt64
	if totalSize != nil {
		total = sql.NullInt64{Int64: *totalSize, Valid: true}
	}

	res, err := s.execWrite(ctx, `
		UPDATE upload_sessions
		SET received_size = ?, total_size = COALESCE(?, total_size), updated_at = ?
		WHERE id = ? AND user_id = ?
	`, receivedSize, total, now, id, userID)
	if err != nil {
		return fmt.Errorf("update upload session progress: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) CompleteUploadSession(ctx context.Context, id, userID, assetID string, receivedSize int64, totalSize *int64) error {
	now := s.nowTime().Format(time.RFC3339Nano)
	var total sql.NullInt64
	if totalSize != nil {
		total = sql.NullInt64{Int64: *totalSize, Valid: true}
	}

	res, err := s.execWrite(ctx, `
		UPDATE upload_sessions
		SET completed_asset_id = ?, temp_path = '', received_size = ?, total_size = COALESCE(?, total_size), updated_at = ?
		WHERE id = ? AND user_id = ?
	`, assetID, receivedSize, total, now, id, userID)
	if err != nil {
		return fmt.Errorf("complete upload session: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteUploadSession(ctx context.Context, id, userID string) (UploadSession, error) {
	var sess UploadSession
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		row := conn.QueryRowContext(ctx, `
			SELECT `+selectUploadSessionCols+`
			FROM upload_sessions
			WHERE id = ? AND user_id = ?
		`, id, userID)
		var qerr error
		sess, qerr = scanUploadSession(row)
		if errors.Is(qerr, sql.ErrNoRows) {
			return ErrNotFound
		}
		if qerr != nil {
			return fmt.Errorf("query upload session for delete: %w", qerr)
		}
		if _, err := conn.ExecContext(ctx, `DELETE FROM upload_sessions WHERE id = ? AND user_id = ?`, id, userID); err != nil {
			return fmt.Errorf("delete upload session: %w", err)
		}
		return nil
	})
	if err != nil {
		return UploadSession{}, err
	}
	return sess, nil
}

func (s *Store) ListExpiredUploadSessions(ctx context.Context, now time.Time) ([]UploadSession, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+selectUploadSessionCols+` FROM upload_sessions`)
	if err != nil {
		return nil, fmt.Errorf("list upload sessions: %w", err)
	}
	defer rows.Close()

	nowUTC := now.UTC()
	var expired []UploadSession
	for rows.Next() {
		sess, err := scanUploadSession(rows)
		if err != nil {
			return nil, fmt.Errorf("scan upload session: %w", err)
		}
		exp, err := parseFlexTime(sess.ExpiresAt)
		if err != nil || !exp.After(nowUTC) {
			expired = append(expired, sess)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate upload sessions: %w", err)
	}
	return expired, nil
}

// DeleteExpiredUploadSessionByID deletes the row only if it still exists and expires_at <= now.
func (s *Store) DeleteExpiredUploadSessionByID(ctx context.Context, id string, now time.Time) (UploadSession, bool, error) {
	var sess UploadSession
	var deleted bool
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		row := conn.QueryRowContext(ctx, `
			SELECT `+selectUploadSessionCols+`
			FROM upload_sessions
			WHERE id = ?
		`, id)
		var qerr error
		sess, qerr = scanUploadSession(row)
		if errors.Is(qerr, sql.ErrNoRows) {
			return nil
		}
		if qerr != nil {
			return fmt.Errorf("query expired upload session: %w", qerr)
		}
		exp, err := parseFlexTime(sess.ExpiresAt)
		if err == nil && exp.After(now.UTC()) {
			sess = UploadSession{}
			return nil
		}
		if _, err := conn.ExecContext(ctx, `DELETE FROM upload_sessions WHERE id = ?`, id); err != nil {
			return fmt.Errorf("delete expired upload session: %w", err)
		}
		deleted = true
		return nil
	})
	if err != nil {
		return UploadSession{}, false, err
	}
	return sess, deleted, nil
}

func (s *Store) ListActiveUploadTempPaths(ctx context.Context) (map[string]struct{}, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT temp_path FROM upload_sessions WHERE temp_path <> ''`)
	if err != nil {
		return nil, fmt.Errorf("list active upload temp paths: %w", err)
	}
	defer rows.Close()

	paths := make(map[string]struct{})
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("scan upload temp path: %w", err)
		}
		if p != "" {
			paths[p] = struct{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate upload temp paths: %w", err)
	}
	return paths, nil
}
