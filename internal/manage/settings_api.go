package manage

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/studio"
)

const (
	defaultArkAPIKeyEnv    = "ARK_API_KEY"
	defaultArkTestEndpoint = "https://ark.cn-beijing.volces.com/api/v3/images/generations"
	maxArkErrorBody        = 16 * 1024
	maxGenTestRespBody     = 24 << 20
	genTestTimeout         = 55 * time.Second
	genTestMinSize         = "1024x1024"
)

func maskAPIKey(key string) string {
	k := strings.TrimSpace(key)
	if k == "" {
		return ""
	}
	if len(k) <= 4 {
		return "****"
	}
	tail := k[len(k)-4:]
	if idx := strings.IndexByte(k, '-'); idx > 0 && idx <= 8 && len(k)-idx > 4 {
		return k[:idx+1] + "****" + tail
	}
	return "****" + tail
}

func redactSecret(msg, secret string) string {
	if msg == "" || secret == "" {
		return msg
	}
	return strings.ReplaceAll(msg, secret, "[REDACTED]")
}

func (s *Server) coreConfigPath() string {
	if strings.TrimSpace(s.coreConfigFile) != "" {
		return s.coreConfigFile
	}
	return filepath.Join(filepath.Dir(s.cfg.ManagerCredentialFile), "core_service.local.json")
}

func (s *Server) loadCoreServiceConfig() (*config.ServiceConfig, error) {
	return config.Load(s.coreConfigPath())
}

func (s *Server) resolveSettingsPaths() (dataDir, settingsPath, assetsRoot string) {
	if coreCfg, err := s.loadCoreServiceConfig(); err == nil && coreCfg != nil {
		dataDir = strings.TrimSpace(coreCfg.DataDir)
		for _, ch := range coreCfg.Characters {
			if strings.TrimSpace(ch.AssetsDir) != "" {
				assetsRoot = strings.TrimSpace(ch.AssetsDir)
				break
			}
		}
	}
	if dataDir == "" {
		baseDir := filepath.Dir(s.cfg.InstallationsFile)
		dataDir = filepath.Join(baseDir, "state")
	}
	if strings.TrimSpace(s.settingsFile) != "" {
		settingsPath = s.settingsFile
	} else {
		settingsPath = filepath.Join(dataDir, ".local_settings.json")
	}
	return dataDir, settingsPath, assetsRoot
}

func (s *Server) localSettingsStore() *config.LocalSettingsStore {
	_, settingsPath, _ := s.resolveSettingsPaths()
	return config.NewLocalSettingsStore(settingsPath)
}

func (s *Server) arkAPIKeyStatus() (configured bool, source string, masked string, err error) {
	store := s.localSettingsStore()
	key, src, err := store.EffectiveKey(defaultArkAPIKeyEnv, config.SeedreamProvider)
	if err != nil {
		return false, "none", "", err
	}
	if strings.TrimSpace(key) == "" {
		return false, "none", "", nil
	}
	return true, src, maskAPIKey(key), nil
}

func (s *Server) resolveEffectiveGenerationConfig(store *config.LocalSettingsStore) (baseURL, model string) {
	baseURL = config.DefaultV2GenerationBaseURL
	model = config.DefaultV2GenerationModel
	if coreCfg, err := s.loadCoreServiceConfig(); err == nil && coreCfg != nil {
		if prof, ok := coreCfg.V2Generation[config.DefaultV2GenerationProfileID]; ok {
			if strings.TrimSpace(prof.BaseURL) != "" {
				baseURL = strings.TrimRight(strings.TrimSpace(prof.BaseURL), "/")
			}
			if strings.TrimSpace(prof.Model) != "" {
				model = strings.TrimSpace(prof.Model)
			}
		}
	}
	if store != nil {
		if ov, err := store.EffectiveGenerationOverride(config.DefaultV2GenerationProfileID); err == nil {
			if ov.BaseURL != "" {
				baseURL = ov.BaseURL
			}
			if ov.Model != "" {
				model = ov.Model
			}
		}
	}
	model = config.NormalizeGenerationModel(model)
	return baseURL, model
}

