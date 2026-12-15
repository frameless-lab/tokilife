# TokiLife · 朝夕见

**TokiLife · 朝夕见** 是聊天场景中的视觉相册插件。已有养鱼或作息插件管理宠物生活时，TokiLife 按上游提供的活动、场景与穿搭匹配和分享照片。独立使用时，内置基础规则提供时间、场景和穿搭信息。

同一用户与同一角色的多个会话共用相册和分享记录。对话上下文、人格与长期记忆由宿主或上游插件维护。详见[产品边界与两种使用方式](docs/FEIYU_LIFE_V1_SPEC.md#11-核心定位)。

**两种图库体验**。无需生图 Key 即可使用本地生活照和 GIF。Studio 支持制作、验收和导入成片。启用自动补图需在 Studio 配置生图服务并确认计费，生成结果入库后供后续对话使用。详见[异步补图产品约定](docs/ASYNC_VISUAL_REPLENISHMENT.md)。

![TokiLife Studio 深色主题，月夜画室显示在成片预览区](docs/screenshots/tokilife-studio-dark.png)

[查看浅色主题「海风与晴日」](docs/screenshots/tokilife-studio-light.png)

## 开始使用

在 DeepSeek Harness 中安装：

> 请用 plugin_manager 的 install_bundle 安装 `dsh-tokilife@1.1.0`，安装完成后告诉我是否要重启 DSH。

也可以在 DSH 插件页的「添加插件」里直接填写 `dsh-tokilife@1.1.0`。安装后请在插件列表启用 **TokiLife**（首次安装可能默认关闭），按提示重启 DSH，再新建「TokiLife 虚拟生活」会话。Core 和 Studio 由插件自动启动。首次启动且图库为空时，会自动初始化随包的 37 张照片和试穿图，无需生图 Key 即可试「试穿春日约会风」。可在 Studio 替换或导入自己的照片。[npm](https://www.npmjs.com/package/dsh-tokilife) · [Release](https://github.com/frameless-lab/tokilife/releases/tag/v1.1.0)

Windows x64 用户可从 [v1.1.0 Release](https://github.com/frameless-lab/tokilife/releases/tag/v1.1.0) 下载 `tokilife-v1.1.0-windows-amd64.zip`，解压后在 DSH 安装并启用其中的 `bundle/`。首次启动且图库为空时，插件会自动导入随包图库。想先试一张图，可以说「试穿春日约会风」。移动端通过 DSH Go 连接桌面 DSH 后，可按指南启用 `host_file`。[安装与回滚](adapters/dsh/INSTALL_AND_ROLLBACK.md)

初始图库含日常照片、单人事件和试穿图。Studio 提供三张默认空镜和三张默认穿搭参考，并可连接单独解压的完整参考库。软件采用 MIT 许可。 [素材出处与分发范围](ASSETS_NOTICE) · [软件许可](LICENSE)

[V1.1.0 发布说明](docs/RELEASE_V1.1.0.md) · [V1.1 规划与状态](PROJECT_STATUS.md) · [产品边界](docs/FEIYU_LIFE_V1_SPEC.md) · [后续路线图](docs/ROADMAP.md)

## AI 致谢

TokiLife 在开发过程中使用了 **OpenAI Codex**、**Gemini 4 Neon** 和 **DeepSeek**，协助方案讨论、代码实现、测试排查和文档整理。项目维护者负责审阅改动和发布。

## 目录结构

- `cmd/tokilife/` 与 `internal/`：Go Core、Studio 和素材扫描命令。
- `adapters/dsh/`：DeepSeek Harness 适配层。
- `config/`：Core、生图驱动和穿搭别名配置模板。
- `assets-sample/`：首次启动可直接使用的聊天图库。
- `tools/`：Windows 发行打包和离线制作工具。
- `.agents/skills/`：角色卡和生活素材制作流程。

## 独立 Core HTTP 服务

DSH 安装版会自动启动 Go Core 和 Studio。从源码运行时使用 [go.mod](go.mod) 指定的 Go 版本。在仓库根目录打开 PowerShell，首次启动可复制配置模板。

```powershell
if (-not (Test-Path -LiteralPath config/core_service.local.json)) {
    Copy-Item config/core_service.example.json config/core_service.local.json
}
$rng = [Security.Cryptography.RandomNumberGenerator]::Create()
$secret = New-Object byte[] 32
try {
    $rng.GetBytes($secret)
    $env:FEIYU_CORE_LOCAL_TOKEN = [BitConverter]::ToString($secret).Replace('-', '').ToLowerInvariant()
    $rng.GetBytes($secret)
    $env:FEIYU_CORE_MEDIA_SIGNING_KEY = [BitConverter]::ToString($secret).Replace('-', '').ToLowerInvariant()
} finally {
    $rng.Dispose()
}
go run ./cmd/tokilife serve --config config/core_service.local.json
```

示例角色读取仓内 `assets-sample/`。Core 默认监听 `127.0.0.1:7866`，Studio 在 `http://127.0.0.1:7865`。可用 `--core-port`、`--studio-port` 调整组合服务端口。长期运行时，使用本机受控配置注入稳定的所有者凭证和签名密钥，并沿用同一个 `data_dir`。

用 `characters.<id>.assets_dir` 注册只读图库，相对路径以配置文件所在目录为基准。`manifest_path` 可指向外置清单，里面的图片路径仍相对图库。省略时优先读取 `data_dir/manifests/<id>.json`，其次读取图库里的 `manifest.json`。常规清单缺失时，Go Core 也可直接读取旧的 `album_manifest.json`。生成图从 `data_dir/generated/<id>/manifest.json` 合并加载。

在另一个已注入相同所有者凭证的 PowerShell 窗口，可执行：

```powershell
Invoke-RestMethod -Uri http://127.0.0.1:7866/healthz -Headers @{
    Authorization = "Bearer $env:FEIYU_CORE_LOCAL_TOKEN"
}
```

使用 `Ctrl+C` 停止服务。回归测试使用 `go test ./...` 和 `npm --prefix adapters/dsh test`。素材扫描和旧工具的迁移边界见 [Go 运行与旧架构审计](docs/GO_RUNTIME_AUDIT.md)。调用与媒体投递见 [Core HTTP API 契约](docs/CORE_HTTP_API_CONTRACT.md)。

## 纯火山 Seedream 6 元档角色资产工作流

先按[参考图红绿灯](docs/SEEDREAM_CHARACTER_PIPELINE.md#参考图入口红绿灯)筛选输入。真人写实照、多人合照、严重糊图和违规或无使用授权的图片禁止进入流程。工具不兜底极端违规原图。

1. **定风格、洗正脸（阶段 0–1）**　复用默认原创画风锚。若原图已是干净的赛璐璐立绘，锚图可省略。用 5.5 输出 `1536x1536` 正面平视胸像，单独交人工确认。
2. **做角色立绘（阶段 2）**　用 5.5、`1280x1920 --transparent` 输出原生透明全身图，彻底覆盖旧服装，并固定兽尾等特征的永久去留。
3. **做空镜和生活图（阶段 3–4）**　5.5 精绘 Blender 白模空镜。柔光固定机位日常用 5.0-flash，只传透明立绘和 2D 空镜。坐卧、强方向光及同房间近景微侧特写用 5.5。坐沙发、上床等镜头明确写入「脱掉鞋履只穿袜子」。

实测 5.5 常规 ¥0.23/张、17–22 秒，原生透明 ¥0.30/张（多 ¥0.07）、60–90 秒（实测约 70 秒），5.0-flash ¥0.12/张、11–12 秒。复用锚图时，1 张正脸、1 张透明立绘、2 张精绘空镜、4 张常规日常和 2 张互动或特写首轮约 ¥1.93。¥6 可覆盖首轮及两套同配额返工。阶段分辨率、完整模型 ID 和提示词见 [6 元档工作流](docs/SEEDREAM_CHARACTER_PIPELINE.md)及[阶段模板](.agents/skills/character-card-builder/references/seedream-stage-prompts.md)。

第三方穿搭参考需取得相应授权。原图隔离在仓外，仅在 README 或 CREDITS 标注获准公开的出处。仓内的默认画风锚为原创资产。私有输入、制作产物和 API 密钥留在仓外。

## 素材扫描与批次制作

Studio 的「批次 JSON」支持导入制作单和预估费用。成片可在工坊中查看、选择镜头重跑并加入图库。对遵循标准目录结构的新素材，也可在仓库根目录运行 Go 扫描器生成清单。

```powershell
go run ./cmd/tokilife scan "path/to/assets"
```

已有角色图库建议用 [按角色扫描](docs/GO_RUNTIME_AUDIT.md#素材扫描与旧清单) 保留已登记的素材和自定义字段。

## 脱敏双 Skill 生产工作流（`.agents/skills/`）

1. [上游角色卡工厂](.agents/skills/character-card-builder/SKILL.md) 依次交付经人工验收的正脸与透明全身立绘，并输出 `character_manifest.json`。
2. [下游防撞景素材包工厂](.agents/skills/virtual-life-pack-builder/SKILL.md) 消费角色清单、透明立绘与空镜，按 5 类独立 `scene_tag`（`bed` / `desk` / `kitchen` / `sofa <= 20%` / `window_outdoor`）生成 `shotlist.json` 与含内心 OS 图文反差的 `events.json` 草案，再通过 Go 扫描入库。

## 衣橱与对镜试穿

在支持工具调用的宿主里，可以先问“你有哪些衣服可以试穿？”，再说“试穿兔耳那套”“再换一件看看”。临时试穿不改变当天穿搭。只有明确选定并且当前时段有可用日常图，才会正式换装。试穿默认滚动两小时 3 次，日常默认 35 分钟 2 张。投递成功后计数。

[协议与清单字段](docs/CORE_HTTP_API_CONTRACT.md#衣橱与场景优先)
