// Package imagegen provides pure Go cloud image generation drivers, config loading,
// reference image downsampling, and offline contact-sheet rendering (zero CGO).
package imagegen

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/frameless-lab/tokilife/internal/media"
)

// Provider is the unified interface implemented by all cloud and manual image generation drivers.
type Provider interface {
	Name() string
	Model() string
	EstimateCost(count int, size string, transparent bool, refCount int) (CostEstimate, error)
	Generate(ctx context.Context, req GenerateRequest) (*GenerateResult, error)
}

// GenerateRequest carries generation parameters for a single shot.
type GenerateRequest struct {
	Prompt         string
	RefImages      []string
	OutputPath     string
	Size           string
	Transparent    bool
	DryRun         bool
	ResponseFormat string
	OutputFormat   string
	Watermark      *bool
	HandoffDir     string
	TaskID         string
}

// GenerateResult summarizes the outcome of a Provider.Generate call.
type GenerateResult struct {
	OK               bool           `json:"ok"`
	Provider         string         `json:"provider"`
	Model            string         `json:"model"`
	OutputPath       string         `json:"output_path,omitempty"`
	ElapsedSeconds   float64        `json:"elapsed_seconds"`
	EstimatedCostCNY float64        `json:"estimated_cost_cny"`
	EstimatedCostUSD float64        `json:"estimated_cost_usd"`
	Currency         string         `json:"currency"`
	DryRun           bool           `json:"dry_run"`
	Metadata         map[string]any `json:"metadata,omitempty"`
	Message          string         `json:"message,omitempty"`
	Error            string         `json:"error,omitempty"`
}

// CostEstimate reports estimated unit and batch pricing plus any tier warnings.
type CostEstimate struct {
	Provider       string   `json:"provider"`
	Model          string   `json:"model"`
	ModelFamily    string   `json:"model_family,omitempty"`
	Count          int      `json:"count"`
	RefCount       int      `json:"ref_count"`
	Size           string   `json:"size"`
	Pixels         int      `json:"pixels,omitempty"`
	OutputTier     string   `json:"output_tier,omitempty"`
	TierMultiplier float64  `json:"tier_multiplier,omitempty"`
	Transparent    bool     `json:"transparent"`
	UnitPriceCNY   float64  `json:"unit_price_cny"`
	UnitPriceUnits int64    `json:"unit_price_units,omitempty"`
	UnitPriceUSD   float64  `json:"unit_price_usd"`
	TotalCNY       float64  `json:"total_cny"`
	TotalUnits     int64    `json:"total_units,omitempty"`
	TotalUSD       float64  `json:"total_usd"`
	Currency       string   `json:"currency"`
	ProxyMode      string   `json:"proxy_mode"`
	Warnings       []string `json:"warnings"`
}

// ProviderConfig holds per-provider YAML/JSON settings.
type ProviderConfig struct {
	BaseURL        string  `yaml:"base_url" json:"base_url"`
	Model          string  `yaml:"model" json:"model"`
	APIKeyEnv      string  `yaml:"api_key_env" json:"api_key_env"`
	APIKey         string  `yaml:"api_key,omitempty" json:"api_key,omitempty"`
	ProxyMode      string  `yaml:"proxy_mode" json:"proxy_mode"`
	ResponseFormat string  `yaml:"response_format,omitempty" json:"response_format,omitempty"`
	OutputFormat   string  `yaml:"output_format,omitempty" json:"output_format,omitempty"`
	Watermark      *bool   `yaml:"watermark,omitempty" json:"watermark,omitempty"`
	UnitPriceCNY   float64 `yaml:"unit_price_cny" json:"unit_price_cny"`
	UnitPriceUSD   float64 `yaml:"unit_price_usd" json:"unit_price_usd"`
	Currency       string  `yaml:"currency" json:"currency"`
	TimeoutSeconds int     `yaml:"timeout_seconds" json:"timeout_seconds"`
	MaxRetries     int     `yaml:"max_retries,omitempty" json:"max_retries,omitempty"`
}

