# Go 运行与旧架构审计

公开安装入口使用 Go Core、Go Studio 和 DSH 适配层。Core 与 Studio 由同一个 `tokilife.exe` 托管，工坊页面和空镜随 Go 二进制内嵌。Windows ZIP 与 npm 包使用同一份 bundle 文件清单。

## 当前入口

| 用途 | 入口 |
| --- | --- |
| DSH 安装 | npm 包或 Windows ZIP 内的 `bundle/`，启用后由 DSH 托管服务 |
| Core 与 Studio 一起启动 | `go run ./cmd/tokilife serve --config config/core_service.local.json` |
| 只启动 Studio | `go run ./cmd/tokilife studio --port 7865` |
| 只启动 Core | `go run ./cmd/tokilife core --config config/core_service.local.json` |
| 回归 | `go test ./...` 和 `npm --prefix adapters/dsh test` |
| Windows 发行打包 | [打包说明](../adapters/dsh/docs/PUBLISHING.md) |

从源码启动所需的本地配置和凭证见 [README](../README.md#独立-core-http-服务)。直接运行已编译的程序时，将 `go run ./cmd/tokilife` 替换为 `tokilife.exe` 的路径。

## 素材扫描与旧清单

- 新图库按 `<room>/<time_slot>/<outfit>/<file>` 组织后，用 `go run ./cmd/tokilife scan "path/to/assets"` 写出图库内的清单。
- 按角色扫描用 `go run ./cmd/tokilife core --config config/core_service.local.json --scan demo`。替换 `demo` 为配置里的角色 ID，清单会写入 `data_dir/manifests/<角色 ID>.json`，已登记的原图库图片保留原路径。配置了显式 `manifest_path` 时，要使用扫描结果，需将其指向托管清单或移除显式覆盖。
- 生成图库使用 `go run ./cmd/tokilife core --config config/core_service.local.json --scan-generated demo` 刷新。目标生成目录需已存在。
- Go Core 可直接读取旧版 `album_manifest.json`。如需把旧版清单转换为可编辑的 V1 草稿，现有离线入口为 `python tools/scan_assets.py --import-legacy "path/to/album_manifest.json" --out "manifest_draft.json"`。有旧清单的库先转换并核对已有 ID 和描述，再做按角色扫描。

## 仍有用途的 Python 文件

审计时仓库跟踪了 39 个 `.py` 文件，另有一个旧托盘 `.pyw`。

| 位置 | 依赖与迁移边界 |
| --- | --- |
| `service/`、`tools/studio_webui/`、`tests/*.py` | 旧 HTTP 双服务、托盘入口和回归。现行运行与测试走 Go 与 Node。清理旧测试时需保留 Go 与 Node 共用的 `tests/fixtures/trigger_cases.json`。 |
| `tools/studio_gen.py`、`core/image_gen/` | Go Studio 支持批次 JSON、估价、任务记录、重跑和归档重建。无人值守 CLI、`--only` 按镜头筛选、独立 `gallery.html` 和人工制作单导出仍由旧 CLI 提供。依赖这些产物的生产流程需先迁移。 |
| `tools/scan_assets.py` | 普通扫描使用 Go。旧清单草稿转换仍使用此脚本，它从 Python `core/` 引入场景推断。 |
| `adapters/astrbot/` | 旧桥接直接实例化 Python `LifeEngine`。迁移需要按 [Core HTTP API](CORE_HTTP_API_CONTRACT.md) 处理评估和投递回执，并完成 AstrBot/飞书联调，见 [V1.1+ 路线图](ROADMAP.md)。 |
| `tools/video_to_gif.py` | 独立 FFmpeg 离线工具，仅依赖 Python 标准库和 FFmpeg，旧服务退役后仍可独立运行。 |

现行维护以 [Go Studio 前端](../internal/studio/webui/static/) 为准。旧工坊前端和托盘入口仅供历史排障与旧工作区回放。

需要旧版离线制作能力时，下面的命令仍可从仓库根目录运行。批次云端请求需按对应驱动配置凭证。

```powershell
python tools/studio_gen.py --provider manual_handoff --batch shotlist.json --out-dir path/to/handoff
python tools/studio_gen.py --out-dir path/to/output --rebuild-archive --scan-assets
python tools/video_to_gif.py clip.mp4 --out-dir path/to/gifs
```

## 隔离验收

在省略旧 Python 目录和全部 `.py`、`.pyw` 文件的源码副本中，将 Python 从进程 PATH 移除。Go 全量测试、DSH 57 项测试、npm 和 Windows ZIP 打包均通过。分别用两份安装产物初始化空用户目录，均导入 37 张图，无生图 Key 的普通聊天索图与试穿均返回实际图像，重扫后的资产 ID 一致。
