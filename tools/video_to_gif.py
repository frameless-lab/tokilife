"""Batch convert short motion videos into IM-friendly high-quality looping GIFs."""
from __future__ import annotations

import argparse
from pathlib import Path
import shutil
import subprocess
import sys
from typing import Iterable

VIDEO_EXTS = {".mp4", ".mov", ".webm"}
MAX_GIF_BYTES = 3 * 1024 * 1024  # 3.0 MB
FALLBACK_TIERS: tuple[tuple[int, int], ...] = (
    (480, 12),
    (420, 10),
    (360, 10),
)


def resolve_ffmpeg(explicit_path: str | None = None) -> Path:
    """Locate ffmpeg executable from explicit flag, PATH, or workspace fallback."""
    if explicit_path:
        candidate = Path(explicit_path).expanduser().resolve()
        if candidate.is_file():
            return candidate
        raise FileNotFoundError(f"指定的 ffmpeg 路径不存在: {candidate}")

    in_path = shutil.which("ffmpeg")
    if in_path:
        return Path(in_path)

    repo_parent = Path(__file__).resolve().parents[2]
    local_candidates = (
        repo_parent / "tts-local" / "bin" / "ffmpeg.exe",
        repo_parent / "tts-local" / "bin" / "ffmpeg",
    )
    for candidate in local_candidates:
        if candidate.is_file():
            return candidate

    raise FileNotFoundError(
        "未在系统 PATH 或工作区常见位置找到 ffmpeg，请使用 --ffmpeg-path 指定可执行文件路径。"
    )


def collect_videos(input_path: Path) -> list[Path]:
    """Collect supported video files from a single file or directory."""
    if input_path.is_file():
        if input_path.suffix.lower() not in VIDEO_EXTS:
            raise ValueError(f"不支持的视频格式: {input_path.suffix}")
        return [input_path]
    if input_path.is_dir():
        videos = sorted(
            p for p in input_path.rglob("*") if p.is_file() and p.suffix.lower() in VIDEO_EXTS
        )
        if not videos:
            raise FileNotFoundError(f"目录中未找到视频文件 ({', '.join(sorted(VIDEO_EXTS))}): {input_path}")
        return videos
    raise FileNotFoundError(f"输入路径不存在: {input_path}")


def build_filter_complex(max_size: int, fps: int, pingpong: bool) -> str:
    """Build two-pass palettegen/paletteuse filter graph with optional ping-pong loop."""
    base_chain = f"fps={fps},scale='min({max_size},iw)':-2:flags=lanczos"
    if pingpong:
        return (
            f"[0:v]{base_chain},split[fwd][rev_src];"
            "[rev_src]reverse[rev];"
            "[fwd][rev]concat=n=2:v=1:a=0,split[s0][s1];"
            "[s0]palettegen=stats_mode=diff[p];"
            "[s1][p]paletteuse=dither=bayer:bayer_scale=5"
        )
    return (
        f"[0:v]{base_chain},split[s0][s1];"
        "[s0]palettegen=stats_mode=diff[p];"
        "[s1][p]paletteuse=dither=bayer:bayer_scale=5"
    )


def run_ffmpeg_gif(
    ffmpeg_bin: Path,
    src: Path,
    dst: Path,
    max_size: int,
    fps: int,
    max_duration: float,
    pingpong: bool,
) -> None:
    """Execute ffmpeg conversion for a single tier."""
    dst.parent.mkdir(parents=True, exist_ok=True)
    filter_complex = build_filter_complex(max_size=max_size, fps=fps, pingpong=pingpong)
    cmd = [
        str(ffmpeg_bin),
        "-y",
        "-hide_banner",
        "-loglevel",
        "error",
        "-t",
        f"{max_duration:.2f}",
        "-i",
        str(src),
        "-filter_complex",
        filter_complex,
        "-loop",
        "0",
        str(dst),
    ]
    proc = subprocess.run(cmd, capture_output=True, text=True, encoding="utf-8", errors="replace")
    if proc.returncode != 0:
        raise RuntimeError(f"FFmpeg 转换失败 ({src.name}): {proc.stderr.strip()}")


def iter_quality_tiers(start_size: int, start_fps: int) -> Iterable[tuple[int, int]]:
    """Yield initial (max_size, fps) followed by strictly lower fallback tiers."""
    yield (start_size, start_fps)
    for tier_size, tier_fps in FALLBACK_TIERS:
        if tier_size < start_size or tier_fps < start_fps:
            yield (tier_size, tier_fps)


