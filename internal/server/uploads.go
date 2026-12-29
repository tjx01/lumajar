package server

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/library"
	"github.com/tjx01/lumajar/internal/media"
)

const (
	uploadSessionTTL     = 24 * time.Hour
	uploadOrphanGrace    = time.Hour
	acceptPatchMediaType = "application/partial-upload"
	uploadCopyBufBytes   = 64 << 10
)

var uuidV4Regexp = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-4[0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)

type uploadCoordinator struct {
	mu       sync.Mutex
	locks    map[string]*uploadLockEntry
	inFlight map[string]int
}

type uploadLockEntry struct {
	mu   sync.Mutex
	refs int
}

func newUploadCoordinator() *uploadCoordinator {
	return &uploadCoordinator{
		locks:    make(map[string]*uploadLockEntry),
		inFlight: make(map[string]int),
	}
}

func (c *uploadCoordinator) lockSession(id string) func() {
	c.mu.Lock()
	entry, ok := c.locks[id]
	if !ok {
		entry = &uploadLockEntry{}
		c.locks[id] = entry
	}
	entry.refs++
	c.mu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		c.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(c.locks, id)
		}
		c.mu.Unlock()
	}
}

func (c *uploadCoordinator) trackTempFile(absPath string) func() {
	key := canonicalTempPath(absPath)
	c.mu.Lock()
	c.inFlight[key]++
	c.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			c.inFlight[key]--
			if c.inFlight[key] <= 0 {
				delete(c.inFlight, key)
			}
			c.mu.Unlock()
		})
	}
}

func (c *uploadCoordinator) isTempFileInFlight(absPath string) bool {
	key := canonicalTempPath(absPath)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inFlight[key] > 0
}

func canonicalTempPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(p)
}

type uploadAssetMeta struct {
	SafeName         string `json:"safeName"`
	AssetType        string `json:"assetType"`
	FileCreatedAt    string `json:"fileCreatedAt"`
	FileModifiedAt   string `json:"fileModifiedAt"`
	IsFavorite       bool   `json:"isFavorite"`
	Visibility       string `json:"visibility"`
	LivePhotoVideoID string `json:"livePhotoVideoId,omitempty"`
}

func (m uploadAssetMeta) toUploadInput(ownerID, tmpPath string, checksum []byte, fileSize int64) (library.UploadInput, error) {
	created, err := parseISO8601(m.FileCreatedAt)
	if err != nil {
		return library.UploadInput{}, err
	}
	modified, err := parseISO8601(m.FileModifiedAt)
	if err != nil {
		return library.UploadInput{}, err
	}
	return library.UploadInput{
		OwnerID:          ownerID,
		TmpPath:          tmpPath,
		SafeName:         m.SafeName,
		AssetType:        m.AssetType,
		Checksum:         checksum,
		FileSize:         fileSize,
		FileCreatedAt:    created,
		FileModifiedAt:   modified,
		IsFavorite:       m.IsFavorite,
		Visibility:       m.Visibility,
		LivePhotoVideoID: m.LivePhotoVideoID,
	}, nil
}

func uploadLimitHeader(maxAgeSeconds int64) string {
	if maxAgeSeconds < 0 {
		maxAgeSeconds = 0
	}
	return fmt.Sprintf("max-age=%d", maxAgeSeconds)
}

func remainingUploadMaxAge(expiresAt string, now time.Time) int64 {
	exp, err := time.Parse(time.RFC3339Nano, expiresAt)
	if err != nil {
		return 0
	}
	rem := exp.Sub(now.UTC())
	if rem <= 0 {
		return 0
	}
	return int64(rem / time.Second)
}

func isUploadExpired(expiresAt string, now time.Time) bool {
	exp, err := time.Parse(time.RFC3339Nano, expiresAt)
	if err != nil {
		return true
	}
	return !exp.After(now.UTC())
}

