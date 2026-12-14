# Feiyu Virtual Life V1.0 设计与架构规范

> 状态：V1.0 Scope Locked（2026-12-10）\
> 适用仓库：`feiyu-virtual-life`

---

## 1. 项目定位与 1.0 设计边界（Scope Lock）

### 1.1 核心定位
**TokiLife · 朝夕见是视觉相册插件。** 2026-12-13 确认的职责边界适用于后续接入和验收。角色的人格、对话上下文、长期记忆、情感关系和共同经历由宿主或上游插件维护。

| 使用方式 | 生活状态由谁决定 | TokiLife 的职责 |
|---|---|---|
| 生态插件模式 | 上游养鱼、记忆或作息插件提供当前活动、场景、时段和穿搭等信息 | 遵循上游已给出的条件，按需返回匹配的照片或 GIF。避免重复注入生活状态，不为凑图擅自换装、换场景或另排作息。 |
| 独立体验模式 | 没有上游管理生活时，沿用内置的基础时间、场景与穿搭规则 | 支持本地选图和试穿，让用户无需额外养鱼插件也能使用相册。 |

两种模式共用照片匹配、去重、冷却、投递、分享记录和预算控制。缺图时允许本轮只回复文字。仅在用户已授权且符合预算等条件时后台补图，聊天无需等待。Studio 负责制作和管理素材。

**跨会话规则**：同一用户与同一角色共用相册状态，包括已分享照片、穿搭记录和发图限制。消息投递按会话和轮次区分。新开会话不重置相册，也不意味着 TokiLife 会同步两段聊天的内容。上游已明确的当前状态优先于相册中的旧记录。

**验收示例**：上游明确角色穿开衫在阳台吹风，而图库只有客厅照片，本轮应不附图。验收时检查是否误发客厅照片或注入矛盾的活动描述。跨会话能否记住昨天的约定由上游负责。

### 1.2 1.0 最小可用矩阵与内容配比
随包镜头、场景与图片类型见[示例素材清单](../assets-sample/manifest.json)。

- **空间范围**：锁定 1–2 个核心房间（如卧室/客厅主视角样板间，可扩展至特勤处常驻据点）。
- **光影套数**：每套房间严格锁定 **2 套光影**——`day`（白天自然光）与 `night_lamp`（深夜台灯暖光）。
- **穿搭套数**：初期锁定 **2–3 套核心穿搭**（含至少 1 套日间常服 + 1 套居家/睡衣），后续按目录扩展。
- **媒介配比**：**80% 高清静态图**（PNG/JPG/WEBP） + **20% 微动循环 GIF**（由 Google Flow 生成的微动视频经本地 FFmpeg 调色板两遍法压制为 `< 3 MB` 的高清循环 GIF，兼顾飞书/IM 端内直接播放与体积控制）。

### 1.3 四大防穿帮核心铁律
下列自动决定作息、穿搭和注入提示词的规则适用于独立体验。生态插件模式按 §1.1 执行，保留相册的去重与发图限制。

1. **每日穿搭锁（Daily Outfit Lock）**：每天固定抽取或指定当日穿搭；当北京时间到达 **22:30** 时，状态机自动切换为 `lounge` / `pajama`（居家/睡衣）穿搭，避免深夜还穿着外出服或厚外套的违和感。
2. **时段 × 空间光影绑定**：依据本地时间（`Asia/Shanghai`）自动约束允许的 `time_slot`（如白天仅选 `day`，深夜仅选 `night_lamp`），杜绝“凌晨三点晒太阳”的穿帮。
3. **发图冷却与连续索图**。普通对话默认冷却 20 分钟。每段生活状态默认锁定 35 分钟，首次分享计入两张上限。明确索图可绕过普通冷却，第二张只从相同时段、房间、穿搭、场景、媒介及事件阵容中选择另一份素材。没有合适的第二张或已分享两张时，本轮不附图，提示宿主按角色性格自然婉拒。明确要求重发刚才的原图时可重发上一张，不增加不同照片数。换角度、婉拒和重发均不延长状态锁。不同生活状态之间仍优先避开近期构图。
4. **先选图，再注入 Prompt（Image-First Prompting）**：由状态机先根据时空、穿搭与冷却规则选定唯一媒体资产，再将该资产的 `room`、`time_slot`、`outfit`、`activity` 等结构化标签注入 LLM 上下文提示词，确保模型回复的文字动作、衣着、环境与发出的图片 100% 一致。

