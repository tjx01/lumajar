package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/tjx01/lumajar/internal/db"
)

func buildTagResponse(t db.Tag) tagResponseDTO {
	return tagResponseDTO{
		Color:     t.Color,
		CreatedAt: t.CreatedAt,
		ID:        t.ID,
		Name:      t.Name,
		ParentID:  t.ParentID,
		UpdatedAt: t.UpdatedAt,
		Value:     t.Value,
	}
}

func buildTagResponses(tags []db.Tag) []tagResponseDTO {
	out := make([]tagResponseDTO, len(tags))
	for i, t := range tags {
		out[i] = buildTagResponse(t)
	}
	return out
}

type createTagRequest struct {
	Name     json.RawMessage     `json:"name"`
	Color    nullableStringPatch `json:"color"`
	ParentID nullableStringPatch `json:"parentId"`
}

type upsertTagsRequest struct {
	Tags []string `json:"tags"`
}

type updateTagRequest struct {
	Name  json.RawMessage     `json:"name"`
	Color nullableStringPatch `json:"color"`
}

type tagBulkAssetsRequest struct {
	TagIDs   []string `json:"tagIds"`
	AssetIDs []string `json:"assetIds"`
}

type tagsForAssetsRequest struct {
	AssetIDs []string `json:"assetIds"`
}

type tagsForAssetsResponseItem struct {
	TagID    string   `json:"tagId"`
	AssetIDs []string `json:"assetIds"`
}

func parseRequiredNonNullString(raw json.RawMessage) (string, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

func parseOptionalNonNullString(raw json.RawMessage) (set bool, val string, ok bool) {
	if len(raw) == 0 {
		return false, "", true
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return false, "", true
	}
	if trimmed == "null" {
		return true, "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return true, "", false
	}
	return true, s, true
}

func writeTagDBError(w http.ResponseWriter, err error, fallback string) {
	switch {
	case errors.Is(err, db.ErrTagInvalidName):
		writeError(w, http.StatusBadRequest, "Tag name must be non-empty and cannot contain '/'")
	case errors.Is(err, db.ErrTagInvalidColor):
		writeError(w, http.StatusBadRequest, "Tag color must be a valid hex color")
	case errors.Is(err, db.ErrTagConflict):
		writeError(w, http.StatusBadRequest, "Tag already exists")
	case errors.Is(err, db.ErrTagParentNotFound):
		writeError(w, http.StatusNotFound, "Parent tag not found")
	case errors.Is(err, db.ErrAssetLocked):
		writeError(w, http.StatusForbidden, "Locked asset requires elevated session")
	case errors.Is(err, db.ErrNotFound):
		writeError(w, http.StatusNotFound, "Tag not found")
	default:
		writeError(w, http.StatusInternalServerError, fallback)
	}
}

func (s *Server) handleListTags(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	tags, err := s.store.ListTags(r.Context(), info.User.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to list tags")
		return
	}
	writeJSON(w, http.StatusOK, buildTagResponses(tags))
}

func (s *Server) handleCreateTag(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req createTagRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid create tag payload")
		return
	}
	name, ok := parseRequiredNonNullString(req.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, "Tag name is required and must be a string")
		return
	}
	color := ""
	if req.Color.set {
		color = req.Color.val
	}
	parentID := ""
	if req.ParentID.set {
		parentID = req.ParentID.val
	}

	tag, err := s.store.CreateTag(r.Context(), info.User.ID, name, color, parentID)
	if err != nil {
		writeTagDBError(w, err, "Failed to create tag")
		return
	}
	writeJSON(w, http.StatusCreated, buildTagResponse(tag))
}

func (s *Server) handleUpsertTags(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req upsertTagsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid upsert tags payload")
		return
	}
	if req.Tags == nil {
		writeError(w, http.StatusBadRequest, "Missing tags array")
		return
	}
	tags, err := s.store.UpsertTags(r.Context(), info.User.ID, req.Tags)
	if err != nil {
		writeTagDBError(w, err, "Failed to upsert tags")
		return
	}
	writeJSON(w, http.StatusOK, buildTagResponses(tags))
}

