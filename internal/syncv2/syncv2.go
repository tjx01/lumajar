package syncv2

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/tjx01/lumajar/internal/db"
)

const (
	EntityAuthUserV2         = "AuthUserV2"
	EntityAuthUserV1         = "AuthUserV1"
	EntityUserV1             = "UserV1"
	EntityAssetV2               = "AssetV2"
	EntityAssetDeleteV1         = "AssetDeleteV1"
	EntityAssetExifV1           = "AssetExifV1"
	EntityAssetMetadataV1       = "AssetMetadataV1"
	EntityAssetMetadataDeleteV1 = "AssetMetadataDeleteV1"
	EntityAssetEditV1           = "AssetEditV1"
	EntityAssetEditDeleteV1     = "AssetEditDeleteV1"
	EntityAlbumV2            = "AlbumV2"
	EntityAlbumV3            = "AlbumV3"
	EntityAlbumDeleteV1      = "AlbumDeleteV1"
	EntityAlbumUserV1        = "AlbumUserV1"
	EntityAlbumUserDeleteV1  = "AlbumUserDeleteV1"
	EntityAlbumToAssetV1     = "AlbumToAssetV1"
	EntityAlbumToAssetDelete = "AlbumToAssetDeleteV1"
	EntityMemoryV1           = "MemoryV1"
	EntityMemoryV2           = "MemoryV2"
	EntityMemoryDeleteV1     = "MemoryDeleteV1"
	EntityMemoryToAssetV1    = "MemoryToAssetV1"
	EntityMemoryToAssetV2    = "MemoryToAssetV2"
	EntityMemoryToAssetDelV1 = "MemoryToAssetDeleteV1"
	EntityStackV1            = "StackV1"
	EntityStackDeleteV1      = "StackDeleteV1"
	EntityResetV1            = "SyncResetV1"
	EntityCompleteV1         = "SyncCompleteV1"

	DefaultBatchSize = 500
	MaxAckBatch      = 1000
	streamBufSize    = 32 * 1024
)

var (
	ErrInvalidAck  = errors.New("invalid sync ack")
	ErrTooManyAcks = errors.New("too many sync acks in batch")
)

var validAckEntities = map[string]struct{}{
	EntityAuthUserV2:         {},
	EntityAuthUserV1:         {},
	EntityUserV1:             {},
	EntityAssetV2:               {},
	EntityAssetDeleteV1:         {},
	EntityAssetExifV1:           {},
	EntityAssetMetadataV1:       {},
	EntityAssetMetadataDeleteV1: {},
	EntityAssetEditV1:           {},
	EntityAssetEditDeleteV1:     {},
	EntityAlbumV2:            {},
	EntityAlbumV3:            {},
	EntityAlbumDeleteV1:      {},
	EntityAlbumUserV1:        {},
	EntityAlbumUserDeleteV1:  {},
	EntityAlbumToAssetV1:     {},
	EntityAlbumToAssetDelete: {},
	EntityMemoryV1:           {},
	EntityMemoryV2:           {},
	EntityMemoryDeleteV1:     {},
	EntityMemoryToAssetV1:    {},
	EntityMemoryToAssetV2:    {},
	EntityMemoryToAssetDelV1: {},
	EntityStackV1:            {},
	EntityStackDeleteV1:      {},
	EntityResetV1:            {},
	EntityCompleteV1:         {},
}

type Options struct {
	BatchSize int
	Now       func() time.Time
}

type Engine struct {
	store     *db.Store
	batchSize int
	now       func() time.Time
}

type StreamRequest struct {
	SessionID string
	User      db.User
	Reset     bool
	Types     []string
}

type AckItem struct {
	Ack  string `json:"ack"`
	Type string `json:"type"`
}

type streamEvent struct {
	Type string `json:"type"`
	Data any    `json:"data"`
	// Immich iOS _parseLines casts event['ack'] to non-null String on every JSONL line.
	Ack string `json:"ack"`
}

type emitter struct {
	bw    *bufio.Writer
	flush func()
}

func newEmitter(w io.Writer, flush func()) *emitter {
	return &emitter{
		bw:    bufio.NewWriterSize(w, streamBufSize),
		flush: flush,
	}
}

func (em *emitter) emit(ev streamEvent) error {
	line, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if _, err := em.bw.Write(line); err != nil {
		return err
	}
	return nil
}

func (em *emitter) flushNow() error {
	if err := em.bw.Flush(); err != nil {
		return err
	}
	if em.flush != nil {
		em.flush()
	}
	return nil
}

type streamState struct {
	ctx       context.Context
	req       StreamRequest
	requested map[string]bool
	acks      map[string]int64
	usage     int64
	usageLoad bool
}

