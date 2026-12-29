package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tjx01/lumajar/internal/db"
)

const (
	defaultSearchSize       = 100
	defaultRandomSearchSize = 250
	defaultLargeSearchSize  = 250
	maxSearchSize           = 1000
	maxSafeInt64            = 9007199254740991
)

type searchStringFilterDTO struct {
	Eq         json.RawMessage `json:"eq"`
	Ne         json.RawMessage `json:"ne"`
	In         []string        `json:"in"`
	NotIn      []string        `json:"notIn"`
	Like       *string         `json:"like"`
	NotLike    *string         `json:"notLike"`
	StartsWith *string         `json:"startsWith"`
	EndsWith   *string         `json:"endsWith"`
}

type searchDateFilterDTO struct {
	Eq  json.RawMessage `json:"eq"`
	Ne  json.RawMessage `json:"ne"`
	Gt  *string         `json:"gt"`
	Gte *string         `json:"gte"`
	Lt  *string         `json:"lt"`
	Lte *string         `json:"lte"`
}

type searchBoolFilterDTO struct {
	Eq *bool `json:"eq"`
}

type searchIDsFilterDTO struct {
	All  []string `json:"all"`
	Any  []string `json:"any"`
	None []string `json:"none"`
}

type searchFilterDTO struct {
	OriginalFileName *searchStringFilterDTO `json:"originalFileName"`
	Description      *searchStringFilterDTO `json:"description"`
	TakenAt          *searchDateFilterDTO   `json:"takenAt"`
	TrashedAt        *searchDateFilterDTO   `json:"trashedAt"`
	Type             *searchStringFilterDTO `json:"type"`
	Visibility       *searchStringFilterDTO `json:"visibility"`
	IsFavorite       *searchBoolFilterDTO   `json:"isFavorite"`
	TagIDs           *searchIDsFilterDTO    `json:"tagIds"`
	HasTags          *searchBoolFilterDTO   `json:"hasTags"`
	Make             *searchStringFilterDTO `json:"make"`
	Model            *searchStringFilterDTO `json:"model"`
	LensModel        *searchStringFilterDTO `json:"lensModel"`
	City             *searchStringFilterDTO `json:"city"`
	State            *searchStringFilterDTO `json:"state"`
	Country          *searchStringFilterDTO `json:"country"`
}

type searchOrderDTO struct {
	Field     string `json:"field"`
	Direction string `json:"direction"`
}

type metadataSearchRequest struct {
	OriginalFileName *string          `json:"originalFileName"`
	Description      *string          `json:"description"`
	TakenAfter       *string          `json:"takenAfter"`
	TakenBefore      *string          `json:"takenBefore"`
	Type             *string          `json:"type"`
	Visibility       *string          `json:"visibility"`
	IsFavorite       *bool            `json:"isFavorite"`
	TagIDs           []string         `json:"tagIds"`
	Make             json.RawMessage  `json:"make"`
	Model            json.RawMessage  `json:"model"`
	LensModel        json.RawMessage  `json:"lensModel"`
	City             json.RawMessage  `json:"city"`
	State            json.RawMessage  `json:"state"`
	Country          json.RawMessage  `json:"country"`
	WithDeleted      *bool            `json:"withDeleted"`
	WithStacked      *bool            `json:"withStacked"`
	Order            *string          `json:"order"`
	OrderBy          *searchOrderDTO  `json:"orderBy"`
	Page             *int             `json:"page"`
	Size             *int             `json:"size"`
	Filter           *searchFilterDTO `json:"filter"`
}

func isValidAssetType(t string) bool {
	switch t {
	case "IMAGE", "VIDEO", "AUDIO", "OTHER":
		return true
	default:
		return false
	}
}

func isValidSuggestionType(t string) bool {
	switch t {
	case "country", "state", "city", "camera-make", "camera-model", "camera-lens-model":
		return true
	default:
		return false
	}
}

func parseSearchDate(raw string, endOfDay bool) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("empty date")
	}
	if t, err := parseISO8601(s); err == nil {
		return t.UTC().Format(time.RFC3339Nano), nil
	}
	if d, err := time.Parse("2006-01-02", s); err == nil {
		if endOfDay {
			d = d.Add(24*time.Hour - time.Nanosecond)
		}
		return d.UTC().Format(time.RFC3339Nano), nil
	}
	return "", fmt.Errorf("invalid date %q", raw)
}

