package server

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/media"
)

func loginUser(t *testing.T, srv *Server, email, password string) string {
	t.Helper()
	rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "127.0.0.1:1234", map[string]string{
		"email": email, "password": password,
	}, nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("login failed: %d %s", rr.Code, rr.Body.String())
	}
	return decodeMap(t, rr)["accessToken"].(string)
}

func makeJPEGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 120, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makePNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func uploadMultipart(t *testing.T, h http.Handler, token, filename string, data []byte, fields map[string]string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	fw, err := mw.CreateFormFile("assetData", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/assets", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestAssetAuthAndOwnershipIsolation(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "alice@example.com", "Pass1234!")
	seedAdmin(t, store, "bob@example.com", "Pass1234!")

	// All 7 endpoints require auth.
	for _, ep := range [][2]string{
		{http.MethodPost, "/api/assets/bulk-upload-check"},
		{http.MethodPost, "/api/assets"},
		{http.MethodDelete, "/api/assets"},
		{http.MethodGet, "/api/assets/00000000-0000-4000-8000-000000000001"},
		{http.MethodGet, "/api/assets/00000000-0000-4000-8000-000000000001/thumbnail"},
		{http.MethodGet, "/api/assets/00000000-0000-4000-8000-000000000001/original"},
		{http.MethodGet, "/api/assets/00000000-0000-4000-8000-000000000001/video/playback"},
	} {
		rr := doJSON(t, srv.Handler(), ep[0], ep[1], "127.0.0.1:1234", nil, nil)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without auth: expected 401, got %d", ep[0], ep[1], rr.Code)
		}
	}

	aliceTok := loginUser(t, srv, "alice@example.com", "Pass1234!")
	bobTok := loginUser(t, srv, "bob@example.com", "Pass1234!")
	bobHdr := map[string]string{"Authorization": "Bearer " + bobTok}

	jpg := makeJPEGBytes(t, 400, 300)
	upRR := uploadMultipart(t, srv.Handler(), aliceTok, "secret.jpg", jpg, map[string]string{
		"fileCreatedAt":  "2026-03-10T08:00:00Z",
		"fileModifiedAt": "2026-03-10T08:00:00Z",
	}, nil)
	if upRR.Code != http.StatusCreated {
		t.Fatalf("alice upload failed: %d %s", upRR.Code, upRR.Body.String())
	}
	assetID := decodeMap(t, upRR)["id"].(string)

	// Bob cannot read, download, thumbnail, or delete Alice's asset.
	for _, path := range []string{
		"/api/assets/" + assetID,
		"/api/assets/" + assetID + "/thumbnail",
		"/api/assets/" + assetID + "/original",
	} {
		rr := doJSON(t, srv.Handler(), http.MethodGet, path, "", nil, bobHdr)
		if rr.Code != http.StatusNotFound {
			t.Errorf("bob GET %s expected 404, got %d", path, rr.Code)
		}
	}

	// Bob bulk-upload-check rejects duplicate checksum WITHOUT leaking Alice's assetId.
	sum := sha1.Sum(jpg)
	chkRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/bulk-upload-check", "", map[string]any{
		"assets": []map[string]string{
			{"id": "dup-check", "checksum": hex.EncodeToString(sum[:])},
		},
	}, bobHdr)
	if chkRR.Code != http.StatusOK {
		t.Fatalf("bob bulk-upload-check failed: %d %s", chkRR.Code, chkRR.Body.String())
	}
	res := decodeMap(t, chkRR)["results"].([]any)[0].(map[string]any)
	if res["action"] != "reject" || res["reason"] != "duplicate" {
		t.Fatalf("unexpected bob check result: %v", res)
	}
	if _, leaked := res["assetId"]; leaked {
		t.Fatalf("bob bulk-upload-check leaked alice assetId: %v", res)
	}

	// Bob DELETE cannot delete Alice's asset.
	delRR := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{
		"ids": []string{assetID}, "force": true,
	}, bobHdr)
	if delRR.Code != http.StatusNoContent {
		t.Fatalf("bob delete expected 204, got %d", delRR.Code)
	}
	aliceGet := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+assetID, "", nil, map[string]string{"Authorization": "Bearer " + aliceTok})
	if aliceGet.Code != http.StatusOK || decodeMap(t, aliceGet)["isTrashed"] != false {
		t.Fatalf("alice asset was affected by bob delete: %d %s", aliceGet.Code, aliceGet.Body.String())
	}
}

