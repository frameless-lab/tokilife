package server

// V1.2 slice 4 generation channel boundary.
//
// The channel adapter is the only component allowed to send an authorized
// outbound generation request to a provider. Implementations must perform at
// most one submission attempt per Submit call: no SDK/HTTP/proxy automatic
// retries and no redirect following. Submit returns an explicit outcome:

//   - "sync":          provider returned the finished image in the response
//   - "accepted":      provider accepted an asynchronous job and returned its id
//   - "not_consumed":  provider explicitly guarantees nothing was charged and
//                      the job will not continue
//   - "consumed_failure": provider explicitly reports a finished, charged failure
//   - "unknown":       outcome cannot be determined; must be treated as uncertain

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/imagegen"
	"github.com/frameless-lab/tokilife/internal/media"
)

const (
	genResultSync            = "sync"
	genResultAccepted        = "accepted"
	genResultNotConsumed     = "not_consumed"
	genResultConsumedFailure = "consumed_failure"
	genResultUnknown         = "unknown"
	genPollRunning           = "running"
	genPollSucceeded         = "succeeded"
	genPollConflict          = "conflict"
)

type generationEstimate struct {
	Units int64
	Known bool
}

type generationReference struct {
	VersionID string
	Kind      string
	MimeType  string
	Data      []byte
}

type generationSubmitRequest struct {
	TaskID      string
	DispatchKey string
	Purpose     string
	Prompt      string
	Model       string
	RefCount    int
	References  []generationReference
}

type generationSubmitResult struct {
	Kind           string
	Media          []byte
	MimeType       string
	RemoteJobID    string
	Reason         string
	EstimatedUnits int64
	HasActualCost  bool
}

type generationPollResult struct {
	Kind           string
	Media          []byte
	MimeType       string
	Reason         string
	EstimatedUnits int64
	HasActualCost  bool
}

// GenerationChannel is one provider channel adapter. Every implementation is
// safe for sequential engine use; the engine guarantees at most one Submit
// call per authorized dispatch key.
type GenerationChannel interface {
	ProviderRef() string
	Model() string
	ModelFor(profileRef string) string
	// Ready reports whether the profile has a model and usable credentials
	// (and any other local precondition) so an outbound call can be made. It
	// never performs network I/O and never exposes credential values.
	Ready(providerRef string) bool
	Estimate(ctx context.Context, providerRef string, req generationSubmitRequest) generationEstimate
	Submit(ctx context.Context, providerRef string, req generationSubmitRequest) generationSubmitResult
	Poll(ctx context.Context, providerRef, remoteJobID, dispatchKey string) generationPollResult
}

// ---------------------------------------------------------------------------
// Default HTTP channel adapter (no retries, no redirects, no proxy).
// ---------------------------------------------------------------------------

type httpGenerationChannel struct {
	profiles map[string]config.V2GenerationChannelSettings
	settings *config.LocalSettingsStore
	// client has retries disabled, never follows redirects and ignores
	// environment proxy auto-retry behaviour by using a direct transport.
	client *http.Client
}

func newHTTPGenerationChannel(profiles map[string]config.V2GenerationChannelSettings, settings *config.LocalSettingsStore) *httpGenerationChannel {
	transport := &http.Transport{
		Proxy:                 nil, // no proxy auto-retry path
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 0,
		DisableKeepAlives:     true,
	}
	copied := make(map[string]config.V2GenerationChannelSettings, len(profiles))
	for k, v := range profiles {
		copied[k] = v
	}
	return &httpGenerationChannel{
		profiles: copied,
		settings: settings,
		client: &http.Client{
			Transport: transport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Timeout: 0, // per-call context carries the deadline
		},
	}
}

func (c *httpGenerationChannel) resolveProfile(providerRef string) (config.V2GenerationChannelSettings, string, bool) {
	p, ok := c.profiles[providerRef]
	if !ok {
		return config.V2GenerationChannelSettings{}, "", false
	}
	var apiKey string
	if c.settings != nil {
		if ov, err := c.settings.EffectiveGenerationOverride(providerRef); err == nil {
			if ov.BaseURL != "" && (strings.HasPrefix(ov.BaseURL, "http://") || strings.HasPrefix(ov.BaseURL, "https://")) {
				p.BaseURL = strings.TrimRight(ov.BaseURL, "/")
			}
			if ov.Model != "" {
				p.Model = ov.Model
			}
		}
		channelID := providerRef
		if providerRef == config.DefaultV2GenerationProfileID || p.APIKeyEnv == config.DefaultV2GenerationAPIKeyEnv {
			channelID = config.SeedreamProvider
		}
		if k, _, err := c.settings.EffectiveKey(p.APIKeyEnv, channelID); err == nil {
			apiKey = strings.TrimSpace(k)
		}
	} else {
		apiKey = strings.TrimSpace(os.Getenv(p.APIKeyEnv))
	}
	if config.IsDeprecatedFlashModel(p.Model) {
		p.Model = config.DefaultV2GenerationModel
	}
	return p, apiKey, true
}

