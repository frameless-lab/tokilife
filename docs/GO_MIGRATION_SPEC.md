# TokiLife Go 迁移规格摸底（Phase 0）

> **基线信息**：基于分支 `feat/go-core`（从 `feat/v1-studio-ui-blue` 基线 Commit `57243fd` 切出），迁移目标 `tokilife-go`。
> **本机 Go 工具链**：`go1.27.2 windows/amd64`（支持 Go 1.22+ `net/http` 方法/路径参数路由与 `//go:embed`）；`GOPROXY=https://goproxy.cn,direct`；默认 `CGO_ENABLED=1`（**后续构建纯 Go 零 CGO 二进制时显式传 `CGO_ENABLED=0`**）。

---

## 1. 代码规模统计

按模块盘点现有后端源码、静态资源与配置模板（有效代码行 = 排除空行与纯注释行）：

| 模块 | 覆盖范围 | 文件数 | 总行数 | 有效代码行 | 迁移定位 |
| --- | --- | ---: | ---: | ---: | --- |
| **Core 状态机** | `core/{__init__,asset_picker,scene_taxonomy,state_machine,wardrobe}.py` | 5 | 2,126 | 1,931 | 核心移植（`internal/core`） |
| **Core 生图底座** | `core/image_gen/{__init__,archive,base,providers,registry}.py` | 5 | 1,607 | 1,438 | 云端驱动与归档（`internal/imagegen`） |
| **HTTP Service** | `service/{__init__,__main__,app,config,media,storage}.py` | 6 | 1,088 | 950 | 独立 Core 服务（`internal/service`） |
| **补图 Replenish** | `service/replenish.py` | 1 | 694 | 631 | 异步补图管线（`internal/replenish`） |
| **素材扫描** | `tools/scan_assets.py` | 1 | 352 | 301 | CLI / 扫描器（`internal/scanner`） |
| **Studio 后端** | `tools/studio_webui/{__init__,app,catalog,library,presets,settings}.py` | 6 | 2,515 | 2,261 | Studio HTTP 服务（`internal/studio`） |
| **Python 后端小计** | 上述 6 个后端模块 | **24** | **8,382** | **7,512** | **Go 重写主体** |
| **Studio 前端文本资源** | `tools/studio_webui/static/{app.js,index.html,styles.css,theme.js,tokilife.svg}` | 5 | 3,862 | 3,700 | 原样复用（`//go:embed`） |
| **Studio 前端图片资源** | `tools/studio_webui/static/{moonlit-studio.png,seaside.png}` | 2 | 二进制 | — | 原样复用（`//go:embed`） |
| **配置模板** | `config/{core_service.example.json,image_providers.example.yaml,outfit_aliases.example.json}` | 3 | 106 | 100 | 契约兼容复用 |

---

## 2. 完整 HTTP 契约表

### 2.1 Core HTTP Service（默认监听 `127.0.0.1:7866`）

统一规则：
- 鉴权：`Authorization: Bearer <owner_token>`（常量时间比对；未提供或无效返回 `401`，服务未就绪返回 `503`）。
- 异常映射：状态读写失败（`StoredStateError`）统一返回 `503 {"detail":"Core state is unavailable"}`；关闭 OpenAPI 文档（`openapi_url=None`）。

