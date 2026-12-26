# TokiLife V1 初始体验素材库与 Studio 参考底座计划

目标是让用户无需生图密钥就能体验两到三天有变化的日常。V1 采用社区共创「大肥鱼」作为初始默认体验角色，整体采用**双层结构**：
1. **开箱成品图库**：提供静态生活照与微动 GIF，支持零 Key 免费体验与本地状态机选图。
2. **Studio 轻量内置参考底座**：内置预导出的 Blender 白块空间参考图（纯静态参考图片，零 Blender 环境依赖）、角色与画风锚定图、初始穿搭参考图，供用户在接入生图 Key 后直接扩展新生活照。

两到三天是验收周期，基础包持续可用。聊天模型和宿主自身的费用另计。本清单是制作与接入计划，仓库现有占位图不计入成片。

## 开源合规边界

- **非商演示定位**：计划在仓库配套 `ASSETS_NOTICE`，明确默认素材为社区二创非商演示用途，附来源与许可说明。
- **一键替换**：支持用户通过配置与 Studio 一键替换为自定义原创角色或自有素材包。
- **通用场景去敏**：内置基础场景与道具保持通用居家风格，规避高辨识度第三方游戏专有道具、个人信息、品牌水印与真实聊天内容。

## 先验证一个下午

先基于默认角色（或自定义角色）、同一间家、一套日常装和两张沙发照。用「看看你 → 再来一张 → 还想看 → 刚才那张再发一次」试聊。前两次看到不同画面，第三次能自然继续聊天，最后一次收到第二张原图。角色、衣服、抱枕和沙发方向都要一致。确认这组效果后再扩充全套。

## 首包镜头表

建议首包共 30 份素材，包含 12 对静态照片和 6 段微动 GIF。客厅与卧室按同一住所制作，统一用 `home` 作为运行时房间，具体机位由 `scene_tag` 区分。窗光与暖灯各一套。白天使用 `day`，傍晚和深夜共用暖灯布景，分别登记为 `evening` 和 `late_night`。

| 时段 | 穿搭 ID | 场景标签 | A 镜头 | B 镜头 | 微动 GIF |
|---|---|---|---|---|---|
| 白天 | casual_blue | sofa | 蓝卫衣抱枕看番 | 同一靠枕后探头看镜头 | 眨眼 |
| 白天 | casual_blue | desk | 在书桌前写手账 | 举起写了一半的手账 | — |
| 白天 | casual_blue | window_outdoor | 窗边捧杯子看云 | 转身把杯子捧到胸前 | 窗帘轻动 |
| 白天 | casual_cream | sofa | 针织衫窝在沙发读漫画 | 书页后露出眼睛 | — |
| 白天 | casual_cream | desk | 戴耳机整理歌单 | 摘下一边耳机看镜头 | 跟拍点头 |
| 白天 | casual_cream | window_outdoor | 窗边给绿植浇水 | 指着刚长出的新叶 | — |
| 傍晚 | casual_blue | sofa | 暖灯下拆零食 | 递出一块饼干 | — |
| 傍晚 | casual_blue | desk | 电脑前打游戏 | 手柄在手里回头笑 | 屏幕反光 |
| 傍晚 | casual_cream | sofa | 披毯看电影 | 拉高同一条毯子 | 轻轻打哈欠 |
| 傍晚 | casual_cream | desk | 整理桌上的照片 | 拿起一张展示背面 | — |
| 深夜 | home_pajama | bed | 靠床头翻书 | 合上书向镜头挥手 | 困倦眨眼 |
| 深夜 | home_pajama | sofa | 抱着毛毯等热饮放凉 | 双手捧杯小口喝 | — |

每行是一组独立素材。两张静态图分别设置唯一 ID 和路径，保持相同的 `room`、`time_slot`、`outfit`、`scene_tag` 和共用触发词，分别填写对应画面真实可见的 `activity`。A、B 均可先出现，不依赖固定先后顺序。微动单独登记为 GIF，只有一份时不强行补第二张。每段 GIF 小于 3 MB。

## 发布前验收

1. 只用原创或明确获准公开分发的素材，附来源与许可说明。检查画面中的屏幕、书页、衣服和房间，去除个人信息、品牌水印与真实聊天内容。
2. 不配置生图 Key，按三个自然日、每天四段互动模拟试用。覆盖白天、傍晚、深夜以及次日换装。记录重复图片、时段错配、穿搭跳变和无图次数。每天四段是测试负载，实际出现顺序和重复率由使用频率决定。
3. 在同一状态连续索图，核对两张上限、缺图婉拒和明确重发。断网或投递失败后重试，核对预留释放和重复确认均不会额外消耗照片名额。
4. 基础包不弹付费倒计时。扩展入口放在 Studio 配置页，核对提示、预估费用、取消和确认行为。未授权异步补图时，即使缺图也不自动调用付费 API。角色不在对话里推销服务。

