"""Wardrobe projections. Only delivery confirmation changes the fitting history."""
from __future__ import annotations

import random
import re

from .asset_picker import is_event_asset
from .scene_taxonomy import normalize_scene_tag


_EXCLUDE_LOUNGE_RE = re.compile(
    r"(?:不要|别穿|不想穿|不是|别选|别换|别来|换掉|排除).{0,4}(?:睡衣|居家服|家居服|居家|家居)|太居家|像睡衣|太像睡衣"
)
_EXCLUDE_OUTING_RE = re.compile(r"(?:不要|别穿|不想穿|不是|别选|别换|别来|太).{0,4}(?:正式|出门装|外出装|约会装)")
_EXCLUDE_CASUAL_RE = re.compile(r"(?:不要|别穿|不想穿|不是|别选|别换|别来|太).{0,4}(?:日常装|休闲装|随便)")
_OUTING_POS_RE = re.compile(r"出门|逛街|约会|出去玩|出去逛|见人|正式|外出")
_OUTING_RE = re.compile(r"出门|逛街|约会|出去玩|出去逛|见人|正式|外出|不要睡衣|不是睡衣|像睡衣|太居家|别穿睡衣")
_LOUNGE_RE = re.compile(r"睡衣|居家|家居|在家穿|睡觉|舒服点|软乎乎")
_CASUAL_RE = re.compile(r"日常|休闲|随便穿|轻便")
_SPECIFIC_GARMENT_RE = re.compile(
    r"旗袍|宇航服|汉服|婚纱|泳衣|泳装|比基尼|校服|水手服|jk|lolita|洛丽塔|女仆装|女仆|和服|浴衣|"
    r"西装|礼服|晚礼服|燕尾服|风衣|大衣|羽绒服|夹克|皮衣|卫衣|毛衣|针织衫|衬衫|衬衣|连衣裙|长裙|短裙|"
    r"百褶裙|半身裙|牛仔裤|背带裤|运动服|冲锋衣|马甲|开衫|斗篷|披风|制服|cosplay|cos|古装|唐装|中山装",
    re.IGNORECASE,
)
_OCCASION_ALIASES = {
    "outing": "outing",
    "外出": "outing",
    "出门": "outing",
    "约会": "outing",
    "lounge": "lounge",
    "居家": "lounge",
    "睡衣": "lounge",
    "casual": "casual",
    "日常": "casual",
    "休闲": "casual",
}


def _is_lounge_try_on(item) -> bool:
    explicit = str(item.get("occasion") or "").strip().lower()
    if explicit in ("lounge", "outing", "casual"):
        return explicit == "lounge"
    hay = " ".join([
        str(item.get("outfit") or ""),
        str(item.get("outfit_name") or ""),
        " ".join(str(a) for a in (item.get("aliases") or [])),
        " ".join(str(t) for t in (item.get("tags") or [])),
    ]).lower()
    return any(k in hay for k in ("pajama", "lounge", "sleep", "睡衣", "居家", "家居"))


def classify_outfit(item) -> str:
    """Return normalized occasion category: 'outing', 'lounge', or 'casual'."""
    explicit = _OCCASION_ALIASES.get(str(item.get("occasion") or "").strip().lower())
    if explicit:
        return explicit
    hay = " ".join([
        str(item.get("outfit") or ""),
        str(item.get("outfit_name") or ""),
        " ".join(str(a) for a in (item.get("aliases") or [])),
        " ".join(str(t) for t in (item.get("tags") or [])),
    ]).lower()
    if any(k in hay for k in ("pajama", "sleep", "睡衣")):
        return "lounge"
    if any(k in hay for k in ("home_casual", "居家休闲", "居家装", "casual", "日常")):
        return "casual"
    if any(k in hay for k in ("lounge", "居家", "家居")):
        return "lounge"
    return "outing"


