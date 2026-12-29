package server

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
)

func TestMapConfigEndpointsAndAdminStatus(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		srv, store, _, _ := newTestEnv(t, nil)
		seedAdmin(t, store, "map-off@example.com", "Pass1234!")
		tok := loginUser(t, srv, "map-off@example.com", "Pass1234!")
		auth := map[string]string{"Authorization": "Bearer " + tok}

		// Public config & user config
		for _, ep := range []struct {
			path    string
			headers map[string]string
		}{
			{"/api/public/config", nil},
			{"/api/config", auth},
		} {
			rr := doJSON(t, srv.Handler(), http.MethodGet, ep.path, "", nil, ep.headers)
			if rr.Code != http.StatusOK {
				t.Fatalf("GET %s: %d %s", ep.path, rr.Code, rr.Body.String())
			}
			body := decodeMap(t, rr)
			m := body["map"].(map[string]any)
			if m["enabled"] != false || m["lightStyle"] != "" || m["darkStyle"] != "" {
				t.Fatalf("%s unexpected map config when disabled: %v", ep.path, m)
			}
			if _, hasTile := m["tileUrl"]; hasTile {
				t.Fatalf("%s must not expose tileUrl in standard OpenAPI DTO", ep.path)
			}
		}

		// server/config
		sc := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/server/config", "", nil, nil))
		if sc["mapLightStyleUrl"] != "" || sc["mapDarkStyleUrl"] != "" {
			t.Fatalf("server/config must return empty style URLs when disabled: %v", sc)
		}
		if _, hasTile := sc["tileUrl"]; hasTile {
			t.Fatalf("server/config must not expose tileUrl")
		}

		// server/features
		sf := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/server/features", "", nil, nil))
		if sf["map"] != false {
			t.Fatalf("server/features map must be false when disabled: %v", sf["map"])
		}

		// admin/status must NOT expose tileUrl when disabled
		st := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/admin/status", "", nil, auth))
		ms := st["map"].(map[string]any)
		if ms["enabled"] != false {
			t.Fatalf("admin/status map.enabled want false, got %v", ms)
		}
		if _, hasTile := ms["tileUrl"]; hasTile {
			t.Fatalf("admin/status must not expose tileUrl when disabled: %v", ms)
		}
	})

	t.Run("enabled_custom", func(t *testing.T) {
		const (
			lightURL = "https://maps.example.com/light.json"
			darkURL  = "https://maps.example.com/dark.json"
			tileURL  = "http://127.0.0.1:9090/tiles/{z}/{x}/{y}.png"
		)
		srv, store, _, _ := newTestEnv(t, func(cfg *config.Config) {
			cfg.Map = config.MapConfig{
				Enabled:    true,
				LightStyle: lightURL,
				DarkStyle:  darkURL,
				TileURL:    tileURL,
			}
		})
		seedAdmin(t, store, "map-on@example.com", "Pass1234!")
		tok := loginUser(t, srv, "map-on@example.com", "Pass1234!")
		auth := map[string]string{"Authorization": "Bearer " + tok}

		for _, ep := range []struct {
			path    string
			headers map[string]string
		}{
			{"/api/public/config", nil},
			{"/api/config", auth},
		} {
			rr := doJSON(t, srv.Handler(), http.MethodGet, ep.path, "", nil, ep.headers)
			if rr.Code != http.StatusOK {
				t.Fatalf("GET %s: %d %s", ep.path, rr.Code, rr.Body.String())
			}
			m := decodeMap(t, rr)["map"].(map[string]any)
			if m["enabled"] != true || m["lightStyle"] != lightURL || m["darkStyle"] != darkURL {
				t.Fatalf("%s unexpected map config when enabled: %v", ep.path, m)
			}
			if _, hasTile := m["tileUrl"]; hasTile {
				t.Fatalf("%s must not expose custom tileUrl in standard OpenAPI DTO", ep.path)
			}
		}

		sc := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/server/config", "", nil, nil))
		if sc["mapLightStyleUrl"] != lightURL || sc["mapDarkStyleUrl"] != darkURL {
			t.Fatalf("server/config style URLs mismatch: %v", sc)
		}
		if _, hasTile := sc["tileUrl"]; hasTile {
			t.Fatalf("server/config must not expose tileUrl")
		}

		sf := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/server/features", "", nil, nil))
		if sf["map"] != true {
			t.Fatalf("server/features map must be true when enabled: %v", sf["map"])
		}

		st := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/admin/status", "", nil, auth))
		ms := st["map"].(map[string]any)
		if ms["enabled"] != true || ms["tileUrl"] != tileURL {
			t.Fatalf("admin/status map mismatch: %v", ms)
		}
	})
}

