# DSH 安装、验证与回滚

## 首次安装

1. 解压与桌面平台、架构匹配的 TokiLife 安装包。在 DSH 中选解压后的 `bundle/`，其中直接包含 `package.json`、`cordis.patch.yml` 和平台二进制。Windows 的程序为 `bin/tokilife.exe`。
2. 在 DSH 用 `plugin_manager` 的 `install_bundle` 安装该本地目录。可把这句话发给 DSH 的助手，并替换目录路径。

   > 请用 plugin_manager 的 install_bundle 安装我解压到「bundle 的完整路径」的 TokiLife 插件。

3. 完全退出并重新打开 DSH。在「设置 → TokiLife」确认相册服务在线，在插件页确认一个 Host 和一个 Preset 组件。创建聊天时选「TokiLife 虚拟生活」。
4. 首次安装会在用户主目录下的 `.tokilife` 初始化私有配置、凭据、`assets/` 和 `state/`。npm 和 Windows ZIP 的 `bundle/` 都包含 `assets-sample/`。首次启动且图库为空时，插件会自动导入 37 张图片和 `manifest.json`。已有相册继续使用原来的图库，也可以在 Studio 中使用「加入素材库」导入自己的成片。
5. 发一句「想看看你现在的照片」或「试穿春日约会风」，确认文字和图片都能加载。样例图库使用现成图片，无需配置生图 Key。要自行制作，可在 Studio 的配方中选「导出制作单」，完成后加入素材库。自动记录新日常保持关闭，除非明确需要并确认计费。

旧 DSH profile 使用固定的包名 `@local/dsh-feiyu-virtual-life`、Host ID `feiyu-virtual-life-host` 和 Preset 行 ID `preset-feiyu-life-poc`。识别现有安装或回滚时使用这些 ID，界面显示名为 TokiLife。

公开版已发布到 npm（`dsh-tokilife`）。在 DSH 插件页的「添加插件」输入带版本的包名，或把安装指令发给 DSH 助手即可，无需解压。本地的解压安装仍可用于离线或源码构建。 [npm 发行准备与迁移说明](docs/PUBLISHING.md)

## 从源码准备 Windows 本地 bundle

在仓库根目录执行。Go 使用 [go.mod](../../go.mod) 声明的版本。Node.js 22 或更新版本用于包检查和测试。构建输出放在独立目录，便于验证首次安装路径。

```powershell
$bundleDir = Join-Path ([System.IO.Path]::GetTempPath()) ("tokilife-dsh-" + [guid]::NewGuid())
New-Item -ItemType Directory -Path (Join-Path $bundleDir "bin") | Out-Null

$bundleFiles = @(
    "package.json", "cordis.patch.yml", "index.js", "client.js", "src", "locale",
    "docs", "icon.svg", "config.example.yaml", "README.md", "INSTALL_AND_ROLLBACK.md"
)
foreach ($file in $bundleFiles) {
    Copy-Item -LiteralPath (Join-Path "adapters/dsh" $file) -Destination $bundleDir -Recurse
}
Copy-Item -LiteralPath LICENSE -Destination $bundleDir
Copy-Item -LiteralPath ASSETS_NOTICE -Destination (Join-Path $bundleDir "docs")
Copy-Item -LiteralPath assets-sample -Destination $bundleDir -Recurse

$env:CGO_ENABLED = "0"
$exe = Join-Path $bundleDir "bin/tokilife.exe"
go build -trimpath -buildvcs=false -ldflags="-s -w" -o $exe ./cmd/tokilife
if ($LASTEXITCODE -ne 0) { throw "TokiLife 构建失败" }

$env:TOKILIFE_TEST_EXE = $exe
node --test "adapters/dsh/test/*.test.js"
if ($LASTEXITCODE -ne 0) { throw "DSH 回归测试失败" }

npm.cmd pack $bundleDir --dry-run --ignore-scripts
Get-FileHash -LiteralPath $exe -Algorithm SHA256
$bundleDir
```

