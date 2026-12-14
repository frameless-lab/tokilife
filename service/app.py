"""Authenticated local HTTP adapter for LifeEngine."""
from __future__ import annotations

from contextlib import ExitStack, asynccontextmanager
from datetime import datetime, timezone
import hashlib
from pathlib import Path
import re
from typing import Annotated, Literal
from uuid import uuid4

from fastapi import Depends, FastAPI, HTTPException, Request, Response
from fastapi.responses import JSONResponse, StreamingResponse
from fastapi.security import HTTPAuthorizationCredentials, HTTPBearer
from pydantic import BaseModel, ConfigDict, Field, StrictBool, StringConstraints
from starlette.background import BackgroundTask

from core import LifeConfig, LifeEngine, parse_life_intent
from core.image_gen.base import HttpPostFn
from tools.studio_webui.settings import (
    DEFAULT_SETTINGS_PATH,
    SEEDREAM_PROVIDER,
    effective_characters_state,
    effective_replenish_config,
    normalize_key,
    save_active_character_id,
    save_key,
    save_replenish_config,
    upsert_character_profile,
)

from .config import Identifier, OwnerAuth, ServiceConfig
from .media import MediaSigner, OpaqueMediaStore, load_catalog, open_media
from .replenish import AsyncReplenishManager
from .storage import StateStorage, StoredStateError, Transaction, writer_lock


class EvaluateRequest(BaseModel):
    model_config = ConfigDict(extra="forbid")

    character_id: Identifier
    owner_id: Identifier | None = None
    request_id: Annotated[str, StringConstraints(pattern=r"^[A-Za-z0-9_][A-Za-z0-9_.:-]{0,127}$")]
    user_text: str = Field(default="", max_length=16_384)
    allow_media: StrictBool = True
    include_verified_local_path: StrictBool = False
    mode: Literal["daily", "scene", "wardrobe", "try_on", "wear", "context"] | None = None
    scene_hint: str | None = Field(default=None, max_length=128)
    outfit_hint: str | None = Field(default=None, max_length=128)
    occasion: Literal["outing", "lounge", "casual"] | None = None
    prefer_gif: StrictBool = False


class ReplenishConfigUpdate(BaseModel):
    enabled: bool | None = None
    preset: str | None = None
    max_daily_count: int | None = None
    min_interval_minutes: int | None = None
    max_daily_cny: float | None = None
    model: str | None = None
    acknowledged_billing: bool | None = None
    api_key: str | None = None


class ActiveCharacterUpdate(BaseModel):
    character_id: Identifier
    name: str = ""
    style_anchor: str | None = None
    reference_image: str | None = None


DeliveryStatus = Literal["RESERVED", "CONFIRMED", "RELEASED", "UNKNOWN"]
_DELIVERY_ID = re.compile(r"([a-z0-9][a-z0-9_-]{0,63})\.[0-9a-f]{32}")


def _engine(
    config: ServiceConfig,
    character_id: str,
    tx: Transaction,
    catalog: dict[str, dict] | None = None,
    *,
    base_character_id: str | None = None,
) -> LifeEngine:
    template_id = base_character_id or (character_id if character_id in config.characters else next(iter(config.characters)))
    character = config.characters[template_id]
    return LifeEngine(
        LifeConfig(
            assets_dir=character.assets_dir,
            state_dir=config.data_dir,
            timezone=character.timezone,
            cooldown_minutes=character.cooldown_minutes,
            try_on_minutes=character.try_on_minutes,
            try_on_limit=character.try_on_limit,
            photo_limit=character.photo_limit,
            onboarding_photo_limit=character.onboarding_photo_limit,
            sticky_ttl_seconds=character.photo_window_minutes * 60,
            manifest_path=character.manifest_path,
            character_id=character_id,
            default_character_id=template_id,
        ),
        state_store=tx,
        asset_loader=(lambda: list(catalog.values())) if catalog is not None else None,
    )


