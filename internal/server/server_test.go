package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
)

func newTestEnv(t *testing.T, modify func(*config.Config)) (*Server, *db.Store, config.Config, *time.Time) {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Config{
		Listen:             ":0",
		DataDir:            filepath.Join(tmp, "data"),
		StorageDir:         filepath.Join(tmp, "library"),
		ServerVersion:      "4.0.1",
		ServerPrerelease:   nil,
		ServerFeatureLevel: 1,
		CaptureUnknownAPI:  true,
		TrustedProxies:     []string{"127.0.0.1", "::1", "2001:db8::1", "2001:db8::2"},
	}
	if modify != nil {
		modify(&cfg)
	}
	if err := os.MkdirAll(cfg.StorageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	srv, err := New(cfg, store, Options{
		LogsDir: filepath.Join(tmp, "logs"),
		Now:     func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	t.Cleanup(srv.Close)
	return srv, store, cfg, &now
}

func seedAdmin(t *testing.T, store *db.Store, email, password string) db.User {
	t.Helper()
	hash, err := HashPassword(password)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	u, err := store.CreateUser(context.Background(), email, "Admin", hash, true)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	return u
}

func doJSON(t *testing.T, h http.Handler, method, target, remoteAddr string, body any, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, target, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func decodeMap(t *testing.T, rr *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode JSON %q: %v", rr.Body.String(), err)
	}
	return m
}

func assertKeys(t *testing.T, name string, obj map[string]any, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if _, ok := obj[k]; !ok {
			t.Errorf("%s missing required key %q (got keys: %v)", name, k, obj)
		}
	}
}

func TestSQLiteSchemaAndPragmas(t *testing.T) {
	_, store, _, _ := newTestEnv(t, nil)

	// Load repo config.example.json to verify it parses cleanly.
	cfg, err := config.Load(filepath.Join("..", "..", "config.example.json"), false)
	if err != nil {
		t.Fatalf("load config.example.json: %v", err)
	}
	if cfg.Listen != ":2283" || cfg.ServerVersion != "4.0.1" {
		t.Fatalf("unexpected example config: %+v", cfg)
	}

	var mode string
	if err := store.DB().QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if strings.ToLower(mode) != "wal" {
		t.Fatalf("expected WAL journal_mode, got %q", mode)
	}

	var busy int
	if err := store.DB().QueryRow("PRAGMA busy_timeout").Scan(&busy); err != nil {
		t.Fatal(err)
	}
	if busy != 5000 {
		t.Fatalf("expected busy_timeout=5000, got %d", busy)
	}

	var fk int
	if err := store.DB().QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if fk != 1 {
		t.Fatalf("expected foreign_keys=1, got %d", fk)
	}

	for _, table := range []string{"users", "sessions", "assets", "asset_exif", "sync_acks"} {
		var name string
		err := store.DB().QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&name)
		if err != nil {
			t.Fatalf("missing table %s: %v", table, err)
		}
	}

	// Verify sync_acks composite PK (session_id, entity_type) and cascade delete on session removal.
	user := seedAdmin(t, store, "cascade@example.com", "pw123456")
	sess, err := store.CreateSession(context.Background(), user.ID, db.HashToken("tok"), "test")
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.DB().Exec(`INSERT INTO sync_acks (session_id, entity_type, ack_seq, updated_at) VALUES (?, ?, ?, ?)`,
		sess.ID, "AssetV2", 1, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		t.Fatalf("insert sync_ack: %v", err)
	}
	if _, err := store.DB().Exec(`INSERT INTO sync_acks (session_id, entity_type, ack_seq, updated_at) VALUES (?, ?, ?, ?)`,
		sess.ID, "AssetV2", 2, time.Now().UTC().Format(time.RFC3339)); err == nil {
		t.Fatal("expected duplicate (session_id, entity_type) insert to fail")
	}
	if err := store.DeleteSession(context.Background(), sess.ID); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM sync_acks WHERE session_id = ?`, sess.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("expected sync_acks to cascade delete with session, got %d rows", count)
	}
}

func TestAdminSignUpFlowAndConcurrency(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)

	// Empty DB reports isInitialized=false and isOnboarded=false.
	cfgRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/server/config", "203.0.113.10:1234", nil, nil)
	if cfgRR.Code != http.StatusOK {
		t.Fatalf("server/config expected 200, got %d", cfgRR.Code)
	}
	cfgBody := decodeMap(t, cfgRR)
	if cfgBody["isInitialized"] != false || cfgBody["isOnboarded"] != false {
		t.Fatalf("expected isInitialized=false and isOnboarded=false on empty DB, got %v", cfgBody)
	}

	// Reject invalid email and short password with 400.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/admin-sign-up", "203.0.113.10:1234", map[string]any{
		"email": "not-an-email", "name": "Admin", "password": "ValidPassword1!",
	}, nil); rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid email expected 400, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/admin-sign-up", "203.0.113.10:1234", map[string]any{
		"email": "first@example.com", "name": "Admin", "password": "short",
	}, nil); rr.Code != http.StatusBadRequest {
		t.Fatalf("short password expected 400, got %d", rr.Code)
	}

	// Concurrent admin-sign-up race: strictly 1 succeeds with 201, all others fail with 400.
	const total = 8
	codes := make(chan int, total)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/admin-sign-up", fmt.Sprintf("203.0.113.%d:1234", idx+20), map[string]any{
				"email": fmt.Sprintf("admin%d@example.com", idx), "name": "First Admin", "password": "StrongPassword1!",
			}, nil)
			codes <- rr.Code
		}(i)
	}
	close(start)
	wg.Wait()
	close(codes)

	var created, rejected int
	for code := range codes {
		switch code {
		case http.StatusCreated:
			created++
		case http.StatusBadRequest:
			rejected++
		default:
			t.Fatalf("unexpected concurrent sign-up status %d", code)
		}
	}
	if created != 1 || rejected != total-1 {
		t.Fatalf("expected exactly 1x201 and %dx400, got 201=%d 400=%d", total-1, created, rejected)
	}

	count, err := store.CountUsers(context.Background())
	if err != nil || count != 1 {
		t.Fatalf("expected exactly 1 user in DB, got count=%d err=%v", count, err)
	}

	// Subsequent sign-up attempts stay permanently locked with 400 and do not consume login limiter budget.
	for i := 0; i < 10; i++ {
		rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/admin-sign-up", "198.51.100.77:1234", map[string]any{
			"email": "late@example.com", "name": "Late", "password": "StrongPassword1!",
		}, nil)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("locked sign-up attempt %d expected 400, got %d", i+1, rr.Code)
		}
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/admin-sign-up", "198.51.100.77:1234", map[string]any{
		"email": "late@example.com", "name": "Late", "password": "StrongPassword1!",
	}, nil); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("sign-up attempt 11 expected 429 from dedicated signUpLimiter, got %d", rr.Code)
	}

	// Server config now reports initialized and not yet onboarded.
	cfgAfter := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/server/config", "203.0.113.10:1234", nil, nil))
	if cfgAfter["isInitialized"] != true || cfgAfter["isOnboarded"] != false {
		t.Fatalf("expected isInitialized=true and isOnboarded=false after sign-up, got %v", cfgAfter)
	}

	// Verify created admin password uses bcrypt cost 12 and login works from the same IP blocked by signUpLimiter.
	var winnerEmail, hash string
	if err := store.DB().QueryRow(`SELECT email, password_hash FROM users LIMIT 1`).Scan(&winnerEmail, &hash); err != nil {
		t.Fatal(err)
	}
	if cost, err := bcrypt.Cost([]byte(hash)); err != nil || cost != 12 {
		t.Fatalf("expected bcrypt cost 12, got %d (err=%v)", cost, err)
	}
	loginRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "198.51.100.77:1234", map[string]string{
		"email": winnerEmail, "password": "StrongPassword1!",
	}, nil)
	if loginRR.Code != http.StatusCreated {
		t.Fatalf("login after sign-up limiter saturation expected 201, got %d: %s", loginRR.Code, loginRR.Body.String())
	}
}

func TestHTTPServerTimeouts(t *testing.T) {
	srv, _, _, _ := newTestEnv(t, nil)
	hs := srv.NewHTTPServer()
	if hs.ReadHeaderTimeout <= 0 {
		t.Fatal("ReadHeaderTimeout must be set")
	}
	if hs.IdleTimeout <= 0 {
		t.Fatal("IdleTimeout must be set")
	}
	if hs.ReadTimeout != 0 {
		t.Fatalf("ReadTimeout must be 0, got %v", hs.ReadTimeout)
	}
	if hs.WriteTimeout != 0 {
		t.Fatalf("WriteTimeout must be 0, got %v", hs.WriteTimeout)
	}
}

func TestAuthAndAdminSignUpDisabled(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	user := seedAdmin(t, store, "admin@example.com", "CorrectHorse1!")

	cost, err := bcrypt.Cost([]byte(user.PasswordHash))
	if err != nil || cost != 12 {
		t.Fatalf("expected bcrypt cost 12, got %d (err=%v)", cost, err)
	}

	// Public admin-sign-up must be permanently locked (400) once a user exists.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/admin-sign-up", "203.0.113.5:1234", map[string]string{
		"email": "evil@example.com", "name": "Evil", "password": "evil-password",
	}, nil); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for locked admin-sign-up, got %d: %s", rr.Code, rr.Body.String())
	}

	// Protected routes reject unauthenticated calls with 401.
	protected := [][2]string{
		{http.MethodGet, "/api/server/about"},
		{http.MethodGet, "/api/server/storage"},
		{http.MethodGet, "/api/config"},
		{http.MethodPost, "/api/auth/logout"},
		{http.MethodPost, "/api/auth/validateToken"},
		{http.MethodGet, "/api/auth/status"},
		{http.MethodGet, "/api/users/me"},
		{http.MethodGet, "/api/users/me/preferences"},
		{http.MethodGet, "/api/users/" + user.ID + "/profile-image"},
		{http.MethodGet, "/api/albums"},
		{http.MethodGet, "/api/memories"},
		{http.MethodGet, "/api/partners"},
		{http.MethodGet, "/api/notifications"},
	}
	for _, ep := range protected {
		rr := doJSON(t, srv.Handler(), ep[0], ep[1], "203.0.113.5:1234", nil, nil)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without auth: expected 401, got %d", ep[0], ep[1], rr.Code)
		}
	}

	// Login succeeds with 201 and sets HttpOnly; SameSite=Lax cookie.
	loginRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "203.0.113.5:1234", map[string]string{
		"email": "ADMIN@example.com", "password": "CorrectHorse1!",
	}, map[string]string{"User-Agent": "Immich-iOS/4.0.1"})
	if loginRR.Code != http.StatusCreated {
		t.Fatalf("login expected 201, got %d: %s", loginRR.Code, loginRR.Body.String())
	}
	loginBody := decodeMap(t, loginRR)
	assertKeys(t, "LoginResponseDto", loginBody,
		"accessToken", "isAdmin", "isOnboarded", "name", "profileImagePath",
		"shouldChangePassword", "userEmail", "userId")
	if loginBody["profileImagePath"] != nil {
		t.Fatalf("expected profileImagePath=null, got %v", loginBody["profileImagePath"])
	}
	token, _ := loginBody["accessToken"].(string)
	if len(token) < 40 {
		t.Fatalf("expected 32-byte base64url token, got len=%d", len(token))
	}

	// DB stores SHA-256 hash, never plaintext token.
	var storedHash string
	if err := store.DB().QueryRow(`SELECT token_hash FROM sessions LIMIT 1`).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	if storedHash == token || storedHash != db.HashToken(token) {
		t.Fatalf("token hash mismatch: stored=%q raw=%q", storedHash, token)
	}

	// Cookie attributes check.
	var authCookie *http.Cookie
	for _, c := range loginRR.Result().Cookies() {
		if c.Name == "immich_access_token" {
			authCookie = c
		}
	}
	if authCookie == nil {
		t.Fatal("missing immich_access_token cookie")
	}
	if !authCookie.HttpOnly || authCookie.SameSite != http.SameSiteLaxMode || authCookie.Value != token || authCookie.Secure {
		t.Fatalf("unexpected cookie attributes: %+v", authCookie)
	}
	if authCookie.MaxAge != accessTokenCookieMaxAge {
		t.Fatalf("expected MaxAge=%d, got %d", accessTokenCookieMaxAge, authCookie.MaxAge)
	}
	if authCookie.Expires.Before(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("expected persistent Expires, got %v", authCookie.Expires)
	}

	// Bearer, Cookie, and fallback x-immich-user-token are recognized as session auth.
	for name, hdr := range map[string]map[string]string{
		"bearer":     {"Authorization": "Bearer " + token},
		"cookie":     {"Cookie": "immich_access_token=" + token},
		"user-token": {"x-immich-user-token": token},
	} {
		rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/validateToken", "203.0.113.5:1234", nil, hdr)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s validateToken expected 200, got %d: %s", name, rr.Code, rr.Body.String())
		}
		if body := decodeMap(t, rr); body["authStatus"] != true {
			t.Fatalf("%s expected authStatus=true, got %v", name, body)
		}
	}
	// Session tokens must no longer be accepted via x-api-key.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/validateToken", "203.0.113.5:1234", nil, map[string]string{
		"x-api-key": token,
	}); rr.Code != http.StatusUnauthorized {
		t.Fatalf("session token via x-api-key expected 401, got %d: %s", rr.Code, rr.Body.String())
	}

	// Auth status check.
	statusRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "203.0.113.5:1234", nil, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if statusRR.Code != http.StatusOK {
		t.Fatalf("auth/status expected 200, got %d", statusRR.Code)
	}
	assertKeys(t, "AuthStatusResponseDto", decodeMap(t, statusRR), "isElevated", "password", "pinCode")

	// Logout revokes token and clears cookie.
	logoutRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/logout", "203.0.113.5:1234", nil, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if logoutRR.Code != http.StatusOK {
		t.Fatalf("logout expected 200, got %d", logoutRR.Code)
	}
	logoutBody := decodeMap(t, logoutRR)
	if logoutBody["successful"] != true {
		t.Fatalf("expected successful=true, got %v", logoutBody)
	}
	afterRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/validateToken", "203.0.113.5:1234", nil, map[string]string{
		"Authorization": "Bearer " + token,
	})
	if afterRR.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after logout, got %d", afterRR.Code)
	}
}

func TestLoginRateLimitAndTrustedProxies(t *testing.T) {
	srv, store, _, now := newTestEnv(t, nil)
	seedAdmin(t, store, "user@example.com", "RightPassword!")

	// 1) Untrusted peer cannot bypass 429 by spoofing X-Forwarded-For.
	for i := 0; i < 10; i++ {
		rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "203.0.113.10:5000", map[string]string{
			"email": "user@example.com", "password": "wrong",
		}, map[string]string{"X-Forwarded-For": fmt.Sprintf("198.51.100.%d", i+1)})
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("untrusted attempt %d: expected 401, got %d", i+1, rr.Code)
		}
	}
	rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "203.0.113.10:5000", map[string]string{
		"email": "user@example.com", "password": "wrong",
	}, map[string]string{"X-Forwarded-For": "198.51.100.250"})
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("untrusted attempt 11 with spoofed XFF: expected 429, got %d", rr.Code)
	}

	// 2) Trusted proxy picks rightmost non-trusted hop; spoofed left-hand hops cannot bypass 429.
	for i := 0; i < 10; i++ {
		rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "[2001:db8::1]:44321", map[string]string{
			"email": "user@example.com", "password": "wrong",
		}, map[string]string{"X-Forwarded-For": fmt.Sprintf("10.0.0.%d, 198.51.100.7, 2001:db8::2", i+1)})
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("trusted attempt %d: expected 401, got %d", i+1, rr.Code)
		}
	}
	blocked := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "[2001:db8::1]:44321", map[string]string{
		"email": "user@example.com", "password": "RightPassword!",
	}, map[string]string{"X-Forwarded-For": "1.2.3.4, 198.51.100.7"})
	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("trusted attempt 11 same real IP with spoofed left XFF: expected 429, got %d", blocked.Code)
	}

	// Different real client IP through the same trusted proxy is unaffected.
	other := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "[2001:db8::1]:44321", map[string]string{
		"email": "user@example.com", "password": "RightPassword!",
	}, map[string]string{"X-Forwarded-For": "198.51.100.8"})
	if other.Code != http.StatusCreated {
		t.Fatalf("different IP via trusted proxy expected 201, got %d", other.Code)
	}

	// After 1 minute window elapses, previously blocked IP can log in again.
	*now = now.Add(61 * time.Second)
	after := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "[2001:db8::1]:44321", map[string]string{
		"email": "user@example.com", "password": "RightPassword!",
	}, map[string]string{"X-Forwarded-For": "198.51.100.7"})
	if after.Code != http.StatusCreated {
		t.Fatalf("expected 201 after window reset, got %d", after.Code)
	}
}

func TestLoginRateLimitConcurrent(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "user@example.com", "RightPassword!")

	// Invalid JSON (400) must release its reservation and not burn a failure slot.
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader("{bad-json"))
	req.RemoteAddr = "198.51.100.99:4000"
	badRR := httptest.NewRecorder()
	srv.Handler().ServeHTTP(badRR, req)
	if badRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid JSON, got %d", badRR.Code)
	}

	const total = 20
	codes := make(chan int, total)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "198.51.100.99:4000", map[string]string{
				"email": "user@example.com", "password": "wrong",
			}, nil)
			codes <- rr.Code
		}()
	}
	close(start)
	wg.Wait()
	close(codes)

	var unauthorized, tooMany int
	for code := range codes {
		switch code {
		case http.StatusUnauthorized:
			unauthorized++
		case http.StatusTooManyRequests:
			tooMany++
		default:
			t.Fatalf("unexpected status code %d", code)
		}
	}
	if unauthorized > 10 || unauthorized != 10 || tooMany != 10 {
		t.Fatalf("expected 10x401 and 10x429, got 401=%d 429=%d", unauthorized, tooMany)
	}
}

func TestTouchSessionThrottled(t *testing.T) {
	srv, store, _, now := newTestEnv(t, nil)
	user := seedAdmin(t, store, "touch@example.com", "Pass1234!")
	sess, err := store.CreateSession(context.Background(), user.ID, db.HashToken("tok-touch"), "test")
	if err != nil {
		t.Fatal(err)
	}

	recent := now.Add(-30 * time.Second).Format(time.RFC3339Nano)
	if _, err := store.DB().Exec(`UPDATE sessions SET last_used_at = ? WHERE id = ?`, recent, sess.ID); err != nil {
		t.Fatal(err)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/validateToken", "", nil, map[string]string{
		"Authorization": "Bearer tok-touch",
	}); rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	var got string
	if err := store.DB().QueryRow(`SELECT last_used_at FROM sessions WHERE id = ?`, sess.ID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != recent {
		t.Fatalf("expected recent last_used_at unchanged (%q), got %q", recent, got)
	}

	stale := now.Add(-2 * time.Minute).Format(time.RFC3339Nano)
	if _, err := store.DB().Exec(`UPDATE sessions SET last_used_at = ? WHERE id = ?`, stale, sess.ID); err != nil {
		t.Fatal(err)
	}
	// Bypass the in-memory auth cache after mutating SQLite directly.
	srv.authCache.invalidateAll()
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/validateToken", "", nil, map[string]string{
		"Authorization": "Bearer tok-touch",
	}); rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if err := store.DB().QueryRow(`SELECT last_used_at FROM sessions WHERE id = ?`, sess.ID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got == stale {
		t.Fatalf("expected stale last_used_at to be updated, still %q", got)
	}
}

func TestWellKnownImmichDiscovery(t *testing.T) {
	srv, _, _, _ := newTestEnv(t, nil)

	rr := doJSON(t, srv.Handler(), http.MethodGet, "/.well-known/immich", "", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("expected application/json Content-Type, got %q", ct)
	}
	body := decodeMap(t, rr)
	api, ok := body["api"].(map[string]any)
	if !ok || api["endpoint"] != "/api" {
		t.Fatalf("expected api.endpoint=/api, got %v", body)
	}

	// Keep /api/.well-known/immich unmapped (404) so clients configured with .../api do not resolve to .../api/api.
	apiRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/.well-known/immich", "", nil, nil)
	if apiRR.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for /api/.well-known/immich, got %d: %s", apiRR.Code, apiRR.Body.String())
	}
}

func TestAll20EndpointsContracts(t *testing.T) {
	srv, store, cfg, _ := newTestEnv(t, nil)
	user := seedAdmin(t, store, "me@example.com", "Pass1234!")

	loginRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "127.0.0.1:1234", map[string]string{
		"email": "me@example.com", "password": "Pass1234!",
	}, nil)
	token := decodeMap(t, loginRR)["accessToken"].(string)
	auth := map[string]string{"Authorization": "Bearer " + token}

	// Ping
	pingRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/server/ping", "", nil, nil)
	if pingRR.Code != http.StatusOK || strings.TrimSpace(pingRR.Body.String()) != `{"res":"pong"}` {
		t.Fatalf("ping unexpected: %d %s", pingRR.Code, pingRR.Body.String())
	}

	// Version: all 5 required fields, including prerelease:null
	verRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/server/version", "", nil, nil)
	if verRR.Code != http.StatusOK {
		t.Fatalf("version status %d", verRR.Code)
	}
	ver := decodeMap(t, verRR)
	assertKeys(t, "ServerVersionResponseDto", ver, "major", "minor", "patch", "prerelease", "featureLevel")
	if ver["major"] != float64(4) || ver["minor"] != float64(0) || ver["patch"] != float64(1) || ver["prerelease"] != nil || ver["featureLevel"] != float64(1) {
		t.Fatalf("unexpected version payload: %v", ver)
	}

	// About
	aboutRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/server/about", "", nil, auth)
	if aboutRR.Code != http.StatusOK {
		t.Fatalf("about status %d", aboutRR.Code)
	}
	assertKeys(t, "ServerAboutResponseDto", decodeMap(t, aboutRR), "licensed", "version", "versionUrl")

	// Media types
	mtRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/server/media-types", "", nil, nil)
	if mtRR.Code != http.StatusOK {
		t.Fatalf("media-types status %d", mtRR.Code)
	}
	assertKeys(t, "ServerMediaTypesResponseDto", decodeMap(t, mtRR), "image", "video", "sidecar")

	// Storage
	stRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/server/storage", "", nil, auth)
	if stRR.Code != http.StatusOK {
		t.Fatalf("storage status %d: %s", stRR.Code, stRR.Body.String())
	}
	st := decodeMap(t, stRR)
	assertKeys(t, "ServerStorageResponseDto", st,
		"diskAvailable", "diskAvailableRaw", "diskSize", "diskSizeRaw",
		"diskUsagePercentage", "diskUse", "diskUseRaw")
	if st["diskSizeRaw"].(float64) <= 0 {
		t.Fatalf("expected positive diskSizeRaw, got %v", st["diskSizeRaw"])
	}

	// Public config
	pcRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/public/config", "", nil, nil)
	if pcRR.Code != http.StatusOK {
		t.Fatalf("public/config status %d", pcRR.Code)
	}
	pc := decodeMap(t, pcRR)
	assertKeys(t, "PublicConfigDto", pc, "ffmpeg", "map", "oauth", "passkey", "passwordLogin", "server")
	if pc["passwordLogin"].(map[string]any)["enabled"] != true ||
		pc["oauth"].(map[string]any)["enabled"] != false ||
		pc["passkey"].(map[string]any)["enabled"] != false ||
		pc["map"].(map[string]any)["enabled"] != false {
		t.Fatalf("unexpected public config toggles: %v", pc)
	}

	// User config
	ucRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/config", "", nil, auth)
	if ucRR.Code != http.StatusOK {
		t.Fatalf("config status %d", ucRR.Code)
	}
	uc := decodeMap(t, ucRR)
	assertKeys(t, "UserConfigDto", uc,
		"ffmpeg", "image", "machineLearning", "map", "notifications",
		"oauth", "passkey", "passwordLogin", "reverseGeocoding", "server", "trash", "user")
	ml := uc["machineLearning"].(map[string]any)
	if ml["enabled"] != false ||
		ml["ocr"].(map[string]any)["enabled"] != false ||
		ml["facialRecognition"].(map[string]any)["enabled"] != false ||
		uc["reverseGeocoding"].(map[string]any)["enabled"] != true {
		t.Fatalf("unexpected feature flags in /api/config: %v", uc)
	}
	trashCfg := uc["trash"].(map[string]any)
	if trashCfg["enabled"] != true || trashCfg["days"] != float64(cfg.TrashDays) {
		t.Fatalf("unexpected trash config in /api/config: %v (want enabled=true days=%d)", trashCfg, cfg.TrashDays)
	}

	// Legacy server/config
	scRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/server/config", "", nil, nil)
	if scRR.Code != http.StatusOK {
		t.Fatalf("server/config status %d", scRR.Code)
	}
	sc := decodeMap(t, scRR)
	assertKeys(t, "ServerConfigDto", sc,
		"externalDomain", "isInitialized", "isOnboarded", "loginPageMessage",
		"maintenanceMode", "mapDarkStyleUrl", "mapLightStyleUrl", "minFaces",
		"oauthButtonText", "publicUsers", "trashDays", "userDeleteDelay")
	if sc["trashDays"] != float64(cfg.TrashDays) {
		t.Fatalf("expected trashDays=%d, got %v", cfg.TrashDays, sc["trashDays"])
	}

	// Legacy server/features
	sfRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/server/features", "", nil, nil)
	if sfRR.Code != http.StatusOK {
		t.Fatalf("server/features status %d", sfRR.Code)
	}
	sf := decodeMap(t, sfRR)
	assertKeys(t, "ServerFeaturesDto", sf,
		"configFile", "duplicateDetection", "email", "facialRecognition", "importFaces",
		"map", "oauth", "oauthAutoLaunch", "ocr", "passwordLogin", "realtimeTranscoding",
		"reverseGeocoding", "search", "sidecar", "smartSearch", "trash")
	for k, v := range sf {
		want := k == "passwordLogin" || k == "trash" || k == "search" || k == "reverseGeocoding"
		if v != want {
			t.Errorf("feature %q: expected %v, got %v", k, want, v)
		}
	}

	// Users/me
	meRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me", "", nil, auth)
	if meRR.Code != http.StatusOK {
		t.Fatalf("users/me status %d", meRR.Code)
	}
	me := decodeMap(t, meRR)
	assertKeys(t, "UserAdminResponseDto", me,
		"avatarColor", "clusterGroupId", "createdAt", "deletedAt", "email", "id",
		"isAdmin", "license", "name", "oauthId", "profileChangedAt", "profileImagePath",
		"quotaSizeInBytes", "quotaUsageInBytes", "shouldChangePassword", "status",
		"storageLabel", "updatedAt")
	uuidV4 := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	if !uuidV4.MatchString(me["id"].(string)) {
		t.Fatalf("user id is not UUID v4: %v", me["id"])
	}

	// Users/me/preferences
	prefRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me/preferences", "", nil, auth)
	if prefRR.Code != http.StatusOK {
		t.Fatalf("preferences status %d", prefRR.Code)
	}
	assertKeys(t, "UserPreferencesResponseDto", decodeMap(t, prefRR),
		"albums", "appriseNotifications", "cast", "download", "emailNotifications",
		"folders", "memories", "people", "purchase", "ratings", "recentlyAdded",
		"sharedLinks", "tags")

	// Profile image -> 404
	piRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/users/"+user.ID+"/profile-image", "", nil, auth)
	if piRR.Code != http.StatusNotFound {
		t.Fatalf("profile-image expected 404, got %d", piRR.Code)
	}

	// Empty array stubs
	for _, path := range []string{"/api/albums", "/api/memories", "/api/partners", "/api/notifications"} {
		rr := doJSON(t, srv.Handler(), http.MethodGet, path, "", nil, auth)
		if rr.Code != http.StatusOK || strings.TrimSpace(rr.Body.String()) != "[]" {
			t.Errorf("%s expected 200 [], got %d %q", path, rr.Code, rr.Body.String())
		}
	}
}

func TestUnknownAPICaptureRedactsSecrets(t *testing.T) {
	srv, _, cfg, _ := newTestEnv(t, nil)
	logsDir := filepath.Join(filepath.Dir(cfg.DataDir), "logs")

	rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/unknown/probe?token=secret-query-tok&foo=bar", "203.0.113.9:1234", map[string]string{
		"password": "secret-body-password",
	}, map[string]string{
		"Authorization": "Bearer secret-bearer-value",
		"Cookie":        "immich_access_token=secret-cookie-value",
		"x-api-key":     "secret-api-key-value",
		"User-Agent":    "TestAgent/1.0",
	})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rr.Code)
	}
	errBody := decodeMap(t, rr)
	if errBody["statusCode"] != float64(404) {
		t.Fatalf("expected JSON 404 body, got %v", errBody)
	}

	raw, err := os.ReadFile(filepath.Join(logsDir, "unknown-api.log"))
	if err != nil {
		t.Fatalf("read unknown-api.log: %v", err)
	}
	content := string(raw)
	if !strings.Contains(content, "/api/unknown/probe") || !strings.Contains(content, "foo=bar") || !strings.Contains(content, "TestAgent/1.0") {
		t.Fatalf("log missing expected metadata: %s", content)
	}
	for _, secret := range []string{
		"secret-bearer-value",
		"secret-cookie-value",
		"secret-api-key-value",
		"secret-body-password",
		"secret-query-tok",
	} {
		if strings.Contains(content, secret) {
			t.Fatalf("unknown-api.log leaked secret %q: %s", secret, content)
		}
	}

	// Verify capture_unknown_api=false skips writing the log.
	srv2, _, cfg2, _ := newTestEnv(t, func(c *config.Config) {
		c.CaptureUnknownAPI = false
	})
	rr2 := doJSON(t, srv2.Handler(), http.MethodGet, "/api/nope", "", nil, nil)
	if rr2.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rr2.Code)
	}
	logPath2 := filepath.Join(filepath.Dir(cfg2.DataDir), "logs", "unknown-api.log")
	if _, err := os.Stat(logPath2); !os.IsNotExist(err) {
		t.Fatalf("expected no unknown-api.log when disabled, err=%v", err)
	}
}

func TestUnknownAPILogRotation(t *testing.T) {
	srv, _, cfg, _ := newTestEnv(t, func(c *config.Config) {
		c.CaptureUnknownAPI = true
	})
	logsDir := filepath.Join(filepath.Dir(cfg.DataDir), "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logsDir, "unknown-api.log")
	if err := os.WriteFile(logPath, bytes.Repeat([]byte("a"), int(maxUnknownAPILogBytes)), 0o600); err != nil {
		t.Fatal(err)
	}

	rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/unknown/after-rotate", "", nil, nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rr.Code)
	}
	backupInfo, err := os.Stat(logPath + ".1")
	if err != nil || backupInfo.Size() != maxUnknownAPILogBytes {
		t.Fatalf("expected rotated backup of size %d, got info=%v err=%v", maxUnknownAPILogBytes, backupInfo, err)
	}
	activeRaw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read active unknown-api.log: %v", err)
	}
	if int64(len(activeRaw)) >= maxUnknownAPILogBytes || !strings.Contains(string(activeRaw), "/api/unknown/after-rotate") {
		t.Fatalf("expected fresh rotated log containing new entry, size=%d body=%s", len(activeRaw), string(activeRaw))
	}
}
