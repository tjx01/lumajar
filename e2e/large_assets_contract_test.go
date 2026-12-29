package e2e

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"image/color"
	"net/http"
	"net/url"
	"testing"
)

func TestLargeAssetsOpenAPIContract(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	user := env.SeedUser("large-contract@example.com", "Large User", "LargePass123!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "LargePass123!"); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	upload := func(name string, clr color.RGBA, sizeBytes int64, vis string) string {
		t.Helper()
		img := MakeEXIFJPEG(t, 160, 120, clr, "Sony", "A7M4", "2026:12:12 10:00:00")
		sum := sha1.Sum(img)
		code, up, err := ios.UploadAsset(name, img, map[string]string{
			"fileCreatedAt":  "2026-12-12T10:00:00Z",
			"fileModifiedAt": "2026-12-12T10:00:00Z",
		}, base64.StdEncoding.EncodeToString(sum[:]))
		if err != nil || code != http.StatusCreated {
			t.Fatalf("upload %s failed: code=%d err=%v", name, code, err)
		}
		if _, err := env.Store.DB().ExecContext(context.Background(), `
			INSERT INTO asset_exif (asset_id, file_size_in_byte, make, model, city, country)
			VALUES (?, ?, 'Sony', 'A7M4', 'Shanghai', 'China')
			ON CONFLICT(asset_id) DO UPDATE SET file_size_in_byte = excluded.file_size_in_byte, make = excluded.make, model = excluded.model, city = excluded.city, country = excluded.country
		`, up.ID, sizeBytes); err != nil {
			t.Fatalf("set exif for %s: %v", name, err)
		}
		if vis != "" && vis != "timeline" {
			if _, err := env.Store.DB().ExecContext(context.Background(), `UPDATE assets SET visibility = ? WHERE id = ?`, vis, up.ID); err != nil {
				t.Fatalf("set visibility for %s: %v", name, err)
			}
		}
		return up.ID
	}

	idSmallCover := upload("cover.jpg", color.RGBA{R: 10, G: 20, B: 30, A: 255}, 1024, "timeline")
	idLargeMember := upload("raw.jpg", color.RGBA{R: 40, G: 50, B: 60, A: 255}, 9000, "timeline")
	idMedium := upload("mid.jpg", color.RGBA{R: 70, G: 80, B: 90, A: 255}, 5000, "timeline")
	idLocked := upload("locked.jpg", color.RGBA{R: 100, G: 110, B: 120, A: 255}, 20000, "locked")

	if _, err := env.Store.CreateStack(context.Background(), user.ID, []string{idSmallCover, idLargeMember}); err != nil {
		t.Fatalf("create stack: %v", err)
	}
	alb, err := env.Store.CreateAlbum(context.Background(), user.ID, "BigShots", "", nil)
	if err != nil {
		t.Fatalf("create album: %v", err)
	}
	if _, err := env.Store.AddAssetsToAlbum(context.Background(), alb.ID, user.ID, []string{idLargeMember, idMedium}); err != nil {
		t.Fatalf("add album assets: %v", err)
	}

	// Default contract check: sorted descending, stack expanded, locked excluded.
	var items []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/search/large-assets?size=30", nil, &items); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/search/large-assets failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if len(items) != 3 || items[0]["id"] != idLargeMember || items[1]["id"] != idMedium || items[2]["id"] != idSmallCover {
		t.Fatalf("unexpected large-assets ordering/expansion: %+v", items)
	}

	// Multi-value albumIds + minFileSize + geo query check.
	q := url.Values{
		"albumIds":    {alb.ID},
		"minFileSize": {"4000"},
		"city":        {"Shanghai"},
	}
	var filtered []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/search/large-assets?"+q.Encode(), nil, &filtered); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("filtered large-assets failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if len(filtered) != 2 || filtered[0]["id"] != idLargeMember || filtered[1]["id"] != idMedium {
		t.Fatalf("unexpected filtered large-assets: %+v", filtered)
	}

	// Un-elevated visibility=locked -> 403.
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/search/large-assets?visibility=locked", nil, nil); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for un-elevated visibility=locked, got resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// Elevated visibility=locked -> 200 with locked asset.
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/auth/pin-code", map[string]string{"pinCode": "123456"}, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("setup pin failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/auth/session/unlock", map[string]string{"pinCode": "123456"}, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("unlock failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	var lockedItems []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/search/large-assets?visibility=locked", nil, &lockedItems); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("elevated visibility=locked failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if len(lockedItems) != 1 || lockedItems[0]["id"] != idLocked {
		t.Fatalf("expected locked asset %s, got %+v", idLocked, lockedItems)
	}
}
