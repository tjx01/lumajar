package server

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"image"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/tjx01/lumajar/internal/syncv2"
)

type parsedSyncEvent struct {
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
	Ack  string         `json:"ack"`
}

func parseJSONLStream(t *testing.T, body []byte) []parsedSyncEvent {
	t.Helper()
	var events []parsedSyncEvent
	scanner := bufio.NewScanner(bytes.NewReader(body))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			t.Fatalf("invalid JSONL line %q: %v", line, err)
		}
		rawAck, hasAck := raw["ack"]
		if !hasAck {
			t.Fatalf("JSONL line missing required \"ack\" key: %s", line)
		}
		trimmedAck := bytes.TrimSpace(rawAck)
		var ackStr string
		if len(trimmedAck) == 0 || trimmedAck[0] != '"' || json.Unmarshal(trimmedAck, &ackStr) != nil {
			t.Fatalf("JSONL line \"ack\" must be non-null string, got %s in %s", rawAck, line)
		}
		var ev parsedSyncEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("invalid JSONL line %q: %v", line, err)
		}
		events = append(events, ev)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan JSONL: %v", err)
	}
	return events
}

func collectAcks(events []parsedSyncEvent) []string {
	var acks []string
	for _, ev := range events {
		if ev.Ack != "" {
			acks = append(acks, ev.Ack)
		}
	}
	return acks
}

// batchLastAcksByType mimics Immich iOS SyncStreamService._processBatch,
// which acks [batch.last.ack] for each contiguous event type batch including control events.
func batchLastAcksByType(events []parsedSyncEvent) []string {
	var out []string
	for i := 0; i < len(events); {
		j := i + 1
		for j < len(events) && events[j].Type == events[i].Type {
			j++
		}
		out = append(out, events[j-1].Ack)
		i = j
	}
	return out
}

func assertCompleteAck(t *testing.T, ev parsedSyncEvent) {
	t.Helper()
	if ev.Type != syncv2.EntityCompleteV1 {
		t.Fatalf("expected SyncCompleteV1, got %+v", ev)
	}
	entityType, seq, err := syncv2.ParseAck(ev.Ack)
	if err != nil || entityType != syncv2.EntityCompleteV1 || seq <= 0 {
		t.Fatalf("SyncCompleteV1 must carry valid positive ack, got %q (err=%v)", ev.Ack, err)
	}
}

func TestSyncEndpointsRequireAuth(t *testing.T) {
	srv, _, _, _ := newTestEnv(t, nil)
	for _, ep := range [][2]string{
		{http.MethodPost, "/api/sync/stream"},
		{http.MethodGet, "/api/sync/ack"},
		{http.MethodPost, "/api/sync/ack"},
		{http.MethodDelete, "/api/sync/ack"},
	} {
		rr := doJSON(t, srv.Handler(), ep[0], ep[1], "127.0.0.1:1234", nil, nil)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without auth: expected 401, got %d", ep[0], ep[1], rr.Code)
		}
	}
}

