# Feiyu Virtual Life · DSH 插件（`adapters/dsh/`）

> **任务单**：`V1-002-DSH`
> **已对齐契约**：Feiyu Core HTTP API v1（修订 `v1-r2`，SHA-256: `dc91ef89d1c778551c69889a306b947bd491bffdd97ad4732935ab61b95d988b`）
> **包名**：`dsh-tokilife`（开发仓 manifest 仍为 `@local/dsh-feiyu-virtual-life`，正式元数据由打包脚本生成）

## 安装

在 DeepSeek Harness 中安装正式版：

> 请用 plugin_manager 的 install_bundle 安装 `dsh-tokilife@1.0.2`，安装完成后告诉我是否要重启 DSH。

也可以在 DSH 插件页的「添加插件」里直接填写 `dsh-tokilife@1.0.2`。安装后请在插件列表启用 **TokiLife**（首次安装可能默认关闭），按提示重启 DSH，并新建「TokiLife 虚拟生活」会话。Core 和 Studio 由插件自动启动。首次启动且图库为空时，会自动初始化包内 `assets-sample` 的 37 张图片，无需生图 Key 即可直接试「试穿春日约会风」。可在 Studio 替换或导入自己的照片。

## 这个包在 DSH 里是什么

一个 bundle 同时给出两样东西：

| 组成 | 作用 |
| :--- | :--- |
| Host 插件行 `feiyu-virtual-life-host` | 常驻一次，托管本机 Go 服务并提供设置页路由 `/api/tokilife/status|probe|toggle`，供「设置 → TokiLife」面板读取连通状态与总开关；不碰任何会话回合。 |
| Preset 行 `preset-feiyu-life-poc` | 一个独立 Agent Preset，内含本插件（`role: 'preset'`）+ 人格 + 时间上下文；插件只对这个 Preset 组合出来的会话做生活状态注入与发图。 |

## 随 DSH 启动 Go 服务

安装并配置好插件后，打开 DSH 即可使用。Host 默认开启 `autoStartCore`，先探测 Core，空闲时隐藏启动 `tokilife serve`。Core 和 Studio 默认分别监听 `127.0.0.1:7866` 和 `127.0.0.1:7865`。已有 Core 时直接复用，已有 Studio 时仅启动 Core。远程服务由部署方管理。聊天预设不会另起进程。

退出 DSH 或卸载 Host 时，插件关闭自己创建的进程的标准输入管道。即使宿主异常退出，Go 也会通过管道关闭事件停止监听。独立运行的服务不受影响。仅关闭窗口、DSH 仍在托盘运行时，服务继续可用。

将 Host 的 `autoStartCore` 设置为 `false` 可关闭随宿主启动。仍可以通过设置页手动启动。若 Core 拒绝鉴权，检查 Host 和 Preset 配置的 `credentialsFile` 是否一致。若遇到写入权限错误，检查程序部署位置及当前用户对状态和工作目录的写权限。无需删除 `.writer.lock` 或重置相册。

`role` 是本包的挂载角色开关（`both` / `host` / `preset`，缺省 `both` 兼容旧配置）。**同一个 profile 里只能有一行负责路由**：两行都带路由会让 `/api/*` 重复注册；两行都做注入会让每轮对话跑两次状态请求。

## 展示信息（DSH 插件页要读的）

- `locale/zh.json`、`locale/en.json`：`meta.title` / `meta.description` / `meta.detail`。
- `icon.svg`：36×36 插件图标，经 `./icon` 导出。
- `docs/DETAIL.md`（中文）、`docs/DETAIL.en.md`（英文）：各含一张 `preview.svg` 特性图。
- `index.js` 导出 `Config`：插件行的配置页可改 Core 地址、角色、取图模式、素材目录与超时。`schemastery` 拿不到时 `Config` 为 `undefined`，插件照常加载，只是没有配置页（见 `src/hostdeps.js`）。

## 设计要点（严格对齐 `v1-r2`）

1. **纯文本模型一等公民**：零 Tool Calling 依赖、零 Vision 依赖，不引入 MCP；`tokilife_render_scene` 只是可选工具。
2. **作用域隔离**：Cordis 的 `agent/pre-step` 按 scope 派发，所以注入实例必须在 Preset 内；Host 行只做路由。
3. **两段式确定性出图**：`agent/pre-step` 调一次 `POST /v1/life/evaluate`（幂等键 `dsh:<sessionId>:turn:<turn>`）注入文字上下文；`agent/turn-stopping` 在回复结束后写入配平的合成步（`step/start → assistant/message → step/end`，Markdown 图片）。
4. **图片传输**。两种同机配置都需要 Core 允许返回 `verified_local_path`，并校验真实路径、文件类型和 `allowedAssetRoots`。校验失败时释放预留，只保留文字。
   - `same_machine_local` 默认供桌面端使用。优先写入 Core 的持久链接，缺少有效链接时使用已校验的文件路径。
   - `host_file` 适用于 DSH Go 远程连接电脑的会话。将 Preset 内的 `mediaMode` 设为 `host_file`，或在本机 `credentialsFile` 中添加 `"mediaMode": "host_file"` 覆盖同机默认值。完整退出并重开 DSH。手机通过已连接的电脑读取图片，Core 仍只需监听回环地址。请确保会话工作区可读取素材和补图目录。**新消息会保存图片绝对路径**，分享聊天记录时请留意。发给模型前会移除图片链接。旧消息仍使用原链接，可在原会话中请求重发。
   - `remote_ephemeral_url`：传 `include_verified_local_path: false`，把 Core 的相对签名 `media_url` 拼上 origin，用无 `Authorization` 头的 `GET` 探活再渲染（默认 120 秒 TTL）。
5. **Delivery 生命周期**：`confirm` / `release` / `unknown` 均为无请求体 POST，严格匹配大写枚举 `RESERVED / UNKNOWN / CONFIRMED / RELEASED`；状态不明时显式 `unknown`，绝不盲目重试追发。

## 运行离线单测

```powershell
node --test adapters\dsh\test\plugin.test.js
```

## 安装与验证

见 [INSTALL_AND_ROLLBACK.md](INSTALL_AND_ROLLBACK.md)。要点：**改完包内任何 `.js` 或 `cordis.patch.yml` 后必须重启 DSH**，运行中的进程不会重新导入模块生成。

本地安装包与 npm 一句话安装的关系、包名迁移涉及的文件和发布验收见 [DSH bundle 发布说明](docs/PUBLISHING.md)。

## 对镜试穿

更新 Core 和插件后，使用 tokilife_render_scene。查询衣橱传 mode=wardrobe，临时试穿传 mode=try_on 与 outfit_hint，明确选定才传 mode=wear。日程场景传 mode=scene 和 scene_hint。工具每轮合并为一次评估。缺图时只回复文字。外部插件提供日程时，建议 injectContext=false、appendMode=tool_only。详见 [Core 协议](../../docs/CORE_HTTP_API_CONTRACT.md#衣橱与场景优先)。
