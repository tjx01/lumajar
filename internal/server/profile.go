package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/tjx01/lumajar/internal/db"
)

const (
	maxProfileImageBytes     int64 = 10 << 20 // 10 MiB
	profileMultipartOverhead int64 = 1 << 20  // 1 MiB for multipart headers/boundaries
)

var profileImageExts = []string{".jpg", ".png", ".webp"}

type updateMeRequest struct {
	AvatarColor json.RawMessage `json:"avatarColor"`
	Email       json.RawMessage `json:"email"`
	Name        json.RawMessage `json:"name"`
}

func (s *Server) handleUpdateMe(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req updateMeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid user update payload")
		return
	}

	var patch db.UserMePatch
	if len(req.Email) > 0 {
		trimmed := bytes.TrimSpace(req.Email)
		if bytes.Equal(trimmed, []byte("null")) {
			writeError(w, http.StatusBadRequest, "Email must be a valid non-empty string")
			return
		}
		var email string
		if err := json.Unmarshal(trimmed, &email); err != nil {
			writeError(w, http.StatusBadRequest, "Email must be a string")
			return
		}
		email = strings.TrimSpace(email)
		if !db.IsValidEmail(email) {
			writeError(w, http.StatusBadRequest, "Invalid email address")
			return
		}
		patch.Email = &email
	}
	if len(req.Name) > 0 {
		trimmed := bytes.TrimSpace(req.Name)
		if bytes.Equal(trimmed, []byte("null")) {
			empty := ""
			patch.Name = &empty
		} else {
			var name string
			if err := json.Unmarshal(trimmed, &name); err != nil {
				writeError(w, http.StatusBadRequest, "Name must be a string or null")
				return
			}
			name = strings.TrimSpace(name)
			patch.Name = &name
		}
	}
	if len(req.AvatarColor) > 0 {
		trimmed := bytes.TrimSpace(req.AvatarColor)
		if bytes.Equal(trimmed, []byte("null")) {
			primary := "primary"
			patch.AvatarColor = &primary
		} else {
			var color string
			if err := json.Unmarshal(trimmed, &color); err != nil || !db.IsValidAvatarColor(color) {
				writeError(w, http.StatusBadRequest, "Invalid avatar color")
				return
			}
			patch.AvatarColor = &color
		}
	}

	updated, err := s.store.UpdateUserMe(r.Context(), info.User.ID, patch)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrInvalidInput):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, db.ErrAlreadyExists):
			writeError(w, http.StatusBadRequest, "Email already in use")
		case errors.Is(err, db.ErrNotFound):
			writeError(w, http.StatusNotFound, "User not found")
		default:
			writeError(w, http.StatusInternalServerError, "Failed to update user profile")
		}
		return
	}
	s.authCache.invalidateUser(info.User.ID)
	s.writeUserAdminResponse(w, r, updated)
}

func (s *Server) handleGetMyPreferences(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	writeJSON(w, http.StatusOK, db.ParseUserPreferences(info.User.PreferencesJSON))
}

func (s *Server) handleUpdateMyPreferences(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var upd db.UserPreferencesUpdate
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&upd); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid preferences update payload")
		return
	}

	prefs, _, err := s.store.UpdateUserPreferences(r.Context(), info.User.ID, upd)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrInvalidInput):
			writeError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, db.ErrNotFound):
			writeError(w, http.StatusNotFound, "User not found")
		default:
			writeError(w, http.StatusInternalServerError, "Failed to update user preferences")
		}
		return
	}
	s.authCache.invalidateUser(info.User.ID)
	writeJSON(w, http.StatusOK, prefs)
}

func sniffProfileImage(data []byte) (ext, mimeType string, ok bool) {
	if bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}) {
		return ".jpg", "image/jpeg", true
	}
	if bytes.HasPrefix(data, []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}) {
		return ".png", "image/png", true
	}
	if len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return ".webp", "image/webp", true
	}
	return "", "", false
}

func profileMimeForExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	default:
		return ""
	}
}

