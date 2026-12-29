package server

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
)

func seedStackAsset(t *testing.T, store *db.Store, ownerID, name, ts, visibility, extLib string) db.Asset {
	t.Helper()
	sum := sha1.Sum([]byte(ownerID + name + ts + extLib))
	a, _, err := store.CreateAsset(context.Background(), db.Asset{
		OwnerID:          ownerID,
		ExternalLibrary:  extLib,
		Type:             "IMAGE",
		OriginalPath:     "2026/12/" + name,
		OriginalFileName: name,
		Checksum:         sum[:],
		FileCreatedAt:    ts,
		FileModifiedAt:   ts,
		LocalDateTime:    ts,
		Visibility:       visibility,
	}, db.AssetExif{})
	if err != nil {
		t.Fatalf("create asset %s: %v", name, err)
	}
	return a
}

func loginCookieHeader(t *testing.T, h http.Handler, email, password string) map[string]string {
	t.Helper()
	rr := doJSON(t, h, http.MethodPost, "/api/auth/login", "127.0.0.1:1234", map[string]string{
		"email":    email,
		"password": password,
	}, nil)
	if rr.Code != http.StatusCreated {
		t.Fatalf("login failed: %d %s", rr.Code, rr.Body.String())
	}
	m := decodeMap(t, rr)
	return map[string]string{"Authorization": "Bearer " + m["accessToken"].(string)}
}