func parseNullableRawString(raw json.RawMessage) (val *string, isNull bool, present bool, err error) {
	if len(raw) == 0 {
		return nil, false, false, nil
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, false, false, nil
	}
	if trimmed == "null" {
		return nil, true, true, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, false, true, err
	}
	return &s, false, true, nil
}

func buildStringFilter(dto *searchStringFilterDTO, validateFn func(string) bool) (*db.SearchStringFilter, error) {
	if dto == nil {
		return nil, nil
	}
	f := &db.SearchStringFilter{
		In:         dto.In,
		NotIn:      dto.NotIn,
		Like:       dto.Like,
		NotLike:    dto.NotLike,
		StartsWith: dto.StartsWith,
		EndsWith:   dto.EndsWith,
	}
	if eqVal, eqNull, present, err := parseNullableRawString(dto.Eq); err != nil {
		return nil, fmt.Errorf("invalid eq filter")
	} else if present {
		if eqNull {
			f.EqNull = true
		} else {
			if validateFn != nil && !validateFn(*eqVal) {
				return nil, fmt.Errorf("invalid enum value %q", *eqVal)
			}
			f.Eq = eqVal
		}
	}
	if neVal, neNull, present, err := parseNullableRawString(dto.Ne); err != nil {
		return nil, fmt.Errorf("invalid ne filter")
	} else if present {
		if neNull {
			f.NeNull = true
		} else {
			if validateFn != nil && !validateFn(*neVal) {
				return nil, fmt.Errorf("invalid enum value %q", *neVal)
			}
			f.Ne = neVal
		}
	}
	if validateFn != nil {
		for _, v := range f.In {
			if !validateFn(v) {
				return nil, fmt.Errorf("invalid enum value %q", v)
			}
		}
		for _, v := range f.NotIn {
			if !validateFn(v) {
				return nil, fmt.Errorf("invalid enum value %q", v)
			}
		}
	}
	return f, nil
}

func buildDateFilter(dto *searchDateFilterDTO, allowNull bool) (*db.SearchDateFilter, error) {
	if dto == nil {
		return nil, nil
	}
	f := &db.SearchDateFilter{}
	if eqVal, eqNull, present, err := parseNullableRawString(dto.Eq); err != nil {
		return nil, fmt.Errorf("invalid date eq filter")
	} else if present {
		if eqNull {
			if !allowNull {
				return nil, fmt.Errorf("null not allowed in date eq filter")
			}
			f.EqNull = true
		} else {
			norm, err := parseSearchDate(*eqVal, false)
			if err != nil {
				return nil, err
			}
			f.Eq = &norm
		}
	}
	if neVal, neNull, present, err := parseNullableRawString(dto.Ne); err != nil {
		return nil, fmt.Errorf("invalid date ne filter")
	} else if present {
		if neNull {
			if !allowNull {
				return nil, fmt.Errorf("null not allowed in date ne filter")
			}
			f.NeNull = true
		} else {
			norm, err := parseSearchDate(*neVal, false)
			if err != nil {
				return nil, err
			}
			f.Ne = &norm
		}
	}
	if dto.Gt != nil {
		norm, err := parseSearchDate(*dto.Gt, true)
		if err != nil {
			return nil, err
		}
		f.Gt = &norm
	}
	if dto.Gte != nil {
		norm, err := parseSearchDate(*dto.Gte, false)
		if err != nil {
			return nil, err
		}
		f.Gte = &norm
	}
	if dto.Lt != nil {
		norm, err := parseSearchDate(*dto.Lt, false)
		if err != nil {
			return nil, err
		}
		f.Lt = &norm
	}
	if dto.Lte != nil {
		norm, err := parseSearchDate(*dto.Lte, true)
		if err != nil {
			return nil, err
		}
		f.Lte = &norm
	}
	return f, nil
}

func topLevelNullableStringFilter(raw json.RawMessage) (*db.SearchStringFilter, error) {
	val, isNull, present, err := parseNullableRawString(raw)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nil
	}
	if isNull {
		return &db.SearchStringFilter{EqNull: true}, nil
	}
	if strings.TrimSpace(*val) == "" {
		return nil, nil
	}
	return &db.SearchStringFilter{Eq: val}, nil
}

