package library

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/media"
)

const maxConcurrentEditRenders = 2

type editCall[T any] struct {
	done    chan struct{}
	waiters int
	cancel  context.CancelFunc
	val     T
	err     error
}

type editGroup struct {
	mu    sync.Mutex
	calls map[string]any
}

// doEditFlight deduplicates concurrent renders for the same key while isolating caller cancellations:
// a canceled caller stops waiting immediately, and the underlying render is canceled only when the
// last waiter leaves.
func doEditFlight[T any](ctx context.Context, g *editGroup, key string, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	g.mu.Lock()
	var call *editCall[T]
	if existing, ok := g.calls[key]; ok {
		call = existing.(*editCall[T])
		call.waiters++
		g.mu.Unlock()
	} else {
		if g.calls == nil {
			g.calls = make(map[string]any)
		}
		flightCtx, cancel := context.WithCancel(context.Background())
		call = &editCall[T]{
			done:    make(chan struct{}),
			waiters: 1,
			cancel:  cancel,
		}
		g.calls[key] = call
		g.mu.Unlock()

		go func() {
			defer func() {
				g.mu.Lock()
				if g.calls[key] == call {
					delete(g.calls, key)
				}
				g.mu.Unlock()
				cancel()
				close(call.done)
			}()
			call.val, call.err = fn(flightCtx)
		}()
	}

	select {
	case <-call.done:
		return call.val, call.err
	case <-ctx.Done():
		g.mu.Lock()
		call.waiters--
		if call.waiters == 0 {
			if g.calls[key] == call {
				delete(g.calls, key)
			}
			call.cancel()
		}
		g.mu.Unlock()
		return zero, ctx.Err()
	}
}

func (l *Library) acquireEditSlot(ctx context.Context) (func(), error) {
	select {
	case l.editSem <- struct{}{}:
		return func() { <-l.editSem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type editedCacheResult struct {
	thumbRel   string
	previewRel string
	ok         bool
}

// ApplyAssetEdits renders isolated edited derivatives, atomically replaces asset_edits in SQLite
// (preserving original assets.width/height unless NULL), cleans up previous edited cache files,
// and emits EventAssetUpdate. Original files (including External Assets) are never modified.
func (l *Library) ApplyAssetEdits(ctx context.Context, asset db.Asset, actions []media.EditAction, inputs []db.AssetEditInput) ([]db.AssetEdit, error) {
	if l.media == nil {
		return nil, errors.New("media processor not configured")
	}
	origPath, err := l.ResolveAssetPath(asset)
	if err != nil {
		return nil, err
	}
	deriv, err := l.media.RenderEditedDerivatives(ctx, asset.ID, origPath, actions)
	if err != nil {
		return nil, err
	}
	var backFillW, backFillH *int
	if asset.Width == nil || asset.Height == nil {
		w, h := deriv.OrigW, deriv.OrigH
		backFillW, backFillH = &w, &h
	}
	created, prevThumb, prevPreview, err := l.store.ReplaceAssetEdits(
		ctx, asset.ID, asset.OwnerID, inputs,
		deriv.ThumbRel, deriv.PreviewRel,
		deriv.EditedW, deriv.EditedH,
		backFillW, backFillH,
	)
	if err != nil {
		removeSafe(l.thumbsDir, deriv.ThumbRel)
		removeSafe(l.thumbsDir, deriv.PreviewRel)
		return nil, err
	}
	if prevThumb != deriv.ThumbRel {
		removeSafe(l.thumbsDir, prevThumb)
	}
	if prevPreview != deriv.PreviewRel {
		removeSafe(l.thumbsDir, prevPreview)
	}
	l.Emit(Event{
		Kind:     EventAssetUpdate,
		OwnerID:  asset.OwnerID,
		AssetIDs: []string{asset.ID},
	})
	return created, nil
}

// DeleteAssetEdits soft-deletes active edits, removes edited derivative cache files, and emits EventAssetUpdate.
func (l *Library) DeleteAssetEdits(ctx context.Context, asset db.Asset) error {
	deletedCount, prevThumb, prevPreview, err := l.store.DeleteAssetEdits(ctx, asset.ID, asset.OwnerID)
	if err != nil {
		return err
	}
	removeSafe(l.thumbsDir, prevThumb)
	removeSafe(l.thumbsDir, prevPreview)
	if deletedCount > 0 || prevThumb != "" || prevPreview != "" {
		l.Emit(Event{
			Kind:     EventAssetUpdate,
			OwnerID:  asset.OwnerID,
			AssetIDs: []string{asset.ID},
		})
	}
	return nil
}

// EnsureEditedCache rebuilds missing edited thumbnail/preview files on disk and persists them
// only when the asset's active edit fingerprint still matches. Concurrent calls for the same
// assetID:fingerprint are deduplicated, and renders share a global concurrency cap of 2.
func (l *Library) EnsureEditedCache(ctx context.Context, asset db.Asset, fingerprint int64, actions []media.EditAction) (thumbRel, previewRel string, ok bool, err error) {
	if l.media == nil {
		return "", "", false, errors.New("media processor not configured")
	}
	origPath, err := l.ResolveAssetPath(asset)
	if err != nil {
		return "", "", false, err
	}
	key := fmt.Sprintf("cache:%s:%d", asset.ID, fingerprint)
	res, err := doEditFlight(ctx, &l.editFlights, key, func(flightCtx context.Context) (editedCacheResult, error) {
		release, err := l.acquireEditSlot(flightCtx)
		if err != nil {
			return editedCacheResult{}, err
		}
		defer release()

		deriv, err := l.media.RenderEditedDerivatives(flightCtx, asset.ID, origPath, actions)
		if err != nil {
			return editedCacheResult{}, err
		}
		updated, prevThumb, prevPreview, err := l.store.UpdateAssetEditedCache(
			flightCtx, asset.ID, fingerprint, deriv.ThumbRel, deriv.PreviewRel, deriv.EditedW, deriv.EditedH,
		)
		if err != nil || !updated {
			removeSafe(l.thumbsDir, deriv.ThumbRel)
			removeSafe(l.thumbsDir, deriv.PreviewRel)
			return editedCacheResult{}, err
		}
		if prevThumb != deriv.ThumbRel {
			removeSafe(l.thumbsDir, prevThumb)
		}
		if prevPreview != deriv.PreviewRel {
			removeSafe(l.thumbsDir, prevPreview)
		}
		return editedCacheResult{thumbRel: deriv.ThumbRel, previewRel: deriv.PreviewRel, ok: true}, nil
	})
	if err != nil {
		return "", "", false, err
	}
	return res.thumbRel, res.previewRel, res.ok, nil
}

// RenderEditedOriginal produces a full-resolution JPEG with active edits applied without touching disk originals.
// Callers must treat the returned byte slice as read-only because concurrent waiters share it.
func (l *Library) RenderEditedOriginal(ctx context.Context, asset db.Asset, fingerprint int64, actions []media.EditAction) ([]byte, error) {
	if l.media == nil {
		return nil, errors.New("media processor not configured")
	}
	origPath, err := l.ResolveAssetPath(asset)
	if err != nil {
		return nil, err
	}
	key := fmt.Sprintf("orig:%s:%d", asset.ID, fingerprint)
	return doEditFlight(ctx, &l.editFlights, key, func(flightCtx context.Context) ([]byte, error) {
		release, err := l.acquireEditSlot(flightCtx)
		if err != nil {
			return nil, err
		}
		defer release()
		return l.media.RenderEditedOriginalJPEG(flightCtx, origPath, actions)
	})
}
