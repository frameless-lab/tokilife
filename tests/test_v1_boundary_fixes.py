"""Regression tests for the 5 cross-module V1 boundary & taxonomy fixes."""
from __future__ import annotations

import base64
from datetime import datetime
import json
import os
from pathlib import Path
import re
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

from core import (  # noqa: E402
    CANONICAL_SCENE_TAGS,
    LifeConfig,
    LifeEngine,
    normalize_scene_tag,
    scene_fallback_chain,
    wardrobe,
)
from core.asset_picker import load_manifest  # noqa: E402
from service.app import create_app as create_core_app  # noqa: E402
from service.config import ServiceConfig  # noqa: E402
from service.replenish import AsyncReplenishManager  # noqa: E402
from tools.scan_assets import scan_assets_directory  # noqa: E402
from tools.studio_webui.app import create_app as create_studio_app  # noqa: E402
from tools.studio_webui.library import publish_to_assets_library, scan_local_library  # noqa: E402
from tools.studio_webui.settings import (  # noqa: E402
    effective_replenish_config,
    save_key,
    save_library_paths,
    save_replenish_config,
)

TZ = ZoneInfo("Asia/Shanghai")
PNG_BYTES = base64.b64decode(
    b"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII="
)


def _write_png(path: Path, size: tuple[int, int] = (32, 32)) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    Image.new("RGB", size, (120, 175, 225)).save(path)
    return path


