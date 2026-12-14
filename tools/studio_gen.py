"""CLI studio image generator, batch runner, resume/rework controller, and archive builder."""
from __future__ import annotations

import argparse
from dataclasses import dataclass
from datetime import datetime, timezone
import hashlib
import json
from pathlib import Path
import re
import shutil
import sys
from tempfile import NamedTemporaryFile, TemporaryDirectory
from typing import Any, Callable

REPO_ROOT = Path(__file__).resolve().parents[1]
if str(REPO_ROOT) not in sys.path:
    sys.path.insert(0, str(REPO_ROOT))

from core.image_gen import (  # noqa: E402
    ManualHandoffProvider,
    create_provider,
    estimate_batch,
    list_providers,
)
from core.image_gen.archive import (  # noqa: E402
    commit_generation,
    directory_lock,
    read_archive_records,
    rebuild_archive,
    validate_image_file,
)

try:
    import yaml  # type: ignore
except Exception:  # pragma: no cover - optional dependency
    yaml = None  # type: ignore

SHOT_MODE_CONSTRAINTS: dict[str, str] = {
    "fixed_plate": "Camera constraint (fixed_plate): keep the exact original camera angle, framing, and background plate structure unchanged.",
    "same_room_reangle": "Camera constraint (same_room_reangle): keep the same room layout and furniture logic, while allowing a closer framing or new camera angle.",
}


def _to_rel_posix(target: Path, base_dir: Path) -> str:
    try:
        return target.resolve().relative_to(base_dir.resolve()).as_posix()
    except Exception:
        return target.resolve().as_posix()


def _apply_shot_mode(prompt: str, shot_mode: str) -> str:
    constraint = SHOT_MODE_CONSTRAINTS.get(shot_mode.strip().lower(), "")
    if not constraint:
        return prompt
    if constraint.lower() in prompt.lower():
        return prompt
    return f"{prompt.rstrip()} {constraint}"


def _load_batch_tasks(
    batch_path: Path,
    default_out_dir: Path,
    default_size: str,
    default_transparent: bool,
    default_model: str | None = None,
    default_provider: str | None = None,
) -> list[dict[str, Any]]:
    if not batch_path.is_file():
        raise FileNotFoundError(f"批次清单文件不存在: {batch_path}")
    text = batch_path.read_text(encoding="utf-8-sig")
    if batch_path.suffix.lower() in (".yaml", ".yml") and yaml is not None:
        raw = yaml.safe_load(text)
    else:
        raw = json.loads(text)

    return batch_tasks(raw, default_out_dir, default_size, default_transparent, default_model, default_provider)


def batch_tasks(
    raw: Any,
    default_out_dir: Path,
    default_size: str,
    default_transparent: bool,
    default_model: str | None,
    default_provider: str | None,
    resolve_reference: Callable[[str], Path] = Path,
) -> list[dict[str, Any]]:
    if isinstance(raw, list):
        items = raw
    elif isinstance(raw, dict):
        items = raw.get("shots") or raw.get("tasks") or raw.get("items") or []
    else:
        items = []

    tasks: list[dict[str, Any]] = []
    seen_ids: set[str] = set()
    for idx, entry in enumerate(items, start=1):
        if not isinstance(entry, dict):
            continue
        prompt = str(entry.get("prompt") or "").strip()
        if not prompt:
            continue
        shot_id = str(entry.get("shot_id") or entry.get("task_id") or entry.get("id") or f"shot_{idx:02d}").strip()
        if shot_id in seen_ids:
            raise ValueError(f"批次清单中存在重复 shot_id: {shot_id}")
        seen_ids.add(shot_id)

        shot_mode = str(entry.get("shot_mode") or "standard").strip()
        scene_tag = str(entry.get("scene_tag") or "default").strip()
        target = entry.get("target_filename") or entry.get("output_path") or entry.get("filename")
        if target:
            out_path = Path(str(target))
            if not out_path.is_absolute():
                out_path = default_out_dir / out_path
        else:
            out_path = default_out_dir / f"{shot_id}.png"

        raw_refs = entry.get("ref_images") or entry.get("refs") or []
        if not isinstance(raw_refs, list):
            raise ValueError(f"参考图必须是有序列表：{shot_id}")
        refs = [resolve_reference(str(r)).expanduser().resolve() for r in raw_refs if str(r).strip()]
        raw_transparent = entry.get("transparent")
        item_transparent = default_transparent if raw_transparent is None else bool(raw_transparent)
        item_model = str(entry.get("model") or "").strip() or default_model
        item_provider = str(entry.get("provider") or "").strip() or default_provider
        tasks.append(
            {
                "shot_id": shot_id,
                "task_id": shot_id,
                "shot_mode": shot_mode,
                "scene_tag": scene_tag,
                "prompt": _apply_shot_mode(prompt, shot_mode),
                "raw_prompt": prompt,
                "ref_images": refs,
                "output_path": out_path.expanduser().absolute(),
                "provider": item_provider,
                "model": item_model,
                "size": str(entry.get("size") or default_size),
                "transparent": item_transparent,
                "status": str(entry.get("status") or "").strip(),
            }
        )
    return tasks


