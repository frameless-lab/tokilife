"""Pure Python zero-dependency virtual life state machine with configurable events."""
from __future__ import annotations

from collections.abc import Callable
from dataclasses import dataclass
from datetime import datetime
import json
from pathlib import Path
import random
import re
from typing import Protocol
from zoneinfo import ZoneInfo

from . import wardrobe
from .scene_taxonomy import normalize_scene_tag
from .asset_picker import (
    filter_event_assets,
    is_event_asset,
    load_manifest,
    matches_asset_keywords,
    pick_asset,
    pick_companion_photo,
    same_photo_setup,
)

OUTFIT_FILENAME_TO_ID: dict[str, str] = {}
OUTFIT_ID_TO_FILENAME: dict[str, str] = {}

OUTFIT_CHANGE_RE = re.compile(
    r"(换套衣服|换身衣服|换件衣服|换穿搭|换个穿搭|换装|穿别的|去换衣服|今天穿什么|看看穿搭|换一套|穿.*风)"
)
EXPLICIT_LIFE_STATUS_RE = re.compile(
    r"(在干嘛|干啥呢|干嘛呢|在做什么|在忙什么|你在哪|人在哪|在哪儿|看看你|发张自拍|自拍|拍张照|去哪玩|摸鱼完没|还在干嘛|换个地方|别的地方|去别处|逛逛|换个姿势|再拍一张|再发一张|动图|动一动|会动的|gif|GIF)"
)
EXPLICIT_MEDIA_REQUEST_RE = re.compile(
    r"看看你|自拍|还想看(?:你|照|一张)|动图|动一动|会动的|gif|GIF"
    r"|(?:拍|发)(?:给我)?一?张|(?:拍|发)个?(?:照|图)"
    r"|(?:想看|给我看|看看|来一?张).{0,16}(?:照片|相片|图片|照相|的图)"
    r"|^(?:那就|快|再)?(?:给我|让我)看看[吧呀嘛呗！!？?。~～]*$"
)
KEEP_OUTFIT_RE = re.compile(
    r"(?:别|不要|不用|不许|不准|不想)换(?:衣|装|穿搭|这套|那套|[，。！,!]|$)"
    r"|(?:刚才|刚刚|之前|原来|同一|上一|现在)的?(?:那|这)?(?:套|件|身|样|衣服|穿搭)"
    r"|(?:这|那)一?(?:套|件|身)|同样的(?:衣服|穿搭)|穿搭不变"
)
DECLINE_PHOTO_RE = re.compile(r"(?:别|不用|不必|不要|不想|无需)(?:再|给我)?(?:拍|发|看照|看图)")
RESEND_MEDIA_RE = re.compile(
    r"(?:重发|重新发|再发)(?:一下|一遍|一次)?(?:刚才|刚刚|上次|之前)?(?:的)?(?:那张|上一张|原图|原照)"
    r"|(?:那张|上一张|原图|原照).{0,8}(?:重发|重新发|再发|再看)"
    r"|^(?:请|麻烦你)?(?:重发|重新发|再发一遍|再发一次)(?:一下|一遍|一次)?[吧呀嘛呗！!？?。]*$"
)
CHANGE_PLACE_RE = re.compile(r"(换个地方|别的地方|去别处|换个场景|别待在这|出去逛逛|去逛逛)")
CHANGE_POSE_RE = re.compile(r"(换个姿势|换个角度|再(?:拍|发|来|看)(?:一)?张|来张新的|换张图|换一张)")
PREFER_CHIBI_RE = re.compile(r"(Q版|q版|拍立得|卡通|萌版|小人)")
PREFER_GIF_RE = re.compile(r"(动图|动一动|会动的|gif|GIF)")

ROOM_LABELS = {
    "home": "家里",
    "black_site": "特勤处据点",
    "bedroom": "卧室",
}
SLOT_LABELS = {
    "day": "白天",
    "evening": "傍晚黄昏（窗外仍有晚霞暮色，室内已开暖光灯）",
    "late_night": "深夜居家时段",
}


def is_outfit_change_query(text: str) -> bool:
    return bool(OUTFIT_CHANGE_RE.search(str(text or "")))


def is_explicit_life_query(text: str) -> bool:
    return bool(EXPLICIT_LIFE_STATUS_RE.search(str(text or ""))) or is_explicit_media_request(text)


def is_explicit_media_request(text: str) -> bool:
    s = str(text or "").strip()
    if DECLINE_PHOTO_RE.search(s):
        return False
    return bool(EXPLICIT_MEDIA_REQUEST_RE.search(s) or CHANGE_POSE_RE.search(s) or RESEND_MEDIA_RE.search(s))


def parse_life_intent(text: str) -> dict[str, bool]:
    s = str(text or "")
    return {
        "explicit": is_explicit_life_query(s),
        "explicit_media": is_explicit_media_request(s),
        "change_place": bool(CHANGE_PLACE_RE.search(s)),
        "change_pose": bool(CHANGE_POSE_RE.search(s) and not RESEND_MEDIA_RE.search(s.strip())),
        "prefer_chibi": bool(PREFER_CHIBI_RE.search(s)),
        "prefer_gif": bool(PREFER_GIF_RE.search(s)),
    }


@dataclass(slots=True)
class LifeConfig:
    """Configuration for LifeEngine, fully decoupled from host framework."""

    assets_dir: Path
    state_dir: Path
    cooldown_minutes: int = 20
    try_on_minutes: int = 120
    try_on_limit: int = 3
    photo_limit: int = 2
    onboarding_photo_limit: int = 0
    sticky_ttl_seconds: int = 35 * 60
    recent_shuffle_limit: int = 6
    timezone: str = "Asia/Shanghai"
    late_night_start_hour: float = 22.5
    late_night_end_hour: float = 6.0
    events_config_path: Path | None = None
    events_config: dict | None = None
    max_daily_events: int = 2
    outfit_aliases_path: Path | None = None
    outfit_aliases: dict[str, str] | None = None
    manifest_path: Path | None = None
    character_id: str = "dafeyu"
    default_character_id: str = "dafeyu"


class LifeStateStore(Protocol):
    def read(self) -> dict: ...

    def write(self, state: dict) -> None: ...


