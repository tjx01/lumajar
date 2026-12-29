package server

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
)

func formatReprDigest(data []byte) string {
	sum := sha1.Sum(data)
	return "sha=:" + base64.StdEncoding.EncodeToString(sum[:]) + ":"
}

func formatSFVDisplayString(s string) string {
	var b strings.Builder
	b.WriteString(`%"`)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c <= 0x7e && c != '"' && c != '%' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02x", c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func defaultAssetDataHeader(filename string) string {
	nameVal := `"` + filename + `"`
	for i := 0; i < len(filename); i++ {
		if filename[i] > 0x7f {
			nameVal = formatSFVDisplayString(filename)
			break
		}
	}
	return fmt.Sprintf(`original-file-name=%s, file-created-at="2026-12-20T08:00:00Z", file-modified-at="2026-12-20T09:00:00Z"`, nameVal)
}

func doUploadRaw(t *testing.T, h http.Handler, method, target string, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var r *bytes.Reader
	if body != nil {
		r = bytes.NewReader(body)
	} else {
		r = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, target, r)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestSFVParser(t *testing.T) {
	// Valid dictionary with byte sequence, parameters, display string (UTF-8), escaped string, bool, int.
	raw := `sha=:2jmj7l5rSw0yVb/vlWAYkK/YBwk=:;alg="sha1", original-file-name=%"%e7%85%a7%e7%89%87.jpg", note="a\"b\\c", is-favorite=?1, bare, count=42`
	dict, err := parseSFVDictionary(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(dict["sha"].raw) != sha1.Size {
		t.Fatalf("expected 20-byte sha, got %d", len(dict["sha"].raw))
	}
	if name, ok := dict["original-file-name"].asString(); !ok || name != "照片.jpg" {
		t.Fatalf("unexpected decoded display string: %q (ok=%v)", name, ok)
	}
	if note, ok := dict["note"].asString(); !ok || note != `a"b\c` {
		t.Fatalf("unexpected escaped string: %q (ok=%v)", note, ok)
	}
	if !dict["is-favorite"].b || !dict["bare"].b {
		t.Fatalf("expected boolean true values")
	}
	if dict["count"].i != 42 {
		t.Fatalf("expected count=42, got %d", dict["count"].i)
	}

	// Reject uppercase hex in RFC 9651 Display String.
	if _, err := parseSFVDictionary(`name=%"%E7%85%A7.jpg"`); err == nil {
		t.Fatalf("expected error for uppercase hex in display string")
	}
	// Reject invalid UTF-8 in Display String.
	if _, err := parseSFVDictionary(`name=%"%ff%fe"`); err == nil {
		t.Fatalf("expected error for invalid UTF-8 in display string")
	}
	// Reject raw non-ASCII in regular String.
	if _, err := parseSFVDictionary(`name="照片.jpg"`); err == nil {
		t.Fatalf("expected error for raw non-ASCII in string")
	}
	// Reject bad boolean.
	if _, err := parseSFVBool("true"); err == nil {
		t.Fatalf("expected error for invalid boolean")
	}
	if b, err := parseSFVBool("?0"); err != nil || b {
		t.Fatalf("expected false, got b=%v err=%v", b, err)
	}
	if b, err := parseSFVBool("?1"); err != nil || !b {
		t.Fatalf("expected true, got b=%v err=%v", b, err)
	}
}

func TestResumableUploadsSingleShotDedupAndRealtime(t *testing.T) {
	srv, store, cfg, _ := newTestEnv(t, nil)
	httpSrv := httptest.NewServer(srv.Handler())
	t.Cleanup(httpSrv.Close)

	alice := seedAdmin(t, store, "up-a@example.com", "Pass1234!")
	bob := seedAdmin(t, store, "up-b@example.com", "Pass1234!")
	aliceTok := loginUser(t, srv, alice.Email, "Pass1234!")
	bobTok := loginUser(t, srv, bob.Email, "Pass1234!")
	aliceHdr := map[string]string{"Authorization": "Bearer " + aliceTok}
	bobHdr := map[string]string{"Authorization": "Bearer " + bobTok}

	// Connect Alice's Socket.IO client to confirm T1 realtime events fire automatically.
	wsClient := connectSocketIO(t, httpSrv.URL, "/api/socket.io/?EIO=4&transport=websocket", http.Header{
		"Authorization": []string{"Bearer " + aliceTok},
	}, "40")

	// OPTIONS /api/uploads is public (no auth header).
	optRR := doUploadRaw(t, srv.Handler(), http.MethodOptions, "/api/uploads", nil, nil)
	if optRR.Code != http.StatusOK {
		t.Fatalf("OPTIONS /api/uploads expected 200, got %d", optRR.Code)
	}
	if got := optRR.Header().Get("Accept-Patch"); got != "application/partial-upload" {
		t.Fatalf("expected Accept-Patch application/partial-upload, got %q", got)
	}
	if got := optRR.Header().Get("Upload-Limit"); got != "max-age=86400" {
		t.Fatalf("expected Upload-Limit max-age=86400, got %q", got)
	}

	// Single-shot POST with omitted upload-complete, non-ASCII display string, and optional i-cloud-id.
	imgBytes := makeJPEGBytes(t, 200, 150)
	hdr := map[string]string{
		"Authorization":       "Bearer " + aliceTok,
		"Content-Type":        "application/octet-stream",
		"Repr-Digest":         formatReprDigest(imgBytes),
		"Upload-Length":       fmt.Sprintf("%d", len(imgBytes)),
		"X-Immich-Asset-Data": defaultAssetDataHeader("假期照片.jpg") + `, i-cloud-id="ICLOUD-123/L0/001", is-favorite=?1, visibility="timeline"`,
	}
	rr := doUploadRaw(t, srv.Handler(), http.MethodPost, "/api/uploads", imgBytes, hdr)
	if rr.Code != http.StatusOK {
		t.Fatalf("single-shot POST /api/uploads expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if rr.Header().Get("Upload-Complete") != "?1" {
		t.Fatalf("expected Upload-Complete ?1, got %q", rr.Header().Get("Upload-Complete"))
	}
	if rr.Header().Get("Upload-Limit") == "" {
		t.Fatalf("expected Upload-Limit header")
	}
	body := decodeMap(t, rr)
	assetID, _ := body["id"].(string)
	if assetID == "" || body["status"] != "created" {
		t.Fatalf("unexpected AssetMediaResponseDto: %v", body)
	}

	// Verify decoded UTF-8 filename and favorite flag persisted.
	assetRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+assetID, "", nil, aliceHdr)
	if assetRR.Code != http.StatusOK {
		t.Fatalf("GET asset failed: %d %s", assetRR.Code, assetRR.Body.String())
	}
	assetObj := decodeMap(t, assetRR)
	if assetObj["originalFileName"] != "假期照片.jpg" {
		t.Fatalf("expected originalFileName 假期照片.jpg, got %v", assetObj["originalFileName"])
	}
	if assetObj["isFavorite"] != true {
		t.Fatalf("expected isFavorite=true, got %v", assetObj["isFavorite"])
	}

	// Verify T1 Socket.IO events were emitted.
	seenUploadSuccess := false
	seenUploadReadyV2 := false
	deadline := time.After(3 * time.Second)
	for !(seenUploadSuccess && seenUploadReadyV2) {
		select {
		case pkt, ok := <-wsClient.packets:
			if !ok {
				t.Fatalf("socket closed before events arrived")
			}
			if strings.Contains(pkt, `"on_upload_success"`) && strings.Contains(pkt, assetID) {
				seenUploadSuccess = true
			}
			if strings.Contains(pkt, `"AssetUploadReadyV2"`) && strings.Contains(pkt, assetID) {
				seenUploadReadyV2 = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for Socket.IO upload events (success=%v readyV2=%v)", seenUploadSuccess, seenUploadReadyV2)
		}
	}

	// Same user dedup returns 200 duplicate.
	dupRR := doUploadRaw(t, srv.Handler(), http.MethodPost, "/api/uploads", imgBytes, hdr)
	if dupRR.Code != http.StatusOK || dupRR.Header().Get("Upload-Complete") != "?1" {
		t.Fatalf("duplicate POST expected 200 + ?1, got %d %s", dupRR.Code, dupRR.Body.String())
	}
	dupBody := decodeMap(t, dupRR)
	if dupBody["id"] != assetID || dupBody["status"] != "duplicate" {
		t.Fatalf("unexpected duplicate body: %v", dupBody)
	}

	// Cross-user conflict returns 409.
	conflictHdr := map[string]string{
		"Authorization":       bobHdr["Authorization"],
		"Content-Type":        "application/octet-stream",
		"Repr-Digest":         formatReprDigest(imgBytes),
		"X-Immich-Asset-Data": defaultAssetDataHeader("dup.jpg"),
	}
	confRR := doUploadRaw(t, srv.Handler(), http.MethodPost, "/api/uploads", imgBytes, conflictHdr)
	if confRR.Code != http.StatusConflict {
		t.Fatalf("cross-user conflict expected 409, got %d %s", confRR.Code, confRR.Body.String())
	}

	// Checksum mismatch returns 400 and leaves no temp file in storage_dir/.tmp/uploads.
	badBytes := makeJPEGBytes(t, 210, 150)
	wrongSum := sha1.Sum([]byte("different-bytes"))
	badRR := doUploadRaw(t, srv.Handler(), http.MethodPost, "/api/uploads", badBytes, map[string]string{
		"Authorization":       aliceHdr["Authorization"],
		"Content-Type":        "application/octet-stream",
		"Repr-Digest":         "sha=:" + base64.StdEncoding.EncodeToString(wrongSum[:]) + ":",
		"Upload-Complete":     "?1",
		"X-Immich-Asset-Data": defaultAssetDataHeader("bad.jpg"),
	})
	if badRR.Code != http.StatusBadRequest {
		t.Fatalf("checksum mismatch expected 400, got %d %s", badRR.Code, badRR.Body.String())
	}
	uploadsDir := filepath.Join(cfg.StorageDir, ".tmp", "uploads")
	if entries, err := os.ReadDir(uploadsDir); err == nil && len(entries) != 0 {
		t.Fatalf("expected empty .tmp/uploads after 400 checksum error, found %d files", len(entries))
	}

	// upload-length mismatch returns 400.
	lenMismatchRR := doUploadRaw(t, srv.Handler(), http.MethodPost, "/api/uploads", badBytes, map[string]string{
		"Authorization":       aliceHdr["Authorization"],
		"Content-Type":        "application/octet-stream",
		"Repr-Digest":         formatReprDigest(badBytes),
		"Upload-Length":       fmt.Sprintf("%d", len(badBytes)+10),
		"Upload-Complete":     "?1",
		"X-Immich-Asset-Data": defaultAssetDataHeader("badlen.jpg"),
	})
	if lenMismatchRR.Code != http.StatusBadRequest {
		t.Fatalf("length mismatch expected 400, got %d %s", lenMismatchRR.Code, lenMismatchRR.Body.String())
	}
}

func TestResumableUploadsMultiChunkConflictSidecarAndCancel(t *testing.T) {
	srv, store, cfg, _ := newTestEnv(t, nil)
	alice := seedAdmin(t, store, "chunk-a@example.com", "Pass1234!")
	bob := seedAdmin(t, store, "chunk-b@example.com", "Pass1234!")
	aliceTok := loginUser(t, srv, alice.Email, "Pass1234!")
	bobTok := loginUser(t, srv, bob.Email, "Pass1234!")

	imgBytes := makeJPEGBytes(t, 240, 180)
	c1 := len(imgBytes) / 3
	c2 := (2 * len(imgBytes)) / 3
	part1, part2, part3 := imgBytes[:c1], imgBytes[c1:c2], imgBytes[c2:]

	// Start incomplete upload with part1.
	postRR := doUploadRaw(t, srv.Handler(), http.MethodPost, "/api/uploads", part1, map[string]string{
		"Authorization":                 "Bearer " + aliceTok,
		"Content-Type":                  "application/octet-stream",
		"Repr-Digest":                   formatReprDigest(imgBytes),
		"Upload-Complete":               "?0",
		"Upload-Length":                 fmt.Sprintf("%d", len(imgBytes)),
		"Upload-Draft-Interop-Version":  "6",
		"X-Immich-Asset-Data":           defaultAssetDataHeader("multi.jpg"),
	})
	if postRR.Code != http.StatusCreated {
		t.Fatalf("POST incomplete expected 201, got %d: %s", postRR.Code, postRR.Body.String())
	}
	if postRR.Body.Len() != 0 {
		t.Fatalf("expected empty body on 201, got %q", postRR.Body.String())
	}
	loc := postRR.Header().Get("Location")
	if !strings.HasPrefix(loc, "/api/uploads/") {
		t.Fatalf("expected Location /api/uploads/{id}, got %q", loc)
	}
	if postRR.Header().Get("Upload-Offset") != fmt.Sprintf("%d", len(part1)) {
		t.Fatalf("expected Upload-Offset %d, got %q", len(part1), postRR.Header().Get("Upload-Offset"))
	}
	if postRR.Header().Get("Upload-Complete") != "?0" {
		t.Fatalf("expected Upload-Complete ?0, got %q", postRR.Header().Get("Upload-Complete"))
	}
	if postRR.Header().Get("Upload-Limit") == "" {
		t.Fatalf("expected Upload-Limit header")
	}

	// GET and HEAD return 204 with exact headers; Bob gets 404.
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		stRR := doUploadRaw(t, srv.Handler(), method, loc, nil, map[string]string{"Authorization": "Bearer " + aliceTok})
		if stRR.Code != http.StatusNoContent {
			t.Fatalf("%s %s expected 204, got %d", method, loc, stRR.Code)
		}
		if stRR.Header().Get("Upload-Offset") != fmt.Sprintf("%d", len(part1)) ||
			stRR.Header().Get("Upload-Complete") != "?0" ||
			stRR.Header().Get("Upload-Length") != fmt.Sprintf("%d", len(imgBytes)) ||
			stRR.Header().Get("Upload-Limit") == "" {
			t.Fatalf("%s %s unexpected headers: %v", method, loc, stRR.Header())
		}
	}
	bobGet := doUploadRaw(t, srv.Handler(), http.MethodGet, loc, nil, map[string]string{"Authorization": "Bearer " + bobTok})
	if bobGet.Code != http.StatusNotFound {
		t.Fatalf("cross-user GET expected 404, got %d", bobGet.Code)
	}

	// PUT sidecar returns 204 Stub for owner and 404 for Bob.
	scRR := doUploadRaw(t, srv.Handler(), http.MethodPut, loc+"/sidecar", []byte("<xmp/>"), map[string]string{
		"Authorization": "Bearer " + aliceTok,
		"Content-Type":  "application/xml",
	})
	if scRR.Code != http.StatusNoContent {
		t.Fatalf("PUT sidecar expected 204, got %d", scRR.Code)
	}
	bobSC := doUploadRaw(t, srv.Handler(), http.MethodPut, loc+"/sidecar", []byte("<xmp/>"), map[string]string{
		"Authorization": "Bearer " + bobTok,
		"Content-Type":  "application/xml",
	})
	if bobSC.Code != http.StatusNotFound {
		t.Fatalf("cross-user PUT sidecar expected 404, got %d", bobSC.Code)
	}

	// PATCH with wrong Content-Type returns 400.
	badCT := doUploadRaw(t, srv.Handler(), http.MethodPatch, loc, part2, map[string]string{
		"Authorization":   "Bearer " + aliceTok,
		"Content-Type":    "application/octet-stream",
		"Upload-Offset":   fmt.Sprintf("%d", len(part1)),
		"Upload-Complete": "?0",
	})
	if badCT.Code != http.StatusBadRequest {
		t.Fatalf("wrong Content-Type expected 400, got %d", badCT.Code)
	}

	// PATCH with mismatched offset returns 409 + authoritative Upload-Offset.
	offRR := doUploadRaw(t, srv.Handler(), http.MethodPatch, loc, part2, map[string]string{
		"Authorization":   "Bearer " + aliceTok,
		"Content-Type":    "application/partial-upload",
		"Upload-Offset":   fmt.Sprintf("%d", len(part1)+5),
		"Upload-Complete": "?0",
	})
	if offRR.Code != http.StatusConflict {
		t.Fatalf("offset mismatch expected 409, got %d", offRR.Code)
	}
	if offRR.Header().Get("Upload-Offset") != fmt.Sprintf("%d", len(part1)) {
		t.Fatalf("expected authoritative Upload-Offset %d, got %q", len(part1), offRR.Header().Get("Upload-Offset"))
	}

	// Concurrent PATCH race at the same offset: exactly one succeeds (204) and one conflicts (409).
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rr := doUploadRaw(t, srv.Handler(), http.MethodPatch, loc, part2, map[string]string{
				"Authorization":   "Bearer " + aliceTok,
				"Content-Type":    "application/partial-upload",
				"Upload-Offset":   fmt.Sprintf("%d", len(part1)),
				"Upload-Complete": "?0",
			})
			codes[idx] = rr.Code
		}(i)
	}
	wg.Wait()
	if !((codes[0] == http.StatusNoContent && codes[1] == http.StatusConflict) ||
		(codes[0] == http.StatusConflict && codes[1] == http.StatusNoContent)) {
		t.Fatalf("expected one 204 and one 409 under concurrent PATCH, got %v", codes)
	}

	// Final PATCH completes upload.
	finRR := doUploadRaw(t, srv.Handler(), http.MethodPatch, loc, part3, map[string]string{
		"Authorization":   "Bearer " + aliceTok,
		"Content-Type":    "application/partial-upload",
		"Upload-Offset":   fmt.Sprintf("%d", len(part1)+len(part2)),
		"Upload-Complete": "?1",
		"Upload-Length":   fmt.Sprintf("%d", len(imgBytes)),
	})
	if finRR.Code != http.StatusOK || finRR.Header().Get("Upload-Complete") != "?1" {
		t.Fatalf("final PATCH expected 200 + ?1, got %d %s", finRR.Code, finRR.Body.String())
	}
	finBody := decodeMap(t, finRR)
	assetID, _ := finBody["id"].(string)
	if assetID == "" || finBody["status"] != "created" {
		t.Fatalf("unexpected final PATCH body: %v", finBody)
	}

	// Replay PATCH on completed session is idempotent (200 + ?1 + same asset ID).
	replayRR := doUploadRaw(t, srv.Handler(), http.MethodPatch, loc, nil, map[string]string{
		"Authorization":   "Bearer " + aliceTok,
		"Content-Type":    "application/partial-upload",
		"Upload-Offset":   fmt.Sprintf("%d", len(imgBytes)),
		"Upload-Complete": "?1",
	})
	if replayRR.Code != http.StatusOK || replayRR.Header().Get("Upload-Complete") != "?1" {
		t.Fatalf("replay PATCH expected 200 + ?1, got %d %s", replayRR.Code, replayRR.Body.String())
	}
	if decodeMap(t, replayRR)["id"] != assetID {
		t.Fatalf("expected replay asset id %q", assetID)
	}

	// Verify stored asset bytes match original image SHA-1.
	origRR := doUploadRaw(t, srv.Handler(), http.MethodGet, "/api/assets/"+assetID+"/original", nil, map[string]string{
		"Authorization": "Bearer " + aliceTok,
	})
	if origRR.Code != http.StatusOK {
		t.Fatalf("GET original failed: %d", origRR.Code)
	}
	wantSum := sha1.Sum(imgBytes)
	gotSum := sha1.Sum(origRR.Body.Bytes())
	if hex.EncodeToString(wantSum[:]) != hex.EncodeToString(gotSum[:]) {
		t.Fatalf("reassembled file SHA-1 mismatch")
	}

	// Cancel an incomplete upload via DELETE and verify temp file & DB row are removed.
	img2 := makeJPEGBytes(t, 250, 180)
	start2 := doUploadRaw(t, srv.Handler(), http.MethodPost, "/api/uploads", img2[:20], map[string]string{
		"Authorization":       "Bearer " + aliceTok,
		"Content-Type":        "application/octet-stream",
		"Repr-Digest":         formatReprDigest(img2),
		"Upload-Complete":     "?0",
		"X-Immich-Asset-Data": defaultAssetDataHeader("cancel.jpg"),
	})
	if start2.Code != http.StatusCreated {
		t.Fatalf("start2 expected 201, got %d", start2.Code)
	}
	loc2 := start2.Header().Get("Location")
	id2 := strings.TrimPrefix(loc2, "/api/uploads/")

	// Bob cannot cancel Alice's upload.
	bobDel := doUploadRaw(t, srv.Handler(), http.MethodDelete, loc2, nil, map[string]string{"Authorization": "Bearer " + bobTok})
	if bobDel.Code != http.StatusNotFound {
		t.Fatalf("cross-user DELETE expected 404, got %d", bobDel.Code)
	}

	delRR := doUploadRaw(t, srv.Handler(), http.MethodDelete, loc2, nil, map[string]string{"Authorization": "Bearer " + aliceTok})
	if delRR.Code != http.StatusNoContent {
		t.Fatalf("DELETE expected 204, got %d", delRR.Code)
	}
	if _, err := store.GetUploadSession(context.Background(), id2, alice.ID); err != db.ErrNotFound {
		t.Fatalf("expected session deleted, err=%v", err)
	}
	if entries, err := os.ReadDir(filepath.Join(cfg.StorageDir, ".tmp", "uploads")); err == nil && len(entries) != 0 {
		t.Fatalf("expected no leftover temp files after cancel, found %d", len(entries))
	}
}

