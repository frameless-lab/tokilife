"""FastAPI backend for the lightweight Studio WebUI MVP (Package B Phase 1)."""
from __future__ import annotations

import argparse
from concurrent.futures import ThreadPoolExecutor
from contextlib import nullcontext
from datetime import datetime, timezone
from ipaddress import ip_address
import json
import mimetypes
import os
from pathlib import Path
import re
import subprocess
import sys
import threading
import time
import uuid
from typing import Any
from urllib.parse import urlencode

from fastapi import FastAPI, File, Form, Header, HTTPException, Query, Request, Response, UploadFile
from fastapi.responses import FileResponse, HTMLResponse
from fastapi.staticfiles import StaticFiles
from pydantic import BaseModel, Field

REPO_ROOT = Path(__file__).resolve().parents[2]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from core.image_gen import create_provider, load_provider_config  # noqa: E402
from core.image_gen.archive import (  # noqa: E402
    atomic_write_json,
    directory_lock,
    read_archive_records,
    rebuild_archive,
    validate_image_file,
)
from core.image_gen.base import HttpPostFn, ensure_compact_no_proxy  # noqa: E402
from tools import studio_gen  # noqa: E402
from tools.studio_webui.catalog import DEFAULT_CHANNEL, StudioChannel  # noqa: E402
from tools.studio_webui.library import (  # noqa: E402
    publish_to_assets_library,
    publish_to_reference_library,
    scan_local_library,
)
from tools.studio_webui.presets import (  # noqa: E402
    TRAFFIC_LIGHT_RULES,
    get_stages,
    get_starter_presets,
    starter_recipes,
)
from tools.studio_webui.settings import (  # noqa: E402
    DEFAULT_CHARACTER_ID,
    DEFAULT_SETTINGS_PATH,
    KEY_FIELD,
    LIBRARY_PATH_FIELDS,
    REPLENISH_PRESETS,
    SEEDREAM_PROVIDER,
    effective_characters_state,
    effective_key,
    effective_library_paths,
    effective_replenish_config,
    normalize_character_id,
    normalize_key,
    save_active_character_id,
    save_key,
    save_library_paths,
    save_replenish_config,
    upsert_character_profile,
)

STATIC_DIR = Path(__file__).resolve().parent / "static"
ALLOWED_IMAGE_EXTS = {".png", ".jpg", ".jpeg", ".webp", ".gif"}
DEFAULT_WORK_DIR = REPO_ROOT / "studio-out"
BUILTIN_STYLE_ANCHOR = REPO_ROOT / ".agents/skills/character-card-builder/assets/style-anchor.png"
CREATE_NO_WINDOW = getattr(subprocess, "CREATE_NO_WINDOW", 0x08000000)

_EXPLORER_FOCUS_PS = r"""
$target = [string]$env:FEIYU_EXPLORER_TARGET
if (-not $target) { exit 0 }
$target = $target.TrimEnd('\')
Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class FeiyuWinFocus {
  [DllImport("user32.dll")] public static extern IntPtr GetForegroundWindow();
  [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr hWnd, out uint pid);
  [DllImport("kernel32.dll")] public static extern uint GetCurrentThreadId();
  [DllImport("user32.dll")] public static extern bool AttachThreadInput(uint idAttach, uint idAttachTo, bool fAttach);
  [DllImport("user32.dll")] public static extern bool ShowWindow(IntPtr hWnd, int nCmdShow);
  [DllImport("user32.dll")] public static extern bool BringWindowToTop(IntPtr hWnd);
  [DllImport("user32.dll")] public static extern bool SetForegroundWindow(IntPtr hWnd);
  public static void Activate(IntPtr hwnd) {
    if (hwnd == IntPtr.Zero) return;
    ShowWindow(hwnd, 9);
    IntPtr fg = GetForegroundWindow();
    uint fgPid;
    uint fgTid = GetWindowThreadProcessId(fg, out fgPid);
    uint curTid = GetCurrentThreadId();
    bool attached = (fgTid != 0 && fgTid != curTid) && AttachThreadInput(curTid, fgTid, true);
    try {
      BringWindowToTop(hwnd);
      SetForegroundWindow(hwnd);
    } finally {
      if (attached) AttachThreadInput(curTid, fgTid, false);
    }
  }
}
'@
$shell = New-Object -ComObject Shell.Application
for ($i = 0; $i -lt 6; $i++) {
  foreach ($w in $shell.Windows()) {
    try {
      $p = [string]$w.Document.Folder.Self.Path
      if ($p.TrimEnd('\') -ieq $target) {
        [FeiyuWinFocus]::Activate([IntPtr]$w.HWND)
        exit 0
      }
    } catch {}
  }
  Start-Sleep -Milliseconds 180
}
""".strip()


def _focus_explorer_window(target: Path) -> None:
    """Best-effort bring the Windows Explorer window for target to the foreground."""
    if sys.platform != "win32":
        return
    try:
        env = os.environ.copy()
        env["FEIYU_EXPLORER_TARGET"] = str(target)
        subprocess.run(
            ["powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", _EXPLORER_FOCUS_PS],
            env=env,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            stdin=subprocess.DEVNULL,
            creationflags=CREATE_NO_WINDOW,
            timeout=4,
        )
    except Exception:
        pass


def _focus_explorer_window_async(target: Path) -> None:
    """Trigger best-effort Explorer window activation without blocking HTTP response."""
    if sys.platform != "win32":
        return
    try:
        threading.Thread(target=_focus_explorer_window, args=(target,), daemon=True).start()
    except Exception:
        pass
BUILTIN_SCENES_DIR = Path(__file__).resolve().parent / "builtin_scenes"
BUILTIN_SCENE_LABELS: dict[str, str] = {
    "living_room_afternoon": "客厅午后",
    "study_desk_day": "书桌日间",
    "bedroom_cozy_night": "卧室柔光",
}
BUILTIN_SCENE_PREFIX = "builtin_scene:"
BUILTIN_OUTFITS_DIR = Path(__file__).resolve().parent / "builtin_outfits"
BUILTIN_OUTFIT_LABELS: dict[str, str] = {}
BUILTIN_OUTFIT_PREFIX = "builtin_outfit:"


def _scan_builtin_dir(directory: Path, labels: dict[str, str]) -> dict[str, Path]:
    if not directory.is_dir():
        return {}
    ordered: dict[str, Path] = {}
    for stem in labels:
        candidate = directory / f"{stem}.png"
        if candidate.is_file():
            ordered[stem] = candidate.resolve()
    for p in sorted(directory.iterdir()):
        if p.is_file() and p.suffix.lower() in ALLOWED_IMAGE_EXTS and p.stem not in ordered:
            ordered[p.stem] = p.resolve()
    return ordered


def _builtin_scene_map() -> dict[str, Path]:
    return _scan_builtin_dir(BUILTIN_SCENES_DIR, BUILTIN_SCENE_LABELS)


def _builtin_outfit_map() -> dict[str, Path]:
    return _scan_builtin_dir(BUILTIN_OUTFITS_DIR, BUILTIN_OUTFIT_LABELS)


