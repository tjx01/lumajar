package media

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tjx01/lumajar/internal/db"
)

func TestNormalizeChecksum(t *testing.T) {
	sum := sha1.Sum([]byte("lumajar-test-payload"))
	hexLower := hex.EncodeToString(sum[:])
	hexUpper := "  " + string(bytes.ToUpper([]byte(hexLower))) + " "
	b64Std := base64.StdEncoding.EncodeToString(sum[:])
	b64Raw := base64.RawStdEncoding.EncodeToString(sum[:])

	for name, input := range map[string]string{
		"hex-lower": hexLower,
		"hex-upper": hexUpper,
		"b64-std":   b64Std,
		"b64-raw":   b64Raw,
	} {
		got, err := NormalizeChecksum(input)
		if err != nil {
			t.Fatalf("%s: unexpected err: %v", name, err)
		}
		if !bytes.Equal(got, sum[:]) {
			t.Fatalf("%s: decoded mismatch", name)
		}
	}

	for _, bad := range []string{"", "not-a-hash", hexLower[:38], base64.StdEncoding.EncodeToString([]byte("short"))} {
		if _, err := NormalizeChecksum(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestValidateAndSanitizeFilename(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"IMG_0001.HEIC", "IMG_0001.HEIC", true},
		{"假期照片 (1).jpg", "假期照片 (1).jpg", true},
		{"bad:name*?.jpg", "bad_name__.jpg", true},
		{"CON.jpg", "_CON.jpg", true},
		{"../../etc/passwd", "", false},
		{`..\windows\system32\cmd.exe`, "", false},
		{`C:\evil.jpg`, "", false},
		{"/abs.jpg", "", false},
		{"foo..bar.jpg", "", false},
		{"..", "", false},
		{"a\x00b.jpg", "", false},
		{"   ", "", false},
	}
	for _, tc := range cases {
		got, err := ValidateAndSanitizeFilename(tc.in)
		if tc.ok && err != nil {
			t.Errorf("%q: unexpected error: %v", tc.in, err)
		}
		if !tc.ok && err == nil {
			t.Errorf("%q: expected error, got %q", tc.in, got)
		}
		if tc.ok && got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSafeJoinPreventsEscape(t *testing.T) {
	base := t.TempDir()
	okPath, err := SafeJoin(base, "2026/12/photo.jpg")
	if err != nil {
		t.Fatalf("expected valid join: %v", err)
	}
	if filepath.Dir(filepath.Dir(filepath.Dir(okPath))) != base {
		t.Fatalf("unexpected resolved path: %s (base=%s)", okPath, base)
	}
	for _, bad := range []string{"../escape.jpg", "2026/../../escape.jpg", `C:\Windows\win.ini`, "/etc/passwd", ""} {
		if _, err := SafeJoin(base, bad); err == nil {
			t.Errorf("expected SafeJoin(%q) to fail", bad)
		}
	}
}

func TestResizeMath(t *testing.T) {
	// Landscape 4000x3000 -> thumbnail short edge 250 -> 333x250; preview long edge 1440 -> 1440x1080
	tw, th := FitShortEdge(4000, 3000, 250)
	if tw != 333 || th != 250 {
		t.Fatalf("landscape thumb got %dx%d, want 333x250", tw, th)
	}
	pw, ph := FitLongEdge(4000, 3000, 1440)
	if pw != 1440 || ph != 1080 {
		t.Fatalf("landscape preview got %dx%d, want 1440x1080", pw, ph)
	}
	// Portrait 1000x2000 -> thumb 250x500; preview 720x1440
	tw, th = FitShortEdge(1000, 2000, 250)
	if tw != 250 || th != 500 {
		t.Fatalf("portrait thumb got %dx%d, want 250x500", tw, th)
	}
	pw, ph = FitLongEdge(1000, 2000, 1440)
	if pw != 720 || ph != 1440 {
		t.Fatalf("portrait preview got %dx%d, want 720x1440", pw, ph)
	}
	// Small image is not upscaled.
	if w, h := FitShortEdge(200, 150, 250); w != 200 || h != 150 {
		t.Fatalf("small thumb upscaled to %dx%d", w, h)
	}
	if w, h := FitLongEdge(800, 600, 1440); w != 800 || h != 600 {
		t.Fatalf("small preview upscaled to %dx%d", w, h)
	}
}

func buildTestTIFF() []byte {
	var buf bytes.Buffer
	buf.WriteString("II")
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0x002A))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))

	// IFD0: 5 entries (Make, Model, Orientation, ExifIFD, GPSIFD) -> 2 + 60 + 4 = 66 bytes starting at 8 -> ends at 74
	const ifd0Start = 8
	const ifd0Count = 5
	const dataStart = ifd0Start + 2 + ifd0Count*12 + 4

	var extra bytes.Buffer
	putStr := func(s string) uint32 {
		off := uint32(dataStart + extra.Len())
		extra.WriteString(s)
		extra.WriteByte(0)
		return off
	}
	putRat := func(num, den uint32) {
		_ = binary.Write(&extra, binary.LittleEndian, num)
		_ = binary.Write(&extra, binary.LittleEndian, den)
	}

	makeOff := putStr("Apple")
	modelOff := putStr("iPhone 16 Pro")
	dtOff := putStr("2025:06:15 14:30:45")
	tzOff := putStr("+08:00")
	latOff := uint32(dataStart + extra.Len())
	putRat(31, 1)
	putRat(13, 1)
	putRat(48, 1)
	lonOff := uint32(dataStart + extra.Len())
	putRat(121, 1)
	putRat(28, 1)
	putRat(12, 1)

	exifIFDOff := uint32(dataStart + extra.Len())
	// Exif IFD: 4 entries (ISO, DateTimeOriginal, OffsetTimeOriginal, PixelXDimension)
	var exifBuf bytes.Buffer
	_ = binary.Write(&exifBuf, binary.LittleEndian, uint16(4))
	writeEntry := func(dst *bytes.Buffer, tag, typ uint16, count, val uint32) {
		_ = binary.Write(dst, binary.LittleEndian, tag)
		_ = binary.Write(dst, binary.LittleEndian, typ)
		_ = binary.Write(dst, binary.LittleEndian, count)
		_ = binary.Write(dst, binary.LittleEndian, val)
	}
	writeEntry(&exifBuf, 0x8827, 3, 1, 200)
	writeEntry(&exifBuf, 0x9003, 2, 20, dtOff)
	writeEntry(&exifBuf, 0x9011, 2, 7, tzOff)
	writeEntry(&exifBuf, 0xA002, 4, 1, 4032)
	_ = binary.Write(&exifBuf, binary.LittleEndian, uint32(0))
	extra.Write(exifBuf.Bytes())

	gpsIFDOff := uint32(dataStart + extra.Len())
	var gpsBuf bytes.Buffer
	_ = binary.Write(&gpsBuf, binary.LittleEndian, uint16(4))
	writeEntry(&gpsBuf, 0x0001, 2, 2, uint32('N'))
	writeEntry(&gpsBuf, 0x0002, 5, 3, latOff)
	writeEntry(&gpsBuf, 0x0003, 2, 2, uint32('E'))
	writeEntry(&gpsBuf, 0x0004, 5, 3, lonOff)
	_ = binary.Write(&gpsBuf, binary.LittleEndian, uint32(0))
	extra.Write(gpsBuf.Bytes())

	_ = binary.Write(&buf, binary.LittleEndian, uint16(ifd0Count))
	writeEntry(&buf, 0x010F, 2, 6, makeOff)
	writeEntry(&buf, 0x0110, 2, 14, modelOff)
	writeEntry(&buf, 0x0112, 3, 1, 6) // rotate 90 CW
	writeEntry(&buf, 0x8769, 4, 1, exifIFDOff)
	writeEntry(&buf, 0x8825, 4, 1, gpsIFDOff)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	buf.Write(extra.Bytes())
	return buf.Bytes()
}

