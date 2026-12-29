package server

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tjx01/lumajar/internal/db"
)

func TestSyncSequenceMigrationInheritsExistingMax(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "migrate.db")
	store, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	user := seedAdmin(t, store, "mig@example.com", "Pass1234!")

	// Simulate an upgraded database where assets already hold a high sync_seq.
	if _, err := store.DB().Exec(`
		INSERT INTO assets (
			id, owner_id, type, original_path, original_file_name, checksum,
			file_created_at, file_modified_at, local_date_time, visibility,
			sync_seq, created_at, updated_at
		) VALUES (
			'11111111-1111-4111-8111-111111111111', ?, 'IMAGE', '2026/01/a.jpg', 'a.jpg', X'010203',
			'2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 'timeline',
			42, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'
		)
	`, user.ID); err != nil {
		t.Fatalf("seed legacy asset: %v", err)
	}

	// Re-run Migrate (idempotent upgrade path).
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("re-run Migrate: %v", err)
	}
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("third Migrate: %v", err)
	}

	album, err := store.CreateAlbum(context.Background(), user.ID, "Trip", "", []string{"11111111-1111-4111-8111-111111111111"})
	if err != nil {
		t.Fatalf("create album after migration: %v", err)
	}
	if album.SyncSeq != 43 {
		t.Fatalf("expected album sync_seq=43 inherited from max 42, got %d", album.SyncSeq)
	}

	var memberSeq int64
	if err := store.DB().QueryRow(`SELECT sync_seq FROM album_assets WHERE album_id = ?`, album.ID).Scan(&memberSeq); err != nil {
		t.Fatalf("query album_asset sync_seq: %v", err)
	}
	if memberSeq != 44 {
		t.Fatalf("expected album_asset sync_seq=44, got %d", memberSeq)
	}
	_ = store.Close()
}

