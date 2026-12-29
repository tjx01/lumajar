package e2e

import (
	"crypto/sha1"
	"encoding/base64"
	"image/color"
	"net/http"
	"testing"
)

func TestStacksOpenAPIAndIOSHarness(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	user := env.SeedUser("stacks-ios@example.com", "Stacks User", "StacksPass123!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "StacksPass123!"); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	uploadPhoto := func(name, ts string, r uint8) string {
		img := MakeEXIFJPEG(t, 200, 150, color.RGBA{R: r, G: 100, B: 180, A: 255}, "Apple", "iPhone 15", "2026:12:10 10:00:00")
		sum := sha1.Sum(img)
		code, res, err := ios.UploadAsset(name, img, map[string]string{
			"fileCreatedAt":  ts,
			"fileModifiedAt": ts,
		}, base64.StdEncoding.EncodeToString(sum[:]))
		if err != nil || code != http.StatusCreated {
			t.Fatalf("upload %s failed: code=%d err=%v", name, code, err)
		}
		return res.ID
	}

	a1 := uploadPhoto("burst1.jpg", "2026-12-10T10:00:00Z", 10)
	a2 := uploadPhoto("burst2.jpg", "2026-12-10T10:00:01Z", 60)
	a3 := uploadPhoto("burst3.jpg", "2026-12-10T10:00:02Z", 120)
	solo := uploadPhoto("solo.jpg", "2026-12-10T11:00:00Z", 200)

	// POST /api/stacks
	var created map[string]any
	resp, raw, err := ios.DoJSON(http.MethodPost, "/api/stacks", map[string]any{
		"assetIds": []string{a1, a2, a3},
	}, &created)
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/stacks failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	stackID := created["id"].(string)

	// GET /api/stacks and GET /api/stacks/{id}
	var list []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/stacks", nil, &list); err != nil || resp.StatusCode != http.StatusOK || len(list) != 1 {
		t.Fatalf("GET /api/stacks failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	var got map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/stacks/"+stackID, nil, &got); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/stacks/{id} failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// Explicit TimeBucketAssetResponseDto.stack assertion: null or [string, string] tuple of length 2.
	var bucket map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/timeline/bucket?timeBucket=2026-12-01&visibility=timeline", nil, &bucket); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/timeline/bucket failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	ids := bucket["id"].([]any)
	stacks := bucket["stack"].([]any)
	if len(ids) != 2 || len(stacks) != 2 {
		t.Fatalf("expected 2 folded timeline items, got %d (%s)", len(ids), string(raw))
	}
	for i, s := range stacks {
		id := ids[i].(string)
		if id == a1 {
			tup, ok := s.([]any)
			if !ok || len(tup) != 2 {
				t.Fatalf("expected 2-element string tuple for cover %s, got %#v", a1, s)
			}
			s0, ok0 := tup[0].(string)
			s1, ok1 := tup[1].(string)
			if !ok0 || !ok1 || s0 != stackID || s1 != "3" {
				t.Fatalf("expected [%s, \"3\"], got %#v", stackID, tup)
			}
		} else if id == solo {
			if s != nil {
				t.Fatalf("expected null stack tuple for standalone %s, got %#v", solo, s)
			}
		}
	}

	// PATCH /api/stacks/{id}
	if resp, raw, err := ios.DoJSON(http.MethodPatch, "/api/stacks/"+stackID, map[string]any{
		"primaryAssetId": a2,
	}, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/stacks/{id} failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// Sync v2 StacksV1 + AssetsV2 OpenAPI validation via iOS harness.
	events, err := ios.SyncStream(true, []string{"AssetsV2", "StacksV1"})
	if err != nil {
		t.Fatalf("SyncStream(AssetsV2, StacksV1) failed: %v", err)
	}
	var sawStackV1 bool
	var sawAssetStackID bool
	for _, ev := range events {
		if ev.Type == "StackV1" && ev.Data["id"] == stackID && ev.Data["primaryAssetId"] == a2 {
			sawStackV1 = true
		}
		if ev.Type == "AssetV2" && ev.Data["id"] == a2 && ev.Data["stackId"] == stackID {
			sawAssetStackID = true
		}
	}
	if !sawStackV1 || !sawAssetStackID {
		t.Fatalf("expected StackV1 and AssetV2.stackId in sync stream (sawStack=%v sawAsset=%v)", sawStackV1, sawAssetStackID)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(events)); err != nil {
		t.Fatalf("PostSyncAck failed: %v", err)
	}

	// Remove single asset (2 remaining -> still valid).
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/stacks/"+stackID+"/assets/"+a3, nil, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /api/stacks/{id}/assets/{assetId} failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	// Delete stack -> verify StackDeleteV1 arrives on incremental sync.
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/stacks/"+stackID, nil, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /api/stacks/{id} failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	incEvents, err := ios.SyncStream(false, []string{"AssetsV2", "StacksV1"})
	if err != nil {
		t.Fatalf("incremental SyncStream failed: %v", err)
	}
	var sawStackDelete bool
	for _, ev := range incEvents {
		if ev.Type == "StackDeleteV1" && ev.Data["stackId"] == stackID {
			sawStackDelete = true
		}
	}
	if !sawStackDelete {
		t.Fatalf("expected StackDeleteV1 after deleting stack, got %+v", incEvents)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(incEvents)); err != nil {
		t.Fatalf("PostSyncAck delete failed: %v", err)
	}

	// Bulk DELETE /api/stacks
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/stacks", map[string]any{
		"assetIds": []string{a1, a2},
	}, &created); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("re-create stack failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/stacks", map[string]any{
		"ids": []string{created["id"].(string)},
	}, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("bulk DELETE /api/stacks failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
}
