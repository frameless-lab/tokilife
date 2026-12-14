"""Offline unit tests for configurable guest-visit and easter-egg events."""
from __future__ import annotations

import base64
from datetime import datetime
import json
from pathlib import Path
import sys
import tempfile
import unittest
from zoneinfo import ZoneInfo

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from core import LifeConfig, LifeEngine  # noqa: E402
from tools.scan_assets import scan_assets_directory  # noqa: E402

TZ = ZoneInfo("Asia/Shanghai")
PNG_BYTES = base64.b64decode(
    b"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII="
)


def _write_png(path: Path) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(PNG_BYTES)


def _build_event_fixture(assets_dir: Path, *, with_events_cfg: bool = True) -> None:
    # Normal daily assets
    _write_png(assets_dir / "home" / "day" / "casual_denim" / "normal_coffee.png")
    _write_png(assets_dir / "home" / "evening" / "casual_denim" / "normal_sofa.png")
    _write_png(assets_dir / "home" / "late_night" / "home_pajama" / "normal_sleep.png")

    # Event assets (including _events directory convention)
    _write_png(assets_dir / "home" / "day" / "_events" / "guest_visit" / "sofa_chat.png")
    _write_png(assets_dir / "home" / "late_night" / "_events" / "late_night_snack" / "home_pajama" / "noodles.png")

    # Scan via scan_assets_directory and verify incremental preservation of guests/keywords
    manifest_path = assets_dir / "manifest.json"
    payload = scan_assets_directory(assets_dir, manifest_path)
    for item in payload["items"]:
        if item["event_tag"] == "guest_visit":
            item["guests"] = ["friend_a"]
            item["activity"] = "和来串门的 friend_a 一起在客厅沙发聊天"
            item["keywords"] = ["串门"]
        elif item["event_tag"] == "late_night_snack":
            item["activity"] = "深夜台灯下偷偷煮了一碗小夜宵"
    manifest_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")

    # Re-run scan_assets_directory to verify incremental preservation
    scan_assets_directory(assets_dir, manifest_path)

    if with_events_cfg:
        events_cfg = {
            "max_daily_events": 1,
            "events": [
                {
                    "event_tag": "guest_visit",
                    "display_name": "好友串门小聚",
                    "guests": ["friend_a"],
                    "allowed_rooms": ["home"],
                    "allowed_time_slots": ["day", "evening"],
                    "trigger_keywords": ["串门", "friend_a"],
                    "probability": 1.0,
                    "ttl_minutes": 35,
                    "prompt_hint": "friend_a 正在客厅做客聊天。",
                },
                {
                    "event_tag": "late_night_snack",
                    "display_name": "深夜加餐小剧场",
                    "guests": [],
                    "allowed_rooms": ["home"],
                    "allowed_time_slots": ["late_night"],
                    "trigger_keywords": ["夜宵"],
                    "probability": 0.0,
                    "ttl_minutes": 35,
                    "prompt_hint": "深夜台灯下吃夜宵。",
                },
            ],
        }
        (assets_dir / "events.json").write_text(
            json.dumps(events_cfg, ensure_ascii=False, indent=2),
            encoding="utf-8",
        )


