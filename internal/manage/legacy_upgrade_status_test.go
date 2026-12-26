package manage

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife/internal/legacyalbum"
)

func TestLegacyAlbumStatusReadOnlyAndCompletionGuards(t *testing.T) {
	baseDir := t.TempDir()
	dataDir := filepath.Join(baseDir, "data")
	assetsDir := filepath.Join(baseDir, "assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}

	fx := newStage3Fixture(t)
	coreCfgPath := filepath.Join(baseDir, "core_service.local.json")
	fx.srv.coreConfigFile = coreCfgPath
	t.Setenv("TEST_LEGACY_SIGN_KEY", strings.Repeat("ab", 32))
	t.Setenv("TEST_LEGACY_OWNER_TOKEN", "legacy-owner-token-123456")
	t.Setenv("TEST_MANAGE_MANAGER_TOKEN", testManagerToken)

	coreCfgBytes, _ := json.MarshalIndent(map[string]any{
		"data_dir":              dataDir,
		"media_signing_key_env": "TEST_LEGACY_SIGN_KEY",
		"owners": map[string]any{
			fx.srv.spaceID: map[string]any{
				"character_ids": []string{"dafeyu"},
				"token_env":     "TEST_LEGACY_OWNER_TOKEN",
			},
		},
		"characters": map[string]any{
			"dafeyu": map[string]any{"assets_dir": assetsDir, "timezone": "Asia/Shanghai"},
		},
		"v2_managers": map[string]any{
			"local-album-manager": map[string]any{
				"token_env": "TEST_MANAGE_MANAGER_TOKEN",
				"space_id":  fx.srv.spaceID,
			},
		},
	}, "", "  ")
	if err := os.WriteFile(coreCfgPath, coreCfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	cookie, csrf := fx.session()

	// Unauthenticated request is rejected.
	resp, _ := fxJSONReq(t, fx, http.MethodGet, "/manage/api/legacy-album/status", "", "", nil, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without session, got %d", resp.StatusCode)
	}

	// Before any run: status must be "idle" (never disguised as "none"), no paths/credentials.
	resp, raw := fxJSONReq(t, fx, http.MethodGet, "/manage/api/legacy-album/status", cookie, csrf, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status failed: %d %s", resp.StatusCode, raw)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if payload["status"] != "idle" || payload["completed"] != false {
		t.Fatalf("expected idle+not-completed, got %s", raw)
	}
	if strings.Contains(string(raw), baseDir) || strings.Contains(string(raw), testManagerToken) {
		t.Fatalf("status leaked path or token: %s", raw)
	}

	// Persist a completed space marker directly inside dataDir/legacy-album-upgrade/upgrade_state.json.
	stateFile := filepath.Join(dataDir, "legacy-album-upgrade", "upgrade_state.json")
	if err := os.MkdirAll(filepath.Dir(stateFile), 0o700); err != nil {
		t.Fatal(err)
	}
	marker := `{
  "version": 1,
  "space_id": "` + fx.srv.spaceID + `",
  "status": "completed",
  "completed": true,
  "completed_at": "2026-12-22T05:00:00Z",
  "updated_at": "2026-12-22T05:00:00Z",
  "roles": [
    {
      "display_name": "dafeyu",
      "scanned": 37,
      "previously_verified": 37,
      "added": 0,
      "pending": 0,
      "retryable": false
    }
  ]
}`
	if err := os.WriteFile(stateFile, []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}

	// Status reflects persisted completed snapshot without scanning legacy directories.
	resp, raw = fxJSONReq(t, fx, http.MethodGet, "/manage/api/legacy-album/status", cookie, csrf, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"status":"completed"`) || !strings.Contains(string(raw), `"previously_verified":37`) {
		t.Fatalf("unexpected completed status: %d %s", resp.StatusCode, raw)
	}

	// Old probe/preview/apply must refuse to re-scan once completed.
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/manage/api/legacy-album/probe", nil},
		{http.MethodGet, "/manage/api/legacy-album/preview?character=dafeyu", nil},
		{http.MethodPost, "/manage/api/legacy-album/apply", map[string]any{"character": "dafeyu", "confirm": "dafeyu", "confirmed": true}},
	} {
		resp, raw = fxJSONReq(t, fx, tc.method, tc.path, cookie, csrf, tc.body, nil)
		if resp.StatusCode != http.StatusConflict || !strings.Contains(string(raw), `"legacy_album_completed"`) {
			t.Fatalf("%s %s expected 409 legacy_album_completed, got %d %s", tc.method, tc.path, resp.StatusCode, raw)
		}
	}
}

func TestLegacyAlbumCompletedAfterAssetsDeletedAndLockBusy(t *testing.T) {
	baseDir := t.TempDir()
	dataDir := filepath.Join(baseDir, "data")
	missingAssetsDir := filepath.Join(baseDir, "deleted_assets")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Note: missingAssetsDir intentionally does NOT exist (simulating post-upgrade removal).

	fx := newStage3Fixture(t)
	coreCfgPath := filepath.Join(baseDir, "core_service.local.json")
	fx.srv.coreConfigFile = coreCfgPath
	t.Setenv("TEST_LEGACY_SIGN_KEY", strings.Repeat("ab", 32))
	t.Setenv("TEST_LEGACY_OWNER_TOKEN", "legacy-owner-token-123456")
	t.Setenv("TEST_MANAGE_MANAGER_TOKEN", testManagerToken)

	coreCfgBytes, _ := json.MarshalIndent(map[string]any{
		"data_dir":              dataDir,
		"media_signing_key_env": "TEST_LEGACY_SIGN_KEY",
		"owners": map[string]any{
			fx.srv.spaceID: map[string]any{
				"character_ids": []string{"dafeyu"},
				"token_env":     "TEST_LEGACY_OWNER_TOKEN",
			},
		},
		"characters": map[string]any{
			"dafeyu": map[string]any{"assets_dir": missingAssetsDir, "timezone": "Asia/Shanghai"},
		},
		"v2_managers": map[string]any{
			"local-album-manager": map[string]any{
				"token_env": "TEST_MANAGE_MANAGER_TOKEN",
				"space_id":  fx.srv.spaceID,
			},
		},
	}, "", "  ")
	if err := os.WriteFile(coreCfgPath, coreCfgBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	cookie, csrf := fx.session()

	// Case 1: Incomplete space with upgrade lock held -> old probe/preview/apply must return 409 legacy_album_busy.
	lock, err := legacyalbum.AcquireLockForDataDir(dataDir)
	if err != nil {
		t.Fatalf("acquire lock: %v", err)
	}
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/manage/api/legacy-album/probe", nil},
		{http.MethodGet, "/manage/api/legacy-album/preview?character=dafeyu", nil},
		{http.MethodPost, "/manage/api/legacy-album/apply", map[string]any{"character": "dafeyu", "confirm": "dafeyu", "confirmed": true}},
	} {
		resp, raw := fxJSONReq(t, fx, tc.method, tc.path, cookie, csrf, tc.body, nil)
		if resp.StatusCode != http.StatusConflict || !strings.Contains(string(raw), `"legacy_album_busy"`) {
			lock.Release()
			t.Fatalf("while locked %s %s expected 409 legacy_album_busy, got %d %s", tc.method, tc.path, resp.StatusCode, raw)
		}
	}
	lock.Release()

	// Case 2: Completed marker persisted while assets_dir is deleted -> startup + status + old routes never touch missingAssetsDir.
	stateFile := filepath.Join(dataDir, "legacy-album-upgrade", "upgrade_state.json")
	if err := os.MkdirAll(filepath.Dir(stateFile), 0o700); err != nil {
		t.Fatal(err)
	}
	marker := `{
  "version": 1,
  "space_id": "` + fx.srv.spaceID + `",
  "status": "completed",
  "completed": true,
  "completed_at": "2026-12-22T05:00:00Z",
  "updated_at": "2026-12-22T05:00:00Z",
  "roles": []
}`
	if err := os.WriteFile(stateFile, []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}

	// Trigger startup fast path in background and wait briefly for cached status.
	fx.srv.startLegacyUpgradeOnce(t.Context())
	resp, raw := fxJSONReq(t, fx, http.MethodGet, "/manage/api/legacy-album/status", cookie, csrf, nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"status":"completed"`) {
		t.Fatalf("status after deleted assets expected 200 completed, got %d %s", resp.StatusCode, raw)
	}
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/manage/api/legacy-album/probe", nil},
		{http.MethodGet, "/manage/api/legacy-album/preview?character=dafeyu", nil},
		{http.MethodPost, "/manage/api/legacy-album/apply", map[string]any{"character": "dafeyu", "confirm": "dafeyu", "confirmed": true}},
	} {
		resp, raw = fxJSONReq(t, fx, tc.method, tc.path, cookie, csrf, tc.body, nil)
		if resp.StatusCode != http.StatusConflict || !strings.Contains(string(raw), `"legacy_album_completed"`) {
			t.Fatalf("after deleted assets %s %s expected 409 legacy_album_completed, got %d %s", tc.method, tc.path, resp.StatusCode, raw)
		}
	}
}
