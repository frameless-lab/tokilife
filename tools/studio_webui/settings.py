"""Private credential storage for the local Studio."""
from __future__ import annotations

import json
import os
from pathlib import Path
import re
from tempfile import NamedTemporaryFile
from typing import Any, Literal, Mapping

SEEDREAM_PROVIDER = "volcengine_seedream"
DEFAULT_SETTINGS_PATH = Path(__file__).resolve().with_name(".local_settings.json")
KEY_FIELD = "volcengine_api_key"
LIBRARY_FIELD = "library_paths"
REPLENISH_FIELD = "async_replenish"
ACTIVE_CHARACTER_FIELD = "active_character_id"
CHARACTERS_FIELD = "characters"
DEFAULT_CHARACTER_ID = "dafeyu"
DEFAULT_CHARACTER_NAME = "大肥鱼"
LIBRARY_PATH_FIELDS: tuple[str, ...] = (
    "characters_dir",
    "scenes_dir",
    "whitebox_dir",
    "outfits_dir",
    "target_assets_dir",
)

REPLENISH_PRESETS: dict[str, dict[str, object]] = {
    "conservative": {"max_daily_count": 2, "min_interval_minutes": 120, "max_daily_cny": 1.0},
    "standard": {"max_daily_count": 5, "min_interval_minutes": 60, "max_daily_cny": 2.0},
    "frequent": {"max_daily_count": 10, "min_interval_minutes": 30, "max_daily_cny": 4.0},
}
DEFAULT_REPLENISH_MODEL = "doubao-seedream-5-5-261028"
ALLOWED_REPLENISH_MODELS = (
    "doubao-seedream-5-5-261028",
    "doubao-seedream-5-0-flash-260915",
)


def normalize_key(value: object) -> str:
    if not isinstance(value, str):
        raise ValueError("API Key 必须是字符串。")
    key = value.strip()
    if len(key) > 4096 or any(not 33 <= ord(char) <= 126 for char in key):
        raise ValueError("API Key 须为不含空格的可见 ASCII 字符，最多 4096 个字符。")
    return key


def _load(path: Path) -> dict:
    try:
        raw = json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        raw = {}
    if not isinstance(raw, dict):
        raise ValueError("Invalid Studio settings")
    if not isinstance(raw.get("channels", {}), dict):
        raise ValueError("Invalid Studio channels")
    if not isinstance(raw.get(LIBRARY_FIELD, {}), dict):
        raise ValueError("Invalid Studio library paths")
    if not isinstance(raw.get(REPLENISH_FIELD, {}), dict):
        raise ValueError("Invalid Studio async replenish settings")
    return raw


def _write_atomic(path: Path, raw: dict) -> None:
    if not raw:
        path.unlink(missing_ok=True)
        return
    path.parent.mkdir(parents=True, exist_ok=True)
    temporary = None
    try:
        with NamedTemporaryFile(
            mode="w", encoding="utf-8", dir=path.parent,
            prefix=f"{path.name}.", suffix=".tmp", delete=False,
        ) as stream:
            temporary = Path(stream.name)
            json.dump(raw, stream, ensure_ascii=False, indent=2)
            stream.write("\n")
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
    finally:
        if temporary is not None:
            temporary.unlink(missing_ok=True)


def normalize_library_path(value: object) -> str:
    if value is None:
        return ""
    if not isinstance(value, str):
        raise ValueError("素材目录路径必须是字符串。")
    cleaned = value.strip()
    if len(cleaned) > 1024 or any(ord(ch) < 32 for ch in cleaned):
        raise ValueError("素材目录路径包含非法控制字符或过长。")
    return cleaned


def effective_library_paths(path: Path) -> dict[str, str]:
    raw = _load(path)
    stored = raw.get(LIBRARY_FIELD) or {}
    return {
        field: normalize_library_path(stored.get(field, ""))
        for field in LIBRARY_PATH_FIELDS
    }


def save_library_paths(path: Path, updates: Mapping[str, object]) -> dict[str, str]:
    raw = _load(path)
    current = effective_library_paths(path)
    for field in LIBRARY_PATH_FIELDS:
        if field in updates:
            current[field] = normalize_library_path(updates[field])
    cleaned = {k: v for k, v in current.items() if v}
    if cleaned:
        raw[LIBRARY_FIELD] = cleaned
    else:
        raw.pop(LIBRARY_FIELD, None)
    _write_atomic(path, raw)
    return current


def effective_key(
    path: Path, env_name: str, channel_id: str = SEEDREAM_PROVIDER,
) -> tuple[str, Literal["local_file", "env", "none"]]:
    raw = _load(path)
    # Keep the original file format for existing installations.
    key = normalize_key(raw.get(KEY_FIELD, "") if channel_id == SEEDREAM_PROVIDER
                        else raw.get("channels", {}).get(channel_id, ""))
    if key:
        return key, "local_file"
    key = os.environ.get(env_name, "").strip()
    return key, "env" if key else "none"