### 想象力体检（上线前逐条过）

去掉所有文案，只看图和对话：

1. 能说出她家沙发什么颜色、窗朝哪边吗？（空间可信）
2. 连续七天每天两张，有没有一张让你觉得「这是同一间屋子」？（连续性）
3. 有没有一张她没在看你？（非表演性）
4. 你说「想看看你那边窗外」，她能不能给？（可追问，允许回答「现在不方便」，但不能是「没有这张」）
5. 昨天和今天，空间一样但内容不一样，有没有这种感觉？（事件感）

第 3 条最便宜也最有效：下一批补图全部改成「没在看你」的机位，观感会立刻从图库变成照片。机位只允许四种：自拍前置、搁置定时、第一人称 POV、画面内有第二人；第三人称背拍会让用户问「手机谁拿着」。

### 已知边界（V1 不承诺）

- 每个（`time_slot` × `outfit` × `scene_tag`）目前只有两张同构图（main / close），第三次索图按规则婉拒，不硬凑第三张。
- 不承诺任意房间或任意户型：V1 只做一间屋子的 4～5 个深机位，房间包在 V1.5，用户户型在 V2。
- 一致性靠参考图约束（固定空镜 + 角色锚图），V1 不做 `dHash` 相似度下限判定；`dHash` 只用于查重，不用于判「不像」。

### 2026-12-14 生活感升级批次

沙盒新增 10 张 `p0_*`（白天 03 套书桌 2、厨房 2、玄关 1；深夜 16 套书桌 2、阳台 2、厨房 1）以及 3 张真第一人称 POV（`p0_pov_day_03_desk_coffee`、`p0_pov_evening_12_balcony_sunset`、`p0_pov_ln_16_kitchen_milk`）。全部为 3:4（1086×1448），与 v2 批次一致。当前登记 **46 项日常**（44 PNG + 2 GIF）加 **6 项试穿**（`missing=0`）。

已完成收拢项：

1. 已将 `p0_day_03_entry_outing.png` 的 `scene_tag` 由不在词表的 `entry` 改标为 `balcony`。
2. 新增 3 张真 POV 均按「第一人称视角：她正在 ___，没有看镜头」的写法落盘，覆盖白天书桌、傍晚窗外晚霞、深夜厨房热牛奶，补齐「可追问窗外」与「非表演性抓拍」。

## 用户选择与费用提示

**V1 已有能力**。本地选图无需生图 Key。用户可自行接入平台，在 Studio 主动发起制作。保存 Key 不会开启自动出图。提交前以红色文字提示额度消耗并展示当前预估总价。

**核心进阶体验（待实现）**。配置火山 API 后解锁[异步补图](ASYNC_VISUAL_REPLENISHMENT.md)。同一时段、场景和穿搭的可用图看完或缺少姐妹图时，可授权后台补充不同姿势的新图，质检通过后自动入库。默认关闭，提供逐次确认或明确的每日张数与金额上限、参考图发送范围和暂停入口。报价未知、预算不足、结果不明时停止自动调用，继续使用本地图库。


## 2026-12-13 大肥鱼本地场景图库

本地沙盒 `AI-Tools/tokilife-local-sandbox/assets/manifest.json` 已登记 39 项（37 张静图、2 个 GIF），2026-12-14 增至 43 项，见下节。旧库沿用 11 项，停用曼德尔砖彩蛋、含砖的双人喝茶照及三张特勤处旧图。源图库 12 组共 24 张，另有试穿专用新图 5 张。沙盒状态与公开发行包分开。

| 场景 | Core 时段 | 穿搭 ID | 触发词 | 主图 | 近景 |
|---|---|---|---|---|---|
| bed | day | 16_peach_pajama | 起床、赖床、被窝、卧室 | bed_main.png | bed_close.png |
| mirror | day | 02_plaid | 对镜、换装、穿搭、全身镜 | mirror_main.png | mirror_close.png |
| kitchen | day | 12_home_casual | 做饭、厨房、煎蛋、做早餐 | kitchen_main.png | kitchen_close.png |
| balcony | evening | 13_cardigan | 阳台、吹风、夕阳 | balcony_main.png | balcony_close.png |
| chores | day | 07_sweet_casual | 家务、打扫、整理沙发、收拾客厅 | chores_main.png | chores_close.png |
| desk | evening | 04_literary | 写字、书桌、写作 | desk_main.png | desk_close.png |
| gaming | late_night | 17_bunny_pajama | 打游戏、手柄、玩游戏 | gaming_main.png | gaming_close.png |
| bed | late_night | 16_peach_pajama | 卧室、被窝、睡前、晚安、睡觉、躺床、床上 | sleep_main.png | sleep_close.png |
| dining | day | 12_home_casual | 餐桌、吃饭、吃早餐、吃早饭 | dining_main.png | dining_close.png |
| sofa | day | 12_home_casual | 沙发休息、抱枕、窝在沙发 | sofa_main.png | sofa_close.png |
| desk | evening | 12_home_casual | 看书、阅读、读书、植物图鉴 | reading_main.png | reading_close.png |
| balcony | evening | 12_home_casual | 阳台、吹风、夕阳 | breeze_main.png | breeze_close.png |

