# 运行、导入与升级 · v1.2

[安装与回滚](../../adapters/dsh/INSTALL_AND_ROLLBACK.md) · [DSH 权限](../../adapters/dsh/README.md) · [工坊](STUDIO.md) · [数据恢复](DATA.md)

## 最短验证路径

1. 先备份旧版数据与配置。安装发行包后启用插件并重启 DSH。打开「设置 → TokiLife → 打开相册中心」，创建角色并导入一张日常照。样例不会自动授予访问权。
2. 在「聊天接入」选择角色、保存权限并绑定最近会话。先用 standard 或允许相册工具的预设。chat 预设限制工具时先调整预设。查询需要 read，发送另需 deliver 及相册分享开关。
3. 不填生图密钥也能搜索并分享已有照片。先核对查图返回，再发送一张，检查宿主消息与相册投递记录。查不到时先核对绑定、用途、可用版本及条件，不能用收费生成代替排障。
4. 切换角色或解绑后丢弃旧候选。重复请求、结果未知或额度不足时，按[投递规则](API.md)核查，避免重复发送。

## 本机服务

|默认回环端口|用途|启动|
|---|---|---|
|7865|独立 Studio|单独启动用 `go run ./cmd/tokilife studio --port 7865`|
|7866|Core HTTP|单独启动用 `go run ./cmd/tokilife core --config config/core_service.local.json`|
|7867|相册中心及内嵌工坊|由 DSH 托管，使用插件入口和管理会话|

组合命令 `go run ./cmd/tokilife serve --config config/core_service.local.json` 启动 Core 和独立 Studio。先看[配置和健康检查](../../README.md#独立-core-http-服务)，避免与 DSH 重复占用端口。回环地址是启动默认值，`core --host` 可调整监听地址，`serve --host` 会同时作用于 Core 与独立 Studio；单独启动 Core 不会自动建立 v2 会话绑定，`/healthz` 返回 200 也不代表 host 已获得相册访问权。不要把本机管理凭据写进截图、命令历史或公开配置。管理页通过 [管理服务](../../internal/manage/server.go) 处理会话绑定、设置、图包和旧库升级。以[实际页面调用](../../internal/manage/webui/static/app.js)核对入口。

<a id="scan"></a>

## 素材扫描与旧清单

|目标|仓库根目录命令|
|---|---|
|新素材，按房间、时段、穿搭和文件组织| `go run ./cmd/tokilife scan "path/to/assets"` |
|按已有角色刷新托管清单| `go run ./cmd/tokilife core --config config/core_service.local.json --scan demo` |
|仅刷新已存在的生成目录| `go run ./cmd/tokilife core --config config/core_service.local.json --scan-generated demo` |

将 demo 换成配置中的角色 ID。扫描会写清单，先备份。按角色扫描使用 data_dir 下的 manifests 目录，已配置 manifest_path 时检查显式覆盖。旧 album_manifest.json 可继续读取。扫描不会创建 v2 绑定、授权或投递。

<a id="migration"></a>

## 旧工具与相册迁移

旧 Python 服务、无人值守制作脚本和旧清单草稿转换不再作为运行入口。使用 Go 扫描、Studio 批次 JSON 和相册中心。区别以下两种导入。

**旧版图库。** 在相册中心先探测、预览、选择角色，再确认并复核。命令行使用 `tokilife legacy-album` 的子命令，配置参数为 `--config config/core_service.local.json`。首次需要独立管理凭据时才执行 manager-init。probe 只读探测，preview 用 --character 指定来源，apply 需要 --character 和相同的 --confirm，verify 核对回执。显式 --map-character 只能选归属正确、符合映射要求的目标。管理调用限回环且不跟随重定向。

- 缺文件、坏图、信息不足或用途歧义先处理 pending。停用项和参考图不按日常导入。路径越界或来源冲突需人工核查。预览取消不写入相册。
- 使用 Core 接口写入并复核，不直接写库或覆盖旧图。新册关闭分享和代理生成。相同内容重跑应复用结果，content_changed 或 key_conflict 先核对源内容。已有授权或策略开启时停止追加，不自动撤权。见[升级回归](../../internal/legacyalbum/integration_test.go)。

**角色 ZIP。** 导出前确认允许交付正脸和立绘。导入先预览，复核角色、照片用途、摘要及目标策略。新建与追加分开选择。失败时保留回执，核对已写项目和目标后恢复。授权和会话绑定由用户另行配置。ZIP 不能替代完整数据备份。

## 更新与回滚

升级前关闭使用中的服务，保存可恢复的原版配置、数据和程序。失败时先停写并保留现场，按[安装指南](../../adapters/dsh/INSTALL_AND_ROLLBACK.md)恢复匹配版本。不能让旧程序直接接管未经验证的新数据库。源码回归使用 `go test -mod=readonly . ./cmd/... ./internal/...` 和 `npm.cmd --prefix adapters/dsh test`。跨进程测试需设置 TOKILIFE_TEST_EXE。发行包装见[打包说明](../../adapters/dsh/docs/PUBLISHING.md)。