func TestSyncStreamFullAckIncrementalDeleteAndReset(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	user := seedAdmin(t, store, "sync@example.com", "Pass1234!")
	tok := loginUser(t, srv, "sync@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	isoPattern := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$`)

	// Upload photo + video before first sync.
	img1 := makeJPEGBytes(t, 400, 300)
	up1 := uploadMultipart(t, srv.Handler(), tok, "first.jpg", img1, map[string]string{
		"fileCreatedAt":  "2026-05-01T08:00:00Z",
		"fileModifiedAt": "2026-05-01T08:00:00Z",
	}, nil)
	if up1.Code != http.StatusCreated {
		t.Fatalf("upload 1 failed: %d %s", up1.Code, up1.Body.String())
	}
	id1 := decodeMap(t, up1)["id"].(string)

	vid1 := bytes.Repeat([]byte("V"), 512)
	up2 := uploadMultipart(t, srv.Handler(), tok, "clip.mp4", vid1, map[string]string{
		"fileCreatedAt":  "2026-05-02T09:00:00Z",
		"fileModifiedAt": "2026-05-02T09:00:00Z",
		"duration":       "3200",
	}, nil)
	if up2.Code != http.StatusCreated {
		t.Fatalf("upload 2 failed: %d %s", up2.Code, up2.Body.String())
	}
	id2 := decodeMap(t, up2)["id"].(string)
	srv.Close()

	// Missing types array -> 400.
	badStream := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{}, auth)
	if badStream.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when types missing, got %d", badStream.Code)
	}

	// Initially GET /api/sync/ack returns empty JSON array (not null).
	emptyAckRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/sync/ack", "", nil, auth)
	if emptyAckRR.Code != http.StatusOK || strings.TrimSpace(emptyAckRR.Body.String()) != "[]" {
		t.Fatalf("expected 200 [], got %d %q", emptyAckRR.Code, emptyAckRR.Body.String())
	}

	allTypes := []string{
		"AuthUsersV2", "AuthUsersV1", "UsersV1",
		"AssetsV2", "AssetExifsV1",
		// Duplicate & unimplemented types must deduplicate / skip cleanly without error.
		"AssetsV2", "AlbumsV3", "MemoriesV2", "PartnersV1", "PeopleV1", "StacksV1",
	}

	// 1. First full sync.
	streamRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"reset": false,
		"types": allTypes,
	}, auth)
	if streamRR.Code != http.StatusOK {
		t.Fatalf("sync stream failed: %d %s", streamRR.Code, streamRR.Body.String())
	}
	if ct := streamRR.Header().Get("Content-Type"); ct != "application/jsonl" {
		t.Fatalf("expected Content-Type application/jsonl, got %q", ct)
	}

	events := parseJSONLStream(t, streamRR.Body.Bytes())
	if len(events) == 0 || events[len(events)-1].Type != "SyncCompleteV1" {
		t.Fatalf("stream must end with SyncCompleteV1, got %+v", events)
	}
	assertCompleteAck(t, events[len(events)-1])

	counts := make(map[string]int)
	for _, ev := range events {
		counts[ev.Type]++
		switch ev.Type {
		case "AuthUserV2":
			assertKeys(t, "SyncAuthUserV2", ev.Data,
				"deletedAt", "email", "hasProfileImage", "id", "isAdmin", "name",
				"oauthId", "pinCode", "profileChangedAt", "quotaSizeInBytes",
				"quotaUsageInBytes", "storageLabel")
			if ev.Data["id"] != user.ID || ev.Data["oauthId"] != nil {
				t.Fatalf("unexpected AuthUserV2 payload: %v", ev.Data)
			}
			if _, ok := ev.Data["name"].(string); !ok {
				t.Fatalf("SyncAuthUserV2.name must be string, got %T", ev.Data["name"])
			}
			if !isoPattern.MatchString(ev.Data["profileChangedAt"].(string)) {
				t.Fatalf("invalid profileChangedAt: %v", ev.Data["profileChangedAt"])
			}
		case "AuthUserV1":
			assertKeys(t, "SyncAuthUserV1", ev.Data,
				"deletedAt", "email", "hasProfileImage", "id", "isAdmin", "name",
				"oauthId", "pinCode", "profileChangedAt", "quotaSizeInBytes",
				"quotaUsageInBytes", "storageLabel")
			if _, ok := ev.Data["oauthId"].(string); !ok {
				t.Fatalf("SyncAuthUserV1.oauthId must be non-null string, got %T (%v)", ev.Data["oauthId"], ev.Data["oauthId"])
			}
		case "UserV1":
			assertKeys(t, "SyncUserV1", ev.Data,
				"deletedAt", "email", "hasProfileImage", "id", "name", "profileChangedAt")
		case "AssetV2":
			// All 20 required fields from Immich v4.0.1 OpenAPI SyncAssetV2.
			assertKeys(t, "SyncAssetV2", ev.Data,
				"checksum", "createdAt", "deletedAt", "duration", "fileCreatedAt",
				"fileModifiedAt", "height", "id", "isEdited", "isFavorite",
				"libraryId", "livePhotoVideoId", "localDateTime", "originalFileName",
				"ownerId", "stackId", "thumbhash", "type", "visibility", "width")
			if len(ev.Data) != 20 {
				t.Fatalf("SyncAssetV2 expected 20 fields, got %d: %v", len(ev.Data), ev.Data)
			}
			for _, tsKey := range []string{"createdAt", "fileCreatedAt", "fileModifiedAt", "localDateTime"} {
				if s, ok := ev.Data[tsKey].(string); !ok || !isoPattern.MatchString(s) {
					t.Fatalf("SyncAssetV2.%s invalid ISO8601: %v", tsKey, ev.Data[tsKey])
				}
			}
			if ev.Data["id"] == id2 && ev.Data["duration"] != float64(3200) {
				t.Fatalf("expected video duration=3200 integer ms, got %T %v", ev.Data["duration"], ev.Data["duration"])
			}
			if ev.Ack == "" {
				t.Fatalf("AssetV2 missing ack")
			}
		case "AssetExifV1":
			// All 25 required fields from Immich v4.0.1 OpenAPI SyncAssetExifV1.
			assertKeys(t, "SyncAssetExifV1", ev.Data,
				"assetId", "city", "country", "dateTimeOriginal", "description",
				"exifImageHeight", "exifImageWidth", "exposureTime", "fNumber",
				"fileSizeInByte", "focalLength", "fps", "iso", "latitude",
				"lensModel", "longitude", "make", "model", "modifyDate",
				"orientation", "profileDescription", "projectionType", "rating",
				"state", "timeZone")
			if len(ev.Data) != 25 {
				t.Fatalf("SyncAssetExifV1 expected 25 fields, got %d: %v", len(ev.Data), ev.Data)
			}
		case "SyncCompleteV1":
		default:
			t.Fatalf("unexpected sync entity type: %s", ev.Type)
		}
	}
	if counts["AuthUserV2"] != 1 || counts["AuthUserV1"] != 1 || counts["UserV1"] != 1 ||
		counts["AssetV2"] != 2 || counts["AssetExifV1"] != 2 || counts["SyncCompleteV1"] != 1 {
		t.Fatalf("unexpected initial sync counts: %v", counts)
	}

	// 2. Submit acks (intentionally reversed so we also verify max cursor wins) and verify GET /api/sync/ack.
	acks := collectAcks(events)
	for i, j := 0, len(acks)-1; i < j; i, j = i+1, j-1 {
		acks[i], acks[j] = acks[j], acks[i]
	}
	setAckRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": acks}, auth)
	if setAckRR.Code != http.StatusNoContent {
		t.Fatalf("POST /api/sync/ack expected 204, got %d: %s", setAckRR.Code, setAckRR.Body.String())
	}

	gotAckRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/sync/ack", "", nil, auth)
	if gotAckRR.Code != http.StatusOK {
		t.Fatalf("GET /api/sync/ack failed: %d", gotAckRR.Code)
	}
	var gotAcks []syncv2.AckItem
	if err := json.Unmarshal(gotAckRR.Body.Bytes(), &gotAcks); err != nil {
		t.Fatalf("decode GET /api/sync/ack: %v", err)
	}
	if len(gotAcks) != 6 {
		t.Fatalf("expected 6 persisted ack types, got %+v", gotAcks)
	}
	ackByType := make(map[string]string, len(gotAcks))
	for _, a := range gotAcks {
		ackByType[a.Type] = a.Ack
	}
	for _, typ := range []string{"AuthUserV2", "AuthUserV1", "UserV1", "AssetV2", "AssetExifV1", "SyncCompleteV1"} {
		if !strings.HasPrefix(ackByType[typ], typ+":") {
			t.Fatalf("missing or malformed ack for %s: %+v", typ, gotAcks)
		}
	}

	// 3. Second sync with same cursor must NOT re-emit any records (only SyncCompleteV1).
	secondRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"reset": false,
		"types": allTypes,
	}, auth)
	secondEvents := parseJSONLStream(t, secondRR.Body.Bytes())
	if len(secondEvents) != 1 || secondEvents[0].Type != "SyncCompleteV1" {
		t.Fatalf("expected only SyncCompleteV1 on second sync, got %+v", secondEvents)
	}

	// 4. Upload a new photo -> incremental sync emits ONLY the new AssetV2 and AssetExifV1.
	img3 := makePNGBytes(t, 200, 150)
	up3 := uploadMultipart(t, srv.Handler(), tok, "third.png", img3, map[string]string{
		"fileCreatedAt":  "2026-05-03T10:00:00Z",
		"fileModifiedAt": "2026-05-03T10:00:00Z",
	}, nil)
	if up3.Code != http.StatusCreated {
		t.Fatalf("upload 3 failed: %d %s", up3.Code, up3.Body.String())
	}
	id3 := decodeMap(t, up3)["id"].(string)
	incRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"types": []string{"AssetsV2", "AssetExifsV1"},
	}, auth)
	incEvents := parseJSONLStream(t, incRR.Body.Bytes())
	if len(incEvents) != 3 ||
		incEvents[0].Type != "AssetV2" || incEvents[0].Data["id"] != id3 ||
		incEvents[1].Type != "AssetExifV1" || incEvents[1].Data["assetId"] != id3 ||
		incEvents[2].Type != "SyncCompleteV1" {
		t.Fatalf("unexpected incremental events: %+v", incEvents)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": collectAcks(incEvents)}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("ack incremental failed: %d", rr.Code)
	}

	// 5. Soft delete id1 (Trashed Asset) + force delete id2 & id4 (Tombstones).
	// Soft-deleted id1 emits AssetV2 (with non-null deletedAt) and AssetExifV1; tombstones emit AssetDeleteV1.
	up4 := uploadMultipart(t, srv.Handler(), tok, "ephemeral.jpg", makeJPEGBytes(t, 120, 120), map[string]string{
		"fileCreatedAt":  "2026-05-04T10:00:00Z",
		"fileModifiedAt": "2026-05-04T10:00:00Z",
	}, nil)
	id4 := decodeMap(t, up4)["id"].(string)

	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{id1}, "force": false}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("soft delete failed: %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/assets", "", map[string]any{"ids": []string{id2, id4}, "force": true}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("force delete failed: %d", rr.Code)
	}

	delStreamRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"types": []string{"AssetsV2", "AssetExifsV1"},
	}, auth)
	delEvents := parseJSONLStream(t, delStreamRR.Body.Bytes())
	deletedIDs := make(map[string]bool)
	trashedAssetSeen := false
	trashedExifSeen := false
	for _, ev := range delEvents {
		switch ev.Type {
		case "AssetV2":
			if ev.Data["id"] == id1 && ev.Data["deletedAt"] != nil && ev.Data["deletedAt"] != "" {
				trashedAssetSeen = true
			} else {
				t.Fatalf("unexpected AssetV2 after deletes: %+v", ev)
			}
		case "AssetExifV1":
			if ev.Data["assetId"] == id1 {
				trashedExifSeen = true
			} else {
				t.Fatalf("unexpected AssetExifV1 after deletes: %+v", ev)
			}
		case "AssetDeleteV1":
			deletedIDs[ev.Data["assetId"].(string)] = true
		case "SyncCompleteV1":
		default:
			t.Fatalf("unexpected event after deletes: %+v", ev)
		}
	}
	if !trashedAssetSeen || !trashedExifSeen {
		t.Fatalf("expected trashed AssetV2 & AssetExifV1 for %s, got asset=%v exif=%v events=%+v", id1, trashedAssetSeen, trashedExifSeen, delEvents)
	}
	if len(deletedIDs) != 2 || !deletedIDs[id2] || !deletedIDs[id4] {
		t.Fatalf("expected AssetDeleteV1 for %s, %s; got %v", id2, id4, deletedIDs)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": collectAcks(delEvents)}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("ack deletes failed: %d", rr.Code)
	}

	// 6. Partial DELETE /api/sync/ack (only AssetV2) re-emits active (id3) and trashed (id1) AssetV2, not deletes or EXIF.
	partialDelRR := doJSON(t, srv.Handler(), http.MethodDelete, "/api/sync/ack", "", map[string]any{
		"types": []string{"AssetV2"},
	}, auth)
	if partialDelRR.Code != http.StatusNoContent {
		t.Fatalf("partial delete ack expected 204, got %d", partialDelRR.Code)
	}
	partialRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"types": []string{"AssetsV2", "AssetExifsV1"},
	}, auth)
	partialEvents := parseJSONLStream(t, partialRR.Body.Bytes())
	if len(partialEvents) != 3 ||
		partialEvents[0].Type != "AssetV2" || partialEvents[0].Data["id"] != id3 ||
		partialEvents[1].Type != "AssetV2" || partialEvents[1].Data["id"] != id1 ||
		partialEvents[2].Type != "SyncCompleteV1" {
		t.Fatalf("unexpected partial resync events: %+v", partialEvents)
	}

	// 7. reset: true clears all cursors, emits SyncResetV1 first with ack, then active+trashed assets and tombstones.
	resetRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"reset": true,
		"types": []string{"AuthUsersV2", "AssetsV2", "AssetExifsV1"},
	}, auth)
	resetEvents := parseJSONLStream(t, resetRR.Body.Bytes())
	if len(resetEvents) == 0 || resetEvents[0].Type != "SyncResetV1" || resetEvents[0].Ack != "SyncResetV1:1" {
		t.Fatalf("reset stream must start with SyncResetV1 ack SyncResetV1:1, got %+v", resetEvents)
	}
	assertCompleteAck(t, resetEvents[len(resetEvents)-1])
	resetCounts := make(map[string]int)
	for _, ev := range resetEvents {
		resetCounts[ev.Type]++
	}
	if resetCounts["SyncResetV1"] != 1 || resetCounts["AuthUserV2"] != 1 ||
		resetCounts["AssetV2"] != 2 || resetCounts["AssetDeleteV1"] != 2 ||
		resetCounts["AssetExifV1"] != 2 || resetCounts["SyncCompleteV1"] != 1 {
		t.Fatalf("unexpected reset counts: %v", resetCounts)
	}
	// Ack each contiguous type batch individually like iOS _processBatch (including SyncResetV1 and SyncCompleteV1).
	for _, ack := range batchLastAcksByType(resetEvents) {
		if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": []string{ack}}, auth); rr.Code != http.StatusNoContent {
			t.Fatalf("batch ack %q failed: %d %s", ack, rr.Code, rr.Body.String())
		}
	}
	// Verify SyncResetV1 was not persisted and SyncCompleteV1 was persisted.
	afterResetAckRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/sync/ack", "", nil, auth)
	var afterResetAcks []syncv2.AckItem
	if err := json.Unmarshal(afterResetAckRR.Body.Bytes(), &afterResetAcks); err != nil {
		t.Fatalf("decode GET /api/sync/ack after reset: %v", err)
	}
	hasComplete := false
	for _, a := range afterResetAcks {
		if a.Type == "SyncResetV1" {
			t.Fatalf("SyncResetV1 must not be persisted in sync_acks, got %+v", afterResetAcks)
		}
		if a.Type == "SyncCompleteV1" {
			hasComplete = true
		}
	}
	if !hasComplete {
		t.Fatalf("expected SyncCompleteV1 persisted after batch acks, got %+v", afterResetAcks)
	}
	// Re-sync after batched acks must not re-emit old records.
	afterResetStream := parseJSONLStream(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"reset": false,
		"types": []string{"AuthUsersV2", "AssetsV2", "AssetExifsV1"},
	}, auth).Body.Bytes())
	if len(afterResetStream) != 1 || afterResetStream[0].Type != "SyncCompleteV1" {
		t.Fatalf("expected only SyncCompleteV1 after reset batch acks, got %+v", afterResetStream)
	}
	assertCompleteAck(t, afterResetStream[0])

	// Standalone SyncResetV1 ack clears all persisted cursors without persisting SyncResetV1.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": []string{"SyncResetV1:1"}}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("standalone SyncResetV1 ack expected 204, got %d", rr.Code)
	}
	afterStandaloneReset := doJSON(t, srv.Handler(), http.MethodGet, "/api/sync/ack", "", nil, auth)
	if strings.TrimSpace(afterStandaloneReset.Body.String()) != "[]" {
		t.Fatalf("expected [] after standalone SyncResetV1 ack, got %q", afterStandaloneReset.Body.String())
	}

	// Mixed batch: SyncResetV1 clears prior acks and persists only subsequent entity acks.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": []string{"UserV1:9", "SyncResetV1:1", "AssetV2:2"}}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("mixed SyncResetV1 batch ack expected 204, got %d", rr.Code)
	}
	mixedAckRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/sync/ack", "", nil, auth)
	var mixedAcks []syncv2.AckItem
	if err := json.Unmarshal(mixedAckRR.Body.Bytes(), &mixedAcks); err != nil {
		t.Fatalf("decode mixed acks: %v", err)
	}
	if len(mixedAcks) != 1 || mixedAcks[0].Type != "AssetV2" || mixedAcks[0].Ack != "AssetV2:2" {
		t.Fatalf("expected only AssetV2:2 after mixed reset batch, got %+v", mixedAcks)
	}

	// Re-populate cursors before step 8 full DELETE /api/sync/ack check.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": collectAcks(resetEvents)}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("re-ack after reset failed: %d", rr.Code)
	}

	// 8. Full DELETE /api/sync/ack with empty body clears all cursors.
	req := httptest.NewRequest(http.MethodDelete, "/api/sync/ack", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	fullDelRR := httptest.NewRecorder()
	srv.Handler().ServeHTTP(fullDelRR, req)
	if fullDelRR.Code != http.StatusNoContent {
		t.Fatalf("full DELETE /api/sync/ack expected 204, got %d", fullDelRR.Code)
	}
	afterFullDel := doJSON(t, srv.Handler(), http.MethodGet, "/api/sync/ack", "", nil, auth)
	if strings.TrimSpace(afterFullDel.Body.String()) != "[]" {
		t.Fatalf("expected [] after full delete, got %q", afterFullDel.Body.String())
	}
}

