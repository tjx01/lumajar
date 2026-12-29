package geo

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
)

//go:embed places.tsv.gz
var embeddedPlacesGZ []byte

const (
	// MaxReverseGeocodeKM guards against ocean or polar coordinates matching distant cities.
	MaxReverseGeocodeKM = 100.0
	earthRadiusKM       = 6371.0
	degToRad            = math.Pi / 180.0
	numBuckets          = 180 * 360
)

// Place represents a single city/place entry in the offline index.
type Place struct {
	Name       string
	Admin1     string
	Country    string
	Lat        float64
	Lon        float64
	Population int64
}

// Result holds the resolved city/state/country names for a coordinate pair.
type Result struct {
	City    string
	State   string
	Country string
}

// Resolver resolves GPS coordinates to place names and searches places by name.
type Resolver interface {
	ReverseGeocode(lat, lon float64) (Result, bool)
	SearchPlaces(name string, limit int) []Place
}

// placeRecord is a compact, pointer-free place entry stored in flat slices.
type placeRecord struct {
	lat       float64
	lon       float64
	pop       uint32
	admin1ID  uint16
	countryID uint16
}

// Index stores places sorted by population descending with a pointer-free 1°×1° CSR grid lookup.
type Index struct {
	places      []placeRecord
	nameBlob    []byte
	nameOffs    []uint32
	lowerBlob   []byte
	lowerOffs   []uint32
	admin1Blob  []byte
	admin1Offs  []uint32
	countryBlob []byte
	countryOffs []uint32
	bucketOffs  []uint32
	bucketItems []uint32
}

var (
	defaultOnce sync.Once
	defaultIdx  *Index
	defaultErr  error
)

// Default returns the lazily loaded embedded GeoNames index.
func Default() (*Index, error) {
	defaultOnce.Do(func() {
		defaultIdx, defaultErr = LoadTSVGZ(embeddedPlacesGZ)
	})
	return defaultIdx, defaultErr
}

// LazyResolver defers decompressing the embedded dataset until the first query.
type LazyResolver struct{}

func (LazyResolver) ReverseGeocode(lat, lon float64) (Result, bool) {
	idx, err := Default()
	if err != nil || idx == nil {
		return Result{}, false
	}
	return idx.ReverseGeocode(lat, lon)
}

func (LazyResolver) SearchPlaces(name string, limit int) []Place {
	idx, err := Default()
	if err != nil || idx == nil {
		return nil
	}
	return idx.SearchPlaces(name, limit)
}

// IsValidCoord reports whether both pointers are non-nil, finite, within valid WGS84 bounds,
// and not the (0, 0) Null Island sentinel written by cameras with no GPS fix.
func IsValidCoord(lat, lon *float64) bool {
	if lat == nil || lon == nil {
		return false
	}
	return IsValidLatLon(*lat, *lon)
}

// IsValidLatLon reports whether (lat, lon) is finite, in range, and not (0, 0).
func IsValidLatLon(lat, lon float64) bool {
	if math.IsNaN(lat) || math.IsInf(lat, 0) || math.IsNaN(lon) || math.IsInf(lon, 0) {
		return false
	}
	if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return false
	}
	return !(lat == 0 && lon == 0)
}

type indexBuilder struct {
	places      []placeRecord
	nameBlob    []byte
	nameOffs    []uint32
	lowerBlob   []byte
	lowerOffs   []uint32
	admin1Blob  []byte
	admin1Offs  []uint32
	admin1Map   map[string]uint16
	countryBlob []byte
	countryOffs []uint32
	countryMap  map[string]uint16
}

