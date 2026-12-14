"""Run the production Studio endpoints with an offline, non-default channel."""
from __future__ import annotations

from contextlib import ExitStack
from dataclasses import replace
import json
import os
from pathlib import Path
from tempfile import TemporaryDirectory
import time
import unittest
from unittest.mock import patch

from fastapi.testclient import TestClient
from PIL import Image

from core.image_gen.archive import read_archive_records
from core.image_gen.base import BaseImageProvider, ImageGenResult
from core.image_gen.registry import PROVIDER_CLASSES
from tools.studio_gen import stable_digest
from tools.studio_webui.app import create_app
from tools.studio_webui.catalog import StudioChannel, StudioModel
from tools.studio_webui.settings import effective_key, save_key


class OfflineProvider(BaseImageProvider):
    provider_name = "offline"

    def _generate_impl(self, *, prompt, output_path, dry_run, **kwargs):
        if not dry_run:
            if self.config["api_key"] != "offline-secret":
                raise AssertionError("Wrong channel key")
            if prompt == "fail":
                raise RuntimeError("invalid key " + self.config["api_key"])
            Image.new("RGBA", (32, 32), "blue").save(output_path, format="PNG")
        return ImageGenResult(True, self.provider_name, self.model, output_path, dry_run=dry_run)


CHANNEL = StudioChannel(
    id="local-test", provider=OfflineProvider.provider_name, label="Offline Studio", key_env="OFFLINE_TEST_KEY",
    models=(StudioModel("paper", "Paper", (2, 5), max_refs=1),
            StudioModel("ink", "Ink", (3, 7), (8, 12), max_refs=2)),
    stage_models={"stage_1": "ink", "stage_2": "ink", "stage_3b": "ink", "stage_4": "ink"},
)
CONFIG = {"channels": {CHANNEL.id: {"unit_price_usd": 0.0125}}}


