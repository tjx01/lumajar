package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"time"
)

const (
	MemoryTypeOnThisDay = "on_this_day"
	MemoryTypeBirthday  = "birthday"
)

var ErrInvalidMemoryType = errors.New("invalid memory type")

type MemoryData struct {
	Year       int    `json:"year"`
	PersonID   string `json:"personId,omitempty"`
	PersonName string `json:"personName,omitempty"`
}

type Memory struct {
	ID        string
	OwnerID   string
	Type      string
	MemoryAt  string
	Data      MemoryData
	DataJSON  string
	IsSaved   bool
	SeenAt    string
	ShowAt    string
	HideAt    string
	DeletedAt string
	SyncSeq   int64
	CreatedAt string
	UpdatedAt string
	Assets    []SearchAssetRow
}

type MemoryFilter struct {
	OwnerID    string
	ID         string
	Type       string
	ForDate    *time.Time
	IsSaved    *bool
	IsTrashed  *bool
	IsUpcoming *bool
	Order      string
	Page       int
	Size       int
	Now        time.Time
}

type MemoryCreateInput struct {
	OwnerID  string
	Type     string
	MemoryAt string
	Data     MemoryData
	IsSaved  bool
	SeenAt   string
	ShowAt   string
	HideAt   string
	AssetIDs []string
}

type MemoryUpdate struct {
	IsSaved  *bool
	MemoryAt *string
	SeenAt   *string
}

type MemoryAssetResult struct {
	ID      string
	Success bool
	Error   string
}

type DeletedMemoryRef struct {
	ID      string
	SyncSeq int64
}

type MemoryAssetSyncCursor struct {
	Seq      int64
	MemoryID string
	AssetID  string
}

type MemoryAssetSyncRef struct {
	MemoryID  string
	AssetID   string
	DeletedAt string
	SyncSeq   int64
}

func isValidMemoryType(t string) bool {
	return t == MemoryTypeOnThisDay || t == MemoryTypeBirthday
}

func formatMemoryTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func parseMemoryTimestamp(raw string) (time.Time, bool) {
	t, err := parseFlexTime(raw)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

func decodeMemoryData(raw string) MemoryData {
	var d MemoryData
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &d)
	}
	return d
}

func tombstoneMemoryRefsForAssetConn(ctx context.Context, conn *sql.Conn, assetID, now string) error {
	rows, err := conn.QueryContext(ctx, `
		SELECT memory_id FROM memory_assets
		WHERE asset_id = ? AND deleted_at IS NULL
	`, assetID)
	if err != nil {
		return fmt.Errorf("list memory_assets for purged asset %s: %w", assetID, err)
	}
	var memoryIDs []string
	for rows.Next() {
		var memID string
		if err := rows.Scan(&memID); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan memory_id for purged asset %s: %w", assetID, err)
		}
		memoryIDs = append(memoryIDs, memID)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate memory_assets for purged asset %s: %w", assetID, err)
	}
	_ = rows.Close()

	for _, memID := range memoryIDs {
		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `
			UPDATE memory_assets
			SET deleted_at = ?, sync_seq = ?
			WHERE memory_id = ? AND asset_id = ? AND deleted_at IS NULL
		`, now, seq, memID, assetID); err != nil {
			return fmt.Errorf("tombstone memory_asset (%s, %s): %w", memID, assetID, err)
		}
	}
	return nil
}