func injectJPEGExif(t *testing.T, jpegBytes, tiff []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	out.Write(jpegBytes[:2]) // SOI
	payload := append([]byte("Exif\x00\x00"), tiff...)
	out.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, uint16(len(payload)+2))
	out.Write(payload)
	out.Write(jpegBytes[2:])
	return out.Bytes()
}

func TestExtractExifJPEGAndPNG(t *testing.T) {
	dir := t.TempDir()
	tiff := buildTestTIFF()

	// JPEG with APP1 EXIF
	var rawJPEG bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 600, 400))
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	if err := jpeg.Encode(&rawJPEG, img, nil); err != nil {
		t.Fatal(err)
	}
	jpgPath := filepath.Join(dir, "exif.jpg")
	if err := os.WriteFile(jpgPath, injectJPEGExif(t, rawJPEG.Bytes(), tiff), 0o644); err != nil {
		t.Fatal(err)
	}
	ex := ExtractExif(jpgPath)
	if ex.Make != "Apple" || ex.Model != "iPhone 16 Pro" || ex.Orientation != 6 {
		t.Fatalf("unexpected camera/orientation: %+v", ex)
	}
	if ex.TakenAt.Year() != 2025 || ex.TakenAt.Month() != time.June || ex.TimeZone != "+08:00" {
		t.Fatalf("unexpected TakenAt: %+v", ex)
	}
	if ex.Latitude == nil || *ex.Latitude < 31.2 || *ex.Latitude > 31.3 {
		t.Fatalf("unexpected latitude: %v", ex.Latitude)
	}
	if ex.Longitude == nil || *ex.Longitude < 121.4 || *ex.Longitude > 121.5 {
		t.Fatalf("unexpected longitude: %v", ex.Longitude)
	}
	if ex.ISO == nil || *ex.ISO != 200 {
		t.Fatalf("unexpected ISO: %v", ex.ISO)
	}

	// PNG with eXIf chunk
	var rawPNG bytes.Buffer
	if err := png.Encode(&rawPNG, img); err != nil {
		t.Fatal(err)
	}
	pb := rawPNG.Bytes()
	// Insert eXIf chunk right before IEND (last 12 bytes).
	var pngOut bytes.Buffer
	pngOut.Write(pb[:len(pb)-12])
	_ = binary.Write(&pngOut, binary.BigEndian, uint32(len(tiff)))
	pngOut.WriteString("eXIf")
	pngOut.Write(tiff)
	_ = binary.Write(&pngOut, binary.BigEndian, uint32(0)) // dummy CRC (skipped by reader)
	pngOut.Write(pb[len(pb)-12:])
	pngPath := filepath.Join(dir, "exif.png")
	if err := os.WriteFile(pngPath, pngOut.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	exPNG := ExtractExif(pngPath)
	if exPNG.Model != "iPhone 16 Pro" || exPNG.TakenAt.Year() != 2025 {
		t.Fatalf("PNG EXIF failed: %+v", exPNG)
	}

	// Verify orientation=6 swaps 600x400 to 400x600 when generating thumbnails.
	thumbPath := filepath.Join(dir, "thumb.jpg")
	previewPath := filepath.Join(dir, "preview.jpg")
	w, h, err := generateNativeThumbnails(jpgPath, thumbPath, previewPath, ex.Orientation)
	if err != nil {
		t.Fatal(err)
	}
	if w != 400 || h != 600 {
		t.Fatalf("expected oriented dims 400x600, got %dx%d", w, h)
	}
}