func (st *streamState) userUsage(e *Engine) (int64, error) {
	if st.usageLoad {
		return st.usage, nil
	}
	usage, err := e.store.GetUserStorageUsage(st.ctx, st.req.User.ID)
	if err != nil {
		return 0, fmt.Errorf("query user storage usage: %w", err)
	}
	st.usage = usage
	st.usageLoad = true
	return usage, nil
}

type streamStep struct {
	when func(requested map[string]bool) bool
	run  func(e *Engine, st *streamState, em *emitter) error
}

func want(names ...string) func(map[string]bool) bool {
	return func(req map[string]bool) bool {
		for _, n := range names {
			if req[n] {
				return true
			}
		}
		return false
	}
}

// Keep AssetsV2 before AssetExifsV1 and AlbumsV2/V3 before AlbumUsersV1/AlbumToAssetsV1
// to satisfy client foreign-key order, and emit each entity type as one contiguous block.
var streamSteps = []streamStep{
	{when: want("AuthUsersV2"), run: (*Engine).emitAuthUserV2},
	{when: want("AuthUsersV1"), run: (*Engine).emitAuthUserV1},
	{when: want("UsersV1"), run: (*Engine).emitUserV1},
	{when: want("AssetsV2"), run: (*Engine).emitAssetsV2},
	{when: want("AssetExifsV1"), run: (*Engine).emitAssetExifsV1},
	{when: want("AssetMetadataV1"), run: (*Engine).emitAssetMetadataV1},
	{when: want("AssetEditsV1"), run: (*Engine).emitAssetEditsV1},
	{when: want("StacksV1"), run: (*Engine).emitStacksV1},
	{when: want("AlbumsV2"), run: (*Engine).emitAlbumsV2},
	{when: want("AlbumsV3"), run: (*Engine).emitAlbumsV3},
	{when: want("AlbumsV2", "AlbumsV3"), run: (*Engine).emitAlbumDeletesV1},
	{when: want("AlbumUsersV1"), run: (*Engine).emitAlbumUsersV1},
	{when: want("AlbumToAssetsV1"), run: (*Engine).emitAlbumToAssetsV1},
	{when: want("MemoriesV1"), run: (*Engine).emitMemoriesV1},
	{when: want("MemoriesV2"), run: (*Engine).emitMemoriesV2},
	{when: want("MemoriesV1", "MemoriesV2"), run: (*Engine).emitMemoryDeletesV1},
	{when: want("MemoryToAssetsV1"), run: (*Engine).emitMemoryToAssetsV1},
	{when: want("MemoryToAssetsV2"), run: (*Engine).emitMemoryToAssetsV2},
	{when: want("MemoryToAssetsV1", "MemoryToAssetsV2"), run: (*Engine).emitMemoryToAssetDeletesV1},
}

func New(store *db.Store, opts Options) *Engine {
	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = DefaultBatchSize
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Engine{
		store:     store,
		batchSize: batchSize,
		now:       nowFn,
	}
}

func FormatAck(entityType string, seq int64) string {
	return entityType + ":" + strconv.FormatInt(seq, 10)
}

func ParseAck(raw string) (string, int64, error) {
	entityType, seqStr, ok := strings.Cut(raw, ":")
	if !ok || entityType == "" || seqStr == "" {
		return "", 0, fmt.Errorf("%w: malformed ack token", ErrInvalidAck)
	}
	if _, valid := validAckEntities[entityType]; !valid {
		return "", 0, fmt.Errorf("%w: unknown ack entity type %q", ErrInvalidAck, entityType)
	}
	seq, err := strconv.ParseInt(seqStr, 10, 64)
	if err != nil || seq <= 0 || strconv.FormatInt(seq, 10) != seqStr {
		return "", 0, fmt.Errorf("%w: invalid ack sequence", ErrInvalidAck)
	}
	return entityType, seq, nil
}

