# TokiLife V1.0.0 发布说明

TokiLife · 朝夕见为 DeepSeek Harness 提供本地视觉相册。聊天里可以按场景、时段和穿搭分享已有照片，也可以临时对镜试穿。Studio 提供参考图管理、角色与生活照配方，以及本地素材入库。

## 安装与体验

- 首发安装包面向 Windows x64。解压后在 DSH 安装 `bundle/`，再把同包的 `assets-sample/` 导入空相册。包外的 `SHA256SUMS.txt` 用于核对下载文件。
- 用随包插画验证白天、傍晚、深夜 PNG / GIF，以及「试穿鼠尾草绿开衫」。使用已有图库无需生图 Key。Studio 也可以导出制作单，完成图片后再入库。
- 使用 DSH Go 时，将连接电脑的 Preset 配置为 `host_file`。Core 保持本机回环监听。公开聊天前检查导出内容中的本机图片路径。
- 已有用户可保留原相册和状态。更新前备份配置与上一版 bundle。 [安装、验证与回滚](../adapters/dsh/INSTALL_AND_ROLLBACK.md)

## 本版范围

- Go Core 和 Studio 可由 DSH 在本机统一启动。软件采用 MIT 许可，主题图、插画样例与第三方角色出处见素材说明。 [软件许可](../LICENSE) · [素材出处](../ASSETS_NOTICE)
- 自动补图默认关闭。使用时需要在 Studio 里设置生图服务并明确确认计费。
- 部分 DSH 包与配置标识保留历史名称，便于现有安装识别与回滚。AstrBot、飞书和新增上游状态接口归入后续版本。 [当前运行与迁移指南](specs/OPERATIONS.md)