func TestFFmpegFallbackAndRetry(t *testing.T) {
	dir := t.TempDir()
	orig := filepath.Join(dir, "clip.mov")
	_ = os.WriteFile(orig, []byte("fake-mov"), 0o644)

	var calls [][]string
	proc := NewProcessor(nil, ProcessorOptions{
		Workers:    1,
		FFmpegPath: "mock-ffmpeg",
		ThumbsDir:  filepath.Join(dir, "thumbs"),
		FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
			calls = append(calls, append([]string{bin}, args...))
			if len(calls) == 1 {
				// Simulate short clip failing at -ss 00:00:01.
				return errors.New("seek past EOF")
			}
			// Write valid tiny JPEG to the output path (last arg).
			var buf bytes.Buffer
			_ = jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 120, 80)), nil)
			return os.WriteFile(args[len(args)-1], buf.Bytes(), 0o644)
		},
	})
	defer proc.Close()

	thumbAbs := filepath.Join(dir, "thumbs", "t.jpg")
	previewAbs := filepath.Join(dir, "thumbs", "p.jpg")
	_ = os.MkdirAll(filepath.Dir(thumbAbs), 0o755)
	w, h, err := proc.generateWithFFmpeg("VIDEO", orig, thumbAbs, previewAbs)
	if err != nil {
		t.Fatalf("expected retry at t=0 to succeed, got: %v", err)
	}
	if len(calls) != 3 {
		t.Fatalf("expected 3 ffmpeg calls (preview -ss 1, preview retry, thumb), got %d", len(calls))
	}
	if w != 120 || h != 80 {
		t.Fatalf("expected 120x80 preview dims, got %dx%d", w, h)
	}
}

func TestFFmpegVideoFiltergraphConflictFallback(t *testing.T) {
	hasArg := func(args []string, target string) bool {
		for _, arg := range args {
			if arg == target {
				return true
			}
		}
		return false
	}
	writeJPEG := func(path string, w, h int) error {
		var buf bytes.Buffer
		_ = jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h)), nil)
		return os.WriteFile(path, buf.Bytes(), 0o644)
	}

	t.Run("first_call_conflict_skips_vf_retry", func(t *testing.T) {
		dir := t.TempDir()
		orig := filepath.Join(dir, "IMG_1237.MOV")
		_ = os.WriteFile(orig, []byte("fake-heic-grid"), 0o644)

		var calls [][]string
		proc := NewProcessor(nil, ProcessorOptions{
			Workers:    1,
			FFmpegPath: "mock-ffmpeg",
			ThumbsDir:  filepath.Join(dir, "thumbs"),
			FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
				calls = append(calls, append([]string{bin}, args...))
				if len(calls) == 1 {
					return errors.New("exit status 234: Simple and complex filtering cannot be used together for the same stream")
				}
				return writeJPEG(args[len(args)-1], 1800, 1200)
			},
		})
		defer proc.Close()

		thumbAbs := filepath.Join(dir, "thumbs", "t.jpg")
		previewAbs := filepath.Join(dir, "thumbs", "p.jpg")
		_ = os.MkdirAll(filepath.Dir(thumbAbs), 0o755)
		w, h, err := proc.generateWithFFmpeg("VIDEO", orig, thumbAbs, previewAbs)
		if err != nil {
			t.Fatalf("expected two-step fallback to succeed, got: %v", err)
		}
		if len(calls) != 2 {
			t.Fatalf("expected 2 ffmpeg calls (seek -vf, two-step no -vf), got %d: %v", len(calls), calls)
		}
		if !hasArg(calls[0], "-ss") || !hasArg(calls[0], "-vf") {
			t.Fatalf("expected first call to include -ss and -vf, got %v", calls[0])
		}
		if hasArg(calls[1], "-vf") || hasArg(calls[1], "-ss") {
			t.Fatalf("expected fallback call without -vf or -ss, got %v", calls[1])
		}
		if w != 1800 || h != 1200 {
			t.Fatalf("expected 1800x1200 dims, got %dx%d", w, h)
		}
		pf, err := os.Open(previewAbs)
		if err != nil {
			t.Fatalf("open preview: %v", err)
		}
		defer pf.Close()
		if cfg, _, err := image.DecodeConfig(pf); err != nil || cfg.Width != 1440 || cfg.Height != 960 {
			t.Fatalf("unexpected preview config: %+v err=%v", cfg, err)
		}
		tf, err := os.Open(thumbAbs)
		if err != nil {
			t.Fatalf("open thumb: %v", err)
		}
		defer tf.Close()
		if cfg, _, err := image.DecodeConfig(tf); err != nil || cfg.Width != 375 || cfg.Height != 250 {
			t.Fatalf("unexpected thumb config: %+v err=%v", cfg, err)
		}
	})

	t.Run("retry_conflict_falls_back_to_two_step", func(t *testing.T) {
		dir := t.TempDir()
		orig := filepath.Join(dir, "IMG_1238.MOV")
		_ = os.WriteFile(orig, []byte("fake-heic-grid"), 0o644)

		var calls [][]string
		proc := NewProcessor(nil, ProcessorOptions{
			Workers:    1,
			FFmpegPath: "mock-ffmpeg",
			ThumbsDir:  filepath.Join(dir, "thumbs"),
			FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
				calls = append(calls, append([]string{bin}, args...))
				switch len(calls) {
				case 1:
					return errors.New("seek past EOF")
				case 2:
					return errors.New("Simple and complex filtering cannot be used together for the same stream")
				default:
					return writeJPEG(args[len(args)-1], 1800, 1200)
				}
			},
		})
		defer proc.Close()

		thumbAbs := filepath.Join(dir, "thumbs", "t.jpg")
		previewAbs := filepath.Join(dir, "thumbs", "p.jpg")
		_ = os.MkdirAll(filepath.Dir(thumbAbs), 0o755)
		w, h, err := proc.generateWithFFmpeg("VIDEO", orig, thumbAbs, previewAbs)
		if err != nil {
			t.Fatalf("expected two-step fallback after retry conflict to succeed, got: %v", err)
		}
		if len(calls) != 3 {
			t.Fatalf("expected 3 ffmpeg calls (seek -vf, t=0 -vf, two-step no -vf), got %d: %v", len(calls), calls)
		}
		if hasArg(calls[2], "-vf") || hasArg(calls[2], "-ss") {
			t.Fatalf("expected fallback call without -vf or -ss, got %v", calls[2])
		}
		if w != 1800 || h != 1200 {
			t.Fatalf("expected 1800x1200 dims, got %dx%d", w, h)
		}
	})

	t.Run("normal_errors_do_not_fallback", func(t *testing.T) {
		dir := t.TempDir()
		orig := filepath.Join(dir, "corrupt.mov")
		_ = os.WriteFile(orig, []byte("bad"), 0o644)

		var calls [][]string
		proc := NewProcessor(nil, ProcessorOptions{
			Workers:    1,
			FFmpegPath: "mock-ffmpeg",
			ThumbsDir:  filepath.Join(dir, "thumbs"),
			FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
				calls = append(calls, append([]string{bin}, args...))
				return errors.New("moov atom not found")
			},
		})
		defer proc.Close()

		thumbAbs := filepath.Join(dir, "thumbs", "t.jpg")
		previewAbs := filepath.Join(dir, "thumbs", "p.jpg")
		_ = os.MkdirAll(filepath.Dir(thumbAbs), 0o755)
		if _, _, err := proc.generateWithFFmpeg("VIDEO", orig, thumbAbs, previewAbs); err == nil {
			t.Fatal("expected error for corrupt video")
		}
		if len(calls) != 2 {
			t.Fatalf("expected 2 ffmpeg calls without two-step fallback, got %d: %v", len(calls), calls)
		}
	})
}

