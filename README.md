# TokiLife · 朝夕见

**TokiLife · 朝夕见** 是聊天场景中的视觉相册插件。已有养鱼或作息插件管理宠物生活时，TokiLife 按上游提供的活动、场景与穿搭匹配和分享照片。独立使用时，可按用户指定的画面条件查找相册里的照片。

V1.2 可以把已有的 DeepSeek Harness（DSH）会话绑定到角色相册。多个会话可以共用同一本相册，聊天记录、人格与长期记忆由宿主维护。查找和分享已有照片无需生图 Key。用户可以另行配置火山方舟，手动制作新照片或授权按需补图。

![TokiLife Studio 深色主题，月夜画室显示在成片预览区](docs/screenshots/tokilife-studio-dark.png)

[查看浅色主题「海风与晴日」](docs/screenshots/tokilife-studio-light.png)

## 开始使用

**V1.2.1 已正式发布**（[发布说明](docs/RELEASE_V1.2.1.md)）。可通过 [npm](https://www.npmjs.com/package/dsh-tokilife)（`dsh-tokilife@1.2.1`）或 [GitHub Release](https://github.com/frameless-lab/tokilife/releases/tag/v1.2.1) 获取 Windows x64 安装包。旧版 [V1.1.0](docs/RELEASE_V1.1.0.md) 使用旧版图库流程，升级前请先备份。

1. 在 DSH 的「插件 → 添加插件」输入 `dsh-tokilife@1.2.1`，或按[安装与回滚指南](adapters/dsh/INSTALL_AND_ROLLBACK.md)解压 Windows x64 安装包并添加 `bundle/`，启用 TokiLife 后重启 DSH。
2. 进入「设置 → TokiLife → 打开相册中心」。在「角色管理」新建角色相册，导入一张日常照片。已有旧版图库时，可先预览再确认导入。随包的 37 张样例图可供试用，安装不会替你授权或绑定会话。
3. 在「聊天接入」选中角色，调整并保存权限，在「最近会话」中绑定目标对话。要发图，还需允许分享并开启相册的分享开关。绑定的 DSH 会话需使用标准模式（`standard`）或未限制工具白名单的预设；DSH 纯聊天（`chat`）预设仅放行联网工具，会拦截相册工具并由插件给出受限提示。
4. 回到已绑定的会话，试试「找找上次在书桌前的照片，发一张给我」。未找到时可以继续聊天。申请补图需要单独授权，生成完成后不会自动发送。

[项目状态](PROJECT_STATUS.md) · [DSH 工具与权限](adapters/dsh/README.md) · [运行与迁移](docs/specs/OPERATIONS.md) · [接口](docs/specs/API.md) · [数据与恢复](docs/specs/DATA.md) · [工坊与费用](docs/specs/STUDIO.md) · [素材出处与使用范围](ASSETS_NOTICE) · [软件许可](LICENSE)

## 多个会话共用相册

授权给同一本相册的会话可以使用已有和新拍的日常照片。知道角色 ID 不会获得访问权限。照片在会话 A 发过后，A 再发同一版本需要走重发流程，会话 B 仍可以搜索并首次分享。相册永久保留各次投递记录，管理页的「已发送」表示历史上曾发送。对话记忆是否延续由宿主决定。

用户设置的日常分享次数按相册的滚动时间窗累计，每日补图张数和费用预算按相册时区累计。新开会话不会重置任何额度。

导出角色包会包含 01 正脸和 02 立绘参考图，分享 ZIP 前请确认这些图片可以交给接收方。导入后参考图仅用于生图，03、04 日常照保留描述和检索标签。新角色需要重新授权。

## 相册中心与生图工坊

本机默认使用三个回环端口。通过 DSH 打开**相册中心**（`127.0.0.1:7867`），在内嵌「生图工坊」选择目标相册并保存成片。**独立工坊**（`127.0.0.1:7865`）适合单独制作和批量处理，成片可再从相册中心导入。Core API 使用 `127.0.0.1:7866`。

| 阶段 | 火山方舟默认模型 | 输出规格与参考图 | 估算费用（公开刊例价） | 用途 |
| --- | --- | --- | --- | --- |
| 01 正脸锚图 | Seedream 5.5 旗舰 | `1536×1536`（2 张参考图） | 约 ¥0.23/张 | 确认五官与画风（保存为角色参考图，不参与聊天日常发图） |
| 02 全身透明立绘 | Seedream 5.5 旗舰 | `1280×1920`（2–3 张参考图） | 约 ¥0.23–¥0.28/张 | 确认穿搭与透明轮廓（保存为角色参考图，不参与聊天日常发图） |
| 03 第一人称自拍 | Seedream 5.5 旗舰 | `1200×1600`（2 张参考图） | 约 ¥0.23/张 | 3:4 竖屏，前置镜头近景，拍摄设备留在画框外 |
| 04 第一人称随手拍 | Seedream 5.5 旗舰 | `1200×1600`（2–3 张参考图） | 约 ¥0.23–¥0.28/张 | 3:4 竖屏，顺应空镜透视的不露脸 POV，以衣袖、手部与环境交代场景 |

四步主流程与聊天异步补图统一内置 **Seedream 5.5 旗舰（`doubao-seedream-5-5-261028`）**；估算费用按火山方舟 Seedream 5.5 公开刊例价实施「输入参考图 + 输出像素分档」动态计算：每张输入参考图 ¥0.05，输出图按单张总像素分档（`<= 261 万像素` ¥0.13/张、`261 万–463 万像素` ¥0.23/张、`> 463 万像素` ¥0.52/张）。**费用按火山方舟 Seedream 5.5 公开刊例价结合参考图张数与输出分辨率估算，实际扣费以火山引擎费用中心账单（含套餐包/代金券/折扣）为准。**

在相册中心「系统设置」中填写火山方舟 Key。默认内置模型 ID 为 `doubao-seedream-5-5-261028`，进阶用户可在「高级选项」中手动填写自定义接入点或模型 ID（自定义模型实际费用以服务商账单为准）。**「测试接口」会按所选模型发起一次收费的 1024×1024 真实生图（Seedream 5.5 无参考图估算 ¥0.13）。** 可以先测试未保存的配置，测试图仅在内存中校验，不落盘、不入库。非回环接入点必须使用 HTTPS。更换协议、主机或端口后，沿用已保存的 Key 需要确认目标地址，也可以重新输入 Key。测试通过后仍需手动保存。启用聊天补图还需配置[相册策略与授权](adapters/dsh/README.md)。

## AI 致谢

TokiLife 在开发过程中使用了 **OpenAI Codex**、**Gemini 4 Neon** 和 **DeepSeek**，协助方案讨论、代码实现、测试排查和文档整理。项目维护者负责审阅改动和发布。

## 目录结构

- `cmd/tokilife/` 与 `internal/`：Go Core、Studio 和素材扫描命令。
- `adapters/dsh/`：DeepSeek Harness 适配层。
- `config/`：Core、生图驱动和穿搭别名配置模板。
- `assets-sample/`：供初始化旧版图库和导入相册的样例照片。
- `tools/`：Windows 发行打包脚本。公开源码的构建和回归使用 Go 与 Node.js，无需 Python。
- `.agents/skills/`：角色卡和生活素材制作流程。

## 独立 Core HTTP 服务

DSH 默认托管本机服务。以下命令仅启动 Core 和独立工坊，相册中心由单独的管理服务提供。从源码运行时使用 [go.mod](go.mod) 指定的 Go 版本。在仓库根目录打开 PowerShell，首次启动可复制配置模板。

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

使用 `Ctrl+C` 停止服务。回归测试使用 `go test -mod=readonly . ./cmd/... ./internal/...` 和 `npm.cmd --prefix adapters/dsh test`。运行跨进程用例前，将 `TOKILIFE_TEST_EXE` 指向临时构建的可执行文件。素材扫描和旧工具的迁移边界见 [运行与迁移](docs/specs/OPERATIONS.md#migration)。调用与媒体投递见 [Core HTTP API 契约](docs/specs/API.md)。

## 参考素材与批量制作

工坊提供三张默认空镜和三套穿搭参考。参考库可预览 18 套穿搭与 24 张空镜，高清原图随独立参考包提供。使用前请核对[参考图要求](docs/specs/STUDIO.md#references)与[素材授权](ASSETS_NOTICE)，将个人原图和 API 密钥保存在仓外。

批量制作可参考[批次制作与费用](docs/specs/STUDIO.md)。其中的白模、固定机位与互动镜头使用单独的批次配置。工坊单图默认值见上表。

## 素材扫描与批次制作

Studio 的「批次 JSON」支持导入制作单和预估费用。成片可在工坊中查看、选择镜头重跑并加入图库。对遵循标准目录结构的新素材，也可在仓库根目录运行 Go 扫描器生成清单。

```powershell
go run ./cmd/tokilife scan "path/to/assets"
```

已有角色图库建议用 [按角色扫描](docs/specs/OPERATIONS.md#scan) 保留已登记的素材和自定义字段。

## 脱敏双 Skill 生产工作流（`.agents/skills/`）

1. [上游角色卡工厂](.agents/skills/character-card-builder/SKILL.md) 依次交付经人工验收的正脸与透明全身立绘，并输出 `character_manifest.json`。
2. [下游防撞景素材包工厂](.agents/skills/virtual-life-pack-builder/SKILL.md) 消费角色清单、透明立绘与空镜，按 5 类独立 `scene_tag`（`bed` / `desk` / `kitchen` / `sofa <= 20%` / `window_outdoor`）生成 `shotlist.json` 与含内心 OS 图文反差的 `events.json` 草案，再通过 Go 扫描更新旧图库清单。要在 v2 相册使用，需另行导入。

## V1 衣橱与对镜试穿（旧协议）

在使用 V1 衣橱接口的宿主里，可以先问“你有哪些衣服可以试穿？”，再说“试穿兔耳那套”“再换一件看看”。试穿只展示照片。对镜请求找不到符合条件的日常对镜照或对镜试穿照时，返回未命中，不会改发普通日常图。试穿默认滚动两小时 3 次，日常默认 35 分钟 2 张。投递成功后计数。

`wear` 和预读（prefetch）用的 `context` 均返回 `reason=life_simulation_removed`。Core 不执行正式换装，也不通过预读选图、预留投递或写入角色生活状态。宿主应从自身的会话和作息信息取得上下文。

[协议与清单字段](docs/specs/API.md#wardrobe) · [试穿检查](docs/specs/STUDIO.md#try-on)