def stable_digest(value: Any) -> str:
    return hashlib.sha256(json.dumps(value, ensure_ascii=False, sort_keys=True).encode("utf-8")).hexdigest()


def _file_digest(path: Path) -> str:
    with path.open("rb") as handle:
        digest = hashlib.sha256()
        for block in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(block)
        return digest.hexdigest()


def file_revision(path: Path) -> tuple[int, int, int] | None:
    try:
        stat = path.stat()
    except FileNotFoundError:
        return None
    return stat.st_size, stat.st_mtime_ns, stat.st_ino


def next_version(
    shot_id: str, output: Path, used_ids: set[str], used_paths: set[Path],
) -> tuple[str, Path]:
    base_id = re.sub(r"_v\d+$", "", shot_id)
    base_filename = re.sub(r"_v\d+$", "", output.stem)
    version = 2
    while True:
        candidate_id = f"{base_id}_v{version}"
        candidate = output.with_name(f"{base_filename}_v{version}{output.suffix}")
        if candidate_id not in used_ids and candidate.resolve() not in used_paths and not candidate.exists() and not candidate.is_symlink():
            return candidate_id, candidate
        version += 1


def _record_path(record: dict, out_dir: Path) -> Path:
    return (out_dir / str(record.get("output_rel_path") or record.get("output_path") or "")).resolve()


@dataclass
class PlannedShot:
    record: dict
    output: Path
    refs: list[Path]
    driver: Any
    estimate: dict
    action: str
    reason: str
    output_revision: tuple[int, int, int] | None

    def describe(self) -> dict:
        return {
            "shot_id": self.record.get("batch_shot_id", self.record["shot_id"]),
            "output_shot_id": self.record["shot_id"],
            "output_rel_path": self.record["output_rel_path"],
            "action": self.action,
            "reason": self.reason,
            "provider": self.record["provider"],
            "channel": self.record["channel"],
            "model": self.record["model"],
            "size": self.record["size"],
            "transparent": self.record["transparent"],
            "unit_price_cny": self.estimate.get("unit_price_cny", 0),
            "unit_price_usd": self.estimate.get("unit_price_usd", 0),
            "currency": self.estimate["currency"],
        }


