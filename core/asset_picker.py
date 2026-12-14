"""Pure Python asset loader and 3-tier fallback picker with event isolation."""
from __future__ import annotations

from collections.abc import Callable
import json
from pathlib import Path
import random


from .scene_taxonomy import (
    SCENE_TAG_KEYWORDS,
    infer_scene_tag as _infer_canonical_scene_tag,
    normalize_scene_tag,
)

DEFAULT_CHARACTER_ID = "dafeyu"


def infer_scene_tag(rel_path: str, activity: str = "", tags: list[str] | None = None) -> str:
    """Heuristically infer a canonical scene_tag (balcony/kitchen/sofa/bed/desk/mirror/gaming/chores/default)."""
    return _infer_canonical_scene_tag(rel_path, activity, *(tags or []))


def _normalize_slot(raw: str) -> str:
    s = raw.strip().lower()
    if s in ("morning", "afternoon", "noon", "daytime", "day"):
        return "day"
    if s in ("evening", "dusk", "sunset"):
        return "evening"
    if s in ("night", "night_lamp", "late_night", "latenight", "midnight"):
        return "late_night"
    return s or "day"


def load_manifest(
    assets_dir: Path,
    manifest_filename: str | Path = "manifest.json",
    *,
    resolve_media: Callable[[Path, str], Path | None] | None = None,
    default_character_id: str = DEFAULT_CHARACTER_ID,
    character_id: str | None = None,
) -> list[dict]:
    """Load manifest.json (or legacy album_manifest.json) and normalize fields."""
    manifest_path = assets_dir / manifest_filename
    if not manifest_path.is_file():
        legacy_path = assets_dir / "album_manifest.json"
        if not legacy_path.is_file():
            return []
        manifest_path = legacy_path

    try:
        raw = json.loads(manifest_path.read_text(encoding="utf-8-sig"))
    except Exception:
        return []

    normalized: list[dict] = []
    entries = raw.get("items") if isinstance(raw, dict) else None
    previews = raw.get("try_on_items") if isinstance(raw, dict) else None
    entries = list(entries) if isinstance(entries, list) else []
    if isinstance(previews, list):
        entries.extend(dict(x, mode="try_on") for x in previews if isinstance(x, dict))
    for entry in entries:
        if not isinstance(entry, dict):
            continue
        raw_rel = str(entry.get("rel_path") or entry.get("file") or "").replace("\\", "/")
        rel = raw_rel.lstrip("/")
        if not rel:
            continue
        if resolve_media is None:
            abs_path = (assets_dir / rel).resolve()
        else:
            abs_path = resolve_media(assets_dir, raw_rel)
        if abs_path is None or not abs_path.is_file():
            continue

        room = str(entry.get("room") or ("black_site" if entry.get("category") == "delta-trip" else "home")).strip()
        raw_slot = entry.get("time_slot")
        if raw_slot:
            time_slot = _normalize_slot(str(raw_slot))
        else:
            legacy_slots = [_normalize_slot(str(x)) for x in (entry.get("time_slots") or [])]
            time_slot = legacy_slots[0] if legacy_slots else "day"

        outfit = str(entry.get("outfit") or entry.get("outfit_id") or "default").strip()
        media_type = str(entry.get("media_type") or ("gif" if rel.lower().endswith(".gif") else "image")).strip()
        activity = str(entry.get("activity") or entry.get("caption") or "").strip()
        tags = [str(t) for t in (entry.get("tags") or entry.get("scene_tags") or []) if str(t).strip()]
        guests = [str(g).strip() for g in (entry.get("guests") or []) if str(g).strip()]
        event_tag = str(entry.get("event_tag") or "").strip()
        keywords = [str(k).strip() for k in (entry.get("keywords") or []) if str(k).strip()]
        raw_scene_tag = str(entry.get("scene_tag") or "").strip()
        scene_tag = normalize_scene_tag(raw_scene_tag) if raw_scene_tag else infer_scene_tag(rel, activity, tags)

        normalized.append(
            {
                "id": str(entry.get("id") or rel),
                "source": str(entry.get("source") or ""),
                "character_id": str(entry.get("character_id") or default_character_id).strip() or default_character_id,
                "rel_path": rel,
                "abs_path": str(abs_path),
                "media_type": media_type,
                "room": room,
                "time_slot": time_slot,
                "outfit": outfit,
                "scene_tag": scene_tag,
                "activity": activity,
                "tags": tags,
                "guests": guests,
                "event_tag": event_tag,
                "keywords": keywords,
                "mode": entry.get("mode", "daily"),
                "outfit_type": entry.get("outfit_type", "daily"),
                "outfit_name": str(entry.get("outfit_name") or ""),
                "occasion": str(entry.get("occasion") or "").strip().lower(),
                "owner_id": str(entry.get("owner_id") or "").strip(),
                "aliases": [str(x).strip() for x in entry.get("aliases", []) if x],
            }
        )
    if character_id is not None:
        target_cid = str(character_id).strip()
        return [it for it in normalized if it["character_id"] == target_cid]
    return normalized


