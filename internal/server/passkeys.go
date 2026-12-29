package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
)

const (
	passkeyChallengeTTL        = 5 * time.Minute
	passkeyChallengeMaxEntries = 1024
	passkeyMaxNameRunes        = 128
)

var (
	errPasskeyChallengeFull      = errors.New("passkey challenge store is full")
	errPasskeyChallengeNotFound  = errors.New("passkey challenge not found or expired")
	errPasskeyUnknownCredential  = errors.New("passkey credential not found")
	passkeyUUIDv4Re              = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-4[0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)
)

type passkeyRP struct {
	origin string
	rpID   string
	wa     *webauthn.WebAuthn
}

func initPasskeyRPs(cfg config.Config) (map[string]*passkeyRP, error) {
	if !cfg.Passkey.Enabled {
		return nil, nil
	}
	pk, err := cfg.ValidatePasskey()
	if err != nil {
		return nil, err
	}
	origins := pk.AllowedOrigins()
	rps := make(map[string]*passkeyRP, len(origins))
	for _, orig := range origins {
		u, err := url.Parse(orig)
		if err != nil {
			return nil, fmt.Errorf("parse passkey origin %q: %w", orig, err)
		}
		rpID := strings.ToLower(u.Hostname())
		wa, err := webauthn.New(&webauthn.Config{
			RPID:          rpID,
			RPDisplayName: "LumaJar",
			RPOrigins:     []string{orig},
			AttestationPreference: protocol.PreferNoAttestation,
			AuthenticatorSelection: protocol.AuthenticatorSelection{
				ResidentKey:      protocol.ResidentKeyRequirementRequired,
				UserVerification: protocol.VerificationPreferred,
			},
			Timeouts: webauthn.TimeoutsConfig{
				Login: webauthn.TimeoutConfig{
					Enforce: true,
					Timeout: passkeyChallengeTTL,
				},
				Registration: webauthn.TimeoutConfig{
					Enforce: true,
					Timeout: passkeyChallengeTTL,
				},
			},
		})
		if err != nil {
			return nil, fmt.Errorf("init webauthn for %q: %w", orig, err)
		}
		rps[orig] = &passkeyRP{
			origin: orig,
			rpID:   rpID,
			wa:     wa,
		}
	}
	return rps, nil
}

type passkeyChallenge struct {
	flow      string // "registration" or "authentication"
	rpID      string
	origin    string
	userID    string
	session   webauthn.SessionData
	expiresAt time.Time
}

type passkeyChallengeStore struct {
	mu         sync.Mutex
	maxEntries int
	ttl        time.Duration
	now        func() time.Time
	entries    map[string]passkeyChallenge
}

func newPasskeyChallengeStore(maxEntries int, ttl time.Duration, now func() time.Time) *passkeyChallengeStore {
	if now == nil {
		now = time.Now
	}
	return &passkeyChallengeStore{
		maxEntries: maxEntries,
		ttl:        ttl,
		now:        now,
		entries:    make(map[string]passkeyChallenge),
	}
}

func (c *passkeyChallengeStore) put(ch passkeyChallenge) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now().UTC()
	for k, v := range c.entries {
		if now.After(v.expiresAt) {
			delete(c.entries, k)
		}
	}
	if len(c.entries) >= c.maxEntries {
		return errPasskeyChallengeFull
	}
	ch.expiresAt = now.Add(c.ttl)
	c.entries[ch.session.Challenge] = ch
	return nil
}

// consume deletes the challenge on first lookup so failed or mismatched attempts cannot replay it.
func (c *passkeyChallengeStore) consume(challenge, flow, rpID, origin, userID string) (passkeyChallenge, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[challenge]
	if !ok {
		return passkeyChallenge{}, errPasskeyChallengeNotFound
	}
	delete(c.entries, challenge)
	if c.now().UTC().After(entry.expiresAt) {
		return passkeyChallenge{}, errPasskeyChallengeNotFound
	}
	if entry.flow != flow || entry.rpID != rpID || entry.origin != origin {
		return passkeyChallenge{}, errPasskeyChallengeNotFound
	}
	if flow == "registration" && entry.userID != userID {
		return passkeyChallenge{}, errPasskeyChallengeNotFound
	}
	return entry, nil
}