func parseReprDigestSHA1(r *http.Request) ([]byte, error) {
	vals := r.Header.Values("Repr-Digest")
	if len(vals) == 0 {
		return nil, errors.New("missing repr-digest header")
	}
	dict, err := parseSFVDictionary(strings.Join(vals, ", "))
	if err != nil {
		return nil, fmt.Errorf("invalid repr-digest header: %w", err)
	}
	shaVal, ok := dict["sha"]
	if !ok {
		return nil, errors.New("repr-digest missing sha key")
	}
	if shaVal.kind != sfvBytes {
		return nil, errors.New("repr-digest sha must be a byte sequence")
	}
	if len(shaVal.raw) != sha1.Size {
		return nil, fmt.Errorf("repr-digest sha must be %d bytes", sha1.Size)
	}
	return shaVal.raw, nil
}

func parseUploadAssetData(r *http.Request) (uploadAssetMeta, error) {
	vals := r.Header.Values("X-Immich-Asset-Data")
	if len(vals) == 0 {
		return uploadAssetMeta{}, errors.New("missing x-immich-asset-data header")
	}
	dict, err := parseSFVDictionary(strings.Join(vals, ", "))
	if err != nil {
		return uploadAssetMeta{}, fmt.Errorf("invalid x-immich-asset-data header: %w", err)
	}

	rawNameVal, ok := dict["original-file-name"]
	if !ok {
		return uploadAssetMeta{}, errors.New("x-immich-asset-data missing original-file-name")
	}
	rawName, ok := rawNameVal.asString()
	if !ok || strings.TrimSpace(rawName) == "" {
		return uploadAssetMeta{}, errors.New("invalid original-file-name")
	}
	safeName, err := media.ValidateAndSanitizeFilename(rawName)
	if err != nil {
		return uploadAssetMeta{}, fmt.Errorf("invalid original-file-name: %w", err)
	}
	assetType, _, ok := media.ClassifyAsset(safeName, "")
	if !ok {
		return uploadAssetMeta{}, errors.New("unsupported media format")
	}

	createdVal, ok := dict["file-created-at"]
	if !ok {
		return uploadAssetMeta{}, errors.New("x-immich-asset-data missing file-created-at")
	}
	createdStr, ok := createdVal.asString()
	if !ok {
		return uploadAssetMeta{}, errors.New("invalid file-created-at")
	}
	createdTime, err := parseISO8601(createdStr)
	if err != nil {
		return uploadAssetMeta{}, errors.New("invalid file-created-at timestamp")
	}

	modifiedVal, ok := dict["file-modified-at"]
	if !ok {
		return uploadAssetMeta{}, errors.New("x-immich-asset-data missing file-modified-at")
	}
	modifiedStr, ok := modifiedVal.asString()
	if !ok {
		return uploadAssetMeta{}, errors.New("invalid file-modified-at")
	}
	modifiedTime, err := parseISO8601(modifiedStr)
	if err != nil {
		return uploadAssetMeta{}, errors.New("invalid file-modified-at timestamp")
	}

	var isFavorite bool
	if favVal, exists := dict["is-favorite"]; exists {
		if favVal.kind != sfvBool {
			return uploadAssetMeta{}, errors.New("invalid is-favorite value")
		}
		isFavorite = favVal.b
	}

	visibility := "timeline"
	if visVal, exists := dict["visibility"]; exists {
		visStr, ok := visVal.asString()
		if !ok || !isValidVisibility(visStr) {
			return uploadAssetMeta{}, errors.New("invalid visibility value")
		}
		visibility = visStr
	}

	var livePhotoVideoID string
	if lpVal, exists := dict["live-photo-video-id"]; exists {
		lpStr, ok := lpVal.asString()
		if !ok || !uuidV4Regexp.MatchString(lpStr) {
			return uploadAssetMeta{}, errors.New("invalid live-photo-video-id")
		}
		livePhotoVideoID = lpStr
	}

	// Accept and ignore optional i-cloud-id per contract.
	if icVal, exists := dict["i-cloud-id"]; exists {
		if _, ok := icVal.asString(); !ok {
			return uploadAssetMeta{}, errors.New("invalid i-cloud-id")
		}
	}

	return uploadAssetMeta{
		SafeName:         safeName,
		AssetType:        assetType,
		FileCreatedAt:    createdTime.UTC().Format(time.RFC3339Nano),
		FileModifiedAt:   modifiedTime.UTC().Format(time.RFC3339Nano),
		IsFavorite:       isFavorite,
		Visibility:       visibility,
		LivePhotoVideoID: livePhotoVideoID,
	}, nil
}

