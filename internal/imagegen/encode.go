package imagegen

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"mime"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	DefaultMaxRefDim   = 2048
	DefaultMaxRefBytes = 30 * 1024 * 1024
	DownsampleTrigger  = 4 * 1024 * 1024
)

// EncodeImageToDataURI encodes a local image into a lowercase Base64 Data URI (<= maxBytes),
// downsampling oversized reference images using pure Go draw.CatmullRom.
func EncodeImageToDataURI(imagePath string, maxDim, maxBytes int) (string, error) {
	if maxDim == 0 {
		maxDim = DefaultMaxRefDim
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxRefBytes
	}

	rawBytes, err := os.ReadFile(imagePath)
	if err != nil {
		return "", fmt.Errorf("参考图不存在: %s", imagePath)
	}

	ext := strings.ToLower(filepath.Ext(imagePath))
	mimeType := strings.ToLower(mime.TypeByExtension(ext))
	if mimeType == "" {
		switch ext {
		case ".png":
			mimeType = "image/png"
		case ".jpg", ".jpeg":
			mimeType = "image/jpeg"
		case ".webp":
			mimeType = "image/webp"
		case ".gif":
			mimeType = "image/gif"
		default:
			mimeType = "image/png"
		}
	}
	if idx := strings.Index(mimeType, ";"); idx >= 0 {
		mimeType = strings.TrimSpace(mimeType[:idx])
	}
	if mimeType == "image/jpg" {
		mimeType = "image/jpeg"
	}

	if len(rawBytes) > maxBytes || (maxDim > 0 && len(rawBytes) > DownsampleTrigger) {
		if resized, newMime, err := DownsampleImageBytes(rawBytes, mimeType, maxDim, len(rawBytes) > maxBytes); err == nil {
			rawBytes = resized
			mimeType = newMime
		}
	}

	if len(rawBytes) > maxBytes {
		return "", fmt.Errorf("参考图 %s 体积 (%d bytes) 超过 %d bytes 上限", filepath.Base(imagePath), len(rawBytes), maxBytes)
	}

	return fmt.Sprintf("data:%s;base64,%s", mimeType, base64.StdEncoding.EncodeToString(rawBytes)), nil
}

// DownsampleImageBytes scales an image down to fit within maxDim x maxDim (preserving aspect ratio)
// and re-encodes as PNG (preserving alpha when !forceJPEG) or JPEG (quality=88).
func DownsampleImageBytes(rawBytes []byte, origMime string, maxDim int, forceJPEG bool) ([]byte, string, error) {
	src, _, err := image.Decode(bytes.NewReader(rawBytes))
	if err != nil {
		return nil, origMime, err
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, origMime, fmt.Errorf("invalid image dimensions %dx%d", w, h)
	}

	needsResize := maxDim > 0 && (w > maxDim || h > maxDim)
	if !needsResize && !forceJPEG {
		return rawBytes, origMime, nil
	}

	dstW, dstH := w, h
	if needsResize {
		if w >= h {
			dstW = maxDim
			dstH = max(1, (h*maxDim)/w)
		} else {
			dstH = maxDim
			dstW = max(1, (w*maxDim)/h)
		}
	}

	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)

	var out bytes.Buffer
	if origMime == "image/png" && !forceJPEG && hasAlphaChannel(src) {
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(&out, dst); err != nil {
			return nil, origMime, err
		}
		return out.Bytes(), "image/png", nil
	}

	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 88}); err != nil {
		return nil, origMime, err
	}
	return out.Bytes(), "image/jpeg", nil
}

func hasAlphaChannel(img image.Image) bool {
	switch img.(type) {
	case *image.NRGBA, *image.RGBA, *image.NRGBA64, *image.RGBA64, *image.Paletted:
		return true
	default:
		return false
	}
}