def _find_delivery(tx: Transaction, delivery_id: str) -> dict:
    delivery = tx.deliveries.get(delivery_id)
    if delivery is None:
        raise HTTPException(404, "Delivery not found")
    return delivery


def _delivery_output(delivery: dict) -> dict:
    return {name: delivery[name] for name in ("delivery_id", "character_id", "request_id", "item_id", "status", "updated_at")}


def create_app(
    config: ServiceConfig,
    *,
    settings_path: Path | str = DEFAULT_SETTINGS_PATH,
    replenish_http_post: HttpPostFn | None = None,
) -> FastAPI:
    auth = OwnerAuth(config.owners)
    signer = MediaSigner(config)
    opaque_media = OpaqueMediaStore(config)
    storage = StateStorage(config)
    settings_file = Path(settings_path)
    replenish = AsyncReplenishManager(
        config,
        settings_path=settings_file,
        http_post=replenish_http_post,
    )

    @asynccontextmanager
    async def lifespan(app: FastAPI):
        with writer_lock(config):
            app.state.ready = True
            try:
                yield
            finally:
                app.state.ready = False
                replenish.shutdown()

    app = FastAPI(title="Feiyu Core API", version="1", lifespan=lifespan, openapi_url=None)
    app.state.ready = False
    bearer = HTTPBearer(auto_error=False)

    def current_owner(credentials: HTTPAuthorizationCredentials | None = Depends(bearer)) -> str:
        owner = auth.lookup(credentials.credentials) if credentials else None
        if owner is None:
            raise HTTPException(401, "Valid bearer token required", headers={"WWW-Authenticate": "Bearer"})
        if not app.state.ready:
            raise HTTPException(503, "Core service is not ready")
        return owner

    def default_character_for(owner_id: str) -> str:
        allowed = config.owners[owner_id].character_ids
        return sorted(allowed)[0] if allowed else next(iter(config.characters))

    def resolve_character(requested_id: str, owner_id: str) -> tuple[str, str]:
        default_cid = default_character_for(owner_id)
        char_state = effective_characters_state(settings_file, default_character_id=default_cid)
        cid = char_state["active_character_id"] if requested_id == "active" else requested_id
        if cid in config.owners[owner_id].character_ids:
            return cid, cid
        if cid in config.characters:
            raise HTTPException(404, "Character not found")
        if cid in char_state["characters"] and config.owners[owner_id].character_ids:
            return cid, default_cid
        raise HTTPException(404, "Character not found")

    def catalog_for(
        character_id: str, owner_id: str | None = None, *, base_character_id: str | None = None
    ) -> dict[str, dict]:
        try:
            return load_catalog(
                config, character_id, owner_id=owner_id, base_character_id=base_character_id
            )
        except (OSError, ValueError, RuntimeError) as exc:
            raise HTTPException(503, "Asset catalogue is unavailable") from exc

    def delivery_character(delivery_id: str, owner_id: str) -> tuple[str, str]:
        match = _DELIVERY_ID.fullmatch(delivery_id)
        if match is None:
            raise HTTPException(404, "Delivery not found")
        try:
            return resolve_character(match[1], owner_id)
        except HTTPException:
            raise HTTPException(404, "Delivery not found") from None

    def characters_summary(owner_id: str) -> dict:
        default_cid = default_character_for(owner_id)
        char_state = effective_characters_state(settings_file, default_character_id=default_cid)
        profiles = dict(char_state["characters"])
        for static_cid in config.owners[owner_id].character_ids:
            profiles.setdefault(static_cid, {
                "id": static_cid, "name": static_cid, "style_anchor": "", "reference_image": "",
            })
        rep_enabled = bool(effective_replenish_config(settings_file).get("enabled"))
        rows = []
        for cid, profile in profiles.items():
            if cid in config.characters and cid not in config.owners[owner_id].character_ids:
                continue
            base_cid = cid if cid in config.characters else default_cid
            try:
                items = list(load_catalog(config, cid, owner_id=owner_id, base_character_id=base_cid).values())
            except (OSError, ValueError, RuntimeError):
                items = []
            try_on_items = [x for x in items if x.get("mode") == "try_on"]
            daily_items = [x for x in items if x.get("mode") != "try_on"]
            has_day = any(x.get("time_slot") == "day" for x in daily_items)
            has_evening_or_night = any(x.get("time_slot") in ("evening", "late_night") for x in daily_items)
            has_mirror = bool(try_on_items)
            ready = has_day and has_evening_or_night and has_mirror
            missing_hints = []
            if not has_day:
                missing_hints.append("日间居家照")
            if not has_evening_or_night:
                missing_hints.append("傍晚/深夜照")
            if not has_mirror:
                missing_hints.append("1 张试衣镜图")
            if ready:
                hint = "基础图库已就绪"
            elif rep_enabled:
                hint = f"建议补充{'、'.join(missing_hints)}（已开启边聊边补图）"
            else:
                hint = f"建议先补齐{'、'.join(missing_hints)}，或开启边聊边补图"
            rows.append({
                "id": cid,
                "name": profile.get("name") or cid,
                "active": cid == char_state["active_character_id"],
                "total_assets": len(items),
                "daily_count": len(daily_items),
                "try_on_count": len(try_on_items),
                "has_day": has_day,
                "has_evening_or_night": has_evening_or_night,
                "has_mirror": has_mirror,
                "ready": ready,
                "readiness_hint": hint,
                "style_anchor": profile.get("style_anchor") or "",
                "reference_image": profile.get("reference_image") or "",
            })
        return {
            "active_character_id": char_state["active_character_id"],
            "characters": rows,
        }

    @app.exception_handler(StoredStateError)
    async def unavailable(_request: Request, _exc: StoredStateError) -> JSONResponse:
        return JSONResponse(status_code=503, content={"detail": "Core state is unavailable"})

    @app.get("/healthz")
    def health(_owner: str = Depends(current_owner)) -> dict:
        return {"ok": True}

    def photo_status(owner: str) -> dict:
        status = replenish.status_snapshot()
        status["recent_tasks"] = [row for row in status["recent_tasks"] if row.get("owner_id") == owner]
        shares = []
        for character_id in config.owners[owner].character_ids:
            with storage.transaction(character_id, owner) as tx:
                shares.extend({
                    "at": row["updated_at"], "scene": row.get("scene_tag"),
                    "origin": row.get("photo_origin", "unknown"),
                } for row in tx.deliveries.values() if row.get("status") == "CONFIRMED")
        status["recent_shares"] = sorted(shares, key=lambda row: row["at"], reverse=True)[:5]
        status.update(characters_summary(owner))
        return status

    @app.get("/v1/characters")
    def list_characters(response: Response, owner_id: str = Depends(current_owner)) -> dict:
        response.headers["Cache-Control"] = "no-store"
        return {"ok": True, **characters_summary(owner_id)}

    @app.post("/v1/characters/active")
    def set_active_character(
        req: ActiveCharacterUpdate, response: Response, owner_id: str = Depends(current_owner)
    ) -> dict:
        response.headers["Cache-Control"] = "no-store"
        default_cid = default_character_for(owner_id)
        if req.character_id in config.characters and req.character_id not in config.owners[owner_id].character_ids:
            raise HTTPException(404, "Character not found")
        try:
            upsert_character_profile(
                settings_file,
                req.character_id,
                name=req.name,
                style_anchor=req.style_anchor,
                reference_image=req.reference_image,
                set_active=True,
                default_character_id=default_cid,
            )
        except ValueError as exc:
            raise HTTPException(400, str(exc)) from None
        except OSError:
            raise HTTPException(500, "无法保存当前角色设置。") from None
        return {"ok": True, **characters_summary(owner_id)}

    @app.get("/v1/replenish/status")
    def replenish_status(response: Response, _owner: str = Depends(current_owner)) -> dict:
        response.headers["Cache-Control"] = "no-store"
        return {"ok": True, **photo_status(_owner)}

    @app.post("/v1/replenish/config")
    def update_replenish(req: ReplenishConfigUpdate, response: Response, _owner: str = Depends(current_owner)) -> dict:
        response.headers["Cache-Control"] = "no-store"
        try:
            if req.api_key is not None:
                save_key(settings_file, normalize_key(req.api_key), SEEDREAM_PROVIDER)
            updates = req.model_dump(exclude={"api_key"}, exclude_none=True)
            if updates:
                save_replenish_config(settings_file, updates)
        except ValueError as exc:
            raise HTTPException(400, str(exc)) from None
        except OSError:
            raise HTTPException(500, "无法保存异步补图设置。") from None
        return {"ok": True, **photo_status(_owner)}

    @app.post("/v1/life/evaluate")
    def evaluate(req: EvaluateRequest, response: Response, owner_id: str = Depends(current_owner)) -> dict:
        if req.owner_id is not None and req.owner_id != owner_id:
            raise HTTPException(403, "Owner does not match bearer token")
        if req.include_verified_local_path and not config.owners[owner_id].trusted_local_paths:
            raise HTTPException(403, "Trusted local media is not enabled for this owner")
        character_id, base_character_id = resolve_character(req.character_id, owner_id)
        # Preserve existing on-disk receipts, including explicitly supplied defaults.
        excluded = {"request_id", "owner_id"}
        if req.mode is None:
            excluded.add("mode")
        if req.scene_hint is None:
            excluded.add("scene_hint")
        if req.outfit_hint is None:
            excluded.add("outfit_hint")
        if req.occasion is None:
            excluded.add("occasion")
        if not req.prefer_gif:
            excluded.add("prefer_gif")
        fingerprint = hashlib.sha256(req.model_dump_json(exclude=excluded).encode()).hexdigest()

        with storage.transaction(character_id, owner_id) as tx, ExitStack() as after_commit:
            receipt = tx.requests.get(req.request_id)
            if receipt is not None:
                if receipt["fingerprint"] != fingerprint:
                    raise HTTPException(409, "request_id already used for different content")
                response.headers["Idempotency-Replayed"] = "true"
                return receipt["response"]

            catalog = catalog_for(character_id, owner_id, base_character_id=base_character_id)
            sticky = tx.state.get("sticky_state")
            if sticky and catalog.get(sticky.get("item_id"), {}).get("abs_path") != sticky.get("media_path"):
                tx.state["sticky_state"] = None
            intent = parse_life_intent(req.user_text)
            context_only = req.mode == "context"
            can_send = not context_only and req.allow_media and tx.pending_delivery_id is None
            engine = _engine(
                config,
                character_id,
                Transaction(state=dict(tx.state)) if context_only else tx,
                catalog,
                base_character_id=base_character_id,
            )

            def select_photo(*, fallback: bool = False) -> dict:
                return engine.evaluate(
                    mode=req.mode,
                    user_text=req.user_text,
                    record_send=can_send,
                    defer_send=True,
                    explicit_media_request=intent["explicit_media"],
                    force_new_place=intent["change_place"],
                    force_new_pose=intent["change_pose"],
                    prefer_chibi=intent["prefer_chibi"],
                    prefer_gif=intent["prefer_gif"],
                    scene_hint=req.scene_hint,
                    outfit_hint=req.outfit_hint,
                    occasion=req.occasion,
                    soft_gif=req.prefer_gif,
                    allow_scene_outfit_fallback=fallback,
                )

            result = select_photo()
            if can_send:
                after_commit.enter_context(replenish.plan_gap(
                    character_id=character_id,
                    owner_id=owner_id,
                    result=result,
                    catalog=catalog,
                    req_mode=req.mode,
                    scene_hint=req.scene_hint,
                    outfit_hint=req.outfit_hint,
                ))
            media_path = result.pop("media_path", None)
            result.pop("raw_media_path", None)
            result.update({
                "delivery_id": None,
                "media_url": None,
                "verified_local_path": None,
                "blocking_delivery_id": tx.pending_delivery_id if req.allow_media else None,
            })
            if result["should_send_image"]:
                delivery_id = f"{character_id}.{uuid4().hex}"
                item_id = result["item_id"]
                tx.pending_delivery_id = delivery_id
                tx.deliveries[delivery_id] = {
                    "delivery_id": delivery_id,
                    "character_id": character_id,
                    "request_id": req.request_id,
                    "status": "RESERVED",
                    "item_id": item_id,
                    "media_path": media_path,
                    "photo_origin": catalog[item_id]["photo_origin"],
                    "scene_tag": result["scene_tag"],
                    "mode": result.get("mode", "daily"),
                    "outfit": result.get("outfit_id", ""),
                    "resend": result.get("resend", False),
                    "selected_at": (datetime.now(timezone.utc).timestamp() if result.get("mode") == "try_on"
                                    else tx.state["sticky_state"]["rolled_at"]),
                    "updated_at": datetime.now(timezone.utc).isoformat(),
                }
                result.update({
                    "delivery_id": delivery_id,
                    "media_url": signer.url(character_id, owner_id, item_id, delivery_id),
                })
                if req.include_verified_local_path:
                    opened = open_media(catalog[item_id])
                    if opened is not None:
                        stream, _ = opened
                        stream.close()
                        result["verified_local_path"] = media_path
                        result["opaque_media_url"] = opaque_media.issue(
                            character_id, owner_id, item_id, delivery_id
                        )
            tx.requests[req.request_id] = {"fingerprint": fingerprint, "response": result}
            storage.commit(character_id, owner_id, tx)
            response.headers["Idempotency-Replayed"] = "false"

        return result

    @app.get("/v1/deliveries/{delivery_id}")
    def delivery_status(delivery_id: str, owner_id: str = Depends(current_owner)) -> dict:
        character_id, _ = delivery_character(delivery_id, owner_id)
        with storage.transaction(character_id, owner_id) as tx:
            return _delivery_output(_find_delivery(tx, delivery_id))

    def update_delivery(delivery_id: str, owner_id: str, destination: DeliveryStatus) -> dict:
        character_id, base_character_id = delivery_character(delivery_id, owner_id)
        with storage.transaction(character_id, owner_id) as tx:
            delivery = _find_delivery(tx, delivery_id)
            if delivery["status"] == destination:
                return _delivery_output(delivery)
            if delivery["status"] not in ("RESERVED", "UNKNOWN"):
                raise HTTPException(409, "Delivery already resolved with a different outcome")
            now = datetime.now(timezone.utc)
            if destination == "CONFIRMED":
                _engine(config, character_id, tx, base_character_id=base_character_id).confirm_delivery(
                    media_path=delivery["media_path"],
                    scene_tag=delivery["scene_tag"],
                    selected_at=delivery["selected_at"],
                    mode=delivery.get("mode", "daily"),
                    outfit=delivery.get("outfit", ""),
                    resend=delivery.get("resend", False),
                    now_dt=now,
                )
            delivery.update(status=destination, updated_at=now.isoformat())
            if destination != "UNKNOWN":
                tx.pending_delivery_id = None
            storage.commit(character_id, owner_id, tx)
            return _delivery_output(delivery)

    @app.post("/v1/deliveries/{delivery_id}/confirm")
    def confirm_delivery(delivery_id: str, owner_id: str = Depends(current_owner)) -> dict:
        return update_delivery(delivery_id, owner_id, "CONFIRMED")

    @app.post("/v1/deliveries/{delivery_id}/release")
    def release_delivery(delivery_id: str, owner_id: str = Depends(current_owner)) -> dict:
        return update_delivery(delivery_id, owner_id, "RELEASED")

    @app.post("/v1/deliveries/{delivery_id}/unknown")
    def mark_unknown(delivery_id: str, owner_id: str = Depends(current_owner)) -> dict:
        return update_delivery(delivery_id, owner_id, "UNKNOWN")

    @app.get("/v1/characters/{character_id}/owners/{owner_id}/media/{item_id:path}")
    def get_media(
        character_id: Identifier,
        owner_id: Identifier,
        item_id: str,
        request: Request,
        delivery_id: str = "",
        expires: int = 0,
        sig: str = "",
        credentials: HTTPAuthorizationCredentials | None = Depends(bearer),
    ) -> StreamingResponse:
        if request.headers.get("Authorization") and (credentials is None or auth.lookup(credentials.credentials) != owner_id):
            raise HTTPException(403, "Owner does not match media signature")
        if not signer.valid(character_id, owner_id, item_id, delivery_id, expires, sig):
            raise HTTPException(403, "Invalid or expired media signature")
        if not app.state.ready:
            raise HTTPException(503, "Core service is not ready")
        if owner_id not in config.owners:
            raise HTTPException(404, "Image not found")
        resolved_cid, base_cid = resolve_character(character_id, owner_id)
        item = catalog_for(resolved_cid, owner_id, base_character_id=base_cid).get(item_id)
        if not item:
            raise HTTPException(404, "Image not found")
        with storage.transaction(character_id, owner_id) as tx:
            delivery = _find_delivery(tx, delivery_id)
            if (
                delivery["item_id"] != item_id
                or delivery["media_path"] != item["abs_path"]
                or delivery["status"] not in ("RESERVED", "CONFIRMED")
            ):
                raise HTTPException(404, "Image not found for this delivery")
        opened = open_media(item)
        if opened is None:
            raise HTTPException(404, "Image not found")
        stream, content_type = opened

        def stream_image():
            with stream:
                yield from iter(lambda: stream.read(64 * 1024), b"")

        return StreamingResponse(
            stream_image(),
            media_type=content_type,
            headers={"Cache-Control": "no-store", "X-Content-Type-Options": "nosniff"},
            background=BackgroundTask(stream.close),
        )

    @app.get("/v1/media/{opaque_id}")
    def get_opaque_media(opaque_id: str) -> StreamingResponse:
        if not app.state.ready:
            raise HTTPException(503, "Core service is not ready")
        record = opaque_media.lookup(opaque_id)
        if record is None:
            raise HTTPException(404, "Image not found")
        character_id = str(record.get("character_id") or "")
        owner_id = str(record.get("owner_id") or "")
        item_id = str(record.get("item_id") or "")
        delivery_id = str(record.get("delivery_id") or "")
        if owner_id not in config.owners:
            raise HTTPException(404, "Image not found")
        try:
            resolved_cid, base_cid = resolve_character(character_id, owner_id)
        except HTTPException:
            raise HTTPException(404, "Image not found") from None
        item = catalog_for(resolved_cid, owner_id, base_character_id=base_cid).get(item_id)
        if not item:
            raise HTTPException(404, "Image not found")
        with storage.transaction(character_id, owner_id) as tx:
            delivery = _find_delivery(tx, delivery_id)
            if (
                delivery["item_id"] != item_id
                or delivery["media_path"] != item["abs_path"]
                or delivery["status"] not in ("RESERVED", "CONFIRMED")
            ):
                raise HTTPException(404, "Image not found for this delivery")
        opened = open_media(item)
        if opened is None:
            raise HTTPException(404, "Image not found")
        stream, content_type = opened

        def stream_opaque():
            with stream:
                yield from iter(lambda: stream.read(64 * 1024), b"")

        return StreamingResponse(
            stream_opaque(),
            media_type=content_type,
            headers={"Cache-Control": "private, max-age=86400", "X-Content-Type-Options": "nosniff"},
            background=BackgroundTask(stream.close),
        )

    return app