### 1.4 1.0 明确不做（Non-Goals）
- 不自建长期记忆、人格或关系系统，不为修复宿主的上下文遗忘额外调用模型，不以逐一适配所有第三方插件作为发布条件。
- **不做养成数值系统**：无好感度、体力值、饥饿度、金币或复杂 RPG 属性面板。
- **聊天不等待生图或视频生成**。V1 本地选图即时返回。用户接入火山 API 并授权后，后台持续补充新图是[核心进阶体验](ASYNC_VISUAL_REPLENISHMENT.md)，不受同步生成限制。该自动流程尚未交付。
- **不建关系型/向量数据库**：状态与清单全部采用轻量级双 JSON 文件持久化，零外部 DB 依赖。

---

## 2. 代码与资产物理隔离及跨平台架构

### 2.1 代码与资产物理隔离
- **独立代码仓**：`feiyu-virtual-life` 仅存放核心引擎代码、平台薄适配层、离线工具脚本、极简示例（`assets-sample/`）与设计文档。
- **外部路径注入**：海量真实媒体资产与运行期状态文件通过外部可配置路径 `assets_dir` 与 `state_dir` 挂载（由部署方分别指定素材库及宿主运行数据目录）。
- **Git 隔离原则**：`.gitignore` 明确排除 `*.blend`、`*.mp4`、私有 `.env` / 本地配置、真实 `assets/` 及运行期 `life_state.json`，在 `assets-sample/` 保留极简目录结构示例，角色制作 Skill 随附[原创默认画风锚](../.agents/skills/character-card-builder/assets/style-anchor.png)。

### 2.2 单核 Python + 极薄平台适配层
- **`core/`（纯 Python 单核引擎）**：
  - 零平台 SDK 依赖（不直接 `import astrbot` 或 Node.js 模块）。
  - 负责读取 `manifest.json`、维护 `life_state.json`、执行每日穿搭锁（含 22:30 居家切换）、时段×光影匹配、冷却校验、防重复洗牌及生成注入给 LLM 的 Prompt 上下文片段。
- **`adapters/astrbot/`（1.0 首发适配层）**：
  - 极薄封装，仅负责将 AstrBot 消息事件、配置项（`assets_dir` / `state_dir`）转接至 `core/`，并把 `core/` 返回的本地媒体文件路径与标签通过平台消息链发送。
- **`adapters/dsh/`（1.5 预留适配层）**：
  - 面向 DeepSeek Harness (DSH) 及外部桌面端/Webview 生态。
  - 通过本地 `127.0.0.1` 轻量 HTTP / MCP 桥接服务暴露状态机接口（供 DSH Node.js / Cordis 调用），同时提供本地静态媒体 URL 托管以解决 Webview 安全沙箱无法直接读取本地绝对路径的问题。

---

## 3. 全云端 API 与多模型兼容规范

### 3.1 分层能力与优雅降级矩阵
| 能力层 | 1.0 定位 | 兼容与降级策略 |
| --- | --- | --- |
| **LLM（纯文本对话）** | **必填** | **纯文本模型即一等公民**（如 `deepseek-chat`、Gemini、GLM 等），不强依赖模型原生 Vision 或 Tool Calling 才能运行生活状态机。 |
| **Vision（识图）** | 可选 | 若宿主环境未配置 Vision 模型，自动跳过用户来图的视觉理解步骤，不阻塞主对话流程。 |
| **TTS（语音合成）** | 可选 | 支持对接本地 `127.0.0.1:9880`（GPT-SoVITS）或云端 TTS；未配置、超长或服务离线时，自动降级为“纯文字 + 图片/GIF”。 |
| **Visual（视觉资产）** | 本地图库 + 进阶异步补图 | 基础图库持续可用。接入火山 API 后可按授权补充已看完或缺失的场景，质检入库后复用。规划与验收见[异步补图](ASYNC_VISUAL_REPLENISHMENT.md)。 |