func dirExists(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

func (s *Server) referencePackStatus(dataDir string, lp config.LibraryPaths) map[string]any {
	refRoot := filepath.Join(dataDir, "references")
	candidates := map[string]string{
		"scenes_dir":   lp.ScenesDir,
		"whitebox_dir": lp.WhiteboxDir,
		"outfits_dir":  lp.OutfitsDir,
	}
	defaults := map[string]string{
		"scenes_dir":   filepath.Join(refRoot, "scenes"),
		"whitebox_dir": filepath.Join(refRoot, "whitebox"),
		"outfits_dir":  filepath.Join(refRoot, "outfits"),
	}
	missing := make([]string, 0, 3)
	for name, configured := range candidates {
		target := strings.TrimSpace(configured)
		if target == "" {
			target = defaults[name]
		}
		if !dirExists(target) {
			missing = append(missing, name)
		}
	}
	return map[string]any{
		"ready":        len(missing) == 0 && studio.ReferencePackReady(lp),
		"path":         refRoot,
		"missing_dirs": missing,
	}
}

func (s *Server) handleGetSettingsAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	dataDir, settingsPath, assetsRoot := s.resolveSettingsPaths()
	store := config.NewLocalSettingsStore(settingsPath)
	key, src, err := store.EffectiveKey(defaultArkAPIKeyEnv, config.SeedreamProvider)
	if err != nil {
		sendCoreStyleError(w, http.StatusServiceUnavailable, "settings_unavailable", true, "", "本地设置文件读取失败，请检查文件权限。")
		return
	}
	lp, err := store.EffectiveLibraryPaths()
	if err != nil {
		sendCoreStyleError(w, http.StatusServiceUnavailable, "settings_unavailable", true, "", "本地素材库配置读取失败，请检查设置文件。")
		return
	}
	configured := strings.TrimSpace(key) != ""
	genBaseURL, genModel := s.resolveEffectiveGenerationConfig(store)
	sendJSON(w, http.StatusOK, map[string]any{
		"ok": true,
		"api_key": map[string]any{
			"configured": configured,
			"source":     src,
			"masked":     maskAPIKey(key),
		},
		"generation": map[string]any{
			"provider": config.SeedreamProvider,
			"base_url": genBaseURL,
			"model":    genModel,
		},
		"reference_pack": s.referencePackStatus(dataDir, lp),
		"directories": map[string]any{
			"data_dir":          dataDir,
			"settings_file":     settingsPath,
			"assets_root":       assetsRoot,
			"characters_dir":    lp.CharactersDir,
			"scenes_dir":        lp.ScenesDir,
			"whitebox_dir":      lp.WhiteboxDir,
			"outfits_dir":       lp.OutfitsDir,
			"target_assets_dir": lp.TargetAssetsDir,
		},
		"library_paths": lp,
	})
}

// Use the same canonical origin as URL.origin for DNS names and default ports.
func generationOrigin(endpoint string) string {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || u.User != nil || u.Hostname() == "" || strings.Contains(u.Host, "%") {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1")) {
		return ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return ""
		}
		if !(u.Scheme == "https" && n == 443 || u.Scheme == "http" && n == 80) {
			host += ":" + strconv.Itoa(int(n))
		}
	}
	return u.Scheme + "://" + host
}

func validateGenerationTarget(w http.ResponseWriter, endpoint, saved, confirmed string, reuse bool) bool {
	origin := generationOrigin(endpoint)
	if origin == "" {
		sendCoreStyleError(w, http.StatusBadRequest, "invalid_argument", false, "base_url", "请使用有效的 HTTPS 接口地址，仅本机回环地址允许 HTTP。")
		return false
	}
	if reuse && origin != generationOrigin(saved) && confirmed != origin {
		sendCoreStyleError(w, http.StatusBadRequest, "confirm_saved_key_origin_required", false, "base_url", "接入点已改变，请确认目标地址或重新输入 API Key。")
		return false
	}
	return true
}