func newIndexBuilder(placeCap int) *indexBuilder {
	nameOffs := make([]uint32, 1, placeCap+1)
	lowerOffs := make([]uint32, 1, placeCap+1)
	return &indexBuilder{
		places:      make([]placeRecord, 0, placeCap),
		nameBlob:    make([]byte, 0, placeCap*10),
		nameOffs:    nameOffs,
		lowerBlob:   make([]byte, 0, placeCap*10),
		lowerOffs:   lowerOffs,
		admin1Blob:  make([]byte, 0, 4096),
		admin1Offs:  make([]uint32, 1, 512),
		admin1Map:   make(map[string]uint16, 512),
		countryBlob: make([]byte, 0, 2048),
		countryOffs: make([]uint32, 1, 256),
		countryMap:  make(map[string]uint16, 256),
	}
}

func internBytes(blob *[]byte, offs *[]uint32, table map[string]uint16, s []byte) (uint16, error) {
	if id, ok := table[string(s)]; ok {
		return id, nil
	}
	if len(table) > math.MaxUint16 {
		return 0, fmt.Errorf("geo string table overflow: exceeded %d entries", math.MaxUint16+1)
	}
	id := uint16(len(table))
	*blob = append(*blob, s...)
	*offs = append(*offs, uint32(len(*blob)))
	table[string(s)] = id
	return id, nil
}

func appendLowerBytes(dst, src []byte) []byte {
	for _, b := range src {
		if b >= 0x80 {
			return append(dst, bytes.ToLower(src)...)
		}
	}
	for _, b := range src {
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		dst = append(dst, b)
	}
	return dst
}

func clampPop(pop int64) uint32 {
	if pop <= 0 {
		return 0
	}
	if pop > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(pop)
}

func (b *indexBuilder) add(name, admin1, country []byte, lat, lon float64, pop int64) error {
	a1, err := internBytes(&b.admin1Blob, &b.admin1Offs, b.admin1Map, admin1)
	if err != nil {
		return err
	}
	co, err := internBytes(&b.countryBlob, &b.countryOffs, b.countryMap, country)
	if err != nil {
		return err
	}
	b.nameBlob = append(b.nameBlob, name...)
	b.nameOffs = append(b.nameOffs, uint32(len(b.nameBlob)))
	b.lowerBlob = appendLowerBytes(b.lowerBlob, name)
	b.lowerOffs = append(b.lowerOffs, uint32(len(b.lowerBlob)))
	b.places = append(b.places, placeRecord{
		lat:       lat,
		lon:       lon,
		pop:       clampPop(pop),
		admin1ID:  a1,
		countryID: co,
	})
	return nil
}

func (b *indexBuilder) build() *Index {
	bucketOffs := make([]uint32, numBuckets+1)
	for i := range b.places {
		p := b.places[i]
		bucketOffs[bucketKey(latBucket(p.lat), lonBucket(p.lon))+1]++
	}
	for k := 1; k <= numBuckets; k++ {
		bucketOffs[k] += bucketOffs[k-1]
	}
	cursor := make([]uint32, numBuckets)
	copy(cursor, bucketOffs[:numBuckets])
	bucketItems := make([]uint32, len(b.places))
	for i := range b.places {
		p := b.places[i]
		k := bucketKey(latBucket(p.lat), lonBucket(p.lon))
		bucketItems[cursor[k]] = uint32(i)
		cursor[k]++
	}
	return &Index{
		places:      b.places,
		nameBlob:    b.nameBlob,
		nameOffs:    b.nameOffs,
		lowerBlob:   b.lowerBlob,
		lowerOffs:   b.lowerOffs,
		admin1Blob:  b.admin1Blob,
		admin1Offs:  b.admin1Offs,
		countryBlob: b.countryBlob,
		countryOffs: b.countryOffs,
		bucketOffs:  bucketOffs,
		bucketItems: bucketItems,
	}
}

func splitTab6(line []byte) ([6][]byte, bool) {
	var cols [6][]byte
	rest := line
	for i := 0; i < 5; i++ {
		idx := bytes.IndexByte(rest, '\t')
		if idx < 0 {
			return cols, false
		}
		cols[i] = rest[:idx]
		rest = rest[idx+1:]
	}
	if idx := bytes.IndexByte(rest, '\t'); idx >= 0 {
		cols[5] = rest[:idx]
	} else {
		cols[5] = rest
	}
	return cols, true
}

