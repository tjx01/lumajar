package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strings"
	"time"
)

const MaxJSSafeInt int64 = 9007199254740991 // 2^53 - 1

var (
	// ErrInvalidInput marks caller validation failures that map to HTTP 400.
	ErrInvalidInput = errors.New("invalid input")

	validAvatarColors = map[string]struct{}{
		"primary": {},
		"pink":    {},
		"red":     {},
		"yellow":  {},
		"blue":    {},
		"green":   {},
		"purple":  {},
		"orange":  {},
		"gray":    {},
		"amber":   {},
	}

	appriseTagRe = regexp.MustCompile(`^([\dA-Za-z][\w-]*)?$`)
)

func IsValidAvatarColor(color string) bool {
	_, ok := validAvatarColors[color]
	return ok
}

func IsValidEmail(email string) bool {
	if email == "" || strings.ContainsAny(email, " \t\r\n") {
		return false
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email {
		return false
	}
	at := strings.LastIndex(email, "@")
	if at <= 0 || at == len(email)-1 {
		return false
	}
	domain := email[at+1:]
	if strings.HasPrefix(domain, ".") || strings.HasSuffix(domain, ".") ||
		strings.HasPrefix(domain, "-") || strings.HasSuffix(domain, "-") ||
		strings.Contains(domain, "..") {
		return false
	}
	return true
}

// UserPreferences models the exact 13 top-level blocks of Immich v4.0.1 UserPreferencesResponseDto.
// Avatar color lives on users.avatar_color and is never stored or emitted here.
type UserPreferences struct {
	Albums               AlbumsPreferences               `json:"albums"`
	AppriseNotifications AppriseNotificationsPreferences `json:"appriseNotifications"`
	Cast                 CastPreferences                 `json:"cast"`
	Download             DownloadPreferences             `json:"download"`
	EmailNotifications   EmailNotificationsPreferences   `json:"emailNotifications"`
	Folders              FoldersPreferences              `json:"folders"`
	Memories             MemoriesPreferences             `json:"memories"`
	People               PeoplePreferences               `json:"people"`
	Purchase             PurchasePreferences             `json:"purchase"`
	Ratings              RatingsPreferences              `json:"ratings"`
	RecentlyAdded        RecentlyAddedPreferences        `json:"recentlyAdded"`
	SharedLinks          SharedLinksPreferences          `json:"sharedLinks"`
	Tags                 TagsPreferences                 `json:"tags"`
}

type AlbumsPreferences struct {
	DefaultAssetOrder string `json:"defaultAssetOrder"`
}

type AppriseNotificationsPreferences struct {
	AlbumInvite     bool     `json:"albumInvite"`
	AlbumUpdate     bool     `json:"albumUpdate"`
	Enabled         bool     `json:"enabled"`
	Tag             string   `json:"tag"`
	URLs            []string `json:"urls"`
	UseServerConfig bool     `json:"useServerConfig"`
}

type CastPreferences struct {
	GCastEnabled bool `json:"gCastEnabled"`
}

type DownloadPreferences struct {
	ArchiveSize           int64 `json:"archiveSize"`
	IncludeEmbeddedVideos bool  `json:"includeEmbeddedVideos"`
}

type EmailNotificationsPreferences struct {
	AlbumInvite bool `json:"albumInvite"`
	AlbumUpdate bool `json:"albumUpdate"`
	Enabled     bool `json:"enabled"`
}

type FoldersPreferences struct {
	Enabled    bool `json:"enabled"`
	SidebarWeb bool `json:"sidebarWeb"`
}

type MemoriesPreferences struct {
	Duration   int64 `json:"duration"`
	Enabled    bool  `json:"enabled"`
	SidebarWeb bool  `json:"sidebarWeb"`
}

type PeoplePreferences struct {
	Enabled        bool   `json:"enabled"`
	MinimumFaces   int64  `json:"minimumFaces"`
	SidebarWeb     bool   `json:"sidebarWeb"`
	UpdateStrategy string `json:"updateStrategy"`
}

type PurchasePreferences struct {
	HideBuyButtonUntil string `json:"hideBuyButtonUntil"`
	ShowSupportBadge   bool   `json:"showSupportBadge"`
}

type RatingsPreferences struct {
	Enabled bool `json:"enabled"`
}

type RecentlyAddedPreferences struct {
	SidebarWeb bool `json:"sidebarWeb"`
}

type SharedLinksPreferences struct {
	Enabled    bool `json:"enabled"`
	SidebarWeb bool `json:"sidebarWeb"`
}

type TagsPreferences struct {
	Enabled    bool `json:"enabled"`
	SidebarWeb bool `json:"sidebarWeb"`
}

func DefaultUserPreferences() UserPreferences {
	return UserPreferences{
		Albums: AlbumsPreferences{
			DefaultAssetOrder: "desc",
		},
		AppriseNotifications: AppriseNotificationsPreferences{
			URLs: []string{},
		},
		Download: DownloadPreferences{
			ArchiveSize: 4294967296,
		},
		Folders: FoldersPreferences{
			Enabled:    true,
			SidebarWeb: true,
		},
		Memories: MemoriesPreferences{
			Duration:   5,
			Enabled:    true,
			SidebarWeb: true,
		},
		People: PeoplePreferences{
			MinimumFaces:   3,
			UpdateStrategy: "self",
		},
		SharedLinks: SharedLinksPreferences{
			Enabled:    true,
			SidebarWeb: true,
		},
		Tags: TagsPreferences{
			Enabled:    true,
			SidebarWeb: true,
		},
	}
}

func ParseUserPreferences(raw string) UserPreferences {
	prefs := DefaultUserPreferences()
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &prefs)
	}
	if prefs.AppriseNotifications.URLs == nil {
		prefs.AppriseNotifications.URLs = []string{}
	}
	if prefs.Albums.DefaultAssetOrder != "asc" && prefs.Albums.DefaultAssetOrder != "desc" {
		prefs.Albums.DefaultAssetOrder = "desc"
	}
	if prefs.Download.ArchiveSize < 1 {
		prefs.Download.ArchiveSize = 4294967296
	}
	if prefs.Memories.Duration < 1 {
		prefs.Memories.Duration = 5
	}
	if prefs.People.MinimumFaces < 1 {
		prefs.People.MinimumFaces = 3
	}
	if prefs.People.UpdateStrategy != "self" && prefs.People.UpdateStrategy != "everyone" {
		prefs.People.UpdateStrategy = "self"
	}
	return prefs
}