def plan_shot(
    task: dict, out_dir: Path, driver: Any, ref_hashes: dict[Path, str],
    *, action: str = "generate", reason: str = "",
) -> PlannedShot:
    output = task["output_path"]
    if output.parent.resolve() == out_dir and output.name.casefold() in {
        "batch_manifest.json", "validation_report.json", "contact_sheet.png", "gallery.html",
        "manifest.json", "generation_log.jsonl",
    }:
        raise ValueError(f"该路径用于 Studio 归档：{output}")
    refs = task["ref_images"]
    if isinstance(driver, ManualHandoffProvider):
        digests = []
    else:
        for ref in refs:
            if ref not in ref_hashes:
                ref_hashes[ref] = _file_digest(ref)
        digests = [ref_hashes[ref] for ref in refs]
    record = {
        "shot_id": task["shot_id"], "shot_mode": task["shot_mode"], "scene_tag": task["scene_tag"],
        "prompt": task["prompt"], "provider": driver.provider_name, "model": driver.model,
        "channel": task.get("channel") or driver.provider_name,
        "size": task["size"], "transparent": task["transparent"],
        "ref_sha256": digests,
        "ref_rel_paths": [_to_rel_posix(ref, out_dir) for ref in refs],
        "output_rel_path": _to_rel_posix(task["output_path"], out_dir),
    }
    identity = {
        field: record[field] for field in (
            "prompt", "ref_sha256", "provider", "model", "size", "transparent", "shot_mode", "scene_tag",
        )
    }
    # Preserve resume fingerprints for archives predating named channels.
    if record["channel"] != record["provider"]:
        identity["channel"] = record["channel"]
    record["generation_fingerprint"] = stable_digest(identity)
    estimate = driver.estimate_cost(1, size=task["size"], transparent=task["transparent"], ref_count=len(refs))
    return PlannedShot(record, output, refs, driver, estimate, action, reason, file_revision(output))


def plan_batch(
    tasks: list[dict], out_dir: Path, driver: Any, get_driver: Callable,
    *, only_ids: set[str] | None = None, resume: bool = True, force: bool = False, dry_run: bool = False,
) -> list[PlannedShot]:
    selected = [task for task in tasks if not only_ids or task["shot_id"] in only_ids]
    if not selected:
        raise ValueError("批次清单中没有待处理的镜头。")
    existing = read_archive_records(out_dir)
    by_id = {str(row.get("shot_id") or row.get("task_id")): row for row in existing}
    owners = {_record_path(row, out_dir): sid for sid, row in by_id.items()}
    requested = {task["output_path"].resolve() for task in selected}
    if len(requested) != len(selected):
        raise ValueError("批次清单中不同镜头指向同一个输出文件。")
    used_ids = set(by_id) | {task["shot_id"] for task in tasks}
    used_paths = set(owners) | {task["output_path"].resolve() for task in tasks}
    ref_hashes: dict[Path, str] = {}
    plan = []
    for task in selected:
        sid = task["shot_id"]
        output = task["output_path"]
        target = _to_rel_posix(output, out_dir)
        handoff = isinstance(driver, ManualHandoffProvider) and not dry_run
        shot_driver = driver if handoff else get_driver(task["provider"], task["model"])
        shot = plan_shot(task, out_dir, shot_driver, ref_hashes)
        shot.record.update(batch_shot_id=sid, batch_target_path=target)
        if handoff or isinstance(shot_driver, ManualHandoffProvider):
            shot.action = "handoff"
        elif not dry_run:
            matching = None
            if resume and not force:
                for row in reversed(existing):
                    if (
                        (row.get("batch_shot_id") or row.get("shot_id")) == sid
                        and (row.get("batch_target_path") or row.get("output_rel_path")) == target
                        and row.get("generation_fingerprint") == shot.record["generation_fingerprint"]
                        and row.get("status") in ("ok", "approved")
                        and row.get("generation_sha256")
                    ):
                        candidate = _record_path(row, out_dir)
                        checked = validate_image_file(candidate)
                        if checked["valid"] and checked["sha256"] == row["generation_sha256"]:
                            matching = candidate
                            shot.record["shot_id"] = row["shot_id"]
                            break
            if matching is not None:
                shot.output = matching
                shot.action, shot.reason = "skip", "已有匹配的有效成品"
            else:
                owner = owners.get(output.resolve())
                recorded = by_id.get(sid)
                id_conflict = recorded is not None and _record_path(recorded, out_dir) != output.resolve()
                occupied = output.exists()
                overwrite = (force or not resume) and owner in (None, sid)
                repair = owner == sid and not validate_image_file(output)["valid"]
                if output.is_symlink() or id_conflict or owner not in (None, sid) or (occupied and not (overwrite or repair)):
                    version_id, shot.output = next_version(sid, output, used_ids, used_paths)
                    used_ids.add(version_id)
                    used_paths.add(shot.output.resolve())
                    shot.record["shot_id"] = version_id
                    shot.action, shot.reason = "new_version", "成品已存在或生成参数不同，保留原文件"
                elif occupied or recorded is not None:
                    shot.action, shot.reason = "rerun", "重新生成此镜头"
        shot.record["output_rel_path"] = _to_rel_posix(shot.output, out_dir)
        shot.output_revision = file_revision(shot.output)
        plan.append(shot)
    return plan


