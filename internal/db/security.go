package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type APIKey struct {
	ID          string
	UserID      string
	Name        string
	Permissions []string
	CreatedAt   string
	UpdatedAt   string
}

func (s *Store) ListSessions(ctx context.Context, userID string) ([]Session, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, user_id, token_hash, device_name, device_type, device_os, app_version, pin_expires_at, is_pending_sync_reset, created_at, last_used_at
		FROM sessions
		WHERE user_id = ?
		ORDER BY last_used_at DESC, created_at DESC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()

	sessions := make([]Session, 0)
	for rows.Next() {
		var sess Session
		var pendingReset int
		if err := rows.Scan(
			&sess.ID, &sess.UserID, &sess.TokenHash,
			&sess.Device, &sess.DeviceType, &sess.DeviceOS, &sess.AppVersion,
			&sess.PinExpiresAt, &pendingReset,
			&sess.CreatedAt, &sess.LastUsed,
		); err != nil {
			return nil, fmt.Errorf("scan session: %w", err)
		}
		sess.IsPendingSyncReset = pendingReset != 0
		sessions = append(sessions, sess)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sessions: %w", err)
	}
	return sessions, nil
}

func (s *Store) UpdateSession(ctx context.Context, userID, sessionID string, isPendingSyncReset *bool) (Session, error) {
	var sess Session
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var pendingReset int
		err := conn.QueryRowContext(ctx, `
			SELECT id, user_id, token_hash, device_name, device_type, device_os, app_version, pin_expires_at, is_pending_sync_reset, created_at, last_used_at
			FROM sessions
			WHERE id = ? AND user_id = ?
		`, sessionID, userID).Scan(
			&sess.ID, &sess.UserID, &sess.TokenHash,
			&sess.Device, &sess.DeviceType, &sess.DeviceOS, &sess.AppVersion,
			&sess.PinExpiresAt, &pendingReset,
			&sess.CreatedAt, &sess.LastUsed,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("select session for update: %w", err)
		}
		sess.IsPendingSyncReset = pendingReset != 0
		if isPendingSyncReset != nil {
			sess.IsPendingSyncReset = *isPendingSyncReset
			if *isPendingSyncReset {
				pendingReset = 1
			} else {
				pendingReset = 0
			}
		}
		sess.LastUsed = s.nowTime().Format(time.RFC3339Nano)
		if _, err := conn.ExecContext(ctx, `
			UPDATE sessions SET is_pending_sync_reset = ?, last_used_at = ? WHERE id = ? AND user_id = ?
		`, pendingReset, sess.LastUsed, sessionID, userID); err != nil {
			return fmt.Errorf("update session: %w", err)
		}
		return nil
	})
	return sess, err
}

func (s *Store) SessionExists(ctx context.Context, sessionID string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id = ?`, sessionID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check session exists: %w", err)
	}
	return true, nil
}

func (s *Store) DeleteSessionByID(ctx context.Context, userID, sessionID string) error {
	res, err := s.execWrite(ctx, `DELETE FROM sessions WHERE id = ? AND user_id = ?`, sessionID, userID)
	if err != nil {
		return fmt.Errorf("delete session by id: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete session rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteOtherSessions(ctx context.Context, userID, keepSessionID string) ([]string, error) {
	var deleted []string
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND id <> ? RETURNING id`, userID, keepSessionID)
		if err != nil {
			return fmt.Errorf("delete other sessions: %w", err)
		}
		defer rows.Close()

		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return fmt.Errorf("scan deleted session id: %w", err)
			}
			deleted = append(deleted, id)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate deleted session ids: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return deleted, nil
}

