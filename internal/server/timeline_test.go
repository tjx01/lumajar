package server

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/syncv2"
)

func insertTestAsset(t *testing.T, store *db.Store, ownerID, assetType, localDT string, width, height *int, duration *string, fav bool, visibility string, deleted bool, checksumByte byte) db.Asset {
	t.Helper()
	sum := make([]byte, 20)
	sum[0] = checksumByte
	a, _, err := store.CreateAsset(context.Background(), db.Asset{
		OwnerID:          ownerID,
		Type:             assetType,
		OriginalPath:     "2026/01/test_" + string('a'+checksumByte%26) + ".jpg",
		OriginalFileName: "test.jpg",
		Checksum:         sum,
		FileCreatedAt:    localDT,
		FileModifiedAt:   localDT,
		LocalDateTime:    localDT,
		Width:            width,
		Height:           height,
		Duration:         duration,
		IsFavorite:       fav,
		Visibility:       visibility,
	}, db.AssetExif{})
	if err != nil {
		t.Fatalf("insert test asset: %v", err)
	}
	if deleted {
		if _, err := store.DeleteAssets(context.Background(), ownerID, []string{a.ID}, false); err != nil {
			t.Fatalf("soft-delete test asset: %v", err)
		}
	}
	return a
}

func intPtr(v int) *int       { return &v }
func strPtr(v string) *string { return &v }

func TestTimelineIndexAndAuth(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)

	// Index exists and Migrate is idempotent.
	var idxName string
	if err := store.DB().QueryRow(`SELECT name FROM sqlite_master WHERE type='index' AND name='idx_assets_owner_timeline'`).Scan(&idxName); err != nil {
		t.Fatalf("missing idx_assets_owner_timeline: %v", err)
	}
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("re-run Migrate failed: %v", err)
	}

	// All 8 P1 endpoints require auth.
	endpoints := [][2]string{
		{http.MethodGet, "/api/timeline/buckets"},
		{http.MethodGet, "/api/timeline/bucket?timeBucket=2026-01-01"},
		{http.MethodGet, "/api/assets/statistics"},
		{http.MethodPatch, "/api/assets"},
		{http.MethodPatch, "/api/assets/00000000-0000-4000-8000-000000000001"},
		{http.MethodGet, "/api/server/version-check"},
		{http.MethodGet, "/api/server/license"},
		{http.MethodGet, "/api/users/me/license"},
	}
	for _, ep := range endpoints {
		rr := doJSON(t, srv.Handler(), ep[0], ep[1], "127.0.0.1:1234", nil, nil)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without auth: expected 401, got %d", ep[0], ep[1], rr.Code)
		}
	}
}

func TestVersionCheckAndLicenseStubs(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "stub@example.com", "Pass1234!")
	tok := loginUser(t, srv, "stub@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	vcRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/server/version-check", "", nil, auth)
	if vcRR.Code != http.StatusOK {
		t.Fatalf("version-check expected 200, got %d: %s", vcRR.Code, vcRR.Body.String())
	}
	vc := decodeMap(t, vcRR)
	assertKeys(t, "VersionCheckStateResponseDto", vc, "checkedAt", "releaseVersion")
	if vc["checkedAt"] != nil || vc["releaseVersion"] != nil {
		t.Fatalf("expected nulls for version-check, got %v", vc)
	}

	for _, p := range []string{"/api/server/license", "/api/users/me/license"} {
		rr := doJSON(t, srv.Handler(), http.MethodGet, p, "", nil, auth)
		if rr.Code != http.StatusNotFound {
			t.Errorf("%s expected 404, got %d", p, rr.Code)
		}
	}
}