class TestStudioChannels(unittest.TestCase):
    def setUp(self):
        stack = ExitStack()
        self.addCleanup(stack.close)
        self.root = Path(stack.enter_context(TemporaryDirectory()))
        self.settings = self.root / "settings.json"
        save_key(self.settings, "legacy-secret")
        stack.enter_context(patch.dict(os.environ, {CHANNEL.key_env: "", "ARK_API_KEY": "wrong-env"}))
        stack.enter_context(patch.dict(PROVIDER_CLASSES, {CHANNEL.provider: OfflineProvider}))
        stack.enter_context(patch("tools.studio_webui.app.load_provider_config", return_value=CONFIG))
        self.client = stack.enter_context(TestClient(create_app(
            default_work_dir=self.root, settings_path=self.settings, channel=CHANNEL,
        )))

    def job(self, payload):
        request = {"work_dir": str(self.root), **payload}
        estimate = self.client.post("/api/studio/estimate", json=request).json()
        self.assertTrue(estimate["ok"], estimate)
        request["plan_id"] = estimate["plan_id"]
        response = self.client.post("/api/studio/jobs", json=request)
        self.assertEqual(response.status_code, 200, response.text)
        url = "/api/studio/jobs/" + response.json()["job_id"]
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            job = self.client.get(url).json()["job"]
            if job["status"] in ("done", "error"):
                self.assertNotIn("offline-secret", json.dumps(job))
                return job
            time.sleep(0.02)
        self.fail("Studio job timed out")

    def test_channel_credentials_are_isolated_and_masked(self):
        settings = "/api/settings"
        self.assertFalse(self.client.get(settings).json()["has_api_key"])
        for invalid in ({"volcengine_api_key": "wrong"}, {"channel": "other", "api_key": "wrong"}):
            self.assertEqual(self.client.post(settings, json=invalid).status_code, 400)
        saved = self.client.post(settings, json={"api_key": "offline-secret", "channel": CHANNEL.id})
        self.assertEqual(saved.json()["api_key_masked"], "****cret")
        self.assertFalse(self.client.get("/api/studio/bootstrap").json()["has_ark_key"])
        failed = self.job({"prompt": "fail"})
        self.assertEqual(failed["status"], "error")
        self.assertIn("****", failed["error"])
        with patch.dict(os.environ, {CHANNEL.key_env: "test-env"}):
            self.assertEqual(self.client.post(settings, json={"api_key": ""}).json()["source"], "env")
        self.assertEqual(effective_key(self.settings, "ARK_API_KEY"), ("legacy-secret", "local_file"))

    def test_catalog_and_capability_limits_apply_to_previews_and_jobs(self):
        data = self.client.get("/api/presets").json()
        self.assertEqual(data["providers"], ["offline"])
        self.assertEqual(data["channel"]["id"], CHANNEL.id)
        self.assertFalse(data["models"][0]["supports_multi_reference"])
        self.assertTrue(data["models"][1]["supports_transparent"])
        recipe = next(r for r in data["presets"] if r["id"] == "fullbody_transparent")
        self.assertEqual((recipe["model"], recipe["eta_max_sec"], recipe["unit_price_usd"]), ("ink", 12, 0.0125))
        quote = self.client.post("/api/studio/estimate", json={"model": "ink", "transparent": True}).json()
        self.assertEqual((quote["currency"], quote["total_usd"], quote["eta_max_sec"]), ("USD", 0.0125, 12))
        default_quote = self.client.post("/api/studio/estimate", json={"preset_id": recipe["id"]}).json()
        self.assertEqual(default_quote, quote)
        for invalid in ({"transparent": True}, {"ref_count": 2}, {"model": "unknown"}, {"channel": "elsewhere"}):
            self.assertFalse(self.client.post("/api/studio/estimate", json=invalid).json()["ok"])
        ref = self.root / "ref.png"
        Image.new("RGB", (16, 16)).save(ref)
        request = {"preset_id": recipe["id"], "ref_images": [str(ref)] * 2, "work_dir": str(self.root)}
        rejected = self.client.post("/api/studio/jobs", json={**request, "dry_run": True})
        self.assertIn("最多支持 2 张", rejected.json()["detail"])
        quote = self.client.post("/api/studio/estimate", json={**request, "ref_images": [str(ref)]}).json()
        self.assertEqual(quote["breakdown"][0]["model"], "ink")
        self.assertTrue(quote["breakdown"][0]["transparent"])

    def test_batch_resume_rerun_and_archive_use_original_channel_and_usd(self):
        save_key(self.settings, "offline-secret", CHANNEL.id)
        batch = {"mode": "batch", "batch_shots": [
            {"shot_id": "a", "prompt": "first", "model": "ink", "channel": CHANNEL.id},
            {"shot_id": "b", "prompt": "second"},
        ]}
        job = self.job(batch)
        self.assertEqual(job["status"], "done", job)
        self.assertEqual(job["result"]["summary"]["total_cost_usd"], 0.025)
        rows = read_archive_records(self.root)
        self.assertEqual({r["model"] for r in rows}, {"ink", "paper"})
        for row in rows:
            self.assertEqual((row["channel"], row["currency"], row["estimated_cost_usd"]), (CHANNEL.id, "USD", 0.0125))
        self.assertTrue(any("USD 0.0125" in page.read_text(encoding="utf-8") for page in self.root.glob("*.html")))
        rerun = {"mode": "rerun", "shot_id": "a", "prompt": "updated", "as_new_version": True}
        result = self.job(rerun)["result"]
        self.assertEqual((result["result"]["model"], result["result"]["currency"]), ("ink", "USD"))
        save_key(self.settings, "", CHANNEL.id)
        self.assertEqual(self.job(batch)["result"]["summary"]["skipped_resume"], 2)

    def test_pre_channel_manifest_resumes_only_on_original_provider(self):
        # A legacy default channel shared its ID with the driver. An alias must not reuse its output.
        legacy = replace(CHANNEL, id=CHANNEL.provider)
        save_key(self.settings, "offline-secret", legacy.id)
        batch = {"mode": "batch", "batch_shots": [{"shot_id": "old", "prompt": "original", "model": "ink"}]}
        with TestClient(create_app(
            default_work_dir=self.root, settings_path=self.settings, channel=legacy,
        )) as client, patch.object(self, "client", client):
            self.assertEqual(self.job(batch)["status"], "done")
            row, = read_archive_records(self.root)
            del row["channel"]
            row["generation_fingerprint"] = stable_digest({key: row[key] for key in (
                "prompt", "ref_sha256", "provider", "model", "size", "transparent", "shot_mode", "scene_tag",
            )})
            (self.root / "batch_manifest.json").write_text(json.dumps({"shots": [row]}), encoding="utf-8")
            self.assertEqual(self.job(batch)["result"]["summary"]["skipped_resume"], 1)
            rerun = {"mode": "rerun", "shot_id": "old", "prompt": "edit", "work_dir": str(self.root)}
            quote = client.post("/api/studio/estimate", json=rerun).json()
            self.assertEqual(quote["breakdown"][0]["model"], "ink")
        self.assertFalse(self.client.post("/api/studio/estimate", json=rerun).json()["ok"])
        alias = self.client.post("/api/studio/estimate", json={**batch, "work_dir": str(self.root)}).json()
        self.assertEqual(alias["breakdown"][0]["action"], "new_version")

    def test_reject_disabled_routes_before_queuing_even_with_active_override(self):
        base = {"work_dir": str(self.root), "dry_run": True, "provider": "offline", "channel": CHANNEL.id}
        for wrong in ({"provider": "minimax_h3"}, {"channel": "other"}, {"model": "missing"}):
            request = {**base, "mode": "batch", "batch_shots": [{"prompt": "ok"}, {"prompt": "bad", **wrong}]}
            self.assertFalse(self.client.post("/api/studio/estimate", json=request).json()["ok"])
            self.assertEqual(self.client.post("/api/studio/jobs", json=request).status_code, 400)
            row = {"shot_id": "a", "output_rel_path": "a.png", "model": "ink", "channel": CHANNEL.id, **wrong}
            (self.root / "batch_manifest.json").write_text(json.dumps({"shots": [row]}), encoding="utf-8")
            rerun = {**base, "mode": "rerun", "shot_id": "a", "prompt": "updated", "model": "paper"}
            self.assertEqual(self.client.post("/api/studio/jobs", json=rerun).status_code, 400)
        self.assertFalse((self.root / "_jobs").exists())
