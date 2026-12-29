package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

type TimelineFilter struct {
	OwnerID       string
	IsFavorite    *bool
	Visibility    string
	IncludeLocked bool
	IsTrashed     *bool
	AlbumID       string
	TagID         string
	WithStacked   bool
	Order         string
}

type TimeBucket struct {
	TimeBucket string
	Count      int
}

type TimeBucketAsset struct {
	ID               string
	Type             string
	IsFavorite       bool
	DeletedAt        string
	FileCreatedAt    string
	CreatedAt        string
	LocalDateTime    string
	OwnerID          string
	Width            *int
	Height           *int
	EditedWidth      *int
	EditedHeight     *int
	Duration         *string
	Thumbhash        string
	LivePhotoVideoID    string
	Visibility          string
	SyncSeq             int64
	StackID             string
	StackPrimaryAssetID string
	StackCount          int
	City                string
	Country             string
}

type AssetStats struct {
	Images int `json:"images"`
	Videos int `json:"videos"`
	Total  int `json:"total"`
}

func buildAssetWhere(f TimelineFilter) (string, []any) {
	conds := []string{"owner_id = ?"}
	args := []any{f.OwnerID}

	if f.IsTrashed != nil && *f.IsTrashed {
		conds = append(conds, sqlTrashedOnly)
	} else {
		conds = append(conds, sqlNotTrashed)
	}
	if f.Visibility != "" {
		conds = append(conds, "visibility = ?")
		args = append(args, f.Visibility)
	} else if f.IncludeLocked {
		conds = append(conds, "visibility <> 'hidden'")
	} else {
		conds = append(conds, "visibility NOT IN ('hidden', 'locked')")
	}
	if f.IsFavorite != nil {
		fav := 0
		if *f.IsFavorite {
			fav = 1
		}
		conds = append(conds, "is_favorite = ?")
		args = append(args, fav)
	}
	if f.AlbumID != "" {
		conds = append(conds, "EXISTS (SELECT 1 FROM album_assets aa WHERE aa.album_id = ? AND aa.asset_id = assets.id AND aa.deleted_at IS NULL)")
		args = append(args, f.AlbumID)
	}
	if f.TagID != "" {
		conds = append(conds, "EXISTS (SELECT 1 FROM tag_assets ta JOIN tags t ON t.id = ta.tag_id AND t.user_id = assets.owner_id WHERE ta.tag_id = ? AND ta.asset_id = assets.id)")
		args = append(args, f.TagID)
	}
	isMainTimeline := f.Visibility == "timeline" &&
		f.AlbumID == "" &&
		f.TagID == "" &&
		f.IsFavorite == nil &&
		(f.IsTrashed == nil || !*f.IsTrashed)
	if isMainTimeline && !f.WithStacked {
		conds = append(conds, `(assets.stack_id IS NULL OR assets.stack_id = '' OR EXISTS (SELECT 1 FROM stacks st WHERE st.id = assets.stack_id AND st.deleted_at IS NULL AND st.primary_asset_id = assets.id))`)
	}
	return strings.Join(conds, " AND "), args
}

func orderDir(order string) string {
	if strings.EqualFold(order, "asc") {
		return "ASC"
	}
	return "DESC"
}

func (s *Store) GetTimeBuckets(ctx context.Context, f TimelineFilter) ([]TimeBucket, error) {
	where, args := buildAssetWhere(f)
	dir := orderDir(f.Order)
	query := fmt.Sprintf(`
		SELECT substr(local_date_time, 1, 7) || '-01' AS bucket, COUNT(*)
		FROM assets
		WHERE %s
		GROUP BY bucket
		ORDER BY bucket %s
	`, where, dir)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query time buckets: %w", err)
	}
	defer rows.Close()

	out := make([]TimeBucket, 0)
	for rows.Next() {
		var b TimeBucket
		if err := rows.Scan(&b.TimeBucket, &b.Count); err != nil {
			return nil, fmt.Errorf("scan time bucket: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate time buckets: %w", err)
	}
	return out, nil
}

