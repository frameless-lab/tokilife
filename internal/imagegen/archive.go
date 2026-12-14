package imagegen

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
	_ "golang.org/x/image/webp"

	"github.com/frameless-lab/tokilife/internal/media"
)

// ImageValidation holds technical integrity and SHA-256 verification results.
type ImageValidation struct {
	Valid  bool   `json:"valid"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	SHA256 string `json:"sha256"`
	Bytes  int    `json:"bytes"`
	Reason string `json:"reason"`
}

// ValidateImageFile validates an image on disk using pure Go decoders and computes its SHA-256.
func ValidateImageFile(path string) ImageValidation {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ImageValidation{Valid: false, Reason: "file_missing"}
	}
	if len(raw) == 0 {
		return ImageValidation{Valid: false, Reason: "empty_file"}
	}
	sum := sha256.Sum256(raw)
	shaHex := hex.EncodeToString(sum[:])

	info, err := media.ValidateImageBytes(raw, "", false)
	if err != nil {
		return ImageValidation{
			Valid:  false,
			SHA256: shaHex,
			Bytes:  len(raw),
			Reason: "corrupt_image:" + err.Error(),
		}
	}
	return ImageValidation{
		Valid:  true,
		Width:  info.Width,
		Height: info.Height,
		SHA256: shaHex,
		Bytes:  len(raw),
		Reason: "ok",
	}
}

// ArchiveRecord describes a single shot entry for contact sheet rendering.
type ArchiveRecord struct {
	ShotID        string `json:"shot_id"`
	SceneTag      string `json:"scene_tag"`
	ShotMode      string `json:"shot_mode"`
	Status        string `json:"status"`
	OutputRelPath string `json:"output_rel_path"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	Valid         bool   `json:"valid"`
}

// ContactSheetOptions configures contact sheet geometry.
type ContactSheetOptions struct {
	Cols   int
	ThumbW int
	ThumbH int
}

// loadCJKFace tries system CJK .ttc/.ttf fonts and falls back smoothly to basicfont.Face7x13.
func loadCJKFace(size float64) (font.Face, func()) {
	winDir := os.Getenv("WINDIR")
	if winDir == "" {
		winDir = `C:\Windows`
	}
	candidates := []string{
		filepath.Join(winDir, "Fonts", "msyh.ttc"),
		filepath.Join(winDir, "Fonts", "msyhbd.ttc"),
		filepath.Join(winDir, "Fonts", "simhei.ttf"),
		filepath.Join(winDir, "Fonts", "simsun.ttc"),
		"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
		"/usr/share/fonts/truetype/wqy/wqy-zenhei.ttc",
		"/System/Library/Fonts/PingFang.ttc",
	}
	for _, p := range candidates {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var parsed *opentype.Font
		if strings.EqualFold(filepath.Ext(p), ".ttc") {
			col, err := sfnt.ParseCollection(data)
			if err != nil || col.NumFonts() == 0 {
				continue
			}
			parsed, err = col.Font(0)
			if err != nil {
				continue
			}
		} else {
			parsed, err = opentype.Parse(data)
			if err != nil {
				continue
			}
		}
		face, err := opentype.NewFace(parsed, &opentype.FaceOptions{
			Size:    size,
			DPI:     72,
			Hinting: font.HintingFull,
		})
		if err == nil {
			return face, func() { _ = face.Close() }
		}
	}
	return basicfont.Face7x13, func() {}
}