func TestAlbumsCRUDMembersTimelineTrashAndSyncV2(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)

	alice := seedAdmin(t, store, "alice@example.com", "AlicePass1!")
	bob := seedAdmin(t, store, "bob@example.com", "BobPass1!")
	aliceTok := loginUser(t, srv, "alice@example.com", "AlicePass1!")
	bobTok := loginUser(t, srv, "bob@example.com", "BobPass1!")
	aliceAuth := map[string]string{"Authorization": "Bearer " + aliceTok}
	bobAuth := map[string]string{"Authorization": "Bearer " + bobTok}

	// Upload two timeline photos (one archived) for Alice and one for Bob.
	upA1 := uploadMultipart(t, srv.Handler(), aliceTok, "a1.jpg", makeJPEGBytes(t, 400, 300), map[string]string{
		"fileCreatedAt":  "2026-10-01T10:00:00Z",
		"fileModifiedAt": "2026-10-01T10:00:00Z",
	}, nil)
	if upA1.Code != http.StatusCreated {
		t.Fatalf("upload a1 failed: %d %s", upA1.Code, upA1.Body.String())
	}
	a1 := decodeMap(t, upA1)["id"].(string)

	upA2 := uploadMultipart(t, srv.Handler(), aliceTok, "a2.png", makePNGBytes(t, 300, 300), map[string]string{
		"fileCreatedAt":  "2026-11-05T10:00:00Z",
		"fileModifiedAt": "2026-11-05T10:00:00Z",
		"visibility":     "archive",
	}, nil)
	if upA2.Code != http.StatusCreated {
		t.Fatalf("upload a2 failed: %d %s", upA2.Code, upA2.Body.String())
	}
	a2 := decodeMap(t, upA2)["id"].(string)

	upBob := uploadMultipart(t, srv.Handler(), bobTok, "b1.jpg", makeJPEGBytes(t, 200, 200), map[string]string{
		"fileCreatedAt":  "2026-11-06T10:00:00Z",
		"fileModifiedAt": "2026-11-06T10:00:00Z",
	}, nil)
	if upBob.Code != http.StatusCreated {
		t.Fatalf("upload b1 failed: %d %s", upBob.Code, upBob.Body.String())
	}
	b1 := decodeMap(t, upBob)["id"].(string)
	srv.Close()

	// Validation: empty albumName -> 400.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{"albumName": "   "}, aliceAuth); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty albumName, got %d", rr.Code)
	}

	// Create album with initial asset a1 (description omitted -> null in response, "" in SyncAlbumV3).
	createRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{
		"albumName": "Autumn Trip",
		"assetIds":  []string{a1, b1}, // b1 belongs to Bob and must be ignored.
	}, aliceAuth)
	if createRR.Code != http.StatusCreated {
		t.Fatalf("POST /api/albums expected 201, got %d: %s", createRR.Code, createRR.Body.String())
	}
	album := decodeMap(t, createRR)
	albumID := album["id"].(string)
	if _, hasAssets := album["assets"]; hasAssets {
		t.Fatalf("AlbumResponseDto must not contain assets array")
	}
	if album["description"] != nil {
		t.Fatalf("expected null description in AlbumResponseDto, got %#v", album["description"])
	}
	if album["assetCount"] != float64(1) {
		t.Fatalf("expected assetCount=1 (ignoring Bob's asset), got %v", album["assetCount"])
	}
	if album["albumThumbnailAssetId"] != a1 {
		t.Fatalf("expected fallback thumbnail=%s, got %v", a1, album["albumThumbnailAssetId"])
	}
	users := album["albumUsers"].([]any)
	if len(users) != 1 || users[0].(map[string]any)["role"] != "owner" || users[0].(map[string]any)["user"].(map[string]any)["id"] != alice.ID {
		t.Fatalf("expected owner albumUsers entry, got %#v", users)
	}

	// Add a2 (archived), duplicate a1, Bob's b1, and missing UUID.
	addRR := doJSON(t, srv.Handler(), http.MethodPut, "/api/albums/"+albumID+"/assets", "", map[string]any{
		"ids": []string{a2, a1, b1, "99999999-9999-4999-8999-999999999999"},
	}, aliceAuth)
	if addRR.Code != http.StatusOK {
		t.Fatalf("PUT /api/albums/{id}/assets expected 200, got %d: %s", addRR.Code, addRR.Body.String())
	}
	var addRes []bulkIDResponseItem
	if err := json.Unmarshal(addRR.Body.Bytes(), &addRes); err != nil {
		t.Fatalf("decode add response: %v", err)
	}
	if len(addRes) != 4 ||
		!addRes[0].Success ||
		addRes[1].Success || addRes[1].Error != "duplicate" ||
		addRes[2].Success || addRes[2].Error != "no_permission" ||
		addRes[3].Success || addRes[3].Error != "not_found" {
		t.Fatalf("unexpected bulk add results: %+v", addRes)
	}

	// GET /api/albums with assetId and name filters.
	listRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/albums?assetId="+a2+"&name=autumn", "", nil, aliceAuth)
	if listRR.Code != http.StatusOK {
		t.Fatalf("GET /api/albums failed: %d %s", listRR.Code, listRR.Body.String())
	}
	var list []map[string]any
	if err := json.Unmarshal(listRR.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode albums list: %v", err)
	}
	if len(list) != 1 || list[0]["id"] != albumID || list[0]["assetCount"] != float64(2) || list[0]["albumThumbnailAssetId"] != a2 {
		t.Fatalf("unexpected filtered albums list: %+v", list)
	}

	// Timeline queries with albumId include archived a2!
	bucketsRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/buckets?albumId="+albumID, "", nil, aliceAuth)
	if bucketsRR.Code != http.StatusOK {
		t.Fatalf("timeline buckets by albumId failed: %d %s", bucketsRR.Code, bucketsRR.Body.String())
	}
	var buckets []map[string]any
	if err := json.Unmarshal(bucketsRR.Body.Bytes(), &buckets); err != nil {
		t.Fatalf("decode album buckets: %v", err)
	}
	if len(buckets) != 2 {
		t.Fatalf("expected 2 month buckets (Oct & Nov including archived a2), got %+v", buckets)
	}
	novBucket := doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/bucket?albumId="+albumID+"&timeBucket=2026-11-01", "", nil, aliceAuth)
	if novBucket.Code != http.StatusOK || !strings.Contains(novBucket.Body.String(), a2) {
		t.Fatalf("expected archived a2 in album November bucket, got %d %s", novBucket.Code, novBucket.Body.String())
	}

	// User isolation: Bob cannot access or query Alice's album.
	for _, tc := range [][2]string{
		{http.MethodGet, "/api/albums/" + albumID},
		{http.MethodDelete, "/api/albums/" + albumID},
		{http.MethodGet, "/api/timeline/buckets?albumId=" + albumID},
		{http.MethodGet, "/api/timeline/bucket?albumId=" + albumID + "&timeBucket=2026-11-01"},
	} {
		if rr := doJSON(t, srv.Handler(), tc[0], tc[1], "", nil, bobAuth); rr.Code != http.StatusNotFound {
			t.Errorf("Bob %s %s expected 404, got %d", tc[0], tc[1], rr.Code)
		}
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/albums", "", nil, bobAuth); rr.Code != http.StatusOK || strings.TrimSpace(rr.Body.String()) != "[]" {
		t.Fatalf("Bob GET /api/albums expected [], got %d %s", rr.Code, rr.Body.String())
	}

	// PATCH album: reject thumbnail not in album, accept valid thumbnail a1.
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/albums/"+albumID, "", map[string]any{
		"albumThumbnailAssetId": b1,
	}, aliceAuth); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid thumbnail, got %d", rr.Code)
	}
	patchRR := doJSON(t, srv.Handler(), http.MethodPatch, "/api/albums/"+albumID, "", map[string]any{
		"albumName":             "Autumn 2026",
		"description":           "Kyoto photos",
		"albumThumbnailAssetId": a1,
		"order":                 "asc",
		"isPinned":              true,
	}, aliceAuth)
	if patchRR.Code != http.StatusOK {
		t.Fatalf("PATCH album failed: %d %s", patchRR.Code, patchRR.Body.String())
	}
	patched := decodeMap(t, patchRR)
	if patched["albumName"] != "Autumn 2026" || patched["description"] != "Kyoto photos" ||
		patched["albumThumbnailAssetId"] != a1 || patched["order"] != "asc" || patched["isPinned"] != true {
		t.Fatalf("unexpected patched album: %+v", patched)
	}

	// Soft delete a1 -> hidden from album count and timeline, cover falls back to a2!
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{a1}, "force": false}, aliceAuth); rr.Code != http.StatusNoContent {
		t.Fatalf("soft delete a1 failed: %d", rr.Code)
	}
	afterTrash := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/albums/"+albumID, "", nil, aliceAuth))
	if afterTrash["assetCount"] != float64(1) || afterTrash["albumThumbnailAssetId"] != a2 {
		t.Fatalf("expected assetCount=1 and fallback cover=a2 while a1 trashed, got %+v", afterTrash)
	}

	// Restore a1 -> reappears in album and explicit cover a1 resumes!
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/trash/restore/assets", "", map[string]any{"ids": []string{a1}}, aliceAuth); rr.Code != http.StatusOK {
		t.Fatalf("restore a1 failed: %d", rr.Code)
	}
	afterRestore := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/albums/"+albumID, "", nil, aliceAuth))
	if afterRestore["assetCount"] != float64(2) || afterRestore["albumThumbnailAssetId"] != a1 {
		t.Fatalf("expected assetCount=2 and cover=a1 after restore, got %+v", afterRestore)
	}

	// Initial Sync v2 for AlbumsV3, AlbumUsersV1, AlbumToAssetsV1.
	syncTypes := []string{"AlbumsV3", "AlbumUsersV1", "AlbumToAssetsV1"}
	events := parseJSONLStream(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"types": syncTypes,
	}, aliceAuth).Body.Bytes())
	var sawAlbum, sawUser, sawM1, sawM2 bool
	for _, ev := range events {
		switch ev.Type {
		case "AlbumV3":
			assertKeys(t, "SyncAlbumV3", ev.Data, "createdAt", "description", "id", "isActivityEnabled", "isPinned", "name", "order", "thumbnailAssetId", "updatedAt")
			if ev.Data["id"] == albumID && ev.Data["name"] == "Autumn 2026" && ev.Data["description"] == "Kyoto photos" {
				sawAlbum = true
			}
		case "AlbumUserV1":
			if ev.Data["albumId"] == albumID && ev.Data["userId"] == alice.ID && ev.Data["role"] == "owner" {
				sawUser = true
			}
		case "AlbumToAssetV1":
			if ev.Data["albumId"] == albumID && ev.Data["assetId"] == a1 {
				sawM1 = true
			}
			if ev.Data["albumId"] == albumID && ev.Data["assetId"] == a2 {
				sawM2 = true
			}
		}
	}
	if !sawAlbum || !sawUser || !sawM1 || !sawM2 {
		t.Fatalf("missing initial album sync events: album=%v user=%v m1=%v m2=%v events=%+v", sawAlbum, sawUser, sawM1, sawM2, events)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": batchLastAcksByType(events)}, aliceAuth); rr.Code != http.StatusNoContent {
		t.Fatalf("ack initial album sync failed: %d", rr.Code)
	}

	// Permanent delete a1 -> emits AlbumToAssetDeleteV1 AND clears explicit album thumbnail (re-emits AlbumV3 with thumbnailAssetId=null).
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{a1}, "force": true}, aliceAuth); rr.Code != http.StatusNoContent {
		t.Fatalf("force delete a1 failed: %d", rr.Code)
	}
	purgeEvents := parseJSONLStream(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"types": syncTypes,
	}, aliceAuth).Body.Bytes())
	var sawPurgeMemberDel, sawAlbumThumbCleared bool
	for _, ev := range purgeEvents {
		if ev.Type == "AlbumToAssetDeleteV1" && ev.Data["albumId"] == albumID && ev.Data["assetId"] == a1 {
			sawPurgeMemberDel = true
		}
		if ev.Type == "AlbumV3" && ev.Data["id"] == albumID && ev.Data["thumbnailAssetId"] == nil {
			sawAlbumThumbCleared = true
		}
	}
	if !sawPurgeMemberDel || !sawAlbumThumbCleared {
		t.Fatalf("expected AlbumToAssetDeleteV1 and cleared thumbnail AlbumV3 after purging a1: memDel=%v thumbCleared=%v events=%+v", sawPurgeMemberDel, sawAlbumThumbCleared, purgeEvents)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": batchLastAcksByType(purgeEvents)}, aliceAuth); rr.Code != http.StatusNoContent {
		t.Fatalf("ack purge album sync failed: %d", rr.Code)
	}

	// Delete album -> 204, emits AlbumDeleteV1, AlbumUserDeleteV1, AlbumToAssetDeleteV1 (for a2), and preserves asset a2!
	delRR := doJSON(t, srv.Handler(), http.MethodDelete, "/api/albums/"+albumID, "", nil, aliceAuth)
	if delRR.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/albums/{id} expected 204, got %d", delRR.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+a2, "", nil, aliceAuth); rr.Code != http.StatusOK {
		t.Fatalf("deleting album must preserve underlying asset a2, got %d", rr.Code)
	}

	delEvents := parseJSONLStream(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"types": syncTypes,
	}, aliceAuth).Body.Bytes())
	var sawAlbumDel, sawUserDel, sawA2Del bool
	for _, ev := range delEvents {
		switch ev.Type {
		case "AlbumDeleteV1":
			if ev.Data["albumId"] == albumID {
				sawAlbumDel = true
			}
		case "AlbumUserDeleteV1":
			if ev.Data["albumId"] == albumID && ev.Data["userId"] == alice.ID {
				sawUserDel = true
			}
		case "AlbumToAssetDeleteV1":
			if ev.Data["albumId"] == albumID && ev.Data["assetId"] == a2 {
				sawA2Del = true
			}
		}
	}
	if !sawAlbumDel || !sawUserDel || !sawA2Del {
		t.Fatalf("expected delete sync events for album, user, and a2: albumDel=%v userDel=%v a2Del=%v events=%+v", sawAlbumDel, sawUserDel, sawA2Del, delEvents)
	}

	// Verify SyncAlbumV3.description is non-null string even when album description is cleared to null via PATCH.
	nullDescRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{
		"albumName":   "Empty Desc",
		"description": nil,
	}, aliceAuth)
	if nullDescRR.Code != http.StatusCreated {
		t.Fatalf("create empty desc album failed: %d", nullDescRR.Code)
	}
	nullDescID := decodeMap(t, nullDescRR)["id"].(string)
	nullDescEvents := parseJSONLStream(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"types": []string{"AlbumsV3"},
	}, aliceAuth).Body.Bytes())
	for _, ev := range nullDescEvents {
		if ev.Type == "AlbumV3" && ev.Data["id"] == nullDescID {
			if desc, ok := ev.Data["description"].(string); !ok || desc != "" {
				t.Fatalf("SyncAlbumV3.description must be non-null string \"\", got %T (%#v)", ev.Data["description"], ev.Data["description"])
			}
		}
	}

	// Verify unused var guard.
	_ = bob
}