func isTrustedPeer(r *http.Request, trusted []netip.Prefix) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return false
	}
	return isTrusted(peer, trusted)
}

func normalizeOriginHeader(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "null" {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", false
	}
	if u.Path != "" && u.Path != "/" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return "", false
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		return fmt.Sprintf("%s://%s:%s", scheme, hostname, port), true
	}
	return fmt.Sprintf("%s://%s", scheme, hostname), true
}

func (s *Server) resolvePasskeyRP(r *http.Request) (*passkeyRP, error) {
	var rawOrigin string
	if orig := strings.TrimSpace(r.Header.Get("Origin")); orig != "" {
		rawOrigin = orig
	} else {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		host := strings.TrimSpace(r.Host)
		if isTrustedPeer(r, s.trustedProxies) {
			if xfp := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); xfp != "" {
				first, _, _ := strings.Cut(xfp, ",")
				first = strings.ToLower(strings.TrimSpace(first))
				if first == "http" || first == "https" {
					scheme = first
				}
			}
			if xfh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); xfh != "" {
				first, _, _ := strings.Cut(xfh, ",")
				if h := strings.TrimSpace(first); h != "" {
					host = h
				}
			}
		}
		if host == "" {
			return nil, errors.New("missing origin")
		}
		rawOrigin = scheme + "://" + host
	}
	normalized, ok := normalizeOriginHeader(rawOrigin)
	if !ok {
		return nil, errors.New("invalid origin")
	}
	rp, ok := s.passkeyRPs[normalized]
	if !ok {
		return nil, errors.New("origin not allowed")
	}
	return rp, nil
}

type webauthnUser struct {
	user  db.User
	creds []webauthn.Credential
}

func (u webauthnUser) WebAuthnID() []byte {
	return []byte(u.user.ID)
}

func (u webauthnUser) WebAuthnName() string {
	return u.user.Email
}

func (u webauthnUser) WebAuthnDisplayName() string {
	if strings.TrimSpace(u.user.Name) != "" {
		return u.user.Name
	}
	return u.user.Email
}

func (u webauthnUser) WebAuthnCredentials() []webauthn.Credential {
	return u.creds
}

func dbPasskeyToWebAuthn(p db.Passkey) webauthn.Credential {
	var transports []protocol.AuthenticatorTransport
	for _, t := range p.Transports {
		transports = append(transports, protocol.AuthenticatorTransport(t))
	}
	return webauthn.Credential{
		ID:              p.CredentialID,
		PublicKey:       p.PublicKey,
		AttestationType: p.AttestationType,
		Transport:       transports,
		Flags: webauthn.CredentialFlags{
			UserPresent:    true,
			BackupEligible: p.BackupEligible,
			BackupState:    p.BackupState,
		},
		Authenticator: webauthn.Authenticator{
			AAGUID:    p.AAGUID,
			SignCount: p.SignCount,
		},
	}
}

func webauthnTransportsToStrings(ts []protocol.AuthenticatorTransport) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, string(t))
	}
	return out
}

type passkeyResponseDTO struct {
	ID        string  `json:"id"`
	Name      *string `json:"name"`
	CreatedAt string  `json:"createdAt"`
	UpdatedAt string  `json:"updatedAt"`
	UsedAt    *string `json:"usedAt"`
}

func toPasskeyDTO(p db.Passkey) passkeyResponseDTO {
	return passkeyResponseDTO{
		ID:        p.ID,
		Name:      nullableString(p.Name),
		CreatedAt: p.CreatedAt,
		UpdatedAt: p.UpdatedAt,
		UsedAt:    nullableString(p.UsedAt),
	}
}

