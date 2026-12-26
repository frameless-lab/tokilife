// Package studio implements the Studio WebUI HTTP service (27 routes) with embedded frontend assets.
package studio

import (
	"fmt"
	"strings"

	"github.com/frameless-lab/tokilife/internal/config"
	"github.com/frameless-lab/tokilife/internal/imagegen"
)

const (
	legacyModelFlash = "doubao-seedream-5-0-flash-260915"
	modelFlagship    = "doubao-seedream-5-5-261028"
)

// StudioModel defines a trusted model binding in Studio.
type StudioModel struct {
	ID             string
	Label          string
	ETAMin         int
	ETAMax         int
	HasTransparent bool
	TransETAMin    int
	TransETAMax    int
	MaxRefs        int // 0 means driver owns the limit
}

// Validate checks transparent and reference count constraints.
func (m StudioModel) Validate(transparent bool, refCount int) error {
	if transparent && !m.HasTransparent {
		return fmt.Errorf("%s 不支持透明底，请更换模型。", m.Label)
	}
	if m.MaxRefs > 0 && refCount > m.MaxRefs {
		return fmt.Errorf("%s 最多支持 %d 张参考图（含画风锚）。", m.Label, m.MaxRefs)
	}
	return nil
}

// Timing returns ETA display metadata for standard or transparent generation.
func (m StudioModel) Timing(transparent bool) map[string]any {
	low, high := m.ETAMin, m.ETAMax
	if transparent && m.HasTransparent {
		low, high = m.TransETAMin, m.TransETAMax
	}
	return map[string]any{
		"eta_text":    fmt.Sprintf("预计 ~%d–%d 秒", low, high),
		"eta_min_sec": low,
		"eta_max_sec": high,
	}
}

// Public returns the public JSON representation of StudioModel.
func (m StudioModel) Public() map[string]any {
	etaTrans := "不支持透明底"
	if m.HasTransparent {
		etaTrans = m.Timing(true)["eta_text"].(string)
	}
	var maxRefs any = nil
	if m.MaxRefs > 0 {
		maxRefs = m.MaxRefs
	}
	return map[string]any{
		"id":                       m.ID,
		"label":                    m.Label,
		"supports_transparent":     m.HasTransparent,
		"supports_multi_reference": m.MaxRefs == 0 || m.MaxRefs > 1,
		"max_refs":                 maxRefs,
		"eta_standard":             m.Timing(false)["eta_text"],
		"eta_transparent":          etaTrans,
		"long_wait":                m.ETAMax >= 60,
		"long_wait_transparent":    m.HasTransparent && m.TransETAMax >= 60,
	}
}

// StudioChannel binds a provider, models, and stage presets.
type StudioChannel struct {
	ID           string
	Provider     string
	Label        string
	KeyEnv       string
	Models       []StudioModel
	StageModels  map[string]string
	TimeoutFloor int
}

// DefaultChannel is the default Volcano Ark Seedream binding.
var DefaultChannel = StudioChannel{
	ID:       config.SeedreamProvider,
	Provider: config.SeedreamProvider,
	Label:    "火山方舟",
	KeyEnv:   "ARK_API_KEY",
	Models: []StudioModel{
		{ID: modelFlagship, Label: "Seedream 5.5 旗舰", ETAMin: 20, ETAMax: 30, HasTransparent: true, TransETAMin: 60, TransETAMax: 90},
	},
	StageModels: map[string]string{
		"stage_1":  modelFlagship,
		"stage_2":  modelFlagship,
		"stage_3a": modelFlagship,
		"stage_3b": modelFlagship,
		"stage_4":  modelFlagship,
	},
	TimeoutFloor: 180,
}

// CheckRoute verifies provider/channel overrides match this trusted channel.
func (c StudioChannel) CheckRoute(provider, channel string) error {
	p := strings.TrimSpace(provider)
	ch := strings.TrimSpace(channel)
	if (p != "" && p != c.Provider) || (ch != "" && ch != c.ID) {
		return fmt.Errorf("此渠道未在 Studio 设置中启用，已停止提交，请检查任务来源。")
	}
	return nil
}