func (c *httpGenerationChannel) ProviderRef() string { return "http" }
func (c *httpGenerationChannel) Model() string       { return "" }
func (c *httpGenerationChannel) ModelFor(providerRef string) string {
	p, _, ok := c.resolveProfile(providerRef)
	if !ok {
		return ""
	}
	return strings.TrimSpace(p.Model)
}

func (c *httpGenerationChannel) Ready(providerRef string) bool {
	p, apiKey, ok := c.resolveProfile(providerRef)
	if !ok || strings.TrimSpace(p.Model) == "" || strings.TrimSpace(p.BaseURL) == "" || strings.TrimSpace(p.APIKeyEnv) == "" {
		return false
	}
	return apiKey != ""
}

func isSeedreamGenerationProfile(providerRef string, p config.V2GenerationChannelSettings) bool {
	if providerRef == config.DefaultV2GenerationProfileID {
		return true
	}
	if strings.Contains(strings.ToLower(strings.TrimSpace(p.Model)), "seedream") {
		return true
	}
	return strings.Contains(strings.ToLower(strings.TrimSpace(p.BaseURL)), "volces.com")
}

func generationTargetSize(purpose string) string {
	if strings.EqualFold(strings.TrimSpace(purpose), "try_on") {
		return "1280x1920"
	}
	return "1200x1600"
}

func computeActualSeedreamUnits(obj map[string]any, mediaBytes []byte, fallbackRefs int, fallbackSize string) int64 {
	usage := imagegen.ParseSeedreamUsage(obj)
	inputImages := fallbackRefs
	if usage.HasInputImages {
		inputImages = usage.InputImages
	}
	generatedImages := 0
	if len(mediaBytes) > 0 {
		generatedImages = 1
	}
	if usage.HasGenerated {
		generatedImages = usage.GeneratedImages
	}
	actualPixels := 0
	if len(mediaBytes) > 0 {
		if info, err := media.ValidateImageBytes(mediaBytes, "", false); err == nil && info.Width > 0 && info.Height > 0 {
			actualPixels = info.Width * info.Height
		}
	}
	if actualPixels <= 0 {
		actualPixels = imagegen.ParseSizePixels(fallbackSize)
	}
	return imagegen.EstimateSeedream55Units(inputImages, generatedImages, actualPixels).TotalUnits
}

func (c *httpGenerationChannel) Estimate(_ context.Context, providerRef string, req generationSubmitRequest) generationEstimate {
	p, _, ok := c.resolveProfile(providerRef)
	if !ok || p.UnitPriceUnits <= 0 {
		return generationEstimate{}
	}
	if isSeedreamGenerationProfile(providerRef, p) {
		refCount := len(req.References)
		if refCount == 0 && req.RefCount > 0 {
			refCount = req.RefCount
		}
		pixels := imagegen.ParseSizePixels(generationTargetSize(req.Purpose))
		pricing := imagegen.EstimateSeedream55Units(refCount, 1, pixels)
		return generationEstimate{Units: pricing.TotalUnits, Known: true}
	}
	return generationEstimate{Units: p.UnitPriceUnits, Known: true}
}

func encodeGenerationRefDataURI(ref generationReference) string {
	mimeType := strings.ToLower(strings.TrimSpace(ref.MimeType))
	if mimeType == "" {
		mimeType = "image/png"
	}
	if idx := strings.Index(mimeType, ";"); idx >= 0 {
		mimeType = strings.TrimSpace(mimeType[:idx])
	}
	if mimeType == "image/jpg" {
		mimeType = "image/jpeg"
	}
	raw := ref.Data
	if len(raw) > imagegen.DefaultMaxRefBytes || len(raw) > imagegen.DownsampleTrigger {
		if resized, newMime, err := imagegen.DownsampleImageBytes(raw, mimeType, imagegen.DefaultMaxRefDim, len(raw) > imagegen.DefaultMaxRefBytes); err == nil {
			raw = resized
			mimeType = newMime
		}
	}
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(raw)
}