def summarize_plan(plan: list[PlannedShot]) -> dict:
    due = [shot for shot in plan if shot.action != "skip"]
    currencies = {shot.estimate["currency"] for shot in (due or plan)}
    return {
        "count": len(due),
        "skipped": len(plan) - len(due),
        "currency": next(iter(currencies)) if len(currencies) == 1 else "mixed",
        "total_cny": round(sum(float(shot.estimate["total_cny"]) for shot in due), 4),
        "total_usd": round(sum(float(shot.estimate["total_usd"]) for shot in due), 4),
        "breakdown": [shot.describe() for shot in plan],
        "warnings": list(dict.fromkeys(w for shot in due for w in shot.estimate.get("warnings", []))),
        "plan_id": stable_digest([
            [str(shot.output.resolve()), shot.record, shot.action, shot.output_revision, shot.estimate] for shot in plan
        ]),
    }


def _append_generation_log(batch_dir: Path, entry: dict[str, Any]) -> None:
    log_path = batch_dir / "generation_log.jsonl"
    log_path.parent.mkdir(parents=True, exist_ok=True)
    with log_path.open("a", encoding="utf-8") as fh:
        fh.write(json.dumps(entry, ensure_ascii=False) + "\n")


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="统一云端多生图 CLI：支持火山方舟/MiniMax/OpenAI/兼容网关、断点续跑批产、归档拼图与离线 HTML 画廊。"
    )
    parser.add_argument(
        "--provider",
        default=None,
        help=f"生图驱动（可选: {', '.join(list_providers())}；默认读取配置文件）",
    )
    parser.add_argument("--config", type=Path, default=None, help="自定义 image_providers.yaml/json 路径")
    parser.add_argument("--model", default=None, help="临时覆盖驱动默认模型 ID")
    parser.add_argument("--prompt", default="", help="单张生图提示词")
    parser.add_argument("-r", "--ref", action="append", default=[], help="参考图路径（可重复传入多张）")
    parser.add_argument("--out", type=Path, default=Path("out_image.png"), help="单张输出路径")
    parser.add_argument("--batch", type=Path, default=None, help="批量镜头清单 JSON/YAML（含 shot_id / shot_mode）")
    parser.add_argument("--out-dir", type=Path, default=Path("studio_out"), help="批量输出目录 / 归档目录")
    parser.add_argument("--size", default="1920x1080", help="输出尺寸（默认 1920x1080，卡第一档 <=2.61M）")
    parser.add_argument("--transparent", action="store_true", help="请求透明底 PNG（仅 5.5 / OpenAI 支持）")
    parser.add_argument("--count", type=int, default=1, help="配合 --estimate-only 预估指定张数费用")
    parser.add_argument("--ref-count", type=int, default=0, help="配合 --estimate-only 指定每张参考图数量")
    parser.add_argument("--estimate-only", action="store_true", help="仅预估总张数与参考费用，不发起任何生图请求")
    parser.add_argument("--dry-run", action="store_true", help="校验参数与参考图编码，不发起计费请求")
    parser.add_argument("--verify-handoff", type=Path, default=None, help="校验 manual_handoff 产物是否齐备")
    parser.add_argument("--only", action="append", default=[], help="仅重跑指定的 shot_id（支持逗号分隔或重复传参）")
    parser.add_argument("--resume", action=argparse.BooleanOptionalAction, default=True, help="断点续跑（默认开启，跳过参数、参考图与成品均匹配的镜头）")
    parser.add_argument("--force", action="store_true", help="强制重跑，忽略既有合格文件")
    parser.add_argument("--rebuild-archive", action="store_true", help="按 shot_id 重建校验报告、缩略图拼图与离线 HTML 画廊")
    parser.add_argument("--scan-assets", action="store_true", help="重建归档后同步调用 tools/scan_assets.py 刷新 manifest.json")
    return parser.parse_args(argv)


