// Package replenish implements the bounded Worker Pool async visual replenishment pipeline
// with concurrency deduplication, pure Go dHash near-duplicate filtering, and atomic manifest updates.
package replenish

import (
	"bytes"
	"image"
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

// SisterDHashThreshold is the stricter Hamming distance for sister_refusal micro-motion shots,
// rejecting only identical or virtually unchanged outputs.
const SisterDHashThreshold = 1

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

// ComputeDHashImage resizes img to 9x8 via BiLinear, converts the 72 sampled
// pixels to Rec.601 grayscale, and packs the 64 adjacent horizontal pixel
// comparisons into a uint64 without allocating a full-resolution gray buffer.
func ComputeDHashImage(src image.Image) uint64 {
	b := src.Bounds()
	smallRGBA := image.NewRGBA(image.Rect(0, 0, 9, 8))
	draw.BiLinear.Scale(smallRGBA, smallRGBA.Bounds(), src, b, draw.Src, nil)

	var luma [8][9]uint8
	for row := 0; row < 8; row++ {
		for col := 0; col < 9; col++ {
			c := smallRGBA.RGBAAt(col, row)
			// Rec.601 luma on 8-bit channels matching Pillow convert("L")
			luma[row][col] = uint8(0.299*float64(c.R) + 0.587*float64(c.G) + 0.114*float64(c.B) + 0.5)
		}
	}

	var hash uint64
	for row := 0; row < 8; row++ {
		for col := 0; col < 8; col++ {
			hash <<= 1
			if luma[row][col] > luma[row][col+1] {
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

// IsNearDuplicateWithDistance checks whether candidatePath has dHash Hamming distance <= threshold
// against any peer, and also returns the minimum Hamming distance observed across readable peers.
func IsNearDuplicateWithDistance(candidatePath string, peers []string, threshold int) (dup bool, minDist int, compared bool) {
	if len(peers) == 0 {
		return false, -1, false
	}
	if threshold < 0 {
		threshold = DefaultDHashThreshold
	}
	candHash, err := ComputeDHash(candidatePath)
	if err != nil {
		return false, -1, false
	}
	minDist = 65
	for _, peer := range peers {
		peerHash, err := ComputeDHash(peer)
		if err != nil {
			continue
		}
		dist := HammingDistance(candHash, peerHash)
		if !compared || dist < minDist {
			minDist = dist
			compared = true
		}
	}
	if !compared {
		return false, -1, false
	}
	return minDist <= threshold, minDist, true
}

// IsNearDuplicate returns true if candidatePath has dHash Hamming distance <= threshold against any peer.
func IsNearDuplicate(candidatePath string, peers []string, threshold int) bool {
	dup, _, _ := IsNearDuplicateWithDistance(candidatePath, peers, threshold)
	return dup
}
