from __future__ import annotations

import base64
from datetime import datetime
import io
import json
import os
from pathlib import Path
import secrets
import tempfile
import time
import unittest
from unittest.mock import patch
from zoneinfo import ZoneInfo

from fastapi.testclient import TestClient
from PIL import Image, ImageDraw

from core.state_machine import LifeEngine
from service.app import create_app as create_core_app
from service.config import CharacterSettings, OwnerSettings, ServiceConfig
from service.replenish import AsyncReplenishManager
from tools.studio_webui.app import create_app as create_studio_app
from tools.studio_webui.settings import save_key, save_library_paths, save_replenish_config


def _make_png_bytes(width: int, height: int, seed_color: tuple[int, int, int], pattern: int = 0) -> bytes:
    img = Image.new("RGB", (width, height), seed_color)
    draw = ImageDraw.Draw(img)
    if pattern == 0:
        draw.rectangle([40, 40, width // 2, height // 2], fill=(240, 200, 120))
        draw.ellipse([width // 2, height // 2, width - 30, height - 30], fill=(80, 140, 220))
    else:
        draw.polygon([(20, height - 20), (width // 2, 20), (width - 20, height - 20)], fill=(200, 80, 120))
        draw.rectangle([width // 4, height // 3, width * 3 // 4, height * 2 // 3], fill=(40, 200, 160))
    buf = io.BytesIO()
    img.save(buf, format="PNG")
    return buf.getvalue()


class TestAsyncReplenishEndToEnd(unittest.TestCase):
    def _build_env(self, root: Path) -> tuple[ServiceConfig, Path, dict[str, str]]:
        assets_dir = root / "assets"
        data_dir = root / "data"
        refs_chars = root / "refs" / "chars"
        refs_scenes = root / "refs" / "scenes" / "day"
        refs_outfits = root / "refs" / "outfits"
        for d in (assets_dir / "home" / "day" / "12_home_casual", data_dir, refs_chars, refs_scenes, refs_outfits):
            d.mkdir(parents=True, exist_ok=True)

        # Original library has only 1 daytime sofa image for 12_home_casual -> thin slice gap (< 2)
        orig_img = assets_dir / "home" / "day" / "12_home_casual" / "day_sofa_01.png"
        orig_img.write_bytes(_make_png_bytes(640, 640, (220, 230, 245), pattern=0))
        (assets_dir / "manifest.json").write_text(
            json.dumps({
                "version": "1.0",
                "items": [{
                    "id": "orig_day_sofa_01",
                    "rel_path": "home/day/12_home_casual/day_sofa_01.png",
                    "media_type": "image",
                    "room": "home",
                    "time_slot": "day",
                    "outfit": "12_home_casual",
                    "scene_tag": "sofa",
                    "activity": "在客厅沙发看书",
                    "tags": ["home", "day", "12_home_casual"],
                    "guests": [],
                    "event_tag": "",
                    "keywords": ["沙发"],
                }],
            }, ensure_ascii=False),
            encoding="utf-8",
        )

        # Reference library for consistent generation
        (refs_chars / "char_nobg.png").write_bytes(_make_png_bytes(640, 640, (250, 220, 210), pattern=0))
        (refs_outfits / "12_home_casual.png").write_bytes(_make_png_bytes(640, 640, (210, 240, 220), pattern=0))
        (refs_scenes / "living_sofa.png").write_bytes(_make_png_bytes(640, 640, (235, 225, 200), pattern=0))

        settings_path = root / ".local_settings.json"
        save_library_paths(settings_path, {
            "characters_dir": str(refs_chars),
            "scenes_dir": str(root / "refs" / "scenes"),
            "outfits_dir": str(refs_outfits),
            "target_assets_dir": str(assets_dir),
        })

        env_vars = {
            "TEST_CORE_TOKEN": "tok-test-" + secrets.token_hex(8),
            "TEST_MEDIA_KEY": secrets.token_hex(32),
        }
        cfg = ServiceConfig(
            data_dir=data_dir,
            media_signing_key_env="TEST_MEDIA_KEY",
            characters={
                "demo": CharacterSettings(
                    assets_dir=assets_dir,
                    timezone="Asia/Shanghai",
                    cooldown_minutes=20,
                ),
            },
            owners={
                "local": OwnerSettings(
                    token_env="TEST_CORE_TOKEN",
                    character_ids={"demo"},
                    trusted_local_paths=True,
                ),
            },
        )
        return cfg, settings_path, env_vars

    def test_plugin_import_is_static_local_and_idempotent(self):
        with tempfile.TemporaryDirectory() as tmp:
            work = Path(tmp)
            headers = {"x-tokilife-import": "dsh-image-gen"}
            url = "/api/studio/gallery/plugin"
            png = base64.b64encode(_make_png_bytes(256, 256, (50, 60, 70)))
            with TestClient(create_studio_app(default_work_dir=work)) as client:
                self.assertEqual(client.post(url, content=png).status_code, 403)
                self.assertEqual(client.post(url, headers={**headers, "origin": "https://example.org"},
                                             content=png).status_code, 403)
                self.assertEqual(client.post(url, headers=headers, content=b"AAAA").status_code, 400)
                for _ in range(2):
                    client.post(url, headers=headers, content=png).raise_for_status()
                rows = client.get("/api/studio/gallery").json()["items"]
                self.assertEqual(len(rows), 1)
                self.assertEqual(rows[0]["source_label"], "插件制作")
                self.assertTrue(rows[0]["valid"])

    def test_studio_and_core_replenish_gates_and_background_ingest(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            cfg, settings_path, env_vars = self._build_env(root)
            calls: list[dict] = []
            gen_png = _make_png_bytes(1024, 576, (180, 210, 250), pattern=1)
            gen_b64 = base64.b64encode(gen_png).decode("ascii")

            def fake_http_post(url: str, headers: dict, payload: dict, timeout: float, *args, **kwargs) -> dict:
                calls.append({"url": url, "model": payload.get("model"), "size": payload.get("size")})
                return {"data": [{"b64_json": gen_b64}]}

            # 1. Studio settings gate: cannot enable without API key (isolate env ARK_API_KEY)
            env_with_no_ark = {**env_vars, "ARK_API_KEY": ""}
            daytime = datetime(2026, 12, 13, 14, tzinfo=ZoneInfo("Asia/Shanghai"))
            with patch.dict(os.environ, env_with_no_ark), patch.object(LifeEngine, "_now", return_value=daytime):
                studio_app = create_studio_app(default_work_dir=root / "work", settings_path=settings_path)
                studio_client = TestClient(studio_app)
                r_deny = studio_client.post("/api/studio/replenish", json={"enabled": True})
                self.assertEqual(r_deny.status_code, 400)

                # Save key -> still disabled by default!
                save_key(settings_path, "ark-test-key-9999")
                r_get = studio_client.get("/api/studio/replenish")
                self.assertEqual(r_get.status_code, 200)
                self.assertTrue(r_get.json()["has_api_key"])
                self.assertFalse(r_get.json()["config"]["enabled"])

                # 2. Core with replenish disabled -> zero API calls
                core_app = create_core_app(cfg, settings_path=settings_path, replenish_http_post=fake_http_post)
                headers = {"Authorization": f"Bearer {env_vars['TEST_CORE_TOKEN']}"}
                with TestClient(core_app) as client:
                    r_eval1 = client.post(
                        "/v1/life/evaluate",
                        headers=headers,
                        json={
                            "character_id": "demo",
                            "request_id": "req_disabled_01",
                            "user_text": "看看你在干嘛",
                            "allow_media": True,
                            "mode": "scene",
                            "scene_hint": "sofa",
                            "outfit_hint": "12_home_casual",
                        },
                    )
                    self.assertEqual(r_eval1.status_code, 200)
                    time.sleep(0.15)
                    self.assertEqual(len(calls), 0)

                    # Release delivery so next evaluate is unblocked
                    did1 = r_eval1.json().get("delivery_id")
                    if did1:
                        client.post(f"/v1/deliveries/{did1}/release", headers=headers)

                    # 3. Enable replenish via Core endpoint (same path DSH plugin calls)
                    r_on = client.post(
                        "/v1/replenish/config",
                        headers=headers,
                        json={"enabled": True, "acknowledged_billing": True, "preset": "conservative", "max_daily_count": 2, "min_interval_minutes": 120, "max_daily_cny": 1.0},
                    )
                    self.assertEqual(r_on.status_code, 200)
                    self.assertTrue(r_on.json()["config"]["enabled"])

                    # Trigger gap -> returns immediately without blocking, spawns background generation
                    r_eval2 = client.post(
                        "/v1/life/evaluate",
                        headers=headers,
                        json={
                            "character_id": "demo",
                            "request_id": "req_enabled_02",
                            "user_text": "看看沙发那边",
                            "allow_media": True,
                            "mode": "scene",
                            "scene_hint": "sofa",
                            "outfit_hint": "12_home_casual",
                        },
                    )
                    self.assertEqual(r_eval2.status_code, 200)

                    # Wait briefly for background worker to finish QC + manifest write
                    deadline = time.time() + 5.0
                    passed_task = None
                    while time.time() < deadline:
                        st = client.get("/v1/replenish/status", headers=headers).json()
                        tasks = st.get("recent_tasks") or []
                        if tasks and tasks[-1].get("status") == "passed":
                            passed_task = tasks[-1]
                            break
                        time.sleep(0.05)

                    self.assertGreaterEqual(st["today"]["earliest_at"], st["today"]["last_triggered_at"] + 7200)
                    self.assertIsNotNone(passed_task, "Background replenish task did not pass in time")
                    self.assertEqual(len(calls), 1)
                    gen_manifest = cfg.managed_path("generated", "demo", "manifest.json")
                    self.assertTrue(gen_manifest.is_file())
                    m_data = json.loads(gen_manifest.read_text(encoding="utf-8"))
                    self.assertEqual(len(m_data["items"]), 1)
                    new_item_id = m_data["items"][0]["id"]
                    self.assertTrue((cfg.managed_path("generated", "demo") / m_data["items"][0]["rel_path"]).is_file())
                    self.assertEqual(passed_task["item_id"], new_item_id)

                    # Clearing API key via Core automatically disables replenish
                    r_clr = client.post("/v1/replenish/config", headers=headers, json={"api_key": ""})
                    self.assertEqual(r_clr.status_code, 200)
                    self.assertFalse(r_clr.json()["has_api_key"])
                    self.assertFalse(r_clr.json()["config"]["enabled"])

    def test_explicit_scene_request_uses_actual_replenishment_decision(self) -> None:
        daytime = datetime(2026, 12, 13, 14, tzinfo=ZoneInfo("Asia/Shanghai"))
        for case in ("disabled", "interval", "budget", "burst", "missing_plate", "ready"):
            with self.subTest(case=case), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                cfg, settings, env = self._build_env(root)
                manifest = root / "assets" / "manifest.json"
                data = json.loads(manifest.read_text(encoding="utf-8"))
                photo = manifest.parent / "kitchen.png"
                photo.write_bytes(_make_png_bytes(640, 640, (200, 170, 160)))
                data["items"].append(dict(
                    id="urban_kitchen", rel_path=photo.name, outfit="03_urban_casual",
                    room="home", time_slot="day", scene_tag="kitchen", media_type="image",
                ))
                manifest.write_text(json.dumps(data), encoding="utf-8")
                plate = root / "refs/scenes" / ("evening" if case == "missing_plate" else "day") / "kitchen.png"
                plate.parent.mkdir(exist_ok=True)
                plate.write_bytes(photo.read_bytes())
                headers = {"Authorization": f"Bearer {env['TEST_CORE_TOKEN']}"}
                save_key(settings, secrets.token_hex(16))
                app_env = {**env, "ARK_API_KEY": ""}
                with (patch.dict(os.environ, app_env), patch.object(LifeEngine, "_now", return_value=daytime),
                      patch.object(AsyncReplenishManager, "_execute_task") as worker,
                      TestClient(create_core_app(cfg, settings_path=settings)) as client):
                    def ask(request_id, scene, text):
                        response = client.post("/v1/life/evaluate", headers=headers, json=dict(
                            character_id="demo", request_id=request_id, mode="scene", scene_hint=scene, user_text=text,
                        ))
                        response.raise_for_status()
                        return response.json()

                    first = ask("start", "sofa", "看看你")
                    client.post(f"/v1/deliveries/{first['delivery_id']}/confirm", headers=headers).raise_for_status()
                    save_replenish_config(settings, {"enabled": case != "disabled", "acknowledged_billing": case != "disabled", "preset": "conservative"})
                    previous = time.time() - 3600
                    state = dict(
                        date=datetime.now().astimezone().date().isoformat(), daily_count=1,
                        daily_spent_cny=0.95 if case == "budget" else 0.23,
                        last_triggered_at=previous if case == "interval" else 0,
                        recent_triggered_at=[time.time() - 900, time.time() - 300] if case == "burst" else [],
                    )
                    cfg.managed_path("replenish_state.json").write_text(json.dumps(state), encoding="utf-8")
                    if case != "ready":
                        for label, text in (("casual", "去厨房做点好吃的吧"), ("keep", "穿刚才那套在厨房拍一张")):
                            kept = ask(label, "kitchen", text)
                            self.assertFalse(kept["should_send_image"])
                            self.assertEqual(kept["daily_outfit"], "12_home_casual")
                    result = ask("photo", "kitchen", "拍张你做饭的照片给我看看")
                    self.assertEqual(ask("photo", "kitchen", "拍张你做饭的照片给我看看"), result)
                    status = client.get("/v1/replenish/status", headers=headers).json()
                if case == "ready":
                    self.assertFalse(result["should_send_image"])
                    self.assertEqual(result["daily_outfit"], "12_home_casual")
                    self.assertEqual(status["today"]["count"], 2)
                    worker.assert_called_once()
                    self.assertEqual(worker.call_args.args[3], plate)
                else:
                    # Outfit consistency takes priority: never switch daily_outfit just to fill a missing scene.
                    self.assertFalse(result["should_send_image"])
                    self.assertEqual(result["reason"], "scene_unavailable")
                    self.assertEqual(result["daily_outfit"], "12_home_casual")
                    self.assertIsNone(result["delivery_id"])
                    self.assertEqual(status["today"]["count"], 1)
                    self.assertEqual(status["today"]["spent_cny"], state["daily_spent_cny"])
                    worker.assert_not_called()
                    if case == "missing_plate":
                        self.assertEqual(status["missing_plates"], [
                            {"mode": "daily", "time_slot": "day", "scene_tag": "kitchen"},
                        ])

    def test_failed_chat_commit_does_not_start_or_charge_a_shot(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            cfg, settings, env = self._build_env(Path(tmp))
            # Provide a day/kitchen plate so the 0-image missing scene triggers immediately on commit.
            kitchen_plate = Path(tmp) / "refs" / "scenes" / "day" / "kitchen.png"
            kitchen_plate.write_bytes(_make_png_bytes(640, 640, (200, 170, 160)))
            save_key(settings, secrets.token_hex(16))
            save_replenish_config(settings, {"enabled": True, "acknowledged_billing": True})
            headers = {"Authorization": f"Bearer {env['TEST_CORE_TOKEN']}"}
            daytime = datetime(2026, 12, 13, 14, tzinfo=ZoneInfo("Asia/Shanghai"))
            with (patch.dict(os.environ, env), patch.object(LifeEngine, "_now", return_value=daytime),
                  patch.object(AsyncReplenishManager, "_execute_task") as worker,
                  TestClient(create_core_app(cfg, settings_path=settings)) as client):
                payload = dict(character_id="demo", request_id="retry", mode="scene", scene_hint="kitchen", outfit_hint="12_home_casual")
                with patch("service.storage.replace_json", side_effect=OSError("fixture")):
                    response = client.post("/v1/life/evaluate", headers=headers, json=payload)
                    self.assertEqual(response.status_code, 503)
                worker.assert_not_called()
                self.assertEqual(client.get("/v1/replenish/status", headers=headers).json()["today"]["count"], 0)
                client.post("/v1/life/evaluate", headers=headers, json=payload).raise_for_status()
            worker.assert_called_once()

    def test_scene_missing_switches_outfit_only_for_explicit_unconstrained_photo(self) -> None:
        from core.state_machine import LifeConfig

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            assets = root / "assets"
            state_dir = root / "state"
            img_sofa = assets / "home" / "day" / "03_urban_casual" / "sofa.png"
            img_kitchen = assets / "home" / "day" / "12_home_casual" / "kitchen.png"
            img_sofa2 = assets / "home" / "day" / "12_home_casual" / "sofa.png"
            for p in (img_sofa, img_kitchen, img_sofa2):
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_bytes(_make_png_bytes(1280, 720, (180, 140, 120)))

            manifest = {
                "schema_version": "1.0",
                "items": [
                    {
                        "id": "urban_sofa",
                        "rel_path": "home/day/03_urban_casual/sofa.png",
                        "room": "home",
                        "time_slot": "day",
                        "outfit": "03_urban_casual",
                        "outfit_name": "都市休闲风",
                        "outfit_type": "daily",
                        "scene_tag": "sofa",
                        "media_type": "image",
                        "activity": "在沙发吃曲奇",
                    },
                    {
                        "id": "home_kitchen",
                        "rel_path": "home/day/12_home_casual/kitchen.png",
                        "room": "home",
                        "time_slot": "day",
                        "outfit": "12_home_casual",
                        "outfit_name": "居家休闲风",
                        "outfit_type": "daily",
                        "scene_tag": "kitchen",
                        "media_type": "image",
                        "activity": "在厨房准备午饭",
                    },
                    {
                        "id": "home_sofa",
                        "rel_path": "home/day/12_home_casual/sofa.png",
                        "room": "home",
                        "time_slot": "day",
                        "outfit": "12_home_casual",
                        "outfit_name": "居家休闲风",
                        "outfit_type": "daily",
                        "scene_tag": "sofa",
                        "media_type": "image",
                        "activity": "在沙发看书",
                    },
                ],
            }
            (assets / "manifest.json").write_text(json.dumps(manifest, ensure_ascii=False), encoding="utf-8")
            now_dt = datetime(2026, 12, 13, 14, 0, tzinfo=ZoneInfo("Asia/Shanghai"))

            # Branch 1: replenish ON (allow_scene_outfit_fallback=False) -> keep 03_urban_casual, friendly no-photo hint
            eng1 = LifeEngine(LifeConfig(assets_dir=assets, state_dir=state_dir / "s1"))
            eng1.evaluate(mode="scene", outfit_hint="03_urban_casual", scene_hint="sofa", record_send=False, now_dt=now_dt)
            res_on = eng1.evaluate(
                mode="scene",
                scene_hint="kitchen",
                user_text="去做饭吧",
                allow_scene_outfit_fallback=False,
                now_dt=now_dt,
            )
            self.assertFalse(res_on["should_send_image"])
            self.assertEqual(res_on["daily_outfit"], "03_urban_casual")
            self.assertNotIn("scene_unavailable", res_on["prompt_context"])
            self.assertIn("严禁提及拍照失败", res_on["prompt_context"])

            # With no background shot available, only an unconstrained photo request may switch.
            eng2 = LifeEngine(LifeConfig(assets_dir=assets, state_dir=state_dir / "s2"))
            eng2.evaluate(mode="scene", outfit_hint="03_urban_casual", scene_hint="sofa", record_send=False, now_dt=now_dt)
            for text in ("去做饭吧", "你吃饭了吗", "穿着刚才那套去厨房拍一张", "再来一张刚才那样的", "别发照片"):
                kept = eng2.evaluate(mode="scene", scene_hint="kitchen", user_text=text,
                                     allow_scene_outfit_fallback=True, now_dt=now_dt)
                self.assertFalse(kept["should_send_image"], text)
                self.assertEqual(kept["daily_outfit"], "03_urban_casual")
            pinned = eng2.evaluate(mode="scene", scene_hint="kitchen", outfit_hint="03_urban_casual",
                                   user_text="发一张厨房照片", allow_scene_outfit_fallback=True, now_dt=now_dt)
            self.assertFalse(pinned["should_send_image"])
            res_off = eng2.evaluate(
                mode="scene",
                scene_hint="kitchen",
                user_text="想看你在厨房做饭的照片",
                allow_scene_outfit_fallback=True,
                now_dt=now_dt,
            )
            self.assertTrue(res_off["should_send_image"])
            self.assertEqual(res_off["daily_outfit"], "12_home_casual")
            self.assertEqual(res_off["item_id"], "home_kitchen")
            self.assertIn("居家休闲风", res_off["prompt_context"])

    def test_first_day_onboarding_allows_cross_scene_and_wardrobe_filters_pajamas_for_outing(self) -> None:
        from datetime import datetime
        from zoneinfo import ZoneInfo
        from core.state_machine import LifeConfig, LifeEngine

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            assets = root / "assets"
            state_dir = root / "state"
            files = {
                "sofa1": assets / "home" / "day" / "12_home_casual" / "sofa1.png",
                "kitchen1": assets / "home" / "day" / "12_home_casual" / "kitchen1.png",
                "desk1": assets / "home" / "day" / "12_home_casual" / "desk1.png",
                "try_bunny": assets / "try_on" / "bunny.png",
                "try_peach": assets / "try_on" / "peach.png",
                "try_date": assets / "try_on" / "date.png",
            }
            for p in files.values():
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_bytes(_make_png_bytes(1024, 768, (150, 150, 180)))

            manifest = {
                "schema_version": "1.0",
                "items": [
                    {"id": "sofa1", "rel_path": "home/day/12_home_casual/sofa1.png", "room": "home", "time_slot": "day", "outfit": "12_home_casual", "outfit_name": "居家休闲风", "outfit_type": "daily", "scene_tag": "sofa", "media_type": "image", "activity": "在沙发休息"},
                    {"id": "kitchen1", "rel_path": "home/day/12_home_casual/kitchen1.png", "room": "home", "time_slot": "day", "outfit": "12_home_casual", "outfit_name": "居家休闲风", "outfit_type": "daily", "scene_tag": "kitchen", "media_type": "image", "activity": "在厨房做饭"},
                    {"id": "desk1", "rel_path": "home/day/12_home_casual/desk1.png", "room": "home", "time_slot": "day", "outfit": "12_home_casual", "outfit_name": "居家休闲风", "outfit_type": "daily", "scene_tag": "desk", "media_type": "image", "activity": "在书桌看书"},
                    {"id": "try_bunny", "rel_path": "try_on/bunny.png", "room": "home", "time_slot": "day", "outfit": "17_bunny_pajama", "outfit_name": "兔耳连帽睡衣", "mode": "try_on", "scene_tag": "mirror", "media_type": "image", "activity": "试穿兔耳睡衣"},
                    {"id": "try_peach", "rel_path": "try_on/peach.png", "room": "home", "time_slot": "day", "outfit": "16_peach_pajama", "outfit_name": "蜜桃粉居家服", "mode": "try_on", "scene_tag": "mirror", "media_type": "image", "activity": "试穿蜜桃居家服"},
                    {"id": "try_date", "rel_path": "try_on/date.png", "room": "home", "time_slot": "day", "outfit": "07_sweet_casual", "outfit_name": "春日约会风", "mode": "try_on", "scene_tag": "mirror", "media_type": "image", "activity": "试穿春日约会风"},
                ],
            }
            (assets / "manifest.json").write_text(json.dumps(manifest, ensure_ascii=False), encoding="utf-8")
            eng = LifeEngine(LifeConfig(assets_dir=assets, state_dir=state_dir, onboarding_photo_limit=5))

            day1 = datetime(2026, 12, 13, 14, 0, tzinfo=ZoneInfo("Asia/Shanghai"))
            # First-day onboarding: cross-scene 3rd photo should succeed (within onboarding_photo_limit=5)
            r1 = eng.evaluate(mode="scene", scene_hint="sofa", user_text="看看沙发", now_dt=day1)
            r2 = eng.evaluate(mode="scene", scene_hint="kitchen", user_text="去做饭吧", now_dt=day1)
            r3 = eng.evaluate(mode="scene", scene_hint="desk", user_text="去书桌看看", now_dt=day1)
            self.assertTrue(r1["should_send_image"])
            self.assertTrue(r2["should_send_image"])
            self.assertTrue(r3["should_send_image"])

            # Day 2: onboarding ends -> 3rd cross-scene photo within 35min window is politely declined
            day2 = datetime(2026, 12, 14, 14, 0, tzinfo=ZoneInfo("Asia/Shanghai"))
            d1 = eng.evaluate(mode="scene", scene_hint="sofa", user_text="看看沙发", now_dt=day2)
            d2 = eng.evaluate(mode="scene", scene_hint="kitchen", user_text="去做饭吧", now_dt=day2)
            d3 = eng.evaluate(mode="scene", scene_hint="desk", user_text="去书桌看看", now_dt=day2)
            self.assertTrue(d1["should_send_image"])
            self.assertTrue(d2["should_send_image"])
            self.assertFalse(d3["should_send_image"])

            # Outing try-on MUST filter out pajama/lounge outfits and pick outing outfit
            for _ in range(5):
                t = eng.evaluate(mode="try_on", user_text="换衣服我们要出门逛街，不要睡衣", record_send=False, now_dt=day2)
                self.assertEqual(t["outfit_id"], "07_sweet_casual")

            # Wardrobe list groups outing vs lounge clearly
            w = eng.evaluate(mode="wardrobe", user_text="有哪些衣服可以试穿", now_dt=day2)
            self.assertIn("外出穿搭可试穿", w["prompt_context"])
            self.assertIn("居家/睡衣可试穿", w["prompt_context"])

    def test_try_on_occasion_param_and_multi_turn_continuity(self) -> None:
        from datetime import datetime
        from zoneinfo import ZoneInfo
        from core.state_machine import LifeConfig, LifeEngine

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            assets = root / "assets"
            state_dir = root / "state"
            for name in ("bunny.png", "peach.png", "date.png", "cardigan.png"):
                p = assets / "try_on" / name
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_bytes(_make_png_bytes(1024, 768, (140, 160, 190)))

            manifest = {
                "schema_version": "1.0",
                "items": [
                    {"id": "t_bunny", "rel_path": "try_on/bunny.png", "room": "home", "time_slot": "day", "outfit": "17_bunny_pajama", "outfit_name": "兔耳连帽睡衣", "mode": "try_on", "scene_tag": "mirror", "media_type": "image", "activity": "兔耳睡衣"},
                    {"id": "t_peach", "rel_path": "try_on/peach.png", "room": "home", "time_slot": "day", "outfit": "16_peach_pajama", "outfit_name": "蜜桃粉居家服", "mode": "try_on", "scene_tag": "mirror", "media_type": "image", "activity": "蜜桃居家服"},
                    {"id": "t_date", "rel_path": "try_on/date.png", "room": "home", "time_slot": "day", "outfit": "10_floral", "outfit_name": "春日约会风", "mode": "try_on", "scene_tag": "mirror", "media_type": "image", "activity": "春日约会风"},
                    {"id": "t_cardigan", "rel_path": "try_on/cardigan.png", "room": "home", "time_slot": "day", "outfit": "13_cardigan", "outfit_name": "深色开衫米白裙", "mode": "try_on", "scene_tag": "mirror", "media_type": "image", "activity": "深色开衫米白裙"},
                ],
            }
            (assets / "manifest.json").write_text(json.dumps(manifest, ensure_ascii=False), encoding="utf-8")
            eng = LifeEngine(LifeConfig(assets_dir=assets, state_dir=state_dir))
            now_dt = datetime(2026, 12, 13, 15, 0, tzinfo=ZoneInfo("Asia/Shanghai"))

            # Turn 1: explicit occasion="outing" picks an outing outfit and remembers occasion
            first = eng.evaluate(mode="try_on", occasion="outing", user_text="换一件看看", record_send=True, now_dt=now_dt)
            self.assertIn(first["outfit_id"], {"10_floral", "13_cardigan"})

            # Turn 2: follow-up "再换一套" without repeating outing keyword still avoids pajamas
            second = eng.evaluate(mode="try_on", user_text="再换一套", record_send=True, now_dt=now_dt)
            self.assertIn(second["outfit_id"], {"10_floral", "13_cardigan"})
            self.assertNotEqual(second["outfit_id"], first["outfit_id"])

            # Explicit occasion="lounge" switches category to pajama/lounge outfits
            third = eng.evaluate(mode="try_on", occasion="lounge", user_text="换一件", record_send=False, now_dt=now_dt)
            self.assertIn(third["outfit_id"], {"17_bunny_pajama", "16_peach_pajama"})

    def test_generated_catalog_isolates_private_items_by_owner_id(self) -> None:
        from service.config import CharacterSettings, OwnerSettings, ServiceConfig
        from service.media import load_catalog

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            assets = root / "assets"
            data_dir = root / "data"
            base_img = assets / "home" / "day" / "12_home_casual" / "base.png"
            base_img.parent.mkdir(parents=True, exist_ok=True)
            base_img.write_bytes(_make_png_bytes(640, 640, (100, 120, 140)))
            (assets / "manifest.json").write_text(json.dumps({
                "version": "1.0",
                "items": [{
                    "id": "base_1",
                    "rel_path": "home/day/12_home_casual/base.png",
                    "room": "home",
                    "time_slot": "day",
                    "outfit": "12_home_casual",
                    "scene_tag": "sofa",
                    "media_type": "image",
                    "activity": "基础图",
                }],
            }), encoding="utf-8")

            gen_root = data_dir / "generated" / "dafeyu"
            for rel in ("a.png", "b.png", "shared.png"):
                p = gen_root / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_bytes(_make_png_bytes(640, 640, (120, 140, 160)))
            (gen_root / "manifest.json").write_text(json.dumps({
                "version": "1.0",
                "items": [
                    {"id": "gen_a", "rel_path": "a.png", "room": "home", "time_slot": "day", "outfit": "12_home_casual", "scene_tag": "sofa", "owner_id": "owner_a"},
                    {"id": "gen_b", "rel_path": "b.png", "room": "home", "time_slot": "day", "outfit": "12_home_casual", "scene_tag": "sofa", "owner_id": "owner_b"},
                    {"id": "gen_pub", "rel_path": "shared.png", "room": "home", "time_slot": "day", "outfit": "12_home_casual", "scene_tag": "sofa"},
                ],
            }), encoding="utf-8")

            cfg = ServiceConfig(
                data_dir=data_dir,
                characters={"dafeyu": CharacterSettings(assets_dir=assets)},
                owners={
                    "owner_a": OwnerSettings(token_env="T_A", character_ids={"dafeyu"}),
                    "owner_b": OwnerSettings(token_env="T_B", character_ids={"dafeyu"}),
                },
            )
            cat_a = load_catalog(cfg, "dafeyu", owner_id="owner_a")
            cat_b = load_catalog(cfg, "dafeyu", owner_id="owner_b")

            self.assertEqual(set(cat_a.keys()), {"base_1", "gen_a", "gen_pub"})
            self.assertEqual(set(cat_b.keys()), {"base_1", "gen_b", "gen_pub"})

    def test_mirror_scene_without_try_on_intent_keeps_current_daily_outfit(self) -> None:
        from datetime import datetime
        from zoneinfo import ZoneInfo
        from core.state_machine import LifeConfig, LifeEngine

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            assets = root / "assets"
            state_dir = root / "state"
            for rel in ("home/evening/12_home_casual/desk.png", "try_on/11_techwear.png"):
                p = assets / rel
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_bytes(_make_png_bytes(1024, 768, (120, 140, 160)))
            (assets / "manifest.json").write_text(json.dumps({
                "version": "1.0",
                "items": [
                    {
                        "id": "home_desk",
                        "rel_path": "home/evening/12_home_casual/desk.png",
                        "room": "home",
                        "time_slot": "evening",
                        "outfit": "12_home_casual",
                        "outfit_name": "居家休闲风",
                        "outfit_type": "daily",
                        "scene_tag": "desk",
                        "media_type": "image",
                        "activity": "在书桌看书",
                    },
                    {
                        "id": "try_techwear",
                        "rel_path": "try_on/11_techwear.png",
                        "room": "home",
                        "time_slot": "day",
                        "outfit": "11_techwear",
                        "outfit_name": "运动机能风",
                        "mode": "try_on",
                        "scene_tag": "mirror",
                        "media_type": "image",
                        "activity": "对镜试穿运动机能风",
                    },
                ],
            }), encoding="utf-8")

            eng = LifeEngine(LifeConfig(assets_dir=assets, state_dir=state_dir))
            now_dt = datetime(2026, 12, 13, 19, 0, tzinfo=ZoneInfo("Asia/Shanghai"))
            # Lock daily outfit to 12_home_casual
            eng.evaluate(mode="context", user_text="在干嘛", record_send=False, now_dt=now_dt)

            # Asking "我看看你现在穿的什么" with scene_hint="mirror" must NOT switch to 11_techwear
            res = eng.evaluate(
                mode="scene",
                scene_hint="mirror",
                user_text="我看看你现在穿的什么",
                record_send=True,
                now_dt=now_dt,
            )
            self.assertEqual(res["daily_outfit"], "12_home_casual")
            self.assertNotEqual(res.get("item_id"), "try_techwear")
            self.assertEqual(res.get("item_id"), "home_desk")


if __name__ == "__main__":
    unittest.main()
