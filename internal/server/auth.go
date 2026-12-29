package server

import (
	"context"
	"crypto/rand"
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

const (
	accessTokenCookieName      = "immich_access_token"
	accessTokenCookieMaxAge    = 400 * 24 * 3600 // 400 days (browser/NSURLSession persistence cap)
	bcryptCost                 = 12
	pinElevationTTL            = 15 * time.Minute
	pinElevationRenewThreshold = 14 * time.Minute
)

var pinCodeRegexp = regexp.MustCompile(`^\d{6}$`)

// Valid bcrypt cost-12 hash used for constant-time rejection when email does not exist.
var dummyPasswordHash = []byte("$2a$12$R9h/cIPz0gi.URNNX3kh2OPST9/PgBkqquzi.Ss7KIUgO2t0jWMUW")

type authContextKey struct{}

type AuthInfo struct {
	User         db.User
	SessionID    string
	AuthMethod   string // "session", "api_key", or "shared_link"
	APIKeyID     string
	Permissions  []string
	SharedLink   *db.SharedLink
	IsElevated   bool
	PinExpiresAt string
}

func AuthFromContext(ctx context.Context) (AuthInfo, bool) {
	info, ok := ctx.Value(authContextKey{}).(AuthInfo)
	return info, ok
}

func HashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcryptCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

func generateSessionToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

// Session credentials take precedence over x-api-key so an invalid session never downgrades to an API key.
func extractCredential(r *http.Request) (method, token string) {
	if authz := strings.TrimSpace(r.Header.Get("Authorization")); authz != "" {
		scheme, val, ok := strings.Cut(authz, " ")
		if ok && strings.EqualFold(scheme, "Bearer") {
			if tok := strings.TrimSpace(val); tok != "" {
				return "session", tok
			}
		}
	}
	if c, err := r.Cookie(accessTokenCookieName); err == nil {
		if tok := strings.TrimSpace(c.Value); tok != "" {
			return "session", tok
		}
	}
	if userTok := strings.TrimSpace(r.Header.Get("x-immich-user-token")); userTok != "" {
		return "session", userTok
	}
	if apiKey := strings.TrimSpace(r.Header.Get("x-api-key")); apiKey != "" {
		return "api_key", apiKey
	}
	return "", ""
}

// requirePerm binds an explicit API-key permission directly to a route (regardless of HTTP method).
// Session authentication always passes; API keys must carry "all" or perm.
func (s *Server) requirePerm(perm string, next http.HandlerFunc) http.HandlerFunc {
	return s.requireAccess(perm, next)
}

// apiKeyAccessReadOnly allows any valid API key regardless of HTTP method (for auth inspection routes).
const apiKeyAccessReadOnly = "*"

func isAPIKeyPermitted(required string, perms []string) bool {
	if hasPermission(perms, "all") {
		return true
	}
	if required == apiKeyAccessReadOnly {
		return true
	}
	return hasPermission(perms, required)
}

func (s *Server) requirePermOrSharedLink(requiredPerm string, requireDownload bool, next http.HandlerFunc) http.HandlerFunc {
	return s.requireAccessOrSharedLink(requiredPerm, requireDownload, next)
}

func (s *Server) requireAccess(requiredPerm string, next http.HandlerFunc) http.HandlerFunc {
	return s.requireAccessImpl(requiredPerm, false, false, next)
}

func (s *Server) requireAccessOrSharedLink(requiredPerm string, requireDownload bool, next http.HandlerFunc) http.HandlerFunc {
	return s.requireAccessImpl(requiredPerm, true, requireDownload, next)
}

func (s *Server) requireAccessImpl(requiredPerm string, allowSharedLink, requireDownload bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		method, token := extractCredential(r)
		if token == "" {
			if allowSharedLink {
				if key, slug := extractSharedLinkParams(r); key != "" || slug != "" {
					link, status, msg := s.resolveSharedLinkFromRequest(r, true)
					if status != 0 {
						writeError(w, status, msg)
						return
					}
					if requireDownload && !link.AllowDownload {
						writeError(w, http.StatusForbidden, "Downloads are disabled for this shared link")
						return
					}
					ctx := context.WithValue(r.Context(), authContextKey{}, AuthInfo{
						User:       db.User{ID: link.UserID},
						AuthMethod: "shared_link",
						SharedLink: &link,
					})
					next(w, r.WithContext(ctx))
					return
				}
			}
			writeError(w, http.StatusUnauthorized, "Authentication required")
			return
		}
		if method == "api_key" {
			key, user, err := s.lookupAPIKey(r.Context(), db.HashToken(token))
			if err != nil {
				if errors.Is(err, db.ErrNotFound) {
					writeError(w, http.StatusUnauthorized, "Invalid API key")
					return
				}
				writeError(w, http.StatusInternalServerError, "Authentication lookup failed")
				return
			}
			if !isAPIKeyPermitted(requiredPerm, key.Permissions) {
				writeError(w, http.StatusForbidden, "API key lacks required permission")
				return
			}
			ctx := context.WithValue(r.Context(), authContextKey{}, AuthInfo{
				User:        user,
				AuthMethod:  "api_key",
				APIKeyID:    key.ID,
				Permissions: key.Permissions,
			})
			next(w, r.WithContext(ctx))
			return
		}
		sess, user, err := s.lookupSession(r.Context(), db.HashToken(token))
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				writeError(w, http.StatusUnauthorized, "Invalid user token")
				return
			}
			writeError(w, http.StatusInternalServerError, "Authentication lookup failed")
			return
		}
		now := s.now().UTC()
		if ok, gen := s.authCache.shouldTouchSession(sess.ID, sess.LastUsed, now); ok {
			s.store.TouchSession(r.Context(), sess.ID)
			s.authCache.updateSessionLastUsed(sess.ID, now.Format(time.RFC3339Nano), gen)
		}
		var isElevated bool
		var pinExpiresAt string
		if exp, ok := db.ParseSessionPinExpiry(sess.PinExpiresAt); ok && exp.After(now) {
			isElevated = true
			pinExpiresAt = exp.Format(time.RFC3339)
		}
		ctx := context.WithValue(r.Context(), authContextKey{}, AuthInfo{
			User:         user,
			SessionID:    sess.ID,
			AuthMethod:   "session",
			IsElevated:   isElevated,
			PinExpiresAt: pinExpiresAt,
		})
		next(w, r.WithContext(ctx))
	}
}

