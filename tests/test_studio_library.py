from __future__ import annotations

import base64
import json
from pathlib import Path
import tempfile
import unittest

from fastapi.testclient import TestClient

from tools.studio_webui.app import create_app
from tools.studio_webui.library import publish_to_reference_library, scan_local_library

_PNG_1X1 = base64.b64decode(
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+ip1sAAAAASUVORK5CYII="
)


class TestStudioLocalLibrary(unittest.TestCase):
    def _write_png(self, path: Path) -> Path:
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(_PNG_1X1)
        return path

    def test_scanned_plates_keep_explicit_tags_and_evening_light(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            scenes = root / "scenes"
            self._write_png(scenes / "day" / "unknown.png")
            self._write_png(scenes / "evening" / "room.png")
            (scenes / "plates.json").write_text(json.dumps([
                {"image": "evening/room.png", "scene_tag": "gaming"},
            ]), encoding="utf-8")
            publish_to_reference_library(
                source_path=self._write_png(root / "kitchen.png"),
                target_dir=scenes, target_kind="scenes", time_slot="evening",
            )
            plates = scan_local_library({"scenes_dir": str(scenes)})["scenes"]
            actual = {Path(p["path"]).stem: (p["time_slot"], p["scene_tag"]) for p in plates}
            self.assertEqual(actual, {
                "unknown": ("day", ""), "room": ("evening", "gaming"), "kitchen": ("evening", "kitchen"),
            })

    def test_library_config_persists_alongside_api_key_and_scans_assets(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            settings_path = root / ".local_settings.json"
            work_dir = root / "work"
            chars_dir = root / "chars"
            scenes_dir = root / "scenes"
            wb_dir = root / "whitebox"
            outfits_dir = root / "outfits"
            target_dir = root / "target_assets"

            self._write_png(chars_dir / "char_face.png")
            self._write_png(chars_dir / "char_base_nobg.png")
            self._write_png(scenes_dir / "day" / "living_sofa.png")
            self._write_png(scenes_dir / "late_night" / "bedroom_night.png")
            self._write_png(scenes_dir / "day" / "mirror_empty.png")
            (scenes_dir / "plates.json").write_text(
                json.dumps([
                    {"time": "day", "image": "day/living_sofa.png"},
                    {"time": "late_night", "image": "late_night/bedroom_night.png"},
                    {"time": "day", "image": "day/mirror_empty.png", "purpose": "try_on"},
                ]),
                encoding="utf-8",
            )
            self._write_png(wb_dir / "whitebox" / "cam08_bedroom_front_color.png")
            (wb_dir / "cameras.json").write_text(
                json.dumps({"cameras": [{"id": "cam08_bedroom_front", "room": "bedroom", "image": "whitebox/cam08_bedroom_front_color.png"}]}),
                encoding="utf-8",
            )
            self._write_png(outfits_dir / "12_home_casual.png")
            target_dir.mkdir(parents=True, exist_ok=True)
            (target_dir / "manifest.json").write_text(
                json.dumps({"version": "1.0", "items": [{"id": "existing_01", "rel_path": "home/day/existing.png"}]}),
                encoding="utf-8",
            )

            app = create_app(default_work_dir=work_dir, settings_path=settings_path)
            client = TestClient(app)

            # Save API key first, then library config, then clear key -> library config must survive.
            r_key = client.post("/api/settings", json={"api_key": "test-key-123456"})
            self.assertEqual(r_key.status_code, 200)

            r_cfg = client.post(
                "/api/studio/library/config",
                json={
                    "characters_dir": str(chars_dir),
                    "scenes_dir": str(scenes_dir),
                    "whitebox_dir": str(wb_dir),
                    "outfits_dir": str(outfits_dir),
                    "target_assets_dir": str(target_dir),
                },
            )
            self.assertEqual(r_cfg.status_code, 200)
            payload = r_cfg.json()
            self.assertTrue(payload["ok"])
            self.assertEqual(len(payload["characters"]), 2)
            self.assertEqual(len(payload["outfits"]), 1)
            self.assertEqual(len(payload["scenes"]), 4)
            categories = {item["category"] for item in payload["scenes"]}
            self.assertEqual(categories, {"day", "late_night", "try_on", "whitebox"})
            self.assertEqual(payload["status"]["target_assets_dir"]["count"], 1)

            # Clearing API key must preserve library paths.
            r_clear = client.post("/api/settings", json={"api_key": ""})
            self.assertEqual(r_clear.status_code, 200)
            r_lib = client.get("/api/studio/library")
            self.assertEqual(r_lib.status_code, 200)
            self.assertEqual(len(r_lib.json()["scenes"]), 4)

    def test_publish_gallery_item_updates_manifest_for_daily_and_try_on(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            settings_path = root / ".local_settings.json"
            work_dir = root / "work"
            target_dir = root / "target_assets"
            target_dir.mkdir(parents=True, exist_ok=True)
            (target_dir / "manifest.json").write_text(
                json.dumps({"version": "1.0", "items": [{"id": "old_item", "rel_path": "home/day/old.png"}]}),
                encoding="utf-8",
            )
            src = self._write_png(work_dir / "shot_01.png")

            app = create_app(default_work_dir=work_dir, settings_path=settings_path)
            client = TestClient(app)
            client.post("/api/studio/library/config", json={"target_assets_dir": str(target_dir)})

            # Publish as daily
            r_daily = client.post(
                "/api/studio/gallery/publish",
                json={
                    "source_path": str(src),
                    "mode": "daily",
                    "room": "home",
                    "time_slot": "late_night",
                    "outfit": "16_peach_pajama",
                    "outfit_name": "蜜桃粉居家长裤",
                    "scene_tag": "bed",
                    "activity": "在卧室床边看书",
                    "keywords": ["卧室", "晚安"],
                },
            )
            self.assertEqual(r_daily.status_code, 200)
            d_json = r_daily.json()
            self.assertTrue(d_json["ok"])
            self.assertEqual(d_json["total_items"], 2)
            self.assertTrue((target_dir / d_json["item"]["rel_path"]).is_file())
            self.assertEqual(d_json["item"]["scene_tag"], "bed")

            # Publish as try_on twice -> second must not overwrite first
            r_try1 = client.post(
                "/api/studio/gallery/publish",
                json={
                    "source_path": str(src),
                    "mode": "try_on",
                    "outfit": "10_floral",
                    "outfit_name": "春日约会风",
                    "activity": "对镜试穿新姿势",
                },
            )
            self.assertEqual(r_try1.status_code, 200)
            self.assertEqual(r_try1.json()["item"]["rel_path"], "try_on/10_floral.png")
            self.assertEqual(r_try1.json()["item"]["mode"], "try_on")

            r_try2 = client.post(
                "/api/studio/gallery/publish",
                json={
                    "source_path": str(src),
                    "mode": "try_on",
                    "outfit": "10_floral",
                    "activity": "对镜试穿侧身微笑",
                },
            )
            self.assertEqual(r_try2.status_code, 200)
            self.assertEqual(r_try2.json()["item"]["rel_path"], "try_on/10_floral_02.png")
            self.assertEqual(r_try2.json()["total_items"], 4)

    def test_publish_to_reference_libraries(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            settings_path = root / ".local_settings.json"
            work_dir = root / "work"
            chars_dir = root / "chars"
            outfits_dir = root / "outfits"
            scenes_dir = root / "scenes"
            for d in (chars_dir, outfits_dir, scenes_dir):
                d.mkdir(parents=True, exist_ok=True)
            src = self._write_png(work_dir / "shot_02.png")

            app = create_app(default_work_dir=work_dir, settings_path=settings_path)
            client = TestClient(app)
            client.post(
                "/api/studio/library/config",
                json={
                    "characters_dir": str(chars_dir),
                    "outfits_dir": str(outfits_dir),
                    "scenes_dir": str(scenes_dir),
                },
            )

            r_char = client.post(
                "/api/studio/gallery/publish",
                json={"source_path": str(src), "library_target": "characters", "asset_name": "new_anchor"},
            )
            self.assertEqual(r_char.status_code, 200)
            self.assertTrue((chars_dir / "new_anchor.png").is_file())

            r_outfit = client.post(
                "/api/studio/gallery/publish",
                json={"source_path": str(src), "library_target": "outfits", "asset_name": "19_cozy_knit"},
            )
            self.assertEqual(r_outfit.status_code, 200)
            self.assertTrue((outfits_dir / "19_cozy_knit.png").is_file())

            r_scene = client.post(
                "/api/studio/gallery/publish",
                json={"source_path": str(src), "library_target": "scenes", "asset_name": "study_night", "time_slot": "late_night"},
            )
            self.assertEqual(r_scene.status_code, 200)
            self.assertTrue((scenes_dir / "late_night" / "study_night.png").is_file())


if __name__ == "__main__":
    unittest.main()