func TestTimelineBucketsAndBucketContracts(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	alice := seedAdmin(t, store, "alice@example.com", "Pass1234!")
	bob := seedAdmin(t, store, "bob@example.com", "Pass1234!")
	aliceTok := loginUser(t, srv, "alice@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + aliceTok}

	// Empty buckets and empty bucket serialize as arrays, not null.
	emptyBuckets := doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/buckets", "", nil, auth)
	if emptyBuckets.Code != http.StatusOK || strings.TrimSpace(emptyBuckets.Body.String()) != "[]" {
		t.Fatalf("expected empty buckets [], got %d %q", emptyBuckets.Code, emptyBuckets.Body.String())
	}
	emptyBucket := doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/bucket?timeBucket=2026-01-01", "", nil, auth)
	if emptyBucket.Code != http.StatusOK {
		t.Fatalf("expected 200 for empty bucket, got %d", emptyBucket.Code)
	}
	emptyCols := decodeMap(t, emptyBucket)
	for _, key := range []string{
		"id", "isImage", "isFavorite", "isTrashed", "fileCreatedAt", "createdAt",
		"localOffsetHours", "ownerId", "ratio", "duration", "thumbhash",
		"livePhotoVideoId", "projectionType", "visibility",
	} {
		arr, ok := emptyCols[key].([]any)
		if !ok || len(arr) != 0 {
			t.Errorf("empty bucket key %q expected [], got %T %v", key, emptyCols[key], emptyCols[key])
		}
	}

	// Seed diverse assets for Alice and one for Bob.
	aDec := insertTestAsset(t, store, alice.ID, "IMAGE", "2025-12-31T23:30:00Z", intPtr(1600), intPtr(800), nil, false, "timeline", false, 1)
	aJanFav := insertTestAsset(t, store, alice.ID, "IMAGE", "2026-01-10T09:00:00+08:00", nil, nil, nil, true, "timeline", false, 2)
	aJanVid := insertTestAsset(t, store, alice.ID, "VIDEO", "2026-01-20T12:00:00+05:30", intPtr(0), intPtr(1080), strPtr("4500"), false, "timeline", false, 3)
	_ = insertTestAsset(t, store, alice.ID, "IMAGE", "2026-01-21T12:00:00Z", intPtr(800), intPtr(0), nil, false, "archive", false, 4)
	_ = insertTestAsset(t, store, alice.ID, "IMAGE", "2026-01-22T12:00:00Z", intPtr(800), intPtr(600), nil, true, "timeline", true, 5) // soft-deleted
	_ = insertTestAsset(t, store, bob.ID, "IMAGE", "2026-01-25T12:00:00Z", intPtr(800), intPtr(600), nil, true, "timeline", false, 6)  // other user

	// Default buckets (desc, visibility=timeline, non-deleted).
	rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/buckets", "", nil, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("buckets failed: %d %s", rr.Code, rr.Body.String())
	}
	var buckets []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &buckets); err != nil {
		t.Fatal(err)
	}
	if len(buckets) != 2 ||
		buckets[0]["timeBucket"] != "2026-01-01" || buckets[0]["count"] != float64(2) ||
		buckets[1]["timeBucket"] != "2025-12-01" || buckets[1]["count"] != float64(1) {
		t.Fatalf("unexpected default buckets: %v", buckets)
	}

	// order=asc
	ascRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/buckets?order=asc", "", nil, auth)
	var ascBuckets []map[string]any
	if err := json.Unmarshal(ascRR.Body.Bytes(), &ascBuckets); err != nil {
		t.Fatal(err)
	}
	if len(ascBuckets) != 2 || ascBuckets[0]["timeBucket"] != "2025-12-01" {
		t.Fatalf("unexpected asc buckets: %v", ascBuckets)
	}

	// isFavorite=true
	favRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/buckets?isFavorite=true", "", nil, auth)
	var favBuckets []map[string]any
	if err := json.Unmarshal(favRR.Body.Bytes(), &favBuckets); err != nil {
		t.Fatal(err)
	}
	if len(favBuckets) != 1 || favBuckets[0]["timeBucket"] != "2026-01-01" || favBuckets[0]["count"] != float64(1) {
		t.Fatalf("unexpected favorite buckets: %v", favBuckets)
	}

	// visibility=archive
	archRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/buckets?visibility=archive", "", nil, auth)
	var archBuckets []map[string]any
	if err := json.Unmarshal(archRR.Body.Bytes(), &archBuckets); err != nil {
		t.Fatal(err)
	}
	if len(archBuckets) != 1 || archBuckets[0]["timeBucket"] != "2026-01-01" || archBuckets[0]["count"] != float64(1) {
		t.Fatalf("unexpected archive buckets: %v", archBuckets)
	}

	// Invalid query params -> 400.
	for _, q := range []string{
		"/api/timeline/buckets?visibility=invalid",
		"/api/timeline/buckets?isFavorite=maybe",
		"/api/timeline/buckets?order=random",
		"/api/timeline/bucket",
		"/api/timeline/bucket?timeBucket=bad",
		"/api/timeline/bucket?timeBucket=2026",
		"/api/timeline/bucket?timeBucket=2026-13-01",
		"/api/timeline/bucket?timeBucket=2026-00-01",
	} {
		bad := doJSON(t, srv.Handler(), http.MethodGet, q, "", nil, auth)
		if bad.Code != http.StatusBadRequest {
			t.Errorf("GET %s expected 400, got %d: %s", q, bad.Code, bad.Body.String())
		}
	}

	// December rollover check: 2025-12 must include 2025-12-31 and NOT 2026-01.
	decRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/bucket?timeBucket=2025-12-01T00:00:00.000Z", "", nil, auth)
	if decRR.Code != http.StatusOK {
		t.Fatalf("dec bucket failed: %d %s", decRR.Code, decRR.Body.String())
	}
	dec := decodeMap(t, decRR)
	decIDs := dec["id"].([]any)
	if len(decIDs) != 1 || decIDs[0] != aDec.ID {
		t.Fatalf("expected only %s in 2025-12, got %v", aDec.ID, decIDs)
	}
	if ratio := dec["ratio"].([]any)[0].(float64); math.Abs(ratio-2.0) > 1e-9 {
		t.Fatalf("expected ratio 2.0, got %v", ratio)
	}

	// January bucket: verify all 14 required columns, equal lengths, ratio fallback 1.0, duration ms/null, localOffsetHours.
	janRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/bucket?timeBucket=2026-01-01", "", nil, auth)
	if janRR.Code != http.StatusOK {
		t.Fatalf("jan bucket failed: %d %s", janRR.Code, janRR.Body.String())
	}
	jan := decodeMap(t, janRR)
	requiredCols := []string{
		"id", "isImage", "isFavorite", "isTrashed", "fileCreatedAt", "createdAt",
		"localOffsetHours", "ownerId", "ratio", "duration", "thumbhash",
		"livePhotoVideoId", "projectionType", "visibility",
	}
	for _, col := range requiredCols {
		arr, ok := jan[col].([]any)
		if !ok {
			t.Fatalf("missing/non-array column %q: %T", col, jan[col])
		}
		if len(arr) != 2 {
			t.Fatalf("column %q length expected 2, got %d", col, len(arr))
		}
	}
	// desc order: aJanVid (2026-01-20) first, aJanFav (2026-01-10) second.
	if jan["id"].([]any)[0] != aJanVid.ID || jan["id"].([]any)[1] != aJanFav.ID {
		t.Fatalf("unexpected order in jan bucket: %v", jan["id"])
	}
	if jan["isImage"].([]any)[0] != false || jan["isImage"].([]any)[1] != true {
		t.Fatalf("unexpected isImage: %v", jan["isImage"])
	}
	if jan["isFavorite"].([]any)[0] != false || jan["isFavorite"].([]any)[1] != true {
		t.Fatalf("unexpected isFavorite: %v", jan["isFavorite"])
	}
	if jan["isTrashed"].([]any)[0] != false || jan["isTrashed"].([]any)[1] != false {
		t.Fatalf("unexpected isTrashed: %v", jan["isTrashed"])
	}
	if jan["ratio"].([]any)[0] != float64(1) || jan["ratio"].([]any)[1] != float64(1) {
		t.Fatalf("expected ratio fallback 1.0 for zero/null dims, got %v", jan["ratio"])
	}
	if jan["duration"].([]any)[0] != float64(4500) || jan["duration"].([]any)[1] != nil {
		t.Fatalf("unexpected duration: %v", jan["duration"])
	}
	if jan["localOffsetHours"].([]any)[0] != float64(5.5) || jan["localOffsetHours"].([]any)[1] != float64(8) {
		t.Fatalf("unexpected localOffsetHours: %v", jan["localOffsetHours"])
	}
	if jan["visibility"].([]any)[0] != "timeline" || jan["visibility"].([]any)[1] != "timeline" {
		t.Fatalf("unexpected visibility: %v", jan["visibility"])
	}

	// isFavorite=false filter on bucket returns only video.
	notFavRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/bucket?timeBucket=2026-01&isFavorite=false", "", nil, auth)
	notFav := decodeMap(t, notFavRR)
	if ids := notFav["id"].([]any); len(ids) != 1 || ids[0] != aJanVid.ID {
		t.Fatalf("expected only non-favorite video, got %v", ids)
	}
}