func TestBulkCheckDualEncodingAndUploadDedupAndCollisions(t *testing.T) {
	srv, store, cfg, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "u@example.com", "Pass1234!")
	tok := loginUser(t, srv, "u@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	img1 := makeJPEGBytes(t, 800, 600)
	img2 := makePNGBytes(t, 600, 400)
	sum1 := sha1.Sum(img1)
	sum2 := sha1.Sum(img2)
	b64Sum1 := base64.StdEncoding.EncodeToString(sum1[:])
	hexSum1 := hex.EncodeToString(sum1[:])
	hexSum2 := hex.EncodeToString(sum2[:])

	// Upload img1 -> 201 created in 2024/07/photo.jpg
	up1 := uploadMultipart(t, srv.Handler(), tok, "photo.jpg", img1, map[string]string{
		"fileCreatedAt":  "2024-07-05T10:00:00Z",
		"fileModifiedAt": "2024-07-05T10:00:00Z",
	}, map[string]string{
		"x-immich-checksum": b64Sum1,
	})
	if up1.Code != http.StatusCreated {
		t.Fatalf("upload 1 expected 201, got %d: %s", up1.Code, up1.Body.String())
	}
	id1 := decodeMap(t, up1)["id"].(string)

	// Re-upload img1 with matching x-immich-checksum -> 200 duplicate immediately.
	dup1 := uploadMultipart(t, srv.Handler(), tok, "photo_copy.jpg", img1, map[string]string{
		"fileCreatedAt":  "2024-07-05T10:00:00Z",
		"fileModifiedAt": "2024-07-05T10:00:00Z",
	}, map[string]string{
		"x-immich-checksum": hexSum1,
	})
	if dup1.Code != http.StatusOK {
		t.Fatalf("dup upload expected 200, got %d: %s", dup1.Code, dup1.Body.String())
	}
	dupBody := decodeMap(t, dup1)
	if dupBody["status"] != "duplicate" || dupBody["id"] != id1 {
		t.Fatalf("unexpected dup body: %v", dupBody)
	}

	// Re-upload img1 WITHOUT header -> streamed SHA-1 dedup still returns 200 duplicate.
	dup2 := uploadMultipart(t, srv.Handler(), tok, "photo_copy2.jpg", img1, map[string]string{
		"fileCreatedAt":  "2024-07-05T10:00:00Z",
		"fileModifiedAt": "2024-07-05T10:00:00Z",
	}, nil)
	if dup2.Code != http.StatusOK || decodeMap(t, dup2)["status"] != "duplicate" {
		t.Fatalf("streamed dup upload failed: %d %s", dup2.Code, dup2.Body.String())
	}

	// Mismatched x-immich-checksum -> 400.
	badSum := uploadMultipart(t, srv.Handler(), tok, "wrong.jpg", img2, map[string]string{
		"fileCreatedAt":  "2024-07-05T10:00:00Z",
		"fileModifiedAt": "2024-07-05T10:00:00Z",
	}, map[string]string{
		"x-immich-checksum": hex.EncodeToString(make([]byte, 20)),
	})
	if badSum.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on checksum mismatch, got %d", badSum.Code)
	}

	// Bulk check: img1 as Base64, img1 as Hex, img2 as Hex.
	chk := doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/bulk-upload-check", "", map[string]any{
		"assets": []map[string]string{
			{"id": "c1-b64", "checksum": b64Sum1},
			{"id": "c1-hex", "checksum": hexSum1},
			{"id": "c2-hex", "checksum": hexSum2},
		},
	}, auth)
	if chk.Code != http.StatusOK {
		t.Fatalf("bulk check failed: %d %s", chk.Code, chk.Body.String())
	}
	results := decodeMap(t, chk)["results"].([]any)
	r0 := results[0].(map[string]any)
	r1 := results[1].(map[string]any)
	r2 := results[2].(map[string]any)
	if r0["action"] != "reject" || r0["assetId"] != id1 || r0["reason"] != "duplicate" || r0["isTrashed"] != false {
		t.Fatalf("unexpected b64 result: %v", r0)
	}
	if r1["action"] != "reject" || r1["assetId"] != id1 || r1["reason"] != "duplicate" {
		t.Fatalf("unexpected hex result: %v", r1)
	}
	if r2["action"] != "accept" {
		t.Fatalf("expected img2 accepted, got %v", r2)
	}

	// Same filename, different content in same YYYY/MM -> appends short SHA-1 suffix, never overwrites.
	up2 := uploadMultipart(t, srv.Handler(), tok, "photo.jpg", img2, map[string]string{
		"fileCreatedAt":  "2024-07-06T10:00:00Z",
		"fileModifiedAt": "2024-07-06T10:00:00Z",
	}, nil)
	if up2.Code != http.StatusCreated {
		t.Fatalf("collision upload expected 201, got %d: %s", up2.Code, up2.Body.String())
	}
	id2 := decodeMap(t, up2)["id"].(string)
	info1 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id1, "", nil, auth))
	info2 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id2, "", nil, auth))
	p1 := info1["originalPath"].(string)
	p2 := info2["originalPath"].(string)
	if p1 != "2024/07/photo.jpg" {
		t.Fatalf("expected first file at 2024/07/photo.jpg, got %q", p1)
	}
	wantSuffix := "2024/07/photo_" + hexSum2[:8] + ".jpg"
	if p2 != wantSuffix {
		t.Fatalf("expected second file at %q, got %q", wantSuffix, p2)
	}
	b1, err := os.ReadFile(filepath.Join(cfg.StorageDir, filepath.FromSlash(p1)))
	if err != nil || !bytes.Equal(b1, img1) {
		t.Fatalf("first file corrupted or missing: err=%v", err)
	}
	b2, err := os.ReadFile(filepath.Join(cfg.StorageDir, filepath.FromSlash(p2)))
	if err != nil || !bytes.Equal(b2, img2) {
		t.Fatalf("second file corrupted or missing: err=%v", err)
	}

	// Path traversal attempts must be rejected with 400.
	for _, badName := range []string{"../../evil.jpg", `..\evil.jpg`, `C:\evil.jpg`, "/etc/evil.jpg"} {
		tr := uploadMultipart(t, srv.Handler(), tok, "safe.jpg", makeJPEGBytes(t, 50, 50), map[string]string{
			"filename":       badName,
			"fileCreatedAt":  "2024-07-06T10:00:00Z",
			"fileModifiedAt": "2024-07-06T10:00:00Z",
		}, nil)
		if tr.Code != http.StatusBadRequest {
			t.Errorf("traversal filename %q expected 400, got %d: %s", badName, tr.Code, tr.Body.String())
		}
	}
}

