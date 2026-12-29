package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode"

	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/library"
	"github.com/tjx01/lumajar/internal/media"
)

const (
	maxAssetMetadataKeyBytes = 128
	maxAssetJobBatchSize     = 500
)

type assetMetadataBulkUpsertRequest struct {
	Items []assetMetadataBulkUpsertItem `json:"items"`
}

type assetMetadataBulkUpsertItem struct {
	AssetID string          `json:"assetId"`
	Key     string          `json:"key"`
	Value   json.RawMessage `json:"value"`
}

type assetMetadataBulkDeleteRequest struct {
	Items []assetMetadataBulkDeleteItem `json:"items"`
}

type assetMetadataBulkDeleteItem struct {
	AssetID string `json:"assetId"`
	Key     string `json:"key"`
}

type assetMetadataUpsertRequest struct {
	Items []assetMetadataUpsertItem `json:"items"`
}

type assetMetadataUpsertItem struct {
	Key   string          `json:"key"`
	Value json.RawMessage `json:"value"`
}

type assetMetadataResponse struct {
	Key       string          `json:"key"`
	UpdatedAt string          `json:"updatedAt"`
	Value     json.RawMessage `json:"value"`
}

type assetMetadataBulkResponse struct {
	AssetID   string          `json:"assetId"`
	Key       string          `json:"key"`
	UpdatedAt string          `json:"updatedAt"`
	Value     json.RawMessage `json:"value"`
}

