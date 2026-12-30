package media

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"log"
	"mime"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/tjx01/lumajar/internal/db"
)

const (
	ThumbnailShortEdge = 250
	PreviewLongEdge    = 1440
	jpegQuality        = 82
)

var (
	imageExts = map[string]string{
		".avif": "image/avif",
		".bmp":  "image/bmp",
		".gif":  "image/gif",
		".heic": "image/heic",
		".heif": "image/heif",
		".jpeg": "image/jpeg",
		".jpg":  "image/jpeg",
		".jxl":  "image/jxl",
		".png":  "image/png",
		".tif":  "image/tiff",
		".tiff": "image/tiff",
		".webp": "image/webp",
	}
	videoExts = map[string]string{
		".3gp":  "video/3gpp",
		".avi":  "video/x-msvideo",
		".m2ts": "video/mp2t",
		".m4v":  "video/x-m4v",
		".mkv":  "video/x-matroska",
		".mov":  "video/quicktime",
		".mp4":  "video/mp4",
		".mpg":  "video/mpeg",
		".mts":  "video/mp2t",
		".webm": "video/webm",
		".wmv":  "video/x-ms-wmv",
	}
	winDrivePrefixRe = regexp.MustCompile(`^[A-Za-z]:`)
	winReservedNames = map[string]struct{}{
		"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
		"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
		"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
	}
	placeholderOnce sync.Once
	placeholderJPEG []byte
)

// NormalizeChecksum decodes a Base64 or Hex encoded SHA-1 string into its canonical 20-byte slice.
func NormalizeChecksum(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("empty checksum")
	}
	if len(s) == sha1.Size*2 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == sha1.Size {
			return b, nil
		}
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil && len(b) == sha1.Size {
			return b, nil
		}
	}
	return nil, fmt.Errorf("invalid SHA-1 checksum %q", raw)
}

func ClassifyAsset(filename, contentType string) (assetType, mimeType string, ok bool) {
	ext := strings.ToLower(filepath.Ext(filename))
	if m, found := imageExts[ext]; found {
		return "IMAGE", m, true
	}
	if m, found := videoExts[ext]; found {
		return "VIDEO", m, true
	}
	if contentType != "" {
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err == nil {
			for e, m := range imageExts {
				if m == mediaType {
					return "IMAGE", m, true
				}
				_ = e
			}
			for _, m := range videoExts {
				if m == mediaType {
					return "VIDEO", m, true
				}
			}
		}
	}
	return "", "", false
}

func MimeTypeForPath(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	if m, ok := imageExts[ext]; ok {
		return m
	}
	if m, ok := videoExts[ext]; ok {
		return m
	}
	if m := mime.TypeByExtension(ext); m != "" {
		return m
	}
	return "application/octet-stream"
}

func IsHEIC(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".heic" || ext == ".heif"
}

func IsNativeImage(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".jpg", ".jpeg", ".png", ".webp", ".gif":
		return true
	default:
		return false
	}
}

// ValidateAndSanitizeFilename rejects path traversal attempts and replaces Windows-illegal characters.
func ValidateAndSanitizeFilename(raw string) (string, error) {
	if strings.ContainsRune(raw, 0) {
		return "", errors.New("filename contains NUL byte")
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("empty filename")
	}
	if strings.ContainsAny(trimmed, `/\`) || winDrivePrefixRe.MatchString(trimmed) {
		return "", errors.New("filename must not contain path separators or drive prefix")
	}
	if trimmed == "." || trimmed == ".." || strings.Contains(trimmed, "..") {
		return "", errors.New("filename contains invalid traversal sequence")
	}

	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		if unicode.IsControl(r) || strings.ContainsRune(`<>:"|?*`, r) {
			b.WriteByte('_')
			continue
		}
		b.WriteRune(r)
	}
	clean := strings.TrimRight(b.String(), ". ")
	if clean == "" || clean == "." || clean == ".." {
		return "", errors.New("filename invalid after sanitization")
	}

	ext := filepath.Ext(clean)
	stem := strings.TrimSuffix(clean, ext)
	if _, reserved := winReservedNames[strings.ToUpper(stem)]; reserved {
		clean = "_" + stem + ext
	}
	if len(clean) > 200 {
		ext = filepath.Ext(clean)
		stem = strings.TrimSuffix(clean, ext)
		maxStem := 200 - len(ext)
		if maxStem < 1 {
			maxStem = 1
		}
		clean = stem[:maxStem] + ext
	}
	return clean, nil
}

