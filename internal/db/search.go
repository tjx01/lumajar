package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

type SearchStringFilter struct {
	Eq         *string
	EqNull     bool
	Ne         *string
	NeNull     bool
	In         []string
	NotIn      []string
	Like       *string
	NotLike    *string
	StartsWith *string
	EndsWith   *string
	Contains   *string
}

type SearchDateFilter struct {
	Eq     *string
	EqNull bool
	Ne     *string
	NeNull bool
	Gt     *string
	Gte    *string
	Lt     *string
	Lte    *string
}

type SearchIDsFilter struct {
	All  []string
	Any  []string
	None []string
}

type SearchParams struct {
	OwnerID          string
	WithDeleted      bool
	WithStacked      bool
	OriginalFileName *SearchStringFilter
	Description      *SearchStringFilter
	TakenAt          *SearchDateFilter
	CreatedAt        *SearchDateFilter
	UpdatedAt        *SearchDateFilter
	TrashedAt        *SearchDateFilter
	Type             *SearchStringFilter
	Visibility       *SearchStringFilter
	IncludeLocked    bool
	IsFavorite       *bool
	IsMotion         *bool
	IsNotInAlbum     *bool
	AlbumIDs         []string
	TagIDs           *SearchIDsFilter
	HasTags          *bool
	MinFileSize      *int64
	Make             *SearchStringFilter
	Model            *SearchStringFilter
	LensModel        *SearchStringFilter
	City             *SearchStringFilter
	State            *SearchStringFilter
	Country          *SearchStringFilter
	OrderField       string
	OrderDir         string
	Page             int
	Size             int
}

type SearchAssetRow struct {
	Asset Asset
	Exif  AssetExif
	Owner User
}

func escapeLikePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func appendStringFilter(conds *[]string, args *[]any, expr string, f *SearchStringFilter, caseInsensitive bool) {
	if f == nil {
		return
	}
	cmpExpr := expr
	if caseInsensitive {
		cmpExpr = "LOWER(" + expr + ")"
	}
	normVal := func(s string) string {
		if caseInsensitive {
			return strings.ToLower(s)
		}
		return s
	}

	if f.EqNull {
		*conds = append(*conds, "("+expr+" IS NULL OR "+expr+" = '')")
	} else if f.Eq != nil {
		*conds = append(*conds, cmpExpr+" = ?")
		*args = append(*args, normVal(*f.Eq))
	}

	if f.NeNull {
		*conds = append(*conds, "("+expr+" IS NOT NULL AND "+expr+" <> '')")
	} else if f.Ne != nil {
		*conds = append(*conds, "("+expr+" IS NULL OR "+cmpExpr+" <> ?)")
		*args = append(*args, normVal(*f.Ne))
	}

	if len(f.In) > 0 {
		ph := make([]string, len(f.In))
		for i, v := range f.In {
			ph[i] = "?"
			*args = append(*args, normVal(v))
		}
		*conds = append(*conds, cmpExpr+" IN ("+strings.Join(ph, ",")+")")
	}
	if len(f.NotIn) > 0 {
		ph := make([]string, len(f.NotIn))
		for i, v := range f.NotIn {
			ph[i] = "?"
			*args = append(*args, normVal(v))
		}
		*conds = append(*conds, "("+expr+" IS NULL OR "+cmpExpr+" NOT IN ("+strings.Join(ph, ",")+"))")
	}
	if f.Contains != nil && *f.Contains != "" {
		*conds = append(*conds, `LOWER(`+expr+`) LIKE LOWER(?) ESCAPE '\'`)
		*args = append(*args, "%"+escapeLikePattern(*f.Contains)+"%")
	}
	if f.Like != nil && *f.Like != "" {
		*conds = append(*conds, `LOWER(`+expr+`) LIKE LOWER(?) ESCAPE '\'`)
		*args = append(*args, *f.Like)
	}
	if f.NotLike != nil && *f.NotLike != "" {
		*conds = append(*conds, `(`+expr+` IS NULL OR LOWER(`+expr+`) NOT LIKE LOWER(?) ESCAPE '\')`)
		*args = append(*args, *f.NotLike)
	}
	if f.StartsWith != nil && *f.StartsWith != "" {
		*conds = append(*conds, `LOWER(`+expr+`) LIKE LOWER(?) ESCAPE '\'`)
		*args = append(*args, escapeLikePattern(*f.StartsWith)+"%")
	}
	if f.EndsWith != nil && *f.EndsWith != "" {
		*conds = append(*conds, `LOWER(`+expr+`) LIKE LOWER(?) ESCAPE '\'`)
		*args = append(*args, "%"+escapeLikePattern(*f.EndsWith))
	}
}