func (s *Server) handleAPIKeyAPI(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPut:
		var body struct {
			APIKey        *string `json:"api_key,omitempty"`
			Clear         bool    `json:"clear,omitempty"`
			BaseURL       *string `json:"base_url,omitempty"`
			ConfirmOrigin string  `json:"confirm_saved_key_origin,omitempty"`
			Model         *string `json:"model,omitempty"`
		}
		if _, ok := decodeStrictJSONBody(w, r, &body, maxJSONBody); !ok {
			return
		}
		store := s.localSettingsStore()
		if body.BaseURL != nil && strings.TrimSpace(*body.BaseURL) != "" {
			saved, _ := s.resolveEffectiveGenerationConfig(store)
			reuse := !body.Clear && body.APIKey == nil
			if reuse {
				key, _, err := store.EffectiveKey(defaultArkAPIKeyEnv, config.SeedreamProvider)
				reuse = err != nil || key != ""
			}
			if !validateGenerationTarget(w, *body.BaseURL, saved, body.ConfirmOrigin, reuse) {
				return
			}
		}
		if body.Clear || body.APIKey != nil {
			var keyToSave string
			if !body.Clear && body.APIKey != nil && strings.TrimSpace(*body.APIKey) != "" {
				norm, err := config.NormalizeKey(*body.APIKey)
				if err != nil {
					sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "api_key", "API Key 格式不正确，请检查后重新粘贴。")
					return
				}
				keyToSave = norm
			}
			if err := store.SaveKey(keyToSave, config.SeedreamProvider); err != nil {
				sendCoreStyleError(w, http.StatusServiceUnavailable, "settings_write_failed", true, "", "API Key 保存失败，请稍后重试。")
				return
			}
		}
		if body.BaseURL != nil || body.Model != nil {
			curOv, _ := store.EffectiveGenerationOverride(config.DefaultV2GenerationProfileID)
			if body.BaseURL != nil {
				curOv.BaseURL = strings.TrimSpace(*body.BaseURL)
			}
			if body.Model != nil {
				m := strings.TrimSpace(*body.Model)
				if config.IsDeprecatedFlashModel(m) {
					m = config.DefaultV2GenerationModel
				}
				curOv.Model = m
			}
			if err := store.SaveGenerationOverride(config.DefaultV2GenerationProfileID, curOv); err != nil {
				sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "base_url", err.Error())
				return
			}
		}
		effKey, src, err := store.EffectiveKey(defaultArkAPIKeyEnv, config.SeedreamProvider)
		if err != nil {
			sendCoreStyleError(w, http.StatusServiceUnavailable, "settings_unavailable", true, "", "本地设置文件读取失败，请检查文件权限。")
			return
		}
		genBaseURL, genModel := s.resolveEffectiveGenerationConfig(store)
		sendJSON(w, http.StatusOK, map[string]any{
			"ok": true,
			"api_key": map[string]any{
				"configured": strings.TrimSpace(effKey) != "",
				"source":     src,
				"masked":     maskAPIKey(effKey),
			},
			"generation": map[string]any{
				"provider": config.SeedreamProvider,
				"base_url": genBaseURL,
				"model":    genModel,
			},
		})
	case http.MethodDelete:
		store := s.localSettingsStore()
		if err := store.SaveKey("", config.SeedreamProvider); err != nil {
			sendCoreStyleError(w, http.StatusServiceUnavailable, "settings_write_failed", true, "", "API Key 清空失败，请稍后重试。")
			return
		}
		effKey, src, err := store.EffectiveKey(defaultArkAPIKeyEnv, config.SeedreamProvider)
		if err != nil {
			sendCoreStyleError(w, http.StatusServiceUnavailable, "settings_unavailable", true, "", "本地设置文件读取失败，请检查文件权限。")
			return
		}
		sendJSON(w, http.StatusOK, map[string]any{
			"ok": true,
			"api_key": map[string]any{
				"configured": strings.TrimSpace(effKey) != "",
				"source":     src,
				"masked":     maskAPIKey(effKey),
			},
		})
	default:
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
	}
}