class TestV1BoundaryFixes(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def test_1_wardrobe_occasion_routing_exclusions_and_unknown_garments(self) -> None:
        assets = self.root / "assets"
        _write_png(assets / "home" / "day" / "coat" / "sofa.png")
        _write_png(assets / "try_on" / "coat.png")
        _write_png(assets / "try_on" / "pajama.png")
        _write_png(assets / "try_on" / "casual.png")
        manifest = {
            "version": "1.0",
            "items": [
                {
                    "id": "d1",
                    "rel_path": "home/day/coat/sofa.png",
                    "media_type": "image",
                    "room": "home",
                    "time_slot": "day",
                    "outfit": "coat",
                    "outfit_name": "卡其风衣",
                    "scene_tag": "sofa",
                    "activity": "沙发休息",
                    "occasion": "outing",
                },
                {
                    "id": "t_coat",
                    "rel_path": "try_on/coat.png",
                    "media_type": "image",
                    "room": "home",
                    "time_slot": "day",
                    "outfit": "coat",
                    "outfit_name": "卡其风衣",
                    "scene_tag": "mirror",
                    "mode": "try_on",
                    "activity": "试穿风衣",
                    "occasion": "outing",
                },
                {
                    "id": "t_pajama",
                    "rel_path": "try_on/pajama.png",
                    "media_type": "image",
                    "room": "home",
                    "time_slot": "day",
                    "outfit": "pajama",
                    "outfit_name": "软糯睡衣",
                    "scene_tag": "mirror",
                    "mode": "try_on",
                    "activity": "试穿睡衣",
                    "occasion": "lounge",
                },
                {
                    "id": "t_casual",
                    "rel_path": "try_on/casual.png",
                    "media_type": "image",
                    "room": "home",
                    "time_slot": "day",
                    "outfit": "casual",
                    "outfit_name": "针织日常",
                    "scene_tag": "mirror",
                    "mode": "try_on",
                    "activity": "试穿日常装",
                    "occasion": "casual",
                },
            ],
        }
        (assets / "manifest.json").write_text(json.dumps(manifest, ensure_ascii=False), encoding="utf-8")
        engine = LifeEngine(LifeConfig(assets_dir=assets, state_dir=self.root / "state"))
        now = datetime(2026, 12, 13, 14, 0, tzinfo=TZ)

        # Positive & negative preference split
        inc, exc = wardrobe.resolve_occasion_preferences(None, "试穿一件不要睡衣的")
        self.assertIn("lounge", exc)
        self.assertNotIn("lounge", inc)

        # Priority 3: occasion positive & exclusion queries succeed
        for query, expected_pool in (
            ("试穿一件出门的衣服", {"coat"}),
            ("试穿一套约会装", {"coat"}),
            ("试穿一件不要睡衣的", {"coat", "casual"}),
            ("别穿居家服，换一件看看", {"coat", "casual"}),
            ("试穿一下睡衣", {"pajama"}),
        ):
            res = engine.evaluate(user_text=query, record_send=True, defer_send=True, now_dt=now)
            self.assertEqual(res["mode"], "try_on", query)
            self.assertEqual(res["reason"], "preview", query)
            self.assertIn(res["outfit_id"], expected_pool, query)

        # Priority 2: explicit unknown garment nouns honestly return outfit_unavailable
        for unknown_query in ("试穿旗袍", "试穿一件宇航服", "试穿出门穿的旗袍"):
            res = engine.evaluate(user_text=unknown_query, record_send=True, defer_send=True, now_dt=now)
            self.assertEqual(res["mode"], "try_on", unknown_query)
            self.assertEqual(res["reason"], "outfit_unavailable", unknown_query)

        # Priority 4: open request picks from pool
        res_open = engine.evaluate(user_text="随便换一件看看", record_send=True, defer_send=True, now_dt=now)
        self.assertEqual(res_open["reason"], "preview")

    def test_2_studio_publish_try_on_roundtrip_scan_preserves_all_metadata(self) -> None:
        assets = self.root / "assets"
        _write_png(assets / "home" / "day" / "coat" / "sofa_day.png")
        initial = {
            "version": "1.0",
            "items": [
                {
                    "id": "daily_01",
                    "rel_path": "home/day/coat/sofa_day.png",
                    "media_type": "image",
                    "room": "home",
                    "time_slot": "day",
                    "outfit": "coat",
                    "outfit_name": "卡其风衣",
                    "scene_tag": "sofa",
                    "activity": "沙发休息",
                    "occasion": "outing",
                    "owner_id": "owner_alice",
                    "source": "studio",
                    "custom_biz_flag": "keep_me",
                }
            ],
        }
        manifest_path = assets / "manifest.json"
        manifest_path.write_text(json.dumps(initial, ensure_ascii=False, indent=2), encoding="utf-8")

        src = _write_png(self.root / "gen_dress.png")
        pub = publish_to_assets_library(
            source_path=src,
            target_assets_dir=assets,
            mode="try_on",
            outfit="spring_dress",
            outfit_name="春日连衣裙",
        )
        self.assertTrue(pub["ok"])

        rescanned = scan_assets_directory(assets, manifest_path)
        by_rel = {item["rel_path"]: item for item in rescanned["items"]}
        self.assertIn("try_on/spring_dress.png", by_rel)
        self.assertEqual(by_rel["try_on/spring_dress.png"]["mode"], "try_on")
        self.assertEqual(by_rel["try_on/spring_dress.png"]["outfit_name"], "春日连衣裙")
        self.assertEqual(by_rel["try_on/spring_dress.png"]["source"], "studio")

        daily_after = by_rel["home/day/coat/sofa_day.png"]
        self.assertEqual(daily_after["occasion"], "outing")
        self.assertEqual(daily_after["owner_id"], "owner_alice")
        self.assertEqual(daily_after["source"], "studio")
        self.assertEqual(daily_after["custom_biz_flag"], "keep_me")

    def test_3_try_on_evening_and_late_night_plate_fallback_and_lighting_prompt(self) -> None:
        scenes = self.root / "scenes"
        chars = self.root / "chars"
        _write_png(scenes / "try_on" / "mirror_empty.png")
        _write_png(chars / "char_nobg.png")

        lib = scan_local_library({"scenes_dir": str(scenes), "characters_dir": str(chars)})
        self.assertEqual(len(lib["scenes"]), 1)
        self.assertEqual(lib["scenes"][0]["category"], "try_on")
        self.assertEqual(lib["scenes"][0]["time_slot"], "any")

        cfg_path = self.root / "core.json"
        assets_dir = self.root / "assets"
        data_dir = self.root / "data"
        assets_dir.mkdir(parents=True, exist_ok=True)
        cfg_path.write_text(
            json.dumps(
                {
                    "data_dir": str(data_dir),
                    "media_signing_key_env": "FEIYU_TEST_SIGNING_KEY",
                    "owners": {"alice": {"token_env": "FEIYU_TEST_TOKEN", "character_ids": ["demo"]}},
                    "characters": {"demo": {"assets_dir": str(assets_dir)}},
                }
            ),
            encoding="utf-8",
        )
        svc_cfg = ServiceConfig.load(cfg_path)
        settings_path = self.root / ".local_settings.json"
        save_library_paths(settings_path, {"scenes_dir": str(scenes), "characters_dir": str(chars)})
        mgr = AsyncReplenishManager(svc_cfg, settings_path=settings_path)
        try:
            for slot, expected_hint in (("evening", "傍晚"), ("late_night", "深夜")):
                gap = {
                    "mode": "try_on",
                    "room": "home",
                    "time_slot": slot,
                    "outfit": "coat",
                    "scene_tag": "mirror",
                    "existing_count": "0",
                }
                plan = mgr._prepare_shot(
                    "demo", "alice", gap, {}, {"model": effective_replenish_config(settings_path)["model"]}
                )
                self.assertIsNotNone(plan, f"expected fallback mirror plate for {slot}")
                assert plan is not None
                self.assertTrue(plan.task["scene_plate_fallback"])
                prompt = mgr._build_prompt(plan.task)
                self.assertIn(expected_hint, prompt)
                self.assertIn("避免白天强光穿帮", prompt)
            self.assertEqual(mgr.status_snapshot()["missing_plates"], [])
        finally:
            mgr.shutdown()

    def test_4_shared_trigger_cases_align_with_python_wardrobe_detect(self) -> None:
        fixture_path = REPO_ROOT / "tests" / "fixtures" / "trigger_cases.json"
        cases = json.loads(fixture_path.read_text(encoding="utf-8"))
        for phrase in cases["wardrobe_try_on_trigger"]:
            self.assertEqual(wardrobe.detect(phrase), "try_on", f"expected try_on for: {phrase}")
        for phrase in cases["wardrobe_not_try_on"]:
            self.assertNotEqual(wardrobe.detect(phrase), "try_on", f"unexpected try_on for: {phrase}")

    def test_5_scene_taxonomy_single_source_of_truth_across_modules(self) -> None:
        for canonical in ("balcony", "kitchen", "sofa", "bed", "desk", "mirror", "gaming", "chores", "default"):
            self.assertIn(canonical, CANONICAL_SCENE_TAGS)
        self.assertEqual(normalize_scene_tag("window_outdoor"), "balcony")
        self.assertEqual(normalize_scene_tag("阳台"), "balcony")
        self.assertEqual(normalize_scene_tag("dining"), "kitchen")
        self.assertEqual(normalize_scene_tag("餐桌"), "kitchen")
        self.assertEqual(normalize_scene_tag("living_room"), "sofa")
        self.assertEqual(normalize_scene_tag("bedroom"), "bed")
        self.assertEqual(normalize_scene_tag("study"), "desk")
        self.assertEqual(normalize_scene_tag("try_on"), "mirror")
        self.assertEqual(normalize_scene_tag("game"), "gaming")
        self.assertEqual(normalize_scene_tag("cleaning"), "chores")
        self.assertEqual(scene_fallback_chain("window_outdoor"), ("balcony", "sofa", "default"))
        self.assertEqual(scene_fallback_chain("gaming"), ("gaming", "desk", "sofa", "default"))

        # Legacy manifest with window_outdoor normalizes to balcony and matches both hints
        assets = self.root / "assets"
        _write_png(assets / "home" / "evening" / "coat" / "balcony_evening.png")
        (assets / "manifest.json").write_text(
            json.dumps(
                {
                    "version": "1.0",
                    "items": [
                        {
                            "id": "balc_01",
                            "rel_path": "home/evening/coat/balcony_evening.png",
                            "media_type": "image",
                            "room": "home",
                            "time_slot": "evening",
                            "outfit": "coat",
                            "scene_tag": "window_outdoor",
                            "activity": "在阳台吹晚风",
                        }
                    ],
                },
                ensure_ascii=False,
            ),
            encoding="utf-8",
        )
        loaded = load_manifest(assets)
        self.assertEqual(loaded[0]["scene_tag"], "balcony")

        engine = LifeEngine(LifeConfig(assets_dir=assets, state_dir=self.root / "state"))
        now_eve = datetime(2026, 12, 13, 18, 0, tzinfo=TZ)
        res_balcony = engine.evaluate(mode="scene", scene_hint="balcony", record_send=True, defer_send=True, now_dt=now_eve)
        self.assertTrue(res_balcony["should_send_image"])
        self.assertEqual(res_balcony["scene_tag"], "balcony")
        res_legacy = engine.evaluate(mode="scene", scene_hint="window_outdoor", record_send=True, defer_send=True, now_dt=now_eve)
        self.assertTrue(res_legacy["should_send_image"])
        self.assertEqual(res_legacy["scene_tag"], "balcony")

        # Studio library scan agrees on balcony
        scenes = self.root / "scenes"
        _write_png(scenes / "evening" / "balcony_evening.png")
        scanned = scan_local_library({"scenes_dir": str(scenes)})["scenes"]
        self.assertEqual(scanned[0]["scene_tag"], "balcony")

    def test_6_opaque_media_url_persists_across_restart_and_blocks_released(self) -> None:
        assets = self.root / "assets"
        data_dir = self.root / "data"
        _write_png(assets / "home" / "day" / "coat" / "sofa_day.png")
        _write_png(assets / "home" / "day" / "coat" / "desk_day.png")
        (assets / "manifest.json").write_text(
            json.dumps(
                {
                    "version": "1.0",
                    "items": [
                        {
                            "id": f"sofa_{slot}",
                            "rel_path": "home/day/coat/sofa_day.png",
                            "media_type": "image",
                            "room": "home",
                            "time_slot": slot,
                            "outfit": "home_pajama" if slot == "late_night" else "coat",
                            "scene_tag": "sofa",
                            "activity": "沙发休息",
                        }
                        for slot in ("day", "evening", "late_night")
                    ] + [
                        {
                            "id": f"desk_{slot}",
                            "rel_path": "home/day/coat/desk_day.png",
                            "media_type": "image",
                            "room": "home",
                            "time_slot": slot,
                            "outfit": "home_pajama" if slot == "late_night" else "coat",
                            "scene_tag": "desk",
                            "activity": "书桌看书",
                        }
                        for slot in ("day", "evening", "late_night")
                    ],
                },
                ensure_ascii=False,
            ),
            encoding="utf-8",
        )
        cfg_path = self.root / "core_opaque.json"
        cfg_path.write_text(
            json.dumps(
                {
                    "data_dir": str(data_dir),
                    "media_signing_key_env": "FEIYU_TEST_OPAQUE_SIGNING_KEY",
                    "owners": {
                        "alice": {
                            "token_env": "FEIYU_TEST_OPAQUE_TOKEN",
                            "character_ids": ["demo"],
                            "trusted_local_paths": True,
                        }
                    },
                    "characters": {"demo": {"assets_dir": str(assets), "cooldown_minutes": 0}},
                }
            ),
            encoding="utf-8",
        )
        prev_tok = os.environ.get("FEIYU_TEST_OPAQUE_TOKEN")
        prev_sig = os.environ.get("FEIYU_TEST_OPAQUE_SIGNING_KEY")
        os.environ["FEIYU_TEST_OPAQUE_TOKEN"] = "tok-opaque-test"
        os.environ["FEIYU_TEST_OPAQUE_SIGNING_KEY"] = "ab" * 32
        try:
            svc_cfg = ServiceConfig.load(cfg_path)
            headers = {"Authorization": "Bearer tok-opaque-test"}
            with TestClient(create_core_app(svc_cfg)) as client:
                r_eval = client.post(
                    "/v1/life/evaluate",
                    headers=headers,
                    json={
                        "character_id": "demo",
                        "request_id": "opaque-req-1",
                        "user_text": "发张照片看看",
                        "include_verified_local_path": True,
                    },
                )
                self.assertEqual(r_eval.status_code, 200)
                body = r_eval.json()
                self.assertTrue(body["should_send_image"])
                opaque_url = body["opaque_media_url"]
                self.assertRegex(opaque_url, r"^/v1/media/[0-9a-f]{32}$")
                self.assertNotIn("coat", opaque_url)
                self.assertNotIn("sofa", opaque_url)
                r_conf = client.post(f"/v1/deliveries/{body['delivery_id']}/confirm", headers=headers)
                self.assertEqual(r_conf.status_code, 200)
                r_img = client.get(opaque_url)
                self.assertEqual(r_img.status_code, 200)
                self.assertEqual(r_img.headers["content-type"], "image/png")

                # Reserve a second delivery and release it -> opaque URL must 404.
                r_eval2 = client.post(
                    "/v1/life/evaluate",
                    headers=headers,
                    json={
                        "character_id": "demo",
                        "request_id": "opaque-req-2",
                        "mode": "scene",
                        "scene_hint": "desk" if body.get("scene_tag") == "sofa" else "sofa",
                        "user_text": "看看书桌",
                        "include_verified_local_path": True,
                    },
                )
                self.assertEqual(r_eval2.status_code, 200)
                body2 = r_eval2.json()
                self.assertTrue(body2["should_send_image"])
                opaque_url2 = body2["opaque_media_url"]
                client.post(f"/v1/deliveries/{body2['delivery_id']}/release", headers=headers)
                self.assertEqual(client.get(opaque_url2).status_code, 404)

            # Restart Core app: confirmed opaque URL must remain accessible.
            with TestClient(create_core_app(svc_cfg)) as client2:
                r_after_restart = client2.get(opaque_url)
                self.assertEqual(r_after_restart.status_code, 200)
                self.assertEqual(r_after_restart.headers["content-type"], "image/png")
        finally:
            if prev_tok is None:
                os.environ.pop("FEIYU_TEST_OPAQUE_TOKEN", None)
            else:
                os.environ["FEIYU_TEST_OPAQUE_TOKEN"] = prev_tok
            if prev_sig is None:
                os.environ.pop("FEIYU_TEST_OPAQUE_SIGNING_KEY", None)
            else:
                os.environ["FEIYU_TEST_OPAQUE_SIGNING_KEY"] = prev_sig

    def test_7_repeat_scene_threshold_uses_flash_and_missing_scene_uses_flagship(self) -> None:
        assets = self.root / "assets"
        scenes = self.root / "scenes"
        chars = self.root / "chars"
        data_dir = self.root / "data"
        _write_png(assets / "home" / "day" / "coat" / "sofa_day.png")
        _write_png(scenes / "day" / "sofa.png")
        _write_png(scenes / "day" / "kitchen.png")
        _write_png(chars / "char_nobg.png")
        (assets / "manifest.json").write_text(
            json.dumps(
                {
                    "version": "1.0",
                    "items": [
                        {
                            "id": "sofa_only_one",
                            "rel_path": "home/day/coat/sofa_day.png",
                            "media_type": "image",
                            "room": "home",
                            "time_slot": "day",
                            "outfit": "coat",
                            "scene_tag": "sofa",
                            "activity": "沙发休息",
                        }
                    ],
                },
                ensure_ascii=False,
            ),
            encoding="utf-8",
        )
        cfg_path = self.root / "core_tier.json"
        cfg_path.write_text(
            json.dumps(
                {
                    "data_dir": str(data_dir),
                    "media_signing_key_env": "FEIYU_TEST_TIER_SIGNING_KEY",
                    "owners": {"alice": {"token_env": "FEIYU_TEST_TIER_TOKEN", "character_ids": ["demo"]}},
                    "characters": {"demo": {"assets_dir": str(assets), "cooldown_minutes": 0}},
                }
            ),
            encoding="utf-8",
        )
        settings_path = self.root / ".local_settings.json"
        save_key(settings_path, "test-tier-key-123456")
        save_library_paths(settings_path, {"scenes_dir": str(scenes), "characters_dir": str(chars)})
        save_replenish_config(
            settings_path,
            {"enabled": True, "acknowledged_billing": True, "preset": "custom", "max_daily_count": 5, "min_interval_minutes": 0, "max_daily_cny": 2.0},
        )
        svc_cfg = ServiceConfig.load(cfg_path)
        catalog = {
            "sofa_only_one": {
                "id": "sofa_only_one",
                "abs_path": str((assets / "home" / "day" / "coat" / "sofa_day.png").resolve()),
                "media_type": "image",
                "mode": "daily",
                "room": "home",
                "time_slot": "day",
                "outfit": "coat",
                "scene_tag": "sofa",
            }
        }
        mgr = AsyncReplenishManager(svc_cfg, settings_path=settings_path)
        try:
            with patch.object(AsyncReplenishManager, "_execute_task") as worker:
                # 1st hit on single-image sofa scene -> records hit #1, does NOT schedule Flash yet.
                sofa_res = {
                    "should_send_image": True, "mode": "daily", "room": "home",
                    "time_slot": "day", "daily_outfit": "coat", "scene_tag": "sofa",
                }
                with mgr.plan_gap(character_id="demo", owner_id="alice", result=sofa_res, catalog=catalog) as scheduled1:
                    self.assertFalse(scheduled1)
                worker.assert_not_called()

                # 2nd hit on same single-image sofa scene -> triggers repeat_scene with 5.0 Flash.
                with mgr.plan_gap(character_id="demo", owner_id="alice", result=sofa_res, catalog=catalog) as scheduled2:
                    self.assertTrue(scheduled2)
                self.assertEqual(worker.call_count, 1)
                repeat_task = worker.call_args.args[0]
                self.assertEqual(repeat_task["reason_kind"], "repeat_scene")
                self.assertEqual(repeat_task["reason_label"], "重复场景姐妹图")
                self.assertIn("flash", repeat_task["model"])
                self.assertLess(repeat_task["estimated_cny"], 0.20)

                # Reset interval timestamp before testing missing 0-image kitchen scene with flagship (5.5).
                st_reset = mgr._load_state()
                st_reset["last_triggered_at"] = 0.0
                mgr._save_state(st_reset)
                kitchen_res = {
                    "should_send_image": False, "mode": "scene", "reason": "scene_unavailable",
                    "room": "home", "time_slot": "day", "daily_outfit": "coat", "scene_tag": "",
                }
                with mgr.plan_gap(
                    character_id="demo", owner_id="alice", result=kitchen_res, catalog=catalog,
                    req_mode="scene", scene_hint="kitchen",
                ) as scheduled3:
                    self.assertTrue(scheduled3)
                mgr._executor.shutdown(wait=True)
                self.assertEqual(worker.call_count, 2)
                repeat_task = worker.call_args_list[0].args[0]
                self.assertEqual(repeat_task["reason_kind"], "repeat_scene")
                self.assertEqual(repeat_task["reason_label"], "重复场景姐妹图")
                self.assertIn("flash", repeat_task["model"])
                self.assertLess(repeat_task["estimated_cny"], 0.20)
                missing_task = worker.call_args_list[1].args[0]
                self.assertEqual(missing_task["reason_kind"], "missing_scene")
                self.assertEqual(missing_task["reason_label"], "缺图补拍")
                self.assertIn("5-5", missing_task["model"])
        finally:
            mgr.shutdown()

    def test_8_studio_path_boundaries_and_state_machine_edge_guards(self) -> None:
        # 1 & 2: Studio /api/studio/file & /api/studio/gallery/publish block paths outside allowed roots
        work_dir = self.root / "work"
        target_dir = self.root / "target_assets"
        target_dir.mkdir(parents=True, exist_ok=True)
        outside_img = _write_png(self.root / "outside_secret.png")
        inside_img = _write_png(work_dir / "shot_01.png")
        settings_path = self.root / ".studio_settings.json"
        studio_app = create_studio_app(default_work_dir=work_dir, settings_path=settings_path)
        with TestClient(studio_app) as sc:
            sc.post("/api/studio/library/config", json={"target_assets_dir": str(target_dir)})
            self.assertEqual(sc.get("/api/studio/file", params={"path": str(outside_img)}).status_code, 403)
            self.assertEqual(sc.get("/api/studio/file", params={"path": str(inside_img)}).status_code, 200)
            self.assertEqual(
                sc.post("/api/studio/gallery/publish", json={"source_path": str(outside_img), "mode": "daily"}).status_code,
                403,
            )
            self.assertEqual(
                sc.post("/api/studio/gallery/publish", json={"source_path": str(inside_img), "mode": "daily"}).status_code,
                200,
            )

        # 3, 4 & 5: blank hints, empty resend prompt, and late-night no-pajama mismatch guard
        assets = self.root / "assets_day_only"
        _write_png(assets / "home" / "day" / "coat" / "sofa.png")
        (assets / "manifest.json").write_text(
            json.dumps(
                {
                    "version": "1.0",
                    "items": [
                        {
                            "id": "day_coat_sofa",
                            "rel_path": "home/day/coat/sofa.png",
                            "media_type": "image",
                            "room": "home",
                            "time_slot": "day",
                            "outfit": "coat",
                            "scene_tag": "sofa",
                            "activity": "白天沙发休息",
                        }
                    ],
                },
                ensure_ascii=False,
            ),
            encoding="utf-8",
        )
        eng = LifeEngine(LifeConfig(assets_dir=assets, state_dir=self.root / "edge_state", cooldown_minutes=0))

        # 3: Empty resend must not say "已分享 0 张"
        r_resend = eng.evaluate(
            user_text="重发一下刚才那张",
            record_send=True,
            now_dt=datetime(2026, 12, 13, 14, 0, tzinfo=TZ),
        )
        self.assertFalse(r_resend["should_send_image"])
        self.assertIn("刚才还没有发过照片", r_resend["prompt_context"])
        self.assertNotIn("已分享 0 张", r_resend["prompt_context"])

        # 5: Blank scene_hint / outfit_hint normalized to None instead of failing
        r_ws = eng.evaluate(
            mode="scene",
            scene_hint="   ",
            outfit_hint="   ",
            user_text="看看你",
            record_send=True,
            now_dt=datetime(2026, 12, 13, 14, 5, tzinfo=TZ),
        )
        self.assertTrue(r_ws["should_send_image"])
        self.assertEqual(r_ws["item_id"], "day_coat_sofa")

        # 4: Late night without any lounge photo must NOT send daytime coat photo while claiming home_pajama
        r_late = eng.evaluate(
            user_text="发张自拍看看",
            record_send=True,
            now_dt=datetime(2026, 12, 13, 23, 30, tzinfo=TZ),
        )
        self.assertFalse(r_late["should_send_image"])
        self.assertEqual(r_late["reason"], "scene_unavailable")
        self.assertEqual(r_late["daily_outfit"], "home_pajama")


if __name__ == "__main__":
    unittest.main(verbosity=2)