func appendDateFilter(conds *[]string, args *[]any, col string, f *SearchDateFilter) {
	if f == nil {
		return
	}
	// Use julianday() so RFC3339 timestamps with different offsets or fractional seconds compare accurately.
	jd := "julianday(" + col + ")"
	if f.EqNull {
		*conds = append(*conds, col+" IS NULL")
	} else if f.Eq != nil {
		*conds = append(*conds, col+" IS NOT NULL AND "+jd+" = julianday(?)")
		*args = append(*args, *f.Eq)
	}
	if f.NeNull {
		*conds = append(*conds, col+" IS NOT NULL")
	} else if f.Ne != nil {
		*conds = append(*conds, "("+col+" IS NULL OR "+jd+" <> julianday(?))")
		*args = append(*args, *f.Ne)
	}
	if f.Gt != nil {
		*conds = append(*conds, col+" IS NOT NULL AND "+jd+" > julianday(?)")
		*args = append(*args, *f.Gt)
	}
	if f.Gte != nil {
		*conds = append(*conds, col+" IS NOT NULL AND "+jd+" >= julianday(?)")
		*args = append(*args, *f.Gte)
	}
	if f.Lt != nil {
		*conds = append(*conds, col+" IS NOT NULL AND "+jd+" < julianday(?)")
		*args = append(*args, *f.Lt)
	}
	if f.Lte != nil {
		*conds = append(*conds, col+" IS NOT NULL AND "+jd+" <= julianday(?)")
		*args = append(*args, *f.Lte)
	}
}

func appendEpochMSFilter(conds *[]string, args *[]any, col, fallbackCol string, f *SearchDateFilter) {
	if f == nil {
		return
	}
	if f.EqNull {
		*conds = append(*conds, fallbackCol+" IS NULL")
	} else if f.Eq != nil {
		if t, err := parseFlexTime(*f.Eq); err == nil {
			*conds = append(*conds, col+" IS NOT NULL AND "+col+" = ?")
			*args = append(*args, t.UTC().UnixMilli())
		} else {
			*conds = append(*conds, fallbackCol+" IS NOT NULL AND julianday("+fallbackCol+") = julianday(?)")
			*args = append(*args, *f.Eq)
		}
	}
	if f.NeNull {
		*conds = append(*conds, fallbackCol+" IS NOT NULL")
	} else if f.Ne != nil {
		if t, err := parseFlexTime(*f.Ne); err == nil {
			*conds = append(*conds, "("+col+" IS NULL OR "+col+" <> ?)")
			*args = append(*args, t.UTC().UnixMilli())
		} else {
			*conds = append(*conds, "("+fallbackCol+" IS NULL OR julianday("+fallbackCol+") <> julianday(?))")
			*args = append(*args, *f.Ne)
		}
	}
	for _, op := range []struct {
		sym string
		val *string
	}{
		{">", f.Gt},
		{">=", f.Gte},
		{"<", f.Lt},
		{"<=", f.Lte},
	} {
		if op.val == nil {
			continue
		}
		if t, err := parseFlexTime(*op.val); err == nil {
			*conds = append(*conds, col+" IS NOT NULL AND "+col+" "+op.sym+" ?")
			*args = append(*args, t.UTC().UnixMilli())
		} else {
			*conds = append(*conds, fallbackCol+" IS NOT NULL AND julianday("+fallbackCol+") "+op.sym+" julianday(?)")
			*args = append(*args, *op.val)
		}
	}
}