func TestThumbnailsETagFallbacksAndRangeVideo(t *testing.T) {
	srv, store, cfg, _ := newTestEnv(t, func(c *config.Config) {
		c.FFmpegPath = "" // verify graceful fallback without ffmpeg
	})
	seedAdmin(t, store, "m@example.com", "Pass1234!")
	tok := loginUser(t, srv, "m@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	// Upload a 1800x1200 JPEG and drain the media worker pool.
	bigJPG := makeJPEGBytes(t, 1800, 1200)
	upImg := uploadMultipart(t, srv.Handler(), tok, "landscape.jpg", bigJPG, map[string]string{
		"fileCreatedAt":  "2026-01-15T12:00:00Z",
		"fileModifiedAt": "2026-01-15T12:00:00Z",
	}, nil)
	if upImg.Code != http.StatusCreated {
		t.Fatalf("upload image failed: %d %s", upImg.Code, upImg.Body.String())
	}
	imgID := decodeMap(t, upImg)["id"].(string)

	// Upload a HEIC (no ffmpeg -> thumbnail falls back to original file, never 500).
	heicBytes := []byte("fake-heic-payload-bytes")
	upHeic := uploadMultipart(t, srv.Handler(), tok, "IMG_1001.HEIC", heicBytes, map[string]string{
		"fileCreatedAt":  "2026-01-15T12:00:00Z",
		"fileModifiedAt": "2026-01-15T12:00:00Z",
	}, nil)
	if upHeic.Code != http.StatusCreated {
		t.Fatalf("upload heic failed: %d %s", upHeic.Code, upHeic.Body.String())
	}
	heicID := decodeMap(t, upHeic)["id"].(string)

	// Upload a video (no ffmpeg -> thumbnail returns built-in JPEG placeholder, playback supports Range 206).
	videoBytes := bytes.Repeat([]byte("0123456789ABCDEF"), 128) // 2048 bytes
	upVid := uploadMultipart(t, srv.Handler(), tok, "clip.mp4", videoBytes, map[string]string{
		"fileCreatedAt":  "2026-01-15T12:00:00Z",
		"fileModifiedAt": "2026-01-15T12:00:00Z",
		"duration":       "4500",
	}, nil)
	if upVid.Code != http.StatusCreated {
		t.Fatalf("upload video failed: %d %s", upVid.Code, upVid.Body.String())
	}
	vidID := decodeMap(t, upVid)["id"].(string)

	// Wait for background thumbnail generation to finish.
	srv.Close()

	// JPEG thumbnail (short edge 250 -> 375x250) and preview (long edge 1440 -> 1440x960) exist and cache with ETag/304.
	thumbRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=thumbnail", "", nil, auth)
	if thumbRR.Code != http.StatusOK {
		t.Fatalf("thumbnail expected 200, got %d", thumbRR.Code)
	}
	thumbCfg, _, err := image.DecodeConfig(bytes.NewReader(thumbRR.Body.Bytes()))
	if err != nil || thumbCfg.Width != 375 || thumbCfg.Height != 250 {
		t.Fatalf("unexpected thumbnail dims: %+v err=%v", thumbCfg, err)
	}
	etag := thumbRR.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag on thumbnail")
	}
	notMod := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=thumbnail", "", nil, map[string]string{
		"Authorization": "Bearer " + tok,
		"If-None-Match": etag,
	})
	if notMod.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for matching ETag, got %d", notMod.Code)
	}

	previewRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=preview", "", nil, auth)
	if previewRR.Code != http.StatusOK {
		t.Fatalf("preview expected 200, got %d", previewRR.Code)
	}
	prevCfg, _, err := image.DecodeConfig(bytes.NewReader(previewRR.Body.Bytes()))
	if err != nil || prevCfg.Width != 1440 || prevCfg.Height != 960 {
		t.Fatalf("unexpected preview dims: %+v err=%v", prevCfg, err)
	}

	fullRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=fullsize", "", nil, auth)
	if fullRR.Code != http.StatusOK {
		t.Fatalf("fullsize expected 200, got %d", fullRR.Code)
	}

	// Deprecated size=original rejected per v4.0.1 OpenAPI.
	origSizeRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID+"/thumbnail?size=original", "", nil, auth)
	if origSizeRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for size=original, got %d", origSizeRR.Code)
	}

	// Asset info has required v4.0.1 fields and updated oriented width/height.
	info := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+imgID, "", nil, auth))
	assertKeys(t, "AssetResponseDto", info,
		"checksum", "createdAt", "duration", "fileCreatedAt", "fileModifiedAt",
		"hasMetadata", "height", "id", "isArchived", "isEdited", "isFavorite",
		"isOffline", "isTrashed", "localDateTime", "originalFileName", "originalPath",
		"ownerId", "thumbhash", "type", "updatedAt", "visibility", "width", "exifInfo")
	if info["width"] != float64(1800) || info["height"] != float64(1200) {
		t.Fatalf("expected width=1800 height=1200, got %v x %v", info["width"], info["height"])
	}

	// HEIC thumbnail fallback returns original bytes (200, not 500).
	heicThumb := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+heicID+"/thumbnail", "", nil, auth)
	if heicThumb.Code != http.StatusOK || !bytes.Equal(heicThumb.Body.Bytes(), heicBytes) {
		t.Fatalf("HEIC fallback failed: %d len=%d", heicThumb.Code, heicThumb.Body.Len())
	}

	// Video thumbnail fallback returns built-in valid JPEG placeholder.
	vidThumb := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+vidID+"/thumbnail", "", nil, auth)
	if vidThumb.Code != http.StatusOK || vidThumb.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("video placeholder failed: %d ct=%s", vidThumb.Code, vidThumb.Header().Get("Content-Type"))
	}
	if _, _, err := image.DecodeConfig(bytes.NewReader(vidThumb.Body.Bytes())); err != nil {
		t.Fatalf("video placeholder is not valid JPEG: %v", err)
	}

	// Video playback supports HTTP Range -> 206 Partial Content.
	rangeRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+vidID+"/video/playback", "", nil, map[string]string{
		"Authorization": "Bearer " + tok,
		"Range":         "bytes=100-199",
	})
	if rangeRR.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d", rangeRR.Code)
	}
	if got := rangeRR.Header().Get("Content-Range"); got != "bytes 100-199/2048" {
		t.Fatalf("unexpected Content-Range: %q", got)
	}
	if !bytes.Equal(rangeRR.Body.Bytes(), videoBytes[100:200]) {
		t.Fatalf("range body mismatch")
	}
	if cd := rangeRR.Header().Get("Content-Disposition"); strings.Contains(strings.ToLower(cd), "attachment") {
		t.Fatalf("video playback must not set attachment Content-Disposition, got %q", cd)
	}

	// Original download returns exact bytes with attachment filename header.
	origRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+vidID+"/original", "", nil, auth)
	if origRR.Code != http.StatusOK || !bytes.Equal(origRR.Body.Bytes(), videoBytes) {
		t.Fatalf("original download mismatch: %d", origRR.Code)
	}
	mediaType, params, err := mime.ParseMediaType(origRR.Header().Get("Content-Disposition"))
	if err != nil || mediaType != "attachment" || params["filename"] != "clip.mp4" {
		t.Fatalf("unexpected Content-Disposition on original download: %q (err=%v)", origRR.Header().Get("Content-Disposition"), err)
	}

	// Confirm thumbs were written inside data_dir/thumbs.
	entries, err := os.ReadDir(cfg.ThumbsDir())
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected thumbnail cache under data_dir/thumbs, err=%v", err)
	}
}