def save_key(path: Path, key: str, channel_id: str = SEEDREAM_PROVIDER) -> None:
    raw = _load(path)
    if channel_id == SEEDREAM_PROVIDER:
        target, field = raw, KEY_FIELD
    else:
        target, field = raw.setdefault("channels", {}), channel_id
    if channel_id == SEEDREAM_PROVIDER and (not key or key != target.get(field)) and isinstance(raw.get(REPLENISH_FIELD), dict):
        raw[REPLENISH_FIELD].update(enabled=False, acknowledged_billing=False)
    if key:
        target[field] = key
    else:
        target.pop(field, None)
        if raw.get("channels") == {}:
            del raw["channels"]
    _write_atomic(path, raw)


def _clamp_int(value: object, low: int, high: int, default: int) -> int:
    try:
        num = int(value)  # type: ignore[arg-type]
    except (TypeError, ValueError):
        return default
    return max(low, min(high, num))


def _clamp_float(value: object, low: float, high: float, default: float) -> float:
    try:
        num = float(value)  # type: ignore[arg-type]
    except (TypeError, ValueError):
        return default
    return round(max(low, min(high, num)), 2)


def effective_replenish_config(path: Path, env_name: str = "ARK_API_KEY") -> dict[str, object]:
    raw = _load(path)
    stored = raw.get(REPLENISH_FIELD) or {}
    preset = str(stored.get("preset") or "conservative").strip().lower()
    if preset not in (*REPLENISH_PRESETS, "custom"):
        preset = "conservative"
    base = REPLENISH_PRESETS.get(preset, REPLENISH_PRESETS["conservative"])
    max_daily_count = _clamp_int(stored.get("max_daily_count"), 1, 50, int(base["max_daily_count"]))
    min_interval_minutes = _clamp_int(stored.get("min_interval_minutes"), 5, 1440, int(base["min_interval_minutes"]))
    max_daily_cny = _clamp_float(stored.get("max_daily_cny"), 0.1, 100.0, float(base["max_daily_cny"]))
    model = str(stored.get("model") or DEFAULT_REPLENISH_MODEL).strip()
    if model not in ALLOWED_REPLENISH_MODELS:
        model = DEFAULT_REPLENISH_MODEL
    key, _ = effective_key(path, env_name, SEEDREAM_PROVIDER)
    enabled = bool(stored.get("enabled", False)) and bool(key) and stored.get("acknowledged_billing") is True
    return {
        "enabled": enabled,
        "preset": preset,
        "max_daily_count": max_daily_count,
        "min_interval_minutes": min_interval_minutes,
        "max_daily_cny": max_daily_cny,
        "model": model,
        "acknowledged_billing": bool(stored.get("acknowledged_billing", False)),
    }


def save_replenish_config(
    path: Path,
    updates: Mapping[str, object],
    env_name: str = "ARK_API_KEY",
) -> dict[str, object]:
    raw = _load(path)
    current = effective_replenish_config(path, env_name=env_name)
    key, _ = effective_key(path, env_name, SEEDREAM_PROVIDER)

    preset = str(updates.get("preset", current["preset"]) or current["preset"]).strip().lower()
    if preset not in (*REPLENISH_PRESETS, "custom"):
        raise ValueError("不支持的补图频率档位。")

    if preset in REPLENISH_PRESETS and "preset" in updates:
        preset_defaults = REPLENISH_PRESETS[preset]
        max_daily_count = _clamp_int(
            updates.get("max_daily_count", preset_defaults["max_daily_count"]),
            1, 50, int(preset_defaults["max_daily_count"]),
        )
        min_interval_minutes = _clamp_int(
            updates.get("min_interval_minutes", preset_defaults["min_interval_minutes"]),
            5, 1440, int(preset_defaults["min_interval_minutes"]),
        )
        max_daily_cny = _clamp_float(
            updates.get("max_daily_cny", preset_defaults["max_daily_cny"]),
            0.1, 100.0, float(preset_defaults["max_daily_cny"]),
        )
    else:
        max_daily_count = _clamp_int(updates.get("max_daily_count", current["max_daily_count"]), 1, 50, int(current["max_daily_count"]))
        min_interval_minutes = _clamp_int(updates.get("min_interval_minutes", current["min_interval_minutes"]), 5, 1440, int(current["min_interval_minutes"]))
        max_daily_cny = _clamp_float(updates.get("max_daily_cny", current["max_daily_cny"]), 0.1, 100.0, float(current["max_daily_cny"]))

    model = str(updates.get("model", current["model"]) or current["model"]).strip()
    if model not in ALLOWED_REPLENISH_MODELS:
        raise ValueError("不支持的异步补图模型。")

    want_enabled = bool(updates.get("enabled", current["enabled"]))
    if want_enabled and not key:
        raise ValueError("请先配置有效的火山方舟 API Key，再开启异步自动补图。")

    acknowledged = want_enabled and updates.get("acknowledged_billing", current["enabled"] and current["acknowledged_billing"]) is True
    if want_enabled and not acknowledged:
        raise ValueError("开启自动补图前请明确确认计费。")

    new_cfg = {
        "enabled": want_enabled,
        "preset": preset,
        "max_daily_count": max_daily_count,
        "min_interval_minutes": min_interval_minutes,
        "max_daily_cny": max_daily_cny,
        "model": model,
        "acknowledged_billing": acknowledged,
    }
    raw[REPLENISH_FIELD] = new_cfg
    _write_atomic(path, raw)
    return new_cfg


