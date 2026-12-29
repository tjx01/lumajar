package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tjx01/lumajar/internal/config"
)

func TestConfigDownloadArchiveMaxBytes(t *testing.T) {
	tmp := t.TempDir()

	// Omitted field defaults to 4 GiB.
	p1 := filepath.Join(tmp, "default.json")
	if err := os.WriteFile(p1, []byte(`{"server_version":"4.0.1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(p1, false)
	if err != nil {
		t.Fatalf("load default config: %v", err)
	}
	if cfg.DownloadArchiveMaxBytes != 4*1024*1024*1024 {
		t.Fatalf("expected default 4 GiB, got %d", cfg.DownloadArchiveMaxBytes)
	}

	// Custom positive value is respected.
	p2 := filepath.Join(tmp, "custom.json")
	if err := os.WriteFile(p2, []byte(`{"server_version":"4.0.1","download_archive_max_bytes":2048}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.Load(p2, false)
	if err != nil {
		t.Fatalf("load custom config: %v", err)
	}
	if cfg.DownloadArchiveMaxBytes != 2048 {
		t.Fatalf("expected 2048, got %d", cfg.DownloadArchiveMaxBytes)
	}

	// Negative value is rejected.
	p3 := filepath.Join(tmp, "bad.json")
	if err := os.WriteFile(p3, []byte(`{"server_version":"4.0.1","download_archive_max_bytes":-1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.Load(p3, false); err == nil {
		t.Fatal("expected error for negative download_archive_max_bytes")
	}
}

func TestDownloadSanitizers(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", "lumajar-archive"},
		{"   ", "lumajar-archive"},
		{"../../etc/passwd", "passwd"},
		{"../Trip:2026.zip", "Trip_2026"},
		{"summer.zip", "summer"},
		{"Summer.ZIP", "Summer"},
		{"a/b\\c:d*e?f\"g<h>i|j\r\nk", "c_d_e_f_g_h_i_jk"},
		{"....", "lumajar-archive"},
	}
	for _, tc := range cases {
		if got := sanitizeArchiveName(tc.in); got != tc.want {
			t.Errorf("sanitizeArchiveName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	used := map[string]struct{}{}
	n1 := uniqueArchiveEntryName("IMG_001.jpg", "id1", used)
	n2 := uniqueArchiveEntryName("IMG_001.jpg", "id2", used)
	n3 := uniqueArchiveEntryName("img_001.JPG", "id3", used)
	n4 := uniqueArchiveEntryName(`C:\dir\sub\bad:name?.png`, "id4", used)
	n5 := uniqueArchiveEntryName("..", "id5", used)
	if n1 != "IMG_001.jpg" || n2 != "IMG_001-2.jpg" || n3 != "img_001-3.JPG" {
		t.Fatalf("unexpected duplicate disambiguation: %q, %q, %q", n1, n2, n3)
	}
	if n4 != "bad_name_.png" {
		t.Fatalf("expected sanitized entry name bad_name_.png, got %q", n4)
	}
	if n5 != "id5" {
		t.Fatalf("expected fallback asset id entry name, got %q", n5)
	}

	if got := formatArchiveDisposition("bad_name.zip"); got != `attachment; filename="bad_name.zip"` {
		t.Fatalf("unexpected ASCII Content-Disposition: %q", got)
	}
	if got := formatArchiveDisposition("旅行相册.zip"); !strings.Contains(got, `attachment; filename="lumajar-archive.zip"`) || !strings.Contains(got, `filename*=UTF-8''`) {
		t.Fatalf("unexpected UTF-8 Content-Disposition: %q", got)
	}
}

func TestDownloadInfoAndArchiveFlow(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, func(cfg *config.Config) {
		// Temporarily allow uploads; we'll cap archive size to test splitting and 413.
		cfg.DownloadArchiveMaxBytes = 10 * 1024 * 1024
	})

	alice := seedAdmin(t, store, "dl-alice@example.com", "AlicePass1!")
	bob := seedAdmin(t, store, "dl-bob@example.com", "BobPass1!")
	aliceTok := loginUser(t, srv, alice.Email, "AlicePass1!")
	bobTok := loginUser(t, srv, bob.Email, "BobPass1!")
	aliceAuth := map[string]string{"Authorization": "Bearer " + aliceTok}
	bobAuth := map[string]string{"Authorization": "Bearer " + bobTok}

	img1 := makeJPEGBytes(t, 400, 300)
	img2 := makeJPEGBytes(t, 420, 300)
	img3 := makeJPEGBytes(t, 440, 300)
	imgTrashed := makeJPEGBytes(t, 200, 200)
	imgBob := makeJPEGBytes(t, 220, 220)

	upload := func(tok, name string, data []byte) string {
		t.Helper()
		rr := uploadMultipart(t, srv.Handler(), tok, name, data, map[string]string{
			"fileCreatedAt":  "2026-12-01T10:00:00Z",
			"fileModifiedAt": "2026-12-01T10:00:00Z",
		}, nil)
		if rr.Code != http.StatusCreated {
			t.Fatalf("upload %s failed: %d %s", name, rr.Code, rr.Body.String())
		}
		return decodeMap(t, rr)["id"].(string)
	}

	// Duplicate filenames (including different case) across Alice's assets.
	id1 := upload(aliceTok, "dup.jpg", img1)
	id2 := upload(aliceTok, "dup.jpg", img2)
	id3 := upload(aliceTok, "DUP.JPG", img3)
	idTrashed := upload(aliceTok, "trashed.jpg", imgTrashed)
	idBob := upload(bobTok, "bob.jpg", imgBob)
	srv.Close()

	// Soft-delete idTrashed so it must be excluded from downloads.
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{
		"ids": []string{idTrashed}, "force": false,
	}, aliceAuth); rr.Code != http.StatusNoContent {
		t.Fatalf("soft delete failed: %d", rr.Code)
	}

	// Create album holding all of Alice's assets (trashed will be ignored by album download).
	createAl := doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{
		"albumName": "Download Album",
		"assetIds":  []string{id1, id2, id3, idTrashed, idBob},
	}, aliceAuth)
	if createAl.Code != http.StatusCreated {
		t.Fatalf("create album failed: %d %s", createAl.Code, createAl.Body.String())
	}
	albumID := decodeMap(t, createAl)["id"].(string)

	// Unauthenticated requests are rejected with 401.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/download/info", "", map[string]any{"assetIds": []string{id1}}, nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated download/info, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/download/archive", "", map[string]any{"assetIds": []string{id1}}, nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated download/archive, got %d", rr.Code)
	}

	// Invalid payloads -> 400.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/download/info", "", map[string]any{}, aliceAuth); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty download/info, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/download/info", "", map[string]any{"assetIds": []string{id1}, "archiveSize": 0}, aliceAuth); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for archiveSize=0, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/download/archive", "", map[string]any{"assetIds": []string{}}, aliceAuth); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty download/archive assetIds, got %d", rr.Code)
	}

	// Bob cannot inspect or download Alice's album or assets.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/download/info", "", map[string]any{"albumId": albumID}, bobAuth); rr.Code != http.StatusNotFound {
		t.Fatalf("Bob download/info on Alice album expected 404, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/download/archive", "", map[string]any{"assetIds": []string{id1}}, bobAuth); rr.Code != http.StatusNotFound {
		t.Fatalf("Bob download/archive on Alice asset expected 404, got %d", rr.Code)
	}

	// download/info by albumId ignores trashed and Bob's assets, and splits by archiveSize.
	singleCap := int64(len(img1) + len(img2) - 1)
	if int64(len(img1)) > singleCap {
		singleCap = int64(len(img1))
	}
	infoRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/download/info", "", map[string]any{
		"albumId":     albumID,
		"archiveSize": singleCap,
	}, aliceAuth)
	if infoRR.Code != http.StatusCreated {
		t.Fatalf("POST /api/download/info expected 201, got %d: %s", infoRR.Code, infoRR.Body.String())
	}
	var infoResp downloadInfoResponse
	if err := json.Unmarshal(infoRR.Body.Bytes(), &infoResp); err != nil {
		t.Fatalf("decode download info: %v", err)
	}
	wantTotal := int64(len(img1) + len(img2) + len(img3))
	if infoResp.TotalSize != wantTotal {
		t.Fatalf("expected totalSize=%d, got %d", wantTotal, infoResp.TotalSize)
	}
	if len(infoResp.Archives) < 2 {
		t.Fatalf("expected split archives (>=2), got %+v", infoResp.Archives)
	}

	// download/archive streams uncompressed ZIP (zip.Store) with safe Content-Disposition and duplicate disambiguation.
	archRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/download/archive", "", map[string]any{
		"assetIds":    []string{id1, id2, id3, idTrashed, idBob},
		"archiveName": "../Trip:2026.zip",
	}, aliceAuth)
	if archRR.Code != http.StatusOK {
		t.Fatalf("POST /api/download/archive expected 200, got %d: %s", archRR.Code, archRR.Body.String())
	}
	if ct := archRR.Header().Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("unexpected Content-Type %q", ct)
	}
	cd := archRR.Header().Get("Content-Disposition")
	if !strings.HasPrefix(cd, `attachment; filename="`) || !strings.HasSuffix(cd, `.zip"`) || strings.Contains(cd, ".zip.zip") || strings.Contains(cd, "..") {
		t.Fatalf("unsafe or unexpected Content-Disposition %q", cd)
	}

	zr, err := zip.NewReader(bytes.NewReader(archRR.Body.Bytes()), int64(archRR.Body.Len()))
	if err != nil {
		t.Fatalf("open returned zip: %v", err)
	}
	if len(zr.File) != 3 {
		t.Fatalf("expected 3 entries in zip (excluding trashed & Bob's), got %d", len(zr.File))
	}
	wantBytes := map[string][]byte{
		"dup.jpg":   img1,
		"dup-2.jpg": img2,
		"DUP-3.JPG": img3,
	}
	for _, zf := range zr.File {
		if zf.Method != zip.Store {
			t.Errorf("entry %s expected zip.Store (%d), got method %d", zf.Name, zip.Store, zf.Method)
		}
		want, ok := wantBytes[zf.Name]
		if !ok {
			t.Errorf("unexpected zip entry %q", zf.Name)
			continue
		}
		rc, err := zf.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", zf.Name, err)
		}
		got, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read zip entry %s: %v", zf.Name, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("zip entry %s bytes mismatch (got %d, want %d)", zf.Name, len(got), len(want))
		}
		delete(wantBytes, zf.Name)
	}
	if len(wantBytes) > 0 {
		t.Fatalf("missing zip entries: %v", wantBytes)
	}

	// Enforce server-side download_archive_max_bytes (returns 413 when exceeded).
	maxSingle := int64(len(img1))
	if int64(len(img2)) > maxSingle {
		maxSingle = int64(len(img2))
	}
	srv.cfg.DownloadArchiveMaxBytes = maxSingle
	cappedInfoRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/download/info", "", map[string]any{
		"assetIds":    []string{id1, id2},
		"archiveSize": 100 * 1024 * 1024, // larger than server cap; server cap must win.
	}, aliceAuth)
	if cappedInfoRR.Code != http.StatusCreated {
		t.Fatalf("capped download/info expected 201, got %d: %s", cappedInfoRR.Code, cappedInfoRR.Body.String())
	}
	var cappedResp downloadInfoResponse
	if err := json.Unmarshal(cappedInfoRR.Body.Bytes(), &cappedResp); err != nil {
		t.Fatalf("decode capped download info: %v", err)
	}
	if len(cappedResp.Archives) != 2 {
		t.Fatalf("expected server cap to split 2 assets into 2 archives, got %+v", cappedResp.Archives)
	}

	// Single asset exceeding requested archiveSize (but <= server maxBytes) is allowed as a solo archive.
	soloInfoRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/download/info", "", map[string]any{
		"assetIds":    []string{id1},
		"archiveSize": len(img1) - 1,
	}, aliceAuth)
	if soloInfoRR.Code != http.StatusCreated {
		t.Fatalf("solo oversize-for-archiveSize download/info expected 201, got %d: %s", soloInfoRR.Code, soloInfoRR.Body.String())
	}
	var soloResp downloadInfoResponse
	if err := json.Unmarshal(soloInfoRR.Body.Bytes(), &soloResp); err != nil {
		t.Fatalf("decode solo download info: %v", err)
	}
	if len(soloResp.Archives) != 1 || len(soloResp.Archives[0].AssetIDs) != 1 || soloResp.Archives[0].AssetIDs[0] != id1 {
		t.Fatalf("expected single solo archive containing %s, got %+v", id1, soloResp.Archives)
	}

	overRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/download/archive", "", map[string]any{
		"assetIds": []string{id1, id2},
	}, aliceAuth)
	if overRR.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 when archive exceeds download_archive_max_bytes, got %d: %s", overRR.Code, overRR.Body.String())
	}

	// Single asset exceeding server download_archive_max_bytes returns 413 from download/info too.
	srv.cfg.DownloadArchiveMaxBytes = int64(len(img1)) - 1
	singleOverInfoRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/download/info", "", map[string]any{
		"assetIds": []string{id1},
	}, aliceAuth)
	if singleOverInfoRR.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 when single asset exceeds download_archive_max_bytes, got %d: %s", singleOverInfoRR.Code, singleOverInfoRR.Body.String())
	}
}

type failOnWriteRW struct {
	header http.Header
	status int
	buf    bytes.Buffer
	writes int
	failAt int
	failed bool
}

func (w *failOnWriteRW) Header() http.Header { return w.header }
func (w *failOnWriteRW) WriteHeader(code int) {
	w.status = code
}
func (w *failOnWriteRW) Write(p []byte) (int, error) {
	w.writes++
	if w.writes == w.failAt {
		w.failed = true
		return 0, errors.New("simulated stream write failure")
	}
	return w.buf.Write(p)
}

func TestDownloadArchiveAbortsOnEntryError(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	alice := seedAdmin(t, store, "abort@example.com", "AlicePass1!")
	tok := loginUser(t, srv, alice.Email, "AlicePass1!")

	// Ensure each entry exceeds archive/zip's 4 KiB bufio buffer so multiple writes occur.
	pad := bytes.Repeat([]byte{0x11}, 8192)
	img1 := append(makeJPEGBytes(t, 200, 150), pad...)
	img2 := append(makeJPEGBytes(t, 220, 150), pad...)
	upload := func(name string, data []byte) string {
		t.Helper()
		rr := uploadMultipart(t, srv.Handler(), tok, name, data, map[string]string{
			"fileCreatedAt":  "2026-12-01T10:00:00Z",
			"fileModifiedAt": "2026-12-01T10:00:00Z",
		}, nil)
		if rr.Code != http.StatusCreated {
			t.Fatalf("upload %s failed: %d %s", name, rr.Code, rr.Body.String())
		}
		return decodeMap(t, rr)["id"].(string)
	}
	id1 := upload("one.jpg", img1)
	id2 := upload("two.jpg", img2)
	srv.Close()

	body, err := json.Marshal(map[string]any{"assetIds": []string{id1, id2}})
	if err != nil {
		t.Fatal(err)
	}
	probe := &failOnWriteRW{header: make(http.Header), failAt: -1}
	probeReq := httptest.NewRequest(http.MethodPost, "/api/download/archive", bytes.NewReader(body))
	probeReq.Header.Set("Authorization", "Bearer "+tok)
	probeReq.Header.Set("Content-Type", "application/json")
	srv.Handler().ServeHTTP(probe, probeReq)
	if probe.writes < 3 {
		t.Fatalf("expected >=3 writes for 2-file archive, got %d", probe.writes)
	}

	// Fail midway through streaming (after entry 1 has started) and verify abort without EOCD.
	failRW := &failOnWriteRW{header: make(http.Header), failAt: probe.writes / 2}
	if failRW.failAt < 2 {
		failRW.failAt = 2
	}
	req := httptest.NewRequest(http.MethodPost, "/api/download/archive", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")

	var recovered any
	func() {
		defer func() {
			recovered = recover()
		}()
		srv.Handler().ServeHTTP(failRW, req)
	}()

	if !failRW.failed {
		t.Fatal("expected simulated write failure to trigger")
	}
	if recovered != http.ErrAbortHandler {
		t.Fatalf("expected panic(http.ErrAbortHandler), got %v", recovered)
	}
	if bytes.Contains(failRW.buf.Bytes(), []byte("PK\x05\x06")) {
		t.Fatal("response must not contain ZIP EOCD central directory after write error")
	}
	if _, err := zip.NewReader(bytes.NewReader(failRW.buf.Bytes()), int64(failRW.buf.Len())); err == nil {
		t.Fatal("expected aborted response body to be rejected as an incomplete ZIP")
	}
}
