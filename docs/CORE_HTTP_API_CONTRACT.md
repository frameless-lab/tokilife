# Feiyu Core HTTP API v1

V1-002 的 DSH 对接契约。默认服务地址为 `http://127.0.0.1:7866`。适配端根据核实后的 DSH turn、step、hook 和回执语义选择调用入口、生成稳定请求 ID，并将 DSH 的实际接收结果转成下面的状态操作。

契约文档修订 `v1-r2`，HTTP 路由和字段仍为 v1。

## 身份与状态

健康、评估及 Delivery 请求携带 `Authorization: Bearer <token>`。凭证由服务端配置映射到唯一 `owner_id`，并授权其角色范围。状态键为 `(character_id, owner_id)`，会话 ID 不参与隔离。缺少或无效凭证返回 `401`，显式提交其他所有者 ID 返回 `403`，未授权角色或不可见的 Delivery 返回 `404`。

## 接口

| 方法与路径 | 请求和结果 |
| --- | --- |
| `GET /healthz` | 就绪时返回 `200 {"ok": true}`，服务状态不可用时返回 `503`。 |
| `POST /v1/life/evaluate` | 输入必填的 `character_id`、`request_id`，以及可选的 `user_text`（默认空串）、`allow_media`（默认 `true`）、`include_verified_local_path`（默认 `false`）。可选 `owner_id` 仅用于校验调用方的预期身份。 |
| `GET /v1/characters/{character_id}/owners/{owner_id}/media/{item_id}` | 请求评估结果中的完整签名 URL。用 GET 取媒体字节，签名有效时可省略 Authorization。 |
| `GET /v1/deliveries/{delivery_id}` | 查询状态。 |
| `POST /v1/deliveries/{delivery_id}/confirm` | DSH 明确接受图片消息后确认。无请求体。 |
| `POST /v1/deliveries/{delivery_id}/release` | 确认未投递时释放，例如图片加载失败且未调用 DSH 消息接口。无请求体。 |
| `POST /v1/deliveries/{delivery_id}/unknown` | DSH 是否接受无法确定时标记，例如消息提交超时。无请求体。 |

以下请求评估一次自拍意图。

```json
{
  "character_id": "demo",
  "request_id": "example-request-01",
  "user_text": "发张自拍",
  "allow_media": true
}
```

评估返回 `ok`、`room`、`time_slot`、`daily_outfit`、`activity`、`active_event`、`scene_tag`、`item_id`、`media_type`、`is_sticky`、`message` 和 `prompt_context`，以及下表中的发送字段。素材为空等错误结果中，`scene_tag` 可以缺省。

| 字段 | 语义 |
| --- | --- |
| `should_send_image` | 为真时已创建一次发送预留，实际投递由宿主负责。 |
| `delivery_id` | 预留的持久化 ID，无预留时为 `null`。调用方将它视为不透明标识。 |
| `media_url` | 当次临时展示或下载用的带签名相对 URL，无预留时为 `null`。拼接可达的 Core 服务 origin，保留原始编码与查询参数。 |
| `verified_local_path` | 同机可信模式可写入 DSH 历史的绝对文件路径。只有显式请求、当前所有者获授权、有预留且媒体通过校验时才返回，其他情况为 `null`。 |
| `blocking_delivery_id` | 当前键已有未决投递而禁止新预留时返回该 ID，其他情况为 `null`。 |

每次评估以 `(character_id, owner_id, request_id)` 去重。调用方为每次逻辑评估生成稳定且唯一的 ID，网络重试沿用原 ID 和原输入。首次返回头 `Idempotency-Replayed: false`。重放返回首次响应体和 `Idempotency-Replayed: true`，包括原签名时效与原 `delivery_id`，重放本身不授权再发图。有效请求字段内容变化返回 `409`，默认值显式或省略的含义相同。旧请求需核对投递状态时使用 Delivery 查询。

`allow_media=false` 仍允许引擎推进状态和生成文字上下文。没有可用素材时返回 `200`、`ok=false`。Core 超时、离线或错误时，调用方继续原聊天，并省略本次 Core 上下文及附件。如果已尝试向 DSH 发送图片而结果不明，遵循 UNKNOWN 规则。

## Delivery 生命周期

| 状态 | 含义与可执行操作 |
| --- | --- |
| `RESERVED` | 评估已预留图片，尚未更新发图冷却。可确认、释放或标记 UNKNOWN。 |
| `UNKNOWN` | 接收结果不明。保留预留，阻止同键再次开出发图预留。只有从 DSH 取得明确接收或明确未接收的证据，才能确认或释放。 |
| `CONFIRMED` | DSH 已接受图片消息。首次确认更新对应模式的历史，只有日常新图更新日常冷却。此状态不表示用户已经阅读。 |
| `RELEASED` | 已确认未投递，释放预留。冷却未被该预留消耗。后续独立请求可重新评估。 |

操作返回 `delivery_id`、`character_id`、`request_id`、`item_id`、`status` 和 `updated_at`。重复提交相同状态操作返回已有状态和时间戳，终态之间的冲突转换返回 `409`。状态与请求回执、Delivery 记录一次提交。预留无自动释放计时，客户端重启后应先查询和核对未决状态。对 UNKNOWN 或丢失评估响应的场景，插件不得根据重放响应自行重新发送。

## 图片传输与聊天历史

