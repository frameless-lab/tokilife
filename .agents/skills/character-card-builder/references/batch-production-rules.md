# 多角色批量生产与归档规范

## 角色编号规则

- 多角色同时制作时，按 `R01`、`R02`、`R03`... 顺序分配角色编号，禁止仅用模糊中文昵称命名文件。
- 命名建议：`R01_front_face.png`、`R01_full_01_casual.png`、`R01_turnaround_6view.png`。

## 批产与成本保护

1. 按阶段、模型拆批，每次调用显式指定 `--provider volcengine_seedream` 与 `--model`。用 `--batch character_tasks.json --estimate-only` 做离线估算，并用 [6 元档实扣基准](../../../../docs/SEEDREAM_CHARACTER_PIPELINE.md#模型实扣与耗时基准)核对预算。
2. 阶段 1 需要逐角色人工验收，只有标记为 `ACCEPTED` 的正脸能进入阶段 2。阶段 2 批次使用 `--transparent`，或在对应镜头项中写入 `"transparent": true`。
3. 将阶段 3B 的 5.0-flash 日常和阶段 4 的 5.5 高难镜头分开执行，保留全局唯一 `shot_id` 与独立批次归档。用 `--only` 按镜头编号返工。

## 验收状态机

| 状态 | 含义与后续动作 |
| --- | --- |
| `ACCEPTED` | 正式通过，写入 `character_manifest.json` 供下游消费 |
| `CONDITIONAL` | 仅可作草稿或局部参考，需注明待修项 |
| `HOLD` | 暂缓，等待用户补充参考或确认细节 |
| `REJECTED` | 废片，保留记录防止重复踩坑，不写入正式清单 |
