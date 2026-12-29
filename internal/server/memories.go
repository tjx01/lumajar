package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tjx01/lumajar/internal/db"
)

type createMemoryRequest struct {
	AssetIDs []string      `json:"assetIds"`
	Data     db.MemoryData `json:"data"`
	HideAt   *string       `json:"hideAt"`
	IsSaved  *bool         `json:"isSaved"`
	MemoryAt string        `json:"memoryAt"`
	SeenAt   *string       `json:"seenAt"`
	ShowAt   *string       `json:"showAt"`
	Type     string        `json:"type"`
}

type updateMemoryRequest struct {
	IsSaved  *bool   `json:"isSaved"`
	MemoryAt *string `json:"memoryAt"`
	SeenAt   *string `json:"seenAt"`
}

func buildMemoryResponse(m db.Memory) (map[string]any, []*assetResponseDTO) {
	assets := buildAssetDTOs(m.Assets, false)
	data := map[string]any{
		"year": m.Data.Year,
	}
	if m.Data.PersonID != "" {
		data["personId"] = m.Data.PersonID
	}
	if m.Data.PersonName != "" {
		data["personName"] = m.Data.PersonName
	}
	resp := map[string]any{
		"assets":    assets,
		"createdAt": m.CreatedAt,
		"data":      data,
		"id":        m.ID,
		"isSaved":   m.IsSaved,
		"memoryAt":  m.MemoryAt,
		"ownerId":   m.OwnerID,
		"type":      m.Type,
		"updatedAt": m.UpdatedAt,
	}
	// HTTP MemoryResponseDto defines these as optional non-null strings: omit when unset.
	if m.DeletedAt != "" {
		resp["deletedAt"] = m.DeletedAt
	}
	if m.HideAt != "" {
		resp["hideAt"] = m.HideAt
	}
	if m.SeenAt != "" {
		resp["seenAt"] = m.SeenAt
	}
	if m.ShowAt != "" {
		resp["showAt"] = m.ShowAt
	}
	return resp, assets
}

func parseDateTimeRFC3339(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC().Format("2006-01-02T15:04:05.000Z"), true
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC().Format("2006-01-02T15:04:05.000Z"), true
	}
	return "", false
}

func parseMemoryFilterQuery(r *http.Request, ownerID string, now time.Time) (db.MemoryFilter, string) {
	q := r.URL.Query()
	f := db.MemoryFilter{
		OwnerID: ownerID,
		ID:      strings.TrimSpace(q.Get("id")),
		Now:     now,
	}
	if rawFor := strings.TrimSpace(q.Get("for")); rawFor != "" {
		if t, err := time.ParseInLocation("2006-01-02", rawFor, time.Local); err == nil {
			f.ForDate = &t
		} else if t, err := time.Parse(time.RFC3339Nano, rawFor); err == nil {
			f.ForDate = &t
		} else if t, err := time.Parse(time.RFC3339, rawFor); err == nil {
			f.ForDate = &t
		} else {
			return db.MemoryFilter{}, "Invalid for date parameter"
		}
	}
	if rawType := strings.TrimSpace(q.Get("type")); rawType != "" {
		if rawType != db.MemoryTypeOnThisDay && rawType != db.MemoryTypeBirthday {
			return db.MemoryFilter{}, "Invalid memory type"
		}
		f.Type = rawType
	}
	if rawOrder := strings.ToLower(strings.TrimSpace(q.Get("order"))); rawOrder != "" {
		if rawOrder != "asc" && rawOrder != "desc" && rawOrder != "random" {
			return db.MemoryFilter{}, "Invalid order parameter"
		}
		f.Order = rawOrder
	}
	if raw := strings.TrimSpace(q.Get("isSaved")); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return db.MemoryFilter{}, "Invalid isSaved parameter"
		}
		f.IsSaved = &v
	}
	if raw := strings.TrimSpace(q.Get("isTrashed")); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return db.MemoryFilter{}, "Invalid isTrashed parameter"
		}
		f.IsTrashed = &v
	}
	if raw := strings.TrimSpace(q.Get("isUpcoming")); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return db.MemoryFilter{}, "Invalid isUpcoming parameter"
		}
		f.IsUpcoming = &v
	}
	if raw := strings.TrimSpace(q.Get("page")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 {
			return db.MemoryFilter{}, "Invalid page parameter"
		}
		f.Page = v
	}
	if raw := strings.TrimSpace(q.Get("size")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 {
			return db.MemoryFilter{}, "Invalid size parameter"
		}
		f.Size = v
	}
	return f, ""
}

// RefreshMemories materializes on_this_day memories for the current server-local date.
func (s *Server) RefreshMemories(ctx context.Context) error {
	now := s.now()
	if _, err := s.store.RefreshOnThisDayMemories(ctx, now); err != nil {
		return err
	}
	s.memoryMu.Lock()
	s.lastMemoryDay = now.In(time.Local).Format("2006-01-02")
	s.memoryMu.Unlock()
	return nil
}

