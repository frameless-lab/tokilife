"""Concrete image generation providers for cloud APIs and manual handoff."""
from __future__ import annotations

import json
import os
from pathlib import Path
import re
import sys
from typing import Any

from .base import BaseImageProvider, ImageGenResult, encode_image_to_data_uri

DEPRECATED_OPENAI_MODELS = {"gpt-image-1.5", "gpt-image-1-mini", "gpt-image-1"}

SEEDREAM_TIER1_PIXEL_LIMIT = 2_610_000
SEEDREAM_55_MIN_PIXELS = 921_600
SEEDREAM_55_MAX_PIXELS = 8_294_400

SEEDREAM_MODEL_PROFILES: dict[str, dict[str, Any]] = {
    "flash": {
        "fixed_output_cny": 0.12,
        "input_cny_per_ref": 0.0,
        "first_ref_free": True,
        "tiered": False,
        "supports_transparent": False,
    },
    "pro": {
        "output_cny": 0.30,
        "input_cny_per_ref": 0.0,
        "first_ref_free": True,
        "tiered": True,
        "supports_transparent": False,
    },
    "5.5": {
        "fixed_output_cny": 0.23,
        "transparent_output_cny": 0.30,
        "input_cny_per_ref": 0.0,
        "first_ref_free": False,
        "tiered": False,
        "supports_transparent": True,
    },
}


def parse_size_pixels(size: str) -> int | None:
    """Parse 'WxH' or '1K'/'2K'/'4K' into total pixel count."""
    s = str(size or "").strip().lower()
    m = re.match(r"^(\d+)\s*[x*]\s*(\d+)$", s)
    if m:
        return int(m.group(1)) * int(m.group(2))
    if s == "1k":
        return 1024 * 1024
    if s == "2k":
        return 2048 * 2048
    if s == "4k":
        return 4096 * 4096
    return None


def _resolve_seedream_profile(model: str) -> tuple[str, dict[str, Any]]:
    low = model.strip().lower()
    if "5-5" in low or "5.5" in low:
        return "5.5", SEEDREAM_MODEL_PROFILES["5.5"]
    if "5-0-pro" in low or "5.0-pro" in low:
        return "pro", SEEDREAM_MODEL_PROFILES["pro"]
    if "5-0-flash" in low or "5.0-flash" in low or "flash" in low:
        return "flash", SEEDREAM_MODEL_PROFILES["flash"]
    return "flash", SEEDREAM_MODEL_PROFILES["flash"]


def _resolve_api_key(config: dict[str, Any], default_env: str) -> str:
    env_name = str(config.get("api_key_env") or default_env).strip()
    key = str(config.get("api_key") or os.environ.get(env_name, "")).strip()
    return key


