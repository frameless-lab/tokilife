package imagegen

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
)

const (
	SeedreamUnitsPerCNY        int64 = 10_000
	Seedream55InputImageUnits  int64 = 500 // ¥0.05 per input reference image
	SeedreamTier1PixelLimit          = 2_610_000
	Seedream55Tier1PixelLimit        = 2_610_000 // <= 2.61M px (1K-1.5K): ¥0.13
	Seedream55Tier2PixelLimit        = 4_630_000 // <= 4.63M px (2K): ¥0.23
	Seedream55Tier3PixelLimit        = 8_300_000 // <= 8.30M px (UHD): ¥0.52
	Seedream55Tier1OutputUnits int64 = 1_300
	Seedream55Tier2OutputUnits int64 = 2_300
	Seedream55Tier3OutputUnits int64 = 5_200
	Seedream55MinPixels              = 921_600
	Seedream55MaxPixels              = 8_300_000
	Seedream55DefaultModel           = config.DefaultV2GenerationModel
)

var (
	sizeWxHRe              = regexp.MustCompile(`^(\d+)\s*[x*]\s*(\d+)$`)
	deprecatedOpenAIModels = map[string]bool{
		"gpt-image-1.5":    true,
		"gpt-image-1-mini": true,
		"gpt-image-1":      true,
	}
)

// ParseSizePixels parses "WxH" or "1K"/"2K"/"4K" into total pixel count, or 0 if unknown.
func ParseSizePixels(size string) int {
	s := strings.ToLower(strings.TrimSpace(size))
	if m := sizeWxHRe.FindStringSubmatch(s); m != nil {
		w, _ := strconv.Atoi(m[1])
		h, _ := strconv.Atoi(m[2])
		return w * h
	}
	switch s {
	case "1k":
		return 1024 * 1024
	case "2k":
		return 2048 * 2048
	case "4k":
		return 4096 * 4096
	default:
		return 0
	}
}

// SeedreamUsage holds parsed Volcano Engine Ark usage fields from /api/v3/images/generations.
type SeedreamUsage struct {
	InputImages     int
	HasInputImages  bool
	GeneratedImages int
	HasGenerated    bool
}

// SeedreamPricing holds pure-integer tiered pricing breakdown (1 CNY = 10000 units).
type SeedreamPricing struct {
	InputImages     int
	GeneratedImages int
	Pixels          int
	OutputTier      string
	InputUnits      int64
	OutputUnitPrice int64
	OutputUnits     int64
	TotalUnits      int64
	TotalCNY        float64
	Warnings        []string
}

func parseUsageNonNegInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		if x >= 0 {
			return x, true
		}
	case int64:
		if x >= 0 {
			return int(x), true
		}
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) && x >= 0 {
			return int(math.Round(x)), true
		}
	case json.Number:
		if n, err := x.Int64(); err == nil && n >= 0 {
			return int(n), true
		}
	}
	return 0, false
}

// ParseSeedreamUsage extracts usage.input_images and usage.generated_images from an Ark response.
func ParseSeedreamUsage(resp map[string]any) SeedreamUsage {
	if resp == nil {
		return SeedreamUsage{}
	}
	usageMap, ok := resp["usage"].(map[string]any)
	if !ok || usageMap == nil {
		return SeedreamUsage{}
	}
	var out SeedreamUsage
	if n, ok := parseUsageNonNegInt(usageMap["input_images"]); ok {
		out.InputImages = n
		out.HasInputImages = true
	}
	if n, ok := parseUsageNonNegInt(usageMap["generated_images"]); ok {
		out.GeneratedImages = n
		out.HasGenerated = true
	}
	return out
}