func TestDeleteAssetsSoftAndForceAdvancesSyncSeq(t *testing.T) {
	srv, store, cfg, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "d@example.com", "Pass1234!")
	tok := loginUser(t, srv, "d@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	softImg := makeJPEGBytes(t, 300, 300)
	hardImg := makeJPEGBytes(t, 310, 310)
	softSum := sha1.Sum(softImg)
	hardSum := sha1.Sum(hardImg)

	up1 := uploadMultipart(t, srv.Handler(), tok, "soft.jpg", softImg, map[string]string{
		"fileCreatedAt":  "2026-02-01T10:00:00Z",
		"fileModifiedAt": "2026-02-01T10:00:00Z",
	}, nil)
	up2 := uploadMultipart(t, srv.Handler(), tok, "hard.jpg", hardImg, map[string]string{
		"fileCreatedAt":  "2026-02-01T10:00:00Z",
		"fileModifiedAt": "2026-02-01T10:00:00Z",
	}, nil)
	upVid := uploadMultipart(t, srv.Handler(), tok, "hard.mp4", []byte("video-to-purge"), map[string]string{
		"fileCreatedAt":  "2026-02-01T10:00:00Z",
		"fileModifiedAt": "2026-02-01T10:00:00Z",
	}, nil)
	id1 := decodeMap(t, up1)["id"].(string)
	id2 := decodeMap(t, up2)["id"].(string)
	vidID := decodeMap(t, upVid)["id"].(string)
	srv.Close()

	// Capture original paths and initial sync_seq values.
	var seq1Before, seq2Before int64
	var path1, path2 string
	if err := store.DB().QueryRow(`SELECT sync_seq, original_path FROM assets WHERE id = ?`, id1).Scan(&seq1Before, &path1); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRow(`SELECT sync_seq, original_path FROM assets WHERE id = ?`, id2).Scan(&seq2Before, &path2); err != nil {
		t.Fatal(err)
	}

	// Soft delete id1: file stays on disk, deleted_at set, sync_seq advances.
	softRR := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{
		"ids": []string{id1}, "force": false,
	}, auth)
	if softRR.Code != http.StatusNoContent {
		t.Fatalf("soft delete expected 204, got %d", softRR.Code)
	}
	var seq1After int64
	var del1 string
	if err := store.DB().QueryRow(`SELECT sync_seq, COALESCE(deleted_at, '') FROM assets WHERE id = ?`, id1).Scan(&seq1After, &del1); err != nil {
		t.Fatal(err)
	}
	if del1 == "" || seq1After <= seq1Before {
		t.Fatalf("expected deleted_at set and sync_seq bumped: del=%q before=%d after=%d", del1, seq1Before, seq1After)
	}
	if _, err := os.Stat(filepath.Join(cfg.StorageDir, filepath.FromSlash(path1))); err != nil {
		t.Fatalf("soft delete must keep original file on disk: %v", err)
	}
	softInfo := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id1, "", nil, auth))
	if softInfo["isTrashed"] != true {
		t.Fatalf("expected isTrashed=true after soft delete, got %v", softInfo["isTrashed"])
	}

	// Force delete id2: original & thumb files removed, deleted_at set, sync_seq advances for Sync v2 tombstone.
	var thumb2 string
	if err := store.DB().QueryRow(`SELECT COALESCE(thumb_path, '') FROM assets WHERE id = ?`, id2).Scan(&thumb2); err != nil {
		t.Fatal(err)
	}
	hardRR := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{
		"ids": []string{id2}, "force": true,
	}, auth)
	if hardRR.Code != http.StatusNoContent {
		t.Fatalf("force delete expected 204, got %d", hardRR.Code)
	}
	var seq2After int64
	var del2 string
	if err := store.DB().QueryRow(`SELECT sync_seq, COALESCE(deleted_at, '') FROM assets WHERE id = ?`, id2).Scan(&seq2After, &del2); err != nil {
		t.Fatal(err)
	}
	if del2 == "" || seq2After <= seq2Before || seq2After <= seq1After {
		t.Fatalf("expected force delete to advance monotonic sync_seq: del=%q seq2Before=%d seq1After=%d seq2After=%d", del2, seq2Before, seq1After, seq2After)
	}
	if _, err := os.Stat(filepath.Join(cfg.StorageDir, filepath.FromSlash(path2))); !os.IsNotExist(err) {
		t.Fatalf("force delete must remove original file: err=%v", err)
	}
	if thumb2 != "" {
		if _, err := os.Stat(filepath.Join(cfg.ThumbsDir(), filepath.FromSlash(thumb2))); !os.IsNotExist(err) {
			t.Fatalf("force delete must remove thumbnail file: err=%v", err)
		}
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id2+"/original", "", nil, auth); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on original after force delete, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id2+"/thumbnail", "", nil, auth); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on image thumbnail after force delete, got %d", rr.Code)
	}

	// Force-deleted video must return 404 on /thumbnail instead of the static placeholder.
	hardVidRR := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{
		"ids": []string{vidID}, "force": true,
	}, auth)
	if hardVidRR.Code != http.StatusNoContent {
		t.Fatalf("force delete video expected 204, got %d", hardVidRR.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+vidID+"/thumbnail", "", nil, auth); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on video thumbnail after force delete, got %d", rr.Code)
	}

	// Soft-deleted checksum stays rejected as duplicate; force-deleted checksum is accepted again.
	chkRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/bulk-upload-check", "", map[string]any{
		"assets": []map[string]string{
			{"id": "soft", "checksum": hex.EncodeToString(softSum[:])},
			{"id": "hard", "checksum": base64.StdEncoding.EncodeToString(hardSum[:])},
		},
	}, auth)
	if chkRR.Code != http.StatusOK {
		t.Fatalf("bulk-upload-check after deletes failed: %d %s", chkRR.Code, chkRR.Body.String())
	}
	chkResults := decodeMap(t, chkRR)["results"].([]any)
	softChk := chkResults[0].(map[string]any)
	hardChk := chkResults[1].(map[string]any)
	if softChk["action"] != "reject" || softChk["reason"] != "duplicate" || softChk["isTrashed"] != true {
		t.Fatalf("expected soft-deleted asset still rejected as trashed duplicate, got %v", softChk)
	}
	if hardChk["action"] != "accept" {
		t.Fatalf("expected force-deleted asset accepted for re-upload, got %v", hardChk)
	}

	// Re-uploading soft-deleted image still returns 200 duplicate.
	reSoft := uploadMultipart(t, srv.Handler(), tok, "soft.jpg", softImg, map[string]string{
		"fileCreatedAt":  "2026-02-01T10:00:00Z",
		"fileModifiedAt": "2026-02-01T10:00:00Z",
	}, nil)
	if reSoft.Code != http.StatusOK || decodeMap(t, reSoft)["status"] != "duplicate" {
		t.Fatalf("expected soft-deleted re-upload to return 200 duplicate, got %d %s", reSoft.Code, reSoft.Body.String())
	}

	// Re-uploading force-deleted image creates a brand new record and serves /original with 200.
	reHard := uploadMultipart(t, srv.Handler(), tok, "hard.jpg", hardImg, map[string]string{
		"fileCreatedAt":  "2026-02-01T10:00:00Z",
		"fileModifiedAt": "2026-02-01T10:00:00Z",
	}, nil)
	if reHard.Code != http.StatusCreated {
		t.Fatalf("expected force-deleted re-upload to return 201, got %d %s", reHard.Code, reHard.Body.String())
	}
	reHardID := decodeMap(t, reHard)["id"].(string)
	if reHardID == id2 {
		t.Fatalf("expected new asset id after force-delete re-upload, got same %s", reHardID)
	}
	reOrig := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+reHardID+"/original", "", nil, auth)
	if reOrig.Code != http.StatusOK || !bytes.Equal(reOrig.Body.Bytes(), hardImg) {
		t.Fatalf("re-uploaded asset /original failed: %d len=%d", reOrig.Code, reOrig.Body.Len())
	}

	// Verify Sync v2 check with JSON marshal never fails.
	raw, err := json.Marshal(softInfo)
	if err != nil || !strings.Contains(string(raw), `"isTrashed":true`) {
		t.Fatalf("unexpected asset JSON: %v %s", err, raw)
	}
	// Ensure no leftover files in upload .tmp directory.
	tmpEntries, _ := os.ReadDir(filepath.Join(cfg.StorageDir, ".tmp"))
	if len(tmpEntries) != 0 {
		t.Fatalf("expected empty upload .tmp dir, found %d files", len(tmpEntries))
	}
}

