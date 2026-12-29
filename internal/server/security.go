package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"github.com/tjx01/lumajar/internal/db"
)

const (
	maxAPIKeyNameLen = 128
	minPasswordLen   = 8
)

var (
	immichUARegexp  = regexp.MustCompile(`(?i)immich[^\s/]*[/\s]+([0-9]+\.[0-9]+(?:\.[0-9]+)?(?:-[A-Za-z0-9.]+)?)`)
	browserUATokens = []struct {
		marker string
		label  string
	}{
		{"edg/", "Edge"},
		{"opr/", "Opera"},
		{"chrome/", "Chrome"},
		{"firefox/", "Firefox"},
		{"safari/", "Safari"},
	}
)

// Exact Permission enum from Immich v4.0.1 OpenAPI (172 entries).
var validAPIKeyPermissions = map[string]struct{}{
	"activity.create":              {},
	"activity.delete":              {},
	"activity.read":                {},
	"activity.statistics":          {},
	"activity.update":              {},
	"adminAuth.unlinkAll":          {},
	"adminConfig.read":             {},
	"adminConfig.update":           {},
	"adminSession.read":            {},
	"adminUser.create":             {},
	"adminUser.delete":             {},
	"adminUser.read":               {},
	"adminUser.update":             {},
	"album.create":                 {},
	"album.delete":                 {},
	"album.download":               {},
	"album.read":                   {},
	"album.share":                  {},
	"album.statistics":             {},
	"album.update":                 {},
	"albumAsset.create":            {},
	"albumAsset.delete":            {},
	"albumUser.create":             {},
	"albumUser.delete":             {},
	"albumUser.update":             {},
	"all":                          {},
	"apiKey.create":                {},
	"apiKey.delete":                {},
	"apiKey.read":                  {},
	"apiKey.rotate":                {},
	"apiKey.update":                {},
	"archive.read":                 {},
	"asset.copy":                   {},
	"asset.delete":                 {},
	"asset.derive":                 {},
	"asset.download":               {},
	"asset.edit.create":            {},
	"asset.edit.delete":            {},
	"asset.edit.get":               {},
	"asset.read":                   {},
	"asset.share":                  {},
	"asset.statistics":             {},
	"asset.update":                 {},
	"asset.upload":                 {},
	"asset.view":                   {},
	"assetFile.delete":             {},
	"assetFile.download":           {},
	"assetFile.read":               {},
	"auth.changePassword":          {},
	"authDevice.delete":            {},
	"backup.delete":                {},
	"backup.download":              {},
	"backup.list":                  {},
	"backup.upload":                {},
	"clusterGroup.admin":           {},
	"clusterGroup.leave":           {},
	"clusterGroup.read":            {},
	"clusterGroupRequest.create":   {},
	"clusterGroupRequest.delete":   {},
	"clusterGroupRequest.read":     {},
	"duplicate.delete":             {},
	"duplicate.read":               {},
	"face.create":                  {},
	"face.delete":                  {},
	"face.read":                    {},
	"face.update":                  {},
	"folder.read":                  {},
	"job.create":                   {},
	"job.read":                     {},
	"library.create":               {},
	"library.delete":               {},
	"library.read":                 {},
	"library.statistics":           {},
	"library.update":               {},
	"maintenance":                  {},
	"map.read":                     {},
	"map.search":                   {},
	"memory.create":                {},
	"memory.delete":                {},
	"memory.read":                  {},
	"memory.statistics":            {},
	"memory.update":                {},
	"memoryAsset.create":           {},
	"memoryAsset.delete":           {},
	"notification.create":          {},
	"notification.delete":          {},
	"notification.read":            {},
	"notification.update":          {},
	"partner.create":               {},
	"partner.delete":               {},
	"partner.read":                 {},
	"partner.update":               {},
	"passkey.delete":               {},
	"passkey.read":                 {},
	"passkey.update":               {},
	"person.create":                {},
	"person.delete":                {},
	"person.merge":                 {},
	"person.read":                  {},
	"person.reassign":              {},
	"person.statistics":            {},
	"person.update":                {},
	"pinCode.create":               {},
	"pinCode.delete":               {},
	"pinCode.update":               {},
	"plugin.create":                {},
	"plugin.delete":                {},
	"plugin.read":                  {},
	"plugin.update":                {},
	"queue.read":                   {},
	"queue.update":                 {},
	"queueJob.create":              {},
	"queueJob.delete":              {},
	"queueJob.read":                {},
	"queueJob.update":              {},
	"server.about":                 {},
	"server.apkLinks":              {},
	"server.statistics":            {},
	"server.storage":               {},
	"server.versionCheck":          {},
	"serverLicense.delete":         {},
	"serverLicense.read":           {},
	"serverLicense.update":         {},
	"session.create":               {},
	"session.delete":               {},
	"session.lock":                 {},
	"session.read":                 {},
	"session.update":               {},
	"sharedLink.create":            {},
	"sharedLink.delete":            {},
	"sharedLink.read":              {},
	"sharedLink.update":            {},
	"stack.create":                 {},
	"stack.delete":                 {},
	"stack.read":                   {},
	"stack.update":                 {},
	"sync.stream":                  {},
	"syncCheckpoint.delete":        {},
	"syncCheckpoint.read":          {},
	"syncCheckpoint.update":        {},
	"systemConfig.read":            {},
	"systemConfig.update":          {},
	"systemMetadata.read":          {},
	"systemMetadata.update":        {},
	"tag.asset":                    {},
	"tag.create":                   {},
	"tag.delete":                   {},
	"tag.read":                     {},
	"tag.update":                   {},
	"timeline.download":            {},
	"timeline.read":                {},
	"user.read":                    {},
	"user.update":                  {},
	"userConfig.read":              {},
	"userLicense.create":           {},
	"userLicense.delete":           {},
	"userLicense.read":             {},
	"userLicense.update":           {},
	"userOnboarding.delete":        {},
	"userOnboarding.read":          {},
	"userOnboarding.update":        {},
	"userPreference.read":          {},
	"userPreference.update":        {},
	"userProfileImage.create":      {},
	"userProfileImage.delete":      {},
	"userProfileImage.read":        {},
	"userProfileImage.update":      {},
	"workflow.create":              {},
	"workflow.delete":              {},
	"workflow.logs":                {},
	"workflow.read":                {},
	"workflow.update":              {},
}

