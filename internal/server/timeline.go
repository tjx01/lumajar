package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tjx01/lumajar/internal/db"
)

var timeBucketPrefixRe = regexp.MustCompile(`^(\d{4})-(0[1-9]|1[0-2])`)

type timeBucketResponseItem struct {
	TimeBucket string `json:"timeBucket"`
	Count      int    `json:"count"`
}

type timeBucketAssetResponse struct {
	ID               []string   `json:"id"`
	IsImage          []bool     `json:"isImage"`
	IsFavorite       []bool     `json:"isFavorite"`
	IsTrashed        []bool     `json:"isTrashed"`
	FileCreatedAt    []string   `json:"fileCreatedAt"`
	CreatedAt        []string   `json:"createdAt"`
	LocalOffsetHours []float64  `json:"localOffsetHours"`
	OwnerID          []string   `json:"ownerId"`
	Ratio            []float64  `json:"ratio"`
	Duration         []*int     `json:"duration"`
	Thumbhash        []*string  `json:"thumbhash"`
	LivePhotoVideoID []*string  `json:"livePhotoVideoId"`
	ProjectionType   []*string    `json:"projectionType"`
	Stack            []*[2]string `json:"stack"`
	Visibility       []string     `json:"visibility"`
	ThumbVer         []string     `json:"thumbVer,omitempty"`
	City             []*string    `json:"city"`
	Country          []*string    `json:"country"`
}

func parseOptionalBool(raw string) (*bool, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, true
	}
	switch strings.ToLower(raw) {
	case "true":
		v := true
		return &v, true
	case "false":
		v := false
		return &v, true
	default:
		return nil, false
	}
}

func parseTimelineFilter(r *http.Request, ownerID, defaultVisibility string) (db.TimelineFilter, string) {
	q := r.URL.Query()
	f := db.TimelineFilter{
		OwnerID:    ownerID,
		Visibility: strings.TrimSpace(q.Get("visibility")),
		AlbumID:    strings.TrimSpace(q.Get("albumId")),
		TagID:      strings.TrimSpace(q.Get("tagId")),
		Order:      strings.ToLower(strings.TrimSpace(q.Get("order"))),
	}
	if isTrashed, ok := parseOptionalBool(q.Get("isTrashed")); !ok {
		return f, "Invalid isTrashed value"
	} else {
		f.IsTrashed = isTrashed
	}
	// Do not restrict trash, album, or tag queries to timeline visibility so archived assets remain visible.
	if f.Visibility == "" && f.AlbumID == "" && f.TagID == "" && (f.IsTrashed == nil || !*f.IsTrashed) {
		f.Visibility = defaultVisibility
	}
	if f.Visibility != "" && !isValidVisibility(f.Visibility) {
		return f, "Invalid visibility value"
	}
	if f.Order == "" {
		f.Order = "desc"
	}
	if f.Order != "asc" && f.Order != "desc" {
		return f, "Invalid order value"
	}
	if isFav, ok := parseOptionalBool(q.Get("isFavorite")); !ok {
		return f, "Invalid isFavorite value"
	} else {
		f.IsFavorite = isFav
	}
	if withStacked, ok := parseOptionalBool(q.Get("withStacked")); !ok {
		return f, "Invalid withStacked value"
	} else if withStacked != nil {
		f.WithStacked = *withStacked
	}
	return f, ""
}

func parseTimeBucketMonth(raw string) (string, string, bool) {
	m := timeBucketPrefixRe.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return "", "", false
	}
	year, err := strconv.Atoi(m[1])
	if err != nil {
		return "", "", false
	}
	month, err := strconv.Atoi(m[2])
	if err != nil {
		return "", "", false
	}
	start := time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC)
	return start.Format("2006-01"), start.AddDate(0, 1, 0).Format("2006-01"), true
}

func (s *Server) verifyTimelineScope(w http.ResponseWriter, r *http.Request, filter db.TimelineFilter) bool {
	if filter.AlbumID != "" {
		ok, err := s.store.AlbumExistsForOwner(r.Context(), filter.AlbumID, filter.OwnerID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to verify album")
			return false
		}
		if !ok {
			writeError(w, http.StatusNotFound, "Album not found")
			return false
		}
	}
	if filter.TagID != "" {
		ok, err := s.store.TagExistsForOwner(r.Context(), filter.TagID, filter.OwnerID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to verify tag")
			return false
		}
		if !ok {
			writeError(w, http.StatusNotFound, "Tag not found")
			return false
		}
	}
	return true
}