def resolve_occasion_preferences(
    occasion: str | None,
    text: str,
    *,
    scene_hint: str | None = None,
    slot: str | None = None,
) -> tuple[set[str], set[str]]:
    """Split occasion intent into (include_occasions, exclude_occasions)."""
    include: set[str] = set()
    exclude: set[str] = set()

    explicit = _OCCASION_ALIASES.get(str(occasion or "").strip().lower())
    if explicit:
        include.add(explicit)

    raw = str(text or "")
    cleaned = raw
    for pattern, cat in (
        (_EXCLUDE_LOUNGE_RE, "lounge"),
        (_EXCLUDE_OUTING_RE, "outing"),
        (_EXCLUDE_CASUAL_RE, "casual"),
    ):
        if pattern.search(cleaned):
            exclude.add(cat)
            cleaned = pattern.sub(" ", cleaned)

    if _OUTING_POS_RE.search(cleaned) and "outing" not in exclude:
        include.add("outing")
    if _LOUNGE_RE.search(cleaned) and "lounge" not in exclude:
        include.add("lounge")
    if _CASUAL_RE.search(cleaned) and "casual" not in exclude:
        include.add("casual")

    if not include and not exclude:
        norm_scene = normalize_scene_tag(scene_hint, default="") if scene_hint else ""
        if norm_scene == "bed" or slot == "late_night":
            include.add("lounge")
        elif norm_scene == "balcony":
            include.add("outing")

    return include, exclude


def resolve_occasion(
    occasion: str | None,
    text: str,
    *,
    scene_hint: str | None = None,
    slot: str | None = None,
) -> str | None:
    """Resolve primary occasion preference from explicit param, user text, or scene context."""
    include, exclude = resolve_occasion_preferences(
        occasion, text, scene_hint=scene_hint, slot=slot
    )
    for preferred in ("outing", "lounge", "casual"):
        if preferred in include:
            return preferred
    if "lounge" in exclude and "outing" not in exclude:
        return "outing"
    return None


def is_preview(item):
    return item.get("mode") == "try_on" or "try_on" in item.get("tags", [])


def wearable(item, slot):
    return (not is_preview(item) and item.get("mode") != "reference" and not is_event_asset(item)
            and item.get("outfit_type") == "daily" and item["time_slot"] == slot
            and item["room"] == "home" and item["media_type"] == "image")


def fact(state, slot, mode, reason, **extra):
    guidance = {
        "fitting_request": "本轮涉及试穿，画面以试穿工具返回的信息为准。",
        "limit_reached": "本次不附图。按角色性格自然婉拒这次试穿，顺着话题聊，不约定下次时间。",
        "outfit_unavailable": "本次不附图。自然询问想看哪一款，不虚构换衣过程、故障或发图承诺。",
        "scene_unavailable": "本次不附图。顺着最新聊的话题自然文字接话，严禁提及拍照失败、手机、相机、衣柜或不出画。",
    }
    return dict(ok=True, mode=mode, reason=reason, should_send_image=False, is_sticky=False,
                daily_outfit=state["daily_outfit"], time_slot=slot, scene_tag="", item_id="",
                media_path=None, raw_media_path=None, media_type="image", activity="",
                room=state["current_room"], active_event=state.get("active_event"),
                prompt_context=guidance.get(reason, f"本次不附图。{reason}"),
                changes_daily_outfit=False, **extra)


def resolve(items, hint):
    key = hint.strip().casefold()
    if not key:
        return None
    for item in items:
        if key == item["outfit"].casefold():
            return item["outfit"]
    found = {item["outfit"] for item in items
             if key in [a.casefold() for a in [item.get("outfit_name") or "", *item.get("aliases", [])]]}
    return next(iter(found)) if len(found) == 1 else None


def detect(text):
    if re.search(r"衣橱|有哪些衣服|有什么衣服|哪些穿搭", text):
        return "wardrobe"
    if re.search(r"今天就穿|就穿这套|正式换上", text):
        return "wear"
    if re.search(r"试穿|穿给我看看|试一件|换一件看看|换一套看看|换套看看|试一下.{0,12}(裙|衣|套|装|服|袍)|对镜试衣", text):
        return "try_on"
    return "daily"


def record_preview(state, now, outfit, path, window):
    events = [e for e in state.get("fittings", []) if e["at"] > now - window]
    events.append(dict(at=now, outfit=outfit, path=path))
    state.update(fittings=events, last_mode="try_on")


