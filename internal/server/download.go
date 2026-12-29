package server

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
)

const streamCopyBufBytes = 64 << 10

type downloadInfoRequest struct {
	AssetIDs    []string `json:"assetIds"`
	AlbumID     string   `json:"albumId"`
	ArchiveSize *int64   `json:"archiveSize"`
}

type downloadArchiveInfo struct {
	AssetIDs []string `json:"assetIds"`
	Size     int64    `json:"size"`
}

type downloadInfoResponse struct {
	Archives  []downloadArchiveInfo `json:"archives"`
	TotalSize int64                 `json:"totalSize"`
}

type downloadArchiveRequest struct {
	AssetIDs    []string `json:"assetIds"`
	ArchiveName string   `json:"archiveName"`
	Edited      bool     `json:"edited"`
}

type resolvedDownloadFile struct {
	asset   db.DownloadAsset
	absPath string
	info    os.FileInfo
}

func (s *Server) downloadArchiveMaxBytes() int64 {
	if s.cfg.DownloadArchiveMaxBytes <= 0 {
		return config.DefaultDownloadArchiveMaxBytes
	}
	return s.cfg.DownloadArchiveMaxBytes
}

func (s *Server) resolveDownloadFiles(assets []db.DownloadAsset) ([]resolvedDownloadFile, int64) {
	resolved := make([]resolvedDownloadFile, 0, len(assets))
	var total int64
	for _, a := range assets {
		absPath, err := s.library.ResolveRelativePath(a.ExternalLibrary, a.OriginalPath)
		if err != nil {
			continue
		}
		fi, err := os.Stat(absPath)
		if err != nil || fi.IsDir() {
			continue
		}
		resolved = append(resolved, resolvedDownloadFile{
			asset:   a,
			absPath: absPath,
			info:    fi,
		})
		total += fi.Size()
	}
	return resolved, total
}

func (s *Server) handleDownloadInfo(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req downloadInfoRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid download info payload")
		return
	}

	maxBytes := s.downloadArchiveMaxBytes()
	limit := maxBytes
	if req.ArchiveSize != nil {
		if *req.ArchiveSize < 1 {
			writeError(w, http.StatusBadRequest, "archiveSize must be >= 1")
			return
		}
		if *req.ArchiveSize < limit {
			limit = *req.ArchiveSize
		}
	}

	albumID := strings.TrimSpace(req.AlbumID)
	if info.AuthMethod == "shared_link" {
		if info.SharedLink == nil || !info.SharedLink.AllowDownload {
			writeError(w, http.StatusForbidden, "Downloads are disabled for this shared link")
			return
		}
		if albumID != "" && (info.SharedLink.Type != "ALBUM" || info.SharedLink.AlbumID != albumID) {
			writeError(w, http.StatusForbidden, "Album is outside shared link scope")
			return
		}
		if len(req.AssetIDs) > 0 && !s.checkAllAssetsInSharedLinkScope(w, r, *info.SharedLink, req.AssetIDs) {
			return
		}
	}
	var (
		assets        []db.DownloadAsset
		touchedLocked bool
		err           error
	)
	switch {
	case len(req.AssetIDs) > 0:
		assets, touchedLocked, err = s.store.ListActiveAssetsForDownloadByIDsScoped(r.Context(), info.User.ID, req.AssetIDs, info.IsElevated)
	case albumID != "":
		assets, err = s.store.ListActiveAssetsForDownloadByAlbum(r.Context(), info.User.ID, albumID)
	default:
		writeError(w, http.StatusBadRequest, "assetIds or albumId is required")
		return
	}
	if err != nil {
		if errors.Is(err, db.ErrAssetLocked) {
			writeError(w, http.StatusForbidden, "Locked asset requires elevated session")
			return
		}
		if errors.Is(err, db.ErrNotFound) {
			writeError(w, http.StatusNotFound, "Album not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to query assets for download")
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}

	files, totalSize := s.resolveDownloadFiles(assets)
	archives := make([]downloadArchiveInfo, 0)
	var current downloadArchiveInfo
	for _, rf := range files {
		sz := rf.info.Size()
		if sz > maxBytes {
			writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Asset exceeds maximum archive size of %d bytes", maxBytes))
			return
		}
		if len(current.AssetIDs) > 0 && current.Size+sz > limit {
			archives = append(archives, current)
			current = downloadArchiveInfo{}
		}
		current.AssetIDs = append(current.AssetIDs, rf.asset.ID)
		current.Size += sz
	}
	if len(current.AssetIDs) > 0 {
		archives = append(archives, current)
	}

	writeJSON(w, http.StatusCreated, downloadInfoResponse{
		Archives:  archives,
		TotalSize: totalSize,
	})
}

