"""Single source of truth for canonical scene_tag taxonomy, aliases, and fallback chains."""
from __future__ import annotations

import re

CANONICAL_SCENE_TAGS: tuple[str, ...] = (
    "balcony",
    "kitchen",
    "sofa",
    "bed",
    "desk",
    "mirror",
    "gaming",
    "chores",
    "default",
)

SCENE_TAG_ALIASES: dict[str, str] = {
    # balcony (includes legacy window_outdoor)
    "balcony": "balcony",
    "window_outdoor": "balcony",
    "window": "balcony",
    "outdoor": "balcony",
    "outside": "balcony",
    "street": "balcony",
    "park": "balcony",
    "atrium": "balcony",
    "阳台": "balcony",
    "窗边": "balcony",
    "窗外": "balcony",
    "窗户": "balcony",
    "户外": "balcony",
    "出门": "balcony",
    # kitchen (includes dining)
    "kitchen": "kitchen",
    "dining": "kitchen",
    "table": "kitchen",
    "cooking": "kitchen",
    "cook": "kitchen",
    "breakfast": "kitchen",
    "dinner": "kitchen",
    "noodle": "kitchen",
    "coffee": "kitchen",
    "tea": "kitchen",
    "厨房": "kitchen",
    "餐桌": "kitchen",
    "做饭": "kitchen",
    "煮": "kitchen",
    "夜宵": "kitchen",
    "咖啡": "kitchen",
    # sofa (includes living_room)
    "sofa": "sofa",
    "living_room": "sofa",
    "living": "sofa",
    "couch": "sofa",
    "tv": "sofa",
    "cat": "sofa",
    "lounge": "sofa",
    "沙发": "sofa",
    "客厅": "sofa",
    "撸猫": "sofa",
    "看番": "sofa",
    # bed (includes bedroom / wake_up)
    "bed": "bed",
    "bedroom": "bed",
    "wake_up": "bed",
    "wakeup": "bed",
    "sleep": "bed",
    "pajama": "bed",
    "lamp": "bed",
    "pillow": "bed",
    "wash": "bed",
    "床": "bed",
    "卧室": "bed",
    "起床": "bed",
    "被窝": "bed",
    "睡衣": "bed",
    "洗漱": "bed",
    "台灯": "bed",
    # desk (includes study / reading / writing)
    "desk": "desk",
    "study": "desk",
    "reading": "desk",
    "writing": "desk",
    "computer": "desk",
    "pc": "desk",
    "screen": "desk",
    "console": "desk",
    "work": "desk",
    "书桌": "desk",
    "学习": "desk",
    "办公": "desk",
    "电脑": "desk",
    "中控台": "desk",
    "工作台": "desk",
    "打卡": "desk",
    # mirror (includes try_on / dressing)
    "mirror": "mirror",
    "try_on": "mirror",
    "dressing": "mirror",
    "试衣镜": "mirror",
    "全身镜": "mirror",
    "对镜": "mirror",
    "试穿": "mirror",
    # gaming
    "gaming": "gaming",
    "game": "gaming",
    "gamepad": "gaming",
    "游戏": "gaming",
    "打游戏": "gaming",
    "手柄": "gaming",
    # chores
    "chores": "chores",
    "cleaning": "chores",
    "housework": "chores",
    "家务": "chores",
    "打扫": "chores",
    "收拾": "chores",
    # default
    "default": "default",
}

SCENE_FALLBACK_CHAINS: dict[str, tuple[str, ...]] = {
    "balcony": ("balcony", "sofa", "default"),
    "kitchen": ("kitchen", "sofa", "default"),
    "desk": ("desk", "sofa", "default"),
    "gaming": ("gaming", "desk", "sofa", "default"),
    "chores": ("chores", "sofa", "kitchen", "default"),
    "sofa": ("sofa", "default"),
    "bed": ("bed", "sofa", "default"),
    "mirror": ("mirror", "default"),
    "default": ("default",),
}

SCENE_TAG_KEYWORDS: tuple[tuple[str, tuple[str, ...]], ...] = (
    ("mirror", ("mirror", "dressing", "试衣镜", "全身镜", "对镜")),
    ("gaming", ("gaming", "gamepad", "打游戏", "游戏", "手柄")),
    ("chores", ("chores", "cleaning", "housework", "家务", "打扫", "收拾")),
    ("bed", ("bedroom", "bed", "wake_up", "sleep", "pajama", "lamp", "pillow", "wash", "床", "被窝", "卧室", "起床", "睡衣", "洗漱", "台灯")),
    ("desk", ("desk", "study", "reading", "writing", "computer", "pc", "screen", "console", "work", "书桌", "电脑", "中控台", "工作台", "打卡", "学习", "办公")),
    ("kitchen", ("kitchen", "dining", "cooking", "cook", "noodle", "coffee", "tea", "breakfast", "dinner", "厨房", "餐桌", "煮", "夜宵", "咖啡", "做饭")),
    ("sofa", ("sofa", "living_room", "living", "couch", "tv", "cat", "lounge", "沙发", "客厅", "撸猫", "看番")),
    ("balcony", ("balcony", "window_outdoor", "window", "outdoor", "street", "park", "atrium", "outside", "窗", "阳台", "户外", "出门", "大厅", "街")),
)


def normalize_scene_tag(raw: str | None, *, default: str = "default") -> str:
    """Normalize a raw scene tag or alias to its canonical scene_tag."""
    cleaned = str(raw or "").strip()
    if not cleaned:
        return default
    key = re.sub(r"[\s\-]+", "_", cleaned.lower())
    if key in SCENE_TAG_ALIASES:
        return SCENE_TAG_ALIASES[key]
    if cleaned.lower() in SCENE_TAG_ALIASES:
        return SCENE_TAG_ALIASES[cleaned.lower()]
    return key


def scene_fallback_chain(tag: str | None) -> tuple[str, ...]:
    """Return ordered fallback scene tags starting from the normalized tag."""
    canonical = normalize_scene_tag(tag)
    if canonical in SCENE_FALLBACK_CHAINS:
        return SCENE_FALLBACK_CHAINS[canonical]
    return (canonical, "sofa", "default")


def infer_scene_tag(*texts: str, default: str = "default") -> str:
    """Heuristically infer a canonical scene_tag from path/activity/tag text."""
    haystack = " ".join(str(t) for t in texts if t).lower()
    if not haystack.strip():
        return default
    for tag, keywords in SCENE_TAG_KEYWORDS:
        if any(kw in haystack for kw in keywords):
            return tag
    return default