func classifyArkProbeStatus(status int, raw []byte) (ok bool, code string, message string) {
	bodyText := strings.ToLower(string(raw))
	switch {
	case status == http.StatusUnauthorized:
		return false, "invalid_api_key", "API Key 验证失败，请检查密钥是否填写正确。"
	case status == http.StatusForbidden:
		return false, "api_key_forbidden", "当前 API Key 没有访问该模型的权限，请检查开通状态。"
	case status == http.StatusNotFound:
		return false, "model_not_found", "找不到对应的模型或服务地址，请检查模型配置。"
	case status == http.StatusPaymentRequired || status == http.StatusTooManyRequests:
		return false, "quota_or_rate_limited", "账户额度不足或请求过于频繁，请检查火山方舟账户状态。"
	case status == http.StatusBadRequest && (strings.Contains(bodyText, "response_format") || strings.Contains(bodyText, "invalidparameter") || strings.Contains(bodyText, "__probe__")):
		// Zero-cost probe passed auth, model lookup and quota checks.
		return true, "ok", "模型返回正常，本次测试不产生费用。"
	case status >= 300 && status < 400:
		return false, "provider_redirect_blocked", "生图服务返回了重定向，为安全起见已停止跟随。"
	case status >= 200 && status < 300:
		return true, "ok", "服务响应正常。"
	default:
		return false, "provider_error", "生图服务暂时返回异常，请稍后重试。"
	}
}

func (s *Server) handleTestAPIKeyAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	var body struct {
		APIKey string `json:"api_key,omitempty"`
		Model  string `json:"model,omitempty"`
	}
	if _, ok := decodeStrictJSONBody(w, r, &body, maxJSONBody); !ok {
		return
	}
	store := s.localSettingsStore()
	rawKey := strings.TrimSpace(body.APIKey)
	if rawKey != "" {
		norm, err := config.NormalizeKey(rawKey)
		if err != nil {
			sendCoreStyleError(w, http.StatusUnprocessableEntity, "invalid_argument", false, "api_key", "API Key 格式不正确，请检查后重新粘贴。")
			return
		}
		rawKey = norm
	} else {
		effKey, _, err := store.EffectiveKey(defaultArkAPIKeyEnv, config.SeedreamProvider)
		if err != nil {
			sendCoreStyleError(w, http.StatusServiceUnavailable, "settings_unavailable", true, "", "本地设置文件读取失败，请检查文件权限。")
			return
		}
		rawKey = strings.TrimSpace(effKey)
	}
	if rawKey == "" {
		sendCoreStyleError(w, http.StatusUnprocessableEntity, "api_key_required", false, "api_key", "还没有保存 API Key，请先填写火山方舟 ARK API Key。")
		return
	}
	modelID := strings.TrimSpace(body.Model)
	if modelID == "" {
		modelID = config.DefaultReplenishModel
	}
	endpoint := strings.TrimSpace(s.arkTestBaseURL)
	if endpoint == "" {
		endpoint = defaultArkTestEndpoint
	}
	probeBody, _ := json.Marshal(map[string]any{
		"model":           modelID,
		"prompt":          "tokilife connectivity probe",
		"size":            "1024x1024",
		"response_format": "__probe__",
	})
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(probeBody))
	if err != nil {
		sendJSON(w, http.StatusBadGateway, map[string]any{
			"ok":         false,
			"error_code": "probe_build_failed",
			"message":    "无法发起连接测试，请稍后重试。",
			"masked":     maskAPIKey(rawKey),
		})
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+rawKey)

	baseClient := s.arkTestHTTP
	if baseClient == nil {
		baseClient = &http.Client{Timeout: 15 * time.Second}
	}
	client := *baseClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := client.Do(req)
	if err != nil {
		s.logger.Warn("manage ark connectivity test failed", "code", "provider_unreachable")
		sendJSON(w, http.StatusBadGateway, map[string]any{
			"ok":         false,
			"error_code": "provider_unreachable",
			"message":    redactSecret("无法连接火山方舟服务，请检查网络。", rawKey),
			"masked":     maskAPIKey(rawKey),
		})
		return
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxArkErrorBody))
	ok, code, message := classifyArkProbeStatus(resp.StatusCode, respBody)
	message = redactSecret(message, rawKey)
	sendJSON(w, http.StatusOK, map[string]any{
		"ok":          ok,
		"code":        code,
		"status_code": resp.StatusCode,
		"message":     message,
		"masked":      maskAPIKey(rawKey),
	})
}

