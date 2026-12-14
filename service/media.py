"""Read indexed media and write scan results within Feiyu's managed directory."""
from __future__ import annotations

import hashlib
import hmac
import json
import os
from pathlib import Path
import re
import secrets
import shutil
from tempfile import TemporaryDirectory
import threading
from time import time
from typing import BinaryIO
from urllib.parse import quote, urlencode

from PIL import Image

from core.asset_picker import load_manifest
from tools.scan_assets import scan_assets_directory

from .config import ServiceConfig, unlinked_path
from .storage import replace_json


IMAGE_TYPES = {
    ".png": ("PNG", "image/png"),
    ".jpg": ("JPEG", "image/jpeg"),
    ".jpeg": ("JPEG", "image/jpeg"),
    ".webp": ("WEBP", "image/webp"),
    ".gif": ("GIF", "image/gif"),
}


class MediaSigner:
    def __init__(self, config: ServiceConfig) -> None:
        try:
            self._key = bytes.fromhex(os.environ.get(config.media_signing_key_env, ""))
        except ValueError:
            self._key = b""
        if len(self._key) != 32:
            raise ValueError(f"{config.media_signing_key_env}: supply a 32-byte hex signing key")
        self.ttl = config.media_url_ttl_seconds

    def _signature(self, character: str, owner: str, item: str, delivery: str, expires: int) -> str:
        claims = json.dumps(["feiyu-media-v1", character, owner, item, delivery, expires], separators=(",", ":"))
        return hmac.new(self._key, claims.encode(), hashlib.sha256).hexdigest()

    def url(self, character: str, owner: str, item: str, delivery: str) -> str:
        expires = int(time()) + self.ttl
        prefix = f"/v1/characters/{character}/owners/{owner}/media/"
        query = urlencode({
            "delivery_id": delivery,
            "expires": expires,
            "sig": self._signature(character, owner, item, delivery, expires),
        })
        return prefix + quote(item, safe="") + "?" + query

    def valid(self, character: str, owner: str, item: str, delivery: str, expires: int, signature: str) -> bool:
        now = int(time())
        if expires <= now or expires > now + self.ttl or not signature.isascii():
            return False
        return hmac.compare_digest(signature, self._signature(character, owner, item, delivery, expires))


class OpaqueMediaStore:
    """Persist opaque, unguessable media IDs so chat history never exposes local asset paths."""

    _ID_RE = re.compile(r"^[0-9a-f]{32}$")
    _MAX_ENTRIES = 4000

    def __init__(self, config: ServiceConfig) -> None:
        self._path = config.managed_path("opaque_media.json")
        self._lock = threading.Lock()

    def _read_unlocked(self) -> dict[str, dict[str, str]]:
        try:
            raw = json.loads(self._path.read_text(encoding="utf-8"))
            if isinstance(raw, dict) and isinstance(raw.get("items"), dict):
                return {str(k): dict(v) for k, v in raw["items"].items() if isinstance(v, dict)}
        except (OSError, ValueError):
            pass
        return {}

    def issue(self, character_id: str, owner_id: str, item_id: str, delivery_id: str) -> str:
        with self._lock:
            items = self._read_unlocked()
            token = secrets.token_hex(16)
            while token in items:
                token = secrets.token_hex(16)
            items[token] = {
                "character_id": character_id,
                "owner_id": owner_id,
                "item_id": item_id,
                "delivery_id": delivery_id,
            }
            if len(items) > self._MAX_ENTRIES:
                keep_keys = list(items.keys())[-self._MAX_ENTRIES :]
                items = {k: items[k] for k in keep_keys}
            self._path.parent.mkdir(parents=True, exist_ok=True)
            replace_json(self._path, json.dumps({"version": 1, "items": items}, ensure_ascii=False) + "\n")
            return f"/v1/media/{token}"

    def lookup(self, opaque_id: str) -> dict[str, str] | None:
        if not isinstance(opaque_id, str) or not self._ID_RE.fullmatch(opaque_id):
            return None
        with self._lock:
            entry = self._read_unlocked().get(opaque_id)
            return dict(entry) if isinstance(entry, dict) else None


def _resolve_media(root: Path, relative: str) -> Path | None:
    parts = relative.split("/")
    if any(not part or not part.rstrip(" .") or ":" in part or "\x00" in part for part in parts):
        return None
    try:
        path = unlinked_path(root, *parts)
        if path.suffix.lower() in IMAGE_TYPES and path.is_file():
            return path.resolve(strict=True)
    except (OSError, ValueError, RuntimeError):
        return None
    return None


