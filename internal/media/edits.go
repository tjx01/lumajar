package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/image/draw"
)

const (
	MaxEditActions    = 64
	editedJPEGQuality = 90
)

var (
	ErrInvalidEdit    = errors.New("invalid edit action")
	ErrFFmpegRequired = errors.New("ffmpeg is required to edit this image format")
)

type CropParams struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

type RotateParams struct {
	Angle int `json:"angle"`
}

type MirrorParams struct {
	Axis string `json:"axis"`
}

type EditAction struct {
	Action string
	Crop   *CropParams
	Rotate *RotateParams
	Mirror *MirrorParams
}

// ValidateEdits validates edit count, action parameters, and sequential crop bounds against
// the oriented original image dimensions (origW, origH), returning the final (editedW, editedH).
func ValidateEdits(actions []EditAction, origW, origH int) (int, int, error) {
	if len(actions) == 0 {
		return 0, 0, fmt.Errorf("%w: edits must not be empty", ErrInvalidEdit)
	}
	if len(actions) > MaxEditActions {
		return 0, 0, fmt.Errorf("%w: edits count exceeds maximum of %d", ErrInvalidEdit, MaxEditActions)
	}
	if origW <= 0 || origH <= 0 {
		return 0, 0, fmt.Errorf("%w: invalid source image dimensions %dx%d", ErrInvalidEdit, origW, origH)
	}

	curW, curH := origW, origH
	for i, a := range actions {
		switch a.Action {
		case "crop":
			if a.Crop == nil {
				return 0, 0, fmt.Errorf("%w: action[%d] crop missing parameters", ErrInvalidEdit, i)
			}
			c := a.Crop
			if c.X < 0 || c.Y < 0 || c.Width < 1 || c.Height < 1 {
				return 0, 0, fmt.Errorf("%w: action[%d] crop parameters out of range", ErrInvalidEdit, i)
			}
			if c.X >= curW || c.Y >= curH || c.Width > curW-c.X || c.Height > curH-c.Y {
				return 0, 0, fmt.Errorf("%w: action[%d] crop (%d,%d,%dx%d) exceeds current bounds %dx%d",
					ErrInvalidEdit, i, c.X, c.Y, c.Width, c.Height, curW, curH)
			}
			curW, curH = c.Width, c.Height
		case "rotate":
			if a.Rotate == nil {
				return 0, 0, fmt.Errorf("%w: action[%d] rotate missing parameters", ErrInvalidEdit, i)
			}
			switch a.Rotate.Angle {
			case 0, 180:
			case 90, 270:
				curW, curH = curH, curW
			default:
				return 0, 0, fmt.Errorf("%w: action[%d] rotate angle %d must be 0, 90, 180, or 270",
					ErrInvalidEdit, i, a.Rotate.Angle)
			}
		case "mirror":
			if a.Mirror == nil {
				return 0, 0, fmt.Errorf("%w: action[%d] mirror missing parameters", ErrInvalidEdit, i)
			}
			if a.Mirror.Axis != "horizontal" && a.Mirror.Axis != "vertical" {
				return 0, 0, fmt.Errorf("%w: action[%d] mirror axis %q must be horizontal or vertical",
					ErrInvalidEdit, i, a.Mirror.Axis)
			}
		default:
			return 0, 0, fmt.Errorf("%w: action[%d] unknown action %q", ErrInvalidEdit, i, a.Action)
		}
	}
	return curW, curH, nil
}

// ApplyEdits validates and executes crop, clockwise rotate, and mirror actions in order.
func ApplyEdits(src image.Image, actions []EditAction) (image.Image, error) {
	b := src.Bounds()
	if _, _, err := ValidateEdits(actions, b.Dx(), b.Dy()); err != nil {
		return nil, err
	}
	cur := src
	for _, a := range actions {
		switch a.Action {
		case "crop":
			cur = cropImage(cur, a.Crop.X, a.Crop.Y, a.Crop.Width, a.Crop.Height)
		case "rotate":
			cur = rotateImageCW(cur, a.Rotate.Angle)
		case "mirror":
			cur = mirrorImage(cur, a.Mirror.Axis)
		}
	}
	return cur, nil
}

func cropImage(src image.Image, x, y, w, h int) image.Image {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), src, image.Pt(b.Min.X+x, b.Min.Y+y), draw.Src)
	return dst
}

func rotateImageCW(src image.Image, angle int) image.Image {
	switch angle {
	case 90:
		return transformImage(src, 6)
	case 180:
		return transformImage(src, 3)
	case 270:
		return transformImage(src, 8)
	default:
		return src
	}
}

func mirrorImage(src image.Image, axis string) image.Image {
	switch axis {
	case "horizontal":
		return transformImage(src, 2)
	case "vertical":
		return transformImage(src, 4)
	default:
		return src
	}
}

