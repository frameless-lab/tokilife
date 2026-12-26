package server

// V1.2 slice 4 generation execution engine (G01–G06).
//
//   G01 ClaimGeneration        claim one authorized single-gap task atomically
//   G02 ReadReferences         read only the approved exact reference versions
//   G03 AuthorizeDispatch      revalidate + write the one-time dispatch permit
//   G04 StoreOutput            validate and stage the independent original file
//   G05 RecordResult           persist accepted/downloaded/failed facts atomically
//   G06 RenewLease             extend an unexpired lease; old/expired leases conflict

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/media"
	"github.com/frameless-lab/tokilife/internal/v2store"
)

const (
	genRollingWindowMs       = int64(30 * 60 * 1000)
	genRollingMaxTasks       = 2
	genMaxReferenceCount     = 8
	genRecoverLocalBatchSize = 50
)

type generationConfig struct {
	LeaseTTLMs      int64
	PollIntervalMs  int64
	PollMaxMs       int64
	LateWindowMs    int64
	TickMs          int64
	ShutdownDrainMs int64
}

func defaultGenerationConfig() generationConfig {
	return generationConfig{
		LeaseTTLMs:      (30 * time.Second).Milliseconds(),
		PollIntervalMs:  (2 * time.Second).Milliseconds(),
		PollMaxMs:       (10 * time.Minute).Milliseconds(),
		LateWindowMs:    (24 * time.Hour).Milliseconds(),
		TickMs:          1000,
		ShutdownDrainMs: (15 * time.Second).Milliseconds(),
	}
}

// generationHooks are deterministic test injection points. Production leaves
// them nil.
type generationHooks struct {
	afterAuthorizeBeforeSubmit func(taskID string) error
	afterStageBeforeRecord     func(taskID string) error
}

type genMust struct {
	SceneTag string `json:"scene_tag"`
	OutfitID string `json:"outfit_id,omitempty"`
	View     string `json:"view,omitempty"`
	Room     string `json:"room,omitempty"`
	TimeSlot string `json:"time_slot,omitempty"`
	CameraID string `json:"camera_id,omitempty"`
}

type genPayload struct {
	Purpose      string  `json:"purpose"`
	Must         genMust `json:"must"`
	VisualIntent string  `json:"visual_intent"`
}

type genConsentSnapshot struct {
	// BindingID is the verified requesting host binding at acceptance. G03
	// re-checks that this concrete binding, its grant to the target album and
	// the generation scope are still live before any paid permit is written.
	BindingID         string            `json:"binding_id,omitempty"`
	ProviderRef       string            `json:"provider_ref"`
	Model             string            `json:"model"`
	NoticeVersion     string            `json:"notice_version"`
	ReferenceScope    string            `json:"reference_scope"`
	ConsentAcceptedMs int64             `json:"consent_accepted_ms"`
	AlbumRevision     int64             `json:"album_revision"`
	EstimateUnits     int64             `json:"estimate_units"`
	Purpose           string            `json:"purpose"`
	ReferenceVersions []string          `json:"reference_versions"`
	ReferenceDigests  map[string]string `json:"reference_digests,omitempty"`
}

type genLease struct {
	TaskID    string
	LeaseID   string
	Worker    string
	ExpiresMs int64
}

type genPrepared struct {
	Payload    genPayload
	Snapshot   genConsentSnapshot
	References []generationReference
	RefRows    []v2store.AssetRow
	Prompt     string
}

// setGenerationSettings attaches the shared .local_settings.json store so HTTP
// generation channels hot-read API keys and optional endpoint/model overrides
// without restarting Core.
func (v *V2Service) setGenerationSettings(settings *config.LocalSettingsStore) {
	v.genMu.Lock()
	v.genSettings = settings
	if v.genChannels != nil {
		if ch, ok := v.genChannels["http"].(*httpGenerationChannel); ok {
			ch.settings = settings
		}
	}
	v.genMu.Unlock()
}

// setGenerationChannels installs the configured outbound channel adapter. When
// no v2_generation profiles are configured the adapter still exists but every
// profile is unavailable, so R14 refuses with channel_unavailable.
func (v *V2Service) setGenerationChannels(profiles map[string]config.V2GenerationChannelSettings) {
	if len(profiles) == 0 {
		return
	}
	v.genMu.RLock()
	settings := v.genSettings
	v.genMu.RUnlock()
	v.setGenChannel("http", newHTTPGenerationChannel(profiles, settings))
}

func (v *V2Service) channelFor(providerRef string) GenerationChannel {
	v.genMu.RLock()
	defer v.genMu.RUnlock()
	if v.genChannels == nil {
		return nil
	}
	if ch, ok := v.genChannels["http"]; ok {
		if _, has := ch.(*httpGenerationChannel).profiles[providerRef]; has {
			return ch
		}
	}
	if ch, ok := v.genChannels[providerRef]; ok {
		return ch
	}
	return nil
}

// genChannelRejectReason checks that a provider profile can actually be
// called right now: a configured adapter with a model and usable credentials.
// It returns "" when usable, otherwise the internal refusal code. Missing
// credentials never consume quota and never result in an outbound call.
func (v *V2Service) genChannelRejectReason(providerRef string) string {
	ch := v.channelFor(providerRef)
	if ch == nil || ch.ModelFor(providerRef) == "" {
		return "channel_unavailable"
	}
	if !ch.Ready(providerRef) {
		return "channel_credentials_missing"
	}
	return ""
}

func (v *V2Service) genWriteTx(fn func(tx *v2store.WriteTx) error) error {
	tx, err := v.store.BeginWrite()
	if err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			tx.Rollback()
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	done = true
	return tx.Commit()
}

// --- normalization helpers -----------------------------------------------------

func normalizeGenMust(m genMust) genMust {
	n := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	return genMust{
		SceneTag: n(m.SceneTag), OutfitID: n(m.OutfitID), View: n(m.View),
		Room: n(m.Room), TimeSlot: n(m.TimeSlot), CameraID: n(m.CameraID),
	}
}

func generationGapDigest(p genPayload) string {
	b, _ := json.Marshal(struct {
		Purpose string  `json:"purpose"`
		Must    genMust `json:"must"`
	}{Purpose: p.Purpose, Must: normalizeGenMust(p.Must)})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func localDayFor(nowMs int64, tz string) (string, error) {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return "", err
	}
	return time.UnixMilli(nowMs).In(loc).Format("2006-01-02"), nil
}

// nextLocalMidnight returns the first instant after nowMs that is local 00:00
// in tz; the previous quota day's uncertain block ends there.
func nextLocalMidnight(nowMs int64, tz string) (int64, error) {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return 0, err
	}
	t := time.UnixMilli(nowMs).In(loc)
	next := time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
	return next.UnixMilli(), nil
}

func referenceKindsForScope(scope string) map[string]bool {
	allowed := map[string]bool{}
	for _, raw := range strings.FieldsFunc(scope, func(r rune) bool {
		return r == ',' || r == ';' || r == '|' || r == ' ' || r == '\t' || r == '/' || r == '+'
	}) {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "all", "*":
			for _, k := range []string{"character_art", "face", "style_anchor", "outfit", "scene_camera"} {
				allowed[k] = true
			}
		case "character":
			allowed["character_art"] = true
			allowed["face"] = true
		case "scene", "camera":
			allowed["scene_camera"] = true
		case "character_art", "face", "style_anchor", "outfit", "scene_camera":
			allowed[strings.ToLower(strings.TrimSpace(raw))] = true
		}
	}
	return allowed
}

// resolveApprovedReferences selects the exact approved reference asset versions
// for one gap. It fails with reason "reference_missing" when a required
// reference kind is missing, revoked or not covered by the consented scope.
func resolveApprovedReferences(assets []v2store.AssetRow, purpose string, must genMust, scope string) ([]v2store.AssetRow, string) {
	allowed := referenceKindsForScope(scope)
	if len(allowed) == 0 {
		return nil, "reference_missing"
	}
	current := make([]v2store.AssetRow, 0, len(assets))
	for _, a := range assets {
		if a.Purpose == "reference" && a.Availability == "current" {
			current = append(current, a)
		}
	}
	byKind := func(kind string) []v2store.AssetRow {
		var out []v2store.AssetRow
		for _, a := range current {
			if allowed[kind] && a.ReferenceKind.Valid && a.ReferenceKind.String == kind {
				out = append(out, a)
			}
		}
		return out
	}
	var selected []v2store.AssetRow
	seen := map[string]bool{}
	add := func(a v2store.AssetRow) {
		if !seen[a.VersionID] && len(selected) < genMaxReferenceCount {
			seen[a.VersionID] = true
			selected = append(selected, a)
		}
	}
	// Character identity anchor is always required.
	anchors := append(byKind("face"), byKind("character_art")...)
	if len(anchors) == 0 {
		return nil, "reference_missing"
	}
	for _, a := range anchors {
		add(a)
	}
	for _, a := range byKind("style_anchor") {
		add(a)
	}
	if strings.TrimSpace(must.OutfitID) != "" || purpose == "try_on" {
		matched := false
		for _, a := range byKind("outfit") {
			if a.OutfitID.Valid && strings.EqualFold(a.OutfitID.String, must.OutfitID) {
				add(a)
				matched = true
			}
		}
		if !matched {
			return nil, "reference_missing"
		}
	}
	sceneCam := byKind("scene_camera")
	matchedScene := false
	for _, a := range sceneCam {
		target := ""
		if a.RefTargetID.Valid {
			target = a.RefTargetID.String
		}
		sceneMatch := strings.EqualFold(target, must.SceneTag) ||
			(a.SceneTag.Valid && strings.EqualFold(a.SceneTag.String, must.SceneTag))
		if !sceneMatch {
			continue
		}
		if must.CameraID != "" {
			if !a.CameraID.Valid || !strings.EqualFold(a.CameraID.String, must.CameraID) {
				continue
			}
		}
		add(a)
		matchedScene = true
	}
	if must.CameraID != "" && !matchedScene {
		return nil, "reference_missing"
	}
	return selected, ""
}

func assetMatchesMust(a *v2store.AssetRow, purpose string, must genMust) bool {
	if a.Purpose != purpose || a.Availability != "current" {
		return false
	}
	if !a.SceneTag.Valid || !strings.EqualFold(a.SceneTag.String, must.SceneTag) {
		return false
	}
	if must.OutfitID != "" && (!a.OutfitID.Valid || !strings.EqualFold(a.OutfitID.String, must.OutfitID)) {
		return false
	}
	if must.View != "" && (!a.View.Valid || !strings.EqualFold(a.View.String, must.View)) {
		return false
	}
	if must.Room != "" && (!a.Room.Valid || !strings.EqualFold(a.Room.String, must.Room)) {
		return false
	}
	if must.TimeSlot != "" && (!a.TimeSlot.Valid || !strings.EqualFold(a.TimeSlot.String, must.TimeSlot)) {
		return false
	}
	if must.CameraID != "" && (!a.CameraID.Valid || !strings.EqualFold(a.CameraID.String, must.CameraID)) {
		return false
	}
	return true
}

