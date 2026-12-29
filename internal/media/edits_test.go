package media

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func makeQuadrantImage() *image.RGBA {
	// 4x2 image: left half red (255,0,0), right half blue (0,0,255); top-left corner green (0,255,0).
	img := image.NewRGBA(image.Rect(0, 0, 4, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 4; x++ {
			if x < 2 {
				img.SetRGBA(x, y, color.RGBA{R: 255, G: 0, B: 0, A: 255})
			} else {
				img.SetRGBA(x, y, color.RGBA{R: 0, G: 0, B: 255, A: 255})
			}
		}
	}
	img.SetRGBA(0, 0, color.RGBA{R: 0, G: 255, B: 0, A: 255})
	return img
}

func TestValidateEdits(t *testing.T) {
	if _, _, err := ValidateEdits(nil, 100, 100); !errors.Is(err, ErrInvalidEdit) {
		t.Fatalf("expected ErrInvalidEdit for empty actions, got %v", err)
	}
	tooMany := make([]EditAction, MaxEditActions+1)
	for i := range tooMany {
		tooMany[i] = EditAction{Action: "rotate", Rotate: &RotateParams{Angle: 0}}
	}
	if _, _, err := ValidateEdits(tooMany, 100, 100); !errors.Is(err, ErrInvalidEdit) {
		t.Fatalf("expected ErrInvalidEdit for >64 actions, got %v", err)
	}
	if _, _, err := ValidateEdits([]EditAction{
		{Action: "rotate", Rotate: &RotateParams{Angle: 45}},
	}, 100, 100); !errors.Is(err, ErrInvalidEdit) {
		t.Fatalf("expected ErrInvalidEdit for 45 degree rotate, got %v", err)
	}
	if _, _, err := ValidateEdits([]EditAction{
		{Action: "mirror", Mirror: &MirrorParams{Axis: "diagonal"}},
	}, 100, 100); !errors.Is(err, ErrInvalidEdit) {
		t.Fatalf("expected ErrInvalidEdit for bad mirror axis, got %v", err)
	}
	// Crop (10, 20, 80x50) -> rotate 90 CW (now 50x80) -> crop (0, 0, 50x60) -> valid (50x60).
	w, h, err := ValidateEdits([]EditAction{
		{Action: "crop", Crop: &CropParams{X: 10, Y: 20, Width: 80, Height: 50}},
		{Action: "rotate", Rotate: &RotateParams{Angle: 90}},
		{Action: "crop", Crop: &CropParams{X: 0, Y: 0, Width: 50, Height: 60}},
	}, 100, 100)
	if err != nil || w != 50 || h != 60 {
		t.Fatalf("expected 50x60, got %dx%d err=%v", w, h, err)
	}
	// Same sequence with crop width 51 after rotation exceeds swapped 50px width.
	if _, _, err := ValidateEdits([]EditAction{
		{Action: "crop", Crop: &CropParams{X: 10, Y: 20, Width: 80, Height: 50}},
		{Action: "rotate", Rotate: &RotateParams{Angle: 90}},
		{Action: "crop", Crop: &CropParams{X: 0, Y: 0, Width: 51, Height: 60}},
	}, 100, 100); !errors.Is(err, ErrInvalidEdit) {
		t.Fatalf("expected out-of-bounds crop after rotate error, got %v", err)
	}
}

func TestApplyEditsGeometry(t *testing.T) {
	src := makeQuadrantImage()

	// Rotate 90 CW: 4x2 -> 2x4; old (0,0) green moves to (1,0) top-right.
	r90, err := ApplyEdits(src, []EditAction{
		{Action: "rotate", Rotate: &RotateParams{Angle: 90}},
	})
	if err != nil {
		t.Fatalf("rotate 90 failed: %v", err)
	}
	if r90.Bounds().Dx() != 2 || r90.Bounds().Dy() != 4 {
		t.Fatalf("rotate 90 bounds got %v, want 2x4", r90.Bounds())
	}
	if _, g, _, _ := r90.At(1, 0).RGBA(); g>>8 != 255 {
		t.Fatalf("expected green pixel at (1,0) after 90 CW, got %v", r90.At(1, 0))
	}

	// Mirror horizontal: old (0,0) green moves to (3,0).
	mh, err := ApplyEdits(src, []EditAction{
		{Action: "mirror", Mirror: &MirrorParams{Axis: "horizontal"}},
	})
	if err != nil {
		t.Fatalf("mirror horizontal failed: %v", err)
	}
	if _, g, _, _ := mh.At(3, 0).RGBA(); g>>8 != 255 {
		t.Fatalf("expected green pixel at (3,0) after horizontal mirror, got %v", mh.At(3, 0))
	}

	// Mirror vertical: old (0,0) green moves to (0,1).
	mv, err := ApplyEdits(src, []EditAction{
		{Action: "mirror", Mirror: &MirrorParams{Axis: "vertical"}},
	})
	if err != nil {
		t.Fatalf("mirror vertical failed: %v", err)
	}
	if _, g, _, _ := mv.At(0, 1).RGBA(); g>>8 != 255 {
		t.Fatalf("expected green pixel at (0,1) after vertical mirror, got %v", mv.At(0, 1))
	}

	// Crop right half then rotate 270 CW: 2x2 -> 2x2, all blue.
	cb, err := ApplyEdits(src, []EditAction{
		{Action: "crop", Crop: &CropParams{X: 2, Y: 0, Width: 2, Height: 2}},
		{Action: "rotate", Rotate: &RotateParams{Angle: 270}},
	})
	if err != nil {
		t.Fatalf("crop+rotate 270 failed: %v", err)
	}
	_, _, bl, _ := cb.At(0, 0).RGBA()
	if bl>>8 != 255 {
		t.Fatalf("expected blue pixel after cropping right half, got %v", cb.At(0, 0))
	}
}

func writeOrientedTestJPEG(t *testing.T, path string, w, h int, orientation uint16) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 40, G: 120, B: 220, A: 255})
		}
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	// Minimal TIFF APP1 with Orientation tag (0x0112).
	var tiff bytes.Buffer
	tiff.WriteString("II")
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x002A))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(8))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(1))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x0112))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(3)) // SHORT
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(1))
	_ = binary.Write(&tiff, binary.LittleEndian, orientation)
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(0))

	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	var out bytes.Buffer
	raw := jpg.Bytes()
	out.Write(raw[:2]) // SOI
	out.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, uint16(len(payload)+2))
	out.Write(payload)
	out.Write(raw[2:])
	if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
		t.Fatalf("write jpeg: %v", err)
	}
	return out.Bytes()
}

