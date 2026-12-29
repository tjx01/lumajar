package media

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

type ExifData struct {
	Make             string
	Model            string
	LensModel        string
	DateTimeOriginal string
	TimeZone         string
	TakenAt          time.Time
	Orientation      int
	Width            int
	Height           int
	Latitude         *float64
	Longitude        *float64
	ISO              *int
	FNumber          *float64
	ExposureTime     string
	FocalLength      *float64
}

const maxExifBytes = 4 << 20 // cap single EXIF payload read at 4 MiB

// ExtractExif reads basic EXIF metadata from JPEG, PNG, or WebP files without decoding pixels.
func ExtractExif(path string) ExifData {
	f, err := os.Open(path)
	if err != nil {
		return ExifData{}
	}
	defer f.Close()

	var head [12]byte
	n, err := io.ReadFull(f, head[:])
	if err != nil && err != io.ErrUnexpectedEOF {
		return ExifData{}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return ExifData{}
	}

	var tiff []byte
	switch {
	case n >= 2 && head[0] == 0xFF && head[1] == 0xD8:
		tiff = findJPEGExif(f)
	case n >= 8 && string(head[:8]) == "\x89PNG\r\n\x1a\n":
		tiff = findPNGExif(f)
	case n >= 12 && string(head[0:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		tiff = findWebPExif(f)
	default:
		return ExifData{}
	}
	if len(tiff) < 8 {
		return ExifData{}
	}
	if bytes.HasPrefix(tiff, []byte("Exif\x00\x00")) {
		tiff = tiff[6:]
	}
	return parseTIFF(tiff)
}

func findJPEGExif(r io.ReadSeeker) []byte {
	var b [2]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return nil
	}
	for {
		var marker [1]byte
		if _, err := io.ReadFull(r, marker[:]); err != nil {
			return nil
		}
		if marker[0] != 0xFF {
			continue
		}
		for marker[0] == 0xFF {
			if _, err := io.ReadFull(r, marker[:]); err != nil {
				return nil
			}
		}
		if marker[0] == 0xD9 || marker[0] == 0xDA { // EOI / SOS
			return nil
		}
		if marker[0] == 0x01 || (marker[0] >= 0xD0 && marker[0] <= 0xD7) {
			continue
		}
		var lenBuf [2]byte
		if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
			return nil
		}
		segLen := int(binary.BigEndian.Uint16(lenBuf[:])) - 2
		if segLen < 0 {
			return nil
		}
		if marker[0] == 0xE1 && segLen >= 6 && segLen <= maxExifBytes {
			buf := make([]byte, segLen)
			if _, err := io.ReadFull(r, buf); err != nil {
				return nil
			}
			if bytes.HasPrefix(buf, []byte("Exif\x00\x00")) {
				return buf[6:]
			}
			continue
		}
		if _, err := r.Seek(int64(segLen), io.SeekCurrent); err != nil {
			return nil
		}
	}
}

func findPNGExif(r io.ReadSeeker) []byte {
	if _, err := r.Seek(8, io.SeekStart); err != nil {
		return nil
	}
	var hdr [8]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return nil
		}
		length := int64(binary.BigEndian.Uint32(hdr[0:4]))
		chunkType := string(hdr[4:8])
		if chunkType == "IEND" {
			return nil
		}
		if chunkType == "eXIf" && length >= 8 && length <= maxExifBytes {
			buf := make([]byte, length)
			if _, err := io.ReadFull(r, buf); err != nil {
				return nil
			}
			return buf
		}
		if _, err := r.Seek(length+4, io.SeekCurrent); err != nil {
			return nil
		}
	}
}

func findWebPExif(r io.ReadSeeker) []byte {
	if _, err := r.Seek(12, io.SeekStart); err != nil {
		return nil
	}
	var hdr [8]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return nil
		}
		chunkType := string(hdr[0:4])
		length := int64(binary.LittleEndian.Uint32(hdr[4:8]))
		if chunkType == "EXIF" && length >= 8 && length <= maxExifBytes {
			buf := make([]byte, length)
			if _, err := io.ReadFull(r, buf); err != nil {
				return nil
			}
			return buf
		}
		skip := length + (length & 1) // RIFF chunks are padded to even byte lengths
		if _, err := r.Seek(skip, io.SeekCurrent); err != nil {
			return nil
		}
	}
}