func findSuitableCurrentPhoto(assets []v2store.AssetRow, purpose string, must genMust) *v2store.AssetRow {
	for i := range assets {
		if assetMatchesMust(&assets[i], purpose, must) {
			return &assets[i]
		}
	}
	return nil
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max]) + "…"
}

var (
	genPromptBoilerplateRe = regexp.MustCompile(`(?i)\b(?:masterpiece|best\s+quality|high\s*res|ultra[\s-]*detailed|absurdres|8k|4k|uhd|hdr|photorealistic|hyperrealistic|realistic\s+photo(?:graphy)?|real\s+life|live[\s-]*action|cosplay|dslr|raw\s+photo|cinematic\s+lighting|depth\s+of\s+field|bokeh|film\s+grain|1girl|1boy|solo|anime\s+style|illustration|vertical|portrait|3:4|16:9|1200x1600|1280x1920|1920x1080)\b`)
	genSummarySplitRe      = regexp.MustCompile(`[\s,，。；;、/|+!！?？()（）\[\]【】《》"“”'‘’:：\-—_]+`)
)

var genSceneChineseLabel = map[string]string{
	"desk":           "书桌前",
	"bed":            "卧室床边",
	"bedroom":        "卧室",
	"kitchen":        "厨房",
	"sofa":           "客厅沙发",
	"living_room":    "客厅",
	"balcony":        "阳台窗边",
	"window_outdoor": "窗边户外",
	"outdoor":        "户外",
	"entry":          "玄关",
	"gaming":         "电脑桌前",
	"chores":         "室内整理",
}

var genSceneChineseTags = map[string][]string{
	"desk":           {"书桌", "室内"},
	"bed":            {"卧室", "室内"},
	"bedroom":        {"卧室", "室内"},
	"kitchen":        {"厨房", "室内"},
	"sofa":           {"客厅", "沙发", "室内"},
	"living_room":    {"客厅", "室内"},
	"balcony":        {"阳台", "窗边"},
	"window_outdoor": {"窗边", "户外"},
	"outdoor":        {"户外"},
	"entry":          {"玄关", "室内"},
	"gaming":         {"游戏", "室内"},
	"chores":         {"家务", "室内"},
}

var genViewChineseLabel = map[string]string{
	"selfie":       "自拍",
	"mirror":       "对镜自拍",
	"pov":          "第一人称随手拍",
	"first_person": "第一人称随手拍",
}

var genViewChineseTags = map[string][]string{
	"selfie":       {"自拍"},
	"mirror":       {"对镜", "自拍"},
	"pov":          {"第一人称", "随手拍"},
	"first_person": {"第一人称", "随手拍"},
}

var genTimeChineseLabel = map[string]string{
	"morning":    "清晨",
	"noon":       "午间",
	"afternoon":  "午后",
	"evening":    "傍晚",
	"sunset":     "黄昏",
	"night":      "夜晚",
	"late_night": "深夜",
}

var genTimeChineseTags = map[string][]string{
	"morning":    {"清晨"},
	"noon":       {"午间"},
	"afternoon":  {"午后"},
	"evening":    {"傍晚"},
	"sunset":     {"黄昏"},
	"night":      {"夜晚"},
	"late_night": {"深夜", "夜晚"},
}

type genKeywordTagRule struct {
	needle string
	tag    string
}

var genKeywordTagRules = []genKeywordTagRule{
	{"书桌", "书桌"}, {"desk", "书桌"}, {"写字台", "书桌"},
	{"卧室", "卧室"}, {"bedroom", "卧室"}, {"床边", "卧室"},
	{"客厅", "客厅"}, {"沙发", "沙发"}, {"sofa", "沙发"},
	{"厨房", "厨房"}, {"kitchen", "厨房"},
	{"阳台", "阳台"}, {"balcony", "阳台"},
	{"窗边", "窗边"}, {"窗户", "窗边"}, {"window", "窗边"},
	{"室内", "室内"}, {"indoor", "室内"}, {"房间", "室内"},
	{"户外", "户外"}, {"室外", "户外"}, {"outdoor", "户外"},
	{"自拍", "自拍"}, {"selfie", "自拍"},
	{"对镜", "对镜"}, {"镜子", "对镜"}, {"mirror", "对镜"},
	{"托腮", "托腮"}, {"resting chin", "托腮"}, {"chin on hand", "托腮"}, {"chin", "托腮"},
	{"微笑", "微笑"}, {"笑", "微笑"}, {"smile", "微笑"}, {"smiling", "微笑"},
	{"开心", "开心"}, {"happy", "开心"},
	{"安静", "安静"}, {"安静地", "安静"}, {"quiet", "安静"},
	{"慵懒", "慵懒"}, {"放松", "放松"}, {"cozy", "温馨"}, {"温馨", "温馨"},
	{"看书", "看书"}, {"阅读", "阅读"}, {"读书", "看书"}, {"book", "看书"}, {"reading", "阅读"},
	{"学习", "学习"}, {"study", "学习"}, {"写字", "写字"}, {"笔记", "笔记"},
	{"画画", "画画"}, {"绘画", "画画"}, {"drawing", "画画"},
	{"台灯", "台灯"}, {"暖光", "暖光"}, {"lamp", "台灯"},
	{"咖啡", "咖啡"}, {"coffee", "咖啡"}, {"喝茶", "喝茶"}, {"tea", "喝茶"}, {"奶茶", "奶茶"},
	{"猫", "猫咪"}, {"cat", "猫咪"},
	{"耳机", "耳机"}, {"headphones", "耳机"},
	{"手机", "手机"}, {"电脑", "电脑"}, {"笔记本", "笔记本"},
	{"阳光", "阳光"}, {"sunlight", "阳光"}, {"雨天", "雨天"}, {"rain", "雨天"},
	{"夜晚", "夜晚"}, {"晚上", "夜晚"}, {"night", "夜晚"},
	{"清晨", "清晨"}, {"早上", "清晨"}, {"morning", "清晨"},
	{"午后", "午后"}, {"下午", "午后"}, {"afternoon", "午后"},
	{"傍晚", "傍晚"}, {"黄昏", "黄昏"}, {"evening", "傍晚"}, {"sunset", "黄昏"},
	{"睡衣", "睡衣"}, {"毛衣", "毛衣"}, {"连衣裙", "连衣裙"}, {"制服", "制服"},
}

var genTagStopWords = map[string]bool{
	"一张": true, "照片": true, "图片": true, "画面": true, "要求": true, "风格": true,
	"二次元": true, "日系": true, "插画": true, "参考": true, "锚图": true, "画风": true,
	"不要": true, "避免": true, "禁止": true, "严格": true, "保持": true, "自然": true,
	"生活感": true, "写实": true, "摄影": true, "人物": true, "角色": true, "背景": true,
	"场景": true, "光影": true, "构图": true, "竖屏": true, "清晰": true, "高清": true,
	"精致": true, "细节": true, "质感": true, "氛围": true, "一下": true, "正在": true,
}

func containsHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func isPureHan(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.Is(unicode.Han, r) {
			return false
		}
	}
	return true
}

func cleanVisualIntentText(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = genPromptBoilerplateRe.ReplaceAllString(s, " ")
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Trim(s, " ,，。；;、")
	return s
}

func buildGenerationPrompt(displayName string, payload genPayload) string {
	var b strings.Builder
	b.WriteString("日系二次元2D插画日常图，全画面统一二次元动画插画媒介。")
	b.WriteString("人物、脸型五官、发型、服装、场景背景、室内外道具与环境光影必须全部严格延续参考锚图的日系二次元插画画风、清晰线稿与赛璐璐/平涂上色质感；")
	b.WriteString("严禁真人化、写实摄影、Cosplay、3D写实渲染，严禁出现二次元人物配写实照片背景的割裂感。")
	if strings.EqualFold(payload.Purpose, "try_on") {
		b.WriteString("竖屏全身或对镜穿搭展示构图。")
	} else {
		b.WriteString("竖屏3:4日常生活照构图，自然轻快的生活氛围，无相机水印与边框。")
	}
	if strings.TrimSpace(displayName) != "" {
		b.WriteString("角色：")
		b.WriteString(strings.TrimSpace(displayName))
		b.WriteString("。")
	}
	intent := cleanVisualIntentText(payload.VisualIntent)
	if intent == "" {
		intent = strings.TrimSpace(payload.VisualIntent)
	}
	if intent != "" {
		b.WriteString("画面内容：")
		b.WriteString(intent)
		b.WriteString("。")
	}
	sceneLabel := genSceneChineseLabel[strings.ToLower(strings.TrimSpace(payload.Must.SceneTag))]
	if sceneLabel == "" {
		sceneLabel = strings.TrimSpace(payload.Must.SceneTag)
	}
	if sceneLabel != "" {
		b.WriteString("场景：")
		b.WriteString(sceneLabel)
	}
	if payload.Must.OutfitID != "" {
		b.WriteString("；穿搭：")
		b.WriteString(payload.Must.OutfitID)
	}
	if payload.Must.View != "" {
		viewLabel := genViewChineseLabel[strings.ToLower(strings.TrimSpace(payload.Must.View))]
		if viewLabel == "" {
			viewLabel = payload.Must.View
		}
		b.WriteString("；视角：")
		b.WriteString(viewLabel)
	}
	if payload.Must.Room != "" {
		roomLabel := genSceneChineseLabel[strings.ToLower(strings.TrimSpace(payload.Must.Room))]
		if roomLabel == "" {
			roomLabel = payload.Must.Room
		}
		b.WriteString("；空间：")
		b.WriteString(roomLabel)
	}
	if payload.Must.TimeSlot != "" {
		timeLabel := genTimeChineseLabel[strings.ToLower(strings.TrimSpace(payload.Must.TimeSlot))]
		if timeLabel == "" {
			timeLabel = payload.Must.TimeSlot
		}
		b.WriteString("；时段：")
		b.WriteString(timeLabel)
	}
	return b.String()
}