func TestSyncInvalidAckReturns400Atomically(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "val@example.com", "Pass1234!")
	tok := loginUser(t, srv, "val@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	badBatches := [][]string{
		{""},
		{"no-colon"},
		{"UnknownType:1"},
		{"AssetV2:0"},
		{"AssetV2:-5"},
		{"AssetV2:abc"},
		{"AssetV2:01"},
		{"AssetV2:+1"},
		{"AssetV2: 1"},
		{"AssetV2:1:2"},
		{"SyncResetV1:0"},
		{"SyncResetV1:abc"},
		{"SyncCompleteV1:0"},
		{"SyncCompleteV1:-1"},
		// Valid entry followed by invalid entry must reject entire batch without persisting AssetV2:1.
		{"AssetV2:1", "AssetV2:bad"},
		{"SyncResetV1:1", "AssetV2:bad"},
	}
	for _, batch := range badBatches {
		rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": batch}, auth)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("acks %v: expected 400, got %d", batch, rr.Code)
		}
	}

	got := doJSON(t, srv.Handler(), http.MethodGet, "/api/sync/ack", "", nil, auth)
	if strings.TrimSpace(got.Body.String()) != "[]" {
		t.Fatalf("expected no acks persisted after rejected batches, got %s", got.Body.String())
	}

	// Invalid batch containing SyncResetV1 must not clear previously persisted acks.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": []string{"AssetV2:7"}}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("seed ack failed: %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": []string{"SyncResetV1:1", "AssetV2:bad"}}, auth); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid batch with SyncResetV1, got %d", rr.Code)
	}
	afterInvalidReset := doJSON(t, srv.Handler(), http.MethodGet, "/api/sync/ack", "", nil, auth)
	if !strings.Contains(afterInvalidReset.Body.String(), `"AssetV2:7"`) {
		t.Fatalf("invalid batch with SyncResetV1 must not clear existing acks, got %s", afterInvalidReset.Body.String())
	}

	// Missing acks array -> 400.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{}, auth); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing acks array, got %d", rr.Code)
	}
	// Invalid DELETE payload -> 400.
	badDel := httptest.NewRequest(http.MethodDelete, "/api/sync/ack", strings.NewReader("{bad"))
	badDel.Header.Set("Authorization", "Bearer "+tok)
	badDelRR := httptest.NewRecorder()
	srv.Handler().ServeHTTP(badDelRR, badDel)
	if badDelRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad delete JSON, got %d", badDelRR.Code)
	}
}

