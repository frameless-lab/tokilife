---
name: virtual-life-pack-builder
description: >
  下游防撞景居家分镜与素材包工厂：读取上游 character_manifest.json 与穿搭立绘，
  按防撞景矩阵生成覆盖 5 类空间与多景别的 shotlist.json，通过 tools/studio_gen.py 生图或导出人工清单，
  并输出含 scene_tag 与内心 OS 图文反差槽位的 events.json 草案及接入 tools/scan_assets.py 完成入库。
---

# Virtual Life Pack Builder（下游防撞景生活素材包工厂）

负责将上游角色卡转化为可直接挂载到 `core.LifeEngine` 的虚拟生活素材包（`<assets_dir>/<room>/<time_slot>/<outfit>/<file>` + `manifest.json` + `events.json`）。

## 强制前置输入

执行本 Skill 前，必须读取并绑定以下上游产物：
1. 上游 `character_manifest.json`（含 `identity_front`、`outfits` 与 `immutable_traits`）。
2. 对应时段的全身穿搭立绘（如白天通勤/休闲、深夜 `home_lounge` 睡衣）。
3. 阶段 3A 验收通过的 2D 空镜。若只有 Blender 白模，先用 5.5 精绘成空镜母版。生图参考顺序为透明立绘、2D 空镜，角色清单的正脸仅供人工核对。按[阶段 3A–4 模板](../character-card-builder/references/seedream-stage-prompts.md)执行。

> **红线**：严禁在生活照提示词中自由篡改人物固定特征（发色、瞳色、发型分缝、人物自身左右的发饰/耳饰/印记）。

## 防撞景矩阵（Anti-Repetition Scene Matrix）

生成 `shotlist.json` 时，必须强制覆盖以下 **至少 5 个独立 `scene_tag` 空间**，彻底避免连续多个时段发送同构图：

| `scene_tag` | 空间与典型机位 | 推荐时段 | 配额约束 |
| --- | --- | --- | --- |
| `bed` | 卧室床边、枕边、台灯、洗漱台镜前 | `late_night` / `day` | >= 15% |
| `desk` | 书桌、电脑位、工作台、手账/键盘视角 | `day` / `evening` | >= 20% |
| `kitchen` | 厨房料理台、餐桌、煮夜宵、冲咖啡/茶 | `day` / `evening` / `late_night` | >= 15% |
| `sofa` | 客厅沙发、茶几、抱枕/看番/逗宠 | `day` / `evening` | **严格 <= 20%** |
| `window_outdoor` | 窗台、阳台、玄关出门、街道/户外/大厅 | `day` / `evening` | >= 15% |

同时必须强制混搭：
- **景别混搭**：特写（手部/饮品/面部近景）、中近景（半身日常互动）、环境全景（人物融入房间纵深）。
- **时段混搭**：`day`（明亮自然光）、`evening`（日落暖金/室内氛围灯）、`late_night`（台灯/屏幕微光 + 居家睡衣）。

详细 Schema 与分镜模板见 [references/scene-diversity-matrix.md](references/scene-diversity-matrix.md)。

## 端到端执行步骤

1. **生成 `shotlist.json`**：每条镜头必须携带全局唯一 `shot_id`、显式 `shot_mode`（`fixed_plate` 固定底板原机位 / `same_room_reangle` 同房间换机位）、`room`、`time_slot`、`outfit`、`scene_tag`、`target_filename`、`ref_images`（数组顺序严格对应 prompt 中的“图1/图2/图3”）及 `prompt`。
2. **按阶段分路由和估算费用**
   - 阶段 3A 精绘空镜用 `doubao-seedream-5-5-261028`、`1920x1080`。锁原机位、透视与家具位置，重绘材质和光影。
   - 阶段 3B 固定机位柔光日常用 `doubao-seedream-5-0-flash-260915`、`1920x1080`（¥0.12/张，11–12 秒）。仅传透明全身立绘与 2D 空镜，禁止混传阶段 1 旧衣正脸。写一个明确主动动作，禁用「双手自然垂放」等复刻立绘的描述。
   - 阶段 4 强方向光、坐卧交互和同房间近景用 `doubao-seedream-5-5-261028`、`1920x1080`（阶段 3A、4 均为 ¥0.23/张，17–22 秒）。近景用单张 2D 空镜推演机位。坐沙发、上床等交互须写明「脱掉鞋履只穿袜子」。
   - 在总镜头上核对防撞景矩阵，然后按模型拆分清单并用 `--estimate-only` 离线预估。[实扣与预算](../../../docs/SEEDREAM_CHARACTER_PIPELINE.md#模型实扣与耗时基准)
3. **执行批产、断点续跑与单点返工**
   - 每批显式指定模型，归档至各自目录。默认开启 `--resume`，跳过已合格或 `approved` 镜头。
     ```bash
     python tools/studio_gen.py --provider volcengine_seedream --model doubao-seedream-5-0-flash-260915 --batch daily_shots.json --out-dir path/to/daily_out
     python tools/studio_gen.py --provider volcengine_seedream --model doubao-seedream-5-5-261028 --batch advanced_shots.json --out-dir path/to/advanced_out
     ```
   - 用原批次的模型、清单和目录，追加 `--only shot_02 --force` 单点返工。若凭证配置在自定义文件，所有命令追加同一个 `--config`。
4. **一键重建归档视图与离线验图**：
   ```bash
   python tools/studio_gen.py --out-dir <assets_dir> --rebuild-archive --scan-assets
   ```
   将按 `shot_id` 输出 `validation_report.json`、带中文标签的 `contact_sheet.png`、单文件离线 `gallery.html` 验图画廊，并同步刷新保留自定义 `outfit` 与 `scene_tag` 的 `manifest.json`。
5. **生成 `events.json` 草案（含内心 OS 图文反差槽位）**：按 [references/events-and-inner-os.md](references/events-and-inner-os.md) 为特殊事件/彩蛋写入 `scene_tag` 与 `inner_os_contrast` / `prompt_hint`。

## 参考文档（自闭环）

- 防撞景矩阵与 `shotlist.json` 规范：[references/scene-diversity-matrix.md](references/scene-diversity-matrix.md)
- `events.json` 草案与内心 OS 反差指南：[references/events-and-inner-os.md](references/events-and-inner-os.md)
