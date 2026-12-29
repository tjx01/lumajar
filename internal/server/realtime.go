package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/library"
	"github.com/tjx01/lumajar/internal/realtime"
	"github.com/tjx01/lumajar/internal/syncv2"
)

func (s *Server) authenticateSocket(ctx context.Context, r *http.Request) (realtime.AuthPrincipal, bool, error) {
	method, token := extractCredential(r)
	if token == "" {
		return realtime.AuthPrincipal{}, false, nil
	}
	if method == "api_key" {
		_, user, err := s.lookupAPIKey(ctx, db.HashToken(token))
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				return realtime.AuthPrincipal{}, true, realtime.ErrUnauthorized
			}
			return realtime.AuthPrincipal{}, true, err
		}
		return realtime.AuthPrincipal{UserID: user.ID}, true, nil
	}
	p, err := s.authenticateSocketToken(ctx, token)
	if err != nil {
		return realtime.AuthPrincipal{}, true, err
	}
	return p, true, nil
}

func (s *Server) authenticateSocketToken(ctx context.Context, token string) (realtime.AuthPrincipal, error) {
	sess, user, err := s.lookupSession(ctx, db.HashToken(token))
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return realtime.AuthPrincipal{}, realtime.ErrUnauthorized
		}
		return realtime.AuthPrincipal{}, err
	}
	return realtime.AuthPrincipal{
		UserID:    user.ID,
		SessionID: sess.ID,
	}, nil
}

func (s *Server) isSocketSessionActive(ctx context.Context, sessionID string) (bool, error) {
	return s.store.SessionExists(ctx, sessionID)
}

func (s *Server) handleLibraryEvent(ev library.Event) {
	if s.hub == nil {
		return
	}
	ctx := s.tasks.context()
	switch ev.Kind {
	case library.EventUploadSuccess:
		if ctx.Err() != nil || !s.hub.HasUser(ev.OwnerID) {
			return
		}
		for _, id := range ev.AssetIDs {
			asset, exif, owner, err := s.store.GetAsset(ctx, id, ev.OwnerID)
			if err != nil {
				continue
			}
			dto := s.presentAsset(ctx, ev.OwnerID, asset, exif, owner, presentOptions{})
			s.hub.EmitToUser(ev.OwnerID, "on_upload_success", dto)
			s.hub.EmitToUser(ev.OwnerID, "AssetUploadReadyV2", map[string]any{
				"asset": syncv2.BuildAssetV2(asset),
				"exif":  syncv2.BuildAssetExifV1(asset, exif),
			})
		}
	case library.EventAssetUpdate:
		if ctx.Err() != nil || !s.hub.HasUser(ev.OwnerID) {
			return
		}
		limit := len(ev.AssetIDs)
		if limit > library.MaxAssetUpdateBroadcast {
			return
		}
		for _, id := range ev.AssetIDs[:limit] {
			asset, exif, owner, err := s.store.GetAsset(ctx, id, ev.OwnerID)
			if err != nil {
				continue
			}
			dto := s.presentAsset(ctx, ev.OwnerID, asset, exif, owner, presentOptions{})
			s.hub.EmitToUser(ev.OwnerID, "on_asset_update", dto)
		}
	case library.EventAssetTrash:
		if len(ev.AssetIDs) > 0 {
			s.hub.EmitToUser(ev.OwnerID, "on_asset_trash", ev.AssetIDs)
		}
	case library.EventAssetRestore:
		if len(ev.AssetIDs) > 0 {
			s.hub.EmitToUser(ev.OwnerID, "on_asset_restore", ev.AssetIDs)
		}
	case library.EventAssetDelete:
		for _, id := range ev.AssetIDs {
			s.hub.EmitToUser(ev.OwnerID, "on_asset_delete", id)
		}
	}
}

func (s *Server) emitAlbumUpdate(ownerID, albumID string) {
	if s.hub == nil || albumID == "" {
		return
	}
	s.hub.EmitToUser(ownerID, "on_album_update", albumID)
}

func (s *Server) emitSessionDelete(_ string, sessionIDs ...string) {
	if s.hub == nil || len(sessionIDs) == 0 {
		return
	}
	for _, sid := range sessionIDs {
		s.hub.KickSession(sid, "on_session_delete", sid)
	}
}
