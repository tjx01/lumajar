package e2e

import (
	"crypto/sha1"
	"encoding/base64"
	"image/color"
	"net/http"
	"testing"
)

func TestTagsOpenAPIContract(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	user := env.SeedUser("tags-openapi@example.com", "Tags OpenAPI", "TagsPass123!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login(user.Email, "TagsPass123!"); err != nil {
		t.Fatalf("login failed: %v", err)
	}

	upload := func(name, ts string, r uint8) string {
		img := MakeEXIFJPEG(t, 200, 150, color.RGBA{R: r, G: 120, B: 160, A: 255}, "Apple", "iPhone 15", "2026:12:12 10:00:00")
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

	a1 := upload("tag1.jpg", "2026-12-12T10:00:00Z", 30)
	a2 := upload("tag2.jpg", "2026-12-12T10:00:05Z", 90)

	// 1. POST /api/tags
	var created map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/tags", map[string]any{"name": "Solo"}, &created); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/tags failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	soloID := created["id"].(string)

	// 2. PUT /api/tags
	var upserted []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPut, "/api/tags", map[string]any{"tags": []string{"Travel/Japan/Kyoto"}}, &upserted); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/tags failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	var travelID, kyotoID string
	for _, tg := range upserted {
		switch tg["value"] {
		case "Travel":
			travelID = tg["id"].(string)
		case "Travel/Japan/Kyoto":
			kyotoID = tg["id"].(string)
		}
	}

	// 3. GET /api/tags & 4. GET /api/tags/{id}
	var list []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/tags", nil, &list); err != nil || resp.StatusCode != http.StatusOK || len(list) != 4 {
		t.Fatalf("GET /api/tags failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	var got map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/tags/"+kyotoID, nil, &got); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/tags/{id} failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 5. PATCH /api/tags/{id}
	if resp, raw, err := ios.DoJSON(http.MethodPatch, "/api/tags/"+travelID, map[string]any{"name": "Trip", "color": "#4250af"}, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/tags/{id} failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 6. PUT /api/tags/{id}/assets
	if resp, raw, err := ios.DoJSON(http.MethodPut, "/api/tags/"+kyotoID+"/assets", map[string]any{"ids": []string{a1}}, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/tags/{id}/assets failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 7. PUT /api/tags/assets
	if resp, raw, err := ios.DoJSON(http.MethodPut, "/api/tags/assets", map[string]any{"tagIds": []string{soloID}, "assetIds": []string{a1, a2}}, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/tags/assets failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 8. POST /api/tags/assets/search
	var found []map[string]any
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/tags/assets/search", map[string]any{"assetIds": []string{a1, a2}}, &found); err != nil || resp.StatusCode != http.StatusOK || len(found) != 2 {
		t.Fatalf("POST /api/tags/assets/search failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// Timeline & search & asset detail contract checks
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/timeline/buckets?tagId="+kyotoID, nil, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/timeline/buckets?tagId failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/timeline/bucket?timeBucket=2026-12-01&tagId="+kyotoID, nil, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/timeline/bucket?tagId failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodPost, "/api/search/metadata", map[string]any{
		"filter": map[string]any{
			"tagIds":  map[string]any{"all": []string{kyotoID, soloID}},
			"hasTags": map[string]any{"eq": true},
		},
	}, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/search/metadata with tagIds/hasTags failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
	if resp, raw, err := ios.DoJSON(http.MethodGet, "/api/assets/"+a1, nil, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/assets/{id} failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 9. DELETE /api/tags/{id}/assets
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/tags/"+kyotoID+"/assets", map[string]any{"ids": []string{a1}}, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/tags/{id}/assets failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 10. DELETE /api/tags/assets
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/tags/assets", map[string]any{"tagIds": []string{soloID}, "assetIds": []string{a1, a2}}, nil); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/tags/assets failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}

	// 11. DELETE /api/tags/{id}
	if resp, raw, err := ios.DoJSON(http.MethodDelete, "/api/tags/"+travelID, nil, nil); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /api/tags/{id} failed: resp=%v err=%v body=%s", resp, err, string(raw))
	}
}