func TestFFmpegImageTwoStep(t *testing.T) {
	for _, filename := range []string{"IMG_0001.HEIC", "tiled.avif", "photo.jxl"} {
		t.Run(filename, func(t *testing.T) {
			dir := t.TempDir()
			orig := filepath.Join(dir, filename)
			_ = os.WriteFile(orig, []byte("fake-image"), 0o644)

			var calls [][]string
			proc := NewProcessor(nil, ProcessorOptions{
				Workers:    1,
				FFmpegPath: "mock-ffmpeg",
				ThumbsDir:  filepath.Join(dir, "thumbs"),
				FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
					calls = append(calls, append([]string{bin}, args...))
					var buf bytes.Buffer
					_ = jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1800, 1200)), nil)
					return os.WriteFile(args[len(args)-1], buf.Bytes(), 0o644)
				},
			})
			defer proc.Close()

			thumbAbs := filepath.Join(dir, "thumbs", "t.jpg")
			previewAbs := filepath.Join(dir, "thumbs", "p.jpg")
			_ = os.MkdirAll(filepath.Dir(thumbAbs), 0o755)
			w, h, err := proc.generateWithFFmpeg("IMAGE", orig, thumbAbs, previewAbs)
			if err != nil {
				t.Fatalf("expected two-step generation for %s to succeed, got: %v", filename, err)
			}
			if len(calls) != 1 {
				t.Fatalf("expected 1 ffmpeg decode call for %s, got %d", filename, len(calls))
			}
			for _, arg := range calls[0] {
				if arg == "-vf" {
					t.Fatalf("%s decode call must not pass -vf: %v", filename, calls[0])
				}
			}
			if w != 1800 || h != 1200 {
				t.Fatalf("expected 1800x1200 dims, got %dx%d", w, h)
			}
			if _, err := os.Stat(previewAbs + ".decoded.jpg"); !os.IsNotExist(err) {
				t.Fatalf("expected decoded temp file removed, err=%v", err)
			}
			pf, err := os.Open(previewAbs)
			if err != nil {
				t.Fatalf("open preview: %v", err)
			}
			defer pf.Close()
			if cfg, _, err := image.DecodeConfig(pf); err != nil || cfg.Width != 1440 || cfg.Height != 960 {
				t.Fatalf("unexpected preview config: %+v err=%v", cfg, err)
			}
			tf, err := os.Open(thumbAbs)
			if err != nil {
				t.Fatalf("open thumb: %v", err)
			}
			defer tf.Close()
			if cfg, _, err := image.DecodeConfig(tf); err != nil || cfg.Width != 375 || cfg.Height != 250 {
				t.Fatalf("unexpected thumb config: %+v err=%v", cfg, err)
			}
		})
	}
}

func TestProcessorEnqueueBlocking(t *testing.T) {
	dir := t.TempDir()
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan string, 10)
	seen := make(map[string]bool)

	proc := NewProcessor(nil, ProcessorOptions{
		Workers:    1,
		QueueSize:  1,
		FFmpegPath: "mock-ffmpeg",
		ThumbsDir:  filepath.Join(dir, "thumbs"),
		FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
			base := filepath.Base(args[len(args)-1])
			if strings.HasPrefix(base, "job1_preview.jpg") {
				select {
				case <-started:
				default:
					close(started)
				}
				<-release
			}
			// Deduplicate t=0 retry calls for the same video asset despite unique temp suffixes.
			key, _, _ := strings.Cut(base, ".jpg")
			if !seen[key] {
				seen[key] = true
				done <- key
			}
			return errors.New("stop early")
		},
	})
	defer proc.Close()

	// Job 1 occupies the worker; Job 2 fills the size-1 channel.
	if !proc.EnqueueBlocking(context.Background(), Job{AssetID: "job1", AssetType: "VIDEO", OrigPath: "a.mp4"}) {
		t.Fatal("job1 enqueue failed")
	}
	<-started
	if !proc.EnqueueBlocking(context.Background(), Job{AssetID: "job2", AssetType: "VIDEO", OrigPath: "b.mp4"}) {
		t.Fatal("job2 enqueue failed")
	}

	// Job 3 must fail fast when its context is canceled while the queue is full.
	cancelCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if proc.EnqueueBlocking(cancelCtx, Job{AssetID: "job-canceled", AssetType: "VIDEO", OrigPath: "c.mp4"}) {
		t.Fatal("expected canceled enqueue to return false")
	}

	// Job 3 with live context blocks until worker consumes Job 1 and frees a slot.
	enqueued := make(chan bool, 1)
	go func() {
		enqueued <- proc.EnqueueBlocking(context.Background(), Job{AssetID: "job3", AssetType: "VIDEO", OrigPath: "d.mp4"})
	}()

	select {
	case ok := <-enqueued:
		t.Fatalf("job3 should have blocked on full queue, returned %v", ok)
	case <-time.After(30 * time.Millisecond):
	}

	close(release)
	if !<-enqueued {
		t.Fatal("job3 should succeed after worker drains")
	}
	for i := 0; i < 3; i++ {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for job %d to execute", i+1)
		}
	}

	// Calling Close must unblock a waiter promptly without deadlocking.
	stuckStarted := make(chan struct{})
	stuckRelease := make(chan struct{})
	proc2 := NewProcessor(nil, ProcessorOptions{
		Workers:    1,
		QueueSize:  1,
		FFmpegPath: "mock-ffmpeg",
		ThumbsDir:  filepath.Join(dir, "thumbs2"),
		FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
			select {
			case <-stuckStarted:
			default:
				close(stuckStarted)
			}
			<-stuckRelease
			return errors.New("stop")
		},
	})
	proc2.EnqueueBlocking(context.Background(), Job{AssetID: "s1", AssetType: "VIDEO", OrigPath: "1.mp4"})
	<-stuckStarted
	proc2.EnqueueBlocking(context.Background(), Job{AssetID: "s2", AssetType: "VIDEO", OrigPath: "2.mp4"})

	blockedRes := make(chan bool, 1)
	go func() {
		blockedRes <- proc2.EnqueueBlocking(context.Background(), Job{AssetID: "s3", AssetType: "VIDEO", OrigPath: "3.mp4"})
	}()
	time.Sleep(20 * time.Millisecond)

	closedDone := make(chan struct{})
	go func() {
		proc2.Close()
		close(closedDone)
	}()
	select {
	case ok := <-blockedRes:
		if ok {
			t.Fatal("expected blocked enqueue to return false on Close")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("EnqueueBlocking did not unblock on Close")
	}
	close(stuckRelease)
	select {
	case <-closedDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not finish")
	}
}