def _list_builtin_scenes() -> list[dict[str, Any]]:
    return [
        {
            "id": scene_id,
            "name": BUILTIN_SCENE_LABELS.get(scene_id, scene_id),
            "preview_url": f"/api/studio/scenes/{scene_id}/file",
        }
        for scene_id in _builtin_scene_map()
    ]


def _list_builtin_outfits() -> list[dict[str, Any]]:
    return [
        {
            "id": outfit_id,
            "name": BUILTIN_OUTFIT_LABELS.get(outfit_id, outfit_id),
            "preview_url": f"/api/studio/outfits/{outfit_id}/file",
        }
        for outfit_id in _builtin_outfit_map()
    ]


def _resolve_ref_path(raw_ref: str) -> Path:
    value = str(raw_ref).strip()
    if value.startswith(BUILTIN_SCENE_PREFIX):
        scene_id = value.removeprefix(BUILTIN_SCENE_PREFIX).strip()
        scene_path = _builtin_scene_map().get(scene_id)
        if scene_path is None or not scene_path.is_file():
            raise HTTPException(400, f"未知的内置 2D 空镜：{scene_id}")
        return scene_path
    if value.startswith(BUILTIN_OUTFIT_PREFIX):
        outfit_id = value.removeprefix(BUILTIN_OUTFIT_PREFIX).strip()
        outfit_path = _builtin_outfit_map().get(outfit_id)
        if outfit_path is None or not outfit_path.is_file():
            raise HTTPException(400, f"未知的内置参考穿搭：{outfit_id}")
        return outfit_path
    return Path(value)


def _safe_filename(name: str) -> str:
    cleaned = re.sub(r"[^A-Za-z0-9._\-\u4e00-\u9fff]+", "_", Path(name).name).strip("._")
    return cleaned or f"img_{uuid.uuid4().hex[:8]}.png"


def _safe_shot_id(shot_id: str) -> str:
    cleaned = re.sub(r"[^A-Za-z0-9._\-]+", "_", shot_id.strip()).strip("._")
    return cleaned or "shot_01"


def _image_url(path: Path) -> str:
    return "/api/studio/file?" + urlencode({"path": str(path), "t": path.stat().st_mtime_ns})


def _next_standard_shot_id(work_dir: Path, start: int = 1, width: int = 2) -> str:
    highest = start - 1
    for path in work_dir.iterdir() if work_dir.is_dir() else ():
        match = re.fullmatch(r"shot_(\d+)\.png", path.name, re.IGNORECASE)
        if match:
            highest = max(highest, int(match[1]))
    return f"shot_{highest + 1:0{width}d}"


class OpenOutputRequest(BaseModel):
    work_dir: str = ""


class JobCreateRequest(BaseModel):
    mode: str = "single"  # single | batch | rerun
    work_dir: str
    provider: str = ""
    channel: str = ""
    model: str = ""
    size: str = "1920x1080"
    transparent: bool = False
    dry_run: bool = False
    shot_id: str = "shot_01"
    shot_mode: str = "standard"
    scene_tag: str = "default"
    prompt: str = ""
    ref_images: list[str] | None = None
    batch_shots: list[dict[str, Any]] = Field(default_factory=list)
    force: bool = False
    as_new_version: bool = False
    preset_id: str | None = None
    use_builtin_style_anchor: bool = True
    rerun_output: str | None = None
    plan_id: str | None = None


class EstimateRequest(JobCreateRequest):
    work_dir: str | None = None
    ref_count: int = 0


def _apply_preset_defaults(req: JobCreateRequest, channel: StudioChannel) -> tuple[JobCreateRequest, dict | None]:
    if req.mode != "single" or req.preset_id is None:
        return req, None
    preset = next((item for item in starter_recipes(channel) if item["id"] == req.preset_id), None)
    if preset is None:
        raise HTTPException(400, "未知的新手配方。")
    defaults = {key: preset[key] for key in ("size", "transparent", "shot_mode", "scene_tag")
                if key not in req.model_fields_set}
    defaults["model"] = req.model.strip() or preset["model"]
    return req.model_copy(update=defaults), preset


def _prepare_starter_job(req: JobCreateRequest, channel: StudioChannel) -> JobCreateRequest:
    req, preset = _apply_preset_defaults(req, channel)
    if preset is None:
        return req
    refs = [path for path in req.ref_images or [] if path.strip()]
    slots = preset["reference_slots"]
    min_refs = sum(1 for slot in slots if slot["required"])
    max_refs = len(slots)
    if not (min_refs <= len(refs) <= max_refs):
        if min_refs == max_refs:
            raise HTTPException(400, f"「{preset['name']}」请按顺序上传 {max_refs} 张参考图。")
        raise HTTPException(400, f"「{preset['name']}」请上传 {min_refs}~{max_refs} 张参考图。")

    use_style = preset["use_builtin_style_anchor"] and req.use_builtin_style_anchor
    plain_prompt = preset["prompt_without_style_anchor"]
    styled_prompt = preset["prompt_template"]
    style_note = styled_prompt.removeprefix(plain_prompt)
    prompt = req.prompt.strip()
    if not prompt or prompt in (plain_prompt, styled_prompt):
        prompt = styled_prompt if use_style else plain_prompt
    elif use_style:
        if style_note not in prompt:
            prompt += "\n" + style_note
    elif style_note:
        prompt = prompt.replace(style_note, "").rstrip()

    if len(refs) == 2 and req.preset_id == "fullbody_transparent":
        if "图2" not in prompt or style_note in prompt:
            if use_style:
                prompt = prompt.replace(style_note, "").rstrip()
            if "图2" not in prompt:
                prompt = prompt.rstrip() + "\n以图2作为全身常服穿搭款式参考。"
            if use_style:
                prompt += "\n图3只参考其线条、平涂和阴影；勿沿用图3的五官、发色、发型、瞳色、服装或发饰。"
    if use_style:
        if not BUILTIN_STYLE_ANCHOR.is_file():
            raise HTTPException(500, "仓内公开画风锚图缺失。")
        refs.append(str(BUILTIN_STYLE_ANCHOR))
    indices = re.findall(r"图\s*([0-9０-９]+)(?![0-9０-９Dd])", prompt)
    if any(not 1 <= int(index) <= len(refs) for index in indices):
        raise HTTPException(400, "提示词提到了未提供的参考图，请调整图号或参考图。")
    return req.model_copy(update={"ref_images": refs, "prompt": prompt})


class PromoteRefRequest(BaseModel):
    path: str


class RebuildGalleryRequest(BaseModel):
    work_dir: str
    scan_assets: bool = False


class LibraryConfigRequest(BaseModel):
    characters_dir: str | None = None
    scenes_dir: str | None = None
    whitebox_dir: str | None = None
    outfits_dir: str | None = None
    target_assets_dir: str | None = None


class ReplenishConfigRequest(BaseModel):
    enabled: bool | None = None
    preset: str | None = None
    max_daily_count: int | None = None
    min_interval_minutes: int | None = None
    max_daily_cny: float | None = None
    model: str | None = None
    acknowledged_billing: bool | None = None