// Model resolves a model ID (empty or retired Flash IDs silently fall back to
// the primary built-in Seedream 5.5 flagship model).
func (c StudioChannel) Model(name string) (StudioModel, error) {
	n := strings.TrimSpace(name)
	if (n == "" || config.IsDeprecatedFlashModel(n)) && len(c.Models) > 0 {
		n = c.Models[0].ID
	}
	for _, m := range c.Models {
		if m.ID == n {
			return m, nil
		}
	}
	return StudioModel{}, fmt.Errorf("%s 未启用模型 %s，请检查任务来源。", c.Label, n)
}

// Public returns the public channel descriptor used by /api/studio/bootstrap and /api/presets.
func (c StudioChannel) Public() map[string]any {
	models := make([]map[string]any, 0, len(c.Models))
	for _, m := range c.Models {
		models = append(models, m.Public())
	}
	return map[string]any{
		"channel":          map[string]string{"id": c.ID, "provider": c.Provider, "label": c.Label},
		"default_provider": c.Provider,
		"providers":        []string{c.Provider},
		"models":           models,
	}
}

// TrafficLightRules matches tools/studio_webui/presets.py.
var TrafficLightRules = map[string][]string{
	"green": {
		"按配方提示准备参考图。正脸与全身配方可自动加入公开画风锚；生活照依次使用透明立绘和 2D 空镜。",
		"批量生成日常生活照时，提交前请核对预估费用。",
	},
	"yellow": {
		"透明底的费用和耗时可能与普通出图不同。",
		"Blender 白模转空镜时，输入白模图宽高比须与输出尺寸（如 16:9）一致。",
	},
	"red": {
		"请先确认所选模型支持透明底和所需的参考图数量。",
		"严禁将带 UI 截屏、水印或重度模糊的图直接当作角色身份锚。",
	},
}

const selfiePrompt = "以图1严格锁定角色五官、发型、发饰与当前穿搭细节，以图2保持同一房间的装修风格、家具陈设、材质与室内光影氛围。竖屏前置镜头第一人称自拍视角，单臂自然伸向画面边缘之外，拍摄设备完全在画框外，画面中严禁出现手机或相机本体。角色贴近镜头呈半身近景构图，神态自然亲切看向镜头，背景自然带出同房间局部空间与柔和景深，保持2D细腻日系动漫质感，无第三人称远景监控感、无文字水印。"

const povPrompt = "以图1参考角色当前服饰的衣袖面料、花纹、配色与随身小配饰，若提供图3（全身立绘/穿搭参考）则严格锁定全身服饰（含下装裙裤、袜鞋与袖口材质）完全一致，严禁出现角色脸部或正面人像；以图2保持同一房间的装修风格、家具朝向、摆设与室内光影氛围。生成竖屏第一人称不露脸日常随手拍视角（POV），镜头方向严格顺应图2空镜的自然空间透视与家具朝向（例如站在茶几或窗边面向室内景深，手持热饮杯、零食或日常小物，画面下方或侧边自然露出角色同款衣袖与手部细节），绝不出现脚朝向沙发靠背或倒坐家具的透视穿帮。全程保持统一2D细腻日系动漫插画画风，禁止向写实摄影质感漂移，无人物露脸、无文字水印。"