func TestRenderEditedNativeEXIFOrientationAndFFmpegNoDoubleRotate(t *testing.T) {
	dir := t.TempDir()
	thumbsDir := filepath.Join(dir, "thumbs")

	// 1. Native JPEG: raw 600x400 with EXIF Orientation=6 -> oriented is 400x600.
	nativePath := filepath.Join(dir, "oriented.jpg")
	origBytes := writeOrientedTestJPEG(t, nativePath, 600, 400, 6)
	origSum := sha1.Sum(origBytes)

	proc := NewProcessor(nil, ProcessorOptions{ThumbsDir: thumbsDir})
	defer proc.Close()

	// Crop fits oriented 400x600 (height=550 would fail if unoriented 600x400 were used).
	deriv, err := proc.RenderEditedDerivatives(context.Background(), "asset-native", nativePath, []EditAction{
		{Action: "crop", Crop: &CropParams{X: 0, Y: 0, Width: 300, Height: 550}},
	})
	if err != nil {
		t.Fatalf("RenderEditedDerivatives native failed: %v", err)
	}
	if deriv.OrigW != 400 || deriv.OrigH != 600 {
		t.Fatalf("expected oriented orig 400x600, got %dx%d", deriv.OrigW, deriv.OrigH)
	}
	if deriv.EditedW != 300 || deriv.EditedH != 550 {
		t.Fatalf("expected edited 300x550, got %dx%d", deriv.EditedW, deriv.EditedH)
	}
	// Original file must remain byte-for-byte untouched.
	afterBytes, err := os.ReadFile(nativePath)
	if err != nil {
		t.Fatalf("read original: %v", err)
	}
	if sha1.Sum(afterBytes) != origSum {
		t.Fatal("original file was modified during edit rendering")
	}

	// 2. Non-native HEIC: fake ffmpeg outputs already-oriented 400x600 JPEG.
	// Must NOT apply EXIF orientation a second time (which would wrongly swap back to 600x400).
	heicPath := filepath.Join(dir, "oriented.heic")
	if err := os.WriteFile(heicPath, []byte("fake-heic"), 0o644); err != nil {
		t.Fatalf("write fake heic: %v", err)
	}
	ffmpegProc := NewProcessor(nil, ProcessorOptions{
		ThumbsDir:  thumbsDir,
		FFmpegPath: "fake-ffmpeg",
		FFmpegRunner: func(ctx context.Context, bin string, args ...string) error {
			outPath := args[len(args)-1]
			// Embed Orientation=6 in ffmpeg output to prove we explicitly ignore it on the ffmpeg path.
			writeOrientedTestJPEG(t, outPath, 400, 600, 6)
			return nil
		},
	})
	defer ffmpegProc.Close()

	heicDeriv, err := ffmpegProc.RenderEditedDerivatives(context.Background(), "asset-heic", heicPath, []EditAction{
		{Action: "crop", Crop: &CropParams{X: 0, Y: 0, Width: 350, Height: 580}},
	})
	if err != nil {
		t.Fatalf("RenderEditedDerivatives heic failed: %v", err)
	}
	if heicDeriv.OrigW != 400 || heicDeriv.OrigH != 600 {
		t.Fatalf("ffmpeg path must not double-rotate: got orig %dx%d, want 400x600", heicDeriv.OrigW, heicDeriv.OrigH)
	}
	if heicDeriv.EditedW != 350 || heicDeriv.EditedH != 580 {
		t.Fatalf("unexpected heic edited dims: %dx%d", heicDeriv.EditedW, heicDeriv.EditedH)
	}

	// 3. RenderEditedOriginalJPEG produces valid full-res edited JPEG.
	pngPath := filepath.Join(dir, "sample.png")
	pf, err := os.Create(pngPath)
	if err != nil {
		t.Fatalf("create png: %v", err)
	}
	if err := png.Encode(pf, makeQuadrantImage()); err != nil {
		_ = pf.Close()
		t.Fatalf("encode png: %v", err)
	}
	_ = pf.Close()

	exported, err := proc.RenderEditedOriginalJPEG(context.Background(), pngPath, []EditAction{
		{Action: "rotate", Rotate: &RotateParams{Angle: 90}},
	})
	if err != nil {
		t.Fatalf("RenderEditedOriginalJPEG failed: %v", err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(exported))
	if err != nil || cfg.Width != 2 || cfg.Height != 4 {
		t.Fatalf("expected exported 2x4 jpeg, got %+v err=%v", cfg, err)
	}
}