func (c *httpGenerationChannel) Submit(ctx context.Context, providerRef string, req generationSubmitRequest) generationSubmitResult {
	p, apiKey, ok := c.resolveProfile(providerRef)
	if !ok {
		return generationSubmitResult{Kind: genResultUnknown, Reason: "channel_unavailable"}
	}
	if apiKey == "" {
		return generationSubmitResult{Kind: genResultUnknown, Reason: "channel_credentials_missing"}
	}
	size := generationTargetSize(req.Purpose)
	// Strictly aligned with Volcengine Ark Seedream /api/v3/images/generations
	// (see internal/imagegen/providers.go): no unknown top-level fields.
	payload := map[string]any{
		"model":           p.Model,
		"prompt":          req.Prompt,
		"size":            size,
		"response_format": "b64_json",
		"watermark":       false,
	}
	if len(req.References) == 1 {
		payload["image"] = encodeGenerationRefDataURI(req.References[0])
	} else if len(req.References) > 1 {
		images := make([]string, 0, len(req.References))
		for _, ref := range req.References {
			images = append(images, encodeGenerationRefDataURI(ref))
		}
		payload["image"] = images
	}
	body, _ := json.Marshal(payload)
	timeout := time.Duration(p.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(callCtx, http.MethodPost, p.BaseURL, bytes.NewReader(body))
	if err != nil {
		return generationSubmitResult{Kind: genResultUnknown, Reason: "request_build_failed"}
	}
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Idempotency-Key", req.DispatchKey)
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return generationSubmitResult{Kind: genResultUnknown, Reason: "submit_transport_unknown"}
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if readErr != nil {
		return generationSubmitResult{Kind: genResultUnknown, Reason: "submit_response_truncated"}
	}
	// Verify an explicitly echoed submission key before interpreting any success,
	// failure, job id or media location. Conflicting evidence is never trusted.
	if reason := responseDispatchKeyConflict(raw, req.DispatchKey); reason != "" {
		return generationSubmitResult{Kind: genResultUnknown, Reason: reason}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// An HTTP error status alone never proves "not charged".
		if explicitNotConsumed(raw) {
			return generationSubmitResult{Kind: genResultNotConsumed, Reason: "provider_not_consumed"}
		}
		if explicitConsumedFailure(raw) {
			return generationSubmitResult{Kind: genResultConsumedFailure, Reason: "provider_consumed_failure"}
		}
		return generationSubmitResult{Kind: genResultUnknown, Reason: fmt.Sprintf("submit_http_%d", resp.StatusCode)}
	}
	return c.interpretResult(callCtx, providerRef, p, raw, true, len(req.References), size)
}

func (c *httpGenerationChannel) Poll(ctx context.Context, providerRef, remoteJobID, dispatchKey string) generationPollResult {
	p, apiKey, ok := c.resolveProfile(providerRef)
	if !ok {
		return generationPollResult{Kind: "unknown", Reason: "channel_unavailable"}
	}
	if apiKey == "" {
		return generationPollResult{Kind: "unknown", Reason: "channel_credentials_missing"}
	}
	timeout := time.Duration(p.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	endpoint := p.BaseURL + "/" + url.PathEscape(remoteJobID)
	httpReq, err := http.NewRequestWithContext(callCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return generationPollResult{Kind: "unknown", Reason: "request_build_failed"}
	}
	httpReq.Header.Set("Authorization", "Bearer "+apiKey)
	httpReq.Header.Set("Idempotency-Key", dispatchKey)
	resp, err := c.client.Do(httpReq)
	if err != nil {
		return generationPollResult{Kind: "unknown", Reason: "poll_transport_unknown"}
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if readErr != nil {
		return generationPollResult{Kind: "unknown", Reason: "poll_response_truncated"}
	}
	// A response that echoes another job id or another submission key is never
	// trusted evidence: conflicting results must not publish, close, refund or
	// overwrite the original task's evidence, even when they carry a failure
	// marker or a valid-looking image.
	if reason := pollIdentityConflict(raw, remoteJobID, dispatchKey); reason != "" {
		return generationPollResult{Kind: genPollConflict, Reason: reason}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if explicitNotConsumed(raw) {
			return generationPollResult{Kind: genResultNotConsumed, Reason: "provider_not_consumed"}
		}
		if explicitConsumedFailure(raw) {
			return generationPollResult{Kind: genResultConsumedFailure, Reason: "provider_consumed_failure"}
		}
		return generationPollResult{Kind: "unknown", Reason: fmt.Sprintf("poll_http_%d", resp.StatusCode)}
	}
	sub := c.interpretResult(callCtx, providerRef, p, raw, false, 0, "1200x1600")
	switch sub.Kind {
	case genResultSync:
		return generationPollResult{
			Kind:           genPollSucceeded,
			Media:          sub.Media,
			MimeType:       sub.MimeType,
			EstimatedUnits: sub.EstimatedUnits,
			HasActualCost:  sub.HasActualCost,
		}
	case genResultAccepted:
		return generationPollResult{Kind: genPollRunning}
	default:
		return generationPollResult{Kind: sub.Kind, Reason: sub.Reason}
	}
}

func (c *httpGenerationChannel) interpretResult(ctx context.Context, providerRef string, p config.V2GenerationChannelSettings, raw []byte, allowAccepted bool, fallbackRefs int, fallbackSize string) generationSubmitResult {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return generationSubmitResult{Kind: genResultUnknown, Reason: "malformed_provider_response"}
	}
	if explicitNotConsumed(raw) {
		return generationSubmitResult{Kind: genResultNotConsumed, Reason: "provider_not_consumed"}
	}
	if mediaBytes, mime, ok := extractInlineMedia(obj); ok {
		res := generationSubmitResult{Kind: genResultSync, Media: mediaBytes, MimeType: mime}
		if isSeedreamGenerationProfile(providerRef, p) {
			res.EstimatedUnits = computeActualSeedreamUnits(obj, mediaBytes, fallbackRefs, fallbackSize)
			res.HasActualCost = true
		}
		return res
	}
	if location := extractMediaURL(obj); location != "" {
		mediaBytes, mime, err := c.fetchOnce(ctx, p, location)
		if err != nil {
			return generationSubmitResult{Kind: genResultUnknown, Reason: "result_fetch_unknown"}
		}
		res := generationSubmitResult{Kind: genResultSync, Media: mediaBytes, MimeType: mime}
		if isSeedreamGenerationProfile(providerRef, p) {
			res.EstimatedUnits = computeActualSeedreamUnits(obj, mediaBytes, fallbackRefs, fallbackSize)
			res.HasActualCost = true
		}
		return res
	}
	status := strings.ToLower(stringField(obj, "status"))
	switch status {
	case "failed", "error", "cancelled", "canceled", "rejected", "expired":
		if explicitConsumedFailure(raw) {
			return generationSubmitResult{Kind: genResultConsumedFailure, Reason: "provider_consumed_failure"}
		}
		return generationSubmitResult{Kind: genResultUnknown, Reason: "provider_failed_outcome_unclear"}
	case "queued", "pending", "running", "processing", "in_progress":
		if allowAccepted {
			if id := extractJobID(obj); id != "" {
				return generationSubmitResult{Kind: genResultAccepted, RemoteJobID: id}
			}
		}
		return generationSubmitResult{Kind: genResultUnknown, Reason: "provider_accepted_without_id"}
	}
	if id := extractJobID(obj); id != "" && allowAccepted {
		return generationSubmitResult{Kind: genResultAccepted, RemoteJobID: id}
	}
	return generationSubmitResult{Kind: genResultUnknown, Reason: "unrecognized_provider_response"}
}

func (c *httpGenerationChannel) fetchOnce(ctx context.Context, p config.V2GenerationChannelSettings, location string) ([]byte, string, error) {
	u, err := url.Parse(location)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, "", errors.New("unsupported result url")
	}
	timeout := time.Duration(p.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, location, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("result fetch http %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 24<<20))
	if err != nil {
		return nil, "", err
	}
	return data, resp.Header.Get("Content-Type"), nil
}

// pollIdentityConflict verifies that a poll response, when it echoes a job id
// or the submission key, echoes the original job requested by this task. It
// intentionally runs before any status or media interpretation.
func pollIdentityConflict(raw []byte, remoteJobID, dispatchKey string) string {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return ""
	}
	holders := responseIdentityHolders(obj)
	for i, h := range holders {
		for _, key := range []string{"job_id", "task_id"} {
			if v := stringField(h, key); v != "" && v != remoteJobID {
				return "remote_job_mismatch"
			}
		}
		if i == 0 {
			if v := stringField(h, "id"); v != "" && v != remoteJobID {
				return "remote_job_mismatch"
			}
		}
	}
	if dispatchKey != "" {
		for _, h := range holders {
			for _, key := range []string{"idempotency_key", "dispatch_key"} {
				if v := stringField(h, key); v != "" && v != dispatchKey {
					return "dispatch_key_mismatch"
				}
			}
		}
	}
	return ""
}

// responseIdentityHolders lists the top-level response object, nested
// data/result/output holders in the existing lookup order, and error objects
// trusted by failure interpretation (including error objects nested in a
// supported holder).
func responseIdentityHolders(obj map[string]any) []map[string]any {
	holders := []map[string]any{obj}
	appendValues := func(v any) {
		switch x := v.(type) {
		case map[string]any:
			holders = append(holders, x)
		case []any:
			for _, item := range x {
				if m, ok := item.(map[string]any); ok {
					holders = append(holders, m)
				}
			}
		}
	}
	for _, key := range []string{"data", "result", "output", "error"} {
		appendValues(obj[key])
	}
	base := append([]map[string]any(nil), holders[1:]...)
	for _, h := range base {
		if errObj, ok := h["error"]; ok {
			appendValues(errObj)
		}
	}
	return holders
}

// responseDispatchKeyConflict checks whether a create response explicitly
// echoes a submission key different from the one issued for this dispatch.
// Responses without an echoed key keep their existing contract.
func responseDispatchKeyConflict(raw []byte, dispatchKey string) string {
	if dispatchKey == "" {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return ""
	}
	for _, h := range responseIdentityHolders(obj) {
		for _, key := range []string{"idempotency_key", "dispatch_key"} {
			if v := stringField(h, key); v != "" && v != dispatchKey {
				return "dispatch_key_mismatch"
			}
		}
	}
	return ""
}

func stringField(obj map[string]any, key string) string {
	if v, ok := obj[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func extractJobID(obj map[string]any) string {
	for _, key := range []string{"task_id", "job_id", "id"} {
		if v := stringField(obj, key); v != "" {
			return v
		}
	}
	return ""
}

func extractInlineMedia(obj map[string]any) ([]byte, string, bool) {
	var holders []map[string]any
	for _, key := range []string{"data", "output", "result", "images"} {
		switch v := obj[key].(type) {
		case []any:
			for _, item := range v {
				if m, ok := item.(map[string]any); ok {
					holders = append(holders, m)
				}
			}
		case map[string]any:
			holders = append(holders, v)
		}
	}
	holders = append(holders, obj)
	for _, h := range holders {
		if b64 := stringField(h, "b64_json"); b64 != "" {
			if data, err := base64.StdEncoding.DecodeString(b64); err == nil && len(data) > 0 {
				return data, "image/png", true
			}
		}
		if b64 := stringField(h, "base64"); b64 != "" {
			if data, err := base64.StdEncoding.DecodeString(b64); err == nil && len(data) > 0 {
				return data, "image/png", true
			}
		}
	}
	return nil, "", false
}

func extractMediaURL(obj map[string]any) string {
	for _, key := range []string{"data", "output", "result", "images"} {
		switch v := obj[key].(type) {
		case []any:
			for _, item := range v {
				if m, ok := item.(map[string]any); ok {
					if loc := stringField(m, "url"); loc != "" {
						return loc
					}
				}
			}
		case map[string]any:
			if loc := stringField(v, "url"); loc != "" {
				return loc
			}
		}
	}
	return stringField(obj, "url")
}

func explicitNotConsumed(raw []byte) bool {
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil {
		return false
	}
	if v, ok := obj["not_consumed"].(bool); ok && v {
		return true
	}
	if v, ok := obj["charged"].(bool); ok && !v {
		if errObj, ok := obj["error"].(map[string]any); ok && errObj != nil {
			return true
		}
	}
	return false
}

func explicitConsumedFailure(raw []byte) bool {
	var obj map[string]any
	if json.Unmarshal(raw, &obj) != nil {
		return false
	}
	if v, ok := obj["charged"].(bool); ok && v {
		return true
	}
	if v, ok := obj["consumed"].(bool); ok && v {
		return true
	}
	if v, ok := obj["not_consumed"].(bool); ok && !v {
		if s := strings.ToLower(stringField(obj, "status")); s == "failed" || s == "error" {
			return true
		}
	}
	return false
}
