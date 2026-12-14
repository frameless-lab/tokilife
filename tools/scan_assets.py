"""Scan standard virtual-life asset directories or import legacy album_manifest.json."""
from __future__ import annotations

import argparse
from datetime import datetime, timezone
import json
from pathlib import Path
import re
import sys

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from core.asset_picker import infer_scene_tag  # noqa: E402

IMAGE_EXTS = {".png", ".jpg", ".jpeg", ".webp"}
GIF_EXTS = {".gif"}
SUPPORTED_EXTS = IMAGE_EXTS | GIF_EXTS

TIME_SLOT_ALIASES = {
    "day": "day",
    "daytime": "day",
    "morning": "day",
    "afternoon": "day",
    "noon": "day",
    "evening": "evening",
    "dusk": "evening",
    "sunset": "evening",
    "late_night": "late_night",
    "latenight": "late_night",
    "night": "late_night",
    "night_lamp": "late_night",
    "midnight": "late_night",
}


def normalize_time_slot(raw: str) -> str:
    """Map directory or legacy time_slot aliases into day | evening | late_night."""
    key = re.sub(r"[\s\-]+", "_", raw.strip().lower())
    return TIME_SLOT_ALIASES.get(key, key or "day")


def make_default_activity(room: str, time_slot: str, outfit: str, stem: str) -> str:
    """Generate a clean fallback activity description from path metadata."""
    readable_stem = stem.replace("_", " ").replace("-", " ").strip()
    return f"{room} ({time_slot}, {outfit}): {readable_stem}"


def make_asset_id(rel_path: str) -> str:
    """Derive deterministic snake_case ID from POSIX relative path."""
    no_ext = rel_path.rsplit(".", 1)[0]
    cleaned = re.sub(r"[^a-zA-Z0-9_]+", "_", no_ext).strip("_").lower()
    return cleaned or "asset_item"


def load_existing_index(manifest_path: Path) -> dict[str, dict]:
    """Load existing manifest items keyed by rel_path for incremental preservation."""
    if not manifest_path.is_file():
        return {}
    try:
        data = json.loads(manifest_path.read_text(encoding="utf-8-sig"))
    except Exception:
        return {}
    indexed: dict[str, dict] = {}
    for item in [*data.get("items", []), *data.get("try_on_items", [])]:
        rel = str(item.get("rel_path") or "").strip()
        if rel:
            indexed[rel] = item
    return indexed


def write_manifest_json(out_path: Path, payload: dict) -> None:
    """Write manifest JSON strictly as UTF-8 without BOM."""
    out_path.parent.mkdir(parents=True, exist_ok=True)
    text = json.dumps(payload, ensure_ascii=False, indent=2) + "\n"
    out_path.write_text(text, encoding="utf-8")


