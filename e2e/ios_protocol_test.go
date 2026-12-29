package e2e

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/config"
)

func TestOpenAPIValidatorSelfCheck(t *testing.T) {
	v, err := LoadDefaultOpenAPIValidator()
	if err != nil {
		if strings.TrimSpace(os.Getenv("LUMAJAR_OPENAPI_SPEC")) == "" && errors.Is(err, os.ErrNotExist) {
			t.Skipf("skipping OpenAPI validator self-check: %v", err)
		}
		t.Fatalf("load default OpenAPI validator: %v", err)
	}

	// Exemptions
	if err := v.ValidateResponse(http.MethodGet, "/.well-known/immich", 200, "application/json", []byte(`{"api":{"endpoint":"/api"}}`)); err != nil {
		t.Errorf("expected /.well-known/immich exempted, got: %v", err)
	}
	if err := v.ValidateResponse(http.MethodGet, "/api/admin/status", 200, "application/json", []byte(`{"any":"shape"}`)); err != nil {
		t.Errorf("expected /api/admin/* exempted, got: %v", err)
	}

	// Valid ping response
	if err := v.ValidateResponse(http.MethodGet, "/api/server/ping", 200, "application/json", []byte(`{"res":"pong"}`)); err != nil {
		t.Errorf("expected valid ping, got: %v", err)
	}

	// Invalid status code
	if err := v.ValidateResponse(http.MethodGet, "/api/server/ping", 201, "application/json", []byte(`{"res":"pong"}`)); err == nil {
		t.Errorf("expected error for unexpected status 201 on /api/server/ping")
	}

	// Missing required property
	if err := v.ValidateResponse(http.MethodGet, "/api/server/version", 200, "application/json", []byte(`{"major":4,"minor":0,"patch":1}`)); err == nil {
		t.Errorf("expected error for missing required properties on /api/server/version")
	}

	// Nullable array type & wrong type
	if err := v.ValidateResponse(http.MethodGet, "/api/server/version", 200, "application/json", []byte(`{"major":4,"minor":0,"patch":1,"prerelease":null,"featureLevel":1}`)); err != nil {
		t.Errorf("expected valid nullable prerelease, got: %v", err)
	}
	if err := v.ValidateResponse(http.MethodGet, "/api/server/version", 200, "application/json", []byte(`{"major":"4","minor":0,"patch":1,"prerelease":null,"featureLevel":1}`)); err == nil {
		t.Errorf("expected error for string major")
	}

	// Enum check on UploadAsset response
	if err := v.ValidateResponse(http.MethodPost, "/api/assets", 201, "application/json", []byte(`{"id":"11111111-1111-4111-8111-111111111111","status":"invalid_enum"}`)); err == nil {
		t.Errorf("expected enum error for invalid status")
	}

	// Sync stream JSONL validation (including control event and missing ack)
	validStream := `{"type":"AssetDeleteV1","data":{"assetId":"11111111-1111-4111-8111-111111111111"},"ack":"AssetDeleteV1:1"}` + "\n" +
		`{"type":"SyncCompleteV1","data":{},"ack":"SyncCompleteV1:2"}` + "\n"
	if err := v.ValidateResponse(http.MethodPost, "/api/sync/stream", 200, "application/jsonl", []byte(validStream)); err != nil {
		t.Errorf("expected valid sync stream, got: %v", err)
	}
	missingAckStream := `{"type":"SyncCompleteV1","data":{}}` + "\n"
	if err := v.ValidateResponse(http.MethodPost, "/api/sync/stream", 200, "application/jsonl", []byte(missingAckStream)); err == nil {
		t.Errorf("expected error for sync stream line missing ack")
	}
	badDataStream := `{"type":"AssetDeleteV1","data":{"wrongKey":"x"},"ack":"AssetDeleteV1:1"}` + "\n"
	if err := v.ValidateResponse(http.MethodPost, "/api/sync/stream", 200, "application/jsonl", []byte(badDataStream)); err == nil {
		t.Errorf("expected error for sync stream line missing required assetId")
	}
}