class TestEventsEngine(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)
        self.assets_dir = self.root / "assets"
        self.state_dir = self.root / "state"

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def test_pool_isolation_without_events_config(self) -> None:
        """Without events.json, normal mode NEVER picks guest/event assets."""
        _build_event_fixture(self.assets_dir, with_events_cfg=False)
        engine = LifeEngine(LifeConfig(assets_dir=self.assets_dir, state_dir=self.state_dir))
        t_day = datetime(2026, 12, 10, 14, 0, tzinfo=TZ)
        for idx in range(6):
            res = engine.evaluate(
                record_send=True,
                explicit_media_request=True,
                force_new_pose=(idx > 0),
                now_dt=t_day,
            )
            self.assertTrue(res["ok"])
            self.assertIsNone(res["active_event"])
            self.assertNotIn("_events", str(res["raw_media_path"]))

    def test_scan_assets_preserves_guests_and_keywords(self) -> None:
        _build_event_fixture(self.assets_dir, with_events_cfg=True)
        manifest = json.loads((self.assets_dir / "manifest.json").read_text(encoding="utf-8"))
        guest_items = [it for it in manifest["items"] if it["event_tag"] == "guest_visit"]
        self.assertEqual(len(guest_items), 1)
        self.assertEqual(guest_items[0]["guests"], ["friend_a"])
        self.assertEqual(guest_items[0]["keywords"], ["串门"])

    def test_keyword_trigger_and_35min_sticky_context_during_cooldown(self) -> None:
        _build_event_fixture(self.assets_dir, with_events_cfg=True)
        engine = LifeEngine(LifeConfig(assets_dir=self.assets_dir, state_dir=self.state_dir, cooldown_minutes=20))

        t0 = datetime(2026, 12, 10, 15, 0, tzinfo=TZ)
        r0 = engine.evaluate(user_text="今天有人来串门吗", record_send=True, now_dt=t0)
        self.assertTrue(r0["ok"])
        self.assertIsNotNone(r0["active_event"])
        self.assertEqual(r0["active_event"]["event_tag"], "guest_visit")
        self.assertTrue(r0["should_send_image"])
        self.assertIn("friend_a", r0["prompt_context"])

        # 10 minutes later (within 20min cooldown & 35min event TTL): no media, but context persists
        t1 = datetime(2026, 12, 10, 15, 10, tzinfo=TZ)
        r1 = engine.evaluate(user_text="你们聊啥呢", record_send=True, now_dt=t1)
        self.assertTrue(r1["ok"])
        self.assertFalse(r1["should_send_image"])
        self.assertIsNone(r1["media_path"])
        self.assertIsNotNone(r1["active_event"])
        self.assertEqual(r1["active_event"]["event_tag"], "guest_visit")
        self.assertIn("friend_a 正在客厅做客聊天", r1["prompt_context"])

    def test_daily_event_cap_and_probability_trigger(self) -> None:
        _build_event_fixture(self.assets_dir, with_events_cfg=True)
        engine = LifeEngine(LifeConfig(assets_dir=self.assets_dir, state_dir=self.state_dir))

        # probability=1.0 triggers guest_visit once (max_daily_events=1)
        t0 = datetime(2026, 12, 10, 10, 0, tzinfo=TZ)
        r0 = engine.evaluate(record_send=True, explicit_media_request=True, now_dt=t0)
        self.assertIsNotNone(r0["active_event"])

        # 40 minutes later (event TTL expired): daily_event_count == 1 == max_daily_events -> no new random event
        t1 = datetime(2026, 12, 10, 10, 40, tzinfo=TZ)
        r1 = engine.evaluate(record_send=True, explicit_media_request=True, now_dt=t1)
        self.assertTrue(r1["ok"])
        self.assertIsNone(r1["active_event"])
        self.assertNotIn("_events", str(r1["raw_media_path"]))

    def test_late_night_clears_day_event_and_allows_night_egg(self) -> None:
        _build_event_fixture(self.assets_dir, with_events_cfg=True)
        engine = LifeEngine(LifeConfig(assets_dir=self.assets_dir, state_dir=self.state_dir))

        t_eve = datetime(2026, 12, 10, 22, 15, tzinfo=TZ)
        r_eve = engine.evaluate(user_text="friend_a 来串门", record_send=True, now_dt=t_eve)
        self.assertEqual(r_eve["active_event"]["event_tag"], "guest_visit")

        # 22:35 enters late_night: daytime guest_visit lock is cleared automatically
        t_late = datetime(2026, 12, 10, 22, 35, tzinfo=TZ)
        r_late = engine.evaluate(user_text="还没睡吗", record_send=True, now_dt=t_late)
        self.assertEqual(r_late["time_slot"], "late_night")
        self.assertIsNone(r_late["active_event"])
        self.assertEqual(r_late["daily_outfit"], "home_pajama")

        # Explicit late-night easter egg keyword still works in late_night
        t_egg = datetime(2026, 12, 10, 22, 40, tzinfo=TZ)
        r_egg = engine.evaluate(user_text="想吃夜宵了", record_send=True, now_dt=t_egg)
        self.assertIsNotNone(r_egg["active_event"])
        self.assertEqual(r_egg["active_event"]["event_tag"], "late_night_snack")


if __name__ == "__main__":
    unittest.main(verbosity=2)