func TestAssetStatistics(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	alice := seedAdmin(t, store, "stats-a@example.com", "Pass1234!")
	bob := seedAdmin(t, store, "stats-b@example.com", "Pass1234!")
	tok := loginUser(t, srv, "stats-a@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	insertTestAsset(t, store, alice.ID, "IMAGE", "2026-01-01T10:00:00Z", intPtr(100), intPtr(100), nil, true, "timeline", false, 1)
	insertTestAsset(t, store, alice.ID, "IMAGE", "2026-01-02T10:00:00Z", intPtr(100), intPtr(100), nil, false, "archive", false, 2)
	insertTestAsset(t, store, alice.ID, "VIDEO", "2026-01-03T10:00:00Z", intPtr(100), intPtr(100), strPtr("1000"), true, "timeline", false, 3)
	insertTestAsset(t, store, alice.ID, "IMAGE", "2026-01-04T10:00:00Z", intPtr(100), intPtr(100), nil, false, "timeline", true, 4) // trashed
	insertTestAsset(t, store, bob.ID, "VIDEO", "2026-01-05T10:00:00Z", intPtr(100), intPtr(100), strPtr("2000"), false, "timeline", false, 5)

	check := func(path string, wantImg, wantVid, wantTotal int) {
		t.Helper()
		rr := doJSON(t, srv.Handler(), http.MethodGet, path, "", nil, auth)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s expected 200, got %d: %s", path, rr.Code, rr.Body.String())
		}
		m := decodeMap(t, rr)
		if m["images"] != float64(wantImg) || m["videos"] != float64(wantVid) || m["total"] != float64(wantTotal) {
			t.Errorf("%s expected {%d,%d,%d}, got %v", path, wantImg, wantVid, wantTotal, m)
		}
	}

	check("/api/assets/statistics", 2, 1, 3)
	check("/api/assets/statistics?isTrashed=false", 2, 1, 3)
	check("/api/assets/statistics?isTrashed=true", 1, 0, 1)
	check("/api/assets/statistics?visibility=timeline", 1, 1, 2)
	check("/api/assets/statistics?visibility=archive", 1, 0, 1)
	check("/api/assets/statistics?isFavorite=true", 1, 1, 2)
	check("/api/assets/statistics?isFavorite=false", 1, 0, 1)

	if bad := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/statistics?isTrashed=nope", "", nil, auth); bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid isTrashed, got %d", bad.Code)
	}

	// albumId validation: own album succeeds; missing, deleted, or other user's album returns 404.
	aImg := insertTestAsset(t, store, alice.ID, "IMAGE", "2026-01-06T10:00:00Z", intPtr(100), intPtr(100), nil, false, "timeline", false, 6)
	aVid := insertTestAsset(t, store, alice.ID, "VIDEO", "2026-01-07T10:00:00Z", intPtr(100), intPtr(100), strPtr("500"), false, "timeline", false, 7)
	bobTok := loginUser(t, srv, bob.Email, "Pass1234!")
	bobAuth := map[string]string{"Authorization": "Bearer " + bobTok}

	aliceAlbumResp := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{
		"albumName": "Stats Album",
		"assetIds":  []string{aImg.ID, aVid.ID},
	}, auth))
	aliceAlbumID := aliceAlbumResp["id"].(string)
	check("/api/assets/statistics?albumId="+aliceAlbumID, 1, 1, 2)

	deletedAlbumResp := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{
		"albumName": "Deleted Stats Album",
	}, auth))
	deletedAlbumID := deletedAlbumResp["id"].(string)
	if delRR := doJSON(t, srv.Handler(), http.MethodDelete, "/api/albums/"+deletedAlbumID, "", nil, auth); delRR.Code != http.StatusNoContent {
		t.Fatalf("delete album expected 204, got %d: %s", delRR.Code, delRR.Body.String())
	}

	bobAlbumResp := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{
		"albumName": "Bob Stats Album",
	}, bobAuth))
	bobAlbumID := bobAlbumResp["id"].(string)

	for _, id := range []string{"00000000-0000-4000-8000-000000000099", deletedAlbumID, bobAlbumID} {
		rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/statistics?albumId="+id, "", nil, auth)
		if rr.Code != http.StatusNotFound {
			t.Errorf("GET /api/assets/statistics?albumId=%s expected 404, got %d: %s", id, rr.Code, rr.Body.String())
		}
	}
}