type UserPreferencesUpdate struct {
	Albums               *AlbumsPreferencesUpdate               `json:"albums"`
	AppriseNotifications *AppriseNotificationsPreferencesUpdate `json:"appriseNotifications"`
	Avatar               *AvatarPreferencesUpdate               `json:"avatar"`
	Cast                 *CastPreferencesUpdate                 `json:"cast"`
	Download             *DownloadPreferencesUpdate             `json:"download"`
	EmailNotifications   *EmailNotificationsPreferencesUpdate   `json:"emailNotifications"`
	Folders              *FoldersPreferencesUpdate              `json:"folders"`
	Memories             *MemoriesPreferencesUpdate             `json:"memories"`
	People               *PeoplePreferencesUpdate               `json:"people"`
	Purchase             *PurchasePreferencesUpdate             `json:"purchase"`
	Ratings              *RatingsPreferencesUpdate              `json:"ratings"`
	RecentlyAdded        *RecentlyAddedPreferencesUpdate        `json:"recentlyAdded"`
	SharedLinks          *SharedLinksPreferencesUpdate          `json:"sharedLinks"`
	Tags                 *TagsPreferencesUpdate                 `json:"tags"`
}

type AlbumsPreferencesUpdate struct {
	DefaultAssetOrder *string `json:"defaultAssetOrder"`
}