func buildSyntheticMP4(version byte, timescale uint32, duration uint64, mdatFirst, useLargeBox bool) []byte {
	box := func(typ string, payload []byte) []byte {
		var b bytes.Buffer
		if useLargeBox {
			_ = binary.Write(&b, binary.BigEndian, uint32(1))
			b.WriteString(typ)
			_ = binary.Write(&b, binary.BigEndian, uint64(len(payload)+16))
		} else {
			_ = binary.Write(&b, binary.BigEndian, uint32(len(payload)+8))
			b.WriteString(typ)
		}
		b.Write(payload)
		return b.Bytes()
	}

	var mvhd bytes.Buffer
	mvhd.WriteByte(version)
	mvhd.Write([]byte{0, 0, 0}) // flags
	if version == 0 {
		_ = binary.Write(&mvhd, binary.BigEndian, uint32(0))        // creation_time
		_ = binary.Write(&mvhd, binary.BigEndian, uint32(0))        // modification_time
		_ = binary.Write(&mvhd, binary.BigEndian, timescale)        // timescale
		_ = binary.Write(&mvhd, binary.BigEndian, uint32(duration)) // duration
		mvhd.Write(make([]byte, 4))
	} else {
		_ = binary.Write(&mvhd, binary.BigEndian, uint64(0)) // creation_time
		_ = binary.Write(&mvhd, binary.BigEndian, uint64(0)) // modification_time
		_ = binary.Write(&mvhd, binary.BigEndian, timescale) // timescale
		_ = binary.Write(&mvhd, binary.BigEndian, duration)  // duration
		mvhd.Write(make([]byte, 4))
	}

	ftyp := box("ftyp", []byte("qt  \x00\x00\x00\x00qt  "))
	moov := box("moov", box("mvhd", mvhd.Bytes()))
	mdat := box("mdat", make([]byte, 128))

	var out bytes.Buffer
	out.Write(ftyp)
	if mdatFirst {
		out.Write(mdat)
		out.Write(moov)
	} else {
		out.Write(moov)
		out.Write(mdat)
	}
	return out.Bytes()
}

func TestReadMP4DurationMS(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want int64
	}{
		{name: "v0_1s_faststart", data: buildSyntheticMP4(0, 1000, 1000, false, false), want: 1000},
		{name: "v0_30s_mdat_first", data: buildSyntheticMP4(0, 600, 18000, true, false), want: 30000},
		{name: "v1_2_5s_largebox", data: buildSyntheticMP4(1, 1000, 2500, true, true), want: 2500},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReadMP4DurationMS(bytes.NewReader(tc.data), int64(len(tc.data)))
			if err != nil {
				t.Fatalf("ReadMP4DurationMS error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("expected %dms, got %dms", tc.want, got)
			}
			p := filepath.Join(t.TempDir(), tc.name+".mov")
			if err := os.WriteFile(p, tc.data, 0o644); err != nil {
				t.Fatal(err)
			}
			gotFile, err := ProbeMP4DurationMS(p)
			if err != nil || gotFile != tc.want {
				t.Fatalf("ProbeMP4DurationMS got %dms err=%v, want %dms", gotFile, err, tc.want)
			}
		})
	}

	t.Run("invalid_inputs", func(t *testing.T) {
		for _, bad := range [][]byte{
			nil,
			[]byte("not-an-mp4"),
			{0, 0, 0, 4, 'm', 'o', 'o', 'v'},
			{0, 0, 0, 99, 'm', 'o', 'o', 'v'},
			buildSyntheticMP4(0, 1000, math.MaxUint32, false, false),
			buildSyntheticMP4(1, 1000, math.MaxUint64, false, false),
			buildSyntheticMP4(1, 1, 18446744073709552, false, false),
		} {
			if _, err := ReadMP4DurationMS(bytes.NewReader(bad), int64(len(bad))); err == nil {
				t.Fatalf("expected error for invalid MP4 (len=%d)", len(bad))
			}
		}
	})
}

