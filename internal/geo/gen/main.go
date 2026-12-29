//go:build ignore

// Command gen converts GeoNames cities5000.zip, admin1CodesASCII.txt, and countryInfo.txt
// into the compact gzip-compressed TSV embedded by package geo.
//
// Usage:
//
//	go run ./internal/geo/gen -dir <path-to-geonames-dumps> -out ./internal/geo/places.tsv.gz
package main

import (
	"archive/zip"
	"bufio"
	"compress/gzip"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type entry struct {
	name    string
	admin1  string
	country string
	lat     float64
	lon     float64
	pop     int64
}

func main() {
	dir := flag.String("dir", "", "directory containing cities5000.zip, admin1CodesASCII.txt, countryInfo.txt")
	out := flag.String("out", "internal/geo/places.tsv.gz", "output gzipped TSV path")
	flag.Parse()

	if *dir == "" {
		fmt.Fprintln(os.Stderr, "-dir is required")
		os.Exit(1)
	}

	countries, err := loadCountries(filepath.Join(*dir, "countryInfo.txt"))
	if err != nil {
		fatal(err)
	}
	admin1, err := loadAdmin1(filepath.Join(*dir, "admin1CodesASCII.txt"))
	if err != nil {
		fatal(err)
	}
	entries, err := loadCities(filepath.Join(*dir, "cities5000.zip"), countries, admin1)
	if err != nil {
		fatal(err)
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].pop != entries[j].pop {
			return entries[i].pop > entries[j].pop
		}
		if entries[i].name != entries[j].name {
			return entries[i].name < entries[j].name
		}
		if entries[i].country != entries[j].country {
			return entries[i].country < entries[j].country
		}
		return entries[i].admin1 < entries[j].admin1
	})

	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		fatal(err)
	}
	f, err := os.Create(*out)
	if err != nil {
		fatal(err)
	}
	defer f.Close()

	gz, err := gzip.NewWriterLevel(f, gzip.BestCompression)
	if err != nil {
		fatal(err)
	}
	bw := bufio.NewWriter(gz)
	for _, e := range entries {
		if _, err := fmt.Fprintf(bw, "%s\t%s\t%s\t%.4f\t%.4f\t%d\n",
			cleanTab(e.name), cleanTab(e.admin1), cleanTab(e.country), e.lat, e.lon, e.pop); err != nil {
			fatal(err)
		}
	}
	if err := bw.Flush(); err != nil {
		fatal(err)
	}
	if err := gz.Close(); err != nil {
		fatal(err)
	}
	if err := f.Close(); err != nil {
		fatal(err)
	}
	fi, err := os.Stat(*out)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("wrote %d places to %s (%.2f MB)\n", len(entries), *out, float64(fi.Size())/(1024*1024))
}

func cleanTab(s string) string {
	s = strings.TrimSpace(s)
	return strings.NewReplacer("\t", " ", "\n", " ", "\r", " ").Replace(s)
}

func loadCountries(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := make(map[string]string, 260)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) < 5 {
			continue
		}
		iso := strings.TrimSpace(cols[0])
		name := strings.TrimSpace(cols[4])
		if iso != "" && name != "" {
			out[iso] = name
		}
	}
	return out, sc.Err()
}

func loadAdmin1(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := make(map[string]string, 4000)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		cols := strings.Split(sc.Text(), "\t")
		if len(cols) < 2 {
			continue
		}
		code := strings.TrimSpace(cols[0])
		name := strings.TrimSpace(cols[1])
		if name == "" && len(cols) >= 3 {
			name = strings.TrimSpace(cols[2])
		}
		if code != "" && name != "" {
			out[code] = name
		}
	}
	return out, sc.Err()
}

func loadCities(zipPath string, countries, admin1 map[string]string) ([]entry, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()

	var rc io.ReadCloser
	for _, zf := range zr.File {
		if strings.EqualFold(filepath.Base(zf.Name), "cities5000.txt") {
			rc, err = zf.Open()
			if err != nil {
				return nil, err
			}
			break
		}
	}
	if rc == nil {
		return nil, fmt.Errorf("cities5000.txt not found in %s", zipPath)
	}
	defer rc.Close()

	out := make([]entry, 0, 65000)
	sc := bufio.NewScanner(rc)
	sc.Buffer(make([]byte, 0, 64<<10), 2<<20)
	for sc.Scan() {
		cols := strings.Split(sc.Text(), "\t")
		if len(cols) < 15 {
			continue
		}
		name := strings.TrimSpace(cols[1])
		if name == "" {
			name = strings.TrimSpace(cols[2])
		}
		if name == "" {
			continue
		}
		lat, err := strconv.ParseFloat(cols[4], 64)
		if err != nil {
			continue
		}
		lon, err := strconv.ParseFloat(cols[5], 64)
		if err != nil {
			continue
		}
		cc := strings.TrimSpace(cols[8])
		a1Code := strings.TrimSpace(cols[10])
		pop, _ := strconv.ParseInt(strings.TrimSpace(cols[14]), 10, 64)

		country := countries[cc]
		var state string
		if cc != "" && a1Code != "" {
			state = admin1[cc+"."+a1Code]
		}
		out = append(out, entry{
			name:    name,
			admin1:  state,
			country: country,
			lat:     lat,
			lon:     lon,
			pop:     pop,
		})
	}
	return out, sc.Err()
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