type AppriseNotificationsPreferencesUpdate struct {
	AlbumInvite     *bool     `json:"albumInvite"`
	AlbumUpdate     *bool     `json:"albumUpdate"`
	Enabled         *bool     `json:"enabled"`
	Tag             *string   `json:"tag"`
	URLs            *[]string `json:"urls"`
	UseServerConfig *bool     `json:"useServerConfig"`
}

type AvatarPreferencesUpdate struct {
	Color json.RawMessage `json:"color"`
}

type CastPreferencesUpdate struct {
	GCastEnabled *bool `json:"gCastEnabled"`
}

type DownloadPreferencesUpdate struct {
	ArchiveSize           *int64 `json:"archiveSize"`
	IncludeEmbeddedVideos *bool  `json:"includeEmbeddedVideos"`
}

type EmailNotificationsPreferencesUpdate struct {
	AlbumInvite *bool `json:"albumInvite"`
	AlbumUpdate *bool `json:"albumUpdate"`
	Enabled     *bool `json:"enabled"`
}

type FoldersPreferencesUpdate struct {
	Enabled    *bool `json:"enabled"`
	SidebarWeb *bool `json:"sidebarWeb"`
}

type MemoriesPreferencesUpdate struct {
	Duration   *int64 `json:"duration"`
	Enabled    *bool  `json:"enabled"`
	SidebarWeb *bool  `json:"sidebarWeb"`
}

type PeoplePreferencesUpdate struct {
	Enabled        *bool   `json:"enabled"`
	MinimumFaces   *int64  `json:"minimumFaces"`
	SidebarWeb     *bool   `json:"sidebarWeb"`
	UpdateStrategy *string `json:"updateStrategy"`
}

type PurchasePreferencesUpdate struct {
	HideBuyButtonUntil *string `json:"hideBuyButtonUntil"`
	ShowSupportBadge   *bool   `json:"showSupportBadge"`
}

type RatingsPreferencesUpdate struct {
	Enabled *bool `json:"enabled"`
}

type RecentlyAddedPreferencesUpdate struct {
	SidebarWeb *bool `json:"sidebarWeb"`
}

type SharedLinksPreferencesUpdate struct {
	Enabled    *bool `json:"enabled"`
	SidebarWeb *bool `json:"sidebarWeb"`
}

type TagsPreferencesUpdate struct {
	Enabled    *bool `json:"enabled"`
	SidebarWeb *bool `json:"sidebarWeb"`
}