func TestGenerateLiveMP4ArgsAndCleanup(t *testing.T) {
	if got := LivePlaybackFileName("asset-123"); got != "asset-123_live.mp4" {
		t.Fatalf("LivePlaybackFileName got %q, want %q", got, "asset-123_live.mp4")
	}

	dir := t.TempDir()
	orig := filepath.Join(dir, "clip.mov")
	_ = os.WriteFile(orig, []byte("fake-mov"), 0o644)
	thumbs := filepath.Join(dir, "thumbs")
	_ = os.MkdirAll(thumbs, 0o755)
	destAbs := filepath.Join(thumbs, LivePlaybackFileName("asset-123"))

	var gotArgs []string
	var createdTmp string
	proc := NewProcessor(nil, ProcessorOptions{
		Workers:    1,
		FFmpegPath: "mock-ffmpeg",
		ThumbsDir:  thumbs,
		FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
			gotArgs = append([]string(nil), args...)
			out := args[len(args)-1]
			base := filepath.Base(out)
			if !strings.HasPrefix(base, "asset-123_live.mp4.") || !strings.HasSuffix(base, ".tmp") {
				t.Errorf("expected temp output matching asset-123_live.mp4.*.tmp, got %q", out)
			}
			createdTmp = out
			return os.WriteFile(out, []byte("mp4-data"), 0o644)
		},
	})
	defer proc.Close()

	if err := proc.generateLiveMP4(orig, destAbs); err != nil {
		t.Fatalf("generateLiveMP4 failed: %v", err)
	}
	hasPair := func(k, v string) bool {
		for i := 0; i+1 < len(gotArgs); i++ {
			if gotArgs[i] == k && gotArgs[i+1] == v {
				return true
			}
		}
		return false
	}
	if !hasPair("-movflags", "+faststart") || !hasPair("-f", "mp4") {
		t.Fatalf("missing -movflags +faststart or -f mp4 in args: %v", gotArgs)
	}
	if data, err := os.ReadFile(destAbs); err != nil || string(data) != "mp4-data" {
		t.Fatalf("expected renamed live mp4 at %s, got %q err=%v", destAbs, string(data), err)
	}
	if _, err := os.Stat(createdTmp); !os.IsNotExist(err) {
		t.Fatalf("expected temp file removed after rename, err=%v", err)
	}

	// Failure removes .tmp and leaves no final file.
	failDest := filepath.Join(thumbs, LivePlaybackFileName("asset-fail"))
	failProc := NewProcessor(nil, ProcessorOptions{
		Workers:    1,
		FFmpegPath: "mock-ffmpeg",
		ThumbsDir:  thumbs,
		FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
			_ = os.WriteFile(args[len(args)-1], []byte("partial"), 0o644)
			return errors.New("encode failed")
		},
	})
	defer failProc.Close()
	if err := failProc.generateLiveMP4(orig, failDest); err == nil {
		t.Fatal("expected error on ffmpeg failure")
	}
	if _, err := os.Stat(failDest); !os.IsNotExist(err) {
		t.Fatalf("expected %s cleaned up on failure, err=%v", failDest, err)
	}
	if leftovers, err := filepath.Glob(filepath.Join(thumbs, "*.tmp")); err != nil || len(leftovers) != 0 {
		t.Fatalf("expected no leftover *.tmp files, got %v err=%v", leftovers, err)
	}
}

func TestGenerateLiveMP4ConcurrentWorkersUseUniqueTempFiles(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "lumajar.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	user, err := store.CreateUser(ctx, "race@example.com", "Race", "hash", true)
	if err != nil {
		t.Fatal(err)
	}
	nowStr := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	asset, _, err := store.CreateAsset(ctx, db.Asset{
		OwnerID:          user.ID,
		Type:             "VIDEO",
		OriginalPath:     "2026/12/race.mov",
		OriginalFileName: "race.mov",
		Checksum:         []byte("01234567890123456789"),
		FileCreatedAt:    nowStr,
		FileModifiedAt:   nowStr,
		LocalDateTime:    nowStr,
		Visibility:       "hidden",
	}, db.AssetExif{})
	if err != nil {
		t.Fatal(err)
	}

	orig := filepath.Join(dir, "race.mov")
	if err := os.WriteFile(orig, []byte("fake-mov"), 0o644); err != nil {
		t.Fatal(err)
	}
	thumbs := filepath.Join(dir, "thumbs")
	var mu sync.Mutex
	var tmpPaths []string
	bothEntered := make(chan struct{})
	seen := make(map[string]bool)

	proc := NewProcessor(store, ProcessorOptions{
		Workers:    2,
		FFmpegPath: "mock-ffmpeg",
		ThumbsDir:  thumbs,
		FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
			out := args[len(args)-1]
			if !strings.HasSuffix(out, ".tmp") {
				// Skip thumb/preview work so both workers arrive directly at generateLiveMP4.
				return errors.New("skip thumb")
			}
			mu.Lock()
			tmpPaths = append(tmpPaths, out)
			if len(tmpPaths) == 2 {
				close(bothEntered)
			}
			mu.Unlock()

			select {
			case <-bothEntered:
			case <-time.After(3 * time.Second):
				return errors.New("barrier timeout waiting for second worker")
			}
			if err := os.WriteFile(out, []byte("mp4-data"), 0o644); err != nil {
				return err
			}
			return nil
		},
	})

	job := Job{AssetID: asset.ID, AssetType: "VIDEO", OrigPath: orig, GenerateLiveMP4: true}
	if !proc.Enqueue(job) || !proc.Enqueue(job) {
		t.Fatal("failed to enqueue concurrent jobs")
	}
	proc.Close()

	if len(tmpPaths) != 2 {
		t.Fatalf("expected 2 concurrent live mp4 ffmpeg calls, got %d (%v)", len(tmpPaths), tmpPaths)
	}
	for _, p := range tmpPaths {
		if seen[p] {
			t.Fatalf("concurrent workers reused same temp path %q: %v", p, tmpPaths)
		}
		seen[p] = true
	}

	destAbs := filepath.Join(thumbs, LivePlaybackFileName(asset.ID))
	if data, err := os.ReadFile(destAbs); err != nil || string(data) != "mp4-data" {
		t.Fatalf("expected final live mp4 at %s, got %q err=%v", destAbs, string(data), err)
	}
	if leftovers, err := filepath.Glob(filepath.Join(thumbs, "*.tmp")); err != nil || len(leftovers) != 0 {
		t.Fatalf("expected no leftover *.tmp files, got %v err=%v", leftovers, err)
	}
}

