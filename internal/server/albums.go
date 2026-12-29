package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/tjx01/lumajar/internal/db"
)

type createAlbumRequest struct {
	AlbumName   string   `json:"albumName"`
	Description *string  `json:"description"`
	AssetIDs    []string `json:"assetIds"`
}

type updateAlbumRequest struct {
	AlbumName             *string         `json:"albumName"`
	Description           json.RawMessage `json:"description"`
	AlbumThumbnailAssetID json.RawMessage `json:"albumThumbnailAssetId"`
	Order                 *string         `json:"order"`
	IsPinned              *bool           `json:"isPinned"`
	IsActivityEnabled     *bool           `json:"isActivityEnabled"`
}

type bulkIDResponseItem struct {
	ID      string `json:"id"`
	Success bool   `json:"success"`
	Error   string `json:"error,omitempty"`
}

func buildAlbumResponse(a db.Album, owner db.User) map[string]any {
	resp := map[string]any{
		"id":                    a.ID,
		"albumName":             a.Name,
		"albumThumbnailAssetId": nullableString(a.ResolvedThumbnailAssetID),
		"albumUsers": []map[string]any{
			{
				"role": "owner",
				"user": map[string]any{
					"avatarColor":      owner.EffectiveAvatarColor(),
					"email":            owner.Email,
					"id":               owner.ID,
					"name":             nullableString(owner.Name),
					"profileChangedAt": owner.EffectiveProfileChangedAt(),
					"profileImagePath": nullableString(owner.ProfileImagePath),
				},
			},
		},
		"assetCount":        a.AssetCount,
		"createdAt":         a.CreatedAt,
		"description":       nullableString(a.Description),
		"hasSharedLink":     a.HasSharedLink,
		"isActivityEnabled": a.IsActivityEnabled,
		"isPinned":          a.IsPinned,
		"order":             a.Order,
		"shared":            false,
		"updatedAt":         a.UpdatedAt,
	}
	if a.StartDate != "" {
		resp["startDate"] = a.StartDate
	}
	if a.EndDate != "" {
		resp["endDate"] = a.EndDate
	}
	if a.LastModifiedAssetTimestamp != "" {
		resp["lastModifiedAssetTimestamp"] = a.LastModifiedAssetTimestamp
	}
	return resp
}

func toBulkIDResponses(results []db.AlbumAssetResult) []bulkIDResponseItem {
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

func (s *Server) handleListAlbums(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	q := r.URL.Query()

	albums, err := s.store.ListAlbums(r.Context(), db.AlbumFilter{
		OwnerID: info.User.ID,
		AssetID: q.Get("assetId"),
		Name:    q.Get("name"),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to list albums")
		return
	}

	out := make([]map[string]any, len(albums))
	for i, a := range albums {
		out[i] = buildAlbumResponse(a, info.User)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateAlbum(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req createAlbumRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid create album payload")
		return
	}
	name := strings.TrimSpace(req.AlbumName)
	if name == "" {
		writeError(w, http.StatusBadRequest, "albumName is required")
		return
	}
	var desc string
	if req.Description != nil {
		desc = *req.Description
	}

	album, err := s.store.CreateAlbum(r.Context(), info.User.ID, name, desc, req.AssetIDs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to create album")
		return
	}
	s.emitAlbumUpdate(info.User.ID, album.ID)
	writeJSON(w, http.StatusCreated, buildAlbumResponse(album, info.User))
}

func (s *Server) handleGetAlbum(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	albumID := r.PathValue("id")
	owner := info.User
	if info.AuthMethod == "shared_link" {
		if info.SharedLink == nil || info.SharedLink.Type != "ALBUM" || info.SharedLink.AlbumID != albumID {
			writeError(w, http.StatusForbidden, "Album is outside shared link scope")
			return
		}
		var err error
		owner, err = s.store.GetUserByID(r.Context(), info.SharedLink.UserID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to query album owner")
			return
		}
	}
	album, err := s.store.GetAlbum(r.Context(), albumID, owner.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Album not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to query album")
		return
	}
	writeJSON(w, http.StatusOK, buildAlbumResponse(album, owner))
}

func (s *Server) handleUpdateAlbum(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req updateAlbumRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid update album payload")
		return
	}

	var upd db.AlbumUpdate
	if req.AlbumName != nil {
		name := strings.TrimSpace(*req.AlbumName)
		if name == "" {
			writeError(w, http.StatusBadRequest, "albumName cannot be empty")
			return
		}
		upd.Name = &name
	}
	if len(req.Description) > 0 {
		raw := strings.TrimSpace(string(req.Description))
		if raw == "null" {
			empty := ""
			upd.Description = &empty
		} else {
			var desc string
			if err := json.Unmarshal(req.Description, &desc); err != nil {
				writeError(w, http.StatusBadRequest, "Invalid description value")
				return
			}
			upd.Description = &desc
		}
	}
	if len(req.AlbumThumbnailAssetID) > 0 {
		raw := strings.TrimSpace(string(req.AlbumThumbnailAssetID))
		if raw == "null" {
			empty := ""
			upd.ThumbnailAssetID = &empty
		} else {
			var thumbID string
			if err := json.Unmarshal(req.AlbumThumbnailAssetID, &thumbID); err != nil {
				writeError(w, http.StatusBadRequest, "Invalid albumThumbnailAssetId value")
				return
			}
			upd.ThumbnailAssetID = &thumbID
		}
	}
	if req.Order != nil {
		order := strings.ToLower(strings.TrimSpace(*req.Order))
		if order != "asc" && order != "desc" {
			writeError(w, http.StatusBadRequest, "Invalid order value")
			return
		}
		upd.Order = &order
	}
	upd.IsPinned = req.IsPinned
	upd.IsActivityEnabled = req.IsActivityEnabled

	album, err := s.store.UpdateAlbum(r.Context(), r.PathValue("id"), info.User.ID, upd)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrNotFound):
			writeError(w, http.StatusNotFound, "Album not found")
		case errors.Is(err, db.ErrInvalidAlbumOrder), errors.Is(err, db.ErrInvalidThumbnail):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "Failed to update album")
		}
		return
	}
	s.emitAlbumUpdate(info.User.ID, album.ID)
	writeJSON(w, http.StatusOK, buildAlbumResponse(album, info.User))
}