func hasPermission(perms []string, target string) bool {
	for _, p := range perms {
		if p == target {
			return true
		}
	}
	return false
}

func validateAPIKeyPermissions(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, errors.New("permissions must be a non-empty array")
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if _, ok := validAPIKeyPermissions[p]; !ok {
			return nil, fmt.Errorf("invalid permission %q", p)
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out, nil
}

func parseSessionDevice(r *http.Request) db.SessionDevice {
	ua := strings.TrimSpace(r.UserAgent())
	uaLower := strings.ToLower(ua)

	devType := strings.TrimSpace(r.Header.Get("x-immich-device-type"))
	if devType == "" && ua != "" {
		switch {
		case strings.Contains(uaLower, "iphone"):
			devType = "iPhone"
		case strings.Contains(uaLower, "ipad"):
			devType = "iPad"
		case strings.Contains(uaLower, "android"):
			devType = "Android"
		default:
			for _, b := range browserUATokens {
				if strings.Contains(uaLower, b.marker) {
					devType = b.label
					break
				}
			}
		}
	}

	devOS := strings.TrimSpace(r.Header.Get("x-immich-device-os"))
	if devOS == "" && ua != "" {
		switch {
		case strings.Contains(uaLower, "iphone"):
			devOS = "iOS"
		case strings.Contains(uaLower, "ipad"):
			devOS = "iPadOS"
		case strings.Contains(uaLower, "android"):
			devOS = "Android"
		case strings.Contains(uaLower, "windows"):
			devOS = "Windows"
		case strings.Contains(uaLower, "mac os x") || strings.Contains(uaLower, "macintosh"):
			devOS = "macOS"
		case strings.Contains(uaLower, "linux"):
			devOS = "Linux"
		}
	}

	appVer := strings.TrimSpace(r.Header.Get("x-immich-app-version"))
	if appVer == "" && ua != "" {
		if m := immichUARegexp.FindStringSubmatch(ua); len(m) == 2 {
			appVer = m[1]
		}
	}

	return db.SessionDevice{
		DeviceName: ua,
		DeviceType: devType,
		DeviceOS:   devOS,
		AppVersion: appVer,
	}
}

type sessionResponse struct {
	AppVersion         *string `json:"appVersion"`
	CreatedAt          string  `json:"createdAt"`
	Current            bool    `json:"current"`
	DeviceOS           *string `json:"deviceOS"`
	DeviceType         *string `json:"deviceType"`
	ID                 string  `json:"id"`
	IsPendingSyncReset bool    `json:"isPendingSyncReset"`
	UpdatedAt          string  `json:"updatedAt"`
}

type sessionUpdateRequest struct {
	IsPendingSyncReset *bool `json:"isPendingSyncReset"`
}

func toSessionResponse(sess db.Session, currentSessionID string) sessionResponse {
	deviceType := sess.DeviceType
	if deviceType == "" {
		deviceType = sess.Device
	}
	return sessionResponse{
		AppVersion:         nullableString(sess.AppVersion),
		CreatedAt:          sess.CreatedAt,
		Current:            sess.ID == currentSessionID,
		DeviceOS:           nullableString(sess.DeviceOS),
		DeviceType:         nullableString(deviceType),
		ID:                 sess.ID,
		IsPendingSyncReset: sess.IsPendingSyncReset,
		UpdatedAt:          sess.LastUsed,
	}
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	sessions, err := s.store.ListSessions(r.Context(), info.User.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to list sessions")
		return
	}
	out := make([]sessionResponse, len(sessions))
	for i, sess := range sessions {
		out[i] = toSessionResponse(sess, info.SessionID)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleUpdateSession(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "Missing session ID")
		return
	}
	var req sessionUpdateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid session update payload")
		return
	}
	sess, err := s.store.UpdateSession(r.Context(), info.User.ID, id, req.IsPendingSyncReset)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Session not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to update session")
		return
	}
	s.authCache.invalidateSession(id)
	writeJSON(w, http.StatusOK, toSessionResponse(sess, info.SessionID))
}