def _generate_planned_shot(shot: PlannedShot, out_dir: Path, *, dry_run: bool) -> Any:
    record = shot.record
    args = {
        "size": record["size"], "transparent": record["transparent"], "task_id": record["shot_id"],
    }
    if dry_run or shot.action == "handoff":
        return shot.driver.generate(
            record["prompt"], ref_images=shot.refs, output_path=shot.output, dry_run=dry_run, **args,
        )

    if shot.output.is_symlink() or file_revision(shot.output) != shot.output_revision:
        raise ValueError(f"输出文件在确认后发生变化，请重新估价：{shot.output}")
    shot.output.parent.mkdir(parents=True, exist_ok=True)
    with NamedTemporaryFile(prefix=".studio-image-", suffix=".tmp", dir=shot.output.parent, delete=False) as handle:
        staged = Path(handle.name)
    try:
        with TemporaryDirectory(prefix="feiyu-studio-refs-") as ref_dir:
            verified_refs = []
            for index, (source, expected) in enumerate(zip(shot.refs, record["ref_sha256"]), start=1):
                target = Path(ref_dir) / f"{index}{source.suffix}"
                shutil.copyfile(source, target)
                if _file_digest(target) != expected:
                    raise ValueError(f"参考图在确认后发生变化，请重新估价：{source}")
                verified_refs.append(target)
            result = shot.driver.generate(record["prompt"], ref_images=verified_refs, output_path=staged, **args)
        if not result.ok:
            raise RuntimeError(result.message or f"生成失败：{record['shot_id']}")
        if shot.output.is_symlink() or file_revision(shot.output) != shot.output_revision:
            raise ValueError(f"输出文件在生成期间发生变化：{shot.output}")
        commit_generation(out_dir, staged, {
            **record,
            "status": "ok",
            "elapsed_seconds": round(result.elapsed_seconds, 3),
            "estimated_cost_cny": round(float(result.estimated_cost_cny or 0.0), 4),
            "estimated_cost_usd": round(float(result.estimated_cost_usd or 0.0), 4),
            "currency": shot.estimate["currency"],
        })
        result.output_path = shot.output
        return result
    finally:
        # A pending commit owns the staged file until archive recovery has finished.
        if not (out_dir / ".studio-pending.json").exists():
            staged.unlink(missing_ok=True)


def execute_shot(shot: PlannedShot, out_dir: Path, *, dry_run: bool = False) -> Any:
    action = {"skip": "skipped_resume", "handoff": "handoff"}.get(shot.action, "generated")
    event = {
        **{field: shot.record[field] for field in (
            "shot_id", "shot_mode", "scene_tag", "output_rel_path", "ref_rel_paths",
            "provider", "channel", "model", "size", "transparent",
        )},
        "timestamp": datetime.now(timezone.utc).astimezone().isoformat(timespec="seconds"),
        "action": "dry_run" if dry_run else action,
    }
    try:
        result = None if shot.action == "skip" else _generate_planned_shot(shot, out_dir, dry_run=dry_run)
    except Exception:
        _append_generation_log(out_dir, {**shot.record, **event, "action": "failed", "ok": False})
        raise
    _append_generation_log(out_dir, {
        **event,
        "ok": True,
        "elapsed_seconds": round(result.elapsed_seconds, 3) if result else 0,
        "estimated_cost_cny": result.estimated_cost_cny if result else 0,
        "estimated_cost_usd": result.estimated_cost_usd if result else 0,
        "currency": shot.estimate["currency"],
    })
    return result


