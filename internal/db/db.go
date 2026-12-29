package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound      = errors.New("not found")
	ErrAlreadyExists = errors.New("already exists")
	ErrTombstone     = errors.New("asset is tombstone")
)

type User struct {
	ID               string
	Email            string
	Name             string
	PasswordHash     string
	PinCodeHash      string
	IsAdmin          bool
	IsOnboarded      bool
	AvatarColor      string
	ProfileImagePath string
	ProfileChangedAt string
	PreferencesJSON  string
	CreatedAt        string
	UpdatedAt        string
}

func (u User) EffectiveAvatarColor() string {
	if u.AvatarColor == "" {
		return "primary"
	}
	return u.AvatarColor
}

func (u User) EffectiveProfileChangedAt() string {
	if u.ProfileChangedAt != "" {
		return u.ProfileChangedAt
	}
	return u.UpdatedAt
}

type SessionDevice struct {
	DeviceName string
	DeviceType string
	DeviceOS   string
	AppVersion string
}

type Session struct {
	ID           string
	UserID       string
	TokenHash    string
	Device       string
	DeviceType   string
	DeviceOS     string
	AppVersion   string
	PinExpiresAt       string
	IsPendingSyncReset bool
	CreatedAt          string
	LastUsed           string
}

type Store struct {
	db      *sql.DB
	writeMu sync.Mutex
	nowMu   sync.RWMutex
	nowFn   func() time.Time
}

func (s *Store) SetNowFunc(fn func() time.Time) {
	s.nowMu.Lock()
	defer s.nowMu.Unlock()
	s.nowFn = fn
}

func (s *Store) nowTime() time.Time {
	s.nowMu.RLock()
	fn := s.nowFn
	s.nowMu.RUnlock()
	if fn != nil {
		return fn().UTC()
	}
	return time.Now().UTC()
}

func Open(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("create db dir: %w", err)
	}
	// Apply PRAGMAs via DSN so every pooled connection inherits WAL, busy_timeout, and foreign_keys.
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, fmt.Errorf("resolve db path: %w", err)
	}
	slashPath := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashPath, "/") {
		slashPath = "/" + slashPath
	}
	u := url.URL{
		Scheme: "file",
		Path:   slashPath,
	}
	q := u.Query()
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "temp_store(MEMORY)")
	q.Add("_pragma", "cache_size(-16000)")
	q.Add("_pragma", "foreign_keys(1)")
	u.RawQuery = q.Encode()

	sqlDB, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	sqlDB.SetMaxOpenConns(4)
	sqlDB.SetMaxIdleConns(4)

	if err := sqlDB.Ping(); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	s := &Store{db: sqlDB}
	if err := s.Migrate(context.Background()); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) DB() *sql.DB {
	return s.db
}