func TestIOSProtocolFullLifecycle(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("ios@example.com", "iOS User", "IosPass123!", true)
	ios := env.NewIOSClient()

	// 1. Auto-discovery & public handshake.
	endpoint, err := ios.Discover()
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if endpoint != "/api" {
		t.Fatalf("expected endpoint /api, got %q", endpoint)
	}

	for _, path := range []string{
		"/api/server/ping",
		"/api/server/version",
		"/api/server/media-types",
		"/api/public/config",
		"/api/server/config",
		"/api/server/features",
	} {
		resp, raw, err := ios.DoJSON(http.MethodGet, path, nil, nil)
		if err != nil {
			t.Fatalf("GET %s failed: %v (body=%s)", path, err, string(raw))
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d: %s", path, resp.StatusCode, string(raw))
		}
	}

	// 2. Password login & persistent cookie survival across simulated app restart.
	loginResp, err := ios.Login(user.Email, "IosPass123!")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if loginResp["userId"] != user.ID {
		t.Fatalf("unexpected userId: %v", loginResp["userId"])
	}
	var authCookie *http.Cookie
	for _, c := range ios.LastCookies {
		if c.Name == "immich_access_token" {
			authCookie = c
		}
	}
	if authCookie == nil || authCookie.MaxAge <= 0 || authCookie.Expires.IsZero() {
		t.Fatalf("expected persistent immich_access_token cookie with Max-Age and Expires, got %+v", authCookie)
	}

	// Simulate app killed & reopened: drops Bearer token and session-only cookies; keeps persistent cookies only.
	ios.SimulateAppRestart()
	var valBody map[string]any
	resp, raw, err := ios.DoJSON(http.MethodPost, "/api/auth/validateToken", nil, &valBody)
	if err != nil {
		t.Fatalf("validateToken after restart failed: %v (body=%s)", err, string(raw))
	}
	if resp.StatusCode != http.StatusOK || valBody["authStatus"] != true {
		t.Fatalf("persistent cookie failed to authenticate after restart: %d %v", resp.StatusCode, valBody)
	}

	// Also verify authenticated bootstrap endpoints pass OpenAPI contract checks.
	for _, path := range []string{
		"/api/auth/status",
		"/api/users/me",
		"/api/users/me/preferences",
		"/api/config",
		"/api/server/about",
		"/api/server/storage",
		"/api/server/version-check",
		"/api/albums",
		"/api/memories",
		"/api/partners",
		"/api/notifications",
	} {
		resp, raw, err := ios.DoJSON(http.MethodGet, path, nil, nil)
		if err != nil {
			t.Fatalf("GET %s failed: %v (body=%s)", path, err, string(raw))
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d: %s", path, resp.StatusCode, string(raw))
		}
	}

	// 3. Bulk upload check + real EXIF JPEG & H.264 MP4 uploads.
	photo := MakeEXIFJPEG(t, 640, 480, color.RGBA{R: 40, G: 120, B: 200, A: 255}, "Apple", "iPhone 16 Pro", "2026:12:01 10:15:00")
	video := MinimalH264MP4(t)
	photoSum := sha1.Sum(photo)
	videoSum := sha1.Sum(video)
	photoB64 := base64.StdEncoding.EncodeToString(photoSum[:])
	videoHex := hex.EncodeToString(videoSum[:])

	check1, err := ios.BulkUploadCheck([]CheckAssetItem{
		{ID: "ios-photo-1", Checksum: photoB64},
		{ID: "ios-video-1", Checksum: videoHex},
	})
	if err != nil {
		t.Fatalf("initial bulk-upload-check: %v", err)
	}
	for _, r := range check1 {
		if r.Action != "accept" {
			t.Fatalf("expected accept for %s, got %+v", r.ID, r)
		}
	}

	stP, upP, err := ios.UploadAsset("IMG_2026.jpg", photo, map[string]string{
		"fileCreatedAt":  "2026-12-01T10:15:00Z",
		"fileModifiedAt": "2026-12-01T10:15:00Z",
	}, photoB64)
	if err != nil || stP != http.StatusCreated || upP.Status != "created" {
		t.Fatalf("upload photo failed: status=%d res=%+v err=%v", stP, upP, err)
	}
	stV, upV, err := ios.UploadAsset("CLIP_2026.mp4", video, map[string]string{
		"fileCreatedAt":  "2026-12-01T10:20:00Z",
		"fileModifiedAt": "2026-12-01T10:20:00Z",
		"duration":       "1000",
	}, videoHex)
	if err != nil || stV != http.StatusCreated || upV.Status != "created" {
		t.Fatalf("upload video failed: status=%d res=%+v err=%v", stV, upV, err)
	}

	// Duplicate detection on both bulk-upload-check and upload.
	check2, err := ios.BulkUploadCheck([]CheckAssetItem{
		{ID: "ios-photo-1", Checksum: hex.EncodeToString(photoSum[:])},
		{ID: "ios-video-1", Checksum: base64.StdEncoding.EncodeToString(videoSum[:])},
	})
	if err != nil {
		t.Fatalf("second bulk-upload-check: %v", err)
	}
	for _, r := range check2 {
		if r.Action != "reject" || r.Reason != "duplicate" {
			t.Fatalf("expected reject/duplicate for %s, got %+v", r.ID, r)
		}
	}
	stDup, upDup, err := ios.UploadAsset("IMG_2026.jpg", photo, map[string]string{
		"fileCreatedAt":  "2026-12-01T10:15:00Z",
		"fileModifiedAt": "2026-12-01T10:15:00Z",
	}, photoB64)
	if err != nil || stDup != http.StatusOK || upDup.Status != "duplicate" || upDup.ID != upP.ID {
		t.Fatalf("duplicate upload mismatch: status=%d res=%+v err=%v", stDup, upDup, err)
	}

	// Asset detail, thumbnail, original download, video Range 206.
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/assets/"+upP.ID, nil, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/assets/{id} failed: %v (body=%s)", err, string(raw))
	}
	if resp, raw, err := ios.Do(http.MethodGet, "/api/assets/"+upP.ID+"/thumbnail?size=thumbnail", nil, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("thumbnail failed: %v status=%d", err, resp.StatusCode)
	} else if _, _, err := image.DecodeConfig(bytes.NewReader(raw)); err != nil {
		t.Fatalf("thumbnail not valid image: %v", err)
	}
	if resp, raw, err := ios.Do(http.MethodGet, "/api/assets/"+upP.ID+"/original", nil, nil); err != nil || resp.StatusCode != http.StatusOK || !bytes.Equal(raw, photo) {
		t.Fatalf("original photo mismatch: err=%v len=%d", err, len(raw))
	}
	if resp, raw, err := ios.Do(http.MethodGet, "/api/assets/"+upV.ID+"/video/playback", nil, map[string]string{"Range": "bytes=0-31"}); err != nil || resp.StatusCode != http.StatusPartialContent || !bytes.Equal(raw, video[:32]) {
		t.Fatalf("video range playback failed: status=%d err=%v len=%d", resp.StatusCode, err, len(raw))
	}

	// Timeline endpoints & asset statistics.
	var buckets []struct {
		TimeBucket string `json:"timeBucket"`
		Count      int    `json:"count"`
	}
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/timeline/buckets?visibility=timeline&order=desc", nil, &buckets); err != nil || resp.StatusCode != http.StatusOK || len(buckets) == 0 {
		t.Fatalf("timeline/buckets failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/timeline/bucket?timeBucket="+buckets[0].TimeBucket+"&visibility=timeline&order=desc", nil, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("timeline/bucket failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/assets/statistics", nil, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("assets/statistics failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}

	// Wait for background thumbnail generation so media updates do not bump sync_seq mid-sync.
	if env.Config.FFmpegPath != "" {
		env.WaitForThumbs(user.ID, 10*time.Second, upP.ID, upV.ID)
	} else {
		env.WaitForThumbs(user.ID, 10*time.Second, upP.ID)
	}

	// 4. Sync v2 full stream + ack including control event SyncCompleteV1.
	allTypes := []string{"AuthUsersV2", "AuthUsersV1", "UsersV1", "AssetsV2", "AssetExifsV1"}
	initialEvents, err := ios.SyncStream(false, allTypes)
	if err != nil {
		t.Fatalf("initial sync stream: %v", err)
	}
	if len(initialEvents) == 0 || initialEvents[len(initialEvents)-1].Type != "SyncCompleteV1" {
		t.Fatalf("initial sync stream must end with SyncCompleteV1, got %+v", initialEvents)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(initialEvents)); err != nil {
		t.Fatalf("ack initial sync: %v", err)
	}
	acks, err := ios.GetSyncAck()
	if err != nil {
		t.Fatalf("GET sync/ack: %v", err)
	}
	hasComplete := false
	for _, a := range acks {
		if a.Type == "SyncCompleteV1" {
			hasComplete = true
		}
	}
	if !hasComplete {
		t.Fatalf("expected SyncCompleteV1 persisted in acks, got %+v", acks)
	}

	// Second incremental sync emits only SyncCompleteV1.
	emptyEvents, err := ios.SyncStream(false, allTypes)
	if err != nil {
		t.Fatalf("empty incremental sync: %v", err)
	}
	if len(emptyEvents) != 1 || emptyEvents[0].Type != "SyncCompleteV1" {
		t.Fatalf("expected only SyncCompleteV1 after ack, got %+v", emptyEvents)
	}

	// 5. Update favorite -> incremental sync delivers updated AssetV2.
	var patched map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPatch, "/api/assets/"+upP.ID, map[string]any{"isFavorite": true}, &patched); err != nil || resp.StatusCode != http.StatusOK || patched["isFavorite"] != true {
		t.Fatalf("PATCH asset favorite failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}
	favEvents, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("sync after favorite: %v", err)
	}
	sawFav := false
	for _, ev := range favEvents {
		if ev.Type == "AssetV2" && ev.Data["id"] == upP.ID && ev.Data["isFavorite"] == true {
			sawFav = true
		}
	}
	if !sawFav {
		t.Fatalf("expected AssetV2 with isFavorite=true after PATCH, got %+v", favEvents)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(favEvents)); err != nil {
		t.Fatalf("ack favorite sync: %v", err)
	}

	// 6. Bulk update (PATCH /api/assets) and metadata echo stub checks.
	if resp, raw, err := ios.DoJSON(http.MethodPatch, "/api/assets", map[string]any{
		"ids":        []string{upP.ID},
		"isFavorite": true,
	}, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("bulk PATCH /api/assets failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodPut, "/api/assets/metadata", map[string]any{
		"items": []map[string]any{{"assetId": upP.ID, "key": "test", "value": map[string]any{"k": "v"}}},
	}, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/assets/metadata failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}

	// 6.4. Verify Album CRUD + OpenAPI contract + Trash hiding/restore + Sync v2 Album events.
	var createdAlbum map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/albums", map[string]any{
		"albumName":   "iOS Trip",
		"description": nil,
		"assetIds":    []string{upP.ID},
	}, &createdAlbum); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/albums failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}
	albumID, _ := createdAlbum["id"].(string)
	if albumID == "" {
		t.Fatalf("POST /api/albums returned empty id: %+v", createdAlbum)
	}
	if _, hasAssets := createdAlbum["assets"]; hasAssets {
		t.Fatalf("AlbumResponseDto must not contain assets array")
	}
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/albums/"+albumID, nil, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/albums/{id} failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/albums?assetId="+upP.ID, nil, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/albums?assetId=... failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodPut, "/api/albums/"+albumID+"/assets", map[string]any{
		"ids": []string{upV.ID, upP.ID},
	}, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/albums/{id}/assets failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}
	var albumBuckets []struct {
		TimeBucket string `json:"timeBucket"`
		Count      int    `json:"count"`
	}
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/timeline/buckets?albumId="+albumID, nil, &albumBuckets); err != nil || resp.StatusCode != http.StatusOK || len(albumBuckets) != 1 || albumBuckets[0].Count != 2 {
		t.Fatalf("timeline/buckets?albumId failed: err=%v status=%d buckets=%+v body=%s", err, resp.StatusCode, albumBuckets, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/timeline/bucket?albumId="+albumID+"&timeBucket="+albumBuckets[0].TimeBucket, nil, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("timeline/bucket?albumId failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodPatch, "/api/albums/"+albumID, map[string]any{
		"albumName":             "iOS Trip 2026",
		"albumThumbnailAssetId": upP.ID,
		"isPinned":              true,
	}, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/albums/{id} failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}
	albumSyncTypes := []string{"AlbumsV3", "AlbumUsersV1", "AlbumToAssetsV1"}
	albumEvents, err := ios.SyncStream(false, albumSyncTypes)
	if err != nil {
		t.Fatalf("initial album sync stream failed: %v", err)
	}
	sawAlV3, sawAlUser, sawAlP, sawAlV := false, false, false, false
	for _, ev := range albumEvents {
		switch ev.Type {
		case "AlbumV3":
			if ev.Data["id"] == albumID && ev.Data["name"] == "iOS Trip 2026" {
				if d, ok := ev.Data["description"].(string); !ok || d != "" {
					t.Fatalf("SyncAlbumV3.description must be non-null string, got %T (%#v)", ev.Data["description"], ev.Data["description"])
				}
				sawAlV3 = true
			}
		case "AlbumUserV1":
			if ev.Data["albumId"] == albumID && ev.Data["role"] == "owner" {
				sawAlUser = true
			}
		case "AlbumToAssetV1":
			if ev.Data["albumId"] == albumID && ev.Data["assetId"] == upP.ID {
				sawAlP = true
			}
			if ev.Data["albumId"] == albumID && ev.Data["assetId"] == upV.ID {
				sawAlV = true
			}
		}
	}
	if !sawAlV3 || !sawAlUser || !sawAlP || !sawAlV {
		t.Fatalf("missing album sync events: al=%v user=%v p=%v v=%v events=%+v", sawAlV3, sawAlUser, sawAlP, sawAlV, albumEvents)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(albumEvents)); err != nil {
		t.Fatalf("ack initial album sync: %v", err)
	}

	// 6.5. Verify Trash lifecycle + OpenAPI contract: soft delete emits AssetV2 with deletedAt,
	// timeline ?isTrashed=true lists it, restore clears deletedAt, and expiration emits AssetDeleteV1.
	if err := ios.DeleteAssets([]string{upP.ID}, false); err != nil {
		t.Fatalf("soft delete photo: %v", err)
	}
	softEvents, err := ios.SyncStream(false, []string{"AssetsV2", "AssetExifsV1"})
	if err != nil {
		t.Fatalf("sync after soft delete: %v", err)
	}
	sawTrashedAsset, sawTrashedExif := false, false
	for _, ev := range softEvents {
		switch ev.Type {
		case "AssetV2":
			if ev.Data["id"] == upP.ID && ev.Data["deletedAt"] != nil && ev.Data["deletedAt"] != "" {
				sawTrashedAsset = true
			}
		case "AssetExifV1":
			if ev.Data["assetId"] == upP.ID {
				sawTrashedExif = true
			}
		case "AssetDeleteV1":
			if ev.Data["assetId"] == upP.ID {
				t.Fatalf("soft delete must NOT emit AssetDeleteV1 for %s", upP.ID)
			}
		}
	}
	if !sawTrashedAsset || !sawTrashedExif {
		t.Fatalf("expected trashed AssetV2 & AssetExifV1 for %s, got %+v", upP.ID, softEvents)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(softEvents)); err != nil {
		t.Fatalf("ack soft delete sync: %v", err)
	}

	var trashBuckets []struct {
		TimeBucket string `json:"timeBucket"`
		Count      int    `json:"count"`
	}
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/timeline/buckets?isTrashed=true", nil, &trashBuckets); err != nil || resp.StatusCode != http.StatusOK || len(trashBuckets) != 1 || trashBuckets[0].Count != 1 {
		t.Fatalf("trash buckets check failed: err=%v status=%d buckets=%+v body=%s", err, resp.StatusCode, trashBuckets, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/timeline/bucket?isTrashed=true&timeBucket="+trashBuckets[0].TimeBucket, nil, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("trash bucket detail failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}

	restoredCount, err := ios.RestoreTrashAssets([]string{upP.ID})
	if err != nil || restoredCount != 1 {
		t.Fatalf("restore trash asset failed: count=%d err=%v", restoredCount, err)
	}
	restoreEvents, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("sync after restore: %v", err)
	}
	sawRestored := false
	for _, ev := range restoreEvents {
		if ev.Type == "AssetV2" && ev.Data["id"] == upP.ID && ev.Data["deletedAt"] == nil {
			sawRestored = true
		}
	}
	if !sawRestored {
		t.Fatalf("expected restored AssetV2 with deletedAt=null for %s, got %+v", upP.ID, restoreEvents)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(restoreEvents)); err != nil {
		t.Fatalf("ack restore sync: %v", err)
	}

	// Re-trash photo and advance fake clock past 30 days to verify auto-purge emits AssetDeleteV1.
	if err := ios.DeleteAssets([]string{upP.ID}, false); err != nil {
		t.Fatalf("re-trash photo: %v", err)
	}
	env.Advance(31 * 24 * time.Hour)
	purged, err := env.Server.Library().PurgeExpiredTrash(context.Background())
	if err != nil || purged != 1 {
		t.Fatalf("expected 1 expired trashed asset purged, got %d (err=%v)", purged, err)
	}
	purgeEvents, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("sync after trash expiration: %v", err)
	}
	sawPurged := false
	for _, ev := range purgeEvents {
		if ev.Type == "AssetDeleteV1" && ev.Data["assetId"] == upP.ID {
			sawPurged = true
		}
	}
	if !sawPurged {
		t.Fatalf("expected AssetDeleteV1 after trash expiration for %s, got %+v", upP.ID, purgeEvents)
	}
	// Ack purge & also assert album_assets tombstone was emitted for purged photo upP.
	if err := ios.PostSyncAck(BatchLastAcksByType(purgeEvents)); err != nil {
		t.Fatalf("ack purge sync: %v", err)
	}
	alAfterPurge, err := ios.SyncStream(false, albumSyncTypes)
	if err != nil {
		t.Fatalf("album sync after photo purge: %v", err)
	}
	sawPurgedMember := false
	for _, ev := range alAfterPurge {
		if ev.Type == "AlbumToAssetDeleteV1" && ev.Data["albumId"] == albumID && ev.Data["assetId"] == upP.ID {
			sawPurgedMember = true
		}
	}
	if !sawPurgedMember {
		t.Fatalf("expected AlbumToAssetDeleteV1 after purging %s, got %+v", upP.ID, alAfterPurge)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(alAfterPurge)); err != nil {
		t.Fatalf("ack album sync after purge: %v", err)
	}

	// Remove remaining video from album via DELETE /api/albums/{id}/assets and delete album.
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/albums/"+albumID+"/assets", map[string]any{
		"ids": []string{upV.ID},
	}, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/albums/{id}/assets failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/albums/"+albumID, nil, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /api/albums/{id} failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}
	alDelEvents, err := ios.SyncStream(false, albumSyncTypes)
	if err != nil {
		t.Fatalf("album sync after album delete: %v", err)
	}
	sawAlDel, sawAlUserDel, sawAlVDel := false, false, false
	for _, ev := range alDelEvents {
		switch ev.Type {
		case "AlbumDeleteV1":
			if ev.Data["albumId"] == albumID {
				sawAlDel = true
			}
		case "AlbumUserDeleteV1":
			if ev.Data["albumId"] == albumID && ev.Data["userId"] == user.ID {
				sawAlUserDel = true
			}
		case "AlbumToAssetDeleteV1":
			if ev.Data["albumId"] == albumID && ev.Data["assetId"] == upV.ID {
				sawAlVDel = true
			}
		}
	}
	if !sawAlDel || !sawAlUserDel || !sawAlVDel {
		t.Fatalf("missing album delete events: alDel=%v userDel=%v vDel=%v events=%+v", sawAlDel, sawAlUserDel, sawAlVDel, alDelEvents)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(alDelEvents)); err != nil {
		t.Fatalf("ack album delete sync: %v", err)
	}

	// Delete video -> incremental sync emits AssetDeleteV1.
	if err := ios.DeleteAssets([]string{upV.ID}, true); err != nil {
		t.Fatalf("delete video: %v", err)
	}
	delEvents, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("sync after delete: %v", err)
	}
	sawDel := false
	for _, ev := range delEvents {
		if ev.Type == "AssetDeleteV1" && ev.Data["assetId"] == upV.ID {
			sawDel = true
		}
	}
	if !sawDel {
		t.Fatalf("expected AssetDeleteV1 for %s, got %+v", upV.ID, delEvents)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(delEvents)); err != nil {
		t.Fatalf("ack delete sync: %v", err)
	}

	// 7. Reset resync emits SyncResetV1 first, then current state, then SyncCompleteV1.
	resetEvents, err := ios.SyncStream(true, []string{"AuthUsersV2", "AssetsV2", "AssetExifsV1"})
	if err != nil {
		t.Fatalf("reset sync: %v", err)
	}
	if len(resetEvents) < 2 || resetEvents[0].Type != "SyncResetV1" || resetEvents[len(resetEvents)-1].Type != "SyncCompleteV1" {
		t.Fatalf("unexpected reset stream bounds: %+v", resetEvents)
	}
	resetDelCount := 0
	for _, ev := range resetEvents {
		if ev.Type == "AssetDeleteV1" {
			resetDelCount++
		}
	}
	if resetDelCount != 2 {
		t.Fatalf("expected 2 AssetDeleteV1 tombstones in reset stream, got %d (%+v)", resetDelCount, resetEvents)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(resetEvents)); err != nil {
		t.Fatalf("ack reset sync: %v", err)
	}
	afterResetAcks, err := ios.GetSyncAck()
	if err != nil {
		t.Fatalf("GET sync/ack after reset: %v", err)
	}
	for _, a := range afterResetAcks {
		if a.Type == "SyncResetV1" {
			t.Fatalf("SyncResetV1 must not be persisted, got %+v", afterResetAcks)
		}
	}

	// Clear all acks via DELETE /api/sync/ack.
	if err := ios.DeleteSyncAck(nil); err != nil {
		t.Fatalf("DELETE sync/ack: %v", err)
	}
	cleared, err := ios.GetSyncAck()
	if err != nil || len(cleared) != 0 {
		t.Fatalf("expected empty acks after DELETE, got %+v (err=%v)", cleared, err)
	}

	// 8. Logout invalidates persistent cookie session.
	if err := ios.Logout(); err != nil {
		t.Fatalf("logout: %v", err)
	}
	resp, raw, err = ios.DoJSON(http.MethodPost, "/api/auth/validateToken", nil, nil)
	if err != nil {
		t.Fatalf("validateToken after logout error: %v", err)
	}
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(raw), "401") {
		t.Fatalf("expected 401 after logout, got %d: %s", resp.StatusCode, string(raw))
	}
}

