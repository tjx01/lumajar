package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
)

func makeTestEXIFJPEGWithCamera(t *testing.T, makeName, modelName, dateTime string) []byte {
	t.Helper()
	makeBytes := append([]byte(makeName), 0)
	modelBytes := append([]byte(modelName), 0)
	dtBytes := append([]byte(dateTime), 0)

	// IFD0: Make(0x010F), Model(0x0110), ExifIFD(0x8769)
	const ifd0Offset = 8
	const ifd0End = ifd0Offset + 2 + 3*12 + 4
	const exifIFDOffset = ifd0End
	const exifIFDEnd = exifIFDOffset + 2 + 1*12 + 4
	makeOff := exifIFDEnd
	modelOff := makeOff + len(makeBytes)
	dtOff := modelOff + len(modelBytes)

	var tiff bytes.Buffer
	tiff.WriteString("II")
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x002A))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(ifd0Offset))

	_ = binary.Write(&tiff, binary.LittleEndian, uint16(3))
	writeEntry := func(tag, typ uint16, count, val uint32) {
		_ = binary.Write(&tiff, binary.LittleEndian, tag)
		_ = binary.Write(&tiff, binary.LittleEndian, typ)
		_ = binary.Write(&tiff, binary.LittleEndian, count)
		_ = binary.Write(&tiff, binary.LittleEndian, val)
	}
	writeEntry(0x010F, 2, uint32(len(makeBytes)), uint32(makeOff))
	writeEntry(0x0110, 2, uint32(len(modelBytes)), uint32(modelOff))
	writeEntry(0x8769, 4, 1, uint32(exifIFDOffset))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(0))

	_ = binary.Write(&tiff, binary.LittleEndian, uint16(1))
	writeEntry(0x9003, 2, uint32(len(dtBytes)), uint32(dtOff))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(0))

	tiff.Write(makeBytes)
	tiff.Write(modelBytes)
	tiff.Write(dtBytes)

	base := makeJPEGBytes(t, 320, 240)
	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	var out bytes.Buffer
	out.Write(base[:2])
	out.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, uint16(len(payload)+2))
	out.Write(payload)
	out.Write(base[2:])
	return out.Bytes()
}