func TestMaintenanceCleanupWithTrashDaysZero(t *testing.T) {
	srv, store, cfg, now := newTestEnv(t, func(c *config.Config) {
		c.TrashDays = 0
	})
	alice := seedAdmin(t, store, "maint@example.com", "Pass1234!")
	aliceTok := loginUser(t, srv, alice.Email, "Pass1234!")
	aliceHdr := map[string]string{"Authorization": "Bearer " + aliceTok}

	// Upload and soft-delete an asset.
	upRR := uploadMultipart(t, srv.Handler(), aliceTok, "keep-trash.jpg", makeJPEGBytes(t, 200, 150), map[string]string{
		"fileCreatedAt":  "2026-06-01T10:00:00Z",
		"fileModifiedAt": "2026-06-01T10:00:00Z",
	}, nil)
	assetID := decodeMap(t, upRR)["id"].(string)
	doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{assetID}, "force": false}, aliceHdr)

	// Start an incomplete upload session.
	imgBytes := makeJPEGBytes(t, 220, 160)
	startRR := doUploadRaw(t, srv.Handler(), http.MethodPost, "/api/uploads", imgBytes[:32], map[string]string{
		"Authorization":       "Bearer " + aliceTok,
		"Content-Type":        "application/octet-stream",
		"Repr-Digest":         formatReprDigest(imgBytes),
		"Upload-Complete":     "?0",
		"X-Immich-Asset-Data": defaultAssetDataHeader("stale.jpg"),
	})
	if startRR.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d", startRR.Code)
	}
	sessID := strings.TrimPrefix(startRR.Header().Get("Location"), "/api/uploads/")
	sess, err := store.GetUploadSession(context.Background(), sessID, alice.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Create one aged orphan temp file (>1h before now+25h) and one fresh orphan file.
	uploadsDir := filepath.Join(cfg.StorageDir, ".tmp", "uploads")
	oldOrphan := filepath.Join(uploadsDir, "orphan-old")
	freshOrphan := filepath.Join(uploadsDir, "orphan-fresh")
	if err := os.WriteFile(oldOrphan, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(freshOrphan, []byte("fresh"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oldOrphan, *now, *now); err != nil {
		t.Fatal(err)
	}

	// Advance clock by 25 hours (trash_days=0 disables trash purge; upload cleanup still runs).
	*now = now.Add(25 * time.Hour)
	if err := os.Chtimes(freshOrphan, *now, *now); err != nil {
		t.Fatal(err)
	}

	purgedTrash, err := srv.library.PurgeExpiredTrash(context.Background())
	if err != nil || purgedTrash != 0 {
		t.Fatalf("expected 0 purged trash with trash_days=0, got %d (err=%v)", purgedTrash, err)
	}
	// Soft-deleted asset is still intact.
	if getRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+assetID, "", nil, aliceHdr); getRR.Code != http.StatusOK {
		t.Fatalf("trashed asset should remain when trash_days=0, got %d", getRR.Code)
	}

	removed, err := srv.CleanupExpiredUploads(context.Background())
	if err != nil {
		t.Fatalf("CleanupExpiredUploads error: %v", err)
	}
	if removed != 2 {
		t.Fatalf("expected 2 removed (expired session + old orphan), got %d", removed)
	}
	if _, err := store.GetUploadSession(context.Background(), sessID, alice.ID); err != db.ErrNotFound {
		t.Fatalf("expected expired session removed, err=%v", err)
	}
	if _, err := os.Stat(sess.TempPath); !os.IsNotExist(err) {
		t.Fatalf("expected expired session temp file deleted")
	}
	if _, err := os.Stat(oldOrphan); !os.IsNotExist(err) {
		t.Fatalf("expected old orphan temp file deleted")
	}
	if _, err := os.Stat(freshOrphan); err != nil {
		t.Fatalf("expected fresh orphan temp file kept, err=%v", err)
	}
}

func TestResumableUploadsAPIKeyPermissions(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	alice := seedAdmin(t, store, "key-up@example.com", "Pass1234!")
	aliceTok := loginUser(t, srv, alice.Email, "Pass1234!")
	sessHdr := map[string]string{"Authorization": "Bearer " + aliceTok}

	createKey := func(name string, perms []string) string {
		rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "", map[string]any{
			"name":        name,
			"permissions": perms,
		}, sessHdr)
		if rr.Code != http.StatusCreated {
			t.Fatalf("create key %s failed: %d %s", name, rr.Code, rr.Body.String())
		}
		var m map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m["secret"].(string)
	}
	roKey := createKey("ro", []string{"asset.read", "asset.view"})
	upKey := createKey("up", []string{"asset.upload"})

	// Start a session with upload key.
	imgBytes := makeJPEGBytes(t, 200, 150)
	startRR := doUploadRaw(t, srv.Handler(), http.MethodPost, "/api/uploads", imgBytes[:20], map[string]string{
		"x-api-key":           upKey,
		"Content-Type":        "application/octet-stream",
		"Repr-Digest":         formatReprDigest(imgBytes),
		"Upload-Complete":     "?0",
		"X-Immich-Asset-Data": defaultAssetDataHeader("keyed.jpg"),
	})
	if startRR.Code != http.StatusCreated {
		t.Fatalf("upload key POST /api/uploads expected 201, got %d %s", startRR.Code, startRR.Body.String())
	}
	loc := startRR.Header().Get("Location")

	// Read-only key must receive 403 on ALL /api/uploads* methods (including GET and HEAD).
	for _, tc := range []struct {
		method string
		path   string
		ct     string
	}{
		{http.MethodPost, "/api/uploads", "application/octet-stream"},
		{http.MethodGet, loc, ""},
		{http.MethodHead, loc, ""},
		{http.MethodPatch, loc, "application/partial-upload"},
		{http.MethodDelete, loc, ""},
		{http.MethodPut, loc + "/sidecar", "application/xml"},
	} {
		hdr := map[string]string{"x-api-key": roKey}
		if tc.ct != "" {
			hdr["Content-Type"] = tc.ct
		}
		rr := doUploadRaw(t, srv.Handler(), tc.method, tc.path, nil, hdr)
		if rr.Code != http.StatusForbidden {
			t.Errorf("read-only key %s %s expected 403, got %d %s", tc.method, tc.path, rr.Code, rr.Body.String())
		}
	}

	// Upload key can GET/HEAD/PATCH/PUT sidecar/DELETE its own upload.
	if rr := doUploadRaw(t, srv.Handler(), http.MethodGet, loc, nil, map[string]string{"x-api-key": upKey}); rr.Code != http.StatusNoContent {
		t.Fatalf("upload key GET expected 204, got %d", rr.Code)
	}
	if rr := doUploadRaw(t, srv.Handler(), http.MethodHead, loc, nil, map[string]string{"x-api-key": upKey}); rr.Code != http.StatusNoContent {
		t.Fatalf("upload key HEAD expected 204, got %d", rr.Code)
	}
	if rr := doUploadRaw(t, srv.Handler(), http.MethodPut, loc+"/sidecar", []byte("<x/>"), map[string]string{"x-api-key": upKey, "Content-Type": "application/xml"}); rr.Code != http.StatusNoContent {
		t.Fatalf("upload key PUT sidecar expected 204, got %d", rr.Code)
	}
	if rr := doUploadRaw(t, srv.Handler(), http.MethodPatch, loc, imgBytes[20:], map[string]string{
		"x-api-key":       upKey,
		"Content-Type":    "application/partial-upload",
		"Upload-Offset":   "20",
		"Upload-Complete": "?1",
	}); rr.Code != http.StatusOK {
		t.Fatalf("upload key PATCH expected 200, got %d %s", rr.Code, rr.Body.String())
	}
}

