package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/library"
	"github.com/tjx01/lumajar/internal/media"
)

const (
	maxJSONBodyBytes  = 4 << 20 // 4 MiB for bulk check / delete JSON
	maxFormFieldBytes = 64 << 10
)

type bulkUploadCheckRequest struct {
	Assets []struct {
		ID       string `json:"id"`
		Checksum string `json:"checksum"`
	} `json:"assets"`
}

type bulkUploadCheckResult struct {
	ID        string `json:"id"`
	Action    string `json:"action"`
	AssetID   string `json:"assetId,omitempty"`
	IsTrashed *bool  `json:"isTrashed,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func (s *Server) handleBulkUploadCheck(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req bulkUploadCheckRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid bulk upload check payload")
		return
	}
	if req.Assets == nil {
		writeError(w, http.StatusBadRequest, "Missing assets array")
		return
	}

	normalized := make([][]byte, len(req.Assets))
	for i, item := range req.Assets {
		sum, err := media.NormalizeChecksum(item.Checksum)
		if err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("Invalid checksum for item %q", item.ID))
			return
		}
		normalized[i] = sum
	}

	existing, err := s.store.CheckAssetChecksums(r.Context(), normalized)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to check existing assets")
		return
	}

	results := make([]bulkUploadCheckResult, len(req.Assets))
	for i, item := range req.Assets {
		if found, dup := existing[string(normalized[i])]; dup {
			res := bulkUploadCheckResult{
				ID:     item.ID,
				Action: "reject",
				Reason: "duplicate",
			}
			// Only echo assetId/isTrashed to the owning user to avoid leaking other users' IDs.
			if found.OwnerID == info.User.ID {
				trashed := found.DeletedAt != ""
				res.AssetID = found.ID
				res.IsTrashed = &trashed
			}
			results[i] = res
			continue
		}
		results[i] = bulkUploadCheckResult{
			ID:     item.ID,
			Action: "accept",
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"results": results,
	})
}

func (s *Server) handleUploadAsset(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var expectedSum []byte
	if rawSum := strings.TrimSpace(r.Header.Get("x-immich-checksum")); rawSum != "" {
		sum, err := media.NormalizeChecksum(rawSum)
		if err != nil {
			writeError(w, http.StatusBadRequest, "Invalid x-immich-checksum header")
			return
		}
		expectedSum = sum
		if res, dup, err := s.library.CheckUploadChecksum(r.Context(), info.User.ID, expectedSum); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to check asset checksum")
			return
		} else if dup {
			writeIngestResult(w, res)
			return
		}
	}

	mr, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "Expected multipart/form-data upload")
		return
	}

	var (
		tmpPath          string
		actualSum        []byte
		fileSize         int64
		partFileName     string
		partContentType  string
		formFilename     string
		fileCreatedAt    string
		fileModifiedAt   string
		durationStr      string
		isFavorite       bool
		visibility       string
		livePhotoVideoID string
	)
	defer func() {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()

	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "Malformed multipart body")
			return
		}
		name := part.FormName()
		switch name {
		case "assetData":
			if tmpPath != "" {
				_ = part.Close()
				writeError(w, http.StatusBadRequest, "Multiple assetData parts not allowed")
				return
			}
			partFileName = part.FileName()
			partContentType = part.Header.Get("Content-Type")
			tmpPath, actualSum, fileSize, err = s.library.StreamToTemp(part)
			_ = part.Close()
			if err != nil {
				writeError(w, http.StatusInternalServerError, "Failed to store uploaded file")
				return
			}
		case "filename":
			v, err := readSmallField(part)
			if err != nil {
				writeError(w, http.StatusBadRequest, "Invalid filename field")
				return
			}
			formFilename = v
		case "fileCreatedAt":
			v, err := readSmallField(part)
			if err != nil {
				writeError(w, http.StatusBadRequest, "Invalid fileCreatedAt field")
				return
			}
			fileCreatedAt = v
		case "fileModifiedAt":
			v, err := readSmallField(part)
			if err != nil {
				writeError(w, http.StatusBadRequest, "Invalid fileModifiedAt field")
				return
			}
			fileModifiedAt = v
		case "duration":
			v, err := readSmallField(part)
			if err != nil {
				writeError(w, http.StatusBadRequest, "Invalid duration field")
				return
			}
			durationStr = v
		case "isFavorite":
			v, err := readSmallField(part)
			if err != nil {
				writeError(w, http.StatusBadRequest, "Invalid isFavorite field")
				return
			}
			isFavorite = strings.EqualFold(v, "true") || v == "1"
		case "visibility":
			v, err := readSmallField(part)
			if err != nil {
				writeError(w, http.StatusBadRequest, "Invalid visibility field")
				return
			}
			visibility = v
		case "livePhotoVideoId":
			v, err := readSmallField(part)
			if err != nil {
				writeError(w, http.StatusBadRequest, "Invalid livePhotoVideoId field")
				return
			}
			livePhotoVideoID = v
		default:
			_, _ = io.Copy(io.Discard, part)
			_ = part.Close()
		}
	}

	if tmpPath == "" {
		writeError(w, http.StatusBadRequest, "Missing assetData file part")
		return
	}
	if len(expectedSum) > 0 && !bytes.Equal(expectedSum, actualSum) {
		writeError(w, http.StatusBadRequest, "Uploaded file checksum does not match x-immich-checksum")
		return
	}

	createdTime, err := parseISO8601(fileCreatedAt)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid or missing fileCreatedAt")
		return
	}
	modifiedTime, err := parseISO8601(fileModifiedAt)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid or missing fileModifiedAt")
		return
	}

	rawName := formFilename
	if rawName == "" {
		rawName = partFileName
	}
	safeName, err := media.ValidateAndSanitizeFilename(rawName)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid filename: "+err.Error())
		return
	}

	assetType, _, ok := media.ClassifyAsset(safeName, partContentType)
	if !ok {
		writeError(w, http.StatusBadRequest, "Unsupported media format")
		return
	}

	if visibility == "" {
		visibility = "timeline"
	} else if !isValidVisibility(visibility) {
		writeError(w, http.StatusBadRequest, "Invalid visibility value")
		return
	}
	if visibility == "locked" && !s.checkLockedUploadAllowed(w, r, info) {
		return
	}

	var durationPtr *string
	if durationStr != "" {
		ms, err := strconv.Atoi(durationStr)
		if err != nil || ms < 0 {
			writeError(w, http.StatusBadRequest, "Invalid duration value")
			return
		}
		d := strconv.Itoa(ms)
		durationPtr = &d
	}

	res, err := s.library.IngestUpload(r.Context(), library.UploadInput{
		OwnerID:          info.User.ID,
		TmpPath:          tmpPath,
		SafeName:         safeName,
		AssetType:        assetType,
		Checksum:         actualSum,
		FileSize:         fileSize,
		FileCreatedAt:    createdTime,
		FileModifiedAt:   modifiedTime,
		Duration:         durationPtr,
		IsFavorite:       isFavorite,
		Visibility:       visibility,
		LivePhotoVideoID: livePhotoVideoID,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to save asset")
		return
	}
	writeIngestResult(w, res)
}

func writeIngestResult(w http.ResponseWriter, res library.IngestResult) {
	switch res.Status {
	case library.IngestCreated:
		writeJSON(w, http.StatusCreated, map[string]string{
			"id":     res.Asset.ID,
			"status": "created",
		})
	case library.IngestDuplicate:
		writeJSON(w, http.StatusOK, map[string]string{
			"id":     res.Asset.ID,
			"status": "duplicate",
		})
	case library.IngestConflict:
		writeError(w, http.StatusConflict, "Asset already exists")
	default:
		writeError(w, http.StatusInternalServerError, "Unexpected ingest result")
	}
}

func readSmallField(r io.ReadCloser) (string, error) {
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, maxFormFieldBytes+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxFormFieldBytes {
		return "", errors.New("field too large")
	}
	return strings.TrimSpace(string(data)), nil
}

func parseISO8601(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, errors.New("empty timestamp")
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, s)
}

func parseDurationMS(d *string) *int {
	if d == nil || *d == "" {
		return nil
	}
	v, err := strconv.Atoi(*d)
	if err != nil || v < 0 {
		return nil
	}
	return &v
}

func isValidVisibility(v string) bool {
	switch v {
	case "archive", "timeline", "hidden", "locked":
		return true
	default:
		return false
	}
}

func (s *Server) enforceSharedLinkAssetScope(w http.ResponseWriter, r *http.Request, info AuthInfo, assetID string, allowCompanion bool) bool {
	if info.AuthMethod != "shared_link" {
		return true
	}
	if info.SharedLink == nil {
		writeError(w, http.StatusUnauthorized, "Authentication required")
		return false
	}
	exists, isCompanion, ok, err := s.store.CheckSharedLinkAssetScope(r.Context(), *info.SharedLink, assetID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to verify shared link scope")
		return false
	}
	if !exists {
		writeError(w, http.StatusNotFound, "Asset not found")
		return false
	}
	if !ok || (isCompanion && !allowCompanion) {
		writeError(w, http.StatusForbidden, "Asset is outside shared link scope")
		return false
	}
	return true
}

func (s *Server) handleGetAsset(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := r.PathValue("id")
	if !s.enforceSharedLinkAssetScope(w, r, info, id, false) {
		return
	}
	isSharedLink := info.AuthMethod == "shared_link"
	omitExif := isSharedLink && info.SharedLink != nil && !info.SharedLink.ShowMetadata
	s.writeAssetResponseWithOptions(w, r, id, info.User.ID, omitExif, isSharedLink, true)
}

func (s *Server) writeAssetResponse(w http.ResponseWriter, r *http.Request, id, ownerID string, checkLock bool) {
	s.writeAssetResponseWithOptions(w, r, id, ownerID, false, false, checkLock)
}

func (s *Server) writeAssetResponseWithOptions(w http.ResponseWriter, r *http.Request, id, ownerID string, omitExif, stripPrivate, checkLock bool) {
	asset, exif, owner, err := s.store.GetAsset(r.Context(), id, ownerID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Asset not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to query asset")
		return
	}
	if checkLock && !stripPrivate {
		if info, ok := AuthFromContext(r.Context()); ok {
			if !s.checkAssetAccess(w, r, info, asset) {
				return
			}
		}
	}
	resp := s.presentAsset(r.Context(), ownerID, asset, exif, owner, presentOptions{
		Anonymous: stripPrivate,
		OmitExif:  omitExif,
	})
	writeJSON(w, http.StatusOK, resp)
}

// isEditedOnly matches Immich v4.0.1: anonymous shared links always return edited media,
// while authenticated callers default to false unless ?edited=true is explicitly passed.
func isEditedOnly(info AuthInfo, r *http.Request) (bool, bool) {
	if info.AuthMethod == "shared_link" {
		return true, true
	}
	v, ok := parseOptionalBool(r.URL.Query().Get("edited"))
	if !ok {
		return false, false
	}
	if v == nil {
		return false, true
	}
	return *v, true
}

func thumbnailCacheControl(edited bool, c string, isEdited bool) string {
	if !edited {
		return "private, max-age=86400"
	}
	if (!isEdited && c == "0") || (isEdited && c != "" && c != "0") {
		return "private, max-age=86400"
	}
	// Revalidate ETag when edit version is omitted or mismatches current edit state.
	return "private, no-cache"
}

func (s *Server) handleGetAssetThumbnail(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	size := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("size")))
	if size == "" {
		size = "thumbnail"
	}
	switch size {
	case "thumbnail", "preview", "fullsize":
	default:
		writeError(w, http.StatusBadRequest, "Invalid thumbnail size")
		return
	}
	edited, ok := isEditedOnly(info, r)
	if !ok {
		writeError(w, http.StatusBadRequest, "Invalid edited value")
		return
	}
	cacheVer := strings.TrimSpace(r.URL.Query().Get("c"))

	assetID := r.PathValue("id")
	if !s.enforceSharedLinkAssetScope(w, r, info, assetID, false) {
		return
	}
	asset, err := s.store.GetAssetMediaInfo(r.Context(), assetID, info.User.ID)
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

	cacheControl := thumbnailCacheControl(edited, cacheVer, asset.IsEdited())

	const maxEditedThumbAttempts = 3
	for attempt := 0; attempt < maxEditedThumbAttempts; attempt++ {
		if !edited || !asset.IsEdited() {
			break
		}
		editFP, err := s.store.GetActiveAssetEditFingerprint(r.Context(), asset.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to query asset edit state")
			return
		}
		if editFP == 0 {
			asset, err = s.store.GetAssetMediaInfo(r.Context(), assetID, info.User.ID)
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
			cacheControl = thumbnailCacheControl(edited, cacheVer, asset.IsEdited())
			break
		}
		variantSuffix := fmt.Sprintf("-edited-%d", editFP)
		switch s.serveEditedThumbnail(w, r, asset, size, editFP, variantSuffix, cacheControl) {
		case editedThumbServed:
			return
		case editedThumbStale:
			// Concurrent PUT/DELETE changed edit state; reload latest asset and retry so we never return 500.
			asset, err = s.store.GetAssetMediaInfo(r.Context(), assetID, info.User.ID)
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
			cacheControl = thumbnailCacheControl(edited, cacheVer, asset.IsEdited())
			continue
		default:
			writeError(w, http.StatusInternalServerError, "Failed to render edited thumbnail")
			return
		}
	}
	if edited && asset.IsEdited() {
		// Never fall through to unedited bytes when edits remain active.
		writeError(w, http.StatusServiceUnavailable, "Asset edit is updating, please retry")
		return
	}

	// Pick best available cached derivative before falling back.
	var candidates []struct {
		baseDir string
		relPath string
		variant string
		mime    string
	}
	switch size {
	case "thumbnail":
		if asset.ThumbPath != "" {
			candidates = append(candidates, struct{ baseDir, relPath, variant, mime string }{s.cfg.ThumbsDir(), asset.ThumbPath, "thumb-orig", "image/jpeg"})
		}
		if asset.PreviewPath != "" {
			candidates = append(candidates, struct{ baseDir, relPath, variant, mime string }{s.cfg.ThumbsDir(), asset.PreviewPath, "preview-orig", "image/jpeg"})
		}
	case "preview", "fullsize":
		if asset.PreviewPath != "" {
			candidates = append(candidates, struct{ baseDir, relPath, variant, mime string }{s.cfg.ThumbsDir(), asset.PreviewPath, "preview-orig", "image/jpeg"})
		}
		if asset.ThumbPath != "" {
			candidates = append(candidates, struct{ baseDir, relPath, variant, mime string }{s.cfg.ThumbsDir(), asset.ThumbPath, "thumb-orig", "image/jpeg"})
		}
	}

	for _, c := range candidates {
		if s.serveAssetFileWithCache(w, r, asset.ID, c.variant, c.baseDir, c.relPath, c.mime, "", cacheControl) {
			return
		}
	}

	if asset.Type == "VIDEO" {
		data := media.VideoPlaceholderJPEG()
		etag := fmt.Sprintf(`"%s-%s-orig-placeholder"`, asset.ID, size)
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "private, max-age=300")
		w.Header().Set("Content-Type", "image/jpeg")
		http.ServeContent(w, r, "placeholder.jpg", time.Time{}, bytes.NewReader(data))
		return
	}

	absPath, err := s.library.ResolveAssetPath(asset)
	if err != nil || !s.serveAbsoluteFileWithCache(w, r, asset.ID, "orig-"+size, absPath, media.MimeTypeForPath(asset.OriginalFileName), "", cacheControl) {
		writeError(w, http.StatusNotFound, "Asset file not found")
	}
}

type editedThumbResult int

const (
	editedThumbServed editedThumbResult = iota
	editedThumbStale
	editedThumbFailed
)

func (s *Server) serveEditedThumbnail(w http.ResponseWriter, r *http.Request, asset db.Asset, size string, editFP int64, variantSuffix, cacheControl string) editedThumbResult {
	tryServe := func(thumbRel, previewRel string, allowFallback bool) bool {
		var cands []struct {
			rel     string
			variant string
		}
		if size == "thumbnail" {
			if thumbRel != "" {
				cands = append(cands, struct{ rel, variant string }{thumbRel, "thumb" + variantSuffix})
			}
			if allowFallback && previewRel != "" {
				cands = append(cands, struct{ rel, variant string }{previewRel, "preview" + variantSuffix})
			}
		} else {
			// For preview and fullsize, never fall through to the unedited original file.
			if previewRel != "" {
				cands = append(cands, struct{ rel, variant string }{previewRel, "preview" + variantSuffix})
			}
			if allowFallback && thumbRel != "" {
				cands = append(cands, struct{ rel, variant string }{thumbRel, "thumb" + variantSuffix})
			}
		}
		for _, c := range cands {
			if s.serveAssetFileWithCache(w, r, asset.ID, c.variant, s.cfg.ThumbsDir(), c.rel, "image/jpeg", "", cacheControl) {
				return true
			}
		}
		return false
	}

	if tryServe(asset.EditedThumbPath, asset.EditedPreviewPath, false) {
		return editedThumbServed
	}

	rows, err := s.store.GetActiveAssetEdits(r.Context(), asset.ID)
	if err != nil {
		return editedThumbFailed
	}
	if len(rows) == 0 {
		return editedThumbStale
	}
	var rowsFP int64
	for _, row := range rows {
		if row.SyncSeq > rowsFP {
			rowsFP = row.SyncSeq
		}
	}
	if rowsFP != editFP {
		return editedThumbStale
	}
	actions, err := dbEditsToActions(rows)
	if err != nil {
		return editedThumbFailed
	}
	newThumb, newPreview, ok, err := s.library.EnsureEditedCache(r.Context(), asset, rowsFP, actions)
	if err != nil {
		return editedThumbFailed
	}
	if !ok {
		return editedThumbStale
	}
	if tryServe(newThumb, newPreview, true) {
		return editedThumbServed
	}
	return editedThumbStale
}

func (s *Server) handleGetAssetOriginal(w http.ResponseWriter, r *http.Request) {
	s.serveOriginalOrVideo(w, r, false)
}

func (s *Server) handleGetAssetVideoPlayback(w http.ResponseWriter, r *http.Request) {
	s.serveOriginalOrVideo(w, r, true)
}

func (s *Server) serveOriginalOrVideo(w http.ResponseWriter, r *http.Request, videoOnly bool) {
	info, _ := AuthFromContext(r.Context())
	edited := false
	if !videoOnly {
		var ok bool
		edited, ok = isEditedOnly(info, r)
		if !ok {
			writeError(w, http.StatusBadRequest, "Invalid edited value")
			return
		}
	}
	assetID := r.PathValue("id")
	if !s.enforceSharedLinkAssetScope(w, r, info, assetID, videoOnly) {
		return
	}
	asset, err := s.store.GetAssetMediaInfo(r.Context(), assetID, info.User.ID)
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
	if videoOnly && asset.Type != "VIDEO" {
		writeError(w, http.StatusBadRequest, "Asset is not a video")
		return
	}
	if asset.OriginalPath == "" {
		writeError(w, http.StatusNotFound, "Asset file not available")
		return
	}
	if videoOnly && asset.Visibility == "hidden" {
		if s.serveAssetFile(w, r, asset.ID, "live-mp4", s.cfg.ThumbsDir(), media.LivePlaybackFileName(asset.ID), "video/mp4", "") {
			return
		}
	}
	downloadName := ""
	if !videoOnly {
		downloadName = asset.OriginalFileName
		if downloadName == "" {
			downloadName = filepath.Base(asset.OriginalPath)
		}
	}
	cacheControl := "private, max-age=86400"
	if !videoOnly && edited {
		cacheControl = "private, no-cache"
	}
	if !videoOnly && edited && asset.IsEdited() {
		rows, err := s.store.GetActiveAssetEdits(r.Context(), asset.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to query asset edits")
			return
		}
		if len(rows) > 0 {
			var editFP int64
			for _, row := range rows {
				if row.SyncSeq > editFP {
					editFP = row.SyncSeq
				}
			}
			etag := fmt.Sprintf(`"%s-original-edited-%d"`, asset.ID, editFP)
			ext := filepath.Ext(downloadName)
			jpgName := strings.TrimSuffix(downloadName, ext) + ".jpg"
			if inm := r.Header.Get("If-None-Match"); inm != "" && etagMatches(inm, etag) {
				w.Header().Set("ETag", etag)
				w.Header().Set("Cache-Control", cacheControl)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			actions, err := dbEditsToActions(rows)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "Invalid stored asset edits")
				return
			}
			data, err := s.library.RenderEditedOriginal(r.Context(), asset, editFP, actions)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "Failed to render edited image")
				return
			}
			w.Header().Set("ETag", etag)
			w.Header().Set("Cache-Control", cacheControl)
			w.Header().Set("Content-Type", "image/jpeg")
			if cd := mime.FormatMediaType("attachment", map[string]string{"filename": jpgName}); cd != "" {
				w.Header().Set("Content-Disposition", cd)
			}
			http.ServeContent(w, r, jpgName, time.Time{}, bytes.NewReader(data))
			return
		}
	}
	absPath, err := s.library.ResolveAssetPath(asset)
	if err != nil || !s.serveAbsoluteFileWithCache(w, r, asset.ID, "original", absPath, media.MimeTypeForPath(asset.OriginalFileName), downloadName, cacheControl) {
		writeError(w, http.StatusNotFound, "Asset file not found")
	}
}

func etagMatches(header, target string) bool {
	for _, part := range strings.Split(header, ",") {
		p := strings.TrimSpace(part)
		if p == "*" || p == target || strings.TrimPrefix(p, "W/") == target {
			return true
		}
	}
	return false
}

func (s *Server) serveAssetFile(w http.ResponseWriter, r *http.Request, assetID, variant, baseDir, relPath, contentType, downloadName string) bool {
	return s.serveAssetFileWithCache(w, r, assetID, variant, baseDir, relPath, contentType, downloadName, "private, max-age=86400")
}

func (s *Server) serveAssetFileWithCache(w http.ResponseWriter, r *http.Request, assetID, variant, baseDir, relPath, contentType, downloadName, cacheControl string) bool {
	absPath, err := media.SafeJoin(baseDir, relPath)
	if err != nil {
		return false
	}
	return s.serveAbsoluteFileWithCache(w, r, assetID, variant, absPath, contentType, downloadName, cacheControl)
}

func (s *Server) serveAbsoluteFileWithCache(w http.ResponseWriter, r *http.Request, assetID, variant, absPath, contentType, downloadName, cacheControl string) bool {
	f, err := os.Open(absPath)
	if err != nil {
		return false
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		return false
	}

	etag := fmt.Sprintf(`"%s-%s-%d-%d"`, assetID, variant, fi.Size(), fi.ModTime().UnixNano())
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("Content-Type", contentType)
	if downloadName != "" {
		if cd := mime.FormatMediaType("attachment", map[string]string{"filename": downloadName}); cd != "" {
			w.Header().Set("Content-Disposition", cd)
		}
	}
	http.ServeContent(w, r, filepath.Base(absPath), fi.ModTime(), f)
	return true
}

type deleteAssetsRequest struct {
	Force bool     `json:"force"`
	IDs   []string `json:"ids"`
}

func (s *Server) handleDeleteAssets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req deleteAssetsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid delete assets payload")
		return
	}
	if req.IDs == nil {
		writeError(w, http.StatusBadRequest, "Missing ids array")
		return
	}

	deleted, err := s.library.DeleteAssetsWithOptions(r.Context(), info.User.ID, req.IDs, req.Force, info.IsElevated)
	if err != nil {
		if errors.Is(err, db.ErrAssetLocked) {
			writeError(w, http.StatusForbidden, "Locked asset requires elevated session")
			return
		}
		if errors.Is(err, db.ErrExternalAssetReadOnly) {
			writeError(w, http.StatusBadRequest, "External library assets are read-only and cannot be deleted; please archive them instead")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to delete assets")
		return
	}
	if info.IsElevated {
		for _, a := range deleted {
			if a.Visibility == "locked" {
				s.touchPinElevation(r)
				break
			}
		}
	}

	w.WriteHeader(http.StatusNoContent)
}
