package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/config"
)

// Minimal deterministic CBOR encoder for test COSE keys and WebAuthn attestationObjects.
func cborHead(major byte, n uint64) []byte {
	base := major << 5
	switch {
	case n < 24:
		return []byte{base | byte(n)}
	case n <= 0xff:
		return []byte{base | 24, byte(n)}
	case n <= 0xffff:
		b := make([]byte, 3)
		b[0] = base | 25
		binary.BigEndian.PutUint16(b[1:], uint16(n))
		return b
	default:
		b := make([]byte, 5)
		b[0] = base | 26
		binary.BigEndian.PutUint32(b[1:], uint32(n))
		return b
	}
}

func cborBytes(b []byte) []byte {
	return append(cborHead(2, uint64(len(b))), b...)
}

func cborText(s string) []byte {
	return append(cborHead(3, uint64(len(s))), []byte(s)...)
}

func cborInt(v int64) []byte {
	if v >= 0 {
		return cborHead(0, uint64(v))
	}
	return cborHead(1, uint64(-1-v))
}

type cborPair struct {
	k []byte
	v []byte
}

func cborMap(pairs []cborPair) []byte {
	out := cborHead(5, uint64(len(pairs)))
	for _, p := range pairs {
		out = append(out, p.k...)
		out = append(out, p.v...)
	}
	return out
}

type softAuthenticator struct {
	priv      *ecdsa.PrivateKey
	credID    []byte
	signCount uint32
}

func newSoftAuthenticator(t *testing.T) *softAuthenticator {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ECDSA key: %v", err)
	}
	credID := make([]byte, 16)
	if _, err := rand.Read(credID); err != nil {
		t.Fatalf("generate credential id: %v", err)
	}
	return &softAuthenticator{priv: priv, credID: credID}
}

func (a *softAuthenticator) makeRegistration(t *testing.T, challenge, origin, rpID string) map[string]any {
	t.Helper()
	x := make([]byte, 32)
	y := make([]byte, 32)
	a.priv.PublicKey.X.FillBytes(x)
	a.priv.PublicKey.Y.FillBytes(y)

	coseKey := cborMap([]cborPair{
		{cborInt(1), cborInt(2)},   // kty: EC2
		{cborInt(3), cborInt(-7)},  // alg: ES256
		{cborInt(-1), cborInt(1)},  // crv: P-256
		{cborInt(-2), cborBytes(x)},
		{cborInt(-3), cborBytes(y)},
	})

	rpHash := sha256.Sum256([]byte(rpID))
	var authData []byte
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x01|0x04|0x40|0x08|0x10) // UP | UV | AT | BE | BS
	sc := make([]byte, 4)
	binary.BigEndian.PutUint32(sc, a.signCount)
	authData = append(authData, sc...)
	authData = append(authData, make([]byte, 16)...) // AAGUID
	cidLen := make([]byte, 2)
	binary.BigEndian.PutUint16(cidLen, uint16(len(a.credID)))
	authData = append(authData, cidLen...)
	authData = append(authData, a.credID...)
	authData = append(authData, coseKey...)

	attObj := cborMap([]cborPair{
		{cborText("fmt"), cborText("none")},
		{cborText("attStmt"), cborMap(nil)},
		{cborText("authData"), cborBytes(authData)},
	})

	clientData, err := json.Marshal(map[string]any{
		"type":        "webauthn.create",
		"challenge":   challenge,
		"origin":      origin,
		"crossOrigin": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	cidB64 := base64.RawURLEncoding.EncodeToString(a.credID)
	return map[string]any{
		"id":    cidB64,
		"rawId": cidB64,
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
			"attestationObject": base64.RawURLEncoding.EncodeToString(attObj),
			"transports":        []string{"internal"},
		},
	}
}