func (s *Server) applyTimelineLockScope(w http.ResponseWriter, r *http.Request, info AuthInfo, filter *db.TimelineFilter, includeTrash bool, lockedMsg string) bool {
	if filter.Visibility == "locked" {
		return s.requireElevatedSession(w, r, info, lockedMsg)
	}
	if includeTrash && filter.IsTrashed != nil && *filter.IsTrashed && info.IsElevated {
		filter.IncludeLocked = true
		s.touchPinElevation(r)
	}
	return true
}

func (s *Server) handleGetTimeBuckets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	filter, errMsg := parseTimelineFilter(r, info.User.ID, "timeline")
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, errMsg)
		return
	}
	if !s.applyTimelineLockScope(w, r, info, &filter, true, "Locked folder requires elevated session") {
		return
	}
	if !s.verifyTimelineScope(w, r, filter) {
		return
	}

	buckets, err := s.store.GetTimeBuckets(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query time buckets")
		return
	}

	resp := make([]timeBucketResponseItem, len(buckets))
	for i, b := range buckets {
		resp[i] = timeBucketResponseItem{
			TimeBucket: b.TimeBucket,
			Count:      b.Count,
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetTimeBucket(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	monthStart, nextMonthStart, ok := parseTimeBucketMonth(r.URL.Query().Get("timeBucket"))
	if !ok {
		writeError(w, http.StatusBadRequest, "Invalid or missing timeBucket")
		return
	}

	filter, errMsg := parseTimelineFilter(r, info.User.ID, "timeline")
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, errMsg)
		return
	}
	if !s.applyTimelineLockScope(w, r, info, &filter, true, "Locked folder requires elevated session") {
		return
	}
	if !s.verifyTimelineScope(w, r, filter) {
		return
	}

	items, err := s.store.GetTimeBucket(r.Context(), filter, monthStart, nextMonthStart)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query time bucket")
		return
	}

	n := len(items)
	resp := timeBucketAssetResponse{
		ID:               make([]string, n),
		IsImage:          make([]bool, n),
		IsFavorite:       make([]bool, n),
		IsTrashed:        make([]bool, n),
		FileCreatedAt:    make([]string, n),
		CreatedAt:        make([]string, n),
		LocalOffsetHours: make([]float64, n),
		OwnerID:          make([]string, n),
		Ratio:            make([]float64, n),
		Duration:         make([]*int, n),
		Thumbhash:        make([]*string, n),
		LivePhotoVideoID: make([]*string, n),
		ProjectionType:   make([]*string, n),
		Stack:            make([]*[2]string, n),
		Visibility:       make([]string, n),
		ThumbVer:         make([]string, n),
		City:             make([]*string, n),
		Country:          make([]*string, n),
	}

	for i, item := range items {
		resp.ID[i] = item.ID
		resp.IsImage[i] = item.Type == "IMAGE"
		resp.IsFavorite[i] = item.IsFavorite
		resp.IsTrashed[i] = item.DeletedAt != ""
		resp.FileCreatedAt[i] = item.FileCreatedAt
		resp.CreatedAt[i] = item.CreatedAt
		if t, err := parseISO8601(item.LocalDateTime); err == nil {
			_, offsetSec := t.Zone()
			resp.LocalOffsetHours[i] = float64(offsetSec) / 3600.0
		}
		resp.OwnerID[i] = item.OwnerID
		if item.EditedWidth != nil && *item.EditedWidth > 0 && item.EditedHeight != nil && *item.EditedHeight > 0 {
			resp.Ratio[i] = float64(*item.EditedWidth) / float64(*item.EditedHeight)
		} else if item.Width != nil && *item.Width > 0 && item.Height != nil && *item.Height > 0 {
			resp.Ratio[i] = float64(*item.Width) / float64(*item.Height)
		} else {
			resp.Ratio[i] = 1.0
		}
		resp.Duration[i] = parseDurationMS(item.Duration)
		resp.Thumbhash[i] = nullableString(item.Thumbhash)
		resp.LivePhotoVideoID[i] = nullableString(item.LivePhotoVideoID)
		resp.ProjectionType[i] = nil
		if item.StackID != "" && item.StackPrimaryAssetID == item.ID && item.StackCount >= 2 {
			tuple := [2]string{item.StackID, strconv.Itoa(item.StackCount)}
			resp.Stack[i] = &tuple
		}
		resp.Visibility[i] = item.Visibility
		if item.EditedWidth != nil && item.EditedHeight != nil {
			resp.ThumbVer[i] = strconv.FormatInt(item.SyncSeq, 10)
		} else {
			resp.ThumbVer[i] = "0"
		}
		resp.City[i] = nullableString(item.City)
		resp.Country[i] = nullableString(item.Country)
	}

	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetAssetStatistics(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	filter, errMsg := parseTimelineFilter(r, info.User.ID, "")
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, errMsg)
		return
	}
	if !s.applyTimelineLockScope(w, r, info, &filter, false, "Locked asset statistics require elevated session") {
		return
	}
	if !s.verifyTimelineScope(w, r, filter) {
		return
	}

	stats, err := s.store.GetAssetStatistics(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query asset statistics")
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

const maxAssetDescriptionRunes = 2000

// nullableStringPatch distinguishes omitted JSON fields from explicit null or empty string (which clear the value).
type nullableStringPatch struct {
	set bool
	val string
}

func (p *nullableStringPatch) UnmarshalJSON(data []byte) error {
	p.set = true
	if strings.TrimSpace(string(data)) == "null" {
		p.val = ""
		return nil
	}
	return json.Unmarshal(data, &p.val)
}

func buildAssetPatch(isFavorite *bool, visibility *string, dateTimeOriginal *string, desc nullableStringPatch) (db.AssetPatch, string) {
	patch := db.AssetPatch{
		IsFavorite: isFavorite,
		Visibility: visibility,
	}
	if visibility != nil {
		if *visibility == "hidden" || !isValidVisibility(*visibility) {
			return patch, "Invalid visibility value"
		}
	}
	if dateTimeOriginal != nil {
		parsed, err := parseISO8601(*dateTimeOriginal)
		if err != nil {
			return patch, "Invalid dateTimeOriginal value"
		}
		fc := parsed.UTC().Format(time.RFC3339Nano)
		ldt := parsed.Format(time.RFC3339Nano)
		dto := ldt
		patch.FileCreatedAt = &fc
		patch.LocalDateTime = &ldt
		patch.DateTimeOriginal = &dto
	}
	if desc.set {
		if utf8.RuneCountInString(desc.val) > maxAssetDescriptionRunes {
			return patch, "Description exceeds 2000 characters"
		}
		v := desc.val
		patch.Description = &v
	}
	return patch, ""
}

type updateAssetsRequest struct {
	IDs              []string            `json:"ids"`
	IsFavorite       *bool               `json:"isFavorite"`
	Visibility       *string             `json:"visibility"`
	DateTimeOriginal *string             `json:"dateTimeOriginal"`
	Description      nullableStringPatch `json:"description"`
}

func (s *Server) handleUpdateAssets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req updateAssetsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid update assets payload")
		return
	}
	if req.IDs == nil {
		writeError(w, http.StatusBadRequest, "Missing ids array")
		return
	}
	patch, errMsg := buildAssetPatch(req.IsFavorite, req.Visibility, req.DateTimeOriginal, req.Description)
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, errMsg)
		return
	}
	patch.AllowLocked = info.IsElevated

	_, touchedLocked, err := s.library.UpdateAssets(r.Context(), info.User.ID, req.IDs, patch)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrAssetLocked):
			writeError(w, http.StatusForbidden, "Locked asset requires elevated session")
		case errors.Is(err, db.ErrPinCodeNotSet):
			writeError(w, http.StatusBadRequest, "PIN code must be configured before locking assets")
		case errors.Is(err, db.ErrInvalidVisibility):
			writeError(w, http.StatusBadRequest, "Invalid visibility value")
		default:
			writeError(w, http.StatusInternalServerError, "Failed to update assets")
		}
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}
	w.WriteHeader(http.StatusNoContent)
}