def convert_single_video(
    ffmpeg_bin: Path,
    src: Path,
    dst: Path,
    max_size: int,
    fps: int,
    max_duration: float,
    pingpong: bool,
    size_limit_bytes: int = MAX_GIF_BYTES,
) -> tuple[bool, int, tuple[int, int]]:
    """Convert one video with automatic quality downgrade until size < limit."""
    src_bytes = src.stat().st_size
    print(
        f"[转换开始] {src.name} | 原始={src_bytes / 1024:.1f} KB | "
        f"初始={max_size}px@{fps}fps | 时长<={max_duration:.1f}s | pingpong={pingpong}"
    )

    last_tier = (max_size, fps)
    out_bytes = 0
    for idx, (tier_size, tier_fps) in enumerate(iter_quality_tiers(max_size, fps)):
        last_tier = (tier_size, tier_fps)
        if idx > 0:
            print(f"  -> 体积超标，自动降档重试: {tier_size}px @ {tier_fps}fps")
        run_ffmpeg_gif(
            ffmpeg_bin=ffmpeg_bin,
            src=src,
            dst=dst,
            max_size=tier_size,
            fps=tier_fps,
            max_duration=max_duration,
            pingpong=pingpong,
        )
        out_bytes = dst.stat().st_size
        if out_bytes <= size_limit_bytes:
            ratio = (out_bytes / src_bytes * 100.0) if src_bytes > 0 else 0.0
            print(
                f"  [完成] {dst} | 输出={out_bytes / 1024:.1f} KB ({out_bytes / (1024 * 1024):.2f} MB) | "
                f"占原体积={ratio:.1f}% | 档位={tier_size}px@{tier_fps}fps"
            )
            return True, out_bytes, last_tier

    print(
        f"  [警告] {dst.name} 降档至 {last_tier[0]}px@{last_tier[1]}fps 后仍为 "
        f"{out_bytes / (1024 * 1024):.2f} MB（超过 3.00 MB 上限）"
    )
    return False, out_bytes, last_tier


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="将 720p/1080p 微动视频批量压制为 <3MB 的高清循环 GIF（双通道调色板 + 可选 Ping-Pong 回环）。"
    )
    parser.add_argument("input_path", type=Path, help="输入视频文件或包含视频的目录")
    parser.add_argument("--out-dir", type=Path, default=None, help="输出目录（默认输出到源视频同目录）")
    parser.add_argument("--max-size", type=int, default=540, help="宽度/短边上限像素，默认 540")
    parser.add_argument("--fps", type=int, default=14, help="初始目标帧率，默认 14")
    parser.add_argument("--max-duration", type=float, default=3.0, help="截取最大时长（秒），默认 3.0")
    parser.add_argument(
        "--pingpong",
        action=argparse.BooleanOptionalAction,
        default=True,
        help="是否开启正放+倒放无缝回环（默认开启，可用 --no-pingpong 关闭）",
    )
    parser.add_argument("--ffmpeg-path", type=str, default=None, help="手动指定 ffmpeg 可执行文件路径")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    try:
        ffmpeg_bin = resolve_ffmpeg(args.ffmpeg_path)
        videos = collect_videos(args.input_path.expanduser().resolve())
    except (FileNotFoundError, ValueError) as exc:
        print(f"[错误] {exc}", file=sys.stderr)
        return 1

    print(f"[FFmpeg] {ffmpeg_bin}")
    all_ok = True
    base_root = args.input_path.expanduser().resolve()

    for video in videos:
        if args.out_dir is not None:
            out_root = args.out_dir.expanduser().resolve()
            rel = video.relative_to(base_root) if base_root.is_dir() else Path(video.name)
            dst = (out_root / rel).with_suffix(".gif")
        else:
            dst = video.with_suffix(".gif")

        ok, _, _ = convert_single_video(
            ffmpeg_bin=ffmpeg_bin,
            src=video,
            dst=dst,
            max_size=args.max_size,
            fps=args.fps,
            max_duration=args.max_duration,
            pingpong=args.pingpong,
        )
        if not ok:
            all_ok = False

    return 0 if all_ok else 2


if __name__ == "__main__":
    raise SystemExit(main())