func ApplyUserPreferencesUpdate(prefs *UserPreferences, avatarColor *string, upd UserPreferencesUpdate) error {
	if upd.Albums != nil {
		if upd.Albums.DefaultAssetOrder != nil {
			v := *upd.Albums.DefaultAssetOrder
			if v != "asc" && v != "desc" {
				return fmt.Errorf("%w: albums.defaultAssetOrder must be asc or desc", ErrInvalidInput)
			}
			prefs.Albums.DefaultAssetOrder = v
		}
	}
	if upd.AppriseNotifications != nil {
		u := upd.AppriseNotifications
		if u.AlbumInvite != nil {
			prefs.AppriseNotifications.AlbumInvite = *u.AlbumInvite
		}
		if u.AlbumUpdate != nil {
			prefs.AppriseNotifications.AlbumUpdate = *u.AlbumUpdate
		}
		if u.Enabled != nil {
			prefs.AppriseNotifications.Enabled = *u.Enabled
		}
		if u.Tag != nil {
			if !appriseTagRe.MatchString(*u.Tag) {
				return fmt.Errorf("%w: invalid appriseNotifications.tag", ErrInvalidInput)
			}
			prefs.AppriseNotifications.Tag = *u.Tag
		}
		if u.URLs != nil {
			clean := make([]string, len(*u.URLs))
			for i, raw := range *u.URLs {
				if raw == "" {
					return fmt.Errorf("%w: appriseNotifications.urls entries must be non-empty", ErrInvalidInput)
				}
				clean[i] = raw
			}
			prefs.AppriseNotifications.URLs = clean
		}
		if u.UseServerConfig != nil {
			prefs.AppriseNotifications.UseServerConfig = *u.UseServerConfig
		}
	}
	if upd.Avatar != nil && len(upd.Avatar.Color) > 0 {
		trimmed := bytes.TrimSpace(upd.Avatar.Color)
		if bytes.Equal(trimmed, []byte("null")) {
			return fmt.Errorf("%w: avatar.color must be a valid avatar color", ErrInvalidInput)
		}
		var color string
		if err := json.Unmarshal(trimmed, &color); err != nil || !IsValidAvatarColor(color) {
			return fmt.Errorf("%w: invalid avatar.color", ErrInvalidInput)
		}
		*avatarColor = color
	}
	if upd.Cast != nil && upd.Cast.GCastEnabled != nil {
		prefs.Cast.GCastEnabled = *upd.Cast.GCastEnabled
	}
	if upd.Download != nil {
		if upd.Download.ArchiveSize != nil {
			v := *upd.Download.ArchiveSize
			if v < 1 || v > MaxJSSafeInt {
				return fmt.Errorf("%w: download.archiveSize must be between 1 and %d", ErrInvalidInput, MaxJSSafeInt)
			}
			prefs.Download.ArchiveSize = v
		}
		if upd.Download.IncludeEmbeddedVideos != nil {
			prefs.Download.IncludeEmbeddedVideos = *upd.Download.IncludeEmbeddedVideos
		}
	}
	if upd.EmailNotifications != nil {
		u := upd.EmailNotifications
		if u.AlbumInvite != nil {
			prefs.EmailNotifications.AlbumInvite = *u.AlbumInvite
		}
		if u.AlbumUpdate != nil {
			prefs.EmailNotifications.AlbumUpdate = *u.AlbumUpdate
		}
		if u.Enabled != nil {
			prefs.EmailNotifications.Enabled = *u.Enabled
		}
	}
	if upd.Folders != nil {
		if upd.Folders.Enabled != nil {
			prefs.Folders.Enabled = *upd.Folders.Enabled
		}
		if upd.Folders.SidebarWeb != nil {
			prefs.Folders.SidebarWeb = *upd.Folders.SidebarWeb
		}
	}
	if upd.Memories != nil {
		if upd.Memories.Duration != nil {
			v := *upd.Memories.Duration
			if v < 1 || v > MaxJSSafeInt {
				return fmt.Errorf("%w: memories.duration must be between 1 and %d", ErrInvalidInput, MaxJSSafeInt)
			}
			prefs.Memories.Duration = v
		}
		if upd.Memories.Enabled != nil {
			prefs.Memories.Enabled = *upd.Memories.Enabled
		}
		if upd.Memories.SidebarWeb != nil {
			prefs.Memories.SidebarWeb = *upd.Memories.SidebarWeb
		}
	}
	if upd.People != nil {
		if upd.People.Enabled != nil {
			prefs.People.Enabled = *upd.People.Enabled
		}
		if upd.People.MinimumFaces != nil {
			v := *upd.People.MinimumFaces
			if v < 1 || v > MaxJSSafeInt {
				return fmt.Errorf("%w: people.minimumFaces must be between 1 and %d", ErrInvalidInput, MaxJSSafeInt)
			}
			prefs.People.MinimumFaces = v
		}
		if upd.People.SidebarWeb != nil {
			prefs.People.SidebarWeb = *upd.People.SidebarWeb
		}
		if upd.People.UpdateStrategy != nil {
			v := *upd.People.UpdateStrategy
			if v != "self" && v != "everyone" {
				return fmt.Errorf("%w: people.updateStrategy must be self or everyone", ErrInvalidInput)
			}
			prefs.People.UpdateStrategy = v
		}
	}
	if upd.Purchase != nil {
		if upd.Purchase.HideBuyButtonUntil != nil {
			prefs.Purchase.HideBuyButtonUntil = *upd.Purchase.HideBuyButtonUntil
		}
		if upd.Purchase.ShowSupportBadge != nil {
			prefs.Purchase.ShowSupportBadge = *upd.Purchase.ShowSupportBadge
		}
	}
	if upd.Ratings != nil && upd.Ratings.Enabled != nil {
		prefs.Ratings.Enabled = *upd.Ratings.Enabled
	}
	if upd.RecentlyAdded != nil && upd.RecentlyAdded.SidebarWeb != nil {
		prefs.RecentlyAdded.SidebarWeb = *upd.RecentlyAdded.SidebarWeb
	}
	if upd.SharedLinks != nil {
		if upd.SharedLinks.Enabled != nil {
			prefs.SharedLinks.Enabled = *upd.SharedLinks.Enabled
		}
		if upd.SharedLinks.SidebarWeb != nil {
			prefs.SharedLinks.SidebarWeb = *upd.SharedLinks.SidebarWeb
		}
	}
	if upd.Tags != nil {
		if upd.Tags.Enabled != nil {
			prefs.Tags.Enabled = *upd.Tags.Enabled
		}
		if upd.Tags.SidebarWeb != nil {
			prefs.Tags.SidebarWeb = *upd.Tags.SidebarWeb
		}
	}
	if prefs.AppriseNotifications.URLs == nil {
		prefs.AppriseNotifications.URLs = []string{}
	}
	return nil
}

