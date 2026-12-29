package server

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/syncv2"
)

func seedMemoryTestAssetAt(t *testing.T, srv *Server, store *db.Store, ownerID, relName string, data []byte, localDT time.Time, visibility string) db.Asset {
	t.Helper()
	absPath := filepath.Join(srv.cfg.StorageDir, relName)
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(absPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	id, err := db.NewUUIDv4()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha1.Sum(data)
	ts := localDT.UTC().Format(time.RFC3339)
	sz := int64(len(data))
	a := db.Asset{
		ID:               id,
		OwnerID:          ownerID,
		Type:             "IMAGE",
		OriginalPath:     filepath.ToSlash(relName),
		OriginalFileName: filepath.Base(relName),
		Checksum:         sum[:],
		FileCreatedAt:    ts,
		FileModifiedAt:   ts,
		LocalDateTime:    ts,
		Visibility:       visibility,
	}
	created, _, err := store.CreateAsset(context.Background(), a, db.AssetExif{
		AssetID:          id,
		FileSizeInByte:   &sz,
		DateTimeOriginal: ts,
	})
	if err != nil {
		t.Fatalf("seed memory asset %s: %v", relName, err)
	}
	return created
}

func TestMemoriesMaterializationIdempotencyAndRollover(t *testing.T) {
	srv, store, _, now := newTestEnv(t, nil)
	*now = time.Date(2026, 6, 15, 10, 0, 0, 0, time.Local)
	owner := seedAdmin(t, store, "mem@example.com", "StrongPass123!")

	// Login to get session token.
	loginRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/auth/login", "127.0.0.1:1234", map[string]string{
		"email":    owner.Email,
		"password": "StrongPass123!",
	}, nil)
	if loginRR.Code != http.StatusCreated {
		t.Fatalf("login failed: %d %s", loginRR.Code, loginRR.Body.String())
	}
	tok, _ := decodeMap(t, loginRR)["accessToken"].(string)
	authHdr := map[string]string{"Authorization": "Bearer " + tok}

	// Prior-year assets on 2026-06-15 in server local timezone.
	a2024 := seedMemoryTestAssetAt(t, srv, store, owner.ID, "2024/06/a.jpg", []byte("img-2024-a"), time.Date(2024, 6, 15, 9, 0, 0, 0, time.Local), "timeline")
	_ = seedMemoryTestAssetAt(t, srv, store, owner.ID, "2024/06/arch.jpg", []byte("img-2024-arch"), time.Date(2024, 6, 15, 11, 0, 0, 0, time.Local), "archive")
	_ = seedMemoryTestAssetAt(t, srv, store, owner.ID, "2026/06/today.jpg", []byte("img-2026-today"), time.Date(2026, 6, 15, 8, 0, 0, 0, time.Local), "timeline")
	a2023 := seedMemoryTestAssetAt(t, srv, store, owner.ID, "2023/06/b.jpg", []byte("img-2023-b"), time.Date(2023, 6, 15, 12, 0, 0, 0, time.Local), "timeline")
	// Next day photo for rollover check.
	aRoll := seedMemoryTestAssetAt(t, srv, store, owner.ID, "2025/06/next.jpg", []byte("img-2025-next"), time.Date(2025, 6, 16, 10, 0, 0, 0, time.Local), "timeline")

	if err := srv.RefreshMemories(context.Background()); err != nil {
		t.Fatalf("RefreshMemories: %v", err)
	}

	// Verify GET /api/memories?for=2026-06-15 returns 2024 and 2023 (not 2026, not archive, not 2025-06-16).
	rr := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/memories?for=2026-06-15&order=desc", nil, authHdr)
	if rr.Code != http.StatusOK {
		t.Fatalf("list memories: %d %s", rr.Code, rr.Body.String())
	}
	var list []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 memories for 2026-06-15, got %d: %s", len(list), rr.Body.String())
	}
	mem2024 := list[0]
	mem2023 := list[1]
	if got := int(mem2024["data"].(map[string]any)["year"].(float64)); got != 2024 {
		t.Fatalf("expected first memory year 2024, got %d", got)
	}
	assets2024 := mem2024["assets"].([]any)
	if len(assets2024) != 1 || assets2024[0].(map[string]any)["id"] != a2024.ID {
		t.Fatalf("expected only %s in 2024 memory, got %+v", a2024.ID, assets2024)
	}
	// HTTP MemoryResponseDto must omit unset seenAt/deletedAt.
	if _, has := mem2024["seenAt"]; has {
		t.Fatalf("expected unset seenAt to be omitted from HTTP response: %+v", mem2024)
	}
	if _, has := mem2024["deletedAt"]; has {
		t.Fatalf("expected unset deletedAt to be omitted from HTTP response: %+v", mem2024)
	}

	// Mark 2024 memory saved + seen, and manually delete 2023 memory.
	mem2024ID := mem2024["id"].(string)
	mem2023ID := mem2023["id"].(string)
	seenTime := "2026-06-15T10:30:00.000Z"
	patchRR := doSharedReq(t, srv.Handler(), http.MethodPatch, "/api/memories/"+mem2024ID, map[string]any{
		"isSaved": true,
		"seenAt":  seenTime,
	}, authHdr)
	if patchRR.Code != http.StatusOK {
		t.Fatalf("patch memory: %d %s", patchRR.Code, patchRR.Body.String())
	}
	delRR := doSharedReq(t, srv.Handler(), http.MethodDelete, "/api/memories/"+mem2023ID, nil, authHdr)
	if delRR.Code != http.StatusNoContent {
		t.Fatalf("delete memory: %d %s", delRR.Code, delRR.Body.String())
	}

	// Add another 2024-06-15 asset and re-run RefreshMemories.
	a2024b := seedMemoryTestAssetAt(t, srv, store, owner.ID, "2024/06/a2.jpg", []byte("img-2024-a2"), time.Date(2024, 6, 15, 18, 0, 0, 0, time.Local), "timeline")
	if err := srv.RefreshMemories(context.Background()); err != nil {
		t.Fatalf("second RefreshMemories: %v", err)
	}

	// Verify 2024 kept isSaved/seenAt and incrementally picked up a2024b; 2023 stays deleted.
	rr2 := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/memories?for=2026-06-15", nil, authHdr)
	if rr2.Code != http.StatusOK {
		t.Fatalf("list memories after refresh: %d %s", rr2.Code, rr2.Body.String())
	}
	var list2 []map[string]any
	if err := json.Unmarshal(rr2.Body.Bytes(), &list2); err != nil {
		t.Fatal(err)
	}
	if len(list2) != 1 {
		t.Fatalf("expected deleted 2023 memory to stay hidden, got %d", len(list2))
	}
	if list2[0]["isSaved"] != true || list2[0]["seenAt"] != seenTime {
		t.Fatalf("RefreshMemories overwrote user state: %+v", list2[0])
	}
	if len(list2[0]["assets"].([]any)) != 2 {
		t.Fatalf("expected 2 assets in 2024 memory after incremental refresh, got %d", len(list2[0]["assets"].([]any)))
	}

	// Advance clock to next day and run maintenance loop check.
	*now = time.Date(2026, 6, 16, 1, 0, 0, 0, time.Local)
	srv.runMaintenance(context.Background())

	rr3 := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/memories?for=2026-06-16", nil, authHdr)
	if rr3.Code != http.StatusOK {
		t.Fatalf("list rollover memories: %d %s", rr3.Code, rr3.Body.String())
	}
	var list3 []map[string]any
	if err := json.Unmarshal(rr3.Body.Bytes(), &list3); err != nil {
		t.Fatal(err)
	}
	if len(list3) != 1 || list3[0]["assets"].([]any)[0].(map[string]any)["id"] != aRoll.ID {
		t.Fatalf("expected rollover memory containing %s, got %s", aRoll.ID, rr3.Body.String())
	}

	// Verify statistics endpoint.
	statRR := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/memories/statistics?for=2026-06-15&isSaved=true", nil, authHdr)
	if statRR.Code != http.StatusOK {
		t.Fatalf("memory stats: %d %s", statRR.Code, statRR.Body.String())
	}
	if int(decodeMap(t, statRR)["total"].(float64)) != 1 {
		t.Fatalf("expected total=1, got %s", statRR.Body.String())
	}

	// Verify preferences expose memories.enabled=true and memories.sidebarWeb=true.
	prefRR := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/users/me/preferences", nil, authHdr)
	if prefRR.Code != http.StatusOK {
		t.Fatalf("preferences: %d %s", prefRR.Code, prefRR.Body.String())
	}
	memPref := decodeMap(t, prefRR)["memories"].(map[string]any)
	if memPref["enabled"] != true || memPref["sidebarWeb"] != true {
		t.Fatalf("expected memories enabled & sidebarWeb true, got %+v", memPref)
	}

	// Purge asset a2024b -> must soft-delete memory_assets row and emit MemoryToAssetDeleteV1 in Sync v2.
	delAssetRR := doSharedReq(t, srv.Handler(), http.MethodDelete, "/api/assets", map[string]any{
		"ids":   []string{a2024b.ID},
		"force": true,
	}, authHdr)
	if delAssetRR.Code != http.StatusNoContent {
		t.Fatalf("force delete asset: %d %s", delAssetRR.Code, delAssetRR.Body.String())
	}

	// Confirm Sync v2 emits MemoryToAssetDeleteV1 for (mem2024ID, a2024b.ID) and null fields on MemoryV2.
	syncRR := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/sync/stream", map[string]any{
		"reset": true,
		"types": []string{"MemoriesV2", "MemoryToAssetsV2"},
	}, authHdr)
	if syncRR.Code != http.StatusOK {
		t.Fatalf("sync stream: %d %s", syncRR.Code, syncRR.Body.String())
	}
	foundDelete := false
	foundNullFields := false
	firstMemIdx, firstMTAIdx := -1, -1
	lines := strings.Split(strings.TrimSpace(syncRR.Body.String()), "\n")
	for i, line := range lines {
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("invalid jsonl line %d: %v", i, err)
		}
		evType, _ := ev["type"].(string)
		data, _ := ev["data"].(map[string]any)
		if evType == syncv2.EntityMemoryV2 {
			if firstMemIdx == -1 {
				firstMemIdx = i
			}
			// SyncMemoryV2 MUST contain deletedAt key with null for active memories.
			val, exists := data["deletedAt"]
			if !exists || val != nil {
				t.Fatalf("expected SyncMemoryV2 deletedAt=null, got exists=%v val=%v", exists, val)
			}
			foundNullFields = true
		}
		if evType == syncv2.EntityMemoryToAssetV2 && firstMTAIdx == -1 {
			firstMTAIdx = i
		}
		if evType == syncv2.EntityMemoryToAssetDelV1 {
			if data["memoryId"] == mem2024ID && data["assetId"] == a2024b.ID {
				foundDelete = true
			}
		}
	}
	if !foundNullFields {
		t.Fatal("did not see SyncMemoryV2 event")
	}
	if !foundDelete {
		t.Fatalf("expected MemoryToAssetDeleteV1 for (%s, %s), got stream:\n%s", mem2024ID, a2024b.ID, syncRR.Body.String())
	}
	if firstMemIdx == -1 || firstMTAIdx == -1 || firstMemIdx >= firstMTAIdx {
		t.Fatalf("expected MemoryV2 before MemoryToAssetV2, got firstMem=%d firstMTA=%d", firstMemIdx, firstMTAIdx)
	}
	_ = a2023
}