func TestIOSProtocolDownloadArchive(t *testing.T) {
	img1 := MakeJPEG(t, 640, 480, color.RGBA{R: 220, G: 40, B: 40, A: 255})
	img2 := MakeJPEG(t, 680, 480, color.RGBA{R: 40, G: 200, B: 80, A: 255})
	img3 := MakeJPEG(t, 720, 480, color.RGBA{R: 40, G: 80, B: 220, A: 255})
	// Cap fits img1+img2 in one archive (testing duplicate filenames & zip.Store) while img1+img2+img3 splits and triggers 413.
	capBytes := int64(len(img1) + len(img2))

	env := NewTestEnv(t, TestEnvOptions{
		ModifyConfig: func(cfg *config.Config) {
			cfg.DownloadArchiveMaxBytes = capBytes
		},
	})
	alice := env.SeedUser("dl-alice@example.com", "Alice", "AlicePass123!", true)
	bob := env.SeedUser("dl-bob@example.com", "Bob", "BobPass123!", false)

	iosAlice := env.NewIOSClient()
	if _, err := iosAlice.Login(alice.Email, "AlicePass123!"); err != nil {
		t.Fatalf("alice login: %v", err)
	}
	iosBob := env.NewIOSClient()
	if _, err := iosBob.Login(bob.Email, "BobPass123!"); err != nil {
		t.Fatalf("bob login: %v", err)
	}

	upload := func(c *IOSClient, filename string, data []byte) string {
		t.Helper()
		sum := sha1.Sum(data)
		st, res, err := c.UploadAsset(filename, data, map[string]string{
			"fileCreatedAt":  "2026-12-10T10:00:00Z",
			"fileModifiedAt": "2026-12-10T10:00:00Z",
		}, base64.StdEncoding.EncodeToString(sum[:]))
		if err != nil || st != http.StatusCreated {
			t.Fatalf("upload %s failed: status=%d err=%v", filename, st, err)
		}
		return res.ID
	}

	id1 := upload(iosAlice, "SAME.jpg", img1)
	id2 := upload(iosAlice, "SAME.jpg", img2)
	id3 := upload(iosAlice, "THIRD.jpg", img3)
	idBob := upload(iosBob, "BOB.jpg", MakeJPEG(t, 320, 240, color.RGBA{R: 10, G: 10, B: 10, A: 255}))

	var albumResp struct {
		ID string `json:"id"`
	}
	if resp, raw, err := iosAlice.DoJSON(http.MethodPost, "/api/albums", map[string]any{
		"albumName": "Download Pack",
		"assetIds":  []string{id1, id2, id3},
	}, &albumResp); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create album failed: status=%d err=%v body=%s", resp.StatusCode, err, string(raw))
	}

	// OpenAPI-validated 201 download/info splits album across archives under download_archive_max_bytes.
	info, err := iosAlice.DownloadInfo(map[string]any{
		"albumId": albumResp.ID,
	})
	if err != nil {
		t.Fatalf("download/info failed: %v", err)
	}
	wantTotal := int64(len(img1) + len(img2) + len(img3))
	if info.TotalSize != wantTotal {
		t.Fatalf("expected totalSize=%d, got %d", wantTotal, info.TotalSize)
	}
	if len(info.Archives) < 2 {
		t.Fatalf("expected at least 2 split archives, got %+v", info.Archives)
	}

	// Oversized single archive request is rejected with 413.
	overResp, _, err := iosAlice.DownloadArchive([]string{id1, id2, id3}, "too-big")
	if err != nil {
		t.Fatalf("oversize download/archive request error: %v", err)
	}
	if overResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized archive, got %d", overResp.StatusCode)
	}

	// Cross-user isolation: Bob cannot query Alice's album or download Alice's asset.
	if resp, _, err := iosBob.DoJSON(http.MethodPost, "/api/download/info", map[string]any{
		"albumId": albumResp.ID,
	}, nil); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("bob download/info on alice album expected 404, got %d (err=%v)", resp.StatusCode, err)
	}
	bobArchResp, _, err := iosBob.DownloadArchive([]string{id1}, "steal")
	if err != nil || bobArchResp.StatusCode != http.StatusNotFound {
		t.Fatalf("bob download/archive on alice asset expected 404, got %d (err=%v)", bobArchResp.StatusCode, err)
	}
	_ = idBob

	// Valid single-pack request with duplicate filenames + unsafe archiveName produces clean uncompressed ZIP.
	archResp, zipBytes, err := iosAlice.DownloadArchive([]string{id1, id2}, "../bad:name.zip")
	if err != nil {
		t.Fatalf("download/archive failed: %v", err)
	}
	if archResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", archResp.StatusCode, string(zipBytes))
	}
	if ct := archResp.Header.Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("expected application/octet-stream, got %q", ct)
	}
	cd := archResp.Header.Get("Content-Disposition")
	if !strings.HasPrefix(cd, `attachment; filename="`) || !strings.HasSuffix(cd, `.zip"`) || strings.Contains(cd, ".zip.zip") || strings.Contains(cd, "..") {
		t.Fatalf("unexpected Content-Disposition: %q", cd)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatalf("open returned zip: %v", err)
	}
	if len(zr.File) != 2 {
		t.Fatalf("expected 2 entries in zip, got %d", len(zr.File))
	}
	want := map[string][]byte{"SAME.jpg": img1, "SAME-2.jpg": img2}
	for _, zf := range zr.File {
		if zf.Method != zip.Store {
			t.Errorf("entry %s expected zip.Store (%d), got %d", zf.Name, zip.Store, zf.Method)
		}
		exp, ok := want[zf.Name]
		if !ok {
			t.Errorf("unexpected zip entry %q", zf.Name)
			continue
		}
		rc, err := zf.Open()
		if err != nil {
			t.Fatalf("open entry %s: %v", zf.Name, err)
		}
		got, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read entry %s: %v", zf.Name, err)
		}
		if !bytes.Equal(got, exp) {
			t.Errorf("entry %s bytes mismatch", zf.Name)
		}
		delete(want, zf.Name)
	}
	if len(want) > 0 {
		t.Fatalf("missing zip entries: %v", want)
	}
}