// EstimateSeedream55Units computes Seedream 5.5 tiered pricing in integer units (1 CNY = 10000 units).
// Generated count <= 0 charges 0. Pixels > 8,300,000 fall back to the top tier (¥0.52/image) with a warning.
func EstimateSeedream55Units(inputImages, generatedImages, pixels int) SeedreamPricing {
	if inputImages < 0 {
		inputImages = 0
	}
	if generatedImages <= 0 {
		return SeedreamPricing{
			InputImages:     inputImages,
			GeneratedImages: 0,
			Pixels:          pixels,
			OutputTier:      "none",
		}
	}
	var outUnit int64
	var tier string
	var warnings []string
	switch {
	case pixels <= 0 || pixels <= Seedream55Tier1PixelLimit:
		outUnit = Seedream55Tier1OutputUnits
		tier = "1k_1.5k"
	case pixels <= Seedream55Tier2PixelLimit:
		outUnit = Seedream55Tier2OutputUnits
		tier = "2k"
	case pixels <= Seedream55Tier3PixelLimit:
		outUnit = Seedream55Tier3OutputUnits
		tier = "uhd"
	default:
		outUnit = Seedream55Tier3OutputUnits
		tier = "uhd_cap"
		warnings = append(warnings, fmt.Sprintf("输出像素（%d px）超过 8,300,000 超清上限，已按最高档 ¥0.52/张保底估算，实际扣费以火山引擎费用中心账单为准。", pixels))
	}
	inputUnits := int64(inputImages) * Seedream55InputImageUnits
	outputUnits := int64(generatedImages) * outUnit
	totalUnits := inputUnits + outputUnits
	return SeedreamPricing{
		InputImages:     inputImages,
		GeneratedImages: generatedImages,
		Pixels:          pixels,
		OutputTier:      tier,
		InputUnits:      inputUnits,
		OutputUnitPrice: outUnit,
		OutputUnits:     outputUnits,
		TotalUnits:      totalUnits,
		TotalCNY:        float64(totalUnits) / float64(SeedreamUnitsPerCNY),
		Warnings:        warnings,
	}
}

func isBuiltinSeedream55Model(model string) bool {
	low := strings.ToLower(strings.TrimSpace(model))
	return low == "" || low == Seedream55DefaultModel || strings.Contains(low, "5-5") || strings.Contains(low, "5.5")
}

type seedreamProfile struct {
	Family              string
	CustomModel         bool
	SupportsTransparent bool
}

func resolveSeedreamProfile(model string) seedreamProfile {
	if isBuiltinSeedream55Model(model) {
		return seedreamProfile{
			Family:              "5.5",
			CustomModel:         false,
			SupportsTransparent: true,
		}
	}
	return seedreamProfile{
		Family:              "custom",
		CustomModel:         true,
		SupportsTransparent: true,
	}
}

func resolveAPIKey(cfg ProviderConfig, defaultEnv string) string {
	if k := strings.TrimSpace(cfg.APIKey); k != "" {
		return k
	}
	envName := strings.TrimSpace(cfg.APIKeyEnv)
	if envName == "" {
		envName = defaultEnv
	}
	return strings.TrimSpace(os.Getenv(envName))
}

func providerHTTPConfig(cfg ProviderConfig, defaultProxy string, client *http.Client) HTTPClientConfig {
	proxyMode := strings.ToLower(strings.TrimSpace(cfg.ProxyMode))
	if proxyMode != "direct" && proxyMode != "env" {
		proxyMode = defaultProxy
	}
	timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 180 * time.Second
	}
	retries := cfg.MaxRetries
	if retries == 0 {
		retries = 2
	}
	return HTTPClientConfig{
		Client:     client,
		ProxyMode:  proxyMode,
		Timeout:    timeout,
		MaxRetries: retries,
	}
}

// ProviderOption customizes provider construction (e.g. injecting a mock *http.Client).
type ProviderOption func(*providerOptions)

type providerOptions struct {
	httpClient   *http.Client
	retryBaseDur time.Duration
}

// WithHTTPClient injects a custom *http.Client (used by httptest mocks).
func WithHTTPClient(c *http.Client) ProviderOption {
	return func(o *providerOptions) { o.httpClient = c }
}

// WithRetryBaseDuration overrides exponential backoff base duration (useful in tests).
func WithRetryBaseDuration(d time.Duration) ProviderOption {
	return func(o *providerOptions) { o.retryBaseDur = d }
}

// VolcengineSeedreamProvider implements Volcano Engine Ark Seedream 5.5 flagship (and custom model IDs).
type VolcengineSeedreamProvider struct {
	cfg  ProviderConfig
	opts providerOptions
}

func (p *VolcengineSeedreamProvider) Name() string  { return "volcengine_seedream" }
func (p *VolcengineSeedreamProvider) Model() string { return p.cfg.Model }

