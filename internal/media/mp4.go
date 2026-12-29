package media

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
)

var (
	ErrNoMoovBox = errors.New("mp4 moov box not found")
	ErrNoMvhdBox = errors.New("mp4 mvhd box not found")
)

// ProbeMP4DurationMS reads the duration in milliseconds from an MP4/QuickTime
// file's moov/mvhd box without invoking ffprobe.
func ProbeMP4DurationMS(path string) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()

	fi, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if fi.IsDir() {
		return 0, errors.New("path is a directory")
	}
	return ReadMP4DurationMS(f, fi.Size())
}

// ReadMP4DurationMS parses moov/mvhd (v0 32-bit and v1 64-bit) from an ISO BMFF stream.
func ReadMP4DurationMS(rs io.ReadSeeker, fileSize int64) (int64, error) {
	moovStart, moovEnd, found, err := findChildBox(rs, 0, fileSize, "moov")
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, ErrNoMoovBox
	}

	mvhdStart, mvhdEnd, found, err := findChildBox(rs, moovStart, moovEnd, "mvhd")
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, ErrNoMvhdBox
	}

	payloadLen := mvhdEnd - mvhdStart
	if payloadLen < 20 {
		return 0, errors.New("mp4 mvhd box too short")
	}
	readLen := payloadLen
	if readLen > 32 {
		readLen = 32
	}
	if _, err := rs.Seek(mvhdStart, io.SeekStart); err != nil {
		return 0, err
	}
	buf := make([]byte, readLen)
	if _, err := io.ReadFull(rs, buf); err != nil {
		return 0, err
	}

	version := buf[0]
	var timescale uint32
	var duration uint64
	switch version {
	case 0:
		if len(buf) < 20 {
			return 0, errors.New("mp4 mvhd v0 payload too short")
		}
		timescale = binary.BigEndian.Uint32(buf[12:16])
		d32 := binary.BigEndian.Uint32(buf[16:20])
		if d32 == math.MaxUint32 {
			return 0, errors.New("mp4 mvhd v0 duration is unknown")
		}
		duration = uint64(d32)
	case 1:
		if len(buf) < 32 {
			return 0, errors.New("mp4 mvhd v1 payload too short")
		}
		timescale = binary.BigEndian.Uint32(buf[20:24])
		duration = binary.BigEndian.Uint64(buf[24:32])
		if duration == math.MaxUint64 {
			return 0, errors.New("mp4 mvhd v1 duration is unknown")
		}
	default:
		return 0, fmt.Errorf("unsupported mp4 mvhd version %d", version)
	}
	if timescale == 0 {
		return 0, errors.New("mp4 mvhd timescale is zero")
	}

	ts := uint64(timescale)
	sec := duration / ts
	rem := duration % ts
	if sec > math.MaxInt64/1000 {
		return 0, errors.New("mp4 mvhd duration overflows int64")
	}
	baseMS := sec * 1000
	// timescale is uint32 so rem*1000 + ts/2 fits well within uint64.
	remMS := (rem*1000 + ts/2) / ts
	if remMS > math.MaxInt64-baseMS {
		return 0, errors.New("mp4 mvhd duration overflows int64")
	}
	return int64(baseMS + remMS), nil
}

func findChildBox(rs io.ReadSeeker, start, end int64, target string) (payloadStart, boxEnd int64, found bool, err error) {
	var hdr [16]byte
	pos := start
	for pos < end {
		if end-pos < 8 {
			return 0, 0, false, nil
		}
		if _, err := rs.Seek(pos, io.SeekStart); err != nil {
			return 0, 0, false, err
		}
		if _, err := io.ReadFull(rs, hdr[:8]); err != nil {
			return 0, 0, false, err
		}
		size32 := binary.BigEndian.Uint32(hdr[0:4])
		boxType := string(hdr[4:8])

		var headerLen int64 = 8
		var totalSize int64
		switch size32 {
		case 0:
			totalSize = end - pos
		case 1:
			if end-pos < 16 {
				return 0, 0, false, errors.New("truncated mp4 extended box header")
			}
			if _, err := io.ReadFull(rs, hdr[8:16]); err != nil {
				return 0, 0, false, err
			}
			large := binary.BigEndian.Uint64(hdr[8:16])
			if large < 16 || large > uint64(end-pos) {
				return 0, 0, false, errors.New("invalid mp4 extended box size")
			}
			headerLen = 16
			totalSize = int64(large)
		default:
			totalSize = int64(size32)
			if totalSize < 8 || totalSize > end-pos {
				return 0, 0, false, errors.New("invalid mp4 box size")
			}
		}

		next := pos + totalSize
		if boxType == target {
			return pos + headerLen, next, true, nil
		}
		if next <= pos {
			return 0, 0, false, errors.New("mp4 box offset did not advance")
		}
		pos = next
	}
	return 0, 0, false, nil
}