func TestIOSProtocolSearchMetadataAndSuggestions(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("search-ios@example.com", "Search iOS", "SearchPass1!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "SearchPass1!"); err != nil {
		t.Fatalf("login: %v", err)
	}

	// Verify /api/server/features exposes search=true.
	resp, raw, err := ios.DoJSON(http.MethodGet, "/api/server/features", nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("features failed: status=%v err=%v body=%s", resp, err, string(raw))
	}
	if !strings.Contains(string(raw), `"search":true`) {
		t.Fatalf("expected search=true in /api/server/features, got %s", string(raw))
	}

	imgApple := MakeEXIFJPEG(t, 320, 240, color.RGBA{R: 100, G: 120, B: 200, A: 255}, "Apple", "iPhone 16 Pro", "2026:07:10 09:00:00")
	sumA := sha1.Sum(imgApple)
	stA, upA, err := ios.UploadAsset("APPLE_01.jpg", imgApple, map[string]string{
		"fileCreatedAt":  "2026-07-10T09:00:00Z",
		"fileModifiedAt": "2026-07-10T09:00:00Z",
		"isFavorite":     "true",
	}, base64.StdEncoding.EncodeToString(sumA[:]))
	if err != nil || stA != 201 {
		t.Fatalf("upload apple failed: status=%d err=%v", stA, err)
	}

	imgSony := MakeEXIFJPEG(t, 320, 240, color.RGBA{R: 200, G: 80, B: 60, A: 255}, "Sony", "A7C II", "2026:08:15 16:00:00")
	sumS := sha1.Sum(imgSony)
	stS, upS, err := ios.UploadAsset("SONY_02.jpg", imgSony, map[string]string{
		"fileCreatedAt":  "2026-08-15T16:00:00Z",
		"fileModifiedAt": "2026-08-15T16:00:00Z",
	}, base64.StdEncoding.EncodeToString(sumS[:]))
	if err != nil || stS != 201 {
		t.Fatalf("upload sony failed: status=%d err=%v", stS, err)
	}

	// OpenAPI-validated search metadata (top-level fields).
	resp, raw, err = ios.DoJSON(http.MethodPost, "/api/search/metadata", map[string]any{
		"originalFileName": "APPLE",
		"isFavorite":       true,
		"make":             "Apple",
		"model":            "iPhone 16 Pro",
		"type":             "IMAGE",
		"takenAfter":       "2026-07-01T00:00:00Z",
		"takenBefore":      "2026-07-31T23:59:59Z",
	}, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("search/metadata top-level failed: err=%v body=%s", err, string(raw))
	}
	if !strings.Contains(string(raw), upA.ID) || strings.Contains(string(raw), upS.ID) {
		t.Fatalf("unexpected search result: %s", string(raw))
	}

	// OpenAPI-validated search metadata (structured v4.0.1 filter).
	resp, raw, err = ios.DoJSON(http.MethodPost, "/api/search/metadata", map[string]any{
		"filter": map[string]any{
			"make": map[string]any{"eq": "Sony"},
			"type": map[string]any{"eq": "IMAGE"},
		},
		"size": 1,
		"page": 1,
	}, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("search/metadata structured filter failed: err=%v body=%s", err, string(raw))
	}
	if !strings.Contains(string(raw), upS.ID) || strings.Contains(string(raw), upA.ID) {
		t.Fatalf("unexpected structured filter result: %s", string(raw))
	}

	// OpenAPI-validated search suggestions (camera-make & cascading camera-model).
	resp, raw, err = ios.DoJSON(http.MethodGet, "/api/search/suggestions?type=camera-make", nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("suggestions camera-make failed: err=%v body=%s", err, string(raw))
	}
	if !strings.Contains(string(raw), "Apple") || !strings.Contains(string(raw), "Sony") {
		t.Fatalf("expected Apple and Sony in suggestions, got %s", string(raw))
	}
	resp, raw, err = ios.DoJSON(http.MethodGet, "/api/search/suggestions?type=camera-model&make=Apple", nil, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("suggestions camera-model failed: err=%v body=%s", err, string(raw))
	}
	if !strings.Contains(string(raw), "iPhone 16 Pro") || strings.Contains(string(raw), "A7C II") {
		t.Fatalf("unexpected camera-model cascade: %s", string(raw))
	}

	// Soft-delete Sony and verify default excludes it while withDeleted=true includes it.
	if err := ios.DeleteAssets([]string{upS.ID}, false); err != nil {
		t.Fatalf("soft-delete sony: %v", err)
	}
	resp, raw, err = ios.DoJSON(http.MethodPost, "/api/search/metadata", map[string]any{}, nil)
	if err != nil || resp.StatusCode != http.StatusOK || strings.Contains(string(raw), upS.ID) {
		t.Fatalf("expected trashed sony excluded by default: err=%v body=%s", err, string(raw))
	}
	resp, raw, err = ios.DoJSON(http.MethodPost, "/api/search/metadata", map[string]any{"withDeleted": true}, nil)
	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), upS.ID) {
		t.Fatalf("expected trashed sony included with withDeleted=true: err=%v body=%s", err, string(raw))
	}
}

