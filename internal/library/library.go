package library

import (
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tjx01/lumajar/internal/config"
	"github.com/tjx01/lumajar/internal/db"
	"github.com/tjx01/lumajar/internal/geo"
	"github.com/tjx01/lumajar/internal/media"
)

const (
	uploadTmpDirName       = ".tmp"
	resumableTmpSubdirName = "uploads"
	streamCopyBufBytes     = 64 << 10
)

type IngestStatus int

const (
	IngestSkipped IngestStatus = iota
	IngestCreated
	IngestDuplicate
	IngestConflict
)

type IngestResult struct {
	Asset       db.Asset
	Status      IngestStatus
	ThumbQueued bool
}

type UploadInput struct {
	OwnerID          string
	TmpPath          string
	SafeName         string
	AssetType        string
	Checksum         []byte
	FileSize         int64
	FileCreatedAt    time.Time
	FileModifiedAt   time.Time
	Duration         *string
	IsFavorite       bool
	Visibility       string
	LivePhotoVideoID string
}

type ScanFileInput struct {
	OwnerID         string
	ExternalLibrary string
	RelPath         string
	AbsPath         string
	Name            string
	ModTime         time.Time
}

type ExternalLibraryStatus struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	Available  bool   `json:"available"`
	AssetCount int    `json:"assetCount"`
	Error      string `json:"error"`
}

type Options struct {
	StorageDir           string
	ExternalLibraries    []config.ExternalLibrary
	ThumbsDir            string
	TrashDays            int
	Now                  func() time.Time
	Media                *media.Processor
	Geo                  geo.Resolver
	OnEvent              EventSink
	OnMediaQueueOverflow func()
}

type Library struct {
	store                *db.Store
	storageDir           string
	externalLibraries    []config.ExternalLibrary
	externalRoots        map[string]string
	thumbsDir            string
	trashDays            int
	now                  func() time.Time
	media                *media.Processor
	geo                  geo.Resolver
	onEvent              EventSink
	onMediaQueueOverflow func()
	failedMediaMu        sync.Mutex
	failedMedia          map[string]struct{}
	fileMoveMu           sync.Mutex
	editSem              chan struct{}
	editFlights          editGroup
}

func New(store *db.Store, opts Options) *Library {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	extLibs := make([]config.ExternalLibrary, len(opts.ExternalLibraries))
	copy(extLibs, opts.ExternalLibraries)
	extRoots := make(map[string]string, len(extLibs))
	for _, lib := range extLibs {
		extRoots[strings.ToLower(lib.Name)] = filepath.Clean(lib.Path)
	}
	return &Library{
		store:                store,
		storageDir:           opts.StorageDir,
		externalLibraries:    extLibs,
		externalRoots:        extRoots,
		thumbsDir:            opts.ThumbsDir,
		trashDays:            opts.TrashDays,
		now:                  nowFn,
		media:                opts.Media,
		geo:                  opts.Geo,
		onEvent:              opts.OnEvent,
		onMediaQueueOverflow: opts.OnMediaQueueOverflow,
		failedMedia:          make(map[string]struct{}),
		editSem:              make(chan struct{}, maxConcurrentEditRenders),
	}
}

func (l *Library) Close() {
	if l.media != nil {
		l.media.Close()
	}
}

func (l *Library) TryEnqueueMedia(job media.Job) bool {
	return l.media != nil && l.media.TryEnqueue(job)
}

func (l *Library) EnqueueMediaBlocking(ctx context.Context, job media.Job) bool {
	return l.media != nil && l.media.EnqueueBlocking(ctx, job)
}

// EnqueueMediaBatchBlocking enqueues media jobs with backpressure until ctx is canceled.
func (l *Library) EnqueueMediaBatchBlocking(ctx context.Context, jobs []media.Job) {
	for _, j := range jobs {
		if !l.EnqueueMediaBlocking(ctx, j) {
			return
		}
	}
}

// ReverseGeocode resolves GPS coordinates using the library's configured resolver, if any.
func (l *Library) ReverseGeocode(lat, lon float64) (geo.Result, bool) {
	if l.geo == nil || !geo.IsValidLatLon(lat, lon) {
		return geo.Result{}, false
	}
	return l.geo.ReverseGeocode(lat, lon)
}

// SearchPlaces searches offline places by name using the library's configured resolver, if any.
func (l *Library) SearchPlaces(name string, limit int) []geo.Place {
	if l.geo == nil {
		return nil
	}
	return l.geo.SearchPlaces(name, limit)
}

func (l *Library) resolveExifPlace(exif *db.AssetExif) {
	if l.geo == nil || exif == nil {
		return
	}
	if exif.City != "" || exif.State != "" || exif.Country != "" {
		return
	}
	if !geo.IsValidCoord(exif.Latitude, exif.Longitude) {
		return
	}
	if res, ok := l.geo.ReverseGeocode(*exif.Latitude, *exif.Longitude); ok {
		exif.City = res.City
		exif.State = res.State
		exif.Country = res.Country
	}
}