func (s *Store) Migrate(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS users (
	id TEXT PRIMARY KEY,
	email TEXT NOT NULL UNIQUE COLLATE NOCASE,
	name TEXT NOT NULL DEFAULT '',
	password_hash TEXT NOT NULL,
	pin_code_hash TEXT NOT NULL DEFAULT '',
	is_admin INTEGER NOT NULL DEFAULT 0,
	is_onboarded INTEGER NOT NULL DEFAULT 0,
	avatar_color TEXT NOT NULL DEFAULT 'primary',
	profile_image_path TEXT NOT NULL DEFAULT '',
	profile_changed_at TEXT NOT NULL DEFAULT '',
	preferences_json TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	token_hash TEXT NOT NULL UNIQUE,
	device_name TEXT NOT NULL DEFAULT '',
	device_type TEXT NOT NULL DEFAULT '',
	device_os TEXT NOT NULL DEFAULT '',
	app_version TEXT NOT NULL DEFAULT '',
	pin_expires_at TEXT NOT NULL DEFAULT '',
	is_pending_sync_reset INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	last_used_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_user_id ON sessions(user_id);

CREATE TABLE IF NOT EXISTS api_keys (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	key_hash TEXT NOT NULL UNIQUE,
	permissions_json TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_api_keys_user_id ON api_keys(user_id);

CREATE TABLE IF NOT EXISTS passkeys (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name TEXT NOT NULL DEFAULT '',
	rp_id TEXT NOT NULL,
	credential_id BLOB NOT NULL UNIQUE,
	public_key BLOB NOT NULL,
	attestation_type TEXT NOT NULL DEFAULT '',
	aaguid BLOB,
	sign_count INTEGER NOT NULL DEFAULT 0,
	transports_json TEXT NOT NULL DEFAULT '[]',
	backup_eligible INTEGER NOT NULL DEFAULT 0,
	backup_state INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	used_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_passkeys_user_id ON passkeys(user_id);
CREATE INDEX IF NOT EXISTS idx_passkeys_rp_id ON passkeys(rp_id);

CREATE TABLE IF NOT EXISTS assets (
	id TEXT PRIMARY KEY,
	owner_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	type TEXT NOT NULL,
	external_library TEXT NOT NULL DEFAULT '',
	original_path TEXT NOT NULL,
	original_file_name TEXT NOT NULL,
	checksum BLOB NOT NULL UNIQUE,
	thumb_path TEXT,
	preview_path TEXT,
	edited_thumb_path TEXT,
	edited_preview_path TEXT,
	edited_width INTEGER,
	edited_height INTEGER,
	thumbhash TEXT,
	live_photo_video_id TEXT,
	file_created_at TEXT NOT NULL,
	file_modified_at TEXT NOT NULL,
	local_date_time TEXT NOT NULL,
	local_date_epoch_ms INTEGER,
	width INTEGER,
	height INTEGER,
	duration TEXT,
	is_favorite INTEGER NOT NULL DEFAULT 0,
	visibility TEXT NOT NULL DEFAULT 'timeline',
	deleted_at TEXT,
	sync_seq INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_assets_sync_seq ON assets(sync_seq);
CREATE INDEX IF NOT EXISTS idx_assets_owner_timeline ON assets(owner_id, deleted_at, visibility, local_date_time DESC);

CREATE TABLE IF NOT EXISTS asset_exif (
	asset_id TEXT PRIMARY KEY REFERENCES assets(id) ON DELETE CASCADE,
	file_size_in_byte INTEGER,
	make TEXT,
	model TEXT,
	lens_model TEXT,
	date_time_original TEXT,
	time_zone TEXT,
	latitude REAL,
	longitude REAL,
	orientation TEXT,
	fps REAL,
	iso INTEGER,
	f_number REAL,
	exposure_time TEXT,
	focal_length REAL,
	description TEXT NOT NULL DEFAULT '',
	city TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL DEFAULT '',
	country TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS asset_metadata (
	asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
	key TEXT NOT NULL,
	value_json TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	deleted_at TEXT,
	sync_seq INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (asset_id, key)
);
CREATE INDEX IF NOT EXISTS idx_asset_metadata_sync ON asset_metadata(sync_seq);

CREATE TABLE IF NOT EXISTS asset_edits (
	id TEXT PRIMARY KEY,
	asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
	action TEXT NOT NULL,
	parameters_json TEXT NOT NULL,
	sequence INTEGER NOT NULL,
	created_at TEXT NOT NULL,
	deleted_at TEXT,
	sync_seq INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_asset_edits_asset ON asset_edits(asset_id, deleted_at, sequence);
CREATE INDEX IF NOT EXISTS idx_asset_edits_sync ON asset_edits(sync_seq);

CREATE TABLE IF NOT EXISTS sync_acks (
	session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
	entity_type TEXT NOT NULL,
	ack_seq INTEGER NOT NULL DEFAULT 0,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (session_id, entity_type)
);

CREATE TABLE IF NOT EXISTS sync_sequence (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	value INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS albums (
	id TEXT PRIMARY KEY,
	owner_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	thumbnail_asset_id TEXT,
	"order" TEXT NOT NULL DEFAULT 'desc',
	is_pinned INTEGER NOT NULL DEFAULT 0,
	is_activity_enabled INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	deleted_at TEXT,
	sync_seq INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_albums_owner ON albums(owner_id, deleted_at, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_albums_sync_seq ON albums(sync_seq);

CREATE TABLE IF NOT EXISTS album_assets (
	album_id TEXT NOT NULL REFERENCES albums(id) ON DELETE CASCADE,
	asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
	created_at TEXT NOT NULL,
	deleted_at TEXT,
	sync_seq INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (album_id, asset_id)
);
CREATE INDEX IF NOT EXISTS idx_album_assets_sync_seq ON album_assets(sync_seq);
CREATE INDEX IF NOT EXISTS idx_album_assets_asset_id ON album_assets(asset_id);

CREATE TABLE IF NOT EXISTS upload_sessions (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	temp_path TEXT NOT NULL,
	checksum BLOB NOT NULL,
	total_size INTEGER,
	received_size INTEGER NOT NULL DEFAULT 0,
	asset_meta_json TEXT NOT NULL,
	completed_asset_id TEXT NOT NULL DEFAULT '',
	expires_at TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_upload_sessions_user_id ON upload_sessions(user_id);
CREATE INDEX IF NOT EXISTS idx_upload_sessions_expires_at ON upload_sessions(expires_at);

CREATE TABLE IF NOT EXISTS shared_links (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	key TEXT NOT NULL UNIQUE,
	slug TEXT UNIQUE,
	type TEXT NOT NULL,
	album_id TEXT REFERENCES albums(id) ON DELETE CASCADE,
	description TEXT,
	password_hash TEXT,
	expires_at TEXT,
	allow_download INTEGER NOT NULL DEFAULT 1,
	show_metadata INTEGER NOT NULL DEFAULT 1,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_shared_links_user_id ON shared_links(user_id);
CREATE INDEX IF NOT EXISTS idx_shared_links_album_id ON shared_links(album_id);

CREATE TABLE IF NOT EXISTS shared_link_assets (
	shared_link_id TEXT NOT NULL REFERENCES shared_links(id) ON DELETE CASCADE,
	asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
	PRIMARY KEY (shared_link_id, asset_id)
);
CREATE INDEX IF NOT EXISTS idx_shared_link_assets_asset_id ON shared_link_assets(asset_id);

CREATE TABLE IF NOT EXISTS memories (
	id TEXT PRIMARY KEY,
	owner_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	type TEXT NOT NULL DEFAULT 'on_this_day',
	memory_at TEXT NOT NULL,
	data_json TEXT NOT NULL,
	is_saved INTEGER NOT NULL DEFAULT 0,
	seen_at TEXT,
	show_at TEXT,
	hide_at TEXT,
	deleted_at TEXT,
	sync_seq INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_memories_owner ON memories(owner_id, deleted_at, memory_at DESC);
CREATE INDEX IF NOT EXISTS idx_memories_sync_seq ON memories(sync_seq);
CREATE UNIQUE INDEX IF NOT EXISTS idx_memories_unique_key ON memories(owner_id, type, memory_at, data_json);

CREATE TABLE IF NOT EXISTS memory_assets (
	memory_id TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
	asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
	deleted_at TEXT,
	sync_seq INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (memory_id, asset_id)
);
CREATE INDEX IF NOT EXISTS idx_memory_assets_sync_seq ON memory_assets(sync_seq);
CREATE INDEX IF NOT EXISTS idx_memory_assets_asset_id ON memory_assets(asset_id);

CREATE TABLE IF NOT EXISTS stacks (
	id TEXT PRIMARY KEY,
	owner_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	primary_asset_id TEXT NOT NULL,
	deleted_at TEXT,
	sync_seq INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_stacks_owner_sync ON stacks(owner_id, sync_seq);

CREATE TABLE IF NOT EXISTS tags (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	name TEXT NOT NULL,
	value TEXT NOT NULL,
	parent_id TEXT REFERENCES tags(id) ON DELETE CASCADE,
	color TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_tags_user_value ON tags(user_id, value COLLATE NOCASE);
CREATE INDEX IF NOT EXISTS idx_tags_parent_id ON tags(parent_id);

CREATE TABLE IF NOT EXISTS tag_assets (
	tag_id TEXT NOT NULL REFERENCES tags(id) ON DELETE CASCADE,
	asset_id TEXT NOT NULL REFERENCES assets(id) ON DELETE CASCADE,
	PRIMARY KEY (tag_id, asset_id)
);
CREATE INDEX IF NOT EXISTS idx_tag_assets_asset_id ON tag_assets(asset_id);

INSERT INTO sync_sequence (id, value)
VALUES (1, 0)
ON CONFLICT(id) DO NOTHING;

UPDATE sync_sequence
SET value = MAX(
	value,
	COALESCE((SELECT MAX(sync_seq) FROM assets), 0),
	COALESCE((SELECT MAX(sync_seq) FROM asset_metadata), 0),
	COALESCE((SELECT MAX(sync_seq) FROM asset_edits), 0),
	COALESCE((SELECT MAX(sync_seq) FROM albums), 0),
	COALESCE((SELECT MAX(sync_seq) FROM album_assets), 0),
	COALESCE((SELECT MAX(sync_seq) FROM memories), 0),
	COALESCE((SELECT MAX(sync_seq) FROM memory_assets), 0),
	COALESCE((SELECT MAX(sync_seq) FROM stacks), 0)
)
WHERE id = 1;
`
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("migrate sqlite schema: %w", err)
	}
	if err := s.ensureColumnExists(ctx, "asset_exif", "description", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	for _, col := range []string{"city", "state", "country"} {
		if err := s.ensureColumnExists(ctx, "asset_exif", col, "TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	if _, err := s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_asset_exif_geo ON asset_exif(country, state, city)`); err != nil {
		return fmt.Errorf("create idx_asset_exif_geo: %w", err)
	}
	if err := s.ensureColumnExists(ctx, "assets", "external_library", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	for _, col := range []struct {
		name string
		def  string
	}{
		{"edited_thumb_path", "TEXT"},
		{"edited_preview_path", "TEXT"},
		{"edited_width", "INTEGER"},
		{"edited_height", "INTEGER"},
	} {
		if err := s.ensureColumnExists(ctx, "assets", col.name, col.def); err != nil {
			return err
		}
	}
	if err := s.ensureColumnExists(ctx, "assets", "stack_id", "TEXT"); err != nil {
		return err
	}
	if err := s.ensureColumnExists(ctx, "assets", "local_date_epoch_ms", "INTEGER"); err != nil {
		return err
	}
	if err := s.backfillLocalDateEpochMS(ctx); err != nil {
		return err
	}
	const extraIndexes = `
CREATE INDEX IF NOT EXISTS idx_assets_stack_id ON assets(stack_id);
CREATE INDEX IF NOT EXISTS idx_assets_owner_timeline_epoch ON assets(owner_id, deleted_at, visibility, local_date_epoch_ms DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_assets_live_photo_video_id ON assets(live_photo_video_id) WHERE live_photo_video_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_asset_exif_city_geo ON asset_exif(LOWER(city), LOWER(country), LOWER(state));
CREATE INDEX IF NOT EXISTS idx_asset_exif_geo_lower ON asset_exif(LOWER(country), LOWER(state), LOWER(city));
CREATE INDEX IF NOT EXISTS idx_asset_exif_file_size ON asset_exif(file_size_in_byte);
CREATE INDEX IF NOT EXISTS idx_asset_exif_gps ON asset_exif(latitude, longitude) WHERE latitude IS NOT NULL AND longitude IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_assets_owner_sync_id ON assets(owner_id, sync_seq, id);
CREATE INDEX IF NOT EXISTS idx_asset_edits_sync_id ON asset_edits(sync_seq, id);
CREATE INDEX IF NOT EXISTS idx_asset_metadata_sync_key ON asset_metadata(sync_seq, asset_id, key);
CREATE INDEX IF NOT EXISTS idx_albums_owner_sync_id ON albums(owner_id, sync_seq, id);
CREATE INDEX IF NOT EXISTS idx_album_assets_sync_key ON album_assets(sync_seq, album_id, asset_id);
CREATE INDEX IF NOT EXISTS idx_memories_owner_sync_id ON memories(owner_id, sync_seq, id);
CREATE INDEX IF NOT EXISTS idx_memory_assets_sync_key ON memory_assets(sync_seq, memory_id, asset_id);
CREATE INDEX IF NOT EXISTS idx_stacks_owner_sync_id ON stacks(owner_id, sync_seq, id);
`
	if _, err := s.db.ExecContext(ctx, extraIndexes); err != nil {
		return fmt.Errorf("create extra indexes: %w", err)
	}
	for _, col := range []struct {
		name string
		def  string
	}{
		{"device_type", "TEXT NOT NULL DEFAULT ''"},
		{"device_os", "TEXT NOT NULL DEFAULT ''"},
		{"app_version", "TEXT NOT NULL DEFAULT ''"},
		{"pin_expires_at", "TEXT NOT NULL DEFAULT ''"},
		{"is_pending_sync_reset", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if err := s.ensureColumnExists(ctx, "sessions", col.name, col.def); err != nil {
			return err
		}
	}
	for _, col := range []struct {
		name string
		def  string
	}{
		{"avatar_color", "TEXT NOT NULL DEFAULT 'primary'"},
		{"profile_image_path", "TEXT NOT NULL DEFAULT ''"},
		{"profile_changed_at", "TEXT NOT NULL DEFAULT ''"},
		{"preferences_json", "TEXT NOT NULL DEFAULT ''"},
		{"pin_code_hash", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := s.ensureColumnExists(ctx, "users", col.name, col.def); err != nil {
			return err
		}
	}
	if err := s.ensureUsersOnboardedColumn(ctx); err != nil {
		return err
	}
	if err := s.healTrashedLivePhotoCompanions(ctx); err != nil {
		return err
	}
	return nil
}

// healTrashedLivePhotoCompanions clears deleted_at on hidden Live Photo companions that were
// previously soft-deleted with their parent, bumping sync_seq so iOS removes the duplicate Trash item.
func (s *Store) healTrashedLivePhotoCompanions(ctx context.Context) error {
	return s.withWriteTx(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `
			SELECT c.id
			FROM assets c
			WHERE c.visibility = 'hidden'
			  AND c.deleted_at IS NOT NULL
			  AND c.original_path <> ''
			  AND EXISTS (
			      SELECT 1 FROM assets p
			      WHERE p.live_photo_video_id = c.id
			        AND p.owner_id = c.owner_id
			        AND p.original_path <> ''
			  )
			ORDER BY c.id ASC
		`)
		if err != nil {
			return fmt.Errorf("find trashed live photo companions: %w", err)
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan trashed live photo companion: %w", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("iterate trashed live photo companions: %w", err)
		}
		_ = rows.Close()
		if len(ids) == 0 {
			return nil
		}

		now := s.nowTime().Format(time.RFC3339Nano)
		for _, id := range ids {
			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				UPDATE assets
				SET deleted_at = NULL,
				    sync_seq = ?,
				    updated_at = ?
				WHERE id = ?
			`, seq, now, id); err != nil {
				return fmt.Errorf("heal trashed live photo companion %s: %w", id, err)
			}
		}
		return nil
	})
}

// ensureUsersOnboardedColumn adds users.is_onboarded if missing and atomically backfills
// existing accounts to 1 so upgrades never re-trigger onboarding while new users default to 0.
func (s *Store) ensureUsersOnboardedColumn(ctx context.Context) error {
	return s.withWriteTx(ctx, func(conn *sql.Conn) error {
		has, err := connHasColumn(ctx, conn, "users", "is_onboarded")
		if err != nil {
			return err
		}
		if has {
			return nil
		}
		if _, err := conn.ExecContext(ctx, `ALTER TABLE users ADD COLUMN is_onboarded INTEGER NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("add column users.is_onboarded: %w", err)
		}
		if _, err := conn.ExecContext(ctx, `UPDATE users SET is_onboarded = 1`); err != nil {
			return fmt.Errorf("backfill users.is_onboarded: %w", err)
		}
		return nil
	})
}

func connHasColumn(ctx context.Context, conn *sql.Conn, table, column string) (bool, error) {
	rows, err := conn.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return false, fmt.Errorf("inspect table %s: %w", table, err)
	}
	defer rows.Close()

	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, fmt.Errorf("scan table_info(%s): %w", table, err)
		}
		if strings.EqualFold(name, column) {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("iterate table_info(%s): %w", table, err)
	}
	return false, nil
}

func (s *Store) ensureColumnExists(ctx context.Context, table, column, definition string) error {
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return fmt.Errorf("inspect table %s: %w", table, err)
	}
	defer rows.Close()

	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return fmt.Errorf("scan table_info(%s): %w", table, err)
		}
		if strings.EqualFold(name, column) {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate table_info(%s): %w", table, err)
	}

	if _, err := s.db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, table, column, definition)); err != nil {
		return fmt.Errorf("add column %s.%s: %w", table, column, err)
	}
	return nil
}

func NewUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// execWrite serializes single-statement runtime writes with withWriteTx via writeMu.
func (s *Store) execWrite(ctx context.Context, query string, args ...any) (sql.Result, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.db.ExecContext(ctx, query, args...)
}

func parseFlexTime(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}

func localDateEpochMS(raw string) sql.NullInt64 {
	t, err := parseFlexTime(raw)
	if err != nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: t.UTC().UnixMilli(), Valid: true}
}

func dedupeTrimmedIDs(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func (s *Store) backfillLocalDateEpochMS(ctx context.Context) error {
	return s.withWriteTx(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx, `
			SELECT id, local_date_time FROM assets
			WHERE local_date_epoch_ms IS NULL AND local_date_time <> ''
		`)
		if err != nil {
			return fmt.Errorf("query assets missing local_date_epoch_ms: %w", err)
		}
		type item struct {
			id string
			ms int64
		}
		var updates []item
		for rows.Next() {
			var id, ldt string
			if err := rows.Scan(&id, &ldt); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan asset local_date_time for backfill: %w", err)
			}
			if ep := localDateEpochMS(ldt); ep.Valid {
				updates = append(updates, item{id: id, ms: ep.Int64})
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("iterate assets missing local_date_epoch_ms: %w", err)
		}
		_ = rows.Close()
		if len(updates) == 0 {
			return nil
		}

		stmt, err := conn.PrepareContext(ctx, `UPDATE assets SET local_date_epoch_ms = ? WHERE id = ?`)
		if err != nil {
			return fmt.Errorf("prepare local_date_epoch_ms backfill: %w", err)
		}
		defer stmt.Close()
		for _, u := range updates {
			if _, err := stmt.ExecContext(ctx, u.ms, u.id); err != nil {
				return fmt.Errorf("backfill local_date_epoch_ms for %s: %w", u.id, err)
			}
		}
		return nil
	})
}

func (s *Store) CreateUser(ctx context.Context, email, name, passwordHash string, isAdmin bool) (User, error) {
	email = strings.TrimSpace(email)
	name = strings.TrimSpace(name)
	if name == "" {
		name = strings.SplitN(email, "@", 2)[0]
	}
	id, err := NewUUIDv4()
	if err != nil {
		return User{}, fmt.Errorf("generate user id: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	adminInt := 0
	if isAdmin {
		adminInt = 1
	}
	_, err = s.execWrite(ctx, `
		INSERT INTO users (id, email, name, password_hash, is_admin, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, id, email, name, passwordHash, adminInt, now, now)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
			return User{}, ErrAlreadyExists
		}
		return User{}, fmt.Errorf("insert user: %w", err)
	}
	return User{
		ID:           id,
		Email:        email,
		Name:         name,
		PasswordHash: passwordHash,
		IsAdmin:      isAdmin,
		AvatarColor:  "primary",
		CreatedAt:    now,
		UpdatedAt:    now,
	}, nil
}

func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count users: %w", err)
	}
	return count, nil
}

// CreateFirstAdmin atomically checks that users is empty inside a single BEGIN IMMEDIATE
// write transaction and creates the initial admin user, returning ErrAlreadyExists otherwise.
func (s *Store) CreateFirstAdmin(ctx context.Context, email, name, passwordHash string) (User, error) {
	email = strings.TrimSpace(email)
	name = strings.TrimSpace(name)
	id, err := NewUUIDv4()
	if err != nil {
		return User{}, fmt.Errorf("generate user id: %w", err)
	}
	now := s.nowTime().Format(time.RFC3339Nano)
	var created User
	err = s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var count int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
			return fmt.Errorf("count users: %w", err)
		}
		if count > 0 {
			return ErrAlreadyExists
		}
		if _, err := conn.ExecContext(ctx, `
			INSERT INTO users (id, email, name, password_hash, is_admin, avatar_color, created_at, updated_at)
			VALUES (?, ?, ?, ?, 1, 'primary', ?, ?)
		`, id, email, name, passwordHash, now, now); err != nil {
			if isUniqueConstraintErr(err) {
				return ErrAlreadyExists
			}
			return fmt.Errorf("insert initial admin: %w", err)
		}
		created = User{
			ID:           id,
			Email:        email,
			Name:         name,
			PasswordHash: passwordHash,
			IsAdmin:      true,
			AvatarColor:  "primary",
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		return nil
	})
	if err != nil {
		return User{}, err
	}
	return created, nil
}

func (s *Store) GetUserByEmail(ctx context.Context, email string) (User, error) {
	var u User
	var isAdmin, isOnboarded int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, email, name, password_hash, pin_code_hash, is_admin, is_onboarded, avatar_color, profile_image_path, profile_changed_at, preferences_json, created_at, updated_at
		FROM users WHERE email = ?
	`, strings.TrimSpace(email)).Scan(
		&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.PinCodeHash, &isAdmin, &isOnboarded, &u.AvatarColor, &u.ProfileImagePath, &u.ProfileChangedAt, &u.PreferencesJSON, &u.CreatedAt, &u.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("query user by email: %w", err)
	}
	u.IsAdmin = isAdmin != 0
	u.IsOnboarded = isOnboarded != 0
	return u, nil
}

func (s *Store) GetUserByID(ctx context.Context, id string) (User, error) {
	var u User
	var isAdmin, isOnboarded int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, email, name, password_hash, pin_code_hash, is_admin, is_onboarded, avatar_color, profile_image_path, profile_changed_at, preferences_json, created_at, updated_at
		FROM users WHERE id = ?
	`, strings.TrimSpace(id)).Scan(
		&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.PinCodeHash, &isAdmin, &isOnboarded, &u.AvatarColor, &u.ProfileImagePath, &u.ProfileChangedAt, &u.PreferencesJSON, &u.CreatedAt, &u.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("query user by id: %w", err)
	}
	u.IsAdmin = isAdmin != 0
	u.IsOnboarded = isOnboarded != 0
	return u, nil
}

func truncateField(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) > max {
		return s[:max]
	}
	return s
}

func (s *Store) CreateSession(ctx context.Context, userID, tokenHash, deviceName string) (Session, error) {
	return s.CreateSessionWithDevice(ctx, userID, tokenHash, SessionDevice{
		DeviceName: deviceName,
	})
}

func (s *Store) CreateSessionWithDevice(ctx context.Context, userID, tokenHash string, dev SessionDevice) (Session, error) {
	id, err := NewUUIDv4()
	if err != nil {
		return Session{}, fmt.Errorf("generate session id: %w", err)
	}
	deviceName := truncateField(dev.DeviceName, 128)
	deviceType := truncateField(dev.DeviceType, 128)
	deviceOS := truncateField(dev.DeviceOS, 128)
	appVersion := truncateField(dev.AppVersion, 64)
	now := s.nowTime().Format(time.RFC3339Nano)
	_, err = s.execWrite(ctx, `
		INSERT INTO sessions (id, user_id, token_hash, device_name, device_type, device_os, app_version, created_at, last_used_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, id, userID, tokenHash, deviceName, deviceType, deviceOS, appVersion, now, now)
	if err != nil {
		return Session{}, fmt.Errorf("insert session: %w", err)
	}
	return Session{
		ID:         id,
		UserID:     userID,
		TokenHash:  tokenHash,
		Device:     deviceName,
		DeviceType: deviceType,
		DeviceOS:   deviceOS,
		AppVersion: appVersion,
		CreatedAt:  now,
		LastUsed:   now,
	}, nil
}

func (s *Store) LookupSession(ctx context.Context, tokenHash string) (Session, User, error) {
	var sess Session
	var u User
	var isAdmin, isOnboarded, pendingReset int
	err := s.db.QueryRowContext(ctx, `
		SELECT s.id, s.user_id, s.token_hash, s.device_name, s.device_type, s.device_os, s.app_version, s.pin_expires_at, s.is_pending_sync_reset, s.created_at, s.last_used_at,
		       u.id, u.email, u.name, u.password_hash, u.pin_code_hash, u.is_admin, u.is_onboarded, u.avatar_color, u.profile_image_path, u.profile_changed_at, u.preferences_json, u.created_at, u.updated_at
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ?
	`, tokenHash).Scan(
		&sess.ID, &sess.UserID, &sess.TokenHash, &sess.Device, &sess.DeviceType, &sess.DeviceOS, &sess.AppVersion, &sess.PinExpiresAt, &pendingReset, &sess.CreatedAt, &sess.LastUsed,
		&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.PinCodeHash, &isAdmin, &isOnboarded, &u.AvatarColor, &u.ProfileImagePath, &u.ProfileChangedAt, &u.PreferencesJSON, &u.CreatedAt, &u.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, User{}, ErrNotFound
	}
	if err != nil {
		return Session{}, User{}, fmt.Errorf("lookup session: %w", err)
	}
	sess.IsPendingSyncReset = pendingReset != 0
	u.IsAdmin = isAdmin != 0
	u.IsOnboarded = isOnboarded != 0
	return sess, u, nil
}

func (s *Store) TouchSession(ctx context.Context, sessionID string) {
	now := s.nowTime().Format(time.RFC3339Nano)
	_, _ = s.execWrite(ctx, `UPDATE sessions SET last_used_at = ? WHERE id = ?`, now, sessionID)
}

func (s *Store) DeleteSession(ctx context.Context, sessionID string) error {
	_, err := s.execWrite(ctx, `DELETE FROM sessions WHERE id = ?`, sessionID)
	if err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

func (s *Store) GetUserStorageUsage(ctx context.Context, userID string) (int64, error) {
	var total sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(e.file_size_in_byte), 0)
		FROM assets a
		LEFT JOIN asset_exif e ON e.asset_id = a.id
		WHERE a.owner_id = ? AND `+sqlANotTrashed, userID).Scan(&total)
	if err != nil {
		return 0, fmt.Errorf("query storage usage: %w", err)
	}
	return total.Int64, nil
}
