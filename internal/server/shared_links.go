package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/tjx01/lumajar/internal/db"
)

const sharedLinkCookiePrefix = "lumajar_sl_"

var sharedLinkSlugRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func generateSharedLinkKey() (string, error) {
	var raw [50]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func sharedLinkCookieName(linkID string) string {
	return sharedLinkCookiePrefix + linkID
}

// sharedLinkCookieValue derives a deterministic HMAC from password_hash, id, and key so cookies
// survive server restarts and are automatically invalidated whenever the password changes or clears.
func sharedLinkCookieValue(link db.SharedLink) string {
	mac := hmac.New(sha256.New, []byte(link.PasswordHash))
	mac.Write([]byte(link.ID))
	mac.Write([]byte{':'})
	mac.Write([]byte(link.Key))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func hasValidSharedLinkCookie(r *http.Request, link db.SharedLink) bool {
	if link.PasswordHash == "" {
		return true
	}
	c, err := r.Cookie(sharedLinkCookieName(link.ID))
	if err != nil || c.Value == "" {
		return false
	}
	expected := []byte(sharedLinkCookieValue(link))
	got := []byte(strings.TrimSpace(c.Value))
	return hmac.Equal(got, expected)
}

func extractSharedLinkParams(r *http.Request) (key, slug string) {
	q := r.URL.Query()
	return strings.TrimSpace(q.Get("key")), strings.TrimSpace(q.Get("slug"))
}

// resolveSharedLinkFromRequest validates ?key= or ?slug=, checks expiry, and optionally enforces the password cookie.
// Returns (link, httpStatus, message) where httpStatus == 0 indicates success.
func (s *Server) resolveSharedLinkFromRequest(r *http.Request, requirePasswordCookie bool) (db.SharedLink, int, string) {
	key, slug := extractSharedLinkParams(r)
	if key == "" && slug == "" {
		return db.SharedLink{}, http.StatusUnauthorized, "Authentication required"
	}
	link, err := s.store.GetSharedLinkByKeyOrSlug(r.Context(), key, slug)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return db.SharedLink{}, http.StatusNotFound, "Shared link not found"
		}
		return db.SharedLink{}, http.StatusInternalServerError, "Failed to query shared link"
	}
	if link.IsExpired(s.now()) {
		return db.SharedLink{}, http.StatusUnauthorized, "Shared link has expired"
	}
	if requirePasswordCookie && !hasValidSharedLinkCookie(r, link) {
		return db.SharedLink{}, http.StatusUnauthorized, "Password required"
	}
	return link, 0, ""
}

func (s *Server) buildSharedLinkResponse(ctx context.Context, d db.SharedLinkWithDetails, anonymous bool) (map[string]any, []*assetResponseDTO) {
	l := d.Link
	omitExif := anonymous && !l.ShowMetadata
	assets := buildAssetDTOs(d.Assets, omitExif)
	if anonymous {
		s.enrichPresentedAssets(ctx, l.UserID, d.Assets, assets, presentOptions{Anonymous: true, OmitExif: omitExif})
	}

	var password any
	if !anonymous && l.PasswordHash != "" {
		// Never expose bcrypt hash or plaintext; placeholder only signals a password is configured.
		password = "***"
	}

	resp := map[string]any{
		"id":            l.ID,
		"userId":        l.UserID,
		"key":           l.Key,
		"slug":          nullableString(l.Slug),
		"type":          l.Type,
		"description":   nullableString(l.Description),
		"password":      password,
		"expiresAt":     nullableString(l.ExpiresAt),
		"allowDownload": l.AllowDownload,
		"allowUpload":   false,
		"showMetadata":  l.ShowMetadata,
		"createdAt":     l.CreatedAt,
		"assets":        assets,
	}
	if l.Type == "ALBUM" && d.Album != nil {
		resp["album"] = buildAlbumResponse(*d.Album, d.Owner)
	}
	return resp, assets
}

type sharedLinkCreateRequest struct {
	Type          string              `json:"type"`
	AlbumID       string              `json:"albumId"`
	AssetIDs      []string            `json:"assetIds"`
	Description   nullableStringPatch `json:"description"`
	ExpiresAt     nullableStringPatch `json:"expiresAt"`
	Password      nullableStringPatch `json:"password"`
	Slug          nullableStringPatch `json:"slug"`
	AllowDownload *bool               `json:"allowDownload"`
	AllowUpload   *bool               `json:"allowUpload"`
	ShowMetadata  *bool               `json:"showMetadata"`
}

type sharedLinkEditRequest struct {
	Description   nullableStringPatch `json:"description"`
	ExpiresAt     nullableStringPatch `json:"expiresAt"`
	Password      nullableStringPatch `json:"password"`
	Slug          nullableStringPatch `json:"slug"`
	AllowDownload *bool               `json:"allowDownload"`
	AllowUpload   *bool               `json:"allowUpload"`
	ShowMetadata  *bool               `json:"showMetadata"`
}

type sharedLinkLoginRequest struct {
	Password string `json:"password"`
}

type sharedLinkAssetIDsRequest struct {
	AssetIDs []string `json:"assetIds"`
}

