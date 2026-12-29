package db

import (
	"context"
	"database/sql"
	"fmt"
)

type GeocodeCandidate struct {
	AssetID string
	OwnerID string
	Lat     float64
	Lon     float64
}

type GeocodeUpdate struct {
	AssetID string
	OwnerID string
	City    string
	State   string
	Country string
}

type ExploreCityRow struct {
	City  string
	Count int
	Cover SearchAssetRow
}

const pendingGeocodeWhere = `
	` + sqlANotTrashed + `
	AND e.latitude IS NOT NULL
	AND e.longitude IS NOT NULL
	AND e.latitude >= -90 AND e.latitude <= 90
	AND e.longitude >= -180 AND e.longitude <= 180
	AND NOT (e.latitude = 0 AND e.longitude = 0)
	AND COALESCE(e.city, '') = ''
	AND COALESCE(e.state, '') = ''
	AND COALESCE(e.country, '') = ''
`

// CountPendingGeocode counts non-deleted assets with valid GPS coordinates missing place names.
func (s *Store) CountPendingGeocode(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM assets a
		JOIN asset_exif e ON e.asset_id = a.id
		WHERE `+pendingGeocodeWhere).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count pending geocode: %w", err)
	}
	return count, nil
}

// ListPendingGeocodeBatch fetches up to limit pending geocode candidates ordered by asset_id.
func (s *Store) ListPendingGeocodeBatch(ctx context.Context, afterAssetID string, limit int) ([]GeocodeCandidate, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, a.owner_id, e.latitude, e.longitude
		FROM assets a
		JOIN asset_exif e ON e.asset_id = a.id
		WHERE a.id > ? AND `+pendingGeocodeWhere+`
		ORDER BY a.id ASC
		LIMIT ?
	`, afterAssetID, limit)
	if err != nil {
		return nil, fmt.Errorf("list pending geocode batch: %w", err)
	}
	defer rows.Close()

	out := make([]GeocodeCandidate, 0)
	for rows.Next() {
		var c GeocodeCandidate
		if err := rows.Scan(&c.AssetID, &c.OwnerID, &c.Lat, &c.Lon); err != nil {
			return nil, fmt.Errorf("scan geocode candidate: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate geocode candidates: %w", err)
	}
	return out, nil
}

// ApplyGeocodeUpdates writes resolved place names into rows that are still empty and bumps
// assets.sync_seq so Sync v2 delivers updated AssetExifV1 records. Returns updated asset IDs per owner.
func (s *Store) ApplyGeocodeUpdates(ctx context.Context, updates []GeocodeUpdate) (map[string][]string, error) {
	updated := make(map[string][]string)
	if len(updates) == 0 {
		return updated, nil
	}
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		now := s.nowTime().Format("2006-01-02T15:04:05.999999999Z07:00")
		for _, u := range updates {
			if u.City == "" && u.State == "" && u.Country == "" {
				continue
			}
			res, err := conn.ExecContext(ctx, `
				UPDATE asset_exif
				SET city = ?, state = ?, country = ?
				WHERE asset_id = ?
				  AND COALESCE(city, '') = ''
				  AND COALESCE(state, '') = ''
				  AND COALESCE(country, '') = ''
				  AND EXISTS (SELECT 1 FROM assets a WHERE a.id = asset_exif.asset_id AND `+sqlANotTrashed+`)
			`, u.City, u.State, u.Country, u.AssetID)
			if err != nil {
				return fmt.Errorf("update asset_exif geo for %s: %w", u.AssetID, err)
			}
			n, _ := res.RowsAffected()
			if n == 0 {
				continue
			}
			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				UPDATE assets SET sync_seq = ?, updated_at = ?
				WHERE id = ? AND `+sqlNotTrashed, seq, now, u.AssetID); err != nil {
				return fmt.Errorf("bump sync_seq for geocoded asset %s: %w", u.AssetID, err)
			}
			updated[u.OwnerID] = append(updated[u.OwnerID], u.AssetID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// ListCityCoverAssets returns the newest active visible asset for each distinct non-empty city.
func (s *Store) ListCityCoverAssets(ctx context.Context, ownerID string, includeLocked bool) ([]SearchAssetRow, error) {
	visCond := sqlAActiveNonLocked
	if includeLocked {
		visCond = sqlAActiveVisible
	}
	query := fmt.Sprintf(`
		WITH ranked AS (
			SELECT a.id,
			       ROW_NUMBER() OVER (PARTITION BY LOWER(e.city) ORDER BY julianday(a.local_date_time) DESC, a.id DESC) AS rn
			FROM assets a
			JOIN asset_exif e ON e.asset_id = a.id
			WHERE a.owner_id = ?
			  AND %s
			  AND e.city IS NOT NULL
			  AND e.city <> ''
		)
		%s
		FROM ranked r
		JOIN assets a ON a.id = r.id
		LEFT JOIN asset_exif e ON e.asset_id = a.id
		JOIN users u ON u.id = a.owner_id
		WHERE r.rn = 1
		ORDER BY julianday(a.local_date_time) DESC, a.id DESC
	`, visCond, searchAssetJoinSelectCols)

	rows, err := s.db.QueryContext(ctx, query, ownerID)
	if err != nil {
		return nil, fmt.Errorf("list city cover assets: %w", err)
	}
	defer rows.Close()
	return scanSearchAssetRows(rows)
}

// ListExploreCities returns up to limit top cities by active asset count along with each city's newest cover asset.
func (s *Store) ListExploreCities(ctx context.Context, ownerID string, includeLocked bool, limit int) ([]ExploreCityRow, error) {
	if limit <= 0 {
		limit = 12
	}
	visCond := sqlAActiveNonLocked
	if includeLocked {
		visCond = sqlAActiveVisible
	}
	query := fmt.Sprintf(`
		WITH city_ranked AS (
			SELECT a.id,
			       MAX(e.city) OVER (PARTITION BY LOWER(e.city)) AS city_name,
			       COUNT(*) OVER (PARTITION BY LOWER(e.city)) AS cnt,
			       ROW_NUMBER() OVER (PARTITION BY LOWER(e.city) ORDER BY julianday(a.local_date_time) DESC, a.id DESC) AS rn
			FROM assets a
			JOIN asset_exif e ON e.asset_id = a.id
			WHERE a.owner_id = ?
			  AND %s
			  AND e.city IS NOT NULL
			  AND e.city <> ''
		)
		SELECT r.city_name, r.cnt, %s
		FROM city_ranked r
		JOIN assets a ON a.id = r.id
		LEFT JOIN asset_exif e ON e.asset_id = a.id
		JOIN users u ON u.id = a.owner_id
		WHERE r.rn = 1
		ORDER BY r.cnt DESC, r.city_name COLLATE NOCASE ASC
		LIMIT ?
	`, visCond, searchAssetSelectFields)

	rows, err := s.db.QueryContext(ctx, query, ownerID, limit)
	if err != nil {
		return nil, fmt.Errorf("list explore cities: %w", err)
	}
	defer rows.Close()

	out := make([]ExploreCityRow, 0, limit)
	for rows.Next() {
		var item ExploreCityRow
		cov, err := scanSearchAssetRow(rows, &item.City, &item.Count)
		if err != nil {
			return nil, fmt.Errorf("scan explore city row: %w", err)
		}
		item.Cover = cov
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate explore cities: %w", err)
	}
	return out, nil
}
