package manage

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/image/webp"
)

func makeTestJPEGWithPrivacy(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 12, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 12; x++ {
			img.Set(x, y, color.RGBA{R: 120, G: 80, B: 200, A: 255})
		}
	}
	var base bytes.Buffer
	if err := jpeg.Encode(&base, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	raw := base.Bytes()
	// Insert APP1 EXIF/GPS, APP1 XMP, and COM right after SOI (FF D8).
	var out bytes.Buffer
	out.Write(raw[:2])
	writeSeg := func(marker byte, payload []byte) {
		out.WriteByte(0xFF)
		out.WriteByte(marker)
		var l [2]byte
		binary.BigEndian.PutUint16(l[:], uint16(len(payload)+2))
		out.Write(l[:])
		out.Write(payload)
	}
	writeSeg(0xE1, []byte("Exif\x00\x00GPS_LAT_31.23_DEVICE_IPHONE"))
	writeSeg(0xE1, []byte("http://ns.adobe.com/xap/1.0/\x00<xmp>SECRET_AUTHOR</xmp>"))
	writeSeg(0xFE, []byte("COMMENT_SECRET_LOCAL_PATH_C:\\Users\\test"))
	// Copy up to real EOI (raw[len(raw)-2:]).
	out.Write(raw[2:])
	// B-01 counterexample: append fake COM privacy segment and second EOI after real EOI.
	writeSeg(0xFE, []byte("AFTER_EOI_SECRET_COM"))
	out.Write([]byte("TRAILING_SECRET_DATA"))
	out.Write([]byte{0xFF, 0xD9})
	return out.Bytes()
}

func makeTestPNGWithPrivacy(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 12, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 12; x++ {
			img.Set(x, y, color.RGBA{R: 30, G: 160, B: 90, A: 255})
		}
	}
	var base bytes.Buffer
	if err := png.Encode(&base, img); err != nil {
		t.Fatal(err)
	}
	raw := base.Bytes()
	// Find IEND (last 12 bytes) and inject tEXt, zTXt, iTXt, eXIf, tIME before IEND.
	iendStart := len(raw) - 12
	var out bytes.Buffer
	out.Write(raw[:iendStart])
	writeChunk := func(typ string, data []byte) {
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(data)))
		out.Write(l[:])
		out.WriteString(typ)
		out.Write(data)
		h := crc32.NewIEEE()
		h.Write([]byte(typ))
		h.Write(data)
		binary.BigEndian.PutUint32(l[:], h.Sum32())
		out.Write(l[:])
	}
	writeChunk("tEXt", []byte("parameters\x00SECRET_PROMPT_TEXT"))
	writeChunk("zTXt", []byte("workflow\x00\x00SECRET_COMFY_Z"))
	writeChunk("iTXt", []byte("Comment\x00\x00\x00\x00\x00SECRET_ITXT"))
	writeChunk("eXIf", []byte("EXIF_SECRET_DEVICE"))
	writeChunk("tIME", []byte{0x07, 0xEA, 12, 22, 15, 0, 0})
	out.Write(raw[iendStart:])
	return out.Bytes()
}