func (s *Server) handleGetTag(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	tag, err := s.store.GetTag(r.Context(), r.PathValue("id"), info.User.ID)
	if err != nil {
		writeTagDBError(w, err, "Failed to query tag")
		return
	}
	writeJSON(w, http.StatusOK, buildTagResponse(tag))
}

func (s *Server) handleUpdateTag(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req updateTagRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid update tag payload")
		return
	}
	nameSet, name, ok := parseOptionalNonNullString(req.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, "Tag name must be a non-empty string without '/'")
		return
	}
	tag, err := s.store.UpdateTag(r.Context(), r.PathValue("id"), info.User.ID, nameSet, name, req.Color.set, req.Color.val)
	if err != nil {
		writeTagDBError(w, err, "Failed to update tag")
		return
	}
	writeJSON(w, http.StatusOK, buildTagResponse(tag))
}

func (s *Server) handleDeleteTag(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	if err := s.store.DeleteTag(r.Context(), r.PathValue("id"), info.User.ID); err != nil {
		writeTagDBError(w, err, "Failed to delete tag")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func toTagBulkIDResponses(results []db.TagAssetResult) []bulkIDResponseItem {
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

func (s *Server) handleTagAssets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req bulkIDsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid tag assets payload")
		return
	}
	if req.IDs == nil {
		writeError(w, http.StatusBadRequest, "Missing ids array")
		return
	}
	results, touchedLocked, err := s.store.TagAssetsScoped(r.Context(), r.PathValue("id"), info.User.ID, req.IDs, info.IsElevated)
	if err != nil {
		writeTagDBError(w, err, "Failed to tag assets")
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}
	writeJSON(w, http.StatusOK, toTagBulkIDResponses(results))
}

func (s *Server) handleUntagAssets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req bulkIDsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid untag assets payload")
		return
	}
	if req.IDs == nil {
		writeError(w, http.StatusBadRequest, "Missing ids array")
		return
	}
	results, touchedLocked, err := s.store.UntagAssetsScoped(r.Context(), r.PathValue("id"), info.User.ID, req.IDs, info.IsElevated)
	if err != nil {
		writeTagDBError(w, err, "Failed to untag assets")
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}
	writeJSON(w, http.StatusOK, toTagBulkIDResponses(results))
}

func (s *Server) handleBulkTagAssets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req tagBulkAssetsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid bulk tag assets payload")
		return
	}
	if req.TagIDs == nil || req.AssetIDs == nil {
		writeError(w, http.StatusBadRequest, "tagIds and assetIds arrays are required")
		return
	}
	count, touchedLocked, err := s.store.BulkTagAssetsScoped(r.Context(), info.User.ID, req.TagIDs, req.AssetIDs, info.IsElevated)
	if err != nil {
		writeTagDBError(w, err, "Failed to bulk tag assets")
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}
	writeJSON(w, http.StatusOK, map[string]int{"count": count})
}

func (s *Server) handleBulkUntagAssets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req tagBulkAssetsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid bulk untag assets payload")
		return
	}
	if req.TagIDs == nil || req.AssetIDs == nil {
		writeError(w, http.StatusBadRequest, "tagIds and assetIds arrays are required")
		return
	}
	count, touchedLocked, err := s.store.BulkUntagAssetsScoped(r.Context(), info.User.ID, req.TagIDs, req.AssetIDs, info.IsElevated)
	if err != nil {
		writeTagDBError(w, err, "Failed to bulk untag assets")
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}
	writeJSON(w, http.StatusOK, map[string]int{"count": count})
}

func (s *Server) handleQueryTagsForAssets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req tagsForAssetsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid tags search payload")
		return
	}
	if len(req.AssetIDs) == 0 || len(req.AssetIDs) > 10000 {
		writeError(w, http.StatusBadRequest, "assetIds must contain between 1 and 10000 items")
		return
	}
	items, touchedLocked, err := s.store.QueryTagsForAssetsScoped(r.Context(), info.User.ID, req.AssetIDs, info.IsElevated)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query tags for assets")
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}
	resp := make([]tagsForAssetsResponseItem, len(items))
	for i, it := range items {
		resp[i] = tagsForAssetsResponseItem{
			TagID:    it.TagID,
			AssetIDs: it.AssetIDs,
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
