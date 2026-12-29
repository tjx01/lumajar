package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func createTestAPIKey(t *testing.T, srv *Server, authHeaders map[string]string, name string, perms []string) string {
	t.Helper()
	rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "", map[string]any{
		"name":        name,
		"permissions": perms,
	}, authHeaders)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create api key %s failed: %d %s", name, rr.Code, rr.Body.String())
	}
	return decodeMap(t, rr)["secret"].(string)
}

func TestBulkAddAssetsToAlbumsAndStatistics(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	user := seedAdmin(t, store, "t5-albums@example.com", "Pass1234!")
	tok := loginUser(t, srv, user.Email, "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	// Set PIN and unlock so we can create a locked asset.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/pin-code", "", map[string]any{"pinCode": "123456"}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("setup pin failed: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", "", map[string]any{"pinCode": "123456"}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("unlock failed: %d %s", rr.Code, rr.Body.String())
	}

	_, up1 := uploadTestAssetWithVisibility(t, srv, auth, "p1.jpg", makeJPEGBytes(t, 200, 150), "2026-10-01T10:00:00Z", "timeline", "")
	_, up2 := uploadTestAssetWithVisibility(t, srv, auth, "p2.jpg", makeJPEGBytes(t, 220, 160), "2026-10-02T10:00:00Z", "timeline", "")
	_, upHidden := uploadTestAssetWithVisibility(t, srv, auth, "h1.mp4", []byte("ftypisom-hidden"), "2026-10-03T10:00:00Z", "hidden", "")
	_, upLocked := uploadTestAssetWithVisibility(t, srv, auth, "l1.jpg", makeJPEGBytes(t, 180, 140), "2026-10-04T10:00:00Z", "locked", "")
	a1 := up1["id"].(string)
	a2 := up2["id"].(string)
	hiddenID := upHidden["id"].(string)
	lockedID := upLocked["id"].(string)

	createAlbum := func(name string) string {
		rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{"albumName": name}, auth)
		if rr.Code != http.StatusCreated {
			t.Fatalf("create album %s failed: %d %s", name, rr.Code, rr.Body.String())
		}
		return decodeMap(t, rr)["id"].(string)
	}
	alb1 := createAlbum("One")
	alb2 := createAlbum("Two")
	albDel := createAlbum("Deleted")
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/albums/"+albDel, "", nil, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("delete album failed: %d", rr.Code)
	}

	// GET /api/albums/statistics excludes deleted album.
	statsRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/albums/statistics", "", nil, auth)
	if statsRR.Code != http.StatusOK {
		t.Fatalf("GET /api/albums/statistics failed: %d %s", statsRR.Code, statsRR.Body.String())
	}
	stats := decodeMap(t, statsRR)
	if stats["owned"] != float64(2) || stats["shared"] != float64(0) || stats["notShared"] != float64(2) {
		t.Fatalf("unexpected album stats: %+v", stats)
	}

	// Permission checks on API keys.
	noPermKey := createTestAPIKey(t, srv, auth, "no-perm", []string{"asset.read"})
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/albums/assets", "", map[string]any{
		"albumIds": []string{alb1}, "assetIds": []string{a1},
	}, map[string]string{"x-api-key": noPermKey}); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without albumAsset.create, got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/albums/statistics", "", nil, map[string]string{"x-api-key": noPermKey}); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without album.statistics, got %d", rr.Code)
	}
	albumPermKey := createTestAPIKey(t, srv, auth, "album-perm", []string{"albumAsset.create", "album.statistics"})
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/albums/statistics", "", nil, map[string]string{"x-api-key": albumPermKey}); rr.Code != http.StatusOK {
		t.Fatalf("expected 200 with album.statistics, got %d", rr.Code)
	}

	// Empty arrays -> 400.
	for _, body := range []map[string]any{
		{"albumIds": []string{}, "assetIds": []string{a1}},
		{"albumIds": []string{alb1}, "assetIds": []string{}},
	} {
		if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/albums/assets", "", body, auth); rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for empty array %v, got %d", body, rr.Code)
		}
	}

	// Missing/deleted album or missing/hidden asset -> 200 {success:false, error:"not_found"}.
	for _, tc := range []struct {
		name string
		body map[string]any
		want string
	}{
		{"deleted_album", map[string]any{"albumIds": []string{alb1, albDel}, "assetIds": []string{a1}}, "not_found"},
		{"missing_album", map[string]any{"albumIds": []string{"00000000-0000-4000-8000-000000000001"}, "assetIds": []string{a1}}, "not_found"},
		{"missing_asset", map[string]any{"albumIds": []string{alb1}, "assetIds": []string{"00000000-0000-4000-8000-000000000002"}}, "not_found"},
		{"hidden_asset", map[string]any{"albumIds": []string{alb1}, "assetIds": []string{hiddenID}}, "not_found"},
		{"locked_asset", map[string]any{"albumIds": []string{alb1, alb2}, "assetIds": []string{a1, lockedID}}, "no_permission"},
	} {
		rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/albums/assets", "", tc.body, auth)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d %s", tc.name, rr.Code, rr.Body.String())
		}
		m := decodeMap(t, rr)
		if m["success"] != false || m["error"] != tc.want {
			t.Fatalf("%s: expected {success:false,error:%s}, got %+v", tc.name, tc.want, m)
		}
	}

	// Confirm atomicity: failed locked_asset call must not have added a1 to alb1.
	var count int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM album_assets WHERE deleted_at IS NULL`).Scan(&count); err != nil {
		t.Fatalf("count album_assets: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 album_assets after rejected bulk add, got %d", count)
	}

	// Valid bulk add across 2 albums x 2 assets via albumAsset.create API key; error must be omitted.
	okRR := doJSON(t, srv.Handler(), http.MethodPut, "/api/albums/assets", "", map[string]any{
		"albumIds": []string{alb1, alb2},
		"assetIds": []string{a1, a2},
	}, map[string]string{"x-api-key": albumPermKey})
	if okRR.Code != http.StatusOK {
		t.Fatalf("PUT /api/albums/assets failed: %d %s", okRR.Code, okRR.Body.String())
	}
	okMap := decodeMap(t, okRR)
	if okMap["success"] != true {
		t.Fatalf("expected success=true, got %+v", okMap)
	}
	if _, hasErr := okMap["error"]; hasErr {
		t.Fatalf("expected error field omitted on success, got %+v", okMap)
	}

	// Re-adding is idempotent and bumps no errors.
	dupRR := doJSON(t, srv.Handler(), http.MethodPut, "/api/albums/assets", "", map[string]any{
		"albumIds": []string{alb1, alb2},
		"assetIds": []string{a1, a2},
	}, auth)
	if dupRR.Code != http.StatusOK || decodeMap(t, dupRR)["success"] != true {
		t.Fatalf("idempotent re-add failed: %d %s", dupRR.Code, dupRR.Body.String())
	}

	var maxSeq int64
	if err := store.DB().QueryRow(`SELECT COUNT(*), COALESCE(MAX(sync_seq), 0) FROM album_assets WHERE deleted_at IS NULL`).Scan(&count, &maxSeq); err != nil {
		t.Fatalf("verify album_assets: %v", err)
	}
	if count != 4 || maxSeq <= 0 {
		t.Fatalf("expected 4 album_assets with sync_seq>0, got count=%d maxSeq=%d", count, maxSeq)
	}
}

func TestAlbumMapMarkersSessionAndSharedLink(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	user := seedAdmin(t, store, "t5-map@example.com", "Pass1234!")
	tok := loginUser(t, srv, user.Email, "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	_, upValid := uploadTestAssetWithVisibility(t, srv, auth, "tokyo.jpg", makeJPEGBytes(t, 200, 150), "2026-10-01T10:00:00Z", "timeline", "")
	_, upBadGPS := uploadTestAssetWithVisibility(t, srv, auth, "bad.jpg", makeJPEGBytes(t, 202, 150), "2026-10-02T10:00:00Z", "timeline", "")
	_, upTrashed := uploadTestAssetWithVisibility(t, srv, auth, "trash.jpg", makeJPEGBytes(t, 204, 150), "2026-10-03T10:00:00Z", "timeline", "")
	_, upOutside := uploadTestAssetWithVisibility(t, srv, auth, "out.jpg", makeJPEGBytes(t, 206, 150), "2026-10-04T10:00:00Z", "timeline", "")
	validID := upValid["id"].(string)
	badGPSID := upBadGPS["id"].(string)
	trashedID := upTrashed["id"].(string)
	outsideID := upOutside["id"].(string)

	setGPS := func(id string, lat, lon float64) {
		if _, err := store.DB().ExecContext(context.Background(), `
			INSERT INTO asset_exif (asset_id, latitude, longitude)
			VALUES (?, ?, ?)
			ON CONFLICT(asset_id) DO UPDATE SET latitude = excluded.latitude, longitude = excluded.longitude
		`, id, lat, lon); err != nil {
			t.Fatalf("set gps for %s: %v", id, err)
		}
	}
	setGPS(validID, 35.6762, 139.6503)
	setGPS(badGPSID, 99.0, 139.6503)
	setGPS(trashedID, 48.8566, 2.3522)
	setGPS(outsideID, 51.5074, -0.1278)

	alb1 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{
		"albumName": "GPS Album", "assetIds": []string{validID, badGPSID, trashedID},
	}, auth))["id"].(string)
	alb2 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{
		"albumName": "Other Album", "assetIds": []string{outsideID},
	}, auth))["id"].(string)

	// Soft-delete trashedID after adding to album.
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{trashedID}, "force": false}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("trash asset failed: %d", rr.Code)
	}

	// Session call returns only validID with explicit null city/state/country.
	rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/albums/"+alb1+"/map-markers", "", nil, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET album map-markers failed: %d %s", rr.Code, rr.Body.String())
	}
	var markers []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &markers); err != nil {
		t.Fatalf("unmarshal markers: %v", err)
	}
	if len(markers) != 1 || markers[0]["id"] != validID {
		t.Fatalf("unexpected markers: %+v", markers)
	}
	for _, k := range []string{"city", "state", "country"} {
		if v, ok := markers[0][k]; !ok || v != nil {
			t.Fatalf("expected %s to be explicit null, got ok=%v v=%v", k, ok, v)
		}
	}

	// Missing album -> 404.
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/albums/00000000-0000-4000-8000-000000000099/map-markers", "", nil, auth); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing album, got %d", rr.Code)
	}

	// Shared link access by key and slug.
	sl := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/shared-links", "", map[string]any{
		"type": "ALBUM", "albumId": alb1, "slug": "gps-trip",
	}, auth))
	slKey := sl["key"].(string)
	for _, q := range []string{"?key=" + slKey, "?slug=gps-trip"} {
		slRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/albums/"+alb1+"/map-markers"+q, "", nil, nil)
		if slRR.Code != http.StatusOK {
			t.Fatalf("shared link %s failed: %d %s", q, slRR.Code, slRR.Body.String())
		}
		var slMarkers []map[string]any
		_ = json.Unmarshal(slRR.Body.Bytes(), &slMarkers)
		if len(slMarkers) != 1 || slMarkers[0]["id"] != validID {
			t.Fatalf("shared link %s unexpected markers: %+v", q, slMarkers)
		}
	}

	// Shared link for alb1 cannot query alb2.
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/albums/"+alb2+"/map-markers?key="+slKey, "", nil, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-album shared link, got %d", rr.Code)
	}

	// API key requires album.read.
	noPermKey := createTestAPIKey(t, srv, auth, "no-album-read", []string{"asset.read"})
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/albums/"+alb1+"/map-markers", "", nil, map[string]string{"x-api-key": noPermKey}); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without album.read, got %d", rr.Code)
	}
	readKey := createTestAPIKey(t, srv, auth, "album-read", []string{"album.read"})
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/albums/"+alb1+"/map-markers", "", nil, map[string]string{"x-api-key": readKey}); rr.Code != http.StatusOK {
		t.Fatalf("expected 200 with album.read, got %d", rr.Code)
	}
}

func TestSearchRandomSearchStatisticsServerStatisticsAndHeatmap(t *testing.T) {
	srv, store, _, now := newTestEnv(t, nil)
	*now = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	user := seedAdmin(t, store, "t5-stats@example.com", "Pass1234!")
	tok := loginUser(t, srv, user.Email, "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/pin-code", "", map[string]any{"pinCode": "123456"}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("setup pin failed: %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", "", map[string]any{"pinCode": "123456"}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("unlock failed: %d", rr.Code)
	}

	img1 := makeJPEGBytes(t, 200, 150)
	img2 := makeJPEGBytes(t, 240, 180)
	vid1 := []byte("ftypisom-video-payload-1234567890")
	_, up1 := uploadTestAssetWithVisibility(t, srv, auth, "s1.jpg", img1, "2026-06-10T10:00:00Z", "timeline", "")
	_, up2 := uploadTestAssetWithVisibility(t, srv, auth, "s2.jpg", img2, "2026-06-10T11:00:00Z", "timeline", "")
	_, upVid := uploadTestAssetWithVisibility(t, srv, auth, "v1.mp4", vid1, "2026-06-12T10:00:00Z", "timeline", "")
	_, upTrash := uploadTestAssetWithVisibility(t, srv, auth, "tr.jpg", makeJPEGBytes(t, 160, 120), "2026-06-13T10:00:00Z", "timeline", "")
	_, upLocked := uploadTestAssetWithVisibility(t, srv, auth, "lk.jpg", makeJPEGBytes(t, 150, 110), "2026-06-14T10:00:00Z", "locked", "")
	_, _ = uploadTestAssetWithVisibility(t, srv, auth, "hd.mp4", []byte("ftypisom-hidden"), "2026-06-15T10:00:00Z", "hidden", "")
	a1 := up1["id"].(string)
	a2 := up2["id"].(string)
	vidID := upVid["id"].(string)
	trashID := upTrash["id"].(string)
	lockedID := upLocked["id"].(string)

	// Attach custom metadata to a1 and group a1+a2 into a stack.
	if rr := doJSON(t, srv.Handler(), http.MethodPut, "/api/assets/"+a1+"/metadata", "", map[string]any{
		"items": []map[string]any{{"key": "note", "value": map[string]any{"ok": true}}},
	}, auth); rr.Code != http.StatusOK {
		t.Fatalf("put metadata failed: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/stacks", "", map[string]any{
		"assetIds": []string{a1, a2},
	}, auth); rr.Code != http.StatusCreated {
		t.Fatalf("create stack failed: %d %s", rr.Code, rr.Body.String())
	}
	// Trash trashID.
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{trashID}, "force": false}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("trash failed: %d", rr.Code)
	}
	// Lock session so locked asset must be invisible everywhere.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/lock", "", nil, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("lock failed: %d", rr.Code)
	}

	// POST /api/search/random: size bounds & locked isolation.
	for _, badSize := range []int{0, 1001} {
		if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/search/random", "", map[string]any{"size": badSize}, auth); rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for random size=%d, got %d", badSize, rr.Code)
		}
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/search/random", "", map[string]any{"visibility": "locked"}, auth); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for un-elevated random locked search, got %d", rr.Code)
	}
	rndRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/search/random", "", map[string]any{"withStacked": true, "size": 10}, auth)
	if rndRR.Code != http.StatusOK {
		t.Fatalf("POST /api/search/random failed: %d %s", rndRR.Code, rndRR.Body.String())
	}
	var rndItems []map[string]any
	if err := json.Unmarshal(rndRR.Body.Bytes(), &rndItems); err != nil {
		t.Fatalf("unmarshal random items: %v", err)
	}
	if len(rndItems) != 3 {
		t.Fatalf("expected 3 active non-locked assets in random search, got %d", len(rndItems))
	}
	foundMeta := false
	for _, it := range rndItems {
		if it["id"] == lockedID {
			t.Fatalf("locked asset leaked into search/random")
		}
		if it["id"] == a1 && it["hasMetadata"] == true {
			foundMeta = true
		}
	}
	if !foundMeta {
		t.Fatalf("expected hasMetadata=true on %s in random search", a1)
	}

	// POST /api/search/statistics: unfolded count (a1, a2, vidID = 3), excludes locked/hidden/trashed.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/search/statistics", "", map[string]any{"visibility": "locked"}, auth); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for un-elevated search/statistics locked, got %d", rr.Code)
	}
	stRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/search/statistics", "", map[string]any{}, auth)
	if stRR.Code != http.StatusOK {
		t.Fatalf("POST /api/search/statistics failed: %d %s", stRR.Code, stRR.Body.String())
	}
	if got := decodeMap(t, stRR)["total"]; got != float64(3) {
		t.Fatalf("expected unfolded search statistics total=3, got %v", got)
	}

	// GET /api/server/statistics: 2 images + 1 video, excludes trashed/hidden/locked.
	srvStatsRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/server/statistics", "", nil, auth)
	if srvStatsRR.Code != http.StatusOK {
		t.Fatalf("GET /api/server/statistics failed: %d %s", srvStatsRR.Code, srvStatsRR.Body.String())
	}
	ss := decodeMap(t, srvStatsRR)
	wantPhotoBytes := int64(len(img1) + len(img2))
	wantVideoBytes := int64(len(vid1))
	if ss["photos"] != float64(2) || ss["videos"] != float64(1) {
		t.Fatalf("unexpected server counts: %+v", ss)
	}
	if ss["usagePhotos"] != float64(wantPhotoBytes) || ss["usageVideos"] != float64(wantVideoBytes) || ss["usage"] != float64(wantPhotoBytes+wantVideoBytes) {
		t.Fatalf("unexpected server usage: %+v (want photos=%d videos=%d)", ss, wantPhotoBytes, wantVideoBytes)
	}
	byUser := ss["usageByUser"].([]any)
	if len(byUser) != 1 || byUser[0].(map[string]any)["quotaSizeInBytes"] != nil {
		t.Fatalf("unexpected usageByUser: %+v", byUser)
	}

	// GET /api/users/me/calendar-heatmap.
	hmTakenRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me/calendar-heatmap?type=Taken", "", nil, auth)
	if hmTakenRR.Code != http.StatusOK {
		t.Fatalf("GET heatmap Taken failed: %d %s", hmTakenRR.Code, hmTakenRR.Body.String())
	}
	hmTaken := decodeMap(t, hmTakenRR)
	if hmTaken["to"] != "2026-12-25" || hmTaken["from"] != "2025-12-26" || hmTaken["totalCount"] != float64(3) {
		t.Fatalf("unexpected Taken heatmap: %+v", hmTaken)
	}
	series := hmTaken["series"].([]any)
	if len(series) != 2 {
		t.Fatalf("expected 2 date buckets (2026-06-10:2, 2026-06-12:1), got %+v", series)
	}
	if s0 := series[0].(map[string]any); s0["date"] != "2026-06-10" || s0["count"] != float64(2) {
		t.Fatalf("unexpected first heatmap point: %+v", s0)
	}
	if s1 := series[1].(map[string]any); s1["date"] != "2026-06-12" || s1["count"] != float64(1) {
		t.Fatalf("unexpected second heatmap point: %+v", s1)
	}

	// Default type is Upload (all 3 uploaded on 2026-12-25).
	hmUp := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me/calendar-heatmap", "", nil, auth))
	if hmUp["totalCount"] != float64(3) || len(hmUp["series"].([]any)) != 1 {
		t.Fatalf("unexpected Upload heatmap: %+v", hmUp)
	}

	// Single-sided ?to=2020-12-31 must default from=2020-01-02 (not fail with from > to).
	hmOldRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me/calendar-heatmap?to=2020-12-31", "", nil, auth)
	if hmOldRR.Code != http.StatusOK {
		t.Fatalf("single-sided to=2020-12-31 failed: %d %s", hmOldRR.Code, hmOldRR.Body.String())
	}
	hmOld := decodeMap(t, hmOldRR)
	if hmOld["from"] != "2020-01-02" || hmOld["to"] != "2020-12-31" || hmOld["totalCount"] != float64(0) {
		t.Fatalf("unexpected single-sided to heatmap: %+v", hmOld)
	}

	// Validation errors -> 400.
	for _, q := range []string{
		"?type=Invalid",
		"?from=2023-02-29",
		"?from=2026-1-1",
		"?from=2026-12-26&to=2026-12-25",
		"?from=2020-01-01&to=2026-01-01",
	} {
		if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/users/me/calendar-heatmap"+q, "", nil, auth); rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for heatmap query %q, got %d (%s)", q, rr.Code, rr.Body.String())
		}
	}

	// API key permissions check.
	wrongKey := createTestAPIKey(t, srv, auth, "wrong-perms", []string{"album.read"})
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/api/search/random", map[string]any{}},
		{http.MethodPost, "/api/search/statistics", map[string]any{}},
		{http.MethodGet, "/api/server/statistics", nil},
		{http.MethodGet, "/api/users/me/calendar-heatmap", nil},
	} {
		if rr := doJSON(t, srv.Handler(), tc.method, tc.path, "", tc.body, map[string]string{"x-api-key": wrongKey}); rr.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for %s %s with wrong key, got %d", tc.method, tc.path, rr.Code)
		}
	}
	rightKey := createTestAPIKey(t, srv, auth, "t5-read", []string{"asset.read", "asset.statistics", "server.statistics", "user.read"})
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/api/search/random", map[string]any{}},
		{http.MethodPost, "/api/search/statistics", map[string]any{}},
		{http.MethodGet, "/api/server/statistics", nil},
		{http.MethodGet, "/api/users/me/calendar-heatmap", nil},
	} {
		if rr := doJSON(t, srv.Handler(), tc.method, tc.path, "", tc.body, map[string]string{"x-api-key": rightKey}); rr.Code != http.StatusOK {
			t.Fatalf("expected 200 for %s %s with right key, got %d (%s)", tc.method, tc.path, rr.Code, strings.TrimSpace(rr.Body.String()))
		}
	}
	_ = vidID
}