type UserMePatch struct {
	Email       *string
	Name        *string
	AvatarColor *string
}

// nextUserUpdatedAt guarantees strictly increasing RFC3339Nano timestamps so Sync v2 cursors
// advance even when consecutive updates land on the same OS clock tick.
func (s *Store) nextUserUpdatedAt(prev string) string {
	now := s.nowTime().UTC()
	if strings.TrimSpace(prev) != "" {
		if prevT, err := parseFlexTime(prev); err == nil && !now.After(prevT) {
			now = prevT.Add(time.Millisecond)
		}
	}
	return now.Format(time.RFC3339Nano)
}

func getUserConn(ctx context.Context, conn *sql.Conn, userID string) (User, error) {
	var u User
	var isAdmin, isOnboarded int
	err := conn.QueryRowContext(ctx, `
		SELECT id, email, name, password_hash, pin_code_hash, is_admin, is_onboarded, avatar_color, profile_image_path, profile_changed_at, preferences_json, created_at, updated_at
		FROM users WHERE id = ?
	`, userID).Scan(
		&u.ID, &u.Email, &u.Name, &u.PasswordHash, &u.PinCodeHash, &isAdmin, &isOnboarded, &u.AvatarColor, &u.ProfileImagePath, &u.ProfileChangedAt, &u.PreferencesJSON, &u.CreatedAt, &u.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("query user: %w", err)
	}
	u.IsAdmin = isAdmin != 0
	u.IsOnboarded = isOnboarded != 0
	return u, nil
}