func TestIOSProtocolAlbumsV2SyncOrder(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	user := env.SeedUser("ios-v2@example.com", "iOS V2", "IosV2Pass1!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "IosV2Pass1!"); err != nil {
		t.Fatalf("login: %v", err)
	}

	img := MakeEXIFJPEG(t, 320, 240, color.RGBA{R: 60, G: 130, B: 210, A: 255}, "Apple", "iPhone 16 Pro", "2026:12:15 10:00:00")
	sum := sha1.Sum(img)
	st, up, err := ios.UploadAsset("V2_ALBUM.jpg", img, map[string]string{
		"fileCreatedAt":  "2026-12-15T10:00:00Z",
		"fileModifiedAt": "2026-12-15T10:00:00Z",
	}, base64.StdEncoding.EncodeToString(sum[:]))
	if err != nil || st != http.StatusCreated {
		t.Fatalf("upload failed: status=%d err=%v", st, err)
	}
	env.WaitForThumbs(user.ID, 10*time.Second, up.ID)

	var album map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/albums", map[string]any{
		"albumName":   "iOS Legacy V2",
		"description": nil,
		"assetIds":    []string{up.ID},
	}, &album); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("create album failed: err=%v status=%d body=%s", err, resp.StatusCode, string(raw))
	}
	albumID := album["id"].(string)

	// Simulate iOS official app sync request using AlbumsV2 (OpenAPI 3.1 validated by ios.SyncStream).
	reqTypes := []string{"AuthUsersV2", "UsersV1", "AssetsV2", "AlbumsV2", "AlbumUsersV1", "AlbumToAssetsV1"}
	events, err := ios.SyncStream(false, reqTypes)
	if err != nil {
		t.Fatalf("AlbumsV2 sync stream failed: %v", err)
	}

	pos := make(map[string]int)
	sawAlbumV2, sawAlbumUser, sawAlbumToAsset := false, false, false
	for i, ev := range events {
		if _, ok := pos[ev.Type]; !ok {
			pos[ev.Type] = i
		}
		switch ev.Type {
		case "AlbumV3":
			t.Fatalf("unexpected AlbumV3 when client requested AlbumsV2")
		case "AlbumV2":
			if _, hasPinned := ev.Data["isPinned"]; hasPinned {
				t.Fatalf("SyncAlbumV2 must not contain isPinned: %+v", ev.Data)
			}
			if d, ok := ev.Data["description"].(string); !ok || d != "" {
				t.Fatalf("SyncAlbumV2.description must be non-null string, got %T (%#v)", ev.Data["description"], ev.Data["description"])
			}
			if ev.Data["id"] == albumID {
				sawAlbumV2 = true
			}
		case "AlbumUserV1":
			if ev.Data["albumId"] == albumID && ev.Data["userId"] == user.ID && ev.Data["role"] == "owner" {
				sawAlbumUser = true
			}
		case "AlbumToAssetV1":
			if ev.Data["albumId"] == albumID && ev.Data["assetId"] == up.ID {
				sawAlbumToAsset = true
			}
		}
	}
	if !sawAlbumV2 || !sawAlbumUser || !sawAlbumToAsset {
		t.Fatalf("missing AlbumsV2 sync events: albumV2=%v user=%v toAsset=%v events=%+v", sawAlbumV2, sawAlbumUser, sawAlbumToAsset, events)
	}
	if !(pos["UserV1"] < pos["AssetV2"] && pos["AssetV2"] < pos["AlbumV2"] && pos["AlbumV2"] < pos["AlbumUserV1"] && pos["AlbumUserV1"] < pos["AlbumToAssetV1"]) {
		t.Fatalf("invalid Sync v2 ordering (must be UserV1 < AssetV2 < AlbumV2 < AlbumUserV1 < AlbumToAssetV1): %v", pos)
	}

	if err := ios.PostSyncAck(BatchLastAcksByType(events)); err != nil {
		t.Fatalf("ack AlbumsV2 stream failed: %v", err)
	}
	acks, err := ios.GetSyncAck()
	if err != nil {
		t.Fatalf("GET sync/ack failed: %v", err)
	}
	hasAlbumV2Ack := false
	for _, a := range acks {
		if a.Type == "AlbumV2" {
			hasAlbumV2Ack = true
		}
	}
	if !hasAlbumV2Ack {
		t.Fatalf("expected AlbumV2 persisted in sync/ack, got %+v", acks)
	}

	// Subsequent sync emits only SyncCompleteV1.
	nextEvents, err := ios.SyncStream(false, reqTypes)
	if err != nil {
		t.Fatalf("incremental AlbumsV2 sync failed: %v", err)
	}
	if len(nextEvents) != 1 || nextEvents[0].Type != "SyncCompleteV1" {
		t.Fatalf("expected only SyncCompleteV1 on incremental sync, got %+v", nextEvents)
	}
}

