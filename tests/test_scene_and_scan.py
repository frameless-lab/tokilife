"""Offline unit tests for external outfit aliases, scene_tag anti-repetition, and scan_assets preservation."""
from __future__ import annotations

import base64
from datetime import datetime, timedelta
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


class TestSceneAndScan(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)
        self.assets_dir = self.root / "assets"
        self.state_dir = self.root / "state"

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def test_outfit_aliases_external_injection_and_backward_compat(self) -> None:
        _write_png(self.assets_dir / "home" / "day" / "CHAR-001_winter" / "desk_study.png")
        scan_assets_directory(self.assets_dir, self.assets_dir / "manifest.json")

        # 1) Without external aliases: identity mapping works seamlessly
        engine_plain = LifeEngine(LifeConfig(assets_dir=self.assets_dir, state_dir=self.state_dir))
        self.assertEqual(engine_plain.sync_today_outfit("01_winter"), "01_winter")
        self.assertEqual(engine_plain.get_current_outfit_stem(), "01_winter")

        # 2) With external outfit_aliases.json in assets_dir: maps stem <-> ID
        (self.assets_dir / "outfit_aliases.json").write_text(
            json.dumps({"filename_to_id": {"01_winter": "CHAR-001_winter"}}, ensure_ascii=False),
            encoding="utf-8",
        )
        engine_aliased = LifeEngine(LifeConfig(assets_dir=self.assets_dir, state_dir=self.root / "state2"))
        self.assertEqual(engine_aliased.sync_today_outfit("01_winter"), "CHAR-001_winter")
        self.assertEqual(engine_aliased.get_current_outfit_stem(), "01_winter")

    def test_scene_tag_prevents_consecutive_same_scene(self) -> None:
        for fname in ("sofa_chill.png", "desk_work.png", "kitchen_coffee.png"):
            _write_png(self.assets_dir / "home" / "day" / "casual_denim" / fname)
        manifest_path = self.assets_dir / "manifest.json"
        payload = scan_assets_directory(self.assets_dir, manifest_path)

        # Verify heuristic scene_tag assignment
        tags_by_file = {Path(it["rel_path"]).name: it["scene_tag"] for it in payload["items"]}
        self.assertEqual(tags_by_file["sofa_chill.png"], "sofa")
        self.assertEqual(tags_by_file["desk_work.png"], "desk")
        self.assertEqual(tags_by_file["kitchen_coffee.png"], "kitchen")

        engine = LifeEngine(LifeConfig(assets_dir=self.assets_dir, state_dir=self.state_dir, cooldown_minutes=0))
        t0 = datetime(2026, 12, 11, 10, 0, tzinfo=TZ)

        seen_scenes: list[str] = []
        for idx in range(4):
            res = engine.evaluate(
                record_send=True,
                explicit_media_request=True,
                force_new_pose=(idx > 0),
                # Anti-repetition applies between states. A follow-up within one lock stays on scene.
                now_dt=t0 + timedelta(minutes=idx * 36),
            )
            self.assertTrue(res["ok"])
            seen_scenes.append(res["scene_tag"])

        # Consecutive sends must never repeat the same scene_tag; first 3 cover all 3 scenes
        for i in range(1, len(seen_scenes)):
            self.assertNotEqual(seen_scenes[i], seen_scenes[i - 1])
        self.assertEqual(len(set(seen_scenes[:3])), 3)

    def test_scan_assets_preserves_custom_outfit_and_scene_tag_on_events(self) -> None:
        _write_png(self.assets_dir / "home" / "day" / "_events" / "guest_visit" / "visit_01.png")
        manifest_path = self.assets_dir / "manifest.json"
        payload = scan_assets_directory(self.assets_dir, manifest_path)
        self.assertEqual(payload["items"][0]["outfit"], "event_default")

        # Customize outfit and scene_tag manually
        payload["items"][0]["outfit"] = "custom_party_dress"
        payload["items"][0]["scene_tag"] = "window_outdoor"
        manifest_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")

        # Incremental re-scan must preserve both custom outfit and custom scene_tag
        rescan = scan_assets_directory(self.assets_dir, manifest_path)
        self.assertEqual(rescan["items"][0]["outfit"], "custom_party_dress")
        self.assertEqual(rescan["items"][0]["scene_tag"], "window_outdoor")


if __name__ == "__main__":
    unittest.main(verbosity=2)