func (a *softAuthenticator) makeAssertion(t *testing.T, challenge, origin, rpID, userID string, nextCount uint32) map[string]any {
	t.Helper()
	a.signCount = nextCount
	rpHash := sha256.Sum256([]byte(rpID))
	var authData []byte
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x01|0x04|0x08|0x10) // UP | UV | BE | BS (matches registration)
	sc := make([]byte, 4)
	binary.BigEndian.PutUint32(sc, nextCount)
	authData = append(authData, sc...)

	clientData, err := json.Marshal(map[string]any{
		"type":        "webauthn.get",
		"challenge":   challenge,
		"origin":      origin,
		"crossOrigin": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	clientHash := sha256.Sum256(clientData)
	signed := append(append([]byte{}, authData...), clientHash[:]...)
	digest := sha256.Sum256(signed)
	sig, err := ecdsa.SignASN1(rand.Reader, a.priv, digest[:])
	if err != nil {
		t.Fatalf("sign assertion: %v", err)
	}
	cidB64 := base64.RawURLEncoding.EncodeToString(a.credID)
	resp := map[string]any{
		"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
		"authenticatorData": base64.RawURLEncoding.EncodeToString(authData),
		"signature":         base64.RawURLEncoding.EncodeToString(sig),
	}
	if userID != "" {
		resp["userHandle"] = base64.RawURLEncoding.EncodeToString([]byte(userID))
	}
	return map[string]any{
		"id":       cidB64,
		"rawId":    cidB64,
		"type":     "public-key",
		"response": resp,
	}
}

func TestPasskeysDisabledByDefault(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	admin := seedAdmin(t, store, "admin@example.com", "Pass1234!")
	hdr := map[string]string{"Authorization": "Bearer " + loginWithHeaders(t, srv, admin.Email, "Pass1234!", nil)}

	pc := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/public/config", "", nil, nil))
	if pc["passkey"].(map[string]any)["enabled"] != false {
		t.Fatalf("expected public config passkey.enabled=false, got %v", pc["passkey"])
	}
	uc := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/config", "", nil, hdr))
	if uc["passkey"].(map[string]any)["enabled"] != false {
		t.Fatalf("expected user config passkey.enabled=false, got %v", uc["passkey"])
	}

	for _, tc := range []struct {
		path string
		hdr  map[string]string
	}{
		{"/api/passkeys/registration/start", hdr},
		{"/api/passkeys/registration/finish", hdr},
		{"/api/passkeys/authentication/start", nil},
		{"/api/passkeys/authentication/finish", nil},
	} {
		rr := doJSON(t, srv.Handler(), http.MethodPost, tc.path, "", map[string]any{"response": map[string]any{}}, tc.hdr)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("%s when disabled: got %d, want 400 (%s)", tc.path, rr.Code, rr.Body.String())
		}
	}

	// Management list remains reachable for session auth and returns [].
	listRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/passkeys", "", nil, hdr)
	if listRR.Code != http.StatusOK || strings.TrimSpace(listRR.Body.String()) != "[]" {
		t.Fatalf("GET /api/passkeys when disabled: got %d %s", listRR.Code, listRR.Body.String())
	}
}

