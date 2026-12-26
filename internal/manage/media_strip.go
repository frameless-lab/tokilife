package manage

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image/gif"
	"image/jpeg"
	"image/png"

	"golang.org/x/image/webp"
)

// ErrUnsafeMedia is returned when an image cannot be parsed or safely stripped
// of privacy metadata without re-encoding pixels.
var ErrUnsafeMedia = errors.New("unsafe or unsupported media")

// strippedMedia holds the cleaned bytes and normalized file metadata.
type strippedMedia struct {
	Data      []byte
	Ext       string // ".jpg", ".png", ".webp", ".gif"
	MediaType string // "image" or "gif"
}

// stripImageMetadata losslessly removes privacy metadata (EXIF/GPS/XMP/COM/text
// chunks/C2PA/comments) without re-encoding pixel data. Any unparseable,
// corrupt, or unrecognized format returns ErrUnsafeMedia.
func stripImageMetadata(raw []byte) (strippedMedia, error) {
	stripped, _, err := stripImageMetadataWithDetail(raw)
	return stripped, err
}

// stripImageMetadataWithDetail detects the real format by magic bytes (never
// trusting file extensions) and losslessly strips privacy/provenance metadata.
// When stripping fails, it returns a sanitized structural failure reason safe
// for server logs alongside ErrUnsafeMedia.
func stripImageMetadataWithDetail(raw []byte) (strippedMedia, string, error) {
	if len(raw) < 4 {
		return strippedMedia{}, "image too short", ErrUnsafeMedia
	}
	switch {
	case raw[0] == 0xFF && raw[1] == 0xD8:
		clean, detail, err := stripJPEG(raw)
		if err != nil {
			return strippedMedia{}, detail, err
		}
		return strippedMedia{Data: clean, Ext: ".jpg", MediaType: "image"}, "", nil
	case len(raw) >= 8 && bytes.Equal(raw[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}):
		clean, detail, err := stripPNG(raw)
		if err != nil {
			return strippedMedia{}, detail, err
		}
		return strippedMedia{Data: clean, Ext: ".png", MediaType: "image"}, "", nil
	case len(raw) >= 12 && bytes.Equal(raw[:4], []byte("RIFF")) && bytes.Equal(raw[8:12], []byte("WEBP")):
		clean, detail, err := stripWebPWithDetail(raw)
		if err != nil {
			return strippedMedia{}, detail, err
		}
		return strippedMedia{Data: clean, Ext: ".webp", MediaType: "image"}, "", nil
	case len(raw) >= 6 && (bytes.Equal(raw[:6], []byte("GIF87a")) || bytes.Equal(raw[:6], []byte("GIF89a"))):
		clean, detail, err := stripGIF(raw)
		if err != nil {
			return strippedMedia{}, detail, err
		}
		return strippedMedia{Data: clean, Ext: ".gif", MediaType: "gif"}, "", nil
	default:
		return strippedMedia{}, fmt.Sprintf("unrecognized image magic 0x%02x%02x%02x%02x", raw[0], raw[1], raw[2], raw[3]), ErrUnsafeMedia
	}
}