func TestUploadUsesExifDateAndFFmpegPath(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, func(c *config.Config) {
		c.FFmpegPath = filepath.Join(t.TempDir(), "missing-ffmpeg.exe")
	})
	seedAdmin(t, store, "ex@example.com", "Pass1234!")
	tok := loginUser(t, srv, "ex@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	// Minimal little-endian TIFF with DateTimeOriginal = 2023:11:09 18:05:00
	var tiff bytes.Buffer
	tiff.WriteString("II")
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x002A))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(8))
	// IFD0: 1 entry (ExifIFD pointer at 0x8769) -> ends at 8 + 2 + 12 + 4 = 26
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(1))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x8769))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(4))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(1))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(26))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(0))
	// Exif IFD at 26: 1 entry (DateTimeOriginal at 0x9003) -> ends at 26 + 2 + 12 + 4 = 44
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(1))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x9003))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(2))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(20))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(44))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(0))
	tiff.WriteString("2023:11:09 18:05:00\x00")

	baseJPG := makeJPEGBytes(t, 320, 240)
	var withExif bytes.Buffer
	withExif.Write(baseJPG[:2])
	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	withExif.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&withExif, binary.BigEndian, uint16(len(payload)+2))
	withExif.Write(payload)
	withExif.Write(baseJPG[2:])

	// Upload with fileModifiedAt in 2026/12; EXIF DateTimeOriginal 2023/11 must win for folder placement.
	up := uploadMultipart(t, srv.Handler(), tok, "exif.jpg", withExif.Bytes(), map[string]string{
		"fileCreatedAt":  "2026-12-22T00:00:00Z",
		"fileModifiedAt": "2026-12-22T00:00:00Z",
	}, nil)
	if up.Code != http.StatusCreated {
		t.Fatalf("exif upload failed: %d %s", up.Code, up.Body.String())
	}
	id := decodeMap(t, up)["id"].(string)

	// Upload a video with a non-existent ffmpeg_path; must still degrade cleanly to placeholder (200).
	vidUp := uploadMultipart(t, srv.Handler(), tok, "broken_ff.mov", []byte("fake-video"), map[string]string{
		"fileCreatedAt":  "2026-12-22T00:00:00Z",
		"fileModifiedAt": "2026-12-22T00:00:00Z",
	}, nil)
	if vidUp.Code != http.StatusCreated {
		t.Fatalf("video upload failed: %d %s", vidUp.Code, vidUp.Body.String())
	}
	vidID := decodeMap(t, vidUp)["id"].(string)
	srv.Close()

	info := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id, "", nil, auth))
	if info["originalPath"] != "2023/11/exif.jpg" {
		t.Fatalf("expected EXIF path 2023/11/exif.jpg, got %v", info["originalPath"])
	}
	exifInfo := info["exifInfo"].(map[string]any)
	if exifInfo["dateTimeOriginal"] == nil {
		t.Fatalf("expected dateTimeOriginal populated: %v", exifInfo)
	}

	vt := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+vidID+"/thumbnail", "", nil, auth)
	if vt.Code != http.StatusOK || vt.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("expected graceful placeholder when ffmpeg missing, got %d %s", vt.Code, vt.Header().Get("Content-Type"))
	}
}