func isMaskedAPIKeyPlaceholder(v string) bool {
	s := strings.TrimSpace(v)
	return s != "" && strings.Contains(s, "****")
}

func extractUpstreamErrorSummary(raw []byte, secret string) string {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err == nil && obj != nil {
		if errObj, ok := obj["error"].(map[string]any); ok && errObj != nil {
			if msg, ok := errObj["message"].(string); ok && strings.TrimSpace(msg) != "" {
				return truncateSanitized(msg, secret, 180)
			}
		}
		if msg, ok := obj["message"].(string); ok && strings.TrimSpace(msg) != "" {
			return truncateSanitized(msg, secret, 180)
		}
	}
	return ""
}

func truncateSanitized(msg, secret string, maxRunes int) string {
	clean := redactSecret(strings.TrimSpace(msg), secret)
	clean = strings.ReplaceAll(clean, "\r", " ")
	clean = strings.ReplaceAll(clean, "\n", " ")
	runes := []rune(clean)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return clean
}

// Bound both the canvas and the encoded frame before decoding any pixels.
// A VP8X canvas alone does not prove a valid image exists.
func validTestWebP(raw []byte) bool {
	le := binary.LittleEndian
	if len(raw) < 12 || string(raw[8:12]) != "WEBP" || uint64(le.Uint32(raw[4:8])) != uint64(len(raw)-8) {
		return false
	}
	frame := false
	for p := 12; p < len(raw); {
		if len(raw)-p < 8 {
			return false
		}
		tag := string(raw[p : p+4])
		size := int(le.Uint32(raw[p+4 : p+8]))
		p += 8
		if size < 0 || size > len(raw)-p {
			return false
		}
		b := raw[p : p+size]
		p += size + (size & 1)
		switch tag {
		case "VP8X":
			if len(b) != 10 || b[0]&2 != 0 || readUint24LE(b[4:7])+1 != 1024 || readUint24LE(b[7:])+1 != 1024 {
				return false
			}
		case "VP8 ":
			if !validVP8Bitstream(b) || le.Uint16(b[6:])&0x3fff != 1024 || le.Uint16(b[8:])&0x3fff != 1024 {
				return false
			}
			frame = true
		case "VP8L":
			if !validVP8LBitstream(b) {
				return false
			}
			bits := le.Uint32(b[1:])
			if bits>>29 != 0 || (bits&0x3fff)+1 != 1024 || ((bits>>14)&0x3fff)+1 != 1024 {
				return false
			}
			frame = true
		}
	}
	if !frame {
		return false
	}
	// Reuse the existing in-memory WebP integrity check after size validation.
	_, err := stripWebP(raw)
	return err == nil
}

func validGenerationImage(encoded string) bool {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(raw) == 0 {
		return false
	}
	if bytes.HasPrefix(raw, []byte("RIFF")) {
		return validTestWebP(raw)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || (format != "png" && format != "jpeg") || cfg.Width != 1024 || cfg.Height != 1024 {
		return false
	}
	_, _, err = image.Decode(bytes.NewReader(raw))
	return err == nil
}

func hasGenerationImageOutput(raw []byte) bool {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return false
	}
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
		for _, field := range []string{"b64_json", "base64"} {
			if s, ok := h[field].(string); ok && validGenerationImage(s) {
				return true
			}
		}
	}
	return false
}