func TestAssetMetadataEndpointsGuardrailsAndIsolation(t *testing.T) {
	srv, store, _, now := newTestEnv(t, func(c *config.Config) {
		c.FFmpegPath = ""
	})
	t.Cleanup(srv.Close)

	seedAdmin(t, store, "meta@example.com", "Pass1234!")
	tok := loginUser(t, srv, "meta@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	// Setup API keys: asset.read only, asset.update only, and unrelated key.
	readKey := createAPIKeyForTest(t, srv.Handler(), auth, []string{"asset.read"})
	updateKey := createAPIKeyForTest(t, srv.Handler(), auth, []string{"asset.update"})
	otherKey := createAPIKeyForTest(t, srv.Handler(), auth, []string{"album.read"})

	// Upload photo + create shared link to verify anonymous shared links cannot reach metadata endpoints.
	up := uploadMultipart(t, srv.Handler(), tok, "m.jpg", makeTestJPEG(t, 10), map[string]string{
		"fileCreatedAt":  "2026-12-20T10:00:00Z",
		"fileModifiedAt": "2026-12-20T10:00:00Z",
	}, nil)
	if up.Code != http.StatusCreated {
		t.Fatalf("upload failed: %d %s", up.Code, up.Body.String())
	}
	assetID := decodeMap(t, up)["id"].(string)

	slRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/shared-links", "", map[string]any{
		"type":     "INDIVIDUAL",
		"assetIds": []string{assetID},
	}, auth)
	if slRR.Code != http.StatusCreated {
		t.Fatalf("create shared link failed: %d %s", slRR.Code, slRR.Body.String())
	}
	slKey := decodeMap(t, slRR)["key"].(string)

	// Shared link key query params must be rejected (401) on all metadata routes.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/assets/" + assetID + "/metadata?key=" + slKey},
		{http.MethodPut, "/api/assets/" + assetID + "/metadata?key=" + slKey},
		{http.MethodGet, "/api/assets/" + assetID + "/metadata/foo?key=" + slKey},
		{http.MethodDelete, "/api/assets/" + assetID + "/metadata/foo?key=" + slKey},
		{http.MethodPut, "/api/assets/metadata?key=" + slKey},
		{http.MethodDelete, "/api/assets/metadata?key=" + slKey},
	} {
		rr := doJSON(t, srv.Handler(), tc.method, tc.path, "", map[string]any{"items": []any{}}, nil)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("shared link %s %s: expected 401, got %d", tc.method, tc.path, rr.Code)
		}
	}

	// API key permission enforcement.
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+assetID+"/metadata", "", nil, readKey); rr.Code != http.StatusOK {
		t.Fatalf("read key GET metadata: expected 200, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+assetID+"/metadata", "", map[string]any{"items": []any{}}, readKey); rr.Code != http.StatusForbidden {
		t.Fatalf("read key PUT metadata: expected 403, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+assetID+"/metadata", "", nil, otherKey); rr.Code != http.StatusForbidden {
		t.Fatalf("unrelated key GET metadata: expected 403, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+assetID+"/metadata", "", map[string]any{
		"items": []map[string]any{{"key": "syncCloudIds", "value": map[string]any{"icloud": "abc-123"}}},
	}, updateKey); rr.Code != http.StatusOK {
		t.Fatalf("update key PUT metadata: expected 200, got %d: %s", rr.Code, rr.Body.String())
	}

	// Anonymous shared-link asset detail MUST always report hasMetadata: false even when metadata exists.
	anonAsset := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+assetID+"?key="+slKey, "", nil, nil))
	if anonAsset["hasMetadata"] != false {
		t.Fatalf("anonymous shared link asset must have hasMetadata=false, got %v", anonAsset["hasMetadata"])
	}
	slMe := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/shared-links/me?key="+slKey, "", nil, nil))
	slAssets := slMe["assets"].([]any)
	if slAssets[0].(map[string]any)["hasMetadata"] != false {
		t.Fatalf("anonymous shared link /me asset must have hasMetadata=false")
	}

	// Authenticated detail & search report hasMetadata: true.
	authAsset := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+assetID, "", nil, auth))
	if authAsset["hasMetadata"] != true {
		t.Fatalf("expected hasMetadata=true, got %v", authAsset["hasMetadata"])
	}
	searchRes := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/search/metadata", "", map[string]any{}, auth))
	items := searchRes["assets"].(map[string]any)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["hasMetadata"] != true {
		t.Fatalf("expected search item hasMetadata=true, got %v", items)
	}

	// Key validation: empty, >128 bytes, control char, '/', '\'.
	for _, badKey := range []string{"", "   ", strings.Repeat("a", 129), "a\nb", "a/b", `a\b`} {
		rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+assetID+"/metadata", "", map[string]any{
			"items": []map[string]any{{"key": badKey, "value": map[string]any{"ok": true}}},
		}, auth)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for bad key %q, got %d", badKey, rr.Code)
		}
	}

	// Value validation: must be JSON object and <= 64 KiB canonical.
	for _, badVal := range []any{[]any{1, 2}, "str", 123, true, nil, map[string]any{"big": strings.Repeat("x", 64*1024)}} {
		rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+assetID+"/metadata", "", map[string]any{
			"items": []map[string]any{{"key": "badval", "value": badVal}},
		}, auth)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for bad value %T, got %d: %s", badVal, rr.Code, rr.Body.String())
		}
	}

	// Per-asset 32-key cap: overwriting existing key succeeds, adding 33rd fails with 400.
	batch31 := make([]map[string]any, 31)
	for i := 0; i < 31; i++ {
		batch31[i] = map[string]any{"key": fmt.Sprintf("k%02d", i+1), "value": map[string]any{"i": i + 1}}
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+assetID+"/metadata", "", map[string]any{"items": batch31}, auth); rr.Code != http.StatusOK {
		t.Fatalf("fill to 32 keys failed: %d %s", rr.Code, rr.Body.String())
	}
	// Overwrite existing key at cap must succeed.
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+assetID+"/metadata", "", map[string]any{
		"items": []map[string]any{{"key": "syncCloudIds", "value": map[string]any{"icloud": "updated"}}},
	}, auth); rr.Code != http.StatusOK {
		t.Fatalf("overwrite existing key at cap failed: %d %s", rr.Code, rr.Body.String())
	}
	// Adding 33rd key must fail with 400.
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+assetID+"/metadata", "", map[string]any{
		"items": []map[string]any{{"key": "overflow", "value": map[string]any{"x": 1}}},
	}, auth); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on 33rd key, got %d: %s", rr.Code, rr.Body.String())
	}

	// Single-key GET & idempotent DELETE.
	singleRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+assetID+"/metadata/syncCloudIds", "", nil, auth)
	if singleRR.Code != http.StatusOK {
		t.Fatalf("GET single key failed: %d %s", singleRR.Code, singleRR.Body.String())
	}
	if val := decodeMap(t, singleRR)["value"].(map[string]any); val["icloud"] != "updated" {
		t.Fatalf("unexpected single key value: %v", val)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets/"+assetID+"/metadata/nonexistent", "", nil, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("expected idempotent 204 for deleting missing key, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+assetID+"/metadata/nonexistent", "", nil, auth); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing key GET, got %d", rr.Code)
	}

	// Locked asset isolation + sliding PIN elevation.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/pin-code", "", map[string]any{"pinCode": "123456"}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("setup pin failed: %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", "", map[string]any{"pinCode": "123456"}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("unlock failed: %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+assetID, "", map[string]any{"visibility": "locked"}, auth); rr.Code != http.StatusOK {
		t.Fatalf("lock asset failed: %d %s", rr.Code, rr.Body.String())
	}
	// Lock session -> all metadata calls return 403.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/lock", "", nil, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("lock session failed: %d", rr.Code)
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/assets/" + assetID + "/metadata"},
		{http.MethodPut, "/api/assets/" + assetID + "/metadata"},
		{http.MethodGet, "/api/assets/" + assetID + "/metadata/syncCloudIds"},
		{http.MethodDelete, "/api/assets/" + assetID + "/metadata/syncCloudIds"},
	} {
		rr := doJSON(t, srv.Handler(), tc.method, tc.path, "", map[string]any{"items": []any{}}, auth)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("locked asset %s %s: expected 403, got %d", tc.method, tc.path, rr.Code)
		}
	}

	// Re-unlock, advance clock 5m, hit metadata GET -> pinExpiresAt slides forward.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", "", map[string]any{"pinCode": "123456"}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("re-unlock failed: %d", rr.Code)
	}
	before := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth))["pinExpiresAt"].(string)
	*now = now.Add(5 * time.Minute)
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+assetID+"/metadata", "", nil, auth); rr.Code != http.StatusOK {
		t.Fatalf("elevated GET metadata failed: %d", rr.Code)
	}
	after := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth))["pinExpiresAt"].(string)
	if after <= before {
		t.Fatalf("expected pinExpiresAt to slide forward: before=%s after=%s", before, after)
	}

	// Force delete -> Tombstone returns 404 on metadata endpoints.
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{assetID}, "force": true}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("force delete failed: %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+assetID+"/metadata", "", nil, auth); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on tombstone metadata GET, got %d", rr.Code)
	}
}