func (s *Server) parseSearchParams(r *http.Request, info AuthInfo, req metadataSearchRequest) (params db.SearchParams, status int, errMsg string) {
	params = db.SearchParams{
		OwnerID:    info.User.ID,
		OrderField: "localDateTime",
		OrderDir:   "desc",
	}
	if req.WithDeleted != nil {
		params.WithDeleted = *req.WithDeleted
	}
	if req.WithStacked != nil {
		params.WithStacked = *req.WithStacked
	}

	// Order handling (structured orderBy takes precedence over deprecated top-level order).
	if req.Order != nil {
		dir := strings.ToLower(strings.TrimSpace(*req.Order))
		if dir != "asc" && dir != "desc" {
			return params, http.StatusBadRequest, "Invalid order value"
		}
		params.OrderDir = dir
	}
	if req.OrderBy != nil {
		if req.OrderBy.Direction != "" {
			dir := strings.ToLower(strings.TrimSpace(req.OrderBy.Direction))
			if dir != "asc" && dir != "desc" {
				return params, http.StatusBadRequest, "Invalid orderBy.direction value"
			}
			params.OrderDir = dir
		}
		if req.OrderBy.Field != "" {
			switch req.OrderBy.Field {
			case "fileCreatedAt", "localDateTime", "createdAt", "updatedAt":
				params.OrderField = req.OrderBy.Field
			default:
				params.OrderField = "localDateTime"
			}
		}
	}

	// Top-level deprecated filters (baseline).
	if req.OriginalFileName != nil && strings.TrimSpace(*req.OriginalFileName) != "" {
		q := strings.TrimSpace(*req.OriginalFileName)
		params.OriginalFileName = &db.SearchStringFilter{Contains: &q}
	}
	if req.Description != nil && strings.TrimSpace(*req.Description) != "" {
		q := strings.TrimSpace(*req.Description)
		params.Description = &db.SearchStringFilter{Contains: &q}
	}
	if req.TakenAfter != nil || req.TakenBefore != nil {
		df := &db.SearchDateFilter{}
		if req.TakenAfter != nil && strings.TrimSpace(*req.TakenAfter) != "" {
			norm, err := parseSearchDate(*req.TakenAfter, false)
			if err != nil {
				return params, http.StatusBadRequest, "Invalid takenAfter date"
			}
			df.Gte = &norm
		}
		if req.TakenBefore != nil && strings.TrimSpace(*req.TakenBefore) != "" {
			norm, err := parseSearchDate(*req.TakenBefore, true)
			if err != nil {
				return params, http.StatusBadRequest, "Invalid takenBefore date"
			}
			df.Lte = &norm
		}
		params.TakenAt = df
	}
	if req.Type != nil && strings.TrimSpace(*req.Type) != "" {
		t := strings.TrimSpace(*req.Type)
		if !isValidAssetType(t) {
			return params, http.StatusBadRequest, "Invalid asset type"
		}
		params.Type = &db.SearchStringFilter{Eq: &t}
	}
	if req.Visibility != nil && strings.TrimSpace(*req.Visibility) != "" {
		v := strings.TrimSpace(*req.Visibility)
		if !isValidVisibility(v) {
			return params, http.StatusBadRequest, "Invalid visibility value"
		}
		params.Visibility = &db.SearchStringFilter{Eq: &v}
	}
	params.IsFavorite = req.IsFavorite
	if len(req.TagIDs) > 0 {
		params.TagIDs = &db.SearchIDsFilter{All: req.TagIDs}
	}

	var err error
	if params.Make, err = topLevelNullableStringFilter(req.Make); err != nil {
		return params, http.StatusBadRequest, "Invalid make filter"
	}
	if params.Model, err = topLevelNullableStringFilter(req.Model); err != nil {
		return params, http.StatusBadRequest, "Invalid model filter"
	}
	if params.LensModel, err = topLevelNullableStringFilter(req.LensModel); err != nil {
		return params, http.StatusBadRequest, "Invalid lensModel filter"
	}
	if params.City, err = topLevelNullableStringFilter(req.City); err != nil {
		return params, http.StatusBadRequest, "Invalid city filter"
	}
	if params.State, err = topLevelNullableStringFilter(req.State); err != nil {
		return params, http.StatusBadRequest, "Invalid state filter"
	}
	if params.Country, err = topLevelNullableStringFilter(req.Country); err != nil {
		return params, http.StatusBadRequest, "Invalid country filter"
	}

	// Structured v4.0.1 filter overrides corresponding top-level fields.
	if f := req.Filter; f != nil {
		if f.OriginalFileName != nil {
			sf, err := buildStringFilter(f.OriginalFileName, nil)
			if err != nil {
				return params, http.StatusBadRequest, "Invalid filter.originalFileName: " + err.Error()
			}
			params.OriginalFileName = sf
		}
		if f.Description != nil {
			sf, err := buildStringFilter(f.Description, nil)
			if err != nil {
				return params, http.StatusBadRequest, "Invalid filter.description: " + err.Error()
			}
			params.Description = sf
		}
		if f.TakenAt != nil {
			df, err := buildDateFilter(f.TakenAt, false)
			if err != nil {
				return params, http.StatusBadRequest, "Invalid filter.takenAt: " + err.Error()
			}
			params.TakenAt = df
		}
		if f.TrashedAt != nil {
			df, err := buildDateFilter(f.TrashedAt, true)
			if err != nil {
				return params, http.StatusBadRequest, "Invalid filter.trashedAt: " + err.Error()
			}
			params.TrashedAt = df
		}
		if f.Type != nil {
			sf, err := buildStringFilter(f.Type, isValidAssetType)
			if err != nil {
				return params, http.StatusBadRequest, "Invalid filter.type: " + err.Error()
			}
			params.Type = sf
		}
		if f.Visibility != nil {
			sf, err := buildStringFilter(f.Visibility, isValidVisibility)
			if err != nil || sf.EqNull || sf.NeNull {
				msg := "null is not allowed"
				if err != nil {
					msg = err.Error()
				}
				return params, http.StatusBadRequest, "Invalid filter.visibility: " + msg
			}
			params.Visibility = sf
		}
		if f.IsFavorite != nil && f.IsFavorite.Eq != nil {
			params.IsFavorite = f.IsFavorite.Eq
		}
		if f.TagIDs != nil {
			params.TagIDs = &db.SearchIDsFilter{
				All:  f.TagIDs.All,
				Any:  f.TagIDs.Any,
				None: f.TagIDs.None,
			}
		}
		if f.HasTags != nil && f.HasTags.Eq != nil {
			params.HasTags = f.HasTags.Eq
		}
		if f.Make != nil {
			sf, err := buildStringFilter(f.Make, nil)
			if err != nil {
				return params, http.StatusBadRequest, "Invalid filter.make: " + err.Error()
			}
			params.Make = sf
		}
		if f.Model != nil {
			sf, err := buildStringFilter(f.Model, nil)
			if err != nil {
				return params, http.StatusBadRequest, "Invalid filter.model: " + err.Error()
			}
			params.Model = sf
		}
		if f.LensModel != nil {
			sf, err := buildStringFilter(f.LensModel, nil)
			if err != nil {
				return params, http.StatusBadRequest, "Invalid filter.lensModel: " + err.Error()
			}
			params.LensModel = sf
		}
		if f.City != nil {
			sf, err := buildStringFilter(f.City, nil)
			if err != nil {
				return params, http.StatusBadRequest, "Invalid filter.city: " + err.Error()
			}
			params.City = sf
		}
		if f.State != nil {
			sf, err := buildStringFilter(f.State, nil)
			if err != nil {
				return params, http.StatusBadRequest, "Invalid filter.state: " + err.Error()
			}
			params.State = sf
		}
		if f.Country != nil {
			sf, err := buildStringFilter(f.Country, nil)
			if err != nil {
				return params, http.StatusBadRequest, "Invalid filter.country: " + err.Error()
			}
			params.Country = sf
		}
	}

	if requestsLockedVisibility(params.Visibility) {
		if !info.IsElevated {
			return params, http.StatusForbidden, "Locked asset search requires elevated session"
		}
		params.IncludeLocked = true
		s.touchPinElevation(r)
	}
	return params, 0, ""
}