def _is_chibi(item: dict) -> bool:
    outfit = str(item.get("outfit") or "").lower()
    tags = [str(t).lower() for t in (item.get("tags") or [])]
    return outfit.startswith("chibi_") or "chibi" in tags


def _is_gif(item: dict) -> bool:
    return item.get("media_type") == "gif" or str(item.get("rel_path") or "").lower().endswith(".gif")


def matches_asset_keywords(item: dict, user_text: str) -> bool:
    """Return True if user_text contains any keyword configured on this asset."""
    text_low = str(user_text or "").strip().lower()
    if not text_low:
        return False
    for kw in item.get("keywords") or []:
        k = str(kw).strip().lower()
        if k and k in text_low:
            return True
    return False


def is_event_asset(item: dict) -> bool:
    """Return True if an asset belongs to a guest visit or special event pool."""
    return bool(item.get("guests") or item.get("event_tag"))


def filter_event_assets(
    items: list[dict],
    *,
    event_tag: str = "",
    guests: list[str] | None = None,
    room: str | None = None,
    time_slot: str | None = None,
) -> list[dict]:
    """Return assets matching the specified event_tag and/or guests."""
    guest_set = {str(g).strip() for g in (guests or []) if str(g).strip()}
    matched: list[dict] = []
    for it in items:
        if not is_event_asset(it):
            continue
        if event_tag and it.get("event_tag") != event_tag:
            continue
        if guest_set and not (guest_set & set(it.get("guests") or [])):
            continue
        if room is not None and it.get("room") != room:
            continue
        if time_slot is not None and it.get("time_slot") != time_slot:
            continue
        matched.append(it)
    return matched


def same_photo_setup(item: dict, anchor: dict) -> bool:
    fields = ("room", "time_slot", "outfit", "scene_tag", "media_type", "event_tag")
    if any(item.get(key) != anchor.get(key) for key in fields):
        return False
    if set(item.get("guests") or []) != set(anchor.get("guests") or []) or _is_chibi(item) != _is_chibi(anchor):
        return False
    # An unclassified room alone cannot establish that two photos show the same activity.
    if anchor.get("scene_tag", "default") == "default":
        return bool(anchor.get("activity") and item.get("activity") == anchor["activity"])
    return True


def pick_companion_photo(
    items: list[dict], anchor: dict, *, sent_paths: list[str], recent_paths: list[str],
) -> dict | None:
    """Stay in the same shot setup. Never use the normal cross-scene fallbacks here."""
    candidates = [
        item for item in items
        if item["abs_path"] not in sent_paths and item["id"] != anchor["id"] and same_photo_setup(item, anchor)
    ]
    fresh = [item for item in candidates if item["abs_path"] not in recent_paths]
    return random.choice(fresh or candidates) if candidates else None


def _pick_from_tiers(
    tiers: list[list[dict]],
    *,
    recent_set: set[str],
    recent_scene_tags: list[str],
) -> dict | None:
    """Pick from ordered tiers, avoiding recent paths and consecutive identical scene_tags."""
    # Never trade a matching outfit or time slot for a less recent composition.
    tier = next((items for items in tiers if items), None)
    if tier is None:
        return None

    last_tag = recent_scene_tags[-1] if recent_scene_tags else ""
    recent_tag_set = {t for t in recent_scene_tags[-2:] if t}
    fresh = [it for it in tier if it.get("abs_path") not in recent_set]
    pool = fresh or tier
    unseen = [it for it in pool if it.get("scene_tag", "default") not in recent_tag_set]
    different = [it for it in pool if it.get("scene_tag", "default") != last_tag]
    return random.choice(unseen or different or pool)


