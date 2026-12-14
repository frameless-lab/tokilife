"""Server-owned asset and identity registration."""
from __future__ import annotations

from dataclasses import dataclass
import os
from pathlib import Path
import secrets
import stat
from typing import Annotated
from zoneinfo import ZoneInfo

from pydantic import BaseModel, ConfigDict, Field, StringConstraints


Identifier = Annotated[str, StringConstraints(pattern=r"^[a-z0-9][a-z0-9_-]{0,63}$")]
EnvName = Annotated[str, StringConstraints(pattern=r"^[A-Za-z_][A-Za-z0-9_]*$")]


class CharacterSettings(BaseModel):
    model_config = ConfigDict(extra="forbid")

    assets_dir: Path
    manifest_path: Path | None = None
    timezone: str = "Asia/Shanghai"
    cooldown_minutes: int = Field(default=20, ge=0)
    try_on_minutes: int = Field(default=120, ge=1)
    try_on_limit: int = Field(default=3, ge=1)
    photo_window_minutes: int = Field(default=35, ge=1)
    photo_limit: int = Field(default=2, ge=1)
    onboarding_photo_limit: int = Field(default=0, ge=0)


class OwnerSettings(BaseModel):
    model_config = ConfigDict(extra="forbid")

    token_env: EnvName
    character_ids: set[Identifier] = Field(min_length=1)
    trusted_local_paths: bool = False


class Settings(BaseModel):
    model_config = ConfigDict(extra="forbid")

    data_dir: Path
    media_signing_key_env: EnvName = "FEIYU_CORE_MEDIA_SIGNING_KEY"
    media_url_ttl_seconds: int = Field(default=120, ge=1, le=600)
    characters: dict[Identifier, CharacterSettings] = Field(min_length=1)
    owners: dict[Identifier, OwnerSettings] = Field(min_length=1)


@dataclass(frozen=True)
class ServiceConfig:
    data_dir: Path
    characters: dict[str, CharacterSettings]
    owners: dict[str, OwnerSettings]
    media_signing_key_env: str = "FEIYU_CORE_MEDIA_SIGNING_KEY"
    media_url_ttl_seconds: int = 120

    @classmethod
    def load(cls, path: Path) -> ServiceConfig:
        path = path.resolve(strict=True)
        settings = Settings.model_validate_json(path.read_bytes())
        data_dir = (path.parent / settings.data_dir).resolve()
        characters = {}
        for character_id, settings_entry in settings.characters.items():
            assets_dir = (path.parent / settings_entry.assets_dir).resolve(strict=True)
            if not assets_dir.is_dir() or assets_dir.is_relative_to(data_dir) or data_dir.is_relative_to(assets_dir):
                raise ValueError(f"{character_id}: assets_dir must be a directory disjoint from data_dir")
            ZoneInfo(settings_entry.timezone)
            manifest = settings_entry.manifest_path
            characters[character_id] = settings_entry.model_copy(update={
                "assets_dir": assets_dir,
                "manifest_path": (path.parent / manifest).resolve() if manifest is not None else None,
            })
        for owner_id, owner in settings.owners.items():
            if owner.character_ids - characters.keys():
                raise ValueError(f"{owner_id}: owner grants include unregistered characters")
        return cls(data_dir, characters, settings.owners, settings.media_signing_key_env, settings.media_url_ttl_seconds)

    def managed_path(self, *parts: str) -> Path:
        return unlinked_path(self.data_dir, *parts)


def unlinked_path(root: Path, *parts: str) -> Path:
    """Reject link and junction components below a canonical registered root."""
    current = root
    for part in parts:
        current /= part
        try:
            info = current.lstat()
        except FileNotFoundError:
            continue
        if stat.S_ISLNK(info.st_mode) or getattr(info, "st_file_attributes", 0) & stat.FILE_ATTRIBUTE_REPARSE_POINT:
            raise ValueError("Linked paths are not permitted")
    if not current.resolve().is_relative_to(root):
        raise ValueError("Path is outside its registered root")
    return current


class OwnerAuth:
    def __init__(self, owners: dict[str, OwnerSettings]) -> None:
        self._tokens: dict[bytes, str] = {}
        for owner_id, owner in owners.items():
            token = os.environ.get(owner.token_env, "")
            if not token or not token.isascii() or any(not 33 <= ord(char) <= 126 for char in token):
                raise ValueError(f"{owner.token_env}: supply a nonempty visible ASCII bearer token")
            encoded = token.encode("ascii")
            if encoded in self._tokens:
                raise ValueError("Owner credentials must be distinct")
            self._tokens[encoded] = owner_id

    def lookup(self, token: str) -> str | None:
        supplied = token.encode("utf-8")
        for expected, owner_id in self._tokens.items():
            if secrets.compare_digest(supplied, expected):
                return owner_id
        return None