func (s *Server) buildSearchAssetItems(r *http.Request, ownerID string, rows []db.SearchAssetRow) []*assetResponseDTO {
	return s.presentAssets(r.Context(), ownerID, rows, presentOptions{})
}

func (s *Server) handleSearchMetadata(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req metadataSearchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid search metadata payload")
		return
	}

	page := 1
	if req.Page != nil {
		if *req.Page < 1 {
			writeError(w, http.StatusBadRequest, "page must be >= 1")
			return
		}
		page = *req.Page
	}
	size := defaultSearchSize
	if req.Size != nil {
		if *req.Size < 1 || *req.Size > maxSearchSize {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("size must be between 1 and %d", maxSearchSize))
			return
		}
		size = *req.Size
	}

	params, status, errMsg := s.parseSearchParams(r, info, req)
	if status != 0 {
		writeError(w, status, errMsg)
		return
	}
	params.Page = page
	params.Size = size

	rows, hasNext, err := s.store.SearchAssets(r.Context(), params)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to search assets")
		return
	}

	items := s.buildSearchAssetItems(r, info.User.ID, rows)

	var nextPage *string
	if hasNext {
		np := strconv.Itoa(page + 1)
		nextPage = &np
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"assets": map[string]any{
			"count":      len(items),
			"items":      items,
			"nextPage":   nextPage,
			"nextCursor": nil,
		},
	})
}