def scan_assets_directory(
    assets_dir: Path,
    out_path: Path,
    vision_tag: bool = False,
) -> dict:
    """Scan <assets_dir>/<room>/<time_slot>/<outfit>/* and build manifest.json."""
    if not assets_dir.is_dir():
        raise FileNotFoundError(f"素材根目录不存在: {assets_dir}")

    if vision_tag:
        print("[提示] --vision-tag 当前为 M2 预留占位接口，本阶段纯本地运行，跳过外部 Vision API。")

    existing_by_rel = load_existing_index(out_path)
    previous = {}
    if out_path.is_file():
        try:
            previous = json.loads(out_path.read_text(encoding="utf-8-sig"))
        except (OSError, ValueError):
            pass
    excluded = set(previous.get("excluded_paths", []))
    preview_paths = {
        str(x.get("rel_path") or "").strip()
        for x in [*previous.get("try_on_items", []), *previous.get("items", [])]
        if isinstance(x, dict)
        and str(x.get("rel_path") or "").strip()
        and (x in previous.get("try_on_items", []) or x.get("mode") == "try_on")
    }
    items: list[dict] = []

    files = sorted(
        p for p in assets_dir.rglob("*") if p.is_file() and p.suffix.lower() in SUPPORTED_EXTS
    )

    for file_path in files:
        rel_posix = file_path.relative_to(assets_dir).as_posix()
        parts = file_path.relative_to(assets_dir).parts
        if rel_posix in excluded:
            continue
        prev = existing_by_rel.get(rel_posix, {})
        media_type = "gif" if file_path.suffix.lower() in GIF_EXTS else "image"

        is_try_on_dir = len(parts) >= 2 and parts[0].lower() == "try_on"
        is_try_on_item = is_try_on_dir or rel_posix in preview_paths or prev.get("mode") == "try_on"
        if is_try_on_item:
            prev_outfit = str(prev.get("outfit") or "").strip()
            if prev_outfit:
                outfit = prev_outfit
            elif is_try_on_dir and len(parts) >= 3:
                outfit = parts[1]
            else:
                outfit = file_path.stem
            prev_activity = str(prev.get("activity") or "").strip()
            outfit_label = str(prev.get("outfit_name") or "").strip() or outfit
            activity = prev_activity or f"全身镜试穿展示，{outfit_label}。"
            prev_tags = prev.get("tags")
            tags = [str(t) for t in prev_tags] if isinstance(prev_tags, list) and prev_tags else ["mirror", "try_on"]
            prev_guests = prev.get("guests")
            guests = [str(g).strip() for g in prev_guests if str(g).strip()] if isinstance(prev_guests, list) else []
            prev_keywords = prev.get("keywords")
            keywords = [str(k).strip() for k in prev_keywords if str(k).strip()] if isinstance(prev_keywords, list) else []

            merged = dict(prev)
            merged.update(
                {
                    "id": str(prev.get("id") or f"try_on_{make_asset_id(file_path.stem)}"),
                    "rel_path": rel_posix,
                    "media_type": media_type,
                    "room": str(prev.get("room") or "home").strip() or "home",
                    "time_slot": normalize_time_slot(str(prev.get("time_slot") or "day")),
                    "outfit": outfit,
                    "scene_tag": str(prev.get("scene_tag") or "mirror").strip() or "mirror",
                    "activity": activity,
                    "tags": tags,
                    "guests": guests,
                    "event_tag": str(prev.get("event_tag") or "").strip(),
                    "keywords": keywords,
                    "mode": "try_on",
                    "outfit_type": str(prev.get("outfit_type") or "try_on_only").strip() or "try_on_only",
                }
            )
            items.append(merged)
            continue

        if len(parts) < 4:
            # Skip files not matching <room>/<time_slot>/<outfit>/<filename>
            continue

        room = parts[0]
        time_slot = normalize_time_slot(parts[1])
        prev_outfit = str(prev.get("outfit") or "").strip()
        detected_event_tag = ""
        if parts[2] == "_events" and len(parts) >= 5:
            # Support <room>/<time_slot>/_events/<event_tag>/[<outfit>/]<file>
            detected_event_tag = parts[3].strip()
            if len(parts) >= 6:
                outfit = parts[4]
            else:
                outfit = prev_outfit or "event_default"
        else:
            outfit = parts[2]

        prev_activity = str(prev.get("activity") or "").strip()
        activity = prev_activity or make_default_activity(room, time_slot, outfit, file_path.stem)

        prev_tags = prev.get("tags")
        if isinstance(prev_tags, list) and prev_tags:
            tags = [str(t) for t in prev_tags]
        else:
            tags = [room, time_slot, outfit, media_type]

        prev_scene_tag = str(prev.get("scene_tag") or "").strip()
        scene_tag = prev_scene_tag or infer_scene_tag(rel_posix, activity, tags)

        prev_guests = prev.get("guests")
        guests = [str(g).strip() for g in prev_guests if str(g).strip()] if isinstance(prev_guests, list) else []
        prev_event_tag = str(prev.get("event_tag") or "").strip()
        event_tag = detected_event_tag or prev_event_tag
        prev_keywords = prev.get("keywords")
        keywords = [str(k).strip() for k in prev_keywords if str(k).strip()] if isinstance(prev_keywords, list) else []

        # Non-destructive merge: preserve all custom/business metadata from prior manifest entry.
        merged = dict(prev)
        merged.update(
            {
                "id": str(prev.get("id") or make_asset_id(rel_posix)),
                "rel_path": rel_posix,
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
            }
        )
        items.append(merged)

    payload = {
        "version": "1.0",
        "generated_at": datetime.now(timezone.utc).astimezone().isoformat(timespec="seconds"),
        "items": items,
    }
    if excluded:
        payload["excluded_paths"] = sorted(excluded)
    write_manifest_json(out_path, payload)
    return payload