def pick_asset(
    items: list[dict],
    *,
    room: str,
    time_slot: str,
    daily_outfit: str,
    character_id: str | None = None,
    recent_paths: list[str] | None = None,
    recent_scene_tags: list[str] | None = None,
    prefer_chibi: bool = False,
    prefer_gif: bool = False,
    prefer_photo: bool = False,
    scene_hint: str | None = None,
    outfit_hint: str | None = None,
    soft_gif: bool = False,
    exclude_item_id: str = "",
    allow_cross_room_fallback: bool = True,
    active_event_tag: str = "",
    active_guests: list[str] | None = None,
    user_text: str = "",
) -> dict | None:
    """Pick an asset using 3-tier progressive fallback with strict normal/event pool isolation."""
    if character_id is not None:
        target_cid = str(character_id).strip()
        items = [it for it in items if (str(it.get("character_id") or DEFAULT_CHARACTER_ID).strip() or DEFAULT_CHARACTER_ID) == target_cid]
    if not items:
        return None

    recent_set = set(recent_paths or [])
    scene_history = [str(t).strip() for t in (recent_scene_tags or []) if str(t).strip()]
    has_active_event = bool(active_event_tag or (active_guests and len(active_guests) > 0))

    if has_active_event:
        # Strict isolation: event mode only picks from matching event/guest pool
        pool = filter_event_assets(
            items,
            event_tag=active_event_tag,
            guests=active_guests,
        )
        if not pool and active_event_tag:
            pool = filter_event_assets(items, event_tag=active_event_tag)
    else:
        # Strict isolation: normal mode NEVER picks guest/event assets
        pool = [it for it in items if not is_event_asset(it)]

    pool = [it for it in pool if it.get("mode") not in ("try_on", "reference") and "try_on" not in it.get("tags", [])
            and it.get("outfit_type") != "try_on_only"]
    if not pool:
        return None

    room_pool = [it for it in pool if it.get("room") == room]
    if not room_pool and allow_cross_room_fallback:
        room_pool = pool
    if not room_pool:
        return None

    # Choose the best available context before applying pose, format and history preferences.
    matching_slot = [it for it in room_pool if it.get("time_slot") == time_slot]
    matching_outfit = [it for it in matching_slot if it.get("outfit") == daily_outfit]
    if not prefer_chibi and not has_active_event:
        room_pool = matching_outfit or matching_slot or room_pool
    if prefer_photo and not (soft_gif and any(_is_gif(it) for it in matching_outfit)):
        room_pool = [it for it in room_pool if not _is_gif(it)] or room_pool
    if exclude_item_id:
        room_pool = [it for it in room_pool if it.get("id") != exclude_item_id] or room_pool

    intent_tiers: list[list[dict]] = []

    if user_text:
        kw_hits = [it for it in room_pool if matches_asset_keywords(it, user_text)]
        if kw_hits:
            if prefer_gif:
                intent_tiers.append([it for it in kw_hits if _is_gif(it) and it.get("time_slot") == time_slot])
            intent_tiers.extend([
                [it for it in kw_hits if it.get("time_slot") == time_slot],
                kw_hits,
            ])

    if prefer_gif:
        intent_tiers.extend([
            [it for it in room_pool if _is_gif(it) and it.get("time_slot") == time_slot],
            [it for it in room_pool if _is_gif(it)],
        ])
    if prefer_chibi:
        intent_tiers.extend([
            [it for it in room_pool if _is_chibi(it) and it.get("time_slot") == time_slot],
            [it for it in room_pool if _is_chibi(it)],
        ])

    if prefer_chibi or has_active_event:
        intent_tiers.extend([
            [it for it in room_pool if it.get("time_slot") == time_slot and it.get("outfit") == daily_outfit],
            [it for it in room_pool if it.get("time_slot") == time_slot],
        ])
    tiers = [*intent_tiers, room_pool]
    if scene_hint or outfit_hint or soft_gif:
        # Never promote a relaxed time/outfit fallback on account of a hint.
        tier = next(t for t in tiers if t)
        candidates = [it for it in tier if it["time_slot"] == time_slot and it["outfit"] == daily_outfit]
        if soft_gif:
            candidates = [it for it in candidates if _is_gif(it)] or candidates
        for key, hint in (("scene_tag", scene_hint), ("outfit", outfit_hint)):
            if hint:
                candidates = [it for it in candidates if it.get(key) == hint] or candidates
        if candidates:
            tiers = [candidates]
    return _pick_from_tiers(
        tiers,
        recent_set=recent_set,
        recent_scene_tags=scene_history,
    )
