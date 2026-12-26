package studio

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/frameless-lab/tokilife"
	"github.com/frameless-lab/tokilife/internal/imagegen"
	"github.com/frameless-lab/tokilife/internal/media"
	"github.com/frameless-lab/tokilife/internal/studio/webui"
)

// Both the confirmation dialog and the worker use this exact, ordered plan.
type plannedShot struct {
	ID, Output, Action, Model, Size, Prompt, Preset, Scene, ShotMode, TimeSlot string
	Transparent                                                                bool
	Refs                                                                       []string
	Sources                                                                    []string
	Fingerprint, BatchID, Target, OriginalHash                                 string
}

func textField(row map[string]any, names ...string) string {
	for _, name := range names {
		if v, ok := row[name].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (s *StudioServer) starter(q *jobRequest) error {
	if q.PresetID == "" {
		return nil
	}
	for _, p := range StarterRecipes(s.channel) {
		if p["id"] != q.PresetID {
			continue
		}
		slots := p["reference_slots"].([]map[string]any)
		required := 0
		for _, slot := range slots {
			if slot["required"] == true {
				required++
			}
		}
		n := len(q.RefImages)
		if n < required || n > len(slots) {
			return fmt.Errorf("请按「%s」的参考图槽位上传图片", p["name"])
		}
		q.Model = firstNonEmpty(q.Model, textField(p, "model"))
		q.Size = firstNonEmpty(q.Size, textField(p, "size"))
		plain := textField(p, "prompt_without_style_anchor")
		q.Prompt = firstNonEmpty(strings.TrimSpace(q.Prompt), plain)
		note := strings.TrimPrefix(textField(p, "prompt_template"), plain)
		if note != "" {
			q.Prompt = strings.TrimSpace(strings.ReplaceAll(q.Prompt, note, ""))
		}
		if q.PresetID == "fullbody_transparent" && n == 2 && !strings.Contains(q.Prompt, "图2") {
			q.Prompt += "\n以图2作为全身常服穿搭款式参考。"
		}
		if p["use_builtin_style_anchor"] == true && (q.UseBuiltinStyleAnchor == nil || *q.UseBuiltinStyleAnchor) {
			q.RefImages = append(q.RefImages, "builtin_style:anchor")
			styleIdx := n + 1
			q.Prompt += fmt.Sprintf("\n图%d只参考其线条、平涂和阴影；勿沿用图%d的五官、发色、发型、瞳色、服装或发饰。", styleIdx, styleIdx)
		}
		return nil
	}
	return fmt.Errorf("未知的新手配方，请刷新页面")
}

// Keep immutable, content-addressed copies for reruns even if library files move.
func (s *StudioServer) reference(root, src string, save bool) (string, error) {
	var raw []byte
	var err error
	ext := ".png"
	switch {
	case src == "builtin_style:anchor":
		raw = tokilife.StyleAnchorPNG
	case strings.HasPrefix(src, "builtin_scene:"):
		for _, sc := range builtinSceneLabels {
			if src == "builtin_scene:"+sc.ID {
				raw, err = webui.BuiltinScenesFS.ReadFile("builtin_scenes/" + sc.ID + ".png")
				break
			}
		}
	case strings.HasPrefix(src, "builtin_outfit:"):
		ext = ".webp"
		raw, err = readBuiltinOutfit(strings.TrimPrefix(src, "builtin_outfit:"))
	default:
		if !filepath.IsAbs(src) {
			src = filepath.Join(root, src)
		}
		path, ok := s.resolveAllowedFile(src, root)
		ext = strings.ToLower(filepath.Ext(path))
		if _, supported := media.SupportedImageTypes[ext]; !ok || !supported || !isRegularFile(path) {
			return "", fmt.Errorf("参考图不存在或不在素材库内：%s", filepath.Base(src))
		}
		raw, err = os.ReadFile(path)
	}
	if err != nil || len(raw) == 0 {
		return "", fmt.Errorf("无法读取参考图，请重新选择")
	}
	if _, err = media.ValidateImageBytes(raw, "", false); err != nil {
		return "", fmt.Errorf("参考图格式无效：%w", err)
	}
	filename := fmt.Sprintf("%x%s", sha256.Sum256(raw), ext)
	dest, err := media.UnlinkedPath(root, "_refs", filename)
	if err != nil {
		return "", err
	}
	if save && !strings.EqualFold(filepath.Clean(src), dest) {
		if err = media.WriteBytesAtomic(dest, raw); err != nil {
			return "", err
		}
	}
	return "_refs/" + filename, nil
}

func (s *StudioServer) planInputs(q jobRequest) ([]jobRequest, error) {
	if err := s.channel.CheckRoute(q.Provider, q.Channel); err != nil {
		return nil, err
	}
	switch q.Mode {
	case "single", "", "rerun":
		return []jobRequest{q}, nil
	case "batch":
	default:
		return nil, fmt.Errorf("不支持的任务模式")
	}
	if len(q.BatchShots) == 0 {
		return nil, fmt.Errorf("批次中没有镜头")
	}
	var inputs []jobRequest
	for i, row := range q.BatchShots {
		entry := jobRequest{Model: q.Model, Size: q.Size, Transparent: q.Transparent}
		raw, err := json.Marshal(row)
		if err != nil || json.Unmarshal(raw, &entry) != nil {
			return nil, fmt.Errorf("第 %d 个镜头参数格式不正确", i+1)
		}
		if entry.RefImages == nil && row["refs"] != nil {
			b, _ := json.Marshal(row["refs"])
			if json.Unmarshal(b, &entry.RefImages) != nil {
				return nil, fmt.Errorf("参考图必须是有序列表")
			}
		}
		entry.ShotID = firstNonEmpty(textField(row, "shot_id", "task_id", "id"), fmt.Sprintf("shot_%02d", i+1))
		entry.RerunOutput = textField(row, "target_filename", "output_path", "filename")
		inputs = append(inputs, entry)
	}
	return inputs, nil
}

var versionSuffix = regexp.MustCompile("_v[0-9]+$")

func localOutput(root, rel string) (string, error) {
	if !filepath.IsLocal(rel) || strings.Contains(rel, ":") || strings.EqualFold(filepath.Base(rel), "contact_sheet.png") {
		return "", fmt.Errorf("无效的输出文件名")
	}
	if _, ok := media.SupportedImageTypes[strings.ToLower(filepath.Ext(rel))]; !ok {
		return "", fmt.Errorf("输出必须是图片文件")
	}
	return media.UnlinkedPath(root, strings.Split(filepath.ToSlash(filepath.Clean(rel)), "/")...)
}

func (s *StudioServer) plan(q jobRequest) ([]plannedShot, map[string]any, error) {
	if q.Mode == "" {
		q.Mode = "single"
	}
	inputs, err := s.planInputs(q)
	if err != nil {
		return nil, nil, err
	}
	root := s.workPath(q.WorkDir)
	rows, err := readBatchRecords(root)
	if err != nil {
		return nil, nil, fmt.Errorf("无法读取画廊记录：%w", err)
	}
	ids := map[string]map[string]any{}
	used := map[string]int{}
	for _, row := range rows {
		ids[strings.ToLower(textField(row, "shot_id", "task_id"))] = row
		used[strings.ToLower(filepath.ToSlash(textField(row, "output_rel_path", "output_path")))]++
	}
	taken := func(id, rel string) bool {
		_, e := os.Lstat(filepath.Join(root, rel))
		return ids[strings.ToLower(id)] != nil || used[strings.ToLower(rel)] > 0 || e == nil
	}
	ch := s.effectiveChannel()
	var shots []plannedShot
	var details []map[string]any
	var warnings []string
	seenID, seenPath := map[string]bool{}, map[string]bool{}
	count, low, high := 0, 0, 0
	var totalUnits int64
	var cny, usd float64
	var last imagegen.CostEstimate
	for _, in := range inputs {
		if err = ch.CheckRoute(in.Provider, in.Channel); err != nil {
			return nil, nil, err
		}
		if err = s.starter(&in); err != nil {
			return nil, nil, err
		}
		id := strings.TrimSpace(in.ShotID)
		if id == "" {
			id = nextStandardShotID(root)
		}
		if filepath.Base(id) != id || !filepath.IsLocal(id) || strings.ContainsAny(id, "/\\:") || id == "." {
			return nil, nil, fmt.Errorf("无效的镜头编号")
		}
		prev := ids[strings.ToLower(id)]
		rel := id + ".png"
		if q.Mode == "rerun" {
			rel = firstNonEmpty(textField(prev, "output_rel_path", "output_path"), in.RerunOutput, rel)
			if in.RerunOutput != "" && filepath.Clean(in.RerunOutput) != filepath.Clean(rel) || prev == nil && (filepath.Base(rel) != rel || strings.TrimSuffix(rel, filepath.Ext(rel)) != id) {
				return nil, nil, fmt.Errorf("选中的图片与镜头记录不一致，请刷新画廊")
			}
			if err = s.channel.CheckRoute(textField(prev, "provider"), textField(prev, "channel")); err != nil {
				return nil, nil, err
			}
			in.Model = firstNonEmpty(in.Model, textField(prev, "model"))
			in.PresetID = textField(prev, "preset_id")
			if in.RefImages == nil && prev["ref_rel_paths"] != nil {
				b, _ := json.Marshal(prev["ref_rel_paths"])
				if json.Unmarshal(b, &in.RefImages) != nil {
					return nil, nil, fmt.Errorf("无法恢复参考图")
				}
			}
		} else if q.Mode == "batch" && in.RerunOutput != "" {
			rel = in.RerunOutput
		}
		rel = filepath.ToSlash(filepath.Clean(rel))
		output, e := localOutput(root, rel)
		if e != nil {
			return nil, nil, e
		}
		if seenID[strings.ToLower(id)] || seenPath[strings.ToLower(rel)] {
			return nil, nil, fmt.Errorf("重复的镜头编号或输出文件：%s", id)
		}
		seenID[strings.ToLower(id)], seenPath[strings.ToLower(rel)] = true, true
		spec, e := ch.Model(in.Model)
		if e != nil {
			return nil, nil, e
		}
		shot := plannedShot{ID: id, Output: rel, Action: "generate", Model: spec.ID, Size: firstNonEmpty(in.Size, "1920x1080"), Transparent: in.Transparent, Prompt: strings.TrimSpace(in.Prompt), Preset: in.PresetID, Scene: firstNonEmpty(in.SceneTag, "default"), ShotMode: strings.TrimSpace(firstNonEmpty(in.ShotMode, "standard")), TimeSlot: strings.TrimSpace(in.TimeSlot), Sources: in.RefImages, Refs: []string{}}
		switch shot.ShotMode {
		case "standard", "fixed_plate", "same_room_reangle":
		default:
			return nil, nil, fmt.Errorf("不支持的构图模式（shot_mode）：%s，仅支持 standard、fixed_plate、same_room_reangle", shot.ShotMode)
		}
		if imagegen.ParseSizePixels(shot.Size) <= 0 {
			return nil, nil, fmt.Errorf("无效的分辨率格式：%s（示例：1920x1080、1280x1920 或 1K/2K/4K）", shot.Size)
		}
		if shot.Prompt == "" && (q.Mode == "batch" || q.Mode == "rerun") {
			return nil, nil, fmt.Errorf("镜头 %s 的提示词不能为空", id)
		}
		constraint := map[string]string{
			"fixed_plate":       "Camera constraint (fixed_plate): keep the exact original camera angle, framing, and background plate structure unchanged.",
			"same_room_reangle": "Camera constraint (same_room_reangle): keep the same room layout and furniture logic, while allowing a closer framing or new camera angle.",
		}[shot.ShotMode]
		if constraint != "" && !strings.Contains(shot.Prompt, constraint) {
			shot.Prompt += " " + constraint
		}
		for _, src := range in.RefImages {
			ref, e := s.reference(root, src, false)
			if e != nil {
				return nil, nil, e
			}
			shot.Refs = append(shot.Refs, ref)
		}
		n := max(len(shot.Refs), in.RefCount)
		if e = spec.Validate(shot.Transparent, n); e != nil {
			return nil, nil, e
		}
		driver, e := imagegen.CreateProvider(s.channel.Provider, s.providerCfg, spec.ID)
		if e != nil {
			return nil, nil, e
		}
		price, e := driver.EstimateCost(1, shot.Size, shot.Transparent, n)
		if e != nil {
			return nil, nil, e
		}
		shot.Fingerprint = stableDigest([]any{s.channel.ID, shot.Model, shot.Size, shot.Transparent, shot.Prompt, shot.Refs, shot.ShotMode})
		if q.Mode == "batch" {
			shot.BatchID, shot.Target = id, rel
			if !q.Force {
				for _, r := range rows {
					if textField(r, "batch_shot_id") == id && textField(r, "batch_target_path") == rel && textField(r, "generation_fingerprint") == shot.Fingerprint && textField(r, "generation_sha256") != "" {
						path, err := localOutput(root, textField(r, "output_rel_path"))
						if err != nil {
							continue
						}
						val := imagegen.ValidateImageFile(path)
						if val.Valid && val.SHA256 == textField(r, "generation_sha256") {
							shot.Action, shot.ID, shot.Output = "skip", textField(r, "shot_id"), textField(r, "output_rel_path")
							break
						}
					}
				}
			}
		}
		if q.Mode == "rerun" {
			if !isRegularFile(output) {
				return nil, nil, fmt.Errorf("未找到原图，请刷新画廊")
			}
			if !q.AsNewVersion {
				if used[strings.ToLower(rel)] > 1 {
					return nil, nil, fmt.Errorf("多个镜头共用此文件，请另存新版本")
				}
				shot.Action = "rerun"
				shot.OriginalHash = imagegen.ValidateImageFile(output).SHA256
			}
		}
		if shot.Action == "generate" && taken(id, rel) {
			ext := filepath.Ext(rel)
			start := 0
			if q.Mode == "single" && shotNumRe.MatchString(rel) {
				fmt.Sscanf(nextStandardShotID(root), "shot_%d", &start)
			}
			for i := 2; ; i++ {
				suffix := fmt.Sprintf("_v%d", i)
				shot.ID = versionSuffix.ReplaceAllString(id, "") + suffix
				shot.Output = versionSuffix.ReplaceAllString(strings.TrimSuffix(rel, ext), "") + suffix + ext
				if q.Mode == "single" && shotNumRe.MatchString(rel) {
					shot.ID = fmt.Sprintf("shot_%02d", start+i-2)
					shot.Output = shot.ID + ".png"
				}
				if i > 10000 {
					return nil, nil, fmt.Errorf("无法分配新文件名，请检查工作目录")
				}
				if !taken(shot.ID, shot.Output) {
					break
				}
			}
			shot.Action = "new_version"
		}
		ids[strings.ToLower(shot.ID)] = map[string]any{}
		used[strings.ToLower(shot.Output)]++
		row := map[string]any{"shot_id": shot.ID, "action": shot.Action, "output_rel_path": shot.Output, "model": shot.Model, "ref_count": n, "total_cny": 0, "total_units": int64(0), "total_usd": 0}
		if shot.Action == "skip" {
			row["reason"] = "已有相同参数的完整成品"
		} else {
			count++
			totalUnits += price.TotalUnits
			cny += price.TotalCNY
			usd += price.TotalUSD
			row["total_cny"], row["total_units"], row["total_usd"] = price.TotalCNY, price.TotalUnits, price.TotalUSD
			timing := spec.Timing(shot.Transparent)
			low += timing["eta_min_sec"].(int)
			high += timing["eta_max_sec"].(int)
			warnings = append(warnings, price.Warnings...)
		}
		last = price
		shots = append(shots, shot)
		details = append(details, row)
	}
	totalCNY := math.Round(cny*1e4) / 1e4
	if totalUnits > 0 {
		totalCNY = float64(totalUnits) / float64(imagegen.SeedreamUnitsPerCNY)
	}
	est := map[string]any{"ok": true, "mode": q.Mode, "count": count, "skipped": len(shots) - count, "breakdown": details,
		"total_cny": totalCNY, "total_units": totalUnits, "total_usd": math.Round(usd*1e4) / 1e4, "currency": last.Currency, "warnings": warnings,
		"eta_min_sec": low, "eta_max_sec": high, "eta_text": formatETAText(low, high)}
	if len(shots) == 1 {
		est["unit_price_cny"], est["unit_price_units"], est["unit_price_usd"] = last.UnitPriceCNY, last.UnitPriceUnits, last.UnitPriceUSD
	}
	est["plan_id"] = stableDigest([]any{root, q.Mode, q.DryRun, shots, details})
	return shots, est, nil
}

func formatETAText(low, high int) string {
	if high < 60 {
		return fmt.Sprintf("预计 ~%d–%d 秒", low, high)
	}
	fmtMin := func(sec int) string {
		mins := (sec + 30) / 60
		if mins < 1 {
			mins = 1
		}
		if mins >= 60 {
			h := mins / 60
			m := mins % 60
			if m == 0 {
				return fmt.Sprintf("%d 小时", h)
			}
			return fmt.Sprintf("%d 小时 %d 分钟", h, m)
		}
		return fmt.Sprintf("%d", mins)
	}
	lowMin := (low + 30) / 60
	highMin := (high + 30) / 60
	if lowMin < 1 {
		lowMin = 1
	}
	if highMin < lowMin {
		highMin = lowMin
	}
	if highMin < 60 {
		if lowMin == highMin {
			return fmt.Sprintf("预计 ~%d 分钟", lowMin)
		}
		return fmt.Sprintf("预计 ~%d–%d 分钟", lowMin, highMin)
	}
	if lowMin == highMin {
		return fmt.Sprintf("预计 ~%s", fmtMin(high))
	}
	if lowMin < 60 {
		return fmt.Sprintf("预计 ~%d 分钟–%s", lowMin, fmtMin(high))
	}
	return fmt.Sprintf("预计 ~%s–%s", fmtMin(low), fmtMin(high))
}

func (shot plannedShot) destinationUnchanged(dest string) bool {
	if shot.Action == "rerun" {
		return shot.OriginalHash != "" && imagegen.ValidateImageFile(dest).SHA256 == shot.OriginalHash
	}
	_, err := os.Lstat(dest)
	return os.IsNotExist(err)
}

func (shot plannedShot) publish(root, tmp, dest string, ch StudioChannel) (map[string]any, error) {
	val := imagegen.ValidateImageFile(tmp)
	if !val.Valid {
		return nil, fmt.Errorf("返回的图片无效，原图已保留")
	}
	path, err := localOutput(root, shot.Output)
	if err != nil || dest != path || !shot.destinationUnchanged(dest) {
		return nil, fmt.Errorf("目标文件已变化，已保留候选图 %s", filepath.Base(tmp))
	}
	if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	if shot.Action == "rerun" {
		err = os.Rename(tmp, path)
	} else {
		// Do not replace a file created by another writer during generation.
		err = os.Link(tmp, path)
		if err == nil {
			_ = os.Remove(tmp)
		}
	}
	if err != nil {
		return nil, err
	}
	rec := map[string]any{
		"shot_id": shot.ID, "shot_mode": shot.ShotMode, "scene_tag": shot.Scene, "prompt": shot.Prompt,
		"output_rel_path": shot.Output, "model": shot.Model, "size": shot.Size, "transparent": shot.Transparent,
		"provider": ch.Provider, "channel": ch.ID, "ref_rel_paths": shot.Refs, "preset_id": shot.Preset,
		"generation_fingerprint": shot.Fingerprint, "generation_sha256": val.SHA256,
		"batch_shot_id": shot.BatchID, "batch_target_path": shot.Target,
	}
	if shot.TimeSlot != "" {
		rec["time_slot"] = shot.TimeSlot
	}
	return rebuildArchiveGo(root, []map[string]any{rec}, false)
}