func refApplyOrientation(src image.Image, orient int) image.Image {
	if orient <= 1 || orient > 8 {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	var dst *image.RGBA
	switch orient {
	case 2, 3, 4:
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
	case 5, 6, 7, 8:
		dst = image.NewRGBA(image.Rect(0, 0, h, w))
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := src.At(b.Min.X+x, b.Min.Y+y)
			switch orient {
			case 2:
				dst.Set(w-1-x, y, c)
			case 3:
				dst.Set(w-1-x, h-1-y, c)
			case 4:
				dst.Set(x, h-1-y, c)
			case 5:
				dst.Set(y, x, c)
			case 6:
				dst.Set(h-1-y, x, c)
			case 7:
				dst.Set(h-1-y, w-1-x, c)
			case 8:
				dst.Set(y, w-1-x, c)
			}
		}
	}
	return dst
}

func assertImagesEqual(t *testing.T, label string, got, want image.Image) {
	t.Helper()
	gb, wb := got.Bounds(), want.Bounds()
	if gb.Dx() != wb.Dx() || gb.Dy() != wb.Dy() {
		t.Fatalf("%s bounds mismatch: got %v want %v", label, gb, wb)
	}
	for y := 0; y < wb.Dy(); y++ {
		for x := 0; x < wb.Dx(); x++ {
			gr, gg, gbl, ga := got.At(gb.Min.X+x, gb.Min.Y+y).RGBA()
			wr, wg, wbl, wa := want.At(wb.Min.X+x, wb.Min.Y+y).RGBA()
			if gr != wr || gg != wg || gbl != wbl || ga != wa {
				t.Fatalf("%s pixel (%d,%d) mismatch: got (%d,%d,%d,%d) want (%d,%d,%d,%d)",
					label, x, y, gr, gg, gbl, ga, wr, wg, wbl, wa)
			}
		}
	}
}

func TestTransformImageFastPathEquivalence(t *testing.T) {
	const w, h = 7, 5
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	nrgba := image.NewNRGBA(image.Rect(0, 0, w, h))
	gray := image.NewGray(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			r := uint8((x*37 + y*17) & 0xff)
			g := uint8((x*13 + y*53) & 0xff)
			b := uint8((x*71 + y*29) & 0xff)
			rgba.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
			nrgba.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: 255})
			gray.SetGray(x, y, color.Gray{Y: r})
		}
	}
	subRGBA := rgba.SubImage(image.Rect(1, 1, 6, 4))
	subNRGBA := nrgba.SubImage(image.Rect(1, 1, 6, 4))

	cases := []struct {
		name string
		img  image.Image
	}{
		{"rgba", rgba},
		{"rgba-sub", subRGBA},
		{"nrgba", nrgba},
		{"nrgba-sub", subNRGBA},
		{"gray", gray},
	}

	for _, tc := range cases {
		for orient := 1; orient <= 8; orient++ {
			want := refApplyOrientation(tc.img, orient)
			if orient == 1 {
				want = tc.img
			}
			got := applyOrientation(tc.img, orient)
			assertImagesEqual(t, tc.name+"/orient="+string(rune('0'+orient)), got, want)
		}
		for _, angle := range []int{90, 180, 270} {
			var orient int
			switch angle {
			case 90:
				orient = 6
			case 180:
				orient = 3
			case 270:
				orient = 8
			}
			assertImagesEqual(t, tc.name+"/rotate", rotateImageCW(tc.img, angle), refApplyOrientation(tc.img, orient))
		}
		assertImagesEqual(t, tc.name+"/mirror-h", mirrorImage(tc.img, "horizontal"), refApplyOrientation(tc.img, 2))
		assertImagesEqual(t, tc.name+"/mirror-v", mirrorImage(tc.img, "vertical"), refApplyOrientation(tc.img, 4))
	}

	// Semi-transparent NRGBA preserves un-premultiplied channel precision without RGBA rounding loss.
	semi := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	semi.SetNRGBA(0, 0, color.NRGBA{R: 100, G: 150, B: 200, A: 128})
	semi.SetNRGBA(1, 0, color.NRGBA{R: 10, G: 20, B: 30, A: 64})
	gotSemi, ok := mirrorImage(semi, "horizontal").(*image.NRGBA)
	if !ok {
		t.Fatalf("expected *image.NRGBA output for *image.NRGBA input")
	}
	if gotSemi.NRGBAAt(1, 0) != (color.NRGBA{R: 100, G: 150, B: 200, A: 128}) {
		t.Fatalf("semi-transparent NRGBA pixel altered: %+v", gotSemi.NRGBAAt(1, 0))
	}
}

