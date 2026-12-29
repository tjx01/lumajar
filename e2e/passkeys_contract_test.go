package e2e

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/tjx01/lumajar/internal/config"
)

func e2eCBORHead(major byte, n uint64) []byte {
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

func e2eCBORBytes(b []byte) []byte { return append(e2eCBORHead(2, uint64(len(b))), b...) }
func e2eCBORText(s string) []byte  { return append(e2eCBORHead(3, uint64(len(s))), []byte(s)...) }
func e2eCBORInt(v int64) []byte {
	if v >= 0 {
		return e2eCBORHead(0, uint64(v))
	}
	return e2eCBORHead(1, uint64(-1-v))
}
func e2eCBORMap(pairs [][2][]byte) []byte {
	out := e2eCBORHead(5, uint64(len(pairs)))
	for _, p := range pairs {
		out = append(out, p[0]...)
		out = append(out, p[1]...)
	}
	return out
}

func TestPasskeysOpenAPIContract(t *testing.T) {
	const (
		originTop = "https://photos.example.com"
		rpTop     = "photos.example.com"
	)
	env := NewTestEnv(t, TestEnvOptions{
		ModifyConfig: func(cfg *config.Config) {
			cfg.Passkey = config.PasskeyConfig{
				Enabled:           true,
				Domain:            originTop,
				AdditionalDomains: []string{"https://photos.example.org"},
			}
		},
	})
	user := env.SeedUser("pk@example.com", "PK User", "Pass1234!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "Pass1234!"); err != nil {
		t.Fatalf("login: %v", err)
	}

	// 1. Verify /api/public/config and /api/config expose passkey.enabled=true and conform to OpenAPI.
	var pubCfg, usrCfg map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/public/config", nil, &pubCfg); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/public/config: err=%v status=%v body=%s", err, resp, string(raw))
	}
	if pubCfg["passkey"].(map[string]any)["enabled"] != true {
		t.Fatalf("expected public config passkey.enabled=true, got %v", pubCfg["passkey"])
	}
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/config", nil, &usrCfg); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/config: err=%v status=%v body=%s", err, resp, string(raw))
	}
	if usrCfg["passkey"].(map[string]any)["enabled"] != true {
		t.Fatalf("expected user config passkey.enabled=true, got %v", usrCfg["passkey"])
	}

	// Helper to send requests with explicit Origin header and full OpenAPI response validation.
	doOrigin := func(method, path string, payload any, out any, withAuth bool) (*http.Response, []byte) {
		t.Helper()
		hdr := map[string]string{"Origin": originTop}
		if payload != nil {
			hdr["Content-Type"] = "application/json"
		}
		var body []byte
		if payload != nil {
			var err error
			body, err = json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
		}
		saved := ios.AccessToken
		if !withAuth {
			ios.AccessToken = ""
		}
		resp, raw, err := ios.Do(method, path, bytes.NewReader(body), hdr)
		ios.AccessToken = saved
		if err != nil {
			t.Fatalf("%s %s contract error: %v (body: %s)", method, path, err, string(raw))
		}
		if out != nil && len(raw) > 0 {
			if err := json.Unmarshal(raw, out); err != nil {
				t.Fatalf("decode %s %s: %v (body: %s)", method, path, err, string(raw))
			}
		}
		return resp, raw
	}

	// 2. Registration start & finish.
	var regOpts map[string]any
	resp, raw := doOrigin(http.MethodPost, "/api/passkeys/registration/start", nil, &regOpts, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("registration/start: %d %s", resp.StatusCode, string(raw))
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	credID := make([]byte, 16)
	_, _ = rand.Read(credID)
	cidB64 := base64.RawURLEncoding.EncodeToString(credID)
	x, y := make([]byte, 32), make([]byte, 32)
	priv.PublicKey.X.FillBytes(x)
	priv.PublicKey.Y.FillBytes(y)
	coseKey := e2eCBORMap([][2][]byte{
		{e2eCBORInt(1), e2eCBORInt(2)},
		{e2eCBORInt(3), e2eCBORInt(-7)},
		{e2eCBORInt(-1), e2eCBORInt(1)},
		{e2eCBORInt(-2), e2eCBORBytes(x)},
		{e2eCBORInt(-3), e2eCBORBytes(y)},
	})
	rpHash := sha256.Sum256([]byte(rpTop))
	var regAuthData []byte
	regAuthData = append(regAuthData, rpHash[:]...)
	regAuthData = append(regAuthData, 0x01|0x04|0x40)
	regAuthData = append(regAuthData, 0, 0, 0, 0)
	regAuthData = append(regAuthData, make([]byte, 16)...)
	cidLen := make([]byte, 2)
	binary.BigEndian.PutUint16(cidLen, uint16(len(credID)))
	regAuthData = append(regAuthData, cidLen...)
	regAuthData = append(regAuthData, credID...)
	regAuthData = append(regAuthData, coseKey...)
	attObj := e2eCBORMap([][2][]byte{
		{e2eCBORText("fmt"), e2eCBORText("none")},
		{e2eCBORText("attStmt"), e2eCBORMap(nil)},
		{e2eCBORText("authData"), e2eCBORBytes(regAuthData)},
	})
	regClientData, _ := json.Marshal(map[string]any{
		"type":        "webauthn.create",
		"challenge":   regOpts["challenge"].(string),
		"origin":      originTop,
		"crossOrigin": false,
	})
	var created map[string]any
	resp, raw = doOrigin(http.MethodPost, "/api/passkeys/registration/finish", map[string]any{
		"name": "Contract Key",
		"response": map[string]any{
			"id":    cidB64,
			"rawId": cidB64,
			"type":  "public-key",
			"response": map[string]any{
				"clientDataJSON":    base64.RawURLEncoding.EncodeToString(regClientData),
				"attestationObject": base64.RawURLEncoding.EncodeToString(attObj),
			},
		},
	}, &created, true)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("registration/finish: %d %s", resp.StatusCode, string(raw))
	}
	pkID := created["id"].(string)

	// 3. List, Get, Patch, Authentication start/finish, Delete.
	var list []map[string]any
	resp, raw = doOrigin(http.MethodGet, "/api/passkeys", nil, &list, true)
	if resp.StatusCode != http.StatusOK || len(list) != 1 {
		t.Fatalf("GET /api/passkeys: %d %s", resp.StatusCode, string(raw))
	}
	var got map[string]any
	resp, raw = doOrigin(http.MethodGet, "/api/passkeys/"+pkID, nil, &got, true)
	if resp.StatusCode != http.StatusOK || got["id"] != pkID {
		t.Fatalf("GET /api/passkeys/{id}: %d %s", resp.StatusCode, string(raw))
	}
	var updated map[string]any
	resp, raw = doOrigin(http.MethodPatch, "/api/passkeys/"+pkID, map[string]any{"name": "Renamed Key"}, &updated, true)
	if resp.StatusCode != http.StatusOK || updated["name"] != "Renamed Key" {
		t.Fatalf("PATCH /api/passkeys/{id}: %d %s", resp.StatusCode, string(raw))
	}

	var authOpts map[string]any
	resp, raw = doOrigin(http.MethodPost, "/api/passkeys/authentication/start", nil, &authOpts, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authentication/start: %d %s", resp.StatusCode, string(raw))
	}
	var authData []byte
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x01|0x04)
	authData = append(authData, 0, 0, 0, 1)
	authClientData, _ := json.Marshal(map[string]any{
		"type":        "webauthn.get",
		"challenge":   authOpts["challenge"].(string),
		"origin":      originTop,
		"crossOrigin": false,
	})
	ch := sha256.Sum256(authClientData)
	digest := sha256.Sum256(append(append([]byte{}, authData...), ch[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	var loginResp map[string]any
	resp, raw = doOrigin(http.MethodPost, "/api/passkeys/authentication/finish", map[string]any{
		"response": map[string]any{
			"id":    cidB64,
			"rawId": cidB64,
			"type":  "public-key",
			"response": map[string]any{
				"clientDataJSON":    base64.RawURLEncoding.EncodeToString(authClientData),
				"authenticatorData": base64.RawURLEncoding.EncodeToString(authData),
				"signature":         base64.RawURLEncoding.EncodeToString(sig),
				"userHandle":        base64.RawURLEncoding.EncodeToString([]byte(user.ID)),
			},
		},
	}, &loginResp, false)
	if resp.StatusCode != http.StatusCreated || loginResp["userId"] != user.ID {
		t.Fatalf("authentication/finish: %d %s", resp.StatusCode, string(raw))
	}

	resp, raw = doOrigin(http.MethodDelete, "/api/passkeys/"+pkID, nil, nil, true)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /api/passkeys/{id}: %d %s", resp.StatusCode, string(raw))
	}
}
