"""Batch archive builder: technical validation, Chinese contact sheet, and offline HTML gallery."""
from __future__ import annotations

import hashlib
import html
import json
import os
from contextlib import contextmanager
from errno import EACCES, EAGAIN, EDEADLK
from pathlib import Path
from tempfile import NamedTemporaryFile
from time import sleep
from typing import Any

try:
    from PIL import Image, ImageDraw, ImageFont, ImageOps  # type: ignore
except Exception:  # pragma: no cover - optional dependency
    Image = None  # type: ignore
    ImageDraw = None  # type: ignore
    ImageFont = None  # type: ignore
    ImageOps = None  # type: ignore


def _to_rel_posix(target: Path, base_dir: Path) -> str:
    try:
        return target.resolve().relative_to(base_dir.resolve()).as_posix()
    except Exception:
        return target.as_posix()


def validate_image_file(path: Path) -> dict[str, Any]:
    """Validate an image file exists, is readable by Pillow (if installed), and compute SHA-256."""
    if not path.is_file():
        return {"valid": False, "width": 0, "height": 0, "sha256": "", "bytes": 0, "reason": "file_missing"}
    raw = path.read_bytes()
    if not raw:
        return {"valid": False, "width": 0, "height": 0, "sha256": "", "bytes": 0, "reason": "empty_file"}
    sha = hashlib.sha256(raw).hexdigest()
    width, height = 0, 0
    if Image is not None:
        try:
            with Image.open(path) as img:
                img.verify()
            with Image.open(path) as img2:
                width, height = img2.size
            if width <= 0 or height <= 0:
                return {"valid": False, "width": 0, "height": 0, "sha256": sha, "bytes": len(raw), "reason": "invalid_dimensions"}
        except Exception as exc:
            return {"valid": False, "width": 0, "height": 0, "sha256": sha, "bytes": len(raw), "reason": f"corrupt_image:{exc}"}
    return {"valid": True, "width": width, "height": height, "sha256": sha, "bytes": len(raw), "reason": "ok"}


def _load_cjk_font(size: int = 16) -> Any:
    """Auto-detect a CJK-capable font on Windows/Linux/macOS, falling back safely."""
    if ImageFont is None:
        return None
    windir = Path(os.environ.get("WINDIR", r"C:\Windows"))
    candidates = [
        windir / "Fonts" / "msyh.ttc",
        windir / "Fonts" / "msyhbd.ttc",
        windir / "Fonts" / "simhei.ttf",
        windir / "Fonts" / "simsun.ttc",
        Path("/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc"),
        Path("/usr/share/fonts/truetype/wqy/wqy-zenhei.ttc"),
        Path("/System/Library/Fonts/PingFang.ttc"),
    ]
    for font_path in candidates:
        if font_path.is_file():
            try:
                return ImageFont.truetype(str(font_path), size=size)
            except Exception:
                continue
    try:
        return ImageFont.load_default()
    except Exception:
        return None