func (p *VolcengineSeedreamProvider) validateAndWarn(size string, transparent bool) ([]string, error) {
	prof := resolveSeedreamProfile(p.cfg.Model)
	if transparent && !prof.SupportsTransparent {
		return nil, fmt.Errorf("模型 %s 不支持多图透明底 (transparent=true)；请改用 %s", p.cfg.Model, Seedream55DefaultModel)
	}
	pixels := ParseSizePixels(size)
	var warnings []string
	if prof.Family == "5.5" && pixels > 0 && pixels < Seedream55MinPixels {
		return nil, fmt.Errorf("模型 %s 尺寸 %s (%d px) 低于最小合法像素 %d", p.cfg.Model, size, pixels, Seedream55MinPixels)
	}
	if prof.CustomModel {
		warnings = append(warnings, fmt.Sprintf("当前使用自定义模型 %s，预估费用按 Seedream 5.5 阶梯价安全估算，实际费用以服务商账单为准。", p.cfg.Model))
	}
	return warnings, nil
}

func (p *VolcengineSeedreamProvider) EstimateCost(count int, size string, transparent bool, refCount int) (CostEstimate, error) {
	if count < 0 {
		count = 0
	}
	if refCount < 0 {
		refCount = 0
	}
	prof := resolveSeedreamProfile(p.cfg.Model)
	warnings, err := p.validateAndWarn(size, transparent)
	if err != nil {
		return CostEstimate{}, err
	}
	pixels := ParseSizePixels(size)
	perShot := EstimateSeedream55Units(refCount, 1, pixels)
	warnings = append(warnings, perShot.Warnings...)
	totalUnits := perShot.TotalUnits * int64(count)
	proxyMode := p.cfg.ProxyMode
	if proxyMode == "" {
		proxyMode = "direct"
	}
	return CostEstimate{
		Provider:       p.Name(),
		Model:          p.cfg.Model,
		ModelFamily:    prof.Family,
		Count:          count,
		RefCount:       refCount,
		Size:           size,
		Pixels:         pixels,
		OutputTier:     perShot.OutputTier,
		TierMultiplier: 1.0,
		Transparent:    transparent,
		UnitPriceCNY:   perShot.TotalCNY,
		UnitPriceUnits: perShot.TotalUnits,
		TotalCNY:       float64(totalUnits) / float64(SeedreamUnitsPerCNY),
		TotalUnits:     totalUnits,
		Currency:       "CNY",
		ProxyMode:      proxyMode,
		Warnings:       warnings,
	}, nil
}

