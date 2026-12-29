package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/tjx01/lumajar/internal/library"
)

const (
	defaultUnknownAPILimit = 100
	maxUnknownAPILimit     = 500
	maxUnknownAPILineBytes = 1 << 20 // 1 MiB safety cap per JSONL line
)

type ScanStatus struct {
	Running      bool    `json:"running"`
	StartedAt    *string `json:"startedAt"`
	FinishedAt   *string `json:"finishedAt"`
	ScannedFiles int     `json:"scannedFiles"`
	AddedAssets  int     `json:"addedAssets"`
	QueuedThumbs int     `json:"queuedThumbs"`
	LastError    string  `json:"lastError"`
}

func (s *Server) scanStatusSnapshot() ScanStatus {
	return s.tasks.getScanStatus()
}

func (s *Server) handleAdminStatus(w http.ResponseWriter, r *http.Request) {
	storage, err := readStorageStats(s.cfg.StorageDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to read storage stats")
		return
	}
	assets, err := s.store.GetAdminAssetCounts(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query asset stats")
		return
	}
	extLibs, err := s.library.ExternalLibraryStatuses(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to inspect external libraries")
		return
	}
	pendingGeocode, err := s.store.CountPendingGeocode(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query pending geocode count")
		return
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	now := s.now().UTC()
	uptime := int64(now.Sub(s.startedAt).Seconds())
	if uptime < 0 {
		uptime = 0
	}
	ver := strings.TrimPrefix(strings.TrimSpace(s.cfg.ServerVersion), "v")

	m := s.cfg.EffectiveMapConfig()
	mapStatus := map[string]any{
		"enabled": m.Enabled,
	}
	if m.Enabled {
		mapStatus["tileUrl"] = m.TileURL
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"version":       "v" + ver,
		"startedAt":     s.startedAt.Format(time.RFC3339Nano),
		"uptimeSeconds": uptime,
		"memory": map[string]uint64{
			"allocBytes": mem.Alloc,
			"sysBytes":   mem.Sys,
		},
		"storageDir":        s.cfg.StorageDir,
		"storage":           storage,
		"assets":            assets,
		"externalLibraries": extLibs,
		"map":               mapStatus,
		"reverseGeocoding": map[string]any{
			"enabled":      s.cfg.ReverseGeocodingEnabled(),
			"pendingCount": pendingGeocode,
			"running":      s.geocodeRunningSnapshot(),
		},
		"scan": s.scanStatusSnapshot(),
	})
}

func (s *Server) handleAdminUnknownAPI(w http.ResponseWriter, r *http.Request) {
	limit := defaultUnknownAPILimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			if n > maxUnknownAPILimit {
				n = maxUnknownAPILimit
			}
			limit = n
		}
	}
	excludeSocketIO := false
	if raw := strings.TrimSpace(r.URL.Query().Get("excludeSocketIO")); strings.EqualFold(raw, "true") || raw == "1" {
		excludeSocketIO = true
	}

	logPath := filepath.Join(s.logsDir, "unknown-api.log")
	s.unknownLogMu.Lock()
	f, err := os.Open(logPath)
	if err != nil {
		s.unknownLogMu.Unlock()
		if errors.Is(err, os.ErrNotExist) {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to read unknown API log")
		return
	}
	defer func() {
		_ = f.Close()
		s.unknownLogMu.Unlock()
	}()

	ring := make([]map[string]any, limit)
	head, count := 0, 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64<<10), maxUnknownAPILineBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}
		if excludeSocketIO {
			if path, _ := entry["path"].(string); strings.Contains(strings.ToLower(path), "socket.io") {
				continue
			}
		}
		ring[head] = entry
		head = (head + 1) % limit
		if count < limit {
			count++
		}
	}
	if err := scanner.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to scan unknown API log")
		return
	}

	out := make([]map[string]any, count)
	for i := 0; i < count; i++ {
		idx := (head - 1 - i + limit) % limit
		out[i] = ring[idx]
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleAdminScan(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	snapshot, err := s.tasks.startScan(func(ctx context.Context, onProgress func(library.ScanProgress)) error {
		err := s.library.Scan(ctx, info.User.ID, onProgress)
		if err == nil && ctx.Err() == nil {
			if memErr := s.RefreshMemories(ctx); memErr != nil && ctx.Err() == nil {
				err = memErr
			}
		}
		return err
	})
	if err != nil {
		if errors.Is(err, errTasksClosed) {
			writeError(w, http.StatusServiceUnavailable, "Server is shutting down")
			return
		}
		writeError(w, http.StatusConflict, "Scan already in progress")
		return
	}
	writeJSON(w, http.StatusAccepted, snapshot)
}

func (s *Server) geocodeRunningSnapshot() bool {
	return s.tasks.isGeocodeRunning()
}

func (s *Server) handleAdminGeocodeBackfill(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.ReverseGeocodingEnabled() {
		writeError(w, http.StatusBadRequest, "Reverse geocoding is disabled")
		return
	}
	pending, err := s.store.CountPendingGeocode(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query pending geocode count")
		return
	}

	alreadyRunning, err := s.tasks.startGeocode(s.library.BackfillGeocode)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "Server is shutting down")
		return
	}
	status := http.StatusAccepted
	if alreadyRunning {
		status = http.StatusOK
	}
	writeJSON(w, status, map[string]any{
		"enabled":      true,
		"pendingCount": pending,
		"running":      true,
	})
}
