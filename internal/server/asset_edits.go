package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/media"
)

type assetEditsCreateDTO struct {
	Edits []assetEditActionItemDTO `json:"edits"`
}

type assetEditActionItemDTO struct {
	Action     string          `json:"action"`
	Parameters json.RawMessage `json:"parameters"`
}

type assetEditActionItemResponseDTO struct {
	ID         string          `json:"id"`
	Action     string          `json:"action"`
	Parameters json.RawMessage `json:"parameters"`
}

type assetEditsResponseDTO struct {
	AssetID string                           `json:"assetId"`
	Edits   []assetEditActionItemResponseDTO `json:"edits"`
}

func decodeStrictJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON content")
	}
	return nil
}

func parseEditActionItem(action string, rawParams json.RawMessage) (media.EditAction, string, error) {
	trimmed := bytes.TrimSpace(rawParams)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return media.EditAction{}, "", errors.New("parameters must be a JSON object")
	}
	switch action {
	case "crop":
		var dto struct {
			X      *int `json:"x"`
			Y      *int `json:"y"`
			Width  *int `json:"width"`
			Height *int `json:"height"`
		}
		if err := decodeStrictJSON(trimmed, &dto); err != nil {
			return media.EditAction{}, "", errors.New("invalid crop parameters")
		}
		if dto.X == nil || dto.Y == nil || dto.Width == nil || dto.Height == nil {
			return media.EditAction{}, "", errors.New("crop parameters require x, y, width, and height")
		}
		p := media.CropParams{X: *dto.X, Y: *dto.Y, Width: *dto.Width, Height: *dto.Height}
		if p.X < 0 || p.Y < 0 || p.Width < 1 || p.Height < 1 {
			return media.EditAction{}, "", errors.New("crop parameters out of range")
		}
		canon, _ := json.Marshal(p)
		return media.EditAction{Action: "crop", Crop: &p}, string(canon), nil
	case "rotate":
		var dto struct {
			Angle *int `json:"angle"`
		}
		if err := decodeStrictJSON(trimmed, &dto); err != nil {
			return media.EditAction{}, "", errors.New("invalid rotate parameters")
		}
		if dto.Angle == nil {
			return media.EditAction{}, "", errors.New("rotate parameters require angle")
		}
		p := media.RotateParams{Angle: *dto.Angle}
		switch p.Angle {
		case 0, 90, 180, 270:
		default:
			return media.EditAction{}, "", errors.New("rotate angle must be 0, 90, 180, or 270")
		}
		canon, _ := json.Marshal(p)
		return media.EditAction{Action: "rotate", Rotate: &p}, string(canon), nil
	case "mirror":
		var dto struct {
			Axis *string `json:"axis"`
		}
		if err := decodeStrictJSON(trimmed, &dto); err != nil {
			return media.EditAction{}, "", errors.New("invalid mirror parameters")
		}
		if dto.Axis == nil {
			return media.EditAction{}, "", errors.New("mirror parameters require axis")
		}
		p := media.MirrorParams{Axis: *dto.Axis}
		if p.Axis != "horizontal" && p.Axis != "vertical" {
			return media.EditAction{}, "", errors.New("mirror axis must be horizontal or vertical")
		}
		canon, _ := json.Marshal(p)
		return media.EditAction{Action: "mirror", Mirror: &p}, string(canon), nil
	default:
		return media.EditAction{}, "", errors.New("edit action must be crop, rotate, or mirror")
	}
}

func dbEditsToActions(rows []db.AssetEdit) ([]media.EditAction, error) {
	actions := make([]media.EditAction, 0, len(rows))
	for _, row := range rows {
		a, _, err := parseEditActionItem(row.Action, json.RawMessage(row.ParametersJSON))
		if err != nil {
			return nil, err
		}
		actions = append(actions, a)
	}
	return actions, nil
}

func buildAssetEditsResponse(assetID string, rows []db.AssetEdit) assetEditsResponseDTO {
	edits := make([]assetEditActionItemResponseDTO, len(rows))
	for i, row := range rows {
		raw := json.RawMessage(row.ParametersJSON)
		if len(raw) == 0 {
			raw = json.RawMessage("{}")
		}
		edits[i] = assetEditActionItemResponseDTO{
			ID:         row.ID,
			Action:     row.Action,
			Parameters: raw,
		}
	}
	return assetEditsResponseDTO{
		AssetID: assetID,
		Edits:   edits,
	}
}

func (s *Server) handleGetAssetEdits(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	assetID := r.PathValue("id")
	asset, _, _, err := s.store.GetAsset(r.Context(), assetID, info.User.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Asset not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to query asset")
		return
	}
	if !s.checkAssetAccess(w, r, info, asset) {
		return
	}
	rows, err := s.store.GetActiveAssetEdits(r.Context(), asset.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query asset edits")
		return
	}
	writeJSON(w, http.StatusOK, buildAssetEditsResponse(asset.ID, rows))
}

func (s *Server) handlePutAssetEdits(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	assetID := r.PathValue("id")
	asset, _, _, err := s.store.GetAsset(r.Context(), assetID, info.User.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Asset not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to query asset")
		return
	}
	if !s.checkAssetAccess(w, r, info, asset) {
		return
	}
	if asset.Type != "IMAGE" {
		writeError(w, http.StatusBadRequest, "Only image assets can be edited")
		return
	}

	var req assetEditsCreateDTO
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid asset edits payload")
		return
	}
	if len(req.Edits) == 0 {
		writeError(w, http.StatusBadRequest, "edits must contain at least one action")
		return
	}
	if len(req.Edits) > media.MaxEditActions {
		writeError(w, http.StatusBadRequest, "edits exceeds maximum action count")
		return
	}

	actions := make([]media.EditAction, 0, len(req.Edits))
	inputs := make([]db.AssetEditInput, 0, len(req.Edits))
	for _, item := range req.Edits {
		act, canon, err := parseEditActionItem(item.Action, item.Parameters)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		actions = append(actions, act)
		inputs = append(inputs, db.AssetEditInput{
			Action:         act.Action,
			ParametersJSON: canon,
		})
	}

	created, err := s.library.ApplyAssetEdits(r.Context(), asset, actions, inputs)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrNotFound):
			writeError(w, http.StatusNotFound, "Asset not found")
		case errors.Is(err, media.ErrInvalidEdit), errors.Is(err, media.ErrFFmpegRequired):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "Failed to apply asset edits")
		}
		return
	}
	writeJSON(w, http.StatusOK, buildAssetEditsResponse(asset.ID, created))
}

func (s *Server) handleDeleteAssetEdits(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	assetID := r.PathValue("id")
	asset, _, _, err := s.store.GetAsset(r.Context(), assetID, info.User.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Asset not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to query asset")
		return
	}
	if !s.checkAssetAccess(w, r, info, asset) {
		return
	}
	if err := s.library.DeleteAssetEdits(r.Context(), asset); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Asset not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to delete asset edits")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