// ProvidersConfigFile mirrors config/image_providers.example.yaml.
type ProvidersConfigFile struct {
	DefaultProvider string                    `yaml:"default_provider" json:"default_provider"`
	Providers       map[string]ProviderConfig `yaml:"providers" json:"providers"`
}

// DefaultProvidersConfig returns the built-in provider defaults matching Python's DEFAULT_PROVIDER_CONFIG.
func DefaultProvidersConfig() *ProvidersConfigFile {
	f := false
	return &ProvidersConfigFile{
		DefaultProvider: "volcengine_seedream",
		Providers: map[string]ProviderConfig{
			"volcengine_seedream": {
				BaseURL:        "https://ark.cn-beijing.volces.com/api/v3/images/generations",
				Model:          "doubao-seedream-5-5-261028",
				APIKeyEnv:      "ARK_API_KEY",
				ProxyMode:      "direct",
				ResponseFormat: "b64_json",
				Watermark:      &f,
				UnitPriceCNY:   0.13,
				Currency:       "CNY",
				TimeoutSeconds: 180,
				MaxRetries:     2,
			},
			"minimax_h3": {
				BaseURL:        "https://api.minimax.chat/v1/image_generation",
				Model:          "image-01",
				APIKeyEnv:      "MINIMAX_API_KEY",
				ProxyMode:      "direct",
				UnitPriceCNY:   0.25,
				Currency:       "CNY",
				TimeoutSeconds: 180,
				MaxRetries:     2,
			},
			"openai_gpt_image": {
				BaseURL:        "https://api.openai.com/v1/images/generations",
				Model:          "gpt-image-2.6-flare",
				APIKeyEnv:      "OPENAI_API_KEY",
				ProxyMode:      "env",
				UnitPriceUSD:   0.04,
				Currency:       "USD",
				TimeoutSeconds: 120,
				MaxRetries:     2,
			},
			"openai_compatible": {
				BaseURL:        "https://example.com/v1/images/generations",
				Model:          "custom-image-model",
				APIKeyEnv:      "IMAGE_API_KEY",
				ProxyMode:      "env",
				UnitPriceUSD:   0.03,
				Currency:       "USD",
				TimeoutSeconds: 120,
				MaxRetries:     2,
			},
			"manual_handoff": {
				Model:        "web-ui-manual",
				ProxyMode:    "direct",
				UnitPriceCNY: 0,
				UnitPriceUSD: 0,
				Currency:     "CNY",
			},
		},
	}
}

// LoadProviderConfig loads image_providers YAML/JSON from configPath or standard search paths,
// falling back to DefaultProvidersConfig if none exists.
func LoadProviderConfig(configPath string) (*ProvidersConfigFile, error) {
	var candidates []string
	if strings.TrimSpace(configPath) != "" {
		candidates = []string{configPath}
	} else {
		if envPath := strings.TrimSpace(os.Getenv("TOKILIFE_IMAGE_PROVIDERS_CONFIG")); envPath != "" {
			candidates = append(candidates, envPath)
		}
		candidates = append(candidates,
			filepath.Join("config", "image_providers.yaml"),
			filepath.Join("config", "image_providers.json"),
			filepath.Join("config", "image_providers.example.yaml"),
		)
	}
	for _, p := range candidates {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
		cfg := DefaultProvidersConfig()
		var parsed ProvidersConfigFile
		if strings.EqualFold(filepath.Ext(p), ".json") {
			if err := json.Unmarshal(data, &parsed); err != nil {
				return nil, fmt.Errorf("parse %s: %w", p, err)
			}
		} else {
			if err := yaml.Unmarshal(data, &parsed); err != nil {
				return nil, fmt.Errorf("parse %s: %w", p, err)
			}
		}
		if parsed.DefaultProvider != "" {
			cfg.DefaultProvider = parsed.DefaultProvider
		}
		for k, v := range parsed.Providers {
			cfg.Providers[k] = v
		}
		return cfg, nil
	}
	return DefaultProvidersConfig(), nil
}