| Method | Path | 鉴权方式 | 核心请求字段 / 参数 | 核心响应字段 / 响应头 | 状态码 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/healthz` | Bearer | 无 | `{"ok": true}` | `200`, `401`, `503` |
| `GET` | `/v1/characters` | Bearer | 无 | `{"ok": true, "active_character_id", "characters": [...]}`；`Cache-Control: no-store` | `200`, `401`, `503` |
| `POST` | `/v1/characters/active` | Bearer | JSON: `character_id` (Identifier), `name?`, `style_anchor?`, `reference_image?` | `{"ok": true, "active_character_id", "characters": [...]}`；`Cache-Control: no-store` | `200`, `400`, `401`, `404`, `500`, `503` |
| `GET` | `/v1/replenish/status` | Bearer | 无 | `{"ok": true, "has_api_key", "api_key_masked", "api_key_source", "config", "today", "recent_tasks", "missing_plates", "recent_shares", "active_character_id", "characters"}`；`Cache-Control: no-store` | `200`, `401`, `503` |
| `POST` | `/v1/replenish/config` | Bearer | JSON: `enabled?`, `preset?`, `max_daily_count?`, `min_interval_minutes?`, `max_daily_cny?`, `model?`, `acknowledged_billing?`, `api_key?` | 同 `/v1/replenish/status`；`Cache-Control: no-store` | `200`, `400`, `401`, `500`, `503` |
| `POST` | `/v1/life/evaluate` | Bearer | JSON (`extra=forbid`): `character_id` (支持 `"active"`), `owner_id?`, `request_id` (`^[A-Za-z0-9_][A-Za-z0-9_.:-]{0,127}$`), `user_text`, `allow_media`, `include_verified_local_path`, `mode?` (`daily\|scene\|wardrobe\|try_on\|wear\|context`), `scene_hint?`, `outfit_hint?`, `occasion?` (`outing\|lounge\|casual`), `prefer_gif` | 状态机输出 + `delivery_id`, `media_url`, `verified_local_path`, `opaque_media_url?`, `blocking_delivery_id`；响应头 `Idempotency-Replayed: true\|false` | `200`, `401`, `403`, `404`, `409`, `422`, `503` |
| `GET` | `/v1/deliveries/{delivery_id}` | Bearer | Path: `delivery_id` (`<char_id>.<32hex>`) | `{"delivery_id", "character_id", "request_id", "item_id", "status", "updated_at"}` | `200`, `401`, `404`, `503` |
| `POST` | `/v1/deliveries/{delivery_id}/confirm` | Bearer | 无请求体 | 同上（`status: "CONFIRMED"`；幂等重放返回 `200`，与已终态冲突返回 `409`） | `200`, `401`, `404`, `409`, `503` |
| `POST` | `/v1/deliveries/{delivery_id}/release` | Bearer | 无请求体 | 同上（`status: "RELEASED"`，清空 `pending_delivery_id`） | `200`, `401`, `404`, `409`, `503` |
| `POST` | `/v1/deliveries/{delivery_id}/unknown` | Bearer | 无请求体 | 同上（`status: "UNKNOWN"`，保留 `pending_delivery_id` 阻塞新预留） | `200`, `401`, `404`, `409`, `503` |
| `GET` | `/v1/characters/{character_id}/owners/{owner_id}/media/{item_id:path}` | HMAC-SHA256 签名 Query（可选 Bearer 须匹配 `owner_id`） | Query: `delivery_id`, `expires` (unix sec), `sig` (hex) | 图像二进制流（64KB chunk）；`Cache-Control: no-store`, `X-Content-Type-Options: nosniff` | `200`, `403`, `404`, `503` |
| `GET` | `/v1/media/{opaque_id}` | 不透明 32 位 hex 令牌（无须 Bearer） | Path: `opaque_id` (`^[0-9a-f]{32}$`) | 图像二进制流（校验对应 delivery 为 `RESERVED\|CONFIRMED`）；`Cache-Control: private, max-age=86400`, `X-Content-Type-Options: nosniff` | `200`, `404`, `503` |

> **幂等指纹兼容细节**：`/v1/life/evaluate` 的 `fingerprint` 排除 `request_id`、`owner_id`，且省略值为 `None` 的 `mode`/`scene_hint`/`outfit_hint`/`occasion` 与为 `false` 的 `prefer_gif` 后计算 SHA-256。Go 版需保持相同的 JSON 规范化排除规则，确保重启后旧 `life_state.json` 的 `requests` 回执不触发误报 `409`。

---

### 2.2 Studio WebUI Service（默认监听 `127.0.0.1:7865`）

统一规则：默认绑定回环地址，面向本机浏览器访问；敏感写/打开接口附加 Origin/自定义头校验；文件读取受 `_allowed_studio_roots` 白名单与扩展名校验限制。

| Method | Path | 鉴权 / 守卫 | 核心请求字段 / 参数 | 核心响应字段 | 状态码 |
| --- | --- | --- | --- | --- | --- |
| `GET` | `/` | 无 | 无 | 注入 `?v=<mtime_ns>` 防缓存的 `index.html`（`Cache-Control: no-store`） | `200`, `404` |
| `GET` | `/static/*` | 无 | 静态资源路径 | `tools/studio_webui/static/` 文件 | `200`, `404` |
| `GET` | `/api/studio/bootstrap` | 无 | 无 | `ok`, `default_work_dir`, 渠道公开信息, `presets`, `traffic_light`, `builtin_scenes`, `builtin_outfits`, `library`, `replenish`, `has_api_key`, `has_ark_key` | `200` |
| `GET` | `/api/settings` | 无 | 无 | `provider`, `has_api_key`, `api_key_masked`, `source`（`Cache-Control: no-store`） | `200`, `500` |
| `POST` | `/api/settings` | `Content-Type: application/json` | JSON: `api_key`（或 `volcengine_api_key`）, `channel?` | 同 `GET /api/settings`（`Cache-Control: no-store`） | `200`, `400`, `415`, `500` |
| `GET` | `/api/presets` | 无 | 无 | `ok`, 渠道信息, `presets`（新手配方含报价与槽位）, `builtin_scenes`, `builtin_outfits`, `library` | `200` |
| `GET` | `/api/studio/library` | 无 | 无 | `ok`, `paths`, `characters`, `scenes`, `whitebox`, `outfits`, `counts` | `200` |
| `POST` | `/api/studio/library/config` | 无 | JSON: `characters_dir?`, `scenes_dir?`, `whitebox_dir?`, `outfits_dir?`, `target_assets_dir?` | 同 `GET /api/studio/library` | `200`, `400`, `500` |
| `GET` | `/api/studio/replenish` | 无 | 无 | `ok`, `has_api_key`, `api_key_masked`, `api_key_source`, `config`, `presets`（`Cache-Control: no-store`） | `200` |
| `POST` | `/api/studio/replenish` | 无 | JSON: `enabled?`, `preset?`, `max_daily_count?`, `min_interval_minutes?`, `max_daily_cny?`, `model?`, `acknowledged_billing?` | 同 `GET /api/studio/replenish`（`Cache-Control: no-store`） | `200`, `400`, `500` |
| `GET` | `/api/studio/characters` | 无 | 无 | `ok`, `active_character_id`, `characters`（含就绪度统计） | `200` |
| `POST` | `/api/studio/characters/active` | 允许根路径白名单校验 | JSON: `character_id`, `name?`, `style_anchor?`, `reference_image?`, `set_active` | 同 `GET /api/studio/characters` | `200`, `400`, `403`, `500` |
| `POST` | `/api/studio/gallery/publish` | 允许根路径白名单 + 目录锁 | JSON: `source_path`, `library_target` (`life\|characters\|outfits\|scenes`), `asset_name?`, `target_assets_dir?`, `character_id?`, `character_name?`, `activate_character?`, `style_anchor?`, `mode`, `room`, `time_slot`, `outfit`, `scene_tag`, `activity?`, `keywords?`, `outfit_name?`, `outfit_type?` | 归档结果 +（若 `life`）最新角色快照 | `200`, `400`, `403`, `500` |
| `GET` | `/api/studio/scenes` | 无 | 无 | `ok`, `scenes: [{id, name, preview_url}]` | `200` |
| `GET` | `/api/studio/scenes/{scene_id}/file` | 内置映射白名单 | Path: `scene_id` | 图片二进制文件 | `200`, `404` |
| `GET` | `/api/studio/outfits` | 无 | 无 | `ok`, `outfits: [{id, name, preview_url}]` | `200` |
| `GET` | `/api/studio/outfits/{outfit_id}/file` | 内置映射白名单 | Path: `outfit_id` | 图片二进制文件 | `200`, `404` |
| `POST` | `/api/studio/refs/upload` | 扩展名白名单 | `multipart/form-data`: `work_dir`, `files[]` | `ok`, `files: [{name, path, url, bytes, width, height}]` | `200`, `400` |
| `POST` | `/api/studio/refs/promote` | 允许根路径白名单 + 扩展名校验 | JSON: `path` | `ok`, `file: {name, path, url, bytes, width, height}` | `200`, `403`, `404` |
| `GET` | `/api/studio/file` | 允许根路径白名单 + 扩展名校验 | Query: `path` | 图片二进制文件 | `200`, `403`, `404` |
| `POST` | `/api/studio/estimate` | 渠道与模型参数校验 | JSON: `EstimateRequest`（支持单张/批量/重跑/新手配方） | `ok`, `mode`, `total_cny`, `unit_price_cny`, `plan_id?`, `eta_text`, `warnings`（失败时返回 `200` + `ok: false`） | `200` |
| `POST` | `/api/studio/jobs` | 可选 `Idempotency-Key` 头 + 计划哈希 `plan_id` 校验 + 目录锁 | JSON: `JobCreateRequest`（`mode: single\|batch\|rerun`） | `ok`, `job_id`, `eta_text`, `replayed?` | `200`, `400`, `409` |
| `GET` | `/api/studio/jobs/{job_id}` | `job_id` 须为 32 位 hex | Path: `job_id`; Query: `work_dir?` | `ok`, `job`（剥离 `created_at`/`request_fingerprint`/`server_id`；重启遗留运行中任务标为 `error`） | `200`, `404` |
| `POST` | `/api/studio/gallery/plugin` | 禁止 `Origin` 头 + 要求 `X-Tokilife-Import: dsh-image-gen` + 16MB/25MP/非动图校验 | Body: Base64 编码的 PNG/JPEG/WebP 静态图 | `{"ok": true, "name": "dsh_image_gen_<24hex>.<ext>"}` | `200`, `400`, `403`, `413` |
| `GET` | `/api/studio/gallery` | 无 | Query: `work_dir?` | `ok`, `work_dir`, `exists`, `items`, `next_shot_id` | `200`, `503` |
| `POST` | `/api/studio/gallery/rebuild` | 无 | JSON: `work_dir`, `scan_assets` | 归档重建摘要（校验报告、联系表、离线 HTML） | `200` |
| `POST` | `/api/studio/output/open` | 强制回环 IP + `Host` 为 loopback + 严格同源 `Origin` + 拒绝 UNC 路径 | JSON: `work_dir` | `{"ok": true}` | `200`, `400`, `403`, `501` |

---

## 3. 数据文件与持久化清单

### 3.1 核心读写文件与原子写 / 文件锁要求

| 文件路径 / 模式 | 读写方 | 核心 Schema 概要 | 原子写与并发要求 |
| --- | --- | --- | --- |
| `config/core_service.*.json` | Core 启动只读 | `data_dir`, `media_signing_key_env`, `media_url_ttl_seconds` (1–600), `characters.<id>` (`assets_dir`, `manifest_path?`, `timezone`, `cooldown_minutes`, `try_on_minutes`, `try_on_limit`, `photo_window_minutes`, `photo_limit`, `onboarding_photo_limit`), `owners.<id>` (`token_env`, `character_ids`, `trusted_local_paths`) | 只读；严格校验 `assets_dir` 与 `data_dir` 互不包含，路径拒绝 symlink / Windows reparse point |
| `config/image_providers.*.yaml` | Core Replenish / Studio 只读 | `default_provider`, `providers.<name>` (`base_url`, `model`, `api_key_env`, `proxy_mode: direct\|env`, `response_format`, `watermark`, `unit_price_cny/usd`, `currency`, `timeout_seconds`) | 只读（可与默认内置配置合并） |
| `config/outfit_aliases.*.json` | Core 穿搭模块只读 | `{"filename_to_id": {"01_winter_academy": "..."}}` | 只读 |
| `<assets_dir>/manifest.json`（及回退 `album_manifest.json`、`data_dir/manifests/<char>.json`、`data_dir/generated/<char>/manifest.json`） | Core 读；Scanner / Replenish / Studio Publish 写 | `version` (`"1.0"`), `generated_at`, `items: [...]`, `try_on_items: [...]`；条目含 `id`, `character_id`, `rel_path`, `media_type`, `room`, `time_slot`, `outfit`, `scene_tag`, `activity`, `tags`, `guests`, `event_tag`, `keywords`, `mode?`, `outfit_type?`, `outfit_name?`, `occasion?`, `owner_id?`, `aliases?`, `source?`, `model?` | 读时兼容 UTF-8 BOM (`utf-8-sig`)；写时临时文件 `fsync` + `rename` 原子替换；Publish 与 Scanner 需目录锁 |
| `<data_dir>/.writer.lock` | Core 进程生命周期 | 空锁文件 | 跨进程非阻塞独占文件锁（Windows `msvcrt.locking` / POSIX `flock`），防双写进程损坏状态 |
| `<data_dir>/states/<char>/<owner>/life_state.json` | Core 事务读写 | `{"version": 1, "state": {...}, "requests": {<req_id>: {"fingerprint", "response"}}, "deliveries": {<deliv_id>: {...}}, "pending_delivery_id": "<id>\|null"}` | 进程内按 `(char, owner)` 互斥锁 + 临时文件 `fsync` + 原子替换；损坏时抛 `503` |
| `<data_dir>/opaque_media.json` | Core 媒体层读写 | `{"version": 1, "items": {"<32hex>": {"character_id", "owner_id", "item_id", "delivery_id"}}}`（上限 4000 条滚动裁剪） | 互斥锁 + 临时文件 `fsync` + 原子替换 |
| `<data_dir>/replenish_state.json` | Core Replenish 读写 | `date`, `daily_count`, `daily_spent_cny`, `last_triggered_at`, `recent_triggered_at`, `recent_tasks` (上限 20), `scene_hits` (上限 500), `missing_plates` (上限 20) | 互斥锁 + 原子 JSON 写；按本地日期自然日清零日计数/花费 |
| `tools/studio_webui/.local_settings.json`（或 `--settings` 指定路径） | Core & Studio 共享读写 | `volcengine_api_key?`, `channels?`, `library_paths?` (`characters_dir`, `scenes_dir`, `whitebox_dir`, `outfits_dir`, `target_assets_dir`), `async_replenish?` (`enabled`, `preset`, `max_daily_count`, `min_interval_minutes`, `max_daily_cny`, `model`, `acknowledged_billing`), `active_character_id?`, `characters?` (`<cid>: {id, name, style_anchor, reference_image}`) | 互斥锁 + 原子写（清空后删除文件）；严禁回显明文 Key |
| `<work_dir>/_jobs/job_<job_id>.json` | Studio 读写 | 任务状态、进度、日志、结果、`request_fingerprint`、`server_id` | 目录锁 + 原子 JSON 写 |
| `<work_dir>/archive_records.json`、`contact_sheet.png`、`index.html` | Studio / `studio_gen.py` 读写 | 批量归档元数据、中文联系表拼图、离线 HTML 验图页 | 目录锁（`generation` / `submissions` / `publish` / `plugin-import`）+ 原子 JSON 写 |
| 画风锚点与内置参考图 | Studio 只读 | `.agents/skills/character-card-builder/assets/style-anchor.png`（~3MB）；`tools/studio_webui/builtin_scenes/*.png`（3 张）；`tools/studio_webui/builtin_outfits/*.png`（3 张） | 只读静态资产 |

### 3.2 环境变量清单

| 环境变量 | 使用位置 | 作用与约束 |
| --- | --- | --- |
| `<owner.token_env>`（如 `FEIYU_CORE_LOCAL_TOKEN`） | `service/config.py` | Core Bearer 鉴权凭证，非空可见 ASCII，不同 owner 必须唯一 |
| `<media_signing_key_env>`（默认 `FEIYU_CORE_MEDIA_SIGNING_KEY`） | `service/media.py` | 32 字节（64 hex 字符）HMAC-SHA256 签名密钥 |
| `ARK_API_KEY`（及 `MINIMAX_API_KEY` / `OPENAI_API_KEY` / `IMAGE_API_KEY`） | `tools/studio_webui/settings.py`, `core/image_gen/providers.py` | 云端生图 API Key（本地 `.local_settings.json` 优先，其次环境变量） |
| `NO_PROXY` / `no_proxy` | `core/image_gen/base.py` | 强制写入紧凑单行国内直连白名单（`ark.cn-beijing.volces.com`, `api.minimax.chat`, `127.0.0.1`, `localhost`），规避 Clash 代理干扰 |
| `WINDIR` | `core/image_gen/archive.py` | Windows 定位系统 CJK 字体（`msyh.ttc` / `simhei.ttf` 等） |
| `FEIYU_EXPLORER_TARGET` | `tools/studio_webui/app.py` | 仅传给子进程 `powershell.exe` 用于激活对应目录的 Explorer 窗口 |

---

## 4. 第三方依赖与 CGO 风险审计

### 4.1 依赖全景与纯 Go 替代方案

| Python 第三方包 | 使用模块 | 纯 Go (`CGO_ENABLED=0`) 替代方案 | CGO 风险 |
| --- | --- | --- | --- |
| `fastapi` + `starlette` + `uvicorn` | `service/app.py`, `service/__main__.py`, `tools/studio_webui/app.py` | Go 标准库 `net/http`（Go 1.22+ 支持 `GET /v1/deliveries/{id}` 等方法+路径参数路由）+ `embed.FS` | **无** |
| `pydantic` | `service/app.py`, `service/config.py`, `tools/studio_webui/app.py` | `encoding/json`（开启 `DisallowUnknownFields()` 对应 `extra="forbid"`）+ 显式字段校验函数 | **无** |
| `PyYAML` (`yaml`) | `core/image_gen/registry.py` | `gopkg.in/yaml.v3`（纯 Go，零 CGO） | **无** |
| `Pillow` (`PIL`) | 见下表 5 个文件 6 处调用 | 标准库 `image/{png,jpeg,gif}` + `golang.org/x/image/{webp,draw,font/opentype}`（全部纯 Go） | **无** |

### 4.2 Pillow (`PIL`) 精确使用点逐项审计

| 文件与位置 | 具体使用的 Pillow 能力 | 涉及格式 / 逻辑 | 纯 Go (`CGO_ENABLED=0`) 替代实现 |
| --- | --- | --- | --- |
| `service/media.py:194` (`open_media`) | `Image.open(stream, formats=[expected_format])` + `image.verify()` | 校验文件头与格式完整性，防止改后缀伪装（PNG / JPEG / WEBP / GIF）及炸弹图 | `image.DecodeConfig` + 对应格式完整解码（`png`/`jpeg`/`gif` 用标准库，`webp` 用 `golang.org/x/image/webp`），并加像素上限守卫（如 `<= 25MP`） |
| `tools/studio_webui/app.py:1190` (`import_plugin_photo`) | `Image.open` + 校验 `format in {PNG, JPEG, WEBP}` + `width*height <= 25_000_000` + `not is_animated` + `image.load()` | 插件导入静图校验（拒绝动图、超大像素、损坏文件） | 先 `image.DecodeConfig` 校格式与宽高乘积；WebP 额外检查 `ANIM` chunk 拒绝动图；再完整 `Decode` 验证 |
| `core/image_gen/archive.py:42` (`validate_image_file`) | `Image.open` + `verify()` + 读取 `(width, height)` | 归档与上传图的有效性检查和宽高获取 | 标准库 + `x/image/webp` 解码获取 `Bounds()` 宽高 |
| `service/replenish.py:60` (`_dhash`) | `img.convert("L").resize((9, 8), BILINEAR)` 计算 64-bit dHash | 异步补图近重复检测（汉明距离 `<= 3` 拒绝） | 纯 Go 灰度转换（Rec.601 亮度公式）+ `golang.org/x/image/draw.BiLinear.Scale` 到 `9x8` + 位运算，~30 行代码即可 100% 复现 |
| `core/image_gen/base.py:77` (`encode_image_to_data_uri`) | 仅当文件 `> 4MB` 或 `> 30MB` 时：`thumbnail((max_dim, max_dim))` 缩放 + 重编码为 PNG（保透明通道）或 JPEG (`quality=88`) | 大参考图转 Base64 Data URI 前降采样防超 30MB 限制 | `x/image/draw.CatmullRom` / `BiLinear` 等比缩放 + 标准库 `image/png` 或 `image/jpeg`（`Quality: 88`）编码 |
| `core/image_gen/archive.py:99` (`build_contact_sheet`) | `Image.new` + `ImageOps.contain` 缩略图拼图 + `ImageDraw.text` 渲染中文标签（加载 `msyh.ttc` / `simhei.ttf` 等）+ 保存 PNG | Studio 离线归档联系表 `contact_sheet.png` | 纯 Go 缩放贴图（`x/image/draw`）+ `golang.org/x/image/font/opentype` 解析系统 TTF/TTC 字体绘制（注：`msyh.ttc` 为字体集合，需用 `sfnt.ParseCollection` 取索引 0，优先加载 `simhei.ttf` 或回退英文/无字降级） |

### 4.3 结论：CGO 与 Windows 平台特性评估
1. **100% 可实现 `CGO_ENABLED=0` 纯 Go 静态编译**：全仓零 FFmpeg 库绑定（`video_to_gif.py` 为独立离线 CLI 脚本，不在 Core/Studio 服务链路内）、零 SQLite、零原生 C 扩展依赖；Pillow 全部 6 处调用均可用 Go 标准库 + `golang.org/x/image` 纯 Go 替代。
2. **Windows 专属适配点（无须 CGO，用 `golang.org/x/sys/windows` 或 `os/exec`）**：
   - 文件锁（`.writer.lock` 与 `directory_lock`）：使用 `golang.org/x/sys/windows.LockFileEx`（非阻塞 `LOCKFILE_EXCLUSIVE_LOCK | LOCKFILE_FAIL_IMMEDIATELY`）。
   - 路径防符号链接/联接点（`unlinked_path`）：使用 `os.Lstat` 检查 `os.ModeSymlink` 及 Windows `FILE_ATTRIBUTE_REPARSE_POINT`（`0x400`）。
   - 打开输出目录（`/api/studio/output/open`）：复用 `explorer.exe <dir>` + 异步 `powershell.exe` 置顶脚本（与 Python 现役一致）。
   - 时区数据：Windows 本机可能缺 IANA tzdata，**必须**在 Go 主程序 `import _ "time/tzdata"` 内嵌时区库，确保 `time.LoadLocation("Asia/Shanghai")` 在任意 Windows 机器上零依赖成功。

---

## 5. 共享契约资产清单

Go 版可直接复用（零重写）的静态资源、契约文档与跨语言测试资产：

| 类别 | 仓内路径 | 复用方式 |
| --- | --- | --- |
| **Studio WebUI 前端静态资源** | `tools/studio_webui/static/`（`index.html`, `app.js`, `styles.css`, `theme.js`, `tokilife.svg`, `moonlit-studio.png`, `seaside.png`） | 直接通过 Go `//go:embed` 打入单二进制或映射目录，API 契约 100% 保持兼容即可免改前端 |
| **内置 2D 空镜与参考穿搭** | `tools/studio_webui/builtin_scenes/`（3 张 PNG）、`tools/studio_webui/builtin_outfits/`（3 张 PNG） | `//go:embed` 或相对路径加载 |
| **原创公共画风锚点** | `.agents/skills/character-card-builder/assets/style-anchor.png` | 保持相对路径读取或内嵌，供新手配方自动追加参考图 |
| **跨语言触发词共享样例** | `tests/fixtures/trigger_cases.json` | 已被 Python `test_v1_boundary_fixes.py` 与 Node `adapters/dsh/test/plugin.test.js` 共同消费；Go 版直接写 `go test` 读取该文件校验 `wardrobe` / `parse_life_intent` 一致性 |
| **配置与数据模板** | `config/core_service.example.json`、`config/image_providers.example.yaml`、`config/outfit_aliases.example.json`、`assets-sample/{manifest.json,events.sample.json}` | 作为 Go 单元测试 Fixture 与启动默认模板 |
| **端到端协议回归套件** | `adapters/dsh/test/plugin.test.js`（35 项 Node 测试）、`docs/CORE_HTTP_API_CONTRACT.md` | Go Core 启动后可直接作为黑盒契约验收基准，验证与现役 DSH 插件 100% 互通 |
