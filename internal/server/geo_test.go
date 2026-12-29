package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/geo"
)

func testGeoResolver() geo.Resolver {
	return geo.NewIndexFromPlaces([]geo.Place{
		{Name: "Shanghai", Admin1: "Shanghai", Country: "China", Lat: 31.2222, Lon: 121.4581, Population: 22315474},
		{Name: "Hangzhou", Admin1: "Zhejiang", Country: "China", Lat: 30.2936, Lon: 120.1614, Population: 6241971},
		{Name: "Paris", Admin1: "Ile-de-France", Country: "France", Lat: 48.8534, Lon: 2.3488, Population: 2138551},
	})
}

func TestConfigReverseGeocodingDefaultAndDisable(t *testing.T) {
	tmp := t.TempDir()
	// Legacy config omitting reverse_geocoding defaults to enabled=true.
	legacyPath := filepath.Join(tmp, "legacy.json")
	if err := os.WriteFile(legacyPath, []byte(`{"listen":":2283"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(legacyPath, false)
	if err != nil {
		t.Fatalf("load legacy config: %v", err)
	}
	if !cfg.ReverseGeocodingEnabled() {
		t.Fatal("legacy config without reverse_geocoding must default to enabled")
	}

	// Explicit false disables reverse geocoding cleanly.
	offPath := filepath.Join(tmp, "off.json")
	if err := os.WriteFile(offPath, []byte(`{"reverse_geocoding":{"enabled":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	offCfg, err := config.Load(offPath, false)
	if err != nil {
		t.Fatalf("load off config: %v", err)
	}
	if offCfg.ReverseGeocodingEnabled() {
		t.Fatal("explicit reverse_geocoding.enabled=false must disable it")
	}
	offCfg.DataDir = filepath.Join(tmp, "off-data")
	offCfg.StorageDir = filepath.Join(tmp, "off-library")
	if err := os.MkdirAll(offCfg.StorageDir, 0o755); err != nil {
		t.Fatal(err)
	}

	store, err := db.Open(offCfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	srv, err := New(offCfg, store, Options{LogsDir: offCfg.LogsDir(), GeoResolver: testGeoResolver()})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	seedAdmin(t, store, "off@example.com", "Pass1234!")
	tok := loginUser(t, srv, "off@example.com", "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/map/reverse-geocode?lat=31.23&lon=121.47", "", nil, auth); rr.Code != http.StatusOK || rr.Body.String() != "[]\n" {
		t.Fatalf("disabled reverse-geocode expected [], got %d %q", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/search/places?name=shan", "", nil, auth); rr.Code != http.StatusOK || rr.Body.String() != "[]\n" {
		t.Fatalf("disabled places expected [], got %d %q", rr.Code, rr.Body.String())
	}
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/admin/geocode/backfill", "", nil, auth); rr.Code != http.StatusBadRequest {
		t.Fatalf("disabled backfill expected 400, got %d %s", rr.Code, rr.Body.String())
	}
	feat := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/server/features", "", nil, nil))
	if feat["reverseGeocoding"] != false {
		t.Fatalf("expected reverseGeocoding=false in features, got %v", feat["reverseGeocoding"])
	}
}

func TestGeoDiscoveryBackfillIsolationAndSync(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Listen = ":0"
	cfg.DataDir = filepath.Join(tmp, "data")
	cfg.StorageDir = filepath.Join(tmp, "library")
	cfg.Map.Enabled = true
	if err := os.MkdirAll(cfg.StorageDir, 0o755); err != nil {
		t.Fatal(err)
	}

	store, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	srv, err := New(cfg, store, Options{LogsDir: cfg.LogsDir(), GeoResolver: testGeoResolver()})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	user := seedAdmin(t, store, "geo-full@example.com", "Pass1234!")
	pinHash, err := HashPassword("123456")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SetUserPinCode(context.Background(), user.ID, pinHash); err != nil {
		t.Fatal(err)
	}
	tok := loginUser(t, srv, user.Email, "Pass1234!")
	auth := map[string]string{"Authorization": "Bearer " + tok}

	// Create an API key with all permissions to confirm /api/admin/geocode/backfill rejects x-api-key.
	keyRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/api-keys", "", map[string]any{
		"name":        "all-key",
		"permissions": []string{"all"},
	}, auth)
	keySecret := decodeMap(t, keyRR)["secret"].(string)
	if rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/admin/geocode/backfill", "", nil, map[string]string{"x-api-key": keySecret}); rr.Code != http.StatusForbidden && rr.Code != http.StatusUnauthorized {
		t.Fatalf("backfill must reject x-api-key, got %d %s", rr.Code, rr.Body.String())
	}

	insertGeoAsset := func(name, taken, visibility string, lat, lon *float64) string {
		t.Helper()
		a, _, err := store.CreateAsset(context.Background(), db.Asset{
			OwnerID:          user.ID,
			Type:             "IMAGE",
			OriginalPath:     "2026/12/" + name,
			OriginalFileName: name,
			Checksum:         []byte("sum-" + name),
			FileCreatedAt:    taken,
			FileModifiedAt:   taken,
			LocalDateTime:    taken,
			Visibility:       visibility,
		}, db.AssetExif{
			Latitude:  lat,
			Longitude: lon,
		})
		if err != nil {
			t.Fatalf("create asset %s: %v", name, err)
		}
		return a.ID
	}
	f := func(v float64) *float64 { return &v }

	shID := insertGeoAsset("sh.jpg", "2026-12-01T10:00:00Z", "timeline", f(31.2304), f(121.4737))
	hzID := insertGeoAsset("hz.jpg", "2026-12-02T10:00:00Z", "timeline", f(30.2936), f(120.1614))
	sh2ID := insertGeoAsset("sh2.jpg", "2026-12-03T10:00:00Z", "timeline", f(31.2222), f(121.4581))
	noGPSID := insertGeoAsset("nogps.jpg", "2026-12-04T10:00:00Z", "timeline", nil, nil)
	lockedParisID := insertGeoAsset("locked-paris.jpg", "2026-12-05T10:00:00Z", "locked", f(48.8566), f(2.3522))
	_ = insertGeoAsset("ocean.jpg", "2026-12-06T10:00:00Z", "timeline", f(-30.0), f(-140.0))

	// Check pending count before backfill (Shanghai x2, Hangzhou x1, Locked Paris x1, Ocean x1 = 5).
	stBefore := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/admin/status", "", nil, auth))
	rgBefore := stBefore["reverseGeocoding"].(map[string]any)
	if rgBefore["enabled"] != true || int(rgBefore["pendingCount"].(float64)) != 5 {
		t.Fatalf("unexpected pre-backfill reverseGeocoding status: %+v", rgBefore)
	}

	// Trigger backfill and wait for completion.
	bfRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/admin/geocode/backfill", "", nil, auth)
	if bfRR.Code != http.StatusAccepted && bfRR.Code != http.StatusOK {
		t.Fatalf("backfill trigger failed: %d %s", bfRR.Code, bfRR.Body.String())
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/admin/status", "", nil, auth))
		if !st["reverseGeocoding"].(map[string]any)["running"].(bool) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Verify upsertExifConn preserves existing non-empty place names when new EXIF lacks them.
	if err := store.UpdateAssetMedia(context.Background(), shID, nil, nil, "t/sh.jpg", "p/sh.jpg", db.AssetExif{Make: "Sony"}); err != nil {
		t.Fatalf("UpdateAssetMedia failed: %v", err)
	}
	shInfo := decodeMap(t, doJSON(t, srv.Handler(), http.MethodGet, "/api/assets/"+shID, "", nil, auth))
	shExif := shInfo["exifInfo"].(map[string]any)
	if shExif["city"] != "Shanghai" || shExif["state"] != "Shanghai" || shExif["country"] != "China" || shExif["make"] != "Sony" {
		t.Fatalf("expected preserved geo + updated make, got %+v", shExif)
	}

	// GET /api/map/markers includes real city/state/country and excludes locked Paris.
	markersRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/map/markers", "", nil, auth)
	var markers []map[string]any
	if err := json.Unmarshal(markersRR.Body.Bytes(), &markers); err != nil {
		t.Fatal(err)
	}
	for _, m := range markers {
		if m["id"] == lockedParisID {
			t.Fatal("locked asset leaked in map markers")
		}
		if m["id"] == sh2ID && m["city"] != "Shanghai" {
			t.Fatalf("expected Shanghai on map marker, got %+v", m)
		}
	}

	// GET /api/timeline/bucket includes city & country arrays.
	tbRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/timeline/bucket?timeBucket=2026-12-01", "", nil, auth)
	tb := decodeMap(t, tbRR)
	tbIDs := tb["id"].([]any)
	tbCities := tb["city"].([]any)
	tbCountries := tb["country"].([]any)
	if len(tbIDs) != len(tbCities) || len(tbIDs) != len(tbCountries) {
		t.Fatalf("timeline bucket geo array length mismatch: %+v", tb)
	}
	foundSH := false
	for i, id := range tbIDs {
		if id == sh2ID && tbCities[i] == "Shanghai" && tbCountries[i] == "China" {
			foundSH = true
		}
		if id == noGPSID && (tbCities[i] != nil || tbCountries[i] != nil) {
			t.Fatalf("expected null city/country for no-GPS asset")
		}
	}
	if !foundSH {
		t.Fatalf("missing Shanghai in timeline bucket: %+v", tb)
	}

	// GET /api/search/cities excludes locked Paris and picks newest asset per city.
	var cities []map[string]any
	citiesRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/search/cities", "", nil, auth)
	if err := json.Unmarshal(citiesRR.Body.Bytes(), &cities); err != nil || len(cities) != 2 {
		t.Fatalf("expected 2 cities (excluding locked Paris), got %d %s (err=%v)", len(cities), citiesRR.Body.String(), err)
	}
	if cities[0]["id"] != sh2ID || cities[1]["id"] != hzID {
		t.Fatalf("expected newest covers [sh2, hz], got [%v, %v]", cities[0]["id"], cities[1]["id"])
	}

	// GET /api/search/places validates required name and omits empty admin2name (never null).
	if rr := doJSON(t, srv.Handler(), http.MethodGet, "/api/search/places", "", nil, auth); rr.Code != http.StatusBadRequest {
		t.Fatalf("missing name expected 400, got %d", rr.Code)
	}
	placesRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/search/places?name=shan", "", nil, auth)
	var places []map[string]any
	if err := json.Unmarshal(placesRR.Body.Bytes(), &places); err != nil || len(places) != 1 || places[0]["name"] != "Shanghai" {
		t.Fatalf("unexpected places result: %d %s", placesRR.Code, placesRR.Body.String())
	}
	if _, hasAdmin2 := places[0]["admin2name"]; hasAdmin2 {
		t.Fatalf("empty admin2name must be omitted, got %+v", places[0])
	}

	// GET /api/search/explore groups by exifInfo.city ordered by count DESC (Shanghai 2, Hangzhou 1).
	var explore []map[string]any
	expRR := doJSON(t, srv.Handler(), http.MethodGet, "/api/search/explore", "", nil, auth)
	if err := json.Unmarshal(expRR.Body.Bytes(), &explore); err != nil || len(explore) != 1 || explore[0]["fieldName"] != "exifInfo.city" {
		t.Fatalf("unexpected explore response: %d %s", expRR.Code, expRR.Body.String())
	}
	expItems := explore[0]["items"].([]any)
	if len(expItems) != 2 || expItems[0].(map[string]any)["value"] != "Shanghai" || expItems[1].(map[string]any)["value"] != "Hangzhou" {
		t.Fatalf("unexpected explore items: %+v", expItems)
	}

	// GET /api/search/suggestions cascades country -> state -> city and excludes locked Paris.
	readSug := func(path string) []string {
		t.Helper()
		rr := doJSON(t, srv.Handler(), http.MethodGet, path, "", nil, auth)
		var out []string
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return out
	}
	if got := readSug("/api/search/suggestions?type=country"); !reflect.DeepEqual(got, []string{"China"}) {
		t.Fatalf("country suggestions mismatch: %v", got)
	}
	if got := readSug("/api/search/suggestions?type=state&country=China"); !reflect.DeepEqual(got, []string{"Shanghai", "Zhejiang"}) {
		t.Fatalf("state suggestions mismatch: %v", got)
	}
	if got := readSug("/api/search/suggestions?type=city&country=China&state=Zhejiang"); !reflect.DeepEqual(got, []string{"Hangzhou"}) {
		t.Fatalf("city suggestions mismatch: %v", got)
	}

	// POST /api/search/metadata + statistics support top-level and filter.city|state|country (incl. null / in / notIn).
	countRes := func(body map[string]any) int {
		t.Helper()
		rr := doJSON(t, srv.Handler(), http.MethodPost, "/api/search/statistics", "", body, auth)
		if rr.Code != http.StatusOK {
			t.Fatalf("search/statistics failed: %d %s", rr.Code, rr.Body.String())
		}
		return int(decodeMap(t, rr)["total"].(float64))
	}
	if got := countRes(map[string]any{"city": "shanghai"}); got != 2 {
		t.Fatalf("top-level city=shanghai expected 2, got %d", got)
	}
	if got := countRes(map[string]any{"filter": map[string]any{"city": map[string]any{"in": []string{"Shanghai", "Hangzhou"}}}}); got != 3 {
		t.Fatalf("filter.city.in expected 3, got %d", got)
	}
	if got := countRes(map[string]any{"filter": map[string]any{"city": map[string]any{"eq": nil}}}); got != 2 {
		// noGPS + ocean have empty city; locked Paris must stay excluded.
		t.Fatalf("filter.city.eq=null expected 2, got %d", got)
	}
	if got := countRes(map[string]any{"filter": map[string]any{"country": map[string]any{"eq": "France"}}}); got != 0 {
		t.Fatalf("un-elevated search must exclude locked Paris, got %d", got)
	}

	// Sync v2 AssetExifsV1 emits populated city/state/country after backfill.
	syncRR := doJSON(t, srv.Handler(), http.MethodPost, "/api/sync/stream", "", map[string]any{
		"reset": true,
		"types": []string{"AssetsV2", "AssetExifsV1"},
	}, auth)
	if syncRR.Code != http.StatusOK {
		t.Fatalf("sync stream failed: %d %s", syncRR.Code, syncRR.Body.String())
	}
	events := parseJSONLStream(t, syncRR.Body.Bytes())
	foundExif := false
	for _, ev := range events {
		if ev.Type == "AssetExifV1" && ev.Data["assetId"] == sh2ID {
			if ev.Data["city"] == "Shanghai" && ev.Data["state"] == "Shanghai" && ev.Data["country"] == "China" {
				foundExif = true
			}
		}
	}
	if !foundExif {
		t.Fatalf("expected backfilled Shanghai in Sync AssetExifV1 stream")
	}
}
