# Go 运行与旧架构审计

公开安装入口使用 Go Core、Go Studio 和 DSH 适配层。组合服务 `serve` 同时启动 Core（`:7866`）和独立 Studio（`:7865`）。DSH 另行托管相册中心（`:7867`）及其内嵌工坊，工坊页面和空镜随 Go 二进制内嵌。Windows ZIP 与 npm 包使用同一份 bundle 文件清单。

## 当前入口

| 用途 | 入口 |
| --- | --- |
| DSH 安装 | npm 包或 Windows ZIP 内的 `bundle/`，启用后由 DSH 托管服务 |
| 相册中心 | DSH「设置 → TokiLife → 打开相册中心」 |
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
- Go Core 可直接读取旧版 `album_manifest.json`。旧 Python 清单草稿转换入口（`tools/scan_assets.py`）已在 V1.1.1 移除；新图库请使用上面的 Go 扫描命令，旧清单仍可由 Go Core 直接读取。

## 旧工具迁移

V1.1.1 已彻底清理旧 Python 架构：`core/`、`service/`、`adapters/astrbot/`、`tools/studio_webui/`、`tools/studio_gen.py`、`tools/scan_assets.py`、`tests/*.py` 与全部 `__pycache__` 已移除。旧 HTTP 双服务、托盘入口、无人值守 CLI、人工制作单、旧清单草稿转换和 AstrBot 直连均已退役；现行运行、构建与回归只使用 Go 与 Node。

`tests/fixtures/trigger_cases.json` 由 Go 与 Node 回归共同读取。公开仓不提供视频转 GIF 工具，已有 GIF 可随图库一起扫描。

## 隔离验收

在省略旧 Python 目录和全部 `.py`、`.pyw` 文件的源码副本中，将 Python 从进程 PATH 移除。Go 全量测试、DSH 57 项测试、npm 和 Windows ZIP 打包均通过。分别用两份安装产物初始化空用户目录，均导入 37 张图，无生图 Key 的普通聊天索图与试穿均返回实际图像，重扫后的资产 ID 一致。
