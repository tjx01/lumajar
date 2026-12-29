package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// minimalH264MP4Base64 is a 1644-byte valid H.264 baseline 64x64 1s MP4 (+faststart)
// so tests decode real video frames in Chrome without requiring ffmpeg to generate fixtures.
const minimalH264MP4Base64 = `
AAAAIGZ0eXBpc29tAAACAGlzb21pc28yYXZjMW1wNDEAAANMbW9vdgAAAGxtdmhkAAAAAAAAAAAA
AAAAAAAD6AAAA+gAAQAAAQAAAAAAAAAAAAAAAAEAAAAAAAAAAAAAAAAAAAABAAAAAAAAAAAAAAAA
AABAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAgAAAnZ0cmFrAAAAXHRraGQAAAADAAAA
AAAAAAAAAAABAAAAAAAAA+gAAAAAAAAAAAAAAAAAAAAAAAEAAAAAAAAAAAAAAAAAAAABAAAAAAAA
AAAAAAAAAABAAAAAAEAAAABAAAAAAAAkZWR0cwAAABxlbHN0AAAAAAAAAAEAAAPoAAAAAAABAAAA
AAHubWRpYQAAACBtZGhkAAAAAAAAAAAAAAAAAAAoAAAAKABVxAAAAAAALWhkbHIAAAAAAAAAAHZp
ZGUAAAAAAAAAAAAAAABWaWRlb0hhbmRsZXIAAAABmW1pbmYAAAAUdm1oZAAAAAEAAAAAAAAAAAAA
ACRkaW5mAAAAHGRyZWYAAAAAAAAAAQAAAAx1cmwgAAAAAQAAAVlzdGJsAAAAuXN0c2QAAAAAAAAA
AQAAAKlhdmMxAAAAAAAAAAEAAAAAAAAAAAAAAAAAAAAAAEAAQABIAAAASAAAAAAAAAABFUxhdmM2
My4yNC4xMDAgbGlieDI2NAAAAAAAAAAAAAAAGP//AAAAL2F2Y0MBQsAe/+EAF2dCwB7ZBCbARAAA
AwAEAAADAFA8WLkgAQAFaMuDyyAAAAAQcGFzcAAAAAEAAAABAAAAFGJ0cnQAAAAAAAAXgAAAAAAA
AAAYc3R0cwAAAAAAAAABAAAACgAABAAAAAAUc3RzcwAAAAAAAAABAAAAAQAAABxzdHNjAAAAAAAA
AAEAAAABAAAACgAAAAEAAAA8c3RzegAAAAAAAAAAAAAACgAAApYAAAAKAAAACgAAAAoAAAAKAAAA
CgAAAAoAAAAKAAAACgAAAAoAAAAUc3RjbwAAAAAAAAABAAADfAAAAGJ1ZHRhAAAAWm1ldGEAAAAA
AAAAIWhkbHIAAAAAAAAAAG1kaXJhcHBsAAAAAAAAAAAAAAAALWlsc3QAAAAlqXRvbwAAAB1kYXRh
AAAAAQAAAABMYXZmNjMuMTYuMTAwAAAACGZyZWUAAAL4bWRhdAAAAm8GBf//a9xF6b3m2Ui3lizY
INkj7u94MjY0IC0gY29yZSAxNjUgcjMyMjMgMDQ4MGNiMCAtIEguMjY0L01QRUctNCBBVkMgY29k
ZWMgLSBDb3B5bGVmdCAyMDAzLTIwMjUgLSBodHRwOi8vd3d3LnZpZGVvbGFuLm9yZy94MjY0Lmh0
bWwgLSBvcHRpb25zOiBjYWJhYz0wIHJlZj0zIGRlYmxvY2s9MTowOjAgYW5hbHlzZT0weDE6MHgx
MTEgbWU9aGV4IHN1Ym1lPTcgcHN5PTEgcHN5X3JkPTEuMDA6MC4wMCBtaXhlZF9yZWY9MSBtZV9y
YW5nZT0xNiBjaHJvbWFfbWU9MSB0cmVsbGlzPTEgOHg4ZGN0PTAgY3FtPTAgZGVhZHpvbmU9MjEs
MTEgZmFzdF9wc2tpcD0xIGNocm9tYV9xcF9vZmZzZXQ9LTIgdGhyZWFkcz0yIGxvb2thaGVhZF90
aHJlYWRzPTEgc2xpY2VkX3RocmVhZHM9MCBucj0wIGRlY2ltYXRlPTEgaW50ZXJsYWNlZD0wIGJs
dXJheV9jb21wYXQ9MCBjb25zdHJhaW5lZF9pbnRyYT0wIGJmcmFtZXM9MCB3ZWlnaHRwPTAga2V5
aW50PTEwIGtleWludF9taW49MSBzY2VuZWN1dD00MCBpbnRyYV9yZWZyZXNoPTAgcmNfbG9va2Fo
ZWFkPTEwIHJjPWNyZiBtYnRyZWU9MSBjcmY9MjMuMCBxY29tcD0wLjYwIHFwbWluPTAgcXBtYXg9
NjkgcXBzdGVwPTQgaXBfcmF0aW89MS40MCBhcT0xOjEuMDAAgAAAAB9liIQP8RigAC0jHAAFXKOA
AIYMnJyddddddddddddeAAAABkGaOB/hGAAAAAZBmlQH+EYAAAAGQZpgP8IwAAAABkGagD/CMAAA
AAZBmqA/wjAAAAAGQZrAP8IwAAAABkGa4D/CMAAAAAZBmwA7wjAAAAAGQZsgN8Iw
`