func TestAssetMetadataStub(t *testing.T) {
	srv, store, _, now := newTestEnv(t, nil)
	seedAdmin(t, store, "meta@example.com", "Pass1234!")

	// Unauthenticated requests are rejected.
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		rr := doJSON(t, srv.Handler(), method, "/api/assets/metadata", "", nil, nil)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s /api/assets/metadata without auth: expected 401, got %d", method, rr.Code)
		}
	}

	tok := loginUser(t, srv, "meta@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	// Missing items array or malformed JSON returns 400.
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/metadata", "", map[string]any{}, auth); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing items, got %d", rr.Code)
	}
	badReq := httptest.NewRequest(http.MethodPut, "/api/assets/metadata", strings.NewReader("{bad"))
	badReq.Header.Set("Authorization", "Bearer "+tok)
	badRR := httptest.NewRecorder()
	srv.Handler().ServeHTTP(badRR, badReq)
	if badRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid JSON, got %d", badRR.Code)
	}

	// Empty items return 200 [] and 204.
	emptyRR := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/metadata", "", map[string]any{"items": []any{}}, auth)
	if emptyRR.Code != http.StatusOK || strings.TrimSpace(emptyRR.Body.String()) != "[]" {
		t.Fatalf("expected 200 [], got %d %q", emptyRR.Code, emptyRR.Body.String())
	}
	emptyDelRR := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets/metadata", "", map[string]any{"items": []any{}}, auth)
	if emptyDelRR.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for empty delete, got %d", emptyDelRR.Code)
	}

	// Missing assets return 404 instead of echoing blindly.
	missingID := "11111111-1111-4111-8111-111111111111"
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/metadata", "", map[string]any{
		"items": []map[string]any{
			{"assetId": missingID, "key": "sync-status", "value": map[string]any{"synced": true}},
		},
	}, auth); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown asset, got %d: %s", rr.Code, rr.Body.String())
	}

	// Upload two real assets and verify persistent bulk upsert/delete + hasMetadata toggle.
	up1 := uploadMultipart(t, srv.Handler(), tok, "meta1.jpg", makeTestJPEG(t, 1), map[string]string{
		"fileCreatedAt":  "2026-12-20T10:00:00Z",
		"fileModifiedAt": "2026-12-20T10:00:00Z",
	}, nil)
	if up1.Code != http.StatusCreated {
		t.Fatalf("upload 1 failed: %d %s", up1.Code, up1.Body.String())
	}
	id1 := decodeMap(t, up1)["id"].(string)

	up2 := uploadMultipart(t, srv.Handler(), tok, "meta2.jpg", makeTestJPEG(t, 2), map[string]string{
		"fileCreatedAt":  "2026-12-20T11:00:00Z",
		"fileModifiedAt": "2026-12-20T11:00:00Z",
	}, nil)
	if up2.Code != http.StatusCreated {
		t.Fatalf("upload 2 failed: %d %s", up2.Code, up2.Body.String())
	}
	id2 := decodeMap(t, up2)["id"].(string)
	srv.Close()

	rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/metadata", "", map[string]any{
		"items": []map[string]any{
			{"assetId": id1, "key": "sync-status", "value": map[string]any{"synced": true}},
			{"assetId": id2, "key": "custom", "value": map[string]any{"note": "hello"}},
		},
	}, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT metadata expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	var got []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode metadata response: %v", err)
	}
	wantTime := now.UTC().Format("2006-01-02T15:04:05.000Z")
	if len(got) != 2 {
		t.Fatalf("expected 2 items, got %d", len(got))
	}
	if got[0]["assetId"] != id1 || got[0]["key"] != "sync-status" || got[0]["updatedAt"] != wantTime {
		t.Fatalf("unexpected first metadata item: %v", got[0])
	}
	if val, ok := got[0]["value"].(map[string]any); !ok || val["synced"] != true {
		t.Fatalf("unexpected first metadata value: %v", got[0]["value"])
	}
	if got[1]["assetId"] != id2 || got[1]["key"] != "custom" || got[1]["updatedAt"] != wantTime {
		t.Fatalf("unexpected second metadata item: %v", got[1])
	}

	// Verify hasMetadata is true on GET /api/assets/{id}.
	a1 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id1, "", nil, auth))
	if a1["hasMetadata"] != true {
		t.Fatalf("expected hasMetadata=true on %s, got %v", id1, a1["hasMetadata"])
	}

	// DELETE removes metadata and flips hasMetadata back to false.
	delRR := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets/metadata", "", map[string]any{
		"items": []map[string]any{{"assetId": id1, "key": "sync-status"}},
	}, auth)
	if delRR.Code != http.StatusNoContent {
		t.Fatalf("DELETE metadata expected 204, got %d", delRR.Code)
	}
	a1After := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id1, "", nil, auth))
	if a1After["hasMetadata"] != false {
		t.Fatalf("expected hasMetadata=false after delete, got %v", a1After["hasMetadata"])
	}
}

