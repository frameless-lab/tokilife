"""Local service integration tests using only temporary state and fixture images."""
from __future__ import annotations

from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
from datetime import datetime, timedelta, timezone
import os
from pathlib import Path
from tempfile import TemporaryDirectory
from threading import Barrier
from time import time
import unittest
from unittest.mock import patch
from urllib.parse import quote, urlsplit

from fastapi.testclient import TestClient
import httpx
from PIL import Image

from core import LifeEngine
from service.app import create_app
from service.config import ServiceConfig
from service.media import scan_character
from service.storage import StoredStateError


ALICE = {"Authorization": "Bearer fixture-alice"}
BOB = {"Authorization": "Bearer fixture-bob"}


def write_json(path: Path, payload: dict) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(payload, ensure_ascii=False), encoding="utf-8")


def write_image(path: Path, color: str = "red") -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    Image.new("RGB", (8, 8), color=color).save(path)


def inventory(root: Path) -> dict:
    return {
        item.relative_to(root).as_posix(): (
            None if item.is_dir() else (hashlib.sha256(item.read_bytes()).hexdigest(), item.stat().st_mtime_ns)
        )
        for item in root.rglob("*")
    }


class TestCoreHttp(unittest.TestCase):
    def setUp(self) -> None:
        # The shared fixtures contain only day photos. Individual night/evening tests override this clock.
        clock = patch.object(LifeEngine, "_now", return_value=datetime(2026, 12, 13, 12, tzinfo=timezone.utc))
        clock.start()
        self.addCleanup(clock.stop)
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.data = self.root / "feiyu"
        self.alpha = self.root / "alpha-library"
        self.beta = self.root / "beta-library"
        for root, name in ((self.alpha, "alpha"), (self.beta, "beta")):
            write_image(root / "home/day/casual" / f"{name}.png")
        self.alpha_image = self.alpha / "home/day/casual/alpha.png"
        self.alpha_manifest = self.root / "sidecar" / "alpha.json"
        write_json(self.alpha_manifest, {"items": [
            {"id": "alpha-photo", "rel_path": "home/day/casual/alpha.png", "activity": "alpha activity"},
        ]})
        write_json(self.beta / "album_manifest.json", {"items": [
            {"file": "home/day/casual/beta.png", "caption": "beta legacy activity"},
        ]})
        config_path = self.root / "service.json"
        write_json(config_path, {
            "data_dir": "feiyu",
            "characters": {
                "alpha": {"assets_dir": "alpha-library", "manifest_path": "sidecar/alpha.json"},
                "beta": {"assets_dir": "beta-library"},
            },
            "owners": {
                "alice": {"token_env": "TEST_FEIYU_ALICE", "character_ids": ["alpha", "beta"], "trusted_local_paths": True},
                "bob": {"token_env": "TEST_FEIYU_BOB", "character_ids": ["alpha"]},
            },
            "media_signing_key_env": "TEST_FEIYU_MEDIA_KEY",
            "media_url_ttl_seconds": 120,
        })
        env = patch.dict("os.environ", {
            "TEST_FEIYU_ALICE": "fixture-alice",
            "TEST_FEIYU_BOB": "fixture-bob",
            "TEST_FEIYU_MEDIA_KEY": "a7" * 32,
        })
        env.start()
        self.addCleanup(env.stop)
        self.config_path = config_path
        self.config = ServiceConfig.load(config_path)

    def client(self) -> TestClient:
        return TestClient(create_app(self.config, settings_path=self.root / "test-settings.json"))

    def evaluate(self, client, request_id, *, headers=ALICE, character="alpha", **values):
        return client.post(
            "/v1/life/evaluate",
            headers=headers,
            json={"character_id": character, "request_id": request_id, **values},
        )

    def snapshot(self, character="alpha", owner="alice") -> dict:
        return json.loads((self.data / "states" / character / owner / "life_state.json").read_text(encoding="utf-8"))

    def wardrobe_fixture(self):
        items = []
        for i, scene in enumerate(["kitchen", "sofa", "desk", "mirror", "mirror", "mirror", "mirror"]):
            name = f"fit{i}.png"
            write_image(self.alpha / name)
            outfit = "home_day" if i < 4 else f"look{i}"
            items.append(dict(id=str(i), rel_path=name, outfit=outfit, scene_tag=scene,
                              outfit_type="daily" if i < 4 else "try_on_only",
                              aliases=["兔耳", "bunny"] if i == 4 else [],
                              mode="try_on" if i >= 3 else "daily"))
        write_json(self.alpha_manifest, {"items": items})

    def test_fittings_commit_only_on_acceptance_and_survive_restart(self):
        self.wardrobe_fixture()
        now = datetime(2026, 12, 13, 11, tzinfo=timezone.utc)
        with patch.object(LifeEngine, "_now", return_value=now), self.client() as c:
            def ask(key, **kw):
                return self.evaluate(c, key, mode="try_on", **kw).json()

            listing = self.evaluate(c, "list", mode="wardrobe").json()
            self.assertEqual(len(listing["outfits"]), 4)
            self.assertNotIn("剩余", listing["prompt_context"])
            probe = self.evaluate(c, "pre", mode="context", allow_media=False, user_text="试穿兔耳装").json()
            self.assertIn("试穿工具", probe["prompt_context"])
            self.assertIsNone(probe["delivery_id"])
            self.assertFalse(probe["item_id"])
            self.assertIsNone(listing["delivery_id"])
            bad = ask("bad", outfit_hint="不存在")
            self.assertIsNone(bad["delivery_id"])
            first = ask("release", outfit_hint="兔耳")
            self.assertEqual(first["outfit_id"], "look4")
            url = f"/v1/deliveries/{first['delivery_id']}"
            c.post(url + "/release", headers=ALICE).raise_for_status()
            seen = set()
            for i in range(3):
                key = f"fit{i}"
                kw = {"outfit_hint": "BUNNY"} if not i else {}
                row = ask(key, **kw)
                self.assertEqual(row["fatigue_level"], i+1)
                self.assertEqual(row["remaining"], 2-i)
                prompt = row["prompt_context"]
                self.assertIn(row["activity"], prompt)
                self.assertIn(("期待", "调侃", "疲惫")[i], prompt)
                self.assertNotRegex(prompt, r"剩余|次数|等级|日常穿搭|换回来|上限|最后一套")
                if i < 2:
                    self.assertNotRegex(prompt, r"疲惫|累")
                self.assertNotIn(row["item_id"], seen)
                seen.add(row["item_id"])
                self.assertEqual(ask(key, **kw), row)
                url = f"/v1/deliveries/{row['delivery_id']}"
                self.assertEqual(c.get(row["media_url"]).status_code, 200)
                c.post(url + "/unknown", headers=ALICE).raise_for_status()
                self.assertIsNone(ask(key+"blocked")["delivery_id"])
                for _ in range(2):
                    c.post(url + "/confirm", headers=ALICE).raise_for_status()
            self.assertFalse(self.snapshot()["state"]["daily_outfit"])
        with patch.object(LifeEngine, "_now", return_value=now), self.client() as c:
            denied = ask("four")
            self.assertTrue(denied["limit_reached"])
            self.assertGreater(denied["retry_after_seconds"], 0)
            self.assertIn("婉拒", denied["prompt_context"])
            self.assertNotRegex(denied["prompt_context"], r"limit_reached|分钟|上限")
            self.assertIsNone(denied["delivery_id"])
            self.assertIsNone(self.snapshot()["pending_delivery_id"])
            self.assertEqual(ask("other", headers=BOB)["attempt_count"], 1)
            again = self.evaluate(c, "again", user_text="重发刚才那张").json()
            self.assertEqual(again["item_id"], row["item_id"])
            self.assertIn("重发", again["prompt_context"])
            self.assertNotIn("疲惫", again["prompt_context"])
            c.post(f"/v1/deliveries/{again['delivery_id']}/confirm", headers=ALICE).raise_for_status()
            self.assertEqual(len(self.snapshot()["state"]["fittings"]), 3)
            self.assertTrue(self.evaluate(c, "photo", mode="scene", scene_hint="desk").json()["delivery_id"])

    def test_suggest_only_previewable_daily_outfits_after_wear_declined(self):
        self.wardrobe_fixture()
        manifest = json.loads(self.alpha_manifest.read_text(encoding="utf-8"))
        for item in manifest["items"]:
            if item["outfit"] == "home_day":
                item["outfit_name"] = "蜜桃粉居家长裤"
        manifest["items"][1].update(outfit="other_daily", outfit_name="居家休闲风")
        write_json(self.alpha_manifest, manifest)
        now = datetime(2026, 12, 13, 10, tzinfo=timezone.utc)
        with patch.object(LifeEngine, "_now", return_value=now), self.client() as c:
            def show(key, name):
                row = self.evaluate(c, key, mode="try_on", outfit_hint=name).json()
                c.post(f"/v1/deliveries/{row['delivery_id']}/confirm", headers=ALICE).raise_for_status()
                return row

            show("first", "兔耳")
            show("second", "look5")
            refusal = self.evaluate(c, "select", mode="wear", outfit_hint="这套").json()
            self.assertFalse(refusal["changes_daily_outfit"])
            self.assertIn("蜜桃粉居家长裤", refusal["prompt_context"])
            self.assertNotRegex(refusal["prompt_context"], "居家休闲风|outfit_unavailable")
            missing = self.evaluate(c, "missing", mode="try_on", outfit_hint="居家休闲风").json()
            self.assertIsNone(missing["delivery_id"])
            self.assertIn("居家休闲风", missing["prompt_context"])
            third = show("third", "蜜桃粉居家长裤")
            self.assertEqual(third["remaining"], 0)
            self.assertEqual(third["scene_tag"], "mirror")
            self.assertFalse(third["changes_daily_outfit"])
            selected = self.evaluate(c, "yes", mode="wear", outfit_hint="这套").json()
            self.assertEqual(selected["daily_outfit"], "home_day")
            self.assertIn("蜜桃粉居家长裤", selected["prompt_context"])
            blocked = self.evaluate(c, "later", mode="wear", outfit_hint="look5").json()
            self.assertNotIn("蜜桃粉居家长裤", blocked["prompt_context"])

    def test_photo_history_only_displays_confirmed_shares(self):
        self.wardrobe_fixture()
        with patch.object(LifeEngine, "_now", return_value=datetime(2026, 12, 13, 10, tzinfo=timezone.utc)), self.client() as c:
            row = self.evaluate(c, "recent", mode="scene", scene_hint="sofa").json()
            url = "/v1/replenish/status"
            self.assertEqual(c.get(url, headers=ALICE).json()["recent_shares"], [])
            c.post(f"/v1/deliveries/{row['delivery_id']}/confirm", headers=ALICE).raise_for_status()
            share, = c.get(url, headers=ALICE).json()["recent_shares"]
            self.assertEqual((share["origin"], share["scene"]), ("album", "sofa"))
            self.assertNotIn("media_path", share)

    def test_strict_scene_and_independent_photo_window(self):
        self.wardrobe_fixture()
        now = datetime(2026, 12, 13, 10, tzinfo=timezone.utc)
        with patch.object(LifeEngine, "_now", return_value=now), self.client() as c:
            for scene in ("kitchen", "sofa"):
                row = self.evaluate(c, scene, mode="scene", scene_hint=scene).json()
                self.assertEqual(row["scene_tag"], scene)
                c.post(f"/v1/deliveries/{row['delivery_id']}/confirm", headers=ALICE).raise_for_status()
            state = self.snapshot()["state"]
            missing = self.evaluate(c, "outside", mode="scene", scene_hint="outdoor").json()
            self.assertEqual(missing["reason"], "scene_unavailable")
            self.assertIsNone(missing["delivery_id"])
            fit = self.evaluate(c, "fit", mode="try_on", outfit_hint="兔耳").json()
            c.post(f"/v1/deliveries/{fit['delivery_id']}/confirm", headers=ALICE).raise_for_status()
            for field in ("sticky_state", "daily_outfit", "photo_window", "last_media_sent_at"):
                self.assertEqual(self.snapshot()["state"][field], state[field])
            self.assertFalse(self.evaluate(c, "select", mode="wear", outfit_hint="这套").json()["changes_daily_outfit"])
            self.evaluate(c, "wear", mode="wear", outfit_hint="home_day").raise_for_status()
            self.assertIsNone(self.evaluate(c, "desk", mode="scene", scene_hint="desk").json()["delivery_id"])

    def test_rolling_wardrobe_and_daily_selection(self):
        self.wardrobe_fixture()
        now = datetime(2026, 12, 13, 10, tzinfo=timezone.utc)
        with self.client() as c:
            def ask(key, minute, **kw):
                with patch.object(LifeEngine, "_now", return_value=now + timedelta(minutes=minute)):
                    row = self.evaluate(c, key, **kw).json()
                    if row["delivery_id"]:
                        c.post(f"/v1/deliveries/{row['delivery_id']}/confirm", headers=ALICE).raise_for_status()
                    return row

            self.assertEqual(ask("catalog", 0, user_text="你有哪些衣服")["mode"], "wardrobe")
            self.assertFalse(ask("bad", 0, user_text="试穿宇航服")["should_send_image"])
            first = ask("fit", 0, mode="try_on", outfit_hint="home_day")
            self.assertTrue(first["delivery_id"])
            self.assertTrue(ask("choose", 1, user_text="今天就穿这套吧")["changes_daily_outfit"])
            for minute in (5, 20):
                self.assertTrue(ask(str(minute), minute, mode="try_on")["delivery_id"])
            self.assertTrue(ask("early", 119, mode="try_on")["limit_reached"])
            self.assertEqual(ask("boundary", 120, mode="try_on")["attempt_count"], 3)
            self.assertTrue(ask("late", 121, mode="try_on")["limit_reached"])
            self.assertNotEqual(ask("random", 122, user_text="看看你")["scene_tag"], "mirror")

    def test_hint_defaults_keep_old_receipts_and_changed_hints_conflict(self):
        with self.client() as client:
            old = self.evaluate(client, "legacy").json()
            original = b'{"character_id":"alpha","user_text":"","allow_media":true,"include_verified_local_path":false}'
            self.assertEqual(self.snapshot()["requests"]["legacy"]["fingerprint"], hashlib.sha256(original).hexdigest())
            replay = self.evaluate(client, "legacy", scene_hint=None, outfit_hint=None, prefer_gif=False)
            self.assertEqual(replay.json(), old)
            for field, value in (("scene_hint", "desk"), ("outfit_hint", "blue"), ("prefer_gif", True)):
                self.assertEqual(self.evaluate(client, "legacy", **{field: value}).status_code, 409)
            self.assertEqual(self.evaluate(client, "invalid", prefer_gif="true").status_code, 422)

    def test_soft_hints_and_confirmed_sister_limit(self):
        items = []
        for i, (scene, outfit, slot, ext) in enumerate([
            ("desk", "blue", "day", "png"), ("sofa", "blue", "day", "png"),
            ("sofa", "blue", "day", "png"), ("sofa", "blue", "day", "png"),
            ("desk", "blue", "day", "gif"), ("sofa", "cream", "day", "gif"),
            ("bed", "blue", "late_night", "gif"),
        ]):
            name = f"photo-{i}.{ext}"
            write_image(self.alpha / name)
            items.append(dict(id=str(i), rel_path=name, outfit=outfit, scene_tag=scene, time_slot=slot))
        write_json(self.alpha_manifest, {"items": items})
        now = datetime(2026, 12, 12, 12, tzinfo=timezone.utc)
        with self.client() as client, patch.object(LifeEngine, "_now", return_value=now):
            def ask(key, **hints):
                return self.evaluate(client, key, user_text="看看你", **hints).json()

            def confirm(row):
                client.post(f"/v1/deliveries/{row['delivery_id']}/confirm", headers=ALICE).raise_for_status()

            first = ask("a", scene_hint="sofa", outfit_hint="blue")
            self.assertIn(first["item_id"], ["1", "2", "3"])
            confirm(first)
            expiry = self.snapshot()["state"]["sticky_state"]["locked_until"]
            self.assertEqual(expiry - now.timestamp(), 35 * 60)
            second = ask("b", scene_hint="bed", outfit_hint="cream", prefer_gif=True)
            self.assertEqual(second["reason"], "scene_unavailable")
            self.assertIsNone(second["delivery_id"])
            self.assertEqual(self.snapshot()["state"]["sticky_state"]["item_id"], first["item_id"])
            second = ask("b2", scene_hint="sofa", outfit_hint="blue")
            self.assertTrue(second["is_sticky"])
            self.assertNotEqual(first["item_id"], second["item_id"])
            self.assertIn(second["item_id"], ["1", "2", "3"])
            self.assertEqual(second["daily_outfit"], "blue")
            confirm(second)
            third = ask("c", scene_hint="desk", prefer_gif=True)
            self.assertIsNone(third["delivery_id"])
            self.assertIn("已分享 2 张", third["prompt_context"])
            self.assertNotIn("冷却", third["prompt_context"])
            self.assertEqual(expiry, self.snapshot()["state"]["sticky_state"]["locked_until"])
            gif = ask("gif", headers=BOB, scene_hint="unknown", outfit_hint="blue", prefer_gif=True)
            self.assertEqual(gif["reason"], "scene_unavailable")
            self.assertIsNone(gif["delivery_id"])
            gif = ask("known", headers=BOB, scene_hint="desk", outfit_hint="blue", prefer_gif=True)
            self.assertEqual(gif["item_id"], "4")

    def test_unknown_scene_declines_and_unscoped_gif_can_use_still(self):
        with self.client() as client:
            params = dict(user_text="看看你", scene_hint="missing", outfit_hint="missing", prefer_gif=True)
            row = self.evaluate(client, "one", **params).json()
            self.assertEqual(row["reason"], "outfit_unavailable")
            self.assertIsNone(row["delivery_id"])
            params = dict(user_text="看看你", prefer_gif=True)
            row = self.evaluate(client, "still", **params).json()
            self.assertEqual(row["media_type"], "image")
            client.post(f"/v1/deliveries/{row['delivery_id']}/confirm", headers=ALICE).raise_for_status()
            refused = self.evaluate(client, "two", **params).json()
            self.assertFalse(refused["should_send_image"])
            self.assertIn("已分享 1 张", refused["prompt_context"])

    def test_identity_character_isolation_shared_assets_and_session_continuity(self):
        with self.client() as client:
            self.assertEqual(client.get("/healthz").status_code, 401)
            self.assertEqual(client.get("/healthz", headers=ALICE).json(), {"ok": True})
            self.assertEqual(self.evaluate(client, "unauthorized", headers={}).status_code, 401)
            self.assertEqual(self.evaluate(client, "wrong-owner", owner_id="bob").status_code, 403)
            self.assertEqual(self.evaluate(client, "forbidden-character", headers=BOB, character="beta").status_code, 404)
            alice = self.evaluate(client, "same-id").json()
            bob = self.evaluate(client, "same-id", headers=BOB).json()
            beta = self.evaluate(client, "same-id", character="beta").json()
            self.assertEqual(alice["item_id"], bob["item_id"])
            self.assertEqual(beta["activity"], "beta legacy activity")
            self.assertEqual(client.get(beta["media_url"]).status_code, 200)
            self.assertEqual(len({alice["delivery_id"], bob["delivery_id"], beta["delivery_id"]}), 3)
            self.assertEqual(client.get(f"/v1/deliveries/{bob['delivery_id']}", headers=ALICE).status_code, 404)
            client.post(f"/v1/deliveries/{alice['delivery_id']}/confirm", headers=ALICE).raise_for_status()

        # A different client/lifespan still gets this owner's same character state.
        with self.client() as other_session:
            same_pair = self.evaluate(other_session, "independent-turn").json()
        self.assertTrue(same_pair["is_sticky"])
        self.assertFalse(same_pair["should_send_image"])
        self.assertEqual(same_pair["item_id"], alice["item_id"])
        self.assertTrue(self.snapshot()["state"]["last_media_sent_at"])
        self.assertEqual(self.snapshot(owner="bob")["state"]["last_media_sent_at"], "")
        self.assertEqual(self.snapshot(character="beta")["state"]["last_media_sent_at"], "")

    def test_replay_does_not_reexecute_and_different_request_conflicts(self):
        original = LifeEngine.evaluate
        with self.client() as client, patch.object(LifeEngine, "evaluate", autospec=True, side_effect=original) as engine:
            first = self.evaluate(client, "stable", user_text="发张自拍")
            replay = self.evaluate(client, "stable", user_text="发张自拍", owner_id="alice", allow_media=True)
            conflict = self.evaluate(client, "stable", user_text="另一个请求")
        self.assertEqual(first.headers["Idempotency-Replayed"], "false")
        self.assertEqual(replay.headers["Idempotency-Replayed"], "true")
        self.assertEqual(first.json(), replay.json())
        self.assertEqual(conflict.status_code, 409)
        self.assertEqual(engine.call_count, 1)
        state = self.snapshot()
        delivery = state["deliveries"][first.json()["delivery_id"]]
        self.assertEqual(delivery["request_id"], "stable")
        self.assertEqual(state["state"]["last_media_sent_at"], "")
        self.assertFalse(state["state"]["sticky_state"]["photo_sent"])
        self.assertNotIn("已附带发送", first.json()["prompt_context"])

    def test_same_pair_concurrent_events_and_duplicate_request(self):
        items = json.loads(self.alpha_manifest.read_text(encoding="utf-8"))["items"]
        rules = []
        for number in (1, 2, 3):
            tag = f"fixture_event_{number}"
            relative = f"home/day/_events/{tag}/test.png"
            write_image(self.alpha / relative)
            items.append({"id": tag, "rel_path": relative, "event_tag": tag})
            rules.append({"event_tag": tag, "trigger_keywords": [tag]})
        write_json(self.alpha_manifest, {"items": items})
        write_json(self.alpha / "events.json", {"events": rules})
        barrier = Barrier(4)

        def submit(number):
            barrier.wait(timeout=5)
            return self.evaluate(client, f"event-{number}", user_text=f"fixture_event_{number}")

        with self.client() as client, ThreadPoolExecutor(max_workers=4) as pool:
            replies = list(pool.map(submit, (1, 2, 3, 3)))
        self.assertEqual([response.status_code for response in replies], [200] * 4)
        self.assertEqual(replies[2].json(), replies[3].json())
        self.assertEqual(sum(r.headers["Idempotency-Replayed"] == "true" for r in replies), 1)
        state = self.snapshot()
        self.assertEqual(state["state"]["daily_event_count"], 3)
        self.assertEqual(len(state["requests"]), 3)
        self.assertEqual(len(state["deliveries"]), 1)

    def test_confirm_is_idempotent_after_restart_and_release_conflicts(self):
        with self.client() as client:
            first = self.evaluate(client, "send").json()
            route = f"/v1/deliveries/{first['delivery_id']}"
            self.assertEqual(client.get(route, headers=ALICE).json()["status"], "RESERVED")
            accepted = client.post(route + "/confirm", headers=ALICE).json()
            self.assertEqual(accepted["status"], "CONFIRMED")
            self.assertEqual(self.snapshot()["state"]["recent_paths"], [str(self.alpha_image)])
        with self.client() as restarted:
            self.assertEqual(restarted.get(route, headers=ALICE).json(), accepted)
            self.assertEqual(restarted.post(route + "/confirm", headers=ALICE).json(), accepted)
            self.assertEqual(restarted.post(route + "/release", headers=ALICE).status_code, 409)
            replay = self.evaluate(restarted, "send")
            self.assertEqual(replay.headers["Idempotency-Replayed"], "true")
            self.assertEqual(replay.json(), first)
        self.assertEqual(len(self.snapshot()["state"]["recent_scene_tags"]), 1)

    def test_loading_failure_and_duplicate_release_does_not_use_cooldown(self):
        with self.client() as client:
            first = self.evaluate(client, "first").json()
            self.alpha_image.unlink()
            self.assertEqual(client.get(first["media_url"]).status_code, 404)
            route = f"/v1/deliveries/{first['delivery_id']}"
            released = client.post(route + "/release", headers=ALICE).json()
            self.assertEqual(released["status"], "RELEASED")
            self.assertEqual(client.post(route + "/release", headers=ALICE).json(), released)
            self.assertEqual(client.post(route + "/confirm", headers=ALICE).status_code, 409)
            self.assertEqual(self.snapshot()["state"]["last_media_sent_at"], "")
            write_image(self.alpha_image)
            next_delivery = self.evaluate(client, "next")
            self.assertTrue(next_delivery.json()["should_send_image"])
            self.assertNotEqual(next_delivery.json()["delivery_id"], first["delivery_id"])
            self.assertEqual(client.get(first["media_url"]).status_code, 404)

    def test_unknown_survives_restart_blocks_new_send_and_can_be_reconciled(self):
        with self.client() as client:
            first = self.evaluate(client, "ambiguous").json()
            route = f"/v1/deliveries/{first['delivery_id']}"
            unknown = client.post(route + "/unknown", headers=ALICE).json()
            self.assertEqual(unknown["status"], "UNKNOWN")
            self.assertEqual(client.get(first["media_url"]).status_code, 404)
        with self.client() as restarted:
            self.assertEqual(restarted.get(route, headers=ALICE).json(), unknown)
            self.assertEqual(restarted.post(route + "/unknown", headers=ALICE).json(), unknown)
            blocked = self.evaluate(restarted, "still-blocked", user_text="发张自拍").json()
            self.assertFalse(blocked["should_send_image"])
            self.assertEqual(blocked["blocking_delivery_id"], first["delivery_id"])
            self.assertEqual(self.evaluate(restarted, "ambiguous").json(), first)
            self.assertEqual(restarted.post(route + "/confirm", headers=ALICE).json()["status"], "CONFIRMED")
            self.assertFalse(self.evaluate(restarted, "casual").json()["should_send_image"])
            # The only available image was confirmed. A new selfie cannot reuse it.
            declined = self.evaluate(restarted, "explicit", user_text="发张自拍").json()
            self.assertFalse(declined["should_send_image"])
            self.assertIn("婉拒", declined["prompt_context"])
            self.assertTrue(self.evaluate(restarted, "resend", user_text="重发刚才那张").json()["should_send_image"])

    def test_followup_only_counts_confirmed_photos_across_restarts(self):
        photos = []
        for i, color in enumerate(("red", "blue", "green")):
            rel = f"home/day/casual/sofa_{i}.png"
            write_image(self.alpha / rel, color)
            photos.append({"id": f"image-{i}", "rel_path": rel, "scene_tag": "sofa", "activity": f"看电视 {i}"})
        write_json(self.alpha_manifest, {"items": photos})

        def accept(client, photo):
            route = f"/v1/deliveries/{photo['delivery_id']}/confirm"
            self.assertEqual(client.post(route, headers=ALICE).json()["status"], "CONFIRMED")

        with self.client() as client:
            first = self.evaluate(client, "first", user_text="看看你").json()
            accept(client, first)
            second = self.evaluate(client, "second", user_text="再来一张").json()
            self.assertNotEqual(first["item_id"], second["item_id"])
            self.assertTrue(second["should_send_image"])
            self.assertEqual(len(self.snapshot()["state"]["sticky_state"]["sent_paths"]), 1)
            blocked = self.evaluate(client, "blocked", user_text="换一张").json()
            self.assertEqual(blocked["blocking_delivery_id"], second["delivery_id"])
            self.assertNotIn("婉拒", blocked["prompt_context"])
            client.post(f"/v1/deliveries/{second['delivery_id']}/release", headers=ALICE).raise_for_status()
            retry = self.evaluate(client, "retry", user_text="再拍一张").json()
            self.assertTrue(retry["should_send_image"])
            self.assertNotEqual(first["item_id"], retry["item_id"])
            accept(client, retry)
            accept(client, retry)
        with self.client() as restarted:
            third = self.evaluate(restarted, "third", user_text="再发一张", include_verified_local_path=True).json()
            self.assertFalse(third["should_send_image"])
            for field in ("media_url", "verified_local_path", "delivery_id"):
                self.assertIsNone(third[field])
            self.assertIn("婉拒", third["prompt_context"])
            self.assertEqual(len(self.snapshot()["deliveries"]), 3)
            repeat = self.evaluate(restarted, "repeat", user_text="刚才那张再发一次").json()
            self.assertEqual(repeat["item_id"], retry["item_id"])
            self.assertNotEqual(repeat["delivery_id"], retry["delivery_id"])
            accept(restarted, repeat)
            self.assertEqual(len(self.snapshot()["state"]["sticky_state"]["sent_paths"]), 2)
            self.assertTrue(self.evaluate(restarted, "other", headers=BOB, user_text="看看你").json()["should_send_image"])

    def test_signed_media_expiry_tampering_owner_and_trusted_local_path(self):
        with self.client() as client:
            self.assertEqual(self.evaluate(client, "no-trust", headers=BOB, include_verified_local_path=True).status_code, 403)
            result = self.evaluate(client, "trusted", include_verified_local_path=True).json()
            self.assertEqual(result["verified_local_path"], str(self.alpha_image))
            self.assertNotIn("raw_media_path", result)
            url = result["media_url"]
            image = client.get(url)
            self.assertEqual(image.status_code, 200)
            self.assertEqual(image.headers["Content-Type"], "image/png")
            self.assertEqual(image.content, self.alpha_image.read_bytes())
            self.assertEqual(client.get(url, headers=BOB).status_code, 403)
            self.assertEqual(client.get(url.replace("/owners/alice/", "/owners/bob/")).status_code, 403)
            self.assertEqual(client.get(url.replace("/alpha-photo?", "/other-photo?")).status_code, 403)
            self.assertEqual(client.get(url.replace("/alpha/owners/", "/beta/owners/")).status_code, 403)
            self.assertEqual(client.get(urlsplit(url).path).status_code, 403)
            with patch("service.media.time", return_value=time() + 121):
                self.assertEqual(client.get(url).status_code, 403)
                self.assertEqual(self.evaluate(client, "trusted", include_verified_local_path=True).json(), result)
            self.assertEqual(self.evaluate(client, "bob-own", headers=BOB).json()["verified_local_path"], None)

    def test_local_history_reference_survives_core_shutdown_and_signed_url_expiry(self):
        original_bytes = self.alpha_image.read_bytes()
        with self.client() as client:
            response = self.evaluate(client, "local-history", include_verified_local_path=True)
            response.raise_for_status()
            media = response.json()
            delivery = f"/v1/deliveries/{media['delivery_id']}"
            signed_url = media["media_url"]
            # Model the same-host client's persisted reference, without saving its temporary URL.
            history = self.root / "history.json"
            write_json(history, {"image_path": media["verified_local_path"]})
            client.post(delivery + "/confirm", headers=ALICE).raise_for_status()

        with patch("service.media.time", return_value=time() + 121):
            reference = Path(json.loads(history.read_text(encoding="utf-8"))["image_path"])
            self.assertEqual(reference, self.alpha_image.resolve(strict=True))
            self.assertEqual(reference.read_bytes(), original_bytes)
            with self.client() as restarted:
                self.assertEqual(restarted.get(signed_url).status_code, 403)
                self.assertEqual(restarted.get(delivery, headers=ALICE).json()["status"], "CONFIRMED")
                replay = self.evaluate(restarted, "local-history", include_verified_local_path=True)
                self.assertEqual(replay.headers["Idempotency-Replayed"], "true")
                self.assertEqual(replay.json(), media)

    def test_transient_media_does_not_disclose_path_to_a_trusted_owner_without_opt_in(self):
        with self.client() as client:
            response = self.evaluate(client, "temporary-preview", include_verified_local_path=False)
            response.raise_for_status()
            media = response.json()
            self.assertIsNone(media["verified_local_path"])
            self.assertNotIn("raw_media_path", media)
            self.assertEqual(client.get(media["media_url"]).content, self.alpha_image.read_bytes())
            with patch("service.media.time", return_value=time() + 121):
                self.assertEqual(client.get(media["media_url"]).status_code, 403)

    def test_media_blocks_traversal_absolute_paths_nonimages_and_disguised_content(self):
        outside = self.root / "outside.png"
        write_image(outside)
        (self.alpha / "note.txt").write_text("fixture text", encoding="utf-8")
        fake = self.alpha / "fake.png"
        fake.write_bytes(b"fixture invalid image")
        write_json(self.alpha_manifest, {"items": [
            {"id": "traversal", "rel_path": "../outside.png"},
            {"id": "absolute", "rel_path": outside.as_posix()},
            {"id": "nested-traversal", "rel_path": "home/day/casual/../casual/alpha.png"},
            {"id": "text", "rel_path": "note.txt"},
            {"id": "fake", "rel_path": "fake.png"},
        ]})
        with self.client() as client:
            result = self.evaluate(client, "fixture", include_verified_local_path=True).json()
            self.assertEqual(result["item_id"], "fake")
            self.assertIsNone(result["verified_local_path"])
            self.assertEqual(client.get(result["media_url"]).status_code, 404)
            base = "/v1/characters/alpha/owners/alice/media/"
            self.assertEqual(client.get(base + quote(str(outside), safe=""), headers=ALICE).status_code, 403)

    def test_manifest_symlink_or_windows_junction_cannot_be_selected(self):
        outside = self.root / "outside"
        write_image(outside / "outside.gif")
        link = self.alpha / "link"
        if os.name == "nt":
            import _winapi

            # Junction creation works on Windows without Developer Mode or symlink privileges.
            _winapi.CreateJunction(str(outside), str(link))
        else:
            link.symlink_to(outside, target_is_directory=True)
        write_json(self.alpha_manifest, {"items": [{"id": "linked-image", "rel_path": "link/outside.gif"}]})
        with self.client() as client:
            self.assertFalse(self.evaluate(client, "unsafe-image").json()["ok"])

    def test_managed_scans_preserve_raw_bytes_names_and_legacy_ids(self):
        before = inventory(self.beta)
        scan_character(self.config, "beta")
        scan_character(self.config, "beta")
        generated = self.config.managed_path("generated", "alpha", "home", "day", "casual", "generated.gif")
        write_image(generated)
        scan_character(self.config, "alpha", generated=True)
        after = inventory(self.beta)
        self.assertEqual(after, before)
        managed_manifest = self.data / "manifests" / "beta.json"
        self.assertEqual(json.loads(managed_manifest.read_text(encoding="utf-8"))["items"][0]["id"], "home/day/casual/beta.png")
        self.assertTrue((self.data / "generated" / "alpha" / "manifest.json").is_file())
        self.assertFalse((self.beta / "manifest.json").exists())
        with self.client() as client:
            result = self.evaluate(client, "animate", user_text="给我动图").json()
            self.assertEqual(result["media_type"], "gif")
            gif = client.get(result["media_url"])
            self.assertEqual(gif.status_code, 200)
            self.assertEqual(gif.headers["Content-Type"], "image/gif")

    def test_failed_atomic_replace_cannot_commit_half_the_request(self):
        with self.client() as client:
            self.evaluate(client, "baseline", allow_media=False).raise_for_status()
            baseline = self.snapshot()
            with patch("service.storage.os.replace", side_effect=OSError("fixture write failure")):
                self.assertEqual(self.evaluate(client, "retryable").status_code, 503)
            self.assertEqual(self.snapshot(), baseline)
            retry = self.evaluate(client, "retryable")
            self.assertTrue(retry.json()["should_send_image"])
            self.assertEqual(retry.headers["Idempotency-Replayed"], "false")

    def test_single_writer_is_released_on_lifespan_shutdown(self):
        with self.client() as first:
            first.get("/healthz", headers=ALICE).raise_for_status()
            with self.assertRaises(StoredStateError):
                with self.client():
                    self.fail("another writer started")
        with self.client() as restarted:
            restarted.get("/healthz", headers=ALICE).raise_for_status()

    def test_offline_core_leaves_a_cordis_client_stub_text_reply_unchanged(self):
        def unavailable(request):
            raise httpx.ConnectError("local Core offline", request=request)

        with httpx.Client(base_url="http://127.0.0.1:7866", transport=httpx.MockTransport(unavailable)) as client:
            original = {"text": "原聊天照常回复", "attachments": []}
            reply = original.copy()
            try:
                result = self.evaluate(client, "offline-turn").json()
            except httpx.TransportError:
                result = {}
            if result.get("should_send_image"):
                reply["attachments"] = [result["media_url"]]
            self.assertEqual(reply, original)


if __name__ == "__main__":
    unittest.main()