// stripJPEG walks every marker and entropy-coded scan boundary (handling
// byte-stuffed 0xFF 0x00, RST0–RST7, progressive multi-scan streams, and
// inter-scan segments). Privacy segments (APP1, APP3–APP13, APP15, COM) are
// stripped before and between scans, parsing stops at the real EOI, and any
// trailing bytes after EOI are discarded. Unknown or malformed markers fail
// closed with ErrUnsafeMedia.
func stripJPEG(raw []byte) ([]byte, string, error) {
	if len(raw) < 4 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return nil, "jpeg invalid header", ErrUnsafeMedia
	}
	var out bytes.Buffer
	out.Grow(len(raw))
	out.Write([]byte{0xFF, 0xD8})

	pos := 2
	foundSOS := false
	foundEOI := false
	for pos < len(raw) {
		if raw[pos] != 0xFF {
			return nil, "jpeg expected marker prefix", ErrUnsafeMedia
		}
		for pos < len(raw) && raw[pos] == 0xFF {
			pos++
		}
		if pos >= len(raw) {
			return nil, "jpeg truncated marker", ErrUnsafeMedia
		}
		marker := raw[pos]
		pos++

		// Standalone markers without length field.
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			out.WriteByte(0xFF)
			out.WriteByte(marker)
			continue
		}
		if marker == 0xD9 {
			// Real EOI terminates the JPEG stream; trailing bytes are discarded.
			if !foundSOS {
				return nil, "jpeg eoi before sos", ErrUnsafeMedia
			}
			out.WriteByte(0xFF)
			out.WriteByte(0xD9)
			foundEOI = true
			break
		}
		if marker == 0x00 || marker == 0xD8 {
			return nil, fmt.Sprintf("jpeg unexpected marker 0x%02x", marker), ErrUnsafeMedia
		}
		if pos+2 > len(raw) {
			return nil, "jpeg truncated segment length", ErrUnsafeMedia
		}
		segLen := int(binary.BigEndian.Uint16(raw[pos : pos+2]))
		if segLen < 2 || pos+segLen > len(raw) {
			return nil, fmt.Sprintf("jpeg invalid segment length for marker 0x%02x", marker), ErrUnsafeMedia
		}

		if marker == 0xDA {
			// Copy SOS header verbatim.
			out.WriteByte(0xFF)
			out.WriteByte(marker)
			out.Write(raw[pos : pos+segLen])
			pos += segLen
			foundSOS = true

			// Advance byte-by-byte through entropy-coded scan data until the
			// next real marker (skipping byte stuffing 0xFF 0x00 and RST0–RST7).
			scanEnd, err := copyJPEGScan(raw, pos, &out)
			if err != nil {
				return nil, "jpeg malformed entropy scan", err
			}
			pos = scanEnd
			continue
		}

		switch {
		case marker == 0xFE || // COM
			marker == 0xE1 || // APP1 (EXIF / GPS / XMP)
			(marker >= 0xE3 && marker <= 0xED) || // APP3..APP13 (includes APP11 JUMBF/C2PA)
			marker == 0xEF: // APP15
			// Strip privacy/metadata segment.
		case marker == 0xE0 || // APP0 (JFIF)
			marker == 0xE2 || // APP2 (ICC_PROFILE)
			marker == 0xEE || // APP14 (Adobe color transform)
			(marker >= 0xC0 && marker <= 0xC7) || // SOF0–SOF7, DHT
			(marker >= 0xC8 && marker <= 0xCF) || // JPG, SOF9–SOF15, DAC
			marker == 0xDB || // DQT
			marker == 0xDC || // DNL
			marker == 0xDD || // DRI
			marker == 0xDE || // DHP
			marker == 0xDF: // EXP
			out.WriteByte(0xFF)
			out.WriteByte(marker)
			out.Write(raw[pos : pos+segLen])
		default:
			return nil, fmt.Sprintf("jpeg unsupported marker 0x%02x", marker), ErrUnsafeMedia
		}
		pos += segLen
	}
	if !foundSOS || !foundEOI {
		return nil, "jpeg missing sos or eoi", ErrUnsafeMedia
	}
	clean := out.Bytes()
	if _, err := jpeg.Decode(bytes.NewReader(clean)); err != nil {
		return nil, "jpeg decode failed after strip", ErrUnsafeMedia
	}
	return clean, "", nil
}