func TestResumableUploadsPatchChecksumExpiryAndIngestFailure(t *testing.T) {
	srv, store, _, now := newTestEnv(t, nil)
	alice := seedAdmin(t, store, "edge-a@example.com", "Pass1234!")
	bob := seedAdmin(t, store, "edge-b@example.com", "Pass1234!")
	aliceTok := loginUser(t, srv, alice.Email, "Pass1234!")
	bobTok := loginUser(t, srv, bob.Email, "Pass1234!")

	startChunked := func(name string, payload []byte, digest []byte, firstLen int) (string, string, db.UploadSession) {
		t.Helper()
		sum := sha1.Sum(digest)
		rr := doUploadRaw(t, srv.Handler(), http.MethodPost, "/api/uploads", payload[:firstLen], map[string]string{
			"Authorization":       "Bearer " + aliceTok,
			"Content-Type":        "application/octet-stream",
			"Repr-Digest":         "sha=:" + base64.StdEncoding.EncodeToString(sum[:]) + ":",
			"Upload-Complete":     "?0",
			"Upload-Length":       fmt.Sprintf("%d", len(payload)),
			"X-Immich-Asset-Data": defaultAssetDataHeader(name),
		})
		if rr.Code != http.StatusCreated {
			t.Fatalf("POST %s expected 201, got %d: %s", name, rr.Code, rr.Body.String())
		}
		loc := rr.Header().Get("Location")
		id := strings.TrimPrefix(loc, "/api/uploads/")
		sess, err := store.GetUploadSession(context.Background(), id, alice.ID)
		if err != nil {
			t.Fatal(err)
		}
		return loc, id, sess
	}

	// 1. Cross-user PATCH returns 404; PATCH complete with SHA-1 mismatch returns 400 and cleans up temp file + DB row.
	badImg := makeJPEGBytes(t, 200, 140)
	badLoc, badID, badSess := startChunked("bad-sha.jpg", badImg, []byte("wrong-digest-content"), 32)

	bobPatch := doUploadRaw(t, srv.Handler(), http.MethodPatch, badLoc, badImg[32:], map[string]string{
		"Authorization":   "Bearer " + bobTok,
		"Content-Type":    "application/partial-upload",
		"Upload-Offset":   "32",
		"Upload-Complete": "?1",
	})
	if bobPatch.Code != http.StatusNotFound {
		t.Fatalf("cross-user PATCH expected 404, got %d", bobPatch.Code)
	}

	badFin := doUploadRaw(t, srv.Handler(), http.MethodPatch, badLoc, badImg[32:], map[string]string{
		"Authorization":   "Bearer " + aliceTok,
		"Content-Type":    "application/partial-upload",
		"Upload-Offset":   "32",
		"Upload-Complete": "?1",
	})
	if badFin.Code != http.StatusBadRequest {
		t.Fatalf("PATCH checksum mismatch expected 400, got %d: %s", badFin.Code, badFin.Body.String())
	}
	if _, err := os.Stat(badSess.TempPath); !os.IsNotExist(err) {
		t.Fatalf("expected temp file removed after PATCH checksum mismatch")
	}
	if _, err := store.GetUploadSession(context.Background(), badID, alice.ID); err != db.ErrNotFound {
		t.Fatalf("expected session deleted after PATCH checksum mismatch, got err=%v", err)
	}

	// 2. Expired session returns 404 on GET, PATCH, and PUT /sidecar.
	expImg := makeJPEGBytes(t, 210, 140)
	expLoc, _, _ := startChunked("expired.jpg", expImg, expImg, 24)
	*now = now.Add(25 * time.Hour)

	if rr := doUploadRaw(t, srv.Handler(), http.MethodGet, expLoc, nil, map[string]string{
		"Authorization": "Bearer " + aliceTok,
	}); rr.Code != http.StatusNotFound {
		t.Fatalf("expired GET expected 404, got %d", rr.Code)
	}
	if rr := doUploadRaw(t, srv.Handler(), http.MethodPatch, expLoc, expImg[24:], map[string]string{
		"Authorization":   "Bearer " + aliceTok,
		"Content-Type":    "application/partial-upload",
		"Upload-Offset":   "24",
		"Upload-Complete": "?1",
	}); rr.Code != http.StatusNotFound {
		t.Fatalf("expired PATCH expected 404, got %d", rr.Code)
	}
	if rr := doUploadRaw(t, srv.Handler(), http.MethodPut, expLoc+"/sidecar", []byte("<x/>"), map[string]string{
		"Authorization": "Bearer " + aliceTok,
		"Content-Type":  "application/xml",
	}); rr.Code != http.StatusNotFound {
		t.Fatalf("expired PUT sidecar expected 404, got %d", rr.Code)
	}

	// 3. IngestUpload DB failure after renaming temp file must discard session (no zombie row).
	failImg := makeJPEGBytes(t, 220, 140)
	failLoc, failID, failSess := startChunked("ingest-fail.jpg", failImg, failImg, 32)
	if _, err := store.DB().Exec(`CREATE TRIGGER fail_asset_insert BEFORE INSERT ON assets BEGIN SELECT RAISE(ABORT, 'forced insert failure'); END;`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = store.DB().Exec(`DROP TRIGGER IF EXISTS fail_asset_insert`)
	})

	failRR := doUploadRaw(t, srv.Handler(), http.MethodPatch, failLoc, failImg[32:], map[string]string{
		"Authorization":   "Bearer " + aliceTok,
		"Content-Type":    "application/partial-upload",
		"Upload-Offset":   "32",
		"Upload-Complete": "?1",
	})
	if failRR.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when IngestUpload fails, got %d: %s", failRR.Code, failRR.Body.String())
	}
	if _, err := os.Stat(failSess.TempPath); !os.IsNotExist(err) {
		t.Fatalf("expected temp file gone after IngestUpload failure")
	}
	if _, err := store.GetUploadSession(context.Background(), failID, alice.ID); err != db.ErrNotFound {
		t.Fatalf("expected zombie session removed after IngestUpload failure, err=%v", err)
	}
	if rr := doUploadRaw(t, srv.Handler(), http.MethodGet, failLoc, nil, map[string]string{
		"Authorization": "Bearer " + aliceTok,
	}); rr.Code != http.StatusNotFound {
		t.Fatalf("GET after IngestUpload failure expected 404, got %d", rr.Code)
	}
}