func (s *Store) UpdateUserPasswordAndInvalidateSessions(
	ctx context.Context,
	userID, passwordHash, keepSessionID string,
	invalidateOthers bool,
) (User, []string, error) {
	var u User
	var invalidated []string
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		now := s.nowTime().Format(time.RFC3339Nano)
		res, err := conn.ExecContext(ctx, `
			UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?
		`, passwordHash, now, userID)
		if err != nil {
			return fmt.Errorf("update user password: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("update user password rows affected: %w", err)
		} else if n == 0 {
			return ErrNotFound
		}

		if invalidateOthers {
			rows, err := conn.QueryContext(ctx, `DELETE FROM sessions WHERE user_id = ? AND id <> ? RETURNING id`, userID, keepSessionID)
			if err != nil {
				return fmt.Errorf("invalidate other sessions: %w", err)
			}
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					_ = rows.Close()
					return fmt.Errorf("scan invalidated session id: %w", err)
				}
				invalidated = append(invalidated, id)
			}
			if err := rows.Err(); err != nil {
				_ = rows.Close()
				return fmt.Errorf("iterate invalidated session ids: %w", err)
			}
			_ = rows.Close()
		}

		var reloadErr error
		u, reloadErr = getUserConn(ctx, conn, userID)
		if reloadErr != nil {
			return fmt.Errorf("reload user after password change: %w", reloadErr)
		}
		return nil
	})
	if err != nil {
		return User{}, nil, err
	}
	return u, invalidated, nil
}

func (s *Store) CreateAPIKey(ctx context.Context, userID, name, keyHash string, permissions []string) (APIKey, error) {
	id, err := NewUUIDv4()
	if err != nil {
		return APIKey{}, fmt.Errorf("generate api key id: %w", err)
	}
	permBytes, err := json.Marshal(permissions)
	if err != nil {
		return APIKey{}, fmt.Errorf("marshal api key permissions: %w", err)
	}
	now := s.nowTime().Format(time.RFC3339Nano)
	_, err = s.execWrite(ctx, `
		INSERT INTO api_keys (id, user_id, name, key_hash, permissions_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, id, userID, name, keyHash, string(permBytes), now, now)
	if err != nil {
		return APIKey{}, fmt.Errorf("insert api key: %w", err)
	}
	cp := make([]string, len(permissions))
	copy(cp, permissions)
	return APIKey{
		ID:          id,
		UserID:      userID,
		Name:        name,
		Permissions: cp,
		CreatedAt:   now,
		UpdatedAt:   now,
	}, nil
}

func decodeAPIKeyPermissions(raw string) ([]string, error) {
	var perms []string
	if err := json.Unmarshal([]byte(raw), &perms); err != nil {
		return nil, fmt.Errorf("decode api key permissions: %w", err)
	}
	if perms == nil {
		perms = []string{}
	}
	return perms, nil
}

func (s *Store) ListAPIKeys(ctx context.Context, userID string) ([]APIKey, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, user_id, name, permissions_json, created_at, updated_at
		FROM api_keys
		WHERE user_id = ?
		ORDER BY created_at DESC, id DESC
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	defer rows.Close()

	keys := make([]APIKey, 0)
	for rows.Next() {
		var k APIKey
		var rawPerms string
		if err := rows.Scan(&k.ID, &k.UserID, &k.Name, &rawPerms, &k.CreatedAt, &k.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan api key: %w", err)
		}
		perms, err := decodeAPIKeyPermissions(rawPerms)
		if err != nil {
			return nil, err
		}
		k.Permissions = perms
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate api keys: %w", err)
	}
	return keys, nil
}

func (s *Store) GetAPIKey(ctx context.Context, userID, keyID string) (APIKey, error) {
	var k APIKey
	var rawPerms string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, user_id, name, permissions_json, created_at, updated_at
		FROM api_keys
		WHERE id = ? AND user_id = ?
	`, keyID, userID).Scan(&k.ID, &k.UserID, &k.Name, &rawPerms, &k.CreatedAt, &k.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return APIKey{}, ErrNotFound
	}
	if err != nil {
		return APIKey{}, fmt.Errorf("get api key: %w", err)
	}
	perms, err := decodeAPIKeyPermissions(rawPerms)
	if err != nil {
		return APIKey{}, err
	}
	k.Permissions = perms
	return k, nil
}

