package studio

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReferenceManifest(t *testing.T) {
	idx, err := loadRefThumbIndex()
	if err != nil || len(idx.Outfits) != 18 || len(idx.Scenes) != 24 || len(refOriginals) != 54 {
		t.Fatal("manifest mismatch", err)
	}
	for _, o := range idx.Outfits {
		if refOriginals[o.RelPath] == "" {
			t.Fatal(o.RelPath)
		}
	}
	for _, o := range idx.Scenes {
		if refOriginals[o.RelPath] == "" {
			t.Fatal(o.RelPath)
		}
	}
	roots := map[string]string{"outfits": t.TempDir(), "scenes": t.TempDir(), "whitebox": t.TempDir()}
	manifest := map[string]string{}
	for rel := range refOriginals {
		category, name, _ := strings.Cut(rel, "/")
		path := filepath.Join(roots[category], name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(rel), 0600); err != nil {
			t.Fatal(err)
		}
		manifest[rel] = fmt.Sprintf("%x", sha256.Sum256([]byte(rel)))
	}
	if _, ok := verifyRefImages(roots, refOriginals, ""); ok {
		t.Fatal("unrelated images")
	}
	if _, ok := verifyRefImages(roots, manifest, ""); !ok {
		t.Fatal("complete")
	}
	if err := os.Remove(filepath.Join(roots["whitebox"], "cam07_bedroom_wide_color.png")); err != nil {
		t.Fatal(err)
	}
	if _, ok := verifyRefImages(roots, manifest, ""); ok {
		t.Fatal("missing camera")
	}
}
func TestReferenceOriginal(t *testing.T) {
	zip := os.Getenv("REF_TEST_ZIP")
	if zip == "" {
		t.Skip("release fixture not supplied")
	}
	srv, err := New(Options{DefaultWorkDir: t.TempDir(), SettingsPath: filepath.Join(t.TempDir(), "settings.json")})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	if srv.refPackStatusPayload()["references_ready"] != false {
		t.Fatal("missing pack")
	}
	n, m, root, err := srv.extractAndMountRefPack(zip)
	if err != nil || n != 18 || m != 24 || srv.refPackStatusPayload()["references_ready"] != true {
		t.Fatal(n, m, err)
	}
	idx, _ := loadRefThumbIndex()
	for _, rel := range []string{idx.Outfits[0].RelPath, idx.Scenes[0].RelPath} {
		endpoint := ts.URL + "/api/studio/refpack/original?path=" + url.QueryEscape(rel)
		res, err := http.Get(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(b)) != refOriginals[rel] {
			t.Fatal(rel, res.Status)
		}
		if filepath.Ext(rel) == ".png" {
			cfg, err := png.DecodeConfig(bytes.NewReader(b))
			if err != nil {
				t.Fatal(err)
			}
			t.Log(cfg.Width, cfg.Height)
		}
	}
	if err := os.Remove(filepath.Join(root, idx.Scenes[0].RelPath)); err != nil {
		t.Fatal(err)
	}
	res, err := http.Get(ts.URL + "/api/studio/refpack/original?path=" + url.QueryEscape(idx.Outfits[0].RelPath))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatal("partial pack")
	}
}