func makeTestWebPWithPrivacy() []byte {
	var body bytes.Buffer
	// VP8X header with EXIF (0x08) and XMP (0x04) bits set, 1x1 canvas (width-1=0, height-1=0).
	vp8x := []byte{0x08 | 0x04, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	writeWebPChunk(&body, "VP8X", vp8x)
	writeWebPChunk(&body, "EXIF", []byte("SECRET_WEBP_EXIF_GPS"))
	writeWebPChunk(&body, "XMP ", []byte("<xmp>SECRET_WEBP_XMP</xmp>"))
	// Real decodable 1x1 VP8L lossless WebP payload (verified with golang.org/x/image/webp).
	// VP8L header (0x2F, w-1=0, h-1=0, alpha=0, ver=0) + 5 single-symbol (0) simple Huffman trees.
	vp8l := []byte{
		0x2F, 0x00, 0x00, 0x00, 0x00,
		0x88, 0x88, 0x08,
	}
	writeWebPChunk(&body, "VP8L", vp8l)

	var out bytes.Buffer
	out.WriteString("RIFF")
	var sz [4]byte
	binary.LittleEndian.PutUint32(sz[:], uint32(4+body.Len()))
	out.Write(sz[:])
	out.WriteString("WEBP")
	out.Write(body.Bytes())
	return out.Bytes()
}

func makeTestANIMOnlyWebP() []byte {
	var body bytes.Buffer
	// VP8X with animation bit set (0x02), no ANMF/VP8/VP8L frame chunks.
	writeWebPChunk(&body, "VP8X", []byte{0x02, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	writeWebPChunk(&body, "ANIM", []byte{0, 0, 0, 0, 0, 0})
	var out bytes.Buffer
	out.WriteString("RIFF")
	var sz [4]byte
	binary.LittleEndian.PutUint32(sz[:], uint32(4+body.Len()))
	out.Write(sz[:])
	out.WriteString("WEBP")
	out.Write(body.Bytes())
	return out.Bytes()
}

func makeTestANMFWebP(canvasW, canvasH, frameX, frameY, frameW, frameH int, vp8l []byte, includePrivacy bool) []byte {
	var vp8x [10]byte
	vp8x[0] = 0x02 // ANIM
	if includePrivacy {
		vp8x[0] |= 0x08 | 0x04 // EXIF | XMP
	}
	putUint24LE(vp8x[4:7], uint32(canvasW-1))
	putUint24LE(vp8x[7:10], uint32(canvasH-1))

	var anmf bytes.Buffer
	var hdr [16]byte
	putUint24LE(hdr[0:3], uint32(frameX/2))
	putUint24LE(hdr[3:6], uint32(frameY/2))
	putUint24LE(hdr[6:9], uint32(frameW-1))
	putUint24LE(hdr[9:12], uint32(frameH-1))
	putUint24LE(hdr[12:15], 100) // duration 100ms
	anmf.Write(hdr[:])
	writeWebPChunk(&anmf, "VP8L", vp8l)

	var body bytes.Buffer
	writeWebPChunk(&body, "VP8X", vp8x[:])
	if includePrivacy {
		writeWebPChunk(&body, "EXIF", []byte("SECRET_ANIM_WEBP_EXIF"))
		writeWebPChunk(&body, "XMP ", []byte("<xmp>SECRET_ANIM_WEBP_XMP</xmp>"))
	}
	writeWebPChunk(&body, "ANIM", []byte{0, 0, 0, 0, 0, 0})
	writeWebPChunk(&body, "ANMF", anmf.Bytes())

	var out bytes.Buffer
	out.WriteString("RIFF")
	var sz [4]byte
	binary.LittleEndian.PutUint32(sz[:], uint32(4+body.Len()))
	out.Write(sz[:])
	out.WriteString("WEBP")
	out.Write(body.Bytes())
	return out.Bytes()
}

func extractFirstANMFFrameWebP(t *testing.T, webpBytes []byte) []byte {
	t.Helper()
	pos := 12
	for pos < len(webpBytes) {
		fourCC := string(webpBytes[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(webpBytes[pos+4 : pos+8]))
		payload := webpBytes[pos+8 : pos+8+size]
		pos += 8 + size + (size & 1)
		if fourCC == "ANMF" {
			var out bytes.Buffer
			out.WriteString("RIFF")
			var sz [4]byte
			binary.LittleEndian.PutUint32(sz[:], uint32(4+len(payload[16:])))
			out.Write(sz[:])
			out.WriteString("WEBP")
			out.Write(payload[16:])
			return out.Bytes()
		}
	}
	t.Fatal("no ANMF chunk found")
	return nil
}

func makeTestPNGWithPrivateChunk(t *testing.T) []byte {
	t.Helper()
	raw := makeTestPNGWithPrivacy(t)
	iendStart := len(raw) - 12
	var out bytes.Buffer
	out.Write(raw[:iendStart])
	data := []byte("PRIVATE_PAYLOAD")
	typ := "prVt"
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(data)))
	out.Write(l[:])
	out.WriteString(typ)
	out.Write(data)
	h := crc32.NewIEEE()
	h.Write([]byte(typ))
	h.Write(data)
	binary.BigEndian.PutUint32(l[:], h.Sum32())
	out.Write(l[:])
	out.Write(raw[iendStart:])
	return out.Bytes()
}

func makeTestGIFWithExtraLoopSubBlock(t *testing.T) []byte {
	t.Helper()
	raw := makeTestGIFWithPrivacy(t)
	// Insert NETSCAPE2.0 extension with extra 2-byte sub-block before trailer.
	var out bytes.Buffer
	out.Write(raw[:len(raw)-1])
	out.Write([]byte{0x21, 0xFF, 11})
	out.WriteString("NETSCAPE2.0")
	out.Write([]byte{3, 1, 0, 0})  // valid loop sub-block
	out.Write([]byte{2, 'X', 'Y'}) // extra unauthorized sub-block
	out.WriteByte(0x00)
	out.WriteByte(0x3B)
	return out.Bytes()
}

func makeTestGIFWithPrivacy(t *testing.T) []byte {
	t.Helper()
	pal := color.Palette{color.RGBA{0, 0, 0, 255}, color.RGBA{255, 100, 50, 255}}
	f1 := image.NewPaletted(image.Rect(0, 0, 8, 8), pal)
	f2 := image.NewPaletted(image.Rect(0, 0, 8, 8), pal)
	f2.SetColorIndex(2, 2, 1)
	var base bytes.Buffer
	if err := gif.EncodeAll(&base, &gif.GIF{
		Image:     []*image.Paletted{f1, f2},
		Delay:     []int{10, 20},
		LoopCount: 0,
	}); err != nil {
		t.Fatal(err)
	}
	raw := base.Bytes()
	// Insert Comment extension (0x21 0xFE) and XMP app extension (0x21 0xFF) right before trailer (0x3B).
	var out bytes.Buffer
	out.Write(raw[:len(raw)-1])
	comment := []byte("GIF_SECRET_COMMENT")
	out.Write([]byte{0x21, 0xFE, byte(len(comment))})
	out.Write(comment)
	out.WriteByte(0x00)
	appID := []byte("XMP DataXMP")
	appData := []byte("SECRET_GIF_XMP")
	out.Write([]byte{0x21, 0xFF, byte(len(appID))})
	out.Write(appID)
	out.WriteByte(byte(len(appData)))
	out.Write(appData)
	out.WriteByte(0x00)
	out.WriteByte(0x3B)
	return out.Bytes()
}

func webpTestContainer(chunks ...[]byte) []byte {
	raw := append([]byte("RIFF\x00\x00\x00\x00WEBP"), bytes.Join(chunks, nil)...)
	binary.LittleEndian.PutUint32(raw[4:8], uint32(len(raw)-8))
	return raw
}

func invalidWebPContainers() map[string][]byte {
	img := []byte{0x2f, 0, 0, 0, 0, 0x88, 0x88, 0x08}
	raw := makeTestANMFWebP(1, 1, 0, 0, 1, 1, img, false)
	// Split the fixture into VP8X, ANIM and ANMF (including chunk headers).
	header, control, frame := raw[12:30], raw[30:44], raw[44:]
	static := bytes.Clone(header)
	static[8] &^= 0x02
	truncated := makeTestANMFWebP(1, 1, 0, 0, 1, 1, img[:5], false)[44:]
	var topLevel bytes.Buffer
	writeWebPChunk(&topLevel, "VP8L", img[:5])
	return map[string][]byte{
		"truncated top-level VP8L": webpTestContainer(header, control, topLevel.Bytes()),
		"missing animation flag":   webpTestContainer(static, control, frame),
		"missing VP8X":             webpTestContainer(control, frame),
		"missing ANIM":             webpTestContainer(header, frame),
		"duplicate ANIM":           webpTestContainer(header, control, control, frame),
		"duplicate VP8X":           webpTestContainer(header, header, control, frame),
		"static image after frame": webpTestContainer(header, control, frame, frame[24:]),
		"truncated second frame":   webpTestContainer(header, control, frame, truncated),
	}
}

func TestWebPAnimationContainer(t *testing.T) {
	for name, raw := range invalidWebPContainers() {
		t.Run(name, func(t *testing.T) {
			if _, err := stripImageMetadata(raw); err != ErrUnsafeMedia {
				t.Fatalf("got %v, want ErrUnsafeMedia", err)
			}
		})
	}
	img := []byte{0x2f, 0, 0, 0, 0, 0x88, 0x88, 0x08}
	first := makeTestANMFWebP(3, 1, 0, 0, 1, 1, img, true)
	second := makeTestANMFWebP(3, 1, 2, 0, 1, 1, img, false)
	raw := webpTestContainer(first[12:], second[44:])
	clean, err := stripImageMetadata(raw)
	if err != nil {
		t.Fatal(err)
	}
	// Compare both complete frames, including offsets, timing and pixel streams.
	want := webpTestContainer(makeTestANMFWebP(3, 1, 0, 0, 1, 1, img, false)[12:], second[44:])
	if !bytes.Equal(clean.Data, want) {
		t.Fatal("animated WebP differs from metadata-free two-frame fixture")
	}
}

func TestStripImageMetadataLosslessFormats(t *testing.T) {
	// JPEG
	jpgRaw := makeTestJPEGWithPrivacy(t)
	jpgClean, err := stripImageMetadata(jpgRaw)
	if err != nil {
		t.Fatalf("stripJPEG failed: %v", err)
	}
	if jpgClean.Ext != ".jpg" || jpgClean.MediaType != "image" {
		t.Fatalf("unexpected jpeg meta: %+v", jpgClean)
	}
	for _, needle := range []string{"GPS_LAT_31.23", "SECRET_AUTHOR", "COMMENT_SECRET", "AFTER_EOI_SECRET_COM", "TRAILING_SECRET"} {
		if bytes.Contains(jpgClean.Data, []byte(needle)) {
			t.Fatalf("stripped JPEG still contains %q", needle)
		}
	}
	origJPG, err := jpeg.Decode(bytes.NewReader(jpgRaw))
	if err != nil {
		t.Fatalf("orig JPEG failed to decode: %v", err)
	}
	cleanJPG, err := jpeg.Decode(bytes.NewReader(jpgClean.Data))
	if err != nil {
		t.Fatalf("stripped JPEG failed to decode: %v", err)
	}
	if origJPG.Bounds() != cleanJPG.Bounds() || origJPG.At(4, 4) != cleanJPG.At(4, 4) {
		t.Fatalf("JPEG image mismatch after stripping")
	}

	// PNG
	pngRaw := makeTestPNGWithPrivacy(t)
	pngClean, err := stripImageMetadata(pngRaw)
	if err != nil {
		t.Fatalf("stripPNG failed: %v", err)
	}
	if pngClean.Ext != ".png" || pngClean.MediaType != "image" {
		t.Fatalf("unexpected png meta: %+v", pngClean)
	}
	for _, needle := range []string{"SECRET_PROMPT_TEXT", "SECRET_COMFY_Z", "SECRET_ITXT", "EXIF_SECRET_DEVICE", "tEXt", "zTXt", "iTXt", "eXIf", "tIME"} {
		if bytes.Contains(pngClean.Data, []byte(needle)) {
			t.Fatalf("stripped PNG still contains %q", needle)
		}
	}
	origImg, err := png.Decode(bytes.NewReader(pngRaw))
	if err != nil {
		t.Fatal(err)
	}
	cleanImg, err := png.Decode(bytes.NewReader(pngClean.Data))
	if err != nil {
		t.Fatalf("stripped PNG failed to decode: %v", err)
	}
	if origImg.Bounds() != cleanImg.Bounds() || origImg.At(3, 3) != cleanImg.At(3, 3) {
		t.Fatalf("PNG pixel mismatch after stripping")
	}

	// WebP
	webpRaw := makeTestWebPWithPrivacy()
	webpClean, err := stripImageMetadata(webpRaw)
	if err != nil {
		t.Fatalf("stripWebP failed: %v", err)
	}
	if webpClean.Ext != ".webp" || webpClean.MediaType != "image" {
		t.Fatalf("unexpected webp meta: %+v", webpClean)
	}
	for _, needle := range []string{"SECRET_WEBP_EXIF_GPS", "SECRET_WEBP_XMP", "EXIF", "XMP "} {
		if bytes.Contains(webpClean.Data, []byte(needle)) {
			t.Fatalf("stripped WebP still contains %q", needle)
		}
	}
	// Verify VP8X flags cleared (EXIF 0x08 & XMP 0x04) and real WebP decodes identically.
	if webpClean.Data[12+8]&(0x08|0x04) != 0 {
		t.Fatalf("WebP VP8X flags not cleared: %x", webpClean.Data[12+8])
	}
	origWebP, err := webp.Decode(bytes.NewReader(webpRaw))
	if err != nil {
		t.Fatalf("orig WebP failed to decode: %v", err)
	}
	cleanWebP, err := webp.Decode(bytes.NewReader(webpClean.Data))
	if err != nil {
		t.Fatalf("stripped WebP failed to decode: %v", err)
	}
	if origWebP.Bounds() != cleanWebP.Bounds() || origWebP.At(0, 0) != cleanWebP.At(0, 0) {
		t.Fatalf("WebP pixel mismatch after stripping")
	}

	// B-03: ANIM-only WebP with no real image frame must fail closed.
	if _, err := stripImageMetadata(makeTestANIMOnlyWebP()); err == nil {
		t.Fatalf("expected ErrUnsafeMedia for ANIM-only WebP")
	}
	// B-03-R2: ANMF with header-only truncated VP8L must fail closed.
	truncANMF := makeTestANMFWebP(1, 1, 0, 0, 1, 1, []byte{0x2F, 0x00, 0x00, 0x00, 0x00}, false)
	if _, err := stripImageMetadata(truncANMF); err == nil {
		t.Fatalf("expected ErrUnsafeMedia for truncated ANMF VP8L WebP")
	}
	// B-03-R2: ANMF frame exceeding canvas bounds must fail closed.
	realVP8L := []byte{0x2F, 0x00, 0x00, 0x00, 0x00, 0x88, 0x88, 0x08}
	oobANMF := makeTestANMFWebP(1, 1, 2, 0, 1, 1, realVP8L, false)
	if _, err := stripImageMetadata(oobANMF); err == nil {
		t.Fatalf("expected ErrUnsafeMedia for out-of-bounds ANMF WebP")
	}
	// B-03-R2: valid animated WebP with EXIF/XMP strips metadata and preserves decoded frame pixels.
	animRaw := makeTestANMFWebP(1, 1, 0, 0, 1, 1, realVP8L, true)
	animClean, err := stripImageMetadata(animRaw)
	if err != nil {
		t.Fatalf("valid animated WebP strip failed: %v", err)
	}
	if animClean.Ext != ".webp" || animClean.MediaType != "image" {
		t.Fatalf("unexpected anim webp meta: %+v", animClean)
	}
	for _, needle := range []string{"SECRET_ANIM_WEBP_EXIF", "SECRET_ANIM_WEBP_XMP", "EXIF", "XMP "} {
		if bytes.Contains(animClean.Data, []byte(needle)) {
			t.Fatalf("stripped animated WebP still contains %q", needle)
		}
	}
	if animClean.Data[12+8]&(0x08|0x04) != 0 {
		t.Fatalf("animated WebP VP8X metadata flags not cleared: %x", animClean.Data[12+8])
	}
	origFrameImg, err := webp.Decode(bytes.NewReader(extractFirstANMFFrameWebP(t, animRaw)))
	if err != nil {
		t.Fatalf("orig ANMF frame decode failed: %v", err)
	}
	cleanFrameImg, err := webp.Decode(bytes.NewReader(extractFirstANMFFrameWebP(t, animClean.Data)))
	if err != nil {
		t.Fatalf("clean ANMF frame decode failed: %v", err)
	}
	if origFrameImg.Bounds() != cleanFrameImg.Bounds() || origFrameImg.At(0, 0) != cleanFrameImg.At(0, 0) {
		t.Fatalf("animated WebP frame pixel mismatch after stripping")
	}
	// B-02: PNG private ancillary chunk with valid CRC must fail closed.
	if _, err := stripImageMetadata(makeTestPNGWithPrivateChunk(t)); err == nil {
		t.Fatalf("expected ErrUnsafeMedia for PNG private chunk prVt")
	}
	// B-02: GIF NETSCAPE2.0 with extra sub-block must fail closed.
	if _, err := stripImageMetadata(makeTestGIFWithExtraLoopSubBlock(t)); err == nil {
		t.Fatalf("expected ErrUnsafeMedia for GIF extra NETSCAPE2.0 sub-block")
	}

	// GIF
	gifRaw := makeTestGIFWithPrivacy(t)
	gifClean, err := stripImageMetadata(gifRaw)
	if err != nil {
		t.Fatalf("stripGIF failed: %v", err)
	}
	if gifClean.Ext != ".gif" || gifClean.MediaType != "gif" {
		t.Fatalf("unexpected gif meta: %+v", gifClean)
	}
	for _, needle := range []string{"GIF_SECRET_COMMENT", "SECRET_GIF_XMP", "XMP DataXMP"} {
		if bytes.Contains(gifClean.Data, []byte(needle)) {
			t.Fatalf("stripped GIF still contains %q", needle)
		}
	}
	decodedGIF, err := gif.DecodeAll(bytes.NewReader(gifClean.Data))
	if err != nil {
		t.Fatalf("stripped GIF failed to decode: %v", err)
	}
	if len(decodedGIF.Image) != 2 || decodedGIF.Delay[0] != 10 || decodedGIF.Delay[1] != 20 {
		t.Fatalf("GIF animation changed after strip: frames=%d delay=%v", len(decodedGIF.Image), decodedGIF.Delay)
	}

	// Corrupt/unrecognized media must fail with ErrUnsafeMedia.
	for _, bad := range [][]byte{
		[]byte("not an image"),
		{0xFF, 0xD8, 0xFF, 0xE1, 0x00, 0xFF}, // truncated JPEG
		append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}, []byte("bad")...),
	} {
		if _, err := stripImageMetadata(bad); err == nil {
			t.Fatalf("expected ErrUnsafeMedia for bad input %q", bad)
		}
	}
}