func TestSyncSessionAndUserIsolation(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "alice@example.com", "Pass1234!")
	seedAdmin(t, store, "bob@example.com", "Pass1234!")

	aliceSessA := loginUser(t, srv, "alice@example.com", "Pass1234!")
	aliceSessB := loginUser(t, srv, "alice@example.com", "Pass1234!")
	bobSess := loginUser(t, srv, "bob@example.com", "Pass1234!")

	up := uploadMultipart(t, srv.Handler(), aliceSessA, "alice.jpg", makeJPEGBytes(t, 200, 200), map[string]string{
		"fileCreatedAt":  "2026-06-01T00:00:00Z",
		"fileModifiedAt": "2026-06-01T00:00:00Z",
	}, nil)
	if up.Code != http.StatusCreated {
		t.Fatalf("alice upload failed: %d", up.Code)
	}
	aliceAssetID := decodeMap(t, up)["id"].(string)

	// Session A syncs and acks.
	authA := map[string]string{"Authorization": "Bearer " + aliceSessA}
	evA := parseJSONLStream(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"types": []string{"AssetsV2"},
	}, authA).Body.Bytes())
	if len(evA) != 2 || evA[0].Data["id"] != aliceAssetID {
		t.Fatalf("session A expected alice asset, got %+v", evA)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": collectAcks(evA)}, authA); rr.Code != http.StatusNoContent {
		t.Fatalf("session A ack failed: %d", rr.Code)
	}

	// Session B (same user, different session) still sees full asset list and empty acks.
	authB := map[string]string{"Authorization": "Bearer " + aliceSessB}
	ackB := doJSON(t, srv.Handler(), http.MethodGet, "/api/sync/ack", "", nil, authB)
	if strings.TrimSpace(ackB.Body.String()) != "[]" {
		t.Fatalf("session B must not share session A acks, got %s", ackB.Body.String())
	}
	evB := parseJSONLStream(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"types": []string{"AssetsV2"},
	}, authB).Body.Bytes())
	if len(evB) != 2 || evB[0].Data["id"] != aliceAssetID {
		t.Fatalf("session B expected full sync of alice asset, got %+v", evB)
	}

	// Bob (different user) never sees Alice's asset.
	authBob := map[string]string{"Authorization": "Bearer " + bobSess}
	evBob := parseJSONLStream(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"types": []string{"AssetsV2"},
	}, authBob).Body.Bytes())
	if len(evBob) != 1 || evBob[0].Type != "SyncCompleteV1" {
		t.Fatalf("bob must not see alice assets, got %+v", evBob)
	}
}