type updateAssetRequest struct {
	IsFavorite       *bool               `json:"isFavorite"`
	Visibility       *string             `json:"visibility"`
	DateTimeOriginal *string             `json:"dateTimeOriginal"`
	Description      nullableStringPatch `json:"description"`
}

func (s *Server) handleUpdateAsset(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := r.PathValue("id")

	var req updateAssetRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid update asset payload")
		return
	}
	patch, errMsg := buildAssetPatch(req.IsFavorite, req.Visibility, req.DateTimeOriginal, req.Description)
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, errMsg)
		return
	}
	patch.AllowLocked = info.IsElevated

	updated, touchedLocked, err := s.library.UpdateAssets(r.Context(), info.User.ID, []string{id}, patch)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrAssetLocked):
			writeError(w, http.StatusForbidden, "Locked asset requires elevated session")
		case errors.Is(err, db.ErrPinCodeNotSet):
			writeError(w, http.StatusBadRequest, "PIN code must be configured before locking assets")
		case errors.Is(err, db.ErrInvalidVisibility):
			writeError(w, http.StatusBadRequest, "Invalid visibility value")
		default:
			writeError(w, http.StatusInternalServerError, "Failed to update asset")
		}
		return
	}
	if updated == 0 {
		writeError(w, http.StatusNotFound, "Asset not found")
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}

	s.writeAssetResponse(w, r, id, info.User.ID, false)
}