func TestResumableUploadsRejectMaxInt64Length(t *testing.T) {
	srv, store, cfg, _ := newTestEnv(t, nil)
	alice := seedAdmin(t, store, "maxint@example.com", "Pass1234!")
	aliceTok := loginUser(t, srv, alice.Email, "Pass1234!")

	imgBytes := makeJPEGBytes(t, 120, 90)
	rr := doUploadRaw(t, srv.Handler(), http.MethodPost, "/api/uploads", imgBytes, map[string]string{
		"Authorization":       "Bearer " + aliceTok,
		"Content-Type":        "application/octet-stream",
		"Repr-Digest":         formatReprDigest(imgBytes),
		"Upload-Length":       "9223372036854775807",
		"X-Immich-Asset-Data": defaultAssetDataHeader("overflow.jpg"),
	})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("POST with Upload-Length=MaxInt64 expected 400, got %d: %s", rr.Code, rr.Body.String())
	}
	if entries, err := os.ReadDir(filepath.Join(cfg.StorageDir, ".tmp", "uploads")); err == nil && len(entries) != 0 {
		t.Fatalf("expected no temp files left behind, found %d", len(entries))
	}

	// Start a normal session without upload-length and verify PATCH rejects MaxInt64.
	startRR := doUploadRaw(t, srv.Handler(), http.MethodPost, "/api/uploads", imgBytes[:16], map[string]string{
		"Authorization":       "Bearer " + aliceTok,
		"Content-Type":        "application/octet-stream",
		"Repr-Digest":         formatReprDigest(imgBytes),
		"Upload-Complete":     "?0",
		"X-Immich-Asset-Data": defaultAssetDataHeader("overflow-patch.jpg"),
	})
	if startRR.Code != http.StatusCreated {
		t.Fatalf("start session expected 201, got %d: %s", startRR.Code, startRR.Body.String())
	}
	loc := startRR.Header().Get("Location")
	patchRR := doUploadRaw(t, srv.Handler(), http.MethodPatch, loc, imgBytes[16:], map[string]string{
		"Authorization":   "Bearer " + aliceTok,
		"Content-Type":    "application/partial-upload",
		"Upload-Offset":   "16",
		"Upload-Complete": "?0",
		"Upload-Length":   "9223372036854775807",
	})
	if patchRR.Code != http.StatusBadRequest {
		t.Fatalf("PATCH with Upload-Length=MaxInt64 expected 400, got %d: %s", patchRR.Code, patchRR.Body.String())
	}
}
