package server

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/media"
)

func makeSolidLandscapeJPEG(t *testing.T, w, h int, left, right color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if x < w/2 {
				img.SetRGBA(x, y, left)
			} else {
				img.SetRGBA(x, y, right)
			}
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func decodeJPEGDims(t *testing.T, data []byte) (int, int) {
	t.Helper()
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode jpeg config: %v", err)
	}
	return cfg.Width, cfg.Height
}

func TestAssetEditsLifecycleMediaAndSync(t *testing.T) {
	tmp := t.TempDir()
	extDir := filepath.Join(tmp, "external")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatalf("mkdir ext: %v", err)
	}
	extOrig := makeSolidLandscapeJPEG(t, 400, 200, color.RGBA{R: 255, G: 0, B: 0, A: 255}, color.RGBA{R: 0, G: 255, B: 0, A: 255})
	extFile := filepath.Join(extDir, "ext.jpg")
	if err := os.WriteFile(extFile, extOrig, 0o644); err != nil {
		t.Fatalf("write ext file: %v", err)
	}
	extSum := sha1.Sum(extOrig)

	cfg := config.Default()
	cfg.StorageDir = filepath.Join(tmp, "library")
	cfg.DataDir = filepath.Join(tmp, "data")
	cfg.ExternalLibraries = []config.ExternalLibrary{{Name: "nas", Path: extDir}}
	store, err := db.Open(filepath.Join(cfg.DataDir, "lumajar.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	srv, err := New(cfg, store, Options{MediaWorkers: 1})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	defer srv.Close()

	pwHash, err := HashPassword("EditPass123!")
	if err != nil {
		t.Fatalf("hash pw: %v", err)
	}
	user, err := store.CreateUser(context.Background(), "edit@example.com", "Editor", pwHash, true)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	loginRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "", json.RawMessage(`{"email":"edit@example.com","password":"EditPass123!"}`), nil)
	if loginRR.Code != http.StatusCreated {
		t.Fatalf("login failed: %d %s", loginRR.Code, loginRR.Body.String())
	}
	var loginResp map[string]any
	_ = json.Unmarshal(loginRR.Body.Bytes(), &loginResp)
	token := loginResp["accessToken"].(string)
	auth := map[string]string{"Authorization": "Bearer " + token}

	// Upload a 400x200 landscape JPEG and a video.
	imgBytes := makeSolidLandscapeJPEG(t, 400, 200, color.RGBA{R: 255, G: 0, B: 0, A: 255}, color.RGBA{R: 0, G: 0, B: 255, A: 255})
	imgSum := sha1.Sum(imgBytes)
	upRR := uploadMultipart(t, srv.Handler(), token, "edit.jpg", imgBytes, map[string]string{
		"fileCreatedAt":  "2026-12-12T10:00:00Z",
		"fileModifiedAt": "2026-12-12T10:00:00Z",
	}, map[string]string{"x-immich-checksum": base64.StdEncoding.EncodeToString(imgSum[:])})
	if upRR.Code != http.StatusCreated {
		t.Fatalf("upload image failed: %d %s", upRR.Code, upRR.Body.String())
	}
	var upResp map[string]any
	_ = json.Unmarshal(upRR.Body.Bytes(), &upResp)
	imgID := upResp["id"].(string)
	waitForThumbFiles(t, store, cfg.ThumbsDir(), imgID, user.ID)

	vidBytes := []byte("fake-mp4-video-content")
	vidSum := sha1.Sum(vidBytes)
	vidRR := uploadMultipart(t, srv.Handler(), token, "clip.mp4", vidBytes, map[string]string{
		"fileCreatedAt":  "2026-12-12T10:05:00Z",
		"fileModifiedAt": "2026-12-12T10:05:00Z",
	}, map[string]string{"x-immich-checksum": base64.StdEncoding.EncodeToString(vidSum[:])})
	if vidRR.Code != http.StatusCreated {
		t.Fatalf("upload video failed: %d %s", vidRR.Code, vidRR.Body.String())
	}
	var vidResp map[string]any
	_ = json.Unmarshal(vidRR.Body.Bytes(), &vidResp)
	vidID := vidResp["id"].(string)

	// Scan external library to ingest read-only ext.jpg.
	if err := srv.library.Scan(context.Background(), user.ID, nil); err != nil {
		t.Fatalf("scan external library: %v", err)
	}
	extAsset, err := store.GetAssetByChecksum(context.Background(), extSum[:])
	if err != nil {
		t.Fatalf("lookup external asset: %v", err)
	}
	waitForThumbFiles(t, store, cfg.ThumbsDir(), extAsset.ID, user.ID)

	// 1. Unedited GET /edits returns empty list.
	getRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/edits", "", nil, auth)
	if getRR.Code != http.StatusOK || !strings.Contains(getRR.Body.String(), `"edits":[]`) {
		t.Fatalf("expected empty edits, got %d %s", getRR.Code, getRR.Body.String())
	}

	// 2. Reject video, bad crop, bad angle, empty edits, unknown fields.
	for _, tc := range []struct {
		name string
		id   string
		body string
	}{
		{"video", vidID, `{"edits":[{"action":"rotate","parameters":{"angle":90}}]}`},
		{"empty", imgID, `{"edits":[]}`},
		{"bad-angle", imgID, `{"edits":[{"action":"rotate","parameters":{"angle":45}}]}`},
		{"bad-mirror", imgID, `{"edits":[{"action":"mirror","parameters":{"axis":"diag"}}]}`},
		{"oob-crop", imgID, `{"edits":[{"action":"crop","parameters":{"x":300,"y":0,"width":200,"height":100}}]}`},
		{"missing-height", imgID, `{"edits":[{"action":"crop","parameters":{"x":0,"y":0,"width":100}}]}`},
		{"unknown-field", imgID, `{"edits":[{"action":"rotate","parameters":{"angle":90,"extra":1}}]}`},
	} {
		rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+tc.id+"/edits", "", json.RawMessage(tc.body), auth)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("%s: expected 400, got %d %s", tc.name, rr.Code, rr.Body.String())
		}
	}

	// 3. Apply crop(0,0,200,100) + rotate(90 CW) -> edited 100x200 (ratio 0.5).
	origThumbRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=thumbnail", "", nil, auth)
	origETag := origThumbRR.Header().Get("ETag")

	putRR := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+imgID+"/edits", "",
		json.RawMessage(`{"edits":[{"action":"crop","parameters":{"x":0,"y":0,"width":200,"height":100}},{"action":"rotate","parameters":{"angle":90}}]}`), auth)
	if putRR.Code != http.StatusOK {
		t.Fatalf("PUT edits failed: %d %s", putRR.Code, putRR.Body.String())
	}
	var editResp struct {
		AssetID string `json:"assetId"`
		Edits   []struct {
			ID     string `json:"id"`
			Action string `json:"action"`
		} `json:"edits"`
	}
	if err := json.Unmarshal(putRR.Body.Bytes(), &editResp); err != nil {
		t.Fatalf("decode editResp: %v", err)
	}
	if editResp.AssetID != imgID || len(editResp.Edits) != 2 || editResp.Edits[0].ID == "" {
		t.Fatalf("unexpected editResp: %+v", editResp)
	}

	// AssetResponseDto keeps original 400x200 dims while setting isEdited=true.
	detailRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID, "", nil, auth)
	var detail map[string]any
	_ = json.Unmarshal(detailRR.Body.Bytes(), &detail)
	if detail["isEdited"] != true || detail["width"].(float64) != 400 || detail["height"].(float64) != 200 {
		t.Fatalf("unexpected asset detail after edit: isEdited=%v w=%v h=%v", detail["isEdited"], detail["width"], detail["height"])
	}

	// TimeBucket ratio uses edited_width/edited_height (100/200 = 0.5).
	bucketRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/bucket?timeBucket=2026-12-01", "", nil, auth)
	if bucketRR.Code != http.StatusOK {
		t.Fatalf("timeline bucket failed: %d %s", bucketRR.Code, bucketRR.Body.String())
	}
	var bucket struct {
		ID    []string  `json:"id"`
		Ratio []float64 `json:"ratio"`
	}
	_ = json.Unmarshal(bucketRR.Body.Bytes(), &bucket)
	foundRatio := false
	for i, id := range bucket.ID {
		if id == imgID && bucket.Ratio[i] == 0.5 {
			foundRatio = true
		}
	}
	if !foundRatio {
		t.Fatalf("expected ratio 0.5 for edited asset in time bucket, got %+v", bucket)
	}

	// Authenticated default edited=false serves unedited landscape thumbnail & original.
	defThumb := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=thumbnail", "", nil, auth)
	if w, h := decodeJPEGDims(t, defThumb.Body.Bytes()); w <= h {
		t.Fatalf("default thumbnail must be unedited landscape, got %dx%d", w, h)
	}
	edThumb := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=thumbnail&edited=true", "", nil, auth)
	if edThumb.Code != http.StatusOK {
		t.Fatalf("edited thumbnail failed: %d", edThumb.Code)
	}
	if w, h := decodeJPEGDims(t, edThumb.Body.Bytes()); w != 100 || h != 200 {
		t.Fatalf("expected edited thumbnail 100x200, got %dx%d", w, h)
	}
	edETag := edThumb.Header().Get("ETag")
	if edETag == "" || edETag == origETag {
		t.Fatalf("ETag must change with edited=true: orig=%q edited=%q", origETag, edETag)
	}
	if cc := edThumb.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("expected private, no-cache for edited=true, got %q", cc)
	}
	// size=fullsize&edited=true must NEVER short-circuit to unedited original 400x200.
	fullEdThumb := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=fullsize&edited=true", "", nil, auth)
	if w, h := decodeJPEGDims(t, fullEdThumb.Body.Bytes()); w != 100 || h != 200 {
		t.Fatalf("fullsize edited thumbnail must not return unedited original, got %dx%d", w, h)
	}
	// original default=false returns 400x200; original?edited=true returns 100x200 JPEG with 304 on ETag.
	defOrig := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/original", "", nil, auth)
	if w, h := decodeJPEGDims(t, defOrig.Body.Bytes()); w != 400 || h != 200 {
		t.Fatalf("default original must be unedited 400x200, got %dx%d", w, h)
	}
	edOrig := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/original?edited=true", "", nil, auth)
	if w, h := decodeJPEGDims(t, edOrig.Body.Bytes()); w != 100 || h != 200 {
		t.Fatalf("edited original must be 100x200, got %dx%d", w, h)
	}
	notMod := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/original?edited=true", "", nil, map[string]string{
		"Authorization": "Bearer " + token,
		"If-None-Match": edOrig.Header().Get("ETag"),
	})
	if notMod.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for matching edited original ETag, got %d", notMod.Code)
	}

	// Shared link forces edited=true even when edited=false or omitted, and rejects edit mutations.
	slRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/shared-links", "",
		json.RawMessage(`{"type":"INDIVIDUAL","assetIds":["`+imgID+`"],"allowDownload":true}`), auth)
	if slRR.Code != http.StatusCreated {
		t.Fatalf("create shared link failed: %d %s", slRR.Code, slRR.Body.String())
	}
	var slResp map[string]any
	_ = json.Unmarshal(slRR.Body.Bytes(), &slResp)
	slKey := slResp["key"].(string)

	for _, q := range []string{"", "&edited=false", "&edited=true"} {
		rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=fullsize&key="+slKey+q, "", nil, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("shared link thumbnail (%s) failed: %d", q, rr.Code)
		}
		if w, h := decodeJPEGDims(t, rr.Body.Bytes()); w != 100 || h != 200 {
			t.Fatalf("shared link thumbnail (%s) leaked unedited image: %dx%d", q, w, h)
		}
		orr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/original?key="+slKey+q, "", nil, nil)
		if orr.Code != http.StatusOK {
			t.Fatalf("shared link original (%s) failed: %d", q, orr.Code)
		}
		if w, h := decodeJPEGDims(t, orr.Body.Bytes()); w != 100 || h != 200 {
			t.Fatalf("shared link original (%s) leaked unedited image: %dx%d", q, w, h)
		}
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+imgID+"/edits?key="+slKey, "",
		json.RawMessage(`{"edits":[{"action":"rotate","parameters":{"angle":90}}]}`), nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("shared link must not write edits, got %d", rr.Code)
	}

	// Missing edited cache file is lazily rebuilt when serving thumbnail?edited=true.
	assetRow, _, _, _ := store.GetAsset(context.Background(), imgID, user.ID)
	editedPreviewAbs, _ := media.SafeJoin(cfg.ThumbsDir(), assetRow.EditedPreviewPath)
	_ = os.Remove(editedPreviewAbs)
	rebuilt := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=preview&edited=true", "", nil, auth)
	if rebuilt.Code != http.StatusOK {
		t.Fatalf("lazy rebuild failed: %d %s", rebuilt.Code, rebuilt.Body.String())
	}
	if w, h := decodeJPEGDims(t, rebuilt.Body.Bytes()); w != 100 || h != 200 {
		t.Fatalf("rebuilt preview dims got %dx%d, want 100x200", w, h)
	}

	// External asset edits succeed without altering the original file on disk.
	extPut := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+extAsset.ID+"/edits", "",
		json.RawMessage(`{"edits":[{"action":"rotate","parameters":{"angle":90}}]}`), auth)
	if extPut.Code != http.StatusOK {
		t.Fatalf("external asset edit failed: %d %s", extPut.Code, extPut.Body.String())
	}
	extAfter, err := os.ReadFile(extFile)
	if err != nil {
		t.Fatalf("read external file: %v", err)
	}
	if sha1.Sum(extAfter) != extSum {
		t.Fatal("external original file bytes changed after edit")
	}

	// Delete edits restores unedited state and busts ETag.
	delRR := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets/"+imgID+"/edits", "", nil, auth)
	if delRR.Code != http.StatusNoContent {
		t.Fatalf("DELETE edits failed: %d %s", delRR.Code, delRR.Body.String())
	}
	afterRevert := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=thumbnail&edited=true", "", nil, map[string]string{
		"Authorization": "Bearer " + token,
		"If-None-Match": edETag,
	})
	if afterRevert.Code != http.StatusOK {
		t.Fatalf("expected 200 after revert with stale edited ETag, got %d", afterRevert.Code)
	}
	if w, h := decodeJPEGDims(t, afterRevert.Body.Bytes()); w <= h {
		t.Fatalf("reverted thumbnail must be landscape again, got %dx%d", w, h)
	}

	// Re-apply edit, then force-delete asset -> edited cache files deleted and asset_edits soft-deleted.
	_ = doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+imgID+"/edits", "",
		json.RawMessage(`{"edits":[{"action":"rotate","parameters":{"angle":90}}]}`), auth)
	beforePurge, _, _, _ := store.GetAsset(context.Background(), imgID, user.ID)
	thumbAbs, _ := media.SafeJoin(cfg.ThumbsDir(), beforePurge.EditedThumbPath)
	prevAbs, _ := media.SafeJoin(cfg.ThumbsDir(), beforePurge.EditedPreviewPath)
	purgeRR := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", json.RawMessage(`{"ids":["`+imgID+`"],"force":true}`), auth)
	if purgeRR.Code != http.StatusNoContent {
		t.Fatalf("force delete failed: %d %s", purgeRR.Code, purgeRR.Body.String())
	}
	if _, err := os.Stat(thumbAbs); !os.IsNotExist(err) {
		t.Fatalf("expected edited thumb %s deleted on tombstone", thumbAbs)
	}
	if _, err := os.Stat(prevAbs); !os.IsNotExist(err) {
		t.Fatalf("expected edited preview %s deleted on tombstone", prevAbs)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/edits", "", nil, auth); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on tombstoned asset edits, got %d", rr.Code)
	}
	deletedEdits, err := store.ListDeletedAssetEditsForSync(context.Background(), user.ID, db.SyncCursor{}, 100)
	if err != nil || len(deletedEdits) == 0 {
		t.Fatalf("expected deleted asset_edits rows for Sync v2 after tombstone, got len=%d err=%v", len(deletedEdits), err)
	}
}