// copyJPEGScan copies entropy-coded scan bytes from raw[pos:] into out,
// properly consuming 0xFF 0x00 stuffed bytes and RST0–RST7 restart markers,
// and stops at the index of the next real marker's leading 0xFF byte.
func copyJPEGScan(raw []byte, pos int, out *bytes.Buffer) (int, error) {
	for pos < len(raw) {
		b := raw[pos]
		if b != 0xFF {
			out.WriteByte(b)
			pos++
			continue
		}
		// Found 0xFF; consume any fill 0xFF bytes.
		fillStart := pos
		for pos < len(raw) && raw[pos] == 0xFF {
			pos++
		}
		if pos >= len(raw) {
			return 0, ErrUnsafeMedia
		}
		next := raw[pos]
		if next == 0x00 {
			// Byte-stuffed literal 0xFF.
			if pos-fillStart != 1 {
				// Multiple 0xFF before 0x00 is malformed.
				return 0, ErrUnsafeMedia
			}
			out.WriteByte(0xFF)
			out.WriteByte(0x00)
			pos++
			continue
		}
		if next >= 0xD0 && next <= 0xD7 {
			// Restart marker RST0–RST7 stays inside the scan.
			out.WriteByte(0xFF)
			out.WriteByte(next)
			pos++
			continue
		}
		// Real marker terminates this scan: hand back the marker start (0xFF <next>).
		return pos - 1, nil
	}
	return 0, ErrUnsafeMedia
}

// stripPNG uses a strict chunk allowlist: known privacy metadata chunks are
// stripped, verified safe standard chunks are preserved, and any unknown or
// private ancillary chunk is rejected with ErrUnsafeMedia.
func stripPNG(raw []byte) ([]byte, string, error) {
	sig := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}
	if len(raw) < len(sig)+12 || !bytes.Equal(raw[:8], sig) {
		return nil, "png invalid header", ErrUnsafeMedia
	}
	var out bytes.Buffer
	out.Grow(len(raw))
	out.Write(sig)

	pos := 8
	sawIHDR := false
	sawIEND := false
	for pos < len(raw) {
		if pos+8 > len(raw) {
			return nil, "png truncated chunk header", ErrUnsafeMedia
		}
		chunkLen := int(binary.BigEndian.Uint32(raw[pos : pos+4]))
		if chunkLen < 0 || pos+12+chunkLen > len(raw) {
			return nil, "png truncated chunk payload", ErrUnsafeMedia
		}
		chunkType := string(raw[pos+4 : pos+8])
		chunkData := raw[pos+8 : pos+8+chunkLen]
		storedCRC := binary.BigEndian.Uint32(raw[pos+8+chunkLen : pos+12+chunkLen])

		h := crc32.NewIEEE()
		h.Write(raw[pos+4 : pos+8+chunkLen])
		if h.Sum32() != storedCRC {
			return nil, fmt.Sprintf("png crc mismatch in chunk %q", chunkType), ErrUnsafeMedia
		}

		switch chunkType {
		case "tEXt", "zTXt", "iTXt", "eXIf", "tIME", "caBX", "dSIG":
			// Known privacy, provenance (C2PA caBX), timestamp, and signature chunks: explicitly strip.
		case "IHDR":
			sawIHDR = true
			out.Write(raw[pos : pos+12+chunkLen])
		case "IEND":
			if len(chunkData) != 0 {
				return nil, "png non-empty IEND chunk", ErrUnsafeMedia
			}
			sawIEND = true
			out.Write(raw[pos : pos+12+chunkLen])
		case "PLTE", "IDAT",
			"tRNS", "gAMA", "cHRM", "sRGB", "iCCP", "pHYs",
			"bKGD", "sBIT", "hIST", "sPLT",
			"cICP", "mDCV", "cLLI",
			"acTL", "fcTL", "fdAT":
			out.Write(raw[pos : pos+12+chunkLen])
		default:
			// Unknown or private chunk cannot be proven safe.
			return nil, fmt.Sprintf("png unsupported chunk %q", chunkType), ErrUnsafeMedia
		}
		pos += 12 + chunkLen
		if sawIEND {
			break
		}
	}
	if !sawIHDR || !sawIEND || pos != len(raw) {
		return nil, "png missing IHDR/IEND or trailing data", ErrUnsafeMedia
	}
	clean := out.Bytes()
	if _, err := png.Decode(bytes.NewReader(clean)); err != nil {
		return nil, "png decode failed after strip", ErrUnsafeMedia
	}
	return clean, "", nil
}