func buildSearchWhere(p SearchParams) ([]string, []any) {
	// Never return Tombstones (original_path = '') or hidden Live Photo companions even when withDeleted=true or filter.trashedAt is set.
	conds := []string{"a.owner_id = ?", sqlANotTombstone, "a.visibility <> 'hidden'"}
	if !p.IncludeLocked {
		conds = append(conds, "a.visibility <> 'locked'")
	}
	args := []any{p.OwnerID}

	if p.TrashedAt != nil {
		appendDateFilter(&conds, &args, "a.deleted_at", p.TrashedAt)
	} else if !p.WithDeleted {
		conds = append(conds, "a.deleted_at IS NULL")
	}
	if !p.WithStacked {
		conds = append(conds, `(a.stack_id IS NULL OR a.stack_id = '' OR EXISTS (SELECT 1 FROM stacks st WHERE st.id = a.stack_id AND st.deleted_at IS NULL AND st.primary_asset_id = a.id))`)
	}

	appendStringFilter(&conds, &args, "a.original_file_name", p.OriginalFileName, false)
	appendStringFilter(&conds, &args, "e.description", p.Description, false)
	appendEpochMSFilter(&conds, &args, "a.local_date_epoch_ms", "a.local_date_time", p.TakenAt)
	appendDateFilter(&conds, &args, "a.created_at", p.CreatedAt)
	appendDateFilter(&conds, &args, "a.updated_at", p.UpdatedAt)
	appendStringFilter(&conds, &args, "a.type", p.Type, false)
	appendStringFilter(&conds, &args, "a.visibility", p.Visibility, false)
	if p.IsFavorite != nil {
		fav := 0
		if *p.IsFavorite {
			fav = 1
		}
		conds = append(conds, "a.is_favorite = ?")
		args = append(args, fav)
	}
	if p.IsMotion != nil {
		if *p.IsMotion {
			conds = append(conds, "(a.live_photo_video_id IS NOT NULL AND a.live_photo_video_id <> '')")
		} else {
			conds = append(conds, "(a.live_photo_video_id IS NULL OR a.live_photo_video_id = '')")
		}
	}
	if p.IsNotInAlbum != nil {
		args = append(args, p.OwnerID)
		existsSQL := "EXISTS (SELECT 1 FROM album_assets aa JOIN albums al ON al.id = aa.album_id AND al.deleted_at IS NULL AND al.owner_id = ? WHERE aa.asset_id = a.id AND aa.deleted_at IS NULL)"
		if *p.IsNotInAlbum {
			conds = append(conds, "NOT "+existsSQL)
		} else {
			conds = append(conds, existsSQL)
		}
	}
	if albumIDs := dedupeTrimmedIDs(p.AlbumIDs); len(albumIDs) > 0 {
		ph := make([]string, len(albumIDs))
		args = append(args, p.OwnerID)
		for i, aid := range albumIDs {
			ph[i] = "?"
			args = append(args, aid)
		}
		conds = append(conds, fmt.Sprintf(
			"EXISTS (SELECT 1 FROM album_assets aa JOIN albums al ON al.id = aa.album_id AND al.deleted_at IS NULL AND al.owner_id = ? WHERE aa.asset_id = a.id AND aa.deleted_at IS NULL AND aa.album_id IN (%s))",
			strings.Join(ph, ","),
		))
	}
	if p.MinFileSize != nil {
		conds = append(conds, "COALESCE(e.file_size_in_byte, 0) >= ?")
		args = append(args, *p.MinFileSize)
	}
	if p.TagIDs != nil {
		if all := dedupeTrimmedIDs(p.TagIDs.All); len(all) > 0 {
			ph := make([]string, len(all))
			args = append(args, p.OwnerID)
			for i, tid := range all {
				ph[i] = "?"
				args = append(args, tid)
			}
			conds = append(conds, fmt.Sprintf(
				"(SELECT COUNT(DISTINCT ta.tag_id) FROM tag_assets ta JOIN tags t ON t.id = ta.tag_id AND t.user_id = ? WHERE ta.asset_id = a.id AND ta.tag_id IN (%s)) = %d",
				strings.Join(ph, ","), len(all),
			))
		}
		if anyIDs := dedupeTrimmedIDs(p.TagIDs.Any); len(anyIDs) > 0 {
			ph := make([]string, len(anyIDs))
			args = append(args, p.OwnerID)
			for i, tid := range anyIDs {
				ph[i] = "?"
				args = append(args, tid)
			}
			conds = append(conds, fmt.Sprintf(
				"EXISTS (SELECT 1 FROM tag_assets ta JOIN tags t ON t.id = ta.tag_id AND t.user_id = ? WHERE ta.asset_id = a.id AND ta.tag_id IN (%s))",
				strings.Join(ph, ","),
			))
		}
		if noneIDs := dedupeTrimmedIDs(p.TagIDs.None); len(noneIDs) > 0 {
			ph := make([]string, len(noneIDs))
			args = append(args, p.OwnerID)
			for i, tid := range noneIDs {
				ph[i] = "?"
				args = append(args, tid)
			}
			conds = append(conds, fmt.Sprintf(
				"NOT EXISTS (SELECT 1 FROM tag_assets ta JOIN tags t ON t.id = ta.tag_id AND t.user_id = ? WHERE ta.asset_id = a.id AND ta.tag_id IN (%s))",
				strings.Join(ph, ","),
			))
		}
	}
	if p.HasTags != nil {
		if *p.HasTags {
			conds = append(conds, "EXISTS (SELECT 1 FROM tag_assets ta JOIN tags t ON t.id = ta.tag_id AND t.user_id = a.owner_id WHERE ta.asset_id = a.id)")
		} else {
			conds = append(conds, "NOT EXISTS (SELECT 1 FROM tag_assets ta JOIN tags t ON t.id = ta.tag_id AND t.user_id = a.owner_id WHERE ta.asset_id = a.id)")
		}
	}
	appendStringFilter(&conds, &args, "e.make", p.Make, false)
	appendStringFilter(&conds, &args, "e.model", p.Model, false)
	appendStringFilter(&conds, &args, "e.lens_model", p.LensModel, false)
	appendStringFilter(&conds, &args, "e.city", p.City, true)
	appendStringFilter(&conds, &args, "e.state", p.State, true)
	appendStringFilter(&conds, &args, "e.country", p.Country, true)

	return conds, args
}

