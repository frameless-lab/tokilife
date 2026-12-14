"""Non-blocking background visual replenishment with quality gate and budget guard."""
from __future__ import annotations

from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
import hashlib
import json
import math
from pathlib import Path
import re
import shutil
import threading
import time
from typing import Any, Iterator
from uuid import uuid4

from PIL import Image

from core import wardrobe
from core.scene_taxonomy import normalize_scene_tag
from core.image_gen import create_provider, load_provider_config
from core.image_gen.archive import atomic_write_json, validate_image_file
from core.image_gen.base import HttpPostFn, ensure_compact_no_proxy
from tools.studio_webui.catalog import DEFAULT_CHANNEL
from tools.studio_webui.library import scan_local_library
from tools.studio_webui.settings import (
    DEFAULT_CHARACTER_ID,
    DEFAULT_SETTINGS_PATH,
    effective_characters_state,
    effective_key,
    effective_library_paths,
    effective_replenish_config,
)

from .config import ServiceConfig, unlinked_path


@dataclass
class _ShotPlan:
    task: dict[str, Any]
    character_ref: Path
    scene_ref: Path
    peers: list[Path]
    style_ref: Path | None = None


def _safe_token(value: str, fallback: str) -> str:
    cleaned = re.sub(r"[^A-Za-z0-9_\-]+", "_", str(value or "").strip()).strip("_")
    return cleaned or fallback


def _today_str() -> str:
    return datetime.now().astimezone().strftime("%Y-%m-%d")


def _dhash(image_path: Path) -> int | None:
    try:
        with Image.open(image_path) as img:
            gray = img.convert("L").resize((9, 8), Image.Resampling.BILINEAR)
            pixels = list(gray.tobytes())
        bits = 0
        for row in range(8):
            offset = row * 9
            for col in range(8):
                bits = (bits << 1) | int(pixels[offset + col] > pixels[offset + col + 1])
        return bits
    except Exception:
        return None


def _hamming(a: int, b: int) -> int:
    return (a ^ b).bit_count()


def _is_near_duplicate(candidate: Path, peers: list[Path], threshold: int = 3) -> bool:
    cand_hash = _dhash(candidate)
    if cand_hash is None:
        return False
    for peer in peers:
        peer_hash = _dhash(peer)
        if peer_hash is not None and _hamming(cand_hash, peer_hash) <= threshold:
            return True
    return False