def build_contact_sheet(
    records: list[dict[str, Any]],
    batch_dir: Path,
    out_path: Path,
    *,
    cols: int = 3,
    thumb_w: int = 360,
    thumb_h: int = 240,
) -> Path | None:
    """Render a thumbnail contact sheet with Chinese-safe labels for all shots."""
    if Image is None or ImageDraw is None:
        return None

    cols = max(1, cols)
    n = max(1, len(records))
    rows = (n + cols - 1) // cols
    pad = 16
    label_h = 56
    cell_w = thumb_w + pad * 2
    cell_h = thumb_h + label_h + pad * 2
    sheet = Image.new("RGB", (cols * cell_w, rows * cell_h), (24, 26, 32))
    draw = ImageDraw.Draw(sheet)
    font_title = _load_cjk_font(15)
    font_sub = _load_cjk_font(13)

    for idx, rec in enumerate(records):
        r, c = divmod(idx, cols)
        x0 = c * cell_w + pad
        y0 = r * cell_h + pad
        draw.rectangle([x0 - 2, y0 - 2, x0 + thumb_w + 2, y0 + thumb_h + label_h], outline=(62, 68, 82), width=1)

        rel_img = str(rec.get("output_rel_path") or "")
        img_path = (batch_dir / rel_img) if rel_img else None
        if img_path and img_path.is_file():
            try:
                with Image.open(img_path) as im:
                    rgb = im.convert("RGB")
                    fitted = ImageOps.contain(rgb, (thumb_w, thumb_h)) if ImageOps else rgb.resize((thumb_w, thumb_h))
                    ox = x0 + (thumb_w - fitted.width) // 2
                    oy = y0 + (thumb_h - fitted.height) // 2
                    sheet.paste(fitted, (ox, oy))
            except Exception:
                draw.rectangle([x0, y0, x0 + thumb_w, y0 + thumb_h], fill=(48, 32, 36))
        else:
            draw.rectangle([x0, y0, x0 + thumb_w, y0 + thumb_h], fill=(40, 44, 52))

        shot_id = str(rec.get("shot_id") or f"shot_{idx+1}")
        scene_tag = str(rec.get("scene_tag") or "default")
        shot_mode = str(rec.get("shot_mode") or "standard")
        status = str(rec.get("status") or ("ok" if rec.get("valid") else "missing"))
        dims = f"{rec.get('width', 0)}x{rec.get('height', 0)}"

        line1 = f"{shot_id} [{scene_tag}] ({shot_mode})"
        line2 = f"{status} | {dims}"
        draw.text((x0 + 4, y0 + thumb_h + 6), line1[:42], fill=(235, 240, 248), font=font_title)
        draw.text((x0 + 4, y0 + thumb_h + 30), line2[:48], fill=(168, 178, 196), font=font_sub)

    out_path.parent.mkdir(parents=True, exist_ok=True)
    sheet.save(out_path, format="PNG")
    return out_path