### 3.2 零厂商私有参数铁律
- `core/` 与 `adapters/` 代码中**严禁硬编码**任何特定模型厂商的私有请求参数（如 `reasoning_effort`、`thinking`、`extra_body` 等）。
- 模型推理档位、代理路由、并发与兜底链全部交由宿主平台（如 AstrBot Provider 或 DSH 网关）统一托管。

---

## 4. 双 JSON 数据协议与用户自传素材规范

### 4.1 `manifest.json`（媒体资产清单）
由扫描脚本或人工维护，描述全部可用静态图与循环 GIF 资产。核心字段如下：
```json
{
  "version": "1.0",
  "assets_root": "path/to/life-assets",
  "items": [
    {
      "id": "home_day_casual_01",
      "file_path": "home/day/casual/sofa_reading.png",
      "media_type": "image",
      "room": "home",
      "time_slot": "day",
      "outfit": "casual",
      "activity": "在客厅沙发上看书摸鱼"
    }
  ]
}
```
- `id`：资产全局唯一标识。
- `file_path`：相对于 `assets_dir` 的 POSIX 风格相对路径（禁止硬编码盘符）。
- `media_type`：`image`（静态图）或 `gif`（微动循环动图）。
- `room`：空间标识（如 `home`、`bedroom`、`delta_base`）。
- `time_slot`：光影时段（1.0 锁定 `day` / `night_lamp`）。
- `outfit`：穿搭标识（如 `casual`、`academy`、`lounge`）。
- `activity`：简短场景/动作描述，用于“先选图再注入 Prompt”。
- `guests`（可选，默认 `[]`）：在场串门嘉宾标识列表（如 `["friend_a"]`）。
- `event_tag`（可选，默认 `""`）：事件/彩蛋分类标识（如 `"guest_visit"`、`"desk_easter_egg"`）。当 `guests` 或 `event_tag` 非空时，该资产仅进入专属事件池，**常规日常选图绝对隔离不误抽**。
- `keywords`（可选，默认 `[]`）：资产级检索关键词。

### 4.2 `life_state.json`（运行态持久化）
保存于外部 `state_dir`，记录当天的同居连续状态：
```json
{
  "date": "2026-12-10",
  "daily_outfit": "casual",
  "current_room": "home",
  "last_media_sent_at": "2026-12-10T15:30:00+08:00",
  "cooldown_minutes": 35,
  "recent_event": {
    "asset_id": "home_day_casual_01",
    "activity": "在客厅沙发上看书摸鱼",
    "time_slot": "day"
  }
}
```
- `date`：北京时间日期（`YYYY-MM-DD`），跨天自动重置 `daily_outfit` 与当日状态。
- `daily_outfit`：当日锁定的穿搭 ID；北京时间 `>= 22:30` 时自动切换为居家/睡衣（`lounge`）。
- `current_room`：当前所在房间。
- `last_media_sent_at`：最近一次发送媒体资产的 ISO 8601 时间戳。
- `cooldown_minutes`：冷却时长（分钟）。
- `sticky_state.sent_paths` 记录这段状态已分享的不同素材路径。Core HTTP 仅在宿主确认投递后更新，预留、释放和结果未知均不计数。旧状态只有 `photo_sent=true` 时，沿用原图作为已分享的第一张。独立同步调用仍按 `record_send` 约定记账。
- `recent_event`：最近一次命中的资产快照，用于粘性追问与防重复上下文。
- `active_event`（可选，默认 `null`）：当前活跃的串门或彩蛋事件锁（含 `event_tag`、`display_name`、`guests`、`prompt_hint`、`expires_at`），默认 `35` 分钟有效；在有效期内即便处于发图冷却期，仍持续向 `prompt_context` 注入事件上下文。进入 `late_night`（22:30）时自动清理不允许深夜出现的日间事件锁。
- `daily_event_count`（可选，默认 `0`）：当日已触发的事件次数，配合 `max_daily_events`（默认 `2`）控制彩蛋稀有感。