func (s *Store) GetTimeBucket(ctx context.Context, f TimelineFilter, monthStart, nextMonthStart string) ([]TimeBucketAsset, error) {
	where, args := buildAssetWhere(f)
	dir := orderDir(f.Order)
	// Use a half-open range on local_date_time so SQLite can satisfy the query via idx_assets_owner_timeline.
	where += " AND local_date_time >= ? AND local_date_time < ?"
	args = append(args, monthStart, nextMonthStart)

	query := fmt.Sprintf(`
		SELECT assets.id, assets.type, assets.is_favorite, COALESCE(assets.deleted_at, ''), assets.file_created_at, assets.created_at,
		       assets.local_date_time, assets.owner_id, assets.width, assets.height, assets.edited_width, assets.edited_height, assets.duration,
		       COALESCE(assets.thumbhash, ''), COALESCE(assets.live_photo_video_id, ''), assets.visibility, assets.sync_seq,
		       COALESCE(assets.stack_id, ''),
		       CASE WHEN assets.stack_id IS NOT NULL AND assets.stack_id <> '' THEN
		           COALESCE((SELECT st.primary_asset_id FROM stacks st WHERE st.id = assets.stack_id AND st.deleted_at IS NULL), '')
		       ELSE '' END,
		       CASE WHEN assets.stack_id IS NOT NULL AND assets.stack_id <> '' THEN
		           (SELECT COUNT(*) FROM assets sa WHERE sa.stack_id = assets.stack_id AND sa.deleted_at IS NULL AND sa.original_path <> '' AND sa.visibility NOT IN ('hidden', 'locked'))
		       ELSE 0 END,
		       COALESCE(e.city, ''), COALESCE(e.country, '')
		FROM assets
		LEFT JOIN asset_exif e ON e.asset_id = assets.id
		WHERE %s
		ORDER BY assets.local_date_time %s, assets.id %s
	`, where, dir, dir)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query time bucket assets: %w", err)
	}
	defer rows.Close()

	out := make([]TimeBucketAsset, 0)
	for rows.Next() {
		var a TimeBucketAsset
		var favInt int
		var width, height, editedWidth, editedHeight sql.NullInt64
		var duration sql.NullString
		if err := rows.Scan(
			&a.ID, &a.Type, &favInt, &a.DeletedAt, &a.FileCreatedAt, &a.CreatedAt,
			&a.LocalDateTime, &a.OwnerID, &width, &height, &editedWidth, &editedHeight, &duration,
			&a.Thumbhash, &a.LivePhotoVideoID, &a.Visibility, &a.SyncSeq,
			&a.StackID, &a.StackPrimaryAssetID, &a.StackCount,
			&a.City, &a.Country,
		); err != nil {
			return nil, fmt.Errorf("scan time bucket asset: %w", err)
		}
		a.IsFavorite = favInt != 0
		if width.Valid {
			v := int(width.Int64)
			a.Width = &v
		}
		if height.Valid {
			v := int(height.Int64)
			a.Height = &v
		}
		if editedWidth.Valid {
			v := int(editedWidth.Int64)
			a.EditedWidth = &v
		}
		if editedHeight.Valid {
			v := int(editedHeight.Int64)
			a.EditedHeight = &v
		}
		if duration.Valid {
			v := duration.String
			a.Duration = &v
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate time bucket assets: %w", err)
	}
	return out, nil
}

func (s *Store) GetAssetStatistics(ctx context.Context, f TimelineFilter) (AssetStats, error) {
	where, args := buildAssetWhere(f)
	query := fmt.Sprintf(`
		SELECT
			COALESCE(SUM(CASE WHEN type = 'IMAGE' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN type = 'VIDEO' THEN 1 ELSE 0 END), 0),
			COUNT(*)
		FROM assets
		WHERE %s
	`, where)

	var stats AssetStats
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&stats.Images, &stats.Videos, &stats.Total); err != nil {
		return AssetStats{}, fmt.Errorf("query asset statistics: %w", err)
	}
	return stats, nil
}
