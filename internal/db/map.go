package db

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"time"
)

type MapMarkerFilter struct {
	OwnerID           string
	IsArchived        bool
	IsFavorite        *bool
	FileCreatedAfter  *time.Time
	FileCreatedBefore *time.Time
}

type MapMarker struct {
	ID            string
	Lat           float64
	Lon           float64
	City          string
	State         string
	Country       string
	FileCreatedAt string
	createdTime   time.Time
	hasTime       bool
}

func (s *Store) ListMapMarkers(ctx context.Context, f MapMarkerFilter) ([]MapMarker, error) {
	visibility := "timeline"
	if f.IsArchived {
		visibility = "archive"
	}
	query := `
		SELECT a.id, e.latitude, e.longitude, COALESCE(e.city, ''), COALESCE(e.state, ''), COALESCE(e.country, ''), a.file_created_at
		FROM assets a
		JOIN asset_exif e ON e.asset_id = a.id
		WHERE a.owner_id = ?
		  AND `+sqlAActiveNonLocked+`
		  AND a.visibility = ?
		  AND e.latitude IS NOT NULL
		  AND e.longitude IS NOT NULL
	`
	args := []any{f.OwnerID, visibility}
	if f.IsFavorite != nil {
		if *f.IsFavorite {
			query += ` AND a.is_favorite = 1`
		} else {
			query += ` AND a.is_favorite = 0`
		}
	}
	query += ` ORDER BY a.file_created_at DESC, a.id DESC`

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query map markers: %w", err)
	}
	defer rows.Close()
	return scanMapMarkers(rows, f.FileCreatedAfter, f.FileCreatedBefore)
}

func (s *Store) ListAlbumMapMarkers(ctx context.Context, albumID, ownerID string) ([]MapMarker, error) {
	query := `
		SELECT a.id, e.latitude, e.longitude, COALESCE(e.city, ''), COALESCE(e.state, ''), COALESCE(e.country, ''), a.file_created_at
		FROM album_assets aa
		JOIN assets a ON a.id = aa.asset_id
		JOIN asset_exif e ON e.asset_id = a.id
		WHERE aa.album_id = ?
		  AND aa.deleted_at IS NULL
		  AND a.owner_id = ?
		  AND `+sqlAActiveNonLocked+`
		  AND e.latitude IS NOT NULL
		  AND e.longitude IS NOT NULL
		ORDER BY a.file_created_at DESC, a.id DESC
	`
	rows, err := s.db.QueryContext(ctx, query, albumID, ownerID)
	if err != nil {
		return nil, fmt.Errorf("query album map markers: %w", err)
	}
	defer rows.Close()
	return scanMapMarkers(rows, nil, nil)
}

func scanMapMarkers(rows *sql.Rows, after, before *time.Time) ([]MapMarker, error) {
	markers := make([]MapMarker, 0)
	for rows.Next() {
		var m MapMarker
		if err := rows.Scan(&m.ID, &m.Lat, &m.Lon, &m.City, &m.State, &m.Country, &m.FileCreatedAt); err != nil {
			return nil, fmt.Errorf("scan map marker: %w", err)
		}
		if math.IsNaN(m.Lat) || math.IsInf(m.Lat, 0) || m.Lat < -90 || m.Lat > 90 {
			continue
		}
		if math.IsNaN(m.Lon) || math.IsInf(m.Lon, 0) || m.Lon < -180 || m.Lon > 180 {
			continue
		}
		if t, err := parseFlexTime(m.FileCreatedAt); err == nil {
			m.createdTime = t.UTC()
			m.hasTime = true
		}
		// Compare timestamps in Go because RFC3339Nano omits trailing zeros and offsets vary.
		if after != nil {
			if !m.hasTime || m.createdTime.Before(*after) {
				continue
			}
		}
		if before != nil {
			if !m.hasTime || m.createdTime.After(*before) {
				continue
			}
		}
		markers = append(markers, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate map markers: %w", err)
	}

	sort.Slice(markers, func(i, j int) bool {
		if markers[i].hasTime && markers[j].hasTime && !markers[i].createdTime.Equal(markers[j].createdTime) {
			return markers[i].createdTime.After(markers[j].createdTime)
		}
		if markers[i].FileCreatedAt != markers[j].FileCreatedAt {
			return markers[i].FileCreatedAt > markers[j].FileCreatedAt
		}
		return markers[i].ID > markers[j].ID
	})
	return markers, nil
}