func (s *Server) handleDeleteOtherSessions(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	deletedIDs, err := s.store.DeleteOtherSessions(r.Context(), info.User.ID, info.SessionID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to revoke sessions")
		return
	}
	s.authCache.invalidateSession(deletedIDs...)
	s.emitSessionDelete(info.User.ID, deletedIDs...)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "Missing session ID")
		return
	}
	if err := s.store.DeleteSessionByID(r.Context(), info.User.ID, id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Session not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to delete session")
		return
	}
	s.authCache.invalidateSession(id)
	s.emitSessionDelete(info.User.ID, id)
	w.WriteHeader(http.StatusNoContent)
}

type apiKeyResponse struct {
	CreatedAt   string   `json:"createdAt"`
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Permissions []string `json:"permissions"`
	UpdatedAt   string   `json:"updatedAt"`
}

type apiKeyCreateResponse struct {
	APIKey      apiKeyResponse `json:"apiKey"`
	CreatedAt   string         `json:"createdAt"`
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Permissions []string       `json:"permissions"`
	Secret      string         `json:"secret"`
	UpdatedAt   string         `json:"updatedAt"`
}

func toAPIKeyResponse(k db.APIKey) apiKeyResponse {
	perms := k.Permissions
	if perms == nil {
		perms = []string{}
	}
	return apiKeyResponse{
		CreatedAt:   k.CreatedAt,
		ID:          k.ID,
		Name:        k.Name,
		Permissions: perms,
		UpdatedAt:   k.UpdatedAt,
	}
}

type apiKeyCreateRequest struct {
	Name        string   `json:"name"`
	Permissions []string `json:"permissions"`
}

type apiKeyUpdateRequest struct {
	Name        *string  `json:"name"`
	Permissions []string `json:"permissions"`
}

func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	keys, err := s.store.ListAPIKeys(r.Context(), info.User.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to list API keys")
		return
	}
	out := make([]apiKeyResponse, len(keys))
	for i, k := range keys {
		out[i] = toAPIKeyResponse(k)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req apiKeyCreateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid API key payload")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "API Key"
	}
	if len(name) > maxAPIKeyNameLen {
		writeError(w, http.StatusBadRequest, "API key name is too long")
		return
	}
	perms, err := validateAPIKeyPermissions(req.Permissions)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	secret, err := generateSessionToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to generate API key secret")
		return
	}
	key, err := s.store.CreateAPIKey(r.Context(), info.User.ID, name, db.HashToken(secret), perms)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to create API key")
		return
	}
	s.authCache.invalidateAPIKey(key.ID)
	resp := toAPIKeyResponse(key)
	writeJSON(w, http.StatusCreated, apiKeyCreateResponse{
		APIKey:      resp,
		CreatedAt:   resp.CreatedAt,
		ID:          resp.ID,
		Name:        resp.Name,
		Permissions: resp.Permissions,
		Secret:      secret,
		UpdatedAt:   resp.UpdatedAt,
	})
}