func (p *VolcengineSeedreamProvider) Generate(ctx context.Context, req GenerateRequest) (*GenerateResult, error) {
	t0 := time.Now()
	size := req.Size
	if size == "" {
		size = "1920x1080"
	}
	est, err := p.EstimateCost(1, size, req.Transparent, len(req.RefImages))
	if err != nil {
		return &GenerateResult{OK: false, Provider: p.Name(), Model: p.cfg.Model, Error: err.Error()}, err
	}

	encodedRefs := make([]string, 0, len(req.RefImages))
	for _, refPath := range req.RefImages {
		uri, err := EncodeImageToDataURI(refPath, DefaultMaxRefDim, DefaultMaxRefBytes)
		if err != nil {
			return &GenerateResult{OK: false, Provider: p.Name(), Model: p.cfg.Model, Error: err.Error()}, err
		}
		encodedRefs = append(encodedRefs, uri)
	}

	respFmt := firstNonEmpty(req.ResponseFormat, p.cfg.ResponseFormat, "b64_json")
	watermark := false
	if req.Watermark != nil {
		watermark = *req.Watermark
	} else if p.cfg.Watermark != nil {
		watermark = *p.cfg.Watermark
	}

	payload := map[string]any{
		"model":           p.cfg.Model,
		"prompt":          req.Prompt,
		"size":            size,
		"response_format": respFmt,
		"watermark":       watermark,
	}
	if len(encodedRefs) == 1 {
		payload["image"] = encodedRefs[0]
	} else if len(encodedRefs) > 1 {
		payload["image"] = encodedRefs
	}
	if req.Transparent {
		payload["background"] = "transparent"
		payload["output_format"] = "png"
	} else if outFmt := strings.ToLower(firstNonEmpty(req.OutputFormat, p.cfg.OutputFormat)); outFmt == "png" || outFmt == "jpeg" {
		payload["output_format"] = outFmt
	}

	if req.DryRun {
		return &GenerateResult{
			OK:             true,
			Provider:       p.Name(),
			Model:          p.cfg.Model,
			OutputPath:     req.OutputPath,
			ElapsedSeconds: time.Since(t0).Seconds(),
			Currency:       "CNY",
			DryRun:         true,
			Metadata: map[string]any{
				"endpoint":   p.cfg.BaseURL,
				"ref_count":  len(encodedRefs),
				"proxy_mode": est.ProxyMode,
				"warnings":   est.Warnings,
				"estimate":   est,
			},
			Message: "dry-run: volcengine_seedream payload prepared",
		}, nil
	}

	apiKey := resolveAPIKey(p.cfg, "ARK_API_KEY")
	if apiKey == "" {
		err := fmt.Errorf("缺少火山方舟 API Key，请设置环境变量 %s", firstNonEmpty(p.cfg.APIKeyEnv, "ARK_API_KEY"))
		return &GenerateResult{OK: false, Provider: p.Name(), Model: p.cfg.Model, Error: err.Error()}, err
	}

	httpCfg := providerHTTPConfig(p.cfg, "direct", p.opts.httpClient)
	httpCfg.RetryBaseDur = p.opts.retryBaseDur

	resp, err := postJSONWithRetry(ctx, httpCfg, p.cfg.BaseURL, payload, map[string]string{
		"Authorization": "Bearer " + apiKey,
	}, apiKey)
	if err != nil {
		return &GenerateResult{OK: false, Provider: p.Name(), Model: p.cfg.Model, ElapsedSeconds: time.Since(t0).Seconds(), Error: err.Error()}, err
	}

	outPath := req.OutputPath
	if outPath == "" {
		outPath = "out_seedream.png"
	}
	saved, err := saveImageFromResponse(ctx, p.Name(), httpCfg, resp, outPath)
	if err != nil {
		return &GenerateResult{OK: false, Provider: p.Name(), Model: p.cfg.Model, ElapsedSeconds: time.Since(t0).Seconds(), Error: err.Error()}, err
	}

	usage := ParseSeedreamUsage(resp)
	inputImages := len(encodedRefs)
	usageSource := "fallback"
	if usage.HasInputImages {
		inputImages = usage.InputImages
		usageSource = "response"
	}
	generatedImages := 1
	if usage.HasGenerated {
		generatedImages = usage.GeneratedImages
		usageSource = "response"
	}
	actualPixels := 0
	if val := ValidateImageFile(saved); val.Valid && val.Width > 0 && val.Height > 0 {
		actualPixels = val.Width * val.Height
	}
	if actualPixels <= 0 {
		actualPixels = ParseSizePixels(size)
	}
	actualPricing := EstimateSeedream55Units(inputImages, generatedImages, actualPixels)
	warnings := append([]string(nil), est.Warnings...)
	warnings = append(warnings, actualPricing.Warnings...)

	return &GenerateResult{
		OK:               true,
		Provider:         p.Name(),
		Model:            p.cfg.Model,
		OutputPath:       saved,
		ElapsedSeconds:   round4(time.Since(t0).Seconds()),
		EstimatedCostCNY: actualPricing.TotalCNY,
		Currency:         "CNY",
		Metadata: map[string]any{
			"endpoint":               p.cfg.BaseURL,
			"ref_count":              inputImages,
			"usage_input_images":     inputImages,
			"usage_generated_images": generatedImages,
			"usage_source":           usageSource,
			"output_pixels":          actualPixels,
			"output_tier":            actualPricing.OutputTier,
			"estimated_units":        actualPricing.TotalUnits,
			"proxy_mode":             est.ProxyMode,
			"warnings":               warnings,
		},
		Message: "generated via " + p.Name(),
	}, nil
}

// GenericCloudProvider implements minimax_h3, openai_gpt_image, and openai_compatible.
type GenericCloudProvider struct {
	name          string
	defaultProxy  string
	defaultKeyEnv string
	cfg           ProviderConfig
	opts          providerOptions
}

func (p *GenericCloudProvider) Name() string  { return p.name }
func (p *GenericCloudProvider) Model() string { return p.cfg.Model }

func (p *GenericCloudProvider) EstimateCost(count int, size string, transparent bool, refCount int) (CostEstimate, error) {
	if count < 0 {
		count = 0
	}
	cur := p.cfg.Currency
	if cur == "" {
		if p.cfg.UnitPriceUSD > 0 && p.cfg.UnitPriceCNY == 0 {
			cur = "USD"
		} else {
			cur = "CNY"
		}
	}
	return CostEstimate{
		Provider:     p.name,
		Model:        p.cfg.Model,
		Count:        count,
		RefCount:     refCount,
		Size:         size,
		Transparent:  transparent,
		UnitPriceCNY: round4(p.cfg.UnitPriceCNY),
		UnitPriceUSD: round4(p.cfg.UnitPriceUSD),
		TotalCNY:     round4(p.cfg.UnitPriceCNY * float64(count)),
		TotalUSD:     round4(p.cfg.UnitPriceUSD * float64(count)),
		Currency:     cur,
		ProxyMode:    firstNonEmpty(p.cfg.ProxyMode, p.defaultProxy),
	}, nil
}