func (s *Server) handleListPasskeys(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	filterID := strings.TrimSpace(r.URL.Query().Get("id"))
	if filterID != "" && !passkeyUUIDv4Re.MatchString(filterID) {
		writeError(w, http.StatusBadRequest, "Invalid passkey ID")
		return
	}
	rows, err := s.store.ListPasskeys(r.Context(), info.User.ID, filterID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to list passkeys")
		return
	}
	out := make([]passkeyResponseDTO, 0, len(rows))
	for _, row := range rows {
		out = append(out, toPasskeyDTO(row))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetPasskey(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := strings.TrimSpace(r.PathValue("id"))
	if !passkeyUUIDv4Re.MatchString(id) {
		writeError(w, http.StatusBadRequest, "Invalid passkey ID")
		return
	}
	row, err := s.store.GetPasskey(r.Context(), info.User.ID, id)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Passkey not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to get passkey")
		return
	}
	writeJSON(w, http.StatusOK, toPasskeyDTO(row))
}

func (s *Server) handleUpdatePasskey(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := strings.TrimSpace(r.PathValue("id"))
	if !passkeyUUIDv4Re.MatchString(id) {
		writeError(w, http.StatusBadRequest, "Invalid passkey ID")
		return
	}
	var raw map[string]json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&raw); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid passkey update payload")
		return
	}
	rawName, hasName := raw["name"]
	if !hasName {
		writeError(w, http.StatusBadRequest, "name field is required")
		return
	}
	trimmedRaw := bytes.TrimSpace(rawName)
	var name string
	if bytes.Equal(trimmedRaw, []byte("null")) {
		name = ""
	} else {
		var parsed string
		if err := json.Unmarshal(trimmedRaw, &parsed); err != nil {
			writeError(w, http.StatusBadRequest, "name must be a string or null")
			return
		}
		parsed = strings.TrimSpace(parsed)
		if parsed == "" {
			writeError(w, http.StatusBadRequest, "name must not be empty")
			return
		}
		if utf8.RuneCountInString(parsed) > passkeyMaxNameRunes {
			writeError(w, http.StatusBadRequest, "name is too long")
			return
		}
		name = parsed
	}
	updated, err := s.store.UpdatePasskeyName(r.Context(), info.User.ID, id, name)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Passkey not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to update passkey")
		return
	}
	writeJSON(w, http.StatusOK, toPasskeyDTO(updated))
}

func (s *Server) handleDeletePasskey(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	id := strings.TrimSpace(r.PathValue("id"))
	if !passkeyUUIDv4Re.MatchString(id) {
		writeError(w, http.StatusBadRequest, "Invalid passkey ID")
		return
	}
	if err := s.store.DeletePasskey(r.Context(), info.User.ID, id); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Passkey not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to delete passkey")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePasskeyRegistrationStart(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.Passkey.Enabled {
		writeError(w, http.StatusBadRequest, "Passkey authentication is disabled")
		return
	}
	rp, err := s.resolvePasskeyRP(r)
	if err != nil {
		writeError(w, http.StatusForbidden, "Passkey origin is not allowed")
		return
	}
	info, _ := AuthFromContext(r.Context())
	existing, err := s.store.ListPasskeysByRP(r.Context(), rp.rpID, info.User.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to load existing passkeys")
		return
	}
	creds := make([]webauthn.Credential, 0, len(existing))
	exclusions := make([]protocol.CredentialDescriptor, 0, len(existing))
	for _, row := range existing {
		c := dbPasskeyToWebAuthn(row)
		creds = append(creds, c)
		exclusions = append(exclusions, c.Descriptor())
	}
	waUser := webauthnUser{user: info.User, creds: creds}
	creation, sessData, err := rp.wa.BeginRegistration(
		waUser,
		webauthn.WithRegistrationOrigin(rp.origin),
		webauthn.WithExclusions(exclusions),
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to start passkey registration")
		return
	}
	if err := s.passkeyChallenges.put(passkeyChallenge{
		flow:    "registration",
		rpID:    rp.rpID,
		origin:  rp.origin,
		userID:  info.User.ID,
		session: *sessData,
	}); err != nil {
		writeError(w, http.StatusServiceUnavailable, "Too many pending passkey challenges")
		return
	}
	// Unwrap go-webauthn's publicKey envelope to match @simplewebauthn/server flat JSON.
	writeJSON(w, http.StatusOK, creation.Response)
}