func (s *Server) handleGetMyAPIKey(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	if info.AuthMethod != "api_key" {
		writeError(w, http.StatusBadRequest, "Not authenticated with an API key")
		return
	}
	key, err := s.store.GetAPIKey(r.Context(), info.User.ID, info.APIKeyID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "API key not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to get API key")
		return
	}
	writeJSON(w, http.StatusOK, toAPIKeyResponse(key))
}

func (s *Server) handleGetAPIKey(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := strings.TrimSpace(r.PathValue("id"))
	key, err := s.store.GetAPIKey(r.Context(), info.User.ID, id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "API key not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to get API key")
		return
	}
	writeJSON(w, http.StatusOK, toAPIKeyResponse(key))
}

func (s *Server) handleUpdateAPIKey(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := strings.TrimSpace(r.PathValue("id"))
	var req apiKeyUpdateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid API key update payload")
		return
	}
	var namePtr *string
	if req.Name != nil {
		trimmed := strings.TrimSpace(*req.Name)
		if trimmed == "" || len(trimmed) > maxAPIKeyNameLen {
			writeError(w, http.StatusBadRequest, "Invalid API key name")
			return
		}
		namePtr = &trimmed
	}
	var perms []string
	if req.Permissions != nil {
		validated, err := validateAPIKeyPermissions(req.Permissions)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		perms = validated
	}
	key, err := s.store.UpdateAPIKey(r.Context(), info.User.ID, id, namePtr, perms)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "API key not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to update API key")
		return
	}
	s.authCache.invalidateAPIKey(id)
	writeJSON(w, http.StatusOK, toAPIKeyResponse(key))
}

func (s *Server) handleRotateAPIKey(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := strings.TrimSpace(r.PathValue("id"))
	secret, err := generateSessionToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to generate API key secret")
		return
	}
	key, err := s.store.RotateAPIKey(r.Context(), info.User.ID, id, db.HashToken(secret))
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "API key not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to rotate API key")
		return
	}
	s.authCache.invalidateAPIKey(id)
	resp := toAPIKeyResponse(key)
	writeJSON(w, http.StatusCreated, apiKeyCreateResponse{
		APIKey:      resp,
		CreatedAt:   resp.CreatedAt,
		ID:          resp.ID,
		Name:        resp.Name,
		Permissions: resp.Permissions,
		Secret:      secret,
		UpdatedAt:   resp.UpdatedAt,
	})
}

func (s *Server) handleDeleteAPIKey(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.store.DeleteAPIKey(r.Context(), info.User.ID, id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "API key not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to delete API key")
		return
	}
	s.authCache.invalidateAPIKey(id)
	w.WriteHeader(http.StatusNoContent)
}

type changePasswordRequest struct {
	Password           string `json:"password"`
	NewPassword        string `json:"newPassword"`
	InvalidateSessions bool   `json:"invalidateSessions"`
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req changePasswordRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid change password payload")
		return
	}
	if req.Password == "" {
		writeError(w, http.StatusBadRequest, "Current password is required")
		return
	}
	if len(req.NewPassword) < minPasswordLen {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("New password must be at least %d characters", minPasswordLen))
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(info.User.PasswordHash), []byte(req.Password)); err != nil {
		writeError(w, http.StatusBadRequest, "Wrong password")
		return
	}
	newHash, err := HashPassword(req.NewPassword)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to hash new password")
		return
	}
	updatedUser, invalidatedIDs, err := s.store.UpdateUserPasswordAndInvalidateSessions(
		r.Context(), info.User.ID, newHash, info.SessionID, req.InvalidateSessions,
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to update password")
		return
	}
	s.authCache.invalidateUser(info.User.ID)
	s.emitSessionDelete(info.User.ID, invalidatedIDs...)
	s.writeUserAdminResponse(w, r, updatedUser)
}