func (s *Server) requireSession(next http.HandlerFunc) http.HandlerFunc {
	return s.requirePerm(apiKeyAccessReadOnly, func(w http.ResponseWriter, r *http.Request) {
		info, _ := AuthFromContext(r.Context())
		if info.AuthMethod != "session" {
			writeError(w, http.StatusForbidden, "Session authentication required")
			return
		}
		next(w, r)
	})
}

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return s.requireSession(func(w http.ResponseWriter, r *http.Request) {
		info, _ := AuthFromContext(r.Context())
		if !info.User.IsAdmin {
			writeError(w, http.StatusForbidden, "Admin access required")
			return
		}
		next(w, r)
	})
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type adminSignUpRequest struct {
	Email    string  `json:"email"`
	Name     *string `json:"name"`
	Password string  `json:"password"`
}

func (s *Server) handleAdminSignUp(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r, s.trustedProxies)
	release, ok := s.signUpLimiter.Reserve(ip)
	if !ok {
		writeError(w, http.StatusTooManyRequests, "Too many sign-up attempts")
		return
	}

	var req adminSignUpRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	if err := dec.Decode(&req); err != nil {
		release()
		writeError(w, http.StatusBadRequest, "Invalid sign-up payload")
		return
	}
	email := strings.TrimSpace(req.Email)
	if !db.IsValidEmail(email) {
		release()
		writeError(w, http.StatusBadRequest, "Invalid email address")
		return
	}
	if len(req.Password) < minPasswordLen {
		release()
		writeError(w, http.StatusBadRequest, "Password must be at least 8 characters")
		return
	}
	name := ""
	if req.Name != nil {
		name = strings.TrimSpace(*req.Name)
	}

	// Fast pre-check avoids wasting bcrypt CPU once the server is initialized;
	// CreateFirstAdmin re-checks atomically inside a BEGIN IMMEDIATE transaction.
	count, err := s.store.CountUsers(r.Context())
	if err != nil {
		release()
		writeError(w, http.StatusInternalServerError, "Failed to check server initialization state")
		return
	}
	if count > 0 {
		writeError(w, http.StatusBadRequest, "Admin already exists")
		return
	}

	hash, err := HashPassword(req.Password)
	if err != nil {
		release()
		writeError(w, http.StatusInternalServerError, "Failed to hash password")
		return
	}

	user, err := s.store.CreateFirstAdmin(r.Context(), email, name, hash)
	if err != nil {
		if errors.Is(err, db.ErrAlreadyExists) {
			writeError(w, http.StatusBadRequest, "Admin already exists")
			return
		}
		release()
		writeError(w, http.StatusInternalServerError, "Failed to create admin user")
		return
	}

	s.signUpLimiter.Reset(ip)
	s.writeUserAdminResponseStatus(w, r, user, http.StatusCreated)
}