func TestMemoriesSyncSequenceRestartInit(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	store, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	user, err := store.CreateUser(context.Background(), "seq@example.com", "Seq", "hash", true)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate existing memories/memory_assets rows having high sync_seq while sync_sequence is behind.
	if _, err := store.DB().Exec(`
		INSERT INTO memories (id, owner_id, type, memory_at, data_json, is_saved, sync_seq, created_at, updated_at)
		VALUES ('00000000-0000-4000-8000-000000000001', ?, 'on_this_day', '2024-01-01T00:00:00.000Z', '{"year":2024}', 0, 500, '2026-01-01T00:00:00.000Z', '2026-01-01T00:00:00.000Z')
	`, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`UPDATE sync_sequence SET value = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()

	reopened, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	var seq int64
	if err := reopened.DB().QueryRow(`SELECT value FROM sync_sequence WHERE id = 1`).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	if seq < 500 {
		t.Fatalf("expected sync_sequence >= 500 after reopen, got %d", seq)
	}
}

func TestMemoriesAPIKeyPermissions(t *testing.T) {
	srv, store, owner, tok, _ := newSharedLinksTestEnv(t, func(c *config.Config) {})
	a := seedTestAsset(t, srv, store, owner.ID, "2024/01/p.jpg", []byte("perm-img"), "", "timeline", "")

	// Create read-only API key (memory.read).
	roRR := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/api-keys", map[string]any{
		"name":        "mem-ro",
		"permissions": []string{"memory.read"},
	}, map[string]string{"Authorization": "Bearer " + tok})
	if roRR.Code != http.StatusCreated {
		t.Fatalf("create ro key: %d %s", roRR.Code, roRR.Body.String())
	}
	roSecret := decodeMap(t, roRR)["secret"].(string)

	// Read allowed, write forbidden.
	if rr := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/memories", nil, map[string]string{"x-api-key": roSecret}); rr.Code != http.StatusOK {
		t.Fatalf("ro GET /api/memories expected 200, got %d", rr.Code)
	}
	if rr := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/memories", map[string]any{
		"type":     "on_this_day",
		"memoryAt": "2024-01-01T00:00:00.000Z",
		"data":     map[string]any{"year": 2024},
		"assetIds": []string{a.ID},
	}, map[string]string{"x-api-key": roSecret}); rr.Code != http.StatusForbidden {
		t.Fatalf("ro POST /api/memories expected 403, got %d", rr.Code)
	}

	// Create fine-grained memory write key.
	rwRR := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/api-keys", map[string]any{
		"name":        "mem-rw",
		"permissions": []string{"memory.create", "memory.update", "memory.delete", "memoryAsset.create", "memoryAsset.delete"},
	}, map[string]string{"Authorization": "Bearer " + tok})
	if rwRR.Code != http.StatusCreated {
		t.Fatalf("create rw key: %d %s", rwRR.Code, rwRR.Body.String())
	}
	rwSecret := decodeMap(t, rwRR)["secret"].(string)
	rwHdr := map[string]string{"x-api-key": rwSecret}

	createRR := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/memories", map[string]any{
		"type":     "on_this_day",
		"memoryAt": "2024-02-02T00:00:00.000Z",
		"data":     map[string]any{"year": 2024},
		"assetIds": []string{},
	}, rwHdr)
	if createRR.Code != http.StatusCreated {
		t.Fatalf("rw POST /api/memories: %d %s", createRR.Code, createRR.Body.String())
	}
	memID := decodeMap(t, createRR)["id"].(string)

	// PUT & DELETE /api/memories/{id}/assets.
	putRR := doSharedReq(t, srv.Handler(), http.MethodPut, "/api/memories/"+memID+"/assets", map[string]any{"ids": []string{a.ID}}, rwHdr)
	if putRR.Code != http.StatusOK {
		t.Fatalf("rw PUT assets: %d %s", putRR.Code, putRR.Body.String())
	}
	rmRR := doSharedReq(t, srv.Handler(), http.MethodDelete, "/api/memories/"+memID+"/assets", map[string]any{"ids": []string{a.ID}}, rwHdr)
	if rmRR.Code != http.StatusOK {
		t.Fatalf("rw DELETE assets: %d %s", rmRR.Code, rmRR.Body.String())
	}

	// PATCH & DELETE /api/memories/{id}.
	if rr := doSharedReq(t, srv.Handler(), http.MethodPatch, "/api/memories/"+memID, map[string]any{"isSaved": true}, rwHdr); rr.Code != http.StatusOK {
		t.Fatalf("rw PATCH memory: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doSharedReq(t, srv.Handler(), http.MethodDelete, "/api/memories/"+memID, nil, rwHdr); rr.Code != http.StatusNoContent {
		t.Fatalf("rw DELETE memory: %d %s", rr.Code, rr.Body.String())
	}
	_ = httptest.NewRecorder
}

func TestMemoriesOnThisDayEditedMemoryAtIdempotency(t *testing.T) {
	srv, store, _, now := newTestEnv(t, nil)
	*now = time.Date(2026, 6, 15, 10, 0, 0, 0, time.Local)
	owner := seedAdmin(t, store, "edit-mem@example.com", "StrongPass123!")
	tok := loginUser(t, srv, owner.Email, "StrongPass123!")
	authHdr := map[string]string{"Authorization": "Bearer " + tok}

	a1 := seedMemoryTestAssetAt(t, srv, store, owner.ID, "2024/06/e1.jpg", []byte("edit-2024-1"), time.Date(2024, 6, 15, 9, 0, 0, 0, time.Local), "timeline")
	_ = seedMemoryTestAssetAt(t, srv, store, owner.ID, "2023/06/e2.jpg", []byte("edit-2023-1"), time.Date(2023, 6, 15, 9, 0, 0, 0, time.Local), "timeline")

	if err := srv.RefreshMemories(context.Background()); err != nil {
		t.Fatalf("initial RefreshMemories: %v", err)
	}

	rr := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/memories?for=2026-06-15&order=desc", nil, authHdr)
	if rr.Code != http.StatusOK {
		t.Fatalf("list memories: %d %s", rr.Code, rr.Body.String())
	}
	var list []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 memories, got %d", len(list))
	}
	mem2024ID := list[0]["id"].(string)
	mem2023ID := list[1]["id"].(string)

	// Edit memoryAt to another time on the same local date and set isSaved/seenAt.
	edited2024At := time.Date(2024, 6, 15, 14, 30, 0, 0, time.Local).UTC().Format("2006-01-02T15:04:05.000Z")
	seenAt := "2026-06-15T10:45:00.000Z"
	patchRR := doSharedReq(t, srv.Handler(), http.MethodPatch, "/api/memories/"+mem2024ID, map[string]any{
		"memoryAt": edited2024At,
		"isSaved":  true,
		"seenAt":   seenAt,
	}, authHdr)
	if patchRR.Code != http.StatusOK {
		t.Fatalf("patch 2024 memory: %d %s", patchRR.Code, patchRR.Body.String())
	}

	// Edit 2023 memoryAt to same local date different time, then soft-delete it.
	edited2023At := time.Date(2023, 6, 15, 18, 0, 0, 0, time.Local).UTC().Format("2006-01-02T15:04:05.000Z")
	if rr := doSharedReq(t, srv.Handler(), http.MethodPatch, "/api/memories/"+mem2023ID, map[string]any{
		"memoryAt": edited2023At,
	}, authHdr); rr.Code != http.StatusOK {
		t.Fatalf("patch 2023 memory: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doSharedReq(t, srv.Handler(), http.MethodDelete, "/api/memories/"+mem2023ID, nil, authHdr); rr.Code != http.StatusNoContent {
		t.Fatalf("delete 2023 memory: %d %s", rr.Code, rr.Body.String())
	}

	// Add a second 2024-06-15 asset and refresh again.
	a2 := seedMemoryTestAssetAt(t, srv, store, owner.ID, "2024/06/e3.jpg", []byte("edit-2024-2"), time.Date(2024, 6, 15, 20, 0, 0, 0, time.Local), "timeline")
	if err := srv.RefreshMemories(context.Background()); err != nil {
		t.Fatalf("second RefreshMemories: %v", err)
	}

	rr2 := doSharedReq(t, srv.Handler(), http.MethodGet, "/api/memories?for=2026-06-15", nil, authHdr)
	if rr2.Code != http.StatusOK {
		t.Fatalf("list memories after refresh: %d %s", rr2.Code, rr2.Body.String())
	}
	var list2 []map[string]any
	if err := json.Unmarshal(rr2.Body.Bytes(), &list2); err != nil {
		t.Fatal(err)
	}
	if len(list2) != 1 {
		t.Fatalf("expected exactly 1 active memory (no duplicate, deleted stays deleted), got %d: %s", len(list2), rr2.Body.String())
	}
	got := list2[0]
	if got["id"] != mem2024ID {
		t.Fatalf("expected original memory id %s, got %v", mem2024ID, got["id"])
	}
	if got["isSaved"] != true || got["seenAt"] != seenAt || got["memoryAt"] != edited2024At {
		t.Fatalf("expected user fields preserved, got isSaved=%v seenAt=%v memoryAt=%v", got["isSaved"], got["seenAt"], got["memoryAt"])
	}
	if len(got["assets"].([]any)) != 2 {
		t.Fatalf("expected 2 assets synced into reused memory (%s, %s), got %d", a1.ID, a2.ID, len(got["assets"].([]any)))
	}

	// Verify DB row count for owner includes only the original 2 rows (no duplicates).
	var rowCount int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM memories WHERE owner_id = ? AND type = 'on_this_day'`, owner.ID).Scan(&rowCount); err != nil {
		t.Fatal(err)
	}
	if rowCount != 2 {
		t.Fatalf("expected 2 total memory rows in DB, got %d", rowCount)
	}
}