// GetStages returns stage preset metadata bound to channel.StageModels.
func GetStages(ch StudioChannel) []map[string]any {
	rawStages := []map[string]any{
		{
			"id": "stage_1", "name": "阶段 1 · 洗正脸锚图", "short_name": "阶段1 正脸锚",
			"size": "1536x1536", "transparent": false, "shot_mode": "standard", "scene_tag": "portrait_anchor",
			"description":     "锁定角色五官、发色、瞳色与统一画风，产出正脸平视标准锚图。",
			"prompt_template": "以图1作为角色身份与面部特征参考，以图2作为2D赛璐璐平涂画风与线条参考。生成正面平视半身肖像锚图，自然睁眼，眉眼放松，嘴唇自然闭合，纯浅灰简洁背景，干净赛璐璐平涂阴影，无多余文字与水印。",
		},
		{
			"id": "stage_2", "name": "阶段 2 · 全身透明底", "short_name": "阶段2 全身透明底",
			"size": "1280x1920", "transparent": true, "shot_mode": "standard", "scene_tag": "fullbody_transparent",
			"description":     "使用 原生 RGBA 透明底产出全身立绘，方便后续任意换景与桌面伴侣复用。",
			"prompt_template": "以图1锁定角色正脸身份，以图2锁定赛璐璐平涂画风，以图3作为全身穿搭款式参考。生成正面站立全身立绘，头身比协调，四肢完整入画，透明背景（RGBA），边缘干净无白边毛刺，无地面投影，无文字水印。",
		},
		{
			"id": "stage_3a", "name": "阶段 3A · 白模转 2D 空镜", "short_name": "阶段3A 白模转空镜",
			"size": "1920x1080", "transparent": false, "shot_mode": "fixed_plate", "scene_tag": "desk",
			"description":     "将 Blender 3D 白模/色块机位图转为 2D 二次元无人空镜底板。",
			"prompt_template": "严格保持图1的3D白模透视、机位角度与家具布局不变，参考图2的2D赛璐璐配色与光影质感，将其重绘为精致的2D二次元动漫室内无人空镜，画面中不出现任何人物，午后柔和自然光。",
		},
		{
			"id": "stage_3b", "name": "阶段 3B · 第一人称自拍", "short_name": "阶段3B 第一人称自拍",
			"size": "1200x1600", "transparent": false, "shot_mode": "same_room_reangle", "scene_tag": "desk",
			"description":     "使用旗舰模型生成前置镜头第一人称自拍视角的竖屏近景，锁定同房间装修与时段光影。",
			"prompt_template": selfiePrompt,
		},
		{
			"id": "stage_4", "name": "阶段 4 · 第一人称随手拍", "short_name": "阶段4 第一人称随手拍",
			"size": "1200x1600", "transparent": false, "shot_mode": "same_room_reangle", "scene_tag": "sofa",
			"description":     "使用旗舰模型生成竖屏第一人称不露脸日常随手拍（POV），顺应空镜透视自然带出同款衣袖、穿搭与同房间生活细节。",
			"prompt_template": povPrompt,
		},
	}
	var out []map[string]any
	for _, st := range rawStages {
		id := st["id"].(string)
		if modelID, ok := ch.StageModels[id]; ok {
			st["model"] = modelID
			out = append(out, st)
		}
	}
	return out
}

type recipeSlot struct {
	ID       string
	Label    string
	Required bool
}