func TestExportCharacterPackEndToEndAndAudit(t *testing.T) {
	jpgRaw := makeTestJPEGWithPrivacy(t)
	pngRaw := makeTestPNGWithPrivacy(t)
	gifRaw := makeTestGIFWithPrivacy(t)
	corruptRaw := []byte("corrupt-not-an-image-bytes")

	const (
		albumID      = "alb_export_1"
		charID       = "ch_secret_99"
		rawOutfitID  = "outfit-local-secret-888"
		rawCameraID  = "cam-local-secret-777"
		rawNote      = "PRIVATE_CHARACTER_NOTE_XYZ"
		spaceID      = "space-local-1"
		invRevStable = "inv_stable_abc123"
	)

	var (
		mu             sync.Mutex
		mode           = "normal" // normal | empty | unsafe | album_changed_recheck
		projCalls      = 0
		dailyItems     []map[string]any
		tryOnItems     []map[string]any
		mediaByVersion = map[string][]byte{}
	)

	strPtr := func(s string) string { return s }
	_ = strPtr

	resetNormal := func() {
		mu.Lock()
		defer mu.Unlock()
		mode = "normal"
		projCalls = 0
		mediaByVersion = map[string][]byte{
			"ver_d1": jpgRaw,
			"ver_d2": gifRaw,
			"ver_t1": pngRaw,
			"ver_t2": pngRaw,
		}
		dailyItems = []map[string]any{
			{
				"photo_id":       "ph_d1",
				"version_id":     "ver_d1",
				"revision":       1,
				"purpose":        "daily",
				"sha256":         sha256Hex(jpgRaw),
				"availability":   "current",
				"visual_summary": "窗边的桌面静物",
				"media_type":     "image",
				"outfit_id":      nil,
				"scene_id":       nil,
				"camera_id":      rawCameraID,
				"scene_tag":      "morning_desk",
				"room":           "living_room",
				"time_slot":      "morning",
				"view":           "pov",
				"tags":           []string{"pov"},
			},
			{
				"photo_id":     "ph_d_removed",
				"version_id":   "ver_d_removed",
				"revision":     2,
				"purpose":      "daily",
				"sha256":       sha256Hex([]byte("removed")),
				"availability": "removed",
			},
			{
				"photo_id":       "ph_d2",
				"version_id":     "ver_d2",
				"revision":       1,
				"purpose":        "daily",
				"sha256":         sha256Hex(gifRaw),
				"availability":   "current",
				"visual_summary": "角色微笑挥手",
				"media_type":     "gif",
				"outfit_id":      nil,
				"scene_id":       nil,
				"camera_id":      nil,
				"tags":           []string{"selfie"},
			},
		}
		tryOnItems = []map[string]any{
			{
				"photo_id":       "ph_t1",
				"version_id":     "ver_t1",
				"revision":       1,
				"purpose":        "try_on",
				"sha256":         sha256Hex(pngRaw),
				"availability":   "current",
				"visual_summary": "对镜全身穿搭",
				"media_type":     "image",
				"outfit_id":      rawOutfitID,
				"scene_id":       nil,
				"camera_id":      rawCameraID,
				"view":           "mirror",
				"tags":           []string{"mirror"},
			},
			{
				"photo_id":       "ph_t2",
				"version_id":     "ver_t2",
				"revision":       1,
				"purpose":        "try_on",
				"sha256":         sha256Hex(pngRaw),
				"availability":   "current",
				"visual_summary": "同一套穿搭半身照",
				"media_type":     "image",
				"outfit_id":      rawOutfitID,
				"scene_id":       nil,
				"camera_id":      nil,
				"view":           "selfie",
				"tags":           []string{"selfie"},
			},
		}
	}
	resetNormal()

	coreMux := http.NewServeMux()
	coreMux.HandleFunc("/v2/me", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"identity": map[string]any{
					"type":       "admin",
					"manager_id": testManagerID,
					"owner_id":   spaceID,
					"space_ids":  []string{spaceID},
				},
				"characters": []map[string]any{{
					"revision": 1, "character_id": charID,
					"space_id":     spaceID,
					"display_name": "林晚",
					"album_id":     albumID,
					"mode":         "standalone",
					"timezone":     "Asia/Shanghai",
				}},
				"bindings":    []map[string]any{},
				"next_cursor": "",
			},
		})
	})
	coreMux.HandleFunc("/v2/albums/"+albumID+"/photos/search", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		defer mu.Unlock()
		projCalls++
		rev := invRevStable
		if mode == "album_changed_recheck" && projCalls >= 3 {
			rev = "inv_changed_after_pack"
		}
		purpose, _ := body["purpose"].(string)
		items := []map[string]any{}
		if mode == "normal" || mode == "album_changed_recheck" {
			if purpose == "daily" {
				items = dailyItems
			} else if purpose == "try_on" {
				items = tryOnItems
			}
		} else if mode == "unsafe" && purpose == "daily" {
			items = []map[string]any{
				{
					"photo_id":       "ph_bad",
					"version_id":     "ver_bad",
					"revision":       1,
					"purpose":        "daily",
					"sha256":         sha256Hex(corruptRaw),
					"availability":   "current",
					"visual_summary": "损坏的图片",
					"media_type":     "image",
					"tags":           []string{},
				},
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"projection":         "character_pack",
				"items":              items,
				"next_cursor":        "",
				"inventory_revision": rev,
			},
		})
	})
	coreMux.HandleFunc("/v2/albums/"+albumID+"/photos/", func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, "/v2/albums/"+albumID+"/photos/")
		vid := strings.TrimSuffix(rest, "/media")
		mu.Lock()
		defer mu.Unlock()
		if mode == "unsafe" && vid == "ver_bad" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(corruptRaw)
			return
		}
		raw, ok := mediaByVersion[vid]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	})
	coreTS := httptest.NewServer(coreMux)
	defer coreTS.Close()

	root := t.TempDir()
	managerFile := filepath.Join(root, "v2_manager.local.json")
	installationsFile := filepath.Join(root, "manage_installations.json")
	writeJSON(t, managerFile, map[string]any{
		"manager_id": testManagerID, "space_id": spaceID,
		"token_env": "TEST_MANAGE_MANAGER_TOKEN", "token": testManagerToken,
	})
	writeJSON(t, installationsFile, InstallationsFile{Installations: []Installation{{
		InstanceID: testInstanceID, CoreBaseURL: coreTS.URL, SpaceID: spaceID, InstanceSecret: testInstanceSecret,
	}}})
	var manageSrv *Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		manageSrv.Handler().ServeHTTP(w, r)
	}))
	defer ts.Close()
	cfg := &Config{
		Listen:                ts.Listener.Addr().String(),
		PublicBaseURL:         ts.URL,
		CoreBaseURL:           coreTS.URL,
		SpaceID:               spaceID,
		ManagerCredentialFile: managerFile,
		InstallationsFile:     installationsFile,
	}
	var err error
	manageSrv, err = New(cfg, Options{CoreHTTPClient: coreTS.Client()})
	if err != nil {
		t.Fatal(err)
	}
	sid, _, err := manageSrv.sessions.create(testInstanceID, spaceID, coreTS.URL, manageSrv.now())
	if err != nil {
		t.Fatal(err)
	}
	doGET := func(path, cookie string) (*http.Response, []byte) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.Host = strings.TrimPrefix(ts.URL, "http://")
		if cookie != "" {
			req.Header.Set("Cookie", manageCookieName+"="+cookie)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, b
	}
	parseErr := func(b []byte) string {
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		return errorCodeOf(m)
	}

	// 1. Unauthenticated -> 401.
	resp, _ := doGET("/manage/api/albums/"+albumID+"/character-pack", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth export = %d, want 401", resp.StatusCode)
	}
	// 2. Unknown album / cross-space -> 404.
	resp, _ = doGET("/manage/api/albums/alb_other_space/character-pack", sid)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-space export = %d, want 404", resp.StatusCode)
	}
	// 3. Profile validation.
	resp, out := doGET("/manage/api/albums/"+albumID+"/character-pack?profile=full", sid)
	if resp.StatusCode != http.StatusUnprocessableEntity || parseErr(out) != "unsupported_profile" {
		t.Fatalf("profile=full = %d %s, want 422 unsupported_profile", resp.StatusCode, string(out))
	}
	for _, q := range []string{"profile=", "profile=unknown", "profile=standard&profile=standard"} {
		resp, out = doGET("/manage/api/albums/"+albumID+"/character-pack?"+q, sid)
		if resp.StatusCode != http.StatusUnprocessableEntity || parseErr(out) != "invalid_argument" {
			t.Fatalf("%s = %d %s, want 422 invalid_argument", q, resp.StatusCode, string(out))
		}
	}

	// 4. Empty album -> 409 empty_pack.
	mu.Lock()
	mode = "empty"
	mu.Unlock()
	resp, out = doGET("/manage/api/albums/"+albumID+"/character-pack", sid)
	if resp.StatusCode != http.StatusConflict || parseErr(out) != "empty_pack" {
		t.Fatalf("empty export = %d %s, want 409 empty_pack", resp.StatusCode, string(out))
	}

	// 5. Unsafe/corrupt media -> 422 unsafe_media (whole pack blocked).
	mu.Lock()
	mode = "unsafe"
	mu.Unlock()
	resp, out = doGET("/manage/api/albums/"+albumID+"/character-pack", sid)
	if resp.StatusCode != http.StatusUnprocessableEntity || parseErr(out) != "unsafe_media" {
		t.Fatalf("unsafe export = %d %s, want 422 unsafe_media", resp.StatusCode, string(out))
	}

	// 5b. Truncated ANMF animated WebP -> 422 unsafe_media end-to-end (no ZIP delivered).
	truncANMF := makeTestANMFWebP(1, 1, 0, 0, 1, 1, []byte{0x2F, 0x00, 0x00, 0x00, 0x00}, false)
	mu.Lock()
	corruptRaw = truncANMF
	mode = "unsafe"
	mu.Unlock()
	resp, out = doGET("/manage/api/albums/"+albumID+"/character-pack", sid)
	if resp.StatusCode != http.StatusUnprocessableEntity || parseErr(out) != "unsafe_media" {
		t.Fatalf("truncated ANMF export = %d %s, want 422 unsafe_media", resp.StatusCode, string(out))
	}
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "application/zip") {
		t.Fatalf("truncated ANMF export must not deliver zip, Content-Type=%q", ct)
	}

	for name, raw := range invalidWebPContainers() {
		mu.Lock()
		corruptRaw = raw
		mu.Unlock()
		resp, out = doGET("/manage/api/albums/"+albumID+"/character-pack", sid)
		if resp.StatusCode != http.StatusUnprocessableEntity || parseErr(out) != "unsafe_media" ||
			strings.Contains(resp.Header.Get("Content-Type"), "application/zip") || bytes.HasPrefix(out, []byte("PK")) {
			t.Fatalf("%s: got HTTP %d, want 422 unsafe_media without ZIP", name, resp.StatusCode)
		}
	}

	// 6. Mid-export change on pre-send recheck -> 409 album_changed.
	resetNormal()
	mu.Lock()
	mode = "album_changed_recheck"
	mu.Unlock()
	resp, out = doGET("/manage/api/albums/"+albumID+"/character-pack", sid)
	if resp.StatusCode != http.StatusConflict || parseErr(out) != "album_changed" {
		t.Fatalf("changed export = %d %s, want 409 album_changed", resp.StatusCode, string(out))
	}

	// 7. Successful export + full ZIP audit.
	resetNormal()
	dlResp, zipBytes := doGET("/manage/api/albums/"+albumID+"/character-pack", sid)
	if dlResp.StatusCode != http.StatusOK {
		t.Fatalf("export status = %d body=%s", dlResp.StatusCode, string(zipBytes))
	}
	if ct := dlResp.Header.Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("Content-Type = %q, want application/zip", ct)
	}
	if cc := dlResp.Header.Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("Cache-Control = %q, want private, no-store", cc)
	}
	if cd := dlResp.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") {
		t.Fatalf("Content-Disposition = %q, want attachment", cd)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatalf("invalid zip: %v", err)
	}

	files := map[string][]byte{}
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "references/") || f.Name == "references" {
			t.Fatalf("ZIP must not contain references directory: %s", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[f.Name] = b
	}

	manifestRaw, ok := files["manifest.json"]
	if !ok {
		t.Fatal("ZIP missing manifest.json")
	}
	manifestStr := string(manifestRaw)
	for _, forbidden := range []string{
		charID, albumID, "ph_d1", "ph_d2", "ph_t1", "ph_t2", "ph_d_removed",
		"ver_d1", "ver_d2", "ver_t1", "ver_t2", "ver_d_removed",
		rawOutfitID, rawCameraID, rawNote, "Asia/Shanghai", "timezone",
		"storage_ref", "character_note",
	} {
		if strings.Contains(manifestStr, forbidden) {
			t.Fatalf("manifest.json leaked forbidden string %q:\n%s", forbidden, manifestStr)
		}
	}

	var manifest packManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		t.Fatalf("decode manifest.json: %v", err)
	}
	if manifest.SchemaVersion != 1 || manifest.Profile != "standard" || manifest.Character.DisplayName != "林晚" {
		t.Fatalf("unexpected manifest header: %+v", manifest)
	}
	if manifest.References == nil || len(manifest.References) != 0 {
		t.Fatalf("references must be empty array [], got %#v", manifest.References)
	}
	if len(manifest.Photos) != 4 {
		t.Fatalf("expected 4 active photos (removed excluded), got %d", len(manifest.Photos))
	}
	// Cover must be try_on portrait with smallest version_id (ver_t1 -> photos/try_on_001.png).
	if manifest.Cover != "photos/try_on_001.png" {
		t.Fatalf("cover = %q, want photos/try_on_001.png", manifest.Cover)
	}

	// Verify both try_on photos reuse the same opaque outfit_id code and sha256 matches zipped bytes.
	var tryOnOutfits []string
	for _, p := range manifest.Photos {
		data, exists := files[p.File]
		if !exists {
			t.Fatalf("manifest photo %s missing from ZIP", p.File)
		}
		if sha256Hex(data) != p.Sha256 {
			t.Fatalf("sha256 mismatch for %s: manifest=%s actual=%s", p.File, p.Sha256, sha256Hex(data))
		}
		if p.Purpose == "try_on" {
			tryOnOutfits = append(tryOnOutfits, p.OutfitID)
		}
		// Privacy strings must not exist inside zipped image bytes either.
		for _, leak := range []string{"GPS_LAT_31.23", "SECRET_PROMPT_TEXT", "GIF_SECRET_COMMENT", "SECRET_GIF_XMP"} {
			if bytes.Contains(data, []byte(leak)) {
				t.Fatalf("zipped image %s leaked metadata %q", p.File, leak)
			}
		}
	}
	if len(tryOnOutfits) != 2 || tryOnOutfits[0] == "" || tryOnOutfits[0] != tryOnOutfits[1] {
		t.Fatalf("try_on photos must reuse same pack-local outfit_id, got %v", tryOnOutfits)
	}
}