// RefreshOnThisDayMemories materializes on_this_day memories for today's calendar month/day
// in the server's local timezone across all prior years. It is idempotent and never overwrites
// user-controlled is_saved, seen_at, or manual deleted_at flags.
func (s *Store) RefreshOnThisDayMemories(ctx context.Context, now time.Time) (int, error) {
	loc := time.Local
	today := now.In(loc)
	todayYear := today.Year()
	todayMonth := today.Month()
	todayDay := today.Day()
	todayStart := time.Date(todayYear, todayMonth, todayDay, 0, 0, 0, 0, loc)
	tomorrowStart := todayStart.AddDate(0, 0, 1)
	showAt := formatMemoryTime(todayStart)
	hideAt := formatMemoryTime(tomorrowStart)
	nowStr := formatMemoryTime(now)

	// Filter in SQL to UTC MM-DD substrings within ±1 day of today (leap-aware) so any timezone offset matches.
	mdSet := make(map[string]struct{}, 4)
	for _, sampleYear := range []int{2024, 2025} {
		d := time.Date(sampleYear, todayMonth, todayDay, 0, 0, 0, 0, time.UTC)
		if d.Month() != todayMonth {
			continue
		}
		for _, delta := range []int{-1, 0, 1} {
			mdSet[d.AddDate(0, 0, delta).Format("01-02")] = struct{}{}
		}
	}
	mdArgs := make([]any, 0, len(mdSet))
	mdPH := make([]string, 0, len(mdSet))
	for md := range mdSet {
		mdPH = append(mdPH, "?")
		mdArgs = append(mdArgs, md)
	}

	rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT owner_id, id, local_date_time
		FROM assets
		WHERE %s AND visibility = 'timeline'
		  AND substr(local_date_time, 6, 5) IN (%s)
		ORDER BY owner_id ASC, id ASC
	`, sqlNotTrashed, strings.Join(mdPH, ",")), mdArgs...)
	if err != nil {
		return 0, fmt.Errorf("query candidate assets for memories: %w", err)
	}
	grouped := make(map[string]map[int][]string)
	for rows.Next() {
		var ownerID, assetID, ldt string
		if err := rows.Scan(&ownerID, &assetID, &ldt); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scan memory candidate asset: %w", err)
		}
		t, ok := parseMemoryTimestamp(ldt)
		if !ok {
			continue
		}
		localT := t.In(loc)
		if localT.Month() != todayMonth || localT.Day() != todayDay || localT.Year() >= todayYear {
			continue
		}
		byYear := grouped[ownerID]
		if byYear == nil {
			byYear = make(map[int][]string)
			grouped[ownerID] = byYear
		}
		y := localT.Year()
		byYear[y] = append(byYear[y], assetID)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("iterate memory candidate assets: %w", err)
	}
	_ = rows.Close()

	if len(grouped) == 0 {
		return 0, nil
	}

	owners := make([]string, 0, len(grouped))
	for ownerID := range grouped {
		owners = append(owners, ownerID)
	}
	sort.Strings(owners)

	type onThisDayKey struct {
		dataYear   int
		localYear  int
		localMonth time.Month
		localDay   int
	}
	type existingOnThisDay struct {
		id        string
		deletedAt string
	}

	created := 0
	err = s.withWriteTx(ctx, func(conn *sql.Conn) error {
		for _, ownerID := range owners {
			memRows, err := conn.QueryContext(ctx, `
				SELECT id, memory_at, data_json, COALESCE(deleted_at, '')
				FROM memories
				WHERE owner_id = ? AND type = ?
				ORDER BY created_at ASC, id ASC
			`, ownerID, MemoryTypeOnThisDay)
			if err != nil {
				return fmt.Errorf("list existing on_this_day memories for %s: %w", ownerID, err)
			}
			existingByKey := make(map[onThisDayKey]existingOnThisDay)
			for memRows.Next() {
				var id, memAtRaw, dataRaw, delAt string
				if err := memRows.Scan(&id, &memAtRaw, &dataRaw, &delAt); err != nil {
					_ = memRows.Close()
					return fmt.Errorf("scan existing on_this_day memory: %w", err)
				}
				t, ok := parseMemoryTimestamp(memAtRaw)
				if !ok {
					continue
				}
				d := decodeMemoryData(dataRaw)
				if d.Year <= 0 {
					continue
				}
				lt := t.In(loc)
				k := onThisDayKey{
					dataYear:   d.Year,
					localYear:  lt.Year(),
					localMonth: lt.Month(),
					localDay:   lt.Day(),
				}
				if _, exists := existingByKey[k]; !exists {
					existingByKey[k] = existingOnThisDay{id: id, deletedAt: delAt}
				}
			}
			if err := memRows.Err(); err != nil {
				_ = memRows.Close()
				return fmt.Errorf("iterate existing on_this_day memories: %w", err)
			}
			_ = memRows.Close()

			byYear := grouped[ownerID]
			years := make([]int, 0, len(byYear))
			for y := range byYear {
				years = append(years, y)
			}
			sort.Sort(sort.Reverse(sort.IntSlice(years)))

			for _, year := range years {
				assetIDs := byYear[year]
				if len(assetIDs) == 0 {
					continue
				}
				memoryAt := formatMemoryTime(time.Date(year, todayMonth, todayDay, 0, 0, 0, 0, loc))
				dataJSON := fmt.Sprintf(`{"year":%d}`, year)

				key := onThisDayKey{
					dataYear:   year,
					localYear:  year,
					localMonth: todayMonth,
					localDay:   todayDay,
				}
				existing, found := existingByKey[key]
				if !found {
					id, err := NewUUIDv4()
					if err != nil {
						return fmt.Errorf("generate memory id: %w", err)
					}
					memSeq, err := nextSyncSeqConn(ctx, conn)
					if err != nil {
						return err
					}
					if _, err := conn.ExecContext(ctx, `
						INSERT INTO memories (
							id, owner_id, type, memory_at, data_json,
							is_saved, seen_at, show_at, hide_at, deleted_at,
							sync_seq, created_at, updated_at
						) VALUES (?, ?, ?, ?, ?, 0, NULL, ?, ?, NULL, ?, ?, ?)
					`, id, ownerID, MemoryTypeOnThisDay, memoryAt, dataJSON, showAt, hideAt, memSeq, nowStr, nowStr); err != nil {
						return fmt.Errorf("insert memory: %w", err)
					}
					for _, assetID := range assetIDs {
						maSeq, err := nextSyncSeqConn(ctx, conn)
						if err != nil {
							return err
						}
						if _, err := conn.ExecContext(ctx, `
							INSERT INTO memory_assets (memory_id, asset_id, deleted_at, sync_seq)
							VALUES (?, ?, NULL, ?)
						`, id, assetID, maSeq); err != nil {
							return fmt.Errorf("insert memory_asset: %w", err)
						}
					}
					created++
					continue
				}
				// Never resurrect or mutate a manually deleted memory.
				if existing.deletedAt != "" {
					continue
				}
				memID := existing.id

				desired := make(map[string]struct{}, len(assetIDs))
				for _, assetID := range assetIDs {
					desired[assetID] = struct{}{}
				}

				existingRows, err := conn.QueryContext(ctx, `
					SELECT asset_id, COALESCE(deleted_at, '') FROM memory_assets WHERE memory_id = ?
				`, memID)
				if err != nil {
					return fmt.Errorf("list existing memory_assets for %s: %w", memID, err)
				}
				existingAll := make(map[string]string)
				for existingRows.Next() {
					var aid, del string
					if err := existingRows.Scan(&aid, &del); err != nil {
						_ = existingRows.Close()
						return fmt.Errorf("scan existing memory_asset: %w", err)
					}
					existingAll[aid] = del
				}
				if err := existingRows.Err(); err != nil {
					_ = existingRows.Close()
					return fmt.Errorf("iterate existing memory_assets: %w", err)
				}
				_ = existingRows.Close()

				// Add only brand-new assets; keep previously removed rows soft-deleted.
				for _, assetID := range assetIDs {
					if _, exists := existingAll[assetID]; exists {
						continue
					}
					maSeq, err := nextSyncSeqConn(ctx, conn)
					if err != nil {
						return err
					}
					if _, err := conn.ExecContext(ctx, `
						INSERT INTO memory_assets (memory_id, asset_id, deleted_at, sync_seq)
						VALUES (?, ?, NULL, ?)
						ON CONFLICT(memory_id, asset_id) DO NOTHING
					`, memID, assetID, maSeq); err != nil {
						return fmt.Errorf("insert new memory_asset: %w", err)
					}
				}

				// Soft-delete active links whose asset is no longer in the active timeline set.
				var toRemove []string
				for aid, del := range existingAll {
					if del != "" {
						continue
					}
					if _, keep := desired[aid]; !keep {
						toRemove = append(toRemove, aid)
					}
				}
				sort.Strings(toRemove)
				for _, aid := range toRemove {
					maSeq, err := nextSyncSeqConn(ctx, conn)
					if err != nil {
						return err
					}
					if _, err := conn.ExecContext(ctx, `
						UPDATE memory_assets SET deleted_at = ?, sync_seq = ?
						WHERE memory_id = ? AND asset_id = ? AND deleted_at IS NULL
					`, nowStr, maSeq, memID, aid); err != nil {
						return fmt.Errorf("soft-delete stale memory_asset: %w", err)
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return created, nil
}

func (s *Store) CreateMemory(ctx context.Context, input MemoryCreateInput) (Memory, error) {
	if !isValidMemoryType(input.Type) {
		return Memory{}, ErrInvalidMemoryType
	}
	id, err := NewUUIDv4()
	if err != nil {
		return Memory{}, fmt.Errorf("generate memory id: %w", err)
	}
	dataBytes, err := json.Marshal(input.Data)
	if err != nil {
		return Memory{}, fmt.Errorf("marshal memory data: %w", err)
	}
	dataJSON := string(dataBytes)
	now := formatMemoryTime(s.nowTime())
	isSavedInt := 0
	if input.IsSaved {
		isSavedInt = 1
	}

	err = s.withWriteTx(ctx, func(conn *sql.Conn) error {
		memSeq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `
			INSERT INTO memories (
				id, owner_id, type, memory_at, data_json,
				is_saved, seen_at, show_at, hide_at, deleted_at,
				sync_seq, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?, ?)
		`, id, input.OwnerID, input.Type, input.MemoryAt, dataJSON,
			isSavedInt, nullIfEmpty(input.SeenAt), nullIfEmpty(input.ShowAt), nullIfEmpty(input.HideAt),
			memSeq, now, now); err != nil {
			if isUniqueConstraintErr(err) {
				return ErrAlreadyExists
			}
			return fmt.Errorf("insert memory: %w", err)
		}
		seen := make(map[string]struct{}, len(input.AssetIDs))
		for _, rawID := range input.AssetIDs {
			aid := strings.TrimSpace(rawID)
			if aid == "" {
				continue
			}
			if _, dup := seen[aid]; dup {
				continue
			}
			seen[aid] = struct{}{}
			var exists int
			err := conn.QueryRowContext(ctx, `
				SELECT 1 FROM assets
				WHERE id = ? AND owner_id = ? AND `+sqlActiveNonLocked, aid, input.OwnerID).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return fmt.Errorf("check asset %s for memory: %w", aid, err)
			}
			maSeq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				INSERT INTO memory_assets (memory_id, asset_id, deleted_at, sync_seq)
				VALUES (?, ?, NULL, ?)
			`, id, aid, maSeq); err != nil {
				return fmt.Errorf("insert memory_asset: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return Memory{}, err
	}
	return s.GetMemory(ctx, id, input.OwnerID)
}