func (s *Store) LookupAPIKey(ctx context.Context, keyHash string) (APIKey, User, error) {
	var k APIKey
	var u User
	var rawPerms string
	var isAdmin, isOnboarded int
	err := s.db.QueryRowContext(ctx, `
		SELECT k.id, k.user_id, k.name, k.permissions_json, k.created_at, k.updated_at,
		       u.id, u.email, u.name, u.password_hash, u.pin_code_hash, u.is_admin, u.is_onboarded, u.avatar_color, u.profile_image_path, u.profile_changed_at, u.preferences_json, u.created_at, u.updated_at
		FROM api_keys k
		JOIN users u ON u.id = k.user_id
		WHERE k.key_hash = ?
	`, keyHash).Scan(
		&k.ID, &k.UserID, &k.Name, &rawPerms, &k.CreatedAt, &k.UpdatedAt,
		&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.PinCodeHash, &isAdmin, &isOnboarded, &u.AvatarColor, &u.ProfileImagePath, &u.ProfileChangedAt, &u.PreferencesJSON, &u.CreatedAt, &u.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return APIKey{}, User{}, ErrNotFound
	}
	if err != nil {
		return APIKey{}, User{}, fmt.Errorf("lookup api key: %w", err)
	}
	perms, err := decodeAPIKeyPermissions(rawPerms)
	if err != nil {
		return APIKey{}, User{}, err
	}
	k.Permissions = perms
	u.IsAdmin = isAdmin != 0
	u.IsOnboarded = isOnboarded != 0
	return k, u, nil
}

func (s *Store) UpdateAPIKey(ctx context.Context, userID, keyID string, name *string, permissions []string) (APIKey, error) {
	var k APIKey
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var rawPerms string
		err := conn.QueryRowContext(ctx, `
			SELECT id, user_id, name, permissions_json, created_at, updated_at
			FROM api_keys
			WHERE id = ? AND user_id = ?
		`, keyID, userID).Scan(&k.ID, &k.UserID, &k.Name, &rawPerms, &k.CreatedAt, &k.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("select api key for update: %w", err)
		}
		perms, err := decodeAPIKeyPermissions(rawPerms)
		if err != nil {
			return err
		}

		if name != nil {
			k.Name = *name
		}
		if permissions != nil {
			permBytes, err := json.Marshal(permissions)
			if err != nil {
				return fmt.Errorf("marshal updated api key permissions: %w", err)
			}
			rawPerms = string(permBytes)
			perms = make([]string, len(permissions))
			copy(perms, permissions)
		}
		k.Permissions = perms
		k.UpdatedAt = s.nowTime().Format(time.RFC3339Nano)

		if _, err := conn.ExecContext(ctx, `
			UPDATE api_keys
			SET name = ?, permissions_json = ?, updated_at = ?
			WHERE id = ? AND user_id = ?
		`, k.Name, rawPerms, k.UpdatedAt, keyID, userID); err != nil {
			return fmt.Errorf("update api key: %w", err)
		}
		return nil
	})
	if err != nil {
		return APIKey{}, err
	}
	return k, nil
}

func (s *Store) RotateAPIKey(ctx context.Context, userID, keyID, newKeyHash string) (APIKey, error) {
	var k APIKey
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var rawPerms string
		err := conn.QueryRowContext(ctx, `
			SELECT id, user_id, name, permissions_json, created_at, updated_at
			FROM api_keys
			WHERE id = ? AND user_id = ?
		`, keyID, userID).Scan(&k.ID, &k.UserID, &k.Name, &rawPerms, &k.CreatedAt, &k.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("select api key for rotate: %w", err)
		}
		perms, err := decodeAPIKeyPermissions(rawPerms)
		if err != nil {
			return err
		}
		k.Permissions = perms
		k.UpdatedAt = s.nextUserUpdatedAt(k.UpdatedAt)
		if _, err := conn.ExecContext(ctx, `
			UPDATE api_keys SET key_hash = ?, updated_at = ? WHERE id = ? AND user_id = ?
		`, newKeyHash, k.UpdatedAt, keyID, userID); err != nil {
			return fmt.Errorf("rotate api key: %w", err)
		}
		return nil
	})
	return k, err
}