def execute_batch(
    plan: list[PlannedShot], out_dir: Path, driver: Any, *, dry_run: bool = False,
    scan_assets: bool = False, progress: Callable[[PlannedShot], None] | None = None,
) -> dict[str, Any]:
    if isinstance(driver, ManualHandoffProvider) and not dry_run:
        entries = [{
            **{key: shot.record[key] for key in ("shot_id", "shot_mode", "scene_tag", "size", "transparent", "prompt")},
            "task_id": shot.record["shot_id"], "target_filename": str(shot.output),
            "ref_images": [str(path) for path in shot.refs],
        } for shot in plan]
        manifest_path, md_path = driver.export_handoff_batch(entries, out_dir)
        if progress is not None:
            for shot in plan:
                progress(shot)
        return {
            "ok": True, "provider": driver.provider_name, "count": len(entries),
            "handoff_manifest": str(manifest_path), "handoff_markdown": str(md_path),
            "estimated_cost_cny": 0.0,
        }

    executed = skipped = 0
    cost = cost_usd = 0.0
    archive_summary = None
    try:
        for shot in plan:
            result = execute_shot(shot, out_dir, dry_run=dry_run)
            if result is None:
                skipped += 1
            else:
                executed += 1
                cost += float(result.estimated_cost_cny or 0.0)
                cost_usd += float(result.estimated_cost_usd or 0.0)
            if progress is not None:
                progress(shot)
    except Exception:
        if not dry_run and executed:
            try:
                rebuild_archive(out_dir)
            except Exception as archive_error:
                print(f"[归档视图] 可稍后重建：{archive_error}", file=sys.stderr)
        raise
    if not dry_run:
        archive_summary = rebuild_archive(out_dir, scan_assets=scan_assets)
    return {
        "ok": True, "provider": driver.provider_name, "model": driver.model,
        "total_shots": len(plan), "executed": executed, "skipped_resume": skipped,
        "total_cost_cny": round(cost, 4), "total_cost_usd": round(cost_usd, 4),
        "archive": archive_summary,
    }


def driver_lookup(
    *, config: dict | None = None, config_path: Path | None = None, http_post: Any = None,
) -> Callable:
    cache: dict[tuple[str | None, str | None], Any] = {}

    def get_driver(provider: str | None, model: str | None) -> Any:
        key = (provider, model)
        if key not in cache:
            cache[key] = create_provider(
                provider, config=config, config_path=config_path, model_override=model, http_post=http_post,
            )
        return cache[key]

    return get_driver