func (e *Engine) GetAcks(ctx context.Context, sessionID string) ([]AckItem, error) {
	acks, err := e.store.GetSyncAcks(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	out := make([]AckItem, len(acks))
	for i, a := range acks {
		out[i] = AckItem{
			Ack:  FormatAck(a.EntityType, a.AckSeq),
			Type: a.EntityType,
		}
	}
	return out, nil
}

func (e *Engine) ApplyAcks(ctx context.Context, sessionID string, rawAcks []string) error {
	if len(rawAcks) > MaxAckBatch {
		return ErrTooManyAcks
	}
	updates := make(map[string]int64)
	hasReset := false
	for _, raw := range rawAcks {
		entityType, seq, err := ParseAck(raw)
		if err != nil {
			return err
		}
		if entityType == EntityResetV1 {
			hasReset = true
			// Clear earlier acks in the same batch so only subsequent entity acks persist.
			clear(updates)
			continue
		}
		if seq > updates[entityType] {
			updates[entityType] = seq
		}
	}
	return e.store.ApplySyncAcks(ctx, sessionID, hasReset, updates)
}

func (e *Engine) DeleteAcks(ctx context.Context, sessionID string, entityTypes []string) error {
	return e.store.DeleteSyncAcks(ctx, sessionID, entityTypes)
}

func (e *Engine) Stream(ctx context.Context, req StreamRequest, w io.Writer, flush func()) error {
	requested := make(map[string]bool, len(req.Types))
	for _, t := range req.Types {
		requested[t] = true
	}

	acks := make(map[string]int64)
	didReset, err := e.store.ResetSyncAcksAndClearPending(ctx, req.SessionID, req.Reset)
	if err != nil {
		return fmt.Errorf("reset sync cursors: %w", err)
	}
	if !didReset {
		existing, err := e.store.GetSyncAcks(ctx, req.SessionID)
		if err != nil {
			return fmt.Errorf("load sync cursors: %w", err)
		}
		for _, a := range existing {
			acks[a.EntityType] = a.AckSeq
		}
	}

	em := newEmitter(w, flush)
	if didReset {
		if err := em.emit(streamEvent{
			Type: EntityResetV1,
			Data: struct{}{},
			Ack:  FormatAck(EntityResetV1, 1),
		}); err != nil {
			return err
		}
		if err := em.flushNow(); err != nil {
			return err
		}
	}

	st := &streamState{
		ctx:       ctx,
		req:       req,
		requested: requested,
		acks:      acks,
	}
	for _, step := range streamSteps {
		if !step.when(requested) {
			continue
		}
		if err := step.run(e, st, em); err != nil {
			return err
		}
	}

	completeSeq := e.now().UnixNano()
	if completeSeq <= 0 {
		completeSeq = 1
	}
	if err := em.emit(streamEvent{
		Type: EntityCompleteV1,
		Data: struct{}{},
		Ack:  FormatAck(EntityCompleteV1, completeSeq),
	}); err != nil {
		return err
	}
	return em.flushNow()
}

func streamPaged[T any, C any](
	limit int,
	cursor C,
	fetch func(cursor C, limit int) ([]T, error),
	nextCursor func(last T) C,
	emitItem func(item T) error,
	flush func() error,
) error {
	for {
		rows, err := fetch(cursor, limit)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		for _, row := range rows {
			if err := emitItem(row); err != nil {
				return err
			}
		}
		if err := flush(); err != nil {
			return err
		}
		if len(rows) < limit {
			return nil
		}
		cursor = nextCursor(rows[len(rows)-1])
	}
}

func (e *Engine) emitAuthUserV2(st *streamState, em *emitter) error {
	uSeq := userSyncSeq(st.req.User.UpdatedAt)
	if uSeq <= st.acks[EntityAuthUserV2] {
		return nil
	}
	usage, err := st.userUsage(e)
	if err != nil {
		return err
	}
	if err := em.emit(streamEvent{
		Type: EntityAuthUserV2,
		Data: buildAuthUser(st.req.User, usage, true),
		Ack:  FormatAck(EntityAuthUserV2, uSeq),
	}); err != nil {
		return err
	}
	return em.flushNow()
}

func (e *Engine) emitAuthUserV1(st *streamState, em *emitter) error {
	uSeq := userSyncSeq(st.req.User.UpdatedAt)
	if uSeq <= st.acks[EntityAuthUserV1] {
		return nil
	}
	usage, err := st.userUsage(e)
	if err != nil {
		return err
	}
	if err := em.emit(streamEvent{
		Type: EntityAuthUserV1,
		Data: buildAuthUser(st.req.User, usage, false),
		Ack:  FormatAck(EntityAuthUserV1, uSeq),
	}); err != nil {
		return err
	}
	return em.flushNow()
}

func (e *Engine) emitUserV1(st *streamState, em *emitter) error {
	uSeq := userSyncSeq(st.req.User.UpdatedAt)
	if uSeq <= st.acks[EntityUserV1] {
		return nil
	}
	if err := em.emit(streamEvent{
		Type: EntityUserV1,
		Data: map[string]any{
			"avatarColor":      st.req.User.EffectiveAvatarColor(),
			"deletedAt":        nil,
			"email":            st.req.User.Email,
			"hasProfileImage":  st.req.User.ProfileImagePath != "",
			"id":               st.req.User.ID,
			"name":             st.req.User.Name,
			"profileChangedAt": st.req.User.EffectiveProfileChangedAt(),
		},
		Ack: FormatAck(EntityUserV1, uSeq),
	}); err != nil {
		return err
	}
	return em.flushNow()
}

func (e *Engine) emitAssetsV2(st *streamState, em *emitter) error {
	if err := streamPaged(
		e.batchSize,
		db.SyncCursor{Seq: st.acks[EntityAssetV2]},
		func(c db.SyncCursor, limit int) ([]db.Asset, error) {
			return e.store.ListAssetsForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.Asset) db.SyncCursor {
			return db.SyncCursor{Seq: last.SyncSeq, ID: last.ID}
		},
		func(a db.Asset) error {
			return em.emit(streamEvent{
				Type: EntityAssetV2,
				Data: BuildAssetV2(a),
				Ack:  FormatAck(EntityAssetV2, a.SyncSeq),
			})
		},
		em.flushNow,
	); err != nil {
		return err
	}
	return streamPaged(
		e.batchSize,
		db.SyncCursor{Seq: st.acks[EntityAssetDeleteV1]},
		func(c db.SyncCursor, limit int) ([]db.DeletedAssetRef, error) {
			return e.store.ListDeletedAssetsForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.DeletedAssetRef) db.SyncCursor {
			return db.SyncCursor{Seq: last.SyncSeq, ID: last.ID}
		},
		func(del db.DeletedAssetRef) error {
			return em.emit(streamEvent{
				Type: EntityAssetDeleteV1,
				Data: map[string]string{"assetId": del.ID},
				Ack:  FormatAck(EntityAssetDeleteV1, del.SyncSeq),
			})
		},
		em.flushNow,
	)
}

func (e *Engine) emitStacksV1(st *streamState, em *emitter) error {
	if err := streamPaged(
		e.batchSize,
		db.SyncCursor{Seq: st.acks[EntityStackV1]},
		func(c db.SyncCursor, limit int) ([]db.Stack, error) {
			return e.store.ListStacksForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.Stack) db.SyncCursor {
			return db.SyncCursor{Seq: last.SyncSeq, ID: last.ID}
		},
		func(sk db.Stack) error {
			return em.emit(streamEvent{
				Type: EntityStackV1,
				Data: map[string]any{
					"createdAt":      sk.CreatedAt,
					"id":             sk.ID,
					"ownerId":        sk.OwnerID,
					"primaryAssetId": sk.PrimaryAssetID,
					"updatedAt":      sk.UpdatedAt,
				},
				Ack: FormatAck(EntityStackV1, sk.SyncSeq),
			})
		},
		em.flushNow,
	); err != nil {
		return err
	}
	return streamPaged(
		e.batchSize,
		db.SyncCursor{Seq: st.acks[EntityStackDeleteV1]},
		func(c db.SyncCursor, limit int) ([]db.DeletedStackRef, error) {
			return e.store.ListDeletedStacksForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.DeletedStackRef) db.SyncCursor {
			return db.SyncCursor{Seq: last.SyncSeq, ID: last.ID}
		},
		func(del db.DeletedStackRef) error {
			return em.emit(streamEvent{
				Type: EntityStackDeleteV1,
				Data: map[string]string{"stackId": del.ID},
				Ack:  FormatAck(EntityStackDeleteV1, del.SyncSeq),
			})
		},
		em.flushNow,
	)
}

func (e *Engine) emitAssetExifsV1(st *streamState, em *emitter) error {
	return streamPaged(
		e.batchSize,
		db.SyncCursor{Seq: st.acks[EntityAssetExifV1]},
		func(c db.SyncCursor, limit int) ([]db.AssetExifSyncRow, error) {
			return e.store.ListAssetExifsForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.AssetExifSyncRow) db.SyncCursor {
			return db.SyncCursor{Seq: last.SyncSeq, ID: last.AssetID}
		},
		func(item db.AssetExifSyncRow) error {
			return em.emit(streamEvent{
				Type: EntityAssetExifV1,
				Data: BuildAssetExifV1(db.Asset{
					ID:             item.AssetID,
					Width:          item.Width,
					Height:         item.Height,
					FileModifiedAt: item.FileModifiedAt,
				}, item.Exif),
				Ack: FormatAck(EntityAssetExifV1, item.SyncSeq),
			})
		},
		em.flushNow,
	)
}

func (e *Engine) emitAssetMetadataV1(st *streamState, em *emitter) error {
	if err := streamPaged(
		e.batchSize,
		db.AssetMetadataSyncCursor{Seq: st.acks[EntityAssetMetadataV1]},
		func(c db.AssetMetadataSyncCursor, limit int) ([]db.AssetMetadata, error) {
			return e.store.ListAssetMetadataForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.AssetMetadata) db.AssetMetadataSyncCursor {
			return db.AssetMetadataSyncCursor{Seq: last.SyncSeq, AssetID: last.AssetID, Key: last.Key}
		},
		func(m db.AssetMetadata) error {
			rawVal := json.RawMessage(m.ValueJSON)
			if len(rawVal) == 0 {
				rawVal = json.RawMessage("{}")
			}
			return em.emit(streamEvent{
				Type: EntityAssetMetadataV1,
				Data: map[string]any{
					"assetId": m.AssetID,
					"key":     m.Key,
					"value":   rawVal,
				},
				Ack: FormatAck(EntityAssetMetadataV1, m.SyncSeq),
			})
		},
		em.flushNow,
	); err != nil {
		return err
	}
	return streamPaged(
		e.batchSize,
		db.AssetMetadataSyncCursor{Seq: st.acks[EntityAssetMetadataDeleteV1]},
		func(c db.AssetMetadataSyncCursor, limit int) ([]db.AssetMetadata, error) {
			return e.store.ListDeletedAssetMetadataForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.AssetMetadata) db.AssetMetadataSyncCursor {
			return db.AssetMetadataSyncCursor{Seq: last.SyncSeq, AssetID: last.AssetID, Key: last.Key}
		},
		func(m db.AssetMetadata) error {
			return em.emit(streamEvent{
				Type: EntityAssetMetadataDeleteV1,
				Data: map[string]string{
					"assetId": m.AssetID,
					"key":     m.Key,
				},
				Ack: FormatAck(EntityAssetMetadataDeleteV1, m.SyncSeq),
			})
		},
		em.flushNow,
	)
}

func (e *Engine) emitAssetEditsV1(st *streamState, em *emitter) error {
	if err := streamPaged(
		e.batchSize,
		db.SyncCursor{Seq: st.acks[EntityAssetEditV1]},
		func(c db.SyncCursor, limit int) ([]db.AssetEdit, error) {
			return e.store.ListAssetEditsForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.AssetEdit) db.SyncCursor {
			return db.SyncCursor{Seq: last.SyncSeq, ID: last.ID}
		},
		func(ed db.AssetEdit) error {
			rawParams := json.RawMessage(ed.ParametersJSON)
			if len(rawParams) == 0 {
				rawParams = json.RawMessage("{}")
			}
			return em.emit(streamEvent{
				Type: EntityAssetEditV1,
				Data: map[string]any{
					"action":     ed.Action,
					"assetId":    ed.AssetID,
					"id":         ed.ID,
					"parameters": rawParams,
					"sequence":   ed.Sequence,
				},
				Ack: FormatAck(EntityAssetEditV1, ed.SyncSeq),
			})
		},
		em.flushNow,
	); err != nil {
		return err
	}
	return streamPaged(
		e.batchSize,
		db.SyncCursor{Seq: st.acks[EntityAssetEditDeleteV1]},
		func(c db.SyncCursor, limit int) ([]db.AssetEdit, error) {
			return e.store.ListDeletedAssetEditsForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.AssetEdit) db.SyncCursor {
			return db.SyncCursor{Seq: last.SyncSeq, ID: last.ID}
		},
		func(ed db.AssetEdit) error {
			return em.emit(streamEvent{
				Type: EntityAssetEditDeleteV1,
				Data: map[string]string{
					"editId": ed.ID,
				},
				Ack: FormatAck(EntityAssetEditDeleteV1, ed.SyncSeq),
			})
		},
		em.flushNow,
	)
}

func (e *Engine) emitAlbumsV2(st *streamState, em *emitter) error {
	return streamPaged(
		e.batchSize,
		db.SyncCursor{Seq: st.acks[EntityAlbumV2]},
		func(c db.SyncCursor, limit int) ([]db.Album, error) {
			return e.store.ListAlbumsForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.Album) db.SyncCursor {
			return db.SyncCursor{Seq: last.SyncSeq, ID: last.ID}
		},
		func(al db.Album) error {
			return em.emit(streamEvent{
				Type: EntityAlbumV2,
				Data: buildAlbumV2(al),
				Ack:  FormatAck(EntityAlbumV2, al.SyncSeq),
			})
		},
		em.flushNow,
	)
}

func (e *Engine) emitAlbumsV3(st *streamState, em *emitter) error {
	return streamPaged(
		e.batchSize,
		db.SyncCursor{Seq: st.acks[EntityAlbumV3]},
		func(c db.SyncCursor, limit int) ([]db.Album, error) {
			return e.store.ListAlbumsForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.Album) db.SyncCursor {
			return db.SyncCursor{Seq: last.SyncSeq, ID: last.ID}
		},
		func(al db.Album) error {
			return em.emit(streamEvent{
				Type: EntityAlbumV3,
				Data: buildAlbumV3(al),
				Ack:  FormatAck(EntityAlbumV3, al.SyncSeq),
			})
		},
		em.flushNow,
	)
}

func (e *Engine) emitAlbumDeletesV1(st *streamState, em *emitter) error {
	return streamPaged(
		e.batchSize,
		db.SyncCursor{Seq: st.acks[EntityAlbumDeleteV1]},
		func(c db.SyncCursor, limit int) ([]db.DeletedAlbumRef, error) {
			return e.store.ListDeletedAlbumsForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.DeletedAlbumRef) db.SyncCursor {
			return db.SyncCursor{Seq: last.SyncSeq, ID: last.ID}
		},
		func(del db.DeletedAlbumRef) error {
			return em.emit(streamEvent{
				Type: EntityAlbumDeleteV1,
				Data: map[string]string{"albumId": del.ID},
				Ack:  FormatAck(EntityAlbumDeleteV1, del.SyncSeq),
			})
		},
		em.flushNow,
	)
}

func (e *Engine) emitAlbumUsersV1(st *streamState, em *emitter) error {
	if err := streamPaged(
		e.batchSize,
		db.SyncCursor{Seq: st.acks[EntityAlbumUserV1]},
		func(c db.SyncCursor, limit int) ([]db.Album, error) {
			return e.store.ListAlbumsForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.Album) db.SyncCursor {
			return db.SyncCursor{Seq: last.SyncSeq, ID: last.ID}
		},
		func(al db.Album) error {
			return em.emit(streamEvent{
				Type: EntityAlbumUserV1,
				Data: map[string]string{
					"albumId": al.ID,
					"userId":  al.OwnerID,
					"role":    "owner",
				},
				Ack: FormatAck(EntityAlbumUserV1, al.SyncSeq),
			})
		},
		em.flushNow,
	); err != nil {
		return err
	}
	return streamPaged(
		e.batchSize,
		db.SyncCursor{Seq: st.acks[EntityAlbumUserDeleteV1]},
		func(c db.SyncCursor, limit int) ([]db.DeletedAlbumRef, error) {
			return e.store.ListDeletedAlbumsForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.DeletedAlbumRef) db.SyncCursor {
			return db.SyncCursor{Seq: last.SyncSeq, ID: last.ID}
		},
		func(del db.DeletedAlbumRef) error {
			return em.emit(streamEvent{
				Type: EntityAlbumUserDeleteV1,
				Data: map[string]string{
					"albumId": del.ID,
					"userId":  del.OwnerID,
				},
				Ack: FormatAck(EntityAlbumUserDeleteV1, del.SyncSeq),
			})
		},
		em.flushNow,
	)
}

func (e *Engine) emitAlbumToAssetsV1(st *streamState, em *emitter) error {
	if err := streamPaged(
		e.batchSize,
		db.AlbumAssetSyncCursor{Seq: st.acks[EntityAlbumToAssetV1]},
		func(c db.AlbumAssetSyncCursor, limit int) ([]db.AlbumAssetSyncRef, error) {
			return e.store.ListAlbumAssetsForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.AlbumAssetSyncRef) db.AlbumAssetSyncCursor {
			return db.AlbumAssetSyncCursor{Seq: last.SyncSeq, AlbumID: last.AlbumID, AssetID: last.AssetID}
		},
		func(ref db.AlbumAssetSyncRef) error {
			return em.emit(streamEvent{
				Type: EntityAlbumToAssetV1,
				Data: map[string]string{
					"albumId": ref.AlbumID,
					"assetId": ref.AssetID,
				},
				Ack: FormatAck(EntityAlbumToAssetV1, ref.SyncSeq),
			})
		},
		em.flushNow,
	); err != nil {
		return err
	}
	return streamPaged(
		e.batchSize,
		db.AlbumAssetSyncCursor{Seq: st.acks[EntityAlbumToAssetDelete]},
		func(c db.AlbumAssetSyncCursor, limit int) ([]db.AlbumAssetSyncRef, error) {
			return e.store.ListDeletedAlbumAssetsForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.AlbumAssetSyncRef) db.AlbumAssetSyncCursor {
			return db.AlbumAssetSyncCursor{Seq: last.SyncSeq, AlbumID: last.AlbumID, AssetID: last.AssetID}
		},
		func(del db.AlbumAssetSyncRef) error {
			return em.emit(streamEvent{
				Type: EntityAlbumToAssetDelete,
				Data: map[string]string{
					"albumId": del.AlbumID,
					"assetId": del.AssetID,
				},
				Ack: FormatAck(EntityAlbumToAssetDelete, del.SyncSeq),
			})
		},
		em.flushNow,
	)
}

func (e *Engine) emitMemoriesV1(st *streamState, em *emitter) error {
	return e.emitMemories(st, em, EntityMemoryV1, db.MemoryTypeOnThisDay)
}

func (e *Engine) emitMemoriesV2(st *streamState, em *emitter) error {
	return e.emitMemories(st, em, EntityMemoryV2, "")
}

func (e *Engine) emitMemories(st *streamState, em *emitter, entityType, typeFilter string) error {
	return streamPaged(
		e.batchSize,
		db.SyncCursor{Seq: st.acks[entityType]},
		func(c db.SyncCursor, limit int) ([]db.Memory, error) {
			return e.store.ListMemoriesForSync(st.ctx, st.req.User.ID, typeFilter, c, limit)
		},
		func(last db.Memory) db.SyncCursor {
			return db.SyncCursor{Seq: last.SyncSeq, ID: last.ID}
		},
		func(m db.Memory) error {
			return em.emit(streamEvent{
				Type: entityType,
				Data: BuildMemorySyncPayload(m),
				Ack:  FormatAck(entityType, m.SyncSeq),
			})
		},
		em.flushNow,
	)
}

func (e *Engine) emitMemoryDeletesV1(st *streamState, em *emitter) error {
	return streamPaged(
		e.batchSize,
		db.SyncCursor{Seq: st.acks[EntityMemoryDeleteV1]},
		func(c db.SyncCursor, limit int) ([]db.DeletedMemoryRef, error) {
			return e.store.ListDeletedMemoriesForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.DeletedMemoryRef) db.SyncCursor {
			return db.SyncCursor{Seq: last.SyncSeq, ID: last.ID}
		},
		func(del db.DeletedMemoryRef) error {
			return em.emit(streamEvent{
				Type: EntityMemoryDeleteV1,
				Data: map[string]string{"memoryId": del.ID},
				Ack:  FormatAck(EntityMemoryDeleteV1, del.SyncSeq),
			})
		},
		em.flushNow,
	)
}

func (e *Engine) emitMemoryToAssetsV1(st *streamState, em *emitter) error {
	return e.emitMemoryToAssets(st, em, EntityMemoryToAssetV1, db.MemoryTypeOnThisDay)
}

func (e *Engine) emitMemoryToAssetsV2(st *streamState, em *emitter) error {
	return e.emitMemoryToAssets(st, em, EntityMemoryToAssetV2, "")
}

func (e *Engine) emitMemoryToAssets(st *streamState, em *emitter, entityType, typeFilter string) error {
	return streamPaged(
		e.batchSize,
		db.MemoryAssetSyncCursor{Seq: st.acks[entityType]},
		func(c db.MemoryAssetSyncCursor, limit int) ([]db.MemoryAssetSyncRef, error) {
			return e.store.ListMemoryAssetsForSync(st.ctx, st.req.User.ID, typeFilter, c, limit)
		},
		func(last db.MemoryAssetSyncRef) db.MemoryAssetSyncCursor {
			return db.MemoryAssetSyncCursor{Seq: last.SyncSeq, MemoryID: last.MemoryID, AssetID: last.AssetID}
		},
		func(ref db.MemoryAssetSyncRef) error {
			return em.emit(streamEvent{
				Type: entityType,
				Data: map[string]string{
					"memoryId": ref.MemoryID,
					"assetId":  ref.AssetID,
				},
				Ack: FormatAck(entityType, ref.SyncSeq),
			})
		},
		em.flushNow,
	)
}

func (e *Engine) emitMemoryToAssetDeletesV1(st *streamState, em *emitter) error {
	return streamPaged(
		e.batchSize,
		db.MemoryAssetSyncCursor{Seq: st.acks[EntityMemoryToAssetDelV1]},
		func(c db.MemoryAssetSyncCursor, limit int) ([]db.MemoryAssetSyncRef, error) {
			return e.store.ListDeletedMemoryAssetsForSync(st.ctx, st.req.User.ID, c, limit)
		},
		func(last db.MemoryAssetSyncRef) db.MemoryAssetSyncCursor {
			return db.MemoryAssetSyncCursor{Seq: last.SyncSeq, MemoryID: last.MemoryID, AssetID: last.AssetID}
		},
		func(del db.MemoryAssetSyncRef) error {
			return em.emit(streamEvent{
				Type: EntityMemoryToAssetDelV1,
				Data: map[string]string{
					"memoryId": del.MemoryID,
					"assetId":  del.AssetID,
				},
				Ack: FormatAck(EntityMemoryToAssetDelV1, del.SyncSeq),
			})
		},
		em.flushNow,
	)
}

// BuildMemorySyncPayload formats a Memory for SyncMemoryV1/SyncMemoryV2 where
// deletedAt, hideAt, seenAt, and showAt are required nullable fields (null when unset).
func BuildMemorySyncPayload(m db.Memory) map[string]any {
	data := map[string]any{"year": m.Data.Year}
	if m.Data.PersonID != "" {
		data["personId"] = m.Data.PersonID
	}
	if m.Data.PersonName != "" {
		data["personName"] = m.Data.PersonName
	}
	return map[string]any{
		"createdAt": m.CreatedAt,
		"data":      data,
		"deletedAt": nullableString(m.DeletedAt),
		"hideAt":    nullableString(m.HideAt),
		"id":        m.ID,
		"isSaved":   m.IsSaved,
		"memoryAt":  m.MemoryAt,
		"ownerId":   m.OwnerID,
		"seenAt":    nullableString(m.SeenAt),
		"showAt":    nullableString(m.ShowAt),
		"type":      m.Type,
		"updatedAt": m.UpdatedAt,
	}
}

func buildAuthUser(u db.User, usage int64, nullableOAuth bool) map[string]any {
	var oauthID any = ""
	if nullableOAuth {
		oauthID = nil
	}
	var pinCode *string
	if u.PinCodeHash != "" {
		configured := "configured"
		pinCode = &configured
	}
	return map[string]any{
		"avatarColor":       u.EffectiveAvatarColor(),
		"deletedAt":         nil,
		"email":             u.Email,
		"hasProfileImage":   u.ProfileImagePath != "",
		"id":                u.ID,
		"isAdmin":           u.IsAdmin,
		"name":              u.Name,
		"oauthId":           oauthID,
		"pinCode":           pinCode,
		"profileChangedAt":  u.EffectiveProfileChangedAt(),
		"quotaSizeInBytes":  nil,
		"quotaUsageInBytes": usage,
		"storageLabel":      nil,
	}
}

func buildAlbumV2(a db.Album) map[string]any {
	return map[string]any{
		"createdAt":         a.CreatedAt,
		"description":       a.Description, // SyncAlbumV2.description requires non-null string.
		"id":                a.ID,
		"isActivityEnabled": a.IsActivityEnabled,
		"name":              a.Name,
		"order":             a.Order,
		"thumbnailAssetId":  nullableString(a.ThumbnailAssetID),
		"updatedAt":         a.UpdatedAt,
	}
}

func buildAlbumV3(a db.Album) map[string]any {
	m := buildAlbumV2(a)
	m["isPinned"] = a.IsPinned
	return m
}

func BuildAssetV2(a db.Asset) map[string]any {
	return map[string]any{
		"checksum":         base64.StdEncoding.EncodeToString(a.Checksum),
		"createdAt":        nullableString(a.CreatedAt),
		"deletedAt":        nullableString(a.DeletedAt),
		"duration":         parseDurationMS(a.Duration),
		"fileCreatedAt":    nullableString(a.FileCreatedAt),
		"fileModifiedAt":   nullableString(a.FileModifiedAt),
		"height":           a.Height,
		"id":               a.ID,
		"isEdited":         a.IsEdited(),
		"isFavorite":       a.IsFavorite,
		"libraryId":        nil,
		"livePhotoVideoId": nullableString(a.LivePhotoVideoID),
		"localDateTime":    nullableString(a.LocalDateTime),
		"originalFileName": a.OriginalFileName,
		"ownerId":          a.OwnerID,
		"stackId":          nullableString(a.StackID),
		"thumbhash":        nullableString(a.Thumbhash),
		"type":             a.Type,
		"visibility":       a.Visibility,
		"width":            a.Width,
	}
}

func BuildAssetExifV1(a db.Asset, e db.AssetExif) map[string]any {
	return map[string]any{
		"assetId":            a.ID,
		"city":               nullableString(e.City),
		"country":            nullableString(e.Country),
		"dateTimeOriginal":   nullableString(e.DateTimeOriginal),
		"description":        nullableString(e.Description),
		"exifImageHeight":    a.Height,
		"exifImageWidth":     a.Width,
		"exposureTime":       nullableString(e.ExposureTime),
		"fNumber":            e.FNumber,
		"fileSizeInByte":     e.FileSizeInByte,
		"focalLength":        e.FocalLength,
		"fps":                e.FPS,
		"iso":                e.ISO,
		"latitude":           e.Latitude,
		"lensModel":          nullableString(e.LensModel),
		"longitude":          e.Longitude,
		"make":               nullableString(e.Make),
		"model":              nullableString(e.Model),
		"modifyDate":         nullableString(a.FileModifiedAt),
		"orientation":        nullableString(e.Orientation),
		"profileDescription": nil,
		"projectionType":     nil,
		"rating":             nil,
		"state":              nullableString(e.State),
		"timeZone":           nullableString(e.TimeZone),
	}
}

// userSyncSeq turns the user's UTC RFC3339Nano updated_at timestamp into a stable positive cursor.
func userSyncSeq(updatedAt string) int64 {
	s := strings.TrimSpace(updatedAt)
	if s != "" {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			if ns := t.UnixNano(); ns > 0 {
				return ns
			}
		} else if t, err := time.Parse(time.RFC3339, s); err == nil {
			if ns := t.UnixNano(); ns > 0 {
				return ns
			}
		}
	}
	return 1
}

func nullableString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func parseDurationMS(d *string) *int {
	if d == nil || *d == "" {
		return nil
	}
	v, err := strconv.Atoi(*d)
	if err != nil || v < 0 {
		return nil
	}
	return &v
}