// RegenerateThumbnails clears cached derivatives for assets, enqueues regeneration jobs
// without blocking, and returns any overflow jobs that did not fit in the queue.
func (l *Library) RegenerateThumbnails(ctx context.Context, ownerID string, ids []string, assets []db.Asset) ([]media.Job, error) {
	if _, err := l.ClearAssetThumbnails(ctx, ownerID, ids); err != nil {
		return nil, err
	}
	var pending []media.Job
	for _, a := range assets {
		absPath, err := l.ResolveAssetPath(a)
		if err != nil {
			log.Printf("regenerate-thumbnail skip asset %s: %v", a.ID, err)
			continue
		}
		job := media.Job{
			AssetID:         a.ID,
			OwnerID:         ownerID,
			AssetType:       a.Type,
			OrigPath:        absPath,
			GenerateLiveMP4: a.Type == "VIDEO" && a.Visibility == "hidden",
			EmitUpdate:      true,
		}
		if !l.TryEnqueueMedia(job) {
			pending = append(pending, job)
		}
	}
	return pending, nil
}

// RefreshAssetsMetadata re-extracts file size, EXIF, dimensions, duration, and reverse-geocoded place
// for each asset, persists updated metadata, and emits EventAssetUpdate per updated asset.
func (l *Library) RefreshAssetsMetadata(ctx context.Context, ownerID string, assets []db.Asset) {
	for _, a := range assets {
		if ctx.Err() != nil {
			return
		}
		absPath, err := l.ResolveAssetPath(a)
		if err != nil {
			log.Printf("refresh-metadata skip asset %s: %v", a.ID, err)
			continue
		}
		fi, err := os.Stat(absPath)
		if err != nil || fi.IsDir() {
			log.Printf("refresh-metadata missing original file for asset %s: %v", a.ID, err)
			continue
		}
		size := fi.Size()
		exif := db.AssetExif{
			AssetID:        a.ID,
			FileSizeInByte: &size,
		}
		var width, height *int
		var duration *string
		if a.Type == "IMAGE" && media.IsNativeImage(absPath) {
			ex := media.ExtractExif(absPath)
			exif = media.ExifDataToDB(ex)
			exif.AssetID = a.ID
			exif.FileSizeInByte = &size
			if w, h, ok := media.ImageDimensions(absPath, ex.Orientation); ok {
				width, height = &w, &h
			} else if ex.Width > 0 && ex.Height > 0 {
				wVal, hVal := ex.Width, ex.Height
				width, height = &wVal, &hVal
			}
			l.resolveExifPlace(&exif)
		} else if a.Type == "VIDEO" {
			if ms, err := media.ProbeMP4DurationMS(absPath); err == nil && ms >= 0 {
				d := strconv.FormatInt(ms, 10)
				duration = &d
			}
		}
		if err := l.store.UpdateAssetRefreshedMetadata(ctx, a.ID, width, height, duration, exif); err != nil {
			if errors.Is(err, db.ErrNotFound) || errors.Is(err, db.ErrTombstone) {
				continue
			}
			log.Printf("refresh-metadata update failed for asset %s: %v", a.ID, err)
			continue
		}
		l.Emit(Event{
			Kind:     EventAssetUpdate,
			OwnerID:  ownerID,
			AssetIDs: []string{a.ID},
		})
	}
}

// BackfillGeocode resolves missing city/state/country fields for assets that have valid GPS coordinates.
func (l *Library) BackfillGeocode(ctx context.Context) {
	if l.geo == nil {
		return
	}
	const batchSize = 200
	afterID := ""
	for {
		if ctx.Err() != nil {
			return
		}
		candidates, err := l.store.ListPendingGeocodeBatch(ctx, afterID, batchSize)
		if err != nil || len(candidates) == 0 {
			return
		}
		afterID = candidates[len(candidates)-1].AssetID
		updates := make([]db.GeocodeUpdate, 0, len(candidates))
		for _, c := range candidates {
			if !geo.IsValidLatLon(c.Lat, c.Lon) {
				continue
			}
			res, ok := l.geo.ReverseGeocode(c.Lat, c.Lon)
			if !ok {
				continue
			}
			updates = append(updates, db.GeocodeUpdate{
				AssetID: c.AssetID,
				OwnerID: c.OwnerID,
				City:    res.City,
				State:   res.State,
				Country: res.Country,
			})
		}
		if len(updates) == 0 {
			continue
		}
		updatedByOwner, err := l.store.ApplyGeocodeUpdates(ctx, updates)
		if err != nil {
			return
		}
		for ownerID, ids := range updatedByOwner {
			if len(ids) > 0 && len(ids) <= MaxAssetUpdateBroadcast {
				l.Emit(Event{
					Kind:     EventAssetUpdate,
					OwnerID:  ownerID,
					AssetIDs: ids,
				})
			}
		}
	}
}

// RecordMediaFailure marks an asset whose derivative generation failed so periodic backfill skips it
// until a manual scan, regeneration, or restart clears the entry.
func (l *Library) RecordMediaFailure(assetID string) {
	if assetID == "" {
		return
	}
	l.failedMediaMu.Lock()
	l.failedMedia[assetID] = struct{}{}
	l.failedMediaMu.Unlock()
}

// ClearMediaFailures removes the specified asset IDs from the in-memory failure set,
// or clears the entire set when no IDs are provided.
func (l *Library) ClearMediaFailures(assetIDs ...string) {
	l.failedMediaMu.Lock()
	if len(assetIDs) == 0 {
		clear(l.failedMedia)
	} else {
		for _, id := range assetIDs {
			delete(l.failedMedia, id)
		}
	}
	l.failedMediaMu.Unlock()
}