func TestLiveVideoPlaybackPrefersCachedMP4AndOriginalStaysMOV(t *testing.T) {
	srv, store, cfg, _ := newTestEnv(t, func(c *config.Config) {
		c.FFmpegPath = ""
	})
	seedAdmin(t, store, "live@example.com", "Pass1234!")
	tok := loginUser(t, srv, "live@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	origMOV := []byte("ORIGINAL-QUICKTIME-MOV-BYTES")
	up := uploadMultipart(t, srv.Handler(), tok, "IMG_LIVE.MOV", origMOV, map[string]string{
		"fileCreatedAt":  "2026-12-20T10:00:00Z",
		"fileModifiedAt": "2026-12-20T10:00:00Z",
		"visibility":     "hidden",
	}, nil)
	if up.Code != http.StatusCreated {
		t.Fatalf("upload hidden mov failed: %d %s", up.Code, up.Body.String())
	}
	id := decodeMap(t, up)["id"].(string)
	srv.Close()

	// Without _live.mp4 cache, /video/playback falls back seamlessly to the original .MOV.
	fallbackRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id+"/video/playback", "", nil, auth)
	if fallbackRR.Code != http.StatusOK || fallbackRR.Header().Get("Content-Type") != "video/quicktime" || !bytes.Equal(fallbackRR.Body.Bytes(), origMOV) {
		t.Fatalf("fallback mismatch: code=%d ct=%q body=%q", fallbackRR.Code, fallbackRR.Header().Get("Content-Type"), fallbackRR.Body.String())
	}

	// Write cached _live.mp4 into ThumbsDir.
	cachedMP4 := []byte("CACHED-FASTSTART-MP4-BYTES")
	if err := os.MkdirAll(cfg.ThumbsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.ThumbsDir(), media.LivePlaybackFileName(id)), cachedMP4, 0o644); err != nil {
		t.Fatal(err)
	}

	// /video/playback prefers cached _live.mp4 with video/mp4, ETag, Cache-Control, and Range support.
	liveRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id+"/video/playback", "", nil, auth)
	if liveRR.Code != http.StatusOK || liveRR.Header().Get("Content-Type") != "video/mp4" || !bytes.Equal(liveRR.Body.Bytes(), cachedMP4) {
		t.Fatalf("live-mp4 mismatch: code=%d ct=%q body=%q", liveRR.Code, liveRR.Header().Get("Content-Type"), liveRR.Body.String())
	}
	if liveRR.Header().Get("ETag") == "" || liveRR.Header().Get("Cache-Control") != "private, max-age=86400" {
		t.Fatalf("unexpected cache headers: etag=%q cc=%q", liveRR.Header().Get("ETag"), liveRR.Header().Get("Cache-Control"))
	}
	rangeRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id+"/video/playback", "", nil, map[string]string{
		"Authorization": "Bearer " + tok,
		"Range":         "bytes=0-5",
	})
	if rangeRR.Code != http.StatusPartialContent || string(rangeRR.Body.Bytes()) != "CACHED" {
		t.Fatalf("live-mp4 range mismatch: code=%d body=%q", rangeRR.Code, rangeRR.Body.String())
	}

	// /original MUST always serve the untouched original .MOV bytes.
	origRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+id+"/original", "", nil, auth)
	if origRR.Code != http.StatusOK || origRR.Header().Get("Content-Type") != "video/quicktime" || !bytes.Equal(origRR.Body.Bytes(), origMOV) {
		t.Fatalf("original mismatch: code=%d ct=%q body=%q", origRR.Code, origRR.Header().Get("Content-Type"), origRR.Body.String())
	}
}
