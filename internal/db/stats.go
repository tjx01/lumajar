package db

import (
	"context"
	"fmt"
	"time"
)

type UsageByUser struct {
	UserID           string `json:"userId"`
	UserName         string `json:"userName"`
	Photos           int64  `json:"photos"`
	Videos           int64  `json:"videos"`
	Usage            int64  `json:"usage"`
	UsagePhotos      int64  `json:"usagePhotos"`
	UsageVideos      int64  `json:"usageVideos"`
	QuotaSizeInBytes *int64 `json:"quotaSizeInBytes"`
}

type ServerStats struct {
	Photos      int64         `json:"photos"`
	Videos      int64         `json:"videos"`
	Usage       int64         `json:"usage"`
	UsagePhotos int64         `json:"usagePhotos"`
	UsageVideos int64         `json:"usageVideos"`
	UsageByUser []UsageByUser `json:"usageByUser"`
}

type CalendarHeatmapPoint struct {
	Date  string `json:"date"`
	Count int64  `json:"count"`
}

// GetServerStatistics aggregates active non-hidden, non-locked media counts and bytes in a single query.
func (s *Store) GetServerStatistics(ctx context.Context) (ServerStats, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			u.id,
			CASE WHEN u.name <> '' THEN u.name ELSE u.email END,
			COALESCE(SUM(CASE WHEN a.type = 'IMAGE' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN a.type = 'VIDEO' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN a.type = 'IMAGE' THEN COALESCE(e.file_size_in_byte, 0) ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN a.type = 'VIDEO' THEN COALESCE(e.file_size_in_byte, 0) ELSE 0 END), 0)
		FROM users u
		LEFT JOIN assets a
			ON a.owner_id = u.id
		   AND `+sqlAActiveNonLocked+`
		LEFT JOIN asset_exif e ON e.asset_id = a.id
		GROUP BY u.id
		ORDER BY u.created_at ASC, u.id ASC
	`)
	if err != nil {
		return ServerStats{}, fmt.Errorf("query server statistics: %w", err)
	}
	defer rows.Close()

	stats := ServerStats{UsageByUser: make([]UsageByUser, 0)}
	for rows.Next() {
		var u UsageByUser
		if err := rows.Scan(&u.UserID, &u.UserName, &u.Photos, &u.Videos, &u.UsagePhotos, &u.UsageVideos); err != nil {
			return ServerStats{}, fmt.Errorf("scan server statistics: %w", err)
		}
		u.Usage = u.UsagePhotos + u.UsageVideos
		stats.Photos += u.Photos
		stats.Videos += u.Videos
		stats.UsagePhotos += u.UsagePhotos
		stats.UsageVideos += u.UsageVideos
		stats.Usage += u.Usage
		stats.UsageByUser = append(stats.UsageByUser, u)
	}
	if err := rows.Err(); err != nil {
		return ServerStats{}, fmt.Errorf("iterate server statistics: %w", err)
	}
	return stats, nil
}

func (s *Store) GetCalendarHeatmap(ctx context.Context, ownerID, fromDate, toDate, heatmapType string) ([]CalendarHeatmapPoint, int64, error) {
	col := "a.created_at"
	if heatmapType == "Taken" {
		col = "a.local_date_time"
	}
	toExclusive := toDate + "\uffff"
	if t, err := time.Parse("2006-01-02", toDate); err == nil {
		toExclusive = t.AddDate(0, 0, 1).Format("2006-01-02")
	}
	query := fmt.Sprintf(`
		SELECT substr(%s, 1, 10) AS d, COUNT(*)
		FROM assets a
		WHERE a.owner_id = ?
		  AND %s
		  AND %s >= ?
		  AND %s < ?
		GROUP BY d
		ORDER BY d ASC
	`, col, sqlAActiveNonLocked, col, col)

	rows, err := s.db.QueryContext(ctx, query, ownerID, fromDate, toExclusive)
	if err != nil {
		return nil, 0, fmt.Errorf("query calendar heatmap: %w", err)
	}
	defer rows.Close()

	series := make([]CalendarHeatmapPoint, 0)
	var total int64
	for rows.Next() {
		var p CalendarHeatmapPoint
		if err := rows.Scan(&p.Date, &p.Count); err != nil {
			return nil, 0, fmt.Errorf("scan calendar heatmap: %w", err)
		}
		series = append(series, p)
		total += p.Count
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate calendar heatmap: %w", err)
	}
	return series, total, nil
}