// HTTPClientConfig configures retries and proxy behavior for cloud requests.
type HTTPClientConfig struct {
	Client       *http.Client
	ProxyMode    string
	Timeout      time.Duration
	MaxRetries   int
	RetryBaseDur time.Duration
}

func newHTTPClient(proxyMode string, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 180 * time.Second
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if strings.EqualFold(proxyMode, "direct") {
		tr.Proxy = nil
	} else {
		tr.Proxy = http.ProxyFromEnvironment
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}
}

func postJSONWithRetry(
	ctx context.Context,
	cfg HTTPClientConfig,
	endpoint string,
	payload map[string]any,
	headers map[string]string,
	redactSecret string,
) (map[string]any, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	client := cfg.Client
	if client == nil {
		client = newHTTPClient(cfg.ProxyMode, cfg.Timeout)
	}
	maxRetries := cfg.MaxRetries
	if maxRetries < 0 {
		maxRetries = 0
	}
	baseBackoff := cfg.RetryBaseDur
	if baseBackoff <= 0 {
		baseBackoff = 500 * time.Millisecond
	}

	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
		if err != nil {
			return nil, sanitizeErr(err, redactSecret)
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}

		resp, err := client.Do(req)
		if err != nil {
			lastErr = sanitizeErr(fmt.Errorf("network error calling %s: %w", endpoint, err), redactSecret)
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil, lastErr
			}
			if attempt < maxRetries {
				if waitErr := sleepWithContext(ctx, baseBackoff<<attempt); waitErr != nil {
					return nil, waitErr
				}
				continue
			}
			return nil, lastErr
		}

		raw, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = sanitizeErr(readErr, redactSecret)
			if attempt < maxRetries {
				if waitErr := sleepWithContext(ctx, baseBackoff<<attempt); waitErr != nil {
					return nil, waitErr
				}
				continue
			}
			return nil, lastErr
		}

		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			lastErr = sanitizeErr(fmt.Errorf("HTTP %d from %s: %s", resp.StatusCode, endpoint, truncateStr(string(raw), 300)), redactSecret)
			if attempt < maxRetries {
				if waitErr := sleepWithContext(ctx, baseBackoff<<attempt); waitErr != nil {
					return nil, waitErr
				}
				continue
			}
			return nil, lastErr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, sanitizeErr(fmt.Errorf("HTTP %d from %s: %s", resp.StatusCode, endpoint, truncateStr(string(raw), 300)), redactSecret)
		}

		if len(bytes.TrimSpace(raw)) == 0 {
			return map[string]any{}, nil
		}
		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return nil, sanitizeErr(fmt.Errorf("invalid JSON response from %s: %w", endpoint, err), redactSecret)
		}
		return decoded, nil
	}
	return nil, lastErr
}