func TestAssetEditsPermissionsAndLockedFolder(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.StorageDir = filepath.Join(tmp, "library")
	cfg.DataDir = filepath.Join(tmp, "data")
	store, err := db.Open(filepath.Join(cfg.DataDir, "lumajar.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	srv, err := New(cfg, store, Options{MediaWorkers: 1})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	defer srv.Close()

	pwHash, _ := HashPassword("LockEdit123!")
	_, _ = store.CreateUser(context.Background(), "lock@example.com", "Lock User", pwHash, true)
	loginRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "", json.RawMessage(`{"email":"lock@example.com","password":"LockEdit123!"}`), nil)
	var loginResp map[string]any
	_ = json.Unmarshal(loginRR.Body.Bytes(), &loginResp)
	token := loginResp["accessToken"].(string)
	auth := map[string]string{"Authorization": "Bearer " + token}

	// Setup PIN and unlock so we can upload a locked asset, then lock session to test 403 guards.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/pin-code", "", json.RawMessage(`{"pinCode":"123456"}`), auth); rr.Code != http.StatusNoContent {
		t.Fatalf("setup pin failed: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", "", json.RawMessage(`{"pinCode":"123456"}`), auth); rr.Code != http.StatusNoContent {
		t.Fatalf("unlock before locked upload failed: %d %s", rr.Code, rr.Body.String())
	}
	imgBytes := makeSolidLandscapeJPEG(t, 200, 100, color.RGBA{R: 10, G: 20, B: 30, A: 255}, color.RGBA{R: 200, G: 210, B: 220, A: 255})
	sum := sha1.Sum(imgBytes)
	upRR := uploadMultipart(t, srv.Handler(), token, "locked.jpg", imgBytes, map[string]string{
		"fileCreatedAt":  "2026-12-12T10:00:00Z",
		"fileModifiedAt": "2026-12-12T10:00:00Z",
		"visibility":     "locked",
	}, map[string]string{"x-immich-checksum": base64.StdEncoding.EncodeToString(sum[:])})
	if upRR.Code != http.StatusCreated {
		t.Fatalf("upload locked failed: %d %s", upRR.Code, upRR.Body.String())
	}
	var upResp map[string]any
	_ = json.Unmarshal(upRR.Body.Bytes(), &upResp)
	lockedID := upResp["id"].(string)

	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/lock", "", nil, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("lock session failed: %d %s", rr.Code, rr.Body.String())
	}

	// Un-elevated session cannot GET/PUT/DELETE edits on a locked asset.
	for _, tc := range []struct{ method, body string }{
		{http.MethodGet, ""},
		{http.MethodPut, `{"edits":[{"action":"rotate","parameters":{"angle":90}}]}`},
		{http.MethodDelete, ""},
	} {
		var body any
		if tc.body != "" {
			body = json.RawMessage(tc.body)
		}
		rr := doJSON(t, srv.Handler(), tc.method, "/api/assets/"+lockedID+"/edits", "", body, auth)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("un-elevated %s locked edits expected 403, got %d %s", tc.method, rr.Code, rr.Body.String())
		}
	}

	// Unlock session -> PUT/GET/DELETE succeed.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", "", json.RawMessage(`{"pinCode":"123456"}`), auth); rr.Code != http.StatusNoContent {
		t.Fatalf("unlock failed: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+lockedID+"/edits", "",
		json.RawMessage(`{"edits":[{"action":"mirror","parameters":{"axis":"horizontal"}}]}`), auth); rr.Code != http.StatusOK {
		t.Fatalf("elevated PUT locked edits failed: %d %s", rr.Code, rr.Body.String())
	}

	// Check granular API key permissions.
	keyRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "",
		json.RawMessage(`{"name":"edit-read-only","permissions":["asset.edit.get"]}`), auth)
	if keyRR.Code != http.StatusCreated {
		t.Fatalf("create api key failed: %d %s", keyRR.Code, keyRR.Body.String())
	}
	var keyResp map[string]any
	_ = json.Unmarshal(keyRR.Body.Bytes(), &keyResp)
	roKey := map[string]string{"x-api-key": keyResp["secret"].(string)}

	// Upload normal unlocked image for API key check.
	img2 := makeSolidLandscapeJPEG(t, 200, 100, color.RGBA{R: 120, G: 0, B: 0, A: 255}, color.RGBA{R: 0, G: 0, B: 120, A: 255})
	sum2 := sha1.Sum(img2)
	up2RR := uploadMultipart(t, srv.Handler(), token, "normal.jpg", img2, map[string]string{
		"fileCreatedAt":  "2026-12-12T10:00:00Z",
		"fileModifiedAt": "2026-12-12T10:00:00Z",
	}, map[string]string{"x-immich-checksum": base64.StdEncoding.EncodeToString(sum2[:])})
	var up2Resp map[string]any
	_ = json.Unmarshal(up2RR.Body.Bytes(), &up2Resp)
	normalID := up2Resp["id"].(string)

	// Force DB width/height NULL to verify backfill on first edit.
	_, _ = store.DB().ExecContext(context.Background(), `UPDATE assets SET width = NULL, height = NULL WHERE id = ?`, normalID)

	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+normalID+"/edits", "", nil, roKey); rr.Code != http.StatusOK {
		t.Fatalf("roKey GET edits expected 200, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+normalID+"/edits", "",
		json.RawMessage(`{"edits":[{"action":"rotate","parameters":{"angle":90}}]}`), roKey); rr.Code != http.StatusForbidden {
		t.Fatalf("roKey PUT edits expected 403, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets/"+normalID+"/edits", "", nil, roKey); rr.Code != http.StatusForbidden {
		t.Fatalf("roKey DELETE edits expected 403, got %d", rr.Code)
	}

	// Edit with NULL width/height backfills original 200x100 dims.
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+normalID+"/edits", "",
		json.RawMessage(`{"edits":[{"action":"rotate","parameters":{"angle":90}}]}`), auth); rr.Code != http.StatusOK {
		t.Fatalf("PUT edit with NULL dims failed: %d %s", rr.Code, rr.Body.String())
	}
	// Read via API to check backfilled original dims.
	detRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+normalID, "", nil, auth)
	var det map[string]any
	_ = json.Unmarshal(detRR.Body.Bytes(), &det)
	if det["width"].(float64) != 200 || det["height"].(float64) != 100 || det["isEdited"] != true {
		t.Fatalf("expected backfilled orig 200x100 and isEdited=true, got w=%v h=%v edited=%v", det["width"], det["height"], det["isEdited"])
	}
}

