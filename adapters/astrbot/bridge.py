"""Thin AstrBot adapter bridging external config/paths to core.LifeEngine."""
from __future__ import annotations

from pathlib import Path
from typing import Any

from core import (
    LifeConfig,
    LifeEngine,
    is_outfit_change_query,
    parse_life_intent,
)


class AstrBotLifeAdapter:
    """Adapter exposing backward-compatible helpers for AstrBot plugins."""

    def __init__(
        self,
        *,
        assets_dir: str | Path,
        state_dir: str | Path,
        cooldown_minutes: int = 20,
        timezone: str = "Asia/Shanghai",
    ) -> None:
        self.config = LifeConfig(
            assets_dir=Path(assets_dir),
            state_dir=Path(state_dir),
            cooldown_minutes=int(cooldown_minutes),
            timezone=str(timezone or "Asia/Shanghai"),
        )
        self.engine = LifeEngine(self.config)

    @staticmethod
    def is_outfit_change(text: str) -> bool:
        return is_outfit_change_query(text)

    @staticmethod
    def parse_intent(text: str) -> dict[str, bool]:
        return parse_life_intent(text)

    def has_trigger_match(self, text: str) -> bool:
        return self.engine.has_trigger_match(text)

    def get_current_outfit_stem(self) -> str:
        return self.engine.get_current_outfit_stem()

    def sync_today_outfit(self, outfit_stem_or_id: str = "") -> str:
        return self.engine.sync_today_outfit(outfit_stem_or_id)

    def check_daily_life_status(
        self,
        *,
        user_text: str = "",
        record_send: bool = True,
        explicit_media_request: bool = False,
        force_new_place: bool = False,
        force_new_pose: bool = False,
        prefer_chibi: bool = False,
        prefer_gif: bool = False,
    ) -> dict[str, Any]:
        """Run core state machine and return unified dict for AstrBot message chain."""
        res = self.engine.evaluate(
            user_text=user_text,
            record_send=record_send,
            explicit_media_request=explicit_media_request,
            force_new_place=force_new_place,
            force_new_pose=force_new_pose,
            prefer_chibi=prefer_chibi,
            prefer_gif=prefer_gif,
        )
        # Keep compatibility keys alongside V1 keys
        res["file_path"] = res.get("media_path") or res.get("raw_media_path") or ""
        res["caption"] = res.get("activity") or ""
        res["today_outfit_id"] = res.get("daily_outfit") or ""
        res["slot"] = res.get("time_slot") or "day"
        res["category"] = res.get("room") or "home"
        return res
