# Core HTTP 与 DSH 工具契约 · v1.2

[使用入口](../../README.md) · [状态与恢复](DATA.md) · [工坊与费用](STUDIO.md) · [运行与迁移](OPERATIONS.md)

## 从查图到发图

DSH 从可信会话取得绑定和权限，每次调用时复核。模型提供画面意图和工具返回的引用。即使工具暴露绑定角色字段，也不能用任意角色 ID 获得访问权。解绑或更换相册后重新搜索。管理票据、主体、会话引用、凭据、磁盘路径和成功证据均由可信端掌握。

|工具与权限|输入与默认值|结果和副作用|
|---|---|---|
| `album_search` · read | mode 默认 daily，另有 try_on、recall。可给 scene、outfit、time_slot、keywords。limit 默认 3，范围 1–10 | 返回候选摘要、匹配依据、会话历史与 candidate_ref。零命中可去掉关键词宽查一次，仍须满足原意。无预留、发送或生成。|
| `album_share` · deliver | candidate_ref 必填。用户明确要原图时另传同版本的历史 delivery_ref 作为 resend_of | 校验相册开关与额度，可能预留和发图。检查 status、evidence_level、reason 与 next_action。不能自动重发。|
| `album_request_image` · request_image | purpose 默认 daily，指定 scene 和 visual_intent。try_on 还需 outfit | 单独授权的异步申请，可能计费。不在本轮循环等待，完成后不自动分享。|

例如“上次窗边那张再发我”先按 recall 查当前会话。只找到相似图时先澄清。命中原版本后使用同次搜索的候选与历史投递引用。额度不足、授权失效、原件移除都不能改用通用生图或本地文件搜索绕过。

## Core v2 路由

以下 23 项按 [Core 注册函数](../../internal/server/server.go) 列出。管理服务的 `/manage/api` 与独立工坊的接口另行处理。HTTP 身份由服务配置和认证上下文确定，区分 admin 与 host。管理操作不得转交模型。每个操作的具体校验以对应处理函数为准。

|方法与路径|职责与写入边界|
|---|---|
|`GET /v2/me`|读取当前身份下可见的角色、相册及绑定信息|
|`POST /v2/characters`|创建角色，建相册另走 PUT|
|`PUT /v2/characters/{character_id}/album`|创建或按版本条件更新相册设置|
|`GET /v2/characters/{character_id}/album`|查询相册详情和策略|
|`POST /v2/me/binding-proofs`|申请身份绑定证明|
|`PUT /v2/me/bindings/{binding_id}`|建立、更新或撤销绑定及授权|
|`POST /v2/albums/{album_id}/photo-versions`|上传并登记照片版本，保留来源与用途|
|`DELETE /v2/albums/{album_id}/photos/{version_id}`|移除指定版本，恢复走回收站|
|`POST /v2/albums/{album_id}/photos/search`|只读查询、回忆和分页|
|`GET /v2/albums/{album_id}/photos/{version_id}/media`|管理员预览，不能代替投递|
|`PATCH /v2/characters/{character_id}`|管理端更新角色属性和封面|
|`DELETE /v2/characters/{character_id}`|管理端将角色移入回收站|
|`GET /v2/recycle-bin`|管理端列出可恢复对象|
|`POST /v2/recycle-bin/characters/{character_id}/restore`|管理端按删除批次恢复角色|
|`POST /v2/recycle-bin/photos/{version_id}/restore`|管理端恢复照片|
|`POST /v2/recycle-bin/purge`|管理端清除指定回收对象，执行前确认范围|
|`POST /v2/albums/{album_id}/deliveries`|创建投递预留，检查额度、历史和并发占用|
|`GET /v2/albums/{album_id}/deliveries`|查询投递记录与证据|
|`GET /v2/albums/{album_id}/deliveries/{delivery_id}/media`|领取本次投递的媒体|
|`POST /v2/albums/{album_id}/deliveries/{delivery_id}/outcomes`|报告结果，按证据推进状态|
|`POST /v2/albums/{album_id}/generations`|提交异步补图申请，可能占用预算|
|`GET /v2/albums/{album_id}/generations`|查询生成任务和恢复状态|
|`POST /v2/albums/{album_id}/generations/{task_id}/decisions`|管理员处理待核任务，记录决策|

### 请求与恢复