class VolcengineSeedreamProvider(BaseImageProvider):
    """Volcano Engine Ark Seedream provider (default domestic driver, proxy_mode='direct')."""

    provider_name = "volcengine_seedream"
    default_proxy_mode = "direct"

    def __init__(self, config: dict[str, Any] | None = None, **kwargs: Any) -> None:
        super().__init__(config, **kwargs)
        self.base_url = str(
            self.config.get("base_url") or "https://ark.cn-beijing.volces.com/api/v3/images/generations"
        ).strip()
        self.model = str(self.config.get("model") or "doubao-seedream-5-0-flash-260915").strip()
        self.api_key_env = str(self.config.get("api_key_env") or "ARK_API_KEY").strip()

    def _validate_and_warn(self, *, size: str, transparent: bool) -> list[str]:
        family, profile = _resolve_seedream_profile(self.model)
        if transparent and not profile["supports_transparent"]:
            raise ValueError(
                f"模型 {self.model} 不支持多图透明底 (transparent=True)；请改用 doubao-seedream-5-5-261028。"
            )
        pixels = parse_size_pixels(size)
        warnings: list[str] = []
        if family == "5.5" and pixels is not None:
            if pixels < SEEDREAM_55_MIN_PIXELS or pixels > SEEDREAM_55_MAX_PIXELS:
                raise ValueError(
                    f"模型 {self.model} 尺寸 {size} ({pixels:,} px) 超出合法像素范围 [{SEEDREAM_55_MIN_PIXELS:,}, {SEEDREAM_55_MAX_PIXELS:,}]。"
                )
        if profile.get("tiered") and pixels is not None and pixels > SEEDREAM_TIER1_PIXEL_LIMIT:
            warnings.append(
                f"警告: 模型 {self.model} 尺寸 {size} ({pixels:,} px) 超过 2.61M ({SEEDREAM_TIER1_PIXEL_LIMIT:,}) 分档阈值，"
                "额度/费用将跃升近 2 倍；日常聊天生活图建议使用 1920x1080 / 1536x1536 / 1280x1920 / 1344x768 卡第一档。"
            )
        return warnings

    def estimate_cost(
        self,
        count: int = 1,
        *,
        size: str = "1920x1080",
        transparent: bool = False,
        ref_count: int = 0,
    ) -> dict[str, Any]:
        n = max(0, int(count))
        refs = max(0, int(ref_count))
        family, profile = _resolve_seedream_profile(self.model)
        warnings = self._validate_and_warn(size=size, transparent=transparent)
        pixels = parse_size_pixels(size)

        if not profile["tiered"]:
            if transparent and "transparent_output_cny" in profile:
                output_cny = float(profile["transparent_output_cny"])
            else:
                output_cny = float(profile.get("fixed_output_cny", profile.get("output_cny", 0.0)))
            input_cny = 0.0
            tier_mult = 1.0
        else:
            tier_mult = 2.0 if (pixels is not None and pixels > SEEDREAM_TIER1_PIXEL_LIMIT) else 1.0
            billable_refs = max(0, refs - 1) if profile["first_ref_free"] else refs
            input_cny = float(profile["input_cny_per_ref"]) * billable_refs * tier_mult
            output_cny = float(profile["output_cny"]) * tier_mult

        per_image_cny = round(input_cny + output_cny, 4)
        return {
            "provider": self.provider_name,
            "model": self.model,
            "model_family": family,
            "count": n,
            "ref_count": refs,
            "size": size,
            "pixels": pixels,
            "tier_multiplier": tier_mult,
            "transparent": transparent,
            "input_cny_per_image": round(input_cny, 4),
            "output_cny_per_image": round(output_cny, 4),
            "unit_price_cny": per_image_cny,
            "unit_price_usd": 0.0,
            "total_cny": round(per_image_cny * n, 4),
            "total_usd": 0.0,
            "currency": "CNY",
            "proxy_mode": self.proxy_mode,
            "warnings": warnings,
        }

    def _generate_impl(
        self,
        *,
        prompt: str,
        ref_images: list[Path],
        output_path: Path | None,
        size: str,
        transparent: bool,
        dry_run: bool,
        **kwargs: Any,
    ) -> ImageGenResult:
        warnings = self._validate_and_warn(size=size, transparent=transparent)
        for msg in warnings:
            print(msg, file=sys.stderr)

        encoded_refs = [encode_image_to_data_uri(p) for p in ref_images]
        response_format = str(kwargs.get("response_format") or self.config.get("response_format") or "b64_json").strip()
        output_format = str(kwargs.get("output_format") or self.config.get("output_format") or "").strip().lower()
        watermark = bool(kwargs.get("watermark", self.config.get("watermark", False)))

        payload: dict[str, Any] = {
            "model": self.model,
            "prompt": prompt,
            "size": size,
            "response_format": response_format,
            "watermark": watermark,
        }
        if encoded_refs:
            payload["image"] = encoded_refs[0] if len(encoded_refs) == 1 else encoded_refs
        if transparent:
            payload["background"] = "transparent"
            payload["output_format"] = "png"
        elif output_format in ("png", "jpeg"):
            payload["output_format"] = output_format

        est = self.estimate_cost(1, size=size, transparent=transparent, ref_count=len(encoded_refs))

        if dry_run:
            return ImageGenResult(
                ok=True,
                provider=self.provider_name,
                model=self.model,
                output_path=output_path,
                dry_run=True,
                metadata={
                    "endpoint": self.base_url,
                    "ref_count": len(encoded_refs),
                    "proxy_mode": self.proxy_mode,
                    "warnings": warnings,
                    "estimate": est,
                },
                message="dry-run: volcengine_seedream payload prepared",
            )

        api_key = _resolve_api_key(self.config, self.api_key_env)
        if not api_key:
            raise RuntimeError(f"缺少火山方舟 API Key，请设置环境变量 {self.api_key_env}")

        resp = self._post(self.base_url, payload, {"Authorization": f"Bearer {api_key}"})
        out = output_path or Path("out_seedream.png")
        saved = self._save_image_from_response(resp, out)
        return ImageGenResult(
            ok=True,
            provider=self.provider_name,
            model=self.model,
            output_path=saved,
            estimated_cost_cny=est["total_cny"],
            metadata={
                "endpoint": self.base_url,
                "ref_count": len(encoded_refs),
                "proxy_mode": self.proxy_mode,
                "warnings": warnings,
            },
            message=f"generated via {self.provider_name}",
        )


