package server

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
)

func (s *Server) handleWellKnownImmich(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"api": map[string]string{"endpoint": "/api"},
	})
}

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"res": "pong"})
}

type versionResponse struct {
	Major        int  `json:"major"`
	Minor        int  `json:"minor"`
	Patch        int  `json:"patch"`
	Prerelease   *int `json:"prerelease"`
	FeatureLevel int  `json:"featureLevel"`
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, versionResponse{
		Major:        s.verMajor,
		Minor:        s.verMinor,
		Patch:        s.verPatch,
		Prerelease:   s.cfg.ServerPrerelease,
		FeatureLevel: s.cfg.ServerFeatureLevel,
	})
}

func (s *Server) handleAbout(w http.ResponseWriter, r *http.Request) {
	ver := strings.TrimPrefix(strings.TrimSpace(s.cfg.ServerVersion), "v")
	writeJSON(w, http.StatusOK, map[string]any{
		"version":    "v" + ver,
		"versionUrl": fmt.Sprintf("https://github.com/immich-app/immich/releases/tag/v%s", ver),
		"licensed":   false,
		"build":      "lumajar",
		"repository": "lumajar",
	})
}

func (s *Server) handleMediaTypes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string][]string{
		"image": {
			".avif", ".bmp", ".gif", ".heic", ".heif",
			".jpeg", ".jpg", ".jxl", ".png", ".tif", ".tiff", ".webp",
		},
		"video": {
			".3gp", ".avi", ".m2ts", ".m4v", ".mkv",
			".mov", ".mp4", ".mpg", ".mts", ".webm", ".wmv",
		},
		"sidecar": {".xmp"},
	})
}

type storageStats struct {
	DiskAvailable       string  `json:"diskAvailable"`
	DiskAvailableRaw    uint64  `json:"diskAvailableRaw"`
	DiskSize            string  `json:"diskSize"`
	DiskSizeRaw         uint64  `json:"diskSizeRaw"`
	DiskUsagePercentage float64 `json:"diskUsagePercentage"`
	DiskUse             string  `json:"diskUse"`
	DiskUseRaw          uint64  `json:"diskUseRaw"`
}

func readStorageStats(storageDir string) (storageStats, error) {
	total, avail, err := diskUsage(storageDir)
	if err != nil {
		return storageStats{}, err
	}
	var used uint64
	if total >= avail {
		used = total - avail
	}
	var pct float64
	if total > 0 {
		pct = float64(used) / float64(total) * 100
	}
	return storageStats{
		DiskAvailable:       formatBytes(avail),
		DiskAvailableRaw:    avail,
		DiskSize:            formatBytes(total),
		DiskSizeRaw:         total,
		DiskUsagePercentage: pct,
		DiskUse:             formatBytes(used),
		DiskUseRaw:          used,
	}, nil
}

func (s *Server) handleStorage(w http.ResponseWriter, r *http.Request) {
	stats, err := readStorageStats(s.cfg.StorageDir)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to read storage stats")
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func formatBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit && exp < 4; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

func buildPublicConfig(m config.MapConfig, passkeyEnabled bool) map[string]any {
	return map[string]any{
		"ffmpeg": map[string]any{
			"realtime": map[string]any{
				"enabled": false,
			},
		},
		"map": map[string]any{
			"enabled":    m.Enabled,
			"lightStyle": m.LightStyle,
			"darkStyle":  m.DarkStyle,
		},
		"oauth": map[string]any{
			"enabled":    false,
			"autoLaunch": false,
			"buttonText": "",
		},
		"passkey": map[string]any{
			"enabled": passkeyEnabled,
		},
		"passwordLogin": map[string]any{
			"enabled": true,
		},
		"server": map[string]any{
			"loginPageMessage": "",
		},
	}
}

func (s *Server) handlePublicConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, buildPublicConfig(s.cfg.EffectiveMapConfig(), s.cfg.Passkey.Enabled))
}

