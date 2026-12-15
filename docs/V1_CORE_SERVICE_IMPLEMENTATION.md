# V1-002｜LifeEngine 独立 HTTP 服务实施报告

本文记录 Python 服务阶段的实现。现行 Go 服务见 [启动说明](../README.md#独立-core-http-服务)。

日期 2026-12-11（Asia/Shanghai）。独立 worktree 分支为 `feat/v1-002-core-http`，开发基线为 `5549d0a186eddca2908bc18e169f373c227332ca`。交付以该分支的待审工作区改动为准。V1-001 审计报告继续留在原工作区。

## 实施结果

- **独立 HTTP 服务。** `python -m service --config …` 默认监听 `127.0.0.1:7866`，FastAPI 生命周期持有数据目录的操作系统写入锁，Uvicorn 使用单进程与单 Worker。接口通过 Bearer 凭证映射到服务端配置的所有者及角色权限。见 [启动与配置说明](../README.md#独立-core-http-服务)。
- **图库与运行态隔离。** 从注册原图库读取素材，支持显式外置清单及旧 `album_manifest.json`。两种扫描模式都只在 Feiyu 自管目录写清单。保留有效的原图片相对路径与资产 ID。目录内存在 ID 冲突时优先保留先登记项，其余同名项用路径来源生成稳定别名。见 [素材与媒体模块](../service/media.py)。
- **原子状态及幂等。** 使用 `(character_id, owner_id)` 按键串行化读改写。同键的状态、请求指纹、首次响应和 Delivery 同文件提交。先在同一目录写并刷新临时文件，再用原子替换发布。重启读取该记录；相同请求重放返回首次响应，内容冲突返回 `409`。见 [状态存储](../service/storage.py)。
- **投递确认。** 评估最多创建一个同键未决预留，保留 `RESERVED / CONFIRMED / RELEASED / UNKNOWN`。只有首次确认 DSH 接受图片才更新冷却与发图历史；明确未接收可释放。UNKNOWN 保留预留，后续文字状态仍可推进。确认代表 DSH 接受图片消息。见 [服务入口](../service/app.py)和 [API 契约](CORE_HTTP_API_CONTRACT.md)。
- **媒体访问。** 签名 URL 默认有效 120 秒，绑定角色、所有者、资产、Delivery 与到期时间，允许 Webview 在没有 Authorization Header 的情况下读取持有的有效 URL。受信同机 owners 可显式请求验证后的本机路径。规范路径校验、符号链接及 Windows junction 拦截、扩展名和实际格式校验均在服务边界执行。见 [素材与媒体模块](../service/media.py)。
- **Core 兼容。** 将外置清单、资产加载和状态存储接到原 LifeEngine，将延迟记账作为 HTTP 评估的显式选项。直接 Python 调用继续沿用原先的立即记账语义。现有时段、穿搭、事件、选图和 Seedream 阶段规则继续复用。见 [LifeEngine](../core/state_machine.py)和 [清单加载](../core/asset_picker.py)。

## 测试结果

| 验收项 | 结果 | 证据 |
| --- | --- | --- |
| 角色和所有者隔离、同一所有者跨会话连续、独立授权 | 通过 | `test_identity_character_isolation_shared_assets_and_session_continuity` |
| 同键并行事件与请求去重、内容冲突、原子替换故障恢复、单写入锁关闭释放 | 通过 | `test_same_pair_concurrent_events_and_duplicate_request`、`test_replay_does_not_reexecute_and_different_request_conflicts`、`test_failed_atomic_replace_cannot_commit_half_the_request`、`test_single_writer_is_released_on_lifespan_shutdown` |
| Delivery 重复确认与释放、冲突转换、加载失败释放、UNKNOWN 查询与重启恢复 | 通过 | `test_confirm_is_idempotent_after_restart_and_release_conflicts`、`test_loading_failure_and_duplicate_release_does_not_use_cooldown`、`test_unknown_survives_restart_blocks_new_send_and_can_be_reconciled` |
| 原图库前后文件集合、字节哈希和最后写入时间一致；外置扫描结果与旧 ID | 通过 | `test_managed_scans_preserve_raw_bytes_names_and_legacy_ids` |
| 签名过期、绑定篡改、越权、可信路径、路径穿越、Windows junction、伪装图片 | 通过 | `test_signed_media_expiry_tampering_owner_and_trusted_local_path`、`test_media_blocks_traversal_absolute_paths_nonimages_and_disguised_content`、`test_manifest_symlink_or_windows_junction_cannot_be_selected` |
| Core 离线时原聊天降级 | 调用方测试桩通过 | `test_offline_core_leaves_a_cordis_client_stub_text_reply_unchanged` |
| 原有 LifeEngine、事件、扫描、生图 Mock/Studio dry-run | 26 项全部通过 | `tests/test_core.py`、`tests/test_events.py`、`tests/test_scene_and_scan.py`、`tests/test_image_gen.py` |

使用现有 Python 3.12.14 环境运行 `python -B -m unittest discover -s tests -v` 等效的全量测试，外网连接与 DNS 在测试进程中禁用。结果为 **39/39**，其中 [13 项新增 HTTP 集成用例](../tests/test_core_http.py)全部通过。另用真实 Uvicorn 和系统分配的临时回环端口通过启动、鉴权、评估、无请求头签名下载、确认、关闭、重启后查询及重放的冒烟，结束后确认监听已关闭。真实生图请求次数为 0。

## Git 变更清单

| 类别 | 文件 |
| --- | --- |
| Core 兼容接线 | `core/state_machine.py`、`core/asset_picker.py` |
| 服务实现与依赖 | `service/__init__.py`、`service/__main__.py`、`service/app.py`、`service/config.py`、`service/media.py`、`service/storage.py`、`service/requirements.txt` |
| 配置示例 | `config/core_service.example.json` |
| 自动化测试 | `tests/test_core_http.py` |
| 启动、契约和报告 | `README.md`、`docs/CORE_HTTP_API_CONTRACT.md`、`docs/V1_CORE_SERVICE_IMPLEMENTATION.md` |

原项目 `master` 保留原 HEAD 与未跟踪的 V1-001 审计报告。共享契约位于 [Core HTTP API 契约](CORE_HTTP_API_CONTRACT.md)，旁边的 `HANDOFF.md` 记录分支、HEAD、契约版本、时间及 SHA-256。

## 待人工验收

- DSH 的真实 hook、消息接受回执、Webview 媒体加载与离线聊天行为待 Antigravity 实机联调。此次验证覆盖 HTTP 服务和调用方桩，工作范围止于共享契约交接。
- 当前请求回执保留在每键 JSON 中以支持持久重放。未决投递不会随媒体 URL 到期自动释放，调用方需要对账后确认或释放。`verified_local_path` 仅在返回时验证，受信本机插件应直接在同一受控文件系统读取。
