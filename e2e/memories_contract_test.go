package e2e

import (
	"crypto/sha1"
	"encoding/base64"
	"image/color"
	"net/http"
	"testing"
	"time"
)

func TestMemoriesOpenAPIContractAndIOSSyncV2(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	now := env.Now().In(time.Local)
	user := env.SeedUser("mem-e2e@example.com", "Memory User", "MemPass123!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "MemPass123!"); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	// Upload a prior-year photo matching today's local month/day.
	priorDate := time.Date(2024, now.Month(), now.Day(), 10, 30, 0, 0, time.Local)
	jpeg := MakeEXIFJPEG(t, 320, 240, color.RGBA{R: 200, G: 110, B: 60, A: 255}, "Apple", "iPhone 15", priorDate.Format("2006:01:02 15:04:05"))
	sum := sha1.Sum(jpeg)
	st, up, err := ios.UploadAsset("MEM_2024.jpg", jpeg, map[string]string{
		"fileCreatedAt":  priorDate.UTC().Format(time.RFC3339),
		"fileModifiedAt": priorDate.UTC().Format(time.RFC3339),
	}, base64.StdEncoding.EncodeToString(sum[:]))
	if err != nil || st != http.StatusCreated {
		t.Fatalf("upload failed: status=%d err=%v", st, err)
	}

	if err := env.Server.RefreshMemories(t.Context()); err != nil {
		t.Fatalf("RefreshMemories: %v", err)
	}

	// 1. Validate GET /api/memories and GET /api/memories/statistics against OpenAPI spec.
	var list []map[string]any
	resp, raw, err := ios.DoJSON(http.MethodGet, "/api/memories?for="+now.Format("2006-01-02"), nil, &list)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/memories failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 materialized memory, got %d: %s", len(list), string(raw))
	}
	memID := list[0]["id"].(string)
	// HTTP response omits unset nullable timestamps.
	for _, k := range []string{"seenAt", "deletedAt"} {
		if _, present := list[0][k]; present {
			t.Fatalf("HTTP MemoryResponseDto must omit unset %q, got %v", k, list[0][k])
		}
	}

	var stats map[string]any
	resp, raw, err = ios.DoJSON(http.MethodGet, "/api/memories/statistics?for="+now.Format("2006-01-02"), nil, &stats)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/memories/statistics failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 2. Full iOS Sync v2 stream for MemoriesV1/MemoriesV2/MemoryToAssetsV1/MemoryToAssetsV2 (auto-validated by OpenAPI).
	events, err := ios.SyncStream(false, []string{"AssetsV2", "MemoriesV1", "MemoriesV2", "MemoryToAssetsV1", "MemoryToAssetsV2"})
	if err != nil {
		t.Fatalf("initial SyncStream failed: %v", err)
	}
	memV2Idx, mtaV2Idx := -1, -1
	for i, ev := range events {
		if ev.Type == "MemoryV2" && memV2Idx == -1 {
			memV2Idx = i
			m := ev.Data
			for _, k := range []string{"deletedAt", "hideAt", "seenAt", "showAt"} {
				if _, ok := m[k]; !ok {
					t.Fatalf("SyncMemoryV2 missing required nullable key %q", k)
				}
			}
			if m["seenAt"] != nil || m["deletedAt"] != nil {
				t.Fatalf("expected null seenAt/deletedAt in SyncMemoryV2, got %+v", m)
			}
		}
		if ev.Type == "MemoryToAssetV2" && mtaV2Idx == -1 {
			mtaV2Idx = i
		}
	}
	if memV2Idx == -1 || mtaV2Idx == -1 || memV2Idx >= mtaV2Idx {
		t.Fatalf("expected MemoryV2 before MemoryToAssetV2, got %d vs %d", memV2Idx, mtaV2Idx)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(events)); err != nil {
		t.Fatalf("PostSyncAck failed: %v", err)
	}

	// Subsequent incremental sync without changes emits only SyncCompleteV1.
	emptyEvents, err := ios.SyncStream(false, []string{"MemoriesV2", "MemoryToAssetsV2"})
	if err != nil {
		t.Fatalf("incremental SyncStream failed: %v", err)
	}
	if len(emptyEvents) != 1 || emptyEvents[0].Type != "SyncCompleteV1" {
		t.Fatalf("expected only SyncCompleteV1 after ack, got %+v", emptyEvents)
	}

	// 3. Validate GET/PATCH/PUT/DELETE/POST /api/memories* endpoints against OpenAPI spec.
	var single map[string]any
	resp, raw, err = ios.DoJSON(http.MethodGet, "/api/memories/"+memID, nil, &single)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/memories/{id} failed: %v %s", err, string(raw))
	}

	resp, raw, err = ios.DoJSON(http.MethodPatch, "/api/memories/"+memID, map[string]any{
		"isSaved": true,
		"seenAt":  now.UTC().Format(time.RFC3339),
	}, &single)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/memories/{id} failed: %v %s", err, string(raw))
	}

	// Remove & re-add asset via PUT/DELETE /api/memories/{id}/assets.
	var bulkRes []map[string]any
	resp, raw, err = ios.DoJSON(http.MethodDelete, "/api/memories/"+memID+"/assets", map[string]any{"ids": []string{up.ID}}, &bulkRes)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/memories/{id}/assets failed: %v %s", err, string(raw))
	}
	resp, raw, err = ios.DoJSON(http.MethodPut, "/api/memories/"+memID+"/assets", map[string]any{"ids": []string{up.ID}}, &bulkRes)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/memories/{id}/assets failed: %v %s", err, string(raw))
	}

	// Incremental sync captures MemoryV2 update, MemoryToAssetDeleteV1, and re-added MemoryToAssetV2.
	incEvents, err := ios.SyncStream(false, []string{"MemoriesV2", "MemoryToAssetsV2"})
	if err != nil {
		t.Fatalf("incremental sync after update failed: %v", err)
	}
	sawUpdated := false
	for _, ev := range incEvents {
		if ev.Type == "MemoryV2" && ev.Data["isSaved"] == true {
			sawUpdated = true
		}
	}
	if !sawUpdated {
		t.Fatalf("expected updated MemoryV2 in incremental sync, got %+v", incEvents)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(incEvents)); err != nil {
		t.Fatalf("ack incremental failed: %v", err)
	}

	// Create manual memory & delete it -> Sync v2 emits MemoryDeleteV1.
	var created map[string]any
	resp, raw, err = ios.DoJSON(http.MethodPost, "/api/memories", map[string]any{
		"type":     "on_this_day",
		"memoryAt": "2023-12-24T00:00:00.000Z",
		"data":     map[string]any{"year": 2023},
		"assetIds": []string{up.ID},
	}, &created)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/memories failed: %v %s", err, string(raw))
	}
	createdID := created["id"].(string)
	resp, raw, err = ios.DoJSON(http.MethodDelete, "/api/memories/"+createdID, nil, nil)
	if err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /api/memories/{id} failed: %v %s", err, string(raw))
	}

	delEvents, err := ios.SyncStream(false, []string{"MemoriesV2", "MemoryToAssetsV2"})
	if err != nil {
		t.Fatalf("sync after delete failed: %v", err)
	}
	sawDelete := false
	for _, ev := range delEvents {
		if ev.Type == "MemoryDeleteV1" && ev.Data["memoryId"] == createdID {
			sawDelete = true
		}
	}
	if !sawDelete {
		t.Fatalf("expected MemoryDeleteV1 for %s, got %+v", createdID, delEvents)
	}
}