func TestCascadeScalingAvoidsPanoramaUpscale(t *testing.T) {
	dir := t.TempDir()
	panoPath := filepath.Join(dir, "pano.png")
	pano := image.NewRGBA(image.Rect(0, 0, 4000, 500))
	f, err := os.Create(panoPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, pano); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	thumbPath := filepath.Join(dir, "pano_thumb.jpg")
	previewPath := filepath.Join(dir, "pano_preview.jpg")
	w, h, err := generateNativeThumbnails(panoPath, thumbPath, previewPath, 1)
	if err != nil || w != 4000 || h != 500 {
		t.Fatalf("generateNativeThumbnails pano: %dx%d err=%v", w, h, err)
	}
	tf, err := os.Open(thumbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer tf.Close()
	if cfg, _, err := image.DecodeConfig(tf); err != nil || cfg.Width != 2000 || cfg.Height != 250 {
		t.Fatalf("expected panorama thumb 2000x250, got %+v err=%v", cfg, err)
	}
	pf, err := os.Open(previewPath)
	if err != nil {
		t.Fatal(err)
	}
	defer pf.Close()
	if cfg, _, err := image.DecodeConfig(pf); err != nil || cfg.Width != 1440 || cfg.Height != 180 {
		t.Fatalf("expected panorama preview 1440x180, got %+v err=%v", cfg, err)
	}
}

func TestGenerateWithFFmpegTempFilesNoCollision(t *testing.T) {
	dir := t.TempDir()
	thumbs := filepath.Join(dir, "thumbs")
	orig := filepath.Join(dir, "clip.mp4")
	if err := os.WriteFile(orig, []byte("vid"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(thumbs, 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var previewOuts []string
	bothEntered := make(chan struct{})
	validJPG := bytes.Buffer{}
	_ = jpeg.Encode(&validJPG, image.NewRGBA(image.Rect(0, 0, 120, 80)), nil)

	proc := NewProcessor(nil, ProcessorOptions{
		Workers:    2,
		FFmpegPath: "mock-ffmpeg",
		ThumbsDir:  thumbs,
		FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
			out := args[len(args)-1]
			if strings.Contains(filepath.Base(out), ".preview.") {
				mu.Lock()
				previewOuts = append(previewOuts, out)
				if len(previewOuts) == 2 {
					close(bothEntered)
				}
				mu.Unlock()
				select {
				case <-bothEntered:
				case <-time.After(3 * time.Second):
					return errors.New("barrier timeout")
				}
			}
			return os.WriteFile(out, validJPG.Bytes(), 0o644)
		},
	})
	defer proc.Close()

	thumbAbs := filepath.Join(thumbs, "a_thumb.jpg")
	previewAbs := filepath.Join(thumbs, "a_preview.jpg")
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := proc.generateWithFFmpeg("VIDEO", orig, thumbAbs, previewAbs)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent generateWithFFmpeg failed: %v", err)
		}
	}
	if len(previewOuts) != 2 || previewOuts[0] == previewOuts[1] {
		t.Fatalf("expected 2 distinct preview temp paths, got %v", previewOuts)
	}
	for _, pat := range []string{"*.preview.*", "*.thumb.*", "*.decoded.*"} {
		if left, err := filepath.Glob(filepath.Join(thumbs, pat)); err != nil || len(left) != 0 {
			t.Fatalf("leftover temp files matching %s: %v err=%v", pat, left, err)
		}
	}
}

func TestJobSkipExifExtractPreservesOrientationAndExistingExif(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := context.Background()
	user, err := store.CreateUser(ctx, "exif@example.com", "Exif", "hash", true)
	if err != nil {
		t.Fatal(err)
	}
	jpgPath := filepath.Join(dir, "oriented.jpg")
	writeOrientedTestJPEG(t, jpgPath, 600, 400, 6)

	ts := "2026-12-01T10:00:00Z"
	asset, _, err := store.CreateAsset(ctx, db.Asset{
		OwnerID: user.ID, Type: "IMAGE", OriginalPath: "2026/12/oriented.jpg", OriginalFileName: "oriented.jpg",
		Checksum: []byte("01234567890123456789"), FileCreatedAt: ts, FileModifiedAt: ts, LocalDateTime: ts, Visibility: "timeline",
	}, db.AssetExif{Make: "PresetMake", Model: "PresetModel"})
	if err != nil {
		t.Fatal(err)
	}

	thumbs := filepath.Join(dir, "thumbs")
	proc := NewProcessor(store, ProcessorOptions{Workers: 1, ThumbsDir: thumbs})
	if !proc.Enqueue(Job{
		AssetID:         asset.ID,
		OwnerID:         user.ID,
		AssetType:       "IMAGE",
		OrigPath:        jpgPath,
		SkipExifExtract: true,
		Orientation:     6,
	}) {
		t.Fatal("enqueue failed")
	}
	proc.Close()

	got, ex, _, err := store.GetAsset(ctx, asset.ID, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Width == nil || got.Height == nil || *got.Width != 400 || *got.Height != 600 {
		t.Fatalf("expected oriented 400x600 dims, got %v x %v", got.Width, got.Height)
	}
	if ex.Make != "PresetMake" || ex.Model != "PresetModel" {
		t.Fatalf("existing EXIF overwritten: %+v", ex)
	}
}

func TestCommitTempFileAndWriteJPEGDoNotSwallowOverwriteErrors(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "stale.jpg")
	if err := os.WriteFile(dest, []byte("stale-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Non-conflict rename error (missing source temp file) must never be swallowed even when
	// destAbsentBefore is true and dest is a non-empty regular file.
	if err := commitTempFile(filepath.Join(dir, "does-not-exist.tmp"), dest, true); err == nil {
		t.Fatal("expected non-conflict rename error to be returned")
	}

	if runtime.GOOS != "windows" {
		return
	}

	// On Windows, holding dest open prevents os.Rename from replacing it (ERROR_ACCESS_DENIED /
	// ERROR_SHARING_VIOLATION), reproducing a locked stale thumbnail file.
	holder, err := os.Open(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()

	// writeJPEG must return an error when overwriting a pre-existing locked file and clean up temps.
	if err := writeJPEG(image.NewRGBA(image.Rect(0, 0, 16, 16)), dest); err == nil {
		t.Fatal("expected writeJPEG to fail when overwriting locked pre-existing file")
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "stale-bytes" {
		t.Fatalf("expected stale file untouched, got %q err=%v", string(data), err)
	}
	if left, err := filepath.Glob(filepath.Join(dir, "*.tmp")); err != nil || len(left) != 0 {
		t.Fatalf("expected temp files cleaned up, got %v err=%v", left, err)
	}

	// commitTempFile with destAbsentBefore=false must propagate the conflict error.
	tmp := filepath.Join(dir, "new.tmp")
	if err := os.WriteFile(tmp, []byte("new-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := commitTempFile(tmp, dest, false); err == nil {
		t.Fatal("expected commitTempFile to return error when replacing pre-existing file fails")
	}

	// commitTempFile with destAbsentBefore=true tolerates the conflict error because a sibling
	// worker already created the non-empty destination file after this call began.
	if err := commitTempFile(tmp, dest, true); err != nil {
		t.Fatalf("expected commitTempFile to tolerate sibling creation race, got %v", err)
	}
}
