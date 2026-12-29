package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/tjx01/lumajar/internal/db"
)

const maintenanceInterval = time.Hour

type bulkIDsRequest struct {
	IDs []string `json:"ids"`
}

func (s *Server) handleRestoreTrash(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	count, touchedLocked, err := s.library.RestoreTrashWithOptions(r.Context(), info.User.ID, true, nil, info.IsElevated)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to restore trash")
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}
	writeJSON(w, http.StatusOK, map[string]int{"count": count})
}

func (s *Server) handleRestoreTrashAssets(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	var req bulkIDsRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid restore trash payload")
		return
	}
	if req.IDs == nil {
		writeError(w, http.StatusBadRequest, "Missing ids array")
		return
	}

	count, touchedLocked, err := s.library.RestoreTrashWithOptions(r.Context(), info.User.ID, false, req.IDs, info.IsElevated)
	if err != nil {
		if errors.Is(err, db.ErrAssetLocked) {
			writeError(w, http.StatusForbidden, "Locked asset requires elevated session")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to restore trashed assets")
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}
	writeJSON(w, http.StatusOK, map[string]int{"count": count})
}

func (s *Server) handleEmptyTrash(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	count, err := s.library.EmptyTrashWithOptions(r.Context(), info.User.ID, info.IsElevated)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to empty trash")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"count": count})
}

func (s *Server) triggerMediaBackfill() {
	s.tasks.triggerBackfill(func(ctx context.Context) {
		if s.library == nil {
			return
		}
		if _, err := s.library.BackfillMissingMedia(ctx); err != nil && ctx.Err() == nil {
			log.Printf("media backfill error: %v", err)
		}
	})
}

func (s *Server) runMaintenance(ctx context.Context) {
	if s.cfg.TrashDays > 0 {
		if _, err := s.library.PurgeExpiredTrash(ctx); err != nil && ctx.Err() == nil {
			log.Printf("trash cleanup error: %v", err)
		}
	}
	if _, err := s.CleanupExpiredUploads(ctx); err != nil && ctx.Err() == nil {
		log.Printf("upload cleanup error: %v", err)
	}
	today := s.now().In(time.Local).Format("2006-01-02")
	s.memoryMu.Lock()
	needsRefresh := s.lastMemoryDay != today
	s.memoryMu.Unlock()
	if needsRefresh {
		if err := s.RefreshMemories(ctx); err != nil && ctx.Err() == nil {
			log.Printf("memories refresh error: %v", err)
		}
	}
	s.triggerMediaBackfill()
}

func (s *Server) startMaintenanceLoop() {
	s.tasks.run(func(ctx context.Context) {
		s.runMaintenance(ctx)
		ticker := time.NewTicker(maintenanceInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.runMaintenance(ctx)
			}
		}
	})
}