func (s *Store) GetMemory(ctx context.Context, id, ownerID string) (Memory, error) {
	var m Memory
	var isSavedInt int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, owner_id, type, memory_at, data_json, is_saved,
		       COALESCE(seen_at, ''), COALESCE(show_at, ''), COALESCE(hide_at, ''),
		       COALESCE(deleted_at, ''), sync_seq, created_at, updated_at
		FROM memories
		WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
	`, id, ownerID).Scan(
		&m.ID, &m.OwnerID, &m.Type, &m.MemoryAt, &m.DataJSON, &isSavedInt,
		&m.SeenAt, &m.ShowAt, &m.HideAt, &m.DeletedAt, &m.SyncSeq, &m.CreatedAt, &m.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return Memory{}, ErrNotFound
	}
	if err != nil {
		return Memory{}, fmt.Errorf("get memory: %w", err)
	}
	m.IsSaved = isSavedInt != 0
	m.Data = decodeMemoryData(m.DataJSON)
	assetsMap, err := s.loadMemoryAssets(ctx, []string{m.ID}, ownerID)
	if err != nil {
		return Memory{}, err
	}
	m.Assets = assetsMap[m.ID]
	if m.Assets == nil {
		m.Assets = []SearchAssetRow{}
	}
	return m, nil
}

func (s *Store) ListMemories(ctx context.Context, f MemoryFilter) ([]Memory, int, error) {
	conds := []string{"owner_id = ?"}
	args := []any{f.OwnerID}

	if f.ID != "" {
		conds = append(conds, "id = ?")
		args = append(args, f.ID)
	}
	if f.Type != "" {
		conds = append(conds, "type = ?")
		args = append(args, f.Type)
	}
	if f.IsSaved != nil {
		if *f.IsSaved {
			conds = append(conds, "is_saved = 1")
		} else {
			conds = append(conds, "is_saved = 0")
		}
	}
	if f.IsTrashed != nil && *f.IsTrashed {
		conds = append(conds, "deleted_at IS NOT NULL")
	} else {
		conds = append(conds, "deleted_at IS NULL")
	}

	query := `
		SELECT id, owner_id, type, memory_at, data_json, is_saved,
		       COALESCE(seen_at, ''), COALESCE(show_at, ''), COALESCE(hide_at, ''),
		       COALESCE(deleted_at, ''), sync_seq, created_at, updated_at
		FROM memories
		WHERE ` + strings.Join(conds, " AND ") + `
		ORDER BY memory_at DESC, id DESC
	`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list memories: %w", err)
	}
	defer rows.Close()

	var all []Memory
	loc := time.Local
	var dayStart, dayEnd time.Time
	hasFor := f.ForDate != nil
	if hasFor {
		ft := f.ForDate.In(loc)
		dayStart = time.Date(ft.Year(), ft.Month(), ft.Day(), 0, 0, 0, 0, loc)
		dayEnd = dayStart.AddDate(0, 0, 1)
	}
	nowRef := f.Now
	if nowRef.IsZero() {
		nowRef = s.nowTime()
	}

	for rows.Next() {
		var m Memory
		var isSavedInt int
		if err := rows.Scan(
			&m.ID, &m.OwnerID, &m.Type, &m.MemoryAt, &m.DataJSON, &isSavedInt,
			&m.SeenAt, &m.ShowAt, &m.HideAt, &m.DeletedAt, &m.SyncSeq, &m.CreatedAt, &m.UpdatedAt,
		); err != nil {
			return nil, 0, fmt.Errorf("scan memory: %w", err)
		}
		m.IsSaved = isSavedInt != 0
		m.Data = decodeMemoryData(m.DataJSON)

		if hasFor {
			showT, hasShow := parseMemoryTimestamp(m.ShowAt)
			hideT, hasHide := parseMemoryTimestamp(m.HideAt)
			if f.IsUpcoming != nil && *f.IsUpcoming {
				if !hasShow || !showT.After(dayStart) {
					continue
				}
			} else {
				if !hasShow || !hasHide || !showT.Before(dayEnd) || !hideT.After(dayStart) {
					continue
				}
			}
		} else if f.IsUpcoming != nil && *f.IsUpcoming {
			showT, hasShow := parseMemoryTimestamp(m.ShowAt)
			if !hasShow || !showT.After(nowRef) {
				continue
			}
		}
		all = append(all, m)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate memories: %w", err)
	}

	switch strings.ToLower(strings.TrimSpace(f.Order)) {
	case "asc":
		sort.SliceStable(all, func(i, j int) bool {
			ti, oki := parseMemoryTimestamp(all[i].MemoryAt)
			tj, okj := parseMemoryTimestamp(all[j].MemoryAt)
			if oki && okj {
				if !ti.Equal(tj) {
					return ti.Before(tj)
				}
			} else if all[i].MemoryAt != all[j].MemoryAt {
				return all[i].MemoryAt < all[j].MemoryAt
			}
			return all[i].ID < all[j].ID
		})
	case "random":
		rand.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
	default:
		sort.SliceStable(all, func(i, j int) bool {
			ti, oki := parseMemoryTimestamp(all[i].MemoryAt)
			tj, okj := parseMemoryTimestamp(all[j].MemoryAt)
			if oki && okj {
				if !ti.Equal(tj) {
					return ti.After(tj)
				}
			} else if all[i].MemoryAt != all[j].MemoryAt {
				return all[i].MemoryAt > all[j].MemoryAt
			}
			return all[i].ID > all[j].ID
		})
	}

	total := len(all)
	if f.Page <= 0 {
		f.Page = 1
	}
	if f.Size <= 0 {
		f.Size = total
	}
	start := (f.Page - 1) * f.Size
	if start >= total {
		return []Memory{}, total, nil
	}
	end := start + f.Size
	if end > total {
		end = total
	}
	page := all[start:end]

	ids := make([]string, len(page))
	for i := range page {
		ids[i] = page[i].ID
	}
	assetsMap, err := s.loadMemoryAssets(ctx, ids, f.OwnerID)
	if err != nil {
		return nil, 0, err
	}
	for i := range page {
		page[i].Assets = assetsMap[page[i].ID]
		if page[i].Assets == nil {
			page[i].Assets = []SearchAssetRow{}
		}
	}
	return page, total, nil
}

func (s *Store) loadMemoryAssets(ctx context.Context, memoryIDs []string, ownerID string) (map[string][]SearchAssetRow, error) {
	out := make(map[string][]SearchAssetRow, len(memoryIDs))
	if len(memoryIDs) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(memoryIDs))
	args := make([]any, 0, len(memoryIDs)+1)
	args = append(args, ownerID)
	for i, id := range memoryIDs {
		placeholders[i] = "?"
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT ma.memory_id, %s
		FROM memory_assets ma
		JOIN assets a ON a.id = ma.asset_id
		LEFT JOIN asset_exif e ON e.asset_id = a.id
		JOIN users u ON u.id = a.owner_id
		WHERE a.owner_id = ? AND ma.memory_id IN (%s)
		  AND ma.deleted_at IS NULL AND %s
		ORDER BY ma.memory_id ASC, julianday(a.local_date_time) ASC, a.id ASC
	`, searchAssetSelectFields, strings.Join(placeholders, ","), sqlAActiveNonLocked), args...)
	if err != nil {
		return nil, fmt.Errorf("load memory assets: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var memID string
		row, err := scanSearchAssetRow(rows, &memID)
		if err != nil {
			return nil, fmt.Errorf("scan memory asset row: %w", err)
		}
		out[memID] = append(out[memID], row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate memory assets: %w", err)
	}
	return out, nil
}

func (s *Store) UpdateMemory(ctx context.Context, id, ownerID string, upd MemoryUpdate) (Memory, error) {
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var exists int
		err := conn.QueryRowContext(ctx, `
			SELECT 1 FROM memories WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
		`, id, ownerID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("check memory %s: %w", id, err)
		}

		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		var savedArg any
		if upd.IsSaved != nil {
			if *upd.IsSaved {
				savedArg = 1
			} else {
				savedArg = 0
			}
		}
		var memAtArg, seenAtArg any
		if upd.MemoryAt != nil {
			memAtArg = *upd.MemoryAt
		}
		if upd.SeenAt != nil {
			seenAtArg = *upd.SeenAt
		}
		now := formatMemoryTime(s.nowTime())
		if _, err := conn.ExecContext(ctx, `
			UPDATE memories
			SET is_saved = COALESCE(?, is_saved),
			    memory_at = COALESCE(?, memory_at),
			    seen_at = COALESCE(?, seen_at),
			    sync_seq = ?,
			    updated_at = ?
			WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
		`, savedArg, memAtArg, seenAtArg, seq, now, id, ownerID); err != nil {
			if isUniqueConstraintErr(err) {
				return ErrAlreadyExists
			}
			return fmt.Errorf("update memory %s: %w", id, err)
		}
		return nil
	})
	if err != nil {
		return Memory{}, err
	}
	return s.GetMemory(ctx, id, ownerID)
}

