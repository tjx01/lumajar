package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/tjx01/lumajar/internal/config"
)

func TestExternalLibraryAdminDeleteAndFolderViews(t *testing.T) {
	extDir := filepath.Join(t.TempDir(), "old-photos")
	if err := os.MkdirAll(filepath.Join(extDir, "2020", "trip"), 0o755); err != nil {
		t.Fatal(err)
	}

	srv, store, cfg, _ := newTestEnv(t, func(c *config.Config) {
		c.ExternalLibraries = []config.ExternalLibrary{{Name: "old-photos", Path: extDir}}
	})
	admin := seedAdmin(t, store, "ext-admin@example.com", "StrongPass123!")

	loginRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "127.0.0.1:1234", map[string]string{
		"email":    admin.Email,
		"password": "StrongPass123!",
	}, nil)
	if loginRR.Code != http.StatusCreated {
		t.Fatalf("login failed: %d %s", loginRR.Code, loginRR.Body.String())
	}
	tok, _ := decodeMap(t, loginRR)["accessToken"].(string)
	authHdr := map[string]string{"Authorization": "Bearer " + tok}

	// Seed managed root photo and external root + subdir photos.
	managedRootPath := filepath.Join(cfg.StorageDir, "root.jpg")
	if err := os.WriteFile(managedRootPath, makeTestJPEG(t, 11), 0o644); err != nil {
		t.Fatal(err)
	}
	extRootPath := filepath.Join(extDir, "ext_root.jpg")
	if err := os.WriteFile(extRootPath, makeTestJPEG(t, 22), 0o644); err != nil {
		t.Fatal(err)
	}
	extSubPath := filepath.Join(extDir, "2020", "trip", "beach.jpg")
	if err := os.WriteFile(extSubPath, makeTestJPEG(t, 33), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := srv.library.Scan(context.Background(), admin.ID, nil); err != nil {
		t.Fatalf("scan failed: %v", err)
	}

	// Admin status reports external library online with 2 active assets.
	rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/admin/status", "", nil, authHdr)
	if rr.Code != http.StatusOK {
		t.Fatalf("admin status failed: %d %s", rr.Code, rr.Body.String())
	}
	var statusResp struct {
		ExternalLibraries []struct {
			Name       string `json:"name"`
			Path       string `json:"path"`
			Available  bool   `json:"available"`
			AssetCount int    `json:"assetCount"`
			Error      string `json:"error"`
		} `json:"externalLibraries"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &statusResp); err != nil {
		t.Fatal(err)
	}
	if len(statusResp.ExternalLibraries) != 1 || statusResp.ExternalLibraries[0].Name != "old-photos" ||
		!statusResp.ExternalLibraries[0].Available || statusResp.ExternalLibraries[0].AssetCount != 2 {
		t.Fatalf("unexpected externalLibraries status: %+v", statusResp.ExternalLibraries)
	}

	// Preferences enable folders.
	prefRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me/preferences", "", nil, authHdr)
	if prefRR.Code != http.StatusOK {
		t.Fatalf("preferences failed: %d", prefRR.Code)
	}
	var prefs struct {
		Folders struct {
			Enabled    bool `json:"enabled"`
			SidebarWeb bool `json:"sidebarWeb"`
		} `json:"folders"`
	}
	if err := json.Unmarshal(prefRR.Body.Bytes(), &prefs); err != nil {
		t.Fatal(err)
	}
	if !prefs.Folders.Enabled || !prefs.Folders.SidebarWeb {
		t.Fatalf("expected folders enabled in preferences, got %+v", prefs.Folders)
	}

	// Unique paths follow canonical format.
	upRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/view/folder/unique-paths", "", nil, authHdr)
	if upRR.Code != http.StatusOK {
		t.Fatalf("unique-paths failed: %d %s", upRR.Code, upRR.Body.String())
	}
	var paths []string
	if err := json.Unmarshal(upRR.Body.Bytes(), &paths); err != nil {
		t.Fatal(err)
	}
	wantPaths := []string{".", "external/old-photos", "external/old-photos/2020/trip"}
	if len(paths) != len(wantPaths) {
		t.Fatalf("got paths %v, want %v", paths, wantPaths)
	}
	for i := range wantPaths {
		if paths[i] != wantPaths[i] {
			t.Fatalf("path[%d] = %q, want %q", i, paths[i], wantPaths[i])
		}
	}

	// Missing path returns 400.
	if badRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/view/folder", "", nil, authHdr); badRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing path, got %d", badRR.Code)
	}

	// Query external subdir assets.
	subRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/view/folder?path="+url.QueryEscape("external/old-photos/2020/trip"), "", nil, authHdr)
	if subRR.Code != http.StatusOK {
		t.Fatalf("folder query failed: %d %s", subRR.Code, subRR.Body.String())
	}
	var subAssets []map[string]any
	if err := json.Unmarshal(subRR.Body.Bytes(), &subAssets); err != nil {
		t.Fatal(err)
	}
	if len(subAssets) != 1 || subAssets[0]["externalLibrary"] != "old-photos" {
		t.Fatalf("unexpected external folder assets: %+v", subAssets)
	}
	extAssetID := subAssets[0]["id"].(string)

	// Deleting external asset returns 400 and leaves disk file untouched.
	delRR := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{extAssetID}, "force": false}, authHdr)
	if delRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting external asset, got %d %s", delRR.Code, delRR.Body.String())
	}
	if _, err := os.Stat(extSubPath); err != nil {
		t.Fatalf("external file removed after rejected delete: %v", err)
	}

	// Original download and bulk ZIP archive read from external root.
	origReq := httptest.NewRequest(http.MethodGet, "/api/assets/"+extAssetID+"/original", nil)
	origReq.Header.Set("Authorization", "Bearer "+tok)
	origRR := httptest.NewRecorder()
	srv.Handler().ServeHTTP(origRR, origReq)
	if origRR.Code != http.StatusOK || origRR.Body.Len() == 0 {
		t.Fatalf("external original download failed: %d len=%d", origRR.Code, origRR.Body.Len())
	}

	zipRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/download/archive", "", map[string]any{"assetIds": []string{extAssetID}}, authHdr)
	if zipRR.Code != http.StatusOK {
		t.Fatalf("external download archive failed: %d %s", zipRR.Code, zipRR.Body.String())
	}
	zr, err := zip.NewReader(bytes.NewReader(zipRR.Body.Bytes()), int64(zipRR.Body.Len()))
	if err != nil || len(zr.File) != 1 || zr.File[0].Name != "beach.jpg" {
		t.Fatalf("unexpected zip archive for external asset: err=%v files=%d", err, len(zr.File))
	}

	// Archiving hides external asset from folder view.
	archRR := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+extAssetID, "", map[string]any{"visibility": "archive"}, authHdr)
	if archRR.Code != http.StatusOK {
		t.Fatalf("archive external asset failed: %d %s", archRR.Code, archRR.Body.String())
	}
	upAfter := doJSON(t, srv.Handler(), http.MethodGet, "/api/view/folder/unique-paths", "", nil, authHdr)
	var pathsAfter []string
	_ = json.Unmarshal(upAfter.Body.Bytes(), &pathsAfter)
	if len(pathsAfter) != 2 {
		t.Fatalf("expected archived external asset hidden from unique-paths, got %v", pathsAfter)
	}

	// API Key with folder.read permission can access folder views.
	createKeyRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "", map[string]any{"name": "fr", "permissions": []string{"folder.read"}}, authHdr)
	if createKeyRR.Code != http.StatusCreated {
		t.Fatalf("create api key failed: %d %s", createKeyRR.Code, createKeyRR.Body.String())
	}
	var keyResp struct {
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(createKeyRR.Body.Bytes(), &keyResp)
	akRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/view/folder/unique-paths", "", nil, map[string]string{"x-api-key": keyResp.Secret})
	if akRR.Code != http.StatusOK {
		t.Fatalf("folder.read API key failed: %d %s", akRR.Code, akRR.Body.String())
	}
}
