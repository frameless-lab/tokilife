# events.json 草案与「内心 OS 图文反差」编写规范

## 什么是「内心 OS 图文反差」

虚拟同居图库如果只描述“她在干嘛”，对话容易平淡；在 `events.json` 中为每个特殊事件预留 `inner_os_contrast` 槽位并合入 `prompt_hint`，能让角色在发图时吐露画面之外的真实心理活动（例如：画面里一本正经做料理，内心 OS 却在担心盐放多了）。

## `events.json` 草案模板

```json
{
  "max_daily_events": 2,
  "events": [
    {
      "event_tag": "late_night_snack",
      "display_name": "深夜偷吃夜宵",
      "scene_tag": "kitchen",
      "guests": [],
      "allowed_rooms": ["home"],
      "allowed_time_slots": ["late_night"],
      "trigger_keywords": ["夜宵", "饿了", "煮面"],
      "probability": 0.15,
      "ttl_minutes": 35,
      "inner_os_contrast": "嘴上说只是顺手烧点热水，其实已经偷偷加了两颗蛋和火腿。",
      "prompt_hint": "深夜在厨房台灯微光下煮小夜宵。内心OS反差：嘴上说只是喝水，其实加了满满一碗料。"
    },
    {
      "event_tag": "window_rain_watch",
      "display_name": "窗台看雨发呆",
      "scene_tag": "window_outdoor",
      "guests": [],
      "allowed_rooms": ["home"],
      "allowed_time_slots": ["day", "evening"],
      "trigger_keywords": ["下雨", "窗外", "发呆"],
      "probability": 0.12,
      "ttl_minutes": 35,
      "inner_os_contrast": "表面安静看雨，其实在心里盘算一会儿要不要找借口让你带热饮回来。",
      "prompt_hint": "靠在窗台边看外面的雨景。内心OS反差：表面安静文艺，其实在等对方带热饮。"
    }
  ]
}
```

## 与 Go 素材扫描衔接

1. 事件图片按 `<assets_dir>/<room>/<time_slot>/_events/<event_tag>/<file>` 放置。
2. 新库运行 `go run ./cmd/tokilife scan "<assets_dir>"` 生成 `manifest.json`。已配置的角色用 [按角色扫描](../../../../docs/GO_RUNTIME_AUDIT.md#素材扫描与旧清单)。
3. 随后可在 `manifest.json` 中为事件条目补充自定义 `outfit`、`scene_tag`、`activity`、`keywords`；后续通过按角色扫描更新，保留已登记的自定义字段。