func TestPatchAssetsOwnershipAndSyncV2(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	alice := seedAdmin(t, store, "patch-a@example.com", "Pass1234!")
	bob := seedAdmin(t, store, "patch-b@example.com", "Pass1234!")
	aliceTok := loginUser(t, srv, "patch-a@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + aliceTok}

	a1 := insertTestAsset(t, store, alice.ID, "IMAGE", "2026-02-01T10:00:00Z", intPtr(400), intPtr(300), nil, false, "timeline", false, 1)
	a2 := insertTestAsset(t, store, alice.ID, "IMAGE", "2026-02-02T10:00:00Z", intPtr(400), intPtr(300), nil, false, "timeline", false, 2)
	aDel := insertTestAsset(t, store, alice.ID, "IMAGE", "2026-02-03T10:00:00Z", intPtr(400), intPtr(300), nil, false, "timeline", true, 3)
	b1 := insertTestAsset(t, store, bob.ID, "IMAGE", "2026-02-04T10:00:00Z", intPtr(400), intPtr(300), nil, false, "timeline", false, 4)

	// Initial Sync v2 drain and ack.
	stream1 := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"reset": true,
		"types": []string{"AssetsV2"},
	}, auth)
	if stream1.Code != http.StatusOK {
		t.Fatalf("initial sync stream failed: %d", stream1.Code)
	}
	var initialAcks []string
	var maxInitialSeq int64
	for _, ev := range parseJSONLStream(t, stream1.Body.Bytes()) {
		if ev.Type == "AssetV2" {
			initialAcks = append(initialAcks, ev.Ack)
			_, seq, err := syncv2.ParseAck(ev.Ack)
			if err == nil && seq > maxInitialSeq {
				maxInitialSeq = seq
			}
		}
	}
	if len(initialAcks) != 3 {
		t.Fatalf("expected 3 assets (2 active + 1 trashed) in initial sync, got %d", len(initialAcks))
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": initialAcks}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("initial ack failed: %d", rr.Code)
	}

	// Validation errors -> 400.
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets", "", map[string]any{}, auth); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing ids, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets", "", map[string]any{"ids": []string{a1.ID}, "visibility": "bogus"}, auth); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid bulk visibility, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+a1.ID, "", map[string]any{"visibility": "bogus"}, auth); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid single visibility, got %d", rr.Code)
	}
	badReq := httptest.NewRequest(http.MethodPatch, "/api/assets/"+a1.ID, strings.NewReader("{bad"))
	badReq.Header.Set("Authorization", "Bearer "+aliceTok)
	badRR := httptest.NewRecorder()
	srv.Handler().ServeHTTP(badRR, badReq)
	if badRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for malformed JSON, got %d", badRR.Code)
	}

	// Bulk PATCH updates a1, silently skips deleted aDel and Bob's b1.
	bulkRR := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets", "", map[string]any{
		"ids":        []string{a1.ID, aDel.ID, b1.ID},
		"isFavorite": true,
		"visibility": "archive",
	}, auth)
	if bulkRR.Code != http.StatusNoContent {
		t.Fatalf("bulk PATCH expected 204, got %d: %s", bulkRR.Code, bulkRR.Body.String())
	}

	// Verify Bob's asset and Alice's deleted asset were untouched.
	bAsset, _, _, err := store.GetAsset(context.Background(), b1.ID, bob.ID)
	if err != nil || bAsset.IsFavorite || bAsset.Visibility != "timeline" {
		t.Fatalf("bob asset mutated by alice bulk patch: %+v err=%v", bAsset, err)
	}
	delAsset, _, _, err := store.GetAsset(context.Background(), aDel.ID, alice.ID)
	if err != nil || delAsset.IsFavorite || delAsset.Visibility != "timeline" {
		t.Fatalf("deleted asset mutated by bulk patch: %+v err=%v", delAsset, err)
	}

	// Single PATCH on missing, Bob's, and soft-deleted assets returns 404.
	for _, targetID := range []string{"00000000-0000-4000-8000-000000000099", b1.ID, aDel.ID} {
		rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+targetID, "", map[string]any{
			"isFavorite": true,
		}, auth)
		if rr.Code != http.StatusNotFound {
			t.Errorf("PATCH /api/assets/%s expected 404, got %d: %s", targetID, rr.Code, rr.Body.String())
		}
	}

	// Single PATCH on a2 returns 200 with updated AssetResponseDto.
	singleRR := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+a2.ID, "", map[string]any{
		"isFavorite": true,
	}, auth)
	if singleRR.Code != http.StatusOK {
		t.Fatalf("single PATCH expected 200, got %d: %s", singleRR.Code, singleRR.Body.String())
	}
	info := decodeMap(t, singleRR)
	if info["id"] != a2.ID || info["isFavorite"] != true || info["visibility"] != "timeline" || info["isArchived"] != false {
		t.Fatalf("unexpected single PATCH response: %v", info)
	}

	// Single PATCH with empty body {} still verifies ownership/active status.
	noopRR := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+a2.ID, "", map[string]any{}, auth)
	if noopRR.Code != http.StatusOK {
		t.Fatalf("empty PATCH on owned active asset expected 200, got %d", noopRR.Code)
	}

	// Incremental Sync v2 stream delivers both updated assets with higher sync_seq.
	stream2 := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"reset": false,
		"types": []string{"AssetsV2"},
	}, auth)
	if stream2.Code != http.StatusOK {
		t.Fatalf("incremental sync stream failed: %d", stream2.Code)
	}
	seen := make(map[string]map[string]any)
	for _, ev := range parseJSONLStream(t, stream2.Body.Bytes()) {
		if ev.Type == "AssetV2" {
			_, seq, err := syncv2.ParseAck(ev.Ack)
			if err != nil || seq <= maxInitialSeq {
				t.Fatalf("expected updated sync_seq > %d, got ack=%q err=%v", maxInitialSeq, ev.Ack, err)
			}
			id := ev.Data["id"].(string)
			seen[id] = ev.Data
		}
	}
	if len(seen) != 2 {
		t.Fatalf("expected 2 updated AssetV2 events, got %d: %v", len(seen), seen)
	}
	if seen[a1.ID]["isFavorite"] != true || seen[a1.ID]["visibility"] != "archive" {
		t.Fatalf("unexpected synced a1: %v", seen[a1.ID])
	}
	if seen[a2.ID]["isFavorite"] != true || seen[a2.ID]["visibility"] != "timeline" {
		t.Fatalf("unexpected synced a2: %v", seen[a2.ID])
	}
}

