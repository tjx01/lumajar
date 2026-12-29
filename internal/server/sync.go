package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/tjx01/lumajar/internal/syncv2"
)

type syncStreamRequest struct {
	Reset bool     `json:"reset"`
	Types []string `json:"types"`
}

type syncAckSetRequest struct {
	Acks []string `json:"acks"`
}

type syncAckDeleteRequest struct {
	Types []string `json:"types"`
}

// httpStreamWriter defers JSONL response headers until the first byte is written so
// pre-stream errors can still return a normal 500 JSON response.
type httpStreamWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
	started bool
}

func (sw *httpStreamWriter) Write(p []byte) (int, error) {
	if !sw.started {
		sw.w.Header().Set("Content-Type", "application/jsonl")
		sw.w.Header().Set("Cache-Control", "no-cache")
		sw.w.Header().Set("X-Accel-Buffering", "no")
		sw.w.WriteHeader(http.StatusOK)
		sw.started = true
	}
	return sw.w.Write(p)
}

func (sw *httpStreamWriter) Flush() {
	if sw.started && sw.flusher != nil {
		sw.flusher.Flush()
	}
}

func (s *Server) handleSyncStream(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req syncStreamRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid sync stream payload")
		return
	}
	if req.Types == nil {
		writeError(w, http.StatusBadRequest, "Missing types array")
		return
	}

	flusher, _ := w.(http.Flusher)
	sw := &httpStreamWriter{w: w, flusher: flusher}
	err := s.sync.Stream(r.Context(), syncv2.StreamRequest{
		SessionID: info.SessionID,
		User:      info.User,
		Reset:     req.Reset,
		Types:     req.Types,
	}, sw, sw.Flush)
	if err != nil && !sw.started {
		writeError(w, http.StatusInternalServerError, "Failed to stream sync events")
	}
}

func (s *Server) handleGetSyncAck(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())
	acks, err := s.sync.GetAcks(r.Context(), info.SessionID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query sync acknowledgments")
		return
	}
	writeJSON(w, http.StatusOK, acks)
}

func (s *Server) handleSetSyncAck(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req syncAckSetRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid sync ack payload")
		return
	}
	if req.Acks == nil {
		writeError(w, http.StatusBadRequest, "Missing acks array")
		return
	}

	if err := s.sync.ApplyAcks(r.Context(), info.SessionID, req.Acks); err != nil {
		switch {
		case errors.Is(err, syncv2.ErrTooManyAcks):
			writeError(w, http.StatusBadRequest, "Too many acks in batch")
		case errors.Is(err, syncv2.ErrInvalidAck):
			writeError(w, http.StatusBadRequest, "Invalid ack value")
		default:
			writeError(w, http.StatusInternalServerError, "Failed to persist sync acknowledgments")
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleDeleteSyncAck(w http.ResponseWriter, r *http.Request) {
	info, _ := AuthFromContext(r.Context())

	var req syncAckDeleteRequest
	if r.Body != nil {
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)).Decode(&req)
		if err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "Invalid delete sync ack payload")
			return
		}
	}

	if err := s.sync.DeleteAcks(r.Context(), info.SessionID, req.Types); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to delete sync acknowledgments")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