type sharedLinkAssetIDResult struct {
	AssetID string `json:"assetId"`
	Success bool   `json:"success"`
	Error   string `json:"error,omitempty"`
}

func normalizeSharedLinkSlug(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if !sharedLinkSlugRe.MatchString(s) {
		return "", errors.New("slug must contain only letters, numbers, '-' or '_' (max 64 chars)")
	}
	return s, nil
}

func normalizeSharedLinkExpiresAt(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	t, err := parseISO8601(s)
	if err != nil {
		return "", errors.New("invalid expiresAt timestamp")
	}
	return t.UTC().Format(time.RFC3339Nano), nil
}

func (s *Server) handleListSharedLinks(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	q := r.URL.Query()
	items, err := s.store.ListSharedLinks(r.Context(), db.SharedLinkFilter{
		UserID:  info.User.ID,
		AlbumID: q.Get("albumId"),
		ID:      q.Get("id"),
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to list shared links")
		return
	}
	out := make([]map[string]any, len(items))
	var allRows []db.SearchAssetRow
	var allAssets []*assetResponseDTO
	for i, d := range items {
		m, assets := s.buildSharedLinkResponse(r.Context(), d, false)
		allRows = append(allRows, d.Assets...)
		allAssets = append(allAssets, assets...)
		out[i] = m
	}
	s.enrichPresentedAssets(r.Context(), info.User.ID, allRows, allAssets, presentOptions{})
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateSharedLink(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req sharedLinkCreateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid shared link payload")
		return
	}
	if req.AllowUpload != nil && *req.AllowUpload {
		writeError(w, http.StatusBadRequest, "Anonymous uploads (allowUpload) are disabled on shared links")
		return
	}

	linkType := strings.ToUpper(strings.TrimSpace(req.Type))
	if linkType != "ALBUM" && linkType != "INDIVIDUAL" {
		writeError(w, http.StatusBadRequest, "type must be ALBUM or INDIVIDUAL")
		return
	}
	albumID := strings.TrimSpace(req.AlbumID)
	if linkType == "ALBUM" && albumID == "" {
		writeError(w, http.StatusBadRequest, "albumId is required for ALBUM shared links")
		return
	}

	allowDownload := true
	if req.AllowDownload != nil {
		allowDownload = *req.AllowDownload
	}
	showMetadata := true
	if req.ShowMetadata != nil {
		showMetadata = *req.ShowMetadata
	}

	var slug string
	if req.Slug.set {
		var err error
		slug, err = normalizeSharedLinkSlug(req.Slug.val)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	var expiresAt string
	if req.ExpiresAt.set {
		var err error
		expiresAt, err = normalizeSharedLinkExpiresAt(req.ExpiresAt.val)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	var passwordHash string
	if req.Password.set && req.Password.val != "" {
		hash, err := HashPassword(req.Password.val)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to hash shared link password")
			return
		}
		passwordHash = hash
	}

	key, err := generateSharedLinkKey()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to generate shared link key")
		return
	}

	details, err := s.store.CreateSharedLink(r.Context(), db.SharedLinkCreateInput{
		UserID:        info.User.ID,
		Key:           key,
		Slug:          slug,
		Type:          linkType,
		AlbumID:       albumID,
		Description:   strings.TrimSpace(req.Description.val),
		PasswordHash:  passwordHash,
		ExpiresAt:     expiresAt,
		AllowDownload: allowDownload,
		ShowMetadata:  showMetadata,
	}, req.AssetIDs)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrNotFound):
			writeError(w, http.StatusNotFound, "Album not found")
		case errors.Is(err, db.ErrAlreadyExists):
			writeError(w, http.StatusBadRequest, "Slug is already in use")
		default:
			writeError(w, http.StatusInternalServerError, "Failed to create shared link")
		}
		return
	}

	resp, assets := s.buildSharedLinkResponse(r.Context(), details, false)
	s.enrichPresentedAssets(r.Context(), info.User.ID, details.Assets, assets, presentOptions{})
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleGetSharedLink(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	details, err := s.store.GetSharedLinkByID(r.Context(), r.PathValue("id"), info.User.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Shared link not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to query shared link")
		return
	}
	resp, assets := s.buildSharedLinkResponse(r.Context(), details, false)
	s.enrichPresentedAssets(r.Context(), info.User.ID, details.Assets, assets, presentOptions{})
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleUpdateSharedLink(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req sharedLinkEditRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid shared link update payload")
		return
	}
	if req.AllowUpload != nil && *req.AllowUpload {
		writeError(w, http.StatusBadRequest, "Anonymous uploads (allowUpload) are disabled on shared links")
		return
	}

	var upd db.SharedLinkUpdateInput
	upd.AllowDownload = req.AllowDownload
	upd.ShowMetadata = req.ShowMetadata
	if req.Description.set {
		v := strings.TrimSpace(req.Description.val)
		upd.Description = &v
	}
	if req.Slug.set {
		slug, err := normalizeSharedLinkSlug(req.Slug.val)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		upd.Slug = &slug
	}
	if req.ExpiresAt.set {
		exp, err := normalizeSharedLinkExpiresAt(req.ExpiresAt.val)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		upd.ExpiresAt = &exp
	}
	if req.Password.set {
		if req.Password.val == "" {
			empty := ""
			upd.PasswordHash = &empty
		} else {
			hash, err := HashPassword(req.Password.val)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "Failed to hash shared link password")
				return
			}
			upd.PasswordHash = &hash
		}
	}

	details, err := s.store.UpdateSharedLink(r.Context(), r.PathValue("id"), info.User.ID, upd)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrNotFound):
			writeError(w, http.StatusNotFound, "Shared link not found")
		case errors.Is(err, db.ErrAlreadyExists):
			writeError(w, http.StatusBadRequest, "Slug is already in use")
		default:
			writeError(w, http.StatusInternalServerError, "Failed to update shared link")
		}
		return
	}
	resp, assets := s.buildSharedLinkResponse(r.Context(), details, false)
	s.enrichPresentedAssets(r.Context(), info.User.ID, details.Assets, assets, presentOptions{})
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDeleteSharedLink(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	if err := s.store.DeleteSharedLink(r.Context(), r.PathValue("id"), info.User.ID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Shared link not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to delete shared link")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func toSharedLinkAssetResults(results []db.SharedLinkAssetResult) []sharedLinkAssetIDResult {
	out := make([]sharedLinkAssetIDResult, len(results))
	for i, r := range results {
		out[i] = sharedLinkAssetIDResult{
			AssetID: r.AssetID,
			Success: r.Success,
			Error:   r.Error,
		}
	}
	return out
}

func (s *Server) handleAddSharedLinkAssets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req sharedLinkAssetIDsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid assetIds payload")
		return
	}
	if req.AssetIDs == nil {
		writeError(w, http.StatusBadRequest, "Missing assetIds array")
		return
	}

	results, err := s.store.AddSharedLinkAssets(r.Context(), r.PathValue("id"), info.User.ID, req.AssetIDs)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrNotFound):
			writeError(w, http.StatusNotFound, "Shared link not found")
		case errors.Is(err, db.ErrSharedLinkNotIndividual):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "Failed to add assets to shared link")
		}
		return
	}
	writeJSON(w, http.StatusOK, toSharedLinkAssetResults(results))
}

