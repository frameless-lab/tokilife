# TokiLife · 朝夕见

**TokiLife · 朝夕见** 是聊天场景中的视觉相册插件。已有养鱼或作息插件管理宠物生活时，TokiLife 按上游提供的活动、场景与穿搭匹配和分享照片。独立使用时，内置基础规则提供时间、场景和穿搭信息。

同一用户与同一角色的多个会话共用相册和分享记录。对话上下文、人格与长期记忆由宿主或上游插件维护。详见[产品边界与两种使用方式](docs/FEIYU_LIFE_V1_SPEC.md#11-核心定位)。

**两种图库体验**。无需生图 Key 即可使用本地生活照和 GIF。Studio 支持主动制作，也可以导出制作单，在线下完成后入库。启用自动补图需在 Studio 配置生图服务并确认计费，生成结果入库后供后续对话使用。详见[异步补图产品约定](docs/ASYNC_VISUAL_REPLENISHMENT.md)。

![TokiLife Studio 深色主题，月夜画室显示在成片预览区](docs/screenshots/tokilife-studio-dark.png)

[查看浅色主题「海风与晴日」](docs/screenshots/tokilife-studio-light.png)

## 开始使用

在 DeepSeek Harness 中安装：

> 请用 plugin_manager 的 install_bundle 安装 `dsh-tokilife@1.0.0`，安装完成后告诉我是否要重启 DSH。

也可以在 DSH 插件页的「添加插件」里直接填写 `dsh-tokilife@1.0.0`。安装后请在插件列表启用 **TokiLife**（首次安装可能默认关闭），按提示重启 DSH，再新建「TokiLife 虚拟生活」会话。Core 和 Studio 由插件自动启动，使用已有图库不需要生图 Key。[npm](https://www.npmjs.com/package/dsh-tokilife) · [Release](https://github.com/frameless-lab/tokilife/releases/tag/v1.0.0)

Windows x64 离线安装：下载 [v1.0.0 Release](https://github.com/frameless-lab/tokilife/releases/tag/v1.0.0) 的 ZIP，在 DSH 中安装解压后的 `bundle/`，再把同包的 `assets-sample/` 导入空相册。想先试一张图，可以说「试穿鼠尾草绿开衫」。移动端通过 DSH Go 连接桌面 DSH 后，可按指南启用 `host_file`。[安装、样例导入与回滚](adapters/dsh/INSTALL_AND_ROLLBACK.md)

随包插画覆盖白天书桌、傍晚阳台、深夜床头灯 GIF 和试穿人台。大肥鱼二创图库由用户另行配置。软件采用 MIT 许可。 [素材出处与分发范围](ASSETS_NOTICE) · [软件许可](LICENSE)

[V1.0.0 发布说明](docs/RELEASE_V1.0.0.md) · [产品边界](docs/FEIYU_LIFE_V1_SPEC.md) · [后续路线图](docs/ROADMAP.md)

## AI 致谢

TokiLife 在开发过程中使用了 **OpenAI Codex**、**Gemini 4 Neon** 和 **DeepSeek**，协助方案讨论、代码实现、测试排查和文档整理。项目维护者负责审阅改动和发布。

## 目录结构

- `cmd/tokilife/` 与 `internal/`：V1.0 Go Core、Studio 和素材扫描命令。
- `core/`：历史 Python 核心与离线素材工具共用的模块。
- `config/`：生图驱动模板（`image_providers.example.yaml`）与外部穿搭别名模板（`outfit_aliases.example.json`）。
- `.agents/skills/`：脱敏双兄弟 Skill（上游 `character-card-builder` 角色卡工厂 + 下游 `virtual-life-pack-builder` 防撞景素材包工厂）。
- `adapters/astrbot/`：历史 AstrBot 桥接；与 Go Core 对齐排入 V1.1+。
- `adapters/dsh/`：V1.0 的 DeepSeek Harness (DSH) 适配层。
- `service/` 与 `tools/studio_webui/`：历史 Python 服务与工作台。
- `tools/`：素材目录扫描生成 `manifest.json`、云端生图与费用预估 CLI（`studio_gen.py`）、FFmpeg 高清微动 GIF 压制等离线工具脚本。
- `assets-sample/`：极简结构示例目录（不含海量真实素材与私有配置）。
- `docs/`：架构设计规范与里程碑文档。

<details>
<summary>历史 Python 核心、AstrBot 配置与离线工具</summary>

## 历史 Python 核心与 AstrBot 配置（`core/` & `adapters/astrbot/`）

- `core.LifeEngine` / `adapters.astrbot.AstrBotLifeAdapter` 支持外部注入配置，零平台硬编码：
  - `assets_dir`（AstrBot 插件配置项 `LIFE_ASSETS_DIR`）：由部署方配置的外部素材库根目录（含 `manifest.json`）。
  - `state_dir`：运行期 `life_state.json` 持久化目录（与素材目录物理隔离）。
  - `cooldown_minutes`（AstrBot 插件配置项 `LIFE_COOLDOWN_MINUTES`）：普通问询发图冷却分钟数，默认 `20`（显式索要自拍/动图或换装可绕过）。
  - `timezone`：时区，默认 `Asia/Shanghai`（`22:30`–`06:00` 自动切回 `home` 并锁定居家/睡衣）。

```bash
# 运行离线核心单元测试
python -m unittest discover -s tests -v
```

## 历史 Python Core HTTP 服务

需要 Python 3.10+ 和 [服务依赖](service/requirements.txt)。在已安装所需依赖的环境中也可直接运行。以下命令从项目根目录执行，`python` 使用当前虚拟环境的解释器。

```powershell
python -m pip install -r service/requirements.txt
Copy-Item config/core_service.example.json config/core_service.local.json
$env:FEIYU_CORE_LOCAL_TOKEN = python -c "import secrets; print(secrets.token_urlsafe(32))"
$env:FEIYU_CORE_MEDIA_SIGNING_KEY = python -c "import secrets; print(secrets.token_hex(32))"
python -m service --config config/core_service.local.json
```

示例角色读取仓内 `assets-sample/`。服务默认监听 `127.0.0.1:7866`，可以通过 `--port` 更改端口，使用一进程一 Worker。配置中的相对路径以配置文件所在目录为基准。每个所有者配置独立的 `token_env` 和角色授权。部署时从受控的本机凭证环境注入稳定的所有者凭证及 32 字节十六进制签名密钥，调用方只需要其所有者凭证。重启使用同一个 `data_dir`，可恢复状态、请求回执和 Delivery。沿用同一个签名密钥可让未过期的媒体 URL 在重启后继续有效。

用 `characters.<id>.assets_dir` 注册只读素材目录。`manifest_path` 可指向外置清单，清单中的图片路径仍相对原图库。显式清单优先；省略时依次读取 `data_dir/manifests/<id>.json`、原图库 `manifest.json`。选定的清单不存在时按现有规则回退 `album_manifest.json`。生成资产从 `data_dir/generated/<id>/manifest.json` 加载，和原图库资产合并。运行目录应与全部原图库独立，保持本机仅授权运维身份可写。

```powershell
python -m service --config config/core_service.local.json --scan demo
python -m service --config config/core_service.local.json --scan-generated demo
```

`--scan` 从原图库读素材并将清单写入 Feiyu 自管目录。要启用扫描产出的清单，可省略显式 `manifest_path`，或将其指向扫描产物。`--scan-generated` 扫描自管生成目录并在该目录内更新清单。支持 `<room>/<time_slot>/<outfit>/...` 格式，已有清单登记的其他结构仍可读取。扫描不调用图像生成服务。

可在另一个已注入相同所有者凭证的 PowerShell 窗口验证就绪：

```powershell
Invoke-RestMethod -Uri http://127.0.0.1:7866/healthz -Headers @{
    Authorization = "Bearer $env:FEIYU_CORE_LOCAL_TOKEN"
}
```

使用 `Ctrl+C` 停止服务。最小调用、投递确认与失败处理、签名 URL 和可信本机路径见 [Core HTTP API 契约](docs/CORE_HTTP_API_CONTRACT.md)。自动化 API 测试使用现有测试环境中的 `httpx`，从项目根目录运行 `python -m unittest discover -s tests -v`。

## 纯火山 Seedream 6 元档角色资产工作流

先按[参考图红绿灯](docs/SEEDREAM_CHARACTER_PIPELINE.md#参考图入口红绿灯)筛选输入。真人写实照、多人合照、严重糊图和违规或无使用授权的图片禁止进入流程。工具不兜底极端违规原图。

1. **定风格、洗正脸（阶段 0–1）**　复用默认原创画风锚。若原图已是干净的赛璐璐立绘，锚图可省略。用 5.5 输出 `1536x1536` 正面平视胸像，单独交人工确认。
2. **做角色立绘（阶段 2）**　用 5.5、`1280x1920 --transparent` 输出原生透明全身图，彻底覆盖旧服装，并固定兽尾等特征的永久去留。
3. **做空镜和生活图（阶段 3–4）**　5.5 精绘 Blender 白模空镜。柔光固定机位日常用 5.0-flash，只传透明立绘和 2D 空镜。坐卧、强方向光及同房间近景微侧特写用 5.5。坐沙发、上床等镜头明确写入「脱掉鞋履只穿袜子」。

实测 5.5 常规 ¥0.23/张、17–22 秒，原生透明 ¥0.30/张（多 ¥0.07）、60–90 秒（实测约 70 秒），5.0-flash ¥0.12/张、11–12 秒。复用锚图时，1 张正脸、1 张透明立绘、2 张精绘空镜、4 张常规日常和 2 张互动或特写首轮约 ¥1.93。¥6 可覆盖首轮及两套同配额返工。阶段分辨率、完整模型 ID 和提示词见 [6 元档工作流](docs/SEEDREAM_CHARACTER_PIPELINE.md)及[阶段模板](.agents/skills/character-card-builder/references/seedream-stage-prompts.md)。

第三方穿搭参考需取得相应授权。原图隔离在仓外，仅在 README 或 CREDITS 标注获准公开的出处。仓内的默认画风锚为原创资产。私有输入、制作产物和 API 密钥留在仓外。

## 离线工具用法（`tools/`）

### 1. 高清循环 GIF 压制（`tools/video_to_gif.py`）
将 Google Flow 导出的 720p/1080p 微动视频批量压制为 `< 3 MB` 的高清循环 GIF（双通道调色板 `palettegen=stats_mode=diff` + `paletteuse=dither=bayer:bayer_scale=5`，默认开启 `--pingpong` 正放+倒放无缝回环）：
```bash
python tools/video_to_gif.py path/to/videos_or_file --out-dir path/to/out_gifs
# 可选：关闭 pingpong、指定帧率/时长上限或手动指定 ffmpeg
python tools/video_to_gif.py clip.mp4 --no-pingpong --max-size 480 --fps 12 --max-duration 3.0
```

### 2. 素材目录扫描与清单迁移（`tools/scan_assets.py`）
按 `<assets_dir>/<room>/<time_slot>/<outfit>/<file>` 扫描静态图与 GIF，增量生成/更新 `manifest.json`（保留已有的 `activity`、事件自定义 `outfit` 与 `scene_tag`）：
```bash
python tools/scan_assets.py assets-sample
# 从旧版 album_manifest.json 导出 V1.0 迁移草案（只读不改源文件）
python tools/scan_assets.py --import-legacy path/to/album_manifest.json --out manifest_draft.json
```

### 3. 配置化云端多生图、批产断点续跑与离线验图（`tools/studio_gen.py`）
复制 `config/image_providers.example.yaml` 为被 Git 忽略的 `config/image_providers.local.yaml`，通过 `--config` 加载，并用环境变量提供凭证（如 `ARK_API_KEY`）。国内引擎默认 `proxy_mode: direct` 且关闭水印。

```bash
# 阶段 3B 批次离线预估，按驱动配置输出参考费用
python tools/studio_gen.py --config config/image_providers.local.yaml --provider volcengine_seedream --model doubao-seedream-5-0-flash-260915 --count 4 --ref-count 2 --size 1920x1080 --estimate-only

# 阶段 3B 批产，ref_images 依次为透明立绘、2D 空镜
python tools/studio_gen.py --config config/image_providers.local.yaml --provider volcengine_seedream --model doubao-seedream-5-0-flash-260915 --batch daily_shots.json --out-dir path/to/daily_out

# 只返工指定镜头，沿用模型和清单
python tools/studio_gen.py --config config/image_providers.local.yaml --provider volcengine_seedream --model doubao-seedream-5-0-flash-260915 --batch daily_shots.json --out-dir path/to/daily_out --only shot_02 --force

# 一键重建归档视图（校验报告 + 中文缩略图拼图 + 离线 HTML 验图画廊 + 可选刷新 manifest.json）
python tools/studio_gen.py --out-dir out_pack --rebuild-archive --scan-assets

# 零 API 余额人工网页端交接（导出 JSON + Markdown 制作单）
python tools/studio_gen.py --provider manual_handoff --batch shotlist.json --out-dir out_pack
```

</details>

## 脱敏双 Skill 生产工作流（`.agents/skills/`）

1. [上游角色卡工厂](.agents/skills/character-card-builder/SKILL.md) 依次交付经人工验收的正脸与透明全身立绘，并输出 `character_manifest.json`。
2. [下游防撞景素材包工厂](.agents/skills/virtual-life-pack-builder/SKILL.md) 消费角色清单、透明立绘与空镜，按 5 类独立 `scene_tag`（`bed` / `desk` / `kitchen` / `sofa <= 20%` / `window_outdoor`）生成 `shotlist.json` 与含内心 OS 图文反差的 `events.json` 草案，并衔接 `tools/scan_assets.py` 入库。

## 衣橱与对镜试穿

在支持工具调用的宿主里，可以先问“你有哪些衣服可以试穿？”，再说“试穿兔耳那套”“再换一件看看”。临时试穿不改变当天穿搭。只有明确选定并且当前时段有可用日常图，才会正式换装。试穿默认滚动两小时 3 次，日常默认 35 分钟 2 张。投递成功后计数。

[协议与清单字段](docs/CORE_HTTP_API_CONTRACT.md#衣橱与场景优先) · [沙盒镜头表](docs/V1_STARTER_PACK.md#试穿清单)