def _time_slot_and_home_prob(now_dt: datetime, cfg: LifeConfig) -> tuple[str, float]:
    hm = now_dt.hour + now_dt.minute / 60.0
    if hm >= cfg.late_night_start_hour or hm < cfg.late_night_end_hour:
        return "late_night", 1.0
    if 17.0 <= hm < cfg.late_night_start_hour:
        return "evening", 0.65
    if 6.0 <= hm < 12.0:
        return "day", 0.80
    return "day", 0.70


def _is_lounge_outfit(outfit: str) -> bool:
    low = outfit.lower()
    return any(k in low for k in ("lounge", "pajama", "sleep", "home_"))


class LifeEngine:
    """Manage daily outfit lock, 22:30 home/lounge enforcement, cooldown, events, and prompt context."""

    def __init__(
        self,
        config: LifeConfig,
        *,
        state_store: LifeStateStore | None = None,
        asset_loader: Callable[[], list[dict]] | None = None,
    ) -> None:
        self.config = config
        self.assets_dir = Path(config.assets_dir)
        active_cid = str(config.character_id or config.default_character_id or "dafeyu").strip() or "dafeyu"
        default_cid = str(config.default_character_id or "dafeyu").strip() or "dafeyu"
        if active_cid == default_cid:
            self.state_path = Path(config.state_dir) / "life_state.json"
        else:
            safe_cid = re.sub(r"[^A-Za-z0-9_\-]+", "_", active_cid).strip("_") or "character"
            self.state_path = Path(config.state_dir) / f"life_state.{safe_cid}.json"
        self.tz = ZoneInfo(config.timezone)
        self._state_store = state_store
        self._asset_loader = asset_loader

    def _load_assets(self) -> list[dict]:
        active_cid = str(self.config.character_id or self.config.default_character_id or "dafeyu").strip() or "dafeyu"
        default_cid = str(self.config.default_character_id or "dafeyu").strip() or "dafeyu"
        if self._asset_loader is not None:
            raw_items = self._asset_loader()
            return [
                it for it in raw_items
                if (str(it.get("character_id") or default_cid).strip() or default_cid) == active_cid
            ]
        manifest = self.config.manifest_path
        return load_manifest(
            self.assets_dir,
            manifest if manifest is not None else "manifest.json",
            default_character_id=default_cid,
            character_id=active_cid,
        )

    def _now(self, now_dt: datetime | None = None) -> datetime:
        if now_dt is not None:
            return now_dt.astimezone(self.tz) if now_dt.tzinfo else now_dt.replace(tzinfo=self.tz)
        return datetime.now(self.tz)

    def _load_events_rules(self) -> tuple[int, list[dict]]:
        """Load optional external events configuration; return (max_daily_events, rules)."""
        raw: dict | None = None
        if isinstance(self.config.events_config, dict):
            raw = self.config.events_config
        else:
            cfg_path = self.config.events_config_path or (self.assets_dir / "events.json")
            if cfg_path and Path(cfg_path).is_file():
                try:
                    loaded = json.loads(Path(cfg_path).read_text(encoding="utf-8-sig"))
                    if isinstance(loaded, dict):
                        raw = loaded
                except Exception:
                    raw = None

        if not raw:
            return self.config.max_daily_events, []

        max_daily = int(raw.get("max_daily_events", self.config.max_daily_events))
        rules: list[dict] = []
        for entry in raw.get("events") or []:
            if not isinstance(entry, dict):
                continue
            tag = str(entry.get("event_tag") or "").strip()
            if not tag:
                continue
            rules.append(
                {
                    "event_tag": tag,
                    "display_name": str(entry.get("display_name") or tag).strip(),
                    "guests": [str(g).strip() for g in (entry.get("guests") or []) if str(g).strip()],
                    "allowed_rooms": [str(r).strip() for r in (entry.get("allowed_rooms") or []) if str(r).strip()],
                    "allowed_time_slots": [
                        str(s).strip() for s in (entry.get("allowed_time_slots") or []) if str(s).strip()
                    ],
                    "trigger_keywords": [
                        str(k).strip() for k in (entry.get("trigger_keywords") or []) if str(k).strip()
                    ],
                    "probability": max(0.0, min(1.0, float(entry.get("probability") or 0.0))),
                    "ttl_minutes": max(1, int(entry.get("ttl_minutes") or 35)),
                    "prompt_hint": str(entry.get("prompt_hint") or "").strip(),
                }
            )
        return max_daily, rules

    def _load_state(self, today_str: str) -> dict:
        state = {
            "date": today_str,
            "first_seen_date": today_str,
            "total_photos_sent": 0,
            "daily_outfit": "",
            "current_room": "home",
            "last_media_sent_at": "",
            "cooldown_minutes": self.config.cooldown_minutes,
            "recent_event": {},
            "active_event": None,
            "daily_event_count": 0,
            "sticky_state": None,
            "recent_paths": [],
            "recent_scene_tags": [],
        }
        raw = self._read_state()
        if raw:
            try:
                if isinstance(raw, dict):
                    state["fittings"] = list(raw.get("fittings", []))
                    state["last_mode"] = raw.get("last_mode", "daily")
                    state["last_try_on_occasion"] = str(raw.get("last_try_on_occasion") or "")
                    state["first_seen_date"] = str(raw.get("first_seen_date") or raw.get("date") or today_str)
                    state["total_photos_sent"] = int(raw.get("total_photos_sent") or 0)
                    state["photo_window"] = raw.get("photo_window") or {}
                    old = raw.get("sticky_state")
                    if old and "photo_window" not in raw and self._sent_paths(old):
                        state["photo_window"] = dict(end=old["locked_until"], count=len(self._sent_paths(old)))
                    state["recent_paths"] = list(raw.get("recent_paths") or [])[
                        -self.config.recent_shuffle_limit :
                    ]
                    state["recent_scene_tags"] = [
                        str(t).strip()
                        for t in (raw.get("recent_scene_tags") or [])
                        if str(t).strip()
                    ][-self.config.recent_shuffle_limit :]
                    if raw.get("last_media_sent_at"):
                        state["last_media_sent_at"] = str(raw["last_media_sent_at"])
                    if raw.get("date") == today_str:
                        state["daily_outfit"] = str(raw.get("daily_outfit") or "")
                        state["current_room"] = str(raw.get("current_room") or "home")
                        state["recent_event"] = dict(raw.get("recent_event") or {})
                        state["active_event"] = raw.get("active_event")
                        state["daily_event_count"] = int(raw.get("daily_event_count") or 0)
                        state["sticky_state"] = raw.get("sticky_state")
            except Exception:
                if self._state_store is not None:
                    raise
                pass
        return state

    def _read_state(self) -> dict:
        if self._state_store is not None:
            return self._state_store.read()
        try:
            return json.loads(self.state_path.read_text(encoding="utf-8-sig"))
        except (OSError, ValueError):
            return {}

    def _save_state(self, state: dict) -> None:
        state["cooldown_minutes"] = self.config.cooldown_minutes
        if self._state_store is not None:
            self._state_store.write(state)
            return
        self.state_path.parent.mkdir(parents=True, exist_ok=True)
        self.state_path.write_text(
            json.dumps(state, ensure_ascii=False, indent=2) + "\n",
            encoding="utf-8",
        )

    @staticmethod
    def _sent_paths(sticky: dict) -> list[str]:
        # Older state files only recorded whether the first photo was sent.
        if sticky.get("sent_paths"):
            return list(sticky["sent_paths"])
        return [sticky["media_path"]] if sticky.get("photo_sent") else []

    def _record_sent_media(
        self, state: dict, now: datetime, path: str, scene_tag: str, *, selected_at: float,
    ) -> None:
        sticky = state.get("sticky_state")
        window = state.get("photo_window") or {}
        if window.get("end", 0) <= selected_at:
            window = dict(end=selected_at + self.config.sticky_ttl_seconds, count=0)
        window["count"] += 1
        state.update(photo_window=window, last_mode="daily")
        state["total_photos_sent"] = int(state.get("total_photos_sent") or 0) + 1
        if sticky and sticky.get("rolled_at") == selected_at:
            paths = self._sent_paths(sticky)
            if path not in paths:
                paths.append(path)
            sticky["sent_paths"] = paths
            sticky["photo_sent"] = True
        state["last_media_sent_at"] = now.isoformat(timespec="seconds")
        recent = [entry for entry in state["recent_paths"] if entry != path]
        recent.append(path)
        state["recent_paths"] = recent[-self.config.recent_shuffle_limit :]
        recent_scenes = [*state["recent_scene_tags"], scene_tag]
        state["recent_scene_tags"] = recent_scenes[-self.config.recent_shuffle_limit :]

    def confirm_delivery(
        self,
        *,
        media_path: str,
        scene_tag: str,
        selected_at: float,
        mode: str = "daily",
        outfit: str = "",
        resend: bool = False,
        now_dt: datetime | None = None,
    ) -> None:
        """Record transport acceptance for an already reserved image."""
        now = self._now(now_dt)
        state = self._load_state(now.strftime("%Y-%m-%d"))
        if resend:
            return
        if mode == "try_on":
            wardrobe.record_preview(state, now.timestamp(), outfit, media_path, self.config.try_on_minutes * 60)
        else:
            self._record_sent_media(state, now, media_path, scene_tag, selected_at=selected_at)
        self._save_state(state)

    def _pick_default_outfit(self, items: list[dict], room: str, time_slot: str, hint: str | None = None) -> str:
        normal_items = [it for it in items if not is_event_asset(it)] or items
        candidates = sorted(
            {
                str(it.get("outfit") or "")
                for it in normal_items
                if it.get("room") == room and it.get("time_slot") == time_slot and it.get("outfit")
            }
        )
        if time_slot == "late_night":
            lounge = [o for o in candidates if _is_lounge_outfit(o)]
            if lounge:
                return hint if hint in lounge else random.choice(lounge)
            if candidates:
                return hint if hint in candidates else random.choice(candidates)
            return "home_pajama"

        if not candidates:
            # The starter pack may contain only a home. A missing work location
            # must not make nightwear eligible as the default daytime outfit.
            candidates = sorted({
                it["outfit"] for it in normal_items if it.get("time_slot") == time_slot and it.get("outfit")
            })
        non_chibi = [o for o in candidates if not o.lower().startswith("chibi_")]
        if non_chibi:
            if hint in non_chibi:
                return hint
            # Prefer outfits with broader scene coverage in this time slot so daily chats
            # don't get trapped in a single-scene outfit.
            coverage: dict[str, set[str]] = {}
            for it in normal_items:
                o = str(it.get("outfit") or "")
                if o in non_chibi and it.get("time_slot") == time_slot:
                    coverage.setdefault(o, set()).add(str(it.get("scene_tag") or "default"))
            if coverage:
                max_cov = max(len(tags) for tags in coverage.values())
                best = [o for o in non_chibi if len(coverage.get(o, ())) == max_cov]
                if best:
                    return random.choice(best)
            return random.choice(non_chibi)
        if candidates:
            return random.choice(candidates)
        all_outfits = sorted({str(it.get("outfit") or "") for it in normal_items if it.get("outfit")})
        return random.choice(all_outfits) if all_outfits else "default"

    def _effective_window_limit(self, state: dict, today_str: str) -> int:
        """Allow a gentler first-day onboarding budget across scenes before settling to daily rhythm."""
        base = int(self.config.photo_limit)
        ob = int(self.config.onboarding_photo_limit)
        if ob > base and state.get("first_seen_date") == today_str and int(state.get("total_photos_sent") or 0) < ob:
            return ob
        return base

    def _in_cooldown(self, state: dict, now_dt: datetime) -> bool:
        last_iso = str(state.get("last_media_sent_at") or "").strip()
        if not last_iso or self.config.cooldown_minutes <= 0:
            return False
        try:
            last_dt = datetime.fromisoformat(last_iso)
            if last_dt.tzinfo is None:
                last_dt = last_dt.replace(tzinfo=self.tz)
            elapsed = (now_dt - last_dt).total_seconds()
            return 0 <= elapsed < (self.config.cooldown_minutes * 60)
        except Exception:
            return False

    def _rule_matches_context(self, rule: dict, *, time_slot: str, room: str | None = None) -> bool:
        allowed_slots = rule.get("allowed_time_slots") or []
        if allowed_slots and time_slot not in allowed_slots:
            return False
        if room is not None:
            allowed_rooms = rule.get("allowed_rooms") or []
            if allowed_rooms and room not in allowed_rooms:
                return False
        return True

    def _find_event_assets_for_rule(
        self,
        items: list[dict],
        rule: dict,
        *,
        time_slot: str,
        preferred_room: str,
    ) -> tuple[str, list[dict]]:
        """Find available assets for an event rule in allowed rooms."""
        allowed_rooms = rule.get("allowed_rooms") or [preferred_room]
        ordered_rooms = [preferred_room] + [r for r in allowed_rooms if r != preferred_room]
        for r in ordered_rooms:
            if allowed_rooms and r not in allowed_rooms:
                continue
            if time_slot == "late_night" and r != "home":
                continue
            matched = filter_event_assets(
                items,
                event_tag=rule["event_tag"],
                guests=rule["guests"],
                room=r,
                time_slot=time_slot,
            )
            if matched:
                return r, matched
        # Fallback within allowed rooms regardless of time_slot (e.g. evening/day reuse when allowed)
        for r in ordered_rooms:
            if allowed_rooms and r not in allowed_rooms:
                continue
            if time_slot == "late_night" and r != "home":
                continue
            matched = filter_event_assets(
                items,
                event_tag=rule["event_tag"],
                guests=rule["guests"],
                room=r,
            )
            if matched:
                return r, matched
        return preferred_room, []

    def _activate_event(
        self,
        state: dict,
        rule: dict,
        *,
        room: str,
        time_slot: str,
        ts: float,
        increment_count: bool = True,
    ) -> dict:
        ttl_sec = int(rule.get("ttl_minutes") or 35) * 60
        active = {
            "event_tag": rule["event_tag"],
            "display_name": rule["display_name"],
            "guests": list(rule.get("guests") or []),
            "room": room,
            "time_slot": time_slot,
            "prompt_hint": rule.get("prompt_hint") or "",
            "triggered_at": ts,
            "expires_at": ts + ttl_sec,
        }
        state["active_event"] = active
        if increment_count:
            state["daily_event_count"] = int(state.get("daily_event_count") or 0) + 1
        return active

    def has_trigger_match(self, user_text: str) -> bool:
        """Return True if user_text matches any event trigger_keywords or asset keywords."""
        text_low = str(user_text or "").strip().lower()
        if not text_low:
            return False
        _, event_rules = self._load_events_rules()
        for rule in event_rules:
            for kw in rule.get("trigger_keywords") or []:
                k = str(kw).strip().lower()
                if k and k in text_low:
                    return True
        items = self._load_assets()
        for it in items:
            if matches_asset_keywords(it, text_low):
                return True
        return False

    def _load_outfit_aliases(self) -> tuple[dict[str, str], dict[str, str]]:
        """Load optional external outfit stem <-> ID mapping."""
        raw_map: dict[str, str] = dict(OUTFIT_FILENAME_TO_ID)
        if isinstance(self.config.outfit_aliases, dict):
            raw_map.update(
                {
                    str(k).strip(): str(v).strip()
                    for k, v in self.config.outfit_aliases.items()
                    if str(k).strip() and str(v).strip()
                }
            )
        else:
            candidates = [
                self.config.outfit_aliases_path,
                self.assets_dir / "outfit_aliases.json",
                Path(__file__).resolve().parents[1] / "config" / "outfit_aliases.json",
            ]
            for path in candidates:
                if path and Path(path).is_file():
                    try:
                        loaded = json.loads(Path(path).read_text(encoding="utf-8-sig"))
                        if isinstance(loaded, dict):
                            mapping = loaded.get("filename_to_id") if isinstance(loaded.get("filename_to_id"), dict) else loaded
                            raw_map.update(
                                {
                                    str(k).strip(): str(v).strip()
                                    for k, v in mapping.items()
                                    if str(k).strip() and str(v).strip()
                                }
                            )
                            break
                    except Exception:
                        pass
        reverse_map = {v: k for k, v in raw_map.items()}
        return raw_map, reverse_map

    def get_current_outfit_stem(self, now_dt: datetime | None = None) -> str:
        now = self._now(now_dt)
        state = self._load_state(now.strftime("%Y-%m-%d"))
        oid = str(state.get("daily_outfit") or "")
        _, id_to_stem = self._load_outfit_aliases()
        return id_to_stem.get(oid, oid)

    def sync_today_outfit(self, outfit_stem_or_id: str = "", now_dt: datetime | None = None) -> str:
        now = self._now(now_dt)
        state = self._load_state(now.strftime("%Y-%m-%d"))
        stem_to_id, _ = self._load_outfit_aliases()
        cleaned = outfit_stem_or_id.strip()
        mapped = stem_to_id.get(cleaned, cleaned)
        if mapped:
            assets = self._load_assets()
            if any(x["outfit"] == mapped for x in assets) and not any(
                x["outfit"] == mapped and not wardrobe.is_preview(x) and x.get("outfit_type") != "try_on_only"
                for x in assets
            ):
                return state["daily_outfit"]
            state["daily_outfit"] = mapped
            self._save_state(state)
            return mapped
        if not state.get("daily_outfit"):
            items = [x for x in self._load_assets() if not wardrobe.is_preview(x) and x.get("outfit_type") != "try_on_only"]
            slot, _ = _time_slot_and_home_prob(now, self.config)
            state["daily_outfit"] = self._pick_default_outfit(items, state["current_room"], slot)
            self._save_state(state)
        return state["daily_outfit"]

    def _build_prompt_context(
        self,
        *,
        room: str,
        time_slot: str,
        outfit: str,
        activity: str,
        media_type: str,
        should_send_image: bool,
        is_sticky: bool,
        active_event: dict | None = None,
        defer_send: bool = False,
        decline_photo: bool = False,
        empty_resend: bool = False,
        sent_count: int = 0,
    ) -> str:
        room_cn = ROOM_LABELS.get(room, room)
        slot_cn = SLOT_LABELS.get(time_slot, time_slot)
        media_cn = "实况循环动图（GIF）" if media_type == "gif" else "生活照片"
        sticky_cn = "仍在同一生活状态中" if is_sticky else "刚更新的生活状态"
        send_hint = (
            f"本次已附带发送这张{media_cn}，请自然结合画面细节回复，严禁提及“状态机/清单/文件夹”。"
            if should_send_image
            else "当前处于发图冷却期（本次不重复发图），请顺着同一场景、穿搭与动作自然接话。"
        )
        if defer_send:
            send_hint = (
                "（此前状态参考；若最新对话已转入新活动请以最新对话为准，只有在本次消息确实附图时才提及附图。）"
                if is_sticky
                else "请顺着当前场景、穿搭与动作自然接话，只有在本次消息确实附图时才提及附图。"
            )
        if empty_resend:
            send_hint = (
                "刚才还没有发过照片，本次不附图。请按角色性格自然提醒对方刚才还没拍过照，"
                "顺着话题聊下去，严禁编造发送失败或提及内部规则。"
            )
        elif decline_photo:
            send_hint = (
                f"当前场景已分享 {sent_count} 张不同的照片，本次不附图。请按角色原有性格，结合眼下的活动自然婉拒这次索图，"
                "也可以顺势聊回刚才的话题。不要声称本次已拍照或已发图，严禁提及手机故障、衣柜、不出画或内部规则。"
            )
        event_line = ""
        if active_event:
            guests_str = "、".join(active_event.get("guests") or [])
            guest_note = f" | 在场嘉宾：{guests_str}" if guests_str else ""
            hint_note = f" {active_event['prompt_hint']}" if active_event.get("prompt_hint") else ""
            event_line = f" | 特殊事件：{active_event.get('display_name', '')}{guest_note}（{hint_note.strip()}）"
        return (
            f"\n【当前虚拟生活状态】时段：{slot_cn} | 场景：{room_cn} | 穿搭：{outfit} | "
            f"动作：{activity}（{sticky_cn}）{event_line}。{send_hint}"
        )

    def evaluate(
        self,
        *,
        user_text: str = "",
        record_send: bool = True,
        defer_send: bool = False,
        explicit_media_request: bool = False,
        force_new_place: bool = False,
        force_new_pose: bool = False,
        prefer_chibi: bool = False,
        prefer_gif: bool = False,
        scene_hint: str | None = None,
        outfit_hint: str | None = None,
        occasion: str | None = None,
        soft_gif: bool = False,
        mode: str | None = None,
        allow_scene_outfit_fallback: bool = False,
        now_dt: datetime | None = None,
        now_ts: float | None = None,
    ) -> dict:
        """Select current room/outfit/event/asset and build structured prompt context."""
        scene_hint = str(scene_hint).strip() or None if scene_hint is not None else None
        outfit_hint = str(outfit_hint).strip() or None if outfit_hint is not None else None
        if scene_hint:
            scene_hint = normalize_scene_tag(scene_hint)
        now = self._now(now_dt)
        ts = float(now_ts if now_ts is not None else now.timestamp())
        today_str = now.strftime("%Y-%m-%d")
        slot, home_prob = _time_slot_and_home_prob(now, self.config)

        items = self._load_assets()
        state = self._load_state(today_str)
        resend = bool(RESEND_MEDIA_RE.search(user_text))
        mode = mode or wardrobe.detect(user_text)
        # A fitting tool call will supply the actual look. Avoid injecting a
        # competing daily scene or a randomly chosen preview before that call.
        if mode == "context" and (wardrobe.detect(user_text) == "try_on"
                                  or (resend and state.get("last_mode") == "try_on")):
            return wardrobe.fact(state, slot, mode, "fitting_request")
        if mode in ("scene", "daily") and scene_hint == "mirror" and any(wardrobe.is_preview(x) for x in items):
            wants_try_on = bool(outfit_hint) or wardrobe.detect(user_text) == "try_on" or is_outfit_change_query(user_text)
            if wants_try_on:
                mode = "try_on"
            else:
                current_outfit = str(state.get("daily_outfit") or "").strip()
                has_current_mirror = bool(
                    current_outfit and any(
                        wardrobe.is_preview(x) and x.get("outfit") == current_outfit and x.get("scene_tag") == "mirror"
                        for x in items
                    )
                )
                if has_current_mirror:
                    mode = "try_on"
                    outfit_hint = current_outfit
                else:
                    mode = "daily"
                    scene_hint = None
        if resend and state.get("last_mode") == "try_on":
            mode = "try_on"
        if mode in ("wardrobe", "try_on", "wear"):
            result = wardrobe.evaluate(state, items, slot, mode, outfit_hint, user_text, ts,
                                       self.config, record_send, resend,
                                       occasion=occasion, scene_hint=scene_hint,
                                       character_id=self.config.character_id)
            if mode == "wear" and result["changes_daily_outfit"]:
                self._save_state(state)
            if result["should_send_image"] and not defer_send and not resend:
                wardrobe.record_preview(state, ts, result["outfit_id"], result["media_path"],
                                        self.config.try_on_minutes * 60)
                self._save_state(state)
            return result
        items = [x for x in items if not wardrobe.is_preview(x)
                 and x.get("outfit_type") != "try_on_only" and x.get("mode") != "reference"]
        if not items:
            return {
                "ok": False,
                "is_sticky": False,
                "should_send_image": False,
                "media_type": "image",
                "item_id": "",
                "room": "home",
                "time_slot": slot,
                "daily_outfit": "",
                "media_path": None,
                "activity": "",
                "active_event": None,
                "prompt_context": "",
                "message": "生活照图库清单为空或未找到 manifest.json。",
            }

        window = state.get("photo_window") or {}
        used = window.get("count", 0) if window.get("end", 0) > ts else 0
        if mode == "daily" and (scene_hint or outfit_hint):
            mode = "scene"
        switched_outfit = False
        if mode == "scene" and not resend:
            if outfit_hint:
                outfit_hint = wardrobe.resolve(items, outfit_hint)
                if not outfit_hint:
                    return wardrobe.fact(state, slot, mode, "outfit_unavailable")
            target = state.get("daily_outfit")
            if target and not any(it["time_slot"] == slot and it["outfit"] == target
                                  and not is_event_asset(it) for it in items):
                target = None
                state["daily_outfit"] = ""
            scene_items = [it for it in items if not is_event_asset(it) and it["time_slot"] == slot
                           and (slot != "late_night" or (it["room"] == "home" and _is_lounge_outfit(it["outfit"])))
                           and (not scene_hint or it["scene_tag"] == scene_hint)
                           and (not outfit_hint or it["outfit"] == outfit_hint)]
            candidates = [it for it in scene_items if it["outfit"] == target] if target else scene_items
            window_limit = self._effective_window_limit(state, today_str)
            if (
                not candidates and scene_items and target and scene_hint and not outfit_hint
                and allow_scene_outfit_fallback and record_send and used < window_limit
                and (explicit_media_request or is_explicit_media_request(user_text))
                and not (force_new_pose or CHANGE_POSE_RE.search(user_text) or KEEP_OUTFIT_RE.search(user_text))
            ):
                candidates = scene_items
                target = None
                switched_outfit = True
            if not candidates:
                return wardrobe.fact(state, slot, mode, "scene_unavailable", limit_reached=used >= window_limit)
            if used >= window_limit:
                denied = wardrobe.fact(state, slot, mode, "photo_limit", limit_reached=True)
                denied["prompt_context"] = (
                    f"当前窗口已分享 {used} 张照片，本次不附图。"
                    "请按角色性格自然婉拒、说先专心聊会儿天，严禁提及手机故障、衣柜、不出画或系统规则。"
                )
                return denied
            if not target and not outfit_hint:
                # Prefer a wardrobe with room to follow the next activity.
                coverage = {}
                for it in items:
                    if not is_event_asset(it) and it["time_slot"] == slot:
                        coverage.setdefault(it["outfit"], set()).add(it["scene_tag"])
                best = max(len(coverage[it["outfit"]]) for it in candidates)
                candidates = [it for it in candidates if len(coverage[it["outfit"]]) == best]
            items = candidates
            outfit_hint = target or outfit_hint or random.choice(candidates)["outfit"]
            state["daily_outfit"] = outfit_hint
            state["active_event"] = None
            explicit_media_request = True
        max_daily_events, event_rules = self._load_events_rules()
        rules_by_tag = {r["event_tag"]: r for r in event_rules}

        # A daytime home outfit may have no pictures in the night library.
        needs_night_outfit = slot == "late_night" and not (
            _is_lounge_outfit(state.get("daily_outfit") or "")
            and any(
                it["room"] == "home" and it["time_slot"] == slot
                and it["outfit"] == state.get("daily_outfit") and not is_event_asset(it)
                for it in items
            )
        )
        initial_room = None
        if (not state.get("daily_outfit") or needs_night_outfit) and not force_new_place and not prefer_chibi:
            candidates = [
                it for it in items
                if not is_event_asset(it) and it["time_slot"] == slot
                and (slot != "late_night" or (it["room"] == "home" and _is_lounge_outfit(it["outfit"])))
                and (not outfit_hint or it["outfit"] == outfit_hint)
                and it["media_type"] == ("gif" if prefer_gif else "image")
            ]
            matches = [it for it in candidates if matches_asset_keywords(it, user_text)]
            if not matches and scene_hint:
                matches = [it for it in candidates if it["scene_tag"] == scene_hint]
            if not matches and prefer_gif:
                matches = candidates
            if matches:
                setup = random.choice(matches)
                initial_room, outfit_hint = setup["room"], setup["outfit"]

        # Enforce late-night (22:30 - 06:00) go-home + lounge outfit rule
        if slot == "late_night":
            room = "home"
            state["current_room"] = "home"
            if needs_night_outfit:
                state["daily_outfit"] = self._pick_default_outfit(items, "home", "late_night", outfit_hint)
        else:
            previous = state.get("sticky_state") or {}
            leaving_night = previous.get("time_slot") == "late_night" and not any(
                it.get("time_slot") == slot and it.get("outfit") == state["daily_outfit"] for it in items
            )
            if not state.get("daily_outfit") or leaving_night:
                init_room = initial_room or ("home" if random.random() < home_prob else "black_site")
                state["daily_outfit"] = self._pick_default_outfit(items, init_room, slot, outfit_hint)
            room = state.get("current_room") or "home"

        daily_outfit = state["daily_outfit"]

        # Validate or expire existing active_event
        active_event = state.get("active_event")
        if isinstance(active_event, dict):
            ev_tag = str(active_event.get("event_tag") or "")
            ev_rule = rules_by_tag.get(ev_tag)
            expired = float(active_event.get("expires_at") or 0) <= ts
            slot_disallowed = (
                ev_rule is not None
                and bool(ev_rule.get("allowed_time_slots"))
                and slot not in ev_rule["allowed_time_slots"]
            )
            late_night_cleanup = slot == "late_night" and (
                ev_rule is None or "late_night" not in (ev_rule.get("allowed_time_slots") or [])
            )
            if expired or slot_disallowed or late_night_cleanup:
                state["active_event"] = None
                active_event = None
        else:
            active_event = None

        # Dual event trigger paths: 1) keyword trigger, 2) low-probability random trigger
        event_just_triggered = False
        text_low = str(user_text or "").strip().lower()
        resend = bool(RESEND_MEDIA_RE.search(text_low))
        explicit_media_request = explicit_media_request or force_new_pose or is_explicit_media_request(text_low)
        sticky = state.get("sticky_state")
        anchor = None
        if (
            isinstance(sticky, dict)
            and float(sticky.get("locked_until") or 0) > ts
            and sticky.get("time_slot") == slot
            and sticky.get("outfit") == daily_outfit
            and (slot != "late_night" or sticky.get("room") == "home")
            and str(sticky.get("event_tag") or "") == str((active_event or {}).get("event_tag") or "")
        ):
            anchor = next((
                it for it in items
                if it["id"] == sticky.get("item_id") and it["abs_path"] == sticky.get("media_path")
            ), None)
        if mode in ("scene", "context"):
            event_rules = []
        if text_low and event_rules and not resend:
            for rule in event_rules:
                if not self._rule_matches_context(rule, time_slot=slot):
                    continue
                kws = [k.lower() for k in rule.get("trigger_keywords") or [] if k]
                if not any(k in text_low for k in kws):
                    continue
                ev_room, matched_assets = self._find_event_assets_for_rule(
                    items, rule, time_slot=slot, preferred_room=room
                )
                if matched_assets:
                    already_same = active_event and active_event.get("event_tag") == rule["event_tag"]
                    if already_same and anchor:
                        break
                    active_event = self._activate_event(
                        state,
                        rule,
                        room=ev_room,
                        time_slot=slot,
                        ts=ts,
                        increment_count=not already_same,
                    )
                    room = ev_room
                    event_just_triggered = True
                    break

        keyword_hits = [
            it for it in items if not is_event_asset(it) and matches_asset_keywords(it, text_low)
        ] if text_low else []
        asset_kw_matched = bool(keyword_hits)

        in_cooldown = self._in_cooldown(state, now)

        has_valid_scene_hint = bool(
            scene_hint
            and any(
                not is_event_asset(it)
                and str(it.get("scene_tag") or "") == scene_hint
                and it["time_slot"] == slot and it["outfit"] == daily_outfit
                and (slot != "late_night" or it.get("room") == "home")
                for it in items
            )
        )
        if (
            active_event is None
            and not initial_room
            and not has_valid_scene_hint
            and not asset_kw_matched
            and not (anchor and explicit_media_request)
            and event_rules
            and int(state.get("daily_event_count") or 0) < max_daily_events
        ):
            candidates: list[tuple[dict, str]] = []
            for rule in event_rules:
                if rule["probability"] <= 0 or not self._rule_matches_context(rule, time_slot=slot):
                    continue
                ev_room, matched_assets = self._find_event_assets_for_rule(
                    items, rule, time_slot=slot, preferred_room=room
                )
                if matched_assets:
                    candidates.append((rule, ev_room))
            for rule, ev_room in candidates:
                if random.random() < rule["probability"]:
                    active_event = self._activate_event(
                        state,
                        rule,
                        room=ev_room,
                        time_slot=slot,
                        ts=ts,
                        increment_count=True,
                    )
                    room = ev_room
                    event_just_triggered = True
                    break

        scene_hint_switch = bool(
            anchor
            and not resend
            and has_valid_scene_hint
            and str(anchor.get("scene_tag") or "") != scene_hint
        )

        if (
            anchor
            and not event_just_triggered
            and not force_new_place
            and not scene_hint_switch
            and (resend or (
                (not keyword_hits or any(it is anchor or same_photo_setup(it, anchor) for it in keyword_hits))
                and (not prefer_gif or anchor["media_type"] == "gif")
                and (not prefer_chibi or "chibi" in anchor.get("tags", []) or anchor["outfit"].startswith("chibi_"))
            ))
        ):
            # Keep the original anchor and its expiry. A reservation is not a sent photo.
            sent = self._sent_paths(sticky)
            last = next((it for it in items if it["abs_path"] == sent[-1]), None) if sent else None
            current = last or anchor
            requested = explicit_media_request or asset_kw_matched or bool(
                sent and re.fullmatch(r"还想看[！!？?。呀嘛~～]*", text_low)
            )
            can_send = record_send and (requested or (not sent and not in_cooldown))
            decline = False
            if can_send and resend:
                can_send = last is not None
                decline = not can_send
            elif can_send and sent:
                alternative = None
                if used < self.config.photo_limit:
                    alternative = pick_companion_photo(
                        keyword_hits or items, anchor, sent_paths=sent, recent_paths=state["recent_paths"],
                    )
                if alternative:
                    current = alternative
                else:
                    can_send = False
                    decline = requested
            media_path = current["abs_path"]
            media_type = current["media_type"]
            activity = current["activity"]
            if used >= self.config.photo_limit and not resend:
                can_send = False
                decline = requested and record_send
            if can_send and not defer_send and not resend:
                self._record_sent_media(state, now, media_path, current["scene_tag"], selected_at=sticky["rolled_at"])
            self._save_state(state)

            return {
                "ok": True,
                "is_sticky": True,
                "resend": resend,
                "should_send_image": can_send,
                "media_type": media_type,
                "item_id": current["id"],
                "room": sticky.get("room", room),
                "time_slot": slot,
                "daily_outfit": daily_outfit,
                "scene_tag": sticky.get("scene_tag", "default"),
                "media_path": media_path if can_send else None,
                "raw_media_path": None if decline else media_path,
                "activity": activity,
                "active_event": active_event,
                "prompt_context": self._build_prompt_context(
                    room=sticky.get("room", room),
                    time_slot=slot,
                    outfit=daily_outfit,
                    activity=activity,
                    media_type=media_type,
                    should_send_image=can_send,
                    is_sticky=True,
                    active_event=active_event,
                    defer_send=defer_send,
                    decline_photo=decline,
                    empty_resend=(resend and record_send and last is None),
                    sent_count=max(used, len(sent)),
                ),
                "message": f"仍在当前状态中：{activity}",
            }

        prev_id = sticky.get("item_id", "") if isinstance(sticky, dict) else ""
        prev_room = sticky.get("room", "") if isinstance(sticky, dict) else room
        normal_items = [it for it in items if not is_event_asset(it)]
        available_rooms = sorted({str(it.get("room") or "home") for it in (normal_items or items)})

        if active_event is not None:
            chosen_room = str(active_event.get("room") or room)
        elif slot == "late_night":
            chosen_room = "home"
        elif force_new_place and len(available_rooms) > 1:
            alt_rooms = [r for r in available_rooms if r != prev_room]
            chosen_room = random.choice(alt_rooms) if alt_rooms else prev_room
        elif force_new_pose and prev_room in available_rooms:
            chosen_room = prev_room
        elif initial_room:
            chosen_room = initial_room
        elif has_valid_scene_hint and not asset_kw_matched:
            matching_rooms = sorted({
                it["room"] for it in normal_items if it["scene_tag"] == scene_hint
                and it["time_slot"] == slot and it["outfit"] == daily_outfit
            })
            chosen_room = prev_room if prev_room in matching_rooms else random.choice(matching_rooms)
        elif asset_kw_matched:
            chosen_room = random.choice(sorted({it["room"] for it in keyword_hits}))
        elif prefer_gif:
            gif_rooms = sorted(
                {
                    str(it.get("room") or "home")
                    for it in (normal_items or items)
                    if it.get("media_type") == "gif" or str(it.get("rel_path") or "").lower().endswith(".gif")
                }
            )
            if gif_rooms:
                chosen_room = random.choice(gif_rooms)
            elif "black_site" in available_rooms and "home" in available_rooms:
                chosen_room = "home" if random.random() < home_prob else "black_site"
            else:
                chosen_room = available_rooms[0] if available_rooms else "home"
        else:
            compatible_rooms = sorted({
                it["room"] for it in normal_items
                if it["time_slot"] == slot and it["outfit"] == daily_outfit
            })
            rooms = compatible_rooms or available_rooms
            if "black_site" in rooms and "home" in rooms:
                chosen_room = "home" if random.random() < home_prob else "black_site"
            else:
                chosen_room = rooms[0] if rooms else "home"

        prefer_photo = explicit_media_request and not (prefer_gif or prefer_chibi or asset_kw_matched)
        surprise_gif = prefer_gif or (not prefer_photo and not prefer_chibi and random.random() < 0.25)
        if surprise_gif and not prefer_gif and scene_hint and not soft_gif:
            # A random format surprise should not override a matching scene.
            surprise_gif = not any(
                it["room"] == chosen_room and it["time_slot"] == slot and it["outfit"] == daily_outfit
                and it["scene_tag"] == scene_hint and not is_event_asset(it) for it in items
            )
        chosen = pick_asset(
            items,
            room=chosen_room,
            time_slot=slot,
            daily_outfit=daily_outfit,
            character_id=self.config.character_id,
            recent_paths=state.get("recent_paths") or [],
            recent_scene_tags=state.get("recent_scene_tags") or [],
            prefer_chibi=prefer_chibi,
            prefer_gif=surprise_gif,
            prefer_photo=prefer_photo,
            scene_hint=scene_hint,
            outfit_hint=outfit_hint,
            soft_gif=soft_gif,
            exclude_item_id="" if asset_kw_matched else prev_id,
            allow_cross_room_fallback=(slot != "late_night"),
            active_event_tag=str((active_event or {}).get("event_tag") or ""),
            active_guests=list((active_event or {}).get("guests") or []),
            user_text=user_text,
        )
        if chosen is None:
            self._save_state(state)
            return {
                "ok": False,
                "is_sticky": False,
                "should_send_image": False,
                "media_type": "image",
                "item_id": "",
                "room": chosen_room,
                "time_slot": slot,
                "daily_outfit": daily_outfit,
                "media_path": None,
                "activity": "",
                "active_event": active_event,
                "prompt_context": "",
                "message": "未找到可用生活照。",
            }

        picked_outfit = str(chosen.get("outfit") or daily_outfit)
        if slot == "late_night" and _is_lounge_outfit(picked_outfit):
            daily_outfit = picked_outfit
            state["daily_outfit"] = daily_outfit
        elif slot == "late_night" and _is_lounge_outfit(daily_outfit) and not _is_lounge_outfit(picked_outfit):
            # Strict outfit consistency: never send a daytime non-lounge photo while claiming late-night lounge outfit.
            self._save_state(state)
            return wardrobe.fact(state, slot, mode or "daily", "scene_unavailable")

        media_path = chosen["abs_path"]
        media_type = chosen["media_type"]
        activity = chosen["activity"]
        scene_tag = str(chosen.get("scene_tag") or "default")
        inherited_locked_until = window["end"] if used else ts + self.config.sticky_ttl_seconds
        inherited_rolled_at = ts
        window_limit_reached = used >= self._effective_window_limit(state, today_str)

        can_send = (
            not window_limit_reached
            and record_send
            and not resend
            and (explicit_media_request or event_just_triggered or asset_kw_matched or not in_cooldown)
        )
        decline_on_switch = window_limit_reached and (explicit_media_request or asset_kw_matched)

        state["current_room"] = chosen["room"]
        state["recent_event"] = {
            "asset_id": chosen["id"],
            "activity": activity,
            "time_slot": slot,
            "event_tag": str((active_event or {}).get("event_tag") or ""),
        }
        state["sticky_state"] = {
            "item_id": chosen["id"],
            "room": chosen["room"],
            "time_slot": slot,
            "media_path": media_path,
            "media_type": media_type,
            "activity": activity,
            "outfit": daily_outfit,
            "scene_tag": scene_tag,
            "event_tag": str((active_event or {}).get("event_tag") or ""),
            "rolled_at": inherited_rolled_at,
            "locked_until": inherited_locked_until,
            "photo_sent": False,
            "sent_paths": [],
        }
        if can_send and not defer_send:
            self._record_sent_media(state, now, media_path, scene_tag, selected_at=inherited_rolled_at)

        self._save_state(state)

        prompt_ctx = self._build_prompt_context(
            room=chosen["room"],
            time_slot=slot,
            outfit=daily_outfit,
            activity=activity,
            media_type=media_type,
            should_send_image=can_send,
            is_sticky=False,
            active_event=active_event,
            defer_send=defer_send,
            decline_photo=(resend and record_send) or decline_on_switch,
            empty_resend=(resend and record_send),
            sent_count=used,
        )
        if switched_outfit:
            switched_outfit_name = chosen.get("outfit_name") or daily_outfit
            prompt_ctx += f"（为方便当前活动已顺手换上{switched_outfit_name}，可自然带出一句换衣服的细节。）"
        return {
            "ok": True,
            "is_sticky": False,
            "should_send_image": can_send,
            "media_type": media_type,
            "item_id": chosen["id"],
            "room": chosen["room"],
            "time_slot": slot,
            "daily_outfit": daily_outfit,
            "scene_tag": scene_tag,
            "media_path": media_path if can_send else None,
            "raw_media_path": None if resend else media_path,
            "activity": activity,
            "active_event": active_event,
            "prompt_context": prompt_ctx,
            "message": f"已抽取当前生活状态：{activity}",
        }