func (l *Library) isMediaFailed(assetID string) bool {
	l.failedMediaMu.Lock()
	_, failed := l.failedMedia[assetID]
	l.failedMediaMu.Unlock()
	return failed
}

// ClearAssetThumbnails removes cached thumbnail/preview files and clears DB derivative fields.
func (l *Library) ClearAssetThumbnails(ctx context.Context, ownerID string, ids []string) ([]db.Asset, error) {
	l.ClearMediaFailures(ids...)
	prior, err := l.store.ClearAssetThumbnails(ctx, ownerID, ids)
	if err != nil {
		return nil, err
	}
	for _, a := range prior {
		removeSafe(l.thumbsDir, a.ThumbPath)
		removeSafe(l.thumbsDir, a.PreviewPath)
	}
	return prior, nil
}

// CheckUploadChecksum checks whether checksum already exists (including soft-deleted Trashed Assets)
// and classifies it as IngestDuplicate (same owner) or IngestConflict (another owner).
func (l *Library) CheckUploadChecksum(ctx context.Context, ownerID string, checksum []byte) (IngestResult, bool, error) {
	existing, err := l.store.GetAssetByChecksum(ctx, checksum)
	if errors.Is(err, db.ErrNotFound) {
		return IngestResult{}, false, nil
	}
	if err != nil {
		return IngestResult{}, false, err
	}
	return duplicateResult(existing, ownerID), true, nil
}

// StreamToTemp stages an uploaded stream under storage_dir/.tmp so atomic rename into YYYY/MM stays on one volume.
func (l *Library) StreamToTemp(r io.Reader) (tmpPath string, checksum []byte, size int64, err error) {
	tmpDir := filepath.Join(l.storageDir, uploadTmpDirName)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return "", nil, 0, err
	}
	f, err := os.CreateTemp(tmpDir, "upload-*")
	if err != nil {
		return "", nil, 0, err
	}
	tmpPath = f.Name()

	h := sha1.New()
	buf := make([]byte, streamCopyBufBytes)
	n, copyErr := io.CopyBuffer(io.MultiWriter(f, h), r, buf)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return "", nil, 0, copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", nil, 0, closeErr
	}
	return tmpPath, h.Sum(nil), n, nil
}

// UploadsTempDir returns storage_dir/.tmp/uploads, where resumable upload chunks are staged.
func (l *Library) UploadsTempDir() string {
	return filepath.Join(l.storageDir, uploadTmpDirName, resumableTmpSubdirName)
}

// CreateUploadTempFile creates an empty staging file under storage_dir/.tmp/uploads.
func (l *Library) CreateUploadTempFile() (string, error) {
	dir := l.UploadsTempDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, "upload-*")
	if err != nil {
		return "", err
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	return name, nil
}

// RemoveUploadTempFile deletes a temp file only if it resides inside UploadsTempDir.
func (l *Library) RemoveUploadTempFile(absPath string) {
	if absPath == "" {
		return
	}
	dir, err := filepath.Abs(l.UploadsTempDir())
	if err != nil {
		return
	}
	target, err := filepath.Abs(absPath)
	if err != nil {
		return
	}
	rel, err := filepath.Rel(dir, target)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return
	}
	_ = os.Remove(target)
}

// CleanupOrphanUploadTempFiles removes aged files under UploadsTempDir that are neither
// referenced by active upload_sessions rows nor currently in flight.
func (l *Library) CleanupOrphanUploadTempFiles(ctx context.Context, cutoff time.Time, isInFlight func(absPath string) bool) (int, error) {
	uploadsDir := l.UploadsTempDir()
	entries, err := os.ReadDir(uploadsDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}

	activeRaw, err := l.store.ListActiveUploadTempPaths(ctx)
	if err != nil {
		return 0, err
	}
	active := make(map[string]struct{}, len(activeRaw))
	for p := range activeRaw {
		active[canonicalPath(p)] = struct{}{}
	}

	removed := 0
	for _, entry := range entries {
		if ctx.Err() != nil {
			return removed, ctx.Err()
		}
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		fullPath := canonicalPath(filepath.Join(uploadsDir, entry.Name()))
		if _, keep := active[fullPath]; keep {
			continue
		}
		if isInFlight != nil && isInFlight(fullPath) {
			continue
		}
		fi, err := entry.Info()
		if err != nil {
			continue
		}
		if fi.ModTime().UTC().After(cutoff) {
			continue
		}
		if err := os.Remove(fullPath); err == nil {
			removed++
		}
	}
	return removed, nil
}

func canonicalPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(p)
}