func buildGeneratedVisualSummary(payload genPayload) string {
	cleaned := cleanVisualIntentText(payload.VisualIntent)
	if containsHan(cleaned) {
		// Strip trailing/leading ASCII-only prompt fragments when Chinese intent exists.
		var zhParts []string
		for _, seg := range strings.FieldsFunc(cleaned, func(r rune) bool {
			return r == ',' || r == '，' || r == ';' || r == '；' || r == '\n' || r == '\r'
		}) {
			seg = strings.TrimSpace(seg)
			if seg != "" && containsHan(seg) {
				zhParts = append(zhParts, seg)
			}
		}
		if len(zhParts) > 0 {
			joined := strings.Join(zhParts, "，")
			return truncateRunes(joined, 48)
		}
	}

	var parts []string
	if t := genTimeChineseLabel[strings.ToLower(strings.TrimSpace(payload.Must.TimeSlot))]; t != "" {
		parts = append(parts, t)
	}
	scene := genSceneChineseLabel[strings.ToLower(strings.TrimSpace(payload.Must.SceneTag))]
	if scene == "" {
		scene = genSceneChineseLabel[strings.ToLower(strings.TrimSpace(payload.Must.Room))]
	}
	if scene != "" {
		parts = append(parts, scene)
	}
	// Pick up to 2 concrete Chinese action/mood hints mapped from English intent.
	lowerIntent := strings.ToLower(cleaned)
	addedHints := map[string]bool{}
	hintCount := 0
	for _, rule := range genKeywordTagRules {
		if hintCount >= 2 {
			break
		}
		if rule.tag == "室内" || rule.tag == "户外" || rule.tag == "书桌" || rule.tag == "卧室" ||
			rule.tag == "客厅" || rule.tag == "厨房" || rule.tag == "阳台" || rule.tag == "窗边" ||
			rule.tag == "夜晚" || rule.tag == "清晨" || rule.tag == "午后" || rule.tag == "傍晚" || rule.tag == "黄昏" {
			continue
		}
		if strings.Contains(lowerIntent, rule.needle) && !addedHints[rule.tag] {
			addedHints[rule.tag] = true
			parts = append(parts, rule.tag)
			hintCount++
		}
	}
	if v := genViewChineseLabel[strings.ToLower(strings.TrimSpace(payload.Must.View))]; v != "" && !addedHints[v] {
		parts = append(parts, v)
	}
	if strings.EqualFold(payload.Purpose, "try_on") {
		parts = append(parts, "试穿照")
	} else {
		parts = append(parts, "日常照")
	}
	summary := strings.Join(parts, "")
	if summary == "" {
		summary = "角色日常照片"
	}
	return truncateRunes(summary, 48)
}