func (s *Store) DeleteAPIKey(ctx context.Context, userID, keyID string) error {
	res, err := s.execWrite(ctx, `DELETE FROM api_keys WHERE id = ? AND user_id = ?`, keyID, userID)
	if err != nil {
		return fmt.Errorf("delete api key: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete api key rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// ParseSessionPinExpiry parses a stored session pin_expires_at RFC3339 timestamp.
func ParseSessionPinExpiry(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	t, err := parseFlexTime(raw)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

func (s *Store) SetUserPinCode(ctx context.Context, userID, pinCodeHash string) (User, error) {
	var updated User
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		u, err := getUserConn(ctx, conn, userID)
		if err != nil {
			return err
		}
		if u.PinCodeHash != "" {
			return ErrAlreadyExists
		}
		u.PinCodeHash = pinCodeHash
		u.UpdatedAt = s.nextUserUpdatedAt(u.UpdatedAt)
		if _, err := conn.ExecContext(ctx, `
			UPDATE users SET pin_code_hash = ?, updated_at = ? WHERE id = ?
		`, u.PinCodeHash, u.UpdatedAt, userID); err != nil {
			return fmt.Errorf("set user pin code: %w", err)
		}
		updated = u
		return nil
	})
	return updated, err
}

func (s *Store) UpdateUserPinCode(ctx context.Context, userID, pinCodeHash, keepSessionID string) (User, error) {
	var updated User
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		u, err := getUserConn(ctx, conn, userID)
		if err != nil {
			return err
		}
		if u.PinCodeHash == "" {
			return ErrInvalidInput
		}
		u.PinCodeHash = pinCodeHash
		u.UpdatedAt = s.nextUserUpdatedAt(u.UpdatedAt)
		if _, err := conn.ExecContext(ctx, `
			UPDATE users SET pin_code_hash = ?, updated_at = ? WHERE id = ?
		`, u.PinCodeHash, u.UpdatedAt, userID); err != nil {
			return fmt.Errorf("update user pin code: %w", err)
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE sessions SET pin_expires_at = '' WHERE user_id = ? AND id <> ?
		`, userID, keepSessionID); err != nil {
			return fmt.Errorf("clear other sessions pin expiry: %w", err)
		}
		updated = u
		return nil
	})
	return updated, err
}

// ClearUserPinCode clears users.pin_code_hash and every session's pin_expires_at while leaving
// existing Locked Assets locked so clearing the PIN never auto-exposes them.
func (s *Store) ClearUserPinCode(ctx context.Context, userID string) (User, error) {
	var updated User
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		u, err := getUserConn(ctx, conn, userID)
		if err != nil {
			return err
		}
		if u.PinCodeHash == "" {
			return ErrInvalidInput
		}
		u.PinCodeHash = ""
		u.UpdatedAt = s.nextUserUpdatedAt(u.UpdatedAt)
		if _, err := conn.ExecContext(ctx, `
			UPDATE users SET pin_code_hash = '', updated_at = ? WHERE id = ?
		`, u.UpdatedAt, userID); err != nil {
			return fmt.Errorf("clear user pin code: %w", err)
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE sessions SET pin_expires_at = '' WHERE user_id = ?
		`, userID); err != nil {
			return fmt.Errorf("clear all sessions pin expiry: %w", err)
		}
		updated = u
		return nil
	})
	return updated, err
}

func (s *Store) SetSessionPinExpiresAt(ctx context.Context, userID, sessionID, expiresAt string) error {
	res, err := s.execWrite(ctx, `
		UPDATE sessions SET pin_expires_at = ? WHERE id = ? AND user_id = ?
	`, expiresAt, sessionID, userID)
	if err != nil {
		return fmt.Errorf("set session pin_expires_at: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("set session pin_expires_at rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