func parseUploadIntHeader(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, errors.New("empty integer header")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errors.New("header must be a non-negative integer")
		}
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || v < 0 {
		return 0, errors.New("invalid non-negative integer")
	}
	return v, nil
}

func parseOptionalUploadLength(r *http.Request) (*int64, error) {
	raw := r.Header.Get("Upload-Length")
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	v, err := parseUploadIntHeader(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid upload-length: %w", err)
	}
	if v >= math.MaxInt64 {
		return nil, errors.New("invalid upload-length: exceeds maximum supported size")
	}
	return &v, nil
}

func writeResumableIngestResult(w http.ResponseWriter, res library.IngestResult, limitHeader string) {
	switch res.Status {
	case library.IngestCreated:
		w.Header().Set("Upload-Complete", "?1")
		if limitHeader != "" {
			w.Header().Set("Upload-Limit", limitHeader)
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"id":     res.Asset.ID,
			"status": "created",
		})
	case library.IngestDuplicate:
		w.Header().Set("Upload-Complete", "?1")
		if limitHeader != "" {
			w.Header().Set("Upload-Limit", limitHeader)
		}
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

func (s *Server) handleUploadOptions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Accept-Patch", acceptPatchMediaType)
	w.Header().Set("Upload-Limit", uploadLimitHeader(int64(uploadSessionTTL/time.Second)))
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleStartUpload(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	expectedSum, err := parseReprDigestSHA1(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	meta, err := parseUploadAssetData(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if meta.Visibility == "locked" && !s.checkLockedUploadAllowed(w, r, info) {
		return
	}

	uploadComplete := true
	if rawComplete := strings.TrimSpace(r.Header.Get("Upload-Complete")); rawComplete != "" {
		b, err := parseSFVBool(rawComplete)
		if err != nil {
			writeError(w, http.StatusBadRequest, "Invalid upload-complete header")
			return
		}
		uploadComplete = b
	}

	totalSize, err := parseOptionalUploadLength(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	if rawDraft := strings.TrimSpace(r.Header.Get("Upload-Draft-Interop-Version")); rawDraft != "" {
		ver, err := parseUploadIntHeader(rawDraft)
		if err != nil || ver < 6 || ver > 11 {
			writeError(w, http.StatusBadRequest, "Invalid upload-draft-interop-version header")
			return
		}
	}

	defaultLimit := uploadLimitHeader(int64(uploadSessionTTL / time.Second))
	if res, dup, err := s.library.CheckUploadChecksum(r.Context(), info.User.ID, expectedSum); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to check asset checksum")
		return
	} else if dup {
		writeResumableIngestResult(w, res, defaultLimit)
		return
	}

	metaJSON, err := json.Marshal(meta)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to encode upload metadata")
		return
	}

	tmpPath, err := s.library.CreateUploadTempFile()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to allocate upload temp file")
		return
	}
	untrack := s.uploads.trackTempFile(tmpPath)
	defer untrack()

	keepTemp := false
	defer func() {
		if !keepTemp {
			s.library.RemoveUploadTempFile(tmpPath)
		}
	}()

	var src io.Reader = r.Body
	if totalSize != nil {
		src = io.LimitReader(r.Body, *totalSize+1)
	}
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to open upload temp file")
		return
	}
	h := sha1.New()
	buf := make([]byte, uploadCopyBufBytes)
	received, copyErr := io.CopyBuffer(io.MultiWriter(f, h), src, buf)
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil {
		writeError(w, http.StatusInternalServerError, "Failed to store uploaded data")
		return
	}
	if totalSize != nil && received > *totalSize {
		writeError(w, http.StatusBadRequest, "Request body exceeds upload-length")
		return
	}

	now := s.now().UTC()
	expiresAt := now.Add(uploadSessionTTL).Format(time.RFC3339Nano)

	if !uploadComplete {
		sess, err := s.store.CreateUploadSession(r.Context(), db.UploadSession{
			UserID:        info.User.ID,
			TempPath:      tmpPath,
			Checksum:      expectedSum,
			TotalSize:     totalSize,
			ReceivedSize:  received,
			AssetMetaJSON: string(metaJSON),
			ExpiresAt:     expiresAt,
		})
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to create upload session")
			return
		}
		keepTemp = true
		w.Header().Set("Location", "/api/uploads/"+sess.ID)
		w.Header().Set("Upload-Offset", strconv.FormatInt(received, 10))
		w.Header().Set("Upload-Complete", "?0")
		w.Header().Set("Upload-Limit", uploadLimitHeader(remainingUploadMaxAge(sess.ExpiresAt, now)))
		w.WriteHeader(http.StatusCreated)
		return
	}

	if totalSize != nil && received != *totalSize {
		writeError(w, http.StatusBadRequest, "Uploaded size does not match upload-length")
		return
	}
	actualSum := h.Sum(nil)
	if !bytes.Equal(actualSum, expectedSum) {
		writeError(w, http.StatusBadRequest, "Uploaded file checksum does not match repr-digest")
		return
	}

	uploadIn, err := meta.toUploadInput(info.User.ID, tmpPath, actualSum, received)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid upload metadata")
		return
	}
	res, err := s.library.IngestUpload(r.Context(), uploadIn)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to save asset")
		return
	}
	if res.Status == library.IngestCreated {
		keepTemp = true
	}
	if res.Status == library.IngestCreated || res.Status == library.IngestDuplicate {
		_, _ = s.store.CreateUploadSession(r.Context(), db.UploadSession{
			UserID:           info.User.ID,
			TempPath:         "",
			Checksum:         expectedSum,
			TotalSize:        totalSize,
			ReceivedSize:     received,
			AssetMetaJSON:    string(metaJSON),
			CompletedAssetID: res.Asset.ID,
			ExpiresAt:        expiresAt,
		})
	}
	writeResumableIngestResult(w, res, uploadLimitHeader(remainingUploadMaxAge(expiresAt, now)))
}

