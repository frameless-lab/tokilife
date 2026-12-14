package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/image/webp"
)

// MaxImagePixels guards against decompression bombs (25 megapixels).
const MaxImagePixels = 25_000_000

// ImageInfo summarizes validated image dimensions and format.
type ImageInfo struct {
	Format   string
	Width    int
	Height   int
	Animated bool
}

// IsAnimatedWebP inspects RIFF/WEBP container chunks to detect an ANIM chunk.
func IsAnimatedWebP(data []byte) bool {
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return false
	}
	offset := 12
	for offset+8 <= len(data) {
		chunkID := string(data[offset : offset+4])
		chunkSize := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		if chunkID == "ANIM" {
			return true
		}
		if chunkID == "VP8X" && offset+9 <= len(data) {
			// Bit 1 (0x02) of VP8X flags byte indicates animation.
			if data[offset+8]&0x02 != 0 {
				return true
			}
		}
		if chunkSize < 0 {
			break
		}
		step := 8 + chunkSize + (chunkSize & 1)
		if step <= 0 || offset+step > len(data) {
			break
		}
		offset += step
	}
	return false
}

// ValidateImageReader validates an image stream against expectedFormat (or any supported format if empty).
// When rejectAnimated is true, animated WebP or multi-frame GIF is rejected.
func ValidateImageReader(r io.Reader, expectedFormat string, rejectAnimated bool) (ImageInfo, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return ImageInfo{}, err
	}
	return ValidateImageBytes(raw, expectedFormat, rejectAnimated)
}

// ValidateImageBytes validates image header, dimensions, pixel limit, animation flag, and full decode.
func ValidateImageBytes(data []byte, expectedFormat string, rejectAnimated bool) (ImageInfo, error) {
	if len(data) == 0 {
		return ImageInfo{}, errors.New("empty image data")
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return ImageInfo{}, fmt.Errorf("invalid image header: %w", err)
	}
	if expectedFormat != "" && format != expectedFormat {
		return ImageInfo{}, fmt.Errorf("image format mismatch: got %s, want %s", format, expectedFormat)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return ImageInfo{}, errors.New("invalid image dimensions")
	}
	if int64(cfg.Width)*int64(cfg.Height) > MaxImagePixels {
		return ImageInfo{}, fmt.Errorf("image exceeds pixel limit (%dx%d)", cfg.Width, cfg.Height)
	}

	animated := false
	switch format {
	case "png":
		if _, err := png.Decode(bytes.NewReader(data)); err != nil {
			return ImageInfo{}, fmt.Errorf("corrupt png: %w", err)
		}
	case "jpeg":
		if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
			return ImageInfo{}, fmt.Errorf("corrupt jpeg: %w", err)
		}
	case "gif":
		g, err := gif.DecodeAll(bytes.NewReader(data))
		if err != nil {
			return ImageInfo{}, fmt.Errorf("corrupt gif: %w", err)
		}
		animated = len(g.Image) > 1
	case "webp":
		animated = IsAnimatedWebP(data)
		if animated && rejectAnimated {
			return ImageInfo{}, errors.New("animated webp is not allowed")
		}
		if !animated {
			if _, err := webp.Decode(bytes.NewReader(data)); err != nil {
				return ImageInfo{}, fmt.Errorf("corrupt webp: %w", err)
			}
		}
	default:
		return ImageInfo{}, fmt.Errorf("unsupported image format: %s", format)
	}

	if animated && rejectAnimated {
		return ImageInfo{}, errors.New("animated image is not allowed")
	}

	return ImageInfo{
		Format:   format,
		Width:    cfg.Width,
		Height:   cfg.Height,
		Animated: animated,
	}, nil
}

// OpenMedia securely opens, TOCTOU-verifies, and integrity-validates an indexed media file.
// Caller is responsible for closing the returned *os.File.
func OpenMedia(root, relPath, expectedAbsPath string) (*os.File, string, error) {
	resolved, ok := ResolveMedia(root, relPath)
	if !ok {
		return nil, "", errors.New("media path could not be resolved")
	}
	if expectedAbsPath != "" && filepath.Clean(resolved) != filepath.Clean(expectedAbsPath) {
		return nil, "", errors.New("media path does not match catalog")
	}

	expectedStat, err := os.Stat(resolved)
	if err != nil {
		return nil, "", err
	}
	f, err := os.Open(resolved)
	if err != nil {
		return nil, "", err
	}
	closeOnErr := true
	defer func() {
		if closeOnErr {
			_ = f.Close()
		}
	}()

	openedStat, err := f.Stat()
	if err != nil {
		return nil, "", err
	}
	resolvedAgain, okAgain := ResolveMedia(root, relPath)
	if !os.SameFile(expectedStat, openedStat) || !okAgain || filepath.Clean(resolvedAgain) != filepath.Clean(resolved) {
		return nil, "", errors.New("media path changed during open")
	}

	ext := strings.ToLower(filepath.Ext(resolved))
	imgType, ok := SupportedImageTypes[ext]
	if !ok {
		return nil, "", errors.New("unsupported media extension")
	}

	if _, err := ValidateImageReader(f, imgType.Format, false); err != nil {
		return nil, "", err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, "", err
	}

	closeOnErr = false
	return f, imgType.ContentType, nil
}