type passkeyRegistrationFinishRequest struct {
	Name     *string         `json:"name"`
	Response json.RawMessage `json:"response"`
}

func (s *Server) handlePasskeyRegistrationFinish(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.Passkey.Enabled {
		writeError(w, http.StatusBadRequest, "Passkey authentication is disabled")
		return
	}
	rp, err := s.resolvePasskeyRP(r)
	if err != nil {
		writeError(w, http.StatusForbidden, "Passkey origin is not allowed")
		return
	}
	var req passkeyRegistrationFinishRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid passkey registration payload")
		return
	}
	respBytes := bytes.TrimSpace(req.Response)
	if len(respBytes) == 0 || bytes.Equal(respBytes, []byte("null")) {
		writeError(w, http.StatusBadRequest, "response is required")
		return
	}
	name := ""
	if req.Name != nil {
		name = strings.TrimSpace(*req.Name)
		if utf8.RuneCountInString(name) > passkeyMaxNameRunes {
			writeError(w, http.StatusBadRequest, "name is too long")
			return
		}
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(respBytes)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid WebAuthn registration response")
		return
	}
	info, _ := AuthFromContext(r.Context())
	ch, err := s.passkeyChallenges.consume(
		parsed.Response.CollectedClientData.Challenge,
		"registration",
		rp.rpID,
		rp.origin,
		info.User.ID,
	)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid or expired passkey challenge")
		return
	}

	existing, err := s.store.ListPasskeysByRP(r.Context(), rp.rpID, info.User.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to load existing passkeys")
		return
	}
	creds := make([]webauthn.Credential, 0, len(existing))
	for _, row := range existing {
		creds = append(creds, dbPasskeyToWebAuthn(row))
	}
	waUser := webauthnUser{user: info.User, creds: creds}
	cred, err := rp.wa.CreateCredential(waUser, ch.session, parsed)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Passkey registration verification failed")
		return
	}
	created, err := s.store.CreatePasskey(r.Context(), db.Passkey{
		UserID:          info.User.ID,
		Name:            name,
		RPID:            rp.rpID,
		CredentialID:    cred.ID,
		PublicKey:       cred.PublicKey,
		AttestationType: cred.AttestationType,
		AAGUID:          cred.Authenticator.AAGUID,
		SignCount:       cred.Authenticator.SignCount,
		Transports:      webauthnTransportsToStrings(cred.Transport),
		BackupEligible:  cred.Flags.BackupEligible,
		BackupState:     cred.Flags.BackupState,
	})
	if err != nil {
		if errors.Is(err, db.ErrAlreadyExists) {
			writeError(w, http.StatusConflict, "Passkey already registered")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to save passkey")
		return
	}
	writeJSON(w, http.StatusCreated, toPasskeyDTO(created))
}

