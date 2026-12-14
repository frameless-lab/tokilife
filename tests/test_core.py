"""Offline unit tests for core.LifeEngine and AstrBotLifeAdapter."""
from __future__ import annotations

import base64
from datetime import datetime, timedelta
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch
from zoneinfo import ZoneInfo

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from adapters.astrbot import AstrBotLifeAdapter  # noqa: E402
from core import LifeConfig, LifeEngine, parse_life_intent  # noqa: E402

TZ = ZoneInfo("Asia/Shanghai")
PNG_BYTES = base64.b64decode(
    b"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII="
)
GIF_BYTES = base64.b64decode(b"R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7")


def _build_fixture_assets(assets_dir: Path) -> None:
    files = [
        ("home/day/casual_denim/living_room_coffee.png", PNG_BYTES, "image", "home", "day", "casual_denim", "白天在客厅喝咖啡看番"),
        ("home/day/casual_denim/sofa_cat_live.gif", GIF_BYTES, "gif", "home", "day", "casual_denim", "白天在沙发撸猫微动"),
        ("home/late_night/home_pajama/bedside_lamp.png", PNG_BYTES, "image", "home", "late_night", "home_pajama", "深夜台灯下窝在被窝刷手机"),
        ("black_site/day/tactical_jacket/atrium_checkin.png", PNG_BYTES, "image", "black_site", "day", "tactical_jacket", "在特勤处大厅打卡"),
        ("black_site/evening/tactical_jacket/console_check.png", PNG_BYTES, "image", "black_site", "evening", "tactical_jacket", "傍晚在特勤处中控台巡检"),
    ]
    items = []
    for rel, content, mtype, room, slot, outfit, activity in files:
        p = assets_dir / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_bytes(content)
        items.append(
            {
                "id": rel.replace("/", "_").rsplit(".", 1)[0],
                "rel_path": rel,
                "media_type": mtype,
                "room": room,
                "time_slot": slot,
                "outfit": outfit,
                "activity": activity,
                "tags": [room, slot, outfit],
                "keywords": ["动图", "实况", "live"] if mtype == "gif" else [],
            }
        )
    (assets_dir / "manifest.json").write_text(
        json.dumps({"version": "1.0", "items": items}, ensure_ascii=False, indent=2),
        encoding="utf-8",
    )