const searchAssetSelectFields = `
	a.id, a.owner_id, a.type, a.external_library, a.original_path, a.original_file_name, a.checksum,
	COALESCE(a.thumb_path, ''), COALESCE(a.preview_path, ''),
	COALESCE(a.edited_thumb_path, ''), COALESCE(a.edited_preview_path, ''), a.edited_width, a.edited_height,
	COALESCE(a.thumbhash, ''),
	COALESCE(a.live_photo_video_id, ''), COALESCE(a.stack_id, ''), a.file_created_at, a.file_modified_at, a.local_date_time,
	a.width, a.height, a.duration, a.is_favorite, a.visibility, COALESCE(a.deleted_at, ''),
	a.sync_seq, a.created_at, a.updated_at,
	e.file_size_in_byte, e.make, e.model, e.lens_model, e.date_time_original, e.time_zone,
	e.latitude, e.longitude, e.orientation, e.fps, e.iso, e.f_number, e.exposure_time, e.focal_length,
	e.description, e.city, e.state, e.country,
	u.id, u.email, u.name, u.is_admin, u.avatar_color, u.profile_image_path, u.profile_changed_at, u.created_at, u.updated_at
`

const searchAssetJoinSelectCols = "SELECT " + searchAssetSelectFields

const searchAssetSelectCols = searchAssetJoinSelectCols + `
		FROM assets a
		LEFT JOIN asset_exif e ON e.asset_id = a.id
		JOIN users u ON u.id = a.owner_id
`