func TestLANE2EClientLoop(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "phone@example.com", "PhonePass1!")

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := ts.Client()

	// 1. Login over real HTTP server.
	loginRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "192.168.0.50:54321", map[string]string{
		"email": "phone@example.com", "password": "PhonePass1!",
	}, map[string]string{"User-Agent": "Immich-iOS/4.0.1"})
	if loginRR.Code != http.StatusCreated {
		t.Fatalf("login failed: %d", loginRR.Code)
	}
	token := decodeMap(t, loginRR)["accessToken"].(string)
	auth := map[string]string{"Authorization": "Bearer " + token}

	photo := makeJPEGBytes(t, 1000, 750)
	video := bytes.Repeat([]byte("MP4DATA!"), 64) // 512 bytes
	photoSum := sha1.Sum(photo)
	videoSum := sha1.Sum(video)
	photoB64 := base64.StdEncoding.EncodeToString(photoSum[:])
	videoHex := hex.EncodeToString(videoSum[:])

	// 2. Initial bulk-upload-check -> both accepted.
	chk1 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/bulk-upload-check", "", map[string]any{
		"assets": []map[string]string{
			{"id": "local-photo", "checksum": photoB64},
			{"id": "local-video", "checksum": videoHex},
		},
	}, auth))
	for _, item := range chk1["results"].([]any) {
		if item.(map[string]any)["action"] != "accept" {
			t.Fatalf("expected accept on first check, got %v", item)
		}
	}

	// 3. Upload photo & video.
	upP := uploadMultipart(t, srv.Handler(), token, "IMG_0001.jpg", photo, map[string]string{
		"fileCreatedAt":  "2026-12-20T12:00:00Z",
		"fileModifiedAt": "2026-12-20T12:00:00Z",
	}, map[string]string{"x-immich-checksum": photoB64})
	upV := uploadMultipart(t, srv.Handler(), token, "VID_0001.mp4", video, map[string]string{
		"fileCreatedAt":  "2026-12-20T12:05:00Z",
		"fileModifiedAt": "2026-12-20T12:05:00Z",
		"duration":       "1500",
	}, map[string]string{"x-immich-checksum": videoHex})
	if upP.Code != http.StatusCreated || upV.Code != http.StatusCreated {
		t.Fatalf("uploads failed: photo=%d video=%d", upP.Code, upV.Code)
	}
	photoID := decodeMap(t, upP)["id"].(string)
	videoID := decodeMap(t, upV)["id"].(string)

	// Drain background thumbnail generation.
	srv.Close()

	// 4. Second bulk-upload-check -> both rejected as duplicates.
	chk2 := decodeMap(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/assets/bulk-upload-check", "", map[string]any{
		"assets": []map[string]string{
			{"id": "local-photo", "checksum": hex.EncodeToString(photoSum[:])},
			{"id": "local-video", "checksum": base64.StdEncoding.EncodeToString(videoSum[:])},
		},
	}, auth))
	for _, item := range chk2["results"].([]any) {
		m := item.(map[string]any)
		if m["action"] != "reject" || m["reason"] != "duplicate" {
			t.Fatalf("expected reject/duplicate on second check, got %v", m)
		}
	}

	// 5. Real HTTP Sync v2 JSONL stream (verifies unbuffered chunked streaming works end-to-end).
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/sync/stream", strings.NewReader(`{"types":["AuthUsersV2","UsersV1","AssetsV2","AssetExifsV1"]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("stream HTTP request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/jsonl" {
		t.Fatalf("unexpected stream response: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	var rawStream bytes.Buffer
	if _, err := rawStream.ReadFrom(resp.Body); err != nil {
		t.Fatalf("read stream: %v", err)
	}
	events := parseJSONLStream(t, rawStream.Bytes())
	seenAssets := make(map[string]bool)
	for _, ev := range events {
		if ev.Type == "AssetV2" {
			seenAssets[ev.Data["id"].(string)] = true
		}
	}
	if !seenAssets[photoID] || !seenAssets[videoID] {
		t.Fatalf("timeline sync missing uploaded assets: %v", seenAssets)
	}

	// Ack & confirm empty re-sync.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": collectAcks(events)}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("ack failed: %d", rr.Code)
	}
	resync := parseJSONLStream(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"types": []string{"AuthUsersV2", "UsersV1", "AssetsV2", "AssetExifsV1"},
	}, auth).Body.Bytes())
	if len(resync) != 1 || resync[0].Type != "SyncCompleteV1" {
		t.Fatalf("expected empty resync after ack, got %+v", resync)
	}

	// 6. Thumbnail, original photo, and video HTTP Range 206 playback.
	thumbRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+photoID+"/thumbnail?size=thumbnail", "", nil, auth)
	if thumbRR.Code != http.StatusOK {
		t.Fatalf("photo thumbnail failed: %d", thumbRR.Code)
	}
	if _, _, err := image.DecodeConfig(bytes.NewReader(thumbRR.Body.Bytes())); err != nil {
		t.Fatalf("thumbnail not decodable: %v", err)
	}
	origRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+photoID+"/original", "", nil, auth)
	if origRR.Code != http.StatusOK || !bytes.Equal(origRR.Body.Bytes(), photo) {
		t.Fatalf("original photo mismatch: %d", origRR.Code)
	}
	rangeRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+videoID+"/video/playback", "", nil, map[string]string{
		"Authorization": "Bearer " + token,
		"Range":         "bytes=10-29",
	})
	if rangeRR.Code != http.StatusPartialContent || !bytes.Equal(rangeRR.Body.Bytes(), video[10:30]) {
		t.Fatalf("video Range 206 failed: %d %q", rangeRR.Code, rangeRR.Header().Get("Content-Range"))
	}
}