func (s *Server) handlePasskeyAuthenticationStart(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.Passkey.Enabled {
		writeError(w, http.StatusBadRequest, "Passkey authentication is disabled")
		return
	}
	rp, err := s.resolvePasskeyRP(r)
	if err != nil {
		writeError(w, http.StatusForbidden, "Passkey origin is not allowed")
		return
	}
	existing, err := s.store.ListPasskeysByRP(r.Context(), rp.rpID, "")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to load passkeys")
		return
	}
	opts := []webauthn.LoginOption{
		webauthn.WithLoginOrigin(rp.origin),
		webauthn.WithUserVerification(protocol.VerificationPreferred),
	}
	if len(existing) > 0 {
		allow := make([]protocol.CredentialDescriptor, 0, len(existing))
		for _, row := range existing {
			c := dbPasskeyToWebAuthn(row)
			allow = append(allow, c.Descriptor())
		}
		opts = append(opts, webauthn.WithAllowedCredentials(allow))
	}
	assertion, sessData, err := rp.wa.BeginDiscoverableLogin(opts...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to start passkey authentication")
		return
	}
	if err := s.passkeyChallenges.put(passkeyChallenge{
		flow:    "authentication",
		rpID:    rp.rpID,
		origin:  rp.origin,
		session: *sessData,
	}); err != nil {
		writeError(w, http.StatusServiceUnavailable, "Too many pending passkey challenges")
		return
	}
	writeJSON(w, http.StatusOK, assertion.Response)
}

type passkeyAuthenticationFinishRequest struct {
	Response json.RawMessage `json:"response"`
}

func (s *Server) handlePasskeyAuthenticationFinish(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.Passkey.Enabled {
		writeError(w, http.StatusBadRequest, "Passkey authentication is disabled")
		return
	}
	rp, err := s.resolvePasskeyRP(r)
	if err != nil {
		writeError(w, http.StatusForbidden, "Passkey origin is not allowed")
		return
	}
	ip := clientIP(r, s.trustedProxies)
	release, ok := s.passkeyLimiter.Reserve(ip)
	if !ok {
		writeError(w, http.StatusTooManyRequests, "Too many failed passkey login attempts")
		return
	}

	var req passkeyAuthenticationFinishRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		release()
		writeError(w, http.StatusBadRequest, "Invalid passkey authentication payload")
		return
	}
	respBytes := bytes.TrimSpace(req.Response)
	if len(respBytes) == 0 || bytes.Equal(respBytes, []byte("null")) {
		release()
		writeError(w, http.StatusBadRequest, "response is required")
		return
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(respBytes)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid WebAuthn authentication response")
		return
	}
	ch, err := s.passkeyChallenges.consume(
		parsed.Response.CollectedClientData.Challenge,
		"authentication",
		rp.rpID,
		rp.origin,
		"",
	)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid or expired passkey challenge")
		return
	}

	var matchedRow db.Passkey
	var matchedUser db.User
	_, cred, err := rp.wa.ValidatePasskeyLogin(func(rawID, userHandle []byte) (webauthn.User, error) {
		pk, err := s.store.GetPasskeyByCredentialID(r.Context(), rawID, rp.rpID)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				return nil, errPasskeyUnknownCredential
			}
			return nil, err
		}
		if len(userHandle) > 0 && string(userHandle) != pk.UserID {
			return nil, errPasskeyUnknownCredential
		}
		u, err := s.store.GetUserByID(r.Context(), pk.UserID)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				return nil, errPasskeyUnknownCredential
			}
			return nil, err
		}
		matchedRow = pk
		matchedUser = u
		return webauthnUser{
			user:  u,
			creds: []webauthn.Credential{dbPasskeyToWebAuthn(pk)},
		}, nil
	}, ch.session, parsed)
	if err != nil {
		if errors.Is(err, errPasskeyUnknownCredential) {
			writeError(w, http.StatusNotFound, "Passkey credential not found")
			return
		}
		writeError(w, http.StatusUnauthorized, "Passkey authentication failed")
		return
	}
	if cred.Authenticator.CloneWarning {
		writeError(w, http.StatusUnauthorized, "Passkey sign counter anomaly detected")
		return
	}
	if err := s.store.RecordPasskeyUse(r.Context(), matchedRow.ID, cred.Authenticator.SignCount, cred.Flags.BackupState); err != nil {
		release()
		writeError(w, http.StatusInternalServerError, "Failed to update passkey usage")
		return
	}
	if err := s.issueLoginSession(w, r, matchedUser); err != nil {
		release()
		writeError(w, http.StatusInternalServerError, "Failed to create session")
		return
	}
	s.passkeyLimiter.Reset(ip)
}