func scanSearchAssetRow(scanner interface{ Scan(...any) error }, prefix ...any) (SearchAssetRow, error) {
	var row SearchAssetRow
	var favInt, adminInt int
	var fileSize, width, height, editedWidth, editedHeight, iso sql.NullInt64
	var duration, makeS, modelS, lensS, dtoS, tzS, orientS, expS, descS, cityS, stateS, countryS sql.NullString
	var lat, lon, fps, fNum, focal sql.NullFloat64

	dest := make([]any, 0, len(prefix)+55)
	dest = append(dest, prefix...)
	dest = append(dest,
		&row.Asset.ID, &row.Asset.OwnerID, &row.Asset.Type, &row.Asset.ExternalLibrary, &row.Asset.OriginalPath, &row.Asset.OriginalFileName, &row.Asset.Checksum,
		&row.Asset.ThumbPath, &row.Asset.PreviewPath,
		&row.Asset.EditedThumbPath, &row.Asset.EditedPreviewPath, &editedWidth, &editedHeight,
		&row.Asset.Thumbhash,
		&row.Asset.LivePhotoVideoID, &row.Asset.StackID, &row.Asset.FileCreatedAt, &row.Asset.FileModifiedAt, &row.Asset.LocalDateTime,
		&width, &height, &duration, &favInt, &row.Asset.Visibility, &row.Asset.DeletedAt,
		&row.Asset.SyncSeq, &row.Asset.CreatedAt, &row.Asset.UpdatedAt,
		&fileSize, &makeS, &modelS, &lensS, &dtoS, &tzS,
		&lat, &lon, &orientS, &fps, &iso, &fNum, &expS, &focal,
		&descS, &cityS, &stateS, &countryS,
		&row.Owner.ID, &row.Owner.Email, &row.Owner.Name, &adminInt, &row.Owner.AvatarColor, &row.Owner.ProfileImagePath, &row.Owner.ProfileChangedAt, &row.Owner.CreatedAt, &row.Owner.UpdatedAt,
	)
	if err := scanner.Scan(dest...); err != nil {
		return SearchAssetRow{}, err
	}
	row.Asset.IsFavorite = favInt != 0
	if width.Valid {
		v := int(width.Int64)
		row.Asset.Width = &v
	}
	if height.Valid {
		v := int(height.Int64)
		row.Asset.Height = &v
	}
	if editedWidth.Valid {
		v := int(editedWidth.Int64)
		row.Asset.EditedWidth = &v
	}
	if editedHeight.Valid {
		v := int(editedHeight.Int64)
		row.Asset.EditedHeight = &v
	}
	if duration.Valid {
		v := duration.String
		row.Asset.Duration = &v
	}
	row.Exif.AssetID = row.Asset.ID
	if fileSize.Valid {
		v := fileSize.Int64
		row.Exif.FileSizeInByte = &v
	}
	row.Exif.Make = makeS.String
	row.Exif.Model = modelS.String
	row.Exif.LensModel = lensS.String
	row.Exif.DateTimeOriginal = dtoS.String
	row.Exif.TimeZone = tzS.String
	if lat.Valid {
		v := lat.Float64
		row.Exif.Latitude = &v
	}
	if lon.Valid {
		v := lon.Float64
		row.Exif.Longitude = &v
	}
	row.Exif.Orientation = orientS.String
	if fps.Valid {
		v := fps.Float64
		row.Exif.FPS = &v
	}
	if iso.Valid {
		v := int(iso.Int64)
		row.Exif.ISO = &v
	}
	if fNum.Valid {
		v := fNum.Float64
		row.Exif.FNumber = &v
	}
	row.Exif.ExposureTime = expS.String
	if focal.Valid {
		v := focal.Float64
		row.Exif.FocalLength = &v
	}
	row.Exif.Description = descS.String
	row.Exif.City = cityS.String
	row.Exif.State = stateS.String
	row.Exif.Country = countryS.String
	row.Owner.IsAdmin = adminInt != 0
	return row, nil
}

func scanSearchAssetRows(rows *sql.Rows) ([]SearchAssetRow, error) {
	out := make([]SearchAssetRow, 0)
	for rows.Next() {
		row, err := scanSearchAssetRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan search asset row: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate search asset rows: %w", err)
	}
	return out, nil
}

func (s *Store) SearchAssets(ctx context.Context, p SearchParams) ([]SearchAssetRow, bool, error) {
	page := p.Page
	if page < 1 {
		page = 1
	}
	size := p.Size
	if size < 1 {
		size = 100
	}

	conds, args := buildSearchWhere(p)

	orderExpr := "a.local_date_epoch_ms"
	switch p.OrderField {
	case "createdAt":
		orderExpr = "julianday(a.created_at)"
	case "updatedAt":
		orderExpr = "julianday(a.updated_at)"
	case "fileCreatedAt":
		orderExpr = "julianday(a.file_created_at)"
	case "localDateTime", "":
		orderExpr = "a.local_date_epoch_ms"
	}
	dir := orderDir(p.OrderDir)

	offset := (page - 1) * size
	limit := size + 1
	args = append(args, limit, offset)

	query := fmt.Sprintf(`%s WHERE %s ORDER BY %s %s, a.id %s LIMIT ? OFFSET ?`,
		searchAssetSelectCols, strings.Join(conds, " AND "), orderExpr, dir, dir)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, fmt.Errorf("search assets: %w", err)
	}
	defer rows.Close()

	out, err := scanSearchAssetRows(rows)
	if err != nil {
		return nil, false, err
	}
	hasNext := false
	if len(out) > size {
		hasNext = true
		out = out[:size]
	}
	return out, hasNext, nil
}