func TestSyncAlbumsV2OrderAndDedup(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	user := seedAdmin(t, store, "albumv2@example.com", "Pass1234!")
	tok := loginUser(t, srv, "albumv2@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	up := uploadMultipart(t, srv.Handler(), tok, "a.jpg", makeJPEGBytes(t, 200, 150), map[string]string{
		"fileCreatedAt":  "2026-07-01T00:00:00Z",
		"fileModifiedAt": "2026-07-01T00:00:00Z",
	}, nil)
	if up.Code != http.StatusCreated {
		t.Fatalf("upload failed: %d", up.Code)
	}
	assetID := decodeMap(t, up)["id"].(string)
	// Drain background thumbnail generation so it cannot bump AssetV2 sync_seq mid-sync.
	srv.Close()

	al1RR := doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{
		"albumName":   "V2 Album",
		"description": nil,
		"assetIds":    []string{assetID},
	}, auth)
	if al1RR.Code != http.StatusCreated {
		t.Fatalf("create album 1 failed: %d %s", al1RR.Code, al1RR.Body.String())
	}
	al1ID := decodeMap(t, al1RR)["id"].(string)

	al2RR := doJSON(t, srv.Handler(), http.MethodPost, "/api/albums", "", map[string]any{
		"albumName": "To Delete",
	}, auth)
	if al2RR.Code != http.StatusCreated {
		t.Fatalf("create album 2 failed: %d %s", al2RR.Code, al2RR.Body.String())
	}
	al2ID := decodeMap(t, al2RR)["id"].(string)

	// 1. iOS requesting AlbumsV2 (without AlbumsV3) receives UserV1 -> AssetV2 -> AlbumV2 -> AlbumUserV1 -> AlbumToAssetV1.
	events := parseJSONLStream(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"types": []string{"AuthUsersV2", "UsersV1", "AssetsV2", "AlbumsV2", "AlbumUsersV1", "AlbumToAssetsV1"},
	}, auth).Body.Bytes())

	pos := make(map[string]int)
	var sawAl1V2, sawAl1User, sawAl1Asset bool
	for i, ev := range events {
		if _, exists := pos[ev.Type]; !exists {
			pos[ev.Type] = i
		}
		switch ev.Type {
		case "AlbumV3":
			t.Fatalf("must not emit AlbumV3 when only AlbumsV2 was requested")
		case "AlbumV2":
			assertKeys(t, "SyncAlbumV2", ev.Data, "createdAt", "description", "id", "isActivityEnabled", "name", "order", "thumbnailAssetId", "updatedAt")
			if _, hasPinned := ev.Data["isPinned"]; hasPinned {
				t.Fatalf("SyncAlbumV2 must not contain isPinned: %+v", ev.Data)
			}
			if d, ok := ev.Data["description"].(string); !ok {
				t.Fatalf("SyncAlbumV2.description must be non-null string, got %T (%v)", ev.Data["description"], ev.Data["description"])
			} else if ev.Data["id"] == al1ID && d != "" {
				t.Fatalf("expected empty string description for null input, got %q", d)
			}
			if ev.Data["id"] == al1ID {
				sawAl1V2 = true
			}
		case "AlbumUserV1":
			if ev.Data["albumId"] == al1ID && ev.Data["userId"] == user.ID && ev.Data["role"] == "owner" {
				sawAl1User = true
			}
		case "AlbumToAssetV1":
			if ev.Data["albumId"] == al1ID && ev.Data["assetId"] == assetID {
				sawAl1Asset = true
			}
		}
	}
	if !sawAl1V2 || !sawAl1User || !sawAl1Asset {
		t.Fatalf("missing AlbumsV2 sync events: v2=%v user=%v toAsset=%v events=%+v", sawAl1V2, sawAl1User, sawAl1Asset, events)
	}
	if !(pos["UserV1"] < pos["AssetV2"] && pos["AssetV2"] < pos["AlbumV2"] && pos["AlbumV2"] < pos["AlbumUserV1"] && pos["AlbumUserV1"] < pos["AlbumToAssetV1"]) {
		t.Fatalf("invalid emission order: %v", pos)
	}

	// Ack including AlbumV2 must succeed and persist AlbumV2 cursor.
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/ack", "", map[string]any{"acks": batchLastAcksByType(events)}, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("ack AlbumsV2 stream failed: %d %s", rr.Code, rr.Body.String())
	}
	afterEmpty := parseJSONLStream(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"types": []string{"AuthUsersV2", "UsersV1", "AssetsV2", "AlbumsV2", "AlbumUsersV1", "AlbumToAssetsV1"},
	}, auth).Body.Bytes())
	if len(afterEmpty) != 1 || afterEmpty[0].Type != "SyncCompleteV1" {
		t.Fatalf("expected only SyncCompleteV1 after AlbumsV2 ack, got %+v", afterEmpty)
	}

	// 2. Delete al2 and request both AlbumsV2 and AlbumsV3 -> AlbumDeleteV1 must be emitted exactly once,
	// and AlbumV2/AlbumV3 must still precede AlbumUserV1.
	if rr := doJSON(t, srv.Handler(), http.MethodDelete, "/api/albums/"+al2ID, "", nil, auth); rr.Code != http.StatusNoContent {
		t.Fatalf("delete album 2 failed: %d", rr.Code)
	}
	mixedEvents := parseJSONLStream(t, doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"types": []string{"AlbumsV2", "AlbumsV3", "AlbumUsersV1"},
	}, auth).Body.Bytes())
	delCount := 0
	firstV3, firstUser := -1, -1
	for i, ev := range mixedEvents {
		switch ev.Type {
		case "AlbumDeleteV1":
			if ev.Data["albumId"] == al2ID {
				delCount++
			}
		case "AlbumV3":
			if firstV3 == -1 {
				firstV3 = i
			}
		case "AlbumUserV1":
			if firstUser == -1 {
				firstUser = i
			}
		}
	}
	if delCount != 1 {
		t.Fatalf("expected exactly 1 AlbumDeleteV1 for %s, got %d (events=%+v)", al2ID, delCount, mixedEvents)
	}
	if firstV3 == -1 {
		t.Fatalf("expected AlbumV3 events for un-acked AlbumsV3 cursor, got %+v", mixedEvents)
	}
	if firstUser != -1 && firstV3 >= firstUser {
		t.Fatalf("expected AlbumV3 (%d) before AlbumUserV1 (%d)", firstV3, firstUser)
	}
}
