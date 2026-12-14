"""Offline unit tests for core.image_gen providers, proxy isolation, manual handoff, and studio_gen CLI."""
from __future__ import annotations

import base64
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from core.image_gen import (  # noqa: E402
    ManualHandoffProvider,
    create_provider,
    encode_image_to_data_uri,
    estimate_batch,
    generate_image,
    post_json,
)
from core.image_gen import archive as studio_archive  # noqa: E402
from core.image_gen.archive import rebuild_archive  # noqa: E402
from tools import studio_gen  # noqa: E402

PNG_BYTES = base64.b64decode(
    b"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII="
)
PNG_B64 = base64.b64encode(PNG_BYTES).decode("ascii")


class TestImageGen(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = Path(self._tmp.name)
        self.ref1 = self.root / "ref1.png"
        self.ref2 = self.root / "ref2.png"
        self.ref1.write_bytes(PNG_BYTES)
        self.ref2.write_bytes(PNG_BYTES)

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def test_encode_image_to_data_uri(self) -> None:
        uri = encode_image_to_data_uri(self.ref1)
        self.assertTrue(uri.startswith("data:image/png;base64,"))

    def test_direct_proxy_mode_uses_empty_proxy_handler(self) -> None:
        fake_resp = mock.MagicMock()
        fake_resp.read.return_value = b'{"ok": true}'
        fake_resp.__enter__.return_value = fake_resp
        fake_opener = mock.MagicMock()
        fake_opener.open.return_value = fake_resp

        with mock.patch("urllib.request.build_opener", return_value=fake_opener) as build_mock:
            res = post_json("https://ark.cn-beijing.volces.com/api/v3/images/generations", {"a": 1}, {}, proxy_mode="direct")
            self.assertEqual(res, {"ok": True})
            args, _ = build_mock.call_args
            self.assertEqual(len(args), 1)
            self.assertEqual(args[0].proxies, {})

    def test_volcengine_seedream_mock_generation(self) -> None:
        captured: dict = {}

        def fake_post(url: str, payload: dict, headers: dict, proxy_mode: str, timeout: float) -> dict:
            captured["url"] = url
            captured["payload"] = payload
            captured["headers"] = headers
            captured["proxy_mode"] = proxy_mode
            return {"data": [{"b64_json": PNG_B64}]}

        out_file = self.root / "out" / "seedream.png"
        with mock.patch.dict(os.environ, {"ARK_API_KEY": "test-ark-key"}):
            res = generate_image(
                "anime portrait at desk",
                ref_images=[self.ref1, self.ref2],
                output_path=out_file,
                provider="volcengine_seedream",
                http_post=fake_post,
            )

        self.assertTrue(res.ok)
        self.assertTrue(out_file.is_file())
        self.assertEqual(captured["proxy_mode"], "direct")
        self.assertIn("ark.cn-beijing.volces.com", captured["url"])
        self.assertIs(captured["payload"]["watermark"], False)
        self.assertEqual(len(captured["payload"]["image"]), 2)
        self.assertTrue(captured["payload"]["image"][0].startswith("data:image/"))

    def test_minimax_h3_mock_generation(self) -> None:
        captured: dict = {}

        def fake_post(url: str, payload: dict, headers: dict, proxy_mode: str, timeout: float) -> dict:
            captured["url"] = url
            captured["payload"] = payload
            captured["proxy_mode"] = proxy_mode
            return {"data": [{"b64_json": PNG_B64}]}

        out_file = self.root / "out" / "minimax.png"
        with mock.patch.dict(os.environ, {"MINIMAX_API_KEY": "test-mm-key"}):
            res = generate_image(
                "cozy kitchen tea",
                ref_images=[self.ref1],
                output_path=out_file,
                provider="minimax_h3",
                http_post=fake_post,
            )

        self.assertTrue(res.ok)
        self.assertTrue(out_file.is_file())
        self.assertEqual(captured["proxy_mode"], "direct")
        self.assertEqual(len(captured["payload"]["subject_reference"]), 1)

    def test_openai_rejects_deprecated_models_and_supports_transparent(self) -> None:
        with self.assertRaises(ValueError):
            create_provider(
                "openai_gpt_image",
                config={"default_provider": "openai_gpt_image", "providers": {"openai_gpt_image": {"model": "gpt-image-1.5"}}},
            )

        captured: dict = {}

        def fake_post(url: str, payload: dict, headers: dict, proxy_mode: str, timeout: float) -> dict:
            captured["payload"] = payload
            return {"data": [{"b64_json": PNG_B64}]}

        out_file = self.root / "out" / "openai.png"
        with mock.patch.dict(os.environ, {"OPENAI_API_KEY": "test-oa-key"}):
            res = generate_image(
                "full body standing pose",
                ref_images=[self.ref1, self.ref2],
                output_path=out_file,
                provider="openai_gpt_image",
                transparent=True,
                http_post=fake_post,
            )
        self.assertTrue(res.ok)
        self.assertEqual(captured["payload"]["model"], "gpt-image-2.6-flare")
        self.assertEqual(captured["payload"]["background"], "transparent")

    def test_manual_handoff_export_and_verify(self) -> None:
        handoff_dir = self.root / "handoff"
        target_img = handoff_dir / "shot_01.png"
        res = generate_image(
            "window morning coffee",
            ref_images=[self.ref1, self.ref2],
            output_path=target_img,
            provider="manual_handoff",
            handoff_dir=handoff_dir,
        )
        self.assertTrue(res.ok)
        self.assertEqual(res.estimated_cost_cny, 0.0)
        manifest_path = Path(res.metadata["handoff_manifest"])
        md_path = Path(res.metadata["handoff_markdown"])
        self.assertTrue(manifest_path.is_file())
        self.assertTrue(md_path.is_file())

        before = ManualHandoffProvider.verify_handoff_outputs(manifest_path)
        self.assertFalse(before["ok"])
        self.assertEqual(len(before["missing"]), 1)

        target_img.write_bytes(PNG_BYTES)
        after = ManualHandoffProvider.verify_handoff_outputs(manifest_path)
        self.assertTrue(after["ok"])
        self.assertEqual(len(after["present"]), 1)

    def test_estimate_batch_and_cli_estimate_only(self) -> None:
        est_flash = estimate_batch(5, provider="volcengine_seedream", model="doubao-seedream-5-0-flash-260915", size="2048x2048", ref_count=3)
        self.assertEqual(est_flash["count"], 5)
        self.assertEqual(est_flash["total_cny"], 0.6)
        self.assertEqual(est_flash["warnings"], [])  # flash never triggers 2.61M jump warning

        est_pro = estimate_batch(2, provider="volcengine_seedream", model="doubao-seedream-5-0-pro-260628", size="1920x1080", ref_count=2)
        self.assertEqual(est_pro["total_cny"], 0.6)
        self.assertEqual(est_pro["warnings"], [])

        est_pro_hi = estimate_batch(1, provider="volcengine_seedream", model="doubao-seedream-5-0-pro-260628", size="2048x2048", ref_count=2)
        self.assertEqual(est_pro_hi["tier_multiplier"], 2.0)
        self.assertEqual(est_pro_hi["total_cny"], 0.6)
        self.assertTrue(any("2.61M" in w for w in est_pro_hi["warnings"]))

        est_55_std = estimate_batch(1, provider="volcengine_seedream", model="doubao-seedream-5-5-261028", size="1536x1536", transparent=False, ref_count=2)
        self.assertEqual(est_55_std["total_cny"], 0.23)

        est_55_trans = estimate_batch(1, provider="volcengine_seedream", model="doubao-seedream-5-5-261028", size="1280x1920", transparent=True, ref_count=2)
        self.assertEqual(est_55_trans["total_cny"], 0.3)

        rc = studio_gen.main(["--provider", "manual_handoff", "--estimate-only", "--count", "3"])
        self.assertEqual(rc, 0)

    def test_seedream_transparent_guard_and_pixel_range(self) -> None:
        with self.assertRaises(ValueError):
            generate_image(
                "transparent test",
                provider="volcengine_seedream",
                model="doubao-seedream-5-0-flash-260915",
                transparent=True,
                dry_run=True,
            )
        with self.assertRaises(ValueError):
            generate_image(
                "transparent test",
                provider="volcengine_seedream",
                model="doubao-seedream-5-0-pro-260628",
                transparent=True,
                dry_run=True,
            )
        with self.assertRaises(ValueError):
            generate_image(
                "too small",
                provider="volcengine_seedream",
                model="doubao-seedream-5-5-261028",
                size="512x512",
                dry_run=True,
            )

        captured: dict = {}

        def fake_post(url: str, payload: dict, headers: dict, proxy_mode: str, timeout: float) -> dict:
            captured["payload"] = payload
            return {"data": [{"b64_json": PNG_B64}]}

        out_file = self.root / "out" / "seedream55.png"
        with mock.patch.dict(os.environ, {"ARK_API_KEY": "test-ark-key"}):
            res = generate_image(
                "portrait transparent",
                ref_images=[self.ref1, self.ref2],
                output_path=out_file,
                provider="volcengine_seedream",
                model="doubao-seedream-5-5-261028",
                size="1536x1536",
                transparent=True,
                http_post=fake_post,
            )
        self.assertTrue(res.ok)
        self.assertEqual(captured["payload"]["background"], "transparent")
        self.assertEqual(captured["payload"]["output_format"], "png")
        self.assertIs(captured["payload"]["watermark"], False)

    def test_batch_resume_only_rework_and_rebuild_archive(self) -> None:
        batch_dir = self.root / "batch_run"
        shotlist = self.root / "shotlist.json"
        shotlist.write_text(
            json.dumps(
                {
                    "shots": [
                        {
                            "shot_id": "shot_01",
                            "shot_mode": "fixed_plate",
                            "scene_tag": "desk",
                            "target_filename": "home/day/01_casual/shot_01.png",
                            "ref_images": [str(self.ref1), str(self.ref2)],
                            "prompt": "at wooden desk",
                        },
                        {
                            "shot_id": "shot_02",
                            "shot_mode": "same_room_reangle",
                            "scene_tag": "kitchen",
                            "target_filename": "home/evening/01_casual/shot_02.png",
                            "ref_images": [str(self.ref1), str(self.ref2)],
                            "prompt": "making tea in kitchen",
                        },
                        {
                            "shot_id": "shot_03",
                            "shot_mode": "same_room_reangle",
                            "scene_tag": "window_outdoor",
                            "target_filename": "home/day/01_casual/shot_03.png",
                            "ref_images": [str(self.ref1), str(self.ref2)],
                            "prompt": "looking out window",
                        },
                    ]
                },
                ensure_ascii=False,
                indent=2,
            ),
            encoding="utf-8",
        )

        calls: list[str] = []

        def fake_post(url: str, payload: dict, headers: dict, proxy_mode: str, timeout: float) -> dict:
            calls.append(payload["prompt"])
            return {"data": [{"b64_json": PNG_B64}]}

        with mock.patch.dict(os.environ, {"ARK_API_KEY": "test-ark-key"}):
            s1 = studio_gen.run_batch(
                batch_path=shotlist,
                out_dir=batch_dir,
                provider_name="volcengine_seedream",
                http_post=fake_post,
            )
            self.assertEqual(s1["executed"], 3)
            self.assertEqual(s1["skipped_resume"], 0)
            self.assertTrue(any("fixed_plate" in p for p in calls))
            self.assertTrue(any("same_room_reangle" in p for p in calls))
            self.assertTrue((batch_dir / "batch_manifest.json").is_file())
            self.assertTrue((batch_dir / "generation_log.jsonl").is_file())
            self.assertTrue((batch_dir / "gallery.html").is_file())
            self.assertTrue((batch_dir / "contact_sheet.png").is_file())

            # Resume skips all 3 valid files
            s2 = studio_gen.run_batch(
                batch_path=shotlist,
                out_dir=batch_dir,
                provider_name="volcengine_seedream",
                resume=True,
                http_post=fake_post,
            )
            self.assertEqual(s2["executed"], 0)
            self.assertEqual(s2["skipped_resume"], 3)

            # --only shot_02 --force reruns only shot_02
            s3 = studio_gen.run_batch(
                batch_path=shotlist,
                out_dir=batch_dir,
                provider_name="volcengine_seedream",
                only_ids={"shot_02"},
                force=True,
                http_post=fake_post,
            )
            self.assertEqual(s3["executed"], 1)

        arch = rebuild_archive(batch_dir, scan_assets=True)
        self.assertTrue(arch["ok"])
        self.assertEqual(arch["valid_count"], 3)
        self.assertEqual(arch["asset_manifest_count"], 3)

    def test_mixed_batch_per_shot_overrides_and_estimate_only(self) -> None:
        import io
        from contextlib import redirect_stdout

        shotlist = self.root / "mixed_shotlist.json"
        shotlist.write_text(
            json.dumps(
                {
                    "shots": [
                        {
                            "shot_id": "s_55_std",
                            "model": "doubao-seedream-5-5-261028",
                            "size": "1536x1536",
                            "transparent": False,
                            "ref_images": [str(self.ref1)],
                            "prompt": "front anchor",
                        },
                        {
                            "shot_id": "s_55_trans",
                            "model": "doubao-seedream-5-5-261028",
                            "size": "1280x1920",
                            "transparent": True,
                            "ref_images": [str(self.ref1), str(self.ref2)],
                            "prompt": "full body transparent",
                        },
                        {
                            "shot_id": "s_flash",
                            "model": "doubao-seedream-5-0-flash-260915",
                            "size": "1920x1080",
                            "transparent": False,
                            "ref_images": [str(self.ref1)],
                            "prompt": "daily scene",
                        },
                    ]
                },
                ensure_ascii=False,
                indent=2,
            ),
            encoding="utf-8",
        )

        buf = io.StringIO()
        with redirect_stdout(buf):
            rc = studio_gen.main(["--provider", "volcengine_seedream", "--batch", str(shotlist), "--estimate-only"])
        self.assertEqual(rc, 0)
        est = json.loads(buf.getvalue())
        self.assertEqual(est["count"], 3)
        self.assertEqual(est["model"], "mixed")
        self.assertEqual(est["total_cny"], 0.65)

        out_dir = self.root / "mixed_dry"
        summary = studio_gen.run_batch(
            batch_path=shotlist,
            out_dir=out_dir,
            provider_name="volcengine_seedream",
            dry_run=True,
        )
        self.assertEqual(summary["executed"], 3)
        log_lines = [
            json.loads(line)
            for line in (out_dir / "generation_log.jsonl").read_text(encoding="utf-8").splitlines()
            if line.strip()
        ]
        by_id = {row["shot_id"]: row for row in log_lines}
        self.assertEqual(by_id["s_55_std"]["model"], "doubao-seedream-5-5-261028")
        self.assertFalse(by_id["s_55_std"]["transparent"])
        self.assertEqual(by_id["s_55_trans"]["model"], "doubao-seedream-5-5-261028")
        self.assertTrue(by_id["s_55_trans"]["transparent"])
        self.assertEqual(by_id["s_flash"]["model"], "doubao-seedream-5-0-flash-260915")

    def test_incremental_archive_merge_across_batches(self) -> None:
        out_dir = self.root / "shared_out"
        b1 = self.root / "batch1.json"
        b2 = self.root / "batch2.json"
        b1.write_text(
            json.dumps(
                {
                    "shots": [
                        {"shot_id": "shot_01", "prompt": "p1", "ref_images": [str(self.ref1)]},
                        {"shot_id": "shot_02", "prompt": "p2", "ref_images": [str(self.ref1)]},
                    ]
                }
            ),
            encoding="utf-8",
        )
        b2.write_text(
            json.dumps(
                {
                    "shots": [
                        {"shot_id": "shot_03", "prompt": "p3", "ref_images": [str(self.ref1)]},
                    ]
                }
            ),
            encoding="utf-8",
        )

        def fake_post(url: str, payload: dict, headers: dict, proxy_mode: str, timeout: float) -> dict:
            return {"data": [{"b64_json": PNG_B64}]}

        with mock.patch.dict(os.environ, {"ARK_API_KEY": "test-ark-key"}):
            studio_gen.run_batch(batch_path=b1, out_dir=out_dir, provider_name="volcengine_seedream", http_post=fake_post)
            studio_gen.run_batch(batch_path=b2, out_dir=out_dir, provider_name="volcengine_seedream", http_post=fake_post)

        manifest = json.loads((out_dir / "batch_manifest.json").read_text(encoding="utf-8"))
        shot_ids = [s["shot_id"] for s in manifest["shots"]]
        self.assertEqual(shot_ids, ["shot_01", "shot_02", "shot_03"])
        gallery_html = (out_dir / "gallery.html").read_text(encoding="utf-8")
        for sid in shot_ids:
            self.assertIn(sid, gallery_html)

    def test_interrupted_image_commit_recovers_manifest_without_calling_provider_again(self) -> None:
        output = self.root / "finished.png"
        staged = self.root / ".finished.tmp"
        staged.write_bytes(PNG_BYTES)
        record = {"shot_id": "finished", "output_rel_path": output.name, "prompt": "paid"}
        real_write = studio_archive.atomic_write_json

        def fail_manifest(path, payload):
            if path.name == "batch_manifest.json":
                raise OSError("fixture interrupted manifest commit")
            real_write(path, payload)

        with mock.patch.object(studio_archive, "atomic_write_json", side_effect=fail_manifest):
            with self.assertRaisesRegex(OSError, "interrupted"):
                studio_archive.commit_generation(self.root, staged, record)
        self.assertEqual(output.read_bytes(), PNG_BYTES)
        self.assertFalse((self.root / "batch_manifest.json").exists())
        recovered = studio_archive.read_archive_records(self.root)
        self.assertEqual([(item["shot_id"], item["prompt"], item["valid"]) for item in recovered], [
            ("finished", "paid", True),
        ])
        self.assertFalse((self.root / ".studio-pending.json").exists())
        self.assertEqual(studio_archive.read_archive_records(self.root), recovered)

    def test_timeout_and_compact_no_proxy(self) -> None:
        from core.image_gen.base import ensure_compact_no_proxy

        driver = create_provider("volcengine_seedream")
        self.assertGreaterEqual(driver.timeout, 150.0)
        compact = ensure_compact_no_proxy()
        self.assertNotIn(" ", compact)
        for host in ("ark.cn-beijing.volces.com", "api.minimax.chat", "127.0.0.1", "localhost"):
            self.assertIn(host, compact)

    def test_studio_webui_api_end_to_end_dry_run(self) -> None:
        import time as _time
        from fastapi.testclient import TestClient
        from tools.studio_webui.app import create_app

        work_dir = self.root / "webui_out"
        work_dir.mkdir(parents=True, exist_ok=True)
        (work_dir / "existing_sample.png").write_bytes(PNG_BYTES)

        client = TestClient(create_app(default_work_dir=work_dir))

        r_home = client.get("/")
        self.assertEqual(r_home.status_code, 200)
        self.assertIn("生图工坊", r_home.text)

        r_boot = client.get("/api/studio/bootstrap")
        self.assertEqual(r_boot.status_code, 200)
        self.assertGreaterEqual(len(r_boot.json()["presets"]), 5)

        r_est = client.post(
            "/api/studio/estimate",
            json={
                "mode": "single",
                "provider": "volcengine_seedream",
                "model": "doubao-seedream-5-5-261028",
                "size": "1280x1920",
                "transparent": True,
                "ref_count": 2,
            },
        )
        self.assertEqual(r_est.status_code, 200)
        self.assertEqual(r_est.json()["total_cny"], 0.3)

        r_up = client.post(
            "/api/studio/refs/upload",
            data={"work_dir": str(work_dir)},
            files=[("files", ("ref1.png", PNG_BYTES, "image/png"))],
        )
        self.assertEqual(r_up.status_code, 200)
        uploaded_path = r_up.json()["files"][0]["path"]

        r_job = client.post(
            "/api/studio/jobs",
            json={
                "mode": "single",
                "work_dir": str(work_dir),
                "provider": "volcengine_seedream",
                "model": "doubao-seedream-5-0-flash-260915",
                "size": "1920x1080",
                "transparent": False,
                "dry_run": True,
                "shot_id": "ui_dry_01",
                "prompt": "test prompt",
                "ref_images": [uploaded_path],
            },
        )
        self.assertEqual(r_job.status_code, 200)
        job_id = r_job.json()["job_id"]

        job_state = None
        for _ in range(30):
            r_poll = client.get(f"/api/studio/jobs/{job_id}")
            job_state = r_poll.json()["job"]
            if job_state["status"] in ("done", "error"):
                break
            _time.sleep(0.05)
        self.assertIsNotNone(job_state)
        self.assertEqual(job_state["status"], "done")

        r_gal = client.get("/api/studio/gallery", params={"work_dir": str(work_dir)})
        self.assertEqual(r_gal.status_code, 200)
        names = [x["shot_id"] for x in r_gal.json()["items"]]
        self.assertIn("existing_sample", names)


if __name__ == "__main__":
    unittest.main(verbosity=2)