class PublishAssetRequest(BaseModel):
    source_path: str
    library_target: str = "life"  # life | characters | outfits | scenes
    asset_name: str = ""
    target_assets_dir: str = ""
    character_id: str = ""
    character_name: str = ""
    activate_character: bool = False
    style_anchor: str | None = None
    mode: str = "daily"
    room: str = "home"
    time_slot: str = "day"
    outfit: str = "12_home_casual"
    scene_tag: str = "sofa"
    activity: str = ""
    keywords: list[str] = Field(default_factory=list)
    outfit_name: str = ""
    outfit_type: str = ""


class StudioCharacterUpdateRequest(BaseModel):
    character_id: str
    name: str = ""
    style_anchor: str | None = None
    reference_image: str | None = None
    set_active: bool = True


def create_app(
    *,
    default_work_dir: Path | str | None = None,
    http_post: HttpPostFn | None = None,
    settings_path: Path | str = DEFAULT_SETTINGS_PATH,
    channel: StudioChannel = DEFAULT_CHANNEL,
) -> FastAPI:
    """Create the FastAPI application for Studio WebUI MVP."""
    ensure_compact_no_proxy()

    app = FastAPI(title="Feiyu Studio WebUI MVP", version="0.1.0")
    if STATIC_DIR.is_dir():
        app.mount("/static", StaticFiles(directory=str(STATIC_DIR)), name="static")

    fallback_work = Path(default_work_dir) if default_work_dir else DEFAULT_WORK_DIR
    executor = ThreadPoolExecutor(max_workers=2, thread_name_prefix="studio-job")
    jobs_lock = threading.Lock()
    server_id = uuid.uuid4().hex
    jobs: dict[str, dict[str, Any]] = {}
    settings_file = Path(settings_path)
    settings_lock = threading.Lock()

    def _channel_config() -> dict:
        return channel.driver_config(load_provider_config())

    def _read_key(options: dict[str, Any]) -> tuple[str, str]:
        try:
            return effective_key(settings_file, options["api_key_env"], channel.id)
        except (OSError, ValueError):
            raise HTTPException(500, "无法读取 Studio 本地 Key 设置，请检查本地配置文件格式。") from None

    def _settings_status() -> dict[str, Any]:
        key, source = _read_key(_channel_config()["providers"][channel.provider])
        return {
            "provider": channel.provider,
            "has_api_key": bool(key),
            "api_key_masked": ("****" + key[-4:] if len(key) > 4 else "****") if key else "",
            "source": source,
        }

    def _work_path(value: str | None) -> Path:
        return Path(value.strip()).expanduser().resolve() if value and value.strip() else fallback_work.resolve()

    def _reference(raw: str) -> Path:
        ref = _resolve_ref_path(raw).expanduser().resolve()
        if ref.suffix.lower() not in ALLOWED_IMAGE_EXTS:
            raise ValueError("参考图仅支持 PNG、JPG、JPEG、WebP 或 GIF 文件。")
        if not ref.is_file():
            raise ValueError(f"参考图文件不存在：{ref}")
        return ref

    def _local_output(work_path: Path, output: Path) -> Path:
        target = output.resolve()
        if not target.is_relative_to(work_path) or target.suffix.lower() not in ALLOWED_IMAGE_EXTS or output.is_symlink():
            raise ValueError("请选择当前输出目录中的图片文件。")
        return target

    def _prepare_plan(req: JobCreateRequest, work_path: Path, config: dict) -> tuple[list[studio_gen.PlannedShot], Any]:
        channel.check_route(req.provider, req.channel)
        req = _prepare_starter_job(req, channel)
        get_driver = studio_gen.driver_lookup(config=config, http_post=http_post)
        if req.mode == "batch":
            default = channel.model(req.model)
            for entry in req.batch_shots:
                channel.check_route(str(entry.get("provider") or ""), str(entry.get("channel") or ""))
            tasks = studio_gen.batch_tasks(
                req.batch_shots, work_path, req.size, req.transparent, default.id, channel.provider, _reference,
            )
            for task in tasks:
                channel.model(task["model"]).validate(task["transparent"], len(task["ref_images"]))
                task["channel"] = channel.id
                task["output_path"] = _local_output(work_path, task["output_path"])
            driver = get_driver(channel.provider, default.id)
            return studio_gen.plan_batch(tasks, work_path, driver, get_driver, force=req.force, dry_run=req.dry_run), driver
        if req.mode not in ("single", "rerun"):
            raise ValueError(f"不支持的任务模式：{req.mode}")
        if not req.prompt.strip():
            raise ValueError("Prompt 不能为空。")

        records = read_archive_records(work_path)
        by_id = {str(row.get("shot_id") or row.get("task_id")): row for row in records}
        paths = {
            key: (work_path / value).resolve()
            for key, row in by_id.items()
            if (value := row.get("output_rel_path") or row.get("output_path"))
        }
        used_paths = set(paths.values())
        sid = req.shot_id if req.mode == "rerun" else _safe_shot_id(req.shot_id)
        output = work_path / f"{sid}.png"
        action = "generate"
        raw_refs = req.ref_images or []
        previous = by_id.get(sid, {})
        if req.mode == "rerun":
            output = paths.get(sid, output)
            if req.rerun_output:
                selected = _local_output(work_path, work_path / req.rerun_output)
                if selected != output or not previous:
                    if selected.parent != work_path or selected.stem != sid or selected in used_paths or not selected.is_file():
                        raise ValueError("选中的图片与镜头记录不一致，请刷新画廊。")
                    output = selected
                    previous = {}
            output = _local_output(work_path, output)
            if not previous and not output.is_file():
                raise ValueError("未找到待重跑的原图，请刷新画廊。")
            if not req.as_new_version and any(key != sid and path == output for key, path in paths.items()):
                raise ValueError("多个镜头共用此文件，请另存新版本。")
            if req.ref_images is None:
                raw_refs = [str(work_path / value) for value in previous.get("ref_rel_paths") or []]
            action = "rerun"
            if req.as_new_version:
                sid, output = studio_gen.next_version(sid, output, set(by_id), used_paths)
                action = "new_version"
            elif not previous and sid in by_id:
                sid, _ = studio_gen.next_version(sid, output, set(by_id), used_paths)
        elif sid in by_id or output.resolve() in used_paths or output.exists() or output.is_symlink():
            match = re.fullmatch(r"shot_(\d+)", sid)
            if match:
                start = int(match[1]) + 1
                width = len(match[1])
                sid = _next_standard_shot_id(work_path, start, width)
                output = work_path / f"{sid}.png"
                while sid in by_id or output.resolve() in used_paths or output.is_symlink():
                    sid = f"shot_{int(sid.split('_')[1]) + 1:0{width}d}"
                    output = work_path / f"{sid}.png"
            else:
                sid, output = studio_gen.next_version(sid, output, set(by_id), used_paths)
        output = _local_output(work_path, output)
        model = req.model.strip()
        if req.mode == "rerun" and previous:
            origin = previous.get("provider") or ""
            channel.check_route(origin, previous.get("channel") or origin)
            if previous.get("model"):
                original = channel.model(previous["model"])
                model = model or original.id
        spec = channel.model(model)
        refs = [_reference(ref) for ref in raw_refs if ref.strip()]
        spec.validate(req.transparent, len(refs))
        driver = get_driver(channel.provider, spec.id)
        shot = studio_gen.plan_shot({
            "shot_id": sid, "shot_mode": req.shot_mode, "scene_tag": req.scene_tag,
            "prompt": studio_gen._apply_shot_mode(req.prompt.strip(), req.shot_mode),
            "ref_images": refs, "channel": channel.id,
            "output_path": output, "size": req.size, "transparent": req.transparent,
        }, work_path, driver, {}, action=action)
        for field in ("batch_shot_id", "batch_target_path", "preset_id"):
            if field in previous and req.mode == "rerun":
                shot.record[field] = previous[field]
        if req.preset_id:
            shot.record["preset_id"] = req.preset_id
        if driver.provider_name == "manual_handoff":
            shot.action = "handoff"
        return [shot], driver

    def _estimate_plan(req: JobCreateRequest, plan: list[studio_gen.PlannedShot]) -> dict:
        summary = studio_gen.summarize_plan(plan)
        if req.mode != "batch":
            return {**summary, **channel.model(plan[0].record["model"]).timing(plan[0].record["transparent"])}
        hints = [
            channel.model(shot.record["model"]).timing(shot.record["transparent"])
            for shot in plan if shot.action != "skip"
        ]
        if not hints:
            return {**summary, "eta_text": f"待生成 0 张，跳过 {summary['skipped']} 张已有成品"}
        eta_min = sum(hint["eta_min_sec"] for hint in hints)
        eta_max = sum(hint["eta_max_sec"] for hint in hints)
        eta = f"预计总耗时 ~{eta_min}–{eta_max} 秒（生成 {len(hints)} 张，跳过 {summary['skipped']} 张）"
        return {**summary, "eta_text": eta}

    def _job_path(work_path: Path, job_id: str) -> Path:
        return work_path / "_jobs" / f"job_{job_id}.json"

    def _save_job(work_path: Path, job: dict) -> None:
        if job.get("request_fingerprint"):
            atomic_write_json(_job_path(work_path, job["job_id"]), job)

    def _run_job(
        job_id: str, req: JobCreateRequest, work_path: Path, config: dict[str, Any], channel_key: str,
    ) -> None:
        started = time.perf_counter()
        with jobs_lock:
            job = jobs[job_id]

        def update(**fields: Any) -> None:
            with jobs_lock:
                message = fields.pop("message", None)
                job.update(fields)
                if message:
                    job["logs"].append(message)
                snapshot = {**job, "logs": list(job["logs"])}
            _save_job(work_path, snapshot)

        def progress(shot: studio_gen.PlannedShot) -> None:
            label = "已跳过" if shot.action == "skip" else "已完成"
            update(completed=job["completed"] + 1, message=f"{label} {shot.record['shot_id']}")

        try:
            with directory_lock(work_path, "generation"):
                plan, driver = _prepare_plan(req, work_path, config)
                estimate = _estimate_plan(req, plan)
                if req.plan_id and req.plan_id != estimate["plan_id"]:
                    raise ValueError("执行计划已变化，未调用生图，请重新估价并确认。")
                update(status="running", total=len(plan), message=f"任务启动（{len(plan)} 个镜头）")
                if req.mode == "batch":
                    summary = studio_gen.execute_batch(plan, work_path, driver, dry_run=req.dry_run, progress=progress)
                    result_payload = {"ok": True, "mode": "batch", "dry_run": req.dry_run, "summary": summary}
                else:
                    shot = plan[0]
                    result = studio_gen.execute_shot(shot, work_path, dry_run=req.dry_run)
                    progress(shot)
                    archive = rebuild_archive(work_path) if not req.dry_run and shot.action != "handoff" else None
                    result_payload = {
                        "ok": result.ok, "mode": req.mode, "shot_id": shot.record["shot_id"],
                        "dry_run": req.dry_run, "channel": channel.id, "archive": archive,
                        "result": {**result.to_dict(), "currency": shot.estimate["currency"]},
                    }
            elapsed = round(time.perf_counter() - started, 2)
            update(status="done", elapsed_seconds=elapsed, result=result_payload, message=f"任务完成（耗时 {elapsed:.2f}s）")
        except Exception as exc:
            error = str(exc)
            if channel_key:
                error = error.replace(channel_key, "****")
            update(status="error", elapsed_seconds=round(time.perf_counter() - started, 2), error=error, message=f"[错误] {error}")

    def _library_payload() -> dict[str, Any]:
        try:
            paths = effective_library_paths(settings_file)
        except (OSError, ValueError):
            paths = {field: "" for field in LIBRARY_PATH_FIELDS}
        return scan_local_library(paths)

    def _replenish_payload() -> dict[str, Any]:
        status = _settings_status()
        try:
            cfg = effective_replenish_config(settings_file, _channel_config()["providers"][channel.provider]["api_key_env"])
        except (OSError, ValueError):
            cfg = {
                "enabled": False,
                "preset": "conservative",
                "max_daily_count": 2,
                "min_interval_minutes": 120,
                "max_daily_cny": 1.0,
                "model": "doubao-seedream-5-5-261028",
                "acknowledged_billing": False,
            }
        return {
            "has_api_key": status["has_api_key"],
            "api_key_masked": status["api_key_masked"],
            "api_key_source": status["source"],
            "config": cfg,
            "presets": REPLENISH_PRESETS,
        }

    @app.get("/", response_class=HTMLResponse)
    def index() -> HTMLResponse:
        index_file = STATIC_DIR / "index.html"
        if not index_file.is_file():
            raise HTTPException(status_code=404, detail="WebUI index.html not found")
        html = index_file.read_text(encoding="utf-8")
        for asset in ("styles.css", "app.js", "theme.js"):
            asset_path = STATIC_DIR / asset
            if asset_path.is_file():
                ver = asset_path.stat().st_mtime_ns
                html = html.replace(f"/static/{asset}", f"/static/{asset}?v={ver}")
        return HTMLResponse(html, headers={"Cache-Control": "no-store"})

    @app.get("/api/studio/bootstrap")
    def bootstrap() -> dict[str, Any]:
        has_key = _settings_status()["has_api_key"]
        return {
            "ok": True,
            "default_work_dir": str(fallback_work),
            **channel.public(),
            "presets": get_stages(channel),
            "traffic_light": TRAFFIC_LIGHT_RULES,
            "builtin_scenes": _list_builtin_scenes(),
            "builtin_outfits": _list_builtin_outfits(),
            "library": _library_payload(),
            "replenish": _replenish_payload(),
            "has_api_key": has_key,
            "has_ark_key": channel.id == SEEDREAM_PROVIDER and has_key,
        }

    @app.get("/api/settings")
    def get_settings(response: Response) -> dict[str, Any]:
        response.headers["Cache-Control"] = "no-store"
        return _settings_status()

    @app.post("/api/settings")
    async def update_settings(request: Request, response: Response) -> dict[str, Any]:
        if request.headers.get("Content-Type", "").split(";", 1)[0].strip().lower() != "application/json":
            raise HTTPException(415, "请使用 application/json 提交 Key 设置。")
        try:
            payload = await request.json()
        except (ValueError, UnicodeError):
            raise HTTPException(400, "Key 设置请求必须是有效的 JSON。") from None
        if not isinstance(payload, dict) or payload.pop("channel", channel.id) != channel.id:
            raise HTTPException(400, "请检查当前渠道并刷新页面。")
        field = KEY_FIELD if channel.id == SEEDREAM_PROVIDER and KEY_FIELD in payload else "api_key"
        if set(payload) != {field}:
            raise HTTPException(400, "请提交 api_key 字段。")
        try:
            key = normalize_key(payload[field])
        except ValueError as exc:
            raise HTTPException(400, str(exc)) from None
        response.headers["Cache-Control"] = "no-store"
        with settings_lock:
            try:
                save_key(settings_file, key, channel.id)
            except (OSError, ValueError):
                raise HTTPException(500, "无法保存 Studio 本地 Key 设置。") from None
            return _settings_status()

    @app.get("/api/presets")
    def get_presets() -> dict[str, Any]:
        return {
            "ok": True,
            **channel.public(),
            "presets": get_starter_presets(channel, _channel_config()),
            "builtin_scenes": _list_builtin_scenes(),
            "builtin_outfits": _list_builtin_outfits(),
            "library": _library_payload(),
        }

    @app.get("/api/studio/library")
    def get_library() -> dict[str, Any]:
        return {"ok": True, **_library_payload()}

    @app.get("/api/studio/replenish")
    def get_replenish(response: Response) -> dict[str, Any]:
        response.headers["Cache-Control"] = "no-store"
        return {"ok": True, **_replenish_payload()}

    @app.post("/api/studio/replenish")
    def update_replenish(req: ReplenishConfigRequest, response: Response) -> dict[str, Any]:
        response.headers["Cache-Control"] = "no-store"
        updates = req.model_dump(exclude_none=True)
        env_name = _channel_config()["providers"][channel.provider]["api_key_env"]
        with settings_lock:
            try:
                save_replenish_config(settings_file, updates, env_name=env_name)
            except ValueError as exc:
                raise HTTPException(400, str(exc)) from None
            except OSError:
                raise HTTPException(500, "无法保存异步自动补图设置。") from None
        return {"ok": True, **_replenish_payload()}

    @app.post("/api/studio/library/config")
    def update_library_config(req: LibraryConfigRequest) -> dict[str, Any]:
        updates = {
            field: getattr(req, field)
            for field in LIBRARY_PATH_FIELDS
            if getattr(req, field) is not None
        }
        with settings_lock:
            try:
                save_library_paths(settings_file, updates)
            except ValueError as exc:
                raise HTTPException(400, str(exc)) from None
            except OSError:
                raise HTTPException(500, "无法保存本地素材库路径设置。") from None
        return {"ok": True, **_library_payload()}

    def _allowed_studio_roots(extra_dir: Path | None = None) -> list[Path]:
        studio_root = Path(__file__).resolve().parent
        roots: list[Path] = [
            _work_path(None),
            studio_root / "builtin_scenes",
            studio_root / "builtin_outfits",
            STATIC_DIR,
            BUILTIN_STYLE_ANCHOR.parent,
        ]
        if extra_dir is not None:
            roots.append(extra_dir)
        try:
            configured = effective_library_paths(settings_file)
        except (OSError, ValueError):
            configured = {}
        for raw_dir in configured.values():
            raw_s = str(raw_dir or "").strip()
            if raw_s:
                roots.append(Path(raw_s).expanduser())
        resolved: list[Path] = []
        for root in roots:
            try:
                resolved.append(root.resolve())
            except OSError:
                continue
        return resolved

    def _is_within_allowed_roots(target: Path, extra_dir: Path | None = None) -> bool:
        try:
            resolved_target = target.resolve()
        except OSError:
            return False
        target_str = os.path.normcase(str(resolved_target))
        for root in _allowed_studio_roots(extra_dir):
            root_str = os.path.normcase(str(root))
            try:
                if os.path.commonpath([target_str, root_str]) == root_str:
                    return True
            except ValueError:
                continue
        return False

    def _studio_characters_snapshot() -> dict[str, Any]:
        char_state = effective_characters_state(settings_file, default_character_id=DEFAULT_CHARACTER_ID)
        profiles = dict(char_state["characters"])
        try:
            configured = effective_library_paths(settings_file)
        except (OSError, ValueError):
            configured = {}
        rep_enabled = bool(effective_replenish_config(settings_file).get("enabled"))
        target_raw = str(configured.get("target_assets_dir") or "").strip()
        items_by_cid: dict[str, list[dict[str, Any]]] = {}
        if target_raw:
            manifest_file = Path(target_raw).expanduser() / "manifest.json"
            if manifest_file.is_file():
                try:
                    raw_m = json.loads(manifest_file.read_text(encoding="utf-8-sig"))
                    all_entries = [*(raw_m.get("items") or []), *(raw_m.get("try_on_items") or [])]
                    for entry in all_entries:
                        if not isinstance(entry, dict):
                            continue
                        cid = str(entry.get("character_id") or DEFAULT_CHARACTER_ID).strip() or DEFAULT_CHARACTER_ID
                        items_by_cid.setdefault(cid, []).append(entry)
                        if cid not in profiles:
                            profiles[cid] = {"id": cid, "name": cid, "style_anchor": "", "reference_image": ""}
                except (OSError, ValueError):
                    pass
        rows = []
        for cid, profile in profiles.items():
            entries = items_by_cid.get(cid, [])
            try_on_items = [x for x in entries if x.get("mode") == "try_on"]
            daily_items = [x for x in entries if x.get("mode") != "try_on"]
            has_day = any(x.get("time_slot") == "day" for x in daily_items)
            has_evening_or_night = any(x.get("time_slot") in ("evening", "late_night") for x in daily_items)
            has_mirror = bool(try_on_items)
            ready = has_day and has_evening_or_night and has_mirror
            missing = []
            if not has_day:
                missing.append("日间居家照")
            if not has_evening_or_night:
                missing.append("傍晚/深夜照")
            if not has_mirror:
                missing.append("1 张试衣镜图")
            if ready:
                hint = "基础图库已就绪"
            elif rep_enabled:
                hint = f"建议补充{'、'.join(missing)}（已开启边聊边补图）"
            else:
                hint = f"建议先补齐{'、'.join(missing)}，或开启边聊边补图"
            rows.append({
                "id": cid,
                "name": profile.get("name") or cid,
                "active": cid == char_state["active_character_id"],
                "total_assets": len(entries),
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

    @app.get("/api/studio/characters")
    def get_studio_characters() -> dict[str, Any]:
        return {"ok": True, **_studio_characters_snapshot()}

    @app.post("/api/studio/characters/active")
    def update_studio_character(req: StudioCharacterUpdateRequest) -> dict[str, Any]:
        if req.style_anchor is not None and req.style_anchor.strip():
            style_p = Path(req.style_anchor).expanduser().resolve()
            if not _is_within_allowed_roots(style_p) or not style_p.is_file():
                raise HTTPException(status_code=403, detail="画风锚点图必须位于 Studio 工作目录或已配置素材库内")
        if req.reference_image is not None and req.reference_image.strip():
            ref_p = Path(req.reference_image).expanduser().resolve()
            if not _is_within_allowed_roots(ref_p) or not ref_p.is_file():
                raise HTTPException(status_code=403, detail="角色参考图必须位于 Studio 工作目录或已配置素材库内")
        try:
            upsert_character_profile(
                settings_file,
                req.character_id,
                name=req.name,
                style_anchor=req.style_anchor,
                reference_image=req.reference_image,
                set_active=req.set_active,
                default_character_id=DEFAULT_CHARACTER_ID,
            )
        except ValueError as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from None
        except OSError as exc:
            raise HTTPException(status_code=500, detail=f"无法保存角色配置：{exc}") from None
        return {"ok": True, **_studio_characters_snapshot()}

    @app.post("/api/studio/gallery/publish")
    def publish_gallery_item(req: PublishAssetRequest) -> dict[str, Any]:
        src_path = Path(req.source_path).expanduser().resolve()
        if not _is_within_allowed_roots(src_path):
            raise HTTPException(status_code=403, detail="待入库图片必须位于 Studio 工作目录或已配置素材库内")
        try:
            configured = effective_library_paths(settings_file)
        except (OSError, ValueError):
            configured = {}
        kind = str(req.library_target or "life").strip().lower()
        if kind in ("characters", "outfits", "scenes"):
            field_map = {
                "characters": ("characters_dir", "角色库"),
                "outfits": ("outfits_dir", "穿搭库"),
                "scenes": ("scenes_dir", "2D 空镜库"),
            }
            cfg_key, label = field_map[kind]
            target_raw = req.target_assets_dir.strip() or configured.get(cfg_key, "")
            if not target_raw:
                raise HTTPException(400, f"请先在「配置管理」中设置{label}目录。")
            target_dir = Path(target_raw).expanduser().resolve()
            try:
                with directory_lock(target_dir, "publish"):
                    return publish_to_reference_library(
                        source_path=Path(req.source_path),
                        target_dir=target_dir,
                        target_kind=kind,
                        asset_name=req.asset_name,
                        time_slot=req.time_slot,
                    )
            except ValueError as exc:
                raise HTTPException(400, str(exc)) from None
            except OSError as exc:
                raise HTTPException(500, f"加入{label}失败：{exc}") from None

        target_raw = req.target_assets_dir.strip() or configured.get("target_assets_dir", "")
        if not target_raw:
            raise HTTPException(400, "请先在「配置管理」中设置目标生活照素材库目录（target_assets_dir）。")
        target_dir = Path(target_raw).expanduser().resolve()
        char_state = effective_characters_state(settings_file, default_character_id=DEFAULT_CHARACTER_ID)
        target_cid = req.character_id.strip() or char_state["active_character_id"]
        try:
            target_cid = normalize_character_id(target_cid)
        except ValueError as exc:
            raise HTTPException(400, str(exc)) from None
        if req.style_anchor is not None and req.style_anchor.strip():
            style_p = Path(req.style_anchor).expanduser().resolve()
            if not _is_within_allowed_roots(style_p) or not style_p.is_file():
                raise HTTPException(403, "画风锚点图必须位于 Studio 工作目录或已配置素材库内")
        try:
            with directory_lock(target_dir, "publish"):
                published = publish_to_assets_library(
                    source_path=Path(req.source_path),
                    target_assets_dir=target_dir,
                    character_id=target_cid,
                    mode=req.mode,
                    room=req.room,
                    time_slot=req.time_slot,
                    outfit=req.outfit,
                    scene_tag=req.scene_tag,
                    activity=req.activity,
                    keywords=req.keywords,
                    outfit_name=req.outfit_name,
                    outfit_type=req.outfit_type,
                )
            upsert_character_profile(
                settings_file,
                target_cid,
                name=req.character_name,
                style_anchor=req.style_anchor,
                set_active=bool(req.activate_character),
                default_character_id=DEFAULT_CHARACTER_ID,
            )
            published.update(_studio_characters_snapshot())
            return published
        except ValueError as exc:
            raise HTTPException(400, str(exc)) from None
        except OSError as exc:
            raise HTTPException(500, f"归档入库失败：{exc}") from None

    @app.get("/api/studio/scenes")
    def get_builtin_scenes() -> dict[str, Any]:
        return {"ok": True, "scenes": _list_builtin_scenes()}

    @app.get("/api/studio/scenes/{scene_id}/file")
    def serve_builtin_scene(scene_id: str) -> FileResponse:
        scene_path = _builtin_scene_map().get(scene_id)
        if scene_path is None or not scene_path.is_file():
            raise HTTPException(status_code=404, detail="内置空镜不存在")
        media_type, _ = mimetypes.guess_type(str(scene_path))
        return FileResponse(str(scene_path), media_type=media_type or "image/png")

    @app.get("/api/studio/outfits")
    def get_builtin_outfits() -> dict[str, Any]:
        return {"ok": True, "outfits": _list_builtin_outfits()}

    @app.get("/api/studio/outfits/{outfit_id}/file")
    def serve_builtin_outfit(outfit_id: str) -> FileResponse:
        outfit_path = _builtin_outfit_map().get(outfit_id)
        if outfit_path is None or not outfit_path.is_file():
            raise HTTPException(status_code=404, detail="内置参考穿搭不存在")
        media_type, _ = mimetypes.guess_type(str(outfit_path))
        return FileResponse(str(outfit_path), media_type=media_type or "image/png")

    @app.post("/api/studio/refs/upload")
    async def upload_refs(
        work_dir: str = Form(""),
        files: list[UploadFile] = File(...),
    ) -> dict[str, Any]:
        target_root = Path(work_dir).expanduser().resolve() if work_dir.strip() else fallback_work.resolve()
        upload_dir = target_root / "_refs_upload"
        upload_dir.mkdir(parents=True, exist_ok=True)
        uploaded: list[dict[str, Any]] = []
        for f in files:
            safe_name = _safe_filename(f.filename or "ref.png")
            ext = Path(safe_name).suffix.lower()
            if ext not in ALLOWED_IMAGE_EXTS:
                raise HTTPException(status_code=400, detail=f"不支持的图片格式: {safe_name}")
            dest = upload_dir / f"{uuid.uuid4().hex[:6]}_{safe_name}"
            content = await f.read()
            dest.write_bytes(content)
            val = validate_image_file(dest)
            uploaded.append(
                {
                    "name": safe_name,
                    "path": str(dest),
                    "url": f"/api/studio/file?path={dest}",
                    "bytes": len(content),
                    "width": val.get("width", 0),
                    "height": val.get("height", 0),
                }
            )
        return {"ok": True, "files": uploaded}

    @app.post("/api/studio/refs/promote")
    def promote_ref(req: PromoteRefRequest) -> dict[str, Any]:
        p = Path(req.path).expanduser().resolve()
        if not _is_within_allowed_roots(p):
            raise HTTPException(status_code=403, detail="不允许访问工作目录与素材库之外的文件")
        if not p.is_file() or p.suffix.lower() not in ALLOWED_IMAGE_EXTS:
            raise HTTPException(status_code=404, detail=f"图片不存在或格式不支持: {req.path}")
        val = validate_image_file(p)
        return {
            "ok": True,
            "file": {
                "name": p.name,
                "path": str(p),
                "url": _image_url(p),
                "bytes": val.get("bytes", 0),
                "width": val.get("width", 0),
                "height": val.get("height", 0),
            },
        }

    @app.get("/api/studio/file")
    def serve_file(path: str = Query(...)) -> FileResponse:
        p = Path(path).expanduser().resolve()
        if not _is_within_allowed_roots(p):
            raise HTTPException(status_code=403, detail="不允许访问工作目录与素材库之外的文件")
        if not p.is_file():
            raise HTTPException(status_code=404, detail="文件不存在")
        if p.suffix.lower() not in ALLOWED_IMAGE_EXTS:
            raise HTTPException(status_code=403, detail="仅允许预览图片文件")
        media_type, _ = mimetypes.guess_type(str(p))
        return FileResponse(str(p), media_type=media_type or "application/octet-stream")

    @app.post("/api/studio/estimate")
    def estimate_cost_api(req: EstimateRequest) -> dict[str, Any]:
        try:
            config = _channel_config()
            if req.mode == "batch" or req.work_dir is not None:
                plan, _ = _prepare_plan(req, _work_path(req.work_dir), config)
                return {"ok": True, "mode": req.mode, **_estimate_plan(req, plan)}
            # Keep count-only previews usable before a single-shot form has been filled in.
            channel.check_route(req.provider, req.channel)
            preview, preset = _apply_preset_defaults(req, channel)
            spec = channel.model(preview.model)
            refs = max(0, req.ref_count)
            if preset and "ref_count" not in req.model_fields_set:
                refs = sum(slot["required"] for slot in preset["reference_slots"])
                refs += int(preset["use_builtin_style_anchor"] and req.use_builtin_style_anchor)
            spec.validate(preview.transparent, refs)
            driver = create_provider(channel.provider, config=config, model_override=spec.id)
            est = driver.estimate_cost(1, size=preview.size, transparent=preview.transparent, ref_count=refs)
            return {
                "ok": True, "mode": "single", "count": 1,
                **{key: est[key] for key in ("total_cny", "unit_price_cny", "total_usd", "unit_price_usd", "currency")},
                **spec.timing(preview.transparent), "warnings": est.get("warnings") or [],
            }
        except (HTTPException, OSError, ValueError, RuntimeError) as exc:
            return {
                "ok": False, "error": str(exc.detail if isinstance(exc, HTTPException) else exc),
                "total_cny": 0.0, "eta_text": "参数校验未通过",
            }

    @app.post("/api/studio/jobs")
    def create_job(req: JobCreateRequest, idempotency_key: str | None = Header(default=None)) -> dict[str, Any]:
        work_path = _work_path(req.work_dir)
        if idempotency_key is not None and not re.fullmatch(r"[A-Za-z0-9_.-]{1,128}", idempotency_key):
            raise HTTPException(400, "无效的提交幂等键。")
        job_id = (
            studio_gen.stable_digest([os.path.normcase(str(work_path)), idempotency_key])[:32]
            if idempotency_key else uuid.uuid4().hex
        )
        fingerprint = studio_gen.stable_digest(req.model_dump(exclude={"work_dir"})) if idempotency_key else None
        with directory_lock(work_path, "submissions") if idempotency_key else nullcontext():
            if idempotency_key:
                try:
                    previous = json.loads(_job_path(work_path, job_id).read_text(encoding="utf-8"))
                except FileNotFoundError:
                    previous = None
                if previous is not None:
                    if previous["request_fingerprint"] != fingerprint:
                        raise HTTPException(409, "此提交幂等键已用于其他生成参数。")
                    return {"ok": True, "job_id": job_id, "eta_text": previous["eta_text"], "replayed": True}
            config = _channel_config()
            options = config["providers"][channel.provider]
            channel_key = ""
            missing_key = f"缺少{channel.label} API Key，请在 Studio 设置中保存 Key，或设置 {options['api_key_env']}。"
            if not req.dry_run:
                channel_key, _ = _read_key(options)
                if not channel_key and req.mode != "batch":
                    raise HTTPException(400, missing_key)
            try:
                plan, _ = _prepare_plan(req, work_path, config)
            except (OSError, ValueError, RuntimeError) as exc:
                raise HTTPException(400, str(exc)) from exc
            estimate = _estimate_plan(req, plan)
            if not req.dry_run and not channel_key:
                if any(shot.action != "skip" for shot in plan):
                    raise HTTPException(400, missing_key)
                # A queued, keyless resume must never turn into paid work after a file change.
                if not req.plan_id:
                    req = req.model_copy(update={"plan_id": estimate["plan_id"]})
            if req.plan_id and req.plan_id != estimate["plan_id"]:
                raise HTTPException(409, "执行计划已变化，请重新估价并确认。")
            job = {
                "job_id": job_id, "mode": req.mode, "status": "queued", "dry_run": req.dry_run,
                "created_at": time.perf_counter(), "elapsed_seconds": 0.0, "eta_text": estimate["eta_text"],
                "total": len(plan), "completed": 0, "logs": ["任务已入队，准备执行…"], "result": None,
                "error": None, "request_fingerprint": fingerprint, "server_id": server_id,
            }
            _save_job(work_path, job)
            with jobs_lock:
                jobs[job_id] = job
            # The queued request keeps the captured credentials and the approved plan.
            # Older callers that omit a quote are still protected by the generation lock.
            if channel_key:
                options["api_key"] = channel_key
            executor.submit(_run_job, job_id, req, work_path, config, channel_key)
            return {"ok": True, "job_id": job_id, "eta_text": estimate["eta_text"]}

    @app.get("/api/studio/jobs/{job_id}")
    def get_job(job_id: str, work_dir: str | None = None) -> dict[str, Any]:
        work_path = _work_path(work_dir)
        if not re.fullmatch(r"[0-9a-f]{32}", job_id):
            raise HTTPException(404, "任务不存在")
        with jobs_lock:
            job = jobs.get(job_id)
            snap = {**job, "logs": list(job["logs"])} if job else None
            if snap and snap["status"] in ("queued", "running"):
                snap["elapsed_seconds"] = round(time.perf_counter() - snap["created_at"], 1)
        if snap is None:
            try:
                snap = json.loads(_job_path(work_path, job_id).read_text(encoding="utf-8"))
            except FileNotFoundError:
                raise HTTPException(404, "任务不存在") from None
            if snap["server_id"] != server_id and snap["status"] in ("queued", "running"):
                snap.update(status="error", error="服务已重启。任务未自动重提，请核对已完成镜头及账单后再继续。")
        for private in ("created_at", "request_fingerprint", "server_id"):
            snap.pop(private, None)
        return {"ok": True, "job": snap}

    @app.post("/api/studio/gallery/plugin")
    async def import_plugin_photo(request: Request) -> dict[str, Any]:
        """Accept a single still from the local DSH adapter, never a supplied path or URL."""
        import base64
        import hashlib
        import io
        from PIL import Image

        if request.headers.get("origin") or request.headers.get("x-tokilife-import") != "dsh-image-gen":
            raise HTTPException(403, "仅允许本机插件导入")
        limit = 16 * 1024 * 1024
        body = bytearray()
        async for chunk in request.stream():
            if len(body) + len(chunk) > limit:
                raise HTTPException(413, "图片过大")
            body.extend(chunk)
        try:
            raw = base64.b64decode(body, validate=True)
            with Image.open(io.BytesIO(raw)) as image:
                ext = {"PNG": "png", "JPEG": "jpg", "WEBP": "webp"}.get(image.format)
                if not ext or image.width * image.height > 25000000 or getattr(image, "is_animated", False):
                    raise ValueError
                image.load()
        except (ValueError, OSError, Image.DecompressionBombError) as exc:
            raise HTTPException(400, "需要有效的 PNG、JPEG 或 WebP 静态图片") from exc
        target = fallback_work.resolve()
        target.mkdir(parents=True, exist_ok=True)
        name = "dsh_image_gen_" + hashlib.sha256(raw).hexdigest()[:24] + "." + ext
        with directory_lock(target, "plugin-import"):
            dest = target / name
            if not dest.exists():
                with dest.open("xb") as out:
                    out.write(raw)
        return {"ok": True, "name": name}

    @app.get("/api/studio/gallery")
    def get_gallery(work_dir: str = Query("")) -> dict[str, Any]:
        target = Path(work_dir).expanduser().resolve() if work_dir.strip() else fallback_work.resolve()
        if not target.exists():
            return {"ok": True, "work_dir": str(target), "exists": False, "items": [], "next_shot_id": "shot_01"}

        items: list[dict[str, Any]] = []
        known_rel_paths: set[str] = set()

        try:
            records = read_archive_records(target)
        except (OSError, ValueError, RuntimeError) as exc:
            raise HTTPException(503, f"无法读取归档：{exc}") from exc
        for rec in records:
            rel_out = str(rec.get("output_rel_path") or rec.get("output_path") or "").strip()
            img_path = (target / rel_out) if rel_out else None
            if img_path and img_path.is_file():
                known_rel_paths.add(img_path.resolve().as_posix())
            item = dict(rec)
            item["abs_path"] = str(img_path) if img_path else ""
            item["url"] = _image_url(img_path) if (img_path and img_path.is_file()) else ""
            items.append(item)

        # Also discover standalone images in root of target directory (excluding contact_sheet.png)
        for p in sorted(target.iterdir()):
            if not p.is_file():
                continue
            if p.suffix.lower() not in ALLOWED_IMAGE_EXTS:
                continue
            if p.name.lower() == "contact_sheet.png":
                continue
            if p.resolve().as_posix() in known_rel_paths:
                continue
            val = validate_image_file(p)
            items.append(
                {
                    "shot_id": p.stem,
                    "source_label": "插件制作" if p.stem.startswith("dsh_image_gen_") else "本地照片",
                    "shot_mode": "standard",
                    "scene_tag": "standalone",
                    "prompt": "",
                    "output_rel_path": p.name,
                    "ref_rel_paths": [],
                    "model": "",
                    "size": f"{val.get('width', 0)}x{val.get('height', 0)}",
                    "transparent": False,
                    "valid": val.get("valid", False),
                    "width": val.get("width", 0),
                    "height": val.get("height", 0),
                    "status": "ok" if val.get("valid") else "invalid",
                    "abs_path": str(p),
                    "url": _image_url(p),
                }
            )

        return {
            "ok": True,
            "work_dir": str(target),
            "exists": True,
            "items": items,
            "next_shot_id": _next_standard_shot_id(target),
        }

    @app.post("/api/studio/gallery/rebuild")
    def rebuild_gallery_api(req: RebuildGalleryRequest) -> dict[str, Any]:
        target = Path(req.work_dir).expanduser().resolve() if req.work_dir.strip() else fallback_work.resolve()
        summary = rebuild_archive(target, scan_assets=req.scan_assets)
        return summary

    @app.post("/api/studio/output/open")
    def open_output_dir(req: OpenOutputRequest, request: Request) -> dict[str, bool]:
        try:
            loopback = request.client is not None and ip_address(request.client.host).is_loopback
        except ValueError:
            loopback = False
        if (
            not loopback
            or request.url.hostname not in {"localhost", "127.0.0.1", "::1"}
            or request.headers.get("origin") != str(request.base_url).rstrip("/")
        ):
            raise HTTPException(403, "只能从本机 Studio 页面打开输出目录。")
        if not hasattr(os, "startfile"):
            raise HTTPException(501, "当前系统不支持从 Studio 打开文件管理器。")
        target = Path(req.work_dir.strip()).expanduser() if req.work_dir.strip() else fallback_work
        try:
            if target.drive.startswith(("\\\\", "//")):
                raise HTTPException(400, "请选择本机输出目录。")
            target = target.resolve(strict=True)
            if target.drive.startswith(("\\\\", "//")) or not target.is_dir():
                raise HTTPException(400, "请选择已存在的本机输出目录。")
            os.startfile(target, "explore")
            _focus_explorer_window_async(target)
        except (OSError, ValueError, RuntimeError):
            raise HTTPException(400, "无法打开输出目录，请确认目录存在并可访问。") from None
        return {"ok": True}

    return app


app = create_app()


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="启动 Feiyu Studio WebUI MVP 服务")
    parser.add_argument("--host", default="127.0.0.1", help="监听地址（默认 127.0.0.1）")
    parser.add_argument("--port", type=int, default=7865, help="监听端口（默认 7865）")
    parser.add_argument("--work-dir", type=Path, default=DEFAULT_WORK_DIR, help="默认工作输出目录")
    args = parser.parse_args(argv)

    ensure_compact_no_proxy()
    # Under pythonw.exe (windowless Windows launch), stdout/stderr can be None,
    # which causes uvicorn's default TTY log formatter to crash.
    headless_streams = sys.stdout is None or sys.stderr is None
    if sys.stdout is None:
        sys.stdout = open(os.devnull, "w", encoding="utf-8")
    if sys.stderr is None:
        sys.stderr = open(os.devnull, "w", encoding="utf-8")
    import uvicorn  # local import

    webui_app = create_app(default_work_dir=args.work_dir)
    run_kwargs: dict[str, Any] = {"host": args.host, "port": args.port, "log_level": "info"}
    if headless_streams:
        run_kwargs["log_config"] = None
    uvicorn.run(webui_app, **run_kwargs)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