func (s *Server) handleRemoveSharedLinkAssets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req sharedLinkAssetIDsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid assetIds payload")
		return
	}
	if req.AssetIDs == nil {
		writeError(w, http.StatusBadRequest, "Missing assetIds array")
		return
	}

	results, err := s.store.RemoveSharedLinkAssets(r.Context(), r.PathValue("id"), info.User.ID, req.AssetIDs)
	if err != nil {
		switch {
		case errors.Is(err, db.ErrNotFound):
			writeError(w, http.StatusNotFound, "Shared link not found")
		case errors.Is(err, db.ErrSharedLinkNotIndividual):
			writeError(w, http.StatusBadRequest, err.Error())
		default:
			writeError(w, http.StatusInternalServerError, "Failed to remove assets from shared link")
		}
		return
	}
	writeJSON(w, http.StatusOK, toSharedLinkAssetResults(results))
}

func (s *Server) handleGetMySharedLink(w http.ResponseWriter, r *http.Request) {
	link, status, msg := s.resolveSharedLinkFromRequest(r, true)
	if status != 0 {
		writeError(w, status, msg)
		return
	}
	details, err := s.store.GetSharedLinkDetails(r.Context(), link.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Shared link not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to load shared link")
		return
	}
	resp, _ := s.buildSharedLinkResponse(r.Context(), details, true)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleLoginSharedLink(w http.ResponseWriter, r *http.Request) {
	link, status, msg := s.resolveSharedLinkFromRequest(r, false)
	if status != 0 {
		writeError(w, status, msg)
		return
	}

	ip := clientIP(r, s.trustedProxies)
	limiterKey := ip + ":" + link.ID
	release, ok := s.sharedLinkLimiter.Reserve(limiterKey)
	if !ok {
		writeError(w, http.StatusTooManyRequests, "Too many failed password attempts")
		return
	}

	var req sharedLinkLoginRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		release()
		writeError(w, http.StatusBadRequest, "Invalid shared link login payload")
		return
	}
	if req.Password == "" {
		writeError(w, http.StatusUnauthorized, "Incorrect password")
		return
	}

	if link.PasswordHash != "" {
		if err := bcrypt.CompareHashAndPassword([]byte(link.PasswordHash), []byte(req.Password)); err != nil {
			writeError(w, http.StatusUnauthorized, "Incorrect password")
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     sharedLinkCookieName(link.ID),
			Value:    sharedLinkCookieValue(link),
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
		})
	} else {
		release()
	}

	s.sharedLinkLimiter.Reset(limiterKey)

	details, err := s.store.GetSharedLinkDetails(r.Context(), link.ID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Shared link not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to load shared link")
		return
	}
	resp, _ := s.buildSharedLinkResponse(r.Context(), details, true)
	writeJSON(w, http.StatusCreated, resp)
}