func extractGeneratedTags(payload genPayload, summary string) []string {
	const maxTags = 24
	seen := map[string]struct{}{}
	out := make([]string, 0, maxTags)
	add := func(raw string) {
		if len(out) >= maxTags {
			return
		}
		t := strings.TrimSpace(raw)
		if t == "" || len(t) > 64 || utf8.RuneCountInString(t) > 16 || strings.ContainsRune(t, '\x00') {
			return
		}
		if genTagStopWords[t] {
			return
		}
		if _, ok := seen[t]; ok {
			return
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}

	if strings.EqualFold(payload.Purpose, "try_on") {
		add("试穿")
		add("穿搭")
	} else {
		add("生活照")
		add("日常")
	}
	for _, t := range genSceneChineseTags[strings.ToLower(strings.TrimSpace(payload.Must.SceneTag))] {
		add(t)
	}
	for _, t := range genSceneChineseTags[strings.ToLower(strings.TrimSpace(payload.Must.Room))] {
		add(t)
	}
	for _, t := range genViewChineseTags[strings.ToLower(strings.TrimSpace(payload.Must.View))] {
		add(t)
	}
	for _, t := range genTimeChineseTags[strings.ToLower(strings.TrimSpace(payload.Must.TimeSlot))] {
		add(t)
	}

	combined := strings.ToLower(cleanVisualIntentText(payload.VisualIntent) + " " + summary)
	for _, rule := range genKeywordTagRules {
		if strings.Contains(combined, rule.needle) {
			add(rule.tag)
		}
	}

	// Also extract clean short Chinese tokens (2-4 Han runes) from the cleaned summary/intent.
	for _, tok := range genSummarySplitRe.Split(summary+" "+cleanVisualIntentText(payload.VisualIntent), -1) {
		tok = strings.TrimSpace(tok)
		rc := utf8.RuneCountInString(tok)
		if rc >= 2 && rc <= 4 && isPureHan(tok) {
			add(tok)
		}
	}

	sort.Strings(out)
	return out
}

func decodeSnapshot(raw sql.NullString) genConsentSnapshot {
	var s genConsentSnapshot
	if raw.Valid && strings.TrimSpace(raw.String) != "" {
		_ = json.Unmarshal([]byte(raw.String), &s)
	}
	return s
}

// --- G01 · ClaimGeneration -----------------------------------------------------

func (v *V2Service) genClaimNext() (*genLease, error) {
	now := v.nowMs()
	cfg := v.getGenConfig()
	leaseID := v2store.NewID("lease")
	tx, err := v.store.BeginWrite()
	if err != nil {
		return nil, err
	}
	row, err := v.store.ClaimNextQueuedTx(tx, leaseID, v.genWorkerID, now, now+cfg.LeaseTTLMs)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	if row == nil {
		return nil, nil
	}
	return &genLease{TaskID: row.TaskID, LeaseID: leaseID, Worker: v.genWorkerID, ExpiresMs: row.LeaseExpiresMs.Int64}, nil
}

// --- G06 · RenewLease ----------------------------------------------------------

func (v *V2Service) genRenewLease(taskID, leaseID, worker string) (int64, bool, error) {
	now := v.nowMs()
	newExpiry := now + v.getGenConfig().LeaseTTLMs
	ok := false
	err := v.genWriteTx(func(tx *v2store.WriteTx) error {
		var err error
		ok, err = v.store.RenewGenerationLeaseTx(tx, taskID, leaseID, worker, now, newExpiry)
		return err
	})
	if err != nil || !ok {
		return 0, false, err
	}
	return newExpiry, true, nil
}

// --- G02 · ReadReferences ------------------------------------------------------

// genPrepareSubmission revalidates the queued lease and reads only the exact
// approved reference versions persisted at acceptance. Any revocation or
// readability failure cancels the task before a dispatch permit can exist.
func (v *V2Service) genPrepareSubmission(lease *genLease) (*genPrepared, string, error) {
	row, err := v.store.GetGenerationByID(lease.TaskID)
	if err != nil {
		return nil, "", err
	}
	now := v.nowMs()
	if row.State != "queued" || !row.LeaseID.Valid || row.LeaseID.String != lease.LeaseID ||
		(row.LeaseExpiresMs.Valid && row.LeaseExpiresMs.Int64 <= now) || row.DispatchedMs.Valid {
		return nil, "lease_conflict", nil
	}
	prep := &genPrepared{Snapshot: decodeSnapshot(row.ConsentSnapshotJSON)}
	if row.RequestJSON.Valid {
		if err := json.Unmarshal([]byte(row.RequestJSON.String), &prep.Payload); err != nil {
			return nil, "request_corrupt", nil
		}
	}
	prep.Payload.Purpose = strings.ToLower(strings.TrimSpace(prep.Payload.Purpose))
	if prep.Payload.Purpose == "" {
		prep.Payload.Purpose = "daily"
	}
	prep.Payload.Must = normalizeGenMust(prep.Payload.Must)
	var versionIDs []string
	if row.ReferenceVersionsJSON.Valid && strings.TrimSpace(row.ReferenceVersionsJSON.String) != "" {
		_ = json.Unmarshal([]byte(row.ReferenceVersionsJSON.String), &versionIDs)
	}
	if len(versionIDs) == 0 {
		return nil, "reference_revoked", nil
	}
	allowed := referenceKindsForScope(prep.Snapshot.ReferenceScope)
	for _, vid := range versionIDs {
		a, err := v.store.GetAssetByVersion(vid)
		if errors.Is(err, v2store.ErrNotFound) {
			return nil, "reference_revoked", nil
		}
		if err != nil {
			return nil, "", err
		}
		if a.OwnerID != row.OwnerID || a.CharacterID != row.CharacterID || !a.AlbumID.Valid || a.AlbumID.String != row.AlbumID ||
			a.Purpose != "reference" || a.Availability != "current" || !a.ReferenceKind.Valid || !allowed[a.ReferenceKind.String] {
			return nil, "reference_revoked", nil
		}
		abs, err := v.resolveStoredAsset(a)
		if err != nil {
			return nil, "reference_revoked", nil
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			return nil, "reference_revoked", nil
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != a.Sha256 {
			return nil, "reference_revoked", nil
		}
		mime := "image/png"
		if info, err := media.ValidateImageBytes(data, "", false); err == nil {
			if _, m, ok := formatExtension(info.Format); ok {
				mime = m
			}
		}
		prep.References = append(prep.References, generationReference{
			VersionID: a.VersionID, Kind: a.ReferenceKind.String, MimeType: mime, Data: data,
		})
		prep.RefRows = append(prep.RefRows, *a)
	}
	char, err := v.store.GetActiveCharacterDB(row.OwnerID, row.CharacterID)
	if errors.Is(err, v2store.ErrNotFound) {
		return nil, "character_inactive", nil
	}
	if err != nil {
		return nil, "", err
	}
	prep.Prompt = buildGenerationPrompt(char.DisplayName, prep.Payload)
	return prep, "", nil
}

// --- G03 · AuthorizeDispatch ---------------------------------------------------

type genDispatchPermit struct {
	TaskID        string
	OwnerID       string
	CharacterID   string
	AlbumID       string
	LeaseID       string
	DispatchKey   string
	ProviderRef   string
	Model         string
	SnapshotJSON  string
	Payload       genPayload
	Prompt        string
	References    []generationReference
	EstimateUnits int64
}

type genQuotaPolicy struct {
	MaxDailyCount  int64
	MaxDailyUnits  int64
	MinIntervalMs  int64
	SharingEnabled bool
	AgentEnabled   bool
	LocationTZ     string
	DailyCount     int
	DailyUnits     int64
	RollingCount   int
	LastCreatedMs  int64
	HasPriorTask   bool
}

// checkQuotaLimits evaluates the quota rules for one new submission (or a
// queued task re-check), excluding excludeTaskID from occupation.
func checkDailyQuota(dayCount int, dayUnits, newEstimate, maxCount, maxUnits int64) bool {
	if dayCount < 0 || dayUnits < 0 || newEstimate <= 0 || maxCount < 0 || maxUnits < 0 {
		return false
	}
	if int64(dayCount) >= maxCount {
		return false
	}
	if newEstimate > maxUnits {
		return false
	}
	if dayUnits > maxUnits-newEstimate {
		return false
	}
	return true
}

// checkDispatchRate evaluates the rolling 30-minute cap and the minimum
// interval at permit time against submissions that already happened
// (dispatched_ms is set). Queued tasks that were never submitted do not count;
// the task being authorized is excluded by the query, so a later-queued task
// can never block the first task of a backlog.
func checkDispatchRate(recent []v2store.GenerationRow, nowMs, minIntervalMs int64) bool {
	rolling := 0
	var lastDispatched int64
	for _, r := range recent {
		if !r.DispatchedMs.Valid {
			continue
		}
		t := r.DispatchedMs.Int64
		if t > nowMs {
			continue
		}
		if t > lastDispatched {
			lastDispatched = t
		}
		if nowMs-t < genRollingWindowMs {
			rolling++
		}
	}
	if rolling >= genRollingMaxTasks {
		return false
	}
	if lastDispatched > 0 && minIntervalMs > 0 && nowMs < lastDispatched+minIntervalMs {
		return false
	}
	return true
}

func checkRollingAndInterval(recent []v2store.GenerationRow, nowMs, minIntervalMs int64) (bool, int64) {
	rolling := 0
	var oldestInWindow int64
	var lastCreated int64
	for _, r := range recent {
		if r.CreatedMs > nowMs {
			// Tasks accepted later than the evaluation instant were already
			// checked against this task when they were accepted.
			continue
		}
		if r.CreatedMs > lastCreated {
			lastCreated = r.CreatedMs
		}
		if nowMs-r.CreatedMs < genRollingWindowMs {
			rolling++
			if oldestInWindow == 0 || r.CreatedMs < oldestInWindow {
				oldestInWindow = r.CreatedMs
			}
		}
	}
	if rolling >= genRollingMaxTasks {
		return false, oldestInWindow + genRollingWindowMs
	}
	if lastCreated > 0 && minIntervalMs > 0 && nowMs < lastCreated+minIntervalMs {
		return false, lastCreated + minIntervalMs
	}
	return true, 0
}

// genAuthorizeDispatch is G03: inside one short write transaction it rechecks
// the valid lease, cancellation, live authorization/consent version, gap,
// references and quota (migrating the occupation to the new local day when a
// queued task crosses midnight), then conditionally writes the single dispatch
// permit with its unique submission key.
func (v *V2Service) genAuthorizeDispatch(lease *genLease, prep *genPrepared) (*genDispatchPermit, string, error) {
	now := v.nowMs()
	var permit *genDispatchPermit
	refuse := ""
	err := v.genWriteTx(func(tx *v2store.WriteTx) error {
		row, err := v.store.GetGenerationForUpdateTx(tx, lease.TaskID)
		if err != nil {
			return err
		}
		if row.State != "queued" || row.DispatchedMs.Valid || !row.LeaseID.Valid ||
			row.LeaseID.String != lease.LeaseID || !row.LeaseWorker.Valid || row.LeaseWorker.String != lease.Worker ||
			!row.LeaseExpiresMs.Valid || row.LeaseExpiresMs.Int64 <= now {
			refuse = "lease_conflict"
			return nil
		}
		alb, err := v.store.GetActiveCharacter(tx, row.OwnerID, row.CharacterID)
		if err != nil || !alb.AlbumID.Valid || alb.AlbumID.String != row.AlbumID {
			refuse = "authorization_closed"
			return nil
		}
		snap := decodeSnapshot(row.ConsentSnapshotJSON)
		if !alb.GenerationAgentEnabled || !alb.SharingEnabled {
			refuse = "authorization_closed"
			return nil
		}
		// Re-check the concrete requesting binding, its space membership and its
		// live generation grant inside the permit transaction. Joined requests
		// never replace this binding, so joining can never grant a new paid
		// permit to another binding.
		if snap.BindingID == "" {
			refuse = "authorization_closed"
			return nil
		}
		live, err := v.store.BindingLiveTx(tx, snap.BindingID, row.OwnerID)
		if err != nil {
			return err
		}
		if !live {
			refuse = "authorization_closed"
			return nil
		}
		scopesJSON, err := v.store.LiveGrantScopesTx(tx, snap.BindingID, row.OwnerID, row.AlbumID)
		if errors.Is(err, v2store.ErrNotFound) {
			refuse = "authorization_closed"
			return nil
		}
		if err != nil {
			return err
		}
		if !scopesAllow(parseScopes(scopesJSON), "generate") {
			refuse = "authorization_closed"
			return nil
		}
		if !alb.GenerationProviderRef.Valid || alb.GenerationProviderRef.String == "" ||
			alb.GenerationProviderRef.String != snap.ProviderRef ||
			!alb.ConsentNoticeVersion.Valid || alb.ConsentNoticeVersion.String != snap.NoticeVersion ||
			!alb.ConsentReferenceScope.Valid || alb.ConsentReferenceScope.String != snap.ReferenceScope ||
			!alb.ConsentAcceptedMs.Valid || alb.ConsentAcceptedMs.Int64 != snap.ConsentAcceptedMs {
			refuse = "authorization_changed"
			return nil
		}
		providerRef := alb.GenerationProviderRef.String
		if why := v.genChannelRejectReason(providerRef); why != "" {
			refuse = why
			return nil
		}
		ch := v.channelFor(providerRef)
		model := ch.ModelFor(providerRef)
		if row.Model.Valid && row.Model.String != "" && row.Model.String != model {
			// The consented model changed under the same profile: the accepted
			// consent snapshot no longer describes this submission.
			refuse = "channel_model_changed"
			return nil
		}
		est := ch.Estimate(context.Background(), providerRef, generationSubmitRequest{
			Purpose: prep.Payload.Purpose, Prompt: prep.Prompt, Model: model, RefCount: len(prep.References), References: prep.References,
		})
		if !est.Known || est.Units <= 0 {
			refuse = "estimate_unknown"
			return nil
		}
		// References must still be current, unchanged, and authorized.
		allowed := referenceKindsForScope(snap.ReferenceScope)
		assets, err := v.store.ListAssetsByAlbumTx(tx, row.OwnerID, row.CharacterID, row.AlbumID)
		if err != nil {
			return err
		}
		currentByID := map[string]v2store.AssetRow{}
		for _, a := range assets {
			if a.Availability == "current" {
				currentByID[a.VersionID] = a
			}
		}
		for _, a := range prep.RefRows {
			cur, ok := currentByID[a.VersionID]
			if !ok || cur.Sha256 != a.Sha256 || cur.Purpose != "reference" || cur.Availability != "current" ||
				!cur.ReferenceKind.Valid || !allowed[cur.ReferenceKind.String] {
				refuse = "reference_revoked"
				return nil
			}
		}
		// Gap recheck: a suitable photo appeared while queued (for example a
		// late original artifact completed after a manual unblock).
		if findSuitableCurrentPhoto(assets, prep.Payload.Purpose, prep.Payload.Must) != nil {
			refuse = "gap_filled"
			return nil
		}
		if other, err := v.store.FindInflightForGapTx(tx, row.OwnerID, row.CharacterID, row.GapDigest); err == nil && other != nil && other.TaskID != row.TaskID {
			refuse = "gap_occupied"
			return nil
		} else if err != nil && !errors.Is(err, v2store.ErrNotFound) {
			return err
		}
		// Quota revalidation under the current local day of the album timezone.
		tz := alb.AlbumTimezone.String
		day, err := localDayFor(now, tz)
		if err != nil {
			refuse = "quota_timezone_invalid"
			return nil
		}
		if day != row.QuotaDay {
			ok, err := v.recheckQuotaTx(tx, alb, row, est.Units, day, now)
			if err != nil {
				return err
			}
			if !ok {
				refuse = "quota_recheck_failed"
				return nil
			}
			moved, err := v.store.ReassignQuotaDayTx(tx, row.TaskID, lease.LeaseID, lease.Worker, day, tz, now)
			if err != nil {
				return err
			}
			if !moved {
				refuse = "lease_conflict"
				return nil
			}
		} else {
			ok, err := v.recheckQuotaTx(tx, alb, row, est.Units, day, now)
			if err != nil {
				return err
			}
			if !ok {
				refuse = "quota_recheck_failed"
				return nil
			}
		}
		if blocked, err := v.store.FindUncertainBlockingTx(tx, row.OwnerID, row.CharacterID, row.GapDigest, day); err == nil && blocked != nil && blocked.TaskID != row.TaskID {
			refuse = "generation_uncertain"
			return nil
		} else if err != nil && !errors.Is(err, v2store.ErrNotFound) {
			return err
		}
		dispatchKey := "gdk_" + row.TaskID
		snap.Model = model
		snap.EstimateUnits = est.Units
		snap.AlbumRevision = alb.AlbumRevision
		snap.ProviderRef = providerRef
		snapBytes, _ := json.Marshal(snap)
		ok, err := v.store.AuthorizeDispatchTx(tx, row.TaskID, lease.LeaseID, lease.Worker, dispatchKey, string(snapBytes), model, est.Units, now)
		if err != nil {
			return err
		}
		if !ok {
			refuse = "dispatch_conflict"
			return nil
		}
		permit = &genDispatchPermit{
			TaskID: row.TaskID, OwnerID: row.OwnerID, CharacterID: row.CharacterID, AlbumID: row.AlbumID,
			LeaseID: lease.LeaseID, DispatchKey: dispatchKey, ProviderRef: providerRef, Model: model,
			SnapshotJSON: string(snapBytes), Payload: prep.Payload, Prompt: prep.Prompt,
			References: prep.References, EstimateUnits: est.Units,
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	return permit, refuse, nil
}

// recheckQuotaTx evaluates day quota (for day, using the current effective
// estimate), the rolling window and the minimum interval at permit time,
// excluding the task's own occupation and counting only already-issued
// submissions for the rate limits.
func (v *V2Service) recheckQuotaTx(tx *v2store.WriteTx, alb *v2store.CharacterRow, row *v2store.GenerationRow, estimateUnits int64, day string, now int64) (bool, error) {
	count, units, err := v.store.DayOccupancyTx(tx, row.OwnerID, row.AlbumID, day, row.TaskID)
	if err != nil {
		return false, err
	}
	if !checkDailyQuota(count, units, estimateUnits, alb.GenerationMaxDailyCount, alb.GenerationMaxDailyUnits) {
		return false, nil
	}
	minIntervalMs := alb.GenerationMinIntervalMin * 60 * 1000
	windowMs := genRollingWindowMs
	if minIntervalMs > windowMs {
		windowMs = minIntervalMs
	}
	dispatched, err := v.store.RecentDispatchedTasksTx(tx, row.OwnerID, row.AlbumID, row.TaskID,
		now-windowMs+1, now)
	if err != nil {
		return false, err
	}
	return checkDispatchRate(dispatched, now, minIntervalMs), nil
}

// genCancelQueued moves a queued task to cancelled with a reason. No permit is
// written and nothing is submitted.
func isTerminalGenerationState(state string) bool {
	switch state {
	case "completed", "failed_refundable", "failed_consumed", "cancelled":
		return true
	default:
		return false
	}
}

func (v *V2Service) cleanupGenerationStaging(taskID string) {
	if v == nil || strings.TrimSpace(v.dataDir) == "" {
		return
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" || taskID == "." || taskID == ".." || strings.ContainsAny(taskID, "/\\\x00") {
		return
	}
	dir, err := media.UnlinkedPath(v.dataDir, "v2", "generation-staging", taskID)
	if err != nil {
		return
	}
	stagingRoot, err := media.UnlinkedPath(v.dataDir, "v2", "generation-staging")
	if err != nil {
		return
	}
	if !pathStrictlyWithin(stagingRoot, dir) {
		return
	}
	if err := os.RemoveAll(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		if v.logger != nil {
			v.logger.Warn("v2 generation staging cleanup failed", "task_id", taskID, "error", err.Error())
		}
	}
}

// cleanupOrphanGenerationStaging removes generation-staging/<task_id>
// directories whose task is already terminal or no longer exists in SQLite.
// In-flight and failed_uncertain tasks are never touched.
func (v *V2Service) cleanupOrphanGenerationStaging() {
	if v == nil || v.store == nil || strings.TrimSpace(v.dataDir) == "" {
		return
	}
	stagingRoot, err := media.UnlinkedPath(v.dataDir, "v2", "generation-staging")
	if err != nil {
		return
	}
	entries, err := os.ReadDir(stagingRoot)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		taskID := entry.Name()
		row, err := v.store.GetGenerationByID(taskID)
		if errors.Is(err, v2store.ErrNotFound) {
			v.cleanupGenerationStaging(taskID)
			continue
		}
		if err != nil {
			continue
		}
		if isTerminalGenerationState(row.State) {
			v.cleanupGenerationStaging(taskID)
		}
	}
}

func (v *V2Service) genCancelQueued(taskID, reason string) error {
	now := v.nowMs()
	err := v.genWriteTx(func(tx *v2store.WriteTx) error {
		_, err := v.store.CancelQueuedTx(tx, taskID, reason, 0, false, now)
		return err
	})
	if err == nil {
		v.cleanupGenerationStaging(taskID)
	}
	return err
}

// --- G04 · StoreOutput ---------------------------------------------------------

// genStoreOutput validates the produced bytes, saves an independent original
// file under the managed staging directory and records its digest. Calling it
// twice for the same task with the same digest reuses the file; a different
// digest conflicts and never overwrites the first original.
func (v *V2Service) genStoreOutput(taskID, leaseID string, content []byte, mimeHint string) (string, string, string, error) {
	info, err := media.ValidateImageBytes(content, "", false)
	if err != nil {
		return "", "", "invalid_image", nil
	}
	ext, _, ok := formatExtension(info.Format)
	if !ok {
		return "", "", "invalid_image", nil
	}
	dir, err := media.UnlinkedPath(v.dataDir, "v2", "generation-staging", taskID)
	if err != nil {
		return "", "", "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", "", err
	}
	sum := sha256.Sum256(content)
	sha := hex.EncodeToString(sum[:])
	filename := sha + ext
	finalPath := filepath.Join(dir, filename)

	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", "", "", err
	}
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if e.Name() != filename {
			return "", "", "output_conflict", nil
		}
	}
	existing, err := os.ReadFile(finalPath)
	if err == nil {
		existingSum := sha256.Sum256(existing)
		if hex.EncodeToString(existingSum[:]) != sha {
			return "", "", "output_conflict", nil
		}
	} else if errors.Is(err, os.ErrNotExist) {
		tmp, err := os.CreateTemp(dir, ".gen-*.tmp")
		if err != nil {
			return "", "", "", err
		}
		tmpName := tmp.Name()
		if _, err := tmp.Write(content); err != nil {
			tmp.Close()
			os.Remove(tmpName)
			return "", "", "", err
		}
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			os.Remove(tmpName)
			return "", "", "", err
		}
		if err := tmp.Close(); err != nil {
			os.Remove(tmpName)
			return "", "", "", err
		}
		if err := os.Rename(tmpName, finalPath); err != nil {
			os.Remove(tmpName)
			return "", "", "", err
		}
	} else {
		return "", "", "", err
	}
	relRef := "v2/generation-staging/" + taskID + "/" + filename
	now := v.nowMs()
	stored := false
	err = v.genWriteTx(func(tx *v2store.WriteTx) error {
		var err error
		stored, err = v.store.SetGenerationOutputTx(tx, taskID, leaseID, relRef, sha, now)
		return err
	})
	if err != nil {
		return "", "", "", err
	}
	if !stored {
		// An existing persisted original with the same digest is still usable.
		row, gerr := v.store.GetGenerationByID(taskID)
		if gerr == nil && row.OutputSha256.Valid && row.OutputSha256.String == sha && row.OutputRef.Valid {
			if row.OutputRef.String != relRef {
				return "", "", "output_conflict", nil
			}
			return relRef, sha, "", nil
		}
		if errors.Is(gerr, v2store.ErrNotFound) || (gerr == nil && isTerminalGenerationState(row.State)) {
			v.cleanupGenerationStaging(taskID)
		}
		return "", "", "lease_conflict", nil
	}
	return relRef, sha, "", nil
}

func (v *V2Service) stagingAbsPath(relRef string) (string, error) {
	parts := strings.Split(relRef, "/")
	if len(parts) != 4 || parts[0] != "v2" || parts[1] != "generation-staging" || parts[2] == "" ||
		parts[2] == "." || parts[2] == ".." || parts[3] == "" || parts[3] == "." || parts[3] == ".." ||
		!storageFileRe.MatchString(parts[3]) {
		return "", fmt.Errorf("unsafe staging ref")
	}
	return media.UnlinkedPath(v.dataDir, parts...)
}

// --- G05 · RecordResult & publication -------------------------------------------

func (v *V2Service) genFailLeased(taskID, leaseID string, fromStates []string, toState, reason string, now int64) error {
	err := v.genWriteTx(func(tx *v2store.WriteTx) error {
		var released sql.NullInt64
		if toState == "failed_refundable" {
			released = sql.NullInt64{Int64: now, Valid: true}
		}
		ok, err := v.store.FailGenerationTx(tx, taskID, leaseID, fromStates, toState, reason, released, now)
		if err != nil {
			return err
		}
		if !ok {
			return v2store.ErrLeaseConflict
		}
		return nil
	})
	if err == nil && isTerminalGenerationState(toState) {
		v.cleanupGenerationStaging(taskID)
	}
	return err
}

// genPublish registers a validated staged original as an album version and
// completes the task in one short transaction. Same bytes for the same purpose
// reuse the existing current version (two generations remain two facts); for a
// new digest the original file is moved into asset storage first.
func (v *V2Service) genPublish(taskID, fromState string, leaseID string, direct bool) (string, error) {
	row, err := v.store.GetGenerationByID(taskID)
	if err != nil {
		return "", err
	}
	if row.State != fromState {
		return row.State, nil
	}
	if leaseID != "" && (!row.LeaseID.Valid || row.LeaseID.String != leaseID) {
		return row.State, v2store.ErrLeaseConflict
	}
	if !row.OutputRef.Valid || !row.OutputSha256.Valid {
		return row.State, fmt.Errorf("missing staged output")
	}
	relRef, sha := row.OutputRef.String, row.OutputSha256.String
	abs, err := v.stagingAbsPath(relRef)
	if err != nil {
		return row.State, err
	}
	content, err := os.ReadFile(abs)
	if err != nil {
		return row.State, err
	}
	sum := sha256.Sum256(content)
	if hex.EncodeToString(sum[:]) != sha {
		return row.State, fmt.Errorf("staged output digest mismatch")
	}
	info, err := media.ValidateImageBytes(content, "", false)
	if err != nil {
		return row.State, fmt.Errorf("staged output is not a valid image")
	}
	ext, _, ok := formatExtension(info.Format)
	if !ok {
		return row.State, fmt.Errorf("staged output format unsupported")
	}
	payload := genPayload{Purpose: "daily"}
	if row.RequestJSON.Valid {
		_ = json.Unmarshal([]byte(row.RequestJSON.String), &payload)
	}
	payload.Purpose = strings.ToLower(strings.TrimSpace(payload.Purpose))
	if payload.Purpose == "" {
		payload.Purpose = "daily"
	}
	payload.Must = normalizeGenMust(payload.Must)
	now := v.nowMs()
	// Prepare the content-addressed destination OUTSIDE the write transaction
	// by copying the staged original. The staged original is kept intact until
	// the completion transaction commits, so a failed commit (for example an
	// assets insert failure) leaves a recoverable original for the same task
	// and digest; publication is retried from that original, never by
	// generating again.
	dir, err := v.ensureAssetDir(row.OwnerID, row.CharacterID, payload.Purpose)
	if err != nil {
		return row.State, err
	}
	finalAbs := filepath.Join(dir, sha+ext)
	createdFinal := false
	if existingBytes, rerr := os.ReadFile(finalAbs); rerr == nil {
		es := sha256.Sum256(existingBytes)
		if hex.EncodeToString(es[:]) != sha {
			return row.State, errStorageConflict
		}
	} else if errors.Is(rerr, os.ErrNotExist) {
		if err := copyFileAtomic(abs, finalAbs); err != nil {
			return row.State, err
		}
		createdFinal = true
	} else {
		return row.State, rerr
	}
	storageRef := assetStorageRef(row.OwnerID, row.CharacterID, payload.Purpose, sha, ext)
	versionID := ""
	finalState := "completed"
	removeFinalAfterTx := false
	err = v.genWriteTx(func(tx *v2store.WriteTx) error {
		removeFinalAfterTx = false
		cur, err := v.store.GetGenerationForUpdateTx(tx, taskID)
		if err != nil {
			return err
		}
		if cur.State != fromState {
			return v2store.ErrGenerationConflict
		}
		if leaseID != "" && (!cur.LeaseID.Valid || cur.LeaseID.String != leaseID) {
			return v2store.ErrLeaseConflict
		}
		if !cur.OutputSha256.Valid || cur.OutputSha256.String != sha {
			return v2store.ErrGenerationConflict
		}
		// Deletion invalidates paid results even after the character is restored.
		character, err := v.store.GetCharacter(tx, cur.OwnerID, cur.CharacterID)
		if err != nil {
			return err
		}
		if character.DeletedMs.Valid || character.PurgedMs.Valid || character.LifecycleEpoch != cur.CharacterLifecycleEpoch {
			finalState = "failed_consumed"
			if _, err := tx.Tx().Exec(`UPDATE generations SET state='failed_consumed',reason='character_lifecycle_changed',
				revision=revision+1,updated_ms=?,lease_id=NULL,lease_worker=NULL,lease_expires_ms=NULL
					WHERE task_id=? AND state=?`, now, taskID, fromState); err != nil {
				return err
			}
			if createdFinal {
				refs, cerr := v.store.CountAssetFileReferencesTx(tx, storageRef, "")
				if cerr != nil {
					return cerr
				}
				if refs == 0 {
					removeFinalAfterTx = true
				}
			}
			return nil
		}
		// Reuse a current version with the same bytes and purpose.
		if existing, err := v.store.FindCurrentAssetByContentTx(tx, cur.OwnerID, cur.CharacterID, cur.AlbumID, payload.Purpose, sha); err == nil && existing != nil {
			versionID = existing.VersionID
		} else if err != nil && !errors.Is(err, v2store.ErrNotFound) {
			return err
		} else {
			versionID = v2store.NewID("v")
			photoID := v2store.NewID("p")
			visualSummary := buildGeneratedVisualSummary(payload)
			tags := extractGeneratedTags(payload, visualSummary)
			asset := v2store.AssetRow{
				VersionID: versionID, OwnerID: cur.OwnerID, CharacterID: cur.CharacterID,
				AlbumID: sql.NullString{String: cur.AlbumID, Valid: true}, PhotoID: photoID,
				Sha256: sha, StorageRef: sql.NullString{String: storageRef, Valid: true},
				MediaType: "image", Purpose: payload.Purpose,
				View:          sql.NullString{String: payload.Must.View, Valid: payload.Must.View != ""},
				Room:          sql.NullString{String: payload.Must.Room, Valid: payload.Must.Room != ""},
				TimeSlot:      sql.NullString{String: payload.Must.TimeSlot, Valid: payload.Must.TimeSlot != ""},
				SceneTag:      sql.NullString{String: payload.Must.SceneTag, Valid: payload.Must.SceneTag != ""},
				OutfitID:      sql.NullString{String: payload.Must.OutfitID, Valid: payload.Must.OutfitID != ""},
				CameraID:      sql.NullString{String: payload.Must.CameraID, Valid: payload.Must.CameraID != ""},
				SourceRef:     "generation:" + cur.TaskID,
				VisualSummary: visualSummary,
				Availability:  "current", Revision: 1, Tags: tags, CreatedMs: now, UpdatedMs: now,
			}
			if err := v.store.InsertAsset(tx, asset); err != nil {
				return err
			}
		}
		ok, err := v.store.CompleteGenerationTx(tx, taskID, fromState, versionID, now)
		if err != nil {
			return err
		}
		if !ok {
			return v2store.ErrGenerationConflict
		}
		return nil
	})
	if err != nil {
		// The staged original stays recoverable; remove finalAbs only if this
		// call created it and no live DB asset references it.
		if createdFinal {
			v.cleanupUnreferencedAssetFile(storageRef, finalAbs)
		}
		return row.State, err
	}
	if removeFinalAfterTx {
		v.removeManagedAssetFile(storageRef, finalAbs)
	}
	v.cleanupGenerationStaging(taskID)
	_ = direct // late publication bypasses downloaded; the result is the same
	return finalState, nil
}

func copyFileAtomic(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".asset-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, dst); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// genRecoverStaged handles a downloaded task whose staged original is missing
// or corrupted: try the original remote job once; otherwise close uncertain.
func (v *V2Service) genRecoverStaged(row *v2store.GenerationRow, lease *genLease) (string, error) {
	now := v.nowMs()
	conflict := false
	if row.RemoteJobID.Valid && row.RemoteJobID.String != "" && row.ProviderRef.Valid {
		if ch := v.channelFor(row.ProviderRef.String); ch != nil {
			res := ch.Poll(context.Background(), row.ProviderRef.String, row.RemoteJobID.String, row.DispatchKey.String)
			if res.Kind == genPollConflict {
				conflict = true
			}
			if res.Kind == genPollSucceeded && len(res.Media) > 0 {
				ref, sha, reason, err := v.genStoreOutput(row.TaskID, lease.LeaseID, res.Media, res.MimeType)
				if err != nil {
					return "", err
				}
				if reason == "" && ref != "" && sha != "" {
					return "downloaded", nil
				}
			}
		}
	}
	if conflict && row.CheckDeadlineMs.Valid && now < row.CheckDeadlineMs.Int64 {
		// Conflicting evidence never substitutes a result. Keep the downloaded
		// task open until its persisted deadline, releasing this worker for a
		// later bounded retry.
		err := v.genWriteTx(func(tx *v2store.WriteTx) error {
			_, err := tx.Tx().Exec(
				`UPDATE generations SET lease_expires_ms = ?, updated_ms = ? WHERE task_id = ? AND state = 'downloaded'`,
				now+v.getGenConfig().LeaseTTLMs, now, row.TaskID)
			return err
		})
		return "downloaded", err
	}
	err := v.genFailLeased(row.TaskID, lease.LeaseID, []string{"downloaded"}, "failed_uncertain", "output_unrecoverable", now)
	if err != nil && !errors.Is(err, v2store.ErrLeaseConflict) {
		return "", err
	}
	return "failed_uncertain", nil
}

// --- processing loops ----------------------------------------------------------

// genProcessQueued claims one queued task and drives G01–G05 for it.
func (v *V2Service) genProcessQueued(ctx context.Context) (bool, error) {
	if v.isGenerationStopping() || ctx.Err() != nil {
		return false, nil
	}
	lease, err := v.genClaimNext()
	if err != nil || lease == nil {
		return false, err
	}
	now := v.nowMs()
	prep, reason, err := v.genPrepareSubmission(lease)
	if err != nil {
		return true, err
	}
	if reason != "" {
		if reason == "lease_conflict" {
			return true, nil
		}
		return true, v.genCancelQueued(lease.TaskID, reason)
	}
	if v.isGenerationStopping() || ctx.Err() != nil {
		return false, nil
	}
	permit, refuse, err := v.genAuthorizeDispatch(lease, prep)
	if err != nil {
		return true, err
	}
	if refuse != "" {
		if refuse == "lease_conflict" || refuse == "dispatch_conflict" {
			return true, nil
		}
		return true, v.genCancelQueued(lease.TaskID, refuse)
	}
	hooks := v.getGenHooks()
	if hooks.afterAuthorizeBeforeSubmit != nil {
		if err := hooks.afterAuthorizeBeforeSubmit(permit.TaskID); err != nil {
			// Simulated crash between permit commit and outbound call: leave the
			// row dispatched with an expired-free lease; recovery marks it
			// uncertain without resubmitting.
			return true, nil
		}
	}
	ch := v.channelFor(permit.ProviderRef)
	if ch == nil {
		return true, v.genFailLeased(permit.TaskID, permit.LeaseID, []string{"dispatched"}, "failed_uncertain", "channel_unavailable", now)
	}
	// Exactly one outbound submission for this dispatch permit is allowed.
	// First re-check local channel readiness: credentials removed after the
	// permit was written are an explicit "nothing was sent" fact (refundable,
	// never uncertain and never occupying quota).
	if !ch.Ready(permit.ProviderRef) {
		return true, v.genFailLeased(permit.TaskID, permit.LeaseID, []string{"dispatched"}, "failed_refundable", "channel_credentials_missing", now)
	}
	// G06: renew the lease and require positive proof that this worker still
	// owns a valid, unexpired lease on the dispatched row. Expired, conflicting
	// or unprovable ownership never submits; the already persisted permit is
	// left for recovery (uncertain) and is never reissued.
	if _, renewed, rerr := v.genRenewLease(permit.TaskID, permit.LeaseID, lease.Worker); rerr != nil || !renewed {
		if rerr == nil {
			// The permit is already on disk and can never be reissued. Nothing was
			// sent, so the task is closed as uncertain (not retried) unless another
			// owner now holds the row, in which case recovery handles it.
			if ferr := v.genFailLeased(permit.TaskID, permit.LeaseID, []string{"dispatched"}, "failed_uncertain", "lease_lost_before_submit", v.nowMs()); ferr != nil && !errors.Is(ferr, v2store.ErrLeaseConflict) {
				return true, ferr
			}
		}
		return true, nil
	}
	if holder, herr := v.store.GetGenerationByID(permit.TaskID); herr != nil || holder.State != "dispatched" ||
		!holder.LeaseID.Valid || holder.LeaseID.String != permit.LeaseID ||
		!holder.LeaseWorker.Valid || holder.LeaseWorker.String != lease.Worker ||
		!holder.LeaseExpiresMs.Valid || holder.LeaseExpiresMs.Int64 <= v.nowMs() ||
		!holder.DispatchKey.Valid || holder.DispatchKey.String != permit.DispatchKey {
		if herr == nil {
			if ferr := v.genFailLeased(permit.TaskID, permit.LeaseID, []string{"dispatched"}, "failed_uncertain", "lease_lost_before_submit", v.nowMs()); ferr != nil && !errors.Is(ferr, v2store.ErrLeaseConflict) {
				return true, ferr
			}
		}
		return true, nil
	}
	submitBase := v.genDrainCtx
	if submitBase == nil {
		submitBase = context.Background()
	}
	submitCtx, submitCancel := context.WithTimeout(submitBase, 60*time.Second)
	res := ch.Submit(submitCtx, permit.ProviderRef, generationSubmitRequest{
		TaskID: permit.TaskID, DispatchKey: permit.DispatchKey, Purpose: permit.Payload.Purpose,
		Prompt: permit.Prompt, Model: permit.Model, References: permit.References,
	})
	submitCancel()
	now = v.nowMs()
	switch res.Kind {
	case genResultSync:
		_, _, bad, err := v.genStoreOutput(permit.TaskID, permit.LeaseID, res.Media, res.MimeType)
		if err != nil {
			return true, err
		}
		if bad != "" {
			to := "failed_consumed"
			if bad == "lease_conflict" {
				return true, nil
			}
			return true, v.genFailLeased(permit.TaskID, permit.LeaseID, []string{"dispatched"}, to, "quality_rejected", now)
		}
		if hooks.afterStageBeforeRecord != nil {
			if err := hooks.afterStageBeforeRecord(permit.TaskID); err != nil {
				return true, nil
			}
		}
		err = v.genWriteTx(func(tx *v2store.WriteTx) error {
			if res.HasActualCost && res.EstimatedUnits > 0 {
				if _, uerr := v.store.UpdateGenerationEstimateTx(tx, permit.TaskID, permit.LeaseID, res.EstimatedUnits, now); uerr != nil {
					return uerr
				}
			}
			ok, err := v.store.MarkGenerationDownloadedTx(tx, permit.TaskID, permit.LeaseID, now)
			if err != nil {
				return err
			}
			if !ok {
				return v2store.ErrLeaseConflict
			}
			return nil
		})
		if err != nil {
			return true, err
		}
		_, err = v.genPublish(permit.TaskID, "downloaded", permit.LeaseID, false)
		return true, err
	case genResultAccepted:
		snap := genConsentSnapshot{}
		_ = json.Unmarshal([]byte(permit.SnapshotJSON), &snap)
		cfg := v.getGenConfig()
		deadline := now + cfg.PollMaxMs
		next := now + cfg.PollIntervalMs
		err := v.genWriteTx(func(tx *v2store.WriteTx) error {
			ok, err := v.store.MarkGenerationRemoteRunningTx(tx, permit.TaskID, permit.LeaseID, res.RemoteJobID, permit.SnapshotJSON, deadline, next, now)
			if err != nil {
				return err
			}
			if !ok {
				return v2store.ErrLeaseConflict
			}
			return nil
		})
		return true, err
	case genResultNotConsumed:
		return true, v.genFailLeased(permit.TaskID, permit.LeaseID, []string{"dispatched"}, "failed_refundable", "provider_not_consumed", now)
	case genResultConsumedFailure:
		return true, v.genFailLeased(permit.TaskID, permit.LeaseID, []string{"dispatched"}, "failed_consumed", "provider_consumed_failure", now)
	default:
		if res.Reason == "channel_credentials_missing" {
			// The adapter refused locally before sending anything.
			return true, v.genFailLeased(permit.TaskID, permit.LeaseID, []string{"dispatched"}, "failed_refundable", "channel_credentials_missing", now)
		}
		reason := res.Reason
		if reason == "" {
			reason = "submit_outcome_unknown"
		}
		return true, v.genFailLeased(permit.TaskID, permit.LeaseID, []string{"dispatched"}, "failed_uncertain", reason, now)
	}
}

// genProcessRemote polls one due remote_running task, always querying the
// persisted original job id.
func (v *V2Service) genProcessRemote(ctx context.Context) (bool, error) {
	if v.isGenerationStopping() || ctx.Err() != nil {
		return false, nil
	}
	now := v.nowMs()
	cfg := v.getGenConfig()
	leaseID := v2store.NewID("lease")
	tx, err := v.store.BeginWrite()
	if err != nil {
		return false, err
	}
	row, err := v.store.ClaimRemoteRunningTx(tx, leaseID, v.genWorkerID, now, now+cfg.LeaseTTLMs)
	if err != nil {
		tx.Rollback()
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if row == nil {
		return false, nil
	}
	fail := func(toState, reason string) error {
		return v.genFailLeased(row.TaskID, leaseID, []string{"remote_running"}, toState, reason, v.nowMs())
	}
	if !row.CheckDeadlineMs.Valid || v.nowMs() >= row.CheckDeadlineMs.Int64 {
		return true, fail("failed_uncertain", "check_deadline_exhausted")
	}
	if !row.ProviderRef.Valid || !row.RemoteJobID.Valid {
		return true, fail("failed_uncertain", "remote_reference_missing")
	}
	ch := v.channelFor(row.ProviderRef.String)
	if ch == nil {
		return true, fail("failed_uncertain", "channel_unavailable")
	}
	res := ch.Poll(ctx, row.ProviderRef.String, row.RemoteJobID.String, row.DispatchKey.String)
	now = v.nowMs()
	switch res.Kind {
	case genPollSucceeded:
		if len(res.Media) == 0 {
			return true, v.scheduleNextPoll(row, leaseID, now)
		}
		ref, sha, bad, err := v.genStoreOutput(row.TaskID, leaseID, res.Media, res.MimeType)
		if err != nil {
			return true, err
		}
		if bad != "" {
			if bad == "lease_conflict" {
				return true, nil
			}
			return true, fail("failed_consumed", "quality_rejected")
		}
		_ = ref
		_ = sha
		err = v.genWriteTx(func(tx *v2store.WriteTx) error {
			if res.HasActualCost && res.EstimatedUnits > 0 {
				if _, uerr := v.store.UpdateGenerationEstimateTx(tx, row.TaskID, leaseID, res.EstimatedUnits, now); uerr != nil {
					return uerr
				}
			}
			ok, err := v.store.MarkGenerationDownloadedTx(tx, row.TaskID, leaseID, now)
			if err != nil {
				return err
			}
			if !ok {
				return v2store.ErrLeaseConflict
			}
			return nil
		})
		if err != nil {
			return true, err
		}
		_, err = v.genPublish(row.TaskID, "downloaded", leaseID, false)
		return true, err
	case genPollConflict:
		// Conflicting evidence (another job id or key echoed) changes nothing:
		// no publication, closure, refund or overwrite of the original job
		// reference. Retry with bounded backoff until the persisted deadline.
		return true, v.scheduleNextPoll(row, leaseID, now)
	case genResultNotConsumed:
		return true, fail("failed_refundable", "provider_not_consumed")
	case genResultConsumedFailure:
		return true, fail("failed_consumed", "provider_consumed_failure")
	default:
		return true, v.scheduleNextPoll(row, leaseID, now)
	}
}

func (v *V2Service) scheduleNextPoll(row *v2store.GenerationRow, leaseID string, now int64) error {
	attempt := row.PollAttempts
	if attempt > 6 {
		attempt = 6
	}
	backoff := v.getGenConfig().PollIntervalMs << uint(attempt)
	if backoff <= 0 || backoff > 60*1000 {
		backoff = 60 * 1000
	}
	next := now + backoff
	if row.CheckDeadlineMs.Valid && next > row.CheckDeadlineMs.Int64 {
		next = row.CheckDeadlineMs.Int64
	}
	return v.genWriteTx(func(tx *v2store.WriteTx) error {
		ok, err := v.store.ScheduleNextPollTx(tx, row.TaskID, leaseID, next, now)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		return nil
	})
}

// genRecoverExpired handles restart/timeout recovery: a dispatched task with
// an expired lease resumes publication only from a validated local staging
// file; without persisted job id or complete output it becomes uncertain and
// is never resubmitted with a new key.
func (v *V2Service) genRecoverExpired() error {
	now := v.nowMs()
	rows, err := v.store.ListExpiredDispatched(now)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.OutputRef.Valid && row.OutputSha256.Valid {
			abs, perr := v.stagingAbsPath(row.OutputRef.String)
			valid := false
			if perr == nil {
				if data, rerr := os.ReadFile(abs); rerr == nil {
					sum := sha256.Sum256(data)
					if hex.EncodeToString(sum[:]) == row.OutputSha256.String {
						if _, verr := media.ValidateImageBytes(data, "", false); verr == nil {
							valid = true
						}
					}
				}
			}
			if valid {
				err := v.genWriteTx(func(tx *v2store.WriteTx) error {
					_, err := v.store.RecoverDispatchedDownloadedTx(tx, row.TaskID, now)
					return err
				})
				if err != nil {
					return err
				}
				continue
			}
			err := v.genWriteTx(func(tx *v2store.WriteTx) error {
				_, err := v.store.FailLeaseIndependentTx(tx, row.TaskID, "dispatched", "output_unrecoverable", now)
				return err
			})
			if err != nil {
				return err
			}
			continue
		}
		if err := v.genWriteTx(func(tx *v2store.WriteTx) error {
			_, err := v.store.FailLeaseIndependentTx(tx, row.TaskID, "dispatched", "interrupted_after_dispatch", now)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// genProcessDownloaded publishes one downloaded task, recovering its lease if
// the previous worker disappeared.
func (v *V2Service) genProcessDownloaded() (bool, error) {
	now := v.nowMs()
	leaseID := v2store.NewID("lease")
	tx, err := v.store.BeginWrite()
	if err != nil {
		return false, err
	}
	row, err := v.store.ReclaimDownloadedTx(tx, leaseID, v.genWorkerID, now, now+v.getGenConfig().LeaseTTLMs)
	if err != nil {
		tx.Rollback()
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	if row == nil {
		return false, nil
	}
	lease := &genLease{TaskID: row.TaskID, LeaseID: leaseID, Worker: v.genWorkerID}
	abs, perr := v.stagingAbsPath(row.OutputRef.String)
	okFile := false
	if perr == nil && row.OutputSha256.Valid {
		if data, rerr := os.ReadFile(abs); rerr == nil {
			sum := sha256.Sum256(data)
			okFile = hex.EncodeToString(sum[:]) == row.OutputSha256.String
		}
	}
	if !okFile {
		_, err := v.genRecoverStaged(row, lease)
		return true, err
	}
	_, err = v.genPublish(row.TaskID, "downloaded", leaseID, false)
	return true, err
}

// genReconcileUncertain accepts late evidence only for the original channel,
// remote job id and submission key. A succeeded job publishes directly
// failed_uncertain -> completed (bypassing downloaded); explicit failure
// evidence closes the uncertain task. Closed cases are never rewritten.
func (v *V2Service) genReconcileUncertain(ctx context.Context) (int, error) {
	return v.genReconcileUncertainMode(ctx, false)
}

// genReconcileUncertainAutomatic is the bounded automatic tick path: once the
// persisted check deadline has passed it performs no outbound poll, and before
// the deadline it honours the persisted bounded next-check time.
func (v *V2Service) genReconcileUncertainAutomatic(ctx context.Context) (int, error) {
	return v.genReconcileUncertainMode(ctx, true)
}

func (v *V2Service) genReconcileUncertainMode(ctx context.Context, automatic bool) (int, error) {
	now := v.nowMs()
	rows, err := v.store.ListLateUncertain(now - v.getGenConfig().LateWindowMs)
	if err != nil {
		return 0, err
	}
	changed := 0
	for i := range rows {
		row := rows[i]
		if !row.ProviderRef.Valid || !row.RemoteJobID.Valid || !row.DispatchKey.Valid {
			continue
		}
		// Automatic late checks stop at the persisted check deadline; a restart or a
		// fixed clock after the deadline never extends it or resumes polls. The
		// explicit verification path (manual/direct call) remains available for
		// already-returned or requested late evidence.
		if automatic && row.CheckDeadlineMs.Valid && now >= row.CheckDeadlineMs.Int64 {
			continue
		}
		if row.NextCheckMs.Valid && row.NextCheckMs.Int64 > now {
			continue
		}
		ch := v.channelFor(row.ProviderRef.String)
		if ch == nil {
			continue
		}
		res := ch.Poll(ctx, row.ProviderRef.String, row.RemoteJobID.String, row.DispatchKey.String)
		switch res.Kind {
		case genPollConflict:
			v.scheduleUncertainNextCheck(&row, now)
			continue
		case genPollSucceeded:
			if len(res.Media) == 0 {
				v.scheduleUncertainNextCheck(&row, now)
				continue
			}
			completed, err := v.genPublishLate(row, res)
			if err != nil {
				if errors.Is(err, v2store.ErrGenerationConflict) {
					continue
				}
				return changed, err
			}
			if completed {
				changed++
			}
		case genResultNotConsumed:
			ok, err := v.finalizeLate(row.TaskID, "failed_refundable", "late_provider_not_consumed", true)
			if err != nil {
				return changed, err
			}
			if ok {
				changed++
			}
		case genResultConsumedFailure:
			ok, err := v.finalizeLate(row.TaskID, "failed_consumed", "late_provider_consumed_failure", false)
			if err != nil {
				return changed, err
			}
			if ok {
				changed++
			}
		default:
			v.scheduleUncertainNextCheck(&row, now)
		}
	}
	return changed, nil
}

// scheduleUncertainNextCheck persists a bounded next-check time for an
// uncertain task without changing its state, quota, job reference or the
// persisted deadline.
func (v *V2Service) scheduleUncertainNextCheck(row *v2store.GenerationRow, now int64) {
	if !row.CheckDeadlineMs.Valid || now >= row.CheckDeadlineMs.Int64 {
		return
	}
	attempt := row.PollAttempts
	if attempt > 6 {
		attempt = 6
	}
	backoff := v.getGenConfig().PollIntervalMs << uint(attempt)
	if backoff <= 0 || backoff > 60*1000 {
		backoff = 60 * 1000
	}
	next := now + backoff
	if next > row.CheckDeadlineMs.Int64 {
		next = row.CheckDeadlineMs.Int64
	}
	if err := v.genWriteTx(func(tx *v2store.WriteTx) error {
		_, err := v.store.ScheduleUncertainCheckTx(tx, row.TaskID, next, now)
		return err
	}); err != nil {
		v.logGenerationEngineError(err)
	}
}

func (v *V2Service) finalizeLate(taskID, toState, reason string, releaseQuota bool) (bool, error) {
	now := v.nowMs()
	ok := false
	err := v.genWriteTx(func(tx *v2store.WriteTx) error {
		var rel sql.NullInt64
		if releaseQuota {
			rel = sql.NullInt64{Int64: now, Valid: true}
		}
		var err error
		ok, err = v.store.FinalizeLateFailureTx(tx, taskID, toState, reason, rel, now)
		return err
	})
	if err == nil && ok && isTerminalGenerationState(toState) {
		v.cleanupGenerationStaging(taskID)
	}
	return ok, err
}

// genPublishLate stores a late original delivered by the original job and
// directly completes the uncertain task, keeping the row (two facts stay two
// rows: the old uncertain task completed and any new task separate).
func (v *V2Service) genPublishLate(row v2store.GenerationRow, res generationPollResult) (bool, error) {
	// Stage without a lease: validate + write the original and persist ref/sha.
	info, err := media.ValidateImageBytes(res.Media, "", false)
	if err != nil {
		_, ferr := v.finalizeLate(row.TaskID, "failed_consumed", "late_quality_rejected", false)
		return false, ferr
	}
	ext, _, ok := formatExtension(info.Format)
	if !ok {
		return false, nil
	}
	dir, err := media.UnlinkedPath(v.dataDir, "v2", "generation-staging", row.TaskID)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	sum := sha256.Sum256(res.Media)
	sha := hex.EncodeToString(sum[:])
	filename := sha + ext
	finalPath := filepath.Join(dir, filename)
	if entries, rerr := os.ReadDir(dir); rerr == nil {
		for _, e := range entries {
			if !e.IsDir() && !strings.HasPrefix(e.Name(), ".") && e.Name() != filename {
				return false, errors.New("late artifact conflicts with previously staged original")
			}
		}
	}
	if _, rerr := os.Stat(finalPath); errors.Is(rerr, os.ErrNotExist) {
		tmp, terr := os.CreateTemp(dir, ".gen-*.tmp")
		if terr != nil {
			return false, terr
		}
		name := tmp.Name()
		if _, werr := tmp.Write(res.Media); werr != nil {
			tmp.Close()
			os.Remove(name)
			return false, werr
		}
		_ = tmp.Sync()
		tmp.Close()
		if rerr := os.Rename(name, finalPath); rerr != nil {
			os.Remove(name)
			return false, rerr
		}
	}
	relRef := "v2/generation-staging/" + row.TaskID + "/" + filename
	now := v.nowMs()
	if err := v.genWriteTx(func(tx *v2store.WriteTx) error {
		if res.HasActualCost && res.EstimatedUnits > 0 {
			if _, uerr := v.store.UpdateGenerationEstimateTx(tx, row.TaskID, "", res.EstimatedUnits, now); uerr != nil {
				return uerr
			}
		}
		_, err := tx.Tx().Exec(
			`UPDATE generations SET output_ref = ?, output_sha256 = ?, updated_ms = ?
			 WHERE task_id = ? AND state = 'failed_uncertain' AND output_version_id IS NULL`,
			relRef, sha, now, row.TaskID)
		return err
	}); err != nil {
		return false, err
	}
	completed, err := v.genPublish(row.TaskID, "failed_uncertain", "", true)
	if err != nil {
		if errors.Is(err, v2store.ErrGenerationConflict) {
			return false, nil
		}
		return false, err
	}
	return completed == "completed", nil
}

// runGenerationTick performs one bounded engine cycle: recovery, queued
// processing, due remote polls, publication recovery and late reconciliation.
// It is safe to call repeatedly and from tests deterministically.
// genRecoverLateLocal completes uncertain tasks that already hold a staged
// late original from an interrupted publication. Attachment, file bytes and
// digest are verified outside the write transaction; genPublish rechecks the
// row state inside the transaction and atomically registers/completes. Bad or
// concurrently closed candidates are skipped and never block other tasks.
// Each tick inspects at most one bounded keyset page and advances an
// instance-private cursor so stale rows at the front cannot pin the tail;
// reaching the end wraps to the beginning on the next tick.
func (v *V2Service) genRecoverLateLocal() error {
	v.genRecoverCursorMu.Lock()
	afterMs, afterTask := v.genRecoverCursorMs, v.genRecoverCursorTask
	v.genRecoverCursorMu.Unlock()

	rows, err := v.store.ListUncertainWithLocalOutputPage(afterMs, afterTask, genRecoverLocalBatchSize)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		if afterTask != "" {
			v.genRecoverCursorMu.Lock()
			if v.genRecoverCursorTask == afterTask && v.genRecoverCursorMs == afterMs {
				v.genRecoverCursorMs, v.genRecoverCursorTask = 0, ""
			}
			v.genRecoverCursorMu.Unlock()
		}
		return nil
	}
	for i := range rows {
		row := &rows[i]
		if row.State != "failed_uncertain" || !row.ProviderRef.Valid || !row.RemoteJobID.Valid || !row.DispatchKey.Valid ||
			strings.TrimSpace(row.ProviderRef.String) == "" || strings.TrimSpace(row.RemoteJobID.String) == "" ||
			strings.TrimSpace(row.DispatchKey.String) == "" || !row.OutputRef.Valid || !row.OutputSha256.Valid {
			continue
		}
		abs, err := v.stagingAbsPath(row.OutputRef.String)
		if err != nil {
			continue
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			continue
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != row.OutputSha256.String {
			continue
		}
		if _, err := media.ValidateImageBytes(data, "", false); err != nil {
			continue
		}
		if _, err := v.genPublish(row.TaskID, "failed_uncertain", "", true); err != nil {
			continue
		}
	}
	last := rows[len(rows)-1]
	v.genRecoverCursorMu.Lock()
	if len(rows) < genRecoverLocalBatchSize {
		v.genRecoverCursorMs, v.genRecoverCursorTask = 0, ""
	} else {
		v.genRecoverCursorMs, v.genRecoverCursorTask = last.UpdatedMs, last.TaskID
	}
	v.genRecoverCursorMu.Unlock()
	return nil
}

func (v *V2Service) runGenerationTick(ctx context.Context) error {
	if ctx.Err() != nil || v.isGenerationStopping() {
		return nil
	}
	now := v.nowMs()
	cfg := v.getGenConfig()
	hint, err := v.store.PeekGenerationWork(now, now-cfg.LateWindowMs)
	if err != nil {
		return err
	}
	if !hint.Any() {
		return nil
	}
	mayHaveDownloaded := hint.HasClaimableDownload
	if hint.HasDispatchedExpired {
		if err := v.genRecoverExpired(); err != nil {
			return err
		}
		mayHaveDownloaded = true
	}
	if ctx.Err() != nil || v.isGenerationStopping() {
		return nil
	}
	if hint.HasLateUncertain {
		if err := v.genRecoverLateLocal(); err != nil {
			return err
		}
	}
	if hint.HasClaimableQueued {
		for i := 0; i < 8; i++ {
			if ctx.Err() != nil || v.isGenerationStopping() {
				return nil
			}
			did, err := v.genProcessQueued(ctx)
			if err != nil {
				return err
			}
			if !did {
				break
			}
			mayHaveDownloaded = true
		}
	}
	if hint.HasDueRemote {
		for i := 0; i < 8; i++ {
			if ctx.Err() != nil || v.isGenerationStopping() {
				return nil
			}
			did, err := v.genProcessRemote(ctx)
			if err != nil {
				return err
			}
			if !did {
				break
			}
			mayHaveDownloaded = true
		}
	}
	if mayHaveDownloaded {
		for i := 0; i < 8; i++ {
			if ctx.Err() != nil || v.isGenerationStopping() {
				return nil
			}
			did, err := v.genProcessDownloaded()
			if err != nil {
				return err
			}
			if !did {
				break
			}
		}
	}
	if ctx.Err() != nil || v.isGenerationStopping() {
		return nil
	}
	if hint.HasLateUncertain {
		if _, err := v.genReconcileUncertainAutomatic(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (v *V2Service) isGenerationStopping() bool {
	select {
	case <-v.genStop:
		return true
	default:
		return false
	}
}

func (v *V2Service) wakeGeneration() {
	if v.genWake == nil {
		return
	}
	select {
	case v.genWake <- struct{}{}:
	default:
	}
}

func (v *V2Service) startGenerationEngine() {
	v.genLifecycleMu.Lock()
	if v.genStarted || v.genStopped {
		v.genLifecycleMu.Unlock()
		return
	}
	v.genStarted = true
	v.genLifecycleMu.Unlock()
	v.cleanupOrphanGenerationStaging()
	go v.generationLoop()
}

func (v *V2Service) stopGenerationEngine() {
	v.genLifecycleMu.Lock()
	if !v.genStopped {
		v.genStopped = true
		close(v.genStop)
		if v.genCancel != nil {
			v.genCancel()
		}
	}
	started := v.genStarted
	v.genLifecycleMu.Unlock()
	if !started {
		if v.genDrainCancel != nil {
			v.genDrainCancel()
		}
		return
	}

	drainMs := v.getGenConfig().ShutdownDrainMs
	if drainMs <= 0 {
		drainMs = (15 * time.Second).Milliseconds()
	}
	drainTimer := time.NewTimer(time.Duration(drainMs) * time.Millisecond)
	defer drainTimer.Stop()
	select {
	case <-v.genDone:
		if v.genDrainCancel != nil {
			v.genDrainCancel()
		}
		return
	case <-drainTimer.C:
		if v.genDrainCancel != nil {
			v.genDrainCancel()
		}
	}
	// Give the cancelled in-flight operation a brief window to unwind before
	// Stop() proceeds to close the store.
	unwindTimer := time.NewTimer(2 * time.Second)
	defer unwindTimer.Stop()
	select {
	case <-v.genDone:
	case <-unwindTimer.C:
		if v.logger != nil {
			v.logger.Warn("v2 generation engine did not exit within unwind grace period")
		}
	}
}

func (v *V2Service) generationLoop() {
	defer close(v.genDone)
	defer v.genLoopEnded.Store(true)
	defer func() {
		if r := recover(); r != nil {
			if v.logger != nil {
				v.logger.Error("v2 generation loop panic", "panic", r, "stack", string(debug.Stack()))
			}
		}
	}()
	tickMs := v.getGenConfig().TickMs
	if tickMs <= 0 {
		tickMs = 1000
	}
	ticker := time.NewTicker(time.Duration(tickMs) * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-v.genStop:
			return
		case <-ticker.C:
		case <-v.genWake:
		}
		if v.isGenerationStopping() {
			return
		}
		if v.genManual.Load() {
			continue
		}
		if v.ready != nil && !v.ready.Load() {
			continue
		}
		baseCtx := v.genCtx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		ctx, cancel := context.WithTimeout(baseCtx, 60*time.Second)
		v.runGenerationTickSafe(ctx)
		cancel()
	}
}

func (v *V2Service) runGenerationTickSafe(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			if v.logger != nil {
				v.logger.Error("v2 generation tick panic", "panic", r, "stack", string(debug.Stack()))
			}
		}
	}()
	if err := v.runGenerationTick(ctx); err != nil {
		v.logGenerationEngineError(err)
	}
}

func (v *V2Service) logGenerationEngineError(err error) {
	if err == nil {
		return
	}
	if errors.Is(err, context.Canceled) && v.isGenerationStopping() {
		return
	}
	if v.logger != nil {
		v.logger.Warn("v2 generation engine error", "error", err.Error())
	}
}