### 4.3 `events.json`（外部可选事件与串门配置）
- 位于 `assets_dir/events.json`（或通过 `LifeConfig.events_config` 注入，未提供时无缝退化为纯日常模式），示例模板见 [events.sample.json](../assets-sample/events.sample.json)。
- 每条规则支持：`event_tag`、`display_name`、`guests`、`allowed_rooms`、`allowed_time_slots`、`trigger_keywords`（命中可绕过常规冷却）、`probability`（低概率随机触发）、`ttl_minutes`（默认 `35`）与 `prompt_hint`。

**「内心 OS / 图文反差」最佳实践。** 用 `prompt_hint` 先交代画面可见的动作或物件，再给一句可选的心虚找补、轻微嘴硬或简短内心 OS。保持场景、时段、穿搭和动作事实一致，把反差留在角色的语气和态度上。例如画面里手还捏着零食袋，台词可以是「我就尝了一口嘛」。自然接话，按对话需要点到为止，禁止机械播报状态字段。

### 4.4 用户自传素材规范与自动扫描
- 支持用户直接按约定目录层级投放素材，无需手写 JSON：
  ```text
  <assets_dir>/
    <room>/
      <time_slot>/          # day | evening | late_night
        <outfit>/           # casual | lounge | ...
          <activity>.png    # 或 .jpg / .webp / .gif
        _events/
          <event_tag>/      # 专属串门/彩蛋素材目录（可选）
            <activity>.png
  ```
- 由 `tools/` 下的扫描脚本遍历目录层级，自动解析 `room`、`time_slot`、`outfit`、`event_tag`、`media_type` 及文件名派生的 `activity`，幂等生成或增量更新 `manifest.json`（无损保留已有 `activity`、`tags`、`guests`、`event_tag` 与 `keywords`）。

---

## 5. 1.0 – 1.5 里程碑路线图

| 里程碑 | 阶段目标 | 核心交付物 |
| --- | --- | --- |
| **M1（当前）** | 建仓与协议落盘 | 初始化 `feiyu-virtual-life` 独立仓库骨架、`.gitignore`、`FEIYU_LIFE_V1_SPEC.md` 及现有资产摸底报告。 |
| **M2** | 样板间通关与 GIF 工具固化 | 跑通 1 个核心样板间（`day` + `night_lamp` × 2–3 套穿搭），固化 `assets_dir` 扫描生成 `manifest.json` 脚本及 FFmpeg `< 3MB` 高清循环 GIF 压制脚本。 |
| **M3（1.0 上线）** | 核心抽离与 AstrBot 1.0 上线 | 实现 `core/` 纯 Python 状态机与 `adapters/astrbot/` 薄适配层，完成无私有参数限制的纯文本模型（含 **DeepSeek 官方纯文本 API**）兼容性实测并上线。 |
| **M4（1.0 封箱）** | 多 API 兼容压测与发布 | 验证纯文本与可选能力降级，完善公开样例及 GitHub Pages 单文件静态交互演示。 |
| **M5（1.5 扩展）** | 视觉扩充与跨端桥接 | [火山 API 异步补图](ASYNC_VISUAL_REPLENISHMENT.md)、跨端状态共享与外部渲染联动，详见[演进路线](OPEN_SOURCE_INSPIRATION_AND_ROADMAP.md)。 |