func TestStacksCRUDPermissionsAndFolding(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	h := srv.Handler()
	admin := seedAdmin(t, store, "stack@example.com", "StackPass123!")
	auth := loginCookieHeader(t, h, admin.Email, "StackPass123!")

	a1 := seedStackAsset(t, store, admin.ID, "s1.jpg", "2026-12-10T10:00:00Z", "timeline", "")
	a2 := seedStackAsset(t, store, admin.ID, "s2.jpg", "2026-12-10T10:00:05Z", "timeline", "")
	a3 := seedStackAsset(t, store, admin.ID, "s3.jpg", "2026-12-10T10:00:10Z", "timeline", "")
	standalone := seedStackAsset(t, store, admin.ID, "solo.jpg", "2026-12-10T11:00:00Z", "timeline", "")
	archived := seedStackAsset(t, store, admin.ID, "arch.jpg", "2026-12-10T12:00:00Z", "archive", "")

	// Reject < 2 assets, duplicate single asset, and archived asset.
	for _, ids := range [][]string{{a1.ID}, {a1.ID, a1.ID}, {a1.ID, archived.ID}} {
		rr := doJSON(t, h, http.MethodPost, "/api/stacks", "127.0.0.1:1", map[string]any{"assetIds": ids}, auth)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for assetIds=%v, got %d: %s", ids, rr.Code, rr.Body.String())
		}
	}

	// Create 3-photo stack; first ID (a2) becomes primaryAssetId.
	rr := doJSON(t, h, http.MethodPost, "/api/stacks", "127.0.0.1:1", map[string]any{
		"assetIds": []string{a2.ID, a1.ID, a3.ID},
	}, auth)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create stack failed: %d %s", rr.Code, rr.Body.String())
	}
	created := decodeMap(t, rr)
	stackID := created["id"].(string)
	if created["primaryAssetId"] != a2.ID {
		t.Fatalf("expected primaryAssetId %s, got %v", a2.ID, created["primaryAssetId"])
	}
	if len(created["assets"].([]any)) != 3 {
		t.Fatalf("expected 3 assets in stack, got %d", len(created["assets"].([]any)))
	}

	// GET /api/stacks?primaryAssetId=...
	rr = doJSON(t, h, http.MethodGet, "/api/stacks?primaryAssetId="+a2.ID, "127.0.0.1:1", nil, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("list stacks failed: %d %s", rr.Code, rr.Body.String())
	}
	var list []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil || len(list) != 1 || list[0]["id"] != stackID {
		t.Fatalf("unexpected stack list: err=%v body=%s", err, rr.Body.String())
	}

	// Main timeline folds non-cover members and emits [stackId, "3"] on cover only.
	rr = doJSON(t, h, http.MethodGet, "/api/timeline/buckets?visibility=timeline", "127.0.0.1:1", nil, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("buckets failed: %d %s", rr.Code, rr.Body.String())
	}
	var buckets []map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &buckets); err != nil || len(buckets) != 1 {
		t.Fatalf("unexpected buckets: err=%v body=%s", err, rr.Body.String())
	}
	if int(buckets[0]["count"].(float64)) != 2 {
		t.Fatalf("expected folded bucket count 2 (cover + standalone), got %v", buckets[0]["count"])
	}

	rr = doJSON(t, h, http.MethodGet, "/api/timeline/bucket?timeBucket=2026-12-01&visibility=timeline", "127.0.0.1:1", nil, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("bucket failed: %d %s", rr.Code, rr.Body.String())
	}
	tb := decodeMap(t, rr)
	tbIDs := tb["id"].([]any)
	tbStacks := tb["stack"].([]any)
	if len(tbIDs) != 2 || len(tbStacks) != 2 {
		t.Fatalf("expected 2 folded items, got ids=%v stacks=%v", tbIDs, tbStacks)
	}
	for i, rawID := range tbIDs {
		id := rawID.(string)
		if id == a2.ID {
			tup, ok := tbStacks[i].([]any)
			if !ok || len(tup) != 2 || tup[0] != stackID || tup[1] != "3" {
				t.Fatalf("expected cover stack tuple [%s, \"3\"], got %#v", stackID, tbStacks[i])
			}
		} else if id == standalone.ID {
			if tbStacks[i] != nil {
				t.Fatalf("expected null stack for standalone asset, got %#v", tbStacks[i])
			}
		}
	}

	// withStacked=true expands all 4 timeline items; non-cover items have stack=null.
	rr = doJSON(t, h, http.MethodGet, "/api/timeline/bucket?timeBucket=2026-12-01&visibility=timeline&withStacked=true", "127.0.0.1:1", nil, auth)
	tbExp := decodeMap(t, rr)
	if len(tbExp["id"].([]any)) != 4 {
		t.Fatalf("expected 4 items with withStacked=true, got %d", len(tbExp["id"].([]any)))
	}
	for i, rawID := range tbExp["id"].([]any) {
		id := rawID.(string)
		sVal := tbExp["stack"].([]any)[i]
		if id == a2.ID {
			tup, ok := sVal.([]any)
			if !ok || len(tup) != 2 || tup[0] != stackID || tup[1] != "3" {
				t.Fatalf("expected cover tuple on expanded view, got %#v", sVal)
			}
		} else if sVal != nil {
			t.Fatalf("expected null stack tuple for non-cover/standalone asset %s, got %#v", id, sVal)
		}
	}

	// Metadata search folds by default and expands with withStacked=true.
	rr = doJSON(t, h, http.MethodPost, "/api/search/metadata", "127.0.0.1:1", map[string]any{}, auth)
	if rr.Code != http.StatusOK {
		t.Fatalf("search failed: %d %s", rr.Code, rr.Body.String())
	}
	sr := decodeMap(t, rr)["assets"].(map[string]any)
	// standalone + archived + cover a2 = 3 (a1 and a3 folded).
	if len(sr["items"].([]any)) != 3 {
		t.Fatalf("expected 3 folded search results, got %d", len(sr["items"].([]any)))
	}
	rr = doJSON(t, h, http.MethodPost, "/api/search/metadata", "127.0.0.1:1", map[string]any{"withStacked": true}, auth)
	srExp := decodeMap(t, rr)["assets"].(map[string]any)
	if len(srExp["items"].([]any)) != 5 {
		t.Fatalf("expected 5 expanded search results, got %d", len(srExp["items"].([]any)))
	}

	// Favorite filter expands stacked non-cover item so favorites never vanish.
	if _, _, err := store.UpdateAssets(context.Background(), admin.ID, []string{a1.ID}, db.AssetPatch{IsFavorite: boolPtr(true)}); err != nil {
		t.Fatal(err)
	}
	rr = doJSON(t, h, http.MethodGet, "/api/timeline/bucket?timeBucket=2026-12-01&visibility=timeline&isFavorite=true", "127.0.0.1:1", nil, auth)
	tbFav := decodeMap(t, rr)
	if len(tbFav["id"].([]any)) != 1 || tbFav["id"].([]any)[0] != a1.ID || tbFav["stack"].([]any)[0] != nil {
		t.Fatalf("expected favorited child %s visible with null tuple, got %#v", a1.ID, tbFav)
	}

	// SharedLinkAuth forces stack=null on GET /api/assets/{id} and GET /api/shared-links/me.
	rr = doJSON(t, h, http.MethodPost, "/api/shared-links", "127.0.0.1:1", map[string]any{
		"type":     "INDIVIDUAL",
		"assetIds": []string{a2.ID},
	}, auth)
	if rr.Code != http.StatusCreated {
		t.Fatalf("create shared link failed: %d %s", rr.Code, rr.Body.String())
	}
	slKey := decodeMap(t, rr)["key"].(string)

	rr = doJSON(t, h, http.MethodGet, "/api/assets/"+a2.ID, "127.0.0.1:1", nil, auth)
	if decodeMap(t, rr)["stack"] == nil {
		t.Fatalf("expected non-null stack for owner GET /api/assets/{id}")
	}
	rr = doJSON(t, h, http.MethodGet, "/api/assets/"+a2.ID+"?key="+slKey, "127.0.0.1:1", nil, nil)
	if rr.Code != http.StatusOK || decodeMap(t, rr)["stack"] != nil {
		t.Fatalf("expected stack=null under SharedLinkAuth, got %d %s", rr.Code, rr.Body.String())
	}
	rr = doJSON(t, h, http.MethodGet, "/api/shared-links/me?key="+slKey, "127.0.0.1:1", nil, nil)
	slMeAssets := decodeMap(t, rr)["assets"].([]any)
	if len(slMeAssets) != 1 || slMeAssets[0].(map[string]any)["stack"] != nil {
		t.Fatalf("expected stack=null on /api/shared-links/me, got %s", rr.Body.String())
	}

	// API key granular permission checks (including DELETE /stacks/{id}/assets/{assetId} -> stack.update).
	createKey := func(perms ...string) map[string]string {
		rr := doJSON(t, h, http.MethodPost, "/api/api-keys", "127.0.0.1:1", map[string]any{
			"name":        "k",
			"permissions": perms,
		}, auth)
		if rr.Code != http.StatusCreated {
			t.Fatalf("create api key %v failed: %d %s", perms, rr.Code, rr.Body.String())
		}
		return map[string]string{"x-api-key": decodeMap(t, rr)["secret"].(string)}
	}
	readKey := createKey("stack.read")
	updateKey := createKey("stack.update")
	deleteKey := createKey("stack.delete")
	assetReadKey := createKey("asset.read")

	if rr := doJSON(t, h, http.MethodGet, "/api/stacks", "127.0.0.1:1", nil, assetReadKey); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for asset.read on GET /api/stacks, got %d", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodGet, "/api/stacks", "127.0.0.1:1", nil, readKey); rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for stack.read on GET /api/stacks, got %d", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodDelete, "/api/stacks/"+stackID+"/assets/"+a3.ID, "127.0.0.1:1", nil, deleteKey); rr.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for stack.delete on DELETE /stacks/{id}/assets/{assetId}, got %d", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodPatch, "/api/stacks/"+stackID, "127.0.0.1:1", map[string]any{"primaryAssetId": a3.ID}, updateKey); rr.Code != http.StatusOK {
		t.Fatalf("expected 200 for stack.update on PATCH /stacks/{id}, got %d: %s", rr.Code, rr.Body.String())
	}
	// Reject non-member primaryAssetId.
	if rr := doJSON(t, h, http.MethodPatch, "/api/stacks/"+stackID, "127.0.0.1:1", map[string]any{"primaryAssetId": standalone.ID}, updateKey); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-member primaryAssetId, got %d", rr.Code)
	}
	// Removing primary a3 via stack.update promotes earliest remaining (a1).
	if rr := doJSON(t, h, http.MethodDelete, "/api/stacks/"+stackID+"/assets/"+a3.ID, "127.0.0.1:1", nil, updateKey); rr.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for stack.update on DELETE /stacks/{id}/assets/{assetId}, got %d: %s", rr.Code, rr.Body.String())
	}
	rr = doJSON(t, h, http.MethodGet, "/api/stacks/"+stackID, "127.0.0.1:1", nil, readKey)
	if gotPrimary := decodeMap(t, rr)["primaryAssetId"]; gotPrimary != a1.ID {
		t.Fatalf("expected earliest sibling %s promoted, got %v", a1.ID, gotPrimary)
	}
	// Removing one more leaves < 2 -> auto-dissolves stack.
	if rr := doJSON(t, h, http.MethodDelete, "/api/stacks/"+stackID+"/assets/"+a2.ID, "127.0.0.1:1", nil, updateKey); rr.Code != http.StatusNoContent {
		t.Fatalf("expected 204 removing second-to-last asset, got %d", rr.Code)
	}
	if rr := doJSON(t, h, http.MethodGet, "/api/stacks/"+stackID, "127.0.0.1:1", nil, readKey); rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after auto-dissolve, got %d", rr.Code)
	}
	// Surviving asset a1 still exists and has stack=null.
	rr = doJSON(t, h, http.MethodGet, "/api/assets/"+a1.ID, "127.0.0.1:1", nil, auth)
	if rr.Code != http.StatusOK || decodeMap(t, rr)["stack"] != nil {
		t.Fatalf("expected surviving a1 with stack=null, got %d %s", rr.Code, rr.Body.String())
	}
}

