package e2e

import (
	"crypto/sha1"
	"encoding/base64"
	"image/color"
	"net/http"
	"testing"
)

func TestAssetMetadataJobsAndSyncV2OpenAPIContract(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	user := env.SeedUser("meta-openapi@example.com", "Meta OpenAPI", "MetaPass123!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "MetaPass123!"); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	img := MakeEXIFJPEG(t, 200, 150, color.RGBA{R: 50, G: 100, B: 180, A: 255}, "Sony", "A7IV", "2026:12:20 12:00:00")
	sum := sha1.Sum(img)
	code, up, err := ios.UploadAsset("meta_contract.jpg", img, map[string]string{
		"fileCreatedAt":  "2026-12-20T12:00:00Z",
		"fileModifiedAt": "2026-12-20T12:00:00Z",
	}, base64.StdEncoding.EncodeToString(sum[:]))
	if err != nil || code != http.StatusCreated {
		t.Fatalf("upload failed: code=%d err=%v", code, err)
	}
	assetID := up.ID

	// 1. Bulk upsert metadata.
	var bulkRes []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPut, "/api/assets/metadata", map[string]any{
		"items": []map[string]any{
			{"assetId": assetID, "key": "syncCloudIds", "value": map[string]any{"icloud": "PH-001"}},
		},
	}, &bulkRes); err != nil || resp.StatusCode != http.StatusOK || len(bulkRes) != 1 {
		t.Fatalf("PUT /api/assets/metadata failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 2. Single-asset upsert and list.
	var upsertRes []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPut, "/api/assets/"+assetID+"/metadata", map[string]any{
		"items": []map[string]any{
			{"key": "notes", "value": map[string]any{"rating": 5}},
		},
	}, &upsertRes); err != nil || resp.StatusCode != http.StatusOK || len(upsertRes) != 1 {
		t.Fatalf("PUT /api/assets/{id}/metadata failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	var listRes []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/assets/"+assetID+"/metadata", nil, &listRes); err != nil || resp.StatusCode != http.StatusOK || len(listRes) != 2 {
		t.Fatalf("GET /api/assets/{id}/metadata failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 3. Single-key GET.
	var keyRes map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/assets/"+assetID+"/metadata/notes", nil, &keyRes); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/assets/{id}/metadata/{key} failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 4. Asset detail reports hasMetadata=true.
	var assetRes map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/assets/"+assetID, nil, &assetRes); err != nil || resp.StatusCode != http.StatusOK || assetRes["hasMetadata"] != true {
		t.Fatalf("expected hasMetadata=true: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 5. Sync v2 stream consumes AssetMetadataV1 (validated against OpenAPI SyncAssetMetadataV1).
	events, err := ios.SyncStream(true, []string{"AssetsV2", "AssetExifsV1", "AssetMetadataV1"})
	if err != nil {
		t.Fatalf("sync stream failed: %v", err)
	}
	metaSeen := 0
	var acks []string
	for _, ev := range events {
		if ev.Type == "AssetMetadataV1" {
			metaSeen++
			acks = append(acks, ev.Ack)
		}
	}
	if metaSeen != 2 {
		t.Fatalf("expected 2 AssetMetadataV1 events, got %d", metaSeen)
	}
	if err := ios.PostSyncAck(acks); err != nil {
		t.Fatalf("ack failed: %v", err)
	}

	// 6. Single-key DELETE and bulk DELETE emit AssetMetadataDeleteV1 on incremental sync.
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/assets/"+assetID+"/metadata/notes", nil, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /api/assets/{id}/metadata/{key} failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/assets/metadata", map[string]any{
		"items": []map[string]any{{"assetId": assetID, "key": "syncCloudIds"}},
	}, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /api/assets/metadata failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	incEvents, err := ios.SyncStream(false, []string{"AssetMetadataV1"})
	if err != nil {
		t.Fatalf("incremental sync stream failed: %v", err)
	}
	delSeen := 0
	for _, ev := range incEvents {
		if ev.Type == "AssetMetadataDeleteV1" {
			delSeen++
		}
	}
	if delSeen != 2 {
		t.Fatalf("expected 2 AssetMetadataDeleteV1 events, got %d", delSeen)
	}

	// 7. POST /api/assets/jobs OpenAPI contract for all 4 job names.
	for _, name := range []string{"refresh-faces", "refresh-metadata", "regenerate-thumbnail", "transcode-video"} {
		if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/assets/jobs", map[string]any{
			"assetIds": []string{assetID},
			"name":     name,
		}, nil); err != nil || resp.StatusCode != http.StatusNoContent {
			t.Fatalf("POST /api/assets/jobs (%s) failed: resp=%v err=%v body=%s", name, resp, err, string(raw))
		}
	}
}