func (s *Server) handleGetUploadStatus(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := strings.TrimSpace(r.PathValue("id"))
	unlock := s.uploads.lockSession(id)
	defer unlock()

	sess, err := s.store.GetUploadSession(r.Context(), id, info.User.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Upload session not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to query upload session")
		return
	}
	now := s.now().UTC()
	if isUploadExpired(sess.ExpiresAt, now) {
		writeError(w, http.StatusNotFound, "Upload session expired")
		return
	}

	complete := "?0"
	if sess.CompletedAssetID != "" {
		complete = "?1"
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(sess.ReceivedSize, 10))
	w.Header().Set("Upload-Complete", complete)
	if sess.TotalSize != nil {
		w.Header().Set("Upload-Length", strconv.FormatInt(*sess.TotalSize, 10))
	}
	w.Header().Set("Upload-Limit", uploadLimitHeader(remainingUploadMaxAge(sess.ExpiresAt, now)))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleResumeUpload(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != acceptPatchMediaType {
		writeError(w, http.StatusBadRequest, "Expected Content-Type: application/partial-upload")
		return
	}
	reqOffset, err := parseUploadIntHeader(r.Header.Get("Upload-Offset"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid or missing upload-offset header")
		return
	}
	uploadComplete, err := parseSFVBool(r.Header.Get("Upload-Complete"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid or missing upload-complete header")
		return
	}
	reqTotalSize, err := parseOptionalUploadLength(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	id := strings.TrimSpace(r.PathValue("id"))
	unlock := s.uploads.lockSession(id)
	defer unlock()

	sess, err := s.store.GetUploadSession(r.Context(), id, info.User.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Upload session not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to query upload session")
		return
	}
	if isUploadExpired(sess.ExpiresAt, s.now().UTC()) {
		writeError(w, http.StatusNotFound, "Upload session expired")
		return
	}
	if sess.CompletedAssetID != "" {
		w.Header().Set("Upload-Complete", "?1")
		writeJSON(w, http.StatusOK, map[string]string{
			"id":     sess.CompletedAssetID,
			"status": "duplicate",
		})
		return
	}

	totalSize := sess.TotalSize
	if reqTotalSize != nil {
		if sess.TotalSize != nil && *sess.TotalSize != *reqTotalSize {
			writeError(w, http.StatusBadRequest, "upload-length does not match existing session")
			return
		}
		totalSize = reqTotalSize
	}

	if totalSize != nil && *totalSize >= math.MaxInt64 {
		writeError(w, http.StatusBadRequest, "Invalid upload-length")
		return
	}

	if reqOffset != sess.ReceivedSize {
		w.Header().Set("Upload-Offset", strconv.FormatInt(sess.ReceivedSize, 10))
		writeError(w, http.StatusConflict, "Upload-Offset does not match stored offset")
		return
	}

	f, err := os.OpenFile(sess.TempPath, os.O_RDWR, 0o600)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to open upload temp file")
		return
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		writeError(w, http.StatusInternalServerError, "Failed to stat upload temp file")
		return
	}
	// Truncate any uncommitted trailing bytes left behind by a prior crash.
	if fi.Size() != sess.ReceivedSize {
		if err := f.Truncate(sess.ReceivedSize); err != nil {
			_ = f.Close()
			writeError(w, http.StatusInternalServerError, "Failed to align upload temp file")
			return
		}
	}
	if _, err := f.Seek(sess.ReceivedSize, io.SeekStart); err != nil {
		_ = f.Close()
		writeError(w, http.StatusInternalServerError, "Failed to seek upload temp file")
		return
	}

	var src io.Reader = r.Body
	if totalSize != nil {
		remaining := *totalSize - sess.ReceivedSize
		if remaining < 0 || remaining >= math.MaxInt64 {
			_ = f.Close()
			writeError(w, http.StatusBadRequest, "Upload exceeds upload-length")
			return
		}
		src = io.LimitReader(r.Body, remaining+1)
	}
	buf := make([]byte, uploadCopyBufBytes)
	written, copyErr := io.CopyBuffer(f, src, buf)
	if copyErr != nil {
		_ = f.Truncate(sess.ReceivedSize)
		_ = f.Close()
		writeError(w, http.StatusInternalServerError, "Failed to append upload chunk")
		return
	}
	newReceived := sess.ReceivedSize + written
	if totalSize != nil && newReceived > *totalSize {
		_ = f.Truncate(sess.ReceivedSize)
		_ = f.Close()
		writeError(w, http.StatusBadRequest, "Upload exceeds upload-length")
		return
	}
	if err := f.Close(); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to flush upload temp file")
		return
	}

	if !uploadComplete {
		if err := s.store.UpdateUploadSessionProgress(r.Context(), sess.ID, info.User.ID, newReceived, totalSize); err != nil {
			if tf, openErr := os.OpenFile(sess.TempPath, os.O_WRONLY, 0o600); openErr == nil {
				_ = tf.Truncate(sess.ReceivedSize)
				_ = tf.Close()
			}
			writeError(w, http.StatusInternalServerError, "Failed to update upload session")
			return
		}
		w.Header().Set("Upload-Offset", strconv.FormatInt(newReceived, 10))
		w.Header().Set("Upload-Complete", "?0")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	failAndDiscard := func(status int, msg string) {
		s.library.RemoveUploadTempFile(sess.TempPath)
		_, _ = s.store.DeleteUploadSession(r.Context(), sess.ID, info.User.ID)
		writeError(w, status, msg)
	}

	if totalSize != nil && newReceived != *totalSize {
		failAndDiscard(http.StatusBadRequest, "Uploaded size does not match upload-length")
		return
	}
	actualSum, actualSize, err := library.HashFileSHA1(sess.TempPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to verify upload checksum")
		return
	}
	if !bytes.Equal(actualSum, sess.Checksum) {
		failAndDiscard(http.StatusBadRequest, "Uploaded file checksum does not match repr-digest")
		return
	}

	var meta uploadAssetMeta
	if err := json.Unmarshal([]byte(sess.AssetMetaJSON), &meta); err != nil {
		failAndDiscard(http.StatusInternalServerError, "Corrupt upload metadata")
		return
	}
	if meta.Visibility == "locked" && !s.checkLockedUploadAllowed(w, r, info) {
		return
	}
	uploadIn, err := meta.toUploadInput(info.User.ID, sess.TempPath, actualSum, actualSize)
	if err != nil {
		failAndDiscard(http.StatusBadRequest, "Invalid upload metadata")
		return
	}
	res, err := s.library.IngestUpload(r.Context(), uploadIn)
	if err != nil {
		// IngestUpload moves tmpPath before createAsset and removes dest on failure, so discard the session to avoid a zombie row.
		failAndDiscard(http.StatusInternalServerError, "Failed to save asset")
		return
	}
	switch res.Status {
	case library.IngestCreated:
		if err := s.store.CompleteUploadSession(r.Context(), sess.ID, info.User.ID, res.Asset.ID, actualSize, totalSize); err != nil {
			log.Printf("upload session %s complete update failed (asset=%s): %v", sess.ID, res.Asset.ID, err)
		}
		writeResumableIngestResult(w, res, "")
	case library.IngestDuplicate:
		s.library.RemoveUploadTempFile(sess.TempPath)
		if err := s.store.CompleteUploadSession(r.Context(), sess.ID, info.User.ID, res.Asset.ID, actualSize, totalSize); err != nil {
			log.Printf("upload session %s complete update failed (asset=%s): %v", sess.ID, res.Asset.ID, err)
		}
		writeResumableIngestResult(w, res, "")
	case library.IngestConflict:
		failAndDiscard(http.StatusConflict, "Asset already exists")
	default:
		writeError(w, http.StatusInternalServerError, "Unexpected ingest result")
	}
}

func (s *Server) handleCancelUpload(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := strings.TrimSpace(r.PathValue("id"))
	unlock := s.uploads.lockSession(id)
	defer unlock()

	sess, err := s.store.DeleteUploadSession(r.Context(), id, info.User.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Upload session not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to cancel upload session")
		return
	}
	s.library.RemoveUploadTempFile(sess.TempPath)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleUploadSidecar(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := strings.TrimSpace(r.PathValue("id"))

	sess, err := s.store.GetUploadSession(r.Context(), id, info.User.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Upload session not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to query upload session")
		return
	}
	if isUploadExpired(sess.ExpiresAt, s.now().UTC()) {
		writeError(w, http.StatusNotFound, "Upload session expired")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// CleanupExpiredUploads deletes expired upload_sessions rows (along with their temp files)
// and removes aged orphan temp files under storage_dir/.tmp/uploads/.
func (s *Server) CleanupExpiredUploads(ctx context.Context) (int, error) {
	now := s.now().UTC()
	removed := 0

	expired, err := s.store.ListExpiredUploadSessions(ctx, now)
	if err != nil {
		return 0, err
	}
	for _, sess := range expired {
		if ctx.Err() != nil {
			return removed, ctx.Err()
		}
		unlock := s.uploads.lockSession(sess.ID)
		deleted, ok, delErr := s.store.DeleteExpiredUploadSessionByID(ctx, sess.ID, now)
		if delErr == nil && ok {
			s.library.RemoveUploadTempFile(deleted.TempPath)
			removed++
		}
		unlock()
		if delErr != nil {
			return removed, delErr
		}
	}

	orphanRemoved, err := s.library.CleanupOrphanUploadTempFiles(ctx, now.Add(-uploadOrphanGrace), s.uploads.isTempFileInFlight)
	return removed + orphanRemoved, err
}
