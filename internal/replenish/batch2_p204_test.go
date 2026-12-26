package replenish

import (
	"image"
	"image/color"
	"testing"
)

// TestComputeDHashImageDirectSampleConsistency verifies P2-04:
// direct 9x8 scaling in ComputeDHashImage produces deterministic hashes
// (0 distance for identical images, max distance 64 for inverted gradients).
func TestComputeDHashImageDirectSampleConsistency(t *testing.T) {
	makeGrad := func(invert bool) image.Image {
		img := image.NewRGBA(image.Rect(0, 0, 180, 160))
		for y := 0; y < 160; y++ {
			for x := 0; x < 180; x++ {
				v := uint8(x * 255 / 179)
				if invert {
					v = 255 - v
				}
				img.SetRGBA(x, y, color.RGBA{R: v, G: v, B: v, A: 255})
			}
		}
		return img
	}

	h1 := ComputeDHashImage(makeGrad(false))
	h2 := ComputeDHashImage(makeGrad(false))
	hInv := ComputeDHashImage(makeGrad(true))

	if d := HammingDistance(h1, h2); d != 0 {
		t.Fatalf("identical gradient distance = %d, want 0", d)
	}
	if d := HammingDistance(h1, hInv); d != 64 {
		t.Fatalf("inverted gradient distance = %d, want 64 (h1=%016x hInv=%016x)", d, h1, hInv)
	}
}

// TestInferTryOnTimeSlotPrecompiledRules verifies P2-04 precompiled regexes.
func TestInferTryOnTimeSlotPrecompiledRules(t *testing.T) {
	cases := []struct {
		stem string
		want string
	}{
		{"outfit_midnight_dress", "late_night"},
		{"深夜睡衣", "late_night"},
		{"sunset-walk", "evening"},
		{"傍晚公园", "evening"},
		{"morning_coffee", "day"},
		{"白天通勤", "day"},
		{"knight_armor", "any"}, // must not match "night" inside "knight"
		{"birthday_cake", "any"}, // must not match "day" inside "birthday"
	}
	for _, tc := range cases {
		if got := inferTryOnTimeSlot(tc.stem); got != tc.want {
			t.Fatalf("inferTryOnTimeSlot(%q) = %q, want %q", tc.stem, got, tc.want)
		}
	}
}
