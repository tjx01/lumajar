package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type Passkey struct {
	ID              string
	UserID          string
	Name            string
	RPID            string
	CredentialID    []byte
	PublicKey       []byte
	AttestationType string
	AAGUID          []byte
	SignCount       uint32
	Transports      []string
	BackupEligible  bool
	BackupState     bool
	CreatedAt       string
	UpdatedAt       string
	UsedAt          string
}

type passkeyScanner interface {
	Scan(dest ...any) error
}

func scanPasskey(row passkeyScanner) (Passkey, error) {
	var p Passkey
	var transportsJSON string
	var backupEligible, backupState int
	var aaguid []byte
	var usedAt sql.NullString
	err := row.Scan(
		&p.ID,
		&p.UserID,
		&p.Name,
		&p.RPID,
		&p.CredentialID,
		&p.PublicKey,
		&p.AttestationType,
		&aaguid,
		&p.SignCount,
		&transportsJSON,
		&backupEligible,
		&backupState,
		&p.CreatedAt,
		&p.UpdatedAt,
		&usedAt,
	)
	if err != nil {
		return Passkey{}, err
	}
	p.AAGUID = aaguid
	p.BackupEligible = backupEligible != 0
	p.BackupState = backupState != 0
	if usedAt.Valid {
		p.UsedAt = usedAt.String
	}
	if transportsJSON != "" {
		_ = json.Unmarshal([]byte(transportsJSON), &p.Transports)
	}
	return p, nil
}

const passkeySelectCols = `
	id, user_id, name, rp_id, credential_id, public_key, attestation_type,
	aaguid, sign_count, transports_json, backup_eligible, backup_state,
	created_at, updated_at, used_at`

func (s *Store) CreatePasskey(ctx context.Context, p Passkey) (Passkey, error) {
	id, err := NewUUIDv4()
	if err != nil {
		return Passkey{}, fmt.Errorf("generate passkey id: %w", err)
	}
	now := s.nowTime().Format(time.RFC3339Nano)
	transports := p.Transports
	if transports == nil {
		transports = []string{}
	}
	transportsJSON, err := json.Marshal(transports)
	if err != nil {
		return Passkey{}, fmt.Errorf("marshal passkey transports: %w", err)
	}
	be, bs := 0, 0
	if p.BackupEligible {
		be = 1
	}
	if p.BackupState {
		bs = 1
	}
	p.ID = id
	p.Name = strings.TrimSpace(p.Name)
	p.CreatedAt = now
	p.UpdatedAt = now
	p.UsedAt = ""

	err = s.withWriteTx(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx, `
			INSERT INTO passkeys (
				id, user_id, name, rp_id, credential_id, public_key, attestation_type,
				aaguid, sign_count, transports_json, backup_eligible, backup_state,
				created_at, updated_at, used_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)
		`,
			p.ID, p.UserID, p.Name, p.RPID, p.CredentialID, p.PublicKey, p.AttestationType,
			p.AAGUID, p.SignCount, string(transportsJSON), be, bs,
			p.CreatedAt, p.UpdatedAt,
		)
		if err != nil {
			if isUniqueConstraintErr(err) {
				return ErrAlreadyExists
			}
			return fmt.Errorf("insert passkey: %w", err)
		}
		return nil
	})
	if err != nil {
		return Passkey{}, err
	}
	return p, nil
}

func (s *Store) ListPasskeys(ctx context.Context, userID, filterID string) ([]Passkey, error) {
	query := `SELECT ` + passkeySelectCols + ` FROM passkeys WHERE user_id = ?`
	args := []any{userID}
	if filterID != "" {
		query += ` AND id = ?`
		args = append(args, filterID)
	}
	query += ` ORDER BY created_at DESC, id ASC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list passkeys: %w", err)
	}
	defer rows.Close()

	out := make([]Passkey, 0)
	for rows.Next() {
		p, err := scanPasskey(rows)
		if err != nil {
			return nil, fmt.Errorf("scan passkey: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) ListPasskeysByRP(ctx context.Context, rpID, userID string) ([]Passkey, error) {
	query := `SELECT ` + passkeySelectCols + ` FROM passkeys WHERE rp_id = ?`
	args := []any{rpID}
	if userID != "" {
		query += ` AND user_id = ?`
		args = append(args, userID)
	}
	query += ` ORDER BY created_at DESC, id ASC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list passkeys by rp: %w", err)
	}
	defer rows.Close()

	out := make([]Passkey, 0)
	for rows.Next() {
		p, err := scanPasskey(rows)
		if err != nil {
			return nil, fmt.Errorf("scan passkey: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) GetPasskey(ctx context.Context, userID, id string) (Passkey, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+passkeySelectCols+` FROM passkeys WHERE user_id = ? AND id = ?`, userID, id)
	p, err := scanPasskey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Passkey{}, ErrNotFound
	}
	if err != nil {
		return Passkey{}, fmt.Errorf("get passkey: %w", err)
	}
	return p, nil
}

func (s *Store) GetPasskeyByCredentialID(ctx context.Context, credentialID []byte, rpID string) (Passkey, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+passkeySelectCols+` FROM passkeys WHERE credential_id = ? AND rp_id = ?`, credentialID, rpID)
	p, err := scanPasskey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Passkey{}, ErrNotFound
	}
	if err != nil {
		return Passkey{}, fmt.Errorf("get passkey by credential id: %w", err)
	}
	return p, nil
}

func (s *Store) UpdatePasskeyName(ctx context.Context, userID, id, name string) (Passkey, error) {
	now := s.nowTime().Format(time.RFC3339Nano)
	var updated Passkey
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, `
			UPDATE passkeys SET name = ?, updated_at = ? WHERE user_id = ? AND id = ?
		`, name, now, userID, id)
		if err != nil {
			return fmt.Errorf("update passkey name: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrNotFound
		}
		row := conn.QueryRowContext(ctx, `SELECT `+passkeySelectCols+` FROM passkeys WHERE user_id = ? AND id = ?`, userID, id)
		updated, err = scanPasskey(row)
		return err
	})
	if err != nil {
		return Passkey{}, err
	}
	return updated, nil
}

func (s *Store) RecordPasskeyUse(ctx context.Context, id string, signCount uint32, backupState bool) error {
	now := s.nowTime().Format(time.RFC3339Nano)
	bs := 0
	if backupState {
		bs = 1
	}
	return s.withWriteTx(ctx, func(conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, `
			UPDATE passkeys SET sign_count = ?, backup_state = ?, used_at = ?, updated_at = ? WHERE id = ?
		`, signCount, bs, now, now, id)
		if err != nil {
			return fmt.Errorf("record passkey use: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (s *Store) DeletePasskey(ctx context.Context, userID, id string) error {
	return s.withWriteTx(ctx, func(conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, `DELETE FROM passkeys WHERE user_id = ? AND id = ?`, userID, id)
		if err != nil {
			return fmt.Errorf("delete passkey: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return ErrNotFound
		}
		return nil
	})
}
