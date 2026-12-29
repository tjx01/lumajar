package server

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/geo"
)

func resolveGeoOption(cfg config.Config, injected geo.Resolver) geo.Resolver {
	if !cfg.ReverseGeocodingEnabled() {
		return nil
	}
	if injected != nil {
		return injected
	}
	return geo.LazyResolver{}
}

type mapMarkerDTO struct {
	City    *string `json:"city"`
	Country *string `json:"country"`
	ID      string  `json:"id"`
	Lat     float64 `json:"lat"`
	Lon     float64 `json:"lon"`
	State   *string `json:"state"`
}

func parseBoundedFloat(raw string, min, max float64) (float64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < min || v > max {
		return 0, false
	}
	return v, true
}

func parseMapDateQuery(raw string, endOfDay bool) (*time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, true
	}
	norm, err := parseSearchDate(s, endOfDay)
	if err != nil {
		return nil, false
	}
	t, err := time.Parse(time.RFC3339Nano, norm)
	if err != nil {
		return nil, false
	}
	utc := t.UTC()
	return &utc, true
}

func (s *Server) handleGetMapMarkers(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	q := r.URL.Query()

	filter := db.MapMarkerFilter{
		OwnerID: info.User.ID,
	}
	if isArchived, ok := parseOptionalBool(q.Get("isArchived")); !ok {
		writeError(w, http.StatusBadRequest, "Invalid isArchived value")
		return
	} else if isArchived != nil {
		filter.IsArchived = *isArchived
	}
	if isFav, ok := parseOptionalBool(q.Get("isFavorite")); !ok {
		writeError(w, http.StatusBadRequest, "Invalid isFavorite value")
		return
	} else {
		filter.IsFavorite = isFav
	}
	if after, ok := parseMapDateQuery(q.Get("fileCreatedAfter"), false); !ok {
		writeError(w, http.StatusBadRequest, "Invalid fileCreatedAfter value")
		return
	} else {
		filter.FileCreatedAfter = after
	}
	if before, ok := parseMapDateQuery(q.Get("fileCreatedBefore"), true); !ok {
		writeError(w, http.StatusBadRequest, "Invalid fileCreatedBefore value")
		return
	} else {
		filter.FileCreatedBefore = before
	}

	markers, err := s.store.ListMapMarkers(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query map markers")
		return
	}
	out := make([]mapMarkerDTO, len(markers))
	for i, m := range markers {
		out[i] = mapMarkerDTO{
			City:    nullableString(m.City),
			Country: nullableString(m.Country),
			ID:      m.ID,
			Lat:     m.Lat,
			Lon:     m.Lon,
			State:   nullableString(m.State),
		}
	}
	writeJSON(w, http.StatusOK, out)
}

type reverseGeocodeItemDTO struct {
	City    *string `json:"city"`
	Country *string `json:"country"`
	State   *string `json:"state"`
}

func (s *Server) handleReverseGeocode(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	lat, ok := parseBoundedFloat(q.Get("lat"), -90, 90)
	if !ok {
		writeError(w, http.StatusBadRequest, "Invalid or missing lat parameter (must be between -90 and 90)")
		return
	}
	lon, ok := parseBoundedFloat(q.Get("lon"), -180, 180)
	if !ok {
		writeError(w, http.StatusBadRequest, "Invalid or missing lon parameter (must be between -180 and 180)")
		return
	}
	res, found := s.library.ReverseGeocode(lat, lon)
	if !found {
		writeJSON(w, http.StatusOK, []reverseGeocodeItemDTO{})
		return
	}
	writeJSON(w, http.StatusOK, []reverseGeocodeItemDTO{{
		City:    nullableString(res.City),
		Country: nullableString(res.Country),
		State:   nullableString(res.State),
	}})
}