| 模式 | 选择条件 | DSH 聊天历史 |
| --- | --- | --- |
| **同机本地持久化** | DSH 和 Core 共用文件系统、会话留在受信本机，且当前所有者配置 `trusted_local_paths: true`。评估时显式传 `include_verified_local_path: true`。 | 优先将返回的 `verified_local_path` 写入 DSH 支持的本地图片引用。DSH 的 Markdown 渲染链负责转为 `dsh-app://app/api/file?path=…`。刷新或重启后，仍可由 DSH 读取原文件，条件是文件继续保留在同一路径、可读且符合 DSH 渲染限制。 |
| **临时远程媒体** | 调用方无法共享 Core 的本地文件系统，或仅需当次预览；省略 `include_verified_local_path` 或显式传 `false`。媒体客户端须能访问 Core 的受控服务入口，Core 的默认回环地址只在本机可达。 | `media_url` 用于临时展示或下载。DSH 持久化的 `assistant/message` 只会保留原引用。若直接把签名 URL 写入历史，过期后重新请求将返回 `403`；永久历史中应仅保存已由宿主留存的持久附件引用，没有持久附件时保留文字。 |

**同机校验与留存。** Core 只从角色注册的原图库和 Feiyu 自管生成图库取得图片，校验规范路径、根目录归属、链接和实际图片格式。未获本机路径授权却显式请求该字段时返回 `403`。路径校验发生在返回时；受信适配端在落盘引用前只接收此字段，并按当前允许的素材根目录二次校验。Core 不接收任意本地路径，不返回 `raw_media_path`。本地历史引用不随 Core 重启或媒体签名过期而失效，后续仍依赖原文件留存和 DSH 的本地读权限。删除、搬移、替换素材或跨机打开会话时，原路径无法保证呈现原图。需要独立于图库留存周期的历史时，由宿主先保存一份持久附件，再持久化该附件引用。

**临时 URL 时效。** 签名绑定角色、所有者、资产 ID、Delivery 和到期时间，默认 120 秒，部署可配置为 1–600 秒。普通 Webview 图片请求可直接用完整 URL 作 `src`；若请求附带凭证，身份也必须与签名一致。签名无效、过期或身份不符返回 `403`，资产不存在、文件无效、Delivery 已释放或处于 UNKNOWN 时返回 `404`。`CONFIRMED` 不延长签名时效。重放评估保留最初的 URL，Delivery 查询只返回投递状态。远程历史如需永久图片，最小扩展在宿主侧，须在签名有效时下载并保存为持久附件；本修订不增加续签端点。

**降级与对账。** 同机持久化模式未取得可读校验路径时，可在明确不会写进历史的预览通道使用临时 URL。若不存在适用通道且确定未投递，调用 release 并继续文字聊天。已尝试向 DSH 投递而接收结果不明时，调用 unknown 并保留预留等待对账。已经接受的图片后来加载失败时，继续保留 `CONFIRMED`；不因预览过期、刷新失败或素材移除再次投递。

启动、凭证配置和两种目录扫描方式见项目根目录 `README.md` 的「独立 Core HTTP 服务」。

## 衣橱与场景优先

在原 evaluate 请求上增加可选 mode。不同模式必须使用不同 request_id，同一请求重试复用原 ID。

| mode | 输入及行为 |
|---|---|
| wardrobe | 只查询 outfits（可试穿）与 wearable（当前可正式选定）。不预留图片。 |
| try_on | outfit_hint 接受清单 ID、中文名、别名。省略时优先展示近期未试穿的款式。返回 outfit_id、attempt_count、fatigue_level、remaining、limit_reached、changes_daily_outfit。试穿图是展示照，不表示角色改变当前活动。 |
| wear | 明确要求正式换装。按 ID、别名或“这套”选择，后者取窗口内最后一次已确认试穿。仅接受当前时段有居家静图的 daily 穿搭，成功时更新主穿搭，不自动发图。 |
| scene | 先按 scene_hint 与当前时段过滤，再核对 outfit_hint 和穿搭锁定。无匹配返回 scene_unavailable 或 outfit_unavailable，无图片。已配试衣镜的 mirror 请求归入试穿。 |
| daily | 常规生活照，传入场景或穿搭提示时进行严格匹配。无 mode 时可识别常用中文试穿、衣橱和正式换装意图。 |
| context | DSH 生成文字上下文时的预读，不修改生活状态，不占用投递。 |

试穿时仅将 prompt_context 用于角色表达。次数、等级、剩余额度、重试时间和日常穿搭状态保留在结构化字段中，宿主无需追加到模型上下文。识别到明确试穿请求时，context 预读等待工具返回画面，避免同时注入日常场景。重发沿用旧照，超额时只提示自然婉拒。

每个角色的配置项见 config/core_service.example.json。try_on_minutes / try_on_limit 默认 120 / 3。photo_window_minutes / photo_limit 默认 35 / 2。按角色和用户分别持久化。试穿仅计窗口内已确认的图片，预留时展示本次确认后的预计次数。第 1 至 3 次返回等级 1 至 3，由宿主人格决定表达。超额时返回 limit_reached 和 retry_after_seconds，不分配 delivery_id。重发、释放或重复确认不重复计数。UNKNOWN 仍须核实，共用的在途投递互斥锁保持有效。日常额度独立于场景与穿搭，切换不会清零。

清单 items 登记日常照片。try_on_items 登记试穿专用全身照，每条包含 scene_tag=mirror、mode=try_on、tags 含 mirror 与 try_on、outfit、outfit_name、aliases。也兼容 items 中显式标记的试穿图。outfit_type 取 daily、scene_only、try_on_only。后两者不接受正式换装。excluded_paths 保留退役文件的相对路径，避免重扫时重新纳入。