func (s *Server) handleUploadProfileImage(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	if !isValidSingleSegment(info.User.ID) {
		writeError(w, http.StatusBadRequest, "Invalid user ID")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxProfileImageBytes+profileMultipartOverhead)
	if err := r.ParseMultipartForm(maxProfileImageBytes); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "Profile image exceeds 10 MiB limit")
			return
		}
		writeError(w, http.StatusBadRequest, "Invalid multipart upload")
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	f, _, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "Missing file field")
		return
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxProfileImageBytes+1))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, http.StatusRequestEntityTooLarge, "Profile image exceeds 10 MiB limit")
			return
		}
		writeError(w, http.StatusBadRequest, "Failed to read profile image")
		return
	}
	if int64(len(data)) > maxProfileImageBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "Profile image exceeds 10 MiB limit")
		return
	}
	if len(data) == 0 {
		writeError(w, http.StatusBadRequest, "Profile image file is empty")
		return
	}

	ext, _, ok := sniffProfileImage(data)
	if !ok {
		writeError(w, http.StatusBadRequest, "Profile image must be JPEG, PNG, or WebP")
		return
	}

	profilesDir := s.cfg.ProfilesDir()
	if err := os.MkdirAll(profilesDir, 0o755); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to prepare profile storage")
		return
	}

	fileName := info.User.ID + ext
	dstPath := filepath.Join(profilesDir, fileName)
	storedPath := "profiles/" + fileName

	tmp, err := os.CreateTemp(profilesDir, info.User.ID+".*.tmp")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to create temporary profile image")
		return
	}
	tmpPath := tmp.Name()
	cleanupTmp := func() {
		_ = os.Remove(tmpPath)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanupTmp()
		writeError(w, http.StatusInternalServerError, "Failed to write profile image")
		return
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanupTmp()
		writeError(w, http.StatusInternalServerError, "Failed to sync profile image")
		return
	}
	if err := tmp.Close(); err != nil {
		cleanupTmp()
		writeError(w, http.StatusInternalServerError, "Failed to finalize profile image")
		return
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		cleanupTmp()
		writeError(w, http.StatusInternalServerError, "Failed to store profile image")
		return
	}

	updated, err := s.store.UpdateUserProfileImage(r.Context(), info.User.ID, storedPath)
	if err != nil {
		// Remove stale target if DB update fails and no prior avatar existed for this extension.
		if info.User.ProfileImagePath != storedPath {
			_ = os.Remove(dstPath)
		}
		writeError(w, http.StatusInternalServerError, "Failed to save profile image metadata")
		return
	}
	s.authCache.invalidateUser(info.User.ID)

	for _, otherExt := range profileImageExts {
		if otherExt != ext {
			_ = os.Remove(filepath.Join(profilesDir, info.User.ID+otherExt))
		}
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"profileChangedAt": updated.EffectiveProfileChangedAt(),
		"profileImagePath": updated.ProfileImagePath,
		"userId":           updated.ID,
	})
}

func (s *Server) handleDeleteProfileImage(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	prevPath, _, err := s.store.DeleteUserProfileImage(r.Context(), info.User.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "User not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to delete profile image")
		return
	}
	s.authCache.invalidateUser(info.User.ID)

	profilesDir := s.cfg.ProfilesDir()
	if prevPath != "" {
		base := filepath.Base(prevPath)
		if isValidSingleSegment(base) {
			_ = os.Remove(filepath.Join(profilesDir, base))
		}
	}
	if isValidSingleSegment(info.User.ID) {
		for _, ext := range profileImageExts {
			_ = os.Remove(filepath.Join(profilesDir, info.User.ID+ext))
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleProfileImage(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if !isValidSingleSegment(id) {
		writeError(w, http.StatusNotFound, "Profile image not found")
		return
	}

	user, err := s.store.GetUserByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Profile image not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to load user")
		return
	}
	if user.ProfileImagePath == "" {
		writeError(w, http.StatusNotFound, "Profile image not found")
		return
	}

	base := filepath.Base(user.ProfileImagePath)
	mimeType := profileMimeForExt(filepath.Ext(base))
	if !isValidSingleSegment(base) || mimeType == "" {
		writeError(w, http.StatusNotFound, "Profile image not found")
		return
	}

	absPath := filepath.Join(s.cfg.ProfilesDir(), base)
	f, err := os.Open(absPath)
	if err != nil {
		writeError(w, http.StatusNotFound, "Profile image not found")
		return
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		writeError(w, http.StatusNotFound, "Profile image not found")
		return
	}

	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%d|%d", user.ID, user.EffectiveProfileChangedAt(), fi.Size(), fi.ModTime().UnixNano())))
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`

	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("ETag", etag)
	http.ServeContent(w, r, base, fi.ModTime(), f)
}

type onboardingResponse struct {
	IsOnboarded bool `json:"isOnboarded"`
}

type onboardingRequest struct {
	IsOnboarded *bool `json:"isOnboarded"`
}

func (s *Server) handleGetMyOnboarding(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	writeJSON(w, http.StatusOK, onboardingResponse{IsOnboarded: info.User.IsOnboarded})
}

func (s *Server) handleUpdateMyOnboarding(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req onboardingRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid onboarding payload")
		return
	}
	if req.IsOnboarded == nil {
		writeError(w, http.StatusBadRequest, "isOnboarded boolean field is required")
		return
	}
	if err := s.store.SetUserOnboarded(r.Context(), info.User.ID, *req.IsOnboarded); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "User not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to update onboarding status")
		return
	}
	s.authCache.invalidateUser(info.User.ID)
	writeJSON(w, http.StatusOK, onboardingResponse{IsOnboarded: *req.IsOnboarded})
}

func (s *Server) handleDeleteMyOnboarding(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	if err := s.store.SetUserOnboarded(r.Context(), info.User.ID, false); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "User not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to reset onboarding status")
		return
	}
	s.authCache.invalidateUser(info.User.ID)
	w.WriteHeader(http.StatusNoContent)
}
