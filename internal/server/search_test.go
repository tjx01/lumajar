package server

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/tjx01/lumajar/internal/db"
)

func postSearch(t *testing.T, srv *Server, headers map[string]string, body string) (int, map[string]any) {
	t.Helper()
	rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/search/metadata", "", json.RawMessage(body), headers)
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode search response (status=%d): %v body=%s", rr.Code, err, rr.Body.String())
	}
	return rr.Code, out
}

func searchIDs(t *testing.T, resp map[string]any) ([]string, any) {
	t.Helper()
	assets := resp["assets"].(map[string]any)
	rawItems := assets["items"].([]any)
	ids := make([]string, len(rawItems))
	for i, it := range rawItems {
		ids[i] = it.(map[string]any)["id"].(string)
	}
	return ids, assets["nextPage"]
}

func TestSearchMetadataAndSuggestions(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	alice := seedAdmin(t, store, "search-a@example.com", "Pass1234!")
	bob := seedAdmin(t, store, "search-b@example.com", "Pass1234!")
	aliceTok := loginUser(t, srv, alice.Email, "Pass1234!")
	bobTok := loginUser(t, srv, bob.Email, "Pass1234!")
	aliceAuth := map[string]string{"Authorization": "Bearer " + aliceTok}
	bobAuth := map[string]string{"Authorization": "Bearer " + bobTok}

	// Auth required on both endpoints.
	if code := doJSON(t, srv.Handler(), http.MethodPost, "/api/search/metadata", "", json.RawMessage(`{}`), nil).Code; code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated search/metadata expected 401, got %d", code)
	}
	if code := doJSON(t, srv.Handler(), http.MethodGet, "/api/search/suggestions?type=camera-make", "", nil, nil).Code; code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated search/suggestions expected 401, got %d", code)
	}

	// Feature flag enabled.
	sf := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/server/features", "", nil, nil))
	if sf["search"] != true {
		t.Fatalf("expected /api/server/features search=true, got %v", sf["search"])
	}

	ctx := context.Background()
	insertAsset := func(ownerID, name, assetType, localDT string, fav bool, makeS, modelS, lensS string) string {
		t.Helper()
		id, err := db.NewUUIDv4()
		if err != nil {
			t.Fatal(err)
		}
		sum := make([]byte, 20)
		copy(sum, id)
		w, h := 800, 600
		a, _, err := store.CreateAsset(ctx, db.Asset{
			ID:               id,
			OwnerID:          ownerID,
			Type:             assetType,
			OriginalPath:     "2026/" + name,
			OriginalFileName: name,
			Checksum:         sum,
			FileCreatedAt:    localDT,
			FileModifiedAt:   localDT,
			LocalDateTime:    localDT,
			Width:            &w,
			Height:           &h,
			IsFavorite:       fav,
			Visibility:       "timeline",
		}, db.AssetExif{
			Make:      makeS,
			Model:     modelS,
			LensModel: lensS,
		})
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}

	idApple := insertAsset(alice.ID, "IMG_001.jpg", "IMAGE", "2026-03-10T10:00:00Z", true, "Apple", "iPhone 16 Pro", "24mm f/1.78")
	idSony := insertAsset(alice.ID, "DSC%100.jpg", "IMAGE", "2026-05-01T14:30:00.5Z", false, "Sony", "A7M4", "FE 35mm F1.4 GM")
	idVideo := insertAsset(alice.ID, "TRIP_clip.mp4", "VIDEO", "2026-05-01T22:00:00+08:00", true, "", "", "")
	idTrashed := insertAsset(alice.ID, "OLD_trash.jpg", "IMAGE", "2026-01-01T00:00:00Z", false, "Canon", "R6", "RF 50mm")
	idTombstone := insertAsset(alice.ID, "GONE_tomb.jpg", "IMAGE", "2026-01-02T00:00:00Z", false, "Nikon", "Z6", "Z 40mm")
	idBob := insertAsset(bob.ID, "BOB_secret.jpg", "IMAGE", "2026-04-01T10:00:00Z", true, "Leica", "Q3", "Summilux 28")

	if _, err := store.DeleteAssets(ctx, alice.ID, []string{idTrashed}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeleteAssets(ctx, alice.ID, []string{idTombstone}, true); err != nil {
		t.Fatal(err)
	}

	// Default search excludes Trashed Asset, Tombstone, and other user's assets.
	// Note timezone comparison: idVideo (22:00+08:00 = 14:00Z) < idSony (14:30:00.5Z) > idApple (Mar 10).
	code, resp := postSearch(t, srv, aliceAuth, `{}`)
	if code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}
	ids, nextPage := searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idSony, idVideo, idApple}) {
		t.Fatalf("default order/filter mismatch: got %v want [%s %s %s]", ids, idSony, idVideo, idApple)
	}
	if nextPage != nil {
		t.Fatalf("expected nextPage=nil, got %v", nextPage)
	}
	if resp["assets"].(map[string]any)["count"] != float64(3) {
		t.Fatalf("expected count=3, got %v", resp["assets"].(map[string]any)["count"])
	}

	// withDeleted=true includes Trashed Asset, NEVER Tombstone.
	_, resp = postSearch(t, srv, aliceAuth, `{"withDeleted": true}`)
	ids, _ = searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idSony, idVideo, idApple, idTrashed}) {
		t.Fatalf("withDeleted mismatch: got %v", ids)
	}
	_ = idBob

	// Wildcard escaping on originalFileName (% and _ must match literally).
	_, resp = postSearch(t, srv, aliceAuth, `{"originalFileName": "DSC%1"}`)
	ids, _ = searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idSony}) {
		t.Fatalf("literal %% escape mismatch: got %v", ids)
	}
	_, resp = postSearch(t, srv, aliceAuth, `{"originalFileName": "IMG_"}`)
	ids, _ = searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idApple}) {
		t.Fatalf("literal _ escape mismatch: got %v", ids)
	}

	// Top-level combined filters: type + isFavorite + date range.
	_, resp = postSearch(t, srv, aliceAuth, `{"type":"VIDEO","isFavorite":true,"takenAfter":"2026-05-01","takenBefore":"2026-05-01"}`)
	ids, _ = searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idVideo}) {
		t.Fatalf("combined filter mismatch: got %v", ids)
	}

	// Top-level make/model/lensModel and null match.
	_, resp = postSearch(t, srv, aliceAuth, `{"make":"Apple","model":"iPhone 16 Pro","lensModel":"24mm f/1.78"}`)
	ids, _ = searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idApple}) {
		t.Fatalf("camera top-level filter mismatch: got %v", ids)
	}
	_, resp = postSearch(t, srv, aliceAuth, `{"make":null}`)
	ids, _ = searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idVideo}) {
		t.Fatalf("make=null mismatch: got %v", ids)
	}

	// Structured v4.0.1 filter operators + orderBy.
	_, resp = postSearch(t, srv, aliceAuth, `{
		"filter": {
			"originalFileName": {"startsWith": "IMG_"},
			"type": {"in": ["IMAGE"]},
			"isFavorite": {"eq": true},
			"make": {"eq": "Apple"},
			"takenAt": {"gte": "2026-03-01T00:00:00Z", "lt": "2026-04-01T00:00:00Z"}
		},
		"orderBy": {"field": "localDateTime", "direction": "asc"}
	}`)
	ids, _ = searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idApple}) {
		t.Fatalf("structured filter mismatch: got %v", ids)
	}

	// Structured filter trashedAt ne null returns only Trashed Asset (no Tombstone).
	_, resp = postSearch(t, srv, aliceAuth, `{"filter":{"trashedAt":{"ne":null}}}`)
	ids, _ = searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idTrashed}) {
		t.Fatalf("trashedAt ne null mismatch: got %v", ids)
	}

	// Pagination with size=2.
	_, resp = postSearch(t, srv, aliceAuth, `{"size":2,"page":1,"order":"asc"}`)
	ids, nextPage = searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idApple, idVideo}) || nextPage != "2" {
		t.Fatalf("page 1 mismatch: ids=%v nextPage=%v", ids, nextPage)
	}
	_, resp = postSearch(t, srv, aliceAuth, `{"size":2,"page":2,"order":"asc"}`)
	ids, nextPage = searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idSony}) || nextPage != nil {
		t.Fatalf("page 2 mismatch: ids=%v nextPage=%v", ids, nextPage)
	}

	// Validation errors.
	if code, _ = postSearch(t, srv, aliceAuth, `{"size":1001}`); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for size=1001, got %d", code)
	}
	if code, _ = postSearch(t, srv, aliceAuth, `{"size":0}`); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for size=0, got %d", code)
	}
	if code, _ = postSearch(t, srv, aliceAuth, `{"page":0}`); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for page=0, got %d", code)
	}
	if code, _ = postSearch(t, srv, aliceAuth, `{"type":"INVALID"}`); code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid type, got %d", code)
	}

	// Suggestions: invalid/missing type -> 400.
	if code := doJSON(t, srv.Handler(), http.MethodGet, "/api/search/suggestions", "", nil, aliceAuth).Code; code != http.StatusBadRequest {
		t.Fatalf("missing type expected 400, got %d", code)
	}
	if code := doJSON(t, srv.Handler(), http.MethodGet, "/api/search/suggestions?type=bogus", "", nil, aliceAuth).Code; code != http.StatusBadRequest {
		t.Fatalf("invalid type expected 400, got %d", code)
	}

	// Suggestions: geo enums return [].
	for _, geo := range []string{"country", "state", "city"} {
		rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/search/suggestions?type="+geo, "", nil, aliceAuth)
		if rr.Code != http.StatusOK {
			t.Fatalf("geo %s expected 200, got %d", geo, rr.Code)
		}
		var arr []string
		if err := json.Unmarshal(rr.Body.Bytes(), &arr); err != nil || len(arr) != 0 {
			t.Fatalf("geo %s expected [], got %s", geo, rr.Body.String())
		}
	}

	// Suggestions: camera-make / camera-model / camera-lens-model exclude trashed, tombstone, and Bob.
	readSug := func(path string) []string {
		t.Helper()
		rr := doJSON(t, srv.Handler(), http.MethodGet, path, "", nil, aliceAuth)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d: %s", path, rr.Code, rr.Body.String())
		}
		var arr []string
		if err := json.Unmarshal(rr.Body.Bytes(), &arr); err != nil {
			t.Fatalf("decode suggestions: %v", err)
		}
		return arr
	}
	if got := readSug("/api/search/suggestions?type=camera-make"); !reflect.DeepEqual(got, []string{"Apple", "Sony"}) {
		t.Fatalf("camera-make mismatch: %v", got)
	}
	if got := readSug("/api/search/suggestions?type=camera-model&make=Sony"); !reflect.DeepEqual(got, []string{"A7M4"}) {
		t.Fatalf("camera-model cascade mismatch: %v", got)
	}
	if got := readSug("/api/search/suggestions?type=camera-lens-model&make=Apple&model=iPhone%2016%20Pro"); !reflect.DeepEqual(got, []string{"24mm f/1.78"}) {
		t.Fatalf("camera-lens-model cascade mismatch: %v", got)
	}

	// Bob sees only his own suggestions.
	rrBob := doJSON(t, srv.Handler(), http.MethodGet, "/api/search/suggestions?type=camera-make", "", nil, bobAuth)
	var bobMakes []string
	if err := json.Unmarshal(rrBob.Body.Bytes(), &bobMakes); err != nil || !reflect.DeepEqual(bobMakes, []string{"Leica"}) {
		t.Fatalf("bob camera-make mismatch: %v (err=%v)", bobMakes, err)
	}
}