func validateMetadataKey(raw string) (string, error) {
	key := strings.TrimSpace(raw)
	if len(key) < 1 || len(key) > maxAssetMetadataKeyBytes {
		return "", errors.New("metadata key must be 1 to 128 bytes")
	}
	if strings.ContainsAny(key, `/\`) {
		return "", errors.New("metadata key must not contain '/' or '\\'")
	}
	for _, r := range key {
		if unicode.IsControl(r) {
			return "", errors.New("metadata key must not contain control characters")
		}
	}
	return key, nil
}

func canonicalizeMetadataValue(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", errors.New("metadata value must be a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return "", errors.New("metadata value must be a valid JSON object")
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return "", errors.New("metadata value must be a single JSON object")
	}
	canonical, err := json.Marshal(obj)
	if err != nil {
		return "", errors.New("failed to encode metadata value")
	}
	if len(canonical) > db.MaxAssetMetadataValueBytes {
		return "", fmt.Errorf("metadata value exceeds %d bytes", db.MaxAssetMetadataValueBytes)
	}
	return string(canonical), nil
}

func writeMetadataStoreError(w http.ResponseWriter, err error, fallbackMsg string) {
	switch {
	case errors.Is(err, db.ErrNotFound):
		writeError(w, http.StatusNotFound, "Asset not found")
	case errors.Is(err, db.ErrAssetLocked):
		writeError(w, http.StatusForbidden, "Locked asset requires elevated session")
	case errors.Is(err, db.ErrMetadataKeyLimitExceeded):
		writeError(w, http.StatusBadRequest, fmt.Sprintf("Asset cannot exceed %d metadata keys", db.MaxAssetMetadataKeys))
	default:
		writeError(w, http.StatusInternalServerError, fallbackMsg)
	}
}

func buildAssetMetadataResponses(rows []db.AssetMetadata) []assetMetadataResponse {
	out := make([]assetMetadataResponse, len(rows))
	for i, m := range rows {
		out[i] = assetMetadataResponse{
			Key:       m.Key,
			UpdatedAt: m.UpdatedAt,
			Value:     json.RawMessage(m.ValueJSON),
		}
	}
	return out
}

func buildAssetMetadataBulkResponses(rows []db.AssetMetadata) []assetMetadataBulkResponse {
	out := make([]assetMetadataBulkResponse, len(rows))
	for i, m := range rows {
		out[i] = assetMetadataBulkResponse{
			AssetID:   m.AssetID,
			Key:       m.Key,
			UpdatedAt: m.UpdatedAt,
			Value:     json.RawMessage(m.ValueJSON),
		}
	}
	return out
}

func (s *Server) handleUpdateAssetMetadata(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req assetMetadataBulkUpsertRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid asset metadata payload")
		return
	}
	if req.Items == nil {
		writeError(w, http.StatusBadRequest, "Missing items array")
		return
	}
	if len(req.Items) == 0 {
		writeJSON(w, http.StatusOK, []assetMetadataBulkResponse{})
		return
	}

	items := make([]db.AssetMetadataUpsertItem, len(req.Items))
	for i, raw := range req.Items {
		assetID := strings.TrimSpace(raw.AssetID)
		if assetID == "" {
			writeError(w, http.StatusBadRequest, "Missing assetId in metadata item")
			return
		}
		key, err := validateMetadataKey(raw.Key)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		val, err := canonicalizeMetadataValue(raw.Value)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		items[i] = db.AssetMetadataUpsertItem{
			AssetID:   assetID,
			Key:       key,
			ValueJSON: val,
		}
	}

	rows, touchedLocked, err := s.store.UpsertAssetMetadataBulk(r.Context(), info.User.ID, items, info.IsElevated)
	if err != nil {
		writeMetadataStoreError(w, err, "Failed to update asset metadata")
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}
	writeJSON(w, http.StatusOK, buildAssetMetadataBulkResponses(rows))
}

func (s *Server) handleDeleteAssetMetadata(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req assetMetadataBulkDeleteRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid asset metadata delete payload")
		return
	}
	if req.Items == nil {
		writeError(w, http.StatusBadRequest, "Missing items array")
		return
	}
	if len(req.Items) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	items := make([]db.AssetMetadataRef, len(req.Items))
	for i, raw := range req.Items {
		assetID := strings.TrimSpace(raw.AssetID)
		if assetID == "" {
			writeError(w, http.StatusBadRequest, "Missing assetId in metadata item")
			return
		}
		key, err := validateMetadataKey(raw.Key)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		items[i] = db.AssetMetadataRef{AssetID: assetID, Key: key}
	}

	touchedLocked, err := s.store.DeleteAssetMetadataBulk(r.Context(), info.User.ID, items, info.IsElevated)
	if err != nil {
		writeMetadataStoreError(w, err, "Failed to delete asset metadata")
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListAssetMetadata(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	assetID := strings.TrimSpace(r.PathValue("id"))

	rows, touchedLocked, err := s.store.ListAssetMetadata(r.Context(), info.User.ID, assetID, info.IsElevated)
	if err != nil {
		writeMetadataStoreError(w, err, "Failed to query asset metadata")
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}
	writeJSON(w, http.StatusOK, buildAssetMetadataResponses(rows))
}

func (s *Server) handleUpsertAssetMetadata(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	assetID := strings.TrimSpace(r.PathValue("id"))

	var req assetMetadataUpsertRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid asset metadata payload")
		return
	}
	if req.Items == nil {
		writeError(w, http.StatusBadRequest, "Missing items array")
		return
	}

	if len(req.Items) == 0 {
		touchedLocked, err := s.store.CheckAssetAccess(r.Context(), info.User.ID, assetID, info.IsElevated)
		if err != nil {
			writeMetadataStoreError(w, err, "Failed to verify asset access")
			return
		}
		if touchedLocked {
			s.touchPinElevation(r)
		}
		writeJSON(w, http.StatusOK, []assetMetadataResponse{})
		return
	}

	items := make([]db.AssetMetadataUpsertItem, len(req.Items))
	for i, raw := range req.Items {
		key, err := validateMetadataKey(raw.Key)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		val, err := canonicalizeMetadataValue(raw.Value)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		items[i] = db.AssetMetadataUpsertItem{
			AssetID:   assetID,
			Key:       key,
			ValueJSON: val,
		}
	}

	rows, touchedLocked, err := s.store.UpsertAssetMetadataBulk(r.Context(), info.User.ID, items, info.IsElevated)
	if err != nil {
		writeMetadataStoreError(w, err, "Failed to update asset metadata")
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}
	writeJSON(w, http.StatusOK, buildAssetMetadataResponses(rows))
}

func (s *Server) handleGetAssetMetadataKey(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	assetID := strings.TrimSpace(r.PathValue("id"))
	key, err := validateMetadataKey(r.PathValue("key"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	m, touchedLocked, err := s.store.GetAssetMetadataKey(r.Context(), info.User.ID, assetID, key, info.IsElevated)
	if touchedLocked {
		s.touchPinElevation(r)
	}
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Asset metadata not found")
			return
		}
		writeMetadataStoreError(w, err, "Failed to query asset metadata")
		return
	}
	writeJSON(w, http.StatusOK, assetMetadataResponse{
		Key:       m.Key,
		UpdatedAt: m.UpdatedAt,
		Value:     json.RawMessage(m.ValueJSON),
	})
}

func (s *Server) handleDeleteAssetMetadataKey(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	assetID := strings.TrimSpace(r.PathValue("id"))
	key, err := validateMetadataKey(r.PathValue("key"))
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	touchedLocked, err := s.store.DeleteAssetMetadataBulk(r.Context(), info.User.ID, []db.AssetMetadataRef{
		{AssetID: assetID, Key: key},
	}, info.IsElevated)
	if err != nil {
		writeMetadataStoreError(w, err, "Failed to delete asset metadata")
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}
	w.WriteHeader(http.StatusNoContent)
}

type assetJobsRequest struct {
	AssetIDs []string `json:"assetIds"`
	Name     string   `json:"name"`
}

func (s *Server) handleMediaComplete(job media.Job) {
	if !job.EmitUpdate || job.OwnerID == "" || s.library == nil {
		return
	}
	s.library.Emit(library.Event{
		Kind:     library.EventAssetUpdate,
		OwnerID:  job.OwnerID,
		AssetIDs: []string{job.AssetID},
	})
}

func (s *Server) handleAssetJobs(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req assetJobsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid asset jobs payload")
		return
	}
	switch req.Name {
	case "refresh-faces", "refresh-metadata", "regenerate-thumbnail", "transcode-video":
	default:
		writeError(w, http.StatusBadRequest, "Invalid asset job name")
		return
	}

	uniqueIDs := dedupeTrimmedIDs(req.AssetIDs)
	if len(uniqueIDs) < 1 || len(uniqueIDs) > maxAssetJobBatchSize {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("assetIds must contain between 1 and %d unique assets", maxAssetJobBatchSize))
		return
	}

	assets, hasLocked, err := s.store.GetAssetsForJobs(r.Context(), info.User.ID, uniqueIDs, info.IsElevated)
	if err != nil {
		writeMetadataStoreError(w, err, "Failed to verify assets for job")
		return
	}
	if hasLocked {
		s.touchPinElevation(r)
	}

	switch req.Name {
	case "regenerate-thumbnail":
		// Try non-blocking first so normal batches are already queued before immediate Server.Close().
		pending, err := s.library.RegenerateThumbnails(r.Context(), info.User.ID, uniqueIDs, assets)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to clear existing thumbnails")
			return
		}
		if len(pending) > 0 {
			s.tasks.run(func(ctx context.Context) {
				s.library.EnqueueMediaBatchBlocking(ctx, pending)
			})
		}
	case "refresh-metadata":
		batch := make([]db.Asset, len(assets))
		copy(batch, assets)
		s.tasks.run(func(ctx context.Context) {
			s.library.RefreshAssetsMetadata(ctx, info.User.ID, batch)
		})
	case "refresh-faces", "transcode-video":
		// Supported as safe no-ops after validation per ADR-0006.
	}

	w.WriteHeader(http.StatusNoContent)
}

func dedupeTrimmedIDs(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