func errorCodeOf(m map[string]any) string {
	if m == nil {
		return ""
	}
	if e, ok := m["error"].(map[string]any); ok {
		if c, ok := e["code"].(string); ok {
			return c
		}
	}
	return ""
}

func TestExportCharacterPackRejectsOversizedMedia(t *testing.T) {
	const (
		albumID = "alb_big_1"
		charID  = "ch_big_1"
		spaceID = "space-big-1"
	)
	oversizedLen := int64(maxPreviewBytes) + 1
	coreMux := http.NewServeMux()
	coreMux.HandleFunc("/v2/me", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"identity": map[string]any{
					"type":       "admin",
					"manager_id": testManagerID,
					"owner_id":   spaceID,
					"space_ids":  []string{spaceID},
				},
				"characters": []map[string]any{{
					"revision": 1, "character_id": charID,
					"space_id":     spaceID,
					"display_name": "大图角色",
					"album_id":     albumID,
					"mode":         "standalone",
				}},
				"bindings":    []map[string]any{},
				"next_cursor": "",
			},
		})
	})
	coreMux.HandleFunc("/v2/albums/"+albumID+"/photos/search", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		items := []map[string]any{}
		if body["purpose"] == "daily" {
			items = []map[string]any{{
				"photo_id":       "ph_big",
				"version_id":     "ver_big",
				"revision":       1,
				"purpose":        "daily",
				"sha256":         strings.Repeat("a", 64),
				"availability":   "current",
				"visual_summary": "超大文件",
				"media_type":     "image",
				"tags":           []string{},
			}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"projection":         "character_pack",
				"items":              items,
				"next_cursor":        "",
				"inventory_revision": "inv_big_1",
			},
		})
	})
	coreMux.HandleFunc("/v2/albums/"+albumID+"/photos/ver_big/media", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		chunk := make([]byte, 1<<20)
		var written int64
		for written < oversizedLen {
			n := int64(len(chunk))
			if remaining := oversizedLen - written; remaining < n {
				n = remaining
			}
			_, _ = w.Write(chunk[:n])
			written += n
		}
	})
	coreTS := httptest.NewServer(coreMux)
	defer coreTS.Close()

	root := t.TempDir()
	managerFile := filepath.Join(root, "v2_manager.local.json")
	installationsFile := filepath.Join(root, "manage_installations.json")
	writeJSON(t, managerFile, map[string]any{
		"manager_id": testManagerID, "space_id": spaceID,
		"token_env": "TEST_MANAGE_MANAGER_TOKEN", "token": testManagerToken,
	})
	writeJSON(t, installationsFile, InstallationsFile{Installations: []Installation{{
		InstanceID: testInstanceID, CoreBaseURL: coreTS.URL, SpaceID: spaceID, InstanceSecret: testInstanceSecret,
	}}})
	var manageSrv *Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		manageSrv.Handler().ServeHTTP(w, r)
	}))
	defer ts.Close()
	cfg := &Config{
		Listen:                ts.Listener.Addr().String(),
		PublicBaseURL:         ts.URL,
		CoreBaseURL:           coreTS.URL,
		SpaceID:               spaceID,
		ManagerCredentialFile: managerFile,
		InstallationsFile:     installationsFile,
	}
	var err error
	manageSrv, err = New(cfg, Options{CoreHTTPClient: coreTS.Client()})
	if err != nil {
		t.Fatal(err)
	}
	sid, _, err := manageSrv.sessions.create(testInstanceID, spaceID, coreTS.URL, manageSrv.now())
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/manage/api/albums/"+albumID+"/character-pack", nil)
	req.Host = strings.TrimPrefix(ts.URL, "http://")
	req.Header.Set("Cookie", manageCookieName+"="+sid)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("expected oversized media export to fail, got 200")
	}
	if ct := resp.Header.Get("Content-Type"); strings.Contains(ct, "application/zip") {
		t.Fatalf("oversized export must not deliver zip, Content-Type=%q", ct)
	}
}