func (s *Server) handleSearchRandom(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req metadataSearchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid search random payload")
		return
	}

	size := defaultRandomSearchSize
	if req.Size != nil {
		if *req.Size < 1 || *req.Size > maxSearchSize {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("size must be between 1 and %d", maxSearchSize))
			return
		}
		size = *req.Size
	}

	params, status, errMsg := s.parseSearchParams(r, info, req)
	if status != 0 {
		writeError(w, status, errMsg)
		return
	}
	params.Size = size

	rows, err := s.store.SearchRandomAssets(r.Context(), params)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to search random assets")
		return
	}
	writeJSON(w, http.StatusOK, s.buildSearchAssetItems(r, info.User.ID, rows))
}

func (s *Server) handleSearchStatistics(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req metadataSearchRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid search statistics payload")
		return
	}

	params, status, errMsg := s.parseSearchParams(r, info, req)
	if status != 0 {
		writeError(w, status, errMsg)
		return
	}

	total, err := s.store.CountSearchAssets(r.Context(), params)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to count search assets")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{
		"total": total,
	})
}

func parseOptionalQueryBool(q url.Values, name string) (*bool, error) {
	if !q.Has(name) {
		return nil, nil
	}
	raw := strings.TrimSpace(q.Get(name))
	if raw == "" {
		return nil, nil
	}
	switch strings.ToLower(raw) {
	case "true":
		v := true
		return &v, nil
	case "false":
		v := false
		return &v, nil
	default:
		return nil, fmt.Errorf("invalid boolean for %s", name)
	}
}

func parseOptionalQueryDateRange(q url.Values, afterName, beforeName string) (*db.SearchDateFilter, error) {
	afterRaw := strings.TrimSpace(q.Get(afterName))
	beforeRaw := strings.TrimSpace(q.Get(beforeName))
	if afterRaw == "" && beforeRaw == "" {
		return nil, nil
	}
	df := &db.SearchDateFilter{}
	if afterRaw != "" {
		norm, err := parseSearchDate(afterRaw, false)
		if err != nil {
			return nil, fmt.Errorf("Invalid %s date", afterName)
		}
		df.Gte = &norm
	}
	if beforeRaw != "" {
		norm, err := parseSearchDate(beforeRaw, true)
		if err != nil {
			return nil, fmt.Errorf("Invalid %s date", beforeName)
		}
		df.Lte = &norm
	}
	return df, nil
}

func parseOptionalQueryStringEq(q url.Values, name string) *db.SearchStringFilter {
	val := strings.TrimSpace(q.Get(name))
	if val == "" {
		return nil
	}
	return &db.SearchStringFilter{Eq: &val}
}