// MinimalH264MP4 returns the embedded valid H.264 MP4 test clip bytes.
func MinimalH264MP4(t *testing.T) []byte {
	t.Helper()
	clean := strings.ReplaceAll(strings.ReplaceAll(minimalH264MP4Base64, "\n", ""), "\r", "")
	data, err := base64.StdEncoding.DecodeString(clean)
	if err != nil {
		t.Fatalf("decode embedded H.264 MP4 fixture: %v", err)
	}
	return data
}

// MakeJPEG encodes a solid-color JPEG of the given size.
func MakeJPEG(t *testing.T, width, height int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode JPEG: %v", err)
	}
	return buf.Bytes()
}

// MakeEXIFJPEG returns a JPEG injected with minimal APP1 EXIF tags (Make, Model, DateTimeOriginal, Orientation, ISO).
func MakeEXIFJPEG(t *testing.T, width, height int, c color.RGBA, makeStr, modelStr, dateTimeOrig string) []byte {
	t.Helper()
	raw := MakeJPEG(t, width, height, c)
	tiff := buildMinimalTIFF(makeStr, modelStr, dateTimeOrig)
	payload := append([]byte("Exif\x00\x00"), tiff...)

	var out bytes.Buffer
	out.Write(raw[:2]) // SOI
	out.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, uint16(len(payload)+2))
	out.Write(payload)
	out.Write(raw[2:])
	return out.Bytes()
}

func buildMinimalTIFF(makeStr, modelStr, dateTimeOrig string) []byte {
	var buf bytes.Buffer
	buf.WriteString("II")
	_ = binary.Write(&buf, binary.LittleEndian, uint16(42))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))

	writeEntry := func(b *bytes.Buffer, tag, typ uint16, count, valOrOff uint32) {
		_ = binary.Write(b, binary.LittleEndian, tag)
		_ = binary.Write(b, binary.LittleEndian, typ)
		_ = binary.Write(b, binary.LittleEndian, count)
		_ = binary.Write(b, binary.LittleEndian, valOrOff)
	}

	const ifd0Count = 4
	dataStart := 8 + 2 + ifd0Count*12 + 4
	var extra bytes.Buffer
	appendStr := func(s string) (uint32, uint32) {
		off := uint32(dataStart + extra.Len())
		b := append([]byte(s), 0)
		extra.Write(b)
		return uint32(len(b)), off
	}

	makeLen, makeOff := appendStr(makeStr)
	modelLen, modelOff := appendStr(modelStr)
	dtLen, dtOff := appendStr(dateTimeOrig)

	exifIFDOff := uint32(dataStart + extra.Len())
	var exifBuf bytes.Buffer
	_ = binary.Write(&exifBuf, binary.LittleEndian, uint16(2))
	writeEntry(&exifBuf, 0x9003, 2, dtLen, dtOff) // DateTimeOriginal
	writeEntry(&exifBuf, 0x8827, 3, 1, 200)        // ISOSpeedRatings
	_ = binary.Write(&exifBuf, binary.LittleEndian, uint32(0))
	extra.Write(exifBuf.Bytes())

	_ = binary.Write(&buf, binary.LittleEndian, uint16(ifd0Count))
	writeEntry(&buf, 0x010F, 2, makeLen, makeOff)
	writeEntry(&buf, 0x0110, 2, modelLen, modelOff)
	writeEntry(&buf, 0x0112, 3, 1, 1) // normal orientation
	writeEntry(&buf, 0x8769, 4, 1, exifIFDOff)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
	buf.Write(extra.Bytes())
	return buf.Bytes()
}

// FindFFmpeg returns a usable ffmpeg executable path on the host, or empty string if unavailable.
func FindFFmpeg() string {
	if p := strings.TrimSpace(os.Getenv("LUMAJAR_FFMPEG_PATH")); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	return ""
}

// remuxToMOV remuxes an H.264 MP4 clip into a real QuickTime .mov container without re-encoding.
func remuxToMOV(ffmpegPath, inPath, outPath string) error {
	cmd := exec.Command(ffmpegPath, "-y", "-v", "error", "-i", inPath, "-c", "copy", "-movflags", "+faststart", "-f", "mov", outPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return &execError{err: err, output: string(out)}
	}
	return nil
}

type execError struct {
	err    error
	output string
}

func (e *execError) Error() string {
	if e.output != "" {
		return e.err.Error() + ": " + strings.TrimSpace(e.output)
	}
	return e.err.Error()
}