func TestAssetJobsValidationAndExecution(t *testing.T) {
	srv, store, cfg, now := newTestEnv(t, func(c *config.Config) {
		c.FFmpegPath = ""
	})
	seedAdmin(t, store, "jobs@example.com", "Pass1234!")
	tok := loginUser(t, srv, "jobs@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	jobKey := createAPIKeyForTest(t, srv.Handler(), auth, []string{"job.create"})
	readKey := createAPIKeyForTest(t, srv.Handler(), auth, []string{"asset.read"})

	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	ws := connectSocketIO(t, hs.URL, "/api/socket.io/?EIO=4&transport=websocket",
		http.Header{"Authorization": {"Bearer " + tok}}, "40")

	// Upload two JPEGs (one with EXIF) and set a custom description that refresh-metadata must preserve.
	imgWithExif := makeTestEXIFJPEGWithCamera(t, "Canon", "R6 Mark II", "2024:05:06 07:08:09")
	up1 := uploadMultipart(t, srv.Handler(), tok, "job1.jpg", imgWithExif, map[string]string{
		"fileCreatedAt":  "2024-05-06T07:08:09Z",
		"fileModifiedAt": "2024-05-06T07:08:09Z",
	}, nil)
	if up1.Code != http.StatusCreated {
		t.Fatalf("upload 1 failed: %d %s", up1.Code, up1.Body.String())
	}
	id1 := decodeMap(t, up1)["id"].(string)
	_ = ws.expectEvent("on_upload_success", 3*time.Second)
	_ = ws.expectEvent("AssetUploadReadyV2", 3*time.Second)

	up2 := uploadMultipart(t, srv.Handler(), tok, "job2.jpg", makeTestJPEG(t, 2), map[string]string{
		"fileCreatedAt":  "2026-12-20T10:00:00Z",
		"fileModifiedAt": "2026-12-20T10:00:00Z",
	}, nil)
	if up2.Code != http.StatusCreated {
		t.Fatalf("upload 2 failed: %d %s", up2.Code, up2.Body.String())
	}
	id2 := decodeMap(t, up2)["id"].(string)
	_ = ws.expectEvent("on_upload_success", 3*time.Second)
	_ = ws.expectEvent("AssetUploadReadyV2", 3*time.Second)

	// Wait briefly for initial thumbnails to exist on disk.
	deadline := time.Now().Add(5 * time.Second)
	var origThumbAbs string
	for time.Now().Before(deadline) {
		var tp string
		if err := store.DB().QueryRow(`SELECT COALESCE(thumb_path, '') FROM assets WHERE id = ?`, id1).Scan(&tp); err == nil && tp != "" {
			origThumbAbs = filepath.Join(cfg.ThumbsDir(), filepath.FromSlash(tp))
			if _, err := os.Stat(origThumbAbs); err == nil {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if origThumbAbs == "" {
		t.Fatalf("expected initial thumbnail for %s", id1)
	}

	// Permission and validation checks.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/jobs", "", map[string]any{
		"assetIds": []string{id1}, "name": "refresh-faces",
	}, readKey); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without job.create, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/jobs", "", map[string]any{
		"assetIds": []string{id1}, "name": "unknown-job",
	}, jobKey); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid job name, got %d", rr.Code)
	}
	tooMany := make([]string, 501)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/jobs", "", map[string]any{
		"assetIds": tooMany, "name": "refresh-faces",
	}, auth); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >500 unique ids, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/jobs", "", map[string]any{
		"assetIds": []string{"99999999-9999-4999-8999-999999999999"}, "name": "refresh-faces",
	}, auth); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing asset, got %d", rr.Code)
	}

	// Unsupported jobs return safe 204 (and dedupe works).
	for _, name := range []string{"refresh-faces", "transcode-video"} {
		if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/jobs", "", map[string]any{
			"assetIds": []string{id1, id1}, "name": name,
		}, jobKey); rr.Code != http.StatusNoContent {
			t.Fatalf("%s expected 204, got %d: %s", name, rr.Code, rr.Body.String())
		}
	}

	// Wipe EXIF make/model and set user description on id1, delete original file on id2.
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+id1, "", map[string]any{
		"description": "Keep my note",
	}, auth); rr.Code != http.StatusOK {
		t.Fatalf("patch description failed: %d", rr.Code)
	}
	_ = ws.expectEvent("on_asset_update", 3*time.Second)

	if _, err := store.DB().Exec(`UPDATE asset_exif SET make = NULL, model = NULL, file_size_in_byte = 1 WHERE asset_id = ?`, id1); err != nil {
		t.Fatal(err)
	}
	var rel2 string
	if err := store.DB().QueryRow(`SELECT original_path FROM assets WHERE id = ?`, id2).Scan(&rel2); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(cfg.StorageDir, filepath.FromSlash(rel2)))

	// refresh-metadata skips missing id2, refreshes id1, keeps description, pushes on_asset_update.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/jobs", "", map[string]any{
		"assetIds": []string{id2, id1}, "name": "refresh-metadata",
	}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("refresh-metadata failed: %d %s", rr.Code, rr.Body.String())
	}
	var refreshEvt map[string]any
	if err := json.Unmarshal(ws.expectEvent("on_asset_update", 5*time.Second), &refreshEvt); err != nil {
		t.Fatal(err)
	}
	if refreshEvt["id"] != id1 {
		t.Fatalf("expected on_asset_update for %s, got %v", id1, refreshEvt["id"])
	}
	exInfo := refreshEvt["exifInfo"].(map[string]any)
	if exInfo["make"] != "Canon" || exInfo["model"] != "R6 Mark II" || exInfo["description"] != "Keep my note" {
		t.Fatalf("unexpected refreshed exifInfo: %v", exInfo)
	}
	if int64(exInfo["fileSizeInByte"].(float64)) != int64(len(imgWithExif)) {
		t.Fatalf("expected refreshed fileSize %d, got %v", len(imgWithExif), exInfo["fileSizeInByte"])
	}

	// regenerate-thumbnail clears old derivative, regenerates, and pushes on_asset_update.
	oldMarker := []byte("stale-thumb")
	if err := os.WriteFile(origThumbAbs, oldMarker, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`UPDATE assets SET thumbhash = 'stale' WHERE id = ?`, id1); err != nil {
		t.Fatal(err)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/jobs", "", map[string]any{
		"assetIds": []string{id1}, "name": "regenerate-thumbnail",
	}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("regenerate-thumbnail failed: %d %s", rr.Code, rr.Body.String())
	}
	var regenEvt map[string]any
	if err := json.Unmarshal(ws.expectEvent("on_asset_update", 5*time.Second), &regenEvt); err != nil {
		t.Fatal(err)
	}
	if regenEvt["id"] != id1 || regenEvt["thumbhash"] != nil {
		t.Fatalf("expected cleared thumbhash on regenerated asset %s, got %v", id1, regenEvt["thumbhash"])
	}
	newBytes, err := os.ReadFile(origThumbAbs)
	if err != nil || string(newBytes) == string(oldMarker) || len(newBytes) == 0 {
		t.Fatalf("expected regenerated thumbnail bytes, err=%v len=%d", err, len(newBytes))
	}

	// Locked asset requires elevated session (and slides PIN elevation when elevated).
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/pin-code", "", map[string]any{"pinCode": "123456"}, auth); rr.Code != http.StatusNoContent {
		t.Fatal(rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", "", map[string]any{"pinCode": "123456"}, auth); rr.Code != http.StatusNoContent {
		t.Fatal(rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+id1, "", map[string]any{"visibility": "locked"}, auth); rr.Code != http.StatusOK {
		t.Fatal(rr.Code)
	}
	before := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth))["pinExpiresAt"].(string)
	*now = now.Add(5 * time.Minute)
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/jobs", "", map[string]any{
		"assetIds": []string{id1}, "name": "refresh-faces",
	}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("elevated job on locked asset failed: %d", rr.Code)
	}
	after := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/auth/status", "", nil, auth))["pinExpiresAt"].(string)
	if after <= before {
		t.Fatalf("expected pinExpiresAt to slide forward on job")
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/lock", "", nil, auth); rr.Code != http.StatusNoContent {
		t.Fatal(rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/jobs", "", map[string]any{
		"assetIds": []string{id1}, "name": "refresh-faces",
	}, auth); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for locked asset job when un-elevated, got %d", rr.Code)
	}
	srv.Close()
}