func downloadBinary(ctx context.Context, cfg HTTPClientConfig, imageURL string) ([]byte, error) {
	client := cfg.Client
	if client == nil {
		client = newHTTPClient(cfg.ProxyMode, cfg.Timeout)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("download image HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func saveImageFromResponse(ctx context.Context, providerName string, cfg HTTPClientConfig, resp map[string]any, outputPath string) (string, error) {
	var b64Data, imageURL string

	if dataList, ok := resp["data"].([]any); ok && len(dataList) > 0 {
		if first, ok := dataList[0].(map[string]any); ok {
			b64Data = firstNonEmpty(asString(first["b64_json"]), asString(first["base64"]))
			imageURL = asString(first["url"])
		}
	}
	if b64Data == "" && imageURL == "" {
		if images, ok := resp["images"].([]any); ok && len(images) > 0 {
			switch first := images[0].(type) {
			case string:
				if strings.HasPrefix(first, "data:") {
					if idx := strings.Index(first, ","); idx >= 0 {
						b64Data = first[idx+1:]
					}
				} else if strings.HasPrefix(first, "http") {
					imageURL = first
				} else {
					b64Data = first
				}
			case map[string]any:
				b64Data = firstNonEmpty(asString(first["b64_json"]), asString(first["base64"]))
				imageURL = asString(first["url"])
			}
		}
	}
	if b64Data == "" && imageURL == "" {
		if dataMap, ok := resp["data"].(map[string]any); ok {
			if urls, ok := dataMap["image_urls"].([]any); ok && len(urls) > 0 {
				imageURL = asString(urls[0])
			}
			b64Data = firstNonEmpty(asString(dataMap["b64_json"]), asString(dataMap["image_base64"]))
		}
	}

	var imgBytes []byte
	var err error
	if b64Data != "" {
		imgBytes, err = base64.StdEncoding.DecodeString(b64Data)
		if err != nil {
			return "", fmt.Errorf("%s invalid base64 image: %w", providerName, err)
		}
	} else if imageURL != "" {
		imgBytes, err = downloadBinary(ctx, cfg, imageURL)
		if err != nil {
			return "", fmt.Errorf("%s download image failed: %w", providerName, err)
		}
	} else {
		return "", fmt.Errorf("%s response missing b64_json or image url", providerName)
	}

	if err := media.WriteBytesAtomic(outputPath, imgBytes); err != nil {
		return "", err
	}
	return outputPath, nil
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func sanitizeErr(err error, secret string) error {
	if err == nil || secret == "" {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), secret, "****"))
}

func truncateStr(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen]
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ClassifyProviderError maps raw HTTP or network errors into user-friendly diagnostic categories.
func ClassifyProviderError(err error) (code string, friendly string) {
	if err == nil {
		return "ok", ""
	}
	msg := err.Error()
	low := strings.ToLower(msg)

	switch {
	case strings.Contains(low, "missing") && strings.Contains(low, "api key"),
		strings.Contains(msg, "缺少") && strings.Contains(msg, "API Key"),
		strings.Contains(low, "http 401"),
		strings.Contains(low, "http 403"),
		strings.Contains(low, "unauthorized"),
		strings.Contains(low, "authentication"),
		strings.Contains(low, "invalidapikey"),
		strings.Contains(low, "invalid api key"),
		strings.Contains(low, "invalid_api_key"),
		strings.Contains(low, "access denied"):
		return "invalid_key", "API Key 无效或未授权，请检查是否复制完整（不要包含多余空格或换行）。"

	case strings.Contains(low, "http 404"),
		strings.Contains(low, "invalidendpointormodel"),
		strings.Contains(low, "modelnotfound"),
		strings.Contains(low, "model_not_found"),
		strings.Contains(low, "does not exist"),
		strings.Contains(low, "not found"),
		strings.Contains(low, "未启用模型"),
		strings.Contains(low, "未开通"):
		return "model_not_enabled", "模型或接入点未开通：请确认已在火山方舟控制台开通 Seedream 模型推理权限。"

	case strings.Contains(low, "http 402"),
		strings.Contains(low, "http 429"),
		strings.Contains(low, "quota"),
		strings.Contains(low, "insufficient"),
		strings.Contains(low, "arrearage"),
		strings.Contains(low, "overdue"),
		strings.Contains(low, "rate limit"),
		strings.Contains(msg, "余额不足"),
		strings.Contains(msg, "额度"):
		return "insufficient_quota", "账户余额或免费额度不足（或触发限流），请前往火山方舟控制台检查余额与配额。"

	case errors.Is(err, context.DeadlineExceeded),
		strings.Contains(low, "network error"),
		strings.Contains(low, "deadline exceeded"),
		strings.Contains(low, "timeout"),
		strings.Contains(low, "connection refused"),
		strings.Contains(low, "no such host"),
		strings.Contains(low, "tls"),
		strings.Contains(low, "proxy"),
		strings.Contains(low, "eof"),
		strings.Contains(low, "dial tcp"):
		return "network_error", "网络或代理连接异常，请检查本机网络、DNS 或代理软件设置（火山方舟默认直连）。"

	default:
		return "unknown_error", "连通测试未通过，请检查 Key、模型权限或稍后重试。"
	}
}