func cleanQueryIDs(vals []string) []string {
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func (s *Server) handleSearchLargeAssets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	q := r.URL.Query()

	size := defaultLargeSearchSize
	if raw := strings.TrimSpace(q.Get("size")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > maxSearchSize {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("size must be between 1 and %d", maxSearchSize))
			return
		}
		size = parsed
	}

	params := db.SearchParams{
		OwnerID:     info.User.ID,
		WithStacked: true,
		Size:        size,
	}

	if raw := strings.TrimSpace(q.Get("minFileSize")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 || v > maxSafeInt64 {
			writeError(w, http.StatusBadRequest, "Invalid minFileSize value")
			return
		}
		params.MinFileSize = &v
	}

	if raw := strings.TrimSpace(q.Get("type")); raw != "" {
		if !isValidAssetType(raw) {
			writeError(w, http.StatusBadRequest, "Invalid asset type")
			return
		}
		params.Type = &db.SearchStringFilter{Eq: &raw}
	}

	if raw := strings.TrimSpace(q.Get("visibility")); raw != "" {
		if !isValidVisibility(raw) {
			writeError(w, http.StatusBadRequest, "Invalid visibility value")
			return
		}
		params.Visibility = &db.SearchStringFilter{Eq: &raw}
	}

	params.City = parseOptionalQueryStringEq(q, "city")
	params.State = parseOptionalQueryStringEq(q, "state")
	params.Country = parseOptionalQueryStringEq(q, "country")
	params.Make = parseOptionalQueryStringEq(q, "make")
	params.Model = parseOptionalQueryStringEq(q, "model")
	params.LensModel = parseOptionalQueryStringEq(q, "lensModel")

	if albumIDs := cleanQueryIDs(q["albumIds"]); len(albumIDs) > 0 {
		params.AlbumIDs = albumIDs
	}
	if tagIDs := cleanQueryIDs(q["tagIds"]); len(tagIDs) > 0 {
		params.TagIDs = &db.SearchIDsFilter{All: tagIDs}
	}

	var err error
	if params.IsFavorite, err = parseOptionalQueryBool(q, "isFavorite"); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if params.IsMotion, err = parseOptionalQueryBool(q, "isMotion"); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if params.IsNotInAlbum, err = parseOptionalQueryBool(q, "isNotInAlbum"); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if withDeleted, err := parseOptionalQueryBool(q, "withDeleted"); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	} else if withDeleted != nil {
		params.WithDeleted = *withDeleted
	}

	if params.CreatedAt, err = parseOptionalQueryDateRange(q, "createdAfter", "createdBefore"); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if params.TakenAt, err = parseOptionalQueryDateRange(q, "takenAfter", "takenBefore"); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if params.UpdatedAt, err = parseOptionalQueryDateRange(q, "updatedAfter", "updatedBefore"); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if params.TrashedAt, err = parseOptionalQueryDateRange(q, "trashedAfter", "trashedBefore"); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	if requestsLockedVisibility(params.Visibility) {
		if !s.requireElevatedSession(w, r, info, "Locked asset search requires elevated session") {
			return
		}
		params.IncludeLocked = true
	}

	rows, err := s.store.SearchLargeAssets(r.Context(), params)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to search large assets")
		return
	}
	writeJSON(w, http.StatusOK, s.buildSearchAssetItems(r, info.User.ID, rows))
}

func requestsLockedVisibility(f *db.SearchStringFilter) bool {
	if f == nil {
		return false
	}
	if f.Eq != nil && *f.Eq == "locked" {
		return true
	}
	return slices.Contains(f.In, "locked")
}

func (s *Server) handleSearchSuggestions(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	q := r.URL.Query()
	sType := strings.TrimSpace(q.Get("type"))
	if !isValidSuggestionType(sType) {
		writeError(w, http.StatusBadRequest, "Invalid or missing suggestion type")
		return
	}

	suggestions, err := s.store.GetSearchSuggestions(
		r.Context(),
		info.User.ID,
		sType,
		strings.TrimSpace(q.Get("make")),
		strings.TrimSpace(q.Get("model")),
		strings.TrimSpace(q.Get("lensModel")),
		strings.TrimSpace(q.Get("country")),
		strings.TrimSpace(q.Get("state")),
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query search suggestions")
		return
	}
	writeJSON(w, http.StatusOK, suggestions)
}

type placeResponseDTO struct {
	Name       string  `json:"name"`
	Admin1Name string  `json:"admin1name,omitempty"`
	Admin2Name string  `json:"admin2name,omitempty"`
	Latitude   float64 `json:"latitude"`
	Longitude  float64 `json:"longitude"`
}

func (s *Server) handleSearchCities(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	rows, err := s.store.ListCityCoverAssets(r.Context(), info.User.ID, false)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query cities")
		return
	}
	writeJSON(w, http.StatusOK, s.buildSearchAssetItems(r, info.User.ID, rows))
}

func (s *Server) handleSearchPlaces(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		writeError(w, http.StatusBadRequest, "Missing or empty name parameter")
		return
	}
	places := s.library.SearchPlaces(name, 20)
	out := make([]placeResponseDTO, len(places))
	for i, p := range places {
		out[i] = placeResponseDTO{
			Name:       p.Name,
			Admin1Name: p.Admin1,
			Latitude:   p.Lat,
			Longitude:  p.Lon,
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleSearchExplore(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	cities, err := s.store.ListExploreCities(r.Context(), info.User.ID, false, 12)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query explore data")
		return
	}
	if len(cities) == 0 {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	covers := make([]db.SearchAssetRow, len(cities))
	for i, c := range cities {
		covers[i] = c.Cover
	}
	assetItems := s.buildSearchAssetItems(r, info.User.ID, covers)
	items := make([]map[string]any, len(cities))
	for i, c := range cities {
		items[i] = map[string]any{
			"value": c.City,
			"data":  assetItems[i],
		}
	}
	writeJSON(w, http.StatusOK, []map[string]any{{
		"fieldName": "exifInfo.city",
		"items":     items,
	}})
}