func (s *Store) SearchRandomAssets(ctx context.Context, p SearchParams) ([]SearchAssetRow, error) {
	size := p.Size
	if size < 1 {
		size = 250
	}
	conds, args := buildSearchWhere(p)
	args = append(args, size)

	query := fmt.Sprintf(`%s WHERE %s ORDER BY RANDOM() LIMIT ?`,
		searchAssetSelectCols, strings.Join(conds, " AND "))

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("search random assets: %w", err)
	}
	defer rows.Close()
	return scanSearchAssetRows(rows)
}

func (s *Store) SearchLargeAssets(ctx context.Context, p SearchParams) ([]SearchAssetRow, error) {
	// Always expand stack members so oversized RAW/secondary items are never hidden behind a smaller cover.
	p.WithStacked = true
	size := p.Size
	if size < 1 {
		size = 250
	}
	conds, args := buildSearchWhere(p)
	args = append(args, size)

	query := fmt.Sprintf(`%s WHERE %s ORDER BY COALESCE(e.file_size_in_byte, 0) DESC, a.local_date_epoch_ms DESC, a.id DESC LIMIT ?`,
		searchAssetSelectCols, strings.Join(conds, " AND "))

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("search large assets: %w", err)
	}
	defer rows.Close()
	return scanSearchAssetRows(rows)
}

func (s *Store) CountSearchAssets(ctx context.Context, p SearchParams) (int64, error) {
	// Statistics always count matching assets without collapsing stack members.
	p.WithStacked = true
	conds, args := buildSearchWhere(p)
	query := fmt.Sprintf(`
		SELECT COUNT(*)
		FROM assets a
		LEFT JOIN asset_exif e ON e.asset_id = a.id
		WHERE %s
	`, strings.Join(conds, " AND "))

	var total int64
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&total); err != nil {
		return 0, fmt.Errorf("count search assets: %w", err)
	}
	return total, nil
}

func (s *Store) GetSearchSuggestions(ctx context.Context, ownerID, suggestionType, makeFilter, modelFilter, lensModelFilter, countryFilter, stateFilter string) ([]string, error) {
	var col string
	isGeo := false
	switch suggestionType {
	case "camera-make":
		col = "e.make"
	case "camera-model":
		col = "e.model"
	case "camera-lens-model":
		col = "e.lens_model"
	case "country":
		col = "e.country"
		isGeo = true
	case "state":
		col = "e.state"
		isGeo = true
	case "city":
		col = "e.city"
		isGeo = true
	default:
		return nil, fmt.Errorf("unsupported suggestion type: %s", suggestionType)
	}

	conds := []string{
		"a.owner_id = ?",
		sqlAActiveNonLocked,
		col + " IS NOT NULL",
		col + " <> ''",
	}
	args := []any{ownerID}

	if isGeo {
		if (suggestionType == "state" || suggestionType == "city") && countryFilter != "" {
			conds = append(conds, "LOWER(e.country) = LOWER(?)")
			args = append(args, countryFilter)
		}
		if suggestionType == "city" && stateFilter != "" {
			conds = append(conds, "LOWER(e.state) = LOWER(?)")
			args = append(args, stateFilter)
		}
	} else {
		if suggestionType != "camera-make" && makeFilter != "" {
			conds = append(conds, "e.make = ?")
			args = append(args, makeFilter)
		}
		if suggestionType == "camera-lens-model" && modelFilter != "" {
			conds = append(conds, "e.model = ?")
			args = append(args, modelFilter)
		}
		if suggestionType == "camera-model" && lensModelFilter != "" {
			conds = append(conds, "e.lens_model = ?")
			args = append(args, lensModelFilter)
		}
	}

	query := fmt.Sprintf(`
		SELECT DISTINCT %s
		FROM assets a
		JOIN asset_exif e ON e.asset_id = a.id
		WHERE %s
		ORDER BY %s COLLATE NOCASE ASC
	`, col, strings.Join(conds, " AND "), col)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query search suggestions: %w", err)
	}
	defer rows.Close()

	out := make([]string, 0)
	for rows.Next() {
		var val string
		if err := rows.Scan(&val); err != nil {
			return nil, fmt.Errorf("scan search suggestion: %w", err)
		}
		out = append(out, val)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate search suggestions: %w", err)
	}
	return out, nil
}