// stripWebP removes EXIF and XMP chunks from a RIFF WebP container, clears
// VP8X metadata flags, validates real image frame headers (never trusting an
// empty ANIM chunk), and decodes non-animated WebP images to confirm integrity.
func stripWebP(raw []byte) ([]byte, error) {
	clean, _, err := stripWebPWithDetail(raw)
	return clean, err
}

func stripWebPWithDetail(raw []byte) ([]byte, string, error) {
	if len(raw) < 12 || !bytes.Equal(raw[:4], []byte("RIFF")) || !bytes.Equal(raw[8:12], []byte("WEBP")) {
		return nil, "webp invalid RIFF header", ErrUnsafeMedia
	}
	riffSize := uint64(binary.LittleEndian.Uint32(raw[4:8]))
	if riffSize < 4 || 8+riffSize > uint64(len(raw)) {
		return nil, "webp invalid RIFF size", ErrUnsafeMedia
	}
	end := int(8 + riffSize)
	if len(raw)-end > 1 {
		return nil, "webp trailing data", ErrUnsafeMedia
	}
	if len(raw)-end == 1 && raw[end] != 0 {
		return nil, "webp non-zero trailing pad byte", ErrUnsafeMedia
	}

	var body bytes.Buffer
	body.Grow(end - 12)
	pos := 12
	hasImage := false
	// Only the leading VP8X selects animation mode. ANIM and ANMF must
	// follow that declaration and can never disable static image decoding.
	isAnimated, sawANIM, sawAlpha := false, false, false
	canvasW, canvasH := 0, 0
	for pos < end {
		if pos+8 > end {
			return nil, "webp truncated chunk header", ErrUnsafeMedia
		}
		firstChunk := pos == 12
		fourCC := string(raw[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(raw[pos+4 : pos+8]))
		if size < 0 {
			return nil, "webp negative chunk size", ErrUnsafeMedia
		}
		if pos+8+size > end {
			return nil, "webp truncated chunk payload", ErrUnsafeMedia
		}
		padded := size + (size & 1)
		chunkEnd := pos + 8 + padded
		if chunkEnd > end {
			return nil, "webp truncated chunk padding", ErrUnsafeMedia
		}
		if size&1 == 1 && raw[pos+8+size] != 0 {
			return nil, "webp non-zero chunk pad byte", ErrUnsafeMedia
		}
		payload := raw[pos+8 : pos+8+size]
		pos = chunkEnd

		switch fourCC {
		case "EXIF", "XMP ", "C2PA", "JUMB":
			continue
		case "VP8X":
			if !firstChunk || size != 10 || payload[0]&0xC1 != 0 ||
				payload[1] != 0 || payload[2] != 0 || payload[3] != 0 {
				return nil, "webp invalid VP8X chunk", ErrUnsafeMedia
			}
			cp := make([]byte, len(payload))
			copy(cp, payload)
			cp[0] &^= 0x08 | 0x04
			isAnimated = cp[0]&0x02 != 0
			canvasW = int(readUint24LE(cp[4:7])) + 1
			canvasH = int(readUint24LE(cp[7:10])) + 1
			if int64(canvasW)*int64(canvasH) > 0xffffffff {
				return nil, "webp canvas dimensions overflow", ErrUnsafeMedia
			}
			writeWebPChunk(&body, fourCC, cp)
		case "ANIM":
			if !isAnimated || sawANIM || size != 6 {
				return nil, "webp invalid ANIM chunk", ErrUnsafeMedia
			}
			sawANIM = true
			writeWebPChunk(&body, fourCC, payload)
		case "ANMF":
			if !sawANIM || !validWebPANMF(payload, canvasW, canvasH) {
				return nil, "webp invalid ANMF frame", ErrUnsafeMedia
			}
			hasImage = true
			writeWebPChunk(&body, fourCC, payload)
		case "VP8 ":
			if isAnimated || hasImage || !validVP8Bitstream(payload) {
				return nil, "webp invalid VP8 bitstream", ErrUnsafeMedia
			}
			hasImage = true
			writeWebPChunk(&body, fourCC, payload)
		case "VP8L":
			if isAnimated || hasImage || sawAlpha || !validVP8LBitstream(payload) {
				return nil, "webp invalid VP8L bitstream", ErrUnsafeMedia
			}
			hasImage = true
			writeWebPChunk(&body, fourCC, payload)
		case "ALPH":
			if isAnimated || hasImage || sawAlpha || size == 0 {
				return nil, "webp invalid ALPH chunk", ErrUnsafeMedia
			}
			sawAlpha = true
			writeWebPChunk(&body, fourCC, payload)
		case "ICCP":
			writeWebPChunk(&body, fourCC, payload)
		default:
			return nil, fmt.Sprintf("webp unsupported chunk %q", fourCC), ErrUnsafeMedia
		}
	}
	if !hasImage {
		return nil, "webp missing image frame", ErrUnsafeMedia
	}

	var out bytes.Buffer
	out.Grow(12 + body.Len())
	out.WriteString("RIFF")
	var sizeBuf [4]byte
	binary.LittleEndian.PutUint32(sizeBuf[:], uint32(4+body.Len()))
	out.Write(sizeBuf[:])
	out.WriteString("WEBP")
	out.Write(body.Bytes())

	clean := out.Bytes()
	if !isAnimated {
		img, err := webp.Decode(bytes.NewReader(clean))
		if err != nil || (canvasW != 0 && (img.Bounds().Dx() != canvasW || img.Bounds().Dy() != canvasH)) {
			return nil, "webp decode or canvas mismatch after strip", ErrUnsafeMedia
		}
	}
	return clean, "", nil
}

func validVP8Bitstream(payload []byte) bool {
	// RFC 6386 VP8 keyframe requires 10-byte header with frame tag bit 0 == 0
	// and start code 0x9D 0x01 0x2A at offsets 3..5.
	return len(payload) >= 10 &&
		payload[0]&1 == 0 &&
		payload[3] == 0x9D && payload[4] == 0x01 && payload[5] == 0x2A
}

func validVP8LBitstream(payload []byte) bool {
	// VP8L lossless bitstream requires signature byte 0x2F and 4-byte size header.
	return len(payload) >= 5 && payload[0] == 0x2F
}

func readUint24LE(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16
}

func putUint24LE(dst []byte, v uint32) {
	dst[0] = byte(v)
	dst[1] = byte(v >> 8)
	dst[2] = byte(v >> 16)
}

func validWebPANMF(payload []byte, canvasW, canvasH int) bool {
	if len(payload) < 16+8 || canvasW <= 0 || canvasH <= 0 || payload[15]&0xfc != 0 {
		return false
	}
	frameX := int64(readUint24LE(payload[0:3])) * 2
	frameY := int64(readUint24LE(payload[3:6])) * 2
	frameW := int64(readUint24LE(payload[6:9])) + 1
	frameH := int64(readUint24LE(payload[9:12])) + 1
	if frameW <= 0 || frameH <= 0 ||
		frameX+frameW > int64(canvasW) || frameY+frameH > int64(canvasH) {
		return false
	}

	pos := 16
	var (
		imgFourCC string
		imgData   []byte
		alphData  []byte
	)
	for pos < len(payload) {
		if pos+8 > len(payload) {
			return false
		}
		fourCC := string(payload[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(payload[pos+4 : pos+8]))
		if size < 0 || pos+8+size > len(payload) {
			return false
		}
		padded := size + (size & 1)
		if pos+8+padded > len(payload) {
			return false
		}
		if size&1 == 1 && payload[pos+8+size] != 0 {
			return false
		}
		sub := payload[pos+8 : pos+8+size]
		pos += 8 + padded
		switch fourCC {
		case "VP8 ":
			if imgFourCC != "" || !validVP8Bitstream(sub) {
				return false
			}
			imgFourCC = fourCC
			imgData = sub
		case "VP8L":
			if imgFourCC != "" || alphData != nil || !validVP8LBitstream(sub) {
				return false
			}
			imgFourCC = fourCC
			imgData = sub
		case "ALPH":
			if size == 0 || alphData != nil || imgFourCC != "" {
				return false
			}
			alphData = sub
		default:
			return false
		}
	}
	if imgFourCC == "" {
		return false
	}

	// Wrap the single frame in a standalone RIFF/WEBP container and decode it
	// with golang.org/x/image/webp to verify integrity and exact dimensions.
	var frameBody bytes.Buffer
	if alphData != nil {
		if imgFourCC != "VP8 " {
			return false
		}
		var vp8x [10]byte
		vp8x[0] = 0x10 // Alpha flag
		putUint24LE(vp8x[4:7], uint32(frameW-1))
		putUint24LE(vp8x[7:10], uint32(frameH-1))
		writeWebPChunk(&frameBody, "VP8X", vp8x[:])
		writeWebPChunk(&frameBody, "ALPH", alphData)
	}
	writeWebPChunk(&frameBody, imgFourCC, imgData)

	var frameRIFF bytes.Buffer
	frameRIFF.Grow(12 + frameBody.Len())
	frameRIFF.WriteString("RIFF")
	var sz [4]byte
	binary.LittleEndian.PutUint32(sz[:], uint32(4+frameBody.Len()))
	frameRIFF.Write(sz[:])
	frameRIFF.WriteString("WEBP")
	frameRIFF.Write(frameBody.Bytes())

	img, err := webp.Decode(bytes.NewReader(frameRIFF.Bytes()))
	if err != nil {
		return false
	}
	b := img.Bounds()
	return int64(b.Dx()) == frameW && int64(b.Dy()) == frameH
}

func writeWebPChunk(dst *bytes.Buffer, fourCC string, payload []byte) {
	dst.WriteString(fourCC)
	var sizeBuf [4]byte
	binary.LittleEndian.PutUint32(sizeBuf[:], uint32(len(payload)))
	dst.Write(sizeBuf[:])
	dst.Write(payload)
	if len(payload)&1 == 1 {
		dst.WriteByte(0)
	}
}

// stripGIF removes Comment extensions, Plain Text extensions, and non-animation
// Application extensions while strictly validating NETSCAPE2.0 / ANIMEXTS1.0
// loop extension structure (single 3-byte sub-block starting with 0x01 and
// immediately terminated by 0x00).
func stripGIF(raw []byte) ([]byte, string, error) {
	if len(raw) < 13 || (!bytes.Equal(raw[:6], []byte("GIF87a")) && !bytes.Equal(raw[:6], []byte("GIF89a"))) {
		return nil, "gif invalid header", ErrUnsafeMedia
	}
	var out bytes.Buffer
	out.Grow(len(raw))

	pos := 13
	packed := raw[10]
	if packed&0x80 != 0 {
		gctSize := 3 * (1 << ((packed & 0x07) + 1))
		if pos+gctSize > len(raw) {
			return nil, "gif truncated global color table", ErrUnsafeMedia
		}
		pos += gctSize
	}
	out.Write(raw[:pos])

	sawTrailer := false
	for pos < len(raw) {
		introducer := raw[pos]
		pos++
		switch introducer {
		case 0x3B: // Trailer
			out.WriteByte(0x3B)
			sawTrailer = true
			if pos != len(raw) {
				return nil, "gif trailing data after trailer", ErrUnsafeMedia
			}
		case 0x2C: // Image Descriptor
			if pos+9 > len(raw) {
				return nil, "gif truncated image descriptor", ErrUnsafeMedia
			}
			descStart := pos
			localPacked := raw[pos+8]
			pos += 9
			if localPacked&0x80 != 0 {
				lctSize := 3 * (1 << ((localPacked & 0x07) + 1))
				if pos+lctSize > len(raw) {
					return nil, "gif truncated local color table", ErrUnsafeMedia
				}
				pos += lctSize
			}
			if pos >= len(raw) {
				return nil, "gif truncated image data", ErrUnsafeMedia
			}
			pos++
			endPos, err := skipGIFSubBlocks(raw, pos)
			if err != nil {
				return nil, "gif malformed image sub-blocks", err
			}
			out.WriteByte(0x2C)
			out.Write(raw[descStart:endPos])
			pos = endPos
		case 0x21: // Extension
			if pos >= len(raw) {
				return nil, "gif truncated extension", ErrUnsafeMedia
			}
			label := raw[pos]
			pos++
			switch label {
			case 0xF9: // Graphic Control Extension (must be 4 bytes + terminator 0x00)
				if pos+6 > len(raw) || raw[pos] != 4 || raw[pos+5] != 0 {
					return nil, "gif invalid graphic control extension", ErrUnsafeMedia
				}
				out.WriteByte(0x21)
				out.WriteByte(label)
				out.Write(raw[pos : pos+6])
				pos += 6
			case 0xFE, 0x01: // Comment or Plain Text Extension: strip
				endPos, err := skipGIFSubBlocks(raw, pos)
				if err != nil {
					return nil, "gif malformed comment/text extension", err
				}
				pos = endPos
			case 0xFF: // Application Extension
				if pos >= len(raw) {
					return nil, "gif truncated application extension", ErrUnsafeMedia
				}
				appBlockLen := int(raw[pos])
				if pos+1+appBlockLen > len(raw) {
					return nil, "gif truncated application id", ErrUnsafeMedia
				}
				appID := string(raw[pos+1 : pos+1+appBlockLen])
				endPos, err := skipGIFSubBlocks(raw, pos)
				if err != nil {
					return nil, "gif malformed application sub-blocks", err
				}
				if appID == "NETSCAPE2.0" || appID == "ANIMEXTS1.0" {
					// Strictly allow only standard 11-byte header + single 3-byte
					// loop-count sub-block ([0x03, 0x01, lo, hi]) + 0x00 terminator.
					extBytes := raw[pos:endPos]
					if appBlockLen != 11 || len(extBytes) != 17 ||
						extBytes[12] != 3 || extBytes[13] != 1 || extBytes[16] != 0 {
						return nil, "gif invalid loop application extension", ErrUnsafeMedia
					}
					out.WriteByte(0x21)
					out.WriteByte(label)
					out.Write(extBytes)
				}
				pos = endPos
			default:
				return nil, fmt.Sprintf("gif unsupported extension 0x%02x", label), ErrUnsafeMedia
			}
		default:
			return nil, fmt.Sprintf("gif unsupported introducer 0x%02x", introducer), ErrUnsafeMedia
		}
		if sawTrailer {
			break
		}
	}
	if !sawTrailer {
		return nil, "gif missing trailer", ErrUnsafeMedia
	}
	clean := out.Bytes()
	if _, err := gif.DecodeAll(bytes.NewReader(clean)); err != nil {
		return nil, "gif decode failed after strip", ErrUnsafeMedia
	}
	return clean, "", nil
}

func skipGIFSubBlocks(raw []byte, pos int) (int, error) {
	for {
		if pos >= len(raw) {
			return 0, ErrUnsafeMedia
		}
		n := int(raw[pos])
		pos++
		if n == 0 {
			return pos, nil
		}
		if pos+n > len(raw) {
			return 0, ErrUnsafeMedia
		}
		pos += n
	}
}