func TestIOSProtocolLivePhotoLifecycle(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("liveios@example.com", "Live iOS", "LivePass123!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "LivePass123!"); err != nil {
		t.Fatalf("login: %v", err)
	}

	// Upload hidden companion .mov first, then parent still image with livePhotoVideoId.
	movData := MinimalH264MP4(t)
	movSum := sha1.Sum(movData)
	stM, upM, err := ios.UploadAsset("IMG_LIVE.MOV", movData, map[string]string{
		"fileCreatedAt":  "2026-12-06T10:00:00Z",
		"fileModifiedAt": "2026-12-06T10:00:00Z",
		"visibility":     "hidden",
		"duration":       "1000",
	}, base64.StdEncoding.EncodeToString(movSum[:]))
	if err != nil || stM != 201 {
		t.Fatalf("upload companion mov failed: status=%d err=%v", stM, err)
	}

	jpgData := MakeJPEG(t, 400, 300, color.RGBA{R: 50, G: 120, B: 200, A: 255})
	jpgSum := sha1.Sum(jpgData)
	stP, upP, err := ios.UploadAsset("IMG_LIVE.JPG", jpgData, map[string]string{
		"fileCreatedAt":    "2026-12-06T10:00:00Z",
		"fileModifiedAt":   "2026-12-06T10:00:00Z",
		"livePhotoVideoId": upM.ID,
	}, base64.StdEncoding.EncodeToString(jpgSum[:]))
	if err != nil || stP != 201 {
		t.Fatalf("upload parent live photo failed: status=%d err=%v", stP, err)
	}

	// Single-asset read and playback for hidden companion must succeed.
	resp, raw, err := ios.DoJSON(http.MethodGet, "/api/assets/"+upM.ID, nil, nil)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET hidden companion failed: %d %v %s", resp.StatusCode, err, string(raw))
	}
	pbResp, pbRaw, err := ios.Do(http.MethodGet, "/api/assets/"+upM.ID+"/video/playback", nil, nil)
	if err != nil || pbResp.StatusCode != 200 || len(pbRaw) != len(movData) {
		t.Fatalf("playback hidden companion failed: %d len=%d err=%v", pbResp.StatusCode, len(pbRaw), err)
	}

	// Baseline sync receives both hidden companion and parent image (companion before parent).
	initEvs, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(initEvs)); err != nil {
		t.Fatalf("ack initial sync: %v", err)
	}

	// Soft delete parent -> companion stays active and hidden (matching Immich); Sync emits only parent soft-deleted.
	delResp, delRaw, err := ios.DoJSON(http.MethodDelete, "/api/assets", map[string]any{
		"ids":   []string{upP.ID},
		"force": false,
	}, nil)
	if err != nil || delResp.StatusCode != 204 {
		t.Fatalf("soft delete live photo failed: %d %v %s", delResp.StatusCode, err, string(delRaw))
	}

	softEvs, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("sync after soft delete: %v", err)
	}
	var softIDs []string
	for _, ev := range softEvs {
		if ev.Type == "AssetV2" {
			id, _ := ev.Data["id"].(string)
			softIDs = append(softIDs, id)
			if id == upM.ID {
				t.Fatalf("soft delete must NOT emit companion AssetV2, got %+v", ev.Data)
			}
			if id == upP.ID && (ev.Data["deletedAt"] == nil || ev.Data["deletedAt"] == "") {
				t.Fatalf("expected parent deletedAt set on soft delete, got %+v", ev.Data)
			}
		}
	}
	if len(softIDs) != 1 || softIDs[0] != upP.ID {
		t.Fatalf("expected only parent in soft delete sync, got %v", softIDs)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(softEvs)); err != nil {
		t.Fatalf("ack soft delete sync: %v", err)
	}

	var compAfterSoft map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/assets/"+upM.ID, nil, &compAfterSoft); err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET companion after soft delete failed: %d %v %s", resp.StatusCode, err, string(raw))
	}
	if compAfterSoft["deletedAt"] != nil || compAfterSoft["visibility"] != "hidden" {
		t.Fatalf("expected companion active & hidden after soft delete, got deletedAt=%v visibility=%v", compAfterSoft["deletedAt"], compAfterSoft["visibility"])
	}

	var trashBuckets []struct {
		TimeBucket string `json:"timeBucket"`
		Count      int    `json:"count"`
	}
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/timeline/buckets?isTrashed=true", nil, &trashBuckets); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("get trash buckets failed: %v %s", err, string(raw))
	}
	if len(trashBuckets) != 1 || trashBuckets[0].Count != 1 {
		t.Fatalf("expected 1 visible item in trash bucket, got %+v", trashBuckets)
	}

	// Restore -> count = 1, Sync emits only parent restored.
	resResp, resRaw, err := ios.DoJSON(http.MethodPost, "/api/trash/restore/assets", map[string]any{
		"ids": []string{upP.ID},
	}, nil)
	if err != nil || resResp.StatusCode != 200 {
		t.Fatalf("restore live photo failed: %d %v %s", resResp.StatusCode, err, string(resRaw))
	}
	if !strings.Contains(string(resRaw), `"count":1`) {
		t.Fatalf("expected restore count=1 (hidden excluded), got %s", string(resRaw))
	}
	restoreEvs, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("sync after restore: %v", err)
	}
	var restoreIDs []string
	for _, ev := range restoreEvs {
		if ev.Type == "AssetV2" {
			id, _ := ev.Data["id"].(string)
			if ev.Data["deletedAt"] != nil {
				t.Fatalf("expected restored AssetV2 with deletedAt=null, got %+v", ev.Data)
			}
			restoreIDs = append(restoreIDs, id)
		}
	}
	if len(restoreIDs) != 1 || restoreIDs[0] != upP.ID {
		t.Fatalf("expected restore AssetV2 only for parent, got %v", restoreIDs)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(restoreEvs)); err != nil {
		t.Fatalf("ack restore sync: %v", err)
	}

	// Soft delete again + empty trash -> count = 1, Sync emits AssetDeleteV1 parent BEFORE companion.
	if delResp, delRaw, err := ios.DoJSON(http.MethodDelete, "/api/assets", map[string]any{
		"ids":   []string{upP.ID},
		"force": false,
	}, nil); err != nil || delResp.StatusCode != 204 {
		t.Fatalf("second soft delete failed: %d %v %s", delResp.StatusCode, err, string(delRaw))
	}
	emptyResp, emptyRaw, err := ios.DoJSON(http.MethodPost, "/api/trash/empty", map[string]any{}, nil)
	if err != nil || emptyResp.StatusCode != 200 {
		t.Fatalf("empty trash failed: %d %v %s", emptyResp.StatusCode, err, string(emptyRaw))
	}
	if !strings.Contains(string(emptyRaw), `"count":1`) {
		t.Fatalf("expected empty trash count=1 (hidden excluded), got %s", string(emptyRaw))
	}
	purgeEvs, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("sync after empty trash: %v", err)
	}
	var delOrder []string
	for _, ev := range purgeEvs {
		if ev.Type == "AssetDeleteV1" {
			id, _ := ev.Data["assetId"].(string)
			delOrder = append(delOrder, id)
		}
	}
	if len(delOrder) != 2 || delOrder[0] != upP.ID || delOrder[1] != upM.ID {
		t.Fatalf("expected purge AssetDeleteV1 order [parent, companion], got %v", delOrder)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(purgeEvs)); err != nil {
		t.Fatalf("ack purge sync: %v", err)
	}

	// Force-delete a Live Photo pair directly -> emits AssetDeleteV1 [parent, companion] and both return 404.
	movData2 := append(append([]byte{}, movData...), 0)
	movSum2 := sha1.Sum(movData2)
	stM2, upM2, err := ios.UploadAsset("IMG_LIVE2.MOV", movData2, map[string]string{
		"fileCreatedAt":  "2026-12-06T11:00:00Z",
		"fileModifiedAt": "2026-12-06T11:00:00Z",
		"visibility":     "hidden",
		"duration":       "1000",
	}, base64.StdEncoding.EncodeToString(movSum2[:]))
	if err != nil || stM2 != 201 {
		t.Fatalf("upload second companion mov failed: status=%d err=%v", stM2, err)
	}
	jpgData2 := MakeJPEG(t, 404, 300, color.RGBA{R: 70, G: 130, B: 210, A: 255})
	jpgSum2 := sha1.Sum(jpgData2)
	stP2, upP2, err := ios.UploadAsset("IMG_LIVE2.JPG", jpgData2, map[string]string{
		"fileCreatedAt":    "2026-12-06T11:00:00Z",
		"fileModifiedAt":   "2026-12-06T11:00:00Z",
		"livePhotoVideoId": upM2.ID,
	}, base64.StdEncoding.EncodeToString(jpgSum2[:]))
	if err != nil || stP2 != 201 {
		t.Fatalf("upload second parent live photo failed: status=%d err=%v", stP2, err)
	}
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/assets", map[string]any{
		"ids":   []string{upP2.ID},
		"force": true,
	}, nil); err != nil || resp.StatusCode != 204 {
		t.Fatalf("force delete live photo failed: %d %v %s", resp.StatusCode, err, string(raw))
	}
	forceEvs, err := ios.SyncStream(false, []string{"AssetsV2"})
	if err != nil {
		t.Fatalf("sync after force delete: %v", err)
	}
	var forceDelOrder []string
	for _, ev := range forceEvs {
		if ev.Type == "AssetDeleteV1" {
			id, _ := ev.Data["assetId"].(string)
			forceDelOrder = append(forceDelOrder, id)
		}
	}
	if len(forceDelOrder) != 2 || forceDelOrder[0] != upP2.ID || forceDelOrder[1] != upM2.ID {
		t.Fatalf("expected force delete AssetDeleteV1 order [parent, companion], got %v", forceDelOrder)
	}
	for _, id := range []string{upP2.ID, upM2.ID} {
		if resp, _, err := ios.DoJSON(http.MethodGet, "/api/assets/"+id, nil, nil); err != nil || resp.StatusCode != 404 {
			t.Fatalf("expected 404 for force-deleted %s, got %d err=%v", id, resp.StatusCode, err)
		}
	}
}

