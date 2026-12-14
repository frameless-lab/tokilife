"""Local reference library discovery and asset publishing for TokiLife Studio."""
from __future__ import annotations

from datetime import datetime
import json
from pathlib import Path
import re
import shutil
from typing import Any, Mapping
from urllib.parse import urlencode

from core.image_gen.archive import atomic_write_json, validate_image_file
from core.scene_taxonomy import infer_scene_tag as _taxonomy_infer_scene_tag, normalize_scene_tag

ALLOWED_IMAGE_EXTS = {".png", ".jpg", ".jpeg", ".webp", ".gif"}

_EXPLICIT_TIME_HINTS: tuple[tuple[str, tuple[str, ...]], ...] = (
    ("late_night", ("late_night", "latenight", "midnight", "night", "深夜", "夜")),
    ("evening", ("evening", "dusk", "sunset", "傍晚", "黄昏")),
    ("day", ("daytime", "morning", "afternoon", "day", "日间", "白天")),
)

_TIME_SLOT_LABELS = {
    "day": "日间",
    "evening": "傍晚",
    "late_night": "深夜",
    "try_on": "试衣镜",
    "whitebox": "白模分镜",
}

_FRIENDLY_STEM_NAMES = {
    "mirror_empty": "全身试衣镜",
    "cam07_bedroom_wide": "卧室全景",
    "cam08_bedroom_front": "卧室正视",
    "cam09_bedroom_bedside": "卧室床边",
    "cam13_balcony_rail": "阳台夜景",
    "cam18_kitchen_dining": "厨房餐桌",
    "entry_coat": "玄关衣帽架",
    "entry_sofa": "玄关望沙发",
    "entry_wide": "玄关全景",
    "sofa_front": "客厅沙发正面",
    "sofa_side": "客厅沙发侧面",
}


def _file_url(path: Path) -> str:
    try:
        mtime = path.stat().st_mtime_ns
    except OSError:
        mtime = 0
    return "/api/studio/file?" + urlencode({"path": str(path), "t": mtime})


def _infer_scene_tag(text: str) -> str:
    tag = _taxonomy_infer_scene_tag(text, default="")
    if tag:
        return tag
    lowered = text.lower()
    if any(kw in lowered for kw in ("entry", "玄关", "衣帽架")):
        return "entry"
    return ""


def _infer_try_on_time_slot(stem: str) -> str:
    lowered = stem.lower()
    for slot, keywords in _EXPLICIT_TIME_HINTS:
        if any(re.search(rf"(?:^|[_\-\s]){re.escape(kw)}(?:$|[_\-\s])", lowered) or kw in ("深夜", "傍晚", "黄昏", "日间", "白天") and kw in lowered for kw in keywords):
            return slot
    return "any"


def _infer_character_category(path: Path) -> str:
    lowered = path.stem.lower()
    if "face" in lowered or "portrait" in lowered or "正脸" in lowered:
        return "face"
    if "nobg" in lowered or "transparent" in lowered or "立绘" in lowered:
        return "fullbody"
    return "character"


def _human_scene_name(path: Path, category: str, room: str = "") -> str:
    stem = path.stem
    stem = re.sub(r"_color$", "", stem, flags=re.IGNORECASE)
    friendly = _FRIENDLY_STEM_NAMES.get(stem.lower(), stem)
    prefix = _TIME_SLOT_LABELS.get(category, "")
    if room and room not in friendly.lower():
        return f"{prefix}·{room}·{friendly}" if prefix else f"{room}·{friendly}"
    if prefix and not friendly.startswith(prefix):
        return f"{prefix}·{friendly}"
    return friendly


def _scan_flat_images(directory: Path) -> list[Path]:
    if not directory.is_dir():
        return []
    return sorted(
        (p.resolve() for p in directory.iterdir() if p.is_file() and p.suffix.lower() in ALLOWED_IMAGE_EXTS),
        key=lambda p: p.name.lower(),
    )