def build_html_gallery(
    records: list[dict[str, Any]],
    out_path: Path,
    *,
    title: str = "Studio Batch Review Gallery",
) -> Path:
    """Build a standalone offline HTML review gallery with relative paths and filtering."""
    cards_html: list[str] = []
    scenes = sorted({str(r.get("scene_tag") or "default") for r in records})
    modes = sorted({str(r.get("shot_mode") or "standard") for r in records})

    for rec in records:
        shot_id = html.escape(str(rec.get("shot_id") or ""))
        scene_tag = html.escape(str(rec.get("scene_tag") or "default"))
        shot_mode = html.escape(str(rec.get("shot_mode") or "standard"))
        status = html.escape(str(rec.get("status") or "unknown"))
        rel_img = html.escape(str(rec.get("output_rel_path") or ""))
        prompt = html.escape(str(rec.get("prompt") or ""))
        dims = f"{rec.get('width', 0)}x{rec.get('height', 0)}"
        model_label = html.escape(str(rec.get("model") or ""))
        cost_val = rec.get("estimated_cost_cny")
        elapsed_val = rec.get("elapsed_seconds")
        extra_bits: list[str] = []
        if model_label:
            extra_bits.append(f"<span>{model_label}</span>")
        if elapsed_val is not None:
            extra_bits.append(f"<span>{float(elapsed_val):.1f}s</span>")
        usd = float(rec.get("estimated_cost_usd") or 0)
        if cost_val or (cost_val is not None and not usd and rec.get("currency") != "USD"):
            extra_bits.append(f"<span>¥{float(cost_val):.2f}</span>")
        if usd or rec.get("currency") == "USD":
            extra_bits.append(f"<span>USD {usd:.4f}</span>")
        extra_html = "".join(extra_bits)
        refs = [html.escape(str(x)) for x in (rec.get("ref_rel_paths") or [])]
        refs_html = ", ".join(f"<code>{x}</code>" for x in refs) if refs else "<span>无</span>"
        valid_cls = "badge-ok" if rec.get("valid") else "badge-err"
        img_tag = (
            f'<img src="{rel_img}" alt="{shot_id}" loading="lazy" onclick="openLightbox(\'{rel_img}\', \'{shot_id}\')">'
            if rel_img
            else '<div class="missing">未出图</div>'
        )
        cards_html.append(
            f"""
            <article class="card" data-scene="{scene_tag}" data-mode="{shot_mode}">
              <div class="thumb">{img_tag}</div>
              <div class="meta">
                <div class="row"><strong>{shot_id}</strong> <span class="badge {valid_cls}">{status} · {dims}</span></div>
                <div class="tags"><span>scene: {scene_tag}</span><span>mode: {shot_mode}</span>{extra_html}</div>
                <p class="prompt">{prompt}</p>
                <div class="refs">参考图: {refs_html}</div>
              </div>
            </article>
            """
        )

    scene_opts = "".join(f'<option value="{html.escape(s)}">{html.escape(s)}</option>' for s in scenes)
    mode_opts = "".join(f'<option value="{html.escape(m)}">{html.escape(m)}</option>' for m in modes)
    total = len(records)
    valid_cnt = sum(1 for r in records if r.get("valid"))

    doc = f"""<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{html.escape(title)}</title>
  <style>
    :root {{ --bg:#12141a; --card:#1b1f29; --text:#e8edf5; --muted:#9aa5b8; --border:#2b3242; --ok:#22c55e; --err:#ef4444; }}
    * {{ box-sizing:border-box; }}
    body {{ margin:0; font-family:"Microsoft YaHei","PingFang SC",system-ui,sans-serif; background:var(--bg); color:var(--text); padding:20px; }}
    header {{ display:flex; flex-wrap:wrap; gap:12px; align-items:center; justify-content:space-between; margin-bottom:20px; border-bottom:1px solid var(--border); padding-bottom:14px; }}
    .controls {{ display:flex; gap:10px; flex-wrap:wrap; }}
    select {{ background:var(--card); color:var(--text); border:1px solid var(--border); padding:6px 10px; border-radius:6px; }}
    .grid {{ display:grid; grid-template-columns:repeat(auto-fill,minmax(320px,1fr)); gap:16px; }}
    .card {{ background:var(--card); border:1px solid var(--border); border-radius:10px; overflow:hidden; display:flex; flex-direction:column; }}
    .thumb {{ background:#0d0f14; height:220px; display:flex; align-items:center; justify-content:center; }}
    .thumb.bg-checker {{ background-color:#d4d4d8; background-image:linear-gradient(45deg,#a1a1aa 25%,transparent 25%),linear-gradient(-45deg,#a1a1aa 25%,transparent 25%),linear-gradient(45deg,transparent 75%,#a1a1aa 75%),linear-gradient(-45deg,transparent 75%,#a1a1aa 75%); background-size:20px 20px; background-position:0 0,0 10px,10px -10px,-10px 0; }}
    .thumb.bg-white {{ background:#ffffff; }}
    .thumb.bg-black {{ background:#000000; }}
    .thumb img {{ max-width:100%; max-height:100%; object-fit:contain; cursor:zoom-in; }}
    .meta {{ padding:12px 14px; font-size:13px; display:flex; flex-direction:column; gap:8px; }}
    .row {{ display:flex; justify-content:space-between; align-items:center; gap:8px; }}
    .badge {{ padding:2px 8px; border-radius:999px; font-size:12px; }}
    .badge-ok {{ background:rgba(34,197,94,.16); color:var(--ok); }}
    .badge-err {{ background:rgba(239,68,68,.16); color:var(--err); }}
    .tags {{ display:flex; gap:8px; color:var(--muted); font-size:12px; }}
    .tags span {{ background:#232836; padding:2px 8px; border-radius:4px; }}
    .prompt {{ margin:0; color:#cfd7e6; line-height:1.45; max-height:4.4em; overflow:auto; }}
    .refs {{ color:var(--muted); font-size:12px; word-break:break-all; }}
    #lightbox {{ position:fixed; inset:0; background:rgba(0,0,0,.85); display:none; align-items:center; justify-content:center; flex-direction:column; z-index:99; padding:24px; }}
    #lightbox img {{ max-width:92vw; max-height:84vh; border-radius:8px; }}
  </style>
</head>
<body>
  <header>
    <div>
      <h2 style="margin:0 0 4px 0;">{html.escape(title)}</h2>
      <div style="color:var(--muted);font-size:13px;">总镜头: {total} | 校验通过: {valid_cnt}</div>
    </div>
    <div class="controls">
      <select id="bgMode" onchange="setBgMode(this.value)">
        <option value="bg-checker">棋盘格背景</option>
        <option value="bg-black" selected>纯黑背景</option>
        <option value="bg-white">纯白背景</option>
      </select>
      <select id="sceneFilter" onchange="filterCards()"><option value="">全部 scene_tag</option>{scene_opts}</select>
      <select id="modeFilter" onchange="filterCards()"><option value="">全部 shot_mode</option>{mode_opts}</select>
    </div>
  </header>
  <main class="grid" id="grid">
    {"".join(cards_html)}
  </main>
  <div id="lightbox" onclick="this.style.display='none'">
    <img id="lbImg" src="" alt="">
    <p id="lbCap" style="color:#fff;margin-top:10px;"></p>
  </div>
  <script>
    function setBgMode(cls) {{
      for (const el of document.querySelectorAll('.thumb')) {{
        el.classList.remove('bg-checker', 'bg-black', 'bg-white');
        if (cls) el.classList.add(cls);
      }}
    }}
    function filterCards() {{
      const s = document.getElementById('sceneFilter').value;
      const m = document.getElementById('modeFilter').value;
      for (const el of document.querySelectorAll('.card')) {{
        const okS = !s || el.dataset.scene === s;
        const okM = !m || el.dataset.mode === m;
        el.style.display = (okS && okM) ? '' : 'none';
      }}
    }}
    function openLightbox(src, cap) {{
      document.getElementById('lbImg').src = src;
      document.getElementById('lbCap').textContent = cap;
      document.getElementById('lightbox').style.display = 'flex';
    }}
  </script>
</body>
</html>
"""
    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text(doc, encoding="utf-8")
    return out_path