func TestStacksReStackAndLifecycleDetachment(t *testing.T) {
	tmp := t.TempDir()
	extDir := filepath.Join(tmp, "ext")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srv, store, _, nowPtr := newTestEnv(t, func(c *config.Config) {
		c.ExternalLibraries = []config.ExternalLibrary{{Name: "ext", Path: extDir}}
		c.TrashDays = 1
	})
	admin := seedAdmin(t, store, "life@example.com", "LifePass123!")
	ctx := context.Background()

	// 1. Re-stacking moves assets out of old stack and promotes/dissolves it cleanly.
	a1 := seedStackAsset(t, store, admin.ID, "r1.jpg", "2026-12-01T10:00:00Z", "timeline", "")
	a2 := seedStackAsset(t, store, admin.ID, "r2.jpg", "2026-12-01T10:00:01Z", "timeline", "")
	a3 := seedStackAsset(t, store, admin.ID, "r3.jpg", "2026-12-01T10:00:02Z", "timeline", "")
	a4 := seedStackAsset(t, store, admin.ID, "r4.jpg", "2026-12-01T10:00:03Z", "timeline", "")
	s1, err := store.CreateStack(ctx, admin.ID, []string{a1.ID, a2.ID, a3.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateStack(ctx, admin.ID, []string{a1.ID, a2.ID, a4.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetStack(ctx, s1.ID, admin.ID); err != db.ErrNotFound {
		t.Fatalf("expected old stack s1 auto-dissolved, got err=%v", err)
	}

	// 2. Soft delete cover promotes earliest sibling; force delete dissolves remaining < 2 without deleting sibling.
	b1 := seedStackAsset(t, store, admin.ID, "d1.jpg", "2026-12-02T10:00:00Z", "timeline", "")
	b2 := seedStackAsset(t, store, admin.ID, "d2.jpg", "2026-12-02T10:00:01Z", "timeline", "")
	b3 := seedStackAsset(t, store, admin.ID, "d3.jpg", "2026-12-02T10:00:02Z", "timeline", "")
	sb, err := store.CreateStack(ctx, admin.ID, []string{b3.ID, b1.ID, b2.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.library.DeleteAssets(ctx, admin.ID, []string{b3.ID}, false); err != nil {
		t.Fatal(err)
	}
	sbAfter, err := store.GetStack(ctx, sb.ID, admin.ID)
	if err != nil || sbAfter.PrimaryAssetID != b1.ID || len(sbAfter.Assets) != 2 {
		t.Fatalf("expected b1 promoted after soft delete of cover b3, got stack=%+v err=%v", sbAfter, err)
	}
	if _, err := srv.library.DeleteAssets(ctx, admin.ID, []string{b1.ID}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetStack(ctx, sb.ID, admin.ID); err != db.ErrNotFound {
		t.Fatalf("expected sb dissolved after force delete of b1, got err=%v", err)
	}
	b2Asset, _, _, err := store.GetAsset(ctx, b2.ID, admin.ID)
	if err != nil || b2Asset.StackID != "" {
		t.Fatalf("expected sibling b2 alive and detached, got asset=%+v err=%v", b2Asset, err)
	}

	// 3. Archiving a stack member detaches it cleanly.
	c1 := seedStackAsset(t, store, admin.ID, "c1.jpg", "2026-12-03T10:00:00Z", "timeline", "")
	c2 := seedStackAsset(t, store, admin.ID, "c2.jpg", "2026-12-03T10:00:01Z", "timeline", "")
	sc, err := store.CreateStack(ctx, admin.ID, []string{c1.ID, c2.ID})
	if err != nil {
		t.Fatal(err)
	}
	archVis := "archive"
	if _, _, err := srv.library.UpdateAssets(ctx, admin.ID, []string{c1.ID}, db.AssetPatch{Visibility: &archVis}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetStack(ctx, sc.ID, admin.ID); err != db.ErrNotFound {
		t.Fatalf("expected sc dissolved when c1 archived, got err=%v", err)
	}

	// 4. External missing file -> Tombstone detaches and dissolves stack.
	e1 := seedStackAsset(t, store, admin.ID, "e1.jpg", "2026-12-04T10:00:00Z", "timeline", "ext")
	e2 := seedStackAsset(t, store, admin.ID, "e2.jpg", "2026-12-04T10:00:01Z", "timeline", "ext")
	se, err := store.CreateStack(ctx, admin.ID, []string{e1.ID, e2.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReconcileMissingExternalAssets(ctx, "ext", []string{e1.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetStack(ctx, se.ID, admin.ID); err != db.ErrNotFound {
		t.Fatalf("expected se dissolved on external tombstone, got err=%v", err)
	}
	e2After, _, _, err := store.GetAsset(ctx, e2.ID, admin.ID)
	if err != nil || e2After.StackID != "" {
		t.Fatalf("expected external sibling e2 alive & detached, got err=%v stackID=%q", err, e2After.StackID)
	}

	// 5. PairLivePhotos hiding .mov detaches it from stack.
	img := seedStackAsset(t, store, admin.ID, "live/IMG_001.jpg", "2026-12-05T10:00:00Z", "timeline", "")
	sum := sha1.Sum([]byte("live-mov"))
	dur := "2000"
	mov, _, err := store.CreateAsset(ctx, db.Asset{
		OwnerID:          admin.ID,
		Type:             "VIDEO",
		OriginalPath:     "2026/12/live/IMG_001.mov",
		OriginalFileName: "IMG_001.mov",
		Checksum:         sum[:],
		FileCreatedAt:    "2026-12-05T10:00:00Z",
		FileModifiedAt:   "2026-12-05T10:00:00Z",
		LocalDateTime:    "2026-12-05T10:00:00Z",
		Duration:         &dur,
		Visibility:       "timeline",
	}, db.AssetExif{})
	if err != nil {
		t.Fatal(err)
	}
	slive, err := store.CreateStack(ctx, admin.ID, []string{mov.ID, img.ID})
	if err != nil {
		t.Fatal(err)
	}
	paired, err := srv.library.PairLivePhotos(ctx, admin.ID)
	if err != nil || paired != 1 {
		t.Fatalf("expected 1 live photo paired, got paired=%d err=%v", paired, err)
	}
	if _, err := store.GetStack(ctx, slive.ID, admin.ID); err != db.ErrNotFound {
		t.Fatalf("expected slive dissolved after PairLivePhotos hid mov, got err=%v", err)
	}

	// 6. EmptyTrash / PurgeExpiredTrash & sync_sequence startup init with stacks MAX(sync_seq).
	t1 := seedStackAsset(t, store, admin.ID, "t1.jpg", "2026-12-06T10:00:00Z", "timeline", "")
	t2 := seedStackAsset(t, store, admin.ID, "t2.jpg", "2026-12-06T10:00:01Z", "timeline", "")
	st, err := store.CreateStack(ctx, admin.ID, []string{t1.ID, t2.ID})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate legacy DB state where a trashed asset still holds a stack_id reference.
	if _, err := store.DB().ExecContext(ctx, `UPDATE assets SET deleted_at = ? WHERE id = ?`, nowPtr.Add(-48*time.Hour).Format(time.RFC3339Nano), t1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.library.PurgeExpiredTrash(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetStack(ctx, st.ID, admin.ID); err != db.ErrNotFound {
		t.Fatalf("expected stack dissolved on PurgeExpiredTrash, got err=%v", err)
	}

	// Verify sync_sequence initialization picks up MAX(sync_seq) from stacks table.
	if _, err := store.DB().ExecContext(ctx, `UPDATE stacks SET sync_seq = 999999 WHERE id = ?`, st.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE sync_sequence SET value = 1 WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("re-migrate failed: %v", err)
	}
	var seqVal int64
	if err := store.DB().QueryRowContext(ctx, `SELECT value FROM sync_sequence WHERE id = 1`).Scan(&seqVal); err != nil {
		t.Fatal(err)
	}
	if seqVal < 999999 {
		t.Fatalf("expected sync_sequence >= 999999 from stacks MAX(sync_seq), got %d", seqVal)
	}
}

func boolPtr(b bool) *bool { return &b }