def load_catalog(
    config: ServiceConfig,
    character_id: str,
    *,
    owner_id: str | None = None,
    base_character_id: str | None = None,
) -> dict[str, dict]:
    template_id = base_character_id or (character_id if character_id in config.characters else next(iter(config.characters)))
    character = config.characters[template_id]
    original_manifest = character.manifest_path
    if original_manifest is None:
        managed_manifest = config.managed_path("manifests", f"{template_id}.json")
        original_manifest = managed_manifest if managed_manifest.is_file() else character.assets_dir / "manifest.json"

    sources = [("original", character.assets_dir, original_manifest)]
    try:
        generated = config.managed_path("generated", character_id)
        sources.append(("generated", generated, unlinked_path(generated, "manifest.json")))
    except (OSError, ValueError):
        # A linked or inaccessible generated root must not hide the original library.
        pass

    catalog = {}
    for kind, root, manifest in sources:
        for item in load_manifest(
            root,
            manifest,
            resolve_media=_resolve_media,
            default_character_id=template_id,
            character_id=character_id,
        ):
            item_owner = str(item.get("owner_id") or "").strip()
            if kind == "generated" and item_owner and owner_id is not None and item_owner != owner_id:
                continue
            item_id = item["id"]
            if item_id in catalog and catalog[item_id]["abs_path"] == item["abs_path"]:
                continue
            if item_id in catalog or item_id in (".", ".."):
                fingerprint = hashlib.sha256(f"{kind}/{item['rel_path']}".encode()).hexdigest()
                item_id = f"asset-{fingerprint}"
                while item_id in catalog and catalog[item_id]["abs_path"] != item["abs_path"]:
                    item_id = f"asset-{item_id}"
            if item_id in catalog:
                continue
            item["id"] = item_id
            item["root"] = root
            item["photo_origin"] = ("automatic" if kind == "generated" else
                                    item.get("source") if item.get("source") in ("studio", "dsh-image-gen")
                                    else "album")
            item["media_type"] = "gif" if Path(item["abs_path"]).suffix.lower() == ".gif" else "image"
            catalog[item_id] = item
    return catalog


def open_media(item: dict) -> tuple[BinaryIO, str] | None:
    root, relative = item["root"], item["rel_path"]
    path = _resolve_media(root, relative)
    if path is None or str(path) != item["abs_path"]:
        return None

    stream = None
    try:
        expected = path.stat()
        stream = path.open("rb")
        if not os.path.samestat(expected, os.fstat(stream.fileno())) or _resolve_media(root, relative) != path:
            raise ValueError("Media path changed")
        expected_format, content_type = IMAGE_TYPES[path.suffix.lower()]
        # Let Pillow identify the contents, including for files renamed to a supported suffix.
        with Image.open(stream, formats=[expected_format]) as image:
            image.verify()
        stream.seek(0)
        return stream, content_type
    except (OSError, ValueError, SyntaxError, Image.DecompressionBombError):
        if stream is not None:
            stream.close()
        return None


def scan_character(config: ServiceConfig, character_id: str, *, generated: bool = False) -> int:
    character = config.characters[character_id]
    if generated:
        source = config.managed_path("generated", character_id)
        destination = unlinked_path(source, "manifest.json")
    else:
        source = character.assets_dir
        destination = config.managed_path("manifests", f"{character_id}.json")
    destination.parent.mkdir(parents=True, exist_ok=True)
    previous = destination
    if not generated and not destination.is_file():
        previous = character.manifest_path or (source / "manifest.json")
    existing_by_path = {
        item["rel_path"]: item for item in load_manifest(source, previous, resolve_media=_resolve_media)
    }
    with TemporaryDirectory(dir=destination.parent) as stage:
        draft = Path(stage) / "manifest.json"
        if previous.is_file():
            shutil.copyfile(previous, draft)
        manifest = scan_assets_directory(source, draft)
        safe_items = []
        for item in manifest["items"]:
            relative = item["rel_path"]
            if _resolve_media(source, relative) is None:
                continue
            prior = existing_by_path.pop(relative, None)
            if prior is not None:
                for name in ("id", "character_id", "room", "time_slot", "activity", "outfit", "scene_tag", "tags", "guests", "event_tag", "keywords",
                             "mode", "outfit_type", "outfit_name", "occasion", "owner_id", "aliases"):
                    item[name] = prior[name]
            safe_items.append(item)
        # Preserve registered files outside the scanner's standard directory layout.
        safe_items.extend({key: value for key, value in item.items() if key != "abs_path"} for item in existing_by_path.values())
        manifest["items"] = [it for it in safe_items if it.get("mode") != "try_on"]
        manifest["try_on_items"] = [it for it in safe_items if it.get("mode") == "try_on"]
        replace_json(destination, json.dumps(manifest, ensure_ascii=False, indent=2) + "\n")
    return len(manifest["items"])
