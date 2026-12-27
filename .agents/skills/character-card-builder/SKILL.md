---
name: character-card-builder
description: >
  用火山 Seedream 制作角色资产，从参考图定画风、洗正脸、生成透明全身立绘，
  再交接 2D 空镜、日常生活场景与高难互动或特写制作。
---

# Character Card Builder

按需完成阶段 0–4。先读[公开工作流与预算](../../../docs/specs/STUDIO.md)，出图时按阶段复制[提示词模板](references/seedream-stage-prompts.md)。默认使用 [Go Studio](../../../README.md#独立-core-http-服务) 的火山方舟配方；批次制作使用 Go Studio 的「批次 JSON」，旧工具迁移见[运行与迁移](../../../docs/specs/OPERATIONS.md#migration)。

## 入口红绿灯

| 判定 | 标准 | 处理 |
| --- | --- | --- |
| 🟢 可用 | 清晰单人虚构角色图、布局清楚的白模或 2D 空镜、获授权且只展示衣物结构的穿搭图 | 按阶段绑定参考作用 |
| 🟡 慎用 | 轻微侧脸或遮挡、重光影、复杂背景或非写实 3D 角色渲染，且五官可辨 | 先核对身份特征，必要时补正面图 |
| 🔴 禁止 | 真人写实照、多人合照、严重糊图、脸部大面积遮挡、违规或无使用授权的参考图 | 换图后再发请求 |

工具不兜底极端违规原图。左右特征按人物自身左右记录，例如保留角色左侧发夹。第三方穿搭原图隔离在仓外，获准公开的出处仅在 README 或 CREDITS 标注。

## 路由与验收顺序

以下阶段编号、横屏镜头、价格和耗时沿用历史批次记录。制作 v1.2 单图时按[工坊现行流程](../../../docs/specs/STUDIO.md)选择模型和尺寸，按参考图数量与像素重新估价。

- **阶段 0**　默认用 [原创画风锚](assets/style-anchor.png)。另制用 5.5、`1536x1536`。选择 1:1 平视素颜胸像、中性白平衡、无帽子/兽耳/夸张配饰。输入已是干净的二次元赛璐璐立绘时，画风锚可省略。
- **阶段 1**　固定 5.5、`1536x1536`。原图锁身份，画风锚只管线条与上色，双图时明令禁止继承锚图的发色、发型、瞳色与衣着。始终输出 1:1 正面平视胸像，头顶留白、保留完整下巴、双肩和上胸，纯浅灰白素底。单独交正脸作人工验收，通过后才进入阶段 2，连续批产同样保留此闸门。
- **阶段 2**　固定 5.5、`1280x1920 --transparent`。按[穿搭指南](references/outfit-portrait-guide.md)选单图加文字穿搭，或正脸加第二张穿搭参考图。用包肩/圆领结构覆盖并移除阶段 1 旧衣，约 6.5 头身；显式决定兽尾等特征永久去留。验收完整轮廓、无旧衣残留和原生 Alpha。
- **阶段 3A**　用 5.5、`1920x1080` 精绘空镜母版。锁 Blender 机位、透视、家具相对位置，授权重绘低模材质和日常番光影，避免硬描边。
- **阶段 3B**　用 5.0-flash、`1920x1080`。固定机位柔光日常仅传「阶段 2 透明全身立绘 + 阶段 3A 2D 空镜」两张。禁用阶段 1 旧衣正脸；用单句明确主动动作，禁用「双手自然垂放」等复刻立绘的姿势描述。
- **阶段 4**　用 5.5、`1920x1080` 生成强方向光、坐卧交互和同房间近景微侧特写。换机位可用单张 2D 空镜作场景参考，无需补 Blender。坐沙发、上床等交互须写入「脱掉鞋履只穿袜子」。

5.5 即 `doubao-seedream-5-5-261028`，常规 ¥0.23/张、17–22 秒；透明 ¥0.30/张（多 ¥0.07）、60–90 秒（实测约 70 秒）。5.0-flash 即 `doubao-seedream-5-0-flash-260915`，¥0.12/张、11–12 秒。复用阶段 0 锚图时，1 正脸 + 1 透明全身 + 2 精绘空镜 + 4 日常 + 2 互动或特写合计 ¥1.93。¥6 可覆盖首轮和两套同配额返工。先离线估算再按阶段或模型执行，批次和状态见[生产与归档规则](references/batch-production-rules.md)。

## 交接

阶段 2 验收后，输出 `character_manifest.json` 交给 [Virtual Life Pack Builder](../virtual-life-pack-builder/SKILL.md)。分角色编号 `R01`、`R02`，只登记人工验收通过的资产。省略阶段 0 画风参考时，省略 `style_anchor`。阶段 3B 和阶段 4 的具体生图参考按模板传入。

```json
{
  "character_id": "char_01",
  "display_name": "Character Name",
  "style_anchor": ".agents/skills/character-card-builder/assets/style-anchor.png",
  "identity_front": "out/R01_front_face.png",
  "outfits": {
    "01_casual": "out/R01_full_01_casual.png"
  },
  "immutable_traits": [
    "hairclip on character's left",
    "green eyes and side-parted hair",
    "no tail in any outfit or scene"
  ]
}
```

- [单图起稿与身份验收](references/single-reference-guide.md)
- [透明立绘验收与可选画质增强](references/upscale-and-matting.md)
- [默认画风锚来源与用法](assets/README.md)
