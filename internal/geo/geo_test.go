package geo

import (
	"math"
	"reflect"
	"runtime"
	"testing"
)

func TestIsValidCoord(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	if IsValidCoord(nil, f(10)) {
		t.Fatal("nil lat must be invalid")
	}
	if IsValidCoord(f(0), f(0)) {
		t.Fatal("(0,0) sentinel must be invalid")
	}
	if IsValidCoord(f(91), f(0)) {
		t.Fatal("out-of-range lat must be invalid")
	}
	if !IsValidCoord(f(31.2304), f(121.4737)) {
		t.Fatal("Shanghai coords must be valid")
	}
}

func TestIndexReverseGeocodeAndSearch(t *testing.T) {
	idx := NewIndexFromPlaces([]Place{
		{Name: "Shanghai", Admin1: "Shanghai", Country: "China", Lat: 31.2222, Lon: 121.4581, Population: 22315474},
		{Name: "New Shanghai Town", Admin1: "Test", Country: "Testland", Lat: 31.5000, Lon: 121.5000, Population: 10000},
		{Name: "Antimeridian East", Admin1: "East", Country: "Testland", Lat: 0.1, Lon: 179.95, Population: 5000},
	})

	// Nearest city hit.
	res, ok := idx.ReverseGeocode(31.2304, 121.4737)
	if !ok || res.City != "Shanghai" || res.Country != "China" {
		t.Fatalf("unexpected hit: ok=%v res=%+v", ok, res)
	}
	// Antimeridian wrap hit.
	res, ok = idx.ReverseGeocode(0.1, -179.95)
	if !ok || res.City != "Antimeridian East" {
		t.Fatalf("expected antimeridian wrap hit, got ok=%v res=%+v", ok, res)
	}
	// Ocean far outside 100 km guard.
	if res, ok := idx.ReverseGeocode(0.1, -120.0); ok {
		t.Fatalf("expected ocean miss, got %+v", res)
	}
	// (0,0) sentinel rejected.
	if res, ok := idx.ReverseGeocode(0, 0); ok {
		t.Fatalf("expected (0,0) miss, got %+v", res)
	}
	// Prefix-first search.
	hits := idx.SearchPlaces("shang", 10)
	if len(hits) != 2 || hits[0].Name != "Shanghai" || hits[1].Name != "New Shanghai Town" {
		t.Fatalf("unexpected search hits: %+v", hits)
	}
}

func TestEmbeddedDataset(t *testing.T) {
	idx, err := Default()
	if err != nil {
		t.Fatalf("load embedded dataset: %v", err)
	}
	if len(idx.places) < 50000 {
		t.Fatalf("expected >= 50000 places, got %d", len(idx.places))
	}
	cases := []struct {
		label   string
		lat     float64
		lon     float64
		country string
	}{
		{"Shanghai", 31.2304, 121.4737, "China"},
		{"Tokyo", 35.6762, 139.6503, "Japan"},
		{"Paris", 48.8566, 2.3522, "France"},
		{"New York", 40.7128, -74.0060, "United States"},
	}
	for _, tc := range cases {
		res, ok := idx.ReverseGeocode(tc.lat, tc.lon)
		if !ok || res.City == "" || res.Country != tc.country {
			t.Fatalf("%s: got ok=%v res=%+v", tc.label, ok, res)
		}
	}
	if _, ok := idx.ReverseGeocode(-30.0, -140.0); ok {
		t.Fatal("South Pacific ocean coordinate should not match any city")
	}
	places := idx.SearchPlaces("shanghai", 5)
	if len(places) == 0 || places[0].Name != "Shanghai" {
		t.Fatalf("expected Shanghai first, got %+v", places)
	}
}

func TestReverseGeocodeHighLatAntimeridianAndPolar(t *testing.T) {
	idx := NewIndexFromPlaces([]Place{
		// Tromsø-like high latitude (~69.65°N): lon=18.96 vs query lon=21.2 -> dLon=-3 buckets, ~86 km.
		{Name: "Tromso", Admin1: "Troms", Country: "Norway", Lat: 69.6492, Lon: 18.9553, Population: 77000},
		// High-latitude across antimeridian (~75°N): lon=-177.8 vs query lon=179.2 -> 3° across ±180°, ~86 km.
		{Name: "Arctic West", Admin1: "West", Country: "Testland", Lat: 75.0, Lon: -177.8, Population: 500},
		// Near North Pole: opposite longitudes are close across the pole (~89 km).
		{Name: "Polar Station", Admin1: "North", Country: "Testland", Lat: 89.6, Lon: 179.0, Population: 100},
	})

	// High latitude dLon = -3 bucket span (bucket 18 vs bucket 21).
	res, ok := idx.ReverseGeocode(69.65, 21.15)
	if !ok || res.City != "Tromso" {
		t.Fatalf("expected Tromso hit across dLon=-3, got ok=%v res=%+v", ok, res)
	}

	// High latitude antimeridian wrap (bucket 179 -> -178).
	res, ok = idx.ReverseGeocode(75.0, 179.2)
	if !ok || res.City != "Arctic West" {
		t.Fatalf("expected Arctic West antimeridian hit, got ok=%v res=%+v", ok, res)
	}

	// Near North Pole across opposite meridians.
	res, ok = idx.ReverseGeocode(89.6, 0.0)
	if !ok || res.City != "Polar Station" {
		t.Fatalf("expected Polar Station hit across North Pole, got ok=%v res=%+v", ok, res)
	}

	// Confirm Tromsø in the real embedded GeoNames dataset is also reachable from dLon=+3 buckets.
	emb, err := Default()
	if err != nil {
		t.Fatalf("load embedded dataset: %v", err)
	}
	res, ok = emb.ReverseGeocode(69.65, 21.15)
	if !ok || res.City == "" || res.Country != "Norway" {
		t.Fatalf("embedded high-lat Tromso check failed: ok=%v res=%+v", ok, res)
	}
}