// LoadTSVGZ builds a compact Index directly from gzip-compressed TSV bytes
// (name\tadmin1\tcountry\tlat\tlon\tpop) without retaining raw TSV lines.
func LoadTSVGZ(data []byte) (*Index, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("open geo gzip: %w", err)
	}
	defer gz.Close()

	b := newIndexBuilder(71000)
	sc := bufio.NewScanner(gz)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		cols, ok := splitTab6(line)
		if !ok {
			continue
		}
		lat, err := strconv.ParseFloat(string(cols[3]), 64)
		if err != nil {
			continue
		}
		lon, err := strconv.ParseFloat(string(cols[4]), 64)
		if err != nil {
			continue
		}
		pop, _ := strconv.ParseInt(string(cols[5]), 10, 64)
		if err := b.add(cols[0], cols[1], cols[2], lat, lon, pop); err != nil {
			return nil, err
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan geo tsv: %w", err)
	}
	return b.build(), nil
}

// NewIndexFromPlaces builds an Index directly from a slice of places (useful for fast deterministic tests).
func NewIndexFromPlaces(places []Place) *Index {
	b := newIndexBuilder(len(places))
	for _, p := range places {
		if err := b.add([]byte(p.Name), []byte(p.Admin1), []byte(p.Country), p.Lat, p.Lon, p.Population); err != nil {
			panic(err)
		}
	}
	return b.build()
}

func (idx *Index) nameAt(i int) string {
	return string(idx.nameBlob[idx.nameOffs[i]:idx.nameOffs[i+1]])
}

func (idx *Index) lowerAt(i int) []byte {
	return idx.lowerBlob[idx.lowerOffs[i]:idx.lowerOffs[i+1]]
}

func (idx *Index) admin1At(id uint16) string {
	return string(idx.admin1Blob[idx.admin1Offs[id]:idx.admin1Offs[id+1]])
}

func (idx *Index) countryAt(id uint16) string {
	return string(idx.countryBlob[idx.countryOffs[id]:idx.countryOffs[id+1]])
}

func (idx *Index) placeAt(i int) Place {
	p := idx.places[i]
	return Place{
		Name:       idx.nameAt(i),
		Admin1:     idx.admin1At(p.admin1ID),
		Country:    idx.countryAt(p.countryID),
		Lat:        p.lat,
		Lon:        p.lon,
		Population: int64(p.pop),
	}
}

func latBucket(lat float64) int {
	b := int(math.Floor(lat))
	if b < -90 {
		return -90
	}
	if b > 89 {
		return 89
	}
	return b
}

func lonBucket(lon float64) int {
	b := int(math.Floor(lon))
	for b < -180 {
		b += 360
	}
	for b >= 180 {
		b -= 360
	}
	return b
}

func bucketKey(latB, lonB int) int {
	return (latB+90)*360 + (lonB + 180)
}