func TestSearchMetadataByDescription(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	alice := seedAdmin(t, store, "search-desc@example.com", "Pass1234!")
	tok := loginUser(t, srv, alice.Email, "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	ctx := context.Background()
	makeAsset := func(name, dt, desc string, vis string, b byte) string {
		t.Helper()
		sum := make([]byte, 20)
		sum[0] = b
		a, _, err := store.CreateAsset(ctx, db.Asset{
			OwnerID:          alice.ID,
			Type:             "IMAGE",
			OriginalPath:     "2026/" + name,
			OriginalFileName: name,
			Checksum:         sum,
			FileCreatedAt:    dt,
			FileModifiedAt:   dt,
			LocalDateTime:    dt,
			Visibility:       vis,
		}, db.AssetExif{Description: desc})
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}

	idSunset := makeAsset("IMG_1001.jpg", "2026-06-01T10:00:00Z", "Summer Sunset 100% 海边", "timeline", 1)
	idReceipt := makeAsset("RECEIPT_01.jpg", "2026-06-02T10:00:00Z", "Coffee receipt", "archive", 2)
	idPlain := makeAsset("sunset_file.jpg", "2026-06-03T10:00:00Z", "", "timeline", 3)

	// Top-level description matches case-insensitively and escapes LIKE wildcards.
	_, resp := postSearch(t, srv, auth, `{"description":"sunset 100%"}`)
	ids, _ := searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idSunset}) {
		t.Fatalf("top-level description filter mismatch: got %v want [%s]", ids, idSunset)
	}

	// originalFileName keeps pure filename semantics (must NOT match description text).
	_, resp = postSearch(t, srv, auth, `{"originalFileName":"海边"}`)
	ids, _ = searchIDs(t, resp)
	if len(ids) != 0 {
		t.Fatalf("originalFileName must not match description, got %v", ids)
	}
	_, resp = postSearch(t, srv, auth, `{"originalFileName":"sunset"}`)
	ids, _ = searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idPlain}) {
		t.Fatalf("originalFileName must match filename only, got %v want [%s]", ids, idPlain)
	}

	// Structured filter.description overrides top-level description and includes archived items.
	_, resp = postSearch(t, srv, auth, `{"description":"nonexistent","filter":{"description":{"like":"%coffee%"}}}`)
	ids, _ = searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idReceipt}) {
		t.Fatalf("structured filter.description like mismatch: got %v want [%s]", ids, idReceipt)
	}
	_, resp = postSearch(t, srv, auth, `{"filter":{"description":{"eq":null}}}`)
	ids, _ = searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idPlain}) {
		t.Fatalf("structured filter.description eq null mismatch: got %v want [%s]", ids, idPlain)
	}
	_, resp = postSearch(t, srv, auth, `{"filter":{"description":{"ne":null}}}`)
	ids, _ = searchIDs(t, resp)
	if !reflect.DeepEqual(ids, []string{idReceipt, idSunset}) {
		t.Fatalf("structured filter.description ne null mismatch: got %v", ids)
	}
}