// IngestUpload persists a staged temp file into the library, deduplicates by SHA-1, and enqueues
// thumbnail generation without blocking. On DB failure or duplicate, the moved file is removed.
func (l *Library) IngestUpload(ctx context.Context, in UploadInput) (IngestResult, error) {
	if res, dup, err := l.CheckUploadChecksum(ctx, in.OwnerID, in.Checksum); err != nil {
		return IngestResult{}, err
	} else if dup {
		return res, nil
	}

	ex, takenAt := extractExifAndTakenAt(in.AssetType, in.SafeName, in.TmpPath, in.FileModifiedAt)

	duration := in.Duration
	if in.AssetType == "VIDEO" && (duration == nil || *duration == "") {
		if ms, err := media.ProbeMP4DurationMS(in.TmpPath); err == nil {
			d := strconv.FormatInt(ms, 10)
			duration = &d
		}
	}

	relPath, err := media.MoveIntoLibrary(l.storageDir, in.TmpPath, in.SafeName, takenAt, in.Checksum, &l.fileMoveMu)
	if err != nil {
		return IngestResult{}, fmt.Errorf("move into library: %w", err)
	}
	destAbs, err := media.SafeJoin(l.storageDir, relPath)
	if err != nil {
		return IngestResult{}, fmt.Errorf("resolve stored path: %w", err)
	}

	created, isDup, err := l.createAsset(ctx, newAssetParams{
		ownerID:          in.OwnerID,
		assetType:        in.AssetType,
		originalPath:     relPath,
		originalFileName: in.SafeName,
		checksum:         in.Checksum,
		fileSize:         in.FileSize,
		fileCreatedAt:    in.FileCreatedAt,
		fileModifiedAt:   in.FileModifiedAt,
		takenAt:          takenAt,
		duration:         duration,
		isFavorite:       in.IsFavorite,
		visibility:       in.Visibility,
		livePhotoVideoID: in.LivePhotoVideoID,
		exif:             ex,
	})
	if err != nil {
		_ = os.Remove(destAbs)
		if errors.Is(err, db.ErrAlreadyExists) {
			return IngestResult{Status: IngestConflict}, nil
		}
		return IngestResult{}, err
	}
	if isDup {
		_ = os.Remove(destAbs)
		return duplicateResult(created, in.OwnerID), nil
	}

	queued := false
	if l.media != nil {
		queued = l.media.Enqueue(media.Job{
			AssetID:         created.ID,
			AssetType:       created.Type,
			OrigPath:        destAbs,
			GenerateLiveMP4: created.Type == "VIDEO" && created.Visibility == "hidden",
			SkipExifExtract: true,
			Orientation:     ex.Orientation,
		})
		if !queued && l.onMediaQueueOverflow != nil {
			l.onMediaQueueOverflow()
		}
	}
	l.Emit(Event{
		Kind:     EventUploadSuccess,
		OwnerID:  in.OwnerID,
		AssetIDs: []string{created.ID},
	})
	return IngestResult{
		Asset:       created,
		Status:      IngestCreated,
		ThumbQueued: queued,
	}, nil
}

// IngestScannedFile indexes an existing library file without moving or deleting it, and enqueues
// thumbnail generation with blocking backpressure so large scans do not drop jobs.
func (l *Library) IngestScannedFile(ctx context.Context, in ScanFileInput) (IngestResult, error) {
	assetType, _, ok := media.ClassifyAsset(in.Name, "")
	if !ok {
		return IngestResult{Status: IngestSkipped}, nil
	}

	sum, size, err := HashFileSHA1(in.AbsPath)
	if err != nil {
		return IngestResult{}, fmt.Errorf("hash %s: %w", in.RelPath, err)
	}

	// Query full table including soft-deleted rows so trashed assets are never resurrected by scan.
	if _, err := l.store.GetAssetByChecksum(ctx, sum); err == nil {
		return IngestResult{Status: IngestSkipped}, nil
	} else if !errors.Is(err, db.ErrNotFound) {
		return IngestResult{}, fmt.Errorf("check checksum %s: %w", in.RelPath, err)
	}

	ex, takenAt := extractExifAndTakenAt(assetType, in.Name, in.AbsPath, in.ModTime)

	var duration *string
	if assetType == "VIDEO" {
		if ms, err := media.ProbeMP4DurationMS(in.AbsPath); err == nil {
			d := strconv.FormatInt(ms, 10)
			duration = &d
		}
	}

	created, isDup, err := l.createAsset(ctx, newAssetParams{
		ownerID:          in.OwnerID,
		externalLibrary:  in.ExternalLibrary,
		assetType:        assetType,
		originalPath:     in.RelPath,
		originalFileName: in.Name,
		checksum:         sum,
		fileSize:         size,
		fileCreatedAt:    in.ModTime,
		fileModifiedAt:   in.ModTime,
		takenAt:          takenAt,
		duration:         duration,
		visibility:       "timeline",
		exif:             ex,
	})
	if err != nil {
		if errors.Is(err, db.ErrAlreadyExists) {
			return IngestResult{Status: IngestSkipped}, nil
		}
		return IngestResult{}, fmt.Errorf("create asset %s: %w", in.RelPath, err)
	}
	if isDup {
		return IngestResult{Status: IngestSkipped}, nil
	}

	queued := false
	if l.media != nil {
		queued = l.media.EnqueueBlocking(ctx, media.Job{
			AssetID:         created.ID,
			AssetType:       created.Type,
			OrigPath:        in.AbsPath,
			SkipExifExtract: true,
			Orientation:     ex.Orientation,
		})
	}
	l.Emit(Event{
		Kind:     EventUploadSuccess,
		OwnerID:  in.OwnerID,
		AssetIDs: []string{created.ID},
	})
	return IngestResult{
		Asset:       created,
		Status:      IngestCreated,
		ThumbQueued: queued,
	}, nil
}