func TestIOSProtocolMetadataEditAndDescriptionSearch(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("meta-ios@example.com", "Meta User", "MetaPass123!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "MetaPass123!"); err != nil {
		t.Fatalf("login: %v", err)
	}

	p1 := MakeJPEG(t, 400, 300, color.RGBA{R: 220, G: 110, B: 60, A: 255})
	p2 := MakeJPEG(t, 400, 300, color.RGBA{R: 60, G: 110, B: 220, A: 255})
	s1, s2 := sha1.Sum(p1), sha1.Sum(p2)
	st1, up1, err := ios.UploadAsset("META_ONE.jpg", p1, map[string]string{
		"fileCreatedAt":  "2026-12-10T08:00:00Z",
		"fileModifiedAt": "2026-12-10T08:00:00Z",
	}, base64.StdEncoding.EncodeToString(s1[:]))
	if err != nil || st1 != http.StatusCreated {
		t.Fatalf("upload p1: %d %v", st1, err)
	}
	st2, up2, err := ios.UploadAsset("META_TWO.jpg", p2, map[string]string{
		"fileCreatedAt":  "2026-12-11T08:00:00Z",
		"fileModifiedAt": "2026-12-11T08:00:00Z",
	}, base64.StdEncoding.EncodeToString(s2[:]))
	if err != nil || st2 != http.StatusCreated {
		t.Fatalf("upload p2: %d %v", st2, err)
	}

	initEvs, err := ios.SyncStream(false, []string{"AssetsV2", "AssetExifsV1"})
	if err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	if err := ios.PostSyncAck(BatchLastAcksByType(initEvs)); err != nil {
		t.Fatalf("ack initial sync: %v", err)
	}

	// Single PATCH updates dateTimeOriginal + description (validates AssetResponseDto against OpenAPI).
	var patched map[string]any
	resp, raw, err := ios.DoJSON(http.MethodPatch, "/api/assets/"+up1.ID, map[string]any{
		"dateTimeOriginal": "2026-08-20T15:45:00+08:00",
		"description":      "Kyoto Temple Walk",
	}, &patched)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/assets/{id} failed: %d %v %s", resp.StatusCode, err, string(raw))
	}
	exInfo := patched["exifInfo"].(map[string]any)
	if exInfo["description"] != "Kyoto Temple Walk" || patched["localDateTime"] != "2026-08-20T15:45:00+08:00" {
		t.Fatalf("unexpected patched asset: %v", patched)
	}

	// Bulk PATCH archives up2 and adds description.
	if bResp, bRaw, err := ios.DoJSON(http.MethodPatch, "/api/assets", map[string]any{
		"ids":         []string{up2.ID},
		"visibility":  "archive",
		"description": "Receipt Backup",
	}, nil); err != nil || bResp.StatusCode != http.StatusNoContent {
		t.Fatalf("bulk PATCH failed: %d %v %s", bResp.StatusCode, err, string(bRaw))
	}

	// Search by top-level description and structured filter.description.
	var sr1, sr2 map[string]any
	if r, b, err := ios.DoJSON(http.MethodPost, "/api/search/metadata", map[string]any{"description": "kyoto"}, &sr1); err != nil || r.StatusCode != 200 {
		t.Fatalf("search top-level description: %d %v %s", r.StatusCode, err, string(b))
	}
	items1 := sr1["assets"].(map[string]any)["items"].([]any)
	if len(items1) != 1 || items1[0].(map[string]any)["id"] != up1.ID {
		t.Fatalf("expected only up1 for kyoto search, got %v", items1)
	}
	if r, b, err := ios.DoJSON(http.MethodPost, "/api/search/metadata", map[string]any{
		"filter": map[string]any{"description": map[string]any{"like": "%receipt%"}},
	}, &sr2); err != nil || r.StatusCode != 200 {
		t.Fatalf("search structured description: %d %v %s", r.StatusCode, err, string(b))
	}
	items2 := sr2["assets"].(map[string]any)["items"].([]any)
	if len(items2) != 1 || items2[0].(map[string]any)["id"] != up2.ID {
		t.Fatalf("expected only up2 for receipt search, got %v", items2)
	}

	// Clear description on up2 via null and verify SyncAssetExifV1 emits null and passes OpenAPI validation.
	if cResp, cRaw, err := ios.DoJSON(http.MethodPatch, "/api/assets/"+up2.ID, map[string]any{"description": nil}, nil); err != nil || cResp.StatusCode != 200 {
		t.Fatalf("clear description failed: %d %v %s", cResp.StatusCode, err, string(cRaw))
	}

	syncEvs, err := ios.SyncStream(false, []string{"AssetsV2", "AssetExifsV1"})
	if err != nil {
		t.Fatalf("sync after edits: %v", err)
	}
	gotExif := map[string]map[string]any{}
	for _, ev := range syncEvs {
		if ev.Type == "AssetExifV1" {
			gotExif[ev.Data["assetId"].(string)] = ev.Data
		}
	}
	if gotExif[up1.ID]["description"] != "Kyoto Temple Walk" {
		t.Fatalf("expected up1 description synced, got %v", gotExif[up1.ID])
	}
	if gotExif[up2.ID]["description"] != nil {
		t.Fatalf("expected up2 cleared description=null synced, got %v", gotExif[up2.ID])
	}
}