// BuildContactSheet renders a pure Go thumbnail contact sheet with CJK-safe labels and writes it atomically.
func BuildContactSheet(records []ArchiveRecord, batchDir, outPath string, opts ContactSheetOptions) error {
	cols := opts.Cols
	if cols < 1 {
		cols = 3
	}
	thumbW := opts.ThumbW
	if thumbW <= 0 {
		thumbW = 360
	}
	thumbH := opts.ThumbH
	if thumbH <= 0 {
		thumbH = 240
	}
	n := len(records)
	if n < 1 {
		n = 1
	}
	rows := (n + cols - 1) / cols
	pad := 16
	labelH := 56
	cellW := thumbW + pad*2
	cellH := thumbH + labelH + pad*2

	sheet := image.NewRGBA(image.Rect(0, 0, cols*cellW, rows*cellH))
	draw.Draw(sheet, sheet.Bounds(), &image.Uniform{C: color.RGBA{R: 24, G: 26, B: 32, A: 255}}, image.Point{}, draw.Src)

	faceTitle, closeTitle := loadCJKFace(15)
	defer closeTitle()
	faceSub, closeSub := loadCJKFace(13)
	defer closeSub()

	borderColor := color.RGBA{R: 62, G: 68, B: 82, A: 255}
	missingFill := color.RGBA{R: 40, G: 44, B: 52, A: 255}
	corruptFill := color.RGBA{R: 48, G: 32, B: 36, A: 255}
	titleColor := color.RGBA{R: 235, G: 240, B: 248, A: 255}
	subColor := color.RGBA{R: 168, G: 178, B: 196, A: 255}

	for idx, rec := range records {
		r := idx / cols
		c := idx % cols
		x0 := c*cellW + pad
		y0 := r*cellH + pad

		drawRectOutline(sheet, image.Rect(x0-2, y0-2, x0+thumbW+2, y0+thumbH+labelH), borderColor)

		thumbRect := image.Rect(x0, y0, x0+thumbW, y0+thumbH)
		if rec.OutputRelPath != "" {
			imgPath := filepath.Join(batchDir, filepath.FromSlash(rec.OutputRelPath))
			if raw, err := os.ReadFile(imgPath); err == nil {
				if src, _, err := image.Decode(bytes.NewReader(raw)); err == nil {
					fittedRect := fitContainRect(src.Bounds(), thumbRect)
					draw.BiLinear.Scale(sheet, fittedRect, src, src.Bounds(), draw.Over, nil)
				} else {
					draw.Draw(sheet, thumbRect, &image.Uniform{C: corruptFill}, image.Point{}, draw.Src)
				}
			} else {
				draw.Draw(sheet, thumbRect, &image.Uniform{C: missingFill}, image.Point{}, draw.Src)
			}
		} else {
			draw.Draw(sheet, thumbRect, &image.Uniform{C: missingFill}, image.Point{}, draw.Src)
		}

		shotID := firstNonEmpty(rec.ShotID, fmt.Sprintf("shot_%d", idx+1))
		sceneTag := firstNonEmpty(rec.SceneTag, "default")
		shotMode := firstNonEmpty(rec.ShotMode, "standard")
		status := rec.Status
		if status == "" {
			if rec.Valid {
				status = "ok"
			} else {
				status = "missing"
			}
		}
		line1 := truncateRunes(fmt.Sprintf("%s [%s] (%s)", shotID, sceneTag, shotMode), 42)
		line2 := truncateRunes(fmt.Sprintf("%s | %dx%d", status, rec.Width, rec.Height), 48)

		drawTextLine(sheet, x0+4, y0+thumbH+22, line1, titleColor, faceTitle)
		drawTextLine(sheet, x0+4, y0+thumbH+44, line2, subColor, faceSub)
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, sheet); err != nil {
		return err
	}
	return media.WriteBytesAtomic(outPath, buf.Bytes())
}

func fitContainRect(src, box image.Rectangle) image.Rectangle {
	sw, sh := src.Dx(), src.Dy()
	bw, bh := box.Dx(), box.Dy()
	if sw <= 0 || sh <= 0 || bw <= 0 || bh <= 0 {
		return box
	}
	scaleX := float64(bw) / float64(sw)
	scaleY := float64(bh) / float64(sh)
	scale := scaleX
	if scaleY < scale {
		scale = scaleY
	}
	fw := max(1, int(float64(sw)*scale))
	fh := max(1, int(float64(sh)*scale))
	ox := box.Min.X + (bw-fw)/2
	oy := box.Min.Y + (bh-fh)/2
	return image.Rect(ox, oy, ox+fw, oy+fh)
}

func drawRectOutline(dst *image.RGBA, r image.Rectangle, c color.Color) {
	for x := r.Min.X; x < r.Max.X; x++ {
		dst.Set(x, r.Min.Y, c)
		dst.Set(x, r.Max.Y-1, c)
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		dst.Set(r.Min.X, y, c)
		dst.Set(r.Max.X-1, y, c)
	}
}

func drawTextLine(dst *image.RGBA, x, y int, text string, c color.Color, face font.Face) {
	d := &font.Drawer{
		Dst:  dst,
		Src:  image.NewUniform(c),
		Face: face,
		Dot:  fixed.P(x, y),
	}
	d.DrawString(text)
}

func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}