// QueueMissingThumbs enqueues blocking regeneration for an active indexed asset
// when its thumbnail, preview, or hidden Live Photo MP4 cache is missing on disk.
func (l *Library) QueueMissingThumbs(ctx context.Context, entry db.ScanAssetEntry, absPath string) bool {
	if l.media == nil || entry.DeletedAt != "" {
		return false
	}
	needLive := entry.Type == "VIDEO" && entry.Visibility == "hidden" && !fileExists(l.thumbsDir, media.LivePlaybackFileName(entry.ID))
	if !needLive && fileExists(l.thumbsDir, entry.ThumbPath) && fileExists(l.thumbsDir, entry.PreviewPath) {
		return false
	}
	l.ClearMediaFailures(entry.ID)
	return l.media.EnqueueBlocking(ctx, media.Job{
		AssetID:         entry.ID,
		AssetType:       entry.Type,
		OrigPath:        absPath,
		GenerateLiveMP4: needLive,
	})
}

// BackfillMissingMedia scans DB truth for active assets missing thumbnails, previews, or hidden
// Live Photo MP4 caches, and enqueues them with blocking backpressure. Assets recorded in the
// in-memory failure set, currently queued/running, missing on disk (e.g. offline external drives),
// or requiring unavailable ffmpeg are skipped.
func (l *Library) BackfillMissingMedia(ctx context.Context) (int, error) {
	if l.media == nil {
		return 0, nil
	}
	entries, err := l.store.ListAssetsMissingMedia(ctx)
	if err != nil {
		return 0, fmt.Errorf("list assets for backfill: %w", err)
	}
	hasFFmpeg := l.media.HasFFmpeg()
	queued := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return queued, err
		}
		if entry.DeletedAt != "" || l.isMediaFailed(entry.ID) || l.media.IsPending(entry.ID) {
			continue
		}
		if !hasFFmpeg && (entry.Type == "VIDEO" || !media.IsNativeImage(entry.OriginalPath)) {
			continue
		}
		needLive := hasFFmpeg && entry.Type == "VIDEO" && entry.Visibility == "hidden" && !fileExists(l.thumbsDir, media.LivePlaybackFileName(entry.ID))
		needThumb := !fileExists(l.thumbsDir, entry.ThumbPath) || !fileExists(l.thumbsDir, entry.PreviewPath)
		if !needLive && !needThumb {
			continue
		}
		absPath, err := l.ResolveRelativePath(entry.ExternalLibrary, entry.OriginalPath)
		if err != nil {
			continue
		}
		fi, err := os.Stat(absPath)
		if err != nil || fi.IsDir() {
			continue
		}
		if !l.media.EnqueueBlocking(ctx, media.Job{
			AssetID:         entry.ID,
			AssetType:       entry.Type,
			OrigPath:        absPath,
			GenerateLiveMP4: needLive,
		}) {
			return queued, ctx.Err()
		}
		queued++
	}
	return queued, nil
}

// ResolveAssetPath safely joins an asset's relative path against its managed or external library root.
func (l *Library) ResolveAssetPath(asset db.Asset) (string, error) {
	return l.ResolveRelativePath(asset.ExternalLibrary, asset.OriginalPath)
}

// ResolveRelativePath safely joins relPath inside the managed storage directory (when externalLibrary is empty)
// or the configured external library root.
func (l *Library) ResolveRelativePath(externalLibrary, relPath string) (string, error) {
	if externalLibrary == "" {
		return media.SafeJoin(l.storageDir, relPath)
	}
	root, ok := l.externalRoots[strings.ToLower(externalLibrary)]
	if !ok {
		return "", fmt.Errorf("external library %q is not configured", externalLibrary)
	}
	return media.SafeJoin(root, relPath)
}

// ExternalLibraryStatuses probes each configured external library root for readability and attaches active asset counts.
func (l *Library) ExternalLibraryStatuses(ctx context.Context) ([]ExternalLibraryStatus, error) {
	counts, err := l.store.GetExternalLibraryAssetCounts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ExternalLibraryStatus, 0, len(l.externalLibraries))
	for _, lib := range l.externalLibraries {
		st := ExternalLibraryStatus{
			Name:       lib.Name,
			Path:       lib.Path,
			AssetCount: counts[lib.Name],
		}
		if probeErr := probeReadableDir(lib.Path); probeErr != nil {
			st.Available = false
			st.Error = probeErr.Error()
		} else {
			st.Available = true
		}
		out = append(out, st)
	}
	return out, nil
}

func probeReadableDir(dir string) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("not a directory")
	}
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Readdirnames(1); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// ScanProgress reports incremental counts during a library filesystem scan.
type ScanProgress struct {
	ScannedFiles int
	AddedAssets  int
	QueuedThumbs int
}

