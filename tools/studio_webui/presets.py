"""Stage presets, reference traffic-light rules, and ETA/cost metadata for Studio WebUI."""
from __future__ import annotations

from typing import Any

from core.image_gen import create_provider
from tools.studio_webui.catalog import DEFAULT_CHANNEL, StudioChannel

STAGE_PRESETS: list[dict[str, Any]] = [
    {
        "id": "stage_1",
        "name": "阶段 1 · 洗正脸锚图",
        "short_name": "阶段1 正脸锚",
        "size": "1536x1536",
        "transparent": False,
        "shot_mode": "standard",
        "scene_tag": "portrait_anchor",
        "description": "锁定角色五官、发色、瞳色与统一画风，产出正脸平视标准锚图。",
        "prompt_template": (
            "以图1作为角色身份与面部特征参考，以图2作为2D赛璐璐平涂画风与线条参考。"
            "生成正面平视半身肖像锚图，自然睁眼，眉眼放松，嘴唇自然闭合，纯浅灰简洁背景，"
            "干净赛璐璐平涂阴影，无多余文字与水印。"
        ),
    },
    {
        "id": "stage_2",
        "name": "阶段 2 · 全身透明底",
        "short_name": "阶段2 全身透明底",
        "size": "1280x1920",
        "transparent": True,
        "shot_mode": "standard",
        "scene_tag": "fullbody_transparent",
        "description": "使用 原生 RGBA 透明底产出全身立绘，方便后续任意换景与桌面伴侣复用。",
        "prompt_template": (
            "以图1锁定角色正脸身份，以图2锁定赛璐璐平涂画风，以图3作为全身穿搭款式参考。"
            "生成正面站立全身立绘，头身比协调，四肢完整入画，透明背景（RGBA），"
            "边缘干净无白边毛刺，无地面投影，无文字水印。"
        ),
    },
    {
        "id": "stage_3a",
        "name": "阶段 3A · 白模转 2D 空镜",
        "short_name": "阶段3A 白模转空镜",
        "size": "1920x1080",
        "transparent": False,
        "shot_mode": "fixed_plate",
        "scene_tag": "desk",
        "description": "将 Blender 3D 白模/色块机位图转为 2D 二次元无人空镜底板。",
        "prompt_template": (
            "严格保持图1的3D白模透视、机位角度与家具布局不变，参考图2的2D赛璐璐配色与光影质感，"
            "将其重绘为精致的2D二次元动漫室内无人空镜，画面中不出现任何人物，午后柔和自然光。"
        ),
    },
    {
        "id": "stage_3b",
        "name": "阶段 3B · 常规日常融合",
        "short_name": "阶段3B 日常融合",
        "size": "1920x1080",
        "transparent": False,
        "shot_mode": "fixed_plate",
        "scene_tag": "desk",
        "description": "复用正脸锚/全身立绘与 2D 空镜底板，批量低成本生成日常互动生活照。",
        "prompt_template": (
            "以图1作为角色身份与穿搭参考，以图2作为固定室内场景底板。"
            "角色自然融入图2的书桌前，坐在椅子上专注看屏幕，光影方向与室内暖光一致，"
            "保持2D赛璐璐平涂画风统一，无穿帮与多余肢体。"
        ),
    },
    {
        "id": "stage_4",
        "name": "阶段 4 · 高难交互/换机位特写",
        "short_name": "阶段4 特写交互",
        "size": "1920x1080",
        "transparent": False,
        "shot_mode": "same_room_reangle",
        "scene_tag": "sofa",
        "description": "处理近景表情特写、复杂手部交互或同房间换机位构图。",
        "prompt_template": (
            "以图1锁定角色面部与发型，以图2保持同一房间装修风格与色调。"
            "切换为近景过肩/斜侧面特写机位，角色手持热饮微笑看向镜头，"
            "手部结构准确，表情生动自然，2D番剧级细腻光影。"
        ),
    },
]

TRAFFIC_LIGHT_RULES: dict[str, list[str]] = {
    "green": [
        "按配方提示准备参考图。正脸与全身配方可自动加入公开画风锚；生活照依次使用透明立绘和 2D 空镜。",
        "阶段 3B 适合批量生成日常生活照，提交前请核对预估费用。",
    ],
    "yellow": [
        "透明底的费用和耗时可能与普通出图不同。",
        "Blender 白模转空镜时，输入白模图宽高比须与输出尺寸（如 16:9）一致。",
    ],
    "red": [
        "请先确认所选模型支持透明底和所需的参考图数量。",
        "严禁将带 UI 截屏、水印或重度模糊的图直接当作角色身份锚。",
    ],
}

