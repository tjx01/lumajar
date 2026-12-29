package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestTagsCRUDHierarchyCascadeAndAssetPurge(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	h := srv.Handler()
	admin := seedAdmin(t, store, "tags@example.com", "TagsPass123!")
	auth := loginCookieHeader(t, h, admin.Email, "TagsPass123!")

	a1 := seedStackAsset(t, store, admin.ID, "t1.jpg", "2026-12-11T10:00:00Z", "timeline", "")
	a2 := seedStackAsset(t, store, admin.ID, "t2.jpg", "2026-12-11T10:00:05Z", "timeline", "")
	aTrashed := seedStackAsset(t, store, admin.ID, "trashed.jpg", "2026-12-11T10:00:10Z", "timeline", "")
	aHidden := seedStackAsset(t, store, admin.ID, "hidden.mov", "2026-12-11T10:00:15Z", "hidden", "")
	aTomb := seedStackAsset(t, store, admin.ID, "tomb.jpg", "2026-12-11T10:00:20Z", "timeline", "")

	// Soft-delete aTrashed, force-delete aTomb to tombstone.
	if _, err := store.DeleteAssets(context.Background(), admin.ID, []string{aTrashed.ID}, false); err != nil {
		t.Fatalf("soft-delete aTrashed: %v", err)
	}
	if _, err := store.DeleteAssets(context.Background(), admin.ID, []string{aTomb.ID}, true); err != nil {
		t.Fatalf("force-delete aTomb: %v", err)
	}

	// POST /api/tags rejects "/" in name and bad hex colors.
	for _, body := range []map[string]any{
		{"name": "Travel/Japan"},
		{"name": "   "},
		{"name": nil},
		{"name": "Valid", "color": "not-a-color"},
		{"name": "Valid", "color": "#12"},
	} {
		rr := doJSON(t, h, http.MethodPost, "/api/tags", "127.0.0.1:1", body, auth)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("POST /api/tags body=%v expected 400, got %d: %s", body, rr.Code, rr.Body.String())
		}
	}

	// POST /api/tags without color/parentId must omit both keys (not null).
	rr := doJSON(t, h, http.MethodPost, "/api/tags", "127.0.0.1:1", map[string]any{"name": "Family"}, auth)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create Family failed: %d %s", rr.Code, rr.Body.String())
	}
	rawBody := rr.Body.String()
	if strings.Contains(rawBody, `"color"`) || strings.Contains(rawBody, `"parentId"`) {
		t.Fatalf("expected empty color/parentId omitted from TagResponseDto, got %s", rawBody)
	}
	family := decodeMap(t, rr)
	familyID := family["id"].(string)

	// Duplicate case-insensitive rejected with 400.
	rr = doJSON(t, h, http.MethodPost, "/api/tags", "127.0.0.1:1", map[string]any{"name": "family"}, auth)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for duplicate tag, got %d: %s", rr.Code, rr.Body.String())
	}

	// PUT /api/tags creates slash hierarchy idempotently and cleans whitespace/empty segments.
	rr = doJSON(t, h, http.MethodPut, "/api/tags", "127.0.0.1:1", map[string]any{
		"tags": []string{"  Travel / Japan / Kyoto  ", "/Travel/Japan/Osaka/"},
	}, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /api/tags failed: %d %s", rr.Code, rr.Body.String())
	}
	var upserted []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &upserted); err != nil {
		t.Fatalf("decode upserted tags: %v", err)
	}
	if len(upserted) != 4 {
		t.Fatalf("expected 4 unique tags (Travel, Japan, Kyoto, Osaka), got %d: %s", len(upserted), rr.Body.String())
	}
	byValue := make(map[string]map[string]any)
	for _, tg := range upserted {
		byValue[tg["value"].(string)] = tg
	}
	travelID := byValue["Travel"]["id"].(string)
	japanID := byValue["Travel/Japan"]["id"].(string)
	kyotoID := byValue["Travel/Japan/Kyoto"]["id"].(string)
	osakaID := byValue["Travel/Japan/Osaka"]["id"].(string)
	if byValue["Travel/Japan"]["parentId"] != travelID {
		t.Fatalf("expected Japan parentId=%s, got %v", travelID, byValue["Travel/Japan"]["parentId"])
	}

	// Tag a1 with Kyoto, verify rejecting trashed/hidden/tombstone and duplicate.
	rr = doJSON(t, h, http.MethodPut, "/api/tags/"+kyotoID+"/assets", "127.0.0.1:1", map[string]any{
		"ids": []string{a1.ID, a1.ID, aTrashed.ID, aHidden.ID, aTomb.ID},
	}, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /api/tags/{id}/assets failed: %d %s", rr.Code, rr.Body.String())
	}
	var bulkRes []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &bulkRes); err != nil {
		t.Fatalf("decode bulkRes: %v", err)
	}
	if len(bulkRes) != 5 {
		t.Fatalf("expected 5 results, got %d", len(bulkRes))
	}
	if bulkRes[0]["success"] != true || bulkRes[1]["error"] != "duplicate" ||
		bulkRes[2]["error"] != "not_found" || bulkRes[3]["error"] != "not_found" || bulkRes[4]["error"] != "not_found" {
		t.Fatalf("unexpected tag assets results: %+v", bulkRes)
	}

	// Bulk tag & untag via /api/tags/assets ignores invalid targets.
	rr = doJSON(t, h, http.MethodPut, "/api/tags/assets", "127.0.0.1:1", map[string]any{
		"tagIds":   []string{familyID, osakaID},
		"assetIds": []string{a1.ID, a2.ID, aTrashed.ID, aHidden.ID, aTomb.ID},
	}, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT /api/tags/assets failed: %d %s", rr.Code, rr.Body.String())
	}
	if cnt := int(decodeMap(t, rr)["count"].(float64)); cnt != 4 {
		t.Fatalf("expected 4 new tag_asset rows, got %d", cnt)
	}

	// PATCH /api/tags/{id}: reject "/", null name, bad color; accept hex and clear with null.
	for _, bad := range []map[string]any{
		{"name": "A/B"},
		{"name": nil},
		{"color": "blue"},
	} {
		rr = doJSON(t, h, http.MethodPatch, "/api/tags/"+travelID, "127.0.0.1:1", bad, auth)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("PATCH /api/tags/{id} bad=%v expected 400, got %d: %s", bad, rr.Code, rr.Body.String())
		}
	}
	// Rename conflict with existing root tag Family.
	rr = doJSON(t, h, http.MethodPatch, "/api/tags/"+travelID, "127.0.0.1:1", map[string]any{"name": "family"}, auth)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on rename conflict, got %d: %s", rr.Code, rr.Body.String())
	}
	// Rename Travel -> Trip with color, verify descendant cascade and preservation of tag_assets.
	rr = doJSON(t, h, http.MethodPatch, "/api/tags/"+travelID, "127.0.0.1:1", map[string]any{
		"name":  "Trip",
		"color": "#4250af",
	}, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("PATCH rename Travel->Trip failed: %d %s", rr.Code, rr.Body.String())
	}
	trip := decodeMap(t, rr)
	if trip["value"] != "Trip" || trip["color"] != "#4250af" {
		t.Fatalf("unexpected updated Trip: %+v", trip)
	}
	// Clear color with null.
	rr = doJSON(t, h, http.MethodPatch, "/api/tags/"+travelID, "127.0.0.1:1", map[string]any{"color": nil}, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("PATCH clear color failed: %d %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), `"color"`) {
		t.Fatalf("expected color omitted after null clear, got %s", rr.Body.String())
	}
	// Verify descendant Kyoto value cascaded.
	rr = doJSON(t, h, http.MethodGet, "/api/tags/"+kyotoID, "127.0.0.1:1", nil, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET Kyoto failed: %d %s", rr.Code, rr.Body.String())
	}
	if v := decodeMap(t, rr)["value"]; v != "Trip/Japan/Kyoto" {
		t.Fatalf("expected cascaded value Trip/Japan/Kyoto, got %v", v)
	}

	// POST /api/tags/assets/search returns TagsForAssetsResponseDto[].
	rr = doJSON(t, h, http.MethodPost, "/api/tags/assets/search", "127.0.0.1:1", map[string]any{
		"assetIds": []string{a1.ID, a2.ID},
	}, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /api/tags/assets/search failed: %d %s", rr.Code, rr.Body.String())
	}
	var searchRes []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &searchRes); err != nil {
		t.Fatalf("decode searchRes: %v", err)
	}
	if len(searchRes) != 3 {
		t.Fatalf("expected 3 tag groups (Family, Kyoto, Osaka), got %d: %s", len(searchRes), rr.Body.String())
	}

	// Purge a2 -> verify tag_assets cleaned up.
	if _, err := store.DeleteAssets(context.Background(), admin.ID, []string{a2.ID}, true); err != nil {
		t.Fatalf("purge a2: %v", err)
	}
	var remainingCount int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM tag_assets WHERE asset_id = ?`, a2.ID).Scan(&remainingCount); err != nil {
		t.Fatalf("count tag_assets for purged a2: %v", err)
	}
	if remainingCount != 0 {
		t.Fatalf("expected 0 tag_assets for purged asset, got %d", remainingCount)
	}

	// DELETE /api/tags/{id} cascades children and tag_assets without deleting assets.
	rr = doJSON(t, h, http.MethodDelete, "/api/tags/"+travelID, "127.0.0.1:1", nil, auth)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("DELETE parent tag failed: %d %s", rr.Code, rr.Body.String())
	}
	for _, cid := range []string{japanID, kyotoID, osakaID} {
		rr = doJSON(t, h, http.MethodGet, "/api/tags/"+cid, "127.0.0.1:1", nil, auth)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("expected child tag %s cascaded to 404, got %d", cid, rr.Code)
		}
	}
	// Asset a1 must still exist and still have Family tag.
	rr = doJSON(t, h, http.MethodGet, "/api/assets/"+a1.ID, "127.0.0.1:1", nil, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("asset a1 missing after parent tag delete: %d", rr.Code)
	}
	a1Tags := decodeMap(t, rr)["tags"].([]any)
	if len(a1Tags) != 1 || a1Tags[0].(map[string]any)["id"] != familyID {
		t.Fatalf("expected only Family tag remaining on a1, got %+v", a1Tags)
	}

	// Bulk untag Family from a1.
	rr = doJSON(t, h, http.MethodDelete, "/api/tags/assets", "127.0.0.1:1", map[string]any{
		"tagIds":   []string{familyID},
		"assetIds": []string{a1.ID},
	}, auth)
	if rr.Code != http.StatusOK || int(decodeMap(t, rr)["count"].(float64)) != 1 {
		t.Fatalf("DELETE /api/tags/assets unexpected: %d %s", rr.Code, rr.Body.String())
	}
}

func TestTagsSearchTimelineSharedLinkAndAPIKeyPermissions(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	h := srv.Handler()
	admin := seedAdmin(t, store, "tagperm@example.com", "TagPermPass123!")
	auth := loginCookieHeader(t, h, admin.Email, "TagPermPass123!")

	a1 := seedStackAsset(t, store, admin.ID, "p1.jpg", "2026-12-12T10:00:00Z", "timeline", "")
	a2 := seedStackAsset(t, store, admin.ID, "p2.jpg", "2026-12-12T10:00:05Z", "timeline", "")
	a3 := seedStackAsset(t, store, admin.ID, "p3.jpg", "2026-12-12T10:00:10Z", "timeline", "")

	// Stack a1 (cover) and a2 (child).
	if _, err := store.CreateStack(context.Background(), admin.ID, []string{a1.ID, a2.ID}); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	t1, err := store.CreateTag(context.Background(), admin.ID, "T1", "", "")
	if err != nil {
		t.Fatalf("create T1: %v", err)
	}
	t2, err := store.CreateTag(context.Background(), admin.ID, "T2", "", "")
	if err != nil {
		t.Fatalf("create T2: %v", err)
	}

	// Tag a1 with [T1, T2], tag a2 (stack child!) with [T2], leave a3 untagged.
	if _, err := store.BulkTagAssets(context.Background(), admin.ID, []string{t1.ID, t2.ID}, []string{a1.ID}); err != nil {
		t.Fatalf("tag a1: %v", err)
	}
	if _, err := store.BulkTagAssets(context.Background(), admin.ID, []string{t2.ID}, []string{a2.ID}); err != nil {
		t.Fatalf("tag a2: %v", err)
	}

	// Timeline bucket filtered by tagId=t2 must NOT fold stack child a2 -> returns both a1 and a2.
	rr := doJSON(t, h, http.MethodGet, "/api/timeline/bucket?timeBucket=2026-12-01&tagId="+t2.ID, "127.0.0.1:1", nil, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("timeline bucket with tagId failed: %d %s", rr.Code, rr.Body.String())
	}
	ids := decodeMap(t, rr)["id"].([]any)
	if len(ids) != 2 {
		t.Fatalf("expected 2 unfolded assets under tagId=t2, got %v", ids)
	}
	// Unknown tagId returns 404.
	rr = doJSON(t, h, http.MethodGet, "/api/timeline/buckets?tagId=00000000-0000-4000-8000-000000000000", "127.0.0.1:1", nil, auth)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown tagId, got %d", rr.Code)
	}

	// Metadata search: top-level tagIds, filter.tagIds (all/any/none), filter.hasTags.
	searchCount := func(body map[string]any) int {
		t.Helper()
		rr := doJSON(t, h, http.MethodPost, "/api/search/metadata", "127.0.0.1:1", body, auth)
		if rr.Code != http.StatusOK {
			t.Fatalf("search failed for %v: %d %s", body, rr.Code, rr.Body.String())
		}
		return int(decodeMap(t, rr)["assets"].(map[string]any)["count"].(float64))
	}
	if n := searchCount(map[string]any{"tagIds": []string{t1.ID, t2.ID}, "withStacked": true}); n != 1 {
		t.Fatalf("top-level tagIds [t1,t2] expected 1, got %d", n)
	}
	if n := searchCount(map[string]any{"tagIds": nil, "withStacked": true}); n != 3 {
		t.Fatalf("top-level tagIds null expected 3, got %d", n)
	}
	if n := searchCount(map[string]any{"filter": map[string]any{"tagIds": map[string]any{"any": []string{t1.ID, t2.ID}}}, "withStacked": true}); n != 2 {
		t.Fatalf("filter.tagIds.any expected 2, got %d", n)
	}
	if n := searchCount(map[string]any{"filter": map[string]any{"tagIds": map[string]any{"all": []string{t1.ID, t2.ID}}}, "withStacked": true}); n != 1 {
		t.Fatalf("filter.tagIds.all expected 1, got %d", n)
	}
	if n := searchCount(map[string]any{"filter": map[string]any{"tagIds": map[string]any{"none": []string{t1.ID}}}, "withStacked": true}); n != 2 {
		t.Fatalf("filter.tagIds.none expected 2, got %d", n)
	}
	if n := searchCount(map[string]any{"filter": map[string]any{"hasTags": map[string]any{"eq": true}}, "withStacked": true}); n != 2 {
		t.Fatalf("filter.hasTags=true expected 2, got %d", n)
	}
	if n := searchCount(map[string]any{"filter": map[string]any{"hasTags": map[string]any{"eq": false}}, "withStacked": true}); n != 1 {
		t.Fatalf("filter.hasTags=false expected 1, got %d", n)
	}

	// Anonymous SharedLink strips private tags: [] on both /shared-links/me and /assets/{id}.
	slRR := doJSON(t, h, http.MethodPost, "/api/shared-links", "127.0.0.1:1", map[string]any{
		"type":     "INDIVIDUAL",
		"assetIds": []string{a1.ID},
	}, auth)
	if slRR.Code != http.StatusCreated {
		t.Fatalf("create shared link failed: %d %s", slRR.Code, slRR.Body.String())
	}
	slKey := decodeMap(t, slRR)["key"].(string)

	rr = doJSON(t, h, http.MethodGet, "/api/assets/"+a1.ID+"?key="+slKey, "127.0.0.1:1", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("anonymous GET /api/assets/{id} failed: %d %s", rr.Code, rr.Body.String())
	}
	anonTags := decodeMap(t, rr)["tags"].([]any)
	if len(anonTags) != 0 {
		t.Fatalf("expected anonymous GET /api/assets/{id} to strip tags to [], got %+v", anonTags)
	}

	rr = doJSON(t, h, http.MethodGet, "/api/shared-links/me?key="+slKey, "127.0.0.1:1", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("anonymous GET /api/shared-links/me failed: %d %s", rr.Code, rr.Body.String())
	}
	slAssets := decodeMap(t, rr)["assets"].([]any)
	if len(slAssets) != 1 || len(slAssets[0].(map[string]any)["tags"].([]any)) != 0 {
		t.Fatalf("expected anonymous /shared-links/me to strip tags to [], got %+v", slAssets)
	}

	// API key permission matrix.
	createKey := func(perms ...string) map[string]string {
		rr := doJSON(t, h, http.MethodPost, "/api/api-keys", "127.0.0.1:1", map[string]any{
			"name":        strings.Join(perms, ","),
			"permissions": perms,
		}, auth)
		if rr.Code != http.StatusCreated {
			t.Fatalf("create api key %v failed: %d %s", perms, rr.Code, rr.Body.String())
		}
		return map[string]string{"x-api-key": decodeMap(t, rr)["secret"].(string)}
	}

	roKey := createKey("tag.read", "asset.read")
	createTagKey := createKey("tag.create")
	updateTagKey := createKey("tag.update")
	deleteTagKey := createKey("tag.delete")
	assetTagKey := createKey("tag.asset")

	// Read-only API key passes GET /api/tags and POST /api/tags/assets/search, blocked on writes.
	if rr := doJSON(t, h, http.MethodGet, "/api/tags", "127.0.0.1:1", nil, roKey); rr.Code != http.StatusOK {
		t.Fatalf("roKey GET /api/tags expected 200, got %d", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodPost, "/api/tags/assets/search", "127.0.0.1:1", map[string]any{"assetIds": []string{a1.ID}}, roKey); rr.Code != http.StatusOK {
		t.Fatalf("roKey POST /api/tags/assets/search expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	for _, ep := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/api/tags", map[string]any{"name": "X"}},
		{http.MethodPut, "/api/tags", map[string]any{"tags": []string{"X"}}},
		{http.MethodPatch, "/api/tags/" + t1.ID, map[string]any{"name": "X"}},
		{http.MethodDelete, "/api/tags/" + t1.ID, nil},
		{http.MethodPut, "/api/tags/assets", map[string]any{"tagIds": []string{t1.ID}, "assetIds": []string{a3.ID}}},
		{http.MethodPut, "/api/tags/" + t1.ID + "/assets", map[string]any{"ids": []string{a3.ID}}},
	} {
		if rr := doJSON(t, h, ep.method, ep.path, "127.0.0.1:1", ep.body, roKey); rr.Code != http.StatusForbidden {
			t.Fatalf("roKey %s %s expected 403, got %d", ep.method, ep.path, rr.Code)
		}
	}

	// tag.create
	if rr := doJSON(t, h, http.MethodPost, "/api/tags", "127.0.0.1:1", map[string]any{"name": "ByKey"}, createTagKey); rr.Code != http.StatusCreated {
		t.Fatalf("tag.create POST /api/tags expected 201, got %d: %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, h, http.MethodPut, "/api/tags", "127.0.0.1:1", map[string]any{"tags": []string{"ByKey2"}}, createTagKey); rr.Code != http.StatusOK {
		t.Fatalf("tag.create PUT /api/tags expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, h, http.MethodPatch, "/api/tags/"+t1.ID, "127.0.0.1:1", map[string]any{"name": "Nope"}, createTagKey); rr.Code != http.StatusForbidden {
		t.Fatalf("tag.create PATCH expected 403, got %d", rr.Code)
	}

	// tag.update
	if rr := doJSON(t, h, http.MethodPatch, "/api/tags/"+t1.ID, "127.0.0.1:1", map[string]any{"color": "#112233"}, updateTagKey); rr.Code != http.StatusOK {
		t.Fatalf("tag.update PATCH expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, h, http.MethodDelete, "/api/tags/"+t1.ID, "127.0.0.1:1", nil, updateTagKey); rr.Code != http.StatusForbidden {
		t.Fatalf("tag.update DELETE expected 403, got %d", rr.Code)
	}

	// tag.asset
	if rr := doJSON(t, h, http.MethodPut, "/api/tags/"+t1.ID+"/assets", "127.0.0.1:1", map[string]any{"ids": []string{a3.ID}}, assetTagKey); rr.Code != http.StatusOK {
		t.Fatalf("tag.asset PUT /tags/{id}/assets expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, h, http.MethodDelete, "/api/tags/"+t1.ID+"/assets", "127.0.0.1:1", map[string]any{"ids": []string{a3.ID}}, assetTagKey); rr.Code != http.StatusOK {
		t.Fatalf("tag.asset DELETE /tags/{id}/assets expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, h, http.MethodPut, "/api/tags/assets", "127.0.0.1:1", map[string]any{"tagIds": []string{t1.ID}, "assetIds": []string{a3.ID}}, assetTagKey); rr.Code != http.StatusOK {
		t.Fatalf("tag.asset PUT /tags/assets expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, h, http.MethodDelete, "/api/tags/assets", "127.0.0.1:1", map[string]any{"tagIds": []string{t1.ID}, "assetIds": []string{a3.ID}}, assetTagKey); rr.Code != http.StatusOK {
		t.Fatalf("tag.asset DELETE /tags/assets expected 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, h, http.MethodPost, "/api/tags", "127.0.0.1:1", map[string]any{"name": "Nope"}, assetTagKey); rr.Code != http.StatusForbidden {
		t.Fatalf("tag.asset POST /api/tags expected 403, got %d", rr.Code)
	}

	// tag.delete
	if rr := doJSON(t, h, http.MethodDelete, "/api/tags/"+t2.ID, "127.0.0.1:1", nil, deleteTagKey); rr.Code != http.StatusNoContent {
		t.Fatalf("tag.delete DELETE expected 204, got %d: %s", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, h, http.MethodPatch, "/api/tags/"+t1.ID, "127.0.0.1:1", map[string]any{"name": "Nope"}, deleteTagKey); rr.Code != http.StatusForbidden {
		t.Fatalf("tag.delete PATCH expected 403, got %d", rr.Code)
	}

	// SPA whitelist for /tags and single-segment /tags/:id.
	for _, tc := range []struct {
		path string
		code int
	}{
		{"/tags", http.StatusOK},
		{"/tags/" + t1.ID, http.StatusOK},
		{"/tags/a/b", http.StatusNotFound},
	} {
		if rr := doJSON(t, h, http.MethodGet, tc.path, "127.0.0.1:1", nil, nil); rr.Code != tc.code {
			t.Fatalf("SPA GET %s expected %d, got %d", tc.path, tc.code, rr.Code)
		}
	}
}