func parseTIFF(data []byte) ExifData {
	if len(data) < 8 {
		return ExifData{}
	}
	var bo binary.ByteOrder
	switch string(data[0:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return ExifData{}
	}
	if bo.Uint16(data[2:4]) != 0x002A {
		return ExifData{}
	}
	ifd0 := int(bo.Uint32(data[4:8]))
	var out ExifData
	var rawDT, fallbackDT, offsetStr string
	var exifOff, gpsOff int

	walkIFD(data, bo, ifd0, func(tag, typ uint16, count uint32, valOff int) {
		switch tag {
		case 0x010F:
			out.Make = readTIFFString(data, typ, count, valOff)
		case 0x0110:
			out.Model = readTIFFString(data, typ, count, valOff)
		case 0x0112:
			if v, ok := readTIFFUint(data, bo, typ, count, valOff); ok && v >= 1 && v <= 8 {
				out.Orientation = int(v)
			}
		case 0x0132:
			if fallbackDT == "" {
				fallbackDT = readTIFFString(data, typ, count, valOff)
			}
		case 0x8769:
			if v, ok := readTIFFUint(data, bo, typ, count, valOff); ok {
				exifOff = int(v)
			}
		case 0x8825:
			if v, ok := readTIFFUint(data, bo, typ, count, valOff); ok {
				gpsOff = int(v)
			}
		}
	})

	if exifOff > 0 {
		walkIFD(data, bo, exifOff, func(tag, typ uint16, count uint32, valOff int) {
			switch tag {
			case 0x829A: // ExposureTime
				if num, den, ok := readTIFFRational(data, bo, typ, count, valOff); ok && den > 0 && num > 0 {
					if num < den {
						out.ExposureTime = fmt.Sprintf("1/%d", (den+num/2)/num)
					} else {
						out.ExposureTime = strconv.FormatFloat(float64(num)/float64(den), 'f', -1, 64)
					}
				}
			case 0x829D: // FNumber
				if num, den, ok := readTIFFRational(data, bo, typ, count, valOff); ok && den > 0 {
					v := float64(num) / float64(den)
					out.FNumber = &v
				}
			case 0x8827: // ISO
				if v, ok := readTIFFUint(data, bo, typ, count, valOff); ok {
					iv := int(v)
					out.ISO = &iv
				}
			case 0x9003: // DateTimeOriginal
				rawDT = readTIFFString(data, typ, count, valOff)
			case 0x9004: // CreateDate
				if fallbackDT == "" {
					fallbackDT = readTIFFString(data, typ, count, valOff)
				}
			case 0x9011: // OffsetTimeOriginal
				offsetStr = readTIFFString(data, typ, count, valOff)
			case 0x920A: // FocalLength
				if num, den, ok := readTIFFRational(data, bo, typ, count, valOff); ok && den > 0 {
					v := float64(num) / float64(den)
					out.FocalLength = &v
				}
			case 0xA002: // PixelXDimension
				if v, ok := readTIFFUint(data, bo, typ, count, valOff); ok && v > 0 {
					out.Width = int(v)
				}
			case 0xA003: // PixelYDimension
				if v, ok := readTIFFUint(data, bo, typ, count, valOff); ok && v > 0 {
					out.Height = int(v)
				}
			case 0xA434: // LensModel
				out.LensModel = readTIFFString(data, typ, count, valOff)
			}
		})
	}

	if gpsOff > 0 {
		var latRef, lonRef string
		var latVals, lonVals []float64
		walkIFD(data, bo, gpsOff, func(tag, typ uint16, count uint32, valOff int) {
			switch tag {
			case 0x0001:
				latRef = strings.ToUpper(readTIFFString(data, typ, count, valOff))
			case 0x0002:
				latVals = readTIFFRationals(data, bo, typ, count, valOff, 3)
			case 0x0003:
				lonRef = strings.ToUpper(readTIFFString(data, typ, count, valOff))
			case 0x0004:
				lonVals = readTIFFRationals(data, bo, typ, count, valOff, 3)
			}
		})
		if lat, ok := dmsToDecimal(latVals, latRef, "S"); ok {
			out.Latitude = &lat
		}
		if lon, ok := dmsToDecimal(lonVals, lonRef, "W"); ok {
			out.Longitude = &lon
		}
	}

	dtStr := rawDT
	if dtStr == "" {
		dtStr = fallbackDT
	}
	if t, tz, ok := parseExifDateTime(dtStr, offsetStr); ok {
		out.TakenAt = t
		out.DateTimeOriginal = t.Format(time.RFC3339)
		out.TimeZone = tz
	}
	return out
}

func walkIFD(data []byte, bo binary.ByteOrder, offset int, fn func(tag, typ uint16, count uint32, valOff int)) {
	if offset < 0 || offset+2 > len(data) {
		return
	}
	entries := int(bo.Uint16(data[offset : offset+2]))
	if entries <= 0 || entries > 512 {
		return
	}
	pos := offset + 2
	for i := 0; i < entries; i++ {
		if pos+12 > len(data) {
			return
		}
		tag := bo.Uint16(data[pos : pos+2])
		typ := bo.Uint16(data[pos+2 : pos+4])
		count := bo.Uint32(data[pos+4 : pos+8])
		size := int64(tiffTypeSize(typ)) * int64(count)
		valOff := pos + 8
		if size > 4 {
			rel := int(bo.Uint32(data[pos+8 : pos+12]))
			if rel < 0 || int64(rel)+size > int64(len(data)) {
				pos += 12
				continue
			}
			valOff = rel
		}
		fn(tag, typ, count, valOff)
		pos += 12
	}
}

func tiffTypeSize(typ uint16) int {
	switch typ {
	case 1, 2, 6, 7:
		return 1
	case 3, 8:
		return 2
	case 4, 9, 11:
		return 4
	case 5, 10, 12:
		return 8
	default:
		return 0
	}
}

func readTIFFString(data []byte, typ uint16, count uint32, valOff int) string {
	if typ != 2 || count == 0 {
		return ""
	}
	end := valOff + int(count)
	if valOff < 0 || end > len(data) {
		return ""
	}
	s := bytes.TrimRight(data[valOff:end], "\x00 ")
	return strings.TrimSpace(string(s))
}

func readTIFFUint(data []byte, bo binary.ByteOrder, typ uint16, count uint32, valOff int) (uint32, bool) {
	if count == 0 || valOff < 0 {
		return 0, false
	}
	switch typ {
	case 3: // SHORT
		if valOff+2 > len(data) {
			return 0, false
		}
		return uint32(bo.Uint16(data[valOff : valOff+2])), true
	case 4: // LONG
		if valOff+4 > len(data) {
			return 0, false
		}
		return bo.Uint32(data[valOff : valOff+4]), true
	default:
		return 0, false
	}
}

func readTIFFRational(data []byte, bo binary.ByteOrder, typ uint16, count uint32, valOff int) (uint32, uint32, bool) {
	if typ != 5 || count == 0 || valOff < 0 || valOff+8 > len(data) {
		return 0, 0, false
	}
	return bo.Uint32(data[valOff : valOff+4]), bo.Uint32(data[valOff+4 : valOff+8]), true
}

func readTIFFRationals(data []byte, bo binary.ByteOrder, typ uint16, count uint32, valOff, want int) []float64 {
	if typ != 5 || int(count) < want || valOff < 0 || valOff+want*8 > len(data) {
		return nil
	}
	vals := make([]float64, want)
	for i := 0; i < want; i++ {
		off := valOff + i*8
		num := bo.Uint32(data[off : off+4])
		den := bo.Uint32(data[off+4 : off+8])
		if den == 0 {
			return nil
		}
		vals[i] = float64(num) / float64(den)
	}
	return vals
}

func dmsToDecimal(dms []float64, ref, negRef string) (float64, bool) {
	if len(dms) != 3 {
		return 0, false
	}
	deg := dms[0] + dms[1]/60.0 + dms[2]/3600.0
	if math.IsNaN(deg) || math.IsInf(deg, 0) {
		return 0, false
	}
	if ref == negRef {
		deg = -deg
	}
	if math.Abs(deg) > 180 {
		return 0, false
	}
	return math.Round(deg*1e6) / 1e6, true
}

func parseExifDateTime(dt, offset string) (time.Time, string, bool) {
	dt = strings.TrimSpace(dt)
	if dt == "" || dt == "0000:00:00 00:00:00" {
		return time.Time{}, "", false
	}
	offset = strings.TrimSpace(offset)
	if offset != "" && offset != "   :  " {
		if t, err := time.Parse("2006:01:02 15:04:05-07:00", dt+offset); err == nil {
			return t, offset, true
		}
	}
	if t, err := time.ParseInLocation("2006:01:02 15:04:05", dt, time.UTC); err == nil {
		return t, "", true
	}
	return time.Time{}, "", false
}