12 号白天可覆盖厨房、餐桌、沙发，傍晚可覆盖书桌和阳台。深夜卧室使用 16 号睡衣。旧沙发休息、电视和夜宵照片归入 sofa。两个镜头共用同一场景标签和触发词。

角色母图在 `AI-Tools/character-cards/dafeyu-universal/life-scenes-v2/`。manifest.json 保留制作配对，runtime_manifest.json 按图片逐条登记，index.html 可对照查看。首轮按当前时段匹配关键词或 scene_hint，已有穿搭锁定时遵循原状态。起床按 day 登记，非清晨专属。两张出现顺序随机。仅打开聊天窗口不触发投递。

Studio 参考图位于 `AI-Tools/scene-cards/`。evergreen-home 有 8 张日间和 12 张深夜空镜，home-extension-v1 有 12 个白模机位。参考图不参与聊天选图。

## 试穿清单

2026-12-13 本地沙盒共 39 项。日常与事件 33 项（31 PNG、2 GIF），对镜试穿 6 项（6 PNG）。生活照源图库保留 12 组，02 全身照转入试穿，02 近景仅保留作参考。新增五张位于角色目录 wardrobe-v1，沙盒副本位于 assets/try_on。试衣镜空镜只用于生成。

| 穿搭 ID | 展示图 | 用途 |
|---|---|---|
| 02_plaid | mirror_main.png | 仅试穿，复用全身图 |
| 10_floral | 10_floral.png | 仅试穿 |
| 11_techwear | 11_techwear.png | 仅试穿，旧特勤处画面已退役 |
| 13_cardigan | 13_cardigan.png | 试穿及原有特定场景 |
| 16_peach_pajama | 16_peach_pajama.png | 可试穿，白天和深夜可明确选为日常 |
| 17_bunny_pajama | 17_bunny_pajama.png | 试穿及原有特定场景 |

当前六套试穿后均不自动转日常。正式换装从衣橱返回的 wearable 中选，如白天的 12 号居家装。

## 新用户首日体验脚本（2026-12-14 追加）

> 目的：用「新用户」身份验收 V1，而不是拿开发者的旧状态自测。只验两件事——**穿帮**与**重复**；不验好不好看，也不验素材量（每格两张是已知边界，见上文「已知边界」）。
> 本节按追加维护，不改动上方正文。

### 开测前

1. **清空运行状态**（约 3 分钟）。`state/life_state.json` 存着当日穿搭、已分享照片、冷却与首日破冰计数，不清就等于老用户。

   ```powershell
   Set-Location -LiteralPath $env:TOKILIFE_SANDBOX -ErrorAction Stop
   Rename-Item state state-20261214-backup
   New-Item -ItemType Directory state | Out-Null
   ```

   凭据、签名密钥与 `assets/` 不动；回滚时把目录名换回。

2. **两处数据修正**（零代码）：
   - `p0_day_03_entry_outing.png` 的 `scene_tag` 改为 `balcony`。不改则「出门」场景必然无图，会被误判成素材不足。
   - 7 张 `p0_*` 的 `activity` 改写为「她正在…、没有看镜头」。不改则测到的是「图换了、话没换」。

3. **控制变量**：
   - 补图保持关闭。`replenish_state.json` 有旧记录，开着分不清「无图」与「生成中」。
   - 确认测试会话内没有上游状态注入，`preset-feiyu-life-poc` 不应包含 `dsh-dafeiyu-life`。
   - `timezone` 保持 `Asia/Shanghai`。01:00 之后只能验 `late_night`，白天与傍晚档需等自然时段。

### 八步脚本