class TestCoreLifeEngine(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)
        self.assets_dir = self.root / "assets"
        self.state_dir = self.root / "state"
        _build_fixture_assets(self.assets_dir)
        self.engine = LifeEngine(
            LifeConfig(
                assets_dir=self.assets_dir,
                state_dir=self.state_dir,
                cooldown_minutes=20,
            )
        )

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def _sofa_photos(self, count: int) -> None:
        items = []
        for index in range(count):
            path = self.assets_dir / f"sofa_{index}.png"
            path.write_bytes(PNG_BYTES)
            items.append({
                "id": str(index), "rel_path": path.name, "room": "home", "outfit": "casual",
                "time_slot": "day", "scene_tag": "sofa", "activity": f"抱着靠枕看电视，角度{index}",
                "keywords": ["看电视"],
            })
        (self.assets_dir / "manifest.json").write_text(json.dumps({"items": items}), encoding="utf-8")

    def test_random_room_respects_locked_outfit(self) -> None:
        now = datetime(2026, 12, 13, 14, 30, tzinfo=TZ)
        self.engine.sync_today_outfit("casual_denim", now_dt=now)
        with patch("core.state_machine.random.random", return_value=0.99):
            result = self.engine.evaluate(user_text="喝完茶了吗", now_dt=now)
        self.assertEqual(result["room"], "home")
        self.assertEqual(result["daily_outfit"], "casual_denim")
        self.assertTrue(result["item_id"].startswith("home_day_casual_denim_"))

    def test_first_scene_selects_compatible_room_and_outfit(self) -> None:
        self._sofa_photos(2)
        path = self.assets_dir / "manifest.json"
        data = json.loads(path.read_text(encoding="utf-8"))
        data["items"][1].update(scene_tag="kitchen", outfit="apron", keywords=["做饭"])
        path.write_text(json.dumps(data), encoding="utf-8")
        with patch("core.state_machine.random.random", return_value=0.99), patch(
            "core.state_machine.random.choice", side_effect=lambda pool: pool[-1]
        ):
            result = self.engine.evaluate(user_text="想看你做饭的照片", explicit_media_request=True,
                                          now_dt=datetime(2026, 12, 13, 10, tzinfo=TZ))
        self.assertTrue(result["should_send_image"])
        self.assertEqual((result["scene_tag"], result["daily_outfit"]), ("kitchen", "apron"))

    def test_evening_to_bedtime_changes_only_when_home_outfit_unavailable(self) -> None:
        self._sofa_photos(4)
        path = self.assets_dir / "manifest.json"
        data = json.loads(path.read_text(encoding="utf-8"))
        for item, (slot, scene, outfit) in zip(data["items"], [
            ("day", "kitchen", "12_home_casual"),
            ("evening", "desk", "12_home_casual"),
            ("late_night", "gaming", "17_bunny_pajama"),
            ("late_night", "bed", "16_peach_pajama"),
        ]):
            item.update(time_slot=slot, scene_tag=scene, outfit=outfit, keywords=[scene])
        path.write_text(json.dumps(data), encoding="utf-8")
        for hour, scene, outfit in [(9, "kitchen", "12_home_casual"), (18, "desk", "12_home_casual"),
                                    (23, "bed", "16_peach_pajama")]:
            result = self.engine.evaluate(user_text=scene, explicit_media_request=True,
                                          now_dt=datetime(2026, 12, 13, hour, tzinfo=TZ))
            self.assertTrue(result["should_send_image"])
            self.assertEqual((result["scene_tag"], result["daily_outfit"]), (scene, outfit))

    def test_two_photos_then_decline_without_extending_the_state(self) -> None:
        self._sofa_photos(3)
        start = datetime(2026, 12, 10, 11, 0, tzinfo=TZ)

        def ask(minutes, text):
            return self.engine.evaluate(user_text=text, now_dt=start + timedelta(minutes=minutes))

        first = ask(0, "看看你")
        original = self.engine._read_state()["sticky_state"]
        again = ask(1, "刚才那张再发一次")
        self.assertEqual(again["media_path"], first["media_path"])
        second = ask(2, "再来一张")
        self.assertTrue(second["is_sticky"])
        self.assertEqual(second["scene_tag"], first["scene_tag"])
        self.assertNotEqual(first["media_path"], second["media_path"])
        self.assertIn(second["activity"], second["prompt_context"])
        for text in ("再拍一张", "再发一张", "换个角度", "还想看！", "看看你看电视"):
            with self.subTest(text=text):
                stop = ask(3, text)
                self.assertFalse(stop["should_send_image"])
                self.assertIsNone(stop["media_path"])
                self.assertIn("婉拒", stop["prompt_context"])
                self.assertEqual(stop["activity"], second["activity"])
        self.assertNotIn("婉拒", ask(4, "你在看什么节目")["prompt_context"])
        self.assertEqual(ask(5, "重发上一张")["media_path"], second["media_path"])
        sticky = self.engine._read_state()["sticky_state"]
        self.assertEqual(sticky["locked_until"], original["locked_until"])
        self.assertEqual(len(sticky["sent_paths"]), 2)
        self.assertFalse(ask(34, "发张自拍")["should_send_image"])
        renewed = ask(35, "发张自拍")
        self.assertFalse(renewed["is_sticky"])
        self.assertTrue(renewed["should_send_image"])
        self.assertNotIn(renewed["media_path"], sticky["sent_paths"])

    def test_one_photo_and_legacy_sticky_cannot_fall_back_to_another_setup(self) -> None:
        self._sofa_photos(1)
        now = datetime(2026, 12, 10, 11, 0, tzinfo=TZ)
        first = self.engine.evaluate(user_text="发张自拍", now_dt=now)
        old = self.engine._read_state()
        del old["sticky_state"]["sent_paths"]
        self.engine._save_state(old)
        path = self.assets_dir / "manifest.json"
        items = json.loads(path.read_text(encoding="utf-8"))["items"]
        for index, difference in enumerate((
            {"scene_tag": "desk"}, {"room": "bedroom"}, {"outfit": "blue"},
            {"time_slot": "evening"}, {"guests": ["friend"]}, {"event_tag": "party"},
            {"media_type": "gif"}, {"tags": ["chibi"]},
        )):
            other = self.assets_dir / f"other_{index}.png"
            other.write_bytes(PNG_BYTES)
            items.append({**items[0], "id": other.stem, "rel_path": other.name, **difference})
        path.write_text(json.dumps({"items": items}), encoding="utf-8")
        denied = self.engine.evaluate(user_text="换个角度", now_dt=now)
        self.assertFalse(denied["should_send_image"])
        self.assertIsNone(denied["raw_media_path"])
        self.assertIn("婉拒", denied["prompt_context"])
        self.assertEqual(self.engine.evaluate(user_text="重发原图", now_dt=now)["media_path"], first["media_path"])

    def test_daily_outfit_lock_within_same_day(self) -> None:
        t1 = datetime(2026, 12, 10, 10, 0, tzinfo=TZ)
        t2 = datetime(2026, 12, 10, 15, 0, tzinfo=TZ)
        r1 = self.engine.evaluate(record_send=True, explicit_media_request=True, now_dt=t1)
        r2 = self.engine.evaluate(record_send=True, force_new_place=True, explicit_media_request=True, now_dt=t2)
        self.assertTrue(r1["ok"])
        self.assertTrue(r2["ok"])
        self.assertEqual(r1["daily_outfit"], r2["daily_outfit"])

    def test_home_only_pack_respects_outfit_and_time_before_variety(self) -> None:
        self._sofa_photos(2)
        path = self.assets_dir / "manifest.json"
        items = json.loads(path.read_text(encoding="utf-8"))["items"]
        for slot, outfit in (("late_night", "home_pajama"), ("evening", "casual")):
            other = self.assets_dir / f"{slot}.gif"
            other.write_bytes(GIF_BYTES)
            items.append({**items[0], "id": slot, "rel_path": other.name, "time_slot": slot,
                          "outfit": outfit, "scene_tag": "bed", "media_type": "gif"})
        path.write_text(json.dumps({"items": items}), encoding="utf-8")
        morning = datetime(2026, 12, 10, 10, 0, tzinfo=TZ)
        with patch("core.state_machine.random.random", return_value=0.99):
            self.assertEqual(self.engine._pick_default_outfit(items, "black_site", "day"), "casual")
            before = self.engine.evaluate(now_dt=morning.replace(hour=3))
            self.assertEqual(before["daily_outfit"], "home_pajama")
            first = self.engine.evaluate(now_dt=morning)
            self.assertEqual(first["daily_outfit"], "casual")
            self.assertEqual(first["scene_tag"], "sofa")
        # A random GIF preference and recent sofa history must not select the evening GIF.
        with patch("core.state_machine.random.random", return_value=0.0):
            second = self.engine.evaluate(now_dt=morning + timedelta(hours=1))
            self.assertEqual(second["scene_tag"], "sofa")
            self.assertNotEqual(first["item_id"], second["item_id"])

    def test_late_night_forces_home_and_pajama(self) -> None:
        day_dt = datetime(2026, 12, 10, 14, 0, tzinfo=TZ)
        self.engine.evaluate(record_send=True, explicit_media_request=True, now_dt=day_dt)

        late_dt = datetime(2026, 12, 10, 22, 45, tzinfo=TZ)
        res = self.engine.evaluate(
            record_send=True,
            explicit_media_request=True,
            force_new_place=True,
            now_dt=late_dt,
        )
        self.assertTrue(res["ok"])
        self.assertEqual(res["time_slot"], "late_night")
        self.assertEqual(res["room"], "home")
        self.assertEqual(res["daily_outfit"], "home_pajama")
        self.assertIn("深夜居家时段", res["prompt_context"])

    def test_cooldown_suppresses_casual_but_allows_explicit_media(self) -> None:
        self._sofa_photos(2)
        t0 = datetime(2026, 12, 10, 11, 0, tzinfo=TZ)
        first = self.engine.evaluate(record_send=True, explicit_media_request=True, now_dt=t0)
        self.assertTrue(first["should_send_image"])
        self.assertIsNotNone(first["media_path"])

        # 5 minutes later: casual follow-up ("在干嘛") should not resend media
        t1 = datetime(2026, 12, 10, 11, 5, tzinfo=TZ)
        casual = self.engine.evaluate(record_send=True, explicit_media_request=False, now_dt=t1)
        self.assertTrue(casual["ok"])
        self.assertFalse(casual["should_send_image"])
        self.assertIsNone(casual["media_path"])
        self.assertIn("冷却期", casual["prompt_context"])

        # 6 minutes later: explicit selfie request bypasses cooldown
        t2 = datetime(2026, 12, 10, 11, 6, tzinfo=TZ)
        intent = parse_life_intent("发张自拍看看你")
        explicit = self.engine.evaluate(
            record_send=True,
            explicit_media_request=intent["explicit_media"],
            force_new_pose=True,
            now_dt=t2,
        )
        self.assertTrue(explicit["ok"])
        self.assertTrue(explicit["should_send_image"])
        self.assertIsNotNone(explicit["media_path"])
        self.assertNotEqual(first["media_path"], explicit["media_path"])

    def test_prompt_context_distinguishes_image_and_gif(self) -> None:
        t_gif = datetime(2026, 12, 10, 13, 0, tzinfo=TZ)
        gif_res = self.engine.evaluate(
            record_send=True,
            explicit_media_request=True,
            prefer_gif=True,
            now_dt=t_gif,
        )
        self.assertTrue(gif_res["ok"])
        self.assertEqual(gif_res["media_type"], "gif")
        self.assertIn("实况循环动图（GIF）", gif_res["prompt_context"])

        adapter = AstrBotLifeAdapter(
            assets_dir=self.assets_dir,
            state_dir=self.state_dir,
            cooldown_minutes=20,
        )
        ad_res = adapter.check_daily_life_status(explicit_media_request=True)
        self.assertTrue(ad_res["ok"])
        self.assertTrue(ad_res["prompt_context"])

    def test_asset_keywords_hit_gif_and_bypass_sticky(self) -> None:
        t0 = datetime(2026, 12, 10, 14, 0, tzinfo=TZ)
        # Start from a still photo so this exercises a real change of media type.
        with patch("core.state_machine.random.random", return_value=0.95):
            first = self.engine.evaluate(record_send=True, explicit_media_request=True, now_dt=t0)
        self.assertEqual(first["media_type"], "image")

        t1 = datetime(2026, 12, 10, 14, 3, tzinfo=TZ)
        self.assertTrue(self.engine.has_trigger_match("发个实况动图看看"))
        kw_res = self.engine.evaluate(
            user_text="发个实况动图看看",
            record_send=True,
            now_dt=t1,
        )
        self.assertTrue(kw_res["ok"])
        self.assertEqual(kw_res["media_type"], "gif")
        self.assertTrue(kw_res["should_send_image"])
        self.assertIsNotNone(kw_res["media_path"])

    def test_scene_hint_switches_scene_during_sticky_lock(self) -> None:
        manifest_file = Path(self.assets_dir) / "manifest.json"
        data = json.loads(manifest_file.read_text(encoding="utf-8"))
        for idx, tag in enumerate(("sofa", "desk", "bed")):
            p = Path(self.assets_dir) / "home" / "day" / "casual" / f"scene_{tag}.png"
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_bytes(b"png")
            data["items"].append({
                "id": f"home/day/casual/scene_{tag}.png",
                "rel_path": f"home/day/casual/scene_{tag}.png",
                "room": "home",
                "time_slot": "day",
                "outfit": "casual",
                "media_type": "image",
                "activity": f"在{tag}休息",
                "scene_tag": tag,
            })
        manifest_file.write_text(json.dumps(data, ensure_ascii=False), encoding="utf-8")
        engine = LifeEngine(self.engine.config)

        t0 = datetime(2026, 12, 10, 15, 0, tzinfo=TZ)
        first = engine.evaluate(
            record_send=True,
            explicit_media_request=True,
            scene_hint="sofa",
            now_dt=t0,
        )
        self.assertTrue(first["ok"])
        self.assertTrue(first["should_send_image"])

        t1 = datetime(2026, 12, 10, 15, 5, tzinfo=TZ)
        next_tag = "desk" if first["scene_tag"] != "desk" else "sofa"
        switched = engine.evaluate(
            record_send=True,
            explicit_media_request=True,
            scene_hint=next_tag,
            now_dt=t1,
        )
        self.assertTrue(switched["ok"])
        self.assertTrue(switched["should_send_image"])
        self.assertEqual(switched["scene_tag"], next_tag)
        self.assertNotEqual(first["media_path"], switched["media_path"])

    def test_scene_hint_switch_does_not_reset_two_photo_quota(self) -> None:
        manifest_file = Path(self.assets_dir) / "manifest.json"
        data = json.loads(manifest_file.read_text(encoding="utf-8"))
        for tag in ("sofa", "desk", "bed"):
            p = Path(self.assets_dir) / "home" / "day" / "casual" / f"quota_{tag}.png"
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_bytes(b"png")
            data["items"].append({
                "id": f"home/day/casual/quota_{tag}.png",
                "rel_path": f"home/day/casual/quota_{tag}.png",
                "room": "home",
                "time_slot": "day",
                "outfit": "casual",
                "media_type": "image",
                "activity": f"在{tag}休息",
                "scene_tag": tag,
            })
        manifest_file.write_text(json.dumps(data, ensure_ascii=False), encoding="utf-8")
        engine = LifeEngine(self.engine.config)

        t0 = datetime(2026, 12, 10, 16, 0, tzinfo=TZ)
        first = engine.evaluate(
            record_send=True,
            explicit_media_request=True,
            scene_hint="sofa",
            now_dt=t0,
        )
        self.assertTrue(first["should_send_image"])

        t1 = datetime(2026, 12, 10, 16, 5, tzinfo=TZ)
        second_tag = "desk" if first["scene_tag"] != "desk" else "sofa"
        second = engine.evaluate(
            record_send=True,
            explicit_media_request=True,
            scene_hint=second_tag,
            now_dt=t1,
        )
        self.assertTrue(second["should_send_image"])

        t2 = datetime(2026, 12, 10, 16, 10, tzinfo=TZ)
        third = engine.evaluate(
            record_send=True,
            explicit_media_request=True,
            scene_hint="bed",
            now_dt=t2,
        )
        self.assertTrue(third["ok"])
        self.assertFalse(third["should_send_image"])
        self.assertIsNone(third["media_path"])
        self.assertIn("自然婉拒", third["prompt_context"])

    def test_evening_slot_prompt_describes_dusk_lighting(self) -> None:
        res = self.engine.evaluate(
            record_send=False,
            now_dt=datetime(2026, 12, 13, 18, 30, tzinfo=TZ),
        )
        self.assertTrue(res["ok"])
        self.assertEqual(res["time_slot"], "evening")
        self.assertIn("傍晚黄昏", res["prompt_context"])
        self.assertIn("晚霞", res["prompt_context"])
        self.assertNotIn("傍晚/夜间", res["prompt_context"])


if __name__ == "__main__":
    unittest.main(verbosity=2)