func (s *Server) handlePublicConfigDefaults(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, buildPublicConfig(config.MapConfig{}, false))
}

func buildUserConfig(m config.MapConfig, externalDomain string, trashDays int, reverseGeocodingEnabled, passkeyEnabled bool) map[string]any {
	return map[string]any{
		"ffmpeg": map[string]any{
			"realtime": map[string]any{
				"enabled":     false,
				"resolutions": []int{},
				"videoCodecs": []string{},
			},
		},
		"image": map[string]any{
			"fullsize": map[string]any{
				"enabled": false,
			},
			"preview": map[string]any{
				"size": 1440,
			},
			"thumbnail": map[string]any{
				"size": 250,
			},
		},
		"machineLearning": map[string]any{
			"enabled": false,
			"clip": map[string]any{
				"enabled": false,
			},
			"duplicateDetection": map[string]any{
				"enabled": false,
			},
			"facialRecognition": map[string]any{
				"enabled":  false,
				"minFaces": 3,
			},
			"ocr": map[string]any{
				"enabled": false,
			},
		},
		"map": map[string]any{
			"enabled":    m.Enabled,
			"lightStyle": m.LightStyle,
			"darkStyle":  m.DarkStyle,
		},
		"notifications": map[string]any{
			"apprise": map[string]any{"enabled": false},
			"smtp":    map[string]any{"enabled": false},
		},
		"oauth": map[string]any{
			"enabled":              false,
			"autoLaunch":           false,
			"buttonText":           "",
			"accountManagementUrl": "",
		},
		"passkey": map[string]any{
			"enabled": passkeyEnabled,
		},
		"passwordLogin": map[string]any{
			"enabled": true,
		},
		"reverseGeocoding": map[string]any{
			"enabled": reverseGeocodingEnabled,
		},
		"server": map[string]any{
			"externalDomain":   externalDomain,
			"loginPageMessage": "",
			"publicUsers":      false,
		},
		"trash": map[string]any{
			"enabled": true,
			"days":    trashDays,
		},
		"user": map[string]any{
			"deleteDelay": 7,
		},
	}
}

func (s *Server) handleUserConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, buildUserConfig(s.cfg.EffectiveMapConfig(), s.cfg.ExternalDomain, s.cfg.TrashDays, s.cfg.ReverseGeocodingEnabled(), s.cfg.Passkey.Enabled))
}

func (s *Server) handleUserConfigDefaults(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, buildUserConfig(config.MapConfig{}, "", 30, true, false))
}

func (s *Server) handleServerConfig(w http.ResponseWriter, r *http.Request) {
	initialized, onboarded, err := s.store.GetServerInitState(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query server initialization state")
		return
	}
	m := s.cfg.EffectiveMapConfig()
	writeJSON(w, http.StatusOK, map[string]any{
		"externalDomain":            s.cfg.ExternalDomain,
		"isInitialized":             initialized,
		"isOnboarded":               onboarded,
		"loginPageMessage":          "",
		"maintenanceMode":           false,
		"mapDarkStyleUrl":           m.DarkStyle,
		"mapLightStyleUrl":          m.LightStyle,
		"minFaces":                  3,
		"oauthAccountManagementUrl": "",
		"oauthButtonText":           "",
		"publicUsers":               false,
		"trashDays":                 s.cfg.TrashDays,
		"userDeleteDelay":           7,
	})
}

func (s *Server) handleServerFeatures(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{
		"configFile":          false,
		"duplicateDetection":  false,
		"email":               false,
		"facialRecognition":   false,
		"importFaces":         false,
		"map":                 s.cfg.Map.Enabled,
		"oauth":               false,
		"oauthAutoLaunch":     false,
		"ocr":                 false,
		"passwordLogin":       true,
		"realtimeTranscoding": false,
		"reverseGeocoding":    s.cfg.ReverseGeocodingEnabled(),
		"search":              true,
		"sidecar":             false,
		"smartSearch":         false,
		"trash":               true,
	})
}

