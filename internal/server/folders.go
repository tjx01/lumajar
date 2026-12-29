package server

import (
	"net/http"
	"strings"
)

func (s *Server) handleGetUniqueFolderPaths(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	paths, err := s.store.ListUniqueFolderPaths(r.Context(), info.User.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query folder paths")
		return
	}
	writeJSON(w, http.StatusOK, paths)
}

func (s *Server) handleGetAssetsByFolder(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	folderPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if folderPath == "" {
		writeError(w, http.StatusBadRequest, "path query parameter is required")
		return
	}

	rows, err := s.store.ListAssetsByFolder(r.Context(), info.User.ID, folderPath)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query folder assets")
		return
	}

	items := s.presentAssets(r.Context(), info.User.ID, rows, presentOptions{})
	writeJSON(w, http.StatusOK, items)
}