class MinimaxH3Provider(BaseImageProvider):
    """MiniMax multi-reference image generation provider (proxy_mode='direct')."""

    provider_name = "minimax_h3"
    default_proxy_mode = "direct"

    def __init__(self, config: dict[str, Any] | None = None, **kwargs: Any) -> None:
        super().__init__(config, **kwargs)
        self.base_url = str(
            self.config.get("base_url") or "https://api.minimax.chat/v1/image_generation"
        ).strip()
        self.model = str(self.config.get("model") or "image-01").strip()
        self.api_key_env = str(self.config.get("api_key_env") or "MINIMAX_API_KEY").strip()

    def _generate_impl(
        self,
        *,
        prompt: str,
        ref_images: list[Path],
        output_path: Path | None,
        size: str,
        transparent: bool,
        dry_run: bool,
        **kwargs: Any,
    ) -> ImageGenResult:
        encoded_refs = [encode_image_to_data_uri(p) for p in ref_images]
        payload: dict[str, Any] = {
            "model": self.model,
            "prompt": prompt,
            "response_format": "base64",
        }
        if "x" in size.lower():
            parts = size.lower().split("x", 1)
            if parts[0].isdigit() and parts[1].isdigit():
                payload["width"] = int(parts[0])
                payload["height"] = int(parts[1])
        if encoded_refs:
            payload["subject_reference"] = [
                {"type": "character", "image_file": uri} for uri in encoded_refs
            ]

        if dry_run:
            return ImageGenResult(
                ok=True,
                provider=self.provider_name,
                model=self.model,
                output_path=output_path,
                dry_run=True,
                metadata={"endpoint": self.base_url, "ref_count": len(encoded_refs), "proxy_mode": self.proxy_mode},
                message="dry-run: minimax_h3 payload prepared",
            )

        api_key = _resolve_api_key(self.config, self.api_key_env)
        if not api_key:
            raise RuntimeError(f"缺少 MiniMax API Key，请设置环境变量 {self.api_key_env}")

        resp = self._post(self.base_url, payload, {"Authorization": f"Bearer {api_key}"})
        out = output_path or Path("out_minimax.png")
        saved = self._save_image_from_response(resp, out)
        return ImageGenResult(
            ok=True,
            provider=self.provider_name,
            model=self.model,
            output_path=saved,
            metadata={"endpoint": self.base_url, "ref_count": len(encoded_refs), "proxy_mode": self.proxy_mode},
            message=f"generated via {self.provider_name}",
        )