// StarterRecipes returns starter recipe definitions without instantiating drivers.
func StarterRecipes(ch StudioChannel) []map[string]any {
	byStage := make(map[string]map[string]any)
	for _, st := range GetStages(ch) {
		byStage[st["id"].(string)] = st
	}
	defs := []struct {
		id      string
		stageID string
		prompt  string
		slots   []recipeSlot
	}{
		{
			id: "face_anchor", stageID: "stage_1",
			prompt: "以图1锁定身份、五官、发色、瞳色与发饰。生成日系赛璐璐动漫半身正面特写锚图，清新通透光影，自然温柔浅笑，线条干净，柔和浅灰素底，无文字水印。",
			slots:  []recipeSlot{{ID: "identity", Label: "角色身份原图", Required: true}},
		},
		{
			id: "fullbody_transparent", stageID: "stage_2",
			prompt: "严格保持图1中的角色面部特征、发色发型、瞳色与发饰完全一致。生成该角色的完整全身正面站姿立绘：以所选服装参考图（图2）的穿搭款式与配色为准（未提供时搭配简洁常服），姿态自然放松，双手轻垂身侧，完整露出头部到脚部无裁切，纯透明背景（RGBA），边缘干净无白边，无地面投影与水印。",
			slots:  []recipeSlot{{ID: "face_anchor", Label: "已确认的正脸锚图", Required: true}, {ID: "outfit_ref", Label: "参考穿搭（可选）", Required: false}},
		},
		{
			id: "life_photo", stageID: "stage_3b",
			prompt: selfiePrompt,
			slots:  []recipeSlot{{ID: "fullbody_transparent", Label: "角色透明全身立绘", Required: true}, {ID: "scene_plate", Label: "同房间 2D 空镜", Required: true}},
		},
		{
			id: "life_photo_pro", stageID: "stage_4",
			prompt: povPrompt,
			slots: []recipeSlot{
				{ID: "draft_or_character", Label: "角色立绘或自拍（仅参考衣袖穿搭）", Required: true},
				{ID: "scene_or_constraint", Label: "同房间 2D 空镜", Required: true},
				{ID: "fullbody_outfit_ref", Label: "全身立绘 / 穿搭参考（可选，防下装漂移）", Required: false},
			},
		},
	}

	styleNoteFace := "图2只参考其线条、平涂和阴影；勿沿用图2的五官、发色、发型、瞳色、服装或发饰。"
	styleNoteFullbody := "画风参考图（图3，未选穿搭图时为图2）只参考其线条、平涂和阴影；勿沿用画风参考图的五官、发色、发型、瞳色、服装或发饰。"
	var out []map[string]any
	for _, d := range defs {
		st, ok := byStage[d.stageID]
		if !ok {
			continue
		}
		hasStyle := d.id == "face_anchor" || d.id == "fullbody_transparent"
		promptTpl := d.prompt
		if d.id == "face_anchor" {
			promptTpl = d.prompt + styleNoteFace
		} else if d.id == "fullbody_transparent" {
			promptTpl = d.prompt + styleNoteFullbody
		}
		slots := make([]map[string]any, 0, len(d.slots))
		for idx, sl := range d.slots {
			slots = append(slots, map[string]any{
				"position": idx + 1,
				"id":       sl.ID,
				"label":    sl.Label,
				"required": sl.Required,
			})
		}
		out = append(out, map[string]any{
			"id":                          d.id,
			"stage_id":                    d.stageID,
			"name":                        st["short_name"],
			"provider":                    ch.Provider,
			"channel":                     ch.ID,
			"model":                       st["model"],
			"size":                        st["size"],
			"transparent":                 st["transparent"],
			"shot_mode":                   st["shot_mode"],
			"scene_tag":                   st["scene_tag"],
			"prompt_template":             promptTpl,
			"prompt_without_style_anchor": d.prompt,
			"use_builtin_style_anchor":    hasStyle,
			"reference_slots":             slots,
		})
	}
	return out
}

// GetStarterPresets enriches StarterRecipes with live pricing and ETA metadata.
func GetStarterPresets(ch StudioChannel, provCfg *imagegen.ProvidersConfigFile) []map[string]any {
	recipes := StarterRecipes(ch)
	for _, r := range recipes {
		modelID := r["model"].(string)
		size := r["size"].(string)
		transparent := r["transparent"].(bool)
		spec, err := ch.Model(modelID)
		if err != nil {
			continue
		}
		refs := 0
		for _, sl := range r["reference_slots"].([]map[string]any) {
			if sl["required"].(bool) {
				refs++
			}
		}
		if r["use_builtin_style_anchor"].(bool) {
			refs++
		}
		if driver, err := imagegen.CreateProvider(ch.Provider, provCfg, spec.ID); err == nil {
			if est, err := driver.EstimateCost(1, size, transparent, refs); err == nil {
				r["unit_price_cny"] = est.UnitPriceCNY
				r["unit_price_usd"] = est.UnitPriceUSD
				r["currency"] = est.Currency
			}
		}
		for k, v := range spec.Timing(transparent) {
			r[k] = v
		}
	}
	return recipes
}
