# Feiyu Virtual Life 开发周期表（Roadmap）

> 关联设计规范：[FEIYU_LIFE_V1_SPEC.md](FEIYU_LIFE_V1_SPEC.md)  
> 当前状态：**M1 已完成**，准备进入 **M2**

> **核心进阶需求（2026-12-13 确认）**：[火山 API 异步补图](ASYNC_VISUAL_REPLENISHMENT.md)。保留原 V1.5 规划节点。下方 M1–M4 表记录最初排期，V1 的实际发布范围参见[发布说明](RELEASE_V1.0.0.md)。

---

## 1.0 四阶段开发计划

| 阶段 | 名称 | 核心目标与交付物 | 验收标准 | 状态 |
| --- | --- | --- | --- | --- |
| **M1** | **立项建仓与基线摸底** | 1. 创建独立仓库 `feiyu-virtual-life/` 骨架与 `.gitignore`<br>2. 落盘 `FEIYU_LIFE_V1_SPEC.md`、`ROADMAP.md` 和内部交接记录<br>3. 只读摸底 `astrbot_plugin_comfyui_draw`、`feiyu_feishu_bridge/life_state.py` 及本地自拍/Blender 素材库 | 独立目录树、3 份核心文档及根目录索引就绪；摸底基线完整无误 | **已完成** |
| **M2** | **样板间与实况 GIF 管线** | 1. 固化 `tools/video_to_gif.py`（FFmpeg 调色板两遍法批量压制 `480p–540p`、`12–15fps`、`2–3s` 循环、`< 3MB` 高清 GIF）<br>2. 固化 `tools/scan_assets.py`（扫描 `<room>/<time_slot>/<outfit>/` 生成/校验 `manifest.json`，并兼容现有 `album_manifest.json` 字段映射）<br>3. 基于现有 `home` 场景整理第 1 套完整样板间（`day` + `late_night` 光影 × 2–3 套穿搭，含高清实况 GIF）并在飞书实测播放效果 | 脚本可独立幂等运行；GIF 体积 `< 3MB` 且飞书端内高清自动循环播放无糊图 | 待启动 |
| **M3** | **核心抽离与 AstrBot 1.0 上线** | 1. 将 `astrbot_plugin_feiyu_feishu_bridge\life_state.py` 中的现有状态逻辑抽离重构至 `feiyu-virtual-life/core/`<br>2. 升级加入：**每日穿搭锁 + 22:30 自动切居家服**、**发图硬冷却**、**先选图再将结构化标签注入 Prompt**<br>3. 飞书桥接插件重构为薄适配层（`adapters/astrbot/`）直接调用 `core/` | `core/` 零平台 SDK 依赖；飞书端全天时段光影、22:30 切装、冷却锁及图文一致性实测通过 | 待启动 |
| **M4** | **多 API 兼容压测与 1.0 封箱发布** | 1. 切换纯文本模型（如 DeepSeek 官方纯文本 API）压测无 Vision / 无 Tool Calling 依赖的纯文本一等公民链路<br>2. 模拟关闭 Vision 与本地 `9880` TTS，验证全云端 API 兼容与优雅降级（纯文字 + 图/GIF）<br>3. 完善 `assets-sample/`、开源 `README.md` 及 GitHub Pages 单文件静态交互演示后推送 GitHub 并打 `v1.0.0` 标签 | 全云端纯文本链路及降级策略 100% 跑通；仓库无私有配置/大资产残留，成功打标 `v1.0.0` | 待启动 |

---

## M5 / 1.5 扩展池（1.0 封箱后启动）

1. **视觉中间插入层与 DSH Tool 暴露（`adapters/dsh/`）**：
   - 将 `adapters/dsh/` 演进为对外暴露标准 DSH Tool 的视觉渲染层（可被社区成熟伴侣插件主动调用，关闭重复状态文本注入），Core HTTP 负责素材匹配、防刷屏冷却与确定性出图；自带轻量状态机保留为独立演示与兜底。
   - 提供本地静态媒体 URL 托管服务，解决 Webview 安全沙箱无法直接加载本地绝对路径的问题。
2. **跨宿主自检与异步补图**
   - V1.1+ 基于 Core HTTP 只读状态接口提供跨宿主「生活状态与绿灯自检面板」。
   - 优先复用火山 Seedream 接入，打通场景缺图或看完后的后台生成、质量检查与持久入库。用户单独授权，聊天不等待。验收以[下一次匹配到合格新图](ASYNC_VISUAL_REPLENISHMENT.md)为准。
   - `dsh-image-gen`、ComfyUI 可作为其他生成渠道，不作为火山异步补图的前置依赖。
3. **上游状态接口兼容与 AstrBot / 飞书跨宿主适配（V1.1+ / M5）**
   - 保持 Go Core 作为平台无关视觉插入层，V1 冻结期内不改 Core 代码。
   - 后续按需在 `POST /v1/life/evaluate` 扩展上游结构化状态输入兼容（如外部伴侣/养鱼插件传入 `room` / `time_slot` / `activity` / `outfit` 覆盖或提示），并提供给上游标准契约。
   - 将 `adapters/astrbot/` 从旧版 Python `core/` 直连演进为对齐 Core HTTP API v1（`tool_only` 姿态 + `Delivery` 生命周期）的薄桥接层，支持已有 AstrBot 养鱼用户通过飞书等渠道低冲突接入测试。