func (p *GenericCloudProvider) Generate(ctx context.Context, req GenerateRequest) (*GenerateResult, error) {
	t0 := time.Now()
	size := firstNonEmpty(req.Size, "1024x1024")
	encodedRefs := make([]string, 0, len(req.RefImages))
	for _, refPath := range req.RefImages {
		uri, err := EncodeImageToDataURI(refPath, DefaultMaxRefDim, DefaultMaxRefBytes)
		if err != nil {
			return &GenerateResult{OK: false, Provider: p.name, Model: p.cfg.Model, Error: err.Error()}, err
		}
		encodedRefs = append(encodedRefs, uri)
	}

	payload := map[string]any{
		"model":  p.cfg.Model,
		"prompt": req.Prompt,
	}
	switch p.name {
	case "minimax_h3":
		payload["response_format"] = "base64"
		if m := sizeWxHRe.FindStringSubmatch(strings.ToLower(size)); m != nil {
			w, _ := strconv.Atoi(m[1])
			h, _ := strconv.Atoi(m[2])
			payload["width"] = w
			payload["height"] = h
		}
		if len(encodedRefs) > 0 {
			refs := make([]map[string]string, 0, len(encodedRefs))
			for _, u := range encodedRefs {
				refs = append(refs, map[string]string{"type": "character", "image_file": u})
			}
			payload["subject_reference"] = refs
		}
	default:
		payload["size"] = size
		if p.name == "openai_gpt_image" {
			payload["n"] = 1
		} else {
			payload["response_format"] = "b64_json"
		}
		if req.Transparent {
			payload["background"] = "transparent"
			if p.name == "openai_gpt_image" {
				payload["output_format"] = "png"
			}
		}
		if len(encodedRefs) > 0 {
			payload["image"] = encodedRefs
		}
	}

	est, _ := p.EstimateCost(1, size, req.Transparent, len(encodedRefs))
	if req.DryRun {
		return &GenerateResult{
			OK:             true,
			Provider:       p.name,
			Model:          p.cfg.Model,
			OutputPath:     req.OutputPath,
			ElapsedSeconds: round4(time.Since(t0).Seconds()),
			Currency:       est.Currency,
			DryRun:         true,
			Metadata:       map[string]any{"endpoint": p.cfg.BaseURL, "ref_count": len(encodedRefs), "proxy_mode": est.ProxyMode},
			Message:        "dry-run: " + p.name + " payload prepared",
		}, nil
	}

	apiKey := resolveAPIKey(p.cfg, p.defaultKeyEnv)
	if apiKey == "" {
		err := fmt.Errorf("缺少 %s API Key，请设置环境变量 %s", p.name, firstNonEmpty(p.cfg.APIKeyEnv, p.defaultKeyEnv))
		return &GenerateResult{OK: false, Provider: p.name, Model: p.cfg.Model, Error: err.Error()}, err
	}

	httpCfg := providerHTTPConfig(p.cfg, p.defaultProxy, p.opts.httpClient)
	httpCfg.RetryBaseDur = p.opts.retryBaseDur
	resp, err := postJSONWithRetry(ctx, httpCfg, p.cfg.BaseURL, payload, map[string]string{
		"Authorization": "Bearer " + apiKey,
	}, apiKey)
	if err != nil {
		return &GenerateResult{OK: false, Provider: p.name, Model: p.cfg.Model, ElapsedSeconds: round4(time.Since(t0).Seconds()), Error: err.Error()}, err
	}

	outPath := firstNonEmpty(req.OutputPath, "out_"+p.name+".png")
	saved, err := saveImageFromResponse(ctx, p.name, httpCfg, resp, outPath)
	if err != nil {
		return &GenerateResult{OK: false, Provider: p.name, Model: p.cfg.Model, ElapsedSeconds: round4(time.Since(t0).Seconds()), Error: err.Error()}, err
	}
	return &GenerateResult{
		OK:               true,
		Provider:         p.name,
		Model:            p.cfg.Model,
		OutputPath:       saved,
		ElapsedSeconds:   round4(time.Since(t0).Seconds()),
		EstimatedCostCNY: est.TotalCNY,
		EstimatedCostUSD: est.TotalUSD,
		Currency:         est.Currency,
		Message:          "generated via " + p.name,
	}, nil
}

