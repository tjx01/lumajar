package syncv2

import (
	"bytes"
	"context"
	"crypto/sha1"
	"fmt"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/db"
)

func seedSyncAsset(t *testing.T, store *db.Store, ownerID, name, ts string) db.Asset {
	t.Helper()
	sum := sha1.Sum([]byte(name + ts))
	a, _, err := store.CreateAsset(context.Background(), db.Asset{
		OwnerID:          ownerID,
		Type:             "IMAGE",
		OriginalPath:     "2026/12/" + name,
		OriginalFileName: name,
		Checksum:         sum[:],
		FileCreatedAt:    ts,
		FileModifiedAt:   ts,
		LocalDateTime:    ts,
		Visibility:       "timeline",
	}, db.AssetExif{})
	if err != nil {
		t.Fatalf("create asset %s: %v", name, err)
	}
	return a
}

func TestSyncV2StacksLifecycleAndOrder(t *testing.T) {
	store, user, sess := openTestDB(t)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	eng := New(store, Options{Now: func() time.Time { return now }})

	a1 := seedSyncAsset(t, store, user.ID, "b1.jpg", "2026-12-10T10:00:00Z")
	a2 := seedSyncAsset(t, store, user.ID, "b2.jpg", "2026-12-10T10:00:01Z")
	a3 := seedSyncAsset(t, store, user.ID, "b3.jpg", "2026-12-10T10:00:02Z")

	st, err := store.CreateStack(context.Background(), user.ID, []string{a1.ID, a2.ID, a3.ID})
	if err != nil {
		t.Fatalf("create stack: %v", err)
	}

	// Stream AssetsV2 and StacksV1; verify AssetsV2 precedes StacksV1 and stackId is populated.
	var buf bytes.Buffer
	if err := eng.Stream(context.Background(), StreamRequest{
		SessionID: sess.ID,
		User:      user,
		Reset:     true,
		Types:     []string{"StacksV1", "AssetsV2"},
	}, &buf, nil); err != nil {
		t.Fatalf("initial stream: %v", err)
	}
	events := parseEvents(t, buf.Bytes())

	lastAssetIdx := -1
	firstStackIdx := -1
	assetStacks := map[string]any{}
	var stackAck, lastAssetAck string
	for i, ev := range events {
		switch ev.Type {
		case EntityAssetV2:
			lastAssetIdx = i
			lastAssetAck = ev.Ack
			assetStacks[ev.Data["id"].(string)] = ev.Data["stackId"]
		case EntityStackV1:
			if firstStackIdx == -1 {
				firstStackIdx = i
			}
			stackAck = ev.Ack
			if ev.Data["id"] != st.ID {
				t.Fatalf("unexpected stack id: %v", ev.Data["id"])
			}
			if ev.Data["primaryAssetId"] != a1.ID {
				t.Fatalf("expected primaryAssetId %s, got %v", a1.ID, ev.Data["primaryAssetId"])
			}
		}
	}
	if lastAssetIdx == -1 || firstStackIdx == -1 {
		t.Fatalf("expected both AssetV2 and StackV1 events, got %+v", events)
	}
	if lastAssetIdx >= firstStackIdx {
		t.Fatalf("expected AssetsV2 before StacksV1, got lastAssetIdx=%d firstStackIdx=%d", lastAssetIdx, firstStackIdx)
	}
	for _, id := range []string{a1.ID, a2.ID, a3.ID} {
		if assetStacks[id] != st.ID {
			t.Fatalf("asset %s expected stackId=%s, got %v", id, st.ID, assetStacks[id])
		}
	}

	// Ack both StackV1 and AssetV2 cursors.
	if err := eng.ApplyAcks(context.Background(), sess.ID, []string{lastAssetAck, stackAck}); err != nil {
		t.Fatalf("apply acks: %v", err)
	}

	// Dissolve stack and verify StackDeleteV1 + null stackId on incremental sync.
	if _, err := store.DeleteStacks(context.Background(), user.ID, []string{st.ID}); err != nil {
		t.Fatalf("delete stack: %v", err)
	}
	buf.Reset()
	if err := eng.Stream(context.Background(), StreamRequest{
		SessionID: sess.ID,
		User:      user,
		Reset:     false,
		Types:     []string{"AssetsV2", "StacksV1"},
	}, &buf, nil); err != nil {
		t.Fatalf("incremental stream: %v", err)
	}
	inc := parseEvents(t, buf.Bytes())
	var sawDelete bool
	var deleteAck string
	detached := map[string]bool{}
	for _, ev := range inc {
		switch ev.Type {
		case EntityAssetV2:
			if ev.Data["stackId"] == nil {
				detached[ev.Data["id"].(string)] = true
			}
		case EntityStackDeleteV1:
			if ev.Data["stackId"] != st.ID {
				t.Fatalf("unexpected StackDeleteV1 stackId: %v", ev.Data["stackId"])
			}
			sawDelete = true
			deleteAck = ev.Ack
		}
	}
	if !sawDelete {
		t.Fatalf("expected StackDeleteV1 event, got %+v", inc)
	}
	for _, id := range []string{a1.ID, a2.ID, a3.ID} {
		if !detached[id] {
			t.Fatalf("expected detached AssetV2 (stackId=null) for %s", id)
		}
	}
	if err := eng.ApplyAcks(context.Background(), sess.ID, []string{deleteAck}); err != nil {
		t.Fatalf("apply StackDeleteV1 ack: %v", err)
	}

	// Verify ParseAck accepts both StackV1 and StackDeleteV1.
	for _, raw := range []string{fmt.Sprintf("%s:1", EntityStackV1), fmt.Sprintf("%s:2", EntityStackDeleteV1)} {
		if _, _, err := ParseAck(raw); err != nil {
			t.Fatalf("ParseAck(%q) failed: %v", raw, err)
		}
	}
}
