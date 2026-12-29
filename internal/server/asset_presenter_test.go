package server

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/tjx01/lumajar/internal/db"
)

func TestAssetPresenterOpenAPIShapeAndPrivacy(t *testing.T) {
	srv, store, owner, tok, _ := newSharedLinksTestEnv(t, nil)
	ctx := context.Background()
	auth := map[string]string{"Authorization": "Bearer " + tok}

	a1 := seedTestAsset(t, srv, store, owner.ID, "trip/p1.jpg", makeTestJPEG(t, 1), "", "timeline", "")
	a2 := seedTestAsset(t, srv, store, owner.ID, "trip/p2.jpg", makeTestJPEG(t, 2), "", "timeline", "")

	// Attach stack, tag, and metadata to a1.
	st, err := store.CreateStack(ctx, owner.ID, []string{a1.ID, a2.ID})
	if err != nil {
		t.Fatalf("create stack: %v", err)
	}
	tag, err := store.CreateTag(ctx, owner.ID, "travel", "", "")
	if err != nil {
		t.Fatalf("create tag: %v", err)
	}
	if _, err := store.TagAssets(ctx, tag.ID, owner.ID, []string{a1.ID}); err != nil {
		t.Fatalf("tag asset: %v", err)
	}
	if _, _, err := store.UpsertAssetMetadataBulk(ctx, owner.ID, []db.AssetMetadataUpsertItem{
		{AssetID: a1.ID, Key: "note", ValueJSON: `{"ok":true}`},
	}, false); err != nil {
		t.Fatalf("upsert metadata: %v", err)
	}

	// Verify slab/owner dedup & exact JSON shape directly on presentAssets.
	asset1, exif1, owner1, err := store.GetAsset(ctx, a1.ID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	asset2, exif2, owner2, err := store.GetAsset(ctx, a2.ID, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	rows := []db.SearchAssetRow{
		{Asset: asset1, Exif: exif1, Owner: owner1},
		{Asset: asset2, Exif: exif2, Owner: owner2},
	}

	dtos := srv.presentAssets(ctx, owner.ID, rows, presentOptions{})
	if len(dtos) != 2 {
		t.Fatalf("expected 2 DTOs, got %d", len(dtos))
	}
	if dtos[0].Owner != dtos[1].Owner {
		t.Fatal("expected same owner pointer to be reused across assets")
	}
	rawAuth, err := json.Marshal(dtos[0])
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(rawAuth, &m); err != nil {
		t.Fatal(err)
	}

	// Nullable required/contract fields must be explicitly present (even as null).
	for _, k := range []string{
		"checksum", "createdAt", "duplicateId", "duration", "exifInfo",
		"fileCreatedAt", "fileModifiedAt", "hasMetadata", "height", "id",
		"isArchived", "isEdited", "isFavorite", "isOffline", "isTrashed",
		"libraryId", "livePhotoVideoId", "localDateTime", "originalFileName",
		"originalMimeType", "originalPath", "owner", "ownerId", "people",
		"stack", "tags", "thumbhash", "type", "updatedAt", "visibility", "width",
	} {
		if _, ok := m[k]; !ok {
			t.Fatalf("missing required/explicit-null key %q in AssetResponseDto", k)
		}
	}
	if _, hasExt := m["externalLibrary"]; hasExt {
		t.Fatal("externalLibrary should be omitted when empty")
	}
	if people, ok := m["people"].([]any); !ok || len(people) != 0 {
		t.Fatalf("people must be empty array [], got %#v", m["people"])
	}
	if tags, ok := m["tags"].([]any); !ok || len(tags) != 1 {
		t.Fatalf("expected 1 tag, got %#v", m["tags"])
	}
	if m["hasMetadata"] != true {
		t.Fatalf("expected hasMetadata=true, got %#v", m["hasMetadata"])
	}
	stackMap, ok := m["stack"].(map[string]any)
	if !ok || stackMap["id"] != st.ID || stackMap["assetCount"] != float64(2) {
		t.Fatalf("unexpected stack dto: %#v", m["stack"])
	}

	// owner must contain strictly the 6 standard fields (no hasProfileImage).
	ownerMap := m["owner"].(map[string]any)
	wantOwnerKeys := map[string]bool{
		"avatarColor": true, "email": true, "id": true,
		"name": true, "profileChangedAt": true, "profileImagePath": true,
	}
	if len(ownerMap) != len(wantOwnerKeys) {
		t.Fatalf("expected 6 owner keys, got %v", ownerMap)
	}
	for k := range wantOwnerKeys {
		if _, ok := ownerMap[k]; !ok {
			t.Fatalf("missing owner key %q", k)
		}
	}

	// exifInfo must contain strictly the 22 fields, with empty strings serialized as null.
	exifMap := m["exifInfo"].(map[string]any)
	wantExifKeys := []string{
		"city", "country", "dateTimeOriginal", "description", "exifImageHeight",
		"exifImageWidth", "exposureTime", "fNumber", "fileSizeInByte", "focalLength",
		"iso", "latitude", "lensModel", "longitude", "make", "model", "modifyDate",
		"orientation", "projectionType", "rating", "state", "timeZone",
	}
	if len(exifMap) != len(wantExifKeys) {
		t.Fatalf("expected 22 exifInfo keys, got %d: %v", len(exifMap), exifMap)
	}
	for _, k := range wantExifKeys {
		if _, ok := exifMap[k]; !ok {
			t.Fatalf("missing exifInfo key %q", k)
		}
	}
	if exifMap["city"] != nil || exifMap["projectionType"] != nil || exifMap["rating"] != nil {
		t.Fatalf("expected empty/unset exif fields to be null, got %v", exifMap)
	}

	// Anonymous presenter mode must strip hasMetadata, stack, and tags without DB queries.
	anonDTO := srv.presentAsset(ctx, owner.ID, asset1, exif1, owner1, presentOptions{Anonymous: true, OmitExif: true})
	if anonDTO.HasMetadata || anonDTO.Stack != nil || len(anonDTO.Tags) != 0 || anonDTO.ExifInfo != nil {
		t.Fatalf("anonymous DTO leaked private fields: %+v", anonDTO)
	}
	rawAnon, err := json.Marshal(anonDTO)
	if err != nil {
		t.Fatal(err)
	}
	var anonMap map[string]any
	if err := json.Unmarshal(rawAnon, &anonMap); err != nil {
		t.Fatal(err)
	}
	if _, hasExif := anonMap["exifInfo"]; hasExif {
		t.Fatal("exifInfo must be omitted when OmitExif=true")
	}
	if anonMap["stack"] != nil {
		t.Fatalf("anonymous stack must be explicit null, got %#v", anonMap["stack"])
	}
	if tags, ok := anonMap["tags"].([]any); !ok || len(tags) != 0 {
		t.Fatalf("anonymous tags must be empty array [], got %#v", anonMap["tags"])
	}

	// Create shared link (showMetadata=false) and verify HTTP anonymous endpoints + owner stability.
	slResp := decodeMap(t, doSharedReq(t, srv.Handler(), http.MethodPost, "/api/shared-links", map[string]any{
		"type":         "INDIVIDUAL",
		"assetIds":     []string{a1.ID},
		"showMetadata": false,
	}, auth))
	slKey := slResp["key"].(string)

	// Authenticated shared-link response enriches hasMetadata, stack, tags.
	authSLAsset := slResp["assets"].([]any)[0].(map[string]any)
	if authSLAsset["hasMetadata"] != true || authSLAsset["stack"] == nil || len(authSLAsset["tags"].([]any)) != 1 {
		t.Fatalf("authenticated shared link asset should be enriched, got %#v", authSLAsset)
	}

	// Anonymous /api/shared-links/me strips private fields while keeping the 6-key owner shape.
	anonSL := decodeMap(t, doSharedReq(t, srv.Handler(), http.MethodGet, "/api/shared-links/me?key="+slKey, nil, nil))
	anonSLAsset := anonSL["assets"].([]any)[0].(map[string]any)
	if anonSLAsset["hasMetadata"] != false || anonSLAsset["stack"] != nil || len(anonSLAsset["tags"].([]any)) != 0 {
		t.Fatalf("anonymous /shared-links/me leaked private fields: %#v", anonSLAsset)
	}
	if _, hasExif := anonSLAsset["exifInfo"]; hasExif {
		t.Fatal("anonymous /shared-links/me must omit exifInfo when showMetadata=false")
	}
	if !reflect.DeepEqual(anonSLAsset["owner"], ownerMap) {
		t.Fatalf("anonymous owner output regressed: got %#v want %#v", anonSLAsset["owner"], ownerMap)
	}

	// Verify folders, stacks, and memories also receive consistent enrichment.
	folderRR := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/view/folder?path=trip", nil, auth)
	if folderRR.Code != http.StatusOK {
		t.Fatalf("GET /api/view/folder: expected 200, got %d: %s", folderRR.Code, folderRR.Body.String())
	}
	var folderArr []map[string]any
	if err := json.Unmarshal(folderRR.Body.Bytes(), &folderArr); err != nil {
		t.Fatalf("decode folder response: %v", err)
	}
	foundFolderAsset := false
	for _, it := range folderArr {
		if it["id"] == a1.ID {
			foundFolderAsset = true
			if it["hasMetadata"] != true || it["stack"] == nil || len(it["tags"].([]any)) != 1 {
				t.Fatalf("folder asset missing enrichment: %#v", it)
			}
		}
	}
	if !foundFolderAsset {
		t.Fatalf("expected %s in folder 'trip' response, got %#v", a1.ID, folderArr)
	}

	stackResp := decodeMap(t, doSharedReq(t, srv.Handler(), http.MethodGet, "/api/stacks/"+st.ID, nil, auth))
	for _, raw := range stackResp["assets"].([]any) {
		it := raw.(map[string]any)
		if it["id"] == a1.ID {
			if it["hasMetadata"] != true || it["stack"] == nil || len(it["tags"].([]any)) != 1 {
				t.Fatalf("stack asset missing enrichment: %#v", it)
			}
		}
	}

	memResp := decodeMap(t, doSharedReq(t, srv.Handler(), http.MethodPost, "/api/memories", map[string]any{
		"type":     db.MemoryTypeOnThisDay,
		"memoryAt": "2024-06-01T00:00:00.000Z",
		"data":     map[string]any{"year": 2024},
		"assetIds": []string{a1.ID},
	}, auth))
	memAsset := memResp["assets"].([]any)[0].(map[string]any)
	if memAsset["hasMetadata"] != true || memAsset["stack"] == nil || len(memAsset["tags"].([]any)) != 1 {
		t.Fatalf("memory asset missing enrichment: %#v", memAsset)
	}
}