func TestMemoriesRejectTrashedAndHiddenAssets(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	owner := seedAdmin(t, store, "filter-mem@example.com", "StrongPass123!")
	tok := loginUser(t, srv, owner.Email, "StrongPass123!")
	authHdr := map[string]string{"Authorization": "Bearer " + tok}

	valid := seedMemoryTestAssetAt(t, srv, store, owner.ID, "2024/03/valid.jpg", []byte("valid-mem"), time.Date(2024, 3, 1, 10, 0, 0, 0, time.Local), "timeline")
	trashed := seedMemoryTestAssetAt(t, srv, store, owner.ID, "2024/03/trash.jpg", []byte("trash-mem"), time.Date(2024, 3, 1, 11, 0, 0, 0, time.Local), "timeline")
	hidden := seedMemoryTestAssetAt(t, srv, store, owner.ID, "2024/03/hidden.mov", []byte("hidden-mem"), time.Date(2024, 3, 1, 12, 0, 0, 0, time.Local), "hidden")

	// Soft-delete the trashed asset.
	if rr := doSharedReq(t, srv.Handler(), http.MethodDelete, "/api/assets", map[string]any{
		"ids":   []string{trashed.ID},
		"force": false,
	}, authHdr); rr.Code != http.StatusNoContent {
		t.Fatalf("soft-delete asset: %d %s", rr.Code, rr.Body.String())
	}

	// POST /api/memories must ignore trashed and hidden assets.
	createRR := doSharedReq(t, srv.Handler(), http.MethodPost, "/api/memories", map[string]any{
		"type":     "on_this_day",
		"memoryAt": "2024-03-01T00:00:00.000Z",
		"data":     map[string]any{"year": 2024},
		"assetIds": []string{valid.ID, trashed.ID, hidden.ID},
	}, authHdr)
	if createRR.Code != http.StatusCreated {
		t.Fatalf("create memory: %d %s", createRR.Code, createRR.Body.String())
	}
	created := decodeMap(t, createRR)
	memID := created["id"].(string)
	if gotAssets := created["assets"].([]any); len(gotAssets) != 1 || gotAssets[0].(map[string]any)["id"] != valid.ID {
		t.Fatalf("expected only valid asset in created memory, got %+v", gotAssets)
	}

	var count int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM memory_assets WHERE memory_id = ? AND asset_id IN (?, ?)`, memID, trashed.ID, hidden.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("expected 0 memory_assets rows for trashed/hidden after CreateMemory, got %d", count)
	}

	// PUT /api/memories/{id}/assets must fail with not_found and write nothing.
	putRR := doSharedReq(t, srv.Handler(), http.MethodPut, "/api/memories/"+memID+"/assets", map[string]any{
		"ids": []string{trashed.ID, hidden.ID},
	}, authHdr)
	if putRR.Code != http.StatusOK {
		t.Fatalf("PUT memory assets: %d %s", putRR.Code, putRR.Body.String())
	}
	var results []map[string]any
	if err := json.Unmarshal(putRR.Body.Bytes(), &results); err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %+v", results)
	}
	for _, r := range results {
		if r["success"] != false || r["error"] != "not_found" {
			t.Fatalf("expected success=false error=not_found, got %+v", r)
		}
	}
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM memory_assets WHERE memory_id = ? AND asset_id IN (?, ?)`, memID, trashed.ID, hidden.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("expected 0 memory_assets rows for trashed/hidden after AddAssetsToMemory, got %d", count)
	}

	// Seed a previously removed memory_assets link for a now-trashed asset and verify it is NOT resurrected.
	if _, err := store.DB().Exec(`
		INSERT INTO memory_assets (memory_id, asset_id, deleted_at, sync_seq)
		VALUES (?, ?, '2026-06-01T00:00:00.000Z', 999)
	`, memID, trashed.ID); err != nil {
		t.Fatal(err)
	}
	reviveRR := doSharedReq(t, srv.Handler(), http.MethodPut, "/api/memories/"+memID+"/assets", map[string]any{
		"ids": []string{trashed.ID},
	}, authHdr)
	if reviveRR.Code != http.StatusOK {
		t.Fatalf("revive PUT memory assets: %d %s", reviveRR.Code, reviveRR.Body.String())
	}
	var revRes []map[string]any
	if err := json.Unmarshal(reviveRR.Body.Bytes(), &revRes); err != nil {
		t.Fatal(err)
	}
	if len(revRes) != 1 || revRes[0]["success"] != false || revRes[0]["error"] != "not_found" {
		t.Fatalf("expected revive attempt rejected with not_found, got %+v", revRes)
	}
	var delAt string
	if err := store.DB().QueryRow(`SELECT COALESCE(deleted_at, '') FROM memory_assets WHERE memory_id = ? AND asset_id = ?`, memID, trashed.ID).Scan(&delAt); err != nil {
		t.Fatal(err)
	}
	if delAt == "" {
		t.Fatal("expected soft-deleted memory_assets row NOT to be resurrected for trashed asset")
	}
}