def get_stages(channel: StudioChannel) -> list[dict[str, Any]]:
    return [
        {**stage, "model": channel.stage_models[stage["id"]]}
        for stage in STAGE_PRESETS if stage["id"] in channel.stage_models
    ]


def starter_recipes(channel: StudioChannel) -> list[dict[str, Any]]:
    """Resolve recipe defaults without instantiating drivers during a submission."""
    by_stage = {stage["id"]: stage for stage in get_stages(channel)}
    recipes = [
        (
            "face_anchor",
            "stage_1",
            (
                "以图1锁定身份、五官、发色、瞳色与发饰。"
                "生成日系赛璐璐动漫半身正面特写锚图，清新通透光影，自然温柔浅笑，线条干净，柔和浅灰素底，无文字水印。"
            ),
            [("identity", "角色身份原图", True)],
        ),
        (
            "fullbody_transparent",
            "stage_2",
            (
                "严格保持图1中的角色面部特征、发色发型、瞳色与发饰完全一致。"
                "生成该角色的完整全身正面站姿立绘：下身搭配常服穿搭，姿态自然放松，双手轻垂身侧，"
                "完整露出头部到脚部无裁切，纯透明背景（RGBA），边缘干净无白边，无地面投影与水印。"
            ),
            [("face_anchor", "已确认的正脸锚图", True), ("outfit_ref", "参考穿搭（可选）", False)],
        ),
        (
            "life_photo",
            "stage_3b",
            (
                "参考图1的角色全身穿搭与五官细节，参考图2的固定室内空镜与午后光影布局。"
                "角色自然融入图2的室内环境，透视与比例真实协调，保持2D赛璐璐平涂画风统一，无穿帮与多余肢体。"
            ),
            [("fullbody_transparent", "角色透明全身立绘", True), ("scene_plate", "固定机位 2D 空镜", True)],
        ),
        (
            "life_photo_pro",
            "stage_4",
            (
                "参考图1的角色外貌、发型、五官与穿搭细节，参考图2的房间空镜与光影布局。"
                "生成电影感日系动漫生活照精修成片：可切换为窗边近景特写或自然互动构图，"
                "温暖光影洒在发丝与衣物上，手部与透视结构准确，无文字水印。"
            ),
            [("draft_or_character", "阶段3打底图或角色立绘", True), ("scene_or_constraint", "2D 空镜 / 原机位约束", True)],
        ),
    ]
    result = []
    for recipe_id, stage_id, prompt, slots in recipes:
        if stage_id not in by_stage:
            continue
        stage = by_stage[stage_id]
        model, size, transparent = stage["model"], stage["size"], stage["transparent"]
        has_style_anchor = recipe_id in ("face_anchor", "fullbody_transparent")
        style_note = "图2只参考其线条、平涂和阴影；勿沿用图2的五官、发色、发型、瞳色、服装或发饰。"
        result.append({
            "id": recipe_id,
            "stage_id": stage_id,
            "name": stage["short_name"],
            "provider": channel.provider, "channel": channel.id,
            "model": model,
            "size": size,
            "transparent": transparent,
            "shot_mode": stage["shot_mode"],
            "scene_tag": stage["scene_tag"],
            "prompt_template": prompt + style_note if has_style_anchor else prompt,
            "prompt_without_style_anchor": prompt,
            "use_builtin_style_anchor": has_style_anchor,
            "reference_slots": [
                {"position": index, "id": slot_id, "label": label, "required": required}
                for index, (slot_id, label, required) in enumerate(slots, 1)
            ],
        })
    return result


def get_starter_presets(
    channel: StudioChannel = DEFAULT_CHANNEL, config: dict | None = None,
) -> list[dict[str, Any]]:
    """Price only the displayed defaults. Submitted jobs use their actual references."""
    recipes = starter_recipes(channel)
    for recipe in recipes:
        spec = channel.model(recipe["model"])
        refs = sum(slot["required"] for slot in recipe["reference_slots"]) + recipe["use_builtin_style_anchor"]
        spec.validate(recipe["transparent"], refs)
        driver = create_provider(channel.provider, config=config, model_override=spec.id)
        estimate = driver.estimate_cost(1, size=recipe["size"], transparent=recipe["transparent"], ref_count=refs)
        recipe.update({key: estimate[key] for key in ("unit_price_cny", "unit_price_usd", "currency")})
        recipe.update(spec.timing(recipe["transparent"]))
    return recipes