func TestMapMarkersFilteringAndExclusions(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, func(cfg *config.Config) {
		cfg.Map = config.MapConfig{Enabled: true}
	})
	alice := seedAdmin(t, store, "alice-map@example.com", "Pass1234!")
	bob := seedRegularUser(t, store, "bob-map@example.com", "Pass1234!")
	tok := loginUser(t, srv, alice.Email, "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	seed := func(ownerID, name, ts, vis string, fav bool, lat, lon *float64, deleted bool, tombstone bool) string {
		t.Helper()
		sum := sha1.Sum([]byte(ownerID + name))
		origPath := "2026/" + name
		if tombstone {
			origPath = ""
		}
		a, _, err := store.CreateAsset(context.Background(), db.Asset{
			OwnerID:          ownerID,
			Type:             "IMAGE",
			OriginalPath:     origPath,
			OriginalFileName: name,
			Checksum:         sum[:],
			FileCreatedAt:    ts,
			FileModifiedAt:   ts,
			LocalDateTime:    ts,
			IsFavorite:       fav,
			Visibility:       vis,
		}, db.AssetExif{
			Latitude:  lat,
			Longitude: lon,
		})
		if err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
		if deleted {
			if _, err := store.DeleteAssets(context.Background(), ownerID, []string{a.ID}, false); err != nil {
				t.Fatalf("soft delete %s: %v", name, err)
			}
		}
		return a.ID
	}

	f64 := func(v float64) *float64 { return &v }

	// Included in default timeline query (ordered DESC by instant, even across +08:00 vs Z offsets).
	earlyID := seed(alice.ID, "early.jpg", "2026-05-01T10:00:00Z", "timeline", false, f64(31.2304), f64(121.4737), false, false)
	midID := seed(alice.ID, "mid.jpg", "2026-05-02T18:00:00+08:00", "timeline", true, f64(35.6762), f64(139.6503), false, false) // 10:00Z
	lateID := seed(alice.ID, "late.jpg", "2026-05-03T12:00:00Z", "timeline", false, f64(48.8566), f64(2.3522), false, false)

	// Excluded by scope / validity.
	archID := seed(alice.ID, "archived.jpg", "2026-05-04T10:00:00Z", "archive", true, f64(40.7128), f64(-74.0060), false, false)
	_ = seed(alice.ID, "trashed.jpg", "2026-05-05T10:00:00Z", "timeline", false, f64(51.5074), f64(-0.1278), true, false)
	_ = seed(alice.ID, "tombstone.jpg", "2026-05-06T10:00:00Z", "timeline", false, f64(34.0522), f64(-118.2437), false, true)
	_ = seed(alice.ID, "hidden.jpg", "2026-05-07T10:00:00Z", "hidden", false, f64(37.7749), f64(-122.4194), false, false)
	_ = seed(alice.ID, "nogps.jpg", "2026-05-08T10:00:00Z", "timeline", false, nil, nil, false, false)
	_ = seed(alice.ID, "badlat.jpg", "2026-05-09T10:00:00Z", "timeline", false, f64(95.0), f64(10.0), false, false)
	_ = seed(alice.ID, "badlon.jpg", "2026-05-10T10:00:00Z", "timeline", false, f64(10.0), f64(-181.0), false, false)
	_ = seed(bob.ID, "bob.jpg", "2026-05-11T10:00:00Z", "timeline", false, f64(39.9042), f64(116.4074), false, false)

	getIDs := func(target string) []map[string]any {
		t.Helper()
		rr := doJSON(t, srv.Handler(), http.MethodGet, target, "", nil, auth)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET %s: expected 200, got %d: %s", target, rr.Code, rr.Body.String())
		}
		var out []map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", target, err)
		}
		return out
	}

	// Default timeline markers (also tolerate withPartners / withSharedAlbums).
	all := getIDs("/api/map/markers?withPartners=true&withSharedAlbums=true")
	if len(all) != 3 || all[0]["id"] != lateID || all[1]["id"] != midID || all[2]["id"] != earlyID {
		t.Fatalf("unexpected default markers order/set: %+v (want [%s %s %s])", all, lateID, midID, earlyID)
	}
	assertKeys(t, "MapMarkerResponseDto", all[0], "id", "lat", "lon", "city", "state", "country")
	if all[0]["city"] != nil || all[0]["state"] != nil || all[0]["country"] != nil {
		t.Fatalf("city/state/country must be null, got %v", all[0])
	}

	// Favorite filter.
	favs := getIDs("/api/map/markers?isFavorite=true")
	if len(favs) != 1 || favs[0]["id"] != midID {
		t.Fatalf("isFavorite=true got %v, want [%s]", favs, midID)
	}
	nonFavs := getIDs("/api/map/markers?isFavorite=false")
	if len(nonFavs) != 2 || nonFavs[0]["id"] != lateID || nonFavs[1]["id"] != earlyID {
		t.Fatalf("isFavorite=false got %v", nonFavs)
	}

	// Archive filter.
	arch := getIDs("/api/map/markers?isArchived=true")
	if len(arch) != 1 || arch[0]["id"] != archID {
		t.Fatalf("isArchived=true got %v, want [%s]", arch, archID)
	}

	// Date range filters.
	ranged := getIDs("/api/map/markers?fileCreatedAfter=2026-05-02T00:00:00Z&fileCreatedBefore=2026-05-02T23:59:59Z")
	if len(ranged) != 1 || ranged[0]["id"] != midID {
		t.Fatalf("date range got %v, want [%s]", ranged, midID)
	}

	// Invalid query parameters return 400.
	for _, bad := range []string{
		"/api/map/markers?isArchived=maybe",
		"/api/map/markers?isFavorite=1",
		"/api/map/markers?fileCreatedAfter=not-a-date",
		"/api/map/markers?fileCreatedBefore=bad",
	} {
		rr := doJSON(t, srv.Handler(), http.MethodGet, bad, "", nil, auth)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("GET %s: expected 400, got %d", bad, rr.Code)
		}
	}

	// API key permissions: map.read vs map.search.
	readKeyRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "", map[string]any{
		"name":        "map-read-key",
		"permissions": []string{"map.read"},
	}, auth)
	if readKeyRR.Code != http.StatusCreated {
		t.Fatalf("create map.read key: %d %s", readKeyRR.Code, readKeyRR.Body.String())
	}
	readSecret := decodeMap(t, readKeyRR)["secret"].(string)
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/map/markers", "", nil, map[string]string{"x-api-key": readSecret}); rr.Code != http.StatusOK {
		t.Fatalf("map.read key on /api/map/markers: got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/map/reverse-geocode?lat=35&lon=139", "", nil, map[string]string{"x-api-key": readSecret}); rr.Code != http.StatusForbidden {
		t.Fatalf("map.read key on /api/map/reverse-geocode: expected 403, got %d", rr.Code)
	}

	searchKeyRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "", map[string]any{
		"name":        "map-search-key",
		"permissions": []string{"map.search"},
	}, auth)
	if searchKeyRR.Code != http.StatusCreated {
		t.Fatalf("create map.search key: %d %s", searchKeyRR.Code, searchKeyRR.Body.String())
	}
	searchSecret := decodeMap(t, searchKeyRR)["secret"].(string)
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/map/reverse-geocode?lat=35&lon=139", "", nil, map[string]string{"x-api-key": searchSecret}); rr.Code != http.StatusOK {
		t.Fatalf("map.search key on /api/map/reverse-geocode: got %d", rr.Code)
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/map/markers", "", nil, map[string]string{"x-api-key": searchSecret}); rr.Code != http.StatusForbidden {
		t.Fatalf("map.search key on /api/map/markers: expected 403, got %d", rr.Code)
	}
}