func (s *Server) writeUserAdminResponse(w http.ResponseWriter, r *http.Request, user db.User) {
	s.writeUserAdminResponseStatus(w, r, user, http.StatusOK)
}

func (s *Server) writeUserAdminResponseStatus(w http.ResponseWriter, r *http.Request, user db.User, status int) {
	usage, err := s.store.GetUserStorageUsage(r.Context(), user.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query user storage usage")
		return
	}
	writeJSON(w, status, map[string]any{
		"id":                   user.ID,
		"email":                user.Email,
		"name":                 nullableString(user.Name),
		"isAdmin":              user.IsAdmin,
		"avatarColor":          user.EffectiveAvatarColor(),
		"clusterGroupId":       user.ID,
		"createdAt":            user.CreatedAt,
		"updatedAt":            user.UpdatedAt,
		"deletedAt":            nil,
		"license":              nil,
		"oauthId":              nil,
		"profileChangedAt":     user.EffectiveProfileChangedAt(),
		"profileImagePath":     nullableString(user.ProfileImagePath),
		"quotaSizeInBytes":     nil,
		"quotaUsageInBytes":    usage,
		"shouldChangePassword": false,
		"status":               "active",
		"storageLabel":         nil,
	})
}

func (s *Server) handleGetMe(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	s.writeUserAdminResponse(w, r, info.User)
}

func (s *Server) handleEmptyArray(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, []any{})
}

func (s *Server) handleVersionCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"checkedAt":      nil,
		"releaseVersion": nil,
	})
}

func (s *Server) handleGetServerStatistics(w http.ResponseWriter, r *http.Request) {
	stats, err := s.store.GetServerStatistics(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query server statistics")
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func parseHeatmapDate(raw string) (time.Time, bool) {
	if len(raw) != 10 {
		return time.Time{}, false
	}
	t, err := time.Parse("2006-01-02", raw)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

func (s *Server) handleGetMyCalendarHeatmap(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	q := r.URL.Query()

	heatmapType := strings.TrimSpace(q.Get("type"))
	if heatmapType == "" {
		heatmapType = "Upload"
	}
	if heatmapType != "Upload" && heatmapType != "Taken" {
		writeError(w, http.StatusBadRequest, "Invalid type parameter (must be Upload or Taken)")
		return
	}

	nowUTC := s.now().UTC()
	todayUTC := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC)

	toTime := todayUTC
	if rawTo := strings.TrimSpace(q.Get("to")); rawTo != "" {
		parsed, ok := parseHeatmapDate(rawTo)
		if !ok {
			writeError(w, http.StatusBadRequest, "Invalid to date (expected YYYY-MM-DD)")
			return
		}
		toTime = parsed
	}

	fromTime := toTime.AddDate(0, 0, -364)
	if rawFrom := strings.TrimSpace(q.Get("from")); rawFrom != "" {
		parsed, ok := parseHeatmapDate(rawFrom)
		if !ok {
			writeError(w, http.StatusBadRequest, "Invalid from date (expected YYYY-MM-DD)")
			return
		}
		fromTime = parsed
	}

	if fromTime.After(toTime) {
		writeError(w, http.StatusBadRequest, "from date must not be after to date")
		return
	}
	if toTime.After(fromTime.AddDate(5, 0, 0)) {
		writeError(w, http.StatusBadRequest, "Date range must not exceed 5 years")
		return
	}

	fromStr := fromTime.Format("2006-01-02")
	toStr := toTime.Format("2006-01-02")
	series, total, err := s.store.GetCalendarHeatmap(r.Context(), info.User.ID, fromStr, toStr, heatmapType)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query calendar heatmap")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"from":       fromStr,
		"to":         toStr,
		"series":     series,
		"totalCount": total,
	})
}

func (s *Server) handleLicenseNotFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotFound, "License not found")
}
