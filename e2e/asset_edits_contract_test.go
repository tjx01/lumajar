package e2e

import (
	"crypto/sha1"
	"encoding/base64"
	"image/color"
	"net/http"
	"testing"
	"time"
)

func TestAssetEditsAndSyncV2OpenAPIContract(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	user := env.SeedUser("edits-contract@example.com", "Edits User", "EditPass123!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "EditPass123!"); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	img := MakeEXIFJPEG(t, 400, 200, color.RGBA{R: 220, G: 80, B: 40, A: 255}, "Apple", "iPhone 15", "2026:12:12 10:00:00")
	sum := sha1.Sum(img)
	code, up, err := ios.UploadAsset("editable.jpg", img, map[string]string{
		"fileCreatedAt":  "2026-12-12T10:00:00Z",
		"fileModifiedAt": "2026-12-12T10:00:00Z",
	}, base64.StdEncoding.EncodeToString(sum[:]))
	if err != nil || code != http.StatusCreated {
		t.Fatalf("upload failed: code=%d err=%v", code, err)
	}
	env.WaitForThumbs(user.ID, 10*time.Second, up.ID)

	// 1. GET empty edits (OpenAPI validated).
	var emptyResp map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/assets/"+up.ID+"/edits", nil, &emptyResp); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET empty edits failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 2. PUT edits: crop + rotate + mirror.
	var putResp map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPut, "/api/assets/"+up.ID+"/edits", map[string]any{
		"edits": []map[string]any{
			{"action": "crop", "parameters": map[string]any{"x": 0, "y": 0, "width": 200, "height": 100}},
			{"action": "rotate", "parameters": map[string]any{"angle": 90}},
			{"action": "mirror", "parameters": map[string]any{"axis": "horizontal"}},
		},
	}, &putResp); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT edits failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	firstEdits, _ := putResp["edits"].([]any)
	if len(firstEdits) != 3 {
		t.Fatalf("expected 3 edits, got %d", len(firstEdits))
	}

	// 3. Sync v2 consumes AssetsV2 (isEdited=true, original 400x200) and AssetEditsV1.
	events, err := ios.SyncStream(true, []string{"AssetsV2", "AssetEditsV1"})
	if err != nil {
		t.Fatalf("sync stream failed: %v", err)
	}
	sawAsset, editCount := false, 0
	for _, ev := range events {
		if ev.Type == "AssetV2" && ev.Data["id"] == up.ID {
			if ev.Data["isEdited"] != true {
				t.Fatalf("expected SyncAssetV2.isEdited=true, got %v", ev.Data["isEdited"])
			}
			if ev.Data["width"].(float64) != 400 || ev.Data["height"].(float64) != 200 {
				t.Fatalf("SyncAssetV2 must keep original 400x200 dims, got %vx%v", ev.Data["width"], ev.Data["height"])
			}
			sawAsset = true
		}
		if ev.Type == "AssetEditV1" && ev.Data["assetId"] == up.ID {
			editCount++
		}
	}
	if !sawAsset || editCount != 3 {
		t.Fatalf("expected sawAsset=true editCount=3, got sawAsset=%v editCount=%d", sawAsset, editCount)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(events)); err != nil {
		t.Fatalf("ack sync failed: %v", err)
	}

	// 4. Replace edits -> incremental sync emits 3 AssetEditDeleteV1 and 1 AssetEditV1.
	if resp, raw, err := ios.DoJSON(http.MethodPut, "/api/assets/"+up.ID+"/edits", map[string]any{
		"edits": []map[string]any{
			{"action": "rotate", "parameters": map[string]any{"angle": 180}},
		},
	}, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("replace PUT edits failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	incEvents, err := ios.SyncStream(false, []string{"AssetsV2", "AssetEditsV1"})
	if err != nil {
		t.Fatalf("incremental sync after replace failed: %v", err)
	}
	delCnt, addCnt := 0, 0
	for _, ev := range incEvents {
		switch ev.Type {
		case "AssetEditDeleteV1":
			delCnt++
		case "AssetEditV1":
			addCnt++
		}
	}
	if delCnt != 3 || addCnt != 1 {
		t.Fatalf("expected 3 deletes and 1 add after replace, got del=%d add=%d", delCnt, addCnt)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(incEvents)); err != nil {
		t.Fatalf("ack replace sync failed: %v", err)
	}

	// 5. DELETE edits -> incremental sync emits AssetEditDeleteV1 and AssetV2 with isEdited=false.
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/assets/"+up.ID+"/edits", nil, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE edits failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	revEvents, err := ios.SyncStream(false, []string{"AssetsV2", "AssetEditsV1"})
	if err != nil {
		t.Fatalf("incremental sync after delete failed: %v", err)
	}
	revDel, sawUnedited := 0, false
	for _, ev := range revEvents {
		if ev.Type == "AssetEditDeleteV1" {
			revDel++
		}
		if ev.Type == "AssetV2" && ev.Data["id"] == up.ID && ev.Data["isEdited"] == false {
			sawUnedited = true
		}
	}
	if revDel != 1 || !sawUnedited {
		t.Fatalf("expected revDel=1 sawUnedited=true, got revDel=%d sawUnedited=%v", revDel, sawUnedited)
	}
}