func TestEditedThumbnailStaleFingerprintAndConcurrency(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.StorageDir = filepath.Join(tmp, "library")
	cfg.DataDir = filepath.Join(tmp, "data")
	store, err := db.Open(filepath.Join(cfg.DataDir, "lumajar.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	srv, err := New(cfg, store, Options{MediaWorkers: 1})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	defer srv.Close()

	pwHash, _ := HashPassword("RacePass123!")
	user, _ := store.CreateUser(context.Background(), "race@example.com", "Race User", pwHash, true)
	loginRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "", json.RawMessage(`{"email":"race@example.com","password":"RacePass123!"}`), nil)
	var loginResp map[string]any
	_ = json.Unmarshal(loginRR.Body.Bytes(), &loginResp)
	token := loginResp["accessToken"].(string)
	auth := map[string]string{"Authorization": "Bearer " + token}

	imgBytes := makeSolidLandscapeJPEG(t, 400, 200, color.RGBA{R: 20, G: 120, B: 220, A: 255}, color.RGBA{R: 220, G: 80, B: 20, A: 255})
	sum := sha1.Sum(imgBytes)
	upRR := uploadMultipart(t, srv.Handler(), token, "race.jpg", imgBytes, map[string]string{
		"fileCreatedAt":  "2026-12-12T10:00:00Z",
		"fileModifiedAt": "2026-12-12T10:00:00Z",
	}, map[string]string{"x-immich-checksum": base64.StdEncoding.EncodeToString(sum[:])})
	if upRR.Code != http.StatusCreated {
		t.Fatalf("upload failed: %d %s", upRR.Code, upRR.Body.String())
	}
	var upResp map[string]any
	_ = json.Unmarshal(upRR.Body.Bytes(), &upResp)
	imgID := upResp["id"].(string)
	waitForThumbFiles(t, store, cfg.ThumbsDir(), imgID, user.ID)

	// Case 1: Deterministic PUT race — snapshot old asset/fingerprint, then replace edits so old file is deleted and fingerprint advances.
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+imgID+"/edits", "",
		json.RawMessage(`{"edits":[{"action":"crop","parameters":{"x":0,"y":0,"width":200,"height":100}}]}`), auth); rr.Code != http.StatusOK {
		t.Fatalf("initial edit failed: %d %s", rr.Code, rr.Body.String())
	}
	staleAsset, _, _, err := store.GetAsset(context.Background(), imgID, user.ID)
	if err != nil {
		t.Fatalf("get stale asset: %v", err)
	}
	staleFP, err := store.GetActiveAssetEditFingerprint(context.Background(), imgID)
	if err != nil || staleFP == 0 {
		t.Fatalf("get stale fp: fp=%d err=%v", staleFP, err)
	}
	// Replace edits with a 90 CW rotation (200x400), deleting the old cache file and advancing sync_seq.
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+imgID+"/edits", "",
		json.RawMessage(`{"edits":[{"action":"rotate","parameters":{"angle":90}}]}`), auth); rr.Code != http.StatusOK {
		t.Fatalf("replace edit failed: %d %s", rr.Code, rr.Body.String())
	}
	req := newAuthRequest(http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=thumbnail&edited=true", token)
	rr := httptest.NewRecorder()
	if res := srv.serveEditedThumbnail(rr, req, staleAsset, "thumbnail", staleFP, "-edited-stale", "private, no-cache"); res != editedThumbStale {
		t.Fatalf("expected editedThumbStale after concurrent PUT, got %v", res)
	}
	// Full handler serves the fresh 200x400 edited image with no 500.
	freshRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=thumbnail&edited=true", "", nil, auth)
	if freshRR.Code != http.StatusOK {
		t.Fatalf("expected 200 serving new edit after PUT race, got %d %s", freshRR.Code, freshRR.Body.String())
	}
	if w, h := decodeJPEGDims(t, freshRR.Body.Bytes()); w >= h {
		t.Fatalf("expected portrait rotated thumbnail after PUT, got %dx%d", w, h)
	}

	// Case 2: Deterministic DELETE race — snapshot asset/fingerprint while edited, then revert edits so fingerprint drops to 0.
	staleAsset2, _, _, _ := store.GetAsset(context.Background(), imgID, user.ID)
	staleFP2, _ := store.GetActiveAssetEditFingerprint(context.Background(), imgID)
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets/"+imgID+"/edits", "", nil, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("delete edits failed: %d %s", rr.Code, rr.Body.String())
	}
	req2 := newAuthRequest(http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=fullsize&edited=true", token)
	rr2 := httptest.NewRecorder()
	if res := srv.serveEditedThumbnail(rr2, req2, staleAsset2, "fullsize", staleFP2, "-edited-stale", "private, no-cache"); res != editedThumbStale {
		t.Fatalf("expected editedThumbStale after concurrent DELETE, got %v", res)
	}
	revertedRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=fullsize&edited=true", "", nil, auth)
	if revertedRR.Code != http.StatusOK {
		t.Fatalf("expected 200 serving unedited thumbnail after DELETE race, got %d %s", revertedRR.Code, revertedRR.Body.String())
	}
	if w, h := decodeJPEGDims(t, revertedRR.Body.Bytes()); w <= h {
		t.Fatalf("expected landscape unedited thumbnail after DELETE, got %dx%d", w, h)
	}

	// Case 3: Concurrent PUT/DELETE + cache removal + GET thumbnail?edited=true never returns 500.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	errCh := make(chan string, 16)

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			var body string
			if i%3 == 0 {
				_ = doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets/"+imgID+"/edits", "", nil, auth)
			} else if i%3 == 1 {
				body = `{"edits":[{"action":"rotate","parameters":{"angle":90}}]}`
				_ = doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+imgID+"/edits", "", json.RawMessage(body), auth)
			} else {
				body = `{"edits":[{"action":"crop","parameters":{"x":0,"y":0,"width":200,"height":100}}]}`
				_ = doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+imgID+"/edits", "", json.RawMessage(body), auth)
			}
			// Simulate missing cache file forcing EnsureEditedCache during concurrent mutations.
			if a, _, _, err := store.GetAsset(context.Background(), imgID, user.ID); err == nil && a.EditedThumbPath != "" {
				if p, err := media.SafeJoin(cfg.ThumbsDir(), a.EditedThumbPath); err == nil {
					_ = os.Remove(p)
				}
			}
		}
		close(stop)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			for _, sz := range []string{"thumbnail", "fullsize"} {
				resp := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size="+sz+"&edited=true", "", nil, auth)
				if resp.Code == http.StatusInternalServerError {
					select {
					case errCh <- "got 500 on size=" + sz + ": " + resp.Body.String():
					default:
					}
					return
				}
				if resp.Code == http.StatusOK {
					if _, _, err := image.DecodeConfig(bytes.NewReader(resp.Body.Bytes())); err != nil {
						select {
						case errCh <- "invalid jpeg on size=" + sz + ": " + err.Error():
						default:
						}
						return
					}
				}
			}
		}
	}()

	wg.Wait()
	select {
	case msg := <-errCh:
		t.Fatal(msg)
	default:
	}
}

func newAuthRequest(method, target, token string) *http.Request {
	req, _ := http.NewRequest(method, target, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	return req
}

func waitForThumbFiles(t *testing.T, store *db.Store, thumbsDir, assetID, ownerID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a, _, _, err := store.GetAsset(context.Background(), assetID, ownerID)
		if err == nil && a.ThumbPath != "" && a.PreviewPath != "" {
			if p, err := media.SafeJoin(thumbsDir, a.ThumbPath); err == nil {
				if _, err := os.Stat(p); err == nil {
					return
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for thumbnails of %s", assetID)
}