func TestPackCoverOutsideExport(t *testing.T) {
	candidates := []coverCandidate{{versionID: "v1", file: "garden", purpose: "daily", summary: "garden"}, {versionID: "v2", file: "portrait", purpose: "daily", summary: "portrait"}}
	if got := pickPackCover(candidates, "outside"); got != "portrait" {
		t.Fatal(got)
	}
	if got := pickPackCover(candidates, "v1"); got != "garden" {
		t.Fatal(got)
	}
}

func makeTestRGBAPNGWithC2PA(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 12, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 12; x++ {
			alpha := uint8(255)
			if x < 4 {
				alpha = 0
			} else if x < 8 {
				alpha = 128
			}
			img.SetNRGBA(x, y, color.NRGBA{R: 40, G: 180, B: 220, A: alpha})
		}
	}
	var base bytes.Buffer
	if err := png.Encode(&base, img); err != nil {
		t.Fatal(err)
	}
	raw := base.Bytes()
	iendStart := len(raw) - 12
	var out bytes.Buffer
	out.Write(raw[:iendStart])
	writeChunk := func(typ string, data []byte) {
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(data)))
		out.Write(l[:])
		out.WriteString(typ)
		out.Write(data)
		h := crc32.NewIEEE()
		h.Write([]byte(typ))
		h.Write(data)
		binary.BigEndian.PutUint32(l[:], h.Sum32())
		out.Write(l[:])
	}
	writeChunk("caBX", []byte("JUMBF_C2PA_SEEDREAM_PROVENANCE_SECRET"))
	writeChunk("tIME", []byte{0x07, 0xEA, 12, 26, 20, 0, 0})
	writeChunk("eXIf", []byte("EXIF_SEEDREAM_SECRET"))
	writeChunk("tEXt", []byte("Software\x00Seedream-5.5-SECRET"))
	out.Write(raw[iendStart:])
	return out.Bytes()
}

