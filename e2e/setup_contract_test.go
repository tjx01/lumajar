package e2e

import (
	"net/http"
	"testing"
)

func TestAdminSignUpOpenAPIContract(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	ios := env.NewIOSClient()

	// 1. Empty DB reports isInitialized=false and isOnboarded=false.
	var cfg map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/server/config", nil, &cfg); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/server/config failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if cfg["isInitialized"] != false || cfg["isOnboarded"] != false {
		t.Fatalf("expected empty DB config to be uninitialized, got %v", cfg)
	}

	// 2. First admin sign-up returns 201 UserAdminResponseDto matching OpenAPI v4.0.1.
	var created map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/auth/admin-sign-up", map[string]any{
		"email":    "first-admin@example.com",
		"name":     "First Admin",
		"password": "SetupPassword1!",
	}, &created); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/auth/admin-sign-up failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if created["isAdmin"] != true || created["email"] != "first-admin@example.com" || created["name"] != "First Admin" {
		t.Fatalf("unexpected created admin payload: %v", created)
	}

	// 3. Server config now reports initialized and not yet onboarded.
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/server/config", nil, &cfg); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/server/config after setup failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if cfg["isInitialized"] != true || cfg["isOnboarded"] != false {
		t.Fatalf("expected initialized DB config with isOnboarded=false, got %v", cfg)
	}

	// 4. Subsequent sign-up attempt is permanently rejected with 400.
	resp, raw, err := ios.DoJSON(http.MethodPost, "/api/auth/admin-sign-up", map[string]any{
		"email":    "second-admin@example.com",
		"name":     "Second",
		"password": "SetupPassword1!",
	}, nil)
	if err != nil {
		t.Fatalf("second admin-sign-up request error: %v", err)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for locked admin-sign-up, got %d: %s", resp.StatusCode, string(raw))
	}
}
