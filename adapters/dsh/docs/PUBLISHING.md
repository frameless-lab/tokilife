# TokiLife DSH bundle 发布说明

## 用户安装入口

公开包名为 `dsh-tokilife`。用户可通过 npm 安装 `dsh-tokilife@1.2.1`，或下载 GitHub Release 的 Windows x64 ZIP，在 DSH 中安装解压后的 `bundle/`。参见[安装与回滚](../INSTALL_AND_ROLLBACK.md)和[相册接入](../README.md)。

## 发布包与运行代码的对应关系

Windows x64 的 tgz 与 ZIP 采用同一份文件清单。插件托管 Core、独立工坊及相册中心。首次使用时需确认角色相册、权限与会话绑定。

| 文件 | 发布时要核对的内容 |
| --- | --- |
| [`package.json`](../package.json) | 源码清单使用私有开发包名。打包脚本会为公开发行副本生成 `dsh-tokilife`、对应版本、MIT 许可、仓库与平台字段，并去掉 `private: true`。保留 `dsh.bundle.patch`、`dsh.client`、客户端导出与随包文件清单。已发布版本不可覆盖，内容更新需使用新版本号。 |
| [`cordis.patch.yml`](../cordis.patch.yml) | Host 的 `name` 与公开包名一致。旧会话兼容预设保留空插件列表。Host 行 ID、Preset 行 ID、Preset 自身 ID 和内部插件 ID 承载现有 profile 兼容，迁移时保留。 |
| [`client.js`](../client.js) | `window.__ModuleLoader__.load` 的 `id` 与公开包名一致，用于 DSH 装载设置面板。 |
| [`src/go-runtime.js`](../src/go-runtime.js) | 包内启动器在 Windows 读取 `bin/tokilife.exe`，其他系统读取 `bin/tokilife`；首次初始化空图库时复制包内 `assets-sample/`，不覆盖已有清单或媒体。当前发行目标为 Windows x64，npm 发行副本应明确平台和架构限制。包内 Go 程序用同一份验过的源码构建，保留 `-trimpath -buildvcs=false`。 |
| `assets-sample/` | npm 包和 Windows ZIP 的 `bundle/` 都带初始图库及清单。打包脚本校验清单引用的文件均进入发行包。发布前复查素材出处说明。 |
| [`config.example.yaml`](../config.example.yaml) 与安装文档 | 发布用名称、Windows x64 支持范围、旧包迁移和撤回步骤同步更新。公开的软件许可和素材出处说明随包分发。 |

旧的本地开发包需要先从当前 profile 移除，再装公开包，避免两个 bundle 同时注册 Host。操作前保留旧包以及 `.tokilife` 下的凭据、配置、相册和状态。升级后复验「打开相册中心」、唯一 Host、会话授权与照片分享。回滚时先移除公开包，再装原包并恢复相应 profile 配置。

## 发布前核验

从仓库根目录运行打包脚本。仓库地址需替换成准备公开的实际地址，版本号需对应本次验收版本。脚本生成 Windows x64 tgz 和 SHA-256 校验文件。加上 `-WindowsZip` 可用相同文件清单生成 GitHub Release 的离线安装包。

```powershell
./tools/pack_dsh_npm.ps1 -Version 1.2.0-local.1 -Repository https://github.com/frameless-lab/tokilife -OutputDirectory tmp/npm -WindowsZip
```

1. 确认 npm 包名和发布账号权限。先在独立发行目录准备 bundle，以 `npm pack --dry-run` 检查清单，再打出本地 tgz，用干净 DSH profile 安装包副本。核对客户端设置、Core 与两处工坊入口、样例导入、会话授权和分享、卸载以及旧包回滚。
2. 把桌面和 Android 验收结果绑定到该版本。检查 tgz 只有公开文件，并确认 Windows x64 二进制、`assets-sample/` 样例、MIT 许可及素材说明齐备。
3. 经发布授权后，对验过的 tgz 执行 npm publish。再从官方 npm 源按完整包名和版本安装一次，验证实际用户的一句话入口。GitHub Release 的安装 ZIP 保留为本地分发入口。 [npm 打包与发布说明](https://docs.npmjs.com/cli/v11/commands/npm-publish/) · [npm 包清单字段](https://docs.npmjs.com/cli/v11/configuring-npm/package-json/)

## 社区目录

- npm 发行清单加 `dsh-plugin`、`deepseek-harness` 关键词，以及 MIT 许可和可访问的源码仓链接。GitHub 仓可加同名 Topic。Plugin Shop 可按 npm 关键词发现发布的子目录包，收录仍取决于目录审核。若主动声明 `dsh.catalog`，按该目录的 schema 填分类、双语简介和 `capabilities`。 [Plugin Shop 收录与字段规则](https://github.com/LivXue/dsh-plugin-shop/blob/main/docs/schema.md)
- DSH 本身支持在市场索引中指定 Git 子目录，兼容性字段 `engines.dsh` 可选；声明时用已验证的 SemVer 范围。测试覆盖前不要把示例范围当成承诺。 [DSH 索引格式](https://github.com/deepseek-ai/deepseek-harness/blob/master/docs/user/guide/plugin-market.md) · [兼容性规则](https://github.com/deepseek-ai/deepseek-harness/blob/master/docs/upgrade-guide/v0.2.1-alpha.3/plugin-engines-dsh/guide.md)
- `awesome-dsh-plugin` 投稿走单文件 YAML；当前贡献指南说明 CI 寻找根包或 `packages/`、`plugins/`、`apps/` 下的包。现有 `adapters/dsh/` 投稿前应向该目录核对路径兼容。可预留实际可装的 Release tgz 链接。 [贡献指南](https://github.com/awesome-dsh-plugin/awesome-dsh-plugin/blob/main/contributing.md)