def _scan_scenes_dir(directory: Path) -> list[dict[str, Any]]:
    if not directory.is_dir():
        return []
    items: list[dict[str, Any]] = []
    seen: set[str] = set()

    plates_file = directory / "plates.json"
    if plates_file.is_file():
        try:
            raw = json.loads(plates_file.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            raw = []
        if isinstance(raw, list):
            for idx, entry in enumerate(raw):
                if not isinstance(entry, dict):
                    continue
                rel = str(entry.get("image") or "").strip()
                if not rel:
                    continue
                candidate = (directory / rel).resolve()
                if not candidate.is_file() or candidate.suffix.lower() not in ALLOWED_IMAGE_EXTS:
                    continue
                key = candidate.as_posix().lower()
                if key in seen:
                    continue
                seen.add(key)
                purpose = str(entry.get("purpose") or "").strip().lower()
                folder = Path(rel).parent.name.lower()
                raw_scene_tag = str(entry.get("scene_tag") or "").strip()
                scene_tag = normalize_scene_tag(raw_scene_tag, default="") if raw_scene_tag else _infer_scene_tag(candidate.stem)
                is_try_on = purpose == "try_on" or folder == "try_on" or scene_tag == "mirror"
                default_slot = (
                    "any" if is_try_on else (folder if folder in ("evening", "late_night") else "day")
                )
                explicit_slot = str(entry.get("time") or entry.get("time_slot") or "").strip().lower()
                time_slot = explicit_slot or default_slot
                category = "try_on" if is_try_on else time_slot
                if is_try_on:
                    scene_tag = "mirror"
                items.append({
                    "id": f"local_scene_{idx:03d}_{candidate.stem}",
                    "name": _human_scene_name(candidate, category),
                    "path": str(candidate),
                    "preview_url": _file_url(candidate),
                    "category": category,
                    "time_slot": time_slot,
                    "purpose": "try_on" if category == "try_on" else (purpose or "daily"),
                    "scene_tag": scene_tag,
                    "source": "local",
                })

    # Fallback / supplement: scan day/, evening/, late_night/, try_on/, or root files.
    for sub_name in ("day", "evening", "late_night", "try_on"):
        sub_dir = directory / sub_name
        if not sub_dir.is_dir():
            continue
        for candidate in _scan_flat_images(sub_dir):
            key = candidate.as_posix().lower()
            if key in seen:
                continue
            seen.add(key)
            scene_tag = "mirror" if sub_name == "try_on" else _infer_scene_tag(candidate.stem)
            category = "try_on" if scene_tag == "mirror" else sub_name
            items.append({
                "id": f"local_scene_{sub_name}_{candidate.stem}",
                "name": _human_scene_name(candidate, category),
                "path": str(candidate),
                "preview_url": _file_url(candidate),
                "category": category,
                "time_slot": _infer_try_on_time_slot(candidate.stem) if sub_name == "try_on" else sub_name,
                "purpose": "try_on" if category == "try_on" else "daily",
                "scene_tag": scene_tag,
                "source": "local",
            })

    if not items:
        for candidate in _scan_flat_images(directory):
            key = candidate.as_posix().lower()
            if key in seen:
                continue
            seen.add(key)
            scene_tag = _infer_scene_tag(candidate.stem)
            items.append({
                "id": f"local_scene_root_{candidate.stem}",
                "name": candidate.stem,
                "path": str(candidate),
                "preview_url": _file_url(candidate),
                "category": "try_on" if scene_tag == "mirror" else "day",
                "time_slot": "day",
                "purpose": "try_on" if scene_tag == "mirror" else "daily",
                "scene_tag": scene_tag,
                "source": "local",
            })

    order = {"day": 0, "evening": 1, "late_night": 2, "try_on": 3}
    items.sort(key=lambda item: (order.get(item["category"], 9), item["name"].lower()))
    return items


def _scan_whitebox_dir(directory: Path) -> list[dict[str, Any]]:
    if not directory.is_dir():
        return []
    items: list[dict[str, Any]] = []
    seen: set[str] = set()

    cameras_file = directory / "cameras.json"
    if cameras_file.is_file():
        try:
            raw = json.loads(cameras_file.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            raw = {}
        cameras = raw.get("cameras") if isinstance(raw, dict) else None
        if isinstance(cameras, list):
            for cam in cameras:
                if not isinstance(cam, dict):
                    continue
                rel = str(cam.get("image") or "").strip()
                if not rel:
                    continue
                candidate = (directory / rel).resolve()
                if not candidate.is_file() or candidate.suffix.lower() not in ALLOWED_IMAGE_EXTS:
                    continue
                key = candidate.as_posix().lower()
                if key in seen:
                    continue
                seen.add(key)
                cam_id = str(cam.get("id") or candidate.stem)
                room = str(cam.get("room") or "").strip()
                items.append({
                    "id": f"local_whitebox_{cam_id}",
                    "name": _human_scene_name(candidate, "whitebox", room=room),
                    "path": str(candidate),
                    "preview_url": _file_url(candidate),
                    "category": "whitebox",
                    "time_slot": "day",
                    "purpose": "whitebox",
                    "scene_tag": _infer_scene_tag(f"{cam_id} {room}"),
                    "source": "local",
                })

    sub_wb = directory / "whitebox"
    scan_target = sub_wb if sub_wb.is_dir() else directory
    for candidate in _scan_flat_images(scan_target):
        if candidate.name.lower() == "overview.png":
            continue
        key = candidate.as_posix().lower()
        if key in seen:
            continue
        seen.add(key)
        items.append({
            "id": f"local_whitebox_{candidate.stem}",
            "name": _human_scene_name(candidate, "whitebox"),
            "path": str(candidate),
            "preview_url": _file_url(candidate),
            "category": "whitebox",
            "time_slot": "day",
            "purpose": "whitebox",
            "scene_tag": _infer_scene_tag(candidate.stem),
            "source": "local",
        })
    return items


def scan_local_library(library_paths: Mapping[str, str]) -> dict[str, Any]:
    """Scan configured local reference directories without bundling private assets in git."""
    paths = {k: str(v or "").strip() for k, v in library_paths.items()}
    status: dict[str, dict[str, Any]] = {}

    characters: list[dict[str, Any]] = []
    char_raw = paths.get("characters_dir", "")
    char_dir = Path(char_raw).expanduser().resolve() if char_raw else None
    if char_dir and char_dir.is_dir():
        for p in _scan_flat_images(char_dir):
            characters.append({
                "id": f"local_char_{p.stem}",
                "name": p.stem,
                "path": str(p),
                "preview_url": _file_url(p),
                "category": _infer_character_category(p),
                "source": "local",
            })
        status["characters_dir"] = {"configured": True, "exists": True, "count": len(characters)}
    else:
        status["characters_dir"] = {"configured": bool(char_raw), "exists": False, "count": 0}

    outfits: list[dict[str, Any]] = []
    outfit_raw = paths.get("outfits_dir", "")
    outfit_dir = Path(outfit_raw).expanduser().resolve() if outfit_raw else None
    if outfit_dir and outfit_dir.is_dir():
        for p in _scan_flat_images(outfit_dir):
            outfits.append({
                "id": f"local_outfit_{p.stem}",
                "name": p.stem,
                "path": str(p),
                "preview_url": _file_url(p),
                "category": "outfit",
                "source": "local",
            })
        status["outfits_dir"] = {"configured": True, "exists": True, "count": len(outfits)}
    else:
        status["outfits_dir"] = {"configured": bool(outfit_raw), "exists": False, "count": 0}

    scenes: list[dict[str, Any]] = []
    scene_raw = paths.get("scenes_dir", "")
    scene_dir = Path(scene_raw).expanduser().resolve() if scene_raw else None
    if scene_dir and scene_dir.is_dir():
        scanned_scenes = _scan_scenes_dir(scene_dir)
        scenes.extend(scanned_scenes)
        status["scenes_dir"] = {"configured": True, "exists": True, "count": len(scanned_scenes)}
    else:
        status["scenes_dir"] = {"configured": bool(scene_raw), "exists": False, "count": 0}

    wb_raw = paths.get("whitebox_dir", "")
    wb_dir = Path(wb_raw).expanduser().resolve() if wb_raw else None
    if wb_dir and wb_dir.is_dir():
        scanned_wb = _scan_whitebox_dir(wb_dir)
        scenes.extend(scanned_wb)
        status["whitebox_dir"] = {"configured": True, "exists": True, "count": len(scanned_wb)}
    else:
        status["whitebox_dir"] = {"configured": bool(wb_raw), "exists": False, "count": 0}

    target_raw = paths.get("target_assets_dir", "")
    target_dir = Path(target_raw).expanduser().resolve() if target_raw else None
    if target_dir and target_dir.is_dir():
        manifest_path = target_dir / "manifest.json"
        item_count = 0
        if manifest_path.is_file():
            try:
                m_data = json.loads(manifest_path.read_text(encoding="utf-8"))
                item_count = len(m_data.get("items") or []) if isinstance(m_data, dict) else 0
            except (OSError, ValueError):
                item_count = 0
        status["target_assets_dir"] = {
            "configured": True,
            "exists": True,
            "count": item_count,
            "has_manifest": manifest_path.is_file(),
        }
    else:
        status["target_assets_dir"] = {
            "configured": bool(target_raw),
            "exists": False,
            "count": 0,
            "has_manifest": False,
        }

    return {
        "paths": paths,
        "status": status,
        "characters": characters,
        "scenes": scenes,
        "outfits": outfits,
    }


def _safe_token(value: str, fallback: str) -> str:
    cleaned = re.sub(r"[^A-Za-z0-9_\-]+", "_", str(value or "").strip()).strip("_")
    return cleaned or fallback


def _unique_dest(directory: Path, stem: str, suffix: str) -> Path:
    directory.mkdir(parents=True, exist_ok=True)
    candidate = directory / f"{stem}{suffix}"
    if not candidate.exists():
        return candidate
    idx = 2
    while True:
        candidate = directory / f"{stem}_{idx:02d}{suffix}"
        if not candidate.exists():
            return candidate
        idx += 1


def publish_to_reference_library(
    *,
    source_path: Path,
    target_dir: Path,
    target_kind: str,
    asset_name: str = "",
    time_slot: str = "day",
) -> dict[str, Any]:
    """Copy a validated image into characters/outfits/scenes reference library."""
    src = source_path.expanduser().resolve()
    if not src.is_file() or src.suffix.lower() not in ALLOWED_IMAGE_EXTS:
        raise ValueError("待加入的图片文件不存在或格式不支持。")
    val = validate_image_file(src)
    if not val.get("valid"):
        raise ValueError("待加入的图片未通过格式完整性校验。")

    root = target_dir.expanduser().resolve()
    if not root.is_dir():
        raise ValueError(f"目标素材库目录不存在：{root}")

    safe_name = re.sub(r'[<>:"/\\|?*\x00-\x1f]+', "_", str(asset_name or "").strip()).strip(" ._")
    stem = safe_name or src.stem
    if target_kind == "scenes":
        slot = str(time_slot).strip().lower()
        dest_dir = root / (slot if slot in ("evening", "late_night") else "day")
    else:
        dest_dir = root

    dest_path = _unique_dest(dest_dir, stem, src.suffix.lower())
    shutil.copy2(src, dest_path)
    rel_path = dest_path.relative_to(root).as_posix()
    return {
        "ok": True,
        "target_kind": target_kind,
        "dest_path": str(dest_path),
        "rel_path": rel_path,
        "name": dest_path.stem,
    }


def publish_to_assets_library(
    *,
    source_path: Path,
    target_assets_dir: Path,
    character_id: str = "dafeyu",
    mode: str = "daily",
    room: str = "home",
    time_slot: str = "day",
    outfit: str = "12_home_casual",
    scene_tag: str = "sofa",
    activity: str = "",
    keywords: list[str] | None = None,
    outfit_name: str = "",
    outfit_type: str = "",
) -> dict[str, Any]:
    """Copy a validated generated image into target_assets_dir and update manifest.json atomically."""
    src = source_path.expanduser().resolve()
    if not src.is_file() or src.suffix.lower() not in ALLOWED_IMAGE_EXTS:
        raise ValueError("待入库的图片文件不存在或格式不支持。")
    val = validate_image_file(src)
    if not val.get("valid"):
        raise ValueError("待入库的图片未通过格式完整性校验。")

    target_root = target_assets_dir.expanduser().resolve()
    if not target_root.is_dir():
        raise ValueError(f"目标素材库目录不存在：{target_root}")

    norm_cid = _safe_token(character_id, "dafeyu").lower()
    norm_mode = "try_on" if str(mode).strip().lower() == "try_on" else "daily"
    norm_room = _safe_token(room, "home")
    norm_slot = str(time_slot or "day").strip().lower()
    if norm_slot not in ("day", "evening", "late_night"):
        norm_slot = "day"
    norm_outfit = _safe_token(outfit, "casual")
    norm_scene_tag = "mirror" if norm_mode == "try_on" else normalize_scene_tag(_safe_token(scene_tag, "sofa"))
    media_type = "gif" if src.suffix.lower() == ".gif" else "image"

    if norm_mode == "try_on":
        dest_dir = target_root / "try_on"
        dest_path = _unique_dest(dest_dir, norm_outfit, src.suffix.lower())
    else:
        dest_dir = target_root / norm_room / norm_slot / norm_outfit
        base_stem = _safe_token(f"{norm_slot}_{norm_scene_tag}_{src.stem}", src.stem)
        dest_path = _unique_dest(dest_dir, base_stem, src.suffix.lower())

    shutil.copy2(src, dest_path)
    rel_path = dest_path.relative_to(target_root).as_posix()

    manifest_path = target_root / "manifest.json"
    if manifest_path.is_file():
        try:
            manifest = json.loads(manifest_path.read_text(encoding="utf-8-sig"))
        except (OSError, ValueError) as exc:
            raise ValueError(f"无法解析目标素材库 manifest.json：{exc}") from exc
        if not isinstance(manifest, dict) or not isinstance(manifest.get("items"), list):
            raise ValueError("目标素材库 manifest.json 格式无效。")
    else:
        manifest = {"version": "1.0", "items": []}

    existing_ids = {str(row.get("id") or "") for row in manifest["items"] if isinstance(row, dict)}
    base_id = (
        f"try_on_{dest_path.stem}"
        if norm_mode == "try_on"
        else f"{norm_room}_{norm_slot}_{norm_outfit}_{dest_path.stem}"
    )
    item_id = base_id
    suffix_num = 2
    while item_id in existing_ids:
        item_id = f"{base_id}_{suffix_num:02d}"
        suffix_num += 1

    clean_keywords = [kw.strip() for kw in (keywords or []) if isinstance(kw, str) and kw.strip()]
    clean_activity = str(activity or "").strip() or (
        f"全身镜试穿展示，{outfit_name or norm_outfit}。"
        if norm_mode == "try_on"
        else f"在{norm_room}（{norm_scene_tag}）的日常生活照。"
    )

    new_item: dict[str, Any] = {
        "id": item_id,
        "character_id": norm_cid,
        "rel_path": rel_path,
        "source": "dsh-image-gen" if src.stem.startswith("dsh_image_gen_") else "studio",
        "media_type": media_type,
        "room": norm_room,
        "time_slot": norm_slot,
        "outfit": norm_outfit,
        "scene_tag": norm_scene_tag,
        "activity": clean_activity,
        "tags": (
            ["mirror", "try_on"]
            if norm_mode == "try_on"
            else [norm_room, norm_slot, norm_outfit, media_type]
        ),
        "guests": [],
        "event_tag": "",
        "keywords": clean_keywords,
    }
    if outfit_name.strip():
        new_item["outfit_name"] = outfit_name.strip()
    if norm_mode == "try_on":
        new_item["mode"] = "try_on"
        new_item["outfit_type"] = outfit_type.strip() or "try_on_only"
    elif outfit_type.strip():
        new_item["outfit_type"] = outfit_type.strip()

    manifest["items"].append(new_item)
    manifest["generated_at"] = datetime.now().astimezone().isoformat(timespec="seconds")
    atomic_write_json(manifest_path, manifest)

    return {
        "ok": True,
        "item": new_item,
        "dest_path": str(dest_path),
        "manifest_path": str(manifest_path),
        "total_items": len(manifest["items"]),
    }