def _map_legacy_time_slot(legacy_slots: list[str]) -> str:
    if not legacy_slots:
        return "day"
    normalized = [normalize_time_slot(str(s)) for s in legacy_slots if str(s).strip()]
    for preferred in ("late_night", "evening", "day"):
        if preferred in normalized:
            return preferred
    return normalized[0] if normalized else "day"


def import_legacy_manifest(legacy_path: Path, out_path: Path) -> dict:
    """Convert legacy album_manifest.json into V1.0 manifest draft without modifying source."""
    if not legacy_path.is_file():
        raise FileNotFoundError(f"旧版清单文件不存在: {legacy_path}")

    raw = json.loads(legacy_path.read_text(encoding="utf-8-sig"))
    legacy_items = raw.get("items") or []
    converted: list[dict] = []

    for entry in legacy_items:
        rel_path = str(entry.get("file") or "").replace("\\", "/").lstrip("/")
        if not rel_path:
            continue
        legacy_slots = list(entry.get("time_slots") or [])
        time_slot = _map_legacy_time_slot(legacy_slots)
        room = str(entry.get("category") or "home").strip()
        outfit = str(entry.get("outfit_id") or "default").strip()
        media_type = str(entry.get("media_type") or ("gif" if rel_path.lower().endswith(".gif") else "image"))
        activity = str(entry.get("caption") or "").strip() or make_default_activity(
            room, time_slot, outfit, Path(rel_path).stem
        )

        tags = [str(t) for t in (entry.get("scene_tags") or []) if str(t).strip()]
        for slot in legacy_slots:
            tag_slot = f"legacy_slot:{slot}"
            if tag_slot not in tags:
                tags.append(tag_slot)

        converted.append(
            {
                "id": str(entry.get("id") or make_asset_id(rel_path)),
                "rel_path": rel_path,
                "media_type": media_type,
                "room": room,
                "time_slot": time_slot,
                "outfit": outfit,
                "scene_tag": str(entry.get("scene_tag") or "").strip() or infer_scene_tag(rel_path, activity, tags),
                "activity": activity,
                "tags": tags,
                "guests": [],
                "event_tag": "",
                "keywords": [],
            }
        )

    payload = {
        "version": "1.0",
        "generated_at": datetime.now(timezone.utc).astimezone().isoformat(timespec="seconds"),
        "source_legacy_schema": str(raw.get("schema_version") or "unknown"),
        "items": converted,
    }
    write_manifest_json(out_path, payload)
    return payload


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="扫描标准虚拟同居素材目录生成 manifest.json，或从旧版 album_manifest.json 导出迁移草案。"
    )
    parser.add_argument(
        "assets_dir",
        type=Path,
        nargs="?",
        default=None,
        help="素材根目录（遵循 <room>/<time_slot>/<outfit>/<file> 层级）",
    )
    parser.add_argument(
        "--out",
        type=Path,
        default=None,
        help="输出 manifest.json 路径（扫描模式默认写入 <assets_dir>/manifest.json）",
    )
    parser.add_argument(
        "--vision-tag",
        action="store_true",
        help="预留接口：启用自动视觉打标（M2 阶段纯本地占位，不调用外部 API）",
    )
    parser.add_argument(
        "--import-legacy",
        type=Path,
        default=None,
        help="旧版 album_manifest.json 路径，导出为 V1.0 manifest 草案（需配合 --out）",
    )
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    try:
        if args.import_legacy is not None:
            legacy_path = args.import_legacy.expanduser().resolve()
            out_path = (args.out or Path("manifest.legacy_draft.json")).expanduser().resolve()
            payload = import_legacy_manifest(legacy_path, out_path)
            print(f"[迁移草案完成] 共转换 {len(payload['items'])} 条记录 -> {out_path}")
            return 0

        if args.assets_dir is None:
            print("[错误] 请提供素材目录 assets_dir，或使用 --import-legacy 进行旧版清单迁移。", file=sys.stderr)
            return 1

        assets_dir = args.assets_dir.expanduser().resolve()
        out_path = (args.out or (assets_dir / "manifest.json")).expanduser().resolve()
        payload = scan_assets_directory(assets_dir, out_path, vision_tag=args.vision_tag)
        print(f"[扫描完成] 共收录 {len(payload['items'])} 条资产 -> {out_path}")
        return 0
    except FileNotFoundError as exc:
        print(f"[错误] {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
