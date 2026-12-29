package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/tjx01/lumajar/internal/db"
)

type createStackRequest struct {
	AssetIDs []string `json:"assetIds"`
}

type updateStackRequest struct {
	PrimaryAssetID string `json:"primaryAssetId"`
}

func buildStackResponse(st db.Stack) (map[string]any, []*assetResponseDTO) {
	assets := buildAssetDTOs(st.Assets, false)
	if len(assets) > 0 {
		sum := db.StackSummary{
			ID:             st.ID,
			PrimaryAssetID: st.PrimaryAssetID,
			AssetCount:     len(st.Assets),
		}
		for _, a := range assets {
			a.Stack = buildStackSummaryDTO(sum)
		}
	}
	return map[string]any{
		"assets":         assets,
		"id":             st.ID,
		"primaryAssetId": st.PrimaryAssetID,
	}, assets
}

func (s *Server) handleCreateStack(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req createStackRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid stack create payload")
		return
	}
	if req.AssetIDs == nil {
		writeError(w, http.StatusBadRequest, "Missing assetIds array")
		return
	}

	st, err := s.store.CreateStack(r.Context(), info.User.ID, req.AssetIDs)
	if err != nil {
		if errors.Is(err, db.ErrStackTooFewAssets) {
			writeError(w, http.StatusBadRequest, "Stack requires at least 2 active timeline assets")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to create stack")
		return
	}
	resp, assets := buildStackResponse(st)
	s.enrichPresentedAssets(r.Context(), info.User.ID, st.Assets, assets, presentOptions{SkipStackLookup: true})
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleListStacks(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	primaryAssetID := strings.TrimSpace(r.URL.Query().Get("primaryAssetId"))

	stacks, err := s.store.ListStacks(r.Context(), info.User.ID, primaryAssetID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to list stacks")
		return
	}

	resp := make([]map[string]any, len(stacks))
	var allRows []db.SearchAssetRow
	var allAssets []*assetResponseDTO
	for i, st := range stacks {
		m, assets := buildStackResponse(st)
		allRows = append(allRows, st.Assets...)
		allAssets = append(allAssets, assets...)
		resp[i] = m
	}
	s.enrichPresentedAssets(r.Context(), info.User.ID, allRows, allAssets, presentOptions{SkipStackLookup: true})
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleGetStack(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := r.PathValue("id")

	st, err := s.store.GetStack(r.Context(), id, info.User.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Stack not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to query stack")
		return
	}
	resp, assets := buildStackResponse(st)
	s.enrichPresentedAssets(r.Context(), info.User.ID, st.Assets, assets, presentOptions{SkipStackLookup: true})
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleUpdateStack(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := r.PathValue("id")

	var req updateStackRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid stack update payload")
		return
	}

	st, err := s.store.UpdateStack(r.Context(), id, info.User.ID, req.PrimaryAssetID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Stack not found")
			return
		}
		if errors.Is(err, db.ErrStackPrimaryNotMember) {
			writeError(w, http.StatusBadRequest, "primaryAssetId must belong to the stack")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to update stack")
		return
	}
	resp, assets := buildStackResponse(st)
	s.enrichPresentedAssets(r.Context(), info.User.ID, st.Assets, assets, presentOptions{SkipStackLookup: true})
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDeleteStacks(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req bulkIDsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid delete stacks payload")
		return
	}
	if req.IDs == nil {
		writeError(w, http.StatusBadRequest, "Missing ids array")
		return
	}

	if _, err := s.store.DeleteStacks(r.Context(), info.User.ID, req.IDs); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to delete stacks")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteStack(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := r.PathValue("id")

	deleted, err := s.store.DeleteStacks(r.Context(), info.User.ID, []string{id})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to delete stack")
		return
	}
	if deleted == 0 {
		writeError(w, http.StatusNotFound, "Stack not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRemoveAssetFromStack(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	stackID := r.PathValue("id")
	assetID := r.PathValue("assetId")

	if err := s.store.RemoveAssetFromStack(r.Context(), stackID, info.User.ID, assetID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Stack or asset not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to remove asset from stack")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
