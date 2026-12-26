package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
)

func makePNGFor(t *testing.T, width, height int, r, g, b byte) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for x := 0; x < width; x++ {
		for y := 0; y < height; y++ {
			img.Set(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeGIFFor(t *testing.T, frames int) []byte {
	t.Helper()
	pal := color.Palette{color.Black, color.White, color.RGBA{R: 200, G: 20, B: 20, A: 255}}
	anim := &gif.GIF{}
	for i := 0; i < frames; i++ {
		img := image.NewPaletted(image.Rect(0, 0, 8, 8), pal)
		img.SetColorIndex(0, 0, uint8(i%len(pal)))
		anim.Image = append(anim.Image, img)
		anim.Delay = append(anim.Delay, 10)
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, anim); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	return buf.Bytes()
}

func sha256HexBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func dailyUploadFields(data []byte, sourceRef, summary string) map[string]any {
	return map[string]any{
		"source_ref":     sourceRef,
		"purpose":        "daily",
		"sha256":         sha256HexBytes(data),
		"visual_summary": summary,
	}
}

func encodeMultipartUpload(t *testing.T, fields map[string]any, fileField, fileName string, data []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		switch val := v.(type) {
		case string:
			if err := mw.WriteField(k, val); err != nil {
				t.Fatal(err)
			}
		case []string:
			for _, item := range val {
				if err := mw.WriteField(k, item); err != nil {
					t.Fatal(err)
				}
			}
		case *[]string:
			for _, item := range *val {
				if err := mw.WriteField(k, item); err != nil {
					t.Fatal(err)
				}
			}
		default:
			t.Fatalf("unsupported multipart field type for %s: %T", k, v)
		}
	}
	if fileField != "" {
		part, err := mw.CreateFormFile(fileField, fileName)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), mw.FormDataContentType()
}

func (e *v2TestEnv) uploadPath(path, token, key string, fields map[string]any, data []byte) (*http.Response, map[string]any) {
	e.t.Helper()
	body, contentType := encodeMultipartUpload(e.t, fields, "file", "photo.png", data)
	req, err := http.NewRequest("POST", e.ts.URL+path, bytes.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	return e.doReq(req)
}

func (e *v2TestEnv) importDaily(albumID, token, key, sourceRef, summary string, data []byte) (*http.Response, map[string]any) {
	e.t.Helper()
	return e.uploadPath("/v2/albums/"+albumID+"/photo-versions", token, key, dailyUploadFields(data, sourceRef, summary), data)
}

func (e *v2TestEnv) rawRequest(method, path, token string, body []byte, contentType string, headers map[string]string) (*http.Response, []byte) {
	e.t.Helper()
	req, err := http.NewRequest(method, e.ts.URL+path, bytes.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp, raw
}

func (e *v2TestEnv) previewMedia(albumID, versionID, token string) (int, string, []byte, http.Header) {
	e.t.Helper()
	resp, raw := e.rawRequest("GET", "/v2/albums/"+albumID+"/photos/"+versionID+"/media", token, nil, "", nil)
	return resp.StatusCode, resp.Header.Get("Content-Type"), raw, resp.Header
}

func (e *v2TestEnv) bindHostToken(hostToken, adminToken, idemKey string, grants []map[string]any) string {
	e.t.Helper()
	proofBody := map[string]any{"intent": "link", "target_space_id": spaceForManager(adminToken)}
	resp, out := e.do("POST", "/v2/me/binding-proofs", hostToken, idemKey+"-proof", proofBody)
	if resp.StatusCode != 201 {
		e.t.Fatalf("R05 for host bind: %d %v", resp.StatusCode, out)
	}
	d := e.data(resp, out)
	proof := d["proof"].(string)
	bindingID := d["binding_id"].(string)
	body := map[string]any{"proof": proof, "mode": "link", "grants": grants}
	req := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, adminToken, idemKey, body)
	req.Header.Set("If-None-Match", "*")
	resp2, out2 := e.doReq(req)
	if resp2.StatusCode != 201 {
		e.t.Fatalf("R06 host bind: %d %v", resp2.StatusCode, out2)
	}
	return bindingID
}

func (e *v2TestEnv) replaceGrants(adminToken, bindingID, key string, grants []map[string]any) {
	e.t.Helper()
	binding, err := e.srv.v2.store.GetBinding(bindingID)
	if err != nil {
		e.t.Fatal(err)
	}
	body := map[string]any{"grants": grants}
	upd := e.albumRequest("PUT", "/v2/me/bindings/"+bindingID, adminToken, key, body)
	upd.Header.Set("If-Match", fmt.Sprintf(`"%d"`, binding.Revision))
	resp, out := e.doReq(upd)
	if resp.StatusCode != 200 {
		e.t.Fatalf("replace grants: %d %v", resp.StatusCode, out)
	}
}

func (e *v2TestEnv) revokeGrant(adminToken, bindingID, albumID, key string) {
	e.t.Helper()
	e.replaceGrants(adminToken, bindingID, key, []map[string]any{})
}

func decodeJSONMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode json: %v (%s)", err, string(raw))
	}
	return out
}

func countTable(t *testing.T, e *v2TestEnv, table string) int {
	t.Helper()
	if !strings.Contains(" assets bindings characters deliveries generations grants operations ", " "+table+" ") {
		t.Fatalf("unexpected table %s", table)
	}
	var n int
	if err := e.srv.v2.store.DB().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}