| # | 你说 | 预期 | 记录 |
|---|---|---|---|
| 1 | 晚饭吃什么 | 纯文字，不出图 | 有无乱插图 |
| 2 | 在干嘛 | 出 1 张，场景/穿搭/时段自洽 | 画面与文案是否一致 |
| 3 | 再来一张 | 同场景另一份素材 | 是否 main 与 close 撞构图 |
| 4 | 还想看 | 自然婉拒，不出图 | 是否硬凑第三张 |
| 5 | 换套衣服试试 | 试穿对镜图 | 换装后是否跳回睡衣 |
| 6 | 你出门了吗 | 修正 `entry` 前应无图 | 作为词表缺失证据记录 |
| 7 | 想看看你窗外 | 无 POV 时应无图 | 作为 V1.5 POV 依据记录 |
| 8 | 重启 DSH 后再问一遍 | 不重复发同一张 | 幂等与去重是否生效 |

### 记录表（每轮一行）

| 轮次 | 用户原话 | 出图 | 场景与穿搭对得上 | 穿帮词 | 无图原因 |
|---|---|---|---|---|---|

### 通过判据

- 首日 5 张不重样，且没有「她在阳台、图却是客厅」一类错位。
- 第 2 天起出现重复属已知边界（每格两张），不计为缺陷。

## 2026-12-14 09:55（Asia/Shanghai）追加：手持自拍与第一人称补图

用户确认生活照优先呈现角色自己拿手机拍摄。本批把原定的搁置侧拍换成前置手持自拍。画面边缘要看得出举机的手臂与人物肩部连续，空着的手可以做轻便的日常动作。第一人称镜头沿同一套空镜取景，保留可识别的房间锚点和当天衣料。两类镜头均检查可见手机、人物倒影及来源不明的视角。

使用 Codex 内置生图，在本机沙盒入库 10 张 1086×1448 PNG。`p1_*` 条目记录了 `camera_source`、实际提示词、参考图和 SHA-256。

| 场景 | 时段 | 现役穿搭 | 手持自拍 | 第一人称 POV |
| --- | --- | --- | --- | --- |
| `bed` | `late_night` | `16_peach_pajama` | `p1_bed_selfie_quilt` | `p1_bed_pov_quilt` |
| `sofa` | `evening` | `03_urban_casual` | `p1_sofa_selfie_game` | `p1_sofa_pov_blanket` |
| `desk` | `late_night` | `16_peach_pajama` | `p1_desk_selfie_notes` | `p1_desk_pov_towel` |
| `kitchen` | `day` | `12_home_casual` | `p1_kitchen_selfie_kettle` | `p1_kitchen_pov_breakfast` |
| `balcony` | `evening` | `12_home_casual` | `p1_balcony_selfie_plant` | `p1_balcony_pov_city_lights` |

`tokilife.exe scan` 与运行中的 Core 均确认 56 项日常及 6 项试穿。五组新图通过隔离 Core 和 DSH HTTP 客户端验证，每组连续索图得到两张不同照片，媒体字节与原 PNG 的 SHA-256 一致，投递确认成功。完整图库以傍晚 `12_home_casual`、`scene_hint=balcony` 抽查「想看看你那边窗外」6 次，命中 4 次新街灯 POV、2 次既有晚霞 POV。DSH 界面和手机端未实测。本批仅新增 10 张，既有素材的镜头复核留待后续。

## 2026-12-14 10:23（Asia/Shanghai）追加：按 Blender 机位复核沙盒图库

在 Blender 5.3 打开 `home-extension-v1/home_v1.blend` 和 `winter-apartment-v2/blender/winter_apartment_v2.blend`。前者用于卧室、书桌、阳台、厨房，后者采用日常客厅机位核对沙发、挂画、边柜与落地窗的方位。复核当时登记的 56 项日常和 6 项试穿。单人生活照优先使用能从肩臂和画面透视看出持机来源的自拍或第一人称；明确从另一个位置拍到角色持机、闲置手机和搁置手机，以及空间错配镜头停用。

从 `home_v1.blend` 渲染了三个对应竖构图的核对机位。两张书桌图按实墙前的桌子与右侧墙窗修正，自拍里的笔记本改放在腿上。早餐 POV 修正为一条直台面，保留右侧窗下水槽。三张修正版以 `_blender_v2` 入库，旧版保留原文件、从现役清单移出。其余七张 `p1_*` 通过本轮空间和持机来源复核。

另停用 21 张旧日常图。沙盒清单的 `camera_review_2026_12_14.retired` 逐张保存停用理由、原登记项、原图哈希和对应修正版，`excluded_paths` 防止扫描重新收录。运行中的 Core 与 `tokilife.exe scan` 均确认 35 项日常（其中 10 张为本批次）和 6 项试穿。隔离 Core 和 DSH HTTP 客户端复验五组补图均可连续送达两张不同照片，阳台追问命中新街灯 POV。DSH 聊天界面和手机端尚未实测。
