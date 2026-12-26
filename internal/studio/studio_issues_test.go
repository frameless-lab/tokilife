package studio

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestStudioServer(t *testing.T) (*StudioServer, *httptest.Server, string) {
	t.Helper()
	workDir := filepath.Join(t.TempDir(), "work")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Options{
		DefaultWorkDir: workDir,
		SettingsPath:   filepath.Join(t.TempDir(), ".local_settings.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Shutdown)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts, workDir
}

func postJSONMap(t *testing.T, url string, raw []byte) (*http.Response, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode response from %s: %v", url, err)
	}
	return resp, body
}

func TestEstimateValidationAndMinuteETA(t *testing.T) {
	_, ts, workDir := newTestStudioServer(t)

	invalidCases := []struct {
		name    string
		payload map[string]any
		wantSub string
	}{
		{
			name: "single_invalid_size",
			payload: map[string]any{
				"mode":   "single",
				"model":  modelFlagship,
				"size":   "bad-res-999",
				"prompt": "test",
			},
			wantSub: "无效的分辨率格式",
		},
		{
			name: "single_invalid_shot_mode",
			payload: map[string]any{
				"mode":      "single",
				"model":     modelFlagship,
				"size":      "1920x1080",
				"shot_mode": "invalid_mode",
				"prompt":    "test",
			},
			wantSub: "不支持的构图模式",
		},
		{
			name: "batch_invalid_size",
			payload: map[string]any{
				"mode":     "batch",
				"work_dir": workDir,
				"model":    modelFlagship,
				"size":     "1920x1080",
				"batch_shots": []map[string]any{
					{"shot_id": "s1", "prompt": "测试", "size": "not-a-size"},
				},
			},
			wantSub: "无效的分辨率格式",
		},
		{
			name: "batch_invalid_shot_mode",
			payload: map[string]any{
				"mode":     "batch",
				"work_dir": workDir,
				"model":    modelFlagship,
				"size":     "1920x1080",
				"batch_shots": []map[string]any{
					{"shot_id": "s1", "prompt": "测试", "shot_mode": "invalid_mode"},
				},
			},
			wantSub: "不支持的构图模式",
		},
		{
			name: "single_zero_size",
			payload: map[string]any{
				"mode":   "single",
				"model":  modelFlagship,
				"size":   "0x1080",
				"prompt": "test",
			},
			wantSub: "无效的分辨率格式",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.payload)
			resp, body := postJSONMap(t, ts.URL+"/api/studio/estimate", raw)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}
			if ok, _ := body["ok"].(bool); ok {
				t.Fatalf("expected ok=false, got %+v", body)
			}
			errMsg, _ := body["error"].(string)
			if !strings.Contains(errMsg, tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", errMsg, tc.wantSub)
			}
		})
	}

	// 150 shots with Seedream 5.5 flagship (20–30s each) => 3000–4500s => 50–75 分钟
	shots := make([]map[string]any, 150)
	for i := range shots {
		shots[i] = map[string]any{
			"shot_id": fmt.Sprintf("shot_%03d", i+1),
			"prompt":  "测试镜头",
		}
	}
	raw, _ := json.Marshal(map[string]any{
		"mode":        "batch",
		"work_dir":    workDir,
		"model":       modelFlagship,
		"size":        "1920x1080",
		"batch_shots": shots,
	})
	resp, body := postJSONMap(t, ts.URL+"/api/studio/estimate", raw)
	if resp.StatusCode != http.StatusOK || body["ok"] != true {
		t.Fatalf("150-shot estimate failed: %d %+v", resp.StatusCode, body)
	}
	etaText, _ := body["eta_text"].(string)
	if !strings.Contains(etaText, "分钟") {
		t.Fatalf("eta_text = %q, want minutes formatting", etaText)
	}
	if body["eta_min_sec"] != float64(3000) || body["eta_max_sec"] != float64(4500) {
		t.Fatalf("unexpected raw eta bounds: min=%v max=%v", body["eta_min_sec"], body["eta_max_sec"])
	}
}

func TestReplenishFloatRejectedWithFieldError(t *testing.T) {
	_, ts, _ := newTestStudioServer(t)

	cases := []struct {
		raw     string
		wantSub string
	}{
		{`{"max_daily_count": 1.5}`, "每天最多拍几张"},
		{`{"min_interval_minutes": 10.5}`, "至少间隔（分钟）"},
		{`{"max_daily_cny": "abc"}`, "每天预算上限"},
	}
	for _, tc := range cases {
		resp, body := postJSONMap(t, ts.URL+"/api/studio/replenish", []byte(tc.raw))
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, want 400", tc.raw, resp.StatusCode)
		}
		detail, _ := body["detail"].(string)
		if !strings.Contains(detail, tc.wantSub) {
			t.Fatalf("%s: detail = %q, want substring %q", tc.raw, detail, tc.wantSub)
		}
	}
}

func TestRebuildGalleryRejectsMissingDir(t *testing.T) {
	_, ts, _ := newTestStudioServer(t)
	missing := filepath.Join(t.TempDir(), "does_not_exist_999")
	raw, _ := json.Marshal(map[string]any{"work_dir": missing})
	resp, body := postJSONMap(t, ts.URL+"/api/studio/gallery/rebuild", raw)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body=%+v)", resp.StatusCode, body)
	}
	detail, _ := body["detail"].(string)
	if !strings.Contains(detail, "输出目录不存在") {
		t.Fatalf("detail = %q, want 输出目录不存在", detail)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("expected missing directory not to be created, stat err = %v", err)
	}
}