func isUpstreamSizeParamError(raw []byte, detail string) bool {
	haystack := strings.ToLower(detail + " " + string(raw))
	for _, kw := range []string{
		"size", "pixel", "resolution", "dimension", "min_pixels", "image_size",
		"像素", "分辨率", "尺寸",
	} {
		if strings.Contains(haystack, kw) {
			return true
		}
	}
	return false
}

func classifyGenerationTestStatus(status int, raw []byte, secret string) (ok bool, code string, message string) {
	detail := extractUpstreamErrorSummary(raw, secret)
	switch {
	case status == http.StatusUnauthorized:
		return false, "invalid_api_key", "API Key 验证失败（HTTP 401），请检查密钥是否填写正确。"
	case status == http.StatusForbidden:
		return false, "api_key_forbidden", "当前 API Key 没有访问该模型的权限（HTTP 403），请检查模型开通状态。"
	case status == http.StatusNotFound:
		return false, "model_not_found", "找不到对应的模型或接口地址（HTTP 404），请检查 Base URL 与模型 ID。"
	case status == http.StatusPaymentRequired || status == http.StatusTooManyRequests:
		return false, "quota_or_rate_limited", fmt.Sprintf("账户额度不足或请求过于频繁（HTTP %d），请检查账户状态。", status)
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		if isUpstreamSizeParamError(raw, detail) {
			msg := fmt.Sprintf("上游拒绝了测试尺寸 %s（HTTP %d）：当前测试固定使用最小规格 %s，所填模型或接入点可能要求更高的最小像素/分辨率。请核对是否使用火山内置模型（%s）或检查该自定义接入点的尺寸要求。", genTestMinSize, status, genTestMinSize, config.DefaultV2GenerationModel)
			if detail != "" {
				msg = fmt.Sprintf("%s 上游返回：%s", msg, detail)
			}
			return false, "invalid_request", msg
		}
		msg := fmt.Sprintf("上游拒绝了生图请求（HTTP %d），请检查模型名称或接口地址是否兼容。", status)
		if detail != "" {
			msg = fmt.Sprintf("上游拒绝了生图请求（HTTP %d）：%s", status, detail)
		}
		return false, "invalid_request", msg
	case status >= 300 && status < 400:
		return false, "provider_redirect_blocked", "生图服务返回了重定向，为安全起见已停止跟随。"
	case status >= 200 && status < 300:
		if hasGenerationImageOutput(raw) {
			return true, "ok", "接口测试通过，已收到有效生图响应（测试图未入库、未落盘）。"
		}
		return false, "invalid_provider_response", "接口返回成功状态但未包含有效图像数据，请检查接口地址与返回协议。"
	default:
		msg := fmt.Sprintf("生图服务暂时返回异常（HTTP %d），请稍后重试。", status)
		if detail != "" {
			msg = fmt.Sprintf("生图服务返回异常（HTTP %d）：%s", status, detail)
		}
		return false, "provider_error", msg
	}
}

