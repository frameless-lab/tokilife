package manage

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/frameless-lab/tokilife"
)

func TestStudioS2EmbeddedStyleAnchorRoute(t *testing.T) {
	fx := newStage3Fixture(t)
	cookie, _ := fx.session()

	// Unauthenticated request must be rejected with 401.
	unauthResp, _ := fx.do(http.MethodGet, "/manage/studio-api/api/studio/style-anchor/file", nil, nil)
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET status=%d, want 401", unauthResp.StatusCode)
	}

	// Authenticated manage session can fetch embedded style anchor PNG with nosniff.
	resp, body := fx.do(http.MethodGet, "/manage/studio-api/api/studio/style-anchor/file", nil, map[string]string{
		"Cookie": manageCookieName + "=" + cookie,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated GET status=%d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type=%q, want image/png", ct)
	}
	if nosniff := resp.Header.Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("X-Content-Type-Options=%q, want nosniff", nosniff)
	}
	if !bytes.Equal(body, tokilife.StyleAnchorPNG) {
		t.Fatalf("body mismatch: got %d bytes, want %d bytes", len(body), len(tokilife.StyleAnchorPNG))
	}
}
