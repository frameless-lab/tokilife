package media

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 120, G: 175, B: 225, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestMediaSignerRoundTripAndExpiry(t *testing.T) {
	keyHex := strings.Repeat("ab", 32)
	signer, err := NewMediaSigner(keyHex, 120)
	if err != nil {
		t.Fatalf("NewMediaSigner: %v", err)
	}
	fixedNow := time.Unix(1700000000, 0)
	signer.now = func() time.Time { return fixedNow }

	signed := signer.URL("dafeyu", "local-owner", "home/day/coat/sofa.png", "dafeyu.0123456789abcdef0123456789abcdef")
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	q := u.Query()
	exp, err := strconv.ParseInt(q.Get("expires"), 10, 64)
	if err != nil {
		t.Fatalf("parse expires: %v", err)
	}
	if !signer.Valid("dafeyu", "local-owner", "home/day/coat/sofa.png", q.Get("delivery_id"), exp, q.Get("sig")) {
		t.Fatalf("expected valid signature")
	}
	// Wrong owner must fail
	if signer.Valid("dafeyu", "other-owner", "home/day/coat/sofa.png", q.Get("delivery_id"), exp, q.Get("sig")) {
		t.Fatalf("expected mismatch owner to fail")
	}
	// Expired must fail
	signer.now = func() time.Time { return time.Unix(exp, 0) }
	if signer.Valid("dafeyu", "local-owner", "home/day/coat/sofa.png", q.Get("delivery_id"), exp, q.Get("sig")) {
		t.Fatalf("expected expired signature to fail")
	}
}

func TestOpaqueMediaStore(t *testing.T) {
	dir := t.TempDir()
	store := NewOpaqueMediaStore(filepath.Join(dir, "opaque_media.json"))

	u, err := store.Issue("dafeyu", "local-owner", "item_1", "dafeyu.abcdef0123456789abcdef0123456789")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if !strings.HasPrefix(u, "/v1/media/") {
		t.Fatalf("unexpected url: %s", u)
	}
	id := strings.TrimPrefix(u, "/v1/media/")
	rec := store.Lookup(id)
	if rec == nil || rec.CharacterID != "dafeyu" || rec.ItemID != "item_1" {
		t.Fatalf("Lookup failed: %+v", rec)
	}
	if store.Lookup("not-valid-hex") != nil {
		t.Fatalf("expected invalid hex lookup to return nil")
	}
}

func TestPathSecurityAndImageValidation(t *testing.T) {
	root := t.TempDir()
	imgPath := filepath.Join(root, "home", "day", "coat", "ok.png")
	if err := os.MkdirAll(filepath.Dir(imgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imgPath, makeTestPNG(t, 16, 16), 0o644); err != nil {
		t.Fatal(err)
	}

	// Valid path
	abs, ok := ResolveMedia(root, "home/day/coat/ok.png")
	if !ok {
		t.Fatalf("expected ResolveMedia to succeed")
	}

	// Path traversal blocked
	if _, ok := ResolveMedia(root, "../outside.png"); ok {
		t.Fatalf("expected traversal to be rejected")
	}
	if _, ok := ResolveMedia(root, "home/../../outside.png"); ok {
		t.Fatalf("expected nested traversal to be rejected")
	}
	if _, ok := ResolveMedia(root, "home/day/coat/ok.png\x00.jpg"); ok {
		t.Fatalf("expected null byte to be rejected")
	}

	// OpenMedia validates PNG
	f, ct, err := OpenMedia(root, "home/day/coat/ok.png", abs)
	if err != nil {
		t.Fatalf("OpenMedia failed: %v", err)
	}
	_ = f.Close()
	if ct != "image/png" {
		t.Fatalf("content type = %q, want image/png", ct)
	}

	// Spoofed extension (.jpg containing PNG bytes) must fail
	spoofPath := filepath.Join(root, "home", "day", "coat", "spoof.jpg")
	if err := os.WriteFile(spoofPath, makeTestPNG(t, 8, 8), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := OpenMedia(root, "home/day/coat/spoof.jpg", ""); err == nil {
		t.Fatalf("expected spoofed extension to fail OpenMedia")
	}

	// Animated WebP detection (RIFF....WEBP + VP8X with anim flag)
	fakeAnimWebP := []byte{
		'R', 'I', 'F', 'F', 22, 0, 0, 0,
		'W', 'E', 'B', 'P',
		'V', 'P', '8', 'X', 10, 0, 0, 0,
		0x02, 0, 0, 0, 0, 0, 0, 0, 0, 0,
	}
	if !IsAnimatedWebP(fakeAnimWebP) {
		t.Fatalf("expected IsAnimatedWebP to detect VP8X anim bit")
	}
}
