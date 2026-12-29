package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
)

func TestRunInitAdmin(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.json")
	dataDir := filepath.Join(tmp, "data")
	storageDir := filepath.Join(tmp, "library")
	cfgJSON := `{"listen":":2283","data_dir":"` + filepath.ToSlash(dataDir) + `","storage_dir":"` + filepath.ToSlash(storageDir) + `","server_version":"4.0.1","server_feature_level":1}`
	if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := runInitAdmin([]string{"--config", cfgPath, "--email", "tjx@example.com", "--password", "MyStrongPass!", "--name", "TJX"}); err != nil {
		t.Fatalf("init-admin failed: %v", err)
	}
	// Duplicate email must fail instead of overwriting existing admin.
	if err := runInitAdmin([]string{"--config", cfgPath, "--email", "tjx@example.com", "--password", "OtherPass!"}); err == nil {
		t.Fatal("expected error for duplicate admin email")
	}

	cfg, err := config.Load(cfgPath, false)
	if err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	u, err := store.GetUserByEmail(context.Background(), "tjx@example.com")
	if err != nil {
		t.Fatalf("query admin: %v", err)
	}
	if !u.IsAdmin || u.Name != "TJX" {
		t.Fatalf("unexpected admin user: %+v", u)
	}
	cost, err := bcrypt.Cost([]byte(u.PasswordHash))
	if err != nil || cost != 12 {
		t.Fatalf("expected bcrypt cost 12, got %d (err=%v)", cost, err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte("MyStrongPass!")); err != nil {
		t.Fatalf("password hash mismatch: %v", err)
	}
}

func TestVersionFlagAndFormat(t *testing.T) {
	origVersion, origCommit := version, commit
	t.Cleanup(func() {
		version, commit = origVersion, origCommit
	})

	version = "v0.1.0"
	commit = "abc1234"
	var buf bytes.Buffer
	if err := runServe([]string{"-version"}, &buf); err != nil {
		t.Fatalf("runServe -version failed: %v", err)
	}
	got := strings.TrimSpace(buf.String())
	want := "LumaJar v0.1.0 (abc1234, immich-compat v4.0.1)"
	if got != want {
		t.Fatalf("unexpected version output: got %q, want %q", got, want)
	}

	commit = ""
	if got := formatVersion(); got != "LumaJar v0.1.0 (immich-compat v4.0.1)" {
		t.Fatalf("unexpected version output without commit: got %q", got)
	}
}