func (s *Server) handleDownloadArchive(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req downloadArchiveRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid download archive payload")
		return
	}
	if len(req.AssetIDs) == 0 {
		writeError(w, http.StatusBadRequest, "assetIds is required")
		return
	}
	if info.AuthMethod == "shared_link" {
		if info.SharedLink == nil || !info.SharedLink.AllowDownload {
			writeError(w, http.StatusForbidden, "Downloads are disabled for this shared link")
			return
		}
		if !s.checkAllAssetsInSharedLinkScope(w, r, *info.SharedLink, req.AssetIDs) {
			return
		}
	}

	assets, touchedLocked, err := s.store.ListActiveAssetsForDownloadByIDsScoped(r.Context(), info.User.ID, req.AssetIDs, info.IsElevated)
	if err != nil {
		if errors.Is(err, db.ErrAssetLocked) {
			writeError(w, http.StatusForbidden, "Locked asset requires elevated session")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to query assets for download")
		return
	}
	if touchedLocked {
		s.touchPinElevation(r)
	}
	files, totalSize := s.resolveDownloadFiles(assets)
	if len(files) == 0 {
		writeError(w, http.StatusNotFound, "No downloadable assets found")
		return
	}
	maxBytes := s.downloadArchiveMaxBytes()
	if totalSize > maxBytes {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Archive exceeds maximum size of %d bytes", maxBytes))
		return
	}

	archiveName := sanitizeArchiveName(req.ArchiveName) + ".zip"
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", formatArchiveDisposition(archiveName))
	w.WriteHeader(http.StatusOK)

	zw := zip.NewWriter(w)
	used := make(map[string]struct{}, len(files))
	buf := make([]byte, streamCopyBufBytes)

	for _, rf := range files {
		entryName := uniqueArchiveEntryName(rf.asset.OriginalFileName, rf.asset.ID, used)
		if err := writeStoredZipEntry(zw, rf.absPath, rf.info, entryName, buf); err != nil {
			// Abort without calling zw.Close so the client never receives a valid-looking truncated ZIP.
			panic(http.ErrAbortHandler)
		}
	}
	_ = zw.Close()
}

func (s *Server) checkAllAssetsInSharedLinkScope(w http.ResponseWriter, r *http.Request, link db.SharedLink, ids []string) bool {
	ok, err := s.store.CheckAllAssetsInSharedLinkScope(r.Context(), link, ids)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to verify shared link scope")
		return false
	}
	if !ok {
		writeError(w, http.StatusForbidden, "One or more assets are outside shared link scope")
		return false
	}
	return true
}

func writeStoredZipEntry(zw *zip.Writer, absPath string, fi os.FileInfo, entryName string, buf []byte) error {
	f, err := os.Open(absPath)
	if err != nil {
		// File disappeared between stat and open; skip so remaining entries still form a valid archive.
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer func() { _ = f.Close() }()

	hdr, err := zip.FileInfoHeader(fi)
	if err != nil {
		return err
	}
	hdr.Name = entryName
	hdr.Method = zip.Store

	ew, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	_, err = io.CopyBuffer(ew, f, buf)
	return err
}

func formatArchiveDisposition(filename string) string {
	ascii := strings.Map(func(r rune) rune {
		if r >= 0x20 && r <= 0x7e && r != '"' && r != '\\' {
			return r
		}
		return '_'
	}, filename)
	if ascii == filename {
		return fmt.Sprintf(`attachment; filename="%s"`, filename)
	}
	stem := strings.Trim(strings.TrimSuffix(ascii, ".zip"), "_ ")
	if stem == "" {
		ascii = "lumajar-archive.zip"
	}
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, ascii, url.PathEscape(filename))
}

func sanitizeArchiveName(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.ReplaceAll(s, "\\", "/")
	s = path.Base(s)
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			return '_'
		default:
			return r
		}
	}, s)
	s = strings.TrimSpace(strings.Trim(s, "."))
	if strings.HasSuffix(strings.ToLower(s), ".zip") {
		s = strings.TrimSpace(strings.Trim(s[:len(s)-4], "."))
	}
	if s == "" {
		return "lumajar-archive"
	}
	return s
}

func uniqueArchiveEntryName(rawName, assetID string, used map[string]struct{}) string {
	normalized := strings.ReplaceAll(strings.TrimSpace(rawName), "\\", "/")
	base := path.Base(normalized)
	base = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			return '_'
		default:
			return r
		}
	}, base)
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." {
		base = assetID
	}

	key := strings.ToLower(base)
	if _, exists := used[key]; !exists {
		used[key] = struct{}{}
		return base
	}

	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for n := 2; ; n++ {
		candidate := fmt.Sprintf("%s-%d%s", stem, n, ext)
		ckey := strings.ToLower(candidate)
		if _, exists := used[ckey]; !exists {
			used[ckey] = struct{}{}
			return candidate
		}
	}
}
