# TokiLife 项目状态

## V1.2.1 · 已发布

[Windows x64 安装包](https://github.com/frameless-lab/tokilife/releases/tag/v1.2.1) · [npm 包](https://www.npmjs.com/package/dsh-tokilife) · [发布说明](docs/RELEASE_V1.2.1.md)

V1.2.1 为 V1.2 收尾维护版，修复生图工坊任务结束瞬间连续提交偶发目录锁 `409` 竞态，并上线四篇公开技术规格文档（[接口](docs/specs/API.md) · [数据](docs/specs/DATA.md) · [工坊](docs/specs/STUDIO.md) · [运行](docs/specs/OPERATIONS.md)）。核心功能与 V1.2.0 一致：多会话共享角色相册、照片与角色包无损导入导出、自定义封面、回收站、会话级独立去重和会话绑定。Windows x64 用户可通过 npm 安装 `dsh-tokilife@1.2.1`、下载 GitHub Release 安装包，或按[安装指南](adapters/dsh/INSTALL_AND_ROLLBACK.md)从源码构建。

- 在 DSH 的「设置 → TokiLife」打开相册中心（`:7867`）。建立相册、导入照片后，在「聊天接入」授权并绑定已有会话。只用本地照片无需生图 Key。
- 相册中心内嵌生图工坊，独立工坊使用 `:7865`。火山方舟默认四阶段流水线与聊天异步补图全面统一采用 **Seedream 5.5 旗舰（`doubao-seedream-5-5-261028`）**：01 正脸锚图（`1536×1536`，2 张参考图，约 ¥0.23）→ 02 全身透明立绘（`1280×1920`，2–3 张参考图，约 ¥0.23–¥0.28）→ 03 第一人称自拍（`1200×1600`，3:4 竖屏，约 ¥0.23）→ 04 第一人称随手拍（`1200×1600`，3:4 竖屏不露脸 POV，约 ¥0.23–¥0.28）；进阶用户仍可在「高级选项」中填写自定义模型 ID。费用按火山方舟公开刊例价结合参考图张数与输出像素分档动态估算，实际扣费以火山引擎费用中心账单为准。
- 「系统设置」里的「测试接口」会真实计费一次，生成 1024×1024 测试图（Seedream 5.5 无参考图估算 ¥0.13），仅在内存校验。测试后须手动保存配置。聊天补图需另行授权。

[四阶段尺寸与模型](README.md#相册中心与生图工坊) · [DSH 接入](adapters/dsh/README.md) · [素材使用范围](ASSETS_NOTICE)

## V1.2.0 · 已发布

[Windows x64 安装包](https://github.com/frameless-lab/tokilife/releases/tag/v1.2.0) · [npm 包](https://www.npmjs.com/package/dsh-tokilife) · [发布说明](docs/RELEASE_V1.2.0.md)

V1.2 首个正式版本，引入多会话共享角色相册、Seedream 5.5 旗舰四阶段流水线、会话级独立去重、无损角色包导入导出与回收站。从 V1.2.0 可直接升级至 V1.2.1，无需数据迁移。

## V1.1.0 · 已发布

[Windows x64 安装包](https://github.com/frameless-lab/tokilife/releases/tag/v1.1.0) · [npm 包](https://www.npmjs.com/package/dsh-tokilife) · [发布说明](docs/RELEASE_V1.1.0.md)

此版本使用旧版图库。首次启动且图库为空时会初始化 37 张照片和试穿图。升级至 V1.2 时请先备份，再在相册中心预览并确认导入。