// handleTestGenerationAPI performs a single minimal-spec real image generation
// request against the configured (or unsaved draft) provider endpoint to verify
// end-to-end connectivity and payload compatibility. Results are validated in
// memory and NEVER persisted to SQLite or user asset directories.
func (s *Server) handleTestGenerationAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		sendCoreStyleError(w, http.StatusMethodNotAllowed, "method_not_allowed", false, "", "")
		return
	}
	var body struct {
		Provider      string `json:"provider,omitempty"`
		BaseURL       string `json:"base_url,omitempty"`
		ConfirmOrigin string `json:"confirm_saved_key_origin,omitempty"`
		Model         string `json:"model,omitempty"`
		APIKey        string `json:"api_key,omitempty"`
	}
	if _, ok := decodeStrictJSONBody(w, r, &body, maxJSONBody); !ok {
		return
	}
	store := s.localSettingsStore()
	rawKey := strings.TrimSpace(body.APIKey)
	reuse := rawKey == "" || isMaskedAPIKeyPlaceholder(rawKey)
	if reuse {
		effKey, _, err := store.EffectiveKey(defaultArkAPIKeyEnv, config.SeedreamProvider)
		if err != nil {
			sendCoreStyleError(w, http.StatusServiceUnavailable, "settings_unavailable", true, "", "本地设置文件读取失败，请检查文件权限。")
			return
		}
		rawKey = strings.TrimSpace(effKey)
	} else {
		norm, err := config.NormalizeKey(rawKey)
		if err != nil {
			sendCoreStyleError(w, http.StatusBadRequest, "invalid_argument", false, "api_key", "API Key 格式不正确，请检查后重新粘贴。")
			return
		}
		rawKey = norm
	}
	if rawKey == "" {
		sendCoreStyleError(w, http.StatusBadRequest, "api_key_required", false, "api_key", "请先填写 API Key")
		return
	}

	effBaseURL, effModel := s.resolveEffectiveGenerationConfig(store)
	endpoint := strings.TrimRight(strings.TrimSpace(body.BaseURL), "/")
	if endpoint == "" {
		if strings.TrimSpace(s.arkTestBaseURL) != "" {
			endpoint = strings.TrimRight(strings.TrimSpace(s.arkTestBaseURL), "/")
		} else {
			endpoint = effBaseURL
		}
	}
	if !validateGenerationTarget(w, endpoint, effBaseURL, body.ConfirmOrigin, reuse) {
		return
	}

	modelID := strings.TrimSpace(body.Model)
	if modelID == "" {
		modelID = effModel
	}
	modelID = config.NormalizeGenerationModel(modelID)

	// Strictly aligned with Volcengine Seedream / providers.go minimal valid spec.
	payload := map[string]any{
		"model":           modelID,
		"prompt":          "minimalist blue sky with soft white cloud, clean flat illustration",
		"size":            genTestMinSize,
		"response_format": "b64_json",
		"watermark":       false,
	}
	reqBytes, _ := json.Marshal(payload)

	started := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), genTestTimeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(reqBytes))
	if err != nil {
		sendJSON(w, http.StatusBadGateway, map[string]any{
			"ok":          false,
			"code":        "request_build_failed",
			"status_code": 0,
			"elapsed_ms":  time.Since(started).Milliseconds(),
			"model":       modelID,
			"size":        genTestMinSize,
			"masked":      maskAPIKey(rawKey),
			"message":     "无法构造测试请求，请检查接口地址格式。",
		})
		return
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+rawKey)

	baseClient := s.arkTestHTTP
	if baseClient == nil {
		baseClient = &http.Client{Timeout: genTestTimeout}
	}
	client := *baseClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := client.Do(httpReq)
	elapsedMs := time.Since(started).Milliseconds()
	if err != nil {
		code := "provider_unreachable"
		msg := "无法连接生图服务，请检查接口地址与网络连接。"
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			code = "provider_timeout"
			msg = "生图接口测试超时，请稍后重试或检查网络连通性。"
		}
		s.logger.Warn("manage generation interface test failed", "code", code, "elapsed_ms", elapsedMs)
		sendJSON(w, http.StatusBadGateway, map[string]any{
			"ok":          false,
			"code":        code,
			"status_code": 0,
			"elapsed_ms":  elapsedMs,
			"model":       modelID,
			"size":        genTestMinSize,
			"masked":      maskAPIKey(rawKey),
			"message":     redactSecret(msg, rawKey),
		})
		return
	}
	defer resp.Body.Close()
	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxGenTestRespBody+1))
	if readErr != nil || len(respBody) > maxGenTestRespBody {
		respBody = nil
	}
	ok, code, message := classifyGenerationTestStatus(resp.StatusCode, respBody, rawKey)
	message = redactSecret(message, rawKey)
	s.logger.Info("manage generation interface test completed", "ok", ok, "code", code, "status_code", resp.StatusCode, "elapsed_ms", elapsedMs)
	sendJSON(w, http.StatusOK, map[string]any{
		"ok":          ok,
		"code":        code,
		"status_code": resp.StatusCode,
		"elapsed_ms":  elapsedMs,
		"model":       modelID,
		"size":        genTestMinSize,
		"masked":      maskAPIKey(rawKey),
		"message":     message,
	})
}