class OpenAIGptImageProvider(BaseImageProvider):
    """OpenAI image generation provider (gpt-image-2.6-flare / 2.5-flare, custom base_url)."""

    provider_name = "openai_gpt_image"
    default_proxy_mode = "env"

    def __init__(self, config: dict[str, Any] | None = None, **kwargs: Any) -> None:
        super().__init__(config, **kwargs)
        self.base_url = str(
            self.config.get("base_url") or "https://api.openai.com/v1/images/generations"
        ).strip()
        self.model = str(self.config.get("model") or "gpt-image-2.6-flare").strip()
        if self.model in DEPRECATED_OPENAI_MODELS:
            raise ValueError(
                f"模型 {self.model} 已下线，禁止使用；请改用 gpt-image-2.6-flare 或 gpt-image-2.5-flare。"
            )
        self.api_key_env = str(self.config.get("api_key_env") or "OPENAI_API_KEY").strip()

    def _generate_impl(
        self,
        *,
        prompt: str,
        ref_images: list[Path],
        output_path: Path | None,
        size: str,
        transparent: bool,
        dry_run: bool,
        **kwargs: Any,
    ) -> ImageGenResult:
        encoded_refs = [encode_image_to_data_uri(p) for p in ref_images]
        payload: dict[str, Any] = {
            "model": self.model,
            "prompt": prompt,
            "size": size,
            "n": 1,
        }
        if transparent:
            payload["background"] = "transparent"
            payload["output_format"] = "png"
        if encoded_refs:
            payload["image"] = encoded_refs

        if dry_run:
            return ImageGenResult(
                ok=True,
                provider=self.provider_name,
                model=self.model,
                output_path=output_path,
                dry_run=True,
                metadata={"endpoint": self.base_url, "ref_count": len(encoded_refs), "proxy_mode": self.proxy_mode},
                message="dry-run: openai_gpt_image payload prepared",
            )

        api_key = _resolve_api_key(self.config, self.api_key_env)
        if not api_key:
            raise RuntimeError(f"缺少 OpenAI API Key，请设置环境变量 {self.api_key_env}")

        resp = self._post(self.base_url, payload, {"Authorization": f"Bearer {api_key}"})
        out = output_path or Path("out_openai.png")
        saved = self._save_image_from_response(resp, out)
        return ImageGenResult(
            ok=True,
            provider=self.provider_name,
            model=self.model,
            output_path=saved,
            metadata={"endpoint": self.base_url, "ref_count": len(encoded_refs), "proxy_mode": self.proxy_mode},
            message=f"generated via {self.provider_name}",
        )


class OpenAICompatibleProvider(BaseImageProvider):
    """Generic OpenAI-compatible third-party gateway image provider."""

    provider_name = "openai_compatible"
    default_proxy_mode = "env"

    def __init__(self, config: dict[str, Any] | None = None, **kwargs: Any) -> None:
        super().__init__(config, **kwargs)
        self.base_url = str(
            self.config.get("base_url") or "https://example.com/v1/images/generations"
        ).strip()
        self.model = str(self.config.get("model") or "custom-image-model").strip()
        self.api_key_env = str(self.config.get("api_key_env") or "IMAGE_API_KEY").strip()

    def _generate_impl(
        self,
        *,
        prompt: str,
        ref_images: list[Path],
        output_path: Path | None,
        size: str,
        transparent: bool,
        dry_run: bool,
        **kwargs: Any,
    ) -> ImageGenResult:
        encoded_refs = [encode_image_to_data_uri(p) for p in ref_images]
        payload: dict[str, Any] = {
            "model": self.model,
            "prompt": prompt,
            "size": size,
            "response_format": "b64_json",
        }
        if encoded_refs:
            payload["image"] = encoded_refs
        if transparent:
            payload["background"] = "transparent"

        if dry_run:
            return ImageGenResult(
                ok=True,
                provider=self.provider_name,
                model=self.model,
                output_path=output_path,
                dry_run=True,
                metadata={"endpoint": self.base_url, "ref_count": len(encoded_refs), "proxy_mode": self.proxy_mode},
                message="dry-run: openai_compatible payload prepared",
            )

        api_key = _resolve_api_key(self.config, self.api_key_env)
        if not api_key:
            raise RuntimeError(f"缺少通用兼容网关 API Key，请设置环境变量 {self.api_key_env}")

        resp = self._post(self.base_url, payload, {"Authorization": f"Bearer {api_key}"})
        out = output_path or Path("out_compatible.png")
        saved = self._save_image_from_response(resp, out)
        return ImageGenResult(
            ok=True,
            provider=self.provider_name,
            model=self.model,
            output_path=saved,
            metadata={"endpoint": self.base_url, "ref_count": len(encoded_refs), "proxy_mode": self.proxy_mode},
            message=f"generated via {self.provider_name}",
        )