// ReverseGeocode returns the nearest place within MaxReverseGeocodeKM using exact spherical
// Haversine longitude bounds per latitude row (safe at high latitudes, antimeridian, and poles).
func (idx *Index) ReverseGeocode(lat, lon float64) (Result, bool) {
	if idx == nil || len(idx.places) == 0 || !IsValidLatLon(lat, lon) {
		return Result{}, false
	}
	deltaRad := MaxReverseGeocodeKM / earthRadiusKM
	deltaDeg := deltaRad / degToRad
	minLatB := latBucket(math.Max(-90, lat-deltaDeg))
	maxLatB := latBucket(math.Min(90, lat+deltaDeg))

	sinHalfDelta := math.Sin(deltaRad / 2)
	sinHalfDeltaSq := sinHalfDelta * sinHalfDelta
	cosLat := math.Cos(lat * degToRad)

	bestDist := MaxReverseGeocodeKM + 1
	bestIdx := -1
	for nbLat := minLatB; nbLat <= maxLatB; nbLat++ {
		latMin := float64(nbLat)
		latMax := float64(nbLat + 1)
		var minAbsDLat float64
		if lat < latMin {
			minAbsDLat = (latMin - lat) * degToRad
		} else if lat > latMax {
			minAbsDLat = (lat - latMax) * degToRad
		}
		sinHalfDLat := math.Sin(minAbsDLat / 2)
		num := sinHalfDeltaSq - sinHalfDLat*sinHalfDLat
		if num < 0 {
			continue
		}
		// Each 1° bucket lies wholly in [-90,0] or [0,90], so cos attains its minimum at an endpoint.
		minCosP := math.Min(math.Cos(latMin*degToRad), math.Cos(latMax*degToRad))
		denom := cosLat * minCosP

		rowStart, rowEnd := -180, 179
		if denom > 0 && num < denom {
			maxDLonDeg := (2*math.Asin(math.Sqrt(num/denom)))/degToRad + 1e-9
			if maxDLonDeg < 180 {
				s := int(math.Floor(lon - maxDLonDeg))
				e := int(math.Floor(lon + maxDLonDeg))
				if e-s < 359 {
					rowStart, rowEnd = s, e
				}
			}
		}

		for rawLon := rowStart; rawLon <= rowEnd; rawLon++ {
			nbLon := rawLon
			if nbLon < -180 {
				nbLon += 360
			} else if nbLon >= 180 {
				nbLon -= 360
			}
			k := bucketKey(nbLat, nbLon)
			for _, pi := range idx.bucketItems[idx.bucketOffs[k]:idx.bucketOffs[k+1]] {
				p := idx.places[pi]
				d := haversineKM(lat, lon, p.lat, p.lon)
				if d <= MaxReverseGeocodeKM && (bestIdx < 0 || d < bestDist) {
					bestDist = d
					bestIdx = int(pi)
				}
			}
		}
	}
	if bestIdx < 0 {
		return Result{}, false
	}
	p := idx.places[bestIdx]
	return Result{
		City:    idx.nameAt(bestIdx),
		State:   idx.admin1At(p.admin1ID),
		Country: idx.countryAt(p.countryID),
	}, true
}

// SearchPlaces performs a case-insensitive prefix-first, substring-second match over place names,
// returning up to limit entries (preserving population order within each tier).
func (idx *Index) SearchPlaces(query string, limit int) []Place {
	if idx == nil || len(idx.places) == 0 || limit <= 0 {
		return nil
	}
	q := []byte(strings.ToLower(strings.TrimSpace(query)))
	if len(q) == 0 {
		return nil
	}
	prefixes := make([]Place, 0, limit)
	contains := make([]Place, 0, limit)
	for i := range idx.places {
		name := idx.lowerAt(i)
		if bytes.HasPrefix(name, q) {
			prefixes = append(prefixes, idx.placeAt(i))
			if len(prefixes) >= limit {
				break
			}
		} else if len(contains) < limit && bytes.Contains(name, q) {
			contains = append(contains, idx.placeAt(i))
		}
	}
	if len(prefixes) >= limit {
		return prefixes[:limit]
	}
	need := limit - len(prefixes)
	if need > len(contains) {
		need = len(contains)
	}
	return append(prefixes, contains[:need]...)
}

func haversineKM(lat1, lon1, lat2, lon2 float64) float64 {
	dLat := (lat2 - lat1) * degToRad
	dLon := (lon2 - lon1) * degToRad
	sLat := math.Sin(dLat / 2)
	sLon := math.Sin(dLon / 2)
	a := sLat*sLat + math.Cos(lat1*degToRad)*math.Cos(lat2*degToRad)*sLon*sLon
	if a > 1 {
		a = 1
	}
	return 2 * earthRadiusKM * math.Asin(math.Sqrt(a))
}