// Scan walks storageDir and each online configured external library, indexes new media files,
// queues missing thumbnails, reconciles missing external files into Tombstones (skipping offline roots),
// and pairs Live Photos within each library boundary.
func (l *Library) Scan(ctx context.Context, ownerID string, onProgress func(ScanProgress)) error {
	l.ClearMediaFailures()
	existing, err := l.store.ListAssetsForScan(ctx)
	if err != nil {
		return fmt.Errorf("list existing assets: %w", err)
	}

	var firstErr error
	recordErr := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	var prog ScanProgress
	emit := func() {
		if onProgress != nil {
			onProgress(prog)
		}
	}

	scanRoot := func(rootDir, extLib string) (seen map[string]struct{}, dirReadFailed bool) {
		seen = make(map[string]struct{})
		walkErr := filepath.WalkDir(rootDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if d == nil || d.IsDir() {
					dirReadFailed = true
				}
				recordErr(err)
				return nil
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			relOS, err := filepath.Rel(rootDir, p)
			if err != nil {
				recordErr(err)
				return nil
			}
			if relOS == "." || d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}

			prog.ScannedFiles++
			rel := filepath.ToSlash(relOS)
			seen[canonicalScanRel(rel)] = struct{}{}

			key := db.ScanAssetKey{ExternalLibrary: extLib, OriginalPath: rel}
			if entry, ok := existing[key]; ok {
				if l.QueueMissingThumbs(ctx, entry, p) {
					prog.QueuedThumbs++
				}
				emit()
				return nil
			}

			info, err := d.Info()
			if err != nil {
				recordErr(fmt.Errorf("stat %s: %w", rel, err))
				emit()
				return nil
			}

			res, err := l.IngestScannedFile(ctx, ScanFileInput{
				OwnerID:         ownerID,
				ExternalLibrary: extLib,
				RelPath:         rel,
				AbsPath:         p,
				Name:            name,
				ModTime:         info.ModTime(),
			})
			if err != nil {
				recordErr(err)
				emit()
				return nil
			}
			if res.Status == IngestCreated {
				prog.AddedAssets++
				if res.ThumbQueued {
					prog.QueuedThumbs++
				}
			}
			emit()
			return nil
		})
		if walkErr != nil && !errors.Is(walkErr, context.Canceled) {
			dirReadFailed = true
			recordErr(walkErr)
		}
		return seen, dirReadFailed
	}

	// 1. Scan managed library (never tombstones missing managed files automatically).
	scanRoot(l.storageDir, "")

	// 2. Scan each statically configured external read-only library.
	for _, extLib := range l.externalLibraries {
		if ctx.Err() != nil {
			break
		}
		if err := probeReadableDir(extLib.Path); err != nil {
			recordErr(fmt.Errorf("external library %q offline: %w", extLib.Name, err))
			continue
		}
		seen, dirReadFailed := scanRoot(extLib.Path, extLib.Name)
		if ctx.Err() != nil || dirReadFailed {
			continue
		}
		var missingIDs []string
		for _, entry := range existing {
			if entry.ExternalLibrary != extLib.Name {
				continue
			}
			if _, ok := seen[canonicalScanRel(entry.OriginalPath)]; !ok {
				missingIDs = append(missingIDs, entry.ID)
			}
		}
		if len(missingIDs) == 0 {
			continue
		}
		rec, err := l.store.ReconcileMissingExternalAssets(ctx, extLib.Name, missingIDs)
		if err != nil {
			recordErr(fmt.Errorf("reconcile external library %q: %w", extLib.Name, err))
			continue
		}
		// RemoveAssetFiles only deletes thumbnails for external assets; originals are never touched.
		for _, a := range rec.Purged {
			l.RemoveAssetFiles(a)
		}
		for owner, ids := range rec.TombstonedByOwner {
			l.Emit(Event{
				Kind:     EventAssetDelete,
				OwnerID:  owner,
				AssetIDs: ids,
			})
		}
		for owner, ids := range rec.UpdatedByOwner {
			if len(ids) > 0 && len(ids) <= MaxAssetUpdateBroadcast {
				l.Emit(Event{
					Kind:     EventAssetUpdate,
					OwnerID:  owner,
					AssetIDs: ids,
				})
			}
		}
	}

	if ctx.Err() == nil {
		if _, err := l.PairLivePhotos(ctx, ownerID); err != nil {
			recordErr(fmt.Errorf("pair live photos: %w", err))
		}
	}
	return firstErr
}