@contextmanager
def directory_lock(batch_dir: Path, name: str):
    """Serialize Studio operations across threads and CLI/WebUI processes."""
    batch_dir = Path(batch_dir).resolve()
    batch_dir.mkdir(parents=True, exist_ok=True)
    with (batch_dir / f".studio-{name}.lock").open("a+b") as handle:
        if os.name == "nt":
            import msvcrt

            while True:
                try:
                    handle.seek(0)
                    msvcrt.locking(handle.fileno(), msvcrt.LK_NBLCK, 1)
                    break
                except OSError as exc:
                    if exc.errno not in (EACCES, EAGAIN, EDEADLK):
                        raise
                    sleep(0.05)
        else:
            import fcntl

            fcntl.flock(handle.fileno(), fcntl.LOCK_EX)
        yield


def atomic_write_json(path: Path, payload: dict) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    temp_path = None
    try:
        with NamedTemporaryFile(mode="w", encoding="utf-8", dir=path.parent, delete=False) as handle:
            temp_path = Path(handle.name)
            json.dump(payload, handle, ensure_ascii=False, indent=2)
            handle.write("\n")
            handle.flush()
            os.fsync(handle.fileno())
        for attempt in range(5):
            try:
                os.replace(temp_path, path)
                break
            except PermissionError:
                if os.name != "nt" or attempt == 4:
                    raise
                sleep(0.05)
    finally:
        if temp_path is not None:
            temp_path.unlink(missing_ok=True)


def _read_records(batch_dir: Path) -> list[dict[str, Any]]:
    manifest_path = batch_dir / "batch_manifest.json"
    try:
        payload = json.loads(manifest_path.read_text(encoding="utf-8-sig"))
    except FileNotFoundError:
        return []
    records = payload.get("shots", payload.get("tasks", [])) if isinstance(payload, dict) else None
    if not isinstance(records, list) or not all(isinstance(record, dict) for record in records):
        raise ValueError(f"归档清单格式无效：{manifest_path}")
    return records


def _validate_record(batch_dir: Path, rec: dict, index: int = 1) -> dict:
    item = dict(rec)
    item["shot_id"] = str(item.get("shot_id") or item.get("task_id") or f"shot_{index:02d}")
    rel_out = str(item.get("output_rel_path") or "").strip()
    if not rel_out and item.get("output_path"):
        rel_out = _to_rel_posix(Path(str(item["output_path"])), batch_dir)
    item["output_rel_path"] = rel_out
    item.pop("output_path", None)
    val = validate_image_file(batch_dir / rel_out)
    item.update(
        valid=val["valid"], width=val["width"], height=val["height"],
        sha256=val["sha256"], bytes=val["bytes"],
        validation_reason=val["reason"] if rel_out else "missing_path",
    )
    if not item.get("status") or item.get("status") in ("ok", "missing"):
        item["status"] = "ok" if val["valid"] else "missing"
    return item


def _merge_records(existing: list[dict], additions: list[dict]) -> list[dict]:
    by_id = {}
    for records in (existing, additions):
        for index, record in enumerate(records, start=1):
            key = str(record.get("shot_id") or record.get("task_id") or f"shot_{index:02d}")
            by_id[key] = {**by_id.get(key, {}), **record}
    return list(by_id.values())