func (s *Server) handleDeleteAlbum(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	albumID := r.PathValue("id")
	if err := s.store.DeleteAlbum(r.Context(), albumID, info.User.ID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Album not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to delete album")
		return
	}
	s.emitAlbumUpdate(info.User.ID, albumID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAddAlbumAssets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req bulkIDsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid album assets payload")
		return
	}
	if req.IDs == nil {
		writeError(w, http.StatusBadRequest, "Missing ids array")
		return
	}

	albumID := r.PathValue("id")
	results, err := s.store.AddAssetsToAlbum(r.Context(), albumID, info.User.ID, req.IDs)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Album not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to add assets to album")
		return
	}
	for _, res := range results {
		if res.Success {
			s.emitAlbumUpdate(info.User.ID, albumID)
			break
		}
	}
	writeJSON(w, http.StatusOK, toBulkIDResponses(results))
}

type albumsAddAssetsRequest struct {
	AlbumIDs []string `json:"albumIds"`
	AssetIDs []string `json:"assetIds"`
}

type albumsAddAssetsResponse struct {
	Success bool   `json:"success"`
	Error   string `json:"error,omitempty"`
}

func (s *Server) handleAddAssetsToAlbums(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req albumsAddAssetsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid albums assets payload")
		return
	}
	if len(req.AlbumIDs) == 0 || len(req.AssetIDs) == 0 {
		writeError(w, http.StatusBadRequest, "albumIds and assetIds must be non-empty arrays")
		return
	}

	errReason, updatedAlbums, err := s.store.AddAssetsToAlbums(r.Context(), info.User.ID, req.AlbumIDs, req.AssetIDs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to add assets to albums")
		return
	}
	if errReason != "" {
		writeJSON(w, http.StatusOK, albumsAddAssetsResponse{
			Success: false,
			Error:   errReason,
		})
		return
	}
	for _, albumID := range updatedAlbums {
		s.emitAlbumUpdate(info.User.ID, albumID)
	}
	writeJSON(w, http.StatusOK, albumsAddAssetsResponse{Success: true})
}

func (s *Server) handleGetAlbumStatistics(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	owned, err := s.store.GetAlbumStatistics(r.Context(), info.User.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query album statistics")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{
		"owned":     owned,
		"shared":    0,
		"notShared": owned,
	})
}

func (s *Server) handleGetAlbumMapMarkers(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	albumID := r.PathValue("id")
	ownerID := info.User.ID
	if info.AuthMethod == "shared_link" {
		if info.SharedLink == nil || info.SharedLink.Type != "ALBUM" || info.SharedLink.AlbumID != albumID {
			writeError(w, http.StatusForbidden, "Album is outside shared link scope")
			return
		}
		ownerID = info.SharedLink.UserID
	}

	exists, err := s.store.AlbumExistsForOwner(r.Context(), albumID, ownerID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to verify album")
		return
	}
	if !exists {
		writeError(w, http.StatusNotFound, "Album not found")
		return
	}

	markers, err := s.store.ListAlbumMapMarkers(r.Context(), albumID, ownerID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query album map markers")
		return
	}
	out := make([]mapMarkerDTO, len(markers))
	for i, m := range markers {
		out[i] = mapMarkerDTO{
			City:    nullableString(m.City),
			Country: nullableString(m.Country),
			ID:      m.ID,
			Lat:     m.Lat,
			Lon:     m.Lon,
			State:   nullableString(m.State),
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleRemoveAlbumAssets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req bulkIDsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid album assets payload")
		return
	}
	if req.IDs == nil {
		writeError(w, http.StatusBadRequest, "Missing ids array")
		return
	}

	albumID := r.PathValue("id")
	results, err := s.store.RemoveAssetsFromAlbum(r.Context(), albumID, info.User.ID, req.IDs)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Album not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to remove assets from album")
		return
	}
	for _, res := range results {
		if res.Success {
			s.emitAlbumUpdate(info.User.ID, albumID)
			break
		}
	}
	writeJSON(w, http.StatusOK, toBulkIDResponses(results))
}