// SafeJoin resolves relPath inside baseDir and guarantees the target stays within baseDir.
func SafeJoin(baseDir, relPath string) (string, error) {
	if strings.TrimSpace(relPath) == "" || strings.ContainsRune(relPath, 0) {
		return "", errors.New("empty relative path")
	}
	if filepath.IsAbs(relPath) || strings.HasPrefix(relPath, "/") || strings.HasPrefix(relPath, `\`) || winDrivePrefixRe.MatchString(relPath) {
		return "", errors.New("absolute path not allowed")
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	target := filepath.Join(absBase, filepath.FromSlash(relPath))
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("path escapes base directory")
	}
	return absTarget, nil
}

// MoveIntoLibrary atomically moves tmpPath into <storageDir>/YYYY/MM/<name>, appending a short
// hash suffix when another file already occupies the slot. Returns the forward-slash relative path.
func MoveIntoLibrary(storageDir, tmpPath, safeName string, takenAt time.Time, checksum []byte, mu *sync.Mutex) (string, error) {
	mu.Lock()
	defer mu.Unlock()

	subDir := fmt.Sprintf("%04d/%02d", takenAt.Year(), takenAt.Month())
	absDir, err := SafeJoin(storageDir, subDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(absDir, 0o755); err != nil {
		return "", fmt.Errorf("create library dir: %w", err)
	}

	ext := filepath.Ext(safeName)
	stem := strings.TrimSuffix(safeName, ext)
	shortHash := hex.EncodeToString(checksum[:4])

	candidate := safeName
	for attempt := 0; attempt < 1000; attempt++ {
		if attempt == 1 {
			candidate = fmt.Sprintf("%s_%s%s", stem, shortHash, ext)
		} else if attempt > 1 {
			candidate = fmt.Sprintf("%s_%s_%d%s", stem, shortHash, attempt, ext)
		}
		rel := subDir + "/" + candidate
		dest, err := SafeJoin(storageDir, rel)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(dest); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if err := os.Rename(tmpPath, dest); err != nil {
			return "", fmt.Errorf("move uploaded file: %w", err)
		}
		return rel, nil
	}
	return "", errors.New("unable to pick unique filename")
}

// VideoPlaceholderJPEG returns a built-in static JPEG placeholder for videos when ffmpeg is unavailable.
func VideoPlaceholderJPEG() []byte {
	placeholderOnce.Do(func() {
		const w, h = 320, 240
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		bg := color.RGBA{R: 28, G: 32, B: 40, A: 255}
		circle := color.RGBA{R: 52, G: 58, B: 70, A: 255}
		fg := color.RGBA{R: 235, G: 240, B: 248, A: 255}
		cx, cy := w/2, h/2
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dx, dy := x-cx, y-cy
				c := bg
				if dx*dx+dy*dy <= 38*38 {
					c = circle
				}
				// Simple centered right-pointing play triangle.
				if dx >= -10 && dx <= 16 {
					halfH := (16 - dx) * 14 / 26
					if dy >= -halfH && dy <= halfH {
						c = fg
					}
				}
				img.SetRGBA(x, y, c)
			}
		}
		var buf bytes.Buffer
		_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegQuality})
		placeholderJPEG = buf.Bytes()
	})
	return placeholderJPEG
}

type Job struct {
	AssetID         string
	OwnerID         string
	AssetType       string
	OrigPath        string
	GenerateLiveMP4 bool
	EmitUpdate      bool
	SkipExifExtract bool
	Orientation     int
}

// LivePlaybackFileName returns the deterministic cached faststart MP4 filename for a Live Photo companion.
func LivePlaybackFileName(assetID string) string {
	return assetID + "_live.mp4"
}

type ProcessorOptions struct {
	Workers      int
	FFmpegPath   string
	ThumbsDir    string
	QueueSize    int
	FFmpegRunner func(ctx context.Context, bin string, args ...string) error
	OnComplete   func(job Job)
	OnFailure    func(job Job, err error)
}

type Processor struct {
	store        *db.Store
	thumbsDir    string
	ffmpegPath   string
	ffmpegRunner func(ctx context.Context, bin string, args ...string) error
	onComplete   func(job Job)
	onFailure    func(job Job, err error)
	jobs         chan Job
	done         chan struct{}
	wg           sync.WaitGroup
	closeOnce    sync.Once
	closed       bool
	pending      map[string]int
	mu           sync.RWMutex
}

func NewProcessor(store *db.Store, opts ProcessorOptions) *Processor {
	workers := opts.Workers
	if workers < 1 {
		workers = 1
	} else if workers > 2 {
		// Cap at 2 workers so thumbnail/ffmpeg work never starves the dual-core Celeron G6900.
		workers = 2
	}
	queueSize := opts.QueueSize
	if queueSize <= 0 {
		queueSize = 1024
	}
	runner := opts.FFmpegRunner
	if runner == nil {
		runner = defaultFFmpegRunner
	}
	p := &Processor{
		store:        store,
		thumbsDir:    opts.ThumbsDir,
		ffmpegPath:   strings.TrimSpace(opts.FFmpegPath),
		ffmpegRunner: runner,
		onComplete:   opts.OnComplete,
		onFailure:    opts.OnFailure,
		jobs:         make(chan Job, queueSize),
		done:         make(chan struct{}),
		pending:      make(map[string]int),
	}
	for i := 0; i < workers; i++ {
		p.wg.Add(1)
		go p.worker()
	}
	return p
}

// HasFFmpeg reports whether an ffmpeg binary is configured for video and non-native image processing.
func (p *Processor) HasFFmpeg() bool {
	return p.ffmpegPath != ""
}

// IsPending reports whether a job for assetID is currently queued or running in a worker.
func (p *Processor) IsPending(assetID string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.pending[assetID] > 0
}

func (p *Processor) notifyFailure(job Job, err error) {
	if p.onFailure != nil && err != nil {
		p.onFailure(job, err)
	}
}

func (p *Processor) Enqueue(job Job) bool {
	if p.TryEnqueue(job) {
		return true
	}
	log.Printf("media queue full, dropping background job for asset %s", job.AssetID)
	return false
}

// TryEnqueue attempts to enqueue job without blocking or logging on a full buffer.
func (p *Processor) TryEnqueue(job Job) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	select {
	case p.jobs <- job:
		p.pending[job.AssetID]++
		return true
	default:
		return false
	}
}

// EnqueueBlocking waits until the job is accepted, ctx is canceled, or the processor closes.
func (p *Processor) EnqueueBlocking(ctx context.Context, job Job) bool {
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return false
		}
		select {
		case p.jobs <- job:
			p.pending[job.AssetID]++
			p.mu.Unlock()
			return true
		case <-ctx.Done():
			p.mu.Unlock()
			return false
		case <-p.done:
			p.mu.Unlock()
			return false
		default:
			// Release Lock before waiting so Close() is never stalled behind a full queue.
			p.mu.Unlock()
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-p.done:
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
}

func (p *Processor) Close() {
	p.closeOnce.Do(func() {
		close(p.done)
		p.mu.Lock()
		p.closed = true
		close(p.jobs)
		p.mu.Unlock()
	})
	p.wg.Wait()
}

func (p *Processor) worker() {
	defer p.wg.Done()
	for job := range p.jobs {
		if err := p.process(job); err != nil {
			log.Printf("media process asset %s (%s): %v", job.AssetID, job.AssetType, err)
			p.notifyFailure(job, err)
		}
		// Decrement after DB/disk writes and failure recording so backfill sees the settled state.
		p.mu.Lock()
		if n := p.pending[job.AssetID]; n <= 1 {
			delete(p.pending, job.AssetID)
		} else {
			p.pending[job.AssetID] = n - 1
		}
		p.mu.Unlock()
	}
}

func (p *Processor) ThumbPaths(assetID string) (thumbRel, previewRel string) {
	prefix := assetID
	if len(prefix) >= 2 {
		prefix = prefix[:2]
	}
	return fmt.Sprintf("%s/%s_thumb.jpg", prefix, assetID), fmt.Sprintf("%s/%s_preview.jpg", prefix, assetID)
}

func (p *Processor) process(job Job) error {
	thumbRel, previewRel := p.ThumbPaths(job.AssetID)
	thumbAbs, err := SafeJoin(p.thumbsDir, thumbRel)
	if err != nil {
		return err
	}
	previewAbs, err := SafeJoin(p.thumbsDir, previewRel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(thumbAbs), 0o755); err != nil {
		return fmt.Errorf("create thumbs dir: %w", err)
	}

	var width, height *int
	var gotThumb, gotPreview, thumbOK bool
	var exif db.AssetExif
	var mediaErr error

	if job.AssetType == "IMAGE" && IsNativeImage(job.OrigPath) {
		orient := job.Orientation
		if !job.SkipExifExtract {
			ex := ExtractExif(job.OrigPath)
			exif = ExifDataToDB(ex)
			orient = ex.Orientation
		}
		w, h, err := generateNativeThumbnails(job.OrigPath, thumbAbs, previewAbs, orient)
		if err != nil {
			return err
		}
		width, height = &w, &h
		gotThumb, gotPreview, thumbOK = true, true, true
	} else if p.ffmpegPath != "" {
		w, h, err := p.generateWithFFmpeg(job.AssetType, job.OrigPath, thumbAbs, previewAbs)
		if err != nil {
			// Graceful degradation: leave paths empty so HTTP handlers fall back cleanly.
			log.Printf("ffmpeg fallback for asset %s: %v", job.AssetID, err)
			mediaErr = err
		} else {
			if w > 0 && h > 0 {
				width, height = &w, &h
			}
			gotThumb, gotPreview, thumbOK = true, true, true
		}
	} else {
		return nil
	}

	var liveAbs string
	if job.GenerateLiveMP4 && p.ffmpegPath != "" {
		if abs, err := SafeJoin(p.thumbsDir, LivePlaybackFileName(job.AssetID)); err == nil {
			if _, statErr := os.Stat(abs); errors.Is(statErr, os.ErrNotExist) {
				if err := p.generateLiveMP4(job.OrigPath, abs); err != nil {
					log.Printf("ffmpeg live mp4 for asset %s: %v", job.AssetID, err)
					if mediaErr == nil {
						mediaErr = err
					}
				} else {
					liveAbs = abs
				}
			}
		}
	}

	if !thumbOK && liveAbs == "" {
		p.notifyFailure(job, mediaErr)
		return nil
	}
	if !gotThumb {
		thumbRel = ""
	}
	if !gotPreview {
		previewRel = ""
	}
	err = p.store.UpdateAssetMedia(context.Background(), job.AssetID, width, height, thumbRel, previewRel, exif)
	if errors.Is(err, db.ErrNotFound) || errors.Is(err, db.ErrTombstone) {
		// Asset was purged while derivatives were rendering; remove the orphaned files immediately.
		if gotThumb {
			_ = os.Remove(thumbAbs)
		}
		if gotPreview {
			_ = os.Remove(previewAbs)
		}
		if liveAbs != "" {
			_ = os.Remove(liveAbs)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if p.onComplete != nil {
		p.onComplete(job)
	}
	p.notifyFailure(job, mediaErr)
	return nil
}

// ImageDimensions reads the oriented pixel width and height from a native image header without decoding pixels.
func ImageDimensions(path string, orientation int) (w, h int, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	if orientation >= 5 && orientation <= 8 {
		return cfg.Height, cfg.Width, true
	}
	return cfg.Width, cfg.Height, true
}

// ExifDataToDB converts extracted EXIF metadata into its database row representation.
func ExifDataToDB(ex ExifData) db.AssetExif {
	var e db.AssetExif
	e.Make = ex.Make
	e.Model = ex.Model
	e.LensModel = ex.LensModel
	e.DateTimeOriginal = ex.DateTimeOriginal
	e.TimeZone = ex.TimeZone
	e.Latitude = ex.Latitude
	e.Longitude = ex.Longitude
	if ex.Orientation >= 1 && ex.Orientation <= 8 {
		e.Orientation = fmt.Sprintf("%d", ex.Orientation)
	}
	e.ISO = ex.ISO
	e.FNumber = ex.FNumber
	e.ExposureTime = ex.ExposureTime
	e.FocalLength = ex.FocalLength
	return e
}

func defaultFFmpegRunner(ctx context.Context, bin string, args ...string) error {
	cmd := exec.CommandContext(ctx, bin, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func tempSiblingPath(destAbs, pattern string) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(destAbs), filepath.Base(destAbs)+pattern)
	if err != nil {
		return "", err
	}
	name := f.Name()
	_ = f.Close()
	return name, nil
}

func fileAbsentBefore(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, os.ErrNotExist)
}

func commitTempFile(tmpPath, destAbs string, destAbsentBefore bool) error {
	if err := os.Rename(tmpPath, destAbs); err != nil {
		// Only treat a rename conflict as a winning sibling worker when the destination did not
		// exist before this call began; failing to replace a pre-existing stale file must error.
		if destAbsentBefore && isRenameConflictError(err) {
			if fi, statErr := os.Stat(destAbs); statErr == nil && !fi.IsDir() && fi.Size() > 0 {
				return nil
			}
		}
		return err
	}
	return nil
}

func isFiltergraphConflict(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "simple and complex filtering cannot be used together")
}

func (p *Processor) generateTwoStepWithFFmpeg(ctx context.Context, origPath, thumbAbs, previewAbs string) (int, int, error) {
	// ffmpeg 9.1 decodes tiled images (e.g. HEIC/AVIF) via a complex filtergraph that rejects a simultaneous -vf scale.
	decodedTmp, err := tempSiblingPath(previewAbs, ".decoded.*.jpg")
	if err != nil {
		return 0, 0, err
	}
	defer os.Remove(decodedTmp)
	if err := p.ffmpegRunner(ctx, p.ffmpegPath, "-y", "-v", "error", "-i", origPath, "-frames:v", "1", "-q:v", "4", decodedTmp); err != nil {
		return 0, 0, err
	}
	return generateNativeThumbnails(decodedTmp, thumbAbs, previewAbs, 1)
}

func (p *Processor) generateWithFFmpeg(assetType, origPath, thumbAbs, previewAbs string) (w, h int, retErr error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Snapshot destination existence before rendering so a winning sibling worker is distinguishable
	// from failing to overwrite a pre-existing stale or corrupt file.
	previewAbsent := fileAbsentBefore(previewAbs)
	thumbAbsent := fileAbsentBefore(thumbAbs)

	if assetType == "IMAGE" {
		return p.generateTwoStepWithFFmpeg(ctx, origPath, thumbAbs, previewAbs)
	}

	// Render into per-call temp files so concurrent workers processing the same asset never collide.
	previewTmp, err := tempSiblingPath(previewAbs, ".preview.*.jpg")
	if err != nil {
		return 0, 0, err
	}
	defer os.Remove(previewTmp)

	// Scale preview (long edge 1440px) first, then derive thumbnail (short edge 250px).
	previewArgs := []string{"-y", "-v", "error"}
	if assetType == "VIDEO" {
		previewArgs = append(previewArgs, "-ss", "00:00:01")
	}
	previewArgs = append(previewArgs,
		"-i", origPath,
		"-frames:v", "1",
		"-vf", fmt.Sprintf("scale='if(gte(iw,ih),min(%d,iw),-2)':'if(gte(iw,ih),-2,min(%d,ih))'", PreviewLongEdge, PreviewLongEdge),
		"-q:v", "4",
		previewTmp,
	)
	if err := p.ffmpegRunner(ctx, p.ffmpegPath, previewArgs...); err != nil {
		if assetType != "VIDEO" {
			return 0, 0, err
		}
		// Tiled HEIC images misnamed with a video extension trigger a complex filtergraph conflict;
		// skip the -vf t=0 retry and decode without -vf directly.
		if isFiltergraphConflict(err) {
			return p.generateTwoStepWithFFmpeg(ctx, origPath, thumbAbs, previewAbs)
		}
		// Retry videos at t=0 for clips shorter than 1 second.
		retryArgs := append([]string{"-y", "-v", "error"}, previewArgs[5:]...)
		if err2 := p.ffmpegRunner(ctx, p.ffmpegPath, retryArgs...); err2 != nil {
			if isFiltergraphConflict(err2) {
				return p.generateTwoStepWithFFmpeg(ctx, origPath, thumbAbs, previewAbs)
			}
			return 0, 0, err2
		}
	}

	thumbTmp, err := tempSiblingPath(thumbAbs, ".thumb.*.jpg")
	if err != nil {
		return 0, 0, err
	}
	defer os.Remove(thumbTmp)

	thumbArgs := []string{
		"-y", "-v", "error",
		"-i", previewTmp,
		"-frames:v", "1",
		"-vf", fmt.Sprintf("scale='if(lte(iw,ih),min(%d,iw),-2)':'if(lte(iw,ih),-2,min(%d,ih))'", ThumbnailShortEdge, ThumbnailShortEdge),
		"-q:v", "5",
		thumbTmp,
	}
	if err := p.ffmpegRunner(ctx, p.ffmpegPath, thumbArgs...); err != nil {
		return 0, 0, err
	}

	var dimW, dimH int
	if f, err := os.Open(previewTmp); err == nil {
		if cfg, _, err := image.DecodeConfig(f); err == nil {
			dimW, dimH = cfg.Width, cfg.Height
		}
		_ = f.Close()
	}

	if err := commitTempFile(previewTmp, previewAbs, previewAbsent); err != nil {
		return 0, 0, fmt.Errorf("rename preview jpeg: %w", err)
	}
	if err := commitTempFile(thumbTmp, thumbAbs, thumbAbsent); err != nil {
		return 0, 0, fmt.Errorf("rename thumb jpeg: %w", err)
	}
	return dimW, dimH, nil
}

func (p *Processor) generateLiveMP4(origPath, destAbs string) error {
	destAbsent := fileAbsentBefore(destAbs)
	// Per-call unique temp file avoids collisions when two workers process the same asset concurrently.
	tmpPath, err := tempSiblingPath(destAbs, ".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmpPath)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Explicit -f mp4 is required because ffmpeg cannot infer the container from a .tmp suffix.
	args := []string{
		"-hide_banner", "-loglevel", "error", "-y",
		"-i", origPath,
		"-map", "0:v:0", "-map", "0:a:0?",
		"-vf", "scale='trunc(min(1280,iw)/2)*2':-2",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "24", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-b:a", "96k",
		"-movflags", "+faststart",
		"-f", "mp4",
		tmpPath,
	}
	if err := p.ffmpegRunner(ctx, p.ffmpegPath, args...); err != nil {
		return err
	}
	return commitTempFile(tmpPath, destAbs, destAbsent)
}

func generateNativeThumbnails(origPath, thumbAbs, previewAbs string, orientation int) (w, h int, retErr error) {
	defer func() {
		if retErr != nil {
			_ = os.Remove(thumbAbs)
			_ = os.Remove(previewAbs)
		}
	}()
	f, err := os.Open(origPath)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()

	src, _, err := image.Decode(f)
	if err != nil {
		return 0, 0, fmt.Errorf("decode image: %w", err)
	}
	oriented := applyOrientation(src, orientation)
	b := oriented.Bounds()
	w, h = b.Dx(), b.Dy()

	pw, ph := FitLongEdge(w, h, PreviewLongEdge)
	previewImg := resizeImage(oriented, pw, ph)
	if err := writeJPEG(previewImg, previewAbs); err != nil {
		return 0, 0, err
	}
	tw, th := FitShortEdge(w, h, ThumbnailShortEdge)
	thumbSrc := previewImg
	if pw < tw || ph < th {
		// Extreme panoramas can have a preview smaller than the 250px short-edge thumb; avoid upscaling.
		thumbSrc = oriented
	}
	if err := writeJPEG(resizeImage(thumbSrc, tw, th), thumbAbs); err != nil {
		return 0, 0, err
	}
	return w, h, nil
}

func FitShortEdge(w, h, target int) (int, int) {
	if w <= 0 || h <= 0 || target <= 0 {
		return w, h
	}
	shortEdge := w
	if h < shortEdge {
		shortEdge = h
	}
	if shortEdge <= target {
		return w, h
	}
	if w <= h {
		nh := (h*target + w/2) / w
		if nh < 1 {
			nh = 1
		}
		return target, nh
	}
	nw := (w*target + h/2) / h
	if nw < 1 {
		nw = 1
	}
	return nw, target
}

func FitLongEdge(w, h, target int) (int, int) {
	if w <= 0 || h <= 0 || target <= 0 {
		return w, h
	}
	longEdge := w
	if h > longEdge {
		longEdge = h
	}
	if longEdge <= target {
		return w, h
	}
	if w >= h {
		nh := (h*target + w/2) / w
		if nh < 1 {
			nh = 1
		}
		return target, nh
	}
	nw := (w*target + h/2) / h
	if nw < 1 {
		nw = 1
	}
	return nw, target
}

func resizeImage(src image.Image, dstW, dstH int) image.Image {
	b := src.Bounds()
	if b.Dx() == dstW && b.Dy() == dstH {
		return src
	}
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	draw.BiLinear.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
	return dst
}

func applyOrientation(src image.Image, orient int) image.Image {
	return transformImage(src, orient)
}

// transformImage applies any EXIF orientation 2..8 using direct 4-byte Pix/Stride copies
// for *image.RGBA/*image.NRGBA (converting other formats once to RGBA) to avoid color.Color boxing.
func transformImage(src image.Image, orient int) image.Image {
	if orient <= 1 || orient > 8 {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return src
	}
	var srcPix []byte
	var srcStride int
	isNRGBA := false
	switch s := src.(type) {
	case *image.RGBA:
		srcPix = s.Pix[s.PixOffset(b.Min.X, b.Min.Y):]
		srcStride = s.Stride
	case *image.NRGBA:
		srcPix = s.Pix[s.PixOffset(b.Min.X, b.Min.Y):]
		srcStride = s.Stride
		isNRGBA = true
	default:
		tmp := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(tmp, tmp.Bounds(), src, b.Min, draw.Src)
		srcPix = tmp.Pix
		srcStride = tmp.Stride
	}

	dw, dh := w, h
	if orient >= 5 {
		dw, dh = h, w
	}
	var dstPix []byte
	var dstStride int
	var out image.Image
	if isNRGBA {
		dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
		dstPix, dstStride, out = dst.Pix, dst.Stride, dst
	} else {
		dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
		dstPix, dstStride, out = dst.Pix, dst.Stride, dst
	}

	switch orient {
	case 2: // flip horizontal
		for y := 0; y < h; y++ {
			sRow, dRow := y*srcStride, y*dstStride
			for x := 0; x < w; x++ {
				si, di := sRow+x*4, dRow+(w-1-x)*4
				copy(dstPix[di:di+4], srcPix[si:si+4])
			}
		}
	case 3: // rotate 180
		for y := 0; y < h; y++ {
			sRow, dRow := y*srcStride, (h-1-y)*dstStride
			for x := 0; x < w; x++ {
				si, di := sRow+x*4, dRow+(w-1-x)*4
				copy(dstPix[di:di+4], srcPix[si:si+4])
			}
		}
	case 4: // flip vertical
		rowBytes := w * 4
		for y := 0; y < h; y++ {
			sRow, dRow := y*srcStride, (h-1-y)*dstStride
			copy(dstPix[dRow:dRow+rowBytes], srcPix[sRow:sRow+rowBytes])
		}
	case 5: // transpose
		for y := 0; y < h; y++ {
			sRow := y * srcStride
			for x := 0; x < w; x++ {
				si, di := sRow+x*4, x*dstStride+y*4
				copy(dstPix[di:di+4], srcPix[si:si+4])
			}
		}
	case 6: // rotate 90 CW
		for y := 0; y < h; y++ {
			sRow := y * srcStride
			dxOff := (h - 1 - y) * 4
			for x := 0; x < w; x++ {
				si, di := sRow+x*4, x*dstStride+dxOff
				copy(dstPix[di:di+4], srcPix[si:si+4])
			}
		}
	case 7: // transverse
		for y := 0; y < h; y++ {
			sRow := y * srcStride
			dxOff := (h - 1 - y) * 4
			for x := 0; x < w; x++ {
				si, di := sRow+x*4, (w-1-x)*dstStride+dxOff
				copy(dstPix[di:di+4], srcPix[si:si+4])
			}
		}
	case 8: // rotate 270 CW
		for y := 0; y < h; y++ {
			sRow := y * srcStride
			dxOff := y * 4
			for x := 0; x < w; x++ {
				si, di := sRow+x*4, (w-1-x)*dstStride+dxOff
				copy(dstPix[di:di+4], srcPix[si:si+4])
			}
		}
	}
	return out
}

func writeJPEG(img image.Image, destPath string) error {
	destAbsent := fileAbsentBefore(destPath)
	f, err := os.CreateTemp(filepath.Dir(destPath), filepath.Base(destPath)+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp jpeg: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: jpegQuality}); err != nil {
		_ = f.Close()
		return fmt.Errorf("encode jpeg: %w", err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := commitTempFile(tmp, destPath, destAbsent); err != nil {
		return fmt.Errorf("rename jpeg: %w", err)
	}
	return nil
}