// EditedThumbPaths generates unique versioned relative paths under thumbs/edited/ so replacing
// an edit never collides with an open file handle on Windows.
func EditedThumbPaths(assetID string) (thumbRel, previewRel string, err error) {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", "", err
	}
	token := hex.EncodeToString(buf[:])
	prefix := assetID
	if len(prefix) >= 2 {
		prefix = prefix[:2]
	}
	return fmt.Sprintf("edited/%s/%s_%s_thumb.jpg", prefix, assetID, token),
		fmt.Sprintf("edited/%s/%s_%s_preview.jpg", prefix, assetID, token),
		nil
}

type EditedDerivatives struct {
	ThumbRel   string
	PreviewRel string
	OrigW      int
	OrigH      int
	EditedW    int
	EditedH    int
}

func (p *Processor) decodeOrientedImage(ctx context.Context, origPath string) (image.Image, error) {
	if IsNativeImage(origPath) {
		ex := ExtractExif(origPath)
		f, err := os.Open(origPath)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		src, _, err := image.Decode(f)
		if err != nil {
			return nil, fmt.Errorf("decode image: %w", err)
		}
		return applyOrientation(src, ex.Orientation), nil
	}

	if p.ffmpegPath == "" {
		return nil, ErrFFmpegRequired
	}
	tmpDir := p.thumbsDir
	if tmpDir == "" {
		tmpDir = os.TempDir()
	}
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return nil, fmt.Errorf("create temp dir: %w", err)
	}
	tmpFile, err := os.CreateTemp(tmpDir, "edit-decode-*.jpg")
	if err != nil {
		return nil, err
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	defer os.Remove(tmpPath)

	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	// ffmpeg auto-applies EXIF/display-matrix rotation by default, so never run applyOrientation afterward.
	if err := p.ffmpegRunner(runCtx, p.ffmpegPath, "-y", "-v", "error", "-i", origPath, "-frames:v", "1", "-q:v", "2", tmpPath); err != nil {
		return nil, fmt.Errorf("ffmpeg decode image: %w", err)
	}
	f, err := os.Open(tmpPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	src, _, err := image.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("decode ffmpeg output: %w", err)
	}
	return src, nil
}

// RenderEditedDerivatives decodes origPath with orientation applied once, validates and applies
// actions, and atomically writes edited thumbnail (250px short edge) and preview (1440px long edge) JPEGs.
func (p *Processor) RenderEditedDerivatives(ctx context.Context, assetID, origPath string, actions []EditAction) (EditedDerivatives, error) {
	src, err := p.decodeOrientedImage(ctx, origPath)
	if err != nil {
		return EditedDerivatives{}, err
	}
	origB := src.Bounds()
	origW, origH := origB.Dx(), origB.Dy()

	edited, err := ApplyEdits(src, actions)
	if err != nil {
		return EditedDerivatives{}, err
	}
	eb := edited.Bounds()
	editedW, editedH := eb.Dx(), eb.Dy()

	thumbRel, previewRel, err := EditedThumbPaths(assetID)
	if err != nil {
		return EditedDerivatives{}, err
	}
	thumbAbs, err := SafeJoin(p.thumbsDir, thumbRel)
	if err != nil {
		return EditedDerivatives{}, err
	}
	previewAbs, err := SafeJoin(p.thumbsDir, previewRel)
	if err != nil {
		return EditedDerivatives{}, err
	}
	if err := os.MkdirAll(filepath.Dir(thumbAbs), 0o755); err != nil {
		return EditedDerivatives{}, fmt.Errorf("create edited thumbs dir: %w", err)
	}

	pw, ph := FitLongEdge(editedW, editedH, PreviewLongEdge)
	previewImg := resizeImage(edited, pw, ph)
	if err := writeJPEG(previewImg, previewAbs); err != nil {
		_ = os.Remove(previewAbs)
		return EditedDerivatives{}, err
	}
	tw, th := FitShortEdge(editedW, editedH, ThumbnailShortEdge)
	thumbSrc := previewImg
	if pw < tw || ph < th {
		// Extreme panoramas can have a preview smaller than the 250px short-edge thumb; avoid upscaling.
		thumbSrc = edited
	}
	if err := writeJPEG(resizeImage(thumbSrc, tw, th), thumbAbs); err != nil {
		_ = os.Remove(previewAbs)
		_ = os.Remove(thumbAbs)
		return EditedDerivatives{}, err
	}
	return EditedDerivatives{
		ThumbRel:   thumbRel,
		PreviewRel: previewRel,
		OrigW:      origW,
		OrigH:      origH,
		EditedW:    editedW,
		EditedH:    editedH,
	}, nil
}

// RenderEditedOriginalJPEG renders the full-resolution edited image as JPEG bytes without touching origPath.
func (p *Processor) RenderEditedOriginalJPEG(ctx context.Context, origPath string, actions []EditAction) ([]byte, error) {
	src, err := p.decodeOrientedImage(ctx, origPath)
	if err != nil {
		return nil, err
	}
	edited, err := ApplyEdits(src, actions)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, edited, &jpeg.Options{Quality: editedJPEGQuality}); err != nil {
		return nil, fmt.Errorf("encode edited jpeg: %w", err)
	}
	return buf.Bytes(), nil
}