func TestReverseGeocodeMatchesBruteForce(t *testing.T) {
	idx, err := Default()
	if err != nil {
		t.Fatalf("load embedded dataset: %v", err)
	}
	probes := [][2]float64{
		{69.65, 21.15},    // high latitude Tromsø neighborhood (dLon=-3)
		{70.0, 179.5},     // high latitude near antimeridian
		{70.0, -179.5},    // high latitude other side of antimeridian
		{78.22, 15.63},    // Svalbard
		{89.5, 0.0},       // near North Pole
		{-89.5, 120.0},    // near South Pole
		{0.05, 179.9},     // equator antimeridian
		{0.05, -179.9},    // equator antimeridian opposite
		{31.23, 121.47},   // Shanghai
		{-33.86, 151.21},  // Sydney
		{-64.77, -64.05},  // Antarctic Peninsula
		{64.15, -21.94},   // Reykjavik
		{64.84, -147.72},  // Fairbanks
		{55.75, 37.62},    // Moscow
	}
	for _, q := range probes {
		got, gotOK := idx.ReverseGeocode(q[0], q[1])

		wantDist := MaxReverseGeocodeKM + 1
		wantIdx := -1
		for i := range idx.places {
			p := idx.places[i]
			d := haversineKM(q[0], q[1], p.lat, p.lon)
			if d <= MaxReverseGeocodeKM && (wantIdx < 0 || d < wantDist) {
				wantDist = d
				wantIdx = i
			}
		}
		if gotOK != (wantIdx >= 0) {
			t.Fatalf("probe (%v,%v): gotOK=%v wantOK=%v got=%+v", q[0], q[1], gotOK, wantIdx >= 0, got)
		}
		if gotOK {
			wantName := idx.nameAt(wantIdx)
			if got.City != wantName {
				// Allow exact distance tie between two distinct cities.
				var gotDist float64
				found := false
				for i := range idx.places {
					if idx.nameAt(i) == got.City && idx.admin1At(idx.places[i].admin1ID) == got.State && idx.countryAt(idx.places[i].countryID) == got.Country {
						gotDist = haversineKM(q[0], q[1], idx.places[i].lat, idx.places[i].lon)
						found = true
						break
					}
				}
				if !found || math.Abs(gotDist-wantDist) > 1e-9 {
					t.Fatalf("probe (%v,%v): got %q (%.6f km) want %q (%.6f km)", q[0], q[1], got.City, gotDist, wantName, wantDist)
				}
			}
		}
	}
}

func TestIndexCompactLayoutAndMemory(t *testing.T) {
	rt := reflect.TypeOf(Index{})
	if rt.NumField() != 11 {
		t.Fatalf("expected 11 flat slice fields on Index, got %d", rt.NumField())
	}
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if f.Type.Kind() != reflect.Slice {
			t.Fatalf("field %s must be a slice, got %s", f.Name, f.Type.Kind())
		}
		if f.Type.Elem().Kind() == reflect.String || f.Type.Elem().Kind() == reflect.Ptr || f.Type.Elem().Kind() == reflect.Slice {
			t.Fatalf("field %s must be pointer-free, got %s", f.Name, f.Type)
		}
	}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	idx, err := LoadTSVGZ(embeddedPlacesGZ)
	if err != nil {
		t.Fatalf("LoadTSVGZ: %v", err)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	retainedBytes := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	rawBytes := int64(len(idx.places)*int(unsafeSizePlaceRecord())) +
		int64(len(idx.nameBlob)+len(idx.lowerBlob)+len(idx.admin1Blob)+len(idx.countryBlob)) +
		int64((len(idx.nameOffs)+len(idx.lowerOffs)+len(idx.admin1Offs)+len(idx.countryOffs)+len(idx.bucketOffs)+len(idx.bucketItems))*4)
	t.Logf("places=%d rawCompact=%.2f MiB retainedHeapDelta=%.2f MiB admin1=%d country=%d",
		len(idx.places),
		float64(rawBytes)/(1024*1024),
		float64(retainedBytes)/(1024*1024),
		len(idx.admin1Offs)-1,
		len(idx.countryOffs)-1,
	)
	if len(idx.bucketOffs) != numBuckets+1 {
		t.Fatalf("unexpected bucketOffs length: %d", len(idx.bucketOffs))
	}
	if len(idx.bucketItems) != len(idx.places) {
		t.Fatalf("unexpected bucketItems length: %d vs places %d", len(idx.bucketItems), len(idx.places))
	}
	if rawBytes > 5*1024*1024 {
		t.Fatalf("compact index raw bytes unexpectedly large: %.2f MiB", float64(rawBytes)/(1024*1024))
	}
	runtime.KeepAlive(idx)
}

func unsafeSizePlaceRecord() uintptr {
	return reflect.TypeOf(placeRecord{}).Size()
}