func postLargeAssets(t *testing.T, srv *Server, headers map[string]string, rawQuery string) (int, []map[string]any) {
	t.Helper()
	path := "/api/search/large-assets"
	if rawQuery != "" {
		path += "?" + rawQuery
	}
	rr := doJSON(t, srv.Handler(), http.MethodPost, path, "", nil, headers)
	if rr.Code != http.StatusOK {
		return rr.Code, nil
	}
	var out []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode large-assets response: %v body=%s", err, rr.Body.String())
	}
	return rr.Code, out
}

func largeAssetIDs(items []map[string]any) []string {
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it["id"].(string)
	}
	return ids
}

func TestSearchLargeAssets(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	alice := seedAdmin(t, store, "large-a@example.com", "Pass1234!")
	bob := seedAdmin(t, store, "large-b@example.com", "Pass1234!")
	aliceTok := loginUser(t, srv, alice.Email, "Pass1234!")
	bobTok := loginUser(t, srv, bob.Email, "Pass1234!")
	aliceAuth := map[string]string{"Authorization": "Bearer " + aliceTok}
	_ = bobTok

	// 401 unauthenticated.
	if code, _ := postLargeAssets(t, srv, nil, ""); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated expected 401, got %d", code)
	}

	// API key permission enforcement: requires asset.read.
	rrNoPerm := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", map[string]any{
		"name":        "no-asset-read",
		"permissions": []string{"album.read"},
	}, aliceAuth)
	if rrNoPerm.Code != http.StatusCreated {
		t.Fatalf("create no-perm key failed: %d %s", rrNoPerm.Code, rrNoPerm.Body.String())
	}
	noPermSecret := decodeMap(t, rrNoPerm)["secret"].(string)
	if code, _ := postLargeAssets(t, srv, map[string]string{"x-api-key": noPermSecret}, ""); code != http.StatusForbidden {
		t.Fatalf("key without asset.read expected 403, got %d", code)
	}

	rrReadPerm := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", map[string]any{
		"name":        "with-asset-read",
		"permissions": []string{"asset.read"},
	}, aliceAuth)
	if rrReadPerm.Code != http.StatusCreated {
		t.Fatalf("create read key failed: %d %s", rrReadPerm.Code, rrReadPerm.Body.String())
	}
	readSecret := decodeMap(t, rrReadPerm)["secret"].(string)
	if code, _ := postLargeAssets(t, srv, map[string]string{"x-api-key": readSecret}, ""); code != http.StatusOK {
		t.Fatalf("key with asset.read expected 200, got %d", code)
	}

	ctx := context.Background()
	insertAsset := func(ownerID, name, assetType, localDT, vis string, fav bool, sizeBytes *int64, exif db.AssetExif) string {
		t.Helper()
		id, err := db.NewUUIDv4()
		if err != nil {
			t.Fatal(err)
		}
		sum := make([]byte, 20)
		copy(sum, id)
		exif.FileSizeInByte = sizeBytes
		a, _, err := store.CreateAsset(ctx, db.Asset{
			ID:               id,
			OwnerID:          ownerID,
			Type:             assetType,
			OriginalPath:     "2026/" + name,
			OriginalFileName: name,
			Checksum:         sum,
			FileCreatedAt:    localDT,
			FileModifiedAt:   localDT,
			LocalDateTime:    localDT,
			IsFavorite:       fav,
			Visibility:       vis,
		}, exif)
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	sz := func(n int64) *int64 { return &n }

	idHugeVideo := insertAsset(alice.ID, "huge.mp4", "VIDEO", "2026-04-01T10:00:00Z", "timeline", true, sz(5000), db.AssetExif{
		City: "Shanghai", State: "Shanghai", Country: "China", Make: "Apple", Model: "iPhone 16", LensModel: "24mm",
	})
	idStackCover := insertAsset(alice.ID, "cover.jpg", "IMAGE", "2026-04-02T10:00:00Z", "timeline", false, sz(1000), db.AssetExif{
		City: "Beijing", State: "Beijing", Country: "China", Make: "Sony", Model: "A7M4", LensModel: "35mm",
	})
	idStackRaw := insertAsset(alice.ID, "raw_member.dng", "IMAGE", "2026-04-02T10:00:00Z", "timeline", false, sz(4000), db.AssetExif{
		City: "Beijing", State: "Beijing", Country: "China", Make: "Sony", Model: "A7M4", LensModel: "35mm",
	})
	idNoExifSize := insertAsset(alice.ID, "no_size.jpg", "IMAGE", "2026-04-03T10:00:00Z", "timeline", false, nil, db.AssetExif{})
	idHiddenCompanion := insertAsset(alice.ID, "live.mov", "VIDEO", "2026-04-01T10:00:00Z", "hidden", false, sz(9999), db.AssetExif{})
	idLocked := insertAsset(alice.ID, "secret.mp4", "VIDEO", "2026-04-04T10:00:00Z", "locked", false, sz(8888), db.AssetExif{})
	idTrashed := insertAsset(alice.ID, "trashed.mp4", "VIDEO", "2026-04-05T10:00:00Z", "timeline", false, sz(7777), db.AssetExif{})
	idTombstone := insertAsset(alice.ID, "tomb.mp4", "VIDEO", "2026-04-06T10:00:00Z", "timeline", false, sz(6666), db.AssetExif{})
	_ = insertAsset(bob.ID, "bob.mp4", "VIDEO", "2026-04-07T10:00:00Z", "timeline", false, sz(10000), db.AssetExif{})

	// Link Live Photo companion to idStackCover so isMotion=true matches idStackCover.
	if _, err := store.DB().ExecContext(ctx, `UPDATE assets SET live_photo_video_id = ? WHERE id = ?`, idHiddenCompanion, idStackCover); err != nil {
		t.Fatal(err)
	}
	// Group idStackCover (smaller cover) and idStackRaw (larger non-cover member) into a stack.
	if _, err := store.CreateStack(ctx, alice.ID, []string{idStackCover, idStackRaw}); err != nil {
		t.Fatal(err)
	}
	// Create album and tags for multi-value query filtering.
	alb1, err := store.CreateAlbum(ctx, alice.ID, "Trip1", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	alb2, err := store.CreateAlbum(ctx, alice.ID, "Trip2", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddAssetsToAlbum(ctx, alb1.ID, alice.ID, []string{idHugeVideo}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddAssetsToAlbum(ctx, alb2.ID, alice.ID, []string{idStackRaw}); err != nil {
		t.Fatal(err)
	}
	tag1, err := store.CreateTag(ctx, alice.ID, "work", "", "")
	if err != nil {
		t.Fatal(err)
	}
	tag2, err := store.CreateTag(ctx, alice.ID, "raw", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TagAssets(ctx, tag1.ID, alice.ID, []string{idHugeVideo, idStackRaw}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.TagAssets(ctx, tag2.ID, alice.ID, []string{idStackRaw}); err != nil {
		t.Fatal(err)
	}

	if _, err := store.DeleteAssets(ctx, alice.ID, []string{idTrashed}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeleteAssets(ctx, alice.ID, []string{idTombstone}, true); err != nil {
		t.Fatal(err)
	}
	// Set deterministic created_at / updated_at for time-range filtering.
	if _, err := store.DB().ExecContext(ctx, `UPDATE assets SET created_at = '2026-01-10T00:00:00Z', updated_at = '2026-02-10T00:00:00Z' WHERE id = ?`, idHugeVideo); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE assets SET created_at = '2026-03-10T00:00:00Z', updated_at = '2026-03-15T00:00:00Z' WHERE id = ?`, idStackRaw); err != nil {
		t.Fatal(err)
	}

	// Default order: size DESC, stacks EXPANDED (idStackRaw included even though non-cover),
	// NULL exif size last, excluding Tombstone, Trashed, hidden companion, Locked, and Bob.
	code, items := postLargeAssets(t, srv, aliceAuth, "")
	if code != http.StatusOK {
		t.Fatalf("default large-assets expected 200, got %d", code)
	}
	wantDefault := []string{idHugeVideo, idStackRaw, idStackCover, idNoExifSize}
	if got := largeAssetIDs(items); !reflect.DeepEqual(got, wantDefault) {
		t.Fatalf("default large-assets mismatch: got %v want %v", got, wantDefault)
	}

	// size and minFileSize.
	_, items = postLargeAssets(t, srv, aliceAuth, "size=2&minFileSize=1500")
	if got := largeAssetIDs(items); !reflect.DeepEqual(got, []string{idHugeVideo, idStackRaw}) {
		t.Fatalf("size+minFileSize mismatch: got %v", got)
	}

	// Geo & camera & type & favorite filters.
	_, items = postLargeAssets(t, srv, aliceAuth, "type=IMAGE&city=beijing&state=Beijing&country=CHINA&make=Sony&model=A7M4&lensModel=35mm")
	if got := largeAssetIDs(items); !reflect.DeepEqual(got, []string{idStackRaw, idStackCover}) {
		t.Fatalf("geo+camera filter mismatch: got %v", got)
	}
	_, items = postLargeAssets(t, srv, aliceAuth, "isFavorite=true")
	if got := largeAssetIDs(items); !reflect.DeepEqual(got, []string{idHugeVideo}) {
		t.Fatalf("isFavorite mismatch: got %v", got)
	}

	// isMotion, isNotInAlbum, multi-value albumIds & tagIds.
	_, items = postLargeAssets(t, srv, aliceAuth, "isMotion=true")
	if got := largeAssetIDs(items); !reflect.DeepEqual(got, []string{idStackCover}) {
		t.Fatalf("isMotion mismatch: got %v", got)
	}
	_, items = postLargeAssets(t, srv, aliceAuth, "isNotInAlbum=true")
	if got := largeAssetIDs(items); !reflect.DeepEqual(got, []string{idStackCover, idNoExifSize}) {
		t.Fatalf("isNotInAlbum mismatch: got %v", got)
	}
	_, items = postLargeAssets(t, srv, aliceAuth, "albumIds="+alb1.ID+"&albumIds="+alb2.ID)
	if got := largeAssetIDs(items); !reflect.DeepEqual(got, []string{idHugeVideo, idStackRaw}) {
		t.Fatalf("multi albumIds mismatch: got %v", got)
	}
	_, items = postLargeAssets(t, srv, aliceAuth, "tagIds="+tag1.ID+"&tagIds="+tag2.ID)
	if got := largeAssetIDs(items); !reflect.DeepEqual(got, []string{idStackRaw}) {
		t.Fatalf("multi tagIds mismatch: got %v", got)
	}

	// withDeleted=true includes Trashed, NEVER Tombstone or Locked.
	_, items = postLargeAssets(t, srv, aliceAuth, "withDeleted=true")
	if got := largeAssetIDs(items); !reflect.DeepEqual(got, []string{idTrashed, idHugeVideo, idStackRaw, idStackCover, idNoExifSize}) {
		t.Fatalf("withDeleted mismatch: got %v", got)
	}

	// Time range filters.
	_, items = postLargeAssets(t, srv, aliceAuth, "createdAfter=2026-01-01&createdBefore=2026-01-31&updatedAfter=2026-02-01&updatedBefore=2026-02-28&takenAfter=2026-04-01&takenBefore=2026-04-01")
	if got := largeAssetIDs(items); !reflect.DeepEqual(got, []string{idHugeVideo}) {
		t.Fatalf("time range mismatch: got %v", got)
	}
	_, items = postLargeAssets(t, srv, aliceAuth, "trashedAfter=2020-01-01&trashedBefore=2030-01-01")
	if got := largeAssetIDs(items); !reflect.DeepEqual(got, []string{idTrashed}) {
		t.Fatalf("trashed range mismatch: got %v", got)
	}

	// Locked asset isolation: 403 when un-elevated, 200 after PIN elevation.
	if code, _ := postLargeAssets(t, srv, aliceAuth, "visibility=locked"); code != http.StatusForbidden {
		t.Fatalf("un-elevated visibility=locked expected 403, got %d", code)
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/pin-code", map[string]string{"pinCode": "123456"}, aliceAuth); rr.Code != http.StatusNoContent {
		t.Fatalf("setup pin failed: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doAuthJSON(t, srv.Handler(), http.MethodPost, "/api/auth/session/unlock", map[string]string{"pinCode": "123456"}, aliceAuth); rr.Code != http.StatusNoContent {
		t.Fatalf("unlock failed: %d %s", rr.Code, rr.Body.String())
	}
	code, items = postLargeAssets(t, srv, aliceAuth, "visibility=locked")
	if code != http.StatusOK {
		t.Fatalf("elevated visibility=locked expected 200, got %d", code)
	}
	if got := largeAssetIDs(items); !reflect.DeepEqual(got, []string{idLocked}) {
		t.Fatalf("elevated locked mismatch: got %v want [%s]", got, idLocked)
	}

	// Validation errors -> 400.
	badQueries := []string{
		"size=0",
		"size=1001",
		"size=abc",
		"minFileSize=-1",
		"minFileSize=abc",
		"type=BOGUS",
		"visibility=bogus",
		"isFavorite=maybe",
		"isMotion=1",
		"isNotInAlbum=nope",
		"withDeleted=yes",
		"createdAfter=not-a-date",
		"takenBefore=not-a-date",
		"updatedAfter=not-a-date",
		"trashedBefore=not-a-date",
	}
	for _, bq := range badQueries {
		if code, _ := postLargeAssets(t, srv, aliceAuth, bq); code != http.StatusBadRequest {
			t.Fatalf("query %q expected 400, got %d", bq, code)
		}
	}
}