func (s *Store) SetUserOnboarded(ctx context.Context, userID string, isOnboarded bool) error {
	val := 0
	if isOnboarded {
		val = 1
	}
	res, err := s.execWrite(ctx, `UPDATE users SET is_onboarded = ? WHERE id = ?`, val, userID)
	if err != nil {
		return fmt.Errorf("set user onboarded: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("set user onboarded rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) GetServerInitState(ctx context.Context) (initialized, onboarded bool, err error) {
	var count, onboardedInt int
	err = s.db.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE((SELECT is_onboarded FROM users ORDER BY is_admin DESC, created_at ASC LIMIT 1), 0)
		FROM users
	`).Scan(&count, &onboardedInt)
	if err != nil {
		return false, false, fmt.Errorf("query server init state: %w", err)
	}
	if count == 0 {
		return false, false, nil
	}
	return true, onboardedInt != 0, nil
}

func (s *Store) UpdateUserMe(ctx context.Context, userID string, patch UserMePatch) (User, error) {
	var updated User
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		u, err := getUserConn(ctx, conn, userID)
		if err != nil {
			return err
		}
		if patch.Email != nil {
			email := strings.TrimSpace(*patch.Email)
			if !IsValidEmail(email) {
				return fmt.Errorf("%w: invalid email address", ErrInvalidInput)
			}
			u.Email = email
		}
		if patch.Name != nil {
			u.Name = strings.TrimSpace(*patch.Name)
		}
		if patch.AvatarColor != nil {
			color := *patch.AvatarColor
			if !IsValidAvatarColor(color) {
				return fmt.Errorf("%w: invalid avatar color", ErrInvalidInput)
			}
			u.AvatarColor = color
		}
		u.UpdatedAt = s.nextUserUpdatedAt(u.UpdatedAt)
		_, err = conn.ExecContext(ctx, `
			UPDATE users
			SET email = ?, name = ?, avatar_color = ?, updated_at = ?
			WHERE id = ?
		`, u.Email, u.Name, u.EffectiveAvatarColor(), u.UpdatedAt, u.ID)
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
				return ErrAlreadyExists
			}
			return fmt.Errorf("update user profile: %w", err)
		}
		u.AvatarColor = u.EffectiveAvatarColor()
		updated = u
		return nil
	})
	return updated, err
}

func (s *Store) UpdateUserPreferences(ctx context.Context, userID string, upd UserPreferencesUpdate) (UserPreferences, User, error) {
	var prefs UserPreferences
	var updated User
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		u, err := getUserConn(ctx, conn, userID)
		if err != nil {
			return err
		}
		prefs = ParseUserPreferences(u.PreferencesJSON)
		avatarColor := u.EffectiveAvatarColor()
		if err := ApplyUserPreferencesUpdate(&prefs, &avatarColor, upd); err != nil {
			return err
		}
		rawPrefs, err := json.Marshal(prefs)
		if err != nil {
			return fmt.Errorf("marshal user preferences: %w", err)
		}
		u.AvatarColor = avatarColor
		u.PreferencesJSON = string(rawPrefs)
		u.UpdatedAt = s.nextUserUpdatedAt(u.UpdatedAt)
		if _, err := conn.ExecContext(ctx, `
			UPDATE users
			SET avatar_color = ?, preferences_json = ?, updated_at = ?
			WHERE id = ?
		`, u.AvatarColor, u.PreferencesJSON, u.UpdatedAt, u.ID); err != nil {
			return fmt.Errorf("update user preferences: %w", err)
		}
		updated = u
		return nil
	})
	return prefs, updated, err
}

func (s *Store) UpdateUserProfileImage(ctx context.Context, userID, profileImagePath string) (User, error) {
	var updated User
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		u, err := getUserConn(ctx, conn, userID)
		if err != nil {
			return err
		}
		now := s.nextUserUpdatedAt(u.UpdatedAt)
		u.ProfileImagePath = profileImagePath
		u.ProfileChangedAt = now
		u.UpdatedAt = now
		if _, err := conn.ExecContext(ctx, `
			UPDATE users
			SET profile_image_path = ?, profile_changed_at = ?, updated_at = ?
			WHERE id = ?
		`, u.ProfileImagePath, u.ProfileChangedAt, u.UpdatedAt, u.ID); err != nil {
			return fmt.Errorf("update user profile image: %w", err)
		}
		updated = u
		return nil
	})
	return updated, err
}

func (s *Store) DeleteUserProfileImage(ctx context.Context, userID string) (string, User, error) {
	var prevPath string
	var updated User
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		u, err := getUserConn(ctx, conn, userID)
		if err != nil {
			return err
		}
		prevPath = u.ProfileImagePath
		now := s.nextUserUpdatedAt(u.UpdatedAt)
		u.ProfileImagePath = ""
		u.ProfileChangedAt = now
		u.UpdatedAt = now
		if _, err := conn.ExecContext(ctx, `
			UPDATE users
			SET profile_image_path = '', profile_changed_at = ?, updated_at = ?
			WHERE id = ?
		`, u.ProfileChangedAt, u.UpdatedAt, u.ID); err != nil {
			return fmt.Errorf("clear user profile image: %w", err)
		}
		updated = u
		return nil
	})
	return prevPath, updated, err
}