class AsyncReplenishManager:
    """Manages non-blocking background Seedream replenishment for Feiyu Core."""

    REPEAT_SCENE_THRESHOLD = 2

    def __init__(
        self,
        config: ServiceConfig,
        *,
        settings_path: Path | str = DEFAULT_SETTINGS_PATH,
        http_post: HttpPostFn | None = None,
    ) -> None:
        self.config = config
        self.channel = DEFAULT_CHANNEL
        self.settings_path = Path(settings_path)
        self.http_post = http_post
        self._lock = threading.Lock()
        self._executor = ThreadPoolExecutor(max_workers=1, thread_name_prefix="tokilife-replenish")
        self._inflight: set[str] = set()
        self._state_path = config.managed_path("replenish_state.json")

    def shutdown(self) -> None:
        self._executor.shutdown(wait=True, cancel_futures=True)

    def _load_state(self) -> dict[str, Any]:
        today = _today_str()
        try:
            raw = json.loads(self._state_path.read_text(encoding="utf-8"))
            if not isinstance(raw, dict):
                raw = {}
        except (OSError, ValueError):
            raw = {}
        if raw.get("date") != today:
            raw = {
                "date": today,
                "daily_count": 0,
                "daily_spent_cny": 0.0,
                "last_triggered_at": float(raw.get("last_triggered_at") or 0.0),
                "recent_triggered_at": list(raw.get("recent_triggered_at") or [])[-10:],
                "recent_tasks": list(raw.get("recent_tasks") or [])[-20:],
                "scene_hits": dict(raw.get("scene_hits") or {}),
            }
        raw.setdefault("daily_count", 0)
        raw.setdefault("daily_spent_cny", 0.0)
        raw.setdefault("last_triggered_at", 0.0)
        raw.setdefault("recent_triggered_at", [])
        raw.setdefault("recent_tasks", [])
        if not isinstance(raw.get("scene_hits"), dict):
            raw["scene_hits"] = {}
        return raw

    def _save_state(self, state: dict[str, Any]) -> None:
        state["recent_tasks"] = list(state.get("recent_tasks") or [])[-20:]
        hits = state.get("scene_hits")
        if isinstance(hits, dict) and len(hits) > 500:
            keep = list(hits.keys())[-500:]
            state["scene_hits"] = {k: hits[k] for k in keep}
        atomic_write_json(self._state_path, state)

    def status_snapshot(self) -> dict[str, Any]:
        key, source = effective_key(self.settings_path, self.channel.key_env, self.channel.id)
        cfg = effective_replenish_config(self.settings_path)
        with self._lock:
            st = self._load_state()
            inflight = len(self._inflight)
        now = time.time()
        recent = sorted(float(t) for t in st["recent_triggered_at"] if now - float(t) < 1800)
        ready = max(now, float(st["last_triggered_at"]) + cfg["min_interval_minutes"] * 60,
                    recent[-2] + 1800 if len(recent) >= 2 else 0)
        if (st["daily_count"] >= cfg["max_daily_count"]
                or st["daily_spent_cny"] >= cfg["max_daily_cny"]):
            tomorrow = datetime.now().date() + timedelta(days=1)
            ready = max(ready, datetime.combine(tomorrow, datetime.min.time()).timestamp())
        return {
            "has_api_key": bool(key),
            "api_key_masked": ("****" + key[-4:] if len(key) > 4 else "****") if key else "",
            "api_key_source": source,
            "config": cfg,
            "today": {
                "date": st["date"],
                "count": int(st["daily_count"]),
                "spent_cny": round(float(st["daily_spent_cny"]), 4),
                "inflight": inflight,
                "earliest_at": ready if cfg["enabled"] and key else None,
                "last_triggered_at": st.get("last_triggered_at") or 0.0,
            },
            "recent_tasks": list(st.get("recent_tasks") or [])[-10:],
            "missing_plates": st.get("missing_plates", []),
        }

    def _select_references(
        self,
        *,
        character_id: str,
        catalog: dict[str, dict],
        outfit: str,
        time_slot: str,
        scene_tag: str,
        mode: str,
    ) -> tuple[Path | None, Path | None, bool, Path | None]:
        lib_paths = effective_library_paths(self.settings_path)
        lib = scan_local_library(lib_paths)
        default_cid = next(iter(self.config.characters), DEFAULT_CHARACTER_ID)
        char_state = effective_characters_state(self.settings_path, default_character_id=default_cid)
        profile = char_state["characters"].get(character_id) or {}
        is_custom_character = character_id != default_cid and character_id not in self.config.characters

        # 0. Optional character-specific style anchor
        ref_style: Path | None = None
        raw_style = str(profile.get("style_anchor") or "").strip()
        if raw_style:
            style_cand = Path(raw_style).expanduser()
            if style_cand.is_file():
                ref_style = style_cand.resolve()

        # 1. Pick character/outfit reference (图1)
        ref_char: Path | None = None
        raw_ref = str(profile.get("reference_image") or "").strip()
        if raw_ref:
            ref_cand = Path(raw_ref).expanduser()
            if ref_cand.is_file():
                ref_char = ref_cand.resolve()
        if ref_char is None and not is_custom_character:
            outfit_prefix = outfit.split("_", 1)[0] if "_" in outfit else outfit
            for item in lib.get("outfits") or []:
                name = str(item.get("name") or "")
                if outfit and (name.lower().startswith(outfit.lower()) or (outfit_prefix.isdigit() and name.startswith(outfit_prefix + "_"))):
                    candidate = Path(item["path"])
                    if candidate.is_file():
                        ref_char = candidate
                        break
        if ref_char is None and not is_custom_character:
            for item in lib.get("characters") or []:
                if item.get("category") == "fullbody":
                    candidate = Path(item["path"])
                    if candidate.is_file():
                        ref_char = candidate
                        break
        if ref_char is None and not is_custom_character:
            for item in lib.get("characters") or []:
                candidate = Path(item["path"])
                if candidate.is_file():
                    ref_char = candidate
                    break
        if ref_char is None:
            # Fallback to an existing same-character catalog image
            for item in catalog.values():
                if item.get("outfit") == outfit and item.get("media_type") == "image":
                    candidate = Path(item["abs_path"])
                    if candidate.is_file():
                        ref_char = candidate
                        break
        if ref_char is None:
            for item in catalog.values():
                if item.get("media_type") == "image":
                    candidate = Path(item["abs_path"])
                    if candidate.is_file():
                        ref_char = candidate
                        break

        # 2. Pick 2D scene plate reference (图2)
        ref_scene: Path | None = None
        plate_fallback = False
        norm_tag = "mirror" if mode == "try_on" else normalize_scene_tag(scene_tag)
        scenes = [s for s in (lib.get("scenes") or []) if Path(s["path"]).is_file()]
        if mode == "try_on":
            try_on_scenes = [s for s in scenes if s.get("category") == "try_on"]
            exact = next(
                (s for s in try_on_scenes if s.get("time_slot") == time_slot
                 and normalize_scene_tag(s.get("scene_tag")) == "mirror"),
                None,
            )
            if exact is not None:
                ref_scene = Path(exact["path"])
            else:
                any_plate = next((s for s in try_on_scenes if s.get("time_slot") == "any"), None)
                fallback_plate = any_plate or (try_on_scenes[0] if try_on_scenes else None)
                if fallback_plate is not None:
                    ref_scene = Path(fallback_plate["path"])
                    plate_fallback = time_slot in ("evening", "late_night")
        else:
            for scene in scenes:
                if (scene.get("category") == time_slot and scene.get("time_slot") == time_slot
                        and normalize_scene_tag(scene.get("scene_tag")) == norm_tag):
                    ref_scene = Path(scene["path"])
                    break
        return ref_char, ref_scene, plate_fallback, ref_style

    def _detect_gap(
        self,
        *,
        result: dict[str, Any],
        catalog: dict[str, dict],
        req_mode: str | None,
        scene_hint: str | None,
        outfit_hint: str | None,
    ) -> dict[str, str] | None:
        if result.get("resend") or result.get("limit_reached") or result.get("blocking_delivery_id"):
            return None
        reason = str(result.get("reason") or result.get("skip_reason") or "").strip().lower()
        if not result.get("should_send_image") and reason not in ("scene_unavailable", "exhausted", "no_second", "no_asset"):
            return None

        mode = "try_on" if (req_mode == "try_on" or result.get("mode") == "try_on") else "daily"
        room = str(result.get("room") or "home").strip() or "home"
        time_slot = str(result.get("time_slot") or "day").strip() or "day"
        outfit = result.get("outfit_id") or result.get("daily_outfit")
        if outfit_hint and reason == "scene_unavailable":
            outfit = wardrobe.resolve(catalog.values(), outfit_hint)
        raw_scene_tag = "mirror" if mode == "try_on" else result.get("scene_tag") or scene_hint
        scene_tag = normalize_scene_tag(raw_scene_tag, default="") if raw_scene_tag else ""
        if not outfit or not scene_tag or scene_tag == "default":
            return None

        # Count matching static images already in catalog for this exact slice.
        matching = [
            item for item in catalog.values()
            if item.get("media_type") == "image"
            and item.get("outfit") == outfit
            and (
                (mode == "try_on" and item.get("mode") == "try_on")
                or (
                    mode == "daily"
                    and item.get("mode") != "try_on"
                    and item.get("room") == room
                    and item.get("time_slot") == time_slot
                    and normalize_scene_tag(item.get("scene_tag")) == scene_tag
                )
            )
        ]

        # True gap: either no image was sent (missing scene), or this slice has only 1 image (candidate repeat_scene).
        no_image_gap = (not result.get("should_send_image")) and (
            len(matching) == 0 or "empty" in reason or "no_asset" in reason or "exhausted" in reason or "no_second" in reason
        )
        thin_slice_gap = bool(result.get("should_send_image")) and len(matching) == 1
        if not (no_image_gap or thin_slice_gap):
            return None

        reason_kind = "missing_scene" if no_image_gap else "repeat_scene"
        return {
            "mode": mode,
            "room": room,
            "time_slot": time_slot,
            "outfit": outfit,
            "scene_tag": scene_tag,
            "existing_count": str(len(matching)),
            "reason_kind": reason_kind,
        }

    def _prepare_shot(
        self, character_id: str, owner_id: str, gap: dict[str, str],
        catalog: dict[str, dict], cfg: dict[str, object],
    ) -> _ShotPlan | None:
        reason_kind = str(gap.get("reason_kind") or "missing_scene")
        if reason_kind == "repeat_scene":
            # Existing single-image scene -> use low-cost Flash for gentle sister-shot variation.
            flash_id = next((m.id for m in self.channel.models if "flash" in m.id.lower()), str(cfg["model"]))
            model = flash_id
        else:
            model = str(cfg["model"])
        model_info = self.channel.model(model)
        size = "1086x1448" if gap["mode"] == "try_on" else "1920x1080"
        driver = create_provider(
            self.channel.provider, config=self.channel.driver_config(load_provider_config()),
            model_override=model_info.id, http_post=self.http_post,
        )
        est = driver.estimate_cost(1, size=size, transparent=False, ref_count=2)
        unit_cny = float(est.get("unit_price_cny") or 0.0)
        if not math.isfinite(unit_cny) or unit_cny <= 0:
            return None

        ref_char, ref_scene, plate_fallback, ref_style = self._select_references(
            character_id=character_id, catalog=catalog, outfit=gap["outfit"], time_slot=gap["time_slot"],
            scene_tag=gap["scene_tag"], mode=gap["mode"],
        )
        plate = {name: gap[name] for name in ("mode", "time_slot", "scene_tag")}
        if ref_scene is None:
            with self._lock:
                state = self._load_state()
                missing = state.setdefault("missing_plates", [])
                if plate not in missing:
                    state["missing_plates"] = [*missing, plate][-20:]
                    self._save_state(state)
            return None
        if ref_char is None:
            return None

        task = {
            "task_id": uuid4().hex[:12],
            "gap_key": "|".join([character_id, owner_id, gap["mode"], gap["room"], gap["time_slot"],
                                 gap["outfit"], gap["scene_tag"]]),
            "character_id": character_id,
            "owner_id": owner_id,
            **plate,
            "room": gap["room"],
            "outfit": gap["outfit"],
            "reason_kind": reason_kind,
            "reason_label": "重复场景姐妹图" if reason_kind == "repeat_scene" else "缺图补拍",
            "model": model_info.id,
            "model_label": model_info.label,
            "size": size,
            "estimated_cny": unit_cny,
            "scene_plate_fallback": plate_fallback,
            "has_style_anchor": ref_style is not None,
            "status": "queued",
            "created_at": datetime.now(timezone.utc).isoformat(),
        }
        peers = [
            Path(item["abs_path"])
            for item in catalog.values()
            if item.get("media_type") == "image"
            and item.get("outfit") == gap["outfit"]
            and item.get("scene_tag") == gap["scene_tag"]
            and Path(item["abs_path"]).is_file()
        ]
        return _ShotPlan(task, ref_char, ref_scene, peers, ref_style)

    def _reserve_budget(self, task: dict, cfg: dict, previous: dict) -> dict | None:
        """Build a tentative ledger under the lock. Publish only after the chat commit."""
        if task["gap_key"] in self._inflight:
            return None
        st = previous.copy()
        now = time.time()
        spent = float(st["daily_spent_cny"]) + task["estimated_cny"]
        if int(st["daily_count"]) >= int(cfg["max_daily_count"]) or spent > float(cfg["max_daily_cny"]) + 1e-6:
            return None
        if st["last_triggered_at"] and now - float(st["last_triggered_at"]) < int(cfg["min_interval_minutes"]) * 60:
            return None
        recent = [float(t) for t in st["recent_triggered_at"] if now - float(t) < 1800]
        if len(recent) >= 2:
            return None
        st["last_triggered_at"] = now
        st["recent_triggered_at"] = [*recent, now]
        st["daily_count"] = int(st["daily_count"]) + 1
        st["daily_spent_cny"] = round(spent, 4)
        st["recent_tasks"] = [*previous["recent_tasks"], task]
        st["missing_plates"] = [
            plate for plate in st.get("missing_plates", [])
            if any(task[name] != value for name, value in plate.items())
        ]
        return st

    @contextmanager
    def plan_gap(
        self,
        *,
        character_id: str,
        owner_id: str,
        result: dict[str, Any],
        catalog: dict[str, dict],
        req_mode: str | None = None,
        scene_hint: str | None = None,
        outfit_hint: str | None = None,
    ) -> Iterator[bool]:
        """Use the actual admission decision for both outfit selection and submission."""
        plan = None
        repeat_slice_key = None
        next_repeat_hits = 0
        try:
            cfg = effective_replenish_config(self.settings_path)
            gap = self._detect_gap(
                result=result, catalog=catalog, req_mode=req_mode,
                scene_hint=scene_hint, outfit_hint=outfit_hint,
            )
            if gap:
                slice_key = "|".join([
                    character_id, owner_id, gap["mode"], gap["room"],
                    gap["time_slot"], gap["outfit"], gap["scene_tag"],
                ])
                should_plan = cfg["enabled"]
                if gap.get("reason_kind") == "repeat_scene":
                    repeat_slice_key = slice_key
                    with self._lock:
                        prev_hits = int(self._load_state().get("scene_hits", {}).get(slice_key, 0))
                    next_repeat_hits = prev_hits + 1
                    if next_repeat_hits < self.REPEAT_SCENE_THRESHOLD:
                        should_plan = False
                if should_plan:
                    plan = self._prepare_shot(character_id, owner_id, gap, catalog, cfg)
        except Exception:
            # A broken library or unavailable quote should still allow a local photo.
            plan = None
        if plan is None:
            yield False
            if repeat_slice_key is not None:
                with self._lock:
                    try:
                        st = self._load_state()
                        st["scene_hits"][repeat_slice_key] = next_repeat_hits
                        self._save_state(st)
                    except OSError:
                        pass
            return

        with self._lock:
            try:
                key, _ = effective_key(self.settings_path, self.channel.key_env, self.channel.id)
                current = effective_replenish_config(self.settings_path)
                previous = self._load_state()
                ledger = self._reserve_budget(plan.task, current, previous) if key and current == cfg else None
                if ledger is not None and repeat_slice_key is not None:
                    hits_copy = dict(ledger.get("scene_hits") or {})
                    hits_copy[repeat_slice_key] = next_repeat_hits
                    ledger["scene_hits"] = hits_copy
            except Exception:
                ledger = None
            if ledger is not None:
                # Let exceptions from the chat transaction propagate without charging or submitting.
                yield True
                gap_key = plan.task["gap_key"]
                try:
                    self._save_state(ledger)
                    self._inflight.add(gap_key)
                    self._executor.submit(
                        self._execute_task, plan.task, key, plan.character_ref, plan.scene_ref, plan.peers, plan.style_ref,
                    )
                except (OSError, ValueError, RuntimeError):
                    # A rejected submission has no worker to settle the reservation.
                    if gap_key in self._inflight:
                        self._inflight.discard(gap_key)
                        try:
                            self._save_state(previous)
                        except OSError:
                            pass
                return
        yield False
        if repeat_slice_key is not None:
            with self._lock:
                try:
                    st = self._load_state()
                    st["scene_hits"][repeat_slice_key] = next_repeat_hits
                    self._save_state(st)
                except OSError:
                    pass

    def _build_prompt(self, task: dict[str, Any]) -> str:
        mode = task["mode"]
        time_slot = task["time_slot"]
        scene_tag = task["scene_tag"]
        light_note = {
            "late_night": "深夜柔和暖黄台灯光照，窗外夜色，光影方向与室内暖灯一致。",
            "evening": "保留图2的傍晚光线、窗外天色和室内灯光方向。",
        }.get(time_slot, "自然柔和室内光线，光影方向与图2空镜一致。")
        style_note = "以图3锁定该角色自有画风与上色质感，" if task.get("has_style_anchor") else "保持2D赛璐璐平涂画风统一，"
        if mode == "try_on":
            fallback_light = ""
            if task.get("scene_plate_fallback"):
                if time_slot == "late_night":
                    fallback_light = "当前为深夜时段，请调整为柔和暖黄室内灯光，窗外呈微暗夜景，避免白天强光穿帮。"
                elif time_slot == "evening":
                    fallback_light = "当前为傍晚时段，请调整为柔和室内暖光照明，窗外呈微暗暮色，避免白天强光穿帮。"
            return (
                "以图1锁定角色面部、发型与全身穿搭细节，以图2作为固定全身试衣镜与房间布局参考。"
                "生成对镜试穿展示照，采用自然有变化的新站姿与生动表情（避免与旧图雷同），"
                f"镜面反射与房间透视完全一致，{fallback_light}{style_note}无文字水印。"
            )
        barefoot = "角色若坐卧在沙发或床上须脱掉鞋履只穿袜子。" if scene_tag in ("sofa", "bed") else ""
        variation = (
            "保持与该场景既有照片相同的房间构图、光照与穿搭，仅做自然小幅度的姿势或表情微调作为姐妹图，避免大幅度改景穿帮。"
            if task.get("reason_kind") == "repeat_scene"
            else "采用不同于以往的新姿势与自然表情互动，"
        )
        return (
            f"以图1锁定角色身份、发型与全身穿搭细节，以图2作为固定室内空镜与家具透视参考。"
            f"角色自然融入图2的{scene_tag}场景，{variation}{barefoot}"
            f"{light_note}{style_note}手部结构准确，无穿帮与文字水印。"
        )

    def _update_task_record(self, task_id: str, **updates: Any) -> None:
        with self._lock:
            st = self._load_state()
            for row in st["recent_tasks"]:
                if row.get("task_id") == task_id:
                    row.update(updates)
                    break
            self._save_state(st)

    def _execute_task(
        self,
        task: dict[str, Any],
        api_key: str,
        ref_char: Path,
        ref_scene: Path,
        peers: list[Path],
        ref_style: Path | None = None,
    ) -> None:
        gap_key = task["gap_key"]
        task_id = task["task_id"]
        character_id = task["character_id"]
        try:
            ensure_compact_no_proxy()
            self._update_task_record(task_id, status="running")

            gen_root = self.config.managed_path("generated", character_id)
            cand_dir = unlinked_path(gen_root, "_candidates")
            cand_dir.mkdir(parents=True, exist_ok=True)
            cand_path = cand_dir / f"cand_{task_id}.png"

            provider_cfg = self.channel.driver_config(load_provider_config())
            provider_cfg["providers"][self.channel.provider]["api_key"] = api_key
            driver = create_provider(
                self.channel.provider, config=provider_cfg,
                model_override=task["model"],
                http_post=self.http_post,
            )
            prompt = self._build_prompt(task)
            refs = [ref_char, ref_scene]
            if ref_style is not None and ref_style.is_file():
                refs.append(ref_style)
            current = effective_replenish_config(self.settings_path)
            key, _ = effective_key(self.settings_path, self.channel.key_env, self.channel.id)
            if not current["enabled"] or key != api_key:
                self._update_task_record(task_id, status="cancelled", reason="authorization_changed")
                return
            gen_result = driver.generate(
                prompt=prompt,
                output_path=cand_path,
                size=task["size"],
                transparent=False,
                ref_images=refs,
            )
            if not gen_result.ok or not cand_path.is_file():
                self._update_task_record(task_id, status="failed", reason=gen_result.error or "generation_failed")
                return

            # Quality gate: integrity + minimum resolution + anti-near-duplicate
            val = validate_image_file(cand_path)
            width = int(val.get("width") or 0)
            height = int(val.get("height") or 0)
            if not val.get("valid") or width < 512 or height < 512:
                self._update_task_record(task_id, status="rejected", reason=f"invalid_or_small_image:{width}x{height}")
                return
            if _is_near_duplicate(cand_path, peers):
                self._update_task_record(task_id, status="rejected", reason="near_duplicate")
                return

            # Persist into generated/<character_id>/ and update manifest.json atomically
            mode = task["mode"]
            room = _safe_token(task["room"], "home")
            time_slot = _safe_token(task["time_slot"], "day")
            outfit = _safe_token(task["outfit"], "casual")
            scene_tag = _safe_token(task["scene_tag"], "sofa")
            item_id = f"gen_{room}_{time_slot}_{outfit}_{scene_tag}_{task_id}"

            if mode == "try_on":
                dest_dir = unlinked_path(gen_root, "try_on")
                dest_dir.mkdir(parents=True, exist_ok=True)
                dest_path = dest_dir / f"{outfit}_{task_id}.png"
            else:
                dest_dir = unlinked_path(gen_root, room, time_slot, outfit)
                dest_dir.mkdir(parents=True, exist_ok=True)
                dest_path = dest_dir / f"{time_slot}_{scene_tag}_{task_id}.png"

            shutil.move(str(cand_path), str(dest_path))
            rel_path = dest_path.relative_to(gen_root).as_posix()

            manifest_path = unlinked_path(gen_root, "manifest.json")
            with self._lock:
                if manifest_path.is_file():
                    try:
                        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
                    except (OSError, ValueError):
                        manifest = {"version": "1.0", "items": []}
                    if not isinstance(manifest, dict) or not isinstance(manifest.get("items"), list):
                        manifest = {"version": "1.0", "items": []}
                else:
                    manifest = {"version": "1.0", "items": []}

                new_item: dict[str, Any] = {
                    "id": item_id,
                    "character_id": character_id,
                    "rel_path": rel_path,
                    "media_type": "image",
                    "room": room,
                    "time_slot": time_slot,
                    "outfit": outfit,
                    "scene_tag": scene_tag,
                    "activity": (
                        f"对镜试穿新姿势展示（{outfit}）。"
                        if mode == "try_on"
                        else f"在{room}（{scene_tag}）的自然生活照（异步补图）。"
                    ),
                    "tags": ["mirror", "try_on", "generated"] if mode == "try_on" else [room, time_slot, outfit, "generated"],
                    "guests": [],
                    "event_tag": "",
                    "keywords": [],
                    "source": "async_replenish",
                    "owner_id": task["owner_id"],
                    "model": task["model"],
                }
                if mode == "try_on":
                    new_item["mode"] = "try_on"
                manifest["items"].append(new_item)
                manifest["generated_at"] = datetime.now().astimezone().isoformat(timespec="seconds")
                atomic_write_json(manifest_path, manifest)

            self._update_task_record(
                task_id,
                status="passed",
                item_id=item_id,
                output_rel_path=rel_path,
                completed_at=datetime.now(timezone.utc).isoformat(),
            )
        except Exception as exc:
            msg = str(exc)
            if api_key:
                msg = msg.replace(api_key, "****")
            self._update_task_record(task_id, status="failed", reason=msg[:240])
        finally:
            with self._lock:
                self._inflight.discard(gap_key)