- 搜索的 must 表示硬条件，prefer 表示偏好，默认 purpose 为 daily、history 为 any、limit 为 3（1–10）。另可用 history、purpose、cursor、limit、recall。宿主传稳定 session_ref。相册管理视图或兼容查询省略会话时，不能据此推断当前对话的分享历史。翻页沿用同一组条件。详见 [搜索实现](../../internal/server/v2_search.go)。
- 创建投递传 version_id、session_ref 和 kind（daily、try_on、resend）。只有 resend 携带 source_delivery_id。缺少会话引用会被拒绝。遇到 stale_candidate 重新查证，delivery_pending 先查在途状态。reserved 仅为预留，handed_off 为宿主接管，confirmed 才表示渠道确认。unknown 要对账，released 不表示成功。参见 [投递校验](../../internal/server/v2_deliveries.go)。
- 生成请求中 must.scene_tag 必填，purpose 默认 daily。区分申请、任务查询与管理员决策。失败后先按原请求查任务。见 [生成接口](../../internal/server/v2_generations.go)。
- 对需要 Idempotency-Key 的操作，重试沿用原键、请求和条件头。异参冲突先核对既有结果。创建或修改按端点使用 If-None-Match 或 If-Match。版本冲突先重新读状态，不能盲覆盖。

|操作组|可信身份与过滤边界|恢复与防越权要点|
|---|---|---|
|healthz / R01|`GET /healthz` 校验 v1 owner；`GET /v2/me` 校验 v2 身份，未绑定 host 返回 `403 binding_required`|owner、manager、host Token 不可混用；认证失败与未绑定分开处理|
|R05 / R06|未绑定 host 申请绑定证明，manager 批准关联已有空间|证明默认 10 分钟有效，重放不再返回明文；创建用 `If-None-Match: *`，更新用 `If-Match`；`grants` 为全量集合，`scopes` 为 JSON 数组字符串|
|R09 / R10|搜索需 `read`，创建投递需 `deliver`；搜索省略 `session_ref` 仅作兼容全册视图，投递缺 `session_ref` 返回 `422`|`candidate_ref` 由宿主映射到 `version_id`；`expected_context_revision` 校验相册修订|
|R11 / R12 / R13|host 需 `deliver`；R11 列表对 host 按绑定范围过滤（管理员可查看授权相册全部投递），R12 按绑定/占用/租约，R13 另核对原会话与附件摘要|对账用 `request_key` 或 `delivery_id` 二选一；单查默认 `all`，普通列表默认 `pending`；**R11 不按 `session_ref` 过滤，严禁把同绑定列表或 host Token 直接暴露给前端或任意会话**；已接管后仅匹配摘要的 `attachment_rejected` 可释放|
|R14 / R15 / R16|R14 需 `generate`（或 `request_image` 别名），R15 需 `read`，R16 仅限管理员|R14 的 `must.scene_tag` 与非空 `visual_intent` 必填且不带 `session_ref`；按原键或授权相册任务号查询，插件自行限定会话可见范围|

## 兼容协议与健康检查

|方法与路径|职责与写入边界|
|---|---|
|`GET /healthz`|检查 Core 就绪状态，区分 200 和 503|
|`GET /v1/characters`|列出旧角色|
|`POST /v1/characters/active`|切换旧协议当前角色|
|`GET /v1/replenish/status`|查看旧补图状态|
|`POST /v1/replenish/config`|更新旧补图设置|
|`POST /v1/life/evaluate`|按角色与请求标识评估，可能预留媒体|
|`GET /v1/deliveries/{delivery_id}`|查询旧投递|
|`POST /v1/deliveries/{delivery_id}/confirm`|确认接收|
|`POST /v1/deliveries/{delivery_id}/release`|释放未交付的预留|
|`POST /v1/deliveries/{delivery_id}/unknown`|记录无法判定的结果|
|`GET /v1/characters/{character_id}/owners/{owner_id}/media/{item_id...}`|使用服务端签发的完整媒体 URL|
|`GET /v1/media/{opaque_id}`|按不透明引用读取媒体|

<a id="wardrobe"></a>

### 衣橱与场景优先

旧 evaluate 需要 character_id、request_id，user_text 默认空，allow_media 默认 true，include_verified_local_path 默认 false。明确对镜请求不降级为普通图。试穿只展示。wear 和预读 context 返回 life_simulation_removed。分享限额与缺图分开处理，不能把 photo_limit 当作付费触发条件。旧投递的 confirm、release、unknown 与 v2 的 outcomes 分别处理。

回归入口为 [会话隔离和共享额度](../../internal/server/v2_delivery_e2e_test.go)、[重发反例](../../internal/server/v2_delivery_resend_test.go) 和 [DSH 工具实现](../../adapters/dsh/src/plugin.js)。
