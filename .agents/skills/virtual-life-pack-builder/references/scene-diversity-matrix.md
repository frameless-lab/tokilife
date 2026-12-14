# 防撞景矩阵与 shotlist.json 规范

## 景别与空间配比校验

在提交 `shotlist.json` 生图前，自检以下 3 项：
1. **5 空间全覆盖**：`bed`、`desk`、`kitchen`、`sofa`、`window_outdoor` 均至少出现 1 次。
2. **沙发防过拟合**：`scene_tag == "sofa"` 的镜头占比不得超过总镜头数的 `20%`。
3. **三景别混搭**：至少包含特写（`close_up`）、中近景（`medium`）与环境全景（`wide`）。

## 镜头字段（生成前后都要填）

`shotlist.json` 在原有字段之外增加三项，由生成器写入。人只负责写「她正在干什么」，机位、动作进度和瑕疵按枚举取值，避免批量产时退化成模板句。

| 字段 | 取值 | 作用 |
|---|---|---|
| `camera_source` | `selfie_front` / `phone_on_stand` / `pov` / `second_person` | 决定构图逻辑。聊天里她只会用这四种方式发照片，第三人称背拍会让用户问「手机谁拿着」。`second_person` 只在 `guests` 非空时允许。 |
| `action_phase` | `starting` / `mid` / `just_finished` | 保证未完成感。整批里 `just_finished` 不超过一半。 |
| `imperfection` | 头发 / 衣物 / 台面 / 光线 任选一项 | 写成可见的具体细节（一缕散落的头发、卷起的袖口、没收的杯子），放进 prompt 末段。 |

## 视线与机位校验

交付一批图或更新图库前自检：

1. 每 10 张至少 6 张不看镜头：`camera_source` 不是 `selfie_front`，且 `activity` 不含「看向镜头」「朝你笑」「回头微笑」。
2. 每 10 张至少 2 张 `pov`。
3. 每 10 张至少 3 张 `action_phase != just_finished`。

## 穿搭绑定

选图按 `time_slot + outfit` 硬过滤（`internal/state/engine.go` 中的 `dailyOutfit`）。新图挂在哪套穿搭上，直接决定它会不会被选中；新增一套穿搭至少要在同一时段覆盖 2 个以上场景，否则每日抽签几乎不会选到它。补图前先确认目标穿搭是不是当天会被抽中的那套。

## 场景词表红线

`internal/taxonomy/taxonomy.go` 与 `core/scene_taxonomy.py` 的 canonical 只有 `balcony` / `kitchen` / `sofa` / `bed` / `desk` / `mirror` / `gaming` / `chores` / `default`。**新造的 `scene_tag`（如 `entry`）不在词表里，选图时不会命中**：`normalize` 原样返回，fallback 链按默认处理，只有 `scene_hint` 精确等于该词才可能选中。要加新空间，先补 taxonomy 与 fallback 链；不补就先把图登记为 `balcony`（别名表里 `出门` 已映射到 `balcony`）。

## 出图归属与可追溯（V1.1）

每张生成图在 shotlist 里记录 `plate_ref`（所用空镜）与 `outfit_ref`（所用立绘），入库时随 manifest 落盘。V1.0 不引入视觉判定，一致性靠参考图约束；V1.1 引入视觉裁判时用同一批 reference 复判。`dHash` 只用于查重，不用于判「不像」——同一房间换光照、换姿态会把它推得很远，卡下限会误杀真正需要的变化。

## `shotlist.json` 示例（含 `shot_id` 与 `shot_mode`）

按总清单核对空间与景别配比。下方两条仅演示引用顺序与机位参数，执行时将 `home_day_desk_01` 拆入阶段 4 的 5.5 批次，`home_evening_kitchen_01` 拆入阶段 3B 的 5.0-flash 批次。参考路径在运行时指向外部素材。

```json
{
  "character_id": "char_01",
  "shots": [
    {
      "shot_id": "home_day_desk_01",
      "shot_mode": "same_room_reangle",
      "room": "home",
      "time_slot": "day",
      "outfit": "01_casual",
      "scene_tag": "desk",
      "shot_scale": "close_up",
      "camera_source": "phone_on_stand",
      "action_phase": "mid",
      "imperfection": "一缕头发散在耳侧",
      "target_filename": "home/day/01_casual/desk_morning_notes.png",
      "size": "1920x1080",
      "ref_images": [
        "char_card/out/R01_full_01_casual.png",
        "scenes/desk_plate_day.png"
      ],
      "prompt": "Keep the character and outfit from image 1. Move the camera closer and slightly to the character's right in the room shown in image 2, preserving furniture placement and window light direction. Frame a close-up as the character raises a pen."
    },
    {
      "shot_id": "home_evening_kitchen_01",
      "shot_mode": "fixed_plate",
      "room": "home",
      "time_slot": "evening",
      "outfit": "01_casual",
      "scene_tag": "kitchen",
      "shot_scale": "wide",
      "camera_source": "phone_on_stand",
      "action_phase": "starting",
      "imperfection": "台面上有一只没来得及洗的马克杯",
      "target_filename": "home/evening/01_casual/kitchen_warm_tea.png",
      "size": "1920x1080",
      "ref_images": [
        "char_card/out/R01_full_01_casual.png",
        "scenes/kitchen_plate_evening.png"
      ],
      "prompt": "Keep the character and outfit from image 1 and the exact camera, framing, and furniture of image 2. The character pours tea at the counter. Match the plate's soft light and draw consistent contact shadows."
    }
  ]
}
```