def evaluate(state, items, slot, mode, hint, text, now, config, allow, resend,
             occasion=None, scene_hint=None, character_id=None):
    if character_id is not None:
        target_cid = str(character_id).strip()
        default_cid = getattr(config, "default_character_id", "dafeyu")
        items = [
            x for x in items
            if (str(x.get("character_id") or default_cid).strip() or default_cid) == target_cid
        ]
    previews = [x for x in items if is_preview(x) and not is_event_asset(x)
                and x["media_type"] == "image" and x["scene_tag"] == "mirror"]
    window = config.try_on_minutes * 60
    history = [e for e in state.get("fittings", []) if e["at"] > now - window]
    count = len(history)
    limit = config.try_on_limit
    quota = dict(attempt_count=count, remaining=max(0, limit-count),
                 fatigue_level=min(count, 3), limit_reached=count >= limit)
    daily = {x["outfit"]: x.get("outfit_name") or x["outfit"] for x in items if wearable(x, slot)}
    mirror_ids = {x["outfit"] for x in previews}
    both = [name for oid, name in daily.items() if oid in mirror_ids]
    if mode == "wardrobe":
        options = {}
        for x in previews:
            oid = x["outfit"]
            cat = classify_outfit(x)
            options[oid] = dict(
                id=oid,
                name=x.get("outfit_name") or oid,
                can_wear=oid in daily,
                is_lounge=(cat == "lounge"),
                occasion=cat,
            )
        result = fact(state, slot, mode, "wardrobe", outfits=list(options.values()), wearable=daily, **quota)
        outing_names = [x["name"] for x in options.values() if not x["is_lounge"]]
        lounge_names = [x["name"] for x in options.values() if x["is_lounge"]]
        parts = ["本次不附图。"]
        if outing_names:
            parts.append("外出穿搭可试穿：" + "、".join(outing_names) + "。")
        if lounge_names:
            parts.append("居家/睡衣可试穿：" + "、".join(lounge_names) + "。")
        if not outing_names and not lounge_names:
            parts.append("可试穿：" + "、".join(x["name"] for x in options.values()) + "。")
        if both and count < limit:
            parts.append("可以先展示再选作今天穿搭的有" + "、".join(both) + "。")
        if daily:
            parts.append("日常可选" + "、".join(daily.values()) + "。只回答所问，不主动承诺拍照。")
        result["prompt_context"] = "".join(parts)
        return result

    if mode == "try_on" and count >= limit and not resend:
        return fact(state, slot, mode, "limit_reached", **quota,
                    retry_after_seconds=max(1, int(history[-limit]["at"] + window - now + .999)))
    random_request = hint in ("随机", "random", "换一件")
    if random_request:
        hint = None
    if hint in ("这套", "上一套", "这套衣服", "刚才那套") or (mode == "wear" and not hint and "这套" in text):
        if not history:
            return fact(state, slot, mode, "outfit_unavailable", **quota)
        hint = history[-1]["outfit"]
    oid = resolve(items, hint) if hint else None
    if not hint and not resend and not random_request:
        matches = [
            (len(a), x["outfit"])
            for x in items
            for a in [x["outfit"], *x.get("aliases", [])]
            if len(a) >= 2
            and a.casefold() in text.casefold()
            and not re.search(rf"(?:不要|别穿|不想穿|不是|别选|别换|像|太像).{{0,4}}{re.escape(a)}", text, re.IGNORECASE)
        ]
        if matches:
            longest = max(size for size, _ in matches)
            ids = {outfit for size, outfit in matches if size == longest}
            if len(ids) != 1:
                return fact(state, slot, mode, "outfit_unavailable", **quota)
            oid = ids.pop()
        elif mode == "wear" and history and not text:
            oid = history[-1]["outfit"]
        elif mode == "try_on":
            # Priority 2: explicit unknown garment noun -> honest outfit_unavailable.
            has_unknown_garment = bool(
                _SPECIFIC_GARMENT_RE.search(text)
                and not re.search(
                    r"(?:不要|别穿|不想穿|不是|别选|别换).{0,4}" + _SPECIFIC_GARMENT_RE.pattern,
                    text,
                    re.IGNORECASE,
                )
            )
            if has_unknown_garment:
                return fact(state, slot, mode, "outfit_unavailable", **quota)
            # Priority 3: occasion / exclusion preference -> proceed to filtered pool.
            text_inc, text_exc = resolve_occasion_preferences(occasion, text)
            if not (text_inc or text_exc):
                # Priority 4 vs unknown specific description: open requests proceed, specific unknowns reject.
                if re.search(r"(?:试穿|试一下).+|.+穿给我看看", text) and not re.search(
                    r"随机|随便|换一|任意|试穿一下[吧呀！!。]*$|试穿一件[吧呀！!。]*$|试一件[吧呀！!。]*$|^(?:给|让)?我?穿给我看看[吧呀！!。]*$",
                    text,
                ):
                    return fact(state, slot, mode, "outfit_unavailable", **quota)
    if mode == "wear":
        if oid not in daily:
            result = fact(state, slot, mode, "outfit_unavailable")
            if oid in mirror_ids:
                result["prompt_context"] = (
                    "本次不附图。接住对方的喜欢，按角色偏好自然表达今天想穿别的。"
                    "不描述尝试失败，不编造故障，不宣称已选定。")
                if both and count < limit:
                    result["prompt_context"] += "若提议先看再决定，只从这些款式选：" + "、".join(both) + "。"
                else:
                    result["prompt_context"] += "聊当下的穿搭感受，不主动提议再试或拍照。"
            return result
        result = fact(state, slot, mode, "outfit_selected", outfit_id=oid)
        if allow:
            result["changes_daily_outfit"] = state["daily_outfit"] != oid
            if result["changes_daily_outfit"]:
                state.update(daily_outfit=oid, sticky_state=None, current_room="home", last_mode="daily")
            result.update(daily_outfit=oid, prompt_context=f"本次不附图。今天选定了{daily[oid]}。")
        else:
            result["reason"] = "not_applied"
        return result

    if resend:
        pool = [x for x in previews if history and x["abs_path"] == history[-1]["path"]]
    elif hint or oid:
        pool = [x for x in previews if x["outfit"] == oid]
    else:
        used = {e["outfit"] for e in history}
        pool = [x for x in previews if x["outfit"] not in used] or previews
        if history:
            pool = [x for x in pool if x["outfit"] != history[-1]["outfit"]] or pool
        inc_occ, exc_occ = resolve_occasion_preferences(occasion, text, scene_hint=scene_hint, slot=slot)
        if not inc_occ and not exc_occ and history:
            remembered = _OCCASION_ALIASES.get(str(state.get("last_try_on_occasion") or "").strip().lower())
            if remembered:
                inc_occ.add(remembered)
        if exc_occ:
            pool = [x for x in pool if classify_outfit(x) not in exc_occ]
            if not pool:
                pool = [x for x in previews if classify_outfit(x) not in exc_occ]
                if history and len(pool) > 1:
                    pool = [x for x in pool if x["outfit"] != history[-1]["outfit"]] or pool
        if pool and inc_occ:
            if "outing" in inc_occ:
                outing_pool = [x for x in pool if classify_outfit(x) == "outing"] or [
                    x for x in pool if classify_outfit(x) != "lounge"
                ]
                if outing_pool:
                    pool = outing_pool
            elif "lounge" in inc_occ:
                lounge_pool = [x for x in pool if classify_outfit(x) == "lounge"]
                if lounge_pool:
                    pool = lounge_pool
            elif "casual" in inc_occ:
                casual_pool = [x for x in pool if classify_outfit(x) == "casual"] or [
                    x for x in pool if classify_outfit(x) != "lounge"
                ]
                if casual_pool:
                    pool = casual_pool
        primary_occasion = next((o for o in ("outing", "lounge", "casual") if o in inc_occ), None)
        if primary_occasion is None and "lounge" in exc_occ and "outing" not in exc_occ:
            primary_occasion = "outing"
        if primary_occasion and allow:
            state["last_try_on_occasion"] = primary_occasion
    if not pool:
        result = fact(state, slot, mode, "outfit_unavailable", **quota)
        if not resend and oid in daily:
            result["prompt_context"] = (
                f"本次不附图。可以聊聊{daily[oid]}，问对方今天想不想选它。"
                "不声称已换上，不编造故障或承诺试拍。")
        return result
    pic = random.choice(pool)
    n = count + int(allow and not resend)
    if not allow:
        context = "本次不附图。自然接话，不声称已经拍照或发图。"
    elif resend:
        context = "重发之前的试穿照，沿用原来的画面。" + pic["activity"]
    else:
        mood = ("可以期待对方的评价。" if n == 1 else
                "可以轻松调侃或比较两套的风格。" if n == 2 else
                "可以稍显疲惫，也可以继续聊衣服本身。")
        context = (f"{pic['activity']} 围绕眼前的穿搭和对方的话自然互动。"
                   f"{mood}语气随角色和上下文自由选择，不主动安排后续，也不提前拒绝未提出的请求。")
    result = fact(state, slot, mode, "preview", outfit_id=pic["outfit"], resend=resend,
                  attempt_count=n, remaining=max(0, limit-n), fatigue_level=min(n, 3), limit_reached=False)
    result.update(item_id=pic["id"], scene_tag="mirror", activity=pic["activity"],
                  room=pic["room"], should_send_image=allow, media_path=pic["abs_path"] if allow else None,
                  prompt_context=context)
    return result