func TestIOSProtocolSessionsAPIKeysAndChangePassword(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{FFmpegPath: FindFFmpeg()})
	user := env.SeedUser("sec@example.com", "Sec User", "SecPass123!", true)

	ios1 := env.NewIOSClient()
	if _, err := ios1.Login(user.Email, "SecPass123!"); err != nil {
		t.Fatalf("ios1 login: %v", err)
	}
	ios2 := env.NewIOSClient()
	if _, err := ios2.Login(user.Email, "SecPass123!"); err != nil {
		t.Fatalf("ios2 login: %v", err)
	}

	// Sessions list & OpenAPI schema validation.
	var sessions []map[string]any
	if resp, raw, err := ios1.DoJSON(http.MethodGet, "/api/sessions", nil, &sessions); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/sessions: %d %v %s", resp.StatusCode, err, string(raw))
	}
	if len(sessions) != 2 {
		t.Fatalf("expected 2 sessions, got %d", len(sessions))
	}
	var currentCount int
	var otherID string
	for _, s := range sessions {
		if s["current"] == true {
			currentCount++
		} else {
			otherID = s["id"].(string)
		}
		if _, has := s["expiresAt"]; has {
			t.Fatalf("expected expiresAt omitted, got %v", s)
		}
	}
	if currentCount != 1 || otherID == "" {
		t.Fatalf("expected 1 current and 1 other session, got %v", sessions)
	}

	// Session calling GET /api/api-keys/me must get 400.
	if resp, raw, err := ios1.DoJSON(http.MethodGet, "/api/api-keys/me", nil, nil); err != nil || resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for session calling /api/api-keys/me, got %d %v %s", resp.StatusCode, err, string(raw))
	}

	// Create three scoped API keys and verify OpenAPI ApiKeyCreateResponseDto.
	createKey := func(name string, perms []string) (id, secret string) {
		var out map[string]any
		resp, raw, err := ios1.DoJSON(http.MethodPost, "/api/api-keys", map[string]any{
			"name":        name,
			"permissions": perms,
		}, &out)
		if err != nil || resp.StatusCode != http.StatusCreated {
			t.Fatalf("create key %s: %d %v %s", name, resp.StatusCode, err, string(raw))
		}
		return out["id"].(string), out["secret"].(string)
	}
	allID, allSecret := createKey("all", []string{"all"})
	roID, roSecret := createKey("readonly", []string{
		"asset.read", "asset.view", "asset.download", "asset.statistics",
		"album.read", "album.download", "timeline.read", "timeline.download",
		"archive.read", "user.read", "userConfig.read",
	})
	_, upSecret := createKey("upload", []string{"asset.read", "asset.upload"})

	// Independent cookieless HTTP client strictly using x-api-key.
	rawClient := &http.Client{Timeout: 15 * time.Second}
	apiKeyDo := func(method, path, key string, body any) (*http.Response, []byte) {
		t.Helper()
		var rd io.Reader
		ct := ""
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rd = bytes.NewReader(b)
			ct = "application/json"
		}
		req, err := http.NewRequest(method, env.BaseURL+path, rd)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("x-api-key", key)
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		resp, err := rawClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s failed: %v", method, path, err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if err := env.Validator.ValidateResponse(method, path, resp.StatusCode, resp.Header.Get("Content-Type"), raw); err != nil {
				t.Fatalf("OpenAPI mismatch for %s %s (%d): %v (body=%s)", method, path, resp.StatusCode, err, string(raw))
			}
		}
		return resp, raw
	}

	// GET /api/api-keys/me with cookieless x-api-key succeeds and passes OpenAPI validation.
	if resp, raw := apiKeyDo(http.MethodGet, "/api/api-keys/me", roSecret, nil); resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), roID) {
		t.Fatalf("expected 200 with roID from /api/api-keys/me, got %d %s", resp.StatusCode, string(raw))
	}

	// Read-only key allows GET & read-only POST, blocks mutations.
	if resp, raw := apiKeyDo(http.MethodPost, "/api/search/metadata", roSecret, map[string]any{}); resp.StatusCode != http.StatusOK {
		t.Fatalf("ro key search expected 200, got %d %s", resp.StatusCode, string(raw))
	}
	if resp, raw := apiKeyDo(http.MethodPost, "/api/albums", roSecret, map[string]any{"albumName": "Blocked"}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("ro key create album expected 403, got %d %s", resp.StatusCode, string(raw))
	}
	if resp, raw := apiKeyDo(http.MethodPost, "/api/assets/bulk-upload-check", roSecret, map[string]any{"assets": []any{}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("ro key bulk-upload-check expected 403, got %d %s", resp.StatusCode, string(raw))
	}

	// Upload key allows bulk-upload-check and real multipart upload, blocks non-upload mutations.
	if resp, raw := apiKeyDo(http.MethodPost, "/api/assets/bulk-upload-check", upSecret, map[string]any{"assets": []any{}}); resp.StatusCode != http.StatusOK {
		t.Fatalf("upload key bulk-upload-check expected 200, got %d %s", resp.StatusCode, string(raw))
	}
	imgBytes := MakeEXIFJPEG(t, 320, 240, color.RGBA{R: 100, G: 160, B: 220, A: 255}, "Apple", "iPhone 16", "2026:12:20 12:00:00")
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("deviceAssetId", "cli-1")
	_ = mw.WriteField("deviceId", "cli")
	_ = mw.WriteField("fileCreatedAt", "2026-12-20T12:00:00Z")
	_ = mw.WriteField("fileModifiedAt", "2026-12-20T12:00:00Z")
	fw, _ := mw.CreateFormFile("assetData", "CLI_UPLOAD.jpg")
	_, _ = fw.Write(imgBytes)
	_ = mw.Close()
	upReq, _ := http.NewRequest(http.MethodPost, env.BaseURL+"/api/assets", &mpBuf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upReq.Header.Set("x-api-key", upSecret)
	upResp, err := rawClient.Do(upReq)
	if err != nil {
		t.Fatalf("upload key POST /api/assets failed: %v", err)
	}
	upRaw, _ := io.ReadAll(upResp.Body)
	_ = upResp.Body.Close()
	if upResp.StatusCode != http.StatusCreated {
		t.Fatalf("upload key POST /api/assets expected 201, got %d %s", upResp.StatusCode, string(upRaw))
	}
	if resp, _ := apiKeyDo(http.MethodPatch, "/api/assets", upSecret, map[string]any{"ids": []string{}, "isFavorite": true}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("upload key PATCH /api/assets expected 403, got %d", resp.StatusCode)
	}

	// "all" API key allows business write, blocked on requireSession endpoints.
	if resp, raw := apiKeyDo(http.MethodPost, "/api/albums", allSecret, map[string]any{"albumName": "AllKeyAlbum"}); resp.StatusCode != http.StatusCreated {
		t.Fatalf("all key POST /api/albums expected 201, got %d %s", resp.StatusCode, string(raw))
	}
	for _, ep := range [][2]string{
		{http.MethodGet, "/api/admin/status"},
		{http.MethodGet, "/api/sessions"},
		{http.MethodPost, "/api/auth/change-password"},
		{http.MethodPost, "/api/sync/stream"},
		{http.MethodGet, "/api/api-keys"},
		{http.MethodDelete, "/api/api-keys/" + allID},
	} {
		if resp, raw := apiKeyDo(ep[0], ep[1], allSecret, nil); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("all key %s %s expected 403, got %d %s", ep[0], ep[1], resp.StatusCode, string(raw))
		}
	}

	// List/Patch/Delete API keys via session.
	var listKeys []map[string]any
	if resp, raw, err := ios1.DoJSON(http.MethodGet, "/api/api-keys", nil, &listKeys); err != nil || resp.StatusCode != http.StatusOK || len(listKeys) != 3 {
		t.Fatalf("GET /api/api-keys: %d %v %s", resp.StatusCode, err, string(raw))
	}
	if resp, raw, err := ios1.DoJSON(http.MethodPatch, "/api/api-keys/"+roID, map[string]any{"name": "ro-v2"}, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/api-keys/{id}: %d %v %s", resp.StatusCode, err, string(raw))
	}
	if resp, raw, err := ios1.DoJSON(http.MethodDelete, "/api/api-keys/"+roID, nil, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /api/api-keys/{id}: %d %v %s", resp.StatusCode, err, string(raw))
	}

	// Revoke other session and verify ios2 gets 401.
	if resp, raw, err := ios1.DoJSON(http.MethodDelete, "/api/sessions/"+otherID, nil, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /api/sessions/{id}: %d %v %s", resp.StatusCode, err, string(raw))
	}
	if resp, _, err := ios2.DoJSON(http.MethodGet, "/api/users/me", nil, nil); err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected revoked ios2 to get 401, got %d %v", resp.StatusCode, err)
	}

	// Change password with invalidateSessions=true and re-login with new password.
	var updatedUser map[string]any
	if resp, raw, err := ios1.DoJSON(http.MethodPost, "/api/auth/change-password", map[string]any{
		"password":           "SecPass123!",
		"newPassword":        "NewSecPass456!",
		"invalidateSessions": true,
	}, &updatedUser); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("change-password: %d %v %s", resp.StatusCode, err, string(raw))
	}
	ios3 := env.NewIOSClient()
	if _, err := ios3.Login(user.Email, "SecPass123!"); err == nil {
		t.Fatalf("expected old password login to fail")
	}
	if _, err := ios3.Login(user.Email, "NewSecPass456!"); err != nil {
		t.Fatalf("expected new password login to succeed: %v", err)
	}
}