// ManualHandoffProvider exports zero-cost manual web UI handoff instructions.
type ManualHandoffProvider struct {
	cfg ProviderConfig
}

func (p *ManualHandoffProvider) Name() string  { return "manual_handoff" }
func (p *ManualHandoffProvider) Model() string { return firstNonEmpty(p.cfg.Model, "web-ui-manual") }

func (p *ManualHandoffProvider) EstimateCost(count int, size string, transparent bool, refCount int) (CostEstimate, error) {
	return CostEstimate{
		Provider:    p.Name(),
		Model:       p.Model(),
		Count:       max(0, count),
		RefCount:    max(0, refCount),
		Size:        size,
		Transparent: transparent,
		Currency:    "CNY",
		ProxyMode:   "direct",
	}, nil
}

func (p *ManualHandoffProvider) Generate(_ context.Context, req GenerateRequest) (*GenerateResult, error) {
	target := firstNonEmpty(req.OutputPath, filepath.Join("handoff_out", "item_01.png"))
	return &GenerateResult{
		OK:         true,
		Provider:   p.Name(),
		Model:      p.Model(),
		OutputPath: target,
		Currency:   "CNY",
		DryRun:     req.DryRun,
		Message:    "manual handoff entry prepared",
	}, nil
}

// CreateProvider instantiates a configured Provider by name.
func CreateProvider(providerName string, cfg *ProvidersConfigFile, modelOverride string, opts ...ProviderOption) (Provider, error) {
	if cfg == nil {
		cfg = DefaultProvidersConfig()
	}
	name := strings.TrimSpace(providerName)
	if name == "" {
		name = strings.TrimSpace(cfg.DefaultProvider)
	}
	if name == "" {
		name = "volcengine_seedream"
	}
	var po providerOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&po)
		}
	}

	pc := cfg.Providers[name]
	if strings.TrimSpace(modelOverride) != "" {
		pc.Model = strings.TrimSpace(modelOverride)
	}

	switch name {
	case "volcengine_seedream":
		if pc.BaseURL == "" {
			pc.BaseURL = "https://ark.cn-beijing.volces.com/api/v3/images/generations"
		}
		pc.Model = config.NormalizeGenerationModel(pc.Model)
		if pc.APIKeyEnv == "" {
			pc.APIKeyEnv = "ARK_API_KEY"
		}
		return &VolcengineSeedreamProvider{cfg: pc, opts: po}, nil
	case "minimax_h3":
		if pc.BaseURL == "" {
			pc.BaseURL = "https://api.minimax.chat/v1/image_generation"
		}
		if pc.Model == "" {
			pc.Model = "image-01"
		}
		return &GenericCloudProvider{name: name, defaultProxy: "direct", defaultKeyEnv: "MINIMAX_API_KEY", cfg: pc, opts: po}, nil
	case "openai_gpt_image":
		if pc.BaseURL == "" {
			pc.BaseURL = "https://api.openai.com/v1/images/generations"
		}
		if pc.Model == "" {
			pc.Model = "gpt-image-2.6-flare"
		}
		if deprecatedOpenAIModels[pc.Model] {
			return nil, fmt.Errorf("模型 %s 已下线，禁止使用；请改用 gpt-image-2.6-flare 或 gpt-image-2.5-flare", pc.Model)
		}
		return &GenericCloudProvider{name: name, defaultProxy: "env", defaultKeyEnv: "OPENAI_API_KEY", cfg: pc, opts: po}, nil
	case "openai_compatible":
		if pc.BaseURL == "" {
			pc.BaseURL = "https://example.com/v1/images/generations"
		}
		if pc.Model == "" {
			pc.Model = "custom-image-model"
		}
		return &GenericCloudProvider{name: name, defaultProxy: "env", defaultKeyEnv: "IMAGE_API_KEY", cfg: pc, opts: po}, nil
	case "manual_handoff":
		return &ManualHandoffProvider{cfg: pc}, nil
	default:
		return nil, fmt.Errorf("未知生图驱动 %q", name)
	}
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}
