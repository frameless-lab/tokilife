"""Offline coverage for Studio's credential, recipe, and job contracts."""
from __future__ import annotations

import base64
from concurrent.futures import ThreadPoolExecutor
import io
import json
import os
from pathlib import Path
import re
import secrets
from tempfile import TemporaryDirectory
from threading import Event
import time
import unittest
from unittest.mock import Mock, patch

from fastapi.testclient import TestClient
from PIL import Image

from core.image_gen import load_provider_config
from tools.studio_webui.app import BUILTIN_STYLE_ANCHOR, create_app
from tools.studio_webui.settings import SEEDREAM_PROVIDER


class TestStudioWebUISettings(unittest.TestCase):
    def setUp(self) -> None:
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.settings_file = self.root / ".local_settings.json"
        self.env_key = secrets.token_urlsafe(24)
        self.local_key = secrets.token_urlsafe(24)
        self.transport = Mock(side_effect=AssertionError("Unexpected outbound generation"))
        env = patch.dict(os.environ, {"ARK_API_KEY": ""})
        env.start()
        self.addCleanup(env.stop)

    def client(self) -> TestClient:
        return TestClient(create_app(
            settings_path=self.settings_file, default_work_dir=self.root, http_post=self.transport,
        ))

    def test_open_output_dir_requires_same_origin_and_loopback(self) -> None:
        origin = "http://127.0.0.1:7865"
        route = "/api/studio/output/open"
        app = create_app(default_work_dir=self.root, settings_path=self.settings_file, http_post=self.transport)
        with patch("tools.studio_webui.app.os.startfile", create=True) as startfile, patch(
            "tools.studio_webui.app._focus_explorer_window_async"
        ) as focus_async:
            with TestClient(app, base_url=origin, client=("127.0.0.1", 45123)) as client:
                self.assertEqual(client.post(route, json={}).status_code, 403)
                self.assertEqual(client.post(route, json={}, headers={"Origin": "http://localhost:3000"}).status_code, 403)
                self.assertEqual(client.post(
                    route, json={"work_dir": str(self.root / "missing")}, headers={"Origin": origin},
                ).status_code, 400)
                self.assertEqual(client.post(route, json={}, headers={"Origin": origin}).json(), {"ok": True})
            with TestClient(app, base_url=origin, client=("192.0.2.1", 45123)) as client:
                self.assertEqual(client.post(route, json={}, headers={"Origin": origin}).status_code, 403)
            startfile.assert_called_once_with(self.root.resolve(), "explore")
            focus_async.assert_called_once_with(self.root.resolve())
        self.transport.assert_not_called()

    def test_open_output_dir_focus_failure_falls_back_cleanly(self) -> None:
        from tools.studio_webui.app import _focus_explorer_window

        with patch("tools.studio_webui.app.subprocess.run", side_effect=OSError("ps failed")):
            _focus_explorer_window(self.root)

    def test_web_settings_persist_mask_prefer_local_and_clear_to_environment(self) -> None:
        with self.client() as client:
            response = client.get("/api/settings")
            self.assertEqual(response.json(), {
                "provider": SEEDREAM_PROVIDER, "has_api_key": False, "api_key_masked": "", "source": "none",
            })
            self.assertEqual(response.headers["Cache-Control"], "no-store")
            os.environ["ARK_API_KEY"] = self.env_key
            status = client.get("/api/settings").json()
            self.assertEqual(status["source"], "env")
            self.assertEqual(status["api_key_masked"], "****" + self.env_key[-4:])
            saved = client.post("/api/settings", json={"volcengine_api_key": f" {self.local_key} "})
            self.assertEqual(saved.status_code, 200)
            self.assertEqual(saved.headers["Cache-Control"], "no-store")
            self.assertEqual(saved.json(), {
                "provider": SEEDREAM_PROVIDER, "has_api_key": True,
                "api_key_masked": "****" + self.local_key[-4:], "source": "local_file",
            })
            self.assertNotIn(self.local_key, saved.text)
            self.assertNotIn(self.env_key, saved.text)
            self.assertTrue(client.get("/api/studio/bootstrap").json()["has_ark_key"])
        with self.client() as reopened:
            self.assertEqual(reopened.get("/api/settings").json(), saved.json())
            fallback = reopened.post("/api/settings", json={"volcengine_api_key": ""})
            self.assertEqual(fallback.json(), status)
            self.assertFalse(self.settings_file.exists())
            os.environ["ARK_API_KEY"] = ""
            self.assertEqual(reopened.get("/api/settings").json()["source"], "none")
        self.transport.assert_not_called()

    def test_invalid_settings_do_not_echo_input_and_failed_replace_preserves_old_key(self) -> None:
        with self.client() as client:
            saved = client.post("/api/settings", json={"volcengine_api_key": self.local_key})
            saved.raise_for_status()
            invalid = client.post("/api/settings", json={"volcengine_api_key": [self.env_key]})
            self.assertEqual(invalid.status_code, 400)
            self.assertNotIn(self.env_key, invalid.text)
            wrong_type = client.post("/api/settings", content=json.dumps({"volcengine_api_key": self.env_key}))
            self.assertEqual(wrong_type.status_code, 415)
            with patch("tools.studio_webui.settings.os.replace", side_effect=OSError("fixture")):
                failed = client.post("/api/settings", json={"volcengine_api_key": self.env_key})
            self.assertEqual(failed.status_code, 500)
            self.assertNotIn(self.env_key, failed.text)
            self.assertEqual(client.get("/api/settings").json(), saved.json())
            self.assertEqual(list(self.root.glob(".local_settings.json.*.tmp")), [])
            short = secrets.token_hex(2)
            self.assertEqual(client.post("/api/settings", json={"volcengine_api_key": short}).json()["api_key_masked"], "****")
        self.transport.assert_not_called()

    def test_missing_key_rejected_before_enqueue_for_single_rerun_and_mixed_batch(self) -> None:
        with self.client() as client, patch("tools.studio_webui.app.ThreadPoolExecutor.submit") as submit:
            default = {"work_dir": str(self.root), "prompt": "fixture"}
            for request in (
                {**default, "mode": "single"},
                {**default, "mode": "rerun"},
                {**default, "mode": "single", "provider": ""},
                {**default, "mode": "batch", "provider": "minimax_h3",
                 "batch_shots": [{"provider": SEEDREAM_PROVIDER, "prompt": "fixture"}]},
            ):
                with self.subTest(mode=request["mode"], provider=request.get("provider")):
                    missing = client.post("/api/studio/jobs", json=request)
                    self.assertEqual(missing.status_code, 400)
                    self.assertIn("Studio 设置", missing.json()["detail"])
            submit.assert_not_called()
        self.transport.assert_not_called()

    def test_dry_run_works_without_credentials_and_settings_cannot_be_a_reference(self) -> None:
        with self.client() as client:
            payload = {"work_dir": str(self.root), "prompt": "fixture", "dry_run": True}
            self.assertEqual(self.wait_for_job(client, payload)["status"], "done")
            client.post("/api/settings", json={"volcengine_api_key": self.local_key}).raise_for_status()
            blocked = client.post("/api/studio/jobs", json={
                **payload, "ref_images": [str(self.settings_file)], "dry_run": False,
            })
            self.assertEqual(blocked.status_code, 400)
        self.transport.assert_not_called()

    def test_transparent_job_uses_local_then_batch_uses_environment_and_180_second_floor(self) -> None:
        def lowered_provider_timeout():
            config = load_provider_config()
            config["providers"][SEEDREAM_PROVIDER]["timeout_seconds"] = 65
            return config

        image = io.BytesIO()
        Image.new("RGBA", (3, 4)).save(image, format="PNG")
        self.transport.side_effect = None
        self.transport.return_value = {"data": [{"b64_json": base64.b64encode(image.getvalue()).decode()}]}
        os.environ["ARK_API_KEY"] = self.env_key
        payload = {
            "work_dir": str(self.root), "prompt": "fixture", "model": "doubao-seedream-5-5-261028",
            "size": "1280x1920", "transparent": True,
        }
        with self.client() as client, patch(
            "tools.studio_webui.app.load_provider_config", side_effect=lowered_provider_timeout,
        ):
            client.post("/api/settings", json={"volcengine_api_key": self.local_key}).raise_for_status()
            self.assertEqual(self.wait_for_job(client, payload)["status"], "done")
            client.post("/api/settings", json={"volcengine_api_key": ""}).raise_for_status()
            batch_job = self.wait_for_job(client, {**payload, "mode": "batch", "batch_shots": [
                {"shot_id": "batch_transparent", "prompt": "fixture", "provider": SEEDREAM_PROVIDER},
            ]})
            self.assertEqual(batch_job["status"], "done", batch_job.get("error"))
        self.assertEqual(self.transport.call_count, 2)
        for call, token in zip(self.transport.call_args_list, (self.local_key, self.env_key)):
            _, body, headers, _, timeout = call.args
            self.assertEqual(headers["Authorization"], f"Bearer {token}")
            self.assertEqual(body["background"], "transparent")
            self.assertEqual(timeout, 180)

    def test_upstream_key_echo_is_redacted_in_job_state(self) -> None:
        self.transport.side_effect = RuntimeError(f"fixture response: {self.local_key}")
        with self.client() as client:
            client.post("/api/settings", json={"volcengine_api_key": self.local_key}).raise_for_status()
            state = self.wait_for_job(client, {"work_dir": str(self.root), "prompt": "fixture"})
        self.assertEqual(state["status"], "error")
        self.assertNotIn(self.local_key, json.dumps(state))
        self.assertIn("****", state["error"])

    def test_starter_presets_link_provider_model_price_eta_and_ordered_slots(self) -> None:
        with self.client() as client:
            response = client.get("/api/presets")
            bootstrap = client.get("/api/studio/bootstrap")
        self.assertEqual(response.status_code, 200)
        data = response.json()
        self.assertEqual(data["default_provider"], SEEDREAM_PROVIDER)
        self.assertIn(SEEDREAM_PROVIDER, data["providers"])
        models = {model["id"]: model for model in data["models"]}
        recipes = {preset["id"]: preset for preset in data["presets"]}
        self.assertEqual(set(recipes), {"face_anchor", "fullbody_transparent", "life_photo", "life_photo_pro"})
        self.assertEqual([preset["unit_price_cny"] for preset in data["presets"]], [0.23, 0.3, 0.12, 0.23])
        self.assertEqual([preset["size"] for preset in data["presets"]], ["1536x1536", "1280x1920", "1920x1080", "1920x1080"])
        for preset in recipes.values():
            self.assertIn(preset["model"], models)
            self.assertEqual(preset["provider"], SEEDREAM_PROVIDER)
            self.assertEqual(preset["currency"], "CNY")
            self.assertTrue(preset["eta_text"])
            self.assertTrue(preset["prompt_template"])
            slot_count = 1 if preset["id"] == "face_anchor" else 2
            required_count = sum(1 for slot in preset["reference_slots"] if slot["required"])
            self.assertEqual([slot["position"] for slot in preset["reference_slots"]], list(range(1, slot_count + 1)))
            self.assertEqual(preset["use_builtin_style_anchor"], preset["id"] in ("face_anchor", "fullbody_transparent"))
            self.assertEqual(
                set(re.findall(r"图(\d+)", preset["prompt_without_style_anchor"])),
                {str(position) for position in range(1, required_count + 1)},
            )
            self.assertEqual(
                set(re.findall(r"图(\d+)", preset["prompt_template"])),
                {str(position) for position in range(1, required_count + 1 + preset["use_builtin_style_anchor"])},
            )
        transparent = recipes["fullbody_transparent"]
        self.assertTrue(transparent["transparent"])
        self.assertTrue(models[transparent["model"]]["supports_transparent"])
        self.assertEqual((transparent["eta_min_sec"], transparent["eta_max_sec"]), (60, 90))
        self.assertEqual([slot["id"] for slot in transparent["reference_slots"]], ["face_anchor", "outfit_ref"])
        self.assertEqual([slot["required"] for slot in transparent["reference_slots"]], [True, False])
        self.assertEqual([slot["id"] for slot in recipes["life_photo"]["reference_slots"]],
                         ["fullbody_transparent", "scene_plate"])
        self.assertEqual([slot["id"] for slot in recipes["life_photo_pro"]["reference_slots"]],
                         ["draft_or_character", "scene_or_constraint"])
        self.assertEqual(bootstrap.json()["presets"][0]["id"], "stage_1")
        self.transport.assert_not_called()

    @staticmethod
    def image_bytes(color: str) -> bytes:
        stream = io.BytesIO()
        Image.new("RGB", (4, 5), color).save(stream, format="PNG")
        return stream.getvalue()

    def test_starter_jobs_append_public_anchor_in_order_and_match_prompt_numbers(self) -> None:
        os.environ["ARK_API_KEY"] = self.env_key
        identity = self.root / "identity.png"
        scene = self.root / "scene.png"
        identity.write_bytes(self.image_bytes("red"))
        scene.write_bytes(self.image_bytes("blue"))
        with self.client() as client:
            self.transport.side_effect = None
            self.transport.return_value = {"data": [{"b64_json": base64.b64encode(identity.read_bytes()).decode()}]}
            presets = {item["id"]: item for item in client.get("/api/presets").json()["presets"]}
            for preset_id, enabled, refs in (
                ("face_anchor", True, [identity]),
                ("face_anchor", False, [identity]),
                ("fullbody_transparent", True, [identity]),
                ("fullbody_transparent", False, [identity]),
                ("life_photo", True, [identity, scene]),
            ):
                with self.subTest(preset=preset_id, style=enabled):
                    preset = presets[preset_id]
                    req = {
                        "work_dir": str(self.root / preset_id), "preset_id": preset_id,
                        "ref_images": [str(path) for path in refs], "prompt": preset["prompt_template"],
                        **{key: preset[key] for key in ("model", "size", "transparent", "scene_tag")},
                    }
                    if not enabled:
                        req["use_builtin_style_anchor"] = False
                    self.assertEqual(self.wait_for_job(client, req)["status"], "done")
                    body = self.transport.call_args.args[1]
                    actual = body["image"] if isinstance(body["image"], list) else [body["image"]]
                    expected = [path.read_bytes() for path in refs]
                    if enabled and preset["use_builtin_style_anchor"]:
                        expected.append(BUILTIN_STYLE_ANCHOR.read_bytes())
                    self.assertEqual([base64.b64decode(ref.split(",", 1)[1]) for ref in actual], expected)
                    self.assertEqual(
                        set(re.findall(r"图(\d+)", body["prompt"])),
                        {str(index) for index in range(1, len(expected) + 1)},
                    )
            rejected = client.post("/api/studio/jobs", json={
                "work_dir": str(self.root), "preset_id": "life_photo", "ref_images": [str(identity)], "dry_run": True,
            })
            self.assertEqual(rejected.status_code, 400)
            dangling = client.post("/api/studio/jobs", json={
                "work_dir": str(self.root), "preset_id": "face_anchor", "ref_images": [str(identity)],
                "prompt": "保留图3中的发饰", "dry_run": True,
            })
            self.assertEqual(dangling.status_code, 400)
        self.assertEqual(self.transport.call_count, 5)

    def test_new_shots_never_overwrite_existing_and_rerun_updates_gallery_revision(self) -> None:
        os.environ["ARK_API_KEY"] = self.env_key
        old = self.image_bytes("red")
        new = self.image_bytes("blue")
        rerun = self.image_bytes("green")
        existing = self.root / "shot_01.png"
        existing.write_bytes(old)
        self.transport.side_effect = [
            {"data": [{"b64_json": base64.b64encode(value).decode()}]} for value in (new, rerun)
        ]
        with self.client() as client:
            gallery = lambda: client.get("/api/studio/gallery", params={"work_dir": str(self.root)}).json()
            old_card = gallery()["items"][0]
            self.assertFalse(old_card["transparent"])
            self.assertEqual(gallery()["next_shot_id"], "shot_02")
            payload = {"work_dir": str(self.root), "shot_id": "shot_01", "prompt": "fixture"}
            next_job = self.wait_for_job(client, payload)
            self.assertEqual(next_job["result"]["shot_id"], "shot_02")
            self.assertEqual(existing.read_bytes(), old)
            self.assertEqual((self.root / "shot_02.png").read_bytes(), new)
            self.assertEqual(gallery()["next_shot_id"], "shot_03")
            replace_job = self.wait_for_job(client, {**payload, "mode": "rerun"})
            self.assertEqual(replace_job["result"]["shot_id"], "shot_01")
            update = next(item for item in gallery()["items"] if item["shot_id"] == "shot_01")
            self.assertNotEqual(update["url"], old_card["url"])
            self.assertIn("&t=", update["url"])
            self.assertEqual(client.get(update["url"]).content, rerun)
            self.assertFalse(update["transparent"])

    def test_nested_rerun_uses_original_path_and_ordered_references(self) -> None:
        os.environ["ARK_API_KEY"] = self.env_key
        base = {"work_dir": str(self.root)}
        first_ref, second_ref = self.root / "face.png", self.root / "scene.png"
        first_ref.write_bytes(self.image_bytes("red"))
        second_ref.write_bytes(self.image_bytes("blue"))
        original = "home/day/casual/life.png"
        first = self.image_bytes("white")
        replacement = self.image_bytes("green")
        variant = self.image_bytes("yellow")
        self.transport.side_effect = [
            {"data": [{"b64_json": base64.b64encode(image).decode()}]}
            for image in (first, replacement, variant)
        ]
        with self.client() as client:
            created = self.wait_for_job(client, {**base, "mode": "batch", "batch_shots": [{
                "shot_id": "life", "target_filename": original, "prompt": "first",
                "ref_images": [str(first_ref), str(second_ref)],
            }]})
            self.assertEqual(created["status"], "done")
            other = self.root / "life.png"
            other.write_bytes(first)
            request = {**base, "mode": "rerun", "shot_id": "life", "rerun_output": original, "prompt": "rerun"}
            quote = client.post("/api/studio/estimate", json=request).json()
            self.assertEqual(quote["breakdown"][0]["output_rel_path"], original)
            self.assertEqual(self.wait_for_job(client, {**request, "plan_id": quote["plan_id"]})["status"], "done")
            self.assertEqual(other.read_bytes(), first)
            self.assertEqual((self.root / original).read_bytes(), replacement)
            self.assertEqual(self.transport.call_args_list[0].args[1]["image"], self.transport.call_args_list[1].args[1]["image"])
            request["as_new_version"] = True
            self.assertEqual(self.wait_for_job(client, request)["result"]["shot_id"], "life_v2")
            self.assertEqual((self.root / original).read_bytes(), replacement)
            self.assertEqual((self.root / "home/day/casual/life_v2.png").read_bytes(), variant)

    def test_quote_and_resume_preserve_original_version_and_bind_reference_content(self) -> None:
        os.environ["ARK_API_KEY"] = self.env_key
        ref = self.root / "source.png"
        ref.write_bytes(self.image_bytes("red"))
        self.transport.side_effect = None
        self.transport.return_value = {"data": [{"b64_json": base64.b64encode(self.image_bytes("white")).decode()}]}
        shot = {"shot_id": "life", "prompt": "first", "scene_tag": "sofa", "ref_images": [str(ref)]}
        payload = {"mode": "batch", "work_dir": str(self.root), "batch_shots": [shot]}
        with self.client() as client:
            def quote():
                return client.post("/api/studio/estimate", json=payload).json()

            self.assertEqual(self.wait_for_job(client, {**payload, "plan_id": quote()["plan_id"]})["status"], "done")
            after = quote()
            self.assertEqual((after["count"], after["skipped"], after["total_cny"]), (0, 1, 0.0))
            self.assertEqual(self.wait_for_job(client, {**payload, "plan_id": after["plan_id"]})["completed"], 1)
            self.transport.assert_called_once()
            ref.write_bytes(self.image_bytes("blue"))
            changed_ref = quote()
            self.assertEqual(changed_ref["breakdown"][0]["action"], "new_version")
            rejected = client.post("/api/studio/jobs", json={**payload, "plan_id": after["plan_id"]})
            self.assertEqual(rejected.status_code, 409)
            shot.update(prompt="revision", scene_tag="desk")
            changed_prompt = quote()
            self.assertNotEqual(changed_prompt["plan_id"], changed_ref["plan_id"])
            self.assertEqual(self.wait_for_job(client, {**payload, "plan_id": changed_prompt["plan_id"]})["status"], "done")
            self.assertEqual(quote()["count"], 0)
            client.post("/api/studio/gallery/rebuild", json={"work_dir": str(self.root)}).raise_for_status()
            rows = json.loads((self.root / "batch_manifest.json").read_text(encoding="utf-8"))["shots"]
            self.assertEqual([(row["shot_id"], row["prompt"], row["scene_tag"]) for row in rows], [
                ("life", "first", "sofa"), ("life_v2", "revision", "desk"),
            ])
            # An external replacement is never adopted as a match by rebuilding the archive.
            (self.root / "life_v2.png").write_bytes(self.image_bytes("black"))
            client.post("/api/studio/gallery/rebuild", json={"work_dir": str(self.root)}).raise_for_status()
            self.assertEqual(quote()["breakdown"][0]["output_shot_id"], "life_v3")

    def test_response_loss_replays_persisted_job_before_checking_new_plan(self) -> None:
        os.environ["ARK_API_KEY"] = self.env_key
        self.transport.side_effect = None
        self.transport.return_value = {"data": [{"b64_json": base64.b64encode(self.image_bytes("white")).decode()}]}
        payload = {"work_dir": str(self.root), "prompt": "once"}
        headers = {"Idempotency-Key": "confirmed-job"}
        with self.client() as client:
            estimate = client.post("/api/studio/estimate", json=payload).json()
            payload["plan_id"] = estimate["plan_id"]
            url = "/api/studio/jobs"
            with ThreadPoolExecutor(max_workers=2) as executor:
                responses = list(executor.map(lambda _: client.post(url, json=payload, headers=headers), range(2)))
            first, second = [response.raise_for_status().json() for response in responses]
            self.assertEqual(first["job_id"], second["job_id"])
            self.assertEqual(sum(bool(body.get("replayed")) for body in (first, second)), 1)
            path = f"{url}/{first['job_id']}"
            self.assertEqual(self.read_job(client, path)["status"], "done")
            self.assertEqual(client.post(url, json={**payload, "prompt": "other"}, headers=headers).status_code, 409)
        with self.client() as restarted:
            replay = restarted.post(url, json=payload, headers=headers).raise_for_status().json()
            self.assertEqual(replay["job_id"], first["job_id"])
            self.assertTrue(replay["replayed"])
            self.assertEqual(restarted.get(path).json()["job"]["status"], "done")
        self.transport.assert_called_once()

    def test_partial_batch_is_checkpointed_and_resumes_alongside_other_archive_writers(self) -> None:
        os.environ["ARK_API_KEY"] = self.env_key
        entered_second, fail_second = Event(), Event()
        image_response = {"data": [{"b64_json": base64.b64encode(self.image_bytes("white")).decode()}]}

        def provider(_url, body, *_args):
            if body["prompt"] == "second":
                entered_second.set()
                if not fail_second.wait(5):
                    raise AssertionError("Timed out waiting for checkpoint verification")
                raise RuntimeError("second failed")
            return image_response

        self.transport.side_effect = provider
        payload = {"work_dir": str(self.root), "mode": "batch", "batch_shots": [
            {"shot_id": "first", "prompt": "first"}, {"shot_id": "second", "prompt": "second"},
        ]}
        with self.client() as client:
            url = "/api/studio/jobs"
            job = client.post(url, json=payload).raise_for_status().json()
            path = f"{url}/{job['job_id']}"
            try:
                self.assertTrue(entered_second.wait(5))
                self.assertEqual(client.get(path).json()["job"]["completed"], 1)
                report = client.post("/api/studio/gallery/rebuild", json={"work_dir": str(self.root)})
                self.assertEqual(report.raise_for_status().json()["total"], 1)
                other = client.post(url, json={"work_dir": str(self.root), "shot_id": "other", "prompt": "other"})
                other_path = f"{url}/{other.raise_for_status().json()['job_id']}"
            finally:
                fail_second.set()
            self.assertEqual(self.read_job(client, path)["completed"], 1)
            self.assertEqual(self.read_job(client, other_path)["status"], "done")
            self.transport.side_effect = None
            self.transport.return_value = image_response
            quote = client.post("/api/studio/estimate", json=payload).json()
            self.assertEqual((quote["count"], quote["skipped"]), (1, 1))
            self.assertEqual(self.wait_for_job(client, {**payload, "plan_id": quote["plan_id"]})["status"], "done")
        archive = json.loads((self.root / "batch_manifest.json").read_text(encoding="utf-8"))
        self.assertEqual({shot["shot_id"] for shot in archive["shots"]}, {"first", "second", "other"})
        self.assertEqual([call.args[1]["prompt"] for call in self.transport.call_args_list], ["first", "second", "other", "second"])

    def test_builtin_scenes_list_preview_and_dry_run_life_photo(self) -> None:
        with self.client() as client:
            scenes_resp = client.get("/api/studio/scenes")
            self.assertEqual(scenes_resp.status_code, 200)
            scenes = scenes_resp.json()["scenes"]
            self.assertGreaterEqual(len(scenes), 3)
            first = scenes[0]
            self.assertIn("id", first)
            self.assertIn("name", first)
            self.assertEqual(first["preview_url"], f"/api/studio/scenes/{first['id']}/file")

            file_resp = client.get(first["preview_url"])
            self.assertEqual(file_resp.status_code, 200)
            self.assertTrue(file_resp.headers["content-type"].startswith("image/"))

            ref1 = self.root / "char.png"
            Image.new("RGBA", (2, 2), (255, 0, 0, 255)).save(ref1)
            job = self.wait_for_job(client, {
                "mode": "single",
                "preset_id": "life_photo",
                "work_dir": str(self.root),
                "dry_run": True,
                "ref_images": [str(ref1), f"builtin_scene:{first['id']}"],
                "prompt": "角色在客厅沙发休息",
            })
            self.assertEqual(job["status"], "done", job)

            outfits_resp = client.get("/api/studio/outfits")
            self.assertEqual(outfits_resp.status_code, 200)
            outfits = outfits_resp.json()["outfits"]
            self.assertGreaterEqual(len(outfits), 3)
            outfit_file = client.get(outfits[0]["preview_url"])
            self.assertEqual(outfit_file.status_code, 200)
            outfit_job = self.wait_for_job(client, {
                "mode": "single",
                "preset_id": "fullbody_transparent",
                "work_dir": str(self.root),
                "dry_run": True,
                "ref_images": [str(ref1), f"builtin_outfit:{outfits[0]['id']}"],
                "prompt": "严格保持图1正脸，全身站姿透明底",
            })
            self.assertEqual(outfit_job["status"], "done", outfit_job)

    def wait_for_job(self, client: TestClient, payload: dict) -> dict:
        response = client.post("/api/studio/jobs", json=payload)
        self.assertEqual(response.status_code, 200, response.text)
        return self.read_job(client, f"/api/studio/jobs/{response.json()['job_id']}")

    def read_job(self, client: TestClient, path: str) -> dict:
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            state = client.get(path).json()["job"]
            if state["status"] in ("done", "error"):
                return state
            time.sleep(0.02)
        self.fail("Studio job did not finish")