func canonicalScanRel(rel string) string {
	norm := strings.ReplaceAll(rel, `\`, "/")
	if runtime.GOOS == "windows" {
		return strings.ToLower(norm)
	}
	return norm
}

// UpdateAssets applies metadata/visibility/favorite patches to owned non-deleted assets,
// enforcing ADR-0003 hidden companion visibility guards inside db.Store.
func (l *Library) UpdateAssets(ctx context.Context, ownerID string, ids []string, patch db.AssetPatch) (int, bool, error) {
	updated, touchedLocked, err := l.store.UpdateAssets(ctx, ownerID, ids, patch)
	if err != nil {
		return 0, false, err
	}
	if updated > 0 {
		deduped := uniqueTrimmedIDs(ids)
		if len(deduped) > 0 && len(deduped) <= MaxAssetUpdateBroadcast {
			l.Emit(Event{
				Kind:     EventAssetUpdate,
				OwnerID:  ownerID,
				AssetIDs: deduped,
			})
		}
	}
	return updated, touchedLocked, nil
}

// DeleteAssets soft-deletes owned assets, or permanently purges them into Tombstones and removes
// their disk files when force is true.
func (l *Library) DeleteAssets(ctx context.Context, ownerID string, ids []string, force bool) ([]db.Asset, error) {
	return l.DeleteAssetsWithOptions(ctx, ownerID, ids, force, true)
}

func (l *Library) DeleteAssetsWithOptions(ctx context.Context, ownerID string, ids []string, force, allowLocked bool) ([]db.Asset, error) {
	deleted, err := l.store.DeleteAssetsScoped(ctx, ownerID, ids, force, allowLocked)
	if err != nil {
		return nil, err
	}
	if len(deleted) == 0 {
		return deleted, nil
	}
	deletedIDs := make([]string, len(deleted))
	for i, a := range deleted {
		if force {
			l.RemoveAssetFiles(a)
		}
		deletedIDs[i] = a.ID
	}
	kind := EventAssetTrash
	if force {
		kind = EventAssetDelete
	}
	l.Emit(Event{
		Kind:     kind,
		OwnerID:  ownerID,
		AssetIDs: deletedIDs,
	})
	return deleted, nil
}

func (l *Library) RestoreTrash(ctx context.Context, ownerID string, restoreAll bool, ids []string) (int, error) {
	restored, _, err := l.RestoreTrashWithOptions(ctx, ownerID, restoreAll, ids, true)
	return restored, err
}

func (l *Library) RestoreTrashWithOptions(ctx context.Context, ownerID string, restoreAll bool, ids []string, allowLocked bool) (int, bool, error) {
	restored, restoredIDs, touchedLocked, err := l.store.RestoreTrashedAssetsScoped(ctx, ownerID, restoreAll, ids, allowLocked)
	if err != nil {
		return 0, false, err
	}
	if len(restoredIDs) > 0 {
		l.Emit(Event{
			Kind:     EventAssetRestore,
			OwnerID:  ownerID,
			AssetIDs: restoredIDs,
		})
	}
	return restored, touchedLocked, nil
}

func (l *Library) EmptyTrash(ctx context.Context, ownerID string) (int, error) {
	return l.EmptyTrashWithOptions(ctx, ownerID, true)
}

func (l *Library) EmptyTrashWithOptions(ctx context.Context, ownerID string, allowLocked bool) (int, error) {
	purged, err := l.store.EmptyTrashScoped(ctx, ownerID, allowLocked)
	if err != nil {
		return 0, err
	}
	visibleCount := 0
	purgedIDs := make([]string, len(purged))
	for i, a := range purged {
		l.RemoveAssetFiles(a)
		purgedIDs[i] = a.ID
		if a.Visibility != "hidden" {
			visibleCount++
		}
	}
	if len(purgedIDs) > 0 {
		l.Emit(Event{
			Kind:     EventAssetDelete,
			OwnerID:  ownerID,
			AssetIDs: purgedIDs,
		})
	}
	return visibleCount, nil
}

// PurgeExpiredTrash permanently removes Trashed Assets older than trashDays.
// Returns 0 without modifying anything when trashDays is <= 0 (auto-cleanup disabled).
func (l *Library) PurgeExpiredTrash(ctx context.Context) (int, error) {
	if l.trashDays <= 0 {
		return 0, nil
	}
	cutoff := l.now().UTC().Add(-time.Duration(l.trashDays) * 24 * time.Hour)
	purged, err := l.store.PurgeExpiredTrashed(ctx, cutoff)
	if err != nil {
		return 0, err
	}
	visibleCount := 0
	byOwner := make(map[string][]string)
	for _, a := range purged {
		l.RemoveAssetFiles(a)
		byOwner[a.OwnerID] = append(byOwner[a.OwnerID], a.ID)
		if a.Visibility != "hidden" {
			visibleCount++
		}
	}
	for ownerID, purgedIDs := range byOwner {
		l.Emit(Event{
			Kind:     EventAssetDelete,
			OwnerID:  ownerID,
			AssetIDs: purgedIDs,
		})
	}
	return visibleCount, nil
}

func uniqueTrimmedIDs(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

const maxLivePhotoDurationMS = 10000

// PairLivePhotos pairs unlinked active images with unreferenced same-directory, same-stem .mov
// videos when the video is already hidden or has a probed duration <= 10s.
func (l *Library) PairLivePhotos(ctx context.Context, ownerID string) (int, error) {
	images, movVideos, err := l.store.ListLivePhotoPairingCandidates(ctx, ownerID)
	if err != nil {
		return 0, err
	}
	if len(images) == 0 || len(movVideos) == 0 {
		return 0, nil
	}

	movByKey := make(map[string][]db.LivePhotoCandidate, len(movVideos))
	for _, v := range movVideos {
		key := dirStemKey(v.ExternalLibrary, v.OriginalPath)
		movByKey[key] = append(movByKey[key], v)
	}

	usedMov := make(map[string]struct{})
	paired := 0
	for _, img := range images {
		if err := ctx.Err(); err != nil {
			return paired, err
		}
		candidates := movByKey[dirStemKey(img.ExternalLibrary, img.OriginalPath)]
		for _, v := range candidates {
			if _, used := usedMov[v.ID]; used {
				continue
			}
			var durStr *string
			if v.Duration != nil && *v.Duration != "" {
				durStr = v.Duration
			}
			eligible := v.Visibility == "hidden"
			if !eligible {
				var ms int64
				var ok bool
				if durStr != nil {
					if parsed, err := strconv.ParseInt(*durStr, 10, 64); err == nil && parsed >= 0 {
						ms = parsed
						ok = true
					}
				}
				if !ok {
					if absPath, err := l.ResolveRelativePath(v.ExternalLibrary, v.OriginalPath); err == nil {
						if probed, err := media.ProbeMP4DurationMS(absPath); err == nil && probed >= 0 {
							ms = probed
							ok = true
							d := strconv.FormatInt(probed, 10)
							durStr = &d
						}
					}
				}
				eligible = ok && ms <= maxLivePhotoDurationMS
			}
			if !eligible {
				continue
			}
			if durStr == nil {
				if absPath, err := l.ResolveRelativePath(v.ExternalLibrary, v.OriginalPath); err == nil {
					if probed, err := media.ProbeMP4DurationMS(absPath); err == nil && probed >= 0 {
						d := strconv.FormatInt(probed, 10)
						durStr = &d
					}
				}
			}

			ok, err := l.store.PairLivePhoto(ctx, ownerID, img.ID, v.ID, durStr)
			if err != nil {
				return paired, err
			}
			if ok {
				usedMov[v.ID] = struct{}{}
				paired++
				if l.media != nil && !fileExists(l.thumbsDir, media.LivePlaybackFileName(v.ID)) {
					if absPath, err := l.ResolveRelativePath(v.ExternalLibrary, v.OriginalPath); err == nil {
						l.media.EnqueueBlocking(ctx, media.Job{
							AssetID:         v.ID,
							AssetType:       "VIDEO",
							OrigPath:        absPath,
							GenerateLiveMP4: true,
						})
					}
				}
				break
			}
		}
	}
	return paired, nil
}

func dirStemKey(externalLibrary, relPath string) string {
	norm := strings.ReplaceAll(relPath, `\`, "/")
	dir := strings.ToLower(path.Dir(norm))
	base := path.Base(norm)
	ext := path.Ext(base)
	stem := strings.ToLower(strings.TrimSuffix(base, ext))
	return strings.ToLower(externalLibrary) + "\x00" + dir + "\x00" + stem
}

func (l *Library) RemoveAssetFiles(a db.Asset) {
	// Strict read-only invariant (ADR-0004): never delete original files inside external libraries.
	if a.ExternalLibrary == "" {
		removeSafe(l.storageDir, a.OriginalPath)
	}
	removeSafe(l.thumbsDir, a.ThumbPath)
	removeSafe(l.thumbsDir, a.PreviewPath)
	removeSafe(l.thumbsDir, a.EditedThumbPath)
	removeSafe(l.thumbsDir, a.EditedPreviewPath)
	removeSafe(l.thumbsDir, media.LivePlaybackFileName(a.ID))
}

type newAssetParams struct {
	ownerID          string
	externalLibrary  string
	assetType        string
	originalPath     string
	originalFileName string
	checksum         []byte
	fileSize         int64
	fileCreatedAt    time.Time
	fileModifiedAt   time.Time
	takenAt          time.Time
	duration         *string
	isFavorite       bool
	visibility       string
	livePhotoVideoID string
	exif             media.ExifData
}

func (l *Library) createAsset(ctx context.Context, p newAssetParams) (db.Asset, bool, error) {
	exifRow := media.ExifDataToDB(p.exif)
	size := p.fileSize
	exifRow.FileSizeInByte = &size
	l.resolveExifPlace(&exifRow)

	var widthPtr, heightPtr *int
	if p.exif.Width > 0 && p.exif.Height > 0 {
		wVal, hVal := p.exif.Width, p.exif.Height
		widthPtr, heightPtr = &wVal, &hVal
	}

	visibility := p.visibility
	if visibility == "" {
		visibility = "timeline"
	}

	assetRow := db.Asset{
		OwnerID:          p.ownerID,
		ExternalLibrary:  p.externalLibrary,
		Type:             p.assetType,
		OriginalPath:     p.originalPath,
		OriginalFileName: p.originalFileName,
		Checksum:         p.checksum,
		LivePhotoVideoID: p.livePhotoVideoID,
		FileCreatedAt:    p.fileCreatedAt.UTC().Format(time.RFC3339Nano),
		FileModifiedAt:   p.fileModifiedAt.UTC().Format(time.RFC3339Nano),
		LocalDateTime:    p.takenAt.Format(time.RFC3339Nano),
		Width:            widthPtr,
		Height:           heightPtr,
		Duration:         p.duration,
		IsFavorite:       p.isFavorite,
		Visibility:       visibility,
	}
	return l.store.CreateAsset(ctx, assetRow, exifRow)
}

func duplicateResult(existing db.Asset, ownerID string) IngestResult {
	if existing.OwnerID == ownerID {
		return IngestResult{Asset: existing, Status: IngestDuplicate}
	}
	return IngestResult{Status: IngestConflict}
}

func extractExifAndTakenAt(assetType, name, path string, fallback time.Time) (media.ExifData, time.Time) {
	if assetType == "IMAGE" && media.IsNativeImage(name) {
		ex := media.ExtractExif(path)
		if !ex.TakenAt.IsZero() {
			return ex, ex.TakenAt
		}
		return ex, fallback
	}
	return media.ExifData{}, fallback
}

func HashFileSHA1(path string) ([]byte, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()

	h := sha1.New()
	buf := make([]byte, streamCopyBufBytes)
	n, err := io.CopyBuffer(h, f, buf)
	if err != nil {
		return nil, 0, err
	}
	return h.Sum(nil), n, nil
}

func fileExists(baseDir, relPath string) bool {
	if relPath == "" {
		return false
	}
	abs, err := media.SafeJoin(baseDir, relPath)
	if err != nil {
		return false
	}
	fi, err := os.Stat(abs)
	return err == nil && !fi.IsDir()
}

func removeSafe(baseDir, relPath string) {
	if relPath == "" {
		return
	}
	absPath, err := media.SafeJoin(baseDir, relPath)
	if err != nil {
		return
	}
	_ = os.Remove(absPath)
}