func TestAssetJobsRegenerateThumbnailOver256NoDrops(t *testing.T) {
	var processed atomic.Int64
	blockerStarted := make(chan struct{}, 1)
	blockerRelease := make(chan struct{})

	dir := t.TempDir()
	cfg := defaultTestConfig(dir)
	cfg.FFmpegPath = "fake-ffmpeg"
	if err := os.MkdirAll(cfg.StorageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	srv, err := New(cfg, store, Options{
		MediaWorkers: 1,
		FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
			n := processed.Add(1)
			if n == 1 {
				select {
				case blockerStarted <- struct{}{}:
				default:
				}
				<-blockerRelease
			}
			// Produce output file expected by generateWithFFmpeg so UpdateAssetMedia succeeds.
			outPath := args[len(args)-1]
			if err := os.WriteFile(outPath, []byte("ok"), 0o644); err != nil {
				return err
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	user := seedAdmin(t, store, "bulk@example.com", "Pass1234!")
	tok := loginUser(t, srv, "bulk@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	const count = 300
	ids := make([]string, count)
	ts := "2026-12-20T10:00:00Z"
	for i := 0; i < count; i++ {
		id, _ := db.NewUUIDv4()
		ids[i] = id
		rel := fmt.Sprintf("2026/12/v_%03d.mp4", i)
		abs := filepath.Join(cfg.StorageDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte("vid"), 0o644); err != nil {
			t.Fatal(err)
		}
		sum := make([]byte, 20)
		copy(sum, id)
		if _, err := store.DB().Exec(`
			INSERT INTO assets (
				id, owner_id, type, original_path, original_file_name, checksum,
				file_created_at, file_modified_at, local_date_time, is_favorite, visibility, sync_seq, created_at, updated_at
			) VALUES (?, ?, 'VIDEO', ?, ?, ?, ?, ?, ?, 0, 'timeline', ?, ?, ?)
		`, id, user.ID, rel, fmt.Sprintf("v_%03d.mp4", i), sum, ts, ts, ts, i+1, ts, ts); err != nil {
			t.Fatal(err)
		}
	}

	rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/jobs", "", map[string]any{
		"assetIds": ids,
		"name":     "regenerate-thumbnail",
	}, auth)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("bulk regenerate-thumbnail expected 204, got %d: %s", rr.Code, rr.Body.String())
	}

	<-blockerStarted
	close(blockerRelease)
	srv.Close()

	if got := processed.Load(); got != count*2 {
		// generateWithFFmpeg invokes runner twice per video (preview + thumb).
		t.Fatalf("expected %d ffmpeg invocations (%d videos * 2), got %d", count*2, count, got)
	}
}
