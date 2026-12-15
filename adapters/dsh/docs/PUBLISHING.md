# TokiLife DSH bundle 发布说明

## 用户安装入口

正式版已发布到 npm，优先使用包名安装。Windows x64 离线包仍可解压安装：将包中的 `bundle/` 目录交给 DSH 的「插件 → 添加插件」，也可以在 DSH 会话中说「请用 plugin_manager 安装我解压到指定目录的 TokiLife 插件」。详见[安装与回滚](../INSTALL_AND_ROLLBACK.md)。

用户可以将带版本的包名填进 DSH 的安装框，或把下面这句话发给 DSH 的助手：

> 请用 plugin_manager 的 install_bundle 安装 `dsh-tokilife@1.0.2`，安装完成后告诉我是否要重启 DSH。

DSH 会把 bundle 装进当前 profile 并加入插件组合。初次启动后，Core 和 Studio 由 DSH 托管。图库为空时，npm 和 Windows ZIP 安装都会自动导入包内样例。 [DSH 插件管理器说明](https://github.com/deepseek-ai/deepseek-harness/blob/master/packages/boot/plugin-manager/README.zh.md) · [DSH 安装界面说明](https://github.com/deepseek-ai/deepseek-harness/blob/master/packages/client/ui-plugin-manager/README.zh.md)

## 发布包与运行代码的对应关系

V1 采用自带预编译二进制的 npm bundle。安装包必须包含 `bin/tokilife.exe` 和 `assets-sample/`；仅上传 GitHub Release 二进制时，npm 安装不会同时取回该附件。DSH Host 启动包内 Go 程序，为首次安装初始化本机凭据和图库；图库为空时会自动复制包内样例，并在回环地址托管 Core 与 Studio。用户无需安装 Go 或运行构建脚本。首发 npm 包建议使用 `os: ["win32"]` 和 `cpu: ["x64"]`，对应已验的 Windows x64 交付物。

| 文件 | 发布时要核对的内容 |
| --- | --- |
| [`package.json`](../package.json) | 开发仓为本地 PoC 包 `@local/dsh-feiyu-virtual-life`、`0.2.0-poc.1`，带 `private: true`。打包脚本会为公开发行副本生成 `dsh-tokilife`、对应版本、MIT 许可、仓库与平台字段，并去掉 `private: true`。保留 `dsh.bundle.patch`、`dsh.client`、客户端导出与随包文件清单。已发布版本不可覆盖，内容更新需使用新版本号。 |
| [`cordis.patch.yml`](../cordis.patch.yml) | Host 与 Preset 中引用 bundle 的两个 `name` 都要与公开包名一致。Host 行 ID、Preset 行 ID、Preset 自身 ID 和内部插件 ID 承载现有 profile 兼容，迁移时保留。 |
| [`client.js`](../client.js) | `window.__ModuleLoader__.load` 的 `id` 与公开包名一致，用于 DSH 装载设置面板。 |
| [`src/go-runtime.js`](../src/go-runtime.js) | 包内启动器在 Windows 读取 `bin/tokilife.exe`，其他系统读取 `bin/tokilife`；首次初始化空图库时复制包内 `assets-sample/`，不覆盖已有清单或媒体。当前首发只验 Windows x64，npm 发行副本应明确平台和架构限制。包内 Go 程序用同一份验过的源码构建，保留 `-trimpath -buildvcs=false`。 |
| `assets-sample/` | npm 包和 Windows ZIP 的 `bundle/` 都带初始图库及清单。打包脚本校验清单引用的文件均进入发行包。发布前复查素材出处说明。 |
| [`config.example.yaml`](../config.example.yaml) 与安装文档 | 发布用名称、Windows x64 支持范围、旧包迁移和撤回步骤同步更新。公开的软件许可和素材出处说明随包分发。 |

旧的本地 PoC 包需要先从当前 profile 移除，再装公开包，避免两个 bundle 同时注册 Host。操作前保留旧包以及 `.tokilife` 下的凭据、配置、相册和状态。升级后复验「相册服务在线」、唯一 Host 与 Preset、会话列表和一张新图。回滚时先移除公开包，再装原包并恢复相应 profile 配置。

## 发布前核验

从仓库根目录运行打包脚本。仓库地址需替换成准备公开的实际地址，版本号需对应本次验收版本。脚本生成 Windows x64 tgz 和 SHA-256 校验文件。加上 `-WindowsZip` 可用相同文件清单生成 GitHub Release 的离线安装包。

```powershell
./tools/pack_dsh_npm.ps1 -Version 1.0.2 -Repository https://github.com/frameless-lab/tokilife -OutputDirectory tmp/npm -WindowsZip
```

1. 确认 npm 包名和发布账号权限。先在独立发行目录准备 bundle，以 `npm pack --dry-run` 检查清单，再打出本地 tgz，用干净 DSH profile 安装包副本。核对客户端设置、Core 和 Studio 启动、样例出图、卸载以及旧包回滚。
2. 把桌面和 Android 验收结果绑定到该版本。检查 tgz 只有公开文件，并确认 Windows x64 二进制、`assets-sample/` 样例、MIT 许可及素材说明齐备。
3. 经发布授权后，对验过的 tgz 执行 npm publish。再从官方 npm 源按完整包名和版本安装一次，验证实际用户的一句话入口。GitHub Release 的安装 ZIP 保留为本地分发入口。 [npm 打包与发布说明](https://docs.npmjs.com/cli/v11/commands/npm-publish/) · [npm 包清单字段](https://docs.npmjs.com/cli/v11/configuring-npm/package-json/)

## 社区目录

- npm 发行清单加 `dsh-plugin`、`deepseek-harness` 关键词，以及 MIT 许可和可访问的源码仓链接。GitHub 仓可加同名 Topic。Plugin Shop 可按 npm 关键词发现发布的子目录包，收录仍取决于目录审核。若主动声明 `dsh.catalog`，按该目录的 schema 填分类、双语简介和 `capabilities`。 [Plugin Shop 收录与字段规则](https://github.com/LivXue/dsh-plugin-shop/blob/main/docs/schema.md)
- DSH 本身支持在市场索引中指定 Git 子目录，兼容性字段 `engines.dsh` 可选；声明时用已验证的 SemVer 范围。测试覆盖前不要把示例范围当成承诺。 [DSH 索引格式](https://github.com/deepseek-ai/deepseek-harness/blob/master/docs/user/guide/plugin-market.md) · [兼容性规则](https://github.com/deepseek-ai/deepseek-harness/blob/master/docs/upgrade-guide/v0.2.1-alpha.3/plugin-engines-dsh/guide.md)
- `awesome-dsh-plugin` 投稿走单文件 YAML；当前贡献指南说明 CI 寻找根包或 `packages/`、`plugins/`、`apps/` 下的包。现有 `adapters/dsh/` 投稿前应向该目录核对路径兼容。可预留实际可装的 Release tgz 链接。 [贡献指南](https://github.com/awesome-dsh-plugin/awesome-dsh-plugin/blob/main/contributing.md)