func (s *Store) DeleteMemory(ctx context.Context, id, ownerID string) error {
	return s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var exists int
		err := conn.QueryRowContext(ctx, `
			SELECT 1 FROM memories WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
		`, id, ownerID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("check memory %s before delete: %w", id, err)
		}
		seq, err := nextSyncSeqConn(ctx, conn)
		if err != nil {
			return err
		}
		now := formatMemoryTime(s.nowTime())
		if _, err := conn.ExecContext(ctx, `
			UPDATE memories
			SET deleted_at = ?, sync_seq = ?, updated_at = ?
			WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
		`, now, seq, now, id, ownerID); err != nil {
			return fmt.Errorf("delete memory %s: %w", id, err)
		}
		return nil
	})
}

func (s *Store) AddAssetsToMemory(ctx context.Context, memoryID, ownerID string, assetIDs []string) ([]MemoryAssetResult, error) {
	results := make([]MemoryAssetResult, 0, len(assetIDs))
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var exists int
		err := conn.QueryRowContext(ctx, `
			SELECT 1 FROM memories WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
		`, memoryID, ownerID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("check memory %s: %w", memoryID, err)
		}

		seen := make(map[string]struct{}, len(assetIDs))
		for _, rawID := range assetIDs {
			aid := strings.TrimSpace(rawID)
			if aid == "" {
				results = append(results, MemoryAssetResult{ID: rawID, Success: false, Error: "not_found"})
				continue
			}
			if _, dup := seen[aid]; dup {
				results = append(results, MemoryAssetResult{ID: aid, Success: false, Error: "duplicate"})
				continue
			}
			seen[aid] = struct{}{}

			var assetOwner, assetVis string
			err := conn.QueryRowContext(ctx, `
				SELECT owner_id, visibility FROM assets
				WHERE id = ? AND `+sqlActiveVisible, aid).Scan(&assetOwner, &assetVis)
			if errors.Is(err, sql.ErrNoRows) {
				results = append(results, MemoryAssetResult{ID: aid, Success: false, Error: "not_found"})
				continue
			}
			if err != nil {
				return fmt.Errorf("check asset %s: %w", aid, err)
			}
			if assetOwner != ownerID || assetVis == "locked" {
				results = append(results, MemoryAssetResult{ID: aid, Success: false, Error: "no_permission"})
				continue
			}

			var del string
			err = conn.QueryRowContext(ctx, `
				SELECT COALESCE(deleted_at, '') FROM memory_assets WHERE memory_id = ? AND asset_id = ?
			`, memoryID, aid).Scan(&del)
			if err == nil && del == "" {
				results = append(results, MemoryAssetResult{ID: aid, Success: false, Error: "duplicate"})
				continue
			}
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("check memory_asset (%s, %s): %w", memoryID, aid, err)
			}

			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if errors.Is(err, sql.ErrNoRows) {
				_, err = conn.ExecContext(ctx, `
					INSERT INTO memory_assets (memory_id, asset_id, deleted_at, sync_seq)
					VALUES (?, ?, NULL, ?)
				`, memoryID, aid, seq)
			} else {
				_, err = conn.ExecContext(ctx, `
					UPDATE memory_assets SET deleted_at = NULL, sync_seq = ?
					WHERE memory_id = ? AND asset_id = ?
				`, seq, memoryID, aid)
			}
			if err != nil {
				return fmt.Errorf("upsert memory_asset (%s, %s): %w", memoryID, aid, err)
			}
			results = append(results, MemoryAssetResult{ID: aid, Success: true})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

func (s *Store) RemoveAssetsFromMemory(ctx context.Context, memoryID, ownerID string, assetIDs []string) ([]MemoryAssetResult, error) {
	results := make([]MemoryAssetResult, 0, len(assetIDs))
	err := s.withWriteTx(ctx, func(conn *sql.Conn) error {
		var exists int
		err := conn.QueryRowContext(ctx, `
			SELECT 1 FROM memories WHERE id = ? AND owner_id = ? AND deleted_at IS NULL
		`, memoryID, ownerID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("check memory %s: %w", memoryID, err)
		}

		now := formatMemoryTime(s.nowTime())
		for _, rawID := range assetIDs {
			aid := strings.TrimSpace(rawID)
			if aid == "" {
				results = append(results, MemoryAssetResult{ID: rawID, Success: false, Error: "not_found"})
				continue
			}
			var del string
			err := conn.QueryRowContext(ctx, `
				SELECT COALESCE(deleted_at, '') FROM memory_assets WHERE memory_id = ? AND asset_id = ?
			`, memoryID, aid).Scan(&del)
			if errors.Is(err, sql.ErrNoRows) || del != "" {
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("check memory_asset (%s, %s): %w", memoryID, aid, err)
				}
				results = append(results, MemoryAssetResult{ID: aid, Success: false, Error: "not_found"})
				continue
			}
			seq, err := nextSyncSeqConn(ctx, conn)
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `
				UPDATE memory_assets SET deleted_at = ?, sync_seq = ?
				WHERE memory_id = ? AND asset_id = ? AND deleted_at IS NULL
			`, now, seq, memoryID, aid); err != nil {
				return fmt.Errorf("remove memory_asset (%s, %s): %w", memoryID, aid, err)
			}
			results = append(results, MemoryAssetResult{ID: aid, Success: true})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return results, nil
}

func syncMemoryAssetCursorClause(cursor MemoryAssetSyncCursor, limit int) (string, []any) {
	var clause string
	var args []any
	if cursor.MemoryID != "" || cursor.AssetID != "" {
		clause = "AND (ma.sync_seq, ma.memory_id, ma.asset_id) > (?, ?, ?) ORDER BY ma.sync_seq ASC, ma.memory_id ASC, ma.asset_id ASC"
		args = []any{cursor.Seq, cursor.MemoryID, cursor.AssetID}
	} else {
		clause = "AND ma.sync_seq > ? ORDER BY ma.sync_seq ASC, ma.memory_id ASC, ma.asset_id ASC"
		args = []any{cursor.Seq}
	}
	if limit > 0 {
		clause += " LIMIT ?"
		args = append(args, limit)
	}
	return clause, args
}

func (s *Store) ListMemoriesForSync(ctx context.Context, ownerID, typeFilter string, cursor SyncCursor, limit int) ([]Memory, error) {
	clause, cursorArgs := syncIDCursorClause("sync_seq", "id", cursor, limit)
	extra := ""
	args := []any{ownerID}
	if typeFilter != "" {
		extra = "AND type = ? "
		args = append(args, typeFilter)
	}
	args = append(args, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, owner_id, type, memory_at, data_json, is_saved,
		       COALESCE(seen_at, ''), COALESCE(show_at, ''), COALESCE(hide_at, ''),
		       COALESCE(deleted_at, ''), sync_seq, created_at, updated_at
		FROM memories
		WHERE owner_id = ? AND deleted_at IS NULL `+extra+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query memories for sync: %w", err)
	}
	defer rows.Close()

	out := make([]Memory, 0)
	for rows.Next() {
		var m Memory
		var isSavedInt int
		if err := rows.Scan(
			&m.ID, &m.OwnerID, &m.Type, &m.MemoryAt, &m.DataJSON, &isSavedInt,
			&m.SeenAt, &m.ShowAt, &m.HideAt, &m.DeletedAt, &m.SyncSeq, &m.CreatedAt, &m.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan sync memory: %w", err)
		}
		m.IsSaved = isSavedInt != 0
		m.Data = decodeMemoryData(m.DataJSON)
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sync memories: %w", err)
	}
	return out, nil
}

func (s *Store) ListDeletedMemoriesForSync(ctx context.Context, ownerID string, cursor SyncCursor, limit int) ([]DeletedMemoryRef, error) {
	clause, cursorArgs := syncIDCursorClause("sync_seq", "id", cursor, limit)
	args := append([]any{ownerID}, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, sync_seq
		FROM memories
		WHERE owner_id = ? AND deleted_at IS NOT NULL `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query deleted memories for sync: %w", err)
	}
	defer rows.Close()

	out := make([]DeletedMemoryRef, 0)
	for rows.Next() {
		var ref DeletedMemoryRef
		if err := rows.Scan(&ref.ID, &ref.SyncSeq); err != nil {
			return nil, fmt.Errorf("scan deleted sync memory: %w", err)
		}
		out = append(out, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deleted sync memories: %w", err)
	}
	return out, nil
}

func (s *Store) ListMemoryAssetsForSync(ctx context.Context, ownerID, typeFilter string, cursor MemoryAssetSyncCursor, limit int) ([]MemoryAssetSyncRef, error) {
	clause, cursorArgs := syncMemoryAssetCursorClause(cursor, limit)
	extra := ""
	args := []any{ownerID}
	if typeFilter != "" {
		extra = "AND m.type = ? "
		args = append(args, typeFilter)
	}
	args = append(args, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT ma.memory_id, ma.asset_id, COALESCE(ma.deleted_at, ''), ma.sync_seq
		FROM memory_assets ma
		JOIN memories m ON m.id = ma.memory_id
		JOIN assets a ON a.id = ma.asset_id
		WHERE m.owner_id = ? AND m.deleted_at IS NULL
		  AND ma.deleted_at IS NULL AND `+sqlANotTombstone+` `+extra+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query memory_assets for sync: %w", err)
	}
	defer rows.Close()

	out := make([]MemoryAssetSyncRef, 0)
	for rows.Next() {
		var ref MemoryAssetSyncRef
		if err := rows.Scan(&ref.MemoryID, &ref.AssetID, &ref.DeletedAt, &ref.SyncSeq); err != nil {
			return nil, fmt.Errorf("scan sync memory_asset: %w", err)
		}
		out = append(out, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sync memory_assets: %w", err)
	}
	return out, nil
}

func (s *Store) ListDeletedMemoryAssetsForSync(ctx context.Context, ownerID string, cursor MemoryAssetSyncCursor, limit int) ([]MemoryAssetSyncRef, error) {
	clause, cursorArgs := syncMemoryAssetCursorClause(cursor, limit)
	args := append([]any{ownerID}, cursorArgs...)
	rows, err := s.db.QueryContext(ctx, `
		SELECT ma.memory_id, ma.asset_id, COALESCE(ma.deleted_at, ''), ma.sync_seq
		FROM memory_assets ma
		JOIN memories m ON m.id = ma.memory_id
		WHERE m.owner_id = ? AND ma.deleted_at IS NOT NULL `+clause, args...)
	if err != nil {
		return nil, fmt.Errorf("query deleted memory_assets for sync: %w", err)
	}
	defer rows.Close()

	out := make([]MemoryAssetSyncRef, 0)
	for rows.Next() {
		var ref MemoryAssetSyncRef
		if err := rows.Scan(&ref.MemoryID, &ref.AssetID, &ref.DeletedAt, &ref.SyncSeq); err != nil {
			return nil, fmt.Errorf("scan deleted sync memory_asset: %w", err)
		}
		out = append(out, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deleted sync memory_assets: %w", err)
	}
	return out, nil
}