func TestW3KCharacterPackLosslessStrippingAndExportImport(t *testing.T) {
	// 1. Seedream-style RGBA PNG with caBX/tIME/eXIf/tEXt strips cleanly and preserves Alpha channel.
	rgbaPNG := makeTestRGBAPNGWithC2PA(t)
	strippedPNG, detail, err := stripImageMetadataWithDetail(rgbaPNG)
	if err != nil {
		t.Fatalf("stripImageMetadataWithDetail(rgbaPNG) failed: %v (detail=%q)", err, detail)
	}
	if strippedPNG.Ext != ".png" || strippedPNG.MediaType != "image" {
		t.Fatalf("unexpected stripped png meta: %+v", strippedPNG)
	}
	for _, needle := range []string{"caBX", "JUMBF_C2PA", "EXIF_SEEDREAM_SECRET", "Seedream-5.5-SECRET", "tIME", "eXIf", "tEXt"} {
		if bytes.Contains(strippedPNG.Data, []byte(needle)) {
			t.Fatalf("stripped RGBA PNG still contains %q", needle)
		}
	}
	origPNG, err := png.Decode(bytes.NewReader(rgbaPNG))
	if err != nil {
		t.Fatal(err)
	}
	cleanPNG, err := png.Decode(bytes.NewReader(strippedPNG.Data))
	if err != nil {
		t.Fatalf("cleaned RGBA PNG decode failed: %v", err)
	}
	for _, pt := range [][2]int{{1, 1}, {5, 5}, {10, 10}} {
		if origPNG.At(pt[0], pt[1]) != cleanPNG.At(pt[0], pt[1]) {
			t.Fatalf("RGBA pixel/alpha mismatch at %v: orig=%v clean=%v", pt, origPNG.At(pt[0], pt[1]), cleanPNG.At(pt[0], pt[1]))
		}
	}

	// 2. Mixed-media export: caBX RGBA PNG + EXIF JPEG (magic-detected regardless of ext) + WebP with EXIF/XMP.
	jpgRaw := makeTestJPEGWithPrivacy(t)
	webpRaw := makeTestWebPWithPrivacy()
	const (
		albumID = "alb_w3k_mix"
		spaceID = "sp_w3k_mix"
	)
	mediaByVer := map[string][]byte{
		"ver_png_cabx": rgbaPNG,
		"ver_jpg_ext":  jpgRaw,
		"ver_webp_raw": webpRaw,
	}
	coreMux := http.NewServeMux()
	coreMux.HandleFunc("/v2/me", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"identity": map[string]any{
					"type":       "admin",
					"manager_id": testManagerID,
					"owner_id":   spaceID,
					"space_ids":  []string{spaceID},
				},
				"characters": []map[string]any{{
					"album_id":         albumID,
					"character_id":     "char_w3k",
					"space_id":         spaceID,
					"display_name":     "汐雾测试",
					"mode":             "standalone",
					"revision":         1,
					"cover_version_id": "ver_png_cabx",
				}},
				"bindings":    []map[string]any{},
				"next_cursor": "",
			},
		})
	})
	coreMux.HandleFunc("/v2/albums/"+albumID+"/photos/search", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		items := []map[string]any{}
		if body["purpose"] == "daily" && (body["cursor"] == nil || body["cursor"] == "") {
			items = []map[string]any{
				{
					"photo_id": "p_png", "version_id": "ver_png_cabx", "revision": 1,
					"purpose": "daily", "sha256": sha256Hex(rgbaPNG), "availability": "current",
					"visual_summary": "透明立绘测试", "media_type": "image", "tags": []string{"日常"},
				},
				{
					"photo_id": "p_jpg", "version_id": "ver_jpg_ext", "revision": 1,
					"purpose": "daily", "sha256": sha256Hex(jpgRaw), "availability": "current",
					"visual_summary": "带EXIF的JPEG测试", "media_type": "image", "tags": []string{"书桌"},
				},
				{
					"photo_id": "p_webp", "version_id": "ver_webp_raw", "revision": 1,
					"purpose": "daily", "sha256": sha256Hex(webpRaw), "availability": "current",
					"visual_summary": "WebP测试", "media_type": "image", "tags": []string{"自拍"},
				},
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"projection": "character_pack", "items": items,
				"next_cursor": "", "inventory_revision": "inv_w3k_1",
			},
		})
	})
	for vid, data := range mediaByVer {
		vid, data := vid, data
		coreMux.HandleFunc("/v2/albums/"+albumID+"/photos/"+vid+"/media", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(data)
		})
	}
	coreTS := httptest.NewServer(coreMux)
	defer coreTS.Close()

	root := t.TempDir()
	managerFile := filepath.Join(root, "v2_manager.local.json")
	installationsFile := filepath.Join(root, "manage_installations.json")
	writeJSON(t, managerFile, map[string]any{
		"manager_id": testManagerID, "space_id": spaceID,
		"token_env": "TEST_MANAGE_MANAGER_TOKEN", "token": testManagerToken,
	})
	writeJSON(t, installationsFile, InstallationsFile{Installations: []Installation{{
		InstanceID: testInstanceID, CoreBaseURL: coreTS.URL, SpaceID: spaceID, InstanceSecret: testInstanceSecret,
	}}})
	var logBuf bytes.Buffer
	var manageSrv *Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		manageSrv.Handler().ServeHTTP(w, r)
	}))
	defer ts.Close()
	manageSrv, err = New(&Config{
		Listen: ts.Listener.Addr().String(), PublicBaseURL: ts.URL, CoreBaseURL: coreTS.URL,
		SpaceID: spaceID, ManagerCredentialFile: managerFile, InstallationsFile: installationsFile,
	}, Options{CoreHTTPClient: coreTS.Client(), Logger: newTestLogger(&logBuf)})
	if err != nil {
		t.Fatal(err)
	}
	sid, _, err := manageSrv.sessions.create(testInstanceID, spaceID, coreTS.URL, manageSrv.now())
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/manage/api/albums/"+albumID+"/character-pack", nil)
	req.Host = strings.TrimPrefix(ts.URL, "http://")
	req.Header.Set("Cookie", manageCookieName+"="+sid)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	zipBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 exporting mixed character pack, got %d body=%s", resp.StatusCode, string(zipBytes))
	}

	// Verify ZIP contents and re-parse via parseCharacterPackZIP (re-import fidelity).
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatalf("invalid exported zip: %v", err)
	}
	var manifest packManifest
	files := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = b
		if f.Name == "manifest.json" {
			if err := json.Unmarshal(b, &manifest); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(manifest.Photos) != 3 {
		t.Fatalf("expected 3 photos in manifest, got %d", len(manifest.Photos))
	}
	exts := map[string]bool{}
	for _, p := range manifest.Photos {
		data := files[p.File]
		if len(data) == 0 || sha256Hex(data) != p.Sha256 {
			t.Fatalf("photo %s digest mismatch", p.File)
		}
		exts[filepath.Ext(p.File)] = true
		for _, secret := range []string{"JUMBF_C2PA", "GPS_LAT_31.23", "SECRET_WEBP_EXIF_GPS"} {
			if bytes.Contains(data, []byte(secret)) {
				t.Fatalf("exported %s still contains %q", p.File, secret)
			}
		}
	}
	if !exts[".png"] || !exts[".jpg"] || !exts[".webp"] {
		t.Fatalf("expected magic-detected .png/.jpg/.webp entries, got %+v", exts)
	}
	parsed, parseErr := parseAndValidateManifest(files["manifest.json"])
	if parseErr != nil {
		t.Fatalf("re-import parseAndValidateManifest failed: %+v", parseErr)
	}
	if len(parsed.Photos) != 3 {
		t.Fatalf("re-import parsed photo count=%d, want 3", len(parsed.Photos))
	}

	// 3. Corrupted bytes still fail closed with 422 / unsafe_media and emit sanitized server log with asset ID.
	mediaByVer["ver_png_cabx"] = []byte("NOT_A_VALID_IMAGE_STREAM_12345")
	badMux := http.NewServeMux()
	badMux.HandleFunc("/v2/me", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"identity": map[string]any{
					"type":       "admin",
					"manager_id": testManagerID,
					"owner_id":   spaceID,
					"space_ids":  []string{spaceID},
				},
				"characters": []map[string]any{{
					"album_id": albumID, "character_id": "char_w3k", "space_id": spaceID,
					"display_name": "坏图测试", "mode": "standalone", "revision": 1,
				}},
				"bindings":    []map[string]any{},
				"next_cursor": "",
			},
		})
	})
	badMux.HandleFunc("/v2/albums/"+albumID+"/photos/search", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		items := []map[string]any{}
		if body["purpose"] == "daily" && (body["cursor"] == nil || body["cursor"] == "") {
			items = []map[string]any{{
				"photo_id": "p_bad_99", "version_id": "ver_bad_99", "revision": 1,
				"purpose": "daily", "sha256": sha256Hex(mediaByVer["ver_png_cabx"]), "availability": "current",
				"visual_summary": "损坏图", "media_type": "image",
			}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"projection": "character_pack", "items": items, "next_cursor": "", "inventory_revision": "inv_bad_1"},
		})
	})
	badMux.HandleFunc("/v2/albums/"+albumID+"/photos/ver_bad_99/media", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(mediaByVer["ver_png_cabx"])
	})
	badCoreTS := httptest.NewServer(badMux)
	defer badCoreTS.Close()
	writeJSON(t, installationsFile, InstallationsFile{Installations: []Installation{{
		InstanceID: testInstanceID, CoreBaseURL: badCoreTS.URL, SpaceID: spaceID, InstanceSecret: testInstanceSecret,
	}}})
	logBuf.Reset()
	badManage, err := New(&Config{
		Listen: ts.Listener.Addr().String(), PublicBaseURL: ts.URL, CoreBaseURL: badCoreTS.URL,
		SpaceID: spaceID, ManagerCredentialFile: managerFile, InstallationsFile: installationsFile,
	}, Options{CoreHTTPClient: badCoreTS.Client(), Logger: newTestLogger(&logBuf)})
	if err != nil {
		t.Fatal(err)
	}
	badSID, _, err := badManage.sessions.create(testInstanceID, spaceID, badCoreTS.URL, badManage.now())
	if err != nil {
		t.Fatal(err)
	}
	manageSrv = badManage
	badReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/manage/api/albums/"+albumID+"/character-pack", nil)
	badReq.Host = strings.TrimPrefix(ts.URL, "http://")
	badReq.Header.Set("Cookie", manageCookieName+"="+badSID)
	badResp, err := ts.Client().Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	badBody, _ := io.ReadAll(badResp.Body)
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(badBody), `"unsafe_media"`) {
		t.Fatalf("expected 422 unsafe_media for corrupt image, got %d body=%s", badResp.StatusCode, string(badBody))
	}
	logged := logBuf.String()
	if !strings.Contains(logged, "ver_bad_99") || !strings.Contains(logged, "p_bad_99") || !strings.Contains(logged, "unrecognized image magic") {
		t.Fatalf("expected sanitized failure reason and asset IDs in server log, got: %s", logged)
	}
}