检查包清单含目标平台的二进制、bundle 清单与客户端文件。分发包只放公开文件，私有凭据、配置、运行状态和用户图库单独保存在本机。开发仓直接链接可继续使用 `config/dsh_runtime.local.json`。这类链接安装读取开发配置，首次安装验收应使用包副本和独立用户数据。

## 验证与排错

- **服务生命周期**。Core 和 Studio 默认只监听 `127.0.0.1:7866` 与 `127.0.0.1:7865`。空闲端口下启动 DSH，确认两个端口由同一个 Go 子进程监听。完全退出后确认它托管的端口释放。独立启动的 Core 或 Studio 由各自的启动方式管理。
- **相册待授权或 HTTP 401**。检查 Host 和 Preset 引用同一份 `credentialsFile`，并确认当前监听 7866 的实例加载相同的凭据。独立运行的旧实例也可能占用端口。先通过原启动方式停止该实例，再完全重启 DSH。现有凭据与图库可继续使用。
- **仅文字，无图**。为已有图库核对 Preset 的 `allowedAssetRoots` 或凭据中的 `assetsRoot`，再试一条明确索图或试穿。Core 暂不可用时，聊天应能降级为文字。
- **Android DSH Go**。连接运行 DSH 的电脑，在 Preset 中选 `host_file`，并确保会话工作区能读取图库。完整重启 DSH 后，请求一张新图并在手机打开，旧消息保留原链接。此模式会在 DSH 消息中保存图片的本机绝对路径，公开截图或导出记录前检查内容。Core 保持回环监听。
- **手机浏览器（含 iPhone Safari）**。用手机打开已配置且需要鉴权的 DSH 网页入口，连接运行 TokiLife 的主机。会话使用 `host_file`，由 DSH 主机读取并提供图片。请用一条新消息验收图片显示、放大和刷新后回看。TokiLife Core 继续监听主机回环地址，手机只访问 DSH 网页入口。当前已验证 Windows Edge 和 iPhone 尺寸的 Playwright WebKit，iPhone Safari 真机仍待验证。
- **DSH Go 思考与正文折叠差异**。DSH Go 按自己的设置折叠思考与工具过程；由于插件会在正文之后额外追加一个独立的图片步骤，DSH Go 会将同一轮中最后一步图片之前的对话正文也一并折叠进「思考/过程」区，不展开思考时默认只显示图片（点开即可查看完整对话正文；桌面端与网页端则平铺展示正文和图片）。TokiLife 在桌面和网页的「沉浸 / 心声 / 调试」模式不会同步到 DSH Go。如果当前模型提供「不思考」档位，可用于后续回复。 [DSH Go 外观设置](https://github.com/ccch1mneyyy/dsh-Go/blob/main/docs/guide/zh/09-appearance.md) · [模型与思考深度](https://github.com/ccch1mneyyy/dsh-Go/blob/main/docs/guide/zh/02-models.md)
- **Windows 的独立 Core 配置**。使用 `config/core_service.example.json` 时，其 `token_env` 与 `media_signing_key_env` 仍指向 `FEIYU_CORE_LOCAL_TOKEN` 与 `FEIYU_CORE_MEDIA_SIGNING_KEY`。按配置指定的名字注入已有凭据。Go 启动选项使用 `TOKILIFE_CONFIG` 等 `TOKILIFE_` 变量。

## 更新与回滚

1. 更新前备份当前 DSH profile 配置，保留上一个可用 bundle。记录当前版本、安装来源和自定义 Host / Preset 配置。用户的 `.tokilife` 配置、凭据和相册状态单独备份。
2. 卸载时，用 `plugin_manager` 的 `remove_bundle` 移除当前安装的包（公开发行版为 `dsh-tokilife`，历史开发包为 `@local/dsh-feiyu-virtual-life`），然后完全退出并重启 DSH。恢复旧版时，用 `install_bundle` 安装备份的旧包，恢复它需要的自定义 Host / Preset 配置。开发链接迁移可通过原包管理器重新指向原目录。
3. 在「设置 → TokiLife」确认唯一 Host、正确 Preset、相册在线，再验证一张本地照片。持续保留用户图库和状态目录。