func TestReverseGeocodeValidation(t *testing.T) {
	srv, store, _, _ := newTestEnv(t, nil)
	seedAdmin(t, store, "geo@example.com", "Pass1234!")
	tok := loginUser(t, srv, "geo@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	for _, emptyQuery := range []string{
		"lat=0&lon=0",
		"lat=-90&lon=-180",
		"lat=90&lon=180",
	} {
		rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/map/reverse-geocode?"+emptyQuery, "", nil, auth)
		if rr.Code != http.StatusOK {
			t.Errorf("%s: expected 200, got %d: %s", emptyQuery, rr.Code, rr.Body.String())
		}
		if got := rr.Body.String(); got != "[]\n" {
			t.Errorf("%s: expected [], got %q", emptyQuery, got)
		}
	}

	rrTokyo := doJSON(t, srv.Handler(), http.MethodGet, "/api/map/reverse-geocode?lat=35.6762&lon=139.6503", "", nil, auth)
	if rrTokyo.Code != http.StatusOK {
		t.Fatalf("tokyo reverse-geocode expected 200, got %d: %s", rrTokyo.Code, rrTokyo.Body.String())
	}
	var hits []map[string]any
	if err := json.Unmarshal(rrTokyo.Body.Bytes(), &hits); err != nil || len(hits) != 1 || hits[0]["country"] != "Japan" || hits[0]["state"] != "Tokyo" {
		t.Fatalf("unexpected tokyo reverse-geocode response: %s (err=%v)", rrTokyo.Body.String(), err)
	}

	for _, badQuery := range []string{
		"",
		"lat=35",
		"lon=139",
		"lat=abc&lon=139",
		"lat=35&lon=xyz",
		"lat=90.1&lon=0",
		"lat=-90.1&lon=0",
		"lat=0&lon=180.1",
		"lat=0&lon=-180.1",
		"lat=NaN&lon=0",
		"lat=0&lon=NaN",
		"lat=Inf&lon=0",
		"lat=-Inf&lon=0",
		"lat=0&lon=Inf",
		"lat=1e999&lon=0",
	} {
		rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/map/reverse-geocode?"+badQuery, "", nil, auth)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("reverse-geocode?%s: expected 400, got %d", badQuery, rr.Code)
		}
	}
}