def normalize_character_id(raw: str) -> str:
    cleaned = re.sub(r"[^a-z0-9_\-]+", "_", str(raw or "").strip().lower()).strip("_-")
    if not cleaned or not cleaned[0].isalnum():
        raise ValueError("角色 ID 仅支持小写字母、数字、下划线或连字符，且须以字母或数字开头。")
    return cleaned[:64]


def effective_characters_state(
    path: Path,
    *,
    default_character_id: str = DEFAULT_CHARACTER_ID,
) -> dict[str, Any]:
    raw = _load(path)
    default_cid = str(default_character_id or DEFAULT_CHARACTER_ID).strip() or DEFAULT_CHARACTER_ID
    stored_chars = raw.get(CHARACTERS_FIELD)
    profiles: dict[str, dict[str, str]] = {}
    if isinstance(stored_chars, dict):
        for raw_cid, entry in stored_chars.items():
            if not isinstance(entry, dict):
                continue
            try:
                cid = normalize_character_id(str(entry.get("id") or raw_cid))
            except ValueError:
                continue
            profiles[cid] = {
                "id": cid,
                "name": str(entry.get("name") or cid).strip() or cid,
                "style_anchor": str(entry.get("style_anchor") or "").strip(),
                "reference_image": str(entry.get("reference_image") or "").strip(),
            }
    if default_cid not in profiles:
        profiles[default_cid] = {
            "id": default_cid,
            "name": DEFAULT_CHARACTER_NAME if default_cid == DEFAULT_CHARACTER_ID else default_cid,
            "style_anchor": "",
            "reference_image": "",
        }
    active_raw = str(raw.get(ACTIVE_CHARACTER_FIELD) or "").strip()
    try:
        active_cid = normalize_character_id(active_raw) if active_raw else default_cid
    except ValueError:
        active_cid = default_cid
    if active_cid not in profiles:
        profiles[active_cid] = {
            "id": active_cid,
            "name": active_cid,
            "style_anchor": "",
            "reference_image": "",
        }
    return {
        "active_character_id": active_cid,
        "characters": profiles,
    }


def upsert_character_profile(
    path: Path,
    character_id: str,
    *,
    name: str = "",
    style_anchor: str | None = None,
    reference_image: str | None = None,
    set_active: bool = False,
    default_character_id: str = DEFAULT_CHARACTER_ID,
) -> dict[str, Any]:
    cid = normalize_character_id(character_id)
    raw = _load(path)
    state = effective_characters_state(path, default_character_id=default_character_id)
    profiles = dict(state["characters"])
    existing = dict(profiles.get(cid) or {"id": cid, "name": cid, "style_anchor": "", "reference_image": ""})
    if name.strip():
        existing["name"] = name.strip()
    if style_anchor is not None:
        existing["style_anchor"] = str(style_anchor).strip()
    if reference_image is not None:
        existing["reference_image"] = str(reference_image).strip()
    profiles[cid] = existing
    raw[CHARACTERS_FIELD] = profiles
    if set_active:
        raw[ACTIVE_CHARACTER_FIELD] = cid
    elif ACTIVE_CHARACTER_FIELD not in raw:
        raw[ACTIVE_CHARACTER_FIELD] = state["active_character_id"]
    _write_atomic(path, raw)
    return effective_characters_state(path, default_character_id=default_character_id)


def save_active_character_id(
    path: Path,
    character_id: str,
    *,
    name: str = "",
    default_character_id: str = DEFAULT_CHARACTER_ID,
) -> dict[str, Any]:
    return upsert_character_profile(
        path,
        character_id,
        name=name,
        set_active=True,
        default_character_id=default_character_id,
    )
