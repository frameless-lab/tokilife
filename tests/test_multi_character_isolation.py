"""Regression tests for V1.0 multi-character hard isolation (active_character_id) and Studio/Core sync."""
from __future__ import annotations

from datetime import datetime
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch
from zoneinfo import ZoneInfo

from fastapi.testclient import TestClient
from PIL import Image

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from core import LifeConfig, LifeEngine  # noqa: E402
from service.app import create_app as create_core_app  # noqa: E402
from service.config import ServiceConfig  # noqa: E402
from service.replenish import AsyncReplenishManager  # noqa: E402
from tools.scan_assets import scan_assets_directory  # noqa: E402
from tools.studio_webui.app import create_app as create_studio_app  # noqa: E402
from tools.studio_webui.settings import (  # noqa: E402
    save_key,
    save_library_paths,
    save_replenish_config,
    upsert_character_profile,
)

TZ = ZoneInfo("Asia/Shanghai")


def _write_png(path: Path, size: tuple[int, int] = (64, 64), color: tuple[int, int, int] = (120, 175, 225)) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    Image.new("RGB", size, color).save(path)
    return path


class TestMultiCharacterIsolation(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def test_1_zero_cross_character_fallback_and_legacy_default_compat(self) -> None:
        assets = self.root / "assets"
        _write_png(assets / "home" / "day" / "coat" / "sofa_day.png")
        _write_png(assets / "home" / "evening" / "coat" / "balcony_eve.png")
        _write_png(assets / "home" / "day" / "oc_dress" / "desk_oc.png")
        # Legacy dafeyu items intentionally omit character_id; oc_luna only has 1 daytime desk photo.
        (assets / "manifest.json").write_text(
            json.dumps(
                {
                    "version": "1.0",
                    "items": [
                        {
                            "id": "legacy_sofa",
                            "rel_path": "home/day/coat/sofa_day.png",
                            "media_type": "image",
                            "room": "home",
                            "time_slot": "day",
                            "outfit": "coat",
                            "scene_tag": "sofa",
                            "activity": "大肥鱼沙发休息",
                        },
                        {
                            "id": "legacy_balcony",
                            "rel_path": "home/evening/coat/balcony_eve.png",
                            "media_type": "image",
                            "room": "home",
                            "time_slot": "evening",
                            "outfit": "coat",
                            "scene_tag": "balcony",
                            "activity": "大肥鱼阳台看晚霞",
                        },
                        {
                            "id": "oc_desk",
                            "character_id": "oc_luna",
                            "rel_path": "home/day/oc_dress/desk_oc.png",
                            "media_type": "image",
                            "room": "home",
                            "time_slot": "day",
                            "outfit": "oc_dress",
                            "scene_tag": "desk",
                            "activity": "新角色书桌画画",
                        },
                    ],
                },
                ensure_ascii=False,
            ),
            encoding="utf-8",
        )

        # Default character (dafeyu) hits legacy items seamlessly and never sees oc_luna items.
        eng_default = LifeEngine(
            LifeConfig(assets_dir=assets, state_dir=self.root / "state", character_id="dafeyu", default_character_id="dafeyu")
        )
        r_def = eng_default.evaluate(user_text="看看你", record_send=True, now_dt=datetime(2026, 12, 13, 14, 0, tzinfo=TZ))
        self.assertTrue(r_def["should_send_image"])
        self.assertEqual(r_def["item_id"], "legacy_sofa")

        # New character oc_luna: requesting evening balcony (missing for oc_luna, exists for dafeyu)
        # MUST NOT fall back to dafeyu's legacy_balcony!
        eng_oc = LifeEngine(
            LifeConfig(assets_dir=assets, state_dir=self.root / "state", character_id="oc_luna", default_character_id="dafeyu")
        )
        r_oc_missing = eng_oc.evaluate(
            mode="scene", scene_hint="balcony", user_text="看看阳台",
            record_send=True, now_dt=datetime(2026, 12, 13, 18, 30, tzinfo=TZ),
        )
        self.assertFalse(r_oc_missing["should_send_image"])
        self.assertEqual(r_oc_missing["reason"], "scene_unavailable")
        self.assertNotEqual(r_oc_missing["item_id"], "legacy_balcony")

        # Empty brand-new character has 0 items -> never falls back to dafeyu.
        eng_empty = LifeEngine(
            LifeConfig(assets_dir=assets, state_dir=self.root / "state", character_id="empty_oc", default_character_id="dafeyu")
        )
        r_empty = eng_empty.evaluate(user_text="发张自拍", record_send=True, now_dt=datetime(2026, 12, 13, 14, 0, tzinfo=TZ))
        self.assertFalse(r_empty["should_send_image"])
        self.assertEqual(r_empty["item_id"], "")

    def test_2_character_state_locks_and_try_on_quotas_are_isolated(self) -> None:
        assets = self.root / "assets"
        _write_png(assets / "home" / "day" / "coat" / "sofa.png")
        _write_png(assets / "try_on" / "coat.png")
        _write_png(assets / "home" / "day" / "oc_dress" / "desk.png")
        _write_png(assets / "try_on" / "oc_dress.png")
        (assets / "manifest.json").write_text(
            json.dumps(
                {
                    "version": "1.0",
                    "items": [
                        {"id": "d_sofa", "rel_path": "home/day/coat/sofa.png", "media_type": "image", "room": "home", "time_slot": "day", "outfit": "coat", "scene_tag": "sofa", "activity": "沙发"},
                        {"id": "d_try", "rel_path": "try_on/coat.png", "media_type": "image", "room": "home", "time_slot": "day", "outfit": "coat", "scene_tag": "mirror", "mode": "try_on", "activity": "试穿风衣"},
                        {"id": "o_desk", "character_id": "oc_star", "rel_path": "home/day/oc_dress/desk.png", "media_type": "image", "room": "home", "time_slot": "day", "outfit": "oc_dress", "scene_tag": "desk", "activity": "书桌"},
                        {"id": "o_try", "character_id": "oc_star", "rel_path": "try_on/oc_dress.png", "media_type": "image", "room": "home", "time_slot": "day", "outfit": "oc_dress", "scene_tag": "mirror", "mode": "try_on", "activity": "试穿星裙"},
                    ],
                },
                ensure_ascii=False,
            ),
            encoding="utf-8",
        )
        now = datetime(2026, 12, 13, 14, 0, tzinfo=TZ)
        state_dir = self.root / "shared_state"
        eng_a = LifeEngine(LifeConfig(assets_dir=assets, state_dir=state_dir, character_id="dafeyu", try_on_limit=1))
        eng_b = LifeEngine(LifeConfig(assets_dir=assets, state_dir=state_dir, character_id="oc_star", try_on_limit=1))

        # Exhaust try_on limit and lock outfit on dafeyu
        r_a_try = eng_a.evaluate(mode="try_on", user_text="试穿一下", record_send=True, now_dt=now)
        self.assertTrue(r_a_try["should_send_image"])
        r_a_limit = eng_a.evaluate(mode="try_on", user_text="再试穿一下", record_send=True, now_dt=now)
        self.assertEqual(r_a_limit["reason"], "limit_reached")

        # Switching to oc_star must have clean try_on quota and its own daily_outfit
        r_b_try = eng_b.evaluate(mode="try_on", user_text="试穿一下", record_send=True, now_dt=now)
        self.assertTrue(r_b_try["should_send_image"])
        self.assertEqual(r_b_try["item_id"], "o_try")

    def test_3_studio_publish_new_character_switch_and_rescan_preserves_character_id(self) -> None:
        work_dir = self.root / "work"
        target_dir = self.root / "target_assets"
        target_dir.mkdir(parents=True, exist_ok=True)
        (target_dir / "manifest.json").write_text(json.dumps({"version": "1.0", "items": []}), encoding="utf-8")
        src1 = _write_png(work_dir / "oc_shot_1.png")
        src2 = _write_png(work_dir / "oc_shot_2.png")
        settings_path = self.root / ".studio_settings.json"

        app = create_studio_app(default_work_dir=work_dir, settings_path=settings_path)
        with TestClient(app) as client:
            client.post("/api/studio/library/config", json={"target_assets_dir": str(target_dir)})

            # Option A: publish to new character WITHOUT switching active_character_id
            r1 = client.post(
                "/api/studio/gallery/publish",
                json={
                    "source_path": str(src1),
                    "library_target": "life",
                    "character_id": "oc_mint",
                    "character_name": "薄荷",
                    "activate_character": False,
                    "mode": "daily",
                    "time_slot": "day",
                    "scene_tag": "desk",
                    "outfit": "mint_dress",
                },
            )
            self.assertEqual(r1.status_code, 200)
            b1 = r1.json()
            self.assertEqual(b1["item"]["character_id"], "oc_mint")
            self.assertEqual(b1["active_character_id"], "dafeyu")

            # Option B: publish to new character AND activate immediately
            r2 = client.post(
                "/api/studio/gallery/publish",
                json={
                    "source_path": str(src2),
                    "library_target": "life",
                    "character_id": "oc_mint",
                    "activate_character": True,
                    "mode": "try_on",
                    "outfit": "mint_dress",
                },
            )
            self.assertEqual(r2.status_code, 200)
            self.assertEqual(r2.json()["active_character_id"], "oc_mint")

            # Rescan manifest with scan_assets_directory -> character_id must survive with zero loss!
            rescanned = scan_assets_directory(target_dir, target_dir / "manifest.json")
            cids = {it["rel_path"]: it.get("character_id") for it in rescanned["items"]}
            self.assertEqual(len(cids), 2)
            self.assertTrue(all(v == "oc_mint" for v in cids.values()))

    def test_4_replenish_uses_character_style_anchor_and_core_characters_api(self) -> None:
        assets = self.root / "assets"
        scenes = self.root / "scenes"
        chars = self.root / "chars"
        data_dir = self.root / "data"
        _write_png(assets / "home" / "day" / "coat" / "sofa.png")
        _write_png(scenes / "day" / "kitchen.png")
        _write_png(chars / "dafeyu_fullbody_nobg.png")
        oc_ref = _write_png(self.root / "oc_ref.png", color=(250, 120, 180))
        oc_style = _write_png(self.root / "oc_style_anchor.png", color=(80, 220, 160))
        (assets / "manifest.json").write_text(
            json.dumps(
                {
                    "version": "1.0",
                    "items": [
                        {"id": "d_sofa", "rel_path": "home/day/coat/sofa.png", "media_type": "image", "room": "home", "time_slot": "day", "outfit": "coat", "scene_tag": "sofa", "activity": "大肥鱼沙发"},
                    ],
                },
                ensure_ascii=False,
            ),
            encoding="utf-8",
        )
        cfg_path = self.root / "core_multi.json"
        cfg_path.write_text(
            json.dumps(
                {
                    "data_dir": str(data_dir),
                    "media_signing_key_env": "TEST_MC_SIG",
                    "owners": {"alice": {"token_env": "TEST_MC_TOK", "character_ids": ["dafeyu"]}},
                    "characters": {"dafeyu": {"assets_dir": str(assets), "cooldown_minutes": 0}},
                }
            ),
            encoding="utf-8",
        )
        settings_path = self.root / ".mc_settings.json"
        save_key(settings_path, "test-mc-key-123456")
        save_library_paths(settings_path, {"scenes_dir": str(scenes), "characters_dir": str(chars)})
        save_replenish_config(settings_path, {"enabled": True, "acknowledged_billing": True, "preset": "standard"})
        upsert_character_profile(
            settings_path,
            "oc_nova",
            name="诺娃",
            reference_image=str(oc_ref),
            style_anchor=str(oc_style),
            set_active=True,
        )

        svc_cfg = ServiceConfig.load(cfg_path)
        mgr = AsyncReplenishManager(svc_cfg, settings_path=settings_path)
        try:
            gap = {
                "mode": "daily", "room": "home", "time_slot": "day",
                "outfit": "nova_casual", "scene_tag": "kitchen",
                "existing_count": "0", "reason_kind": "missing_scene",
            }
            plan = mgr._prepare_shot("oc_nova", "alice", gap, {}, {"model": "doubao-seedream-5-5-261028"})
            self.assertIsNotNone(plan)
            assert plan is not None
            self.assertEqual(plan.character_ref, oc_ref.resolve())
            self.assertEqual(plan.style_ref, oc_style.resolve())
            self.assertTrue(plan.task["has_style_anchor"])
            self.assertIn("以图3锁定该角色自有画风", mgr._build_prompt(plan.task))
        finally:
            mgr.shutdown()

        # Verify Core /v1/characters & /v1/characters/active API
        prev_tok = os.environ.get("TEST_MC_TOK")
        prev_sig = os.environ.get("TEST_MC_SIG")
        os.environ["TEST_MC_TOK"] = "tok-mc-123"
        os.environ["TEST_MC_SIG"] = "ef" * 32
        try:
            headers = {"Authorization": "Bearer tok-mc-123"}
            with TestClient(create_core_app(svc_cfg, settings_path=settings_path)) as client:
                r_list = client.get("/v1/characters", headers=headers)
                self.assertEqual(r_list.status_code, 200)
                body = r_list.json()
                self.assertEqual(body["active_character_id"], "oc_nova")
                by_id = {c["id"]: c for c in body["characters"]}
                self.assertEqual(by_id["dafeyu"]["total_assets"], 1)
                self.assertEqual(by_id["oc_nova"]["total_assets"], 0)
                self.assertFalse(by_id["oc_nova"]["ready"])

                # Switch back to dafeyu via POST /v1/characters/active
                r_sw = client.post("/v1/characters/active", headers=headers, json={"character_id": "dafeyu"})
                self.assertEqual(r_sw.status_code, 200)
                self.assertEqual(r_sw.json()["active_character_id"], "dafeyu")
        finally:
            if prev_tok is None:
                os.environ.pop("TEST_MC_TOK", None)
            else:
                os.environ["TEST_MC_TOK"] = prev_tok
            if prev_sig is None:
                os.environ.pop("TEST_MC_SIG", None)
            else:
                os.environ["TEST_MC_SIG"] = prev_sig


if __name__ == "__main__":
    unittest.main(verbosity=2)