def _recover_generation(batch_dir: Path) -> None:
    pending_path = batch_dir / ".studio-pending.json"
    try:
        pending = json.loads(pending_path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return
    staged_path = Path(pending["staged_path"])
    record = pending["record"]
    output_path = batch_dir / record["output_rel_path"]
    existing = _read_records(batch_dir)
    if staged_path.is_file():
        os.replace(staged_path, output_path)
    else:
        if validate_image_file(output_path)["sha256"] != record["generation_sha256"]:
            raise RuntimeError(f"无法恢复生成归档：{output_path}")
    atomic_write_json(batch_dir / "batch_manifest.json", {
        "version": "1.0", "shots": _merge_records(existing, [record]),
    })
    pending_path.unlink()


def read_archive_records(batch_dir: Path) -> list[dict[str, Any]]:
    """Return the current manifest, recovering any interrupted image commit first."""
    if not batch_dir.is_dir():
        return []
    with directory_lock(batch_dir, "archive"):
        _recover_generation(batch_dir)
        return _read_records(batch_dir)


def commit_generation(batch_dir: Path, staged_path: Path, record: dict) -> None:
    """Publish one usable image and commit its record, including across interruptions."""
    with directory_lock(batch_dir, "archive"):
        _recover_generation(batch_dir)
        _read_records(batch_dir)
        checked = _validate_record(batch_dir, {**record, "output_rel_path": str(staged_path)})
        if not checked["valid"]:
            raise ValueError(f"生成图片无效：{checked['validation_reason']}")
        checked["output_rel_path"] = record["output_rel_path"]
        checked["generation_sha256"] = checked["sha256"]
        with staged_path.open("r+b") as handle:
            os.fsync(handle.fileno())
        atomic_write_json(batch_dir / ".studio-pending.json", {
            "staged_path": str(staged_path), "record": checked,
        })
        _recover_generation(batch_dir)


def rebuild_archive(
    batch_dir: Path,
    *,
    records: list[dict[str, Any]] | None = None,
    scan_assets: bool = False,
    merge: bool = True,
) -> dict[str, Any]:
    """Rebuild the manifest and its derived views under the same lock as checkpoints."""
    batch_dir = Path(batch_dir).resolve()
    with directory_lock(batch_dir, "archive"):
        _recover_generation(batch_dir)
        existing = _read_records(batch_dir)
        if records is None:
            records = existing
        elif merge:
            records = _merge_records(existing, records)
        return _rebuild_views(batch_dir, records, scan_assets)


def _rebuild_views(batch_dir: Path, records: list[dict], scan_assets: bool) -> dict[str, Any]:
    manifest_path = batch_dir / "batch_manifest.json"
    updated = [_validate_record(batch_dir, record, index) for index, record in enumerate(records, start=1)]
    atomic_write_json(manifest_path, {"version": "1.0", "shots": updated})

    report = {
        "total": len(updated),
        "valid_count": sum(1 for r in updated if r["valid"]),
        "invalid_count": sum(1 for r in updated if not r["valid"]),
        "shots": [
            {
                "shot_id": r["shot_id"],
                "valid": r["valid"],
                "status": r["status"],
                "reason": r["validation_reason"],
                "output_rel_path": r["output_rel_path"],
            }
            for r in updated
        ],
    }
    report_path = batch_dir / "validation_report.json"
    atomic_write_json(report_path, report)

    sheet_path = build_contact_sheet(updated, batch_dir, batch_dir / "contact_sheet.png")
    gallery_path = build_html_gallery(updated, batch_dir / "gallery.html")

    asset_manifest_count = None
    if scan_assets:
        from tools.scan_assets import scan_assets_directory  # local import to avoid cycles

        scanned = scan_assets_directory(batch_dir, batch_dir / "manifest.json")
        asset_manifest_count = len(scanned.get("items") or [])

    return {
        "ok": True,
        "batch_dir": str(batch_dir),
        "total": report["total"],
        "valid_count": report["valid_count"],
        "batch_manifest": str(manifest_path),
        "validation_report": str(report_path),
        "contact_sheet": str(sheet_path) if sheet_path else None,
        "gallery_html": str(gallery_path),
        "asset_manifest_count": asset_manifest_count,
    }