def run_batch(
    *,
    batch_path: Path,
    out_dir: Path,
    provider_name: str | None = None,
    config_path: Path | None = None,
    config: dict[str, Any] | None = None,
    model_override: str | None = None,
    size: str = "1920x1080",
    transparent: bool = False,
    only_ids: set[str] | None = None,
    resume: bool = True,
    force: bool = False,
    dry_run: bool = False,
    scan_assets: bool = False,
    http_post: Any = None,
) -> dict[str, Any]:
    """Plan and execute a batch while reserving its output directory for this run."""
    out_dir = Path(out_dir).resolve()
    tasks = _load_batch_tasks(batch_path, out_dir, size, transparent, model_override, provider_name)
    get_driver = driver_lookup(config=config, config_path=config_path, http_post=http_post)
    driver = get_driver(provider_name, model_override)
    with directory_lock(out_dir, "generation"):
        plan = plan_batch(tasks, out_dir, driver, get_driver, only_ids=only_ids, resume=resume, force=force, dry_run=dry_run)
        return execute_batch(plan, out_dir, driver, dry_run=dry_run, scan_assets=scan_assets)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    try:
        if args.verify_handoff is not None:
            report = ManualHandoffProvider.verify_handoff_outputs(args.verify_handoff)
            print(json.dumps(report, ensure_ascii=False, indent=2))
            return 0 if report["ok"] else 2

        if args.rebuild_archive and args.batch is None and not args.prompt.strip():
            summary = rebuild_archive(args.out_dir, scan_assets=args.scan_assets)
            print(json.dumps(summary, ensure_ascii=False, indent=2))
            return 0

        only_ids = {
            part.strip() for item in args.only for part in item.split(",") if part.strip()
        } or None
        if args.estimate_only:
            if args.batch is not None:
                out_dir = args.out_dir.resolve()
                tasks = _load_batch_tasks(args.batch, out_dir, args.size, args.transparent, args.model, args.provider)
                get_driver = driver_lookup(config_path=args.config)
                driver = get_driver(args.provider, args.model)
                plan = plan_batch(tasks, out_dir, driver, get_driver, only_ids=only_ids, resume=args.resume, force=args.force)
                estimate = summarize_plan(plan)
                models = list(dict.fromkeys(shot.record["model"] for shot in plan))
                print(json.dumps({
                    **estimate, "provider": driver.provider_name, "currency": driver.currency,
                    "model": models[0] if len(models) == 1 else "mixed", "models": models,
                    "shots": estimate["breakdown"],
                }, ensure_ascii=False, indent=2))
                return 0

            est = estimate_batch(
                max(1, int(args.count)),
                provider=args.provider,
                config_path=args.config,
                model=args.model,
                size=args.size,
                transparent=args.transparent,
                ref_count=max(len(args.ref), int(args.ref_count)),
            )
            print(json.dumps(est, ensure_ascii=False, indent=2))
            return 0

        if args.batch is not None:
            summary = run_batch(
                batch_path=args.batch,
                out_dir=args.out_dir,
                provider_name=args.provider,
                config_path=args.config,
                model_override=args.model,
                size=args.size,
                transparent=args.transparent,
                only_ids=only_ids,
                resume=args.resume,
                force=args.force,
                dry_run=args.dry_run,
                scan_assets=args.scan_assets,
            )
            print(json.dumps(summary, ensure_ascii=False, indent=2))
            return 0

        if args.prompt.strip():
            driver = create_provider(args.provider, config_path=args.config, model_override=args.model)
            refs = [Path(r) for r in args.ref]
            if isinstance(driver, ManualHandoffProvider) and not args.dry_run:
                entry = {
                    "task_id": args.out.stem or "single_01",
                    "target_filename": str(args.out),
                    "size": args.size,
                    "transparent": args.transparent,
                    "ref_images": [str(p) for p in refs],
                    "prompt": args.prompt.strip(),
                }
                manifest_path, md_path = driver.export_handoff_batch([entry], args.out.parent)
                print(
                    json.dumps(
                        {
                            "ok": True,
                            "provider": driver.provider_name,
                            "count": 1,
                            "handoff_manifest": str(manifest_path),
                            "handoff_markdown": str(md_path),
                            "estimated_cost_cny": 0.0,
                        },
                        ensure_ascii=False,
                        indent=2,
                    )
                )
                return 0

            output = args.out.expanduser().absolute()
            with directory_lock(output.parent, "generation"):
                records = read_archive_records(output.parent)
                by_path = {_record_path(row, output.parent): row for row in records}
                previous = by_path.get(output.resolve(), {})
                if not previous and any(row.get("shot_id") == output.stem for row in records):
                    raise ValueError(f"镜头编号已登记在其他路径：{output.stem}")
                shot = plan_shot({
                    "shot_id": previous.get("shot_id", output.stem), "shot_mode": previous.get("shot_mode", "standard"),
                    "scene_tag": previous.get("scene_tag", "default"), "prompt": args.prompt.strip(),
                    "ref_images": [ref.expanduser().resolve() for ref in refs], "output_path": output,
                    "size": args.size, "transparent": args.transparent,
                }, output.parent, driver, {})
                res = execute_shot(shot, output.parent, dry_run=args.dry_run)
                if not args.dry_run:
                    rebuild_archive(output.parent)
            print(json.dumps({"ok": True, "count": 1, "results": [res.to_dict()]}, ensure_ascii=False, indent=2))
            return 0

        print("[错误] 请提供 --prompt、--batch 或 --rebuild-archive，或使用 --estimate-only / --verify-handoff。", file=sys.stderr)
        return 1
    except Exception as exc:
        print(f"[错误] {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