func TestPasskeysDualDomainLifecycleAndSecurity(t *testing.T) {
	const (
		originTop = "https://photos.example.com"
		rpTop     = "photos.example.com"
		originCom = "https://photos.example.org"
		rpCom     = "photos.example.org"
	)
	srv, store, _, now := newTestEnv(t, func(cfg *config.Config) {
		cfg.Passkey = config.PasskeyConfig{
			Enabled:           true,
			Domain:            originTop,
			AdditionalDomains: []string{originCom},
		}
	})
	admin := seedAdmin(t, store, "admin@example.com", "Pass1234!")
	other := seedRegularUser(t, store, "other@example.com", "Pass1234!")
	tok := loginWithHeaders(t, srv, admin.Email, "Pass1234!", nil)
	otherTok := loginWithHeaders(t, srv, other.Email, "Pass1234!", nil)
	hdrTop := map[string]string{"Authorization": "Bearer " + tok, "Origin": originTop}
	hdrCom := map[string]string{"Authorization": "Bearer " + tok, "Origin": originCom}
	otherHdr := map[string]string{"Authorization": "Bearer " + otherTok, "Origin": originTop}

	// Dynamic passkey.enabled=true on runtime config, false on static defaults.
	if pc := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/public/config", "", nil, nil)); pc["passkey"].(map[string]any)["enabled"] != true {
		t.Fatalf("expected runtime public config passkey.enabled=true")
	}
	if uc := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/config", "", nil, hdrTop)); uc["passkey"].(map[string]any)["enabled"] != true {
		t.Fatalf("expected runtime user config passkey.enabled=true")
	}
	if pd := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/public/config/defaults", "", nil, nil)); pd["passkey"].(map[string]any)["enabled"] != false {
		t.Fatalf("expected public config defaults passkey.enabled=false")
	}
	if ud := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/config/defaults", "", nil, hdrTop)); ud["passkey"].(map[string]any)["enabled"] != false {
		t.Fatalf("expected user config defaults passkey.enabled=false")
	}

	// All 6 management endpoints reject x-api-key even with "all".
	keyRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "", map[string]any{
		"name": "all", "permissions": []string{"all"},
	}, hdrTop)
	apiKeyHdr := map[string]string{"x-api-key": decodeMap(t, keyRR)["secret"].(string), "Origin": originTop}
	dummyID := "00000000-0000-4000-8000-000000000000"
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/passkeys", nil},
		{http.MethodGet, "/api/passkeys/" + dummyID, nil},
		{http.MethodPatch, "/api/passkeys/" + dummyID, map[string]any{"name": "X"}},
		{http.MethodDelete, "/api/passkeys/" + dummyID, nil},
		{http.MethodPost, "/api/passkeys/registration/start", nil},
		{http.MethodPost, "/api/passkeys/registration/finish", map[string]any{"response": map[string]any{}}},
	} {
		if rr := doJSON(t, srv.Handler(), tc.method, tc.path, "", tc.body, apiKeyHdr); rr.Code != http.StatusForbidden {
			t.Fatalf("api-key %s %s expected 403, got %d (%s)", tc.method, tc.path, rr.Code, rr.Body.String())
		}
	}

	// Disallowed Origin rejected with 403; trusted proxy fallback works; untrusted spoof rejected.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/registration/start", "", nil, map[string]string{
		"Authorization": "Bearer " + tok,
		"Origin":        "https://evil.example.com",
	}); rr.Code != http.StatusForbidden {
		t.Fatalf("disallowed origin expected 403, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/authentication/start", "[2001:db8::1]:443", nil, map[string]string{
		"X-Forwarded-Proto": "https",
		"X-Forwarded-Host":  rpTop,
	}); rr.Code != http.StatusOK {
		t.Fatalf("trusted proxy fallback expected 200, got %d (%s)", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/authentication/start", "203.0.113.99:443", nil, map[string]string{
		"X-Forwarded-Proto": "https",
		"X-Forwarded-Host":  rpTop,
	}); rr.Code != http.StatusForbidden {
		t.Fatalf("untrusted spoofed X-Forwarded-* expected 403, got %d", rr.Code)
	}

	// Register credential on primary domain (flat @simplewebauthn/server JSON shape, no publicKey wrapper).
	startRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/registration/start", "", nil, hdrTop)
	if startRR.Code != http.StatusOK {
		t.Fatalf("registration/start: %d %s", startRR.Code, startRR.Body.String())
	}
	regOpts := decodeMap(t, startRR)
	if _, wrapped := regOpts["publicKey"]; wrapped {
		t.Fatalf("registration/start must return flat options without publicKey wrapper: %v", regOpts)
	}
	challenge := regOpts["challenge"].(string)
	if regOpts["rp"].(map[string]any)["id"] != rpTop {
		t.Fatalf("expected rp.id=%s, got %v", rpTop, regOpts["rp"])
	}

	authTop := newSoftAuthenticator(t)
	regResp := authTop.makeRegistration(t, challenge, originTop, rpTop)
	finishRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/registration/finish", "", map[string]any{
		"name":     "  ",
		"response": regResp,
	}, hdrTop)
	if finishRR.Code != http.StatusCreated {
		t.Fatalf("registration/finish: %d %s", finishRR.Code, finishRR.Body.String())
	}
	pk := decodeMap(t, finishRR)
	assertKeys(t, "PasskeyResponseDto", pk, "createdAt", "id", "name", "updatedAt", "usedAt")
	if pk["name"] != nil || pk["usedAt"] != nil {
		t.Fatalf("expected empty name and initial usedAt to be null, got %+v", pk)
	}
	pkID := pk["id"].(string)

	// Replay same registration challenge -> 400.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/registration/finish", "", map[string]any{
		"response": regResp,
	}, hdrTop); rr.Code != http.StatusBadRequest {
		t.Fatalf("replayed registration challenge expected 400, got %d", rr.Code)
	}

	// List, filter by ?id=, get, ownership check, UUID validation.
	var listed []map[string]any
	listRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/passkeys", "", nil, hdrTop)
	if err := json.Unmarshal(listRR.Body.Bytes(), &listed); err != nil || len(listed) != 1 || listed[0]["id"] != pkID {
		t.Fatalf("GET /api/passkeys unexpected: %d %s", listRR.Code, listRR.Body.String())
	}
	var filtered []map[string]any
	fltRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/passkeys?id="+pkID, "", nil, hdrTop)
	if err := json.Unmarshal(fltRR.Body.Bytes(), &filtered); err != nil || len(filtered) != 1 {
		t.Fatalf("GET /api/passkeys?id= unexpected: %d %s", fltRR.Code, fltRR.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/passkeys?id=not-a-uuid", "", nil, hdrTop); rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid ?id= expected 400, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/passkeys/"+pkID, "", nil, otherHdr); rr.Code != http.StatusNotFound {
		t.Fatalf("other user GET passkey expected 404, got %d", rr.Code)
	}

	// PATCH validation: missing name / "" / whitespace -> 400; string -> trimmed; null -> cleared.
	for _, bad := range []map[string]any{{}, {"name": ""}, {"name": "   "}} {
		if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/passkeys/"+pkID, "", bad, hdrTop); rr.Code != http.StatusBadRequest {
			t.Fatalf("PATCH bad payload %v expected 400, got %d", bad, rr.Code)
		}
	}
	updRR := doJSON(t, srv.Handler(), http.MethodPatch, "/api/passkeys/"+pkID, "", map[string]any{"name": "  iPhone 16  "}, hdrTop)
	if updRR.Code != http.StatusOK || decodeMap(t, updRR)["name"] != "iPhone 16" {
		t.Fatalf("PATCH rename failed: %d %s", updRR.Code, updRR.Body.String())
	}
	clrRR := doJSON(t, srv.Handler(), http.MethodPatch, "/api/passkeys/"+pkID, "", map[string]any{"name": nil}, hdrTop)
	if clrRR.Code != http.StatusOK || decodeMap(t, clrRR)["name"] != nil {
		t.Fatalf("PATCH null name failed: %d %s", clrRR.Code, clrRR.Body.String())
	}

	// Authentication start on primary domain returns flat options with rpId=photos.example.com and allowCredentials.
	authStartTop := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/authentication/start", "", nil, map[string]string{"Origin": originTop}))
	if _, wrapped := authStartTop["publicKey"]; wrapped {
		t.Fatalf("authentication/start must return flat options without publicKey wrapper: %v", authStartTop)
	}
	if authStartTop["rpId"] != rpTop {
		t.Fatalf("expected rpId=%s, got %v", rpTop, authStartTop["rpId"])
	}
	if allow, ok := authStartTop["allowCredentials"].([]any); !ok || len(allow) != 1 {
		t.Fatalf("expected 1 allowed credential on .top, got %v", authStartTop["allowCredentials"])
	}

	// Authentication start on .com must NOT expose .top credential (RPID isolation).
	authStartCom := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/authentication/start", "", nil, map[string]string{"Origin": originCom}))
	if allow, ok := authStartCom["allowCredentials"].([]any); ok && len(allow) > 0 {
		t.Fatalf("expected no .top credentials exposed on .com, got %v", allow)
	}
	// Attempting to authenticate on .com using the .top credential fails with 404.
	crossAssert := authTop.makeAssertion(t, authStartCom["challenge"].(string), originCom, rpCom, admin.ID, 1)
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/authentication/finish", "", map[string]any{
		"response": crossAssert,
	}, map[string]string{"Origin": originCom}); rr.Code != http.StatusNotFound {
		t.Fatalf("cross-domain assertion on .com expected 404, got %d (%s)", rr.Code, rr.Body.String())
	}

	// Valid authentication on .top succeeds (201 LoginResponseDto + cookie + isElevated==false + usedAt set).
	*now = now.Add(time.Minute)
	authStartTop2 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/authentication/start", "", nil, map[string]string{"Origin": originTop}))
	okAssert := authTop.makeAssertion(t, authStartTop2["challenge"].(string), originTop, rpTop, admin.ID, 5)
	loginRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/authentication/finish", "", map[string]any{
		"response": okAssert,
	}, map[string]string{"Origin": originTop})
	if loginRR.Code != http.StatusCreated {
		t.Fatalf("authentication/finish: %d %s", loginRR.Code, loginRR.Body.String())
	}
	loginBody := decodeMap(t, loginRR)
	assertKeys(t, "LoginResponseDto", loginBody, "accessToken", "isAdmin", "isOnboarded", "name", "profileImagePath", "shouldChangePassword", "userEmail", "userId")
	if loginBody["userId"] != admin.ID {
		t.Fatalf("unexpected userId: %v", loginBody["userId"])
	}
	if len(loginRR.Result().Cookies()) == 0 || loginRR.Result().Cookies()[0].Name != accessTokenCookieName {
		t.Fatalf("expected %s cookie set on passkey login", accessTokenCookieName)
	}
	// Session issued by passkey login MUST NOT bypass Locked Folder elevation.
	pkTok := loginBody["accessToken"].(string)
	statusBody := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, map[string]string{"Authorization": "Bearer " + pkTok}))
	if statusBody["isElevated"] != false {
		t.Fatalf("passkey session must have isElevated=false, got %v", statusBody["isElevated"])
	}
	// usedAt is now populated.
	afterPK := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/passkeys/"+pkID, "", nil, hdrTop))
	if afterPK["usedAt"] == nil {
		t.Fatalf("expected usedAt populated after login, got %+v", afterPK)
	}

	// Sign-counter anomaly (regressed counter <= stored 5) must be rejected with 401.
	authStartClone := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/authentication/start", "", nil, map[string]string{"Origin": originTop}))
	cloneAssert := authTop.makeAssertion(t, authStartClone["challenge"].(string), originTop, rpTop, admin.ID, 3)
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/authentication/finish", "", map[string]any{
		"response": cloneAssert,
	}, map[string]string{"Origin": originTop}); rr.Code != http.StatusUnauthorized {
		t.Fatalf("cloned authenticator expected 401, got %d (%s)", rr.Code, rr.Body.String())
	}

	// Register and authenticate separately on secondary domain (photos.example.org).
	regComStart := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/registration/start", "", nil, hdrCom))
	authCom := newSoftAuthenticator(t)
	regComRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/registration/finish", "", map[string]any{
		"name":     "COM Key",
		"response": authCom.makeRegistration(t, regComStart["challenge"].(string), originCom, rpCom),
	}, hdrCom)
	if regComRR.Code != http.StatusCreated {
		t.Fatalf("register on .com failed: %d %s", regComRR.Code, regComRR.Body.String())
	}
	authComStart := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/authentication/start", "", nil, map[string]string{"Origin": originCom}))
	authComRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/authentication/finish", "", map[string]any{
		"response": authCom.makeAssertion(t, authComStart["challenge"].(string), originCom, rpCom, admin.ID, 1),
	}, map[string]string{"Origin": originCom})
	if authComRR.Code != http.StatusCreated {
		t.Fatalf("auth on .com failed: %d %s", authComRR.Code, authComRR.Body.String())
	}

	// Expired challenge (>5m) rejected with 400.
	expStart := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/authentication/start", "", nil, map[string]string{"Origin": originTop}))
	*now = now.Add(6 * time.Minute)
	expAssert := authTop.makeAssertion(t, expStart["challenge"].(string), originTop, rpTop, admin.ID, 6)
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/authentication/finish", "", map[string]any{
		"response": expAssert,
	}, map[string]string{"Origin": originTop}); rr.Code != http.StatusBadRequest {
		t.Fatalf("expired challenge expected 400, got %d", rr.Code)
	}

	// Independent passkey login rate limiter returns 429 without affecting password login.
	for i := 0; i < 10; i++ {
		rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/authentication/finish", "198.51.100.7:1234", map[string]any{
			"response": map[string]any{"bad": true},
		}, map[string]string{"Origin": originTop})
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("attempt %d expected 400, got %d", i, rr.Code)
		}
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/passkeys/authentication/finish", "198.51.100.7:1234", map[string]any{
		"response": map[string]any{"bad": true},
	}, map[string]string{"Origin": originTop}); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("11th failed passkey login expected 429, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "198.51.100.7:1234", map[string]string{
		"email": admin.Email, "password": "Pass1234!",
	}, nil); rr.Code != http.StatusCreated {
		t.Fatalf("password login must remain unaffected by passkey limiter, got %d", rr.Code)
	}

	// Delete passkey (other user -> 404, owner -> 204, subsequent get -> 404).
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/passkeys/"+pkID, "", nil, otherHdr); rr.Code != http.StatusNotFound {
		t.Fatalf("other user delete expected 404, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/passkeys/"+pkID, "", nil, hdrTop); rr.Code != http.StatusNoContent {
		t.Fatalf("delete expected 204, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/passkeys/"+pkID, "", nil, hdrTop); rr.Code != http.StatusNotFound {
		t.Fatalf("get after delete expected 404, got %d", rr.Code)
	}
}

func TestPasskeyChallengeStoreCapacityAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	cs := newPasskeyChallengeStore(2, 5*time.Minute, func() time.Time { return now })

	ch := func(id, flow, user string) passkeyChallenge {
		var c passkeyChallenge
		c.flow = flow
		c.rpID = "photo.example.com"
		c.origin = "https://photo.example.com"
		c.userID = user
		c.session.Challenge = id
		return c
	}

	if err := cs.put(ch("c1", "registration", "u1")); err != nil {
		t.Fatal(err)
	}
	if err := cs.put(ch("c2", "authentication", "")); err != nil {
		t.Fatal(err)
	}
	if err := cs.put(ch("c3", "authentication", "")); err != errPasskeyChallengeFull {
		t.Fatalf("expected full error, got %v", err)
	}

	// Wrong flow burns the challenge on first attempt.
	if _, err := cs.consume("c1", "authentication", "photo.example.com", "https://photo.example.com", "u1"); err == nil {
		t.Fatalf("expected flow mismatch error")
	}
	if _, err := cs.consume("c1", "registration", "photo.example.com", "https://photo.example.com", "u1"); err == nil {
		t.Fatalf("expected burned challenge after failed consume")
	}

	// After TTL, c2 is pruned on put so c3 fits.
	now = now.Add(6 * time.Minute)
	if err := cs.put(ch("c3", "authentication", "")); err != nil {
		t.Fatalf("expected expired entry pruned, got %v", err)
	}
	keys := make([]string, 0, len(cs.entries))
	for k := range cs.entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if strings.Join(keys, ",") != "c3" {
		t.Fatalf("unexpected remaining keys: %v", keys)
	}
}
