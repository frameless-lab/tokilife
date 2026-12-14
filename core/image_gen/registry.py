"""Provider registry, YAML/JSON config loader, and high-level API for WebUI/CLI."""
from __future__ import annotations

import json
from pathlib import Path
from typing import Any

from .base import BaseImageProvider, HttpPostFn, ImageGenResult
from .providers import (
    ManualHandoffProvider,
    MinimaxH3Provider,
    OpenAICompatibleProvider,
    OpenAIGptImageProvider,
    VolcengineSeedreamProvider,
)

try:
    import yaml  # type: ignore
except Exception:  # pragma: no cover - optional dependency
    yaml = None  # type: ignore

PROVIDER_CLASSES: dict[str, type[BaseImageProvider]] = {
    "volcengine_seedream": VolcengineSeedreamProvider,
    "minimax_h3": MinimaxH3Provider,
    "openai_gpt_image": OpenAIGptImageProvider,
    "openai_compatible": OpenAICompatibleProvider,
    "manual_handoff": ManualHandoffProvider,
}

DEFAULT_PROVIDER_CONFIG: dict[str, Any] = {
    "default_provider": "volcengine_seedream",
    "providers": {
        "volcengine_seedream": {
            "base_url": "https://ark.cn-beijing.volces.com/api/v3/images/generations",
            "model": "doubao-seedream-5-0-flash-260915",
            "api_key_env": "ARK_API_KEY",
            "proxy_mode": "direct",
            "unit_price_cny": 0.12,
            "currency": "CNY",
            "watermark": False,
            "timeout_seconds": 180,
        },
        "minimax_h3": {
            "base_url": "https://api.minimax.chat/v1/image_generation",
            "model": "image-01",
            "api_key_env": "MINIMAX_API_KEY",
            "proxy_mode": "direct",
            "unit_price_cny": 0.25,
            "currency": "CNY",
            "timeout_seconds": 180,
        },
        "openai_gpt_image": {
            "base_url": "https://api.openai.com/v1/images/generations",
            "model": "gpt-image-2.6-flare",
            "api_key_env": "OPENAI_API_KEY",
            "proxy_mode": "env",
            "unit_price_usd": 0.04,
            "currency": "USD",
        },
        "openai_compatible": {
            "base_url": "https://example.com/v1/images/generations",
            "model": "custom-image-model",
            "api_key_env": "IMAGE_API_KEY",
            "proxy_mode": "env",
            "unit_price_usd": 0.03,
            "currency": "USD",
        },
        "manual_handoff": {
            "model": "web-ui-manual",
            "proxy_mode": "direct",
            "unit_price_cny": 0.0,
            "unit_price_usd": 0.0,
            "currency": "CNY",
        },
    },
}


def list_providers() -> list[str]:
    """Return available built-in provider names."""
    return list(PROVIDER_CLASSES.keys())


def load_provider_config(config_path: Path | str | None = None) -> dict[str, Any]:
    """Load provider configuration from YAML/JSON or fall back to repo/default config."""
    repo_root = Path(__file__).resolve().parents[2]
    candidates: list[Path] = []
    if config_path is not None:
        candidates.append(Path(config_path))
    else:
        candidates.extend(
            [
                repo_root / "config" / "image_providers.yaml",
                repo_root / "config" / "image_providers.json",
                repo_root / "config" / "image_providers.example.yaml",
            ]
        )

    for path in candidates:
        if not path.is_file():
            continue
        text = path.read_text(encoding="utf-8-sig")
        if path.suffix.lower() == ".json":
            loaded = json.loads(text)
            if isinstance(loaded, dict):
                return loaded
        elif yaml is not None:
            loaded = yaml.safe_load(text)
            if isinstance(loaded, dict):
                return loaded

    return json.loads(json.dumps(DEFAULT_PROVIDER_CONFIG))


def create_provider(
    provider_name: str | None = None,
    *,
    config: dict[str, Any] | None = None,
    config_path: Path | str | None = None,
    model_override: str | None = None,
    http_post: HttpPostFn | None = None,
) -> BaseImageProvider:
    """Instantiate a configured BaseImageProvider by name."""
    full_cfg = config if config is not None else load_provider_config(config_path)
    name = (provider_name or str(full_cfg.get("default_provider") or "volcengine_seedream")).strip()
    cls = PROVIDER_CLASSES.get(name)
    if cls is None:
        raise ValueError(f"未知生图驱动 '{name}'，可选: {', '.join(PROVIDER_CLASSES.keys())}")
    providers_map = full_cfg.get("providers") or {}
    prov_cfg = dict(providers_map.get(name) or {})
    if model_override:
        prov_cfg["model"] = str(model_override).strip()
    return cls(prov_cfg, http_post=http_post)


def generate_image(
    prompt: str,
    *,
    ref_images: list[Path | str] | None = None,
    output_path: Path | str | None = None,
    provider: str | None = None,
    config: dict[str, Any] | None = None,
    config_path: Path | str | None = None,
    model: str | None = None,
    size: str = "1024x1024",
    transparent: bool = False,
    dry_run: bool = False,
    http_post: HttpPostFn | None = None,
    **kwargs: Any,
) -> ImageGenResult:
    """High-level function for direct Python/FastAPI WebUI invocation."""
    driver = create_provider(
        provider,
        config=config,
        config_path=config_path,
        model_override=model,
        http_post=http_post,
    )
    refs = [Path(p) for p in (ref_images or [])]
    out = Path(output_path) if output_path is not None else None
    return driver.generate(
        prompt,
        ref_images=refs,
        output_path=out,
        size=size,
        transparent=transparent,
        dry_run=dry_run,
        **kwargs,
    )


def estimate_batch(
    count: int,
    *,
    provider: str | None = None,
    config: dict[str, Any] | None = None,
    config_path: Path | str | None = None,
    model: str | None = None,
    size: str = "1024x1024",
    transparent: bool = False,
    ref_count: int = 0,
) -> dict[str, Any]:
    """Estimate total cost for a batch without making any API request."""
    driver = create_provider(provider, config=config, config_path=config_path, model_override=model)
    return driver.estimate_cost(count, size=size, transparent=transparent, ref_count=ref_count)
