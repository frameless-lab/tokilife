// Package replenish implements the bounded Worker Pool async visual replenishment pipeline
// with concurrency deduplication, pure Go dHash near-duplicate filtering, and atomic manifest updates.
package replenish

import (
	"bytes"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math/bits"
	"os"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// DefaultDHashThreshold is the maximum Hamming distance considered a near-duplicate.
const DefaultDHashThreshold = 3

// ComputeDHash computes a 64-bit difference hash (9x8 grayscale bilinear resize) in pure Go.
func ComputeDHash(imagePath string) (uint64, error) {
	raw, err := os.ReadFile(imagePath)
	if err != nil {
		return 0, err
	}
	return ComputeDHashBytes(raw)
}

// ComputeDHashBytes computes a 64-bit difference hash from raw image bytes.
func ComputeDHashBytes(data []byte) (uint64, error) {
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	return ComputeDHashImage(src), nil
}

// ComputeDHashImage converts img to Rec.601 grayscale, resizes to 9x8 via BiLinear,
// and packs the 64 adjacent horizontal pixel comparisons into a uint64.
func ComputeDHashImage(src image.Image) uint64 {
	b := src.Bounds()
	gray := image.NewGray(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, _ := src.At(x, y).RGBA()
			// Rec.601 luma on 8-bit channels matching Pillow convert("L")
			r8 := float64(r >> 8)
			g8 := float64(g >> 8)
			b8 := float64(bl >> 8)
			luma := uint8(0.299*r8 + 0.587*g8 + 0.114*b8 + 0.5)
			gray.SetGray(x-b.Min.X, y-b.Min.Y, color.Gray{Y: luma})
		}
	}

	small := image.NewGray(image.Rect(0, 0, 9, 8))
	draw.BiLinear.Scale(small, small.Bounds(), gray, gray.Bounds(), draw.Src, nil)

	var hash uint64
	for row := 0; row < 8; row++ {
		for col := 0; col < 8; col++ {
			left := small.GrayAt(col, row).Y
			right := small.GrayAt(col+1, row).Y
			hash <<= 1
			if left > right {
				hash |= 1
			}
		}
	}
	return hash
}

// HammingDistance returns the number of differing bits between two 64-bit hashes.
func HammingDistance(a, b uint64) int {
	return bits.OnesCount64(a ^ b)
}

// IsNearDuplicate returns true if candidatePath has dHash Hamming distance <= threshold against any peer.
func IsNearDuplicate(candidatePath string, peers []string, threshold int) bool {
	if len(peers) == 0 {
		return false
	}
	if threshold < 0 {
		threshold = DefaultDHashThreshold
	}
	candHash, err := ComputeDHash(candidatePath)
	if err != nil {
		return false
	}
	for _, peer := range peers {
		peerHash, err := ComputeDHash(peer)
		if err != nil {
			continue
		}
		if HammingDistance(candHash, peerHash) <= threshold {
			return true
		}
	}
	return false
}