func TestAssetExifDescriptionMigrationAndMetadataEditing(t *testing.T) {
	ctx := context.Background()
	dbPath := t.TempDir() + "/legacy.db"
	legacyStore, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	// Simulate a pre-T2 database where asset_exif has no description column.
	if _, err := legacyStore.DB().ExecContext(ctx, `
		DROP TABLE asset_exif;
		CREATE TABLE asset_exif (
			asset_id TEXT PRIMARY KEY REFERENCES assets(id) ON DELETE CASCADE,
			file_size_in_byte INTEGER,
			make TEXT,
			model TEXT,
			lens_model TEXT,
			date_time_original TEXT,
			time_zone TEXT,
			latitude REAL,
			longitude REAL,
			orientation TEXT,
			fps REAL,
			iso INTEGER,
			f_number REAL,
			exposure_time TEXT,
			focal_length REAL
		);
	`); err != nil {
		t.Fatalf("create legacy asset_exif: %v", err)
	}
	legacyUser, err := legacyStore.CreateUser(ctx, "legacy@example.com", "Legacy", "hash", true)
	if err != nil {
		t.Fatal(err)
	}
	sum := make([]byte, 20)
	sum[0] = 0xAA
	if _, err := legacyStore.DB().ExecContext(ctx, `
		INSERT INTO assets (
			id, owner_id, type, original_path, original_file_name, checksum,
			file_created_at, file_modified_at, local_date_time, is_favorite, visibility, sync_seq, created_at, updated_at
		) VALUES ('11111111-1111-4111-8111-111111111111', ?, 'IMAGE', '2026/01/old.jpg', 'old.jpg', ?,
		          '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 0, 'timeline', 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
		INSERT INTO asset_exif (asset_id, make, model) VALUES ('11111111-1111-4111-8111-111111111111', 'Apple', 'iPhone 15');
	`, legacyUser.ID, sum); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}
	_ = legacyStore.Close()

	reopened, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen legacy db: %v", err)
	}
	defer reopened.Close()
	if err := reopened.Migrate(ctx); err != nil {
		t.Fatalf("idempotent migrate failed: %v", err)
	}
	_, ex, _, err := reopened.GetAsset(ctx, "11111111-1111-4111-8111-111111111111", legacyUser.ID)
	if err != nil || ex.Make != "Apple" || ex.Description != "" {
		t.Fatalf("legacy row corrupted after migrate: exif=%+v err=%v", ex, err)
	}

	// API editing tests on fresh server.
	srv, store, _, _ := newTestEnv(t, nil)
	alice := seedAdmin(t, store, "meta@example.com", "Pass1234!")
	tok := loginUser(t, srv, alice.Email, "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	a1 := insertTestAsset(t, store, alice.ID, "IMAGE", "2026-12-01T10:00:00Z", intPtr(400), intPtr(300), nil, false, "timeline", false, 11)
	a2 := insertTestAsset(t, store, alice.ID, "IMAGE", "2026-12-02T10:00:00Z", intPtr(400), intPtr(300), nil, false, "timeline", false, 12)
	origPathBefore := a1.OriginalPath

	// Initial empty description returns JSON null in GET /api/assets/{id}.
	get0 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+a1.ID, "", nil, auth))
	if get0["exifInfo"].(map[string]any)["description"] != nil {
		t.Fatalf("expected null description by default, got %v", get0["exifInfo"].(map[string]any)["description"])
	}

	// Drain initial sync acks.
	initStream := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"reset": true,
		"types": []string{"AssetsV2", "AssetExifsV1"},
	}, auth)
	var acks []string
	var maxSeq int64
	for _, ev := range parseJSONLStream(t, initStream.Body.Bytes()) {
		if ev.Type == "AssetV2" || ev.Type == "AssetExifV1" {
			acks = append(acks, ev.Ack)
			if _, seq, err := syncv2.ParseAck(ev.Ack); err == nil && seq > maxSeq {
				maxSeq = seq
			}
		}
		if ev.Type == "AssetExifV1" && ev.Data["description"] != nil {
			t.Fatalf("expected null description in initial SyncAssetExifV1, got %v", ev.Data["description"])
		}
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": acks}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("ack failed: %d", rr.Code)
	}

	// Invalid dateTimeOriginal and >2000-rune description rejected BEFORE modifying DB or sync_seq.
	tooLong := strings.Repeat("字", 2001)
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"bad date", map[string]any{"dateTimeOriginal": "not-a-date", "description": "should not save"}},
		{"empty date", map[string]any{"dateTimeOriginal": ""}},
		{"too long desc", map[string]any{"description": tooLong}},
		{"non-string desc", map[string]any{"description": 123}},
	} {
		if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+a1.ID, "", tc.body, auth); rr.Code != http.StatusBadRequest {
			t.Errorf("single %s expected 400, got %d: %s", tc.name, rr.Code, rr.Body.String())
		}
		if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets", "", map[string]any{"ids": []string{a1.ID}, "dateTimeOriginal": tc.body["dateTimeOriginal"], "description": tc.body["description"]}, auth); rr.Code != http.StatusBadRequest {
			t.Errorf("bulk %s expected 400, got %d: %s", tc.name, rr.Code, rr.Body.String())
		}
	}
	afterBad, badEx, _, err := store.GetAsset(ctx, a1.ID, alice.ID)
	if err != nil || afterBad.SyncSeq != a1.SyncSeq || badEx.Description != "" || afterBad.LocalDateTime != "2026-12-01T10:00:00Z" {
		t.Fatalf("invalid PATCH mutated asset: asset=%+v exif=%+v err=%v", afterBad, badEx, err)
	}

	// Valid single PATCH with dateTimeOriginal (+08:00) and 2000-rune description.
	exact2000 := strings.Repeat("汉", 2000)
	p1 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+a1.ID, "", map[string]any{
		"dateTimeOriginal": "2026-08-15T14:30:00+08:00",
		"description":      exact2000,
	}, auth))
	if p1["originalPath"] != origPathBefore {
		t.Fatalf("originalPath must remain immutable: got %v want %v", p1["originalPath"], origPathBefore)
	}
	if p1["fileCreatedAt"] != "2026-08-15T06:30:00Z" || p1["localDateTime"] != "2026-08-15T14:30:00+08:00" {
		t.Fatalf("unexpected updated timestamps: fileCreatedAt=%v localDateTime=%v", p1["fileCreatedAt"], p1["localDateTime"])
	}
	ex1 := p1["exifInfo"].(map[string]any)
	if ex1["dateTimeOriginal"] != "2026-08-15T14:30:00+08:00" || ex1["description"] != exact2000 {
		t.Fatalf("unexpected exifInfo after edit: %v", ex1)
	}

	// Media worker update must NOT clobber user description.
	if err := store.UpdateAssetMedia(ctx, a1.ID, intPtr(400), intPtr(300), "", "", db.AssetExif{Make: "Sony"}); err != nil {
		t.Fatalf("UpdateAssetMedia: %v", err)
	}
	_, keptEx, _, err := store.GetAsset(ctx, a1.ID, alice.ID)
	if err != nil || keptEx.Description != exact2000 || keptEx.Make != "Sony" {
		t.Fatalf("UpdateAssetMedia clobbered description: %+v err=%v", keptEx, err)
	}

	// Omitted description leaves existing description untouched; empty string and null clear it.
	pOmit := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+a1.ID, "", map[string]any{
		"isFavorite": true,
	}, auth))
	if pOmit["exifInfo"].(map[string]any)["description"] != exact2000 {
		t.Fatalf("omitted description must not clear value")
	}

	pClearEmpty := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets/"+a1.ID, "", map[string]any{
		"description": "",
	}, auth))
	if pClearEmpty["exifInfo"].(map[string]any)["description"] != nil {
		t.Fatalf("empty string description must serialize as null, got %v", pClearEmpty["exifInfo"].(map[string]any)["description"])
	}

	// Bulk PATCH sets description & date, then null clears description.
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets", "", map[string]any{
		"ids":              []string{a1.ID, a2.ID},
		"dateTimeOriginal": "2026-07-04T09:15:00Z",
		"description":      "bulk note",
	}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("bulk patch failed: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPatch, "/api/assets", "", map[string]any{
		"ids":         []string{a2.ID},
		"description": nil,
	}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("bulk null clear failed: %d %s", rr.Code, rr.Body.String())
	}

	// Incremental Sync v2 delivers updated AssetsV2 and AssetExifsV1.
	incStream := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"reset": false,
		"types": []string{"AssetsV2", "AssetExifsV1"},
	}, auth)
	exifs := make(map[string]map[string]any)
	assets := make(map[string]map[string]any)
	for _, ev := range parseJSONLStream(t, incStream.Body.Bytes()) {
		if ev.Type == "AssetV2" {
			assets[ev.Data["id"].(string)] = ev.Data
		}
		if ev.Type == "AssetExifV1" {
			_, seq, err := syncv2.ParseAck(ev.Ack)
			if err != nil || seq <= maxSeq {
				t.Fatalf("expected sync_seq > %d, got %q err=%v", maxSeq, ev.Ack, err)
			}
			exifs[ev.Data["assetId"].(string)] = ev.Data
		}
	}
	if assets[a1.ID]["localDateTime"] != "2026-07-04T09:15:00Z" || exifs[a1.ID]["description"] != "bulk note" {
		t.Fatalf("unexpected sync a1: asset=%v exif=%v", assets[a1.ID], exifs[a1.ID])
	}
	if assets[a2.ID]["localDateTime"] != "2026-07-04T09:15:00Z" || exifs[a2.ID]["description"] != nil {
		t.Fatalf("unexpected sync a2: asset=%v exif=%v", assets[a2.ID], exifs[a2.ID])
	}
}