class ManualHandoffProvider(BaseImageProvider):
    """Zero-API-cost manual handoff driver for web UI users (exports JSON + Markdown pack)."""

    provider_name = "manual_handoff"
    default_proxy_mode = "direct"

    def __init__(self, config: dict[str, Any] | None = None, **kwargs: Any) -> None:
        super().__init__(config, **kwargs)
        self.model = str(self.config.get("model") or "web-ui-manual").strip()

    def _generate_impl(
        self,
        *,
        prompt: str,
        ref_images: list[Path],
        output_path: Path | None,
        size: str,
        transparent: bool,
        dry_run: bool,
        **kwargs: Any,
    ) -> ImageGenResult:
        target = output_path or Path("handoff_out/item_01.png")
        handoff_dir = Path(kwargs.get("handoff_dir") or target.parent)
        task_id = str(kwargs.get("task_id") or target.stem)
        entry = {
            "task_id": task_id,
            "target_filename": str(target),
            "size": size,
            "transparent": transparent,
            "ref_images": [str(p) for p in ref_images],
            "prompt": prompt,
        }
        if dry_run:
            return ImageGenResult(
                ok=True,
                provider=self.provider_name,
                model=self.model,
                output_path=target,
                dry_run=True,
                metadata={"handoff_entry": entry},
                message="dry-run: manual_handoff entry prepared",
            )

        manifest_path, md_path = self.export_handoff_batch([entry], handoff_dir)
        return ImageGenResult(
            ok=True,
            provider=self.provider_name,
            model=self.model,
            output_path=target,
            estimated_cost_cny=0.0,
            estimated_cost_usd=0.0,
            metadata={
                "handoff_manifest": str(manifest_path),
                "handoff_markdown": str(md_path),
                "handoff_entry": entry,
            },
            message=f"exported manual handoff list -> {md_path}",
        )

    @staticmethod
    def export_handoff_batch(entries: list[dict[str, Any]], handoff_dir: Path) -> tuple[Path, Path]:
        """Write/merge structured JSON + Markdown instructions for manual web UI generation."""
        handoff_dir.mkdir(parents=True, exist_ok=True)
        manifest_path = handoff_dir / "handoff_manifest.json"
        md_path = handoff_dir / "HANDOFF_INSTRUCTIONS.md"

        existing: list[dict[str, Any]] = []
        if manifest_path.is_file():
            try:
                raw = json.loads(manifest_path.read_text(encoding="utf-8-sig"))
                if isinstance(raw, dict) and isinstance(raw.get("tasks"), list):
                    existing = list(raw["tasks"])
            except Exception:
                existing = []

        by_target = {str(it.get("target_filename") or ""): it for it in existing if it.get("target_filename")}
        for entry in entries:
            by_target[str(entry.get("target_filename") or "")] = entry
        merged = list(by_target.values())

        manifest_path.write_text(
            json.dumps({"provider": "manual_handoff", "tasks": merged}, ensure_ascii=False, indent=2) + "\n",
            encoding="utf-8",
        )

        lines = [
            "# 人工网页端生图制作清单（Manual Handoff）",
            "",
            "请按下列顺序上传参考图、粘贴提示词并将成图保存至对应 `target_filename`，完成后执行入库校验。",
            "",
        ]
        for idx, item in enumerate(merged, start=1):
            refs = item.get("ref_images") or []
            lines.extend(
                [
                    f"## {idx}. `{item.get('task_id', f'item_{idx}')}`",
                    f"- **目标保存路径**: `{item.get('target_filename', '')}`",
                    f"- **尺寸 / 透明底**: `{item.get('size', '1024x1024')}` / `transparent={bool(item.get('transparent', False))}`",
                    f"- **按顺序上传参考图 ({len(refs)} 张)**:",
                ]
            )
            if refs:
                for r_idx, r in enumerate(refs, start=1):
                    lines.append(f"  {r_idx}. `{r}`")
            else:
                lines.append("  - （无参考图，纯文生图）")
            lines.extend(
                [
                    "- **提示词**:",
                    "```text",
                    str(item.get("prompt") or ""),
                    "```",
                    "",
                ]
            )
        md_path.write_text("\n".join(lines), encoding="utf-8")
        return manifest_path, md_path

    @staticmethod
    def verify_handoff_outputs(manifest_path: Path) -> dict[str, Any]:
        """Verify which manual handoff target files have been placed on disk."""
        if not manifest_path.is_file():
            raise FileNotFoundError(f"未找到 handoff 清单: {manifest_path}")
        raw = json.loads(manifest_path.read_text(encoding="utf-8-sig"))
        tasks = raw.get("tasks") or []
        present: list[str] = []
        missing: list[str] = []
        for task in tasks:
            target = Path(str(task.get("target_filename") or ""))
            if target.is_file() and target.stat().st_size > 0:
                present.append(str(target))
            else:
                missing.append(str(target))
        return {
            "ok": len(missing) == 0 and len(tasks) > 0,
            "total": len(tasks),
            "present": present,
            "missing": missing,
        }