type loginResponse struct {
	AccessToken          string  `json:"accessToken"`
	IsAdmin              bool    `json:"isAdmin"`
	IsOnboarded          bool    `json:"isOnboarded"`
	Name                 *string `json:"name"`
	ProfileImagePath     *string `json:"profileImagePath"`
	ShouldChangePassword bool    `json:"shouldChangePassword"`
	UserEmail            string  `json:"userEmail"`
	UserID               string  `json:"userId"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r, s.trustedProxies)
	release, ok := s.limiter.Reserve(ip)
	if !ok {
		writeError(w, http.StatusTooManyRequests, "Too many failed login attempts")
		return
	}

	var req loginRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	if err := dec.Decode(&req); err != nil {
		release()
		writeError(w, http.StatusBadRequest, "Invalid login payload")
		return
	}
	req.Email = strings.TrimSpace(req.Email)
	if req.Email == "" || req.Password == "" {
		writeError(w, http.StatusUnauthorized, "Incorrect email or password")
		return
	}

	user, err := s.store.GetUserByEmail(r.Context(), req.Email)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(req.Password))
			writeError(w, http.StatusUnauthorized, "Incorrect email or password")
			return
		}
		release()
		writeError(w, http.StatusInternalServerError, "Failed to query user")
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(req.Password)); err != nil {
		writeError(w, http.StatusUnauthorized, "Incorrect email or password")
		return
	}

	if err := s.issueLoginSession(w, r, user); err != nil {
		release()
		writeError(w, http.StatusInternalServerError, "Failed to create session")
		return
	}
	s.limiter.Reset(ip)
}

// issueLoginSession creates a standard (non-elevated) session token and cookie and writes LoginResponseDto.
func (s *Server) issueLoginSession(w http.ResponseWriter, r *http.Request, user db.User) error {
	token, err := generateSessionToken()
	if err != nil {
		return err
	}
	if _, err := s.store.CreateSessionWithDevice(r.Context(), user.ID, db.HashToken(token), parseSessionDevice(r)); err != nil {
		return err
	}
	// Persist cookie across iOS app restarts; omit Secure so LAN http:// access keeps it.
	http.SetCookie(w, &http.Cookie{
		Name:     accessTokenCookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   accessTokenCookieMaxAge,
		Expires:  s.now().UTC().Add(time.Duration(accessTokenCookieMaxAge) * time.Second),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusCreated, loginResponse{
		AccessToken:          token,
		IsAdmin:              user.IsAdmin,
		IsOnboarded:          user.IsOnboarded,
		Name:                 nullableString(user.Name),
		ProfileImagePath:     nullableString(user.ProfileImagePath),
		ShouldChangePassword: false,
		UserEmail:            user.Email,
		UserID:               user.ID,
	})
	return nil
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	if err := s.store.DeleteSession(r.Context(), info.SessionID); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to revoke session")
		return
	}
	s.authCache.invalidateSession(info.SessionID)
	s.emitSessionDelete(info.User.ID, info.SessionID)
	http.SetCookie(w, &http.Cookie{
		Name:     accessTokenCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"successful":  true,
		"redirectUri": "/auth/login",
	})
}

func (s *Server) handleValidateToken(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{
		"authStatus": true,
	})
}

type authStatusResponse struct {
	IsElevated   bool   `json:"isElevated"`
	Password     bool   `json:"password"`
	PinCode      bool   `json:"pinCode"`
	PinExpiresAt string `json:"pinExpiresAt,omitempty"`
}

func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	resp := authStatusResponse{
		IsElevated: false,
		Password:   info.User.PasswordHash != "",
		PinCode:    info.User.PinCodeHash != "",
	}
	if info.AuthMethod == "session" && info.IsElevated {
		resp.IsElevated = true
		resp.PinExpiresAt = info.PinExpiresAt
	}
	writeJSON(w, http.StatusOK, resp)
}

// touchPinElevation synchronously slides an active Elevated Session forward to now + 15min
// when less than 14 minutes remain, matching TouchSession throttling without background goroutines.
func (s *Server) touchPinElevation(r *http.Request) {
	info, ok := AuthFromContext(r.Context())
	if !ok || info.AuthMethod != "session" || !info.IsElevated {
		return
	}
	exp, ok := db.ParseSessionPinExpiry(info.PinExpiresAt)
	if !ok {
		return
	}
	now := s.now().UTC()
	if exp.Sub(now) >= pinElevationRenewThreshold {
		return
	}
	ok, gen := s.authCache.shouldTouchPinElevation(info.SessionID, now)
	if !ok {
		return
	}
	newExp := now.Add(pinElevationTTL).Format(time.RFC3339Nano)
	if err := s.store.SetSessionPinExpiresAt(r.Context(), info.User.ID, info.SessionID, newExp); err != nil {
		s.authCache.clearPinTouch(info.SessionID)
		return
	}
	s.authCache.updateSessionPinExpiry(info.SessionID, newExp, gen)
}

// requireElevatedSession enforces an active PIN-elevated session and slides its expiry forward.
func (s *Server) requireElevatedSession(w http.ResponseWriter, r *http.Request, info AuthInfo, msg string) bool {
	if !info.IsElevated {
		writeError(w, http.StatusForbidden, msg)
		return false
	}
	s.touchPinElevation(r)
	return true
}

func (s *Server) checkAssetAccess(w http.ResponseWriter, r *http.Request, info AuthInfo, asset db.Asset) bool {
	var locked bool
	if asset.Visibility == "locked" {
		locked = true
	} else if asset.Visibility == "hidden" {
		var err error
		locked, err = s.store.IsAssetOrParentLocked(r.Context(), info.User.ID, asset.ID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to verify asset lock state")
			return false
		}
	}
	if !locked {
		return true
	}
	return s.requireElevatedSession(w, r, info, "Locked asset requires elevated session")
}

func (s *Server) checkLockedUploadAllowed(w http.ResponseWriter, r *http.Request, info AuthInfo) bool {
	if info.AuthMethod != "session" {
		writeError(w, http.StatusForbidden, "Session authentication required for locked assets")
		return false
	}
	if info.User.PinCodeHash == "" {
		writeError(w, http.StatusBadRequest, "PIN code must be configured before uploading locked assets")
		return false
	}
	return s.requireElevatedSession(w, r, info, "Elevated session required for locked assets")
}

// verifyPinOrPassword checks either pinCode or account password under pinLimiter.
// Wrong credentials while signed in always return 400 (never 401) so the Web UI is not logged out.
func (s *Server) verifyPinOrPassword(w http.ResponseWriter, r *http.Request, info AuthInfo, pinCode, password string) bool {
	ip := clientIP(r, s.trustedProxies)
	release, ok := s.pinLimiter.Reserve(ip)
	if !ok {
		writeError(w, http.StatusTooManyRequests, "Too many failed verification attempts")
		return false
	}

	if pinCode != "" {
		if info.User.PinCodeHash == "" {
			release()
			writeError(w, http.StatusBadRequest, "PIN code is not set")
			return false
		}
		if !pinCodeRegexp.MatchString(pinCode) {
			release()
			writeError(w, http.StatusBadRequest, "PIN code must be 6 digits")
			return false
		}
		if err := bcrypt.CompareHashAndPassword([]byte(info.User.PinCodeHash), []byte(pinCode)); err != nil {
			writeError(w, http.StatusBadRequest, "Invalid PIN code")
			return false
		}
		s.pinLimiter.Reset(ip)
		return true
	}

	if password != "" {
		if err := bcrypt.CompareHashAndPassword([]byte(info.User.PasswordHash), []byte(password)); err != nil {
			writeError(w, http.StatusBadRequest, "Invalid password")
			return false
		}
		s.pinLimiter.Reset(ip)
		return true
	}

	release()
	writeError(w, http.StatusBadRequest, "PIN code or password is required")
	return false
}

type pinCodeSetupRequest struct {
	PinCode string `json:"pinCode"`
}

type pinCodeChangeRequest struct {
	NewPinCode string `json:"newPinCode"`
	Password   string `json:"password"`
	PinCode    string `json:"pinCode"`
}

type pinCodeResetRequest struct {
	Password string `json:"password"`
	PinCode  string `json:"pinCode"`
}

type sessionUnlockRequest struct {
	Password string `json:"password"`
	PinCode  string `json:"pinCode"`
}

func (s *Server) handleSetupPinCode(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req pinCodeSetupRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid PIN code payload")
		return
	}
	if !pinCodeRegexp.MatchString(req.PinCode) {
		writeError(w, http.StatusBadRequest, "PIN code must be 6 digits")
		return
	}
	if info.User.PinCodeHash != "" {
		writeError(w, http.StatusBadRequest, "PIN code is already configured")
		return
	}
	hash, err := HashPassword(req.PinCode)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to hash PIN code")
		return
	}
	if _, err := s.store.SetUserPinCode(r.Context(), info.User.ID, hash); err != nil {
		if errors.Is(err, db.ErrAlreadyExists) {
			writeError(w, http.StatusBadRequest, "PIN code is already configured")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to save PIN code")
		return
	}
	s.authCache.invalidateUser(info.User.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleChangePinCode(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req pinCodeChangeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid PIN code change payload")
		return
	}
	if !pinCodeRegexp.MatchString(req.NewPinCode) {
		writeError(w, http.StatusBadRequest, "newPinCode must be 6 digits")
		return
	}
	if info.User.PinCodeHash == "" {
		writeError(w, http.StatusBadRequest, "PIN code is not set")
		return
	}
	if req.PinCode == "" && req.Password == "" {
		writeError(w, http.StatusBadRequest, "Current PIN code or password is required")
		return
	}
	if !s.verifyPinOrPassword(w, r, info, req.PinCode, req.Password) {
		return
	}
	hash, err := HashPassword(req.NewPinCode)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to hash PIN code")
		return
	}
	if _, err := s.store.UpdateUserPinCode(r.Context(), info.User.ID, hash, info.SessionID); err != nil {
		if errors.Is(err, db.ErrInvalidInput) {
			writeError(w, http.StatusBadRequest, "PIN code is not set")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to update PIN code")
		return
	}
	s.authCache.invalidateUser(info.User.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleResetPinCode(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req pinCodeResetRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid PIN code reset payload")
		return
	}
	if info.User.PinCodeHash == "" {
		writeError(w, http.StatusBadRequest, "PIN code is not set")
		return
	}
	if req.PinCode == "" && req.Password == "" {
		writeError(w, http.StatusBadRequest, "Current PIN code or password is required")
		return
	}
	if !s.verifyPinOrPassword(w, r, info, req.PinCode, req.Password) {
		return
	}
	if _, err := s.store.ClearUserPinCode(r.Context(), info.User.ID); err != nil {
		if errors.Is(err, db.ErrInvalidInput) {
			writeError(w, http.StatusBadRequest, "PIN code is not set")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to reset PIN code")
		return
	}
	s.authCache.invalidateUser(info.User.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleUnlockAuthSession(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req sessionUnlockRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid session unlock payload")
		return
	}
	if req.PinCode == "" && req.Password == "" {
		writeError(w, http.StatusBadRequest, "PIN code or password is required")
		return
	}
	if !s.verifyPinOrPassword(w, r, info, req.PinCode, req.Password) {
		return
	}
	expiresAt := s.now().UTC().Add(pinElevationTTL).Format(time.RFC3339Nano)
	if err := s.store.SetSessionPinExpiresAt(r.Context(), info.User.ID, info.SessionID, expiresAt); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to unlock session")
		return
	}
	s.authCache.invalidateSession(info.SessionID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleLockAuthSession(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	if err := s.store.SetSessionPinExpiresAt(r.Context(), info.User.ID, info.SessionID, ""); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to lock session")
		return
	}
	s.authCache.invalidateSession(info.SessionID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleLockSession(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, "Missing session ID")
		return
	}
	if err := s.store.SetSessionPinExpiresAt(r.Context(), info.User.ID, id, ""); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Session not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to lock session")
		return
	}
	s.authCache.invalidateSession(id)
	w.WriteHeader(http.StatusNoContent)
}