func (s *Server) handleListMemories(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	filter, badMsg := parseMemoryFilterQuery(r, info.User.ID, s.now())
	if badMsg != "" {
		writeError(w, http.StatusBadRequest, badMsg)
		return
	}
	items, _, err := s.store.ListMemories(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to list memories")
		return
	}
	out := make([]map[string]any, len(items))
	var allRows []db.SearchAssetRow
	var allAssets []*assetResponseDTO
	for i, m := range items {
		resp, assets := buildMemoryResponse(m)
		allRows = append(allRows, m.Assets...)
		allAssets = append(allAssets, assets...)
		out[i] = resp
	}
	s.enrichPresentedAssets(r.Context(), info.User.ID, allRows, allAssets, presentOptions{})
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetMemoryStatistics(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	filter, badMsg := parseMemoryFilterQuery(r, info.User.ID, s.now())
	if badMsg != "" {
		writeError(w, http.StatusBadRequest, badMsg)
		return
	}
	filter.Page = 1
	filter.Size = 0
	_, total, err := s.store.ListMemories(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query memory statistics")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"total": total})
}

func (s *Server) handleCreateMemory(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req createMemoryRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid create memory payload")
		return
	}
	if req.Type != db.MemoryTypeOnThisDay && req.Type != db.MemoryTypeBirthday {
		writeError(w, http.StatusBadRequest, "Invalid memory type")
		return
	}
	memAt, ok := parseDateTimeRFC3339(req.MemoryAt)
	if !ok {
		writeError(w, http.StatusBadRequest, "Invalid memoryAt timestamp")
		return
	}
	if req.Data.Year <= 0 {
		writeError(w, http.StatusBadRequest, "data.year is required")
		return
	}
	in := db.MemoryCreateInput{
		OwnerID:  info.User.ID,
		Type:     req.Type,
		MemoryAt: memAt,
		Data:     req.Data,
		AssetIDs: req.AssetIDs,
	}
	if req.IsSaved != nil {
		in.IsSaved = *req.IsSaved
	}
	if req.SeenAt != nil && strings.TrimSpace(*req.SeenAt) != "" {
		v, ok := parseDateTimeRFC3339(*req.SeenAt)
		if !ok {
			writeError(w, http.StatusBadRequest, "Invalid seenAt timestamp")
			return
		}
		in.SeenAt = v
	}
	if req.ShowAt != nil && strings.TrimSpace(*req.ShowAt) != "" {
		v, ok := parseDateTimeRFC3339(*req.ShowAt)
		if !ok {
			writeError(w, http.StatusBadRequest, "Invalid showAt timestamp")
			return
		}
		in.ShowAt = v
	}
	if req.HideAt != nil && strings.TrimSpace(*req.HideAt) != "" {
		v, ok := parseDateTimeRFC3339(*req.HideAt)
		if !ok {
			writeError(w, http.StatusBadRequest, "Invalid hideAt timestamp")
			return
		}
		in.HideAt = v
	}

	mem, err := s.store.CreateMemory(r.Context(), in)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrInvalidMemoryType):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, db.ErrAlreadyExists):
			writeError(w, http.StatusConflict, "Memory already exists")
		default:
			writeError(w, http.StatusInternalServerError, "Failed to create memory")
		}
		return
	}
	resp, assets := buildMemoryResponse(mem)
	s.enrichPresentedAssets(r.Context(), info.User.ID, mem.Assets, assets, presentOptions{})
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleGetMemory(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	mem, err := s.store.GetMemory(r.Context(), r.PathValue("id"), info.User.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Memory not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to query memory")
		return
	}
	resp, assets := buildMemoryResponse(mem)
	s.enrichPresentedAssets(r.Context(), info.User.ID, mem.Assets, assets, presentOptions{})
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleUpdateMemory(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req updateMemoryRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid update memory payload")
		return
	}
	var upd db.MemoryUpdate
	upd.IsSaved = req.IsSaved
	if req.MemoryAt != nil {
		v, ok := parseDateTimeRFC3339(*req.MemoryAt)
		if !ok {
			writeError(w, http.StatusBadRequest, "Invalid memoryAt timestamp")
			return
		}
		upd.MemoryAt = &v
	}
	if req.SeenAt != nil {
		v, ok := parseDateTimeRFC3339(*req.SeenAt)
		if !ok {
			writeError(w, http.StatusBadRequest, "Invalid seenAt timestamp")
			return
		}
		upd.SeenAt = &v
	}
	mem, err := s.store.UpdateMemory(r.Context(), r.PathValue("id"), info.User.ID, upd)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrNotFound):
			writeError(w, http.StatusNotFound, "Memory not found")
		case errors.Is(err, db.ErrAlreadyExists):
			writeError(w, http.StatusConflict, "Memory conflicts with an existing record")
		default:
			writeError(w, http.StatusInternalServerError, "Failed to update memory")
		}
		return
	}
	resp, assets := buildMemoryResponse(mem)
	s.enrichPresentedAssets(r.Context(), info.User.ID, mem.Assets, assets, presentOptions{})
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDeleteMemory(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	if err := s.store.DeleteMemory(r.Context(), r.PathValue("id"), info.User.ID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Memory not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to delete memory")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func toMemoryBulkIDResponses(results []db.MemoryAssetResult) []bulkIDResponseItem {
	out := make([]bulkIDResponseItem, len(results))
	for i, r := range results {
		out[i] = bulkIDResponseItem{
			ID:      r.ID,
			Success: r.Success,
			Error:   r.Error,
		}
	}
	return out
}

func (s *Server) handleAddMemoryAssets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req bulkIDsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid memory assets payload")
		return
	}
	if req.IDs == nil {
		writeError(w, http.StatusBadRequest, "Missing ids array")
		return
	}
	results, err := s.store.AddAssetsToMemory(r.Context(), r.PathValue("id"), info.User.ID, req.IDs)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Memory not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to add assets to memory")
		return
	}
	writeJSON(w, http.StatusOK, toMemoryBulkIDResponses(results))
}

func (s *Server) handleRemoveMemoryAssets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req bulkIDsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid memory assets payload")
		return
	}
	if req.IDs == nil {
		writeError(w, http.StatusBadRequest, "Missing ids array")
		return
	}
	results, err := s.store.RemoveAssetsFromMemory(r.Context(), r.PathValue("id"), info.User.ID, req.IDs)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Memory not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to remove assets from memory")
		return
	}
	writeJSON(w, http.StatusOK, toMemoryBulkIDResponses(results))
}
